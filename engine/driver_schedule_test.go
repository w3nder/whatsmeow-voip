package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/srtp"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/stun"
)

type stampedPacket struct {
	at     uint64
	packet []byte
}

type timedRelay struct {
	relay.NoReconnect
	clock  *atomic.Uint64
	events *testRelay
	mu     sync.Mutex
	sent   []stampedPacket
	nack   []byte
}

func (r *timedRelay) Send(_ context.Context, packet []byte) error {
	if success, ok := allocateSuccessFor(packet); ok {
		r.events.packet(success)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, stampedPacket{r.clock.Load(), packet})
	if isH264(packet) && r.nack != nil {
		r.events.packet(r.nack)
		r.nack = nil
	}
	return nil
}

func (r *timedRelay) Disconnect(context.Context) {}

func (r *timedRelay) snapshot() []stampedPacket {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]stampedPacket(nil), r.sent...)
}

func nackFor(t *testing.T, cfg CallConfig, mediaSSRC uint32, sequence uint16, blp uint16) []byte {
	t.Helper()
	peerSSRC := uint32(0x12345678)
	nack := []byte{0x91, media.RTCPPTRTPFB, 0, 3}
	nack = binary.BigEndian.AppendUint32(nack, peerSSRC)
	nack = binary.BigEndian.AppendUint32(nack, mediaSSRC)
	nack = binary.BigEndian.AppendUint16(nack, sequence)
	nack = binary.BigEndian.AppendUint16(nack, blp)
	keys, ok := srtp.DeriveSRTCPKeys(cfg.CallKey, cfg.PeerLID)
	if !ok {
		t.Fatal("srtcp keys")
	}
	return srtp.ProtectSRTCP(&keys, peerSSRC, 1, nack)
}

func payloadTypeOf(packet []byte) (uint8, bool) {
	header, ok := media.ParseRTPHeader(packet)
	return header.PayloadType, ok
}

func TestPacingDeadlinesWakeTheIdleDriverAndPaceRetransmissions(t *testing.T) {
	cfg := driverConfig()
	cfg.EnableVideo = true
	videoSSRC := stun.DeriveVideoParticipantSSRC(cfg.CallID, stun.FormatE2ESRTPParticipantID(cfg.SelfLID))
	rt := newManualRuntime()
	r := newTestRelay()
	transport := &timedRelay{clock: &rt.clock, events: r, nack: nackFor(t, cfg, videoSSRC, 1, 0)}
	channels := testChannels(NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[CallEvent]())
	videoIn := NewUnboundedMailbox[[]byte]()
	channels.VideoIn = videoIn
	const fragments = 32
	au := append([]byte{0, 0, 0, 1, 0x65}, bytesRepeat(0x55, 30_000)...)
	drive := startObservedDrive(rt, transport, r.ch, channels, driverEngine(t, cfg), func() stats.Millis { return rt.clock.Load() })
	drive.waitIdle(t)
	videoIn.TrySend(au)
	drive.proceed()
	countVideo := func() int {
		n := 0
		for _, sent := range transport.snapshot() {
			if isH264(sent.packet) {
				n++
			}
		}
		return n
	}
	for i := 0; i < 100; i++ {
		drive.waitIdle(t)
		if countVideo() == fragments+1 {
			break
		}
		at, ok := rt.minDeadline()
		if !ok {
			t.Fatal("driver armed a deadline")
		}
		if at <= rt.clock.Load() {
			t.Fatal("no busy timer loop")
		}
		rt.advance(at)
		drive.proceed()
	}
	var video, paced []stampedPacket
	for _, sent := range transport.snapshot() {
		pt, ok := payloadTypeOf(sent.packet)
		if ok && pt == media.RTPPayloadTypeH264 {
			video = append(video, sent)
		}
		if ok && (pt == media.RTPPayloadTypeH264 || pt == media.RTPPayloadTypeVideoFEC) {
			paced = append(paced, sent)
		}
	}
	if len(video) != fragments+1 {
		t.Fatalf("every new fragment and one retransmission: %d", len(video))
	}
	if !bytes.Equal(video[1].packet, video[fragments].packet) {
		t.Fatal("retransmit the original protected fragment")
	}
	if len(paced) != fragments+1+4 {
		t.Fatalf("paced %d", len(paced))
	}
	for group := 0; group < 4; group++ {
		header, _ := media.ParseRTPHeader(paced[18*(group/2)+16+group%2].packet)
		if header.PayloadType != media.RTPPayloadTypeVideoFEC || header.SequenceNumber != uint16(group+1) {
			t.Fatalf("fec group %d: %+v", group, header)
		}
	}
	var nextUs uint64
	for _, sent := range paced {
		v := satSubU64(nextUs, 40_000)
		expected := v/1000 + boolU64(v%1000 != 0)
		if sent.at != expected {
			t.Fatalf("dispatched at %d, expected %d", sent.at, expected)
		}
		nextUs = max(nextUs, sent.at*1000) + uint64(len(sent.packet))*2
	}
	if video[len(video)-1].at == 0 {
		t.Fatal("the pacer held the fragments past the burst")
	}
	r.close()
	drive.proceed()
	drive.finish(t)
	if rt.pending() != 0 {
		t.Fatal("cancel timers on exit")
	}
}

func TestPacedVideoCarriesCaptureToDepartureOffset(t *testing.T) {
	r := newTestRelay()
	rt := newManualRuntime()
	transport := &recordingRelayTransport{answers: r}
	cfg := driverConfig()
	receiver := peerVideoPipe(t, cfg)
	timed := NewUnboundedMailbox[VideoInput]()
	ctlTx, ctlRx := NewVideoControlChannel()
	ctlTx.Send(SimpleVideoControl(VideoControlDisableKeepLegacy))
	ctlTx.Send(SetInputGenerationControl(1))
	ctlTx.Send(SimpleVideoControl(VideoControlEnable))
	eng := driverEngine(t, cfg)
	eng.SetVideoFEC(media.DisabledVideoFECConfig())
	channels := CallChannels{
		Mic:             NewUnboundedMailbox[[]int16](),
		Speaker:         NewUnboundedMailbox[[]int16](),
		EncodedAudioIn:  NewUnboundedMailbox[[]byte](),
		EncodedAudioOut: NewUnboundedMailbox[EncodedAudioFrame](),
		Events:          NewUnboundedMailbox[CallEvent](),
		VideoIn:         NewUnboundedMailbox[[]byte](),
		TimedVideoIn:    timed,
		VideoOut:        NewUnboundedMailbox[h264.VideoFrame](),
		VideoCtl:        ctlRx,
		MediaStats:      &stats.MediaStatsCell{},
	}
	drive := startObservedDrive(rt, transport, r.ch, channels, eng, func() stats.Millis { return rt.clock.Load() })
	drive.waitIdle(t)
	timed.TrySend(VideoInput{Data: makeAU(300_000), Timestamp: 9000, Generation: 1, CapturedAt: time.Now()})
	timed.TrySend(VideoInput{Data: makeAU(3000), Timestamp: 18000, Generation: 1})
	markers := func() int {
		n := 0
		for _, packet := range transport.snapshot() {
			if header, ok := media.ParseRTPHeader(packet); ok && header.PayloadType == media.RTPPayloadTypeH264 && header.Marker {
				n++
			}
		}
		return n
	}
	step := func() {
		at, ok := rt.minDeadline()
		if !ok {
			t.Fatal("driver armed a deadline")
		}
		rt.advance(at)
	}
	drive.proceed()
	for i := 0; i < 10_000; i++ {
		drive.waitIdle(t)
		if markers() == 2 {
			break
		}
		step()
		drive.proceed()
	}
	var original []byte
	sent := transport.snapshot()
	for i := len(sent) - 1; i >= 0; i-- {
		if header, ok := media.ParseRTPHeader(sent[i]); ok && header.PayloadType == media.RTPPayloadTypeH264 && header.Timestamp == 9000 {
			original = sent[i]
			break
		}
	}
	header, _ := media.ParseRTPHeader(original)
	if header.VideoExtension.ShortOffset < 300 {
		t.Fatalf("offset %d", header.VideoExtension.ShortOffset)
	}
	r.packet(nackFor(t, cfg, header.SSRC, header.SequenceNumber, 0))
	copies := func() [][]byte {
		var out [][]byte
		for _, packet := range transport.snapshot() {
			if h, ok := media.ParseRTPHeader(packet); ok && h.SSRC == header.SSRC && h.SequenceNumber == header.SequenceNumber {
				out = append(out, packet)
			}
		}
		return out
	}
	drive.proceed()
	for i := 0; i < 100; i++ {
		drive.waitIdle(t)
		if len(copies()) == 2 {
			break
		}
		step()
		drive.proceed()
	}
	retransmissions := copies()
	if len(retransmissions) != 2 || !bytes.Equal(retransmissions[1], original) {
		t.Fatalf("NACK retransmits the paced packet: %d", len(retransmissions))
	}
	r.close()
	drive.proceed()
	drive.finish(t)
	sent = transport.snapshot()
	offsetsAt := func(timestamp uint32) []int16 {
		var out []int16
		for _, packet := range sent {
			if h, ok := media.ParseRTPHeader(packet); ok && h.PayloadType == media.RTPPayloadTypeH264 && h.Timestamp == timestamp {
				out = append(out, h.VideoExtension.ShortOffset)
			}
		}
		return out
	}
	captured := offsetsAt(9000)
	if len(captured) <= 40 {
		t.Fatalf("the keyframe spans many packets: %d", len(captured))
	}
	for i := 1; i < len(captured); i++ {
		if captured[i-1] > captured[i] {
			t.Fatalf("offsets only grow: %v", captured)
		}
	}
	first, last := captured[0], captured[len(captured)-1]
	if first >= 50 || last-first < 300 {
		t.Fatalf("offsets %d..%d", first, last)
	}
	uncaptured := offsetsAt(18000)
	if len(uncaptured) == 0 {
		t.Fatal("uncaptured frame")
	}
	for _, offset := range uncaptured {
		if offset != 0 {
			t.Fatal("a frame without a capture time keeps a zero offset")
		}
	}
	seen := map[[2]uint32]bool{}
	for _, packet := range sent {
		h, ok := media.ParseRTPHeader(packet)
		if !ok || h.PayloadType != media.RTPPayloadTypeH264 {
			continue
		}
		key := [2]uint32{h.SSRC, uint32(h.SequenceNumber)}
		if seen[key] {
			continue
		}
		seen[key] = true
		if _, _, err := receiver.unprotectWithoutPicture(packet); err != nil {
			t.Fatalf("a restamped packet must still authenticate: %v", err)
		}
	}
}

type scheduleRelay struct {
	relay.NoReconnect
	clock     *atomic.Uint64
	events    *testRelay
	mu        sync.Mutex
	sent      []stampedPacket
	allocates atomic.Int64
}

func (r *scheduleRelay) Send(_ context.Context, data []byte) error {
	r.mu.Lock()
	r.sent = append(r.sent, stampedPacket{r.clock.Load(), data})
	r.mu.Unlock()
	success, isAllocate := allocateSuccessFor(data)
	if !isAllocate || r.allocates.Add(1) != 1 {
		return nil
	}
	r.events.packet(success)
	var id [12]byte
	for i := range id {
		id[i] = 7
	}
	r.events.packet(stun.EncodeRequest(stun.MsgBindingRequest, id, nil, nil, false))
	return nil
}

func (r *scheduleRelay) Disconnect(context.Context) {}

func (r *scheduleRelay) snapshot() []stampedPacket {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]stampedPacket(nil), r.sent...)
}

var errOneReconnect = errors.New("one reconnect only")

func packetKind(packet []byte) string {
	switch media.ClassifyRelayPacket(packet) {
	case media.RelayPacketRTCP:
		return "rtcp"
	case media.RelayPacketRTP:
		return "rtp"
	}
	kind, _ := stun.MessageType(packet)
	switch kind {
	case stun.MsgAllocateRequest:
		return "allocate"
	case stun.MsgBindingSuccess:
		return "binding-success"
	default:
		return "keepalive-ping"
	}
}

func armedDeadlines(arms []arm) []uint64 {
	var deadlines []uint64
	for _, a := range arms {
		deadline := satAddU64(a.at, a.duration)
		if len(deadlines) == 0 || deadlines[len(deadlines)-1] != deadline {
			deadlines = append(deadlines, deadline)
		}
	}
	return deadlines
}

type scheduleHarness struct {
	clock    *atomic.Uint64
	rt       *scheduleRuntime
	relay    *scheduleRelay
	speaker  *Mailbox[[]int16]
	videoOut *Mailbox[h264.VideoFrame]
	stats    *stats.MediaStatsCell
}

func driveSchedule(t *testing.T, horizonMs uint64, speakerCap int) scheduleHarness {
	t.Helper()
	clock := &atomic.Uint64{}
	r := newTestRelay()
	rt := &scheduleRuntime{clock: clock, relay: r, horizonMs: horizonMs}
	sr := &scheduleRelay{clock: clock, events: r}
	speaker := NewUnboundedMailbox[[]int16]()
	if speakerCap > 0 {
		speaker = NewBoundedMailbox[[]int16](speakerCap)
	}
	videoOut := NewUnboundedMailbox[h264.VideoFrame]()
	channels := testChannels(NewUnboundedMailbox[[]int16](), speaker, NewUnboundedMailbox[CallEvent]())
	channels.VideoOut = videoOut
	runDriver(t, rt, sr, r.ch, channels, driverEngine(t, driverConfig()), func() stats.Millis { return clock.Load() })
	return scheduleHarness{clock: clock, rt: rt, relay: sr, speaker: speaker, videoOut: videoOut, stats: channels.MediaStats}
}

func TestPlayoutAStalledSinkRefusesIsCounted(t *testing.T) {
	const horizon = 2600
	h := driveSchedule(t, horizon, 1)
	ticks := uint64(horizon / PlayoutMS)
	if got := uint64(h.stats.Snapshot().AudioSinkDropped); got != ticks-1 {
		t.Fatalf("dropped %d, want %d", got, ticks-1)
	}
}

func TestHoistedTimerKeepsTheCallSchedule(t *testing.T) {
	const horizon = 2600
	h := driveSchedule(t, horizon, 0)
	deadlines := armedDeadlines(h.rt.armsSnapshot())
	ticks := int(horizon / PlayoutMS)
	if len(deadlines) < ticks {
		t.Fatalf("deadlines %v", deadlines)
	}
	for n := 1; n <= ticks; n++ {
		if deadlines[n-1] != uint64(n)*PlayoutMS {
			t.Fatalf("every 20ms playout tick must be armed for, once, in order; got %v", deadlines)
		}
	}
	if len(deadlines) > ticks+1 {
		t.Fatalf("too many deadlines: %d", len(deadlines))
	}
	want := []struct {
		at   uint64
		kind string
	}{{0, "allocate"}, {0, "rtcp"}, {0, "binding-success"}, {1000, "allocate"}, {1000, "keepalive-ping"}, {1500, "rtcp"}, {2000, "allocate"}, {2000, "keepalive-ping"}}
	sent := h.relay.snapshot()
	if len(sent) != len(want) {
		t.Fatalf("stanzas %d: %v", len(sent), describeStanzas(sent))
	}
	for i, w := range want {
		if sent[i].at != w.at || packetKind(sent[i].packet) != w.kind {
			t.Fatalf("the peer-visible schedule must not move: %v", describeStanzas(sent))
		}
	}
	if h.speaker.Len() != ticks {
		t.Fatalf("one playout frame per 20ms tick: %d", h.speaker.Len())
	}
	if h.clock.Load() != horizon {
		t.Fatalf("clock %d", h.clock.Load())
	}
}

func describeStanzas(sent []stampedPacket) []string {
	var out []string
	for _, s := range sent {
		out = append(out, packetKind(s.packet)+"@"+itoa(s.at))
	}
	return out
}

func itoa(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf []byte
	for v > 0 {
		buf = append([]byte{byte('0' + v%10)}, buf...)
		v /= 10
	}
	return string(buf)
}

func TestAudioOnlyCallNeverTouchesTheVideoPlane(t *testing.T) {
	h := driveSchedule(t, 1200, 0)
	if !h.videoOut.IsEmpty() {
		t.Fatal("an audio-only call must not produce video frames")
	}
	allocates := 0
	for _, sent := range h.relay.snapshot() {
		if isH264(sent.packet) {
			t.Fatal("an audio-only call must not transmit H.264")
		}
		if isStunType(sent.packet, stun.MsgAllocateRequest) {
			allocates++
		}
	}
	if allocates < 2 {
		t.Fatal("the keepalive must keep running on an audio-only call")
	}
}

func TestTimerRearmsAfterEveryFire(t *testing.T) {
	h := driveSchedule(t, 2200, 0)
	var keepalives []uint64
	for _, deadline := range armedDeadlines(h.rt.armsSnapshot()) {
		if deadline%1000 == 0 {
			keepalives = append(keepalives, deadline)
		}
	}
	if len(keepalives) != 2 || keepalives[0] != 1000 || keepalives[1] != 2000 {
		t.Fatalf("keepalives %v", keepalives)
	}
	var allocates []uint64
	for _, sent := range h.relay.snapshot() {
		if isStunType(sent.packet, stun.MsgAllocateRequest) {
			allocates = append(allocates, sent.at)
		}
	}
	if len(allocates) != 3 || allocates[0] != 0 || allocates[1] != 1000 || allocates[2] != 2000 {
		t.Fatalf("allocates %v", allocates)
	}
}

type migration struct {
	at   uint64
	arms int
}

type clockedReconnectTransport struct {
	clock       *atomic.Uint64
	rt          *migrationRuntime
	mu          sync.Mutex
	migration   *migration
	replacement *replacementRelay
}

func (c *clockedReconnectTransport) Send(context.Context, []byte) error { return nil }
func (c *clockedReconnectTransport) Disconnect(context.Context)         {}

func (c *clockedReconnectTransport) Reconnect(context.Context, netip.AddrPort) (relay.Transport, <-chan relay.TransportEvent, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.migration = &migration{at: c.clock.Load(), arms: len(c.rt.armsSnapshot())}
	if c.replacement == nil {
		return nil, nil, errOneReconnect
	}
	r := c.replacement
	c.replacement = nil
	return r.transport, r.events, nil
}

type migrationRuntime struct {
	clock       *atomic.Uint64
	mu          sync.Mutex
	arms        []arm
	group       *Mailbox[GroupControl]
	migrateAtMs uint64
	migrated    atomic.Bool
	t           *testing.T
}

func (r *migrationRuntime) Sleep(d time.Duration) Timer {
	duration := uint64(d / time.Millisecond)
	armedAt := r.clock.Load()
	r.mu.Lock()
	r.arms = append(r.arms, arm{armedAt, duration})
	r.mu.Unlock()
	return Timer{C: closedTimeChan(), OnFire: func() {
		firedAt := satAddU64(armedAt, duration)
		fetchMax(r.clock, firedAt)
		if firedAt >= r.migrateAtMs && !r.migrated.Swap(true) {
			r.group.TrySend(GroupUpdateControl{Update: driverGroupUpdate(8, "203.0.113.8", 3481)})
		}
	}}
}

func (r *migrationRuntime) Go(f func()) { f() }

func (r *migrationRuntime) armsSnapshot() []arm {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]arm(nil), r.arms...)
}

func TestRelayReconnectRearmsTheTimerFromTheNewSchedule(t *testing.T) {
	const migrateAt = 500
	clock := &atomic.Uint64{}
	group := NewBoundedMailbox[GroupControl](1)
	rt := &migrationRuntime{clock: clock, group: group, migrateAtMs: migrateAt, t: t}
	replacementEvents := newTestRelay()
	replacementEvents.disconnected()
	transport := &clockedReconnectTransport{clock: clock, rt: rt, replacement: &replacementRelay{transport: &recordingRelayTransport{}, events: replacementEvents.ch}}
	r := newTestRelay()
	channels := testChannels(NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[CallEvent]())
	channels.GroupCtl = group
	runDriver(t, rt, transport, r.ch, channels, driverGroupEngine(t), func() stats.Millis { return clock.Load() })
	transport.mu.Lock()
	m := transport.migration
	transport.mu.Unlock()
	if m == nil {
		t.Fatal("the group update must migrate the relay")
	}
	if m.at != migrateAt {
		t.Fatalf("reconnect at %d", m.at)
	}
	arms := rt.armsSnapshot()
	var after *arm
	for i := m.arms; i < len(arms); i++ {
		if arms[i].duration != uint64(RelayReconnectTimeout/time.Millisecond) {
			after = &arms[i]
			break
		}
	}
	if after == nil {
		t.Fatal("the loop must arm the deadline timer again after the migration")
	}
	if after.at != m.at || after.duration != PlayoutMS {
		t.Fatalf("first timer after migration %+v", *after)
	}
}
