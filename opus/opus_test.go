package opus

import (
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
)

const (
	waSampleRate      = 16000
	waFrameSamples    = 960
	waDecodeMax       = 1920
	waBitrate         = 24000
	waComplexity      = 5
	opusMaxPacketSize = 1275
)

func finishInit(t *testing.T, enc *Encoder) {
	t.Helper()
	if err := enc.SetBitrate(Bitrate(waBitrate)); err != nil {
		t.Fatal(err)
	}
	if err := enc.SetComplexity(waComplexity); err != nil {
		t.Fatal(err)
	}
	if err := enc.SetDTX(true); err != nil {
		t.Fatal(err)
	}
}

func waEncoder(t *testing.T) *Encoder {
	t.Helper()
	enc, err := NewEncoder(waSampleRate, Mono, ApplicationVoIP)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { enc.Close() })
	finishInit(t, enc)
	return enc
}

func mlowEscapeEncoder(t *testing.T) *Encoder {
	t.Helper()
	enc, err := NewEncoder(waSampleRate, Mono, ApplicationLowDelay)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { enc.Close() })
	finishInit(t, enc)
	if err := enc.SetMaxBandwidth(BandwidthWideband); err != nil {
		t.Fatal(err)
	}
	if err := enc.SetBandwidth(BandwidthWideband); err != nil {
		t.Fatal(err)
	}
	return enc
}

func waDecoder(t *testing.T) *Decoder {
	t.Helper()
	dec, err := NewDecoder(waSampleRate, Mono)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dec.Close() })
	return dec
}

func sineFrame() []int16 {
	pcm := make([]int16, waFrameSamples)
	for i := range pcm {
		tm := float32(i) / waSampleRate
		pcm[i] = int16(16000 * math.Sin(2*math.Pi*440*float64(tm)))
	}
	return pcm
}

func encode(t *testing.T, enc *Encoder, pcm []int16) []byte {
	t.Helper()
	out := make([]byte, opusMaxPacketSize)
	n, err := enc.Encode(pcm, out)
	if err != nil {
		t.Fatal(err)
	}
	return out[:n]
}

func decode(t *testing.T, dec *Decoder, packet []byte, fec bool) []int16 {
	t.Helper()
	pcm := make([]int16, waDecodeMax)
	n, err := dec.Decode(packet, pcm, fec)
	if err != nil {
		t.Fatal(err)
	}
	return pcm[:n]
}

func TestVersionNamesLibopus(t *testing.T) {
	if !strings.HasPrefix(Version(), "libopus") {
		t.Fatalf("version %q", Version())
	}
}

func TestWaEncoderCarriesTheRustSettings(t *testing.T) {
	enc := waEncoder(t)
	if v, err := enc.Bitrate(); err != nil || v != waBitrate {
		t.Fatalf("bitrate %v %v", v, err)
	}
	if v, err := enc.Complexity(); err != nil || v != waComplexity {
		t.Fatalf("complexity %v %v", v, err)
	}
	if v, err := enc.DTX(); err != nil || !v {
		t.Fatalf("dtx %v %v", v, err)
	}
	if v, err := enc.Application(); err != nil || v != ApplicationVoIP {
		t.Fatalf("application %v %v", v, err)
	}
	if v, err := enc.SampleRate(); err != nil || v != waSampleRate {
		t.Fatalf("sample rate %v %v", v, err)
	}
}

func TestMlowEscapeEncoderCarriesTheRustSettings(t *testing.T) {
	enc := mlowEscapeEncoder(t)
	if v, err := enc.Application(); err != nil || v != ApplicationLowDelay {
		t.Fatalf("application %v %v", v, err)
	}
	if v, err := enc.MaxBandwidth(); err != nil || v != BandwidthWideband {
		t.Fatalf("max bandwidth %v %v", v, err)
	}
	if v, err := enc.Bitrate(); err != nil || v != waBitrate {
		t.Fatalf("bitrate %v %v", v, err)
	}
}

func TestOpusRoundTripRecoversAFrame(t *testing.T) {
	enc := waEncoder(t)
	dec := waDecoder(t)
	encoded := encode(t, enc, sineFrame())
	if len(encoded) == 0 {
		t.Fatal("encoder produced no bytes")
	}
	if got := len(decode(t, dec, encoded, false)); got != waFrameSamples {
		t.Fatalf("decoded %d samples", got)
	}
}

func TestSilenceEncodesAndDecodes(t *testing.T) {
	enc := waEncoder(t)
	dec := waDecoder(t)
	encoded := encode(t, enc, make([]int16, waFrameSamples))
	if got := len(decode(t, dec, encoded, false)); got != waFrameSamples {
		t.Fatalf("decoded %d samples", got)
	}
}

func TestFloatRoundTripRecoversAFrame(t *testing.T) {
	enc := waEncoder(t)
	dec := waDecoder(t)
	in := make([]float32, waFrameSamples)
	for i, s := range sineFrame() {
		in[i] = float32(s) / 32768
	}
	out := make([]byte, opusMaxPacketSize)
	n, err := enc.EncodeFloat(in, out)
	if err != nil || n == 0 {
		t.Fatalf("encode %d %v", n, err)
	}
	pcm := make([]float32, waDecodeMax)
	got, err := dec.DecodeFloat(out[:n], pcm, false)
	if err != nil || got != waFrameSamples {
		t.Fatalf("decode %d %v", got, err)
	}
}

func TestMlowEscapeEncoderEmitsCeltWidebandSixtyMillisecondPacket(t *testing.T) {
	enc := mlowEscapeEncoder(t)
	dec := waDecoder(t)
	encoded := encode(t, enc, sineFrame())
	if len(encoded) < 3 {
		t.Fatalf("packet too short: %x", encoded)
	}
	if config := encoded[0] >> 3; config != 23 {
		t.Fatalf("toc config %d, want CELT wideband 20 ms", config)
	}
	if encoded[0]&0x03 != 3 || encoded[1]&0x3F != 3 {
		t.Fatalf("packing %x", encoded[:2])
	}
	if got := len(decode(t, dec, encoded, false)); got != waFrameSamples {
		t.Fatalf("decoded %d samples", got)
	}
}

func TestEncodersEnterDtxOnSilence(t *testing.T) {
	for name, enc := range map[string]*Encoder{"voip": waEncoder(t), "mlow escape": mlowEscapeEncoder(t)} {
		silence := make([]int16, waFrameSamples)
		found := false
		for range 20 {
			if len(encode(t, enc, silence)) <= 2 {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("%s: Opus did not enter DTX within 1.2 seconds", name)
		}
		if in, err := enc.InDTX(); err != nil || !in {
			t.Fatalf("%s: in dtx %v %v", name, in, err)
		}
	}
}

func TestPacketLossConcealmentAndFecFillTheFrame(t *testing.T) {
	enc := waEncoder(t)
	dec := waDecoder(t)
	first := encode(t, enc, sineFrame())
	second := encode(t, enc, sineFrame())
	if got := len(decode(t, dec, first, false)); got != waFrameSamples {
		t.Fatalf("decoded %d samples", got)
	}
	plc := make([]int16, waFrameSamples)
	if n, err := dec.Decode(nil, plc, false); err != nil || n != waFrameSamples {
		t.Fatalf("plc %d %v", n, err)
	}
	fec := make([]int16, waFrameSamples)
	if n, err := dec.Decode(second, fec, true); err != nil || n != waFrameSamples {
		t.Fatalf("fec %d %v", n, err)
	}
	if got := len(decode(t, dec, second, false)); got != waFrameSamples {
		t.Fatalf("decoded %d samples", got)
	}
}

func TestLibopusFailuresMapToTypedErrors(t *testing.T) {
	enc := waEncoder(t)
	_, err := enc.Encode(nil, make([]byte, opusMaxPacketSize))
	var oe *Error
	if !errors.As(err, &oe) || oe.Function != "opus_encode" || oe.Code != ErrBadArg || !errors.Is(err, ErrBadArg) {
		t.Fatalf("empty frame: %v", err)
	}
	if err.Error() != "opus_encode: invalid argument" {
		t.Fatalf("message %q", err.Error())
	}
	dec := waDecoder(t)
	_, err = dec.Decode([]byte{0xFF, 0xFF}, make([]int16, waDecodeMax), false)
	if !errors.Is(err, ErrInvalidPacket) {
		t.Fatalf("invalid packet: %v", err)
	}
	_, err = dec.Decode(encode(t, enc, sineFrame()), make([]int16, 160), false)
	if !errors.Is(err, ErrBufferTooSmall) {
		t.Fatalf("short output: %v", err)
	}
	if err := enc.SetComplexity(11); !errors.Is(err, ErrBadArg) {
		t.Fatalf("complexity: %v", err)
	}
	if _, err := NewEncoder(12345, Mono, ApplicationVoIP); !errors.Is(err, ErrBadArg) {
		t.Fatalf("encoder rate: %v", err)
	}
	if _, err := NewDecoder(waSampleRate, 3); !errors.Is(err, ErrBadArg) {
		t.Fatalf("decoder channels: %v", err)
	}
	if errorCode(-100) != ErrUnknown {
		t.Fatal("unknown code")
	}
}

func TestUseAfterCloseIsRefused(t *testing.T) {
	enc, err := NewEncoder(waSampleRate, Mono, ApplicationVoIP)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := NewDecoder(waSampleRate, Mono)
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := dec.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := enc.Encode(sineFrame(), make([]byte, opusMaxPacketSize)); !errors.Is(err, ErrClosed) {
		t.Fatalf("encode: %v", err)
	}
	if _, err := enc.EncodeFloat(make([]float32, waFrameSamples), make([]byte, opusMaxPacketSize)); !errors.Is(err, ErrClosed) {
		t.Fatalf("encode float: %v", err)
	}
	if err := enc.SetBitrate(Bitrate(waBitrate)); !errors.Is(err, ErrClosed) {
		t.Fatalf("set: %v", err)
	}
	if _, err := enc.Bitrate(); !errors.Is(err, ErrClosed) {
		t.Fatalf("get: %v", err)
	}
	if _, err := dec.Decode(nil, make([]int16, waFrameSamples), false); !errors.Is(err, ErrClosed) {
		t.Fatalf("decode: %v", err)
	}
	if _, err := dec.DecodeFloat(nil, make([]float32, waFrameSamples), false); !errors.Is(err, ErrClosed) {
		t.Fatalf("decode float: %v", err)
	}
	if err := enc.Close(); !errors.Is(err, ErrClosed) {
		t.Fatalf("second close: %v", err)
	}
	if err := dec.Close(); !errors.Is(err, ErrClosed) {
		t.Fatalf("second close: %v", err)
	}
}

func TestCloseRacingEncodeAndDecodeIsSafe(t *testing.T) {
	enc, err := NewEncoder(waSampleRate, Mono, ApplicationVoIP)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := NewDecoder(waSampleRate, Mono)
	if err != nil {
		t.Fatal(err)
	}
	pcm := sineFrame()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			out := make([]byte, opusMaxPacketSize)
			buf := make([]int16, waDecodeMax)
			for range 50 {
				n, err := enc.Encode(pcm, out)
				if errors.Is(err, ErrClosed) {
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
				if _, err := dec.Decode(out[:n], buf, false); err != nil && !errors.Is(err, ErrClosed) {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Go(func() {
		enc.Close()
		dec.Close()
	})
	wg.Wait()
}
