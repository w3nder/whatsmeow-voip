package engine

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/mlow"
	"github.com/w3nder/whatsmeow-voip/opuspkt"
	"github.com/w3nder/whatsmeow-voip/srtp"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/stun"
	"github.com/w3nder/whatsmeow-voip/warp"
)

func silkBody(n int) []byte {
	out := []byte{0x58}
	for i := 0; i < n; i++ {
		out = append(out, byte(i))
	}
	return out
}

func nativeCELT() []byte {
	out := []byte{27<<3 | 3, 3}
	return append(out, bytesRepeat(0x11, 60)...)
}

type stubForeignCodec struct {
	samples int
}

func (s *stubForeignCodec) Decode(payload []byte, out []int16) ([]int16, error) {
	if len(payload) == 0 {
		return out, ErrForeignInvalidPayload
	}
	for i := 0; i < s.samples; i++ {
		out = append(out, 1234)
	}
	return out, nil
}

func (s *stubForeignCodec) Conceal(samples int, out []int16) []int16 {
	return append(out, make([]int16, samples)...)
}

func (s *stubForeignCodec) Encode(pcm []int16, out []byte) ([]byte, error) {
	return append(out, bytesRepeat(0x58, len(pcm)/16)...), nil
}

type stubCodecFactory struct {
	samples int
}

func (f stubCodecFactory) Create() (ForeignAudioCodec, bool) {
	return &stubForeignCodec{samples: f.samples}, true
}

func collectPlayout(outs []Output, heard *[]int16) {
	for _, o := range outs {
		if p, ok := o.(PlayoutOutput); ok {
			*heard = append(*heard, p.PCM...)
		}
	}
}

func encodedEngine(t *testing.T, format media.AudioFormat) *CallEngine {
	t.Helper()
	cfg := mConfig(true)
	cfg.Audio = EncodedAudioConfig(format)
	e := mEngineFrom(t, cfg)
	e.Start(0, 0)
	mDrain(e)
	return e
}

func TestAnUnclassifiableRelayDatagramIsCounted(t *testing.T) {
	eng := mAllocatedEngine(t)
	eng.HandleInput(1, RelayPacketInput{Packet: []byte{0x40, 0, 0, 0, 0xaa}})
	mDrain(eng)
	if eng.MediaStats().RelayPacketUnclassified != 1 {
		t.Fatal("counted")
	}
}

func TestACallThatReceivesPacketsAndProducesNoAudioReportsItselfSilent(t *testing.T) {
	eng := mAllocatedEngine(t)
	peerTx := mPeerPipeline(t)
	body := silkBody(80)
	now := stats.Millis(1)
	var all []Output
	for i := 0; i < 80; i++ {
		eng.HandleInput(now, RelayPacketInput{Packet: peerTx.ProtectAudio(body)})
		all = append(all, mOutputs(eng)...)
		now += 60
		eng.HandleInput(now, TimeoutInput{})
		all = append(all, mOutputs(eng)...)
	}
	silent, ok := firstEvent[AudioSilentEvent](all)
	if !ok {
		t.Fatal("a call receiving packets and decoding none must report itself silent")
	}
	if silent.RTPReceived < 20 || silent.FramesProduced != 0 {
		t.Fatalf("%+v", silent)
	}
	if eng.MediaStats().AudioFramesWithoutDecoder != 76 {
		t.Fatal(eng.MediaStats().AudioFramesWithoutDecoder)
	}
	if silent.DominantReason != stats.NoDecoderForNegotiatedCodec {
		t.Fatal(silent.DominantReason)
	}
	switched, ok := firstEvent[AudioCodecSwitchedEvent](all)
	if !ok || switched.To != media.AudioCodecOpus || switched.Source != MediaCodecDecisionContent {
		t.Fatal("the bytes contradict the negotiation and that must be surfaced")
	}
	s := eng.MediaStats()
	if s.RTPReceived != 80 || s.AudioFramesDecoded != 0 {
		t.Fatalf("%+v", s)
	}
}

func rescueEngine(t *testing.T) *CallEngine {
	t.Helper()
	eng := mEngine(t, true).WithForeignAudioCodec(&stubForeignCodec{samples: int(mSamples)})
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	return eng
}

func TestAPeerSendingOpusOnTheMLOWProfileIsRescuedAndTheCallCarriesAudio(t *testing.T) {
	eng := rescueEngine(t)
	peerTx := mPeerPipeline(t)
	body := silkBody(80)
	_, ceiling := playoutBounds(2 * int(mSamples))
	rescued := uint32(ceiling/int(mSamples) + 1)
	packets := 4 + rescued
	for n := stats.Millis(0); n < stats.Millis(packets); n++ {
		eng.HandleInput(1+n*60, RelayPacketInput{Packet: peerTx.ProtectAudio(body)})
		mDrain(eng)
	}
	if c, ok := eng.ActiveAudioCodec(); !ok || c != media.AudioCodecOpus {
		t.Fatal("codec")
	}
	s := eng.MediaStats()
	if s.RTPReceived != packets || s.AudioFramesConcealed != 4 || s.ForeignFramesDecoded != rescued {
		t.Fatalf("every packet after the switch must decode, got %+v", s)
	}
	if s.CodecSwitches != 1 || s.AudioFramesWithoutDecoder != 0 {
		t.Fatalf("%+v", s)
	}
	if eng.jitterLen() <= 0 || eng.jitterLen() > ceiling {
		t.Fatal(eng.jitterLen())
	}
	if s.PlayoutTrimmedSamples == 0 {
		t.Fatal("and a trim under that ceiling is counted rather than silent")
	}
}

func TestARescuedCallDoesNotPlayOutTheSilenceThatPrecededTheRescue(t *testing.T) {
	eng := rescueEngine(t)
	peerTx := mPeerPipeline(t)
	body := silkBody(80)
	for n := stats.Millis(0); n < 6; n++ {
		eng.HandleInput(1+n*60, RelayPacketInput{Packet: peerTx.ProtectAudio(body)})
		mDrain(eng)
	}
	if c, ok := eng.ActiveAudioCodec(); !ok || c != media.AudioCodecOpus {
		t.Fatal("rescued")
	}
	first, found := int16(0), false
	for tick := stats.Millis(1); tick <= 8; tick++ {
		eng.HandleInput(400+tick*PlayoutMS, TimeoutInput{})
		for _, o := range mOutputs(eng) {
			if p, ok := o.(PlayoutOutput); ok && !found && len(p.PCM) > 0 {
				first, found = p.PCM[0], true
			}
		}
	}
	if !found || first != 1234 {
		t.Fatal("the first frame played after the rescue must be the rescued audio")
	}
}

func noAlarm(t *testing.T, outs []Output) {
	t.Helper()
	for _, ev := range events(outs) {
		switch ev.(type) {
		case AudioSilentEvent, AudioReceptionStalledEvent:
			t.Fatalf("unexpected alarm %#v", ev)
		}
	}
}

func TestAHealthyCallNeverReportsItselfSilent(t *testing.T) {
	eng := mAllocatedEngine(t)
	peerTx := mPeerPipeline(t)
	enc := mlow.NewEncoder()
	now := stats.Millis(1)
	for n := uint32(0); n < 80; n++ {
		eng.HandleInput(now, RelayPacketInput{Packet: peerTx.ProtectAudio(mEncode(t, enc, mTone(n, 0.05)))})
		mDrain(eng)
		now += 60
		eng.HandleInput(now, TimeoutInput{})
		noAlarm(t, mOutputs(eng))
	}
	if eng.MediaStats().AudioFramesDecoded == 0 {
		t.Fatal("decoded")
	}
}

func TestAMutedPeerSendingSIDIsNotASilentCall(t *testing.T) {
	eng := mAllocatedEngine(t)
	peerTx := mPeerPipeline(t)
	now := stats.Millis(1)
	for i := 0; i < 200; i++ {
		eng.HandleInput(now, RelayPacketInput{Packet: peerTx.ProtectAudio([]byte{0x80, 0xAA, 0xBB, 0xCC})})
		mDrain(eng)
		now += 60
		eng.HandleInput(now, TimeoutInput{})
		noAlarm(t, mOutputs(eng))
	}
	s := eng.MediaStats()
	if s.MLowInactiveOrSID == 0 || s.AudioFramesDecoded != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestARingingOutgoingCallIsNotAStalledReception(t *testing.T) {
	eng := mOutgoingEngine(t)
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	for tick := stats.Millis(1); tick <= 40; tick++ {
		eng.HandleInput(tick*500, TimeoutInput{})
		if countEvents[AudioReceptionStalledEvent](mOutputs(eng)) != 0 {
			t.Fatal("a ringing call is not a stalled one")
		}
	}
	eng.PeerAnswered(20_000)
	stalls := 0
	for tick := stats.Millis(41); tick <= 60; tick++ {
		eng.HandleInput(tick*500, TimeoutInput{})
		stalls += countEvents[AudioReceptionStalledEvent](mOutputs(eng))
	}
	if stalls != 1 {
		t.Fatal(stalls)
	}
}

func TestAnAcceptBeforeAllocationDoesNotStartTheStallClock(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	if eng.IsAllocated() {
		t.Fatal("the relay has not answered yet")
	}
	eng.PeerAnswered(0)
	for tick := stats.Millis(1); tick <= 12; tick++ {
		eng.HandleInput(tick*500, TimeoutInput{})
		if countEvents[AudioReceptionStalledEvent](mOutputs(eng)) != 0 {
			t.Fatal("nothing can arrive before the relay allocates")
		}
	}
	eng.HandleInput(6_000, RelayPacketInput{Packet: allocationSuccess(t, eng)})
	mDrain(eng)
	stalls := 0
	for tick := stats.Millis(13); tick <= 32; tick++ {
		eng.HandleInput(6_000+tick*500, TimeoutInput{})
		stalls += countEvents[AudioReceptionStalledEvent](mOutputs(eng))
	}
	if stalls != 1 {
		t.Fatal(stalls)
	}
}

func TestACallThatNeverReceivesRTPReportsAStallExactlyOnce(t *testing.T) {
	eng := mAllocatedEngine(t)
	stalls := 0
	for tick := stats.Millis(1); tick <= 40; tick++ {
		eng.HandleInput(tick*500, TimeoutInput{})
		stalls += countEvents[AudioReceptionStalledEvent](mOutputs(eng))
	}
	if stalls != 1 {
		t.Fatal(stalls)
	}
}

func TestTheSwappablePairAgreesOnEveryRTPTimingField(t *testing.T) {
	m := media.AudioFormatMLOW16kHz60ms
	o := media.AudioFormatOpus16kHz60ms
	if m.RTPPayloadType != o.RTPPayloadType || m.RTPClockRate != o.RTPClockRate || m.RTPTimestampStep != o.RTPTimestampStep || m.SamplesPerFrame != o.SamplesPerFrame || m.SampleRate != o.SampleRate || m.Channels != o.Channels {
		t.Fatal("timing")
	}
	if s, ok := m.SiblingFor(media.AudioCodecOpus); !ok || s != o {
		t.Fatal("mlow sibling")
	}
	if s, ok := o.SiblingFor(media.AudioCodecMLOW); !ok || s != m {
		t.Fatal("opus sibling")
	}
	if _, ok := media.AudioFormatOpusRFC7587_16kHz60ms.SiblingFor(media.AudioCodecMLOW); ok {
		t.Fatal("rfc has no sibling")
	}
}

func TestSwitchingToTheSiblingCodecChangesTheGrammarAndReportsIt(t *testing.T) {
	eng := mAllocatedEngine(t)
	if c, _ := eng.ActiveAudioCodec(); c != media.AudioCodecMLOW {
		t.Fatal(c)
	}
	if err := eng.SwitchAudioCodec(media.AudioCodecOpus, MediaCodecDecisionNegotiated); err != nil {
		t.Fatal(err)
	}
	if c, _ := eng.ActiveAudioCodec(); c != media.AudioCodecOpus {
		t.Fatal(c)
	}
	sw, ok := firstEvent[AudioCodecSwitchedEvent](mOutputs(eng))
	if !ok || sw.From != media.AudioCodecMLOW || sw.To != media.AudioCodecOpus || sw.Source != MediaCodecDecisionNegotiated {
		t.Fatal("a codec switch is consumer-visible")
	}
	if eng.MediaStats().CodecSwitches != 1 {
		t.Fatal("count")
	}
}

func TestSwitchingToTheCodecAlreadyInUseIsASilentNoOp(t *testing.T) {
	eng := mAllocatedEngine(t)
	if err := eng.SwitchAudioCodec(media.AudioCodecMLOW, MediaCodecDecisionNegotiated); err != nil {
		t.Fatal(err)
	}
	if countEvents[AudioCodecSwitchedEvent](mOutputs(eng)) != 0 || eng.MediaStats().CodecSwitches != 0 {
		t.Fatal("an idempotent switch must not emit an event")
	}
}

func TestACodecThatKeepsFlappingLatches(t *testing.T) {
	eng := mAllocatedEngine(t)
	codec := media.AudioCodecOpus
	for i := uint16(0); i < stats.CodecFlapLimit; i++ {
		if err := eng.SwitchAudioCodec(codec, MediaCodecDecisionContent); err != nil {
			t.Fatal(err)
		}
		if codec == media.AudioCodecOpus {
			codec = media.AudioCodecMLOW
		} else {
			codec = media.AudioCodecOpus
		}
	}
	if err := eng.SwitchAudioCodec(codec, MediaCodecDecisionContent); !errors.Is(err, ErrCodecSwitchLatched) {
		t.Fatal(err)
	}
	if eng.MediaStats().CodecSwitches != stats.CodecFlapLimit {
		t.Fatal("count")
	}
}

func TestASwitchThatWouldChangeTheRTPTimingIsRefused(t *testing.T) {
	eng := encodedEngine(t, media.AudioFormatOpusRFC7587_16kHz60ms)
	if err := eng.SwitchAudioCodec(media.AudioCodecMLOW, MediaCodecDecisionNegotiated); !errors.Is(err, ErrCodecSwitchNotASiblingFormat) {
		t.Fatal(err)
	}
}

func TestAfterSwitchingToOpusInboundPacketsAreClassifiedAsOpus(t *testing.T) {
	eng := encodedEngine(t, media.AudioFormatMLOW16kHz60ms)
	if err := eng.SwitchAudioCodec(media.AudioCodecOpus, MediaCodecDecisionNegotiated); err != nil {
		t.Fatal(err)
	}
	mDrain(eng)
	peerTx := mPeerPipeline(t)
	eng.HandleInput(1, RelayPacketInput{Packet: peerTx.ProtectAudio(silkBody(40))})
	frames := encodedFrames(mOutputs(eng))
	if len(frames) == 0 || frames[0].Codec != media.AudioCodecOpus {
		t.Fatal("the payload must reach the encoded sink as opus")
	}
}

func TestAFixedEncodedSourceStopsSendingRatherThanMislabellingItsBytes(t *testing.T) {
	eng := encodedEngine(t, media.AudioFormatMLOW16kHz60ms)
	mlowFrame := append([]byte{0x08}, silkBody(40)[1:]...)
	eng.HandleInput(1, EncodedAudioInput{Payload: mlowFrame})
	if !anyOutput(mOutputs(eng), isTransmit) {
		t.Fatal("the source's own codec is what this call sends")
	}
	if err := eng.SwitchAudioCodec(media.AudioCodecOpus, MediaCodecDecisionNegotiated); err != nil {
		t.Fatal(err)
	}
	fixed, ok := firstEvent[AudioCodecSourceIsFixedEvent](mOutputs(eng))
	if !ok || fixed.Sending != media.AudioCodecMLOW || fixed.PeerExpects != media.AudioCodecOpus {
		t.Fatal("the application has to learn that only it can fix this call")
	}
	eng.HandleInput(2, EncodedAudioInput{Payload: mlowFrame})
	if anyOutput(mOutputs(eng), isTransmit) {
		t.Fatal("bytes the peer cannot decode must not go out labelled as bytes it can")
	}
	if eng.MediaStats().OutboundFramesWithoutEncoder != 1 {
		t.Fatal("and the frames that stay behind are counted")
	}
}

func TestARedundancyPayloadTypeIsRefusedAfterSwitchingAwayFromMLOW(t *testing.T) {
	eng := encodedEngine(t, media.AudioFormatMLOW16kHz60ms)
	peerTx := mPeerPipeline(t)
	body := silkBody(40)
	packet := peerTx.ProtectAudio(body)
	packet[1] = (packet[1] & 0x80) | media.RTPPayloadTypeMLOWRed
	eng.HandleInput(1, RelayPacketInput{Packet: packet})
	mDrain(eng)
	if eng.MediaStats().RTPPayloadTypeUnexpected != 0 {
		t.Fatal("MLow's own redundancy type belongs to an MLow call")
	}
	if err := eng.SwitchAudioCodec(media.AudioCodecOpus, MediaCodecDecisionNegotiated); err != nil {
		t.Fatal(err)
	}
	mDrain(eng)
	packet = peerTx.ProtectAudio(body)
	packet[1] = (packet[1] & 0x80) | media.RTPPayloadTypeMLOWRed
	eng.HandleInput(2, RelayPacketInput{Packet: packet})
	outs := mOutputs(eng)
	if eng.MediaStats().RTPPayloadTypeUnexpected != 1 {
		t.Fatal("the redundancy type is outside the active profile")
	}
	if anyOutput(outs, isEncodedAudio) {
		t.Fatal("a RED wrapper must never reach a consumer labelled as an Opus frame")
	}
}

type codecFormat struct {
	codec  media.AudioCodec
	format media.AudioFormat
}

func TestTheFrameThatTriggersTheContentSwitchIsLabelledWithItsOwnFormat(t *testing.T) {
	eng := encodedEngine(t, media.AudioFormatMLOW16kHz60ms)
	mAllocate(t, eng)
	body := silkBody(80)
	peerTx := mPeerPipeline(t)
	var frames []codecFormat
	for n := stats.Millis(0); n < 6; n++ {
		eng.HandleInput(1+n*60, RelayPacketInput{Packet: peerTx.ProtectAudio(body)})
		for _, f := range encodedFrames(mOutputs(eng)) {
			frames = append(frames, codecFormat{f.Codec, f.Format})
		}
	}
	transition := slices.IndexFunc(frames, func(c codecFormat) bool { return c.codec == media.AudioCodecOpus })
	if transition < 0 {
		t.Fatal("the probe fires")
	}
	for _, f := range frames[transition:] {
		if f.codec != media.AudioCodecOpus || f.format != media.AudioFormatOpus16kHz60ms {
			t.Fatal("the frame carrying the verdict is labelled by it")
		}
	}
}

func TestAnEncodedCallLabelsNativeCELTNativelyBeforeTheVerdict(t *testing.T) {
	eng := encodedEngine(t, media.AudioFormatMLOW16kHz60ms)
	mAllocate(t, eng)
	native := nativeCELT()
	peerTx := mPeerPipeline(t)
	var delivered []codecFormat
	for n := stats.Millis(0); n < 3; n++ {
		eng.HandleInput(1+n*60, RelayPacketInput{Packet: peerTx.ProtectAudio(native)})
		for _, f := range encodedFrames(mOutputs(eng)) {
			delivered = append(delivered, codecFormat{f.Codec, f.Format})
		}
	}
	if len(delivered) != 3 {
		t.Fatal(len(delivered))
	}
	for _, d := range delivered {
		if d.codec != media.AudioCodecOpus || d.format != media.AudioFormatOpus16kHz60ms {
			t.Fatalf("every one, including the two before the verdict, got %v", delivered)
		}
	}
}

func TestTheCorroborationWindowOfDecodedCELTSurvivesTheSwitch(t *testing.T) {
	eng := rescueEngine(t)
	native := nativeCELT()
	peerTx := mPeerPipeline(t)
	for n := stats.Millis(0); n < 6; n++ {
		eng.HandleInput(1+n*60, RelayPacketInput{Packet: peerTx.ProtectAudio(native)})
		mDrain(eng)
	}
	if c, _ := eng.ActiveAudioCodec(); c != media.AudioCodecOpus {
		t.Fatal(c)
	}
	var heard []int16
	for tick := stats.Millis(0); tick < 24; tick++ {
		eng.HandleInput(400+tick*20, TimeoutInput{})
		collectPlayout(mOutputs(eng), &heard)
	}
	decoded := 0
	for _, s := range heard {
		if s == 1234 {
			decoded++
		}
	}
	if decoded != 5760 {
		t.Fatalf("the packets decoded before the verdict have to survive it: %d", decoded)
	}
}

func TestNativeCELTOnThePCMPathMovesTheCallSoTheOutboundHalfFollows(t *testing.T) {
	eng := rescueEngine(t)
	if c, _ := eng.ActiveAudioCodec(); c != media.AudioCodecMLOW {
		t.Fatal(c)
	}
	native := nativeCELT()
	peerTx := mPeerPipeline(t)
	for n := stats.Millis(0); n < 6; n++ {
		eng.HandleInput(1+n*60, RelayPacketInput{Packet: peerTx.ProtectAudio(native)})
		mDrain(eng)
	}
	if c, _ := eng.ActiveAudioCodec(); c != media.AudioCodecOpus {
		t.Fatal("the call has to move")
	}
	if f, ok := eng.ActiveAudioFormat(); !ok || f != media.AudioFormatOpus16kHz60ms {
		t.Fatal("and onto the native format")
	}
}

func TestAnEncodedCallProbesTheContentAndRelabelsWhatItDelivers(t *testing.T) {
	eng := encodedEngine(t, media.AudioFormatMLOW16kHz60ms)
	mAllocate(t, eng)
	body := silkBody(80)
	peerTx := mPeerPipeline(t)
	var delivered []media.AudioCodec
	for n := stats.Millis(0); n < 6; n++ {
		eng.HandleInput(1+n*60, RelayPacketInput{Packet: peerTx.ProtectAudio(body)})
		for _, f := range encodedFrames(mOutputs(eng)) {
			delivered = append(delivered, f.Codec)
		}
	}
	if c, _ := eng.ActiveAudioCodec(); c != media.AudioCodecOpus {
		t.Fatal("the encoded path has to reach the probe too")
	}
	if len(delivered) != 6 || delivered[5] != media.AudioCodecOpus {
		t.Fatal(delivered)
	}
	if eng.MediaStats().CodecSwitches != 1 {
		t.Fatal("switches")
	}
}

func TestNegotiatedOpusPayloadRoutesToEncodedOutput(t *testing.T) {
	eng := encodedEngine(t, media.AudioFormatOpus16kHz60ms)
	peerTx := mPeerPipeline(t)
	if !peerTx.SetAudioPayloadType(media.AudioFormatOpus16kHz60ms.RTPPayloadType) {
		t.Fatal("pt")
	}
	encoded := []byte{0x08, 1, 2, 3, 4, 5}
	eng.HandleInput(1, RelayPacketInput{Packet: peerTx.ProtectAudio(encoded)})
	frames := encodedFrames(mOutputs(eng))
	if len(frames) != 1 || !bytes.Equal(frames[0].Data, encoded) || frames[0].Format != media.AudioFormatOpus16kHz60ms {
		t.Fatal(frames)
	}
	if eng.jitterLen() != 0 {
		t.Fatal("encoded audio must not enter the PCM playout buffer")
	}
}

func TestNegotiatedMLOWSurfacesItsEmbeddedOpusEscape(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	peerTx := mPeerPipeline(t)
	embedded := []byte{0xF8, 0xFF, 0xFE}
	eng.HandleInput(1, RelayPacketInput{Packet: peerTx.ProtectAudio(embedded)})
	found := false
	for _, ev := range events(mOutputs(eng)) {
		if f, ok := ev.(ForeignAudioEvent); ok && bytes.Equal(f.Data, embedded) {
			found = true
		}
	}
	if !found || eng.jitterLen() != 0 {
		t.Fatal("foreign audio")
	}
}

func factoryGroupEngine(t *testing.T) (*CallEngine, []byte) {
	t.Helper()
	eng, epoch := mGroupEngine(t, false)
	eng = eng.WithForeignAudioCodecFactory(stubCodecFactory{samples: 960})
	eng.Start(0, 1_700_000_000_000)
	mDrain(eng)
	eng.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, eng)})
	mDrain(eng)
	return eng, epoch
}

func TestAGroupParticipantOnOpusIsDecodedByTheInstalledFactory(t *testing.T) {
	eng, epoch := factoryGroupEngine(t)
	peer := mGroupPeerAudio(t, epoch)
	var heard []int16
	for n := stats.Millis(0); n < 6; n++ {
		eng.HandleInput(100+n*60, RelayPacketInput{Packet: peer.ProtectAudio([]byte{0xF8, 0xFF, 0xFE})})
		for tick := stats.Millis(0); tick < 3; tick++ {
			eng.HandleInput(100+n*60+tick*20, TimeoutInput{})
			outs := mOutputs(eng)
			if countEvents[ForeignGroupAudioEvent](outs) != 0 {
				t.Fatal("a decoder was installed, so nothing should be handed back")
			}
			collectPlayout(outs, &heard)
		}
	}
	if eng.MediaStats().ForeignFramesDecoded == 0 || eng.MediaStats().AudioFramesWithoutDecoder != 0 {
		t.Fatalf("%+v", eng.MediaStats())
	}
	if !slices.Contains(heard, 1234) {
		t.Fatal("what it decoded has to reach the mixer and the speaker")
	}
}

func groupHear(eng *CallEngine, peer *MediaPipeline, body []byte, base stats.Millis, packets int) []int16 {
	var heard []int16
	for n := stats.Millis(0); n < stats.Millis(packets); n++ {
		eng.HandleInput(base+n*60, RelayPacketInput{Packet: peer.ProtectAudio(body)})
		for tick := stats.Millis(0); tick < 3; tick++ {
			eng.HandleInput(base+n*60+tick*20, TimeoutInput{})
			collectPlayout(mOutputs(eng), &heard)
		}
	}
	return heard
}

func TestAGroupParticipantSendingNativeOpusIsRescuedByTheProbe(t *testing.T) {
	eng, epoch := factoryGroupEngine(t)
	heard := groupHear(eng, mGroupPeerAudio(t, epoch), silkBody(80), 100, 8)
	if eng.MediaStats().ForeignFramesDecoded == 0 || !slices.Contains(heard, 1234) {
		t.Fatal("rescued participant audible")
	}
}

func TestARescuedGroupParticipantDoesNotPlayOutItsOwnFailure(t *testing.T) {
	eng, epoch := factoryGroupEngine(t)
	heard := groupHear(eng, mGroupPeerAudio(t, epoch), silkBody(80), 100, 8)
	first := slices.IndexFunc(heard, func(s int16) bool { return s != 0 })
	if first < 0 || heard[first] != 1234 {
		t.Fatal("what is finally heard is decoded audio")
	}
	if first != 4800 {
		t.Fatalf("the failed decodes' concealment must not be queued ahead of the rescued audio: %d", first)
	}
}

func encodedGroupEngine(t *testing.T) (*CallEngine, []byte) {
	t.Helper()
	cfg := mConfig(true)
	cfg.Audio = EncodedAudioConfig(media.AudioFormatMLOW16kHz60ms)
	eng := mEngineFrom(t, cfg)
	update := mGroupUpdate(t, "audio")
	if err := eng.ConfigureGroup(GroupEngineConfig{CallCreator: update.CallCreator, SelfJID: mustJID(t, mSelfLID), InitialUpdate: update}); err != nil {
		t.Fatal(err)
	}
	epoch := bytesRepeat(0x42, 32)
	if r, err := eng.ApplyGroupRawEpoch(7, epoch); err != nil || r != GroupEpochInstalled {
		t.Fatal(err)
	}
	eng.Start(0, 1_700_000_000_000)
	mDrain(eng)
	eng.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, eng)})
	mDrain(eng)
	return eng, epoch
}

func TestAnEncodedGroupCallProbesEachParticipantAndRelabelsWhatItDelivers(t *testing.T) {
	eng, epoch := encodedGroupEngine(t)
	body := silkBody(80)
	peer := mGroupPeerAudio(t, epoch)
	var delivered []codecFormat
	for n := stats.Millis(0); n < 6; n++ {
		eng.HandleInput(100+n*60, RelayPacketInput{Packet: peer.ProtectAudio(body)})
		for _, f := range encodedFrames(mOutputs(eng)) {
			delivered = append(delivered, codecFormat{f.Codec, f.Format})
		}
	}
	if len(delivered) != 6 {
		t.Fatal(len(delivered))
	}
	last := delivered[5]
	if last.codec != media.AudioCodecOpus || last.format != media.AudioFormatOpus16kHz60ms {
		t.Fatal(last)
	}
}

func TestAGroupParticipantLatchedLateDoesNotWaitOutItsOwnConcealment(t *testing.T) {
	eng, epoch := factoryGroupEngine(t)
	peer := mGroupPeerAudio(t, epoch)
	silk := silkBody(80)
	for n := stats.Millis(0); n < 2; n++ {
		eng.HandleInput(100+n*60, RelayPacketInput{Packet: peer.ProtectAudio(silk)})
		mDrain(eng)
	}
	heard := groupHear(eng, peer, nativeCELT(), 220, 6)
	first := slices.IndexFunc(heard, func(s int16) bool { return s != 0 })
	if first < 0 || heard[first] != 1234 {
		t.Fatal("decoded audio")
	}
	if first != 960 {
		t.Fatalf("the concealment from before the latch must not sit in front: %d", first)
	}
}

func TestAPIDMigrationClearsTheReceptionStatsSoTheProbeCanStillMeasure(t *testing.T) {
	eng, epoch := factoryGroupEngine(t)
	silk := silkBody(80)
	retired := mGroupPeerAudio(t, epoch)
	for n := stats.Millis(0); n < 40; n++ {
		eng.HandleInput(100+n*60, RelayPacketInput{Packet: retired.ProtectAudio(silk)})
		mDrain(eng)
	}
	migrated := mGroupUpdate(t, "audio")
	migrated.TransactionID = 8
	migrated.Participants[1].Devices[0].PID = u32p(99)
	if _, err := eng.ApplyGroupUpdate(3_000, &migrated); err != nil {
		t.Fatal(err)
	}
	mDrain(eng)
	heard := groupHear(eng, mGroupPeerAudio(t, epoch), silk, 4_000, 8)
	if !slices.Contains(heard, 1234) {
		t.Fatal("the replacement session has to be probed and heard")
	}
}

func TestAGroupParticipantLatchedByNativeCELTKeepsItsGrammarThroughSILK(t *testing.T) {
	eng, epoch := encodedGroupEngine(t)
	peer := mGroupPeerAudio(t, epoch)
	eng.HandleInput(100, RelayPacketInput{Packet: peer.ProtectAudio(nativeCELT())})
	mDrain(eng)
	silk := silkBody(80)
	if silk[0]&0xC0 == 0xC0 {
		t.Fatal("SILK carries no marker at all")
	}
	eng.HandleInput(160, RelayPacketInput{Packet: peer.ProtectAudio(silk)})
	frames := encodedFrames(mOutputs(eng))
	if len(frames) == 0 {
		t.Fatal("the SILK packet reaches the sink")
	}
	f := frames[0]
	if f.Codec != media.AudioCodecOpus || f.Format != media.AudioFormatOpus16kHz60ms || !bytes.Equal(f.Data, silk) {
		t.Fatalf("%+v", f)
	}
}

func TestNativeCELTFromAnUnpromotedParticipantIsNotReadAsAnEscape(t *testing.T) {
	eng, epoch := encodedGroupEngine(t)
	native := nativeCELT()
	if native[0]&0xC0 != 0xC0 {
		t.Fatal("and so looks like an escape")
	}
	peer := mGroupPeerAudio(t, epoch)
	eng.HandleInput(100, RelayPacketInput{Packet: peer.ProtectAudio(native)})
	frames := encodedFrames(mOutputs(eng))
	if len(frames) == 0 || frames[0].Codec != media.AudioCodecOpus || frames[0].Format != media.AudioFormatOpus16kHz60ms {
		t.Fatal("native CELT is native Opus from the first packet")
	}
	escape, err := PacketizeOpusForMLOW(append([]byte(nil), native...))
	if err != nil {
		t.Fatal(err)
	}
	if !PayloadIsMLOWEscape(media.AudioFormatMLOW16kHz60ms, escape) {
		t.Fatal("the escape of the same packet must still read as one")
	}
	if PayloadIsMLOWEscape(media.AudioFormatMLOW16kHz60ms, native) {
		t.Fatal("and the native packet must not")
	}
}

func TestAPromotedParticipantSendingNativeCELTIsNotReadAsAnEscape(t *testing.T) {
	eng, epoch := encodedGroupEngine(t)
	silk := silkBody(80)
	peer := mGroupPeerAudio(t, epoch)
	for n := stats.Millis(0); n < 6; n++ {
		eng.HandleInput(100+n*60, RelayPacketInput{Packet: peer.ProtectAudio(silk)})
		mDrain(eng)
	}
	native := append([]byte{0xC3}, silkBody(40)[1:]...)
	eng.HandleInput(500, RelayPacketInput{Packet: peer.ProtectAudio(native)})
	frames := encodedFrames(mOutputs(eng))
	if len(frames) == 0 || frames[0].Codec != media.AudioCodecOpus || frames[0].Format != media.AudioFormatOpus16kHz60ms || !bytes.Equal(frames[0].Data, native) {
		t.Fatal("a promoted participant's bytes are native")
	}
}

func TestDiagEscapeShapes(t *testing.T) {
	cases := [][4]int{
		{24, 3, 3, 60}, {25, 3, 3, 60}, {26, 3, 3, 60}, {27, 3, 3, 60}, {28, 3, 3, 60}, {29, 3, 3, 60},
		{30, 3, 3, 60}, {31, 3, 3, 60}, {24, 3, 6, 60}, {25, 3, 6, 60}, {26, 3, 2, 60}, {27, 3, 2, 60},
	}
	for _, c := range cases {
		p := []byte{byte(c[0])<<3 | byte(c[1]), byte(c[2])}
		p = append(p, bytesRepeat(0x11, c[3])...)
		before := p[0]
		out, err := PacketizeOpusForMLOW(p)
		if err != nil {
			continue
		}
		total, ok := uint32(0), false
		if shape, sok := opuspkt.ParseShape(out); sok {
			total, ok = shape.TotalSamples(16_000)
		}
		t.Logf("cfg=%d code=%d frames=%d rfc_toc=%#04x escape_toc=%#04x total_at_16k=%d/%t", c[0], c[1], c[2], before, out[0], total, ok)
	}
}

func TestAValidGroupEscapeIsNeverPromotedToNativeOpus(t *testing.T) {
	eng, epoch := encodedGroupEngine(t)
	escape := append([]byte{0xC3, 0x03}, bytesRepeat(0x11, 60)...)
	escape, err := PacketizeOpusForMLOW(escape)
	if err != nil {
		t.Fatal(err)
	}
	if escape[0]&0xC0 != 0xC0 {
		t.Fatal("the fixture really is an escape")
	}
	peer := mGroupPeerAudio(t, epoch)
	var delivered []EncodedAudioFrame
	for n := stats.Millis(0); n < 8; n++ {
		eng.HandleInput(100+n*60, RelayPacketInput{Packet: peer.ProtectAudio(escape)})
		delivered = append(delivered, encodedFrames(mOutputs(eng))...)
	}
	if len(delivered) != 8 {
		t.Fatal(len(delivered))
	}
	for _, f := range delivered {
		if f.Codec != media.AudioCodecOpus || f.Format != media.AudioFormatMLOW16kHz60ms || !bytes.Equal(f.Data, escape) {
			t.Fatalf("%+v", f)
		}
	}
}

func TestGroupForeignOpusKeepsSenderMetadataAndUpdatesRTCPReception(t *testing.T) {
	eng, epoch := mGroupEngine(t, false)
	eng.Start(0, 1_700_000_000_000)
	mDrain(eng)
	eng.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, eng)})
	mDrain(eng)
	peer := mGroupPeerAudio(t, epoch)
	embedded := []byte{0xF8, 0xFF, 0xFE}
	packet := peer.ProtectAudio(embedded)
	header, ok := media.ParseRTPHeader(packet)
	if !ok {
		t.Fatal("RTP header")
	}
	peerSSRC := header.SSRC
	eng.HandleInput(100, RelayPacketInput{Packet: packet})
	ev, ok := firstEvent[ForeignGroupAudioEvent](mOutputs(eng))
	if !ok {
		t.Fatal("missing foreign group audio event")
	}
	frame := ev.Frame
	if !bytes.Equal(frame.Data, embedded) {
		t.Fatal("data")
	}
	if frame.Sender == nil || frame.Sender.String() != "222222222222222@lid" {
		t.Fatal("sender")
	}
	if frame.Device == nil || frame.Device.String() != mustJID(t, mPeerLID).String() {
		t.Fatal("device")
	}
	if frame.PID == nil || *frame.PID != 2 {
		t.Fatal("pid")
	}
	eng.HandleInput(1+rtcpMS, TimeoutInput{})
	var protected []byte
	for _, p := range transmits(mOutputs(eng)) {
		if media.ClassifyRelayPacket(p) == media.RelayPacketRTCP {
			protected = p
			break
		}
	}
	if protected == nil {
		t.Fatal("group audio Sender Report")
	}
	senderSSRC, ok := media.ParseRTCPSenderSSRC(protected)
	if !ok {
		t.Fatal("sender SSRC")
	}
	keys, ok := srtp.DeriveSRTCPKeysFromRaw(epoch, stun.FormatE2ESRTPParticipantID(mSelfLID))
	if !ok {
		t.Fatal("keys")
	}
	plain, _, ok := srtp.UnprotectSRTCP(&keys, senderSSRC, protected)
	if !ok {
		t.Fatal("group SRTCP")
	}
	summary, ok := media.SummarizeRTCP(plain)
	if !ok || !slices.Equal(summary.ReferencedSSRCs, []uint32{peerSSRC}) || len(summary.ReportBlocks) != 1 {
		t.Fatalf("%+v", summary)
	}
}

func videoDeltaAU(nalLen int) []byte {
	au := []byte{0, 0, 0, 1, 0x41}
	for i := 0; i < nalLen; i++ {
		au = append(au, byte(i%251))
	}
	return au
}

func mPeerVideoPipeWithSSRC(t *testing.T, ssrc uint32) *VideoPipeline {
	t.Helper()
	v, ok := NewVideoPipeline(VideoPipelineParams{
		CallKey:      mCallKey(),
		SelfLID:      mPeerLID,
		PeerLID:      mSelfLID,
		SSRC:         ssrc,
		TSStride:     media.VideoTSStride15FPS,
		WarpMITagLen: warp.MITagLen,
	})
	if !ok {
		t.Fatal("peer video pipe")
	}
	return v
}

func mPeerVideoPipe(t *testing.T) *VideoPipeline {
	t.Helper()
	return mPeerVideoPipeWithSSRC(t, stun.DeriveVideoParticipantSSRC("CID", stun.FormatE2ESRTPParticipantID(mPeerLID)))
}

func videoEngineWithInboundStream(t *testing.T) (*CallEngine, *VideoPipeline) {
	t.Helper()
	cfg := mConfig(true)
	cfg.EnableVideo = true
	cfg.SSRC = stun.DeriveWasmRelayStreamSSRCs(cfg.CallID, stun.FormatE2ESRTPParticipantID(cfg.SelfLID))[0]
	eng := mEngineFrom(t, cfg)
	eng.Start(0, 1_700_000_000_000)
	mDrain(eng)
	eng.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, eng)})
	mDrain(eng)
	peer := mPeerVideoPipe(t)
	packets := peer.ProtectVideo(videoAU(100))
	eng.HandleInput(101, RelayPacketInput{Packet: packets[len(packets)-1]})
	mDrain(eng)
	return eng, peer
}

func TestGroupReceptionCountsAuthenticatedPayloadBeforeVideoReassembly(t *testing.T) {
	eng, epoch := mGroupEngine(t, true)
	peerID := stun.FormatE2ESRTPParticipantID(mPeerLID)
	audio := mGroupPeerAudio(t, epoch)
	video := mGroupPeerVideo(t, epoch)
	eng.HandleInput(1, RelayPacketInput{Packet: audio.ProtectAudio([]byte{0xf8, 0xff, 0xfe})})
	packets := video.ProtectVideo(videoAU(4000))
	if len(packets) <= 1 {
		t.Fatal("fragmented")
	}
	eng.HandleInput(2, RelayPacketInput{Packet: packets[0]})
	forged := append([]byte(nil), packets[1]...)
	forged[len(forged)-1] ^= 1
	eng.HandleInput(3, RelayPacketInput{Packet: forged})
	eng.HandleInput(4, RelayPacketInput{Packet: packets[0]})
	audioReport, ok := eng.group.audioReception[peerID].Report(100)
	if !ok {
		t.Fatal("audio report")
	}
	videoReport, ok := eng.group.videoReception[peerID].Report(100)
	if !ok {
		t.Fatal("video report")
	}
	if audioReport.BytesReceived != 3 {
		t.Fatal(audioReport.BytesReceived)
	}
	headerLen, _ := media.RTPHeaderByteLength(packets[0])
	if int(videoReport.BytesReceived) != len(packets[0])-headerLen-warp.MITagLen {
		t.Fatal(videoReport.BytesReceived)
	}
}

func TestRetiredVideoPacketsPreserveActiveReceptionTotalsAndReportTime(t *testing.T) {
	eng, departed := videoEngineWithInboundStream(t)
	live := mPeerVideoPipeWithSSRC(t, departed.SendSSRC()^0x5a5a5a5a)
	last := func(p [][]byte) []byte { return p[len(p)-1] }
	eng.HandleInput(200, RelayPacketInput{Packet: last(live.ProtectVideo(videoAU(100)))})
	report, ok := eng.media.video.reception.Report(300)
	if !ok || report.BytesReceived != 101 {
		t.Fatal(report.BytesReceived)
	}
	eng.HandleInput(400, RelayPacketInput{Packet: last(departed.ProtectVideo(videoAU(100)))})
	eng.HandleInput(500, RelayPacketInput{Packet: last(live.ProtectVideo(videoAU(100)))})
	report, ok = eng.media.video.reception.Report(1300)
	if !ok || report.SSRC != live.SendSSRC() || report.BytesReceived != 202 || report.ReceiveRateBps != 808 {
		t.Fatalf("%+v", report)
	}
}
