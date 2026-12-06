package engine

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/stats"
)

func drainEvents(m *Mailbox[CallEvent]) []CallEvent {
	var out []CallEvent
	for {
		ev, err := m.TryRecv()
		if err != nil {
			return out
		}
		out = append(out, ev)
	}
}

func expectEvent(t *testing.T, m *Mailbox[CallEvent], want CallEvent) {
	t.Helper()
	got, err := m.TryRecv()
	if err != nil {
		t.Fatalf("expected %#v, got %v", want, err)
	}
	if got != want {
		t.Fatalf("expected %#v, got %#v", want, got)
	}
}

func expectNoEvent(t *testing.T, m *Mailbox[CallEvent]) {
	t.Helper()
	if got, err := m.TryRecv(); err == nil {
		t.Fatalf("unexpected event %#v", got)
	}
}

func rejectedUpdate() CallEvent {
	return GroupControlRejectedEvent{Control: MediaGroupControlUpdate}
}

func TestLocalRosterRemovalIsTheOnlyFatalGroupMediaUpdateError(t *testing.T) {
	if !isFatalGroupUpdateError(&EngineGroupMediaError{Err: ErrGroupMediaLocalParticipantRemoved}) {
		t.Fatal("local removal is fatal")
	}
	if isFatalGroupUpdateError(&EngineGroupMediaError{Err: ErrGroupMediaPipeline}) {
		t.Fatal("pipeline error is not fatal")
	}
	if !isFatalGroupUpdateError(errors.New("other")) {
		t.Fatal("non group errors are fatal")
	}
}

func TestReadinessWaitsForCapacityWithoutEvictingRelayAllocation(t *testing.T) {
	tx := NewBoundedMailbox[CallEvent](1)
	cell := &stats.MediaStatsCell{}
	if !publishEngineEvent(tx, RelayAllocatedEvent{}) {
		t.Fatal("publish")
	}
	pending := false
	queueMediaConnectedEvent(tx, cell, &pending)
	if !pending {
		t.Fatal("pending")
	}
	expectEvent(t, tx, RelayAllocatedEvent{})
	retryMediaConnectedEvent(tx, &pending)
	if pending {
		t.Fatal("still pending")
	}
	expectEvent(t, tx, MediaConnectedEvent{})
	retryMediaConnectedEvent(tx, &pending)
	if !tx.IsEmpty() {
		t.Fatal("not empty")
	}
}

func TestRejectedReadinessNeverEntersThePublicEventQueue(t *testing.T) {
	tx := NewBoundedMailbox[CallEvent](1)
	cell := &stats.MediaStatsCell{}
	cell.OnMediaConnected(func() bool { return false })
	pending := false
	queueMediaConnectedEvent(tx, cell, &pending)
	if pending {
		t.Fatal("pending")
	}
	retryMediaConnectedEvent(tx, &pending)
	if !tx.IsEmpty() {
		t.Fatal("not empty")
	}
}

func TestARefusedKeyframeRequestWaitsRatherThanEvictingOrVanishing(t *testing.T) {
	tx := NewBoundedMailbox[CallEvent](1)
	if tx.TrySend(rejectedUpdate()) != nil {
		t.Fatal("fill")
	}
	if publishEngineEvent(tx, VideoKeyframeNeededEvent{}) {
		t.Fatal("a full queue refuses it")
	}
	outstanding := true
	retryKeyframeRequest(tx, &outstanding, true)
	if !outstanding {
		t.Fatal("still outstanding")
	}
	expectEvent(t, tx, rejectedUpdate())
	retryKeyframeRequest(tx, &outstanding, true)
	if outstanding {
		t.Fatal("landed")
	}
	expectEvent(t, tx, VideoKeyframeNeededEvent{})
	retryKeyframeRequest(tx, &outstanding, true)
	expectNoEvent(t, tx)
}

func TestTheSendQueuesOwnKeyframeRequirementIsAskedForAndKept(t *testing.T) {
	tx := NewBoundedMailbox[CallEvent](4)
	var gate sendKeyframeGate
	var announced uint64
	hasAnnounced := false
	outstanding := false
	gate.raise()
	announceSendQueueKeyframe(tx, gate.raised, true, &announced, &hasAnnounced, &outstanding)
	expectEvent(t, tx, VideoKeyframeNeededEvent{})
	if outstanding {
		t.Fatal("it landed")
	}
	gate.raise()
	announceSendQueueKeyframe(tx, gate.raised, true, &announced, &hasAnnounced, &outstanding)
	expectNoEvent(t, tx)
	outstanding = true
	retryKeyframeRequest(tx, &outstanding, true)
	if outstanding {
		t.Fatal("retried")
	}
	expectEvent(t, tx, VideoKeyframeNeededEvent{})
	gate.satisfied()
	announceSendQueueKeyframe(tx, 0, false, &announced, &hasAnnounced, &outstanding)
	if hasAnnounced {
		t.Fatal("announcement cleared")
	}
	gate.raise()
	announceSendQueueKeyframe(tx, gate.raised, true, &announced, &hasAnnounced, &outstanding)
	expectEvent(t, tx, VideoKeyframeNeededEvent{})
}

func TestAnIDRShedAsSoonAsItWasAcceptedIsAskedForAgain(t *testing.T) {
	tx := NewBoundedMailbox[CallEvent](4)
	var gate sendKeyframeGate
	var announced uint64
	hasAnnounced := false
	outstanding := false
	gate.raise()
	announceSendQueueKeyframe(tx, gate.raised, true, &announced, &hasAnnounced, &outstanding)
	expectEvent(t, tx, VideoKeyframeNeededEvent{})
	gate.satisfied()
	gate.raise()
	announceSendQueueKeyframe(tx, gate.raised, true, &announced, &hasAnnounced, &outstanding)
	expectEvent(t, tx, VideoKeyframeNeededEvent{})
}

func TestARefusedSendQueueRequestBecomesOutstanding(t *testing.T) {
	tx := NewBoundedMailbox[CallEvent](1)
	if tx.TrySend(rejectedUpdate()) != nil {
		t.Fatal("fill")
	}
	var announced uint64
	hasAnnounced := false
	outstanding := false
	announceSendQueueKeyframe(tx, 1, true, &announced, &hasAnnounced, &outstanding)
	if !outstanding {
		t.Fatal("refused, so still owed")
	}
	_, _ = tx.TryRecv()
	retryKeyframeRequest(tx, &outstanding, true)
	if outstanding {
		t.Fatal("delivered")
	}
	expectEvent(t, tx, VideoKeyframeNeededEvent{})
}

func TestALifecycleEventShedsSomethingOtherThanTheKeyframeRequest(t *testing.T) {
	tx := NewBoundedMailbox[CallEvent](2)
	if !publishEngineEvent(tx, VideoKeyframeNeededEvent{}) || !publishEngineEvent(tx, rejectedUpdate()) {
		t.Fatal("publish")
	}
	if !publishEngineEvent(tx, RelayAllocatedEvent{}) {
		t.Fatal("lifecycle publish")
	}
	kept := drainEvents(tx)
	if len(kept) != 2 || kept[0] != (RelayAllocatedEvent{}) || kept[1] != (VideoKeyframeNeededEvent{}) {
		t.Fatalf("kept %#v", kept)
	}
}

func TestAnIDRThatSettledTheRequirementCancelsTheRetry(t *testing.T) {
	tx := NewBoundedMailbox[CallEvent](1)
	if tx.TrySend(rejectedUpdate()) != nil {
		t.Fatal("fill")
	}
	outstanding := !publishEngineEvent(tx, VideoKeyframeNeededEvent{})
	if !outstanding {
		t.Fatal("refused")
	}
	_, _ = tx.TryRecv()
	retryKeyframeRequest(tx, &outstanding, false)
	if outstanding {
		t.Fatal("cancelled")
	}
	expectNoEvent(t, tx)
}

func TestADeliveredRequestRetiresAnEarlierRefusal(t *testing.T) {
	tx := NewBoundedMailbox[CallEvent](1)
	if tx.TrySend(rejectedUpdate()) != nil {
		t.Fatal("fill")
	}
	outstanding := !publishEngineEvent(tx, VideoKeyframeNeededEvent{})
	if !outstanding {
		t.Fatal("refused")
	}
	_, _ = tx.TryRecv()
	outstanding = !publishEngineEvent(tx, VideoKeyframeNeededEvent{})
	if outstanding {
		t.Fatal("the later request landed")
	}
	expectEvent(t, tx, VideoKeyframeNeededEvent{})
	retryKeyframeRequest(tx, &outstanding, true)
	expectNoEvent(t, tx)
}

func TestEventsThatAreSaidOnceReplaceSaturatedDiagnostics(t *testing.T) {
	for _, saidOnce := range []CallEvent{
		RelayAllocatedEvent{},
		RelayAllocateFailedEvent{Code: 486},
		RelayAllocateTimedOutEvent{},
		RelayReconnectTimedOutEvent{},
		AudioReceptionStalledEvent{SilentForMS: 3000},
		AudioCodecSourceIsFixedEvent{Sending: media.AudioCodecMLOW, PeerExpects: media.AudioCodecOpus, Source: MediaCodecDecisionNegotiated},
	} {
		tx := NewBoundedMailbox[CallEvent](1)
		if tx.TrySend(rejectedUpdate()) != nil {
			t.Fatal("fill")
		}
		publishEngineEvent(tx, saidOnce)
		expectEvent(t, tx, saidOnce)
		expectNoEvent(t, tx)
	}
}

func TestARepeatingDiagnosticYieldsToAFullQueue(t *testing.T) {
	tx := NewBoundedMailbox[CallEvent](1)
	if tx.TrySend(rejectedUpdate()) != nil {
		t.Fatal("fill")
	}
	publishEngineEvent(tx, AudioSilentEvent{SilentForMS: 2000, RTPReceived: 40})
	expectEvent(t, tx, rejectedUpdate())
	expectNoEvent(t, tx)
}

func TestVideoControlChannelCoalescesGroupOrientationPerParticipant(t *testing.T) {
	tx, rx := NewVideoControlChannel()
	participant := types.JID{User: "200002", Server: types.HiddenUserServer, Device: 3}
	for orientation := 0; orientation < 100; orientation++ {
		if !tx.Send(SetParticipantOrientationControl(participant, uint8(orientation%4))) {
			t.Fatal("send")
		}
	}
	if tx.retainedLen() > 2 {
		t.Fatalf("retained %d", tx.retainedLen())
	}
	got, err := rx.TryRecv()
	if err != nil || got.Kind != VideoControlSetParticipantOrientation || got.Participant != participant || got.Orientation != 3 {
		t.Fatalf("got %+v %v", got, err)
	}
	if _, err := rx.TryRecv(); !errors.Is(err, ErrMailboxEmpty) {
		t.Fatalf("got %v", err)
	}
}

func TestQueuedParticipantOrientationSurvivesTheLockFreeEmptyCheck(t *testing.T) {
	const rounds = 64
	participants := make([]types.JID, 4)
	for n := range participants {
		participants[n] = types.JID{User: "20000" + string(rune('0'+n)), Server: types.HiddenUserServer, Device: 3}
	}
	tx, rx := NewVideoControlChannel()
	var wg sync.WaitGroup
	wg.Add(1)
	finished := make(chan struct{})
	go func() {
		defer wg.Done()
		defer close(finished)
		for round := 0; round < rounds; round++ {
			for _, participant := range participants {
				tx.Send(SetParticipantOrientationControl(participant, uint8(round%4)))
			}
		}
	}()
	observed := map[types.JID]uint8{}
	deadline := time.Now().Add(30 * time.Second)
	for {
		got, err := rx.TryRecv()
		if err == nil {
			if got.Kind != VideoControlSetParticipantOrientation {
				t.Fatalf("unexpected control %+v", got)
			}
			observed[got.Participant] = got.Orientation
			continue
		}
		done := false
		select {
		case <-finished:
			done = true
		default:
		}
		if done && len(observed) == len(participants) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("an orientation was swallowed: saw %v", observed)
		}
		time.Sleep(time.Microsecond)
	}
	wg.Wait()
	for {
		got, err := rx.TryRecv()
		if err != nil {
			break
		}
		observed[got.Participant] = got.Orientation
	}
	last := uint8((rounds - 1) % 4)
	for _, participant := range participants {
		if observed[participant] != last {
			t.Fatalf("participant %v carries %d", participant, observed[participant])
		}
	}
}

func rawBatch(kind sendBatchKind, packets int, started bool) *sendBatch {
	out := &sendBatch{kind: kind, started: started, bytes: packets * 6}
	for i := 0; i < packets; i++ {
		out.packets = append(out.packets, []byte("packet"))
	}
	return out
}

func TestGroupTransitionsPurgeOnlyPacketsProtectedUnderStaleState(t *testing.T) {
	queue := []*sendBatch{rawBatch(sendBatchControl, 1, false), rawBatch(sendBatchMedia, 1, false), rawBatch(sendBatchVideo, 2, true)}
	pending := [][]byte{[]byte("fragment")}
	var gate sendKeyframeGate
	dropped := purgeGroupTransitionMedia(&queue, &pending, &gate, false, true)
	if dropped.videoAccessUnits != 2 || dropped.packets != 3 || len(queue) != 2 {
		t.Fatalf("dropped %+v queue %d", dropped, len(queue))
	}
	for _, batch := range queue {
		if batch.kind == sendBatchVideo {
			t.Fatal("video survived")
		}
	}
	if !gate.awaiting() {
		t.Fatal("gate")
	}
	queue = append(queue, rawBatch(sendBatchVideo, 2, false))
	pending = append(pending, []byte("fragment"))
	dropped = purgeGroupTransitionMedia(&queue, &pending, &gate, true, false)
	if dropped.videoAccessUnits != 2 || dropped.packets != 4 || len(queue) != 1 || queue[0].kind != sendBatchControl {
		t.Fatalf("dropped %+v queue %d", dropped, len(queue))
	}
	if len(pending) != 0 {
		t.Fatal("a new epoch must not leave a partial old-key access unit")
	}
}

func TestRelayReconnectDropsDeltasUntilAFreshKeyframe(t *testing.T) {
	video := func(keyframe bool) *sendBatch {
		return &sendBatch{packets: [][]byte{[]byte("video")}, bytes: 5, kind: sendBatchVideo, videoKeyframe: keyframe}
	}
	queue := []*sendBatch{video(false)}
	pending := [][]byte{[]byte("fragment")}
	var gate sendKeyframeGate
	prepareRelayReconnect(&queue, &pending, &gate)
	if len(queue) != 0 || len(pending) != 0 || !gate.awaiting() {
		t.Fatal("reconnect did not reset the queue")
	}
	if dropped := enqueueBatch(&queue, &gate, video(false)); dropped.videoAccessUnits != 1 || len(queue) != 0 {
		t.Fatal("delta frame must not enter the new path")
	}
	if dropped := enqueueBatch(&queue, &gate, video(true)); dropped.videoAccessUnits != 0 || len(queue) != 1 || gate.awaiting() {
		t.Fatal("keyframe must reopen the path")
	}
}

func h264Packet(seq uint16, marker bool) []byte {
	packet := make([]byte, 16)
	packet[0] = 0x90
	packet[1] = media.RTPPayloadTypeH264
	if marker {
		packet[1] |= 0x80
	}
	packet[2] = byte(seq >> 8)
	packet[3] = byte(seq)
	packet[12] = 0xde
	packet[13] = 0xbe
	return packet
}

func TestDiscardingAProtectedFrameRetiresRepairsInSurvivingBatches(t *testing.T) {
	packet := []byte{0x80, 0x80 | media.RTPPayloadTypeH264, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 0x65}
	video := [][]byte{packet}
	repair := append([]byte(nil), packet...)
	repair[1] = (repair[1] & 0x80) | media.RTPPayloadTypeVideoFEC
	batch := videoBatch([][]byte{packet})
	batch.packets = append(batch.packets, repair)
	batch.bytes += len(repair)
	queue := []*sendBatch{batch}
	pending := [][]byte{repair}
	if got := discardQueuedFEC(&queue, &pending); got != 2 {
		t.Fatalf("discarded %d", got)
	}
	if len(pending) != 0 || len(queue[0].packets) != 1 || !bytes.Equal(queue[0].packets[0], video[0]) || queue[0].bytes != len(video[0]) {
		t.Fatal("surviving batch")
	}
}

func videoStream(t *testing.T) *media.VideoRTPStream {
	t.Helper()
	stream, ok := media.NewVideoRTPStream(0x1122_3344, 4500)
	if !ok {
		t.Fatal("stream")
	}
	return stream
}

func retiringAStartedFECTailKeepsVideoMoving(t *testing.T, overflow bool) {
	stream := videoStream(t)
	first := media.EncodeRTPHeader(stream.NextVideoPacket(true, media.VideoMediaFrameInfoIDR))
	repair := append([]byte(nil), first...)
	repair[1] = (repair[1] & 0x80) | media.RTPPayloadTypeVideoFEC
	var queue []*sendBatch
	var pending [][]byte
	var gate sendKeyframeGate
	queueTransmit(&queue, &pending, &gate, first)
	queueTransmit(&queue, &pending, &gate, repair)
	if got, _, ok := popNextPacket(&queue, true); !ok || !bytes.Equal(got, first) {
		t.Fatal("first packet")
	}
	if !queue[0].started || len(queue[0].packets) != 1 {
		t.Fatal("started tail")
	}
	var delta []byte
	if overflow {
		delta = media.EncodeRTPHeader(stream.NextVideoPacket(true, 0))
	}
	fresh := media.EncodeRTPHeader(stream.NextVideoPacket(true, media.VideoMediaFrameInfoIDR))
	controls := 0
	if overflow {
		queueTransmit(&queue, &pending, &gate, delta)
		queueTransmit(&queue, &pending, &gate, fresh)
		var dropped uint32
		controls = SendQueueBatchCap - 2
		for i := 0; i < controls; i++ {
			dropped += enqueueBatch(&queue, &gate, packetBatch([]byte{0, 1})).videoAccessUnits
		}
		if dropped != 1 {
			t.Fatalf("overflow must shed the unstarted delta: %d", dropped)
		}
	} else if purgeUnstartedVideo(&queue, &gate).packets != 0 {
		t.Fatal("nothing unstarted")
	}
	if got := discardQueuedFEC(&queue, &pending); got != 1 {
		t.Fatalf("discarded %d", got)
	}
	if !overflow {
		queueTransmit(&queue, &pending, &gate, fresh)
	}
	var sentVideo [][]byte
	sentControls := 0
	for {
		packet, kind, ok := popNextPacket(&queue, true)
		if !ok {
			break
		}
		if kind == sendBatchVideo {
			sentVideo = append(sentVideo, packet)
		} else {
			sentControls++
		}
	}
	if len(sentVideo) != 1 || !bytes.Equal(sentVideo[0], fresh) {
		t.Fatal("a retired repair must not block later video")
	}
	if sentControls != controls || len(queue) != 0 {
		t.Fatalf("controls %d queue %d", sentControls, len(queue))
	}
}

func TestDisablingAfterTheLastVideoPacketDoesNotBlockResumedVideo(t *testing.T) {
	retiringAStartedFECTailKeepsVideoMoving(t, false)
}

func TestOverflowAfterTheLastVideoPacketDoesNotBlockTheNextKeyframe(t *testing.T) {
	retiringAStartedFECTailKeepsVideoMoving(t, true)
}

func TestRetransmittedIDRFragmentsPreserveTheSendQueueRecoveryGate(t *testing.T) {
	stream := videoStream(t)
	fragment := media.EncodeRTPHeader(stream.NextVideoPacket(false, media.VideoMediaFrameInfoIDR))
	var gate sendKeyframeGate
	var queue []*sendBatch
	var pending [][]byte
	prepareRelayReconnect(&queue, &pending, &gate)
	enqueueBatch(&queue, &gate, retransmitVideoBatch(fragment))
	if !gate.awaiting() {
		t.Fatal("gate")
	}
	if _, _, ok := popNextPacket(&queue, false); ok {
		t.Fatal("retransmissions obey video pacing")
	}
	if got, _, ok := popNextPacket(&queue, true); !ok || !bytes.Equal(got, fragment) {
		t.Fatal("retransmission")
	}
	delta := media.EncodeRTPHeader(stream.NextVideoPacket(true, 0))
	if enqueueBatch(&queue, &gate, videoBatch([][]byte{delta})).videoAccessUnits != 1 {
		t.Fatal("delta dropped")
	}
	idr := media.EncodeRTPHeader(stream.NextVideoPacket(true, media.VideoMediaFrameInfoIDR))
	enqueueBatch(&queue, &gate, videoBatch([][]byte{idr}))
	if gate.awaiting() {
		t.Fatal("a fresh complete IDR repairs the gate")
	}
	queue = nil
	resend := retransmitVideoBatch(fragment)
	resend.bytes = SendQueueByteCap + 1
	dropped := enqueueBatch(&queue, &gate, resend)
	if dropped.packets != 1 || dropped.videoAccessUnits != 0 || gate.awaiting() {
		t.Fatalf("dropped %+v", dropped)
	}
	sending := inFlightSend{done: make(chan error), kind: sendBatchVideoRetransmission, hasKind: true}
	cancelled := cancelInFlightGroupMedia(&sending, true, false)
	if cancelled.packets != 1 || cancelled.videoAccessUnits != 0 {
		t.Fatalf("cancelled %+v", cancelled)
	}
}

func drainPaced(t *testing.T, queue *[]*sendBatch, pacer *videoPacer, now stats.Millis) []stats.Millis {
	t.Helper()
	var sent []stats.Millis
	for len(*queue) != 0 {
		packet, kind, ok := popNextPacket(queue, pacer.ready(now))
		if ok {
			if kind.isVideo() {
				pacer.sent(now, len(packet))
			}
			sent = append(sent, now)
			continue
		}
		at := pacer.readyAt()
		if at <= now {
			t.Fatal("a held packet must be due later, not now")
		}
		now = at
	}
	return sent
}

func burstBytes(rate uint64) uint64 {
	return rate * VideoPaceBurstMicros / 8_000_000
}

func repeatedPackets(n, size int) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		out[i] = bytesRepeat(0x90, size)
	}
	return out
}

func TestAnOrdinaryAccessUnitLeavesInOneBurst(t *testing.T) {
	queue := []*sendBatch{videoBatch(repeatedPackets(6, 960))}
	var pacer videoPacer
	sent := drainPaced(t, &queue, &pacer, 10_000)
	if len(sent) != 6 {
		t.Fatalf("sent %d", len(sent))
	}
	for _, at := range sent {
		if at != 10_000 {
			t.Fatalf("every packet of the frame leaves at once: %v", sent)
		}
	}
}

func TestAKeyframePastTheBurstDrainsAtThePacingRate(t *testing.T) {
	queue := []*sendBatch{videoBatch(repeatedPackets(45, 960))}
	var pacer videoPacer
	sent := drainPaced(t, &queue, &pacer, 10_000)
	if len(sent) != 45 {
		t.Fatalf("sent %d", len(sent))
	}
	together := 0
	for _, at := range sent {
		if at == sent[0] {
			together++
		}
	}
	if together != 21 {
		t.Fatalf("the burst budget leaves at once: %d", together)
	}
	if span := sent[len(sent)-1] - sent[0]; span < 44 || span > 48 {
		t.Fatalf("took %d ms", span)
	}
}

func TestABacklogOfAccessUnitsNeverOutrunsThePace(t *testing.T) {
	var queue []*sendBatch
	for i := 0; i < 10; i++ {
		queue = append(queue, videoBatch(repeatedPackets(10, 1000)))
	}
	var pacer videoPacer
	sent := drainPaced(t, &queue, &pacer, 10_000)
	if len(sent) != 100 {
		t.Fatalf("sent %d", len(sent))
	}
	budget := burstBytes(VideoPaceFloorBPS)
	for n, at := range sent {
		total := uint64(n+1) * 1000
		allowed := budget + VideoPaceFloorBPS*(at-10_000)/8_000 + 1000
		if total > allowed {
			t.Fatalf("%d bytes out by %d ms, past %d", total, at, allowed)
		}
	}
	if span := sent[len(sent)-1] - sent[0]; span < 158 || span > 162 {
		t.Fatalf("took %d ms", span)
	}
}

func TestThePaceFollowsTheRateVideoIsSentAt(t *testing.T) {
	var pacer videoPacer
	if pacer.rateBPS() != VideoPaceFloorBPS {
		t.Fatal("floor")
	}
	for ms := stats.Millis(0); ms < 1000; ms++ {
		pacer.sent(ms, 250)
	}
	if pacer.rateBPS() != 5_000_000 {
		t.Fatalf("rate %d", pacer.rateBPS())
	}
	pacer.sent(2500, 1)
	if pacer.rateBPS() != VideoPaceFloorBPS {
		t.Fatalf("rate %d", pacer.rateBPS())
	}
}

func TestAnIdlePacerSavesNoCreditBeyondOneBurst(t *testing.T) {
	budget := int(burstBytes(VideoPaceFloorBPS))
	var pacer videoPacer
	pacer.sent(0, budget)
	pacer.sent(0, 960)
	if pacer.ready(0) {
		t.Fatal("past the burst, the next packet waits for the pace")
	}
	if !pacer.ready(10_000) {
		t.Fatal("ready after silence")
	}
	pacer.sent(10_000, budget)
	pacer.sent(10_000, 960)
	if pacer.ready(10_000) || pacer.readyAt() <= 10_000 {
		t.Fatal("one burst only")
	}
}

func TestAudioAndControlPassVideoThePacerIsHolding(t *testing.T) {
	queue := []*sendBatch{
		videoBatch([][]byte{{0x90, 0x02}, {0x90, 0x02}, {0x90, 0x02}}),
		packetBatch([]byte{0x90, 0x01}),
		packetBatch([]byte{0x00, 0x01}),
	}
	if _, kind, ok := popNextPacket(&queue, false); !ok || kind != sendBatchControl {
		t.Fatal("control first")
	}
	if _, kind, ok := popNextPacket(&queue, false); !ok || kind != sendBatchMedia {
		t.Fatal("audio does not wait behind paced video")
	}
	if _, _, ok := popNextPacket(&queue, false); ok {
		t.Fatal("video waits for the pacer")
	}
	if _, kind, ok := popNextPacket(&queue, true); !ok || kind != sendBatchVideo {
		t.Fatal("video")
	}
	if !queue[0].started {
		t.Fatal("the access unit is now under way")
	}
}

func TestLargeVideoAUIsQueuedAtomically(t *testing.T) {
	var queue []*sendBatch
	var pending [][]byte
	var gate sendKeyframeGate
	for seq := uint16(0); seq < 40; seq++ {
		if dropped := queueTransmit(&queue, &pending, &gate, h264Packet(seq, seq == 39)); dropped.packets != 0 {
			t.Fatal("dropped")
		}
	}
	if len(pending) != 0 || len(queue) != 1 || queue[0].kind != sendBatchVideo || len(queue[0].packets) != 40 {
		t.Fatal("one atomic batch")
	}
	for want := uint16(0); want < 40; want++ {
		packet, _, ok := popNextPacket(&queue, true)
		header, parsed := media.ParseRTPHeader(packet)
		if !ok || !parsed || header.SequenceNumber != want {
			t.Fatalf("sequence %d", want)
		}
	}
}

func TestStapAFirstKeyframeAUBatchesAtomicallyAsKeyframe(t *testing.T) {
	videoPacket := func(seq uint16, marker bool, payload []byte) []byte {
		second := media.RTPPayloadTypeH264
		if marker {
			second |= 0x80
		}
		packet := []byte{0x90, second, byte(seq >> 8), byte(seq), 0, 0, 0, 0, 0x11, 0x22, 0x33, 0x44, 0xde, 0xbe, 0x00, 0x03}
		packet = append(packet, 0x30, media.VideoMediaFrameInfoIDR, 0x51, 0, 0, 0x61, 0, 0, 0x91, 0, 0, 0)
		return append(packet, payload...)
	}
	stap := []byte{0x78, 0, 2, 0x67, 0x42, 0, 2, 0x68, 0xce}
	packets := [][]byte{videoPacket(0, false, stap), videoPacket(1, false, []byte{0x7c, 0x85, 0x01}), videoPacket(2, true, []byte{0x7c, 0x45, 0x02})}
	var queue []*sendBatch
	var pending [][]byte
	var gate sendKeyframeGate
	for _, packet := range packets {
		if dropped := queueTransmit(&queue, &pending, &gate, packet); dropped.packets != 0 {
			t.Fatal("dropped")
		}
	}
	if len(pending) != 0 || len(queue) != 1 || queue[0].kind != sendBatchVideo || !queue[0].videoKeyframe || len(queue[0].packets) != 3 {
		t.Fatal("STAP-A-first AU is a keyframe batch")
	}
	for want := uint16(0); want < 3; want++ {
		packet, _, _ := popNextPacket(&queue, true)
		if header, _ := media.ParseRTPHeader(packet); header.SequenceNumber != want {
			t.Fatalf("sequence %d", want)
		}
	}
}

func TestEpochTransitionCancelsMediaAlreadyRemovedFromTheSendQueue(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	sending := inFlightSend{done: make(chan error), cancel: cancel, kind: sendBatchMedia, hasKind: true}
	dropped := cancelInFlightGroupMedia(&sending, true, false)
	if !sending.terminated() || sending.hasKind {
		t.Fatal("still in flight")
	}
	if ctx.Err() == nil {
		t.Fatal("the pending write was not cancelled")
	}
	if dropped.packets != 1 || dropped.videoAccessUnits != 0 {
		t.Fatalf("dropped %+v", dropped)
	}
}

func TestOversizedVideoIsDroppedAsAWholeAU(t *testing.T) {
	var queue []*sendBatch
	var gate sendKeyframeGate
	dropped := enqueueBatch(&queue, &gate, videoBatch(repeatedPackets(40, 64*1024)))
	if dropped.videoAccessUnits != 1 || dropped.packets != 40 || len(queue) != 0 || !gate.awaiting() {
		t.Fatalf("dropped %+v", dropped)
	}
}

func TestDisablingPurgesOnlyVideoBatchesThatHaveNotStarted(t *testing.T) {
	started := videoBatch([][]byte{[]byte("started-1"), []byte("started-2")})
	started.started = true
	queue := []*sendBatch{packetBatch([]byte{0x90, 0x01}), started, videoBatch([][]byte{[]byte("stale")}), packetBatch([]byte{0x00, 0x01})}
	var gate sendKeyframeGate
	dropped := purgeUnstartedVideo(&queue, &gate)
	if dropped.videoAccessUnits != 1 || dropped.packets != 1 || !gate.awaiting() || len(queue) != 3 {
		t.Fatalf("dropped %+v", dropped)
	}
	for _, batch := range queue {
		if batch.kind == sendBatchVideo && (!batch.started || len(batch.packets) != 2) {
			t.Fatal("only the started batch survives")
		}
	}
}

func TestVideoBatchKeyframeClassificationIgnoresRotation(t *testing.T) {
	stream := videoStream(t)
	for rotation := uint8(0); rotation <= 3; rotation++ {
		for _, keyframe := range []bool{false, true} {
			info := rotation
			if keyframe {
				info |= 0x08
			}
			packet := media.EncodeRTPHeader(stream.NextVideoPacket(true, info))
			batch := videoBatch([][]byte{packet})
			if batch.videoKeyframe != keyframe || !bytes.Equal(batch.packets[0], packet) {
				t.Fatalf("frame info %#x", info)
			}
		}
	}
}

func TestVideoBackpressureRecoversAtTheNextKeyframe(t *testing.T) {
	videoPacket := func(seq uint16, keyframe bool) []byte {
		info := media.VideoMediaFrameInfoDelta
		if keyframe {
			info = media.VideoMediaFrameInfoIDR
		}
		return media.EncodeRTPHeader(media.RTPHeader{
			Marker:            true,
			PayloadType:       media.RTPPayloadTypeH264,
			SequenceNumber:    seq,
			Timestamp:         uint32(seq) * 4500,
			SSRC:              0x1122_3344,
			HasVideoExtension: true,
			VideoExtension:    media.VideoRTPExtension{MediaFrameInfo: info, InitialBandwidth: 20_000, TransportSequence: seq},
		})
	}
	var queue []*sendBatch
	var gate sendKeyframeGate
	gate.raise()
	if dropped := enqueueBatch(&queue, &gate, videoBatch([][]byte{videoPacket(1, false)})); dropped.videoAccessUnits != 1 || len(queue) != 0 {
		t.Fatal("delta dropped while awaiting")
	}
	if dropped := enqueueBatch(&queue, &gate, videoBatch([][]byte{videoPacket(2, true)})); dropped.videoAccessUnits != 0 || gate.awaiting() {
		t.Fatal("keyframe accepted")
	}
	if dropped := enqueueBatch(&queue, &gate, videoBatch([][]byte{videoPacket(3, false)})); dropped.videoAccessUnits != 0 || len(queue) != 2 || !queue[0].videoKeyframe || queue[1].videoKeyframe {
		t.Fatal("delta after keyframe")
	}
	var queued []*sendBatch
	for seq := uint16(0); seq <= SendQueueBatchCap; seq++ {
		queued = append(queued, videoBatch([][]byte{videoPacket(seq, seq == 10)}))
	}
	var fresh sendKeyframeGate
	dropped := shedToCap(&queued, &fresh)
	if dropped.videoAccessUnits != 10 || len(queued) == 0 || !queued[0].videoKeyframe || fresh.awaiting() {
		t.Fatalf("dropped %+v", dropped)
	}
}

func TestOverflowShedsMediaAndSparesControl(t *testing.T) {
	queue := []*sendBatch{packetBatch([]byte{0x00, 0x01})}
	var gate sendKeyframeGate
	for n := 0; n < SendQueueBatchCap; n++ {
		queue = append(queue, packetBatch([]byte{0x90, byte(n)}))
		shedToCap(&queue, &gate)
	}
	if len(queue) != SendQueueBatchCap || queue[0].kind != sendBatchControl {
		t.Fatal("the queued control packet must not be evicted by media backpressure")
	}
	if !bytes.Equal(queue[1].packets[0], []byte{0x90, 1}) {
		t.Fatal("the oldest media is the one shed")
	}
}

func TestOverflowAllControlDropsOldest(t *testing.T) {
	var queue []*sendBatch
	for n := 0; n <= SendQueueBatchCap; n++ {
		queue = append(queue, packetBatch([]byte{0x00, byte(n)}))
	}
	var gate sendKeyframeGate
	shedToCap(&queue, &gate)
	if len(queue) != SendQueueBatchCap || !bytes.Equal(queue[0].packets[0], []byte{0x00, 1}) {
		t.Fatal("oldest control dropped to keep bound")
	}
}
