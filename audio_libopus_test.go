package voip

import (
	"bytes"
	"errors"
	"math"
	"testing"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/stats"
)

func TestInvalidFrameAndPacketReportTypedErrors(t *testing.T) {
	encoder, err := NewWAOpusEncoder()
	if err != nil {
		t.Fatal(err)
	}
	_, err = encoder.Encode(nil)
	var frame *OpusAudioError
	if !errors.As(err, &frame) || frame.Kind != OpusAudioFrameSize || frame.Expected != WAFrameSamples || frame.Actual != 0 {
		t.Fatalf("err = %v", err)
	}
	if !errors.Is(err, &OpusAudioError{Kind: OpusAudioFrameSize, Expected: WAFrameSamples}) {
		t.Fatal("the frame-size error matches its own shape")
	}
	decoder, err := NewWAOpusDecoder()
	if err != nil {
		t.Fatal(err)
	}
	_, err = decoder.DecodeMLOWEscape(nil)
	var depacketize *OpusAudioError
	if !errors.As(err, &depacketize) || depacketize.Kind != OpusAudioDepacketize {
		t.Fatalf("err = %v", err)
	}
	if !errors.Is(err, &engine.OpusMLOWPacketError{Kind: engine.OpusMLOWEmpty}) {
		t.Fatalf("err = %v", err)
	}
	if errors.Unwrap(err) == nil {
		t.Fatal("the depacketize error keeps its source")
	}
}

func sineFrame() []int16 {
	pcm := make([]int16, WAFrameSamples)
	for i := range pcm {
		t := float32(i) / float32(WASampleRate)
		pcm[i] = int16(16000 * math.Sin(float64(2*math.Pi*440*t)))
	}
	return pcm
}

func TestOpusRoundTripRecoversAFrame(t *testing.T) {
	enc, err := NewWAOpusEncoder()
	if err != nil {
		t.Fatal(err)
	}
	dec, err := NewWAOpusDecoder()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := enc.Encode(sineFrame())
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) == 0 {
		t.Fatal("encoder produced bytes")
	}
	decoded, err := dec.Decode(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded) != WAFrameSamples {
		t.Fatalf("decoded %d samples", len(decoded))
	}
}

func TestSilenceEncodesAndDecodes(t *testing.T) {
	enc, err := NewWAOpusEncoder()
	if err != nil {
		t.Fatal(err)
	}
	dec, err := NewWAOpusDecoder()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := enc.Encode(make([]int16, WAFrameSamples))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := dec.Decode(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded) != WAFrameSamples {
		t.Fatalf("decoded %d samples", len(decoded))
	}
}

func TestDecoderReusesPCMScratch(t *testing.T) {
	enc, err := NewWAOpusEncoder()
	if err != nil {
		t.Fatal(err)
	}
	dec, err := NewWAOpusDecoder()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := enc.Encode(sineFrame())
	if err != nil {
		t.Fatal(err)
	}
	first, err := dec.Decode(encoded)
	if err != nil {
		t.Fatal(err)
	}
	second, err := dec.Decode(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if &first[0] != &second[0] {
		t.Fatal("the decoder must reuse its PCM scratch")
	}
}

func TestMLOWEscapeEncoderEmitsCeltTOCAnd60msPacket(t *testing.T) {
	enc, err := NewWAOpusEncoderMLOWEscape()
	if err != nil {
		t.Fatal(err)
	}
	dec, err := NewWAOpusDecoder()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := enc.Encode(sineFrame())
	if err != nil {
		t.Fatal(err)
	}
	if encoded[0] != 0xDD || encoded[1]&0x3F != 3 {
		t.Fatalf("toc %#x frames %d", encoded[0], encoded[1]&0x3F)
	}
	decoded, err := dec.DecodeMLOWEscape(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded) != WAFrameSamples {
		t.Fatalf("decoded %d samples", len(decoded))
	}
}

func TestMLOWEscapeEncoderMapsOpusDTXToMLOWSID(t *testing.T) {
	enc, err := NewWAOpusEncoderMLOWEscape()
	if err != nil {
		t.Fatal(err)
	}
	silence := make([]int16, WAFrameSamples)
	for range 20 {
		encoded, err := enc.Encode(silence)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(encoded, []byte{0x90}) {
			return
		}
	}
	t.Fatal("Opus did not enter DTX within 1.2 seconds")
}

func TestMLOWEscapeEncoderMapsInitialSilenceToMLOWSID(t *testing.T) {
	enc, err := NewWAOpusEncoderMLOWEscape()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := enc.Encode(make([]int16, WAFrameSamples))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(encoded, []byte{0x90}) {
		t.Fatalf("encoded %x", encoded)
	}
}

func TestTheLibopusCodecDecodesAppendsAndConceals(t *testing.T) {
	codec, err := newLibopusAudioCodec()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := codec.Encode(sineFrame(), []byte{0xAA})
	if err != nil {
		t.Fatal(err)
	}
	if payload[0] != 0xAA || len(payload) < 2 {
		t.Fatal("encode appends to the caller's buffer")
	}
	if _, err := codec.Encode(make([]int16, 10), nil); !errors.Is(err, engine.ErrForeignBadFrameSize) {
		t.Fatalf("err = %v", err)
	}
	out, err := codec.Decode(payload[1:], []int16{7})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1+WAFrameSamples || out[0] != 7 {
		t.Fatalf("decoded %d samples", len(out))
	}
	kept, err := codec.Decode([]byte{0xFF}, []int16{7})
	if !errors.Is(err, engine.ErrForeignInvalidPayload) || len(kept) != 1 {
		t.Fatalf("err = %v, out = %v", err, kept)
	}
	concealed := codec.Conceal(WAFrameSamples, []int16{7, 7})
	if len(concealed) != 2+WAFrameSamples || concealed[1] != 7 {
		t.Fatalf("concealed %d samples", len(concealed))
	}
	for _, s := range concealed[2:] {
		if s != 0 {
			t.Fatal("a lost frame is filled with silence")
		}
	}
}

func TestTheGroupFactoryMintsFreshDecoderOnlyCodecs(t *testing.T) {
	first, ok := libopusCodecFactory{}.Create()
	if !ok {
		t.Fatal("libopus is linked")
	}
	second, ok := libopusCodecFactory{}.Create()
	if !ok {
		t.Fatal("libopus is linked")
	}
	if first == second {
		t.Fatal("each participant gets its own decoder")
	}
	if _, err := first.Encode(sineFrame(), nil); !errors.Is(err, engine.ErrForeignBadFrameSize) {
		t.Fatalf("a group decoder refuses to encode: %v", err)
	}
	enc, err := NewWAOpusEncoder()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := enc.Encode(sineFrame())
	if err != nil {
		t.Fatal(err)
	}
	out, err := first.Decode(payload, nil)
	if err != nil || len(out) != WAFrameSamples {
		t.Fatalf("err = %v, samples = %d", err, len(out))
	}
}

func libopusTestEngine(t *testing.T, format media.AudioFormat) (*engine.CallEngine, *engine.MediaPipeline) {
	t.Helper()
	spec := backendTestSpec()
	spec.EnableMedia = true
	spec.Audio = engine.MediaAudioSpec{Format: format, IO: media.AudioIOPCM}
	callEngine, err := buildEngine(spec, engine.NewSequentialTxIDs())
	if err != nil {
		t.Fatal(err)
	}
	callEngine.Start(0, 0)
	drainEngine(callEngine)
	peer, ok := engine.NewMediaPipeline(engine.MediaPipelineParams{
		CallKey:          spec.CallKey,
		SelfLID:          spec.PeerLID,
		PeerLID:          spec.SelfLID,
		SSRC:             spec.SSRC,
		SamplesPerPacket: format.RTPTimestampStep,
		WarpMITagLen:     spec.WarpMITagLen,
	})
	if !ok {
		t.Fatal("peer pipeline")
	}
	return callEngine, peer
}

func drainEngine(callEngine *engine.CallEngine) []engine.Output {
	var out []engine.Output
	for {
		o := callEngine.PollOutput()
		if _, ok := o.(engine.TimeoutOutput); ok {
			return out
		}
		out = append(out, o)
	}
}

func hearPeer(t *testing.T, callEngine *engine.CallEngine, peer *engine.MediaPipeline, encode func([]int16) ([]byte, error), packets int) []int16 {
	t.Helper()
	var heard []int16
	for n := range packets {
		payload, err := encode(sineFrame())
		if err != nil {
			t.Fatal(err)
		}
		base := stats.Millis(100 + n*60)
		callEngine.HandleInput(base, engine.RelayPacketInput{Packet: peer.ProtectAudio(payload)})
		for tick := range stats.Millis(3) {
			callEngine.HandleInput(base+tick*20, engine.TimeoutInput{})
			for _, o := range drainEngine(callEngine) {
				if p, ok := o.(engine.PlayoutOutput); ok {
					heard = append(heard, p.PCM...)
				}
			}
		}
	}
	return heard
}

func audible(pcm []int16) bool {
	for _, s := range pcm {
		if s > 1000 || s < -1000 {
			return true
		}
	}
	return false
}

func TestAStandardOpusCallIsDecodedByLibopus(t *testing.T) {
	callEngine, peer := libopusTestEngine(t, media.AudioFormatOpus16kHz60ms)
	enc, err := NewWAOpusEncoder()
	if err != nil {
		t.Fatal(err)
	}
	heard := hearPeer(t, callEngine, peer, enc.Encode, 8)
	s := callEngine.MediaStats()
	if s.ForeignFramesDecoded != 8 || s.AudioFramesWithoutDecoder != 0 || s.AudioFramesConcealed != 0 {
		t.Fatalf("%+v", s)
	}
	if !audible(heard) {
		t.Fatal("the decoded Opus has to reach the speaker")
	}
}

func TestMLOWsCeltEscapeIsDecodedByLibopus(t *testing.T) {
	callEngine, peer := libopusTestEngine(t, media.AudioFormatMLOW16kHz60ms)
	enc, err := NewWAOpusEncoderMLOWEscape()
	if err != nil {
		t.Fatal(err)
	}
	heard := hearPeer(t, callEngine, peer, enc.Encode, 8)
	s := callEngine.MediaStats()
	if s.ForeignFramesDecoded == 0 || s.AudioFramesWithoutDecoder != 0 {
		t.Fatalf("%+v", s)
	}
	if !audible(heard) {
		t.Fatal("the decoded escape has to reach the speaker")
	}
}

func TestAStandardOpusCallEncodesTheMicrophoneWithLibopus(t *testing.T) {
	callEngine, peer := libopusTestEngine(t, media.AudioFormatOpus16kHz60ms)
	dec, err := NewWAOpusDecoder()
	if err != nil {
		t.Fatal(err)
	}
	callEngine.HandleInput(60, engine.MicFrameInput{PCM: sineFrame()})
	sent := 0
	for _, o := range drainEngine(callEngine) {
		transmit, ok := o.(engine.TransmitOutput)
		if !ok {
			continue
		}
		_, payload, ok := peer.UnprotectAudio(transmit.Packet)
		if !ok {
			continue
		}
		pcm, err := dec.Decode(payload)
		if err != nil {
			t.Fatal(err)
		}
		if len(pcm) != WAFrameSamples {
			t.Fatalf("decoded %d samples", len(pcm))
		}
		sent++
	}
	if sent != 1 || callEngine.MediaStats().OutboundFramesWithoutEncoder != 0 {
		t.Fatalf("sent %d, %+v", sent, callEngine.MediaStats())
	}
}
