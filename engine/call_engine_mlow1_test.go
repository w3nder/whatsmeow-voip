package engine

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/w3nder/whatsmeow-voip/mlow"
	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/stun"
)

func TestCallConfigDebugRedactsKeyMaterial(t *testing.T) {
	cfg := mConfig(true)
	for _, dbg := range []string{fmt.Sprintf("%v", cfg), fmt.Sprintf("%#v", cfg), fmt.Sprintf("%+v", cfg)} {
		for _, want := range []string{`call_key: "[redacted]"`, `integrity_key: "[redacted]"`, `relay_token: "[redacted]"`, `auth_token: "[redacted]"`, `call_id: "CID"`} {
			if !strings.Contains(dbg, want) {
				t.Fatalf("missing %s in %s", want, dbg)
			}
		}
		for _, leak := range []string{"[0 1 2 3", "[0, 1, 2, 3", "114 101 108", "114, 101, 108", "[171 171", "[171, 171", "[205 205", "[205, 205", "relay-key"} {
			if strings.Contains(dbg, leak) {
				t.Fatalf("leaked %s", leak)
			}
		}
	}
}

func testRelayData() *relay.Data {
	ip := "203.0.113.7"
	return &relay.Data{
		RelayKeyASCII: []byte("relay-key"),
		WarpMITagLen:  u32p(4),
		RelayTokens:   [][]byte{bytesRepeat(0xAB, 16)},
		Endpoints: []relay.Endpoint{{
			RelayID:     1,
			RelayName:   "gru1c02",
			TokenID:     0,
			AuthTokenID: 1,
			Addresses:   []relay.Address{{Protocol: 0, IPv4: &ip, Port: 3478}},
		}},
	}
}

func TestForIncomingBuildsConfigFromRelay(t *testing.T) {
	data := testRelayData()
	cfg, err := CallConfigForIncoming("CID", mSelfLID, mPeerLID, mCallKey(), data)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RelayIP != "203.0.113.7" || cfg.RelayPort != 3478 || !bytes.Equal(cfg.RelayToken, bytesRepeat(0xAB, 16)) || !bytes.Equal(cfg.IntegrityKey, []byte("relay-key")) {
		t.Fatalf("%v", cfg)
	}
	if cfg.Direction != signaling.CallDirectionIncoming || !cfg.EnableMedia || !cfg.EnableSframe {
		t.Fatal("direction/flags")
	}
	if cfg.SSRC != stun.DeriveWasmParticipantSSRC("CID", stun.FormatE2ESRTPParticipantID(mSelfLID), 0) {
		t.Fatal("ssrc")
	}
	noKey := *testRelayData()
	noKey.RelayKeyASCII = nil
	if _, err := CallConfigForIncoming("CID", mSelfLID, mPeerLID, mCallKey(), &noKey); !errors.Is(err, &SetupError{Kind: SetupNoIntegrityKey}) {
		t.Fatal(err)
	}
	noEP := *testRelayData()
	noEP.Endpoints = nil
	if _, err := CallConfigForIncoming("CID", mSelfLID, mPeerLID, mCallKey(), &noEP); !errors.Is(err, &SetupError{Kind: SetupNoRelayEndpoint}) {
		t.Fatal(err)
	}
	emptyToken := *testRelayData()
	emptyToken.RelayTokens = [][]byte{{}}
	if _, err := CallConfigForIncoming("CID", mSelfLID, mPeerLID, mCallKey(), &emptyToken); !errors.Is(err, &SetupError{Kind: SetupNoRelayToken, TokenID: 0}) {
		t.Fatal(err)
	}
}

func TestForOutgoingBuildsConfigFromRelay(t *testing.T) {
	cfg, err := CallConfigForOutgoing("CID", mSelfLID, mPeerLID, mCallKey(), testRelayData())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Direction != signaling.CallDirectionOutgoing || cfg.RelayIP != "203.0.113.7" || cfg.RelayPort != 3478 {
		t.Fatal("endpoint")
	}
	if !bytes.Equal(cfg.RelayToken, bytesRepeat(0xAB, 16)) || !bytes.Equal(cfg.IntegrityKey, []byte("relay-key")) || !bytes.Equal(cfg.CallKey, mCallKey()) {
		t.Fatal("material")
	}
	if !cfg.EnableMedia || !cfg.EnableSframe {
		t.Fatal("flags")
	}
	if cfg.SSRC != stun.DeriveWasmParticipantSSRC("CID", stun.FormatE2ESRTPParticipantID(mSelfLID), 0) {
		t.Fatal("ssrc")
	}
	noKey := *testRelayData()
	noKey.RelayKeyASCII = nil
	if _, err := CallConfigForOutgoing("CID", mSelfLID, mPeerLID, mCallKey(), &noKey); !errors.Is(err, &SetupError{Kind: SetupNoIntegrityKey}) {
		t.Fatal(err)
	}
}

func allZero(s []int16) bool {
	for _, v := range s {
		if v != 0 {
			return false
		}
	}
	return true
}

func TestPlayoutPrimesToTargetBeforeAudio(t *testing.T) {
	var buf []int16
	priming := true
	var ticks uint32
	_, ceiling := playoutBounds(opusFrameSamps60ms)
	feedFrame(&buf)
	if !allZero(drainPlayout(&buf, &priming, &ticks, opusFrameSamps60ms, ceiling)) {
		t.Fatal("below the prebuffer target playout primes with silence")
	}
	if len(buf) != 960 {
		t.Fatal("priming must not consume the buffer")
	}
	feedFrame(&buf)
	if allZero(drainPlayout(&buf, &priming, &ticks, opusFrameSamps60ms, ceiling)) {
		t.Fatal("at the prebuffer target playout starts real audio")
	}
}

func TestASmallerPacketDoesNotTrimTheExistingBacklog(t *testing.T) {
	const big, small = 1920, 960
	_, bigCap := playoutBounds(big)
	_, smallCap := playoutBounds(small)
	if smallCap >= bigCap {
		t.Fatal("the premise: the ceiling really does shrink")
	}
	c := bigCap
	queued := smallCap + 480
	if queued > bigCap {
		t.Fatal("premise")
	}
	c = effectivePlayoutCap(c, small, queued)
	if c < queued {
		t.Fatalf("shrinking to %d would discard %d queued samples", c, queued-c)
	}
	c = effectivePlayoutCap(c, small, smallCap-320)
	if c != smallCap {
		t.Fatal("the ceiling must not stay large forever")
	}
}

func TestPlayoutScalesItsCushionToThePeerPacket(t *testing.T) {
	const p = 1920
	feed := func(b *[]int16) {
		for i := 0; i < p; i++ {
			*b = append(*b, int16(i%200)-99)
		}
	}
	var buf []int16
	priming := true
	var ticks uint32
	_, ceiling := playoutBounds(p)
	feed(&buf)
	if !allZero(drainPlayout(&buf, &priming, &ticks, p, ceiling)) {
		t.Fatal("a single 120ms packet is a zero cushion; playout must keep priming")
	}
	feed(&buf)
	before := len(buf)
	drainPlayout(&buf, &priming, &ticks, p, ceiling)
	if len(buf)+playoutDrain < before {
		t.Fatalf("the latency ceiling trimmed the 120ms cushion: %d -> %d", before, len(buf))
	}
	if priming {
		t.Fatal("two packets is the cushion; playout must start")
	}
}

func TestAShrinkingPacketCadenceGivesTheLatencyBack(t *testing.T) {
	const big, small = 1920, 960
	_, bigCap := playoutBounds(big)
	_, smallCap := playoutBounds(small)
	if smallCap >= bigCap {
		t.Fatal("premise")
	}
	queued := bigCap
	c := bigCap
	steps := 0
	for c > smallCap {
		next := effectivePlayoutCap(c, small, queued)
		if next >= c {
			t.Fatalf("the ceiling has to keep falling, stuck at %d", c)
		}
		if c-next > small {
			t.Fatal("and fall by at most one packet at a time")
		}
		c = next
		steps++
		if steps >= 100 {
			t.Fatal("convergence must be quick")
		}
	}
	if c != smallCap {
		t.Fatal("it settles exactly on the new target")
	}
	if effectivePlayoutCap(smallCap, big, queued) != bigCap {
		t.Fatal("grow immediately")
	}
	if effectivePlayoutCap(bigCap, small, 0) != smallCap {
		t.Fatal("fits at once")
	}
}

func TestPlayoutPrebufferAbsorbsInterArrivalJitter(t *testing.T) {
	arrivals := map[int]bool{0: true, 3: true, 7: true, 9: true, 12: true, 16: true, 18: true, 21: true, 25: true, 27: true, 30: true}
	const ticks = 34
	midstreamSilence := func(frames []bool) int {
		first, last := -1, -1
		for i, r := range frames {
			if r {
				if first < 0 {
					first = i
				}
				last = i
			}
		}
		if first < 0 {
			return 0
		}
		n := 0
		for i := first; i <= last; i++ {
			if !frames[i] {
				n++
			}
		}
		return n
	}
	floorDrain := func(j *[]int16) []int16 {
		take := min(len(*j), playoutDrain)
		f := append([]int16(nil), (*j)[:take]...)
		*j = (*j)[take:]
		for len(f) < playoutDrain {
			f = append(f, 0)
		}
		return f
	}
	var oldBuf []int16
	oldReal := make([]bool, ticks)
	for tk := 0; tk < ticks; tk++ {
		if arrivals[tk] {
			feedFrame(&oldBuf)
		}
		oldReal[tk] = !allZero(floorDrain(&oldBuf))
	}
	if midstreamSilence(oldReal) == 0 {
		t.Fatal("schedule must stress the buffer")
	}
	var buf []int16
	priming := true
	var primingTicks uint32
	_, ceiling := playoutBounds(opusFrameSamps60ms)
	real := make([]bool, ticks)
	for tk := 0; tk < ticks; tk++ {
		if arrivals[tk] {
			feedFrame(&buf)
		}
		real[tk] = !allZero(drainPlayout(&buf, &priming, &primingTicks, opusFrameSamps60ms, ceiling))
	}
	if midstreamSilence(real) != 0 {
		t.Fatal("prebuffer must absorb the inter-arrival jitter with no mid-stream silence")
	}
}

func TestBadEndpointRejected(t *testing.T) {
	cfg := mConfig(true)
	cfg.RelayIP = "not-an-ip"
	if _, err := NewCallEngine(cfg, seqTx()); !errors.Is(err, ErrBadEndpoint) {
		t.Fatal(err)
	}
}

func TestShortCallKeyRejected(t *testing.T) {
	cfg := mConfig(true)
	cfg.CallKey = make([]byte, 16)
	if _, err := NewCallEngine(cfg, seqTx()); !errors.Is(err, ErrBadCallKey) {
		t.Fatal(err)
	}
}

func TestStartEmitsAllocateAndArmsPlayoutFirst(t *testing.T) {
	eng := mEngine(t, true)
	if _, ok := eng.PollTimeout(); ok {
		t.Fatal("no deadline before start")
	}
	eng.Start(0, 0)
	outs, deadline := mDrain(eng)
	if countTransmits(outs) != 1 || !isTransmit(outs[0]) || deadline != PlayoutMS {
		t.Fatal("allocate then playout")
	}
	if d, ok := eng.PollTimeout(); !ok || d != PlayoutMS {
		t.Fatal(d)
	}
}

func TestControlPlaneOnlyArmsKeepaliveNoPlayout(t *testing.T) {
	eng := mEngine(t, false)
	eng.Start(0, 0)
	outs, deadline := mDrain(eng)
	if countTransmits(outs) != 1 || deadline != keepaliveMS {
		t.Fatal(deadline)
	}
	frame := make([]int16, mSamples)
	for i := range frame {
		frame[i] = 1234
	}
	eng.HandleInput(5, MicFrameInput{PCM: frame})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("no media plane")
	}
}

func TestKeepaliveFiresAllocateAndPing(t *testing.T) {
	eng := mEngine(t, false)
	eng.Start(0, 0)
	mDrain(eng)
	eng.HandleInput(keepaliveMS, TimeoutInput{})
	outs, deadline := mDrain(eng)
	if countTransmits(outs) != 2 || deadline != 2*keepaliveMS {
		t.Fatal(countTransmits(outs), deadline)
	}
}

func TestPlayoutEmitsSilenceEveryTick(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	eng.HandleInput(PlayoutMS, TimeoutInput{})
	outs, deadline := mDrain(eng)
	if len(outs) != 1 {
		t.Fatalf("expected one Playout, got %v", outs)
	}
	p, ok := outs[0].(PlayoutOutput)
	if !ok || len(p.PCM) != playoutDrain || !allZero(p.PCM) {
		t.Fatal("no audio fed yet -> silence")
	}
	if deadline != 2*PlayoutMS {
		t.Fatal(deadline)
	}
}

func TestBindingRequestGetsBindingSuccess(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	var tx [12]byte
	for i := range tx {
		tx[i] = 7
	}
	eng.HandleInput(1, RelayPacketInput{Packet: stun.EncodeRequest(stun.MsgBindingRequest, tx, nil, nil, false)})
	packets := transmits(mOutputs(eng))
	if len(packets) != 1 {
		t.Fatal("exactly one binding-success reply")
	}
	if mt, ok := stun.MessageType(packets[0]); !ok || mt != stun.MsgBindingSuccess {
		t.Fatal(mt)
	}
}

func TestAllocateSuccessEmitsEventOnce(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	ok := allocationSuccess(t, eng)
	eng.HandleInput(1, RelayPacketInput{Packet: ok})
	if countEvents[RelayAllocatedEvent](mOutputs(eng)) != 1 || !eng.IsAllocated() {
		t.Fatal("allocated once")
	}
	eng.HandleInput(2, RelayPacketInput{Packet: ok})
	if len(events(mOutputs(eng))) != 0 {
		t.Fatal("A second success does not re-emit")
	}
}

func mOutgoingEngine(t *testing.T) *CallEngine {
	cfg := mConfig(true)
	cfg.Direction = signaling.CallDirectionOutgoing
	return mEngineFrom(t, cfg)
}

func TestDirectMediaConnectedRequiresAcceptAndAllocationInEitherOrder(t *testing.T) {
	for _, acceptFirst := range []bool{false, true} {
		eng := mOutgoingEngine(t)
		eng.Start(0, 0)
		mDrain(eng)
		if acceptFirst {
			if !eng.AcceptPeerAnswer(1, mPeerLID) || connectedCount(mOutputs(eng)) != 0 {
				t.Fatal("accept first")
			}
		}
		success := allocationSuccess(t, eng)
		eng.HandleInput(2, RelayPacketInput{Packet: success})
		want := 0
		if acceptFirst {
			want = 1
		}
		if connectedCount(mOutputs(eng)) != want {
			t.Fatal("after allocation")
		}
		if !acceptFirst {
			if !eng.AcceptPeerAnswer(3, mPeerLID) || connectedCount(mOutputs(eng)) != 1 {
				t.Fatal("accept after")
			}
		}
		if !eng.AcceptPeerAnswer(4, mPeerLID) {
			t.Fatal("accept again")
		}
		eng.HandleInput(4, RelayPacketInput{Packet: success})
		if connectedCount(mOutputs(eng)) != 0 {
			t.Fatal("connected is one-shot")
		}
	}
}

func TestSeparateAnswerAndRekeyRequireBothFactsInEitherOrder(t *testing.T) {
	for _, answerFirst := range []bool{false, true} {
		eng := mOutgoingEngine(t)
		eng.Start(0, 0)
		mDrain(eng)
		eng.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, eng)})
		if connectedCount(mOutputs(eng)) != 0 {
			t.Fatal("not yet")
		}
		if answerFirst {
			eng.PeerAnswered(2)
		} else if !eng.RekeyRecv(mPeerLID) {
			t.Fatal("rekey")
		}
		if connectedCount(mOutputs(eng)) != 0 {
			t.Fatal("one fact")
		}
		if answerFirst {
			if !eng.RekeyRecv(mPeerLID) {
				t.Fatal("rekey")
			}
		} else {
			eng.PeerAnswered(3)
		}
		if connectedCount(mOutputs(eng)) != 1 {
			t.Fatal("both facts")
		}
	}
}

func TestAnsweredWithoutASuccessfulRekeyNeverAnnouncesReadiness(t *testing.T) {
	eng := mOutgoingEngine(t)
	eng.Start(0, 0)
	mDrain(eng)
	eng.PeerAnswered(1)
	eng.media.callKey = eng.media.callKey[:0]
	if eng.RekeyRecv(mPeerLID) {
		t.Fatal("rekey must fail")
	}
	eng.HandleInput(2, RelayPacketInput{Packet: allocationSuccess(t, eng)})
	if connectedCount(mOutputs(eng)) != 0 {
		t.Fatal("never connected")
	}
}

func TestIncomingMediaConnectedRequiresAConstructedMediaPlane(t *testing.T) {
	for _, withMedia := range []bool{false, true} {
		eng := mEngine(t, withMedia)
		eng.Start(0, 0)
		mDrain(eng)
		eng.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, eng)})
		want := 0
		if withMedia {
			want = 1
		}
		if connectedCount(mOutputs(eng)) != want {
			t.Fatal(withMedia)
		}
	}
}

func TestFailedReceiveRekeyNeverConnectsAnOutgoingCall(t *testing.T) {
	eng := mOutgoingEngine(t)
	eng.Start(0, 0)
	mDrain(eng)
	eng.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, eng)})
	if connectedCount(mOutputs(eng)) != 0 {
		t.Fatal("not yet")
	}
	eng.media.callKey = eng.media.callKey[:0]
	if eng.AcceptPeerAnswer(2, mPeerLID) {
		t.Fatal("accept must fail")
	}
	if connectedCount(mOutputs(eng)) != 0 || eng.peerHasAnswered {
		t.Fatal("never connected")
	}
}

func TestMicDropsWrongLengthFrames(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	eng.HandleInput(1, MicFrameInput{PCM: make([]int16, 480)})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("a short muted frame must be dropped")
	}
	eng.HandleInput(2, MicFrameInput{PCM: nil})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("an empty frame must be dropped")
	}
	eng.HandleInput(3, MicFrameInput{PCM: make([]int16, mSamples)})
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("a 960-sample muted frame transmits DTX")
	}
}

func TestMicMuteEmitsDTXKeepaliveNotAGap(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	peer := mPeerPipeline(t)
	for k := stats.Millis(1); k <= 5; k++ {
		eng.HandleInput(k, MicFrameInput{PCM: make([]int16, mSamples)})
		packets := transmits(mOutputs(eng))
		if len(packets) != 1 {
			t.Fatalf("muted tick %d must transmit DTX, not skip", k)
		}
		_, payload, ok := peer.UnprotectAudio(packets[0])
		if !ok || len(payload) != 1 || payload[0] != 0x90 {
			t.Fatal("muted frame payload is the mlow DTX token")
		}
	}
	tone := make([]int16, mSamples)
	for i := range tone {
		tone[i] = int16(8000 * math.Sin(float64(float32(i)*0.1)))
	}
	eng.HandleInput(6, MicFrameInput{PCM: tone})
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("tone")
	}
}

func TestInboundRTPDecodesIntoPlayout(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	peerTx := mPeerPipeline(t)
	enc := mlow.NewEncoder()
	for n := uint32(0); n < 2; n++ {
		eng.HandleInput(1, RelayPacketInput{Packet: peerTx.ProtectAudio(mEncode(t, enc, mTone(n, 0.07)))})
	}
	var peak int16
	for k := stats.Millis(1); k <= 8; k++ {
		eng.HandleInput(k*PlayoutMS, TimeoutInput{})
		peak = max(peak, playoutPeak(mOutputs(eng)))
	}
	if peak <= 0 {
		t.Fatal("decoded peer audio must reach the playout buffer")
	}
}

func TestRekeyRecvSwitchesInboundToAnsweringDevice(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	answering := "222222222222222:2@lid"
	answerer := mustPipeline(t, MediaPipelineParams{CallKey: mCallKey(), SelfLID: answering, PeerLID: mSelfLID, SSRC: mSSRC, SamplesPerPacket: mSamples, WarpMITagLen: 4})
	enc := mlow.NewEncoder()
	for n := uint32(0); n < 2; n++ {
		eng.HandleInput(1, RelayPacketInput{Packet: answerer.ProtectAudio(mEncode(t, enc, mTone(n, 0.07)))})
		mDrain(eng)
	}
	if !eng.RekeyRecv(answering) {
		t.Fatal("rekey")
	}
	for n := uint32(2); n < 4; n++ {
		eng.HandleInput(1, RelayPacketInput{Packet: answerer.ProtectAudio(mEncode(t, enc, mTone(n, 0.07)))})
		mDrain(eng)
	}
	var peak int16
	for k := stats.Millis(1); k <= 8; k++ {
		eng.HandleInput(k*PlayoutMS, TimeoutInput{})
		peak = max(peak, playoutPeak(mOutputs(eng)))
	}
	if peak <= 0 {
		t.Fatal("after rekey the answering device's audio must reach playout")
	}
}

func TestMergedDeadlineIsTheNearerOfKeepaliveAndPlayout(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	if d, ok := eng.PollTimeout(); !ok || d != PlayoutMS {
		t.Fatal(d)
	}
}

func TestInboundBurstKeepsJitterBounded(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	peerTx := mPeerPipeline(t)
	enc := mlow.NewEncoder()
	for n := uint32(0); n < 200; n++ {
		eng.HandleInput(1, RelayPacketInput{Packet: peerTx.ProtectAudio(mEncode(t, enc, mTone(n, 0.05)))})
		mDrain(eng)
	}
	if eng.jitterLen() > playoutCap {
		t.Fatalf("feed-side jitter must stay <= PLAYOUT_CAP, got %d", eng.jitterLen())
	}
}

func TestAPeerThatDoesNotSframeWrapIsNotAnAuthenticationFailure(t *testing.T) {
	cfg := mConfig(true)
	cfg.EnableSframe = true
	eng := mEngineFrom(t, cfg)
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	peerTx := mPeerPipeline(t)
	for n := byte(0); n < 5; n++ {
		eng.HandleInput(stats.Millis(n)+1, RelayPacketInput{Packet: peerTx.ProtectAudio([]byte{0x50, 1, 2, n})})
		mDrain(eng)
	}
	if eng.MediaStats().RTPReceived != 5 {
		t.Fatal("the packets authenticated")
	}
	if eng.MediaStats().SFrameDecryptFailed != 0 {
		t.Fatal("an unwrapped frame is not a tag that failed")
	}
}

func TestAnRTPShapedPacketTooShortToParseIsCounted(t *testing.T) {
	eng := mAllocatedEngine(t)
	for n := byte(0); n < 5; n++ {
		eng.HandleInput(stats.Millis(n)+1, RelayPacketInput{Packet: []byte{0x80, 0x78, n}})
		mDrain(eng)
	}
	s := eng.MediaStats()
	if s.RelayPacketUnclassified != 5 || s.RTPReceived != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestAnUnexpectedPayloadTypeIsCountedRatherThanSilentlyDropped(t *testing.T) {
	eng := mAllocatedEngine(t)
	peerTx := mPeerPipeline(t)
	packet := peerTx.ProtectAudio([]byte{0x50, 1, 2, 3})
	packet[1] = (packet[1] & 0x80) | 99
	eng.HandleInput(1, RelayPacketInput{Packet: packet})
	mDrain(eng)
	s := eng.MediaStats()
	if s.RTPPayloadTypeUnexpected != 1 || s.RTPReceived != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestAStreamOnAnUnexpectedPayloadTypeReportsThatReasonNotAStall(t *testing.T) {
	eng := mAllocatedEngine(t)
	peerTx := mPeerPipeline(t)
	now := stats.Millis(1)
	var all []Output
	for i := 0; i < 80; i++ {
		packet := peerTx.ProtectAudio([]byte{0x50, 1, 2, 3})
		packet[1] = (packet[1] & 0x80) | 99
		eng.HandleInput(now, RelayPacketInput{Packet: packet})
		all = append(all, mOutputs(eng)...)
		now += 60
		eng.HandleInput(now, TimeoutInput{})
		all = append(all, mOutputs(eng)...)
	}
	if countEvents[AudioReceptionStalledEvent](all) != 0 {
		t.Fatal("packets are arriving, so this is not a stalled reception")
	}
	silent, ok := firstEvent[AudioSilentEvent](all)
	if !ok {
		t.Fatal("a stream on the wrong payload type must report itself silent")
	}
	if silent.DominantReason != stats.UnexpectedPayloadType {
		t.Fatal(silent.DominantReason)
	}
}

func TestAPacketThatFailsItsTagIsCounted(t *testing.T) {
	eng := mAllocatedEngine(t)
	peerTx := mPeerPipeline(t)
	packet := peerTx.ProtectAudio([]byte{0x50, 1, 2, 3})
	packet[len(packet)-1] ^= 0xff
	eng.HandleInput(1, RelayPacketInput{Packet: packet})
	mDrain(eng)
	s := eng.MediaStats()
	if s.SRTPUnprotectFailed != 1 || s.RTPReceived != 0 {
		t.Fatalf("%+v", s)
	}
}
