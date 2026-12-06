package engine

import (
	"context"
	"errors"
	"math"
	"net/netip"
	"time"

	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/stats"
)

type CallChannels struct {
	Mic             *Mailbox[[]int16]
	Speaker         *Mailbox[[]int16]
	EncodedAudioIn  *Mailbox[[]byte]
	EncodedAudioOut *Mailbox[EncodedAudioFrame]
	Events          *Mailbox[CallEvent]
	Rekey           *Mailbox[PeerAnswer]
	VideoIn         *Mailbox[[]byte]
	TimedVideoIn    *Mailbox[VideoInput]
	VideoOut        *Mailbox[h264.VideoFrame]
	VideoCtl        *VideoControlReceiver
	GroupCtl        *Mailbox[GroupControl]
	MediaStats      *stats.MediaStatsCell
}

type Timer struct {
	C      <-chan time.Time
	Stop   func()
	OnFire func()
}

type Runtime interface {
	Sleep(d time.Duration) Timer
	Go(f func())
}

type GoRuntime struct{}

func (GoRuntime) Sleep(d time.Duration) Timer {
	t := time.NewTimer(d)
	return Timer{C: t.C, Stop: func() { t.Stop() }}
}

func (GoRuntime) Go(f func()) {
	go f()
}

const (
	SendQueueBatchCap     = 64
	SendQueueByteCap      = 2 * 1024 * 1024
	RelayReconnectTimeout = 10 * time.Second
)

type sendBatchKind uint8

const (
	sendBatchControl sendBatchKind = iota
	sendBatchMedia
	sendBatchVideo
	sendBatchVideoRetransmission
)

func (k sendBatchKind) isVideo() bool {
	return k == sendBatchVideo || k == sendBatchVideoRetransmission
}

type sendBatch struct {
	packets       [][]byte
	bytes         int
	kind          sendBatchKind
	started       bool
	videoKeyframe bool
	repairable    bool
}

func packetBatch(data []byte) *sendBatch {
	kind := sendBatchMedia
	if media.ClassifyRelayPacket(data) == media.RelayPacketStun {
		kind = sendBatchControl
	}
	return &sendBatch{packets: [][]byte{data}, bytes: len(data), kind: kind}
}

func videoBatch(packets [][]byte) *sendBatch {
	keyframe := false
	if len(packets) > 0 {
		if header, ok := media.ParseRTPHeader(packets[0]); ok && header.HasVideoExtension {
			keyframe = header.VideoExtension.MediaFrameInfo&media.VideoMediaFrameInfoIDR != 0
		}
	}
	total := 0
	for _, packet := range packets {
		total += len(packet)
	}
	return &sendBatch{packets: packets, bytes: total, kind: sendBatchVideo, videoKeyframe: keyframe, repairable: true}
}

func retransmitVideoBatch(data []byte) *sendBatch {
	return &sendBatch{packets: [][]byte{data}, bytes: len(data), kind: sendBatchVideoRetransmission}
}

type droppedMedia struct {
	videoAccessUnits uint32
	packets          uint32
}

func (d *droppedMedia) add(other droppedMedia) {
	d.videoAccessUnits = satAddU32(d.videoAccessUnits, other.videoAccessUnits)
	d.packets = satAddU32(d.packets, other.packets)
}

func satAddU32(a, b uint32) uint32 {
	if a > math.MaxUint32-b {
		return math.MaxUint32
	}
	return a + b
}

func lenU32(n int) uint32 {
	if n < 0 {
		return 0
	}
	if uint64(n) > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(n)
}

type inFlightSend struct {
	done     chan error
	cancel   context.CancelFunc
	kind     sendBatchKind
	hasKind  bool
	fecBytes int
}

func (s *inFlightSend) terminated() bool {
	return s.done == nil
}

func (s *inFlightSend) reset() {
	if s.cancel != nil {
		s.cancel()
	}
	*s = inFlightSend{}
}

func cancelInFlightGroupMedia(sending *inFlightSend, epochAdvanced, audioOnly bool) droppedMedia {
	if !sending.hasKind {
		return droppedMedia{}
	}
	kind := sending.kind
	if !((epochAdvanced && kind != sendBatchControl) || (audioOnly && kind.isVideo())) {
		return droppedMedia{}
	}
	sending.reset()
	dropped := droppedMedia{packets: 1}
	if kind == sendBatchVideo {
		dropped.videoAccessUnits = 1
	}
	return dropped
}

func recordDrop(dropped *droppedMedia, batch *sendBatch) {
	dropped.packets = satAddU32(dropped.packets, lenU32(len(batch.packets)))
	if batch.kind == sendBatchVideo {
		dropped.videoAccessUnits = satAddU32(dropped.videoAccessUnits, 1)
	}
}

func isVideoFEC(packet []byte) bool {
	header, ok := media.ParseRTPHeader(packet)
	return ok && header.PayloadType == media.RTPPayloadTypeVideoFEC
}

func discardQueuedFEC(queue *[]*sendBatch, pending *[][]byte) uint32 {
	var dropped uint32
	keep := func(packets [][]byte) [][]byte {
		out := packets[:0]
		for _, packet := range packets {
			if isVideoFEC(packet) {
				dropped = satAddU32(dropped, 1)
				continue
			}
			out = append(out, packet)
		}
		for i := len(out); i < len(packets); i++ {
			packets[i] = nil
		}
		return out
	}
	for _, batch := range *queue {
		batch.packets = keep(batch.packets)
		total := 0
		for _, packet := range batch.packets {
			total += len(packet)
		}
		batch.bytes = total
	}
	retainBatches(queue, func(batch *sendBatch) bool { return len(batch.packets) != 0 })
	*pending = keep(*pending)
	return dropped
}

func retainBatches(queue *[]*sendBatch, keep func(*sendBatch) bool) {
	out := (*queue)[:0]
	for _, batch := range *queue {
		if keep(batch) {
			out = append(out, batch)
		}
	}
	for i := len(out); i < len(*queue); i++ {
		(*queue)[i] = nil
	}
	*queue = out
}

func removeBatch(queue *[]*sendBatch, index int) *sendBatch {
	batch := (*queue)[index]
	copy((*queue)[index:], (*queue)[index+1:])
	(*queue)[len(*queue)-1] = nil
	*queue = (*queue)[:len(*queue)-1]
	return batch
}

func purgeUnstartedVideo(queue *[]*sendBatch, gate *sendKeyframeGate) droppedMedia {
	var dropped droppedMedia
	retainBatches(queue, func(batch *sendBatch) bool {
		discard := !batch.started && batch.kind.isVideo()
		if discard {
			recordDrop(&dropped, batch)
		}
		return !discard
	})
	if dropped.videoAccessUnits != 0 {
		gate.raise()
	}
	return dropped
}

func purgeQueued(queue *[]*sendBatch, pendingVideo *[][]byte, gate *sendKeyframeGate, discard func(*sendBatch) bool) droppedMedia {
	var dropped droppedMedia
	retainBatches(queue, func(batch *sendBatch) bool {
		drop := discard(batch)
		if drop {
			recordDrop(&dropped, batch)
		}
		return !drop
	})
	if len(*pendingVideo) != 0 {
		dropped.videoAccessUnits = satAddU32(dropped.videoAccessUnits, 1)
		dropped.packets = satAddU32(dropped.packets, lenU32(len(*pendingVideo)))
		*pendingVideo = nil
	}
	if dropped.videoAccessUnits != 0 {
		gate.raise()
	}
	return dropped
}

func purgeGroupTransitionMedia(queue *[]*sendBatch, pendingVideo *[][]byte, gate *sendKeyframeGate, epochAdvanced, audioOnly bool) droppedMedia {
	if !epochAdvanced && !audioOnly {
		return droppedMedia{}
	}
	return purgeQueued(queue, pendingVideo, gate, func(batch *sendBatch) bool {
		return (epochAdvanced && batch.kind != sendBatchControl) || (audioOnly && batch.kind.isVideo())
	})
}

func sendOutboundDropped(events *Mailbox[CallEvent], dropped droppedMedia) {
	if dropped.packets != 0 {
		tryPublish(events, OutboundMediaDroppedEvent{VideoAccessUnits: dropped.videoAccessUnits, Packets: dropped.packets})
	}
}

func tryPublish(events *Mailbox[CallEvent], event CallEvent) bool {
	return events != nil && events.TrySend(event) == nil
}

func applyGroupEpochControl(eng *CallEngine, epoch *GroupRawEpoch, queue *[]*sendBatch, pendingVideo *[][]byte, gate *sendKeyframeGate, sending *inFlightSend, events *Mailbox[CallEvent]) {
	if epoch == nil {
		tryPublish(events, GroupControlRejectedEvent{Control: MediaGroupControlEpoch})
		return
	}
	result, err := eng.ApplyGroupRawEpoch(epoch.TransactionID, epoch.bytes())
	epoch.Scrub()
	if err != nil {
		tryPublish(events, GroupControlRejectedEvent{Control: MediaGroupControlEpoch})
		return
	}
	if result != GroupEpochInstalled {
		return
	}
	dropped := purgeQueued(queue, pendingVideo, gate, func(batch *sendBatch) bool { return batch.kind != sendBatchControl })
	dropped.add(cancelInFlightGroupMedia(sending, true, false))
	sendOutboundDropped(events, dropped)
}

func publishEngineEvent(events *Mailbox[CallEvent], event CallEvent) bool {
	if events == nil {
		return false
	}
	switch event.(type) {
	case RelayAllocatedEvent, RelayAllocateFailedEvent, RelayAllocateTimedOutEvent, RelayReconnectTimedOutEvent, AudioReceptionStalledEvent, AudioCodecSourceIsFixedEvent:
		return ForceSendCallEvent(events, event)
	default:
		return events.TrySend(event) == nil
	}
}

func retryMediaConnectedEvent(events *Mailbox[CallEvent], pending *bool) {
	if *pending {
		*pending = events != nil && errors.Is(events.TrySend(MediaConnectedEvent{}), ErrMailboxFull)
	}
}

func queueMediaConnectedEvent(events *Mailbox[CallEvent], cell *stats.MediaStatsCell, pending *bool) {
	*pending = cell != nil && cell.NotifyMediaConnected()
	retryMediaConnectedEvent(events, pending)
}

func announceSendQueueKeyframe(events *Mailbox[CallEvent], requirement uint64, hasRequirement bool, announced *uint64, hasAnnounced *bool, outstanding *bool) {
	if !hasRequirement {
		*hasAnnounced = false
		return
	}
	if *hasAnnounced && *announced == requirement {
		return
	}
	*announced = requirement
	*hasAnnounced = true
	if !publishEngineEvent(events, VideoKeyframeNeededEvent{}) {
		*outstanding = true
	}
}

func retryKeyframeRequest(events *Mailbox[CallEvent], outstanding *bool, stillRequired bool) {
	if !*outstanding {
		return
	}
	if !stillRequired {
		*outstanding = false
		return
	}
	if tryPublish(events, VideoKeyframeNeededEvent{}) {
		*outstanding = false
	}
}

func fireTimer(t Timer) {
	if t.OnFire != nil {
		t.OnFire()
	}
}

func stopTimer(t *Timer) {
	if t != nil && t.Stop != nil {
		t.Stop()
	}
}

func disconnectRelayBounded(ctx context.Context, rt Runtime, transport relay.Transport) {
	timeout := rt.Sleep(RelayReconnectTimeout)
	done := make(chan struct{})
	dctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	rt.Go(func() {
		transport.Disconnect(dctx)
		close(done)
	})
	select {
	case <-done:
		stopTimer(&timeout)
		return
	default:
	}
	select {
	case <-timeout.C:
		fireTimer(timeout)
		return
	default:
	}
	select {
	case <-done:
		stopTimer(&timeout)
	case <-timeout.C:
		fireTimer(timeout)
	case <-ctx.Done():
		stopTimer(&timeout)
	}
}

func isFatalGroupUpdateError(err error) bool {
	var groupErr *EngineGroupMediaError
	if !errors.As(err, &groupErr) {
		return true
	}
	return errors.Is(groupErr.Err, ErrGroupMediaLocalParticipantRemoved)
}

type sendKeyframeGate struct {
	awaitingKeyframe bool
	raised           uint64
}

func (g *sendKeyframeGate) awaiting() bool {
	return g.awaitingKeyframe
}

func (g *sendKeyframeGate) set(awaiting bool) {
	if awaiting {
		g.raise()
	} else {
		g.awaitingKeyframe = false
	}
}

func (g *sendKeyframeGate) raise() {
	if !g.awaitingKeyframe {
		g.awaitingKeyframe = true
		if g.raised != math.MaxUint64 {
			g.raised++
		}
	}
}

func (g *sendKeyframeGate) satisfied() {
	g.awaitingKeyframe = false
}

func prepareRelayReconnect(queue *[]*sendBatch, pendingVideo *[][]byte, gate *sendKeyframeGate) {
	clear(*queue)
	*queue = (*queue)[:0]
	*pendingVideo = nil
	gate.raise()
}

func discardVideoUntilKeyframe(queue *[]*sendBatch, dropped *droppedMedia) bool {
	for {
		index := -1
		for i, batch := range *queue {
			if !batch.started && batch.kind == sendBatchVideo {
				index = i
				break
			}
		}
		if index < 0 {
			return true
		}
		if (*queue)[index].videoKeyframe {
			return false
		}
		recordDrop(dropped, removeBatch(queue, index))
	}
}

func firstBatch(queue []*sendBatch, match func(*sendBatch) bool) int {
	for i, batch := range queue {
		if match(batch) {
			return i
		}
	}
	return -1
}

func shedToCap(queue *[]*sendBatch, gate *sendKeyframeGate) droppedMedia {
	var dropped droppedMedia
	for {
		total := 0
		for _, batch := range *queue {
			total += batch.bytes
		}
		if len(*queue) <= SendQueueBatchCap && total <= SendQueueByteCap {
			break
		}
		victim := firstBatch(*queue, func(b *sendBatch) bool { return !b.started && b.kind == sendBatchVideoRetransmission })
		if victim < 0 {
			victim = firstBatch(*queue, func(b *sendBatch) bool { return !b.started && b.kind == sendBatchVideo })
		}
		if victim < 0 {
			victim = firstBatch(*queue, func(b *sendBatch) bool { return !b.started && b.kind == sendBatchMedia })
		}
		if victim < 0 {
			victim = firstBatch(*queue, func(b *sendBatch) bool { return !b.started })
		}
		if victim < 0 {
			break
		}
		batch := removeBatch(queue, victim)
		droppedVideo := batch.kind == sendBatchVideo
		recordDrop(&dropped, batch)
		if droppedVideo {
			gate.set(discardVideoUntilKeyframe(queue, &dropped))
		}
	}
	return dropped
}

func enqueueBatch(queue *[]*sendBatch, gate *sendKeyframeGate, batch *sendBatch) droppedMedia {
	if batch.kind == sendBatchVideo && gate.awaiting() {
		if !batch.videoKeyframe {
			var dropped droppedMedia
			recordDrop(&dropped, batch)
			return dropped
		}
		gate.satisfied()
	}
	*queue = append(*queue, batch)
	return shedToCap(queue, gate)
}

func queueTransmit(queue *[]*sendBatch, pendingVideo *[][]byte, gate *sendKeyframeGate, data []byte) droppedMedia {
	header, ok := media.ParseRTPHeader(data)
	if ok && header.PayloadType == media.RTPPayloadTypeVideoFEC {
		if len(*pendingVideo) != 0 {
			*pendingVideo = append(*pendingVideo, data)
			return droppedMedia{}
		}
		if n := len(*queue); n > 0 && (*queue)[n-1].repairable {
			batch := (*queue)[n-1]
			batch.bytes += len(data)
			batch.packets = append(batch.packets, data)
			return droppedMedia{}
		}
		return droppedMedia{packets: 1}
	}
	if ok && header.PayloadType == media.RTPPayloadTypeH264 {
		*pendingVideo = append(*pendingVideo, data)
		if header.Marker {
			for _, batch := range *queue {
				batch.repairable = false
			}
			packets := *pendingVideo
			*pendingVideo = nil
			return enqueueBatch(queue, gate, videoBatch(packets))
		}
		return droppedMedia{}
	}
	var dropped droppedMedia
	if len(*pendingVideo) != 0 {
		packets := *pendingVideo
		*pendingVideo = nil
		dropped = enqueueBatch(queue, gate, videoBatch(packets))
	}
	dropped.add(enqueueBatch(queue, gate, packetBatch(data)))
	return dropped
}

func popNextPacket(queue *[]*sendBatch, videoReady bool) ([]byte, sendBatchKind, bool) {
	index := firstBatch(*queue, func(b *sendBatch) bool { return b.kind == sendBatchControl })
	if index < 0 {
		index = firstBatch(*queue, func(b *sendBatch) bool { return b.kind == sendBatchMedia })
	}
	if index < 0 && videoReady {
		index = firstBatch(*queue, func(b *sendBatch) bool { return b.kind.isVideo() })
	}
	if index < 0 {
		return nil, 0, false
	}
	batch := (*queue)[index]
	batch.started = true
	if len(batch.packets) == 0 {
		removeBatch(queue, index)
		return nil, 0, false
	}
	packet := batch.packets[0]
	batch.packets[0] = nil
	batch.packets = batch.packets[1:]
	batch.bytes -= len(packet)
	if batch.bytes < 0 {
		batch.bytes = 0
	}
	if len(batch.packets) == 0 {
		removeBatch(queue, index)
	}
	return packet, batch.kind, true
}

const (
	videoPaceFactorNum    = 5
	videoPaceFactorDen    = 2
	VideoPaceFloorBPS     = 4_000_000
	videoPaceWindowMs     = 1_000
	VideoPaceBurstMicros  = 40_000
	driverTestWallclockMs = 1_700_000_000_000
)

type pacedSample struct {
	at    stats.Millis
	bytes int
}

type videoPacer struct {
	sentLog   []pacedSample
	sentBytes int
	nextUs    uint64
}

func satMulU64(a, b uint64) uint64 {
	if a != 0 && b > math.MaxUint64/a {
		return math.MaxUint64
	}
	return a * b
}

func satAddU64(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}

func satSubU64(a, b uint64) uint64 {
	if a < b {
		return 0
	}
	return a - b
}

func (p *videoPacer) ready(now stats.Millis) bool {
	return satAddU64(satMulU64(now, 1000), VideoPaceBurstMicros) >= p.nextUs
}

func (p *videoPacer) readyAt() stats.Millis {
	v := satSubU64(p.nextUs, VideoPaceBurstMicros)
	return v/1000 + boolU64(v%1000 != 0)
}

func boolU64(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

func (p *videoPacer) rateBPS() uint64 {
	measured := satMulU64(uint64(p.sentBytes), 8*1000) / videoPaceWindowMs
	return max(satMulU64(measured, videoPaceFactorNum)/videoPaceFactorDen, VideoPaceFloorBPS)
}

func (p *videoPacer) sent(now stats.Millis, bytes int) {
	for len(p.sentLog) > 0 && satSubU64(now, p.sentLog[0].at) >= videoPaceWindowMs {
		p.sentBytes -= p.sentLog[0].bytes
		if p.sentBytes < 0 {
			p.sentBytes = 0
		}
		p.sentLog = p.sentLog[1:]
	}
	p.sentLog = append(p.sentLog, pacedSample{at: now, bytes: bytes})
	p.sentBytes += bytes
	start := max(p.nextUs, satMulU64(now, 1000))
	spacing := satMulU64(uint64(bytes), 8*1_000_000) / p.rateBPS()
	p.nextUs = satAddU64(start, spacing)
}

func RunCall(ctx context.Context, rt Runtime, transport relay.Transport, relayEvents <-chan relay.TransportEvent, channels CallChannels, eng *CallEngine) MediaCloseReason {
	start := time.Now()
	wallclock := time.Now().UnixMilli()
	if wallclock < 0 {
		wallclock = 0
	}
	return runCallWithClockAndWallclock(ctx, rt, transport, relayEvents, channels, eng, func() stats.Millis {
		elapsed := time.Since(start).Milliseconds()
		if elapsed < 0 {
			return 0
		}
		return stats.Millis(elapsed)
	}, uint64(wallclock))
}

func runCallWithClock(ctx context.Context, rt Runtime, transport relay.Transport, relayEvents <-chan relay.TransportEvent, channels CallChannels, eng *CallEngine, now func() stats.Millis) MediaCloseReason {
	return runCallWithClockAndWallclock(ctx, rt, transport, relayEvents, channels, eng, now, driverTestWallclockMs)
}

type recvState uint8

const (
	recvEmpty recvState = iota
	recvGot
	recvClosed
)

func tryRecvMailbox[T any](m *Mailbox[T]) (T, recvState) {
	var zero T
	if m == nil {
		return zero, recvClosed
	}
	v, err := m.TryRecv()
	switch {
	case err == nil:
		return v, recvGot
	case errors.Is(err, ErrMailboxClosed):
		return zero, recvClosed
	default:
		return zero, recvEmpty
	}
}

func changedOf[T any](m *Mailbox[T], live bool) <-chan struct{} {
	if !live || m == nil {
		return nil
	}
	return m.Changed()
}

type driverArm uint8

const (
	armSend driverArm = iota
	armRekey
	armGroup
	armVideoCtl
	armRelay
	armMic
	armEncodedAudio
	armVideoIn
	armTimedVideoIn
	armTimer
	armPace
	armAbort
)

type armResult struct {
	arm        driverArm
	sendErr    error
	answer     PeerAnswer
	hasAnswer  bool
	group      GroupControl
	hasGroup   bool
	videoCtl   VideoControl
	ctlClosed  bool
	relayEvent relay.TransportEvent
	relayOK    bool
	pcm        []int16
	encoded    []byte
	au         []byte
	timed      VideoInput
	closed     bool
}

type callDriver struct {
	ctx         context.Context
	rt          Runtime
	transport   relay.Transport
	relayEvents <-chan relay.TransportEvent
	ch          CallChannels
	eng         *CallEngine
	now         func() stats.Millis

	micOpen          bool
	encodedAudioOpen bool
	rekeyOpen        bool
	groupCtlOpen     bool
	videoInOpen      bool
	timedVideoInOpen bool
	videoGeneration  uint64
	videoCtlOpen     bool
	drainVideoIn     bool
	resetVideoFEC    bool

	sendQueue                  []*sendBatch
	gate                       sendKeyframeGate
	sendKeyframeAnnounced      uint64
	hasSendKeyframeAnnounced   bool
	undeliveredKeyframeRequest bool
	undeliveredMediaConnected  bool
	sending                    inFlightSend
	timer                      *Timer
	timerFired                 bool
	armedDeadline              stats.Millis
	hasArmedDeadline           bool
	pacer                      videoPacer
	paceTimer                  *Timer
	paceFired                  bool
	armedPace                  stats.Millis
	hasArmedPace               bool
	closeReason                MediaCloseReason
	publishedStats             stats.MediaStats
	pendingRelay               *relay.TransportEvent
	pendingRelayClosed         bool
	pendingSend                bool
	pendingSendErr             error
	onIdle                     func()
}

func runCallWithClockAndWallclock(ctx context.Context, rt Runtime, transport relay.Transport, relayEvents <-chan relay.TransportEvent, channels CallChannels, eng *CallEngine, now func() stats.Millis, wallclockMs uint64) MediaCloseReason {
	return runCallObserved(ctx, rt, transport, relayEvents, channels, eng, now, wallclockMs, nil)
}

func runCallObserved(ctx context.Context, rt Runtime, transport relay.Transport, relayEvents <-chan relay.TransportEvent, channels CallChannels, eng *CallEngine, now func() stats.Millis, wallclockMs uint64, onIdle func()) MediaCloseReason {
	if ctx == nil {
		ctx = context.Background()
	}
	if rt == nil {
		rt = GoRuntime{}
	}
	d := &callDriver{
		ctx:              ctx,
		rt:               rt,
		transport:        transport,
		relayEvents:      relayEvents,
		ch:               channels,
		eng:              eng,
		now:              now,
		micOpen:          true,
		encodedAudioOpen: true,
		rekeyOpen:        true,
		groupCtlOpen:     true,
		videoInOpen:      true,
		timedVideoInOpen: true,
		videoCtlOpen:     true,
		closeReason:      LocalClose(),
		onIdle:           onIdle,
	}
	return d.run(wallclockMs)
}

func (d *callDriver) fireOverdue() {
	now := d.now()
	if at, ok := d.eng.PollTimeout(); ok && at != stats.Never && now >= at {
		d.eng.HandleInput(now, TimeoutInput{})
	}
}

func (d *callDriver) handleTransmitDrop(dropped droppedMedia) {
	if dropped.videoAccessUnits != 0 {
		d.resetVideoFEC = true
	}
	sendOutboundDropped(d.ch.Events, dropped)
}

func (d *callDriver) drainOutputs() (*netip.AddrPort, uint32, uint32) {
	var pendingVideo [][]byte
	var reconnectTo *netip.AddrPort
	var sinkDropped, videoSinkDropped uint32
	defer func() {
		if d.resetVideoFEC {
			d.resetVideoFEC = false
			d.eng.ResetVideoFEC()
			packets := discardQueuedFEC(&d.sendQueue, &pendingVideo)
			if packets != 0 {
				tryPublish(d.ch.Events, OutboundMediaDroppedEvent{Packets: packets})
			}
		}
	}()
	for {
		switch output := d.eng.PollOutput().(type) {
		case TransmitOutput:
			d.handleTransmitDrop(queueTransmit(&d.sendQueue, &pendingVideo, &d.gate, output.Packet))
		case RetransmitVideoOutput:
			d.handleTransmitDrop(enqueueBatch(&d.sendQueue, &d.gate, retransmitVideoBatch(output.Packet)))
		case PlayoutOutput:
			if d.ch.Speaker == nil || d.ch.Speaker.TrySend(output.PCM) != nil {
				sinkDropped = satAddU32(sinkDropped, 1)
			}
		case EncodedAudioOutput:
			if d.ch.EncodedAudioOut == nil || d.ch.EncodedAudioOut.TrySend(output.Frame) != nil {
				sinkDropped = satAddU32(sinkDropped, 1)
			}
		case VideoPlayoutOutput:
			if d.ch.VideoOut != nil && errors.Is(d.ch.VideoOut.TrySend(output.Frame), ErrMailboxFull) {
				videoSinkDropped = satAddU32(videoSinkDropped, 1)
			}
		case EventOutput:
			if _, ok := output.Event.(MediaConnectedEvent); ok {
				queueMediaConnectedEvent(d.ch.Events, d.ch.MediaStats, &d.undeliveredMediaConnected)
				continue
			}
			_, keyframeRequest := output.Event.(VideoKeyframeNeededEvent)
			delivered := publishEngineEvent(d.ch.Events, output.Event)
			if keyframeRequest {
				d.undeliveredKeyframeRequest = !delivered
			}
		case ReconnectRelayOutput:
			prepareRelayReconnect(&d.sendQueue, &pendingVideo, &d.gate)
			d.resetVideoFEC = true
			addr := output.Addr
			reconnectTo = &addr
		case TimeoutOutput:
			if len(pendingVideo) != 0 {
				packets := pendingVideo
				pendingVideo = nil
				d.handleTransmitDrop(enqueueBatch(&d.sendQueue, &d.gate, videoBatch(packets)))
			}
			return reconnectTo, sinkDropped, videoSinkDropped
		default:
			return reconnectTo, sinkDropped, videoSinkDropped
		}
	}
}

type reconnectResult struct {
	transport relay.Transport
	events    <-chan relay.TransportEvent
	err       error
}

func (d *callDriver) reconnect(endpoint netip.AddrPort) bool {
	d.sending.reset()
	d.clearPendingSend()
	current := d.transport
	timeout := d.rt.Sleep(RelayReconnectTimeout)
	results := make(chan reconnectResult, 1)
	rctx, cancel := context.WithCancel(d.ctx)
	d.rt.Go(func() {
		replacement, events, err := current.Reconnect(rctx, endpoint)
		results <- reconnectResult{transport: replacement, events: events, err: err}
	})
	var result reconnectResult
	timedOut := false
	aborted := false
	select {
	case result = <-results:
	default:
		select {
		case <-timeout.C:
			fireTimer(timeout)
			timedOut = true
		default:
			select {
			case result = <-results:
			case <-timeout.C:
				fireTimer(timeout)
				timedOut = true
			case <-d.ctx.Done():
				aborted = true
			}
		}
	}
	if timedOut || aborted {
		cancel()
		go func() {
			late := <-results
			if late.err == nil && late.transport != nil {
				late.transport.Disconnect(context.WithoutCancel(d.ctx))
			}
		}()
		if timedOut {
			publishEngineEvent(d.ch.Events, RelayReconnectTimedOutEvent{})
			d.closeReason = RelayDisconnectedClose()
		}
		return false
	}
	stopTimer(&timeout)
	cancel()
	if result.err != nil || result.transport == nil {
		d.closeReason = RelayDisconnectedClose()
		return false
	}
	retired := d.transport
	d.transport = result.transport
	d.relayEvents = result.events
	d.pendingRelay = nil
	d.pendingRelayClosed = false
	disconnectRelayBounded(d.ctx, d.rt, retired)
	d.eng.RelayReconnected(d.now())
	d.dropTimer()
	d.hasArmedDeadline = false
	return true
}

func (d *callDriver) dropTimer() {
	stopTimer(d.timer)
	d.timer = nil
	d.timerFired = false
}

func (d *callDriver) dropPaceTimer() {
	stopTimer(d.paceTimer)
	d.paceTimer = nil
	d.paceFired = false
}

func (d *callDriver) clearPendingSend() {
	d.pendingSend = false
	d.pendingSendErr = nil
}

func (d *callDriver) startSend(data []byte, kind sendBatchKind) {
	transport := d.transport
	done := make(chan error, 1)
	sctx, cancel := context.WithCancel(d.ctx)
	d.sending = inFlightSend{done: done, cancel: cancel, kind: kind, hasKind: true}
	if isVideoFEC(data) {
		d.sending.fecBytes = len(data)
	}
	d.rt.Go(func() {
		done <- transport.Send(sctx, data)
	})
}

func sleepFor(at, now stats.Millis) time.Duration {
	ms := satSubU64(at, now)
	if ms > uint64(math.MaxInt64/int64(time.Millisecond)) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(ms) * time.Millisecond
}

func (d *callDriver) armTimers(now stats.Millis) {
	paceDue, hasPaceDue := stats.Millis(0), false
	if d.sending.terminated() {
		for _, batch := range d.sendQueue {
			if batch.kind.isVideo() {
				paceDue, hasPaceDue = d.pacer.readyAt(), true
				break
			}
		}
	}
	if hasPaceDue != d.hasArmedPace || paceDue != d.armedPace || (hasPaceDue && d.paceTimer == nil) {
		d.dropPaceTimer()
		if hasPaceDue {
			t := d.rt.Sleep(sleepFor(paceDue, d.now()))
			d.paceTimer = &t
		}
		d.armedPace, d.hasArmedPace = paceDue, hasPaceDue
	}
	deadline, hasDeadline := d.eng.PollTimeout()
	if deadline == stats.Never {
		hasDeadline = false
	}
	if !hasDeadline {
		deadline = 0
	}
	if hasDeadline != d.hasArmedDeadline || deadline != d.armedDeadline || (hasDeadline && d.timer == nil) {
		d.dropTimer()
		if hasDeadline {
			t := d.rt.Sleep(sleepFor(deadline, d.now()))
			d.timer = &t
		}
		d.armedDeadline, d.hasArmedDeadline = deadline, hasDeadline
	}
}

func (d *callDriver) rekeyLive() bool {
	return d.rekeyOpen && d.ch.Rekey != nil
}

func (d *callDriver) groupLive() bool {
	return d.groupCtlOpen && d.ch.GroupCtl != nil
}

func (d *callDriver) timedVideoLive() bool {
	return d.timedVideoInOpen && d.ch.TimedVideoIn != nil
}

func (d *callDriver) tryArms() (armResult, bool) {
	if !d.sending.terminated() {
		if d.pendingSend {
			err := d.pendingSendErr
			d.clearPendingSend()
			return armResult{arm: armSend, sendErr: err}, true
		}
		select {
		case err := <-d.sending.done:
			return armResult{arm: armSend, sendErr: err}, true
		default:
		}
	}
	if d.rekeyLive() {
		v, state := tryRecvMailbox(d.ch.Rekey)
		switch state {
		case recvGot:
			return armResult{arm: armRekey, answer: v, hasAnswer: true}, true
		case recvClosed:
			return armResult{arm: armRekey}, true
		}
	}
	if d.groupLive() {
		v, state := tryRecvMailbox(d.ch.GroupCtl)
		switch state {
		case recvGot:
			return armResult{arm: armGroup, group: v, hasGroup: true}, true
		case recvClosed:
			return armResult{arm: armGroup}, true
		}
	}
	if d.videoCtlOpen {
		if d.ch.VideoCtl == nil {
			return armResult{arm: armVideoCtl, ctlClosed: true}, true
		}
		ctl, err := d.ch.VideoCtl.TryRecv()
		if err == nil {
			return armResult{arm: armVideoCtl, videoCtl: ctl}, true
		}
		if errors.Is(err, ErrMailboxClosed) {
			return armResult{arm: armVideoCtl, ctlClosed: true}, true
		}
	}
	if d.pendingRelay != nil {
		ev := *d.pendingRelay
		d.pendingRelay = nil
		return armResult{arm: armRelay, relayEvent: ev, relayOK: true}, true
	}
	if d.pendingRelayClosed {
		d.pendingRelayClosed = false
		return armResult{arm: armRelay}, true
	}
	if d.relayEvents == nil {
		return armResult{arm: armRelay}, true
	}
	select {
	case ev, ok := <-d.relayEvents:
		return armResult{arm: armRelay, relayEvent: ev, relayOK: ok}, true
	default:
	}
	if d.micOpen {
		v, state := tryRecvMailbox(d.ch.Mic)
		switch state {
		case recvGot:
			return armResult{arm: armMic, pcm: v}, true
		case recvClosed:
			return armResult{arm: armMic, closed: true}, true
		}
	}
	if d.encodedAudioOpen {
		v, state := tryRecvMailbox(d.ch.EncodedAudioIn)
		switch state {
		case recvGot:
			return armResult{arm: armEncodedAudio, encoded: v}, true
		case recvClosed:
			return armResult{arm: armEncodedAudio, closed: true}, true
		}
	}
	if d.videoInOpen {
		v, state := tryRecvMailbox(d.ch.VideoIn)
		switch state {
		case recvGot:
			return armResult{arm: armVideoIn, au: v}, true
		case recvClosed:
			return armResult{arm: armVideoIn, closed: true}, true
		}
	}
	if d.timedVideoLive() {
		v, state := tryRecvMailbox(d.ch.TimedVideoIn)
		switch state {
		case recvGot:
			return armResult{arm: armTimedVideoIn, timed: v}, true
		case recvClosed:
			return armResult{arm: armTimedVideoIn, closed: true}, true
		}
	}
	if d.timer != nil {
		if d.timerFired {
			return armResult{arm: armTimer}, true
		}
		select {
		case <-d.timer.C:
			return armResult{arm: armTimer}, true
		default:
		}
	}
	if d.paceTimer != nil {
		if d.paceFired {
			return armResult{arm: armPace}, true
		}
		select {
		case <-d.paceTimer.C:
			return armResult{arm: armPace}, true
		default:
		}
	}
	return armResult{}, false
}

func (d *callDriver) wait() armResult {
	for {
		rekeyChanged := changedOf(d.ch.Rekey, d.rekeyLive())
		groupChanged := changedOf(d.ch.GroupCtl, d.groupLive())
		var ctlState, ctlOrientation <-chan struct{}
		if d.videoCtlOpen && d.ch.VideoCtl != nil {
			ctlState, ctlOrientation = d.ch.VideoCtl.Changed()
		}
		micChanged := changedOf(d.ch.Mic, d.micOpen)
		encodedChanged := changedOf(d.ch.EncodedAudioIn, d.encodedAudioOpen)
		videoChanged := changedOf(d.ch.VideoIn, d.videoInOpen)
		timedChanged := changedOf(d.ch.TimedVideoIn, d.timedVideoLive())
		if result, ok := d.tryArms(); ok {
			return result
		}
		if d.onIdle != nil {
			d.onIdle()
		}
		var sendDone chan error
		if !d.sending.terminated() {
			sendDone = d.sending.done
		}
		var timerC, paceC <-chan time.Time
		if d.timer != nil {
			timerC = d.timer.C
		}
		if d.paceTimer != nil {
			paceC = d.paceTimer.C
		}
		select {
		case <-d.ctx.Done():
			return armResult{arm: armAbort}
		case err := <-sendDone:
			d.pendingSend = true
			d.pendingSendErr = err
		case ev, ok := <-d.relayEvents:
			if ok {
				d.pendingRelay = &ev
			} else {
				d.pendingRelayClosed = true
			}
		case <-timerC:
			d.timerFired = true
		case <-paceC:
			d.paceFired = true
		case <-rekeyChanged:
		case <-groupChanged:
		case <-ctlState:
		case <-ctlOrientation:
		case <-micChanged:
		case <-encodedChanged:
		case <-videoChanged:
		case <-timedChanged:
		}
	}
}

func (d *callDriver) handleRekey(result armResult) bool {
	d.rekeyOpen = false
	if !result.hasAnswer {
		return true
	}
	answer := result.answer
	if answer.AudioCodec != nil {
		before, hadBefore := d.eng.ActiveAudioFormat()
		if err := d.eng.SwitchAudioCodec(*answer.AudioCodec, MediaCodecDecisionNegotiated); err == nil {
			after, hasAfter := d.eng.ActiveAudioFormat()
			if hadBefore != hasAfter || before != after {
				dropped := purgeQueued(&d.sendQueue, &[][]byte{}, &d.gate, func(batch *sendBatch) bool {
					return !batch.started && batch.kind == sendBatchMedia
				})
				sendOutboundDropped(d.ch.Events, dropped)
			}
		}
	}
	return d.eng.AcceptPeerAnswer(d.now(), answer.AnsweringLID)
}

func (d *callDriver) handleGroup(result armResult) bool {
	if !result.hasGroup || result.group == nil {
		d.groupCtlOpen = false
		d.fireOverdue()
		return true
	}
	var pendingVideo [][]byte
	switch normalized := NormalizeGroupControl(result.group).(type) {
	case NormalizedGroupUpdate:
		update := normalized.Update
		if update == nil {
			tryPublish(d.ch.Events, GroupControlRejectedEvent{Control: MediaGroupControlUpdate})
			if normalized.PairedEpoch != nil {
				normalized.PairedEpoch.Scrub()
				tryPublish(d.ch.Events, GroupControlRejectedEvent{Control: MediaGroupControlEpoch})
			}
			break
		}
		previousTx, previousOK := d.eng.GroupEpochTransaction()
		accepted := true
		roster, err := d.eng.ApplyGroupUpdate(d.now(), update)
		switch {
		case err != nil:
			if isFatalGroupUpdateError(err) {
				if normalized.PairedEpoch != nil {
					normalized.PairedEpoch.Scrub()
				}
				return false
			}
			tryPublish(d.ch.Events, GroupControlRejectedEvent{Control: MediaGroupControlUpdate})
			accepted = false
		case roster == GroupRosterApplied:
			currentTx, currentOK := d.eng.GroupEpochTransaction()
			epochAdvanced := update.RekeyRequested || currentTx != previousTx || currentOK != previousOK
			audioOnly := update.Media == "audio"
			dropped := purgeGroupTransitionMedia(&d.sendQueue, &pendingVideo, &d.gate, epochAdvanced, audioOnly)
			dropped.add(cancelInFlightGroupMedia(&d.sending, epochAdvanced, audioOnly))
			if !d.sending.hasKind {
				d.clearPendingSend()
			}
			if dropped.videoAccessUnits != 0 {
				d.resetVideoFEC = true
			}
			sendOutboundDropped(d.ch.Events, dropped)
		}
		if accepted && normalized.PairedEpoch != nil {
			d.applyEpoch(normalized.PairedEpoch, &pendingVideo)
		} else if normalized.PairedEpoch != nil {
			normalized.PairedEpoch.Scrub()
			tryPublish(d.ch.Events, GroupControlRejectedEvent{Control: MediaGroupControlEpoch})
		}
	case NormalizedGroupRawEpoch:
		d.applyEpoch(normalized.Epoch, &pendingVideo)
	case NormalizedGroupReaction:
		if d.eng.SendGroupReaction(d.now(), normalized.Emoji) != nil {
			tryPublish(d.ch.Events, GroupControlRejectedEvent{Control: MediaGroupControlReaction})
		}
	default:
		d.groupCtlOpen = false
	}
	d.fireOverdue()
	return true
}

func (d *callDriver) applyEpoch(epoch *GroupRawEpoch, pendingVideo *[][]byte) {
	applyGroupEpochControl(d.eng, epoch, &d.sendQueue, pendingVideo, &d.gate, &d.sending, d.ch.Events)
	if !d.sending.hasKind {
		d.clearPendingSend()
	}
}

func (d *callDriver) purgeVideoOnDisable() {
	d.resetVideoFEC = true
	sendOutboundDropped(d.ch.Events, purgeUnstartedVideo(&d.sendQueue, &d.gate))
}

func (d *callDriver) handleVideoCtl(result armResult) {
	if result.ctlClosed {
		d.videoCtlOpen = false
		d.fireOverdue()
		return
	}
	ctl := result.videoCtl
	switch ctl.Kind {
	case VideoControlSetInputGeneration:
		d.videoGeneration = ctl.Generation
	case VideoControlSetTimestampStride:
		d.eng.SetVideoTimestampStride(ctl.Stride)
	case VideoControlSetFEC:
		d.eng.SetVideoFEC(ctl.FEC)
	case VideoControlEnable:
		d.eng.EnableVideo()
	case VideoControlEnableAwaitingAccept:
		d.eng.EnableVideoGated()
	case VideoControlDisable:
		d.eng.DisableVideo()
		d.purgeVideoOnDisable()
		d.drainVideoIn = true
	case VideoControlDisableOutbound:
		d.eng.GateVideoOutbound()
		d.purgeVideoOnDisable()
		d.drainVideoIn = true
	case VideoControlDisableKeepLegacy:
		d.eng.DisableVideo()
		d.purgeVideoOnDisable()
		d.drainVideoIn = false
	case VideoControlRequireKeyframe:
		d.eng.RequireVideoKeyframe()
	case VideoControlRequestPeerKeyframe:
		d.eng.RequestPeerKeyframe(d.now(), ctl.Urgency)
	case VideoControlSetOrientation:
		d.eng.SetPeerVideoOrientation(ctl.Orientation)
	case VideoControlSetParticipantOrientation:
		d.eng.SetParticipantVideoOrientation(ctl.Participant, ctl.Orientation)
	}
	d.fireOverdue()
}

func (d *callDriver) handleRelay(result armResult) bool {
	if !result.relayOK {
		d.closeReason = RelayDisconnectedClose()
		return false
	}
	ev := result.relayEvent
	switch ev.Kind {
	case relay.EventPacketReceived:
		wasAllocated := d.eng.IsAllocated()
		d.eng.HandleInput(d.now(), RelayPacketInput{Packet: ev.Packet})
		if !wasAllocated && d.eng.IsAllocated() && !d.eng.IsGroup() {
			d.drainVideoIn = true
		}
		d.fireOverdue()
	case relay.EventInboundDropped:
		d.eng.NoteInboundDropped(ev.Dropped)
		d.fireOverdue()
	case relay.EventConnected:
	default:
		d.closeReason = RelayDisconnectedClose()
		return false
	}
	return true
}

func (d *callDriver) handleArm(result armResult) bool {
	switch result.arm {
	case armAbort:
		return false
	case armSend:
		fecBytes := d.sending.fecBytes
		if d.sending.cancel != nil {
			d.sending.cancel()
		}
		d.sending = inFlightSend{}
		if result.sendErr != nil {
			d.closeReason = SendFailedClose(result.sendErr.Error())
			return false
		}
		if fecBytes != 0 {
			d.eng.NoteVideoFECSent(fecBytes)
		}
	case armRekey:
		return d.handleRekey(result)
	case armGroup:
		return d.handleGroup(result)
	case armVideoCtl:
		d.handleVideoCtl(result)
	case armRelay:
		return d.handleRelay(result)
	case armMic:
		if result.closed {
			d.micOpen = false
			break
		}
		d.eng.HandleInput(d.now(), MicFrameInput{PCM: result.pcm})
		d.fireOverdue()
	case armEncodedAudio:
		if result.closed {
			d.encodedAudioOpen = false
			break
		}
		d.eng.HandleInput(d.now(), EncodedAudioInput{Payload: result.encoded})
		d.fireOverdue()
	case armVideoIn:
		if result.closed {
			d.videoInOpen = false
			break
		}
		d.eng.HandleInput(d.now(), VideoFrameInput{AccessUnit: result.au})
		d.fireOverdue()
	case armTimedVideoIn:
		if result.closed {
			d.timedVideoInOpen = false
			break
		}
		frame := result.timed
		if frame.Generation == d.videoGeneration {
			now := d.now()
			var captured stats.Millis
			hasCaptured := !frame.CapturedAt.IsZero()
			if hasCaptured {
				elapsed := time.Since(frame.CapturedAt).Milliseconds()
				if elapsed < 0 {
					elapsed = 0
				}
				captured = satSubU64(now, uint64(elapsed))
			}
			d.eng.HandleCapturedVideoFrameAt(now, frame.Data, frame.Timestamp, captured, hasCaptured)
		}
		d.fireOverdue()
	case armTimer:
		timer := d.timer
		d.timer = nil
		d.timerFired = false
		if timer != nil {
			fireTimer(*timer)
		}
		d.eng.HandleInput(d.now(), TimeoutInput{})
	case armPace:
		timer := d.paceTimer
		d.paceTimer = nil
		d.paceFired = false
		if timer != nil {
			fireTimer(*timer)
		}
	}
	return true
}

func drainMailbox[T any](m *Mailbox[T]) {
	if m == nil {
		return
	}
	for n := m.Len(); n > 0; n-- {
		if _, err := m.TryRecv(); err != nil {
			return
		}
	}
}

func (d *callDriver) run(wallclockMs uint64) MediaCloseReason {
	d.eng.Start(d.now(), wallclockMs)
	for {
		current := d.eng.MediaStats()
		if current != d.publishedStats {
			if d.ch.MediaStats != nil {
				d.ch.MediaStats.Publish(current)
			}
			d.publishedStats = current
		}
		reconnectTo, sinkDropped, videoSinkDropped := d.drainOutputs()
		if sinkDropped != 0 {
			d.eng.NoteAudioSinkDropped(sinkDropped)
		}
		if videoSinkDropped != 0 {
			d.eng.NoteVideoSinkDropped(videoSinkDropped)
			d.eng.RequestPeerKeyframe(d.now(), MediaKeyframeCoalesced)
		}
		needsKeyframe := d.gate.awaiting() && d.eng.VideoSendActive()
		announceSendQueueKeyframe(d.ch.Events, d.gate.raised, needsKeyframe, &d.sendKeyframeAnnounced, &d.hasSendKeyframeAnnounced, &d.undeliveredKeyframeRequest)
		retryKeyframeRequest(d.ch.Events, &d.undeliveredKeyframeRequest, d.eng.VideoKeyframeRequired() || needsKeyframe)
		if d.eng.IsTerminated() {
			break
		}
		retryMediaConnectedEvent(d.ch.Events, &d.undeliveredMediaConnected)
		if reconnectTo != nil && !d.reconnect(*reconnectTo) {
			break
		}
		now := d.now()
		if d.sending.terminated() {
			if data, kind, ok := popNextPacket(&d.sendQueue, d.pacer.ready(now)); ok {
				if kind.isVideo() {
					d.pacer.sent(now, len(data))
				}
				if kind == sendBatchVideo {
					data = d.eng.PrepareVideoDeparture(now, data)
				}
				d.startSend(data, kind)
			}
		}
		d.armTimers(now)
		result := d.wait()
		if !d.handleArm(result) {
			break
		}
		if d.drainVideoIn {
			d.drainVideoIn = false
			drainMailbox(d.ch.VideoIn)
			drainMailbox(d.ch.TimedVideoIn)
		}
	}
	if d.ch.MediaStats != nil {
		d.ch.MediaStats.Publish(d.eng.MediaStats())
	}
	d.dropTimer()
	d.dropPaceTimer()
	d.sending.reset()
	if d.transport != nil {
		d.transport.Disconnect(context.WithoutCancel(d.ctx))
	}
	return d.closeReason
}
