package engine

import (
	"context"
	"math"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/mlow"
	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/stun"
)

func realNow() func() stats.Millis {
	start := time.Now()
	return func() stats.Millis { return stats.Millis(time.Since(start).Milliseconds()) }
}

func runDriver(t *testing.T, rt Runtime, transport relay.Transport, events <-chan relay.TransportEvent, channels CallChannels, eng *CallEngine, now func() stats.Millis) MediaCloseReason {
	t.Helper()
	var reason MediaCloseReason
	runBounded(t, 30*time.Second, func() {
		reason = runCallWithClock(context.Background(), rt, transport, events, channels, eng, now)
	})
	return reason
}

func containsEvent(events []CallEvent, want CallEvent) bool {
	for _, ev := range events {
		if ev == want {
			return true
		}
	}
	return false
}

func TestGroupRelayMigrationRedialsTransportBeforeReallocation(t *testing.T) {
	replacement := &recordingRelayTransport{}
	replacementEvents := newTestRelay()
	replacementEvents.disconnected()
	transport := &reconnectTransport{replacement: &replacementRelay{transport: replacement, events: replacementEvents.ch}}
	initial := newTestRelay()
	group := NewBoundedMailbox[GroupControl](1)
	group.TrySend(GroupUpdateControl{Update: driverGroupUpdate(8, "203.0.113.8", 3481)})
	channels := testChannels(NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[CallEvent]())
	channels.GroupCtl = group
	runDriver(t, pendingRuntime{}, transport, initial.ch, channels, driverGroupEngine(t), realNow())
	if len(transport.reconnects) != 1 || transport.reconnects[0] != netip.MustParseAddrPort("203.0.113.8:3481") {
		t.Fatalf("reconnects %v", transport.reconnects)
	}
	if !anyStun(replacement.snapshot(), stun.MsgAllocateRequest) {
		t.Fatal("the replacement transport must carry the fresh allocate")
	}
}

func TestGroupRelayMigrationBoundsAHungReconnect(t *testing.T) {
	transport := &hangingReconnectTransport{}
	initial := newTestRelay()
	events := NewUnboundedMailbox[CallEvent]()
	group := NewBoundedMailbox[GroupControl](1)
	group.TrySend(GroupUpdateControl{Update: driverGroupUpdate(8, "203.0.113.8", 3481)})
	channels := testChannels(NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[[]int16](), events)
	channels.GroupCtl = group
	runDriver(t, reconnectTimeoutRuntime{}, transport, initial.ch, channels, driverGroupEngine(t), realNow())
	deadline := time.Now().Add(5 * time.Second)
	for transport.reconnects.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if transport.reconnects.Load() != 1 {
		t.Fatalf("reconnects %d", transport.reconnects.Load())
	}
	expectEvent(t, events, RelayReconnectTimedOutEvent{})
	if transport.disconnects.Load() != 1 {
		t.Fatalf("disconnects %d", transport.disconnects.Load())
	}
}

func TestGroupRelayMigrationBoundsRetiredTransportDisconnect(t *testing.T) {
	transport := &hangingDisconnectTransport{}
	runBounded(t, 5*time.Second, func() {
		disconnectRelayBounded(context.Background(), reconnectTimeoutRuntime{}, transport)
	})
	deadline := time.Now().Add(5 * time.Second)
	for transport.disconnects.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if transport.disconnects.Load() != 1 {
		t.Fatal("the retired transport cleanup must be attempted")
	}
}

func bindingRequest(fill byte) []byte {
	var id [12]byte
	for i := range id {
		id[i] = fill
	}
	return stun.EncodeRequest(stun.MsgBindingRequest, id, nil, nil, false)
}

func runGroupControlCase(t *testing.T, control GroupControl, eng *CallEngine, fill byte) ([][]byte, []CallEvent) {
	t.Helper()
	transport := &recordingRelayTransport{}
	r := newTestRelay()
	if fill != 0 {
		r.packet(bindingRequest(fill))
	}
	r.disconnected()
	events := NewUnboundedMailbox[CallEvent]()
	group := NewBoundedMailbox[GroupControl](1)
	group.TrySend(control)
	channels := testChannels(NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[[]int16](), events)
	channels.GroupCtl = group
	runDriver(t, pendingRuntime{}, transport, r.ch, channels, eng, realNow())
	return transport.snapshot(), drainEvents(events)
}

func TestRejectedGroupControlDoesNotTerminateTheDriver(t *testing.T) {
	sent, events := runGroupControlCase(t, GroupReactionControl{Emoji: strings.Repeat("x", 1024)}, driverGroupEngine(t), 9)
	if !anyStun(sent, stun.MsgBindingSuccess) {
		t.Fatal("the driver must keep processing relay traffic after rejecting a control")
	}
	if !containsEvent(events, GroupControlRejectedEvent{Control: MediaGroupControlReaction}) {
		t.Fatalf("events %#v", events)
	}
}

func TestEpochBeforeGroupConfigurationDoesNotTerminateTheDriver(t *testing.T) {
	sent, events := runGroupControlCase(t, GroupRawEpochControl{Epoch: NewGroupRawEpoch(1, bytesRepeat(1, 32))}, driverEngine(t, driverConfig()), 8)
	if !anyStun(sent, stun.MsgBindingSuccess) {
		t.Fatal("a racing epoch must not stop subsequent relay processing")
	}
	if !containsEvent(events, GroupControlRejectedEvent{Control: MediaGroupControlEpoch}) {
		t.Fatalf("events %#v", events)
	}
}

func TestGroupUpdatePipelineErrorDoesNotTerminateTheDriver(t *testing.T) {
	update := driverGroupUpdate(1, "203.0.113.7", 3478)
	cfg := driverConfig()
	cfg.EnableMedia = false
	eng := driverEngine(t, cfg)
	if _, err := eng.ApplyGroupUpdate(0, update); !isGroupMediaError(err, ErrGroupMediaPipeline) {
		t.Fatalf("got %v", err)
	}
	sent, events := runGroupControlCase(t, GroupUpdateControl{Update: update}, eng, 7)
	if !anyStun(sent, stun.MsgBindingSuccess) {
		t.Fatal("a failed roster refresh must not stop subsequent relay processing")
	}
	if !containsEvent(events, GroupControlRejectedEvent{Control: MediaGroupControlUpdate}) {
		t.Fatalf("events %#v", events)
	}
}

func isGroupMediaError(err, target error) bool {
	var groupErr *EngineGroupMediaError
	return err != nil && asGroupErr(err, &groupErr) && groupErr.Err == target
}

func asGroupErr(err error, target **EngineGroupMediaError) bool {
	for err != nil {
		if e, ok := err.(*EngineGroupMediaError); ok {
			*target = e
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func TestRejectedGroupTransitionSurfacesItsPairedEpoch(t *testing.T) {
	invalid := driverGroupUpdate(2, "203.0.113.7", 3478)
	invalid.CallID = "WRONG-CALL"
	_, events := runGroupControlCase(t, GroupTransitionControl{Update: invalid, Epoch: NewGroupRawEpoch(2, bytesRepeat(2, 32))}, driverGroupEngine(t), 0)
	if !containsEvent(events, GroupControlRejectedEvent{Control: MediaGroupControlUpdate}) || !containsEvent(events, GroupControlRejectedEvent{Control: MediaGroupControlEpoch}) {
		t.Fatalf("events %#v", events)
	}
}

func TestRunCallEmitsAllocateAndAnswersBindingRequest(t *testing.T) {
	transport := &recordingRelayTransport{}
	r := newTestRelay()
	r.packet(bindingRequest(9))
	r.disconnected()
	runDriver(t, pendingRuntime{}, transport, r.ch, testChannels(NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[CallEvent]()), driverEngine(t, driverConfig()), realNow())
	sent := transport.snapshot()
	if !anyStun(sent, stun.MsgAllocateRequest) {
		t.Fatal("start must emit the STUN allocate")
	}
	if !anyStun(sent, stun.MsgBindingSuccess) {
		t.Fatal("a binding request must be answered with a binding success")
	}
}

func TestClosedMicDoesNotEndTheCall(t *testing.T) {
	r := newTestRelay()
	rt := &closeRelayOnSleepRuntime{relay: r, closeAfter: 2}
	transport := &recordingRelayTransport{}
	mic := NewUnboundedMailbox[[]int16]()
	mic.Close()
	runDriver(t, rt, transport, r.ch, testChannels(mic, NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[CallEvent]()), driverEngine(t, driverConfig()), realNow())
	if rt.sleeps.Load() < 1 {
		t.Fatal("a closed mic must not end the call")
	}
	if !anyStun(transport.snapshot(), stun.MsgAllocateRequest) {
		t.Fatal("the call must still start with a dead mic")
	}
}

func racingClock() func() stats.Millis {
	var clock atomic.Uint64
	return func() stats.Millis { return clock.Add(1000) - 1000 }
}

func TestRelayFloodDoesNotStarveTheTimer(t *testing.T) {
	transport := &recordingRelayTransport{}
	r := newTestRelay()
	for i := 0; i < 40; i++ {
		r.packet([]byte{0, 0, 0, 0})
	}
	r.disconnected()
	speaker := NewUnboundedMailbox[[]int16]()
	runDriver(t, pendingRuntime{}, transport, r.ch, testChannels(NewUnboundedMailbox[[]int16](), speaker, NewUnboundedMailbox[CallEvent]()), driverEngine(t, driverConfig()), racingClock())
	if speaker.Len() == 0 {
		t.Fatal("the playout timer must keep firing during a relay flood")
	}
}

func TestMicFloodDoesNotStarveTheTimer(t *testing.T) {
	transport := &failAfterTransport{failAfter: 60}
	r := newTestRelay()
	mic := NewUnboundedMailbox[[]int16]()
	tone := make([]int16, 960)
	for i := range tone {
		tone[i] = int16(i%200) - 99
	}
	for i := 0; i < 300; i++ {
		mic.TrySend(tone)
	}
	speaker := NewUnboundedMailbox[[]int16]()
	runDriver(t, pendingRuntime{}, transport, r.ch, testChannels(mic, speaker, NewUnboundedMailbox[CallEvent]()), driverEngine(t, driverConfig()), racingClock())
	if speaker.Len() == 0 {
		t.Fatal("the playout timer must keep firing during a mic flood")
	}
}

func TestAllocateErrorEndsRunCall(t *testing.T) {
	transport := &recordingRelayTransport{}
	r := newTestRelay()
	events := NewUnboundedMailbox[CallEvent]()
	eng := driverEngine(t, driverConfig())
	eng.Start(0, 0)
	allocation, ok := eng.PollOutput().(TransmitOutput)
	if !ok {
		t.Fatal("expected initial allocation")
	}
	raw, _ := stun.TransactionID(allocation.Packet)
	var transactionID [12]byte
	copy(transactionID[:], raw)
	errAttr := []byte{0x00, 0x09, 0x00, 0x04, 0x00, 0x00, 4, 86}
	r.packet(stun.EncodeRequest(stun.MsgAllocateError, transactionID, errAttr, nil, false))
	runDriver(t, pendingRuntime{}, transport, r.ch, testChannels(NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[[]int16](), events), eng, realNow())
	if !containsEvent(drainEvents(events), RelayAllocateFailedEvent{Code: 486}) {
		t.Fatal("the terminal RelayAllocateFailed must be delivered before teardown")
	}
}

type peerSim struct {
	pipe               *MediaPipeline
	enc                *mlow.Encoder
	allocates          int
	stopAfterAllocates int
}

type fakeRelayTransport struct {
	relay.NoReconnect
	t      *testing.T
	events *testRelay
	mu     sync.Mutex
	sent   [][]byte
	peer   *peerSim
}

func (f *fakeRelayTransport) Send(_ context.Context, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, data)
	success, isAllocate := allocateSuccessFor(data)
	if !isAllocate {
		return nil
	}
	f.peer.allocates++
	if f.peer.allocates == 1 {
		f.events.packet(success)
		for n := uint32(0); n < 2; n++ {
			tone := make([]float32, 960)
			for i := range tone {
				tone[i] = float32(0.3 * math.Sin((float64(i)+float64(n*960))*0.07))
			}
			frame, err := f.peer.enc.Encode(tone)
			if err != nil {
				return err
			}
			f.events.packet(f.peer.pipe.ProtectAudio(frame))
		}
	} else if f.peer.allocates >= f.peer.stopAfterAllocates {
		f.events.disconnected()
	}
	return nil
}

func (f *fakeRelayTransport) Disconnect(context.Context) {}

func mirroredPeerPipe(t *testing.T, cfg CallConfig) *MediaPipeline {
	t.Helper()
	return mustPipeline(t, MediaPipelineParams{
		CallKey:          cfg.CallKey,
		SelfLID:          cfg.PeerLID,
		PeerLID:          cfg.SelfLID,
		SSRC:             cfg.SSRC,
		SamplesPerPacket: cfg.Audio.Format.RTPTimestampStep,
		WarpMITagLen:     cfg.WarpMITagLen,
	})
}

func peakOf(speaker *Mailbox[[]int16]) int {
	peak := 0
	for {
		frame, err := speaker.TryRecv()
		if err != nil {
			return peak
		}
		for _, s := range frame {
			v := int(s)
			if v < 0 {
				v = -v
			}
			peak = max(peak, v)
		}
	}
}

func TestFullMediaPathOverFakeRelay(t *testing.T) {
	var clock atomic.Uint64
	r := newTestRelay()
	cfg := driverConfig()
	fake := &fakeRelayTransport{t: t, events: r, peer: &peerSim{pipe: mirroredPeerPipe(t, cfg), enc: mlow.NewEncoder(), stopAfterAllocates: 2}}
	mic := NewUnboundedMailbox[[]int16]()
	tone := make([]int16, cfg.Audio.Format.SamplesPerFrame)
	for i := range tone {
		tone[i] = int16(8000 * math.Sin(float64(i)*0.1))
	}
	mic.TrySend(tone)
	speaker := NewUnboundedMailbox[[]int16]()
	events := NewUnboundedMailbox[CallEvent]()
	runDriver(t, virtualTimeRuntime{clock: &clock}, fake, r.ch, testChannels(mic, speaker, events), driverEngine(t, cfg), func() stats.Millis { return clock.Load() })
	if !containsEvent(drainEvents(events), RelayAllocatedEvent{}) {
		t.Fatal("the allocate handshake must surface RelayAllocated")
	}
	fake.mu.Lock()
	sent := append([][]byte(nil), fake.sent...)
	fake.mu.Unlock()
	allocates, rtp := 0, 0
	for _, packet := range sent {
		if isStunType(packet, stun.MsgAllocateRequest) {
			allocates++
		}
		if media.ClassifyRelayPacket(packet) == media.RelayPacketRTP {
			rtp++
		}
	}
	if allocates < 2 || rtp < 1 {
		t.Fatalf("allocates %d rtp %d", allocates, rtp)
	}
	if peakOf(speaker) == 0 {
		t.Fatal("peer RTP must decode to audible playout end-to-end")
	}
}

func TestWedgedSendDoesNotFreezeInboundPlayout(t *testing.T) {
	cfg := driverConfig()
	peer := mirroredPeerPipe(t, cfg)
	enc := mlow.NewEncoder()
	r := newTestRelay()
	for n := uint32(0); n < 6; n++ {
		tone := make([]float32, 960)
		for i := range tone {
			tone[i] = float32(0.3 * math.Sin((float64(i)+float64(n*960))*0.05))
		}
		frame, err := enc.Encode(tone)
		if err != nil {
			t.Fatal(err)
		}
		r.packet(peer.ProtectAudio(frame))
	}
	var clock atomic.Uint64
	speaker := NewUnboundedMailbox[[]int16]()
	runBounded(t, 5*time.Second, func() {
		runCallWithClock(context.Background(), drivingRuntime{clock: &clock, relay: r, closeAt: 500}, wedgedTransport{}, r.ch, testChannels(NewUnboundedMailbox[[]int16](), speaker, NewUnboundedMailbox[CallEvent]()), driverEngine(t, cfg), func() stats.Millis { return clock.Load() })
	})
	if peakOf(speaker) == 0 {
		t.Fatal("inbound audio must play out while transport.send() is wedged")
	}
}

func makeAU(n int) []byte {
	au := []byte{0, 0, 0, 1, 0x65}
	for i := 0; i < n; i++ {
		au = append(au, byte(i%251))
	}
	return au
}

func peerVideoPipe(t *testing.T, cfg CallConfig) *VideoPipeline {
	t.Helper()
	v, ok := NewVideoPipeline(VideoPipelineParams{
		CallKey:      cfg.CallKey,
		SelfLID:      cfg.PeerLID,
		PeerLID:      cfg.SelfLID,
		SSRC:         stun.DeriveVideoParticipantSSRC(cfg.CallID, stun.FormatE2ESRTPParticipantID(cfg.PeerLID)),
		TSStride:     media.VideoTSStride15FPS,
		WarpMITagLen: cfg.WarpMITagLen,
	})
	if !ok {
		t.Fatal("peer video pipeline")
	}
	return v
}

func TestDriveLoopRoutesVideoBothWays(t *testing.T) {
	r := newTestRelay()
	var clock atomic.Uint64
	transport := &recordingRelayTransport{answers: r}
	cfg := driverConfig()
	peer := peerVideoPipe(t, cfg)
	peerAU := makeAU(2000)
	for _, packet := range peer.ProtectVideo(peerAU) {
		r.packet(packet)
	}
	videoIn := NewUnboundedMailbox[[]byte]()
	timed := NewUnboundedMailbox[VideoInput]()
	videoOut := NewUnboundedMailbox[h264.VideoFrame]()
	ctlTx, ctlRx := NewVideoControlChannel()
	for _, control := range []VideoControl{SimpleVideoControl(VideoControlDisableKeepLegacy), SetInputGenerationControl(7), SetTimestampStrideControl(4500), SimpleVideoControl(VideoControlEnable), SetOrientationControl(1)} {
		if !ctlTx.Send(control) {
			t.Fatal("control send")
		}
	}
	ourAU := makeAU(3000)
	videoIn.TrySend(ourAU)
	videoIn.TrySend(ourAU)
	timed.TrySend(VideoInput{Data: ourAU, Timestamp: 9000, Generation: 7})
	timed.TrySend(VideoInput{Data: ourAU, Timestamp: 18000, Generation: 7})
	for i := 0; i < 64; i++ {
		timed.TrySend(VideoInput{Data: ourAU, Timestamp: 9000, Generation: 6})
	}
	channels := CallChannels{
		Mic:             NewUnboundedMailbox[[]int16](),
		Speaker:         NewUnboundedMailbox[[]int16](),
		EncodedAudioIn:  NewUnboundedMailbox[[]byte](),
		EncodedAudioOut: NewUnboundedMailbox[EncodedAudioFrame](),
		Events:          NewUnboundedMailbox[CallEvent](),
		VideoIn:         videoIn,
		TimedVideoIn:    timed,
		VideoOut:        videoOut,
		VideoCtl:        ctlRx,
		MediaStats:      &stats.MediaStatsCell{},
	}
	drive := startObservedDrive(pendingRuntime{}, transport, r.ch, channels, driverEngine(t, cfg), func() stats.Millis { return clock.Load() })
	drive.waitIdle(t)
	for _, packet := range transport.snapshot() {
		if isH264(packet) {
			t.Fatal("both pre-allocation input queues must be retired before publishing readiness")
		}
	}
	videoIn.TrySend(ourAU)
	videoIn.TrySend(ourAU)
	for _, timestamp := range []uint32{9000, 18000} {
		timed.TrySend(VideoInput{Data: ourAU, Timestamp: timestamp, Generation: 7})
	}
	drive.proceed()
	drive.waitIdle(t)
	r.close()
	drive.proceed()
	drive.finish(t)
	var frames []h264.VideoFrame
	for {
		frame, err := videoOut.TryRecv()
		if err != nil {
			break
		}
		frames = append(frames, frame)
	}
	if len(frames) != 1 || string(frames[0].Data) != string(peerAU) || !frames[0].Keyframe || frames[0].Orientation != 0 {
		t.Fatalf("frames %d", len(frames))
	}
	var markers []uint32
	video := 0
	for _, packet := range transport.snapshot() {
		header, ok := media.ParseRTPHeader(packet)
		if !ok || header.PayloadType != media.RTPPayloadTypeH264 {
			continue
		}
		video++
		if header.Marker {
			markers = append(markers, header.Timestamp)
		}
	}
	if video != 16 {
		t.Fatalf("video packets %d", video)
	}
	sortU32(markers)
	if len(markers) != 4 || markers[0] != 0 || markers[1] != 4500 || markers[2] != 9000 || markers[3] != 18000 {
		t.Fatalf("markers %v", markers)
	}
}

func sortU32(v []uint32) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

func driverAllocatedVideoEngine(t *testing.T) *CallEngine {
	t.Helper()
	cfg := driverConfig()
	cfg.EnableVideo = true
	eng := driverEngine(t, cfg)
	eng.Start(0, 0)
	for {
		if transmit, ok := eng.PollOutput().(TransmitOutput); ok {
			success, isAllocate := allocateSuccessFor(transmit.Packet)
			if !isAllocate {
				t.Fatal("first transmit is the allocate")
			}
			eng.HandleInput(0, RelayPacketInput{Packet: success})
			return eng
		}
	}
}

func fecHeaders(packets [][]byte) []media.RTPHeader {
	var out []media.RTPHeader
	for _, packet := range packets {
		if header, ok := media.ParseRTPHeader(packet); ok && header.PayloadType == media.RTPPayloadTypeVideoFEC {
			out = append(out, header)
		}
	}
	return out
}

func TestAVideoDisableRetiresCarriedFECWithoutReusingItsStream(t *testing.T) {
	eng := driverAllocatedVideoEngine(t)
	fec := media.DefaultVideoFECConfig()
	fec.CleanGroup = 2
	fec.CleanInterleave = 1
	eng.SetVideoFEC(fec)
	r := newTestRelay()
	channels := testChannels(NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[CallEvent]())
	videoIn := NewUnboundedMailbox[[]byte]()
	controlTx, controlRx := NewVideoControlChannel()
	channels.VideoIn = videoIn
	channels.VideoCtl = controlRx
	transport := &recordingRelayTransport{}
	drive := startObservedDrive(pendingRuntime{}, transport, r.ch, channels, eng, func() stats.Millis { return 0 })
	drive.waitIdle(t)
	au := []byte{0, 0, 0, 1, 0x65, 1, 2, 3}
	for i := 0; i < 3; i++ {
		videoIn.TrySend(au)
		drive.proceed()
		drive.waitIdle(t)
	}
	controlTx.Send(SimpleVideoControl(VideoControlDisable))
	controlTx.Send(SimpleVideoControl(VideoControlEnable))
	drive.proceed()
	drive.waitIdle(t)
	videoIn.TrySend(au)
	drive.proceed()
	drive.waitIdle(t)
	if got := len(fecHeaders(transport.snapshot())); got != 1 {
		t.Fatalf("the retired frame cannot complete the new group: %d", got)
	}
	videoIn.TrySend(au)
	drive.proceed()
	drive.waitIdle(t)
	repairs := fecHeaders(transport.snapshot())
	if len(repairs) != 2 || repairs[1].SequenceNumber != 2 {
		t.Fatalf("repairs %d", len(repairs))
	}
	r.close()
	drive.proceed()
	drive.finish(t)
}

func TestFECStatsCountOnlySuccessfulTransportWrites(t *testing.T) {
	for _, failAfter := range []int{0, 10, math.MaxInt} {
		var clock atomic.Uint64
		r := newTestRelay()
		transport := &failAfterTransport{failAfter: failAfter}
		eng := driverAllocatedVideoEngine(t)
		au := append([]byte{0, 0, 0, 1, 0x65}, bytesRepeat(1, 20_000)...)
		eng.HandleInput(1, VideoFrameInput{AccessUnit: au})
		channels := testChannels(NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[[]int16](), NewUnboundedMailbox[CallEvent]())
		cell := channels.MediaStats
		rt := &scheduleRuntime{clock: &clock, relay: r, horizonMs: 5000}
		runDriver(t, rt, transport, r.ch, channels, eng, func() stats.Millis { return clock.Load() })
		sent := transport.snapshot()
		if failAfter < len(sent) {
			sent = sent[:failAfter]
		}
		fec := fecHeaders(sent)
		var fecBytes uint64
		for _, packet := range sent {
			if header, ok := media.ParseRTPHeader(packet); ok && header.PayloadType == media.RTPPayloadTypeVideoFEC {
				fecBytes += uint64(len(packet))
			}
		}
		snapshot := cell.Snapshot()
		if int(snapshot.VideoFECSent) != len(fec) || snapshot.VideoFECBytesSent != fecBytes {
			t.Fatalf("fail after %d: stats %d/%d, wire %d/%d", failAfter, snapshot.VideoFECSent, snapshot.VideoFECBytesSent, len(fec), fecBytes)
		}
	}
}
