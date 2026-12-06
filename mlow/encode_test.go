package mlow

import (
	"bytes"
	"errors"
	"math"
	"slices"
	"testing"
)

func TestI16EncodingMatchesNormalizedPcmWithReusedOutput(t *testing.T) {
	normalized := NewEncoder()
	integer := NewEncoder()
	output := bytes.Repeat([]byte{0xaa}, 2048)
	var expected []byte
	for frame := 0; frame < 72; frame++ {
		if frame == 68 {
			normalized.Reset()
			integer.Reset()
		}
		pcm := make([]int16, opusFrameSamps)
		floats := make([]float32, opusFrameSamps)
		for i := range pcm {
			pcm[i] = int16(frame*opusFrameSamps + i)
			floats[i] = float32(pcm[i]) / 32768.0
		}
		var err error
		expected, err = normalized.EncodeInto(expected, floats)
		if err != nil {
			t.Fatal(err)
		}
		output, err = integer.EncodeInt16Into(output, pcm)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(output, expected) {
			t.Fatalf("frame %d differs", frame)
		}
		if !slices.Equal(integer.clean, floats) {
			t.Fatalf("frame %d: clean scratch differs", frame)
		}
		before := slices.Clone(output)
		out2, err := integer.EncodeInt16Into(output, pcm[:959])
		var fl *FrameLengthError
		if !errors.As(err, &fl) || fl.Got != 959 || fl.Expected != opusFrameSamps {
			t.Fatalf("frame %d: expected frame length error, got %v", frame, err)
		}
		if !bytes.Equal(out2, before) {
			t.Fatalf("frame %d: output changed on error", frame)
		}
		for len(output) < 2048 {
			output = append(output, 0xaa)
		}
	}
}

func TestAlternatingInputApisPreservesVadAndEncoderState(t *testing.T) {
	reference := NewEncoder()
	mixed := NewEncoder()
	var expected, output []byte
	for frame := 0; frame < 96; frame++ {
		if frame == 48 {
			reference.Reset()
			mixed.Reset()
		}
		pcm := make([]int16, opusFrameSamps)
		normalized := make([]float32, opusFrameSamps)
		for i := range pcm {
			if frame%11 >= 3 {
				pcm[i] = int16(frame*opusFrameSamps + i)
			}
			normalized[i] = float32(pcm[i]) / 32768.0
		}
		var err error
		expected, err = reference.EncodeInto(expected, normalized)
		if err != nil {
			t.Fatal(err)
		}
		if frame%2 == 0 {
			output, err = mixed.EncodeInt16Into(output, pcm)
		} else {
			output, err = mixed.EncodeInto(output, normalized)
		}
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(output, expected) {
			t.Fatalf("frame %d differs", frame)
		}
	}
}

func TestI16LongStreamMatchesFloatEncoding(t *testing.T) {
	normalized := NewEncoder()
	integer := NewEncoder()
	dec := NewDecoder()
	var output, expected []byte
	frames := 2048
	if testing.Short() {
		frames = 256
	}
	for frame := 0; frame < frames; frame++ {
		pcm := make([]int16, opusFrameSamps)
		floats := make([]float32, opusFrameSamps)
		for i := range pcm {
			if frame%97 >= 5 {
				v := float32(sinf(float32(float32(frame*opusFrameSamps+i)*0.07)) * 10000.0)
				pcm[i] = int16(f64ToI32Sat(float64(v)))
			}
			floats[i] = float32(pcm[i]) / 32768.0
		}
		var err error
		expected, err = normalized.EncodeInto(expected, floats)
		if err != nil {
			t.Fatal(err)
		}
		output, err = integer.EncodeInt16Into(output, pcm)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(output, expected) {
			t.Fatalf("frame %d differs", frame)
		}
		decoded := dec.Decode(output)
		if len(decoded) != opusFrameSamps {
			t.Fatalf("frame %d: decoded %d samples", frame, len(decoded))
		}
		for _, s := range decoded {
			if math.IsNaN(float64(s)) || math.IsInf(float64(s), 0) {
				t.Fatalf("frame %d: non-finite output", frame)
			}
		}
	}
}

func TestPitchBlockRoundTripsContour(t *testing.T) {
	mem := loadSmplMem()
	cc := loadCcTables()
	cases := []struct {
		bsx     int
		laginds [8]int32
		gains   [4]int32
	}{
		{142, [8]int32{128, 129, 129, 118, 118, 121, 121, 123}, [4]int32{5, 2, 2, 2}},
		{142, [8]int32{128, 129, 129, 118, 118, 121, 121, 123}, [4]int32{5, 6, 2, 2}},
		{59, [8]int32{123, 123, 123, 123, 128, 128, 132, 132}, [4]int32{2, 6, 6, 6}},
	}
	for _, c := range cases {
		pp := smplPitchParams{gainIdx: c.gains, blocksegIdx: c.bsx, laginds: c.laginds}
		subfr := [4]int32{1, 1, 1, 1}
		enc := NewRangeEncoder(64)
		est := smplLsfState{prevLag: -1, prevFracLag: -1, prevLagblk: -1, prevLagidx: -1}
		encodeSmplPitch(enc, mem, cc, &est, 4, 0, subfr, &pp)
		enc.Done()
		if enc.Err() != 0 {
			t.Fatalf("bsx=%d: encoder error %d", c.bsx, enc.Err())
		}
		n := enc.ConsumedLen()
		b := slices.Clone(enc.Bytes()[:n])
		dec := NewRangeDecoder(b)
		dst := smplLsfState{prevLag: -1, prevFracLag: -1}
		pr := decodeSmplPitch(dec, mem, cc, &dst, 320, 4, 0, subfr)
		if pr.blockLags != c.laginds {
			t.Fatalf("bsx=%d: decoded %v != encoded %v", c.bsx, pr.blockLags, c.laginds)
		}
	}
}

func corrF64(a, b []float32) float64 {
	var sxy, sxx, syy float64
	for i := range a {
		x := float64(a[i])
		y := float64(b[i])
		sxy += x * y
		sxx += x * x
		syy += y * y
	}
	if sxx < 1e-12 || syy < 1e-12 {
		return 0
	}
	return sxy / math.Sqrt(sxx*syy)
}

func TestEncodeRoundTripsATone(t *testing.T) {
	enc := NewEncoder()
	dec := NewDecoder()
	best := 0.0
	const harmDelay = 48
	for f := 0; f < 8; f++ {
		pcm := make([]float32, 960)
		for i := range pcm {
			tt := float64(f*960+i) / 16000.0
			pcm[i] = float32(0.5 * math.Sin(2.0*math.Pi*550.0*tt))
		}
		frame, err := enc.Encode(pcm)
		if err != nil {
			t.Fatal(err)
		}
		if frame[0] != 0x50 {
			t.Fatalf("active frame TOC = %#x", frame[0])
		}
		out := dec.Decode(frame)
		best = max(best, corrF64(pcm[:len(pcm)-harmDelay], out[harmDelay:]))
	}
	if best <= 0.7 {
		t.Fatalf("encode/decode round-trip correlation too low: %v", best)
	}
}

func encodeAll(t *testing.T, enc *Encoder, input []float32) [][]byte {
	t.Helper()
	var out [][]byte
	for off := 0; off+960 <= len(input); off += 960 {
		f, err := enc.Encode(input[off : off+960])
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, f)
	}
	return out
}

func framesEqual(a, b [][]byte) bool {
	return slices.EqualFunc(a, b, bytes.Equal)
}

func TestEncodeIsDeterministicAcrossFreshInstances(t *testing.T) {
	input := goldenSynthInput()
	a := encodeAll(t, NewEncoder(), input)
	b := encodeAll(t, NewEncoder(), input)
	if !framesEqual(a, b) {
		t.Fatal("two fresh encoders produced different frames")
	}
}

func TestEncoderResetReturnsToFreshState(t *testing.T) {
	input := goldenSynthInput()
	fresh := encodeAll(t, NewEncoder(), input)
	enc := NewEncoder()
	encodeAll(t, enc, input)
	enc.Reset()
	if !framesEqual(encodeAll(t, enc, input), fresh) {
		t.Fatal("encoder Reset did not restore fresh state")
	}
}

func TestDecoderResetReturnsToFreshStateOnEncodedStream(t *testing.T) {
	input := goldenSynthInput()
	frames := encodeAll(t, NewEncoder(), input)
	decodeAll := func(d *Decoder) []float32 {
		var out []float32
		for _, f := range frames {
			out = append(out, d.Decode(f)...)
		}
		return out
	}
	fresh := decodeAll(NewDecoder())
	d := NewDecoder()
	decodeAll(d)
	d.Reset()
	after := decodeAll(d)
	if len(after) != len(fresh) {
		t.Fatal("length differs after reset")
	}
	for i := range fresh {
		if math.Float32bits(fresh[i]) != math.Float32bits(after[i]) {
			t.Fatalf("decoder Reset did not restore fresh state at %d", i)
		}
	}
}

func TestEncoderEmitsOnlyConfig0_60msTocs(t *testing.T) {
	for _, f := range encodeAll(t, NewEncoder(), goldenSynthInput()) {
		toc := f[0]
		if toc != 0x50 && toc != 0x12 && toc != 0x10 {
			t.Fatalf("encoder emitted non-config-0 TOC %#02x", toc)
		}
		p := ParseToc(toc)
		if p.Sid || p.LowRate || p.Stereo || p.StdOpus {
			t.Fatalf("unexpected TOC flags %+v", p)
		}
		if p.SampleRate != 16000 || p.FrameMs != 60 {
			t.Fatalf("unexpected TOC rate/size %+v", p)
		}
	}
}

func speechSilenceSpeech() []float32 {
	const pi = float32(math.Pi)
	seed := uint32(0x12345678)
	noise := func() float32 {
		seed = seed*1664525 + 1013904223
		return float32(seed>>8)/8388608.0 - 1.0
	}
	tone := func(i int) float32 {
		tt := float32(i) / 16000.0
		return float32(0.25*sinf(float32(float32(float32(2.0*pi)*150.0)*tt))) + float32(0.05*sinf(float32(float32(float32(2.0*pi)*1700.0)*tt)))
	}
	sig := make([]float32, 0, 80000)
	for i := 0; i < 16000; i++ {
		sig = append(sig, tone(i))
	}
	for i := 0; i < 48000; i++ {
		sig = append(sig, 0.001*noise())
	}
	for i := 0; i < 16000; i++ {
		sig = append(sig, tone(i))
	}
	return sig
}

func TestSilenceIsCodedInactiveAndSpeechIsNot(t *testing.T) {
	var tocs []byte
	for _, f := range encodeAll(t, NewEncoder(), speechSilenceSpeech()) {
		tocs = append(tocs, f[0])
	}
	run := func(from int, want byte) int {
		n := 0
		for _, v := range tocs[from:] {
			if v != want {
				break
			}
			n++
		}
		return n
	}
	if run(0, 0x50) < 14 {
		t.Fatalf("the whole first talkspurt is active voice: %x", tocs)
	}
	if run(36, 0x10) < 25 {
		t.Fatalf("a settled comfort-noise floor stays coded inactive: %x", tocs)
	}
	last := bytes.LastIndexByte(tocs, 0x10)
	if last < 0 {
		t.Fatal("the silence is coded inactive")
	}
	if run(last+1, 0x50) < 14 {
		t.Fatalf("speech after the silence is active voice again: %x", tocs)
	}
	if bytes.IndexByte(tocs, 0x12) < 0 {
		t.Fatalf("the DTX hangover packet keeps the frame coded active: %x", tocs)
	}
	var z []byte
	for _, f := range encodeAll(t, NewEncoder(), make([]float32, 960*20)) {
		z = append(z, f[0])
	}
	for _, v := range z[1:] {
		if v != 0x10 {
			t.Fatalf("digital silence is coded inactive: %x", z)
		}
	}
}

func TestInactiveFramesDecodeWithoutDesync(t *testing.T) {
	frames := encodeAll(t, NewEncoder(), speechSilenceSpeech())
	dec := NewDecoder()
	levels := make([]float32, 0, len(frames))
	var decoded, concealed, offPoint uint32
	for _, f := range frames {
		pcm := dec.Decode(f)
		r := dec.TakeFrameReport()
		decoded += uint32(r.Decoded)
		concealed += uint32(r.Concealed)
		offPoint += uint32(r.OffPoint)
		if len(pcm) != 960 {
			t.Fatalf("frame length %d", len(pcm))
		}
		var s float32
		for _, v := range pcm {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				t.Fatal("non-finite output")
			}
			s += v * v
		}
		r2 := sqrtf(s / float32(len(pcm)))
		levels = append(levels, 20.0*log10f(r2+1e-12))
	}
	if concealed != 0 || offPoint != 0 {
		t.Fatalf("own bitstream concealed=%d offPoint=%d", concealed, offPoint)
	}
	if int(decoded) != len(frames)*3 {
		t.Fatalf("decoded %d internal frames, want %d", decoded, len(frames)*3)
	}
	before, silence, after := levels[8], levels[40], levels[75]
	if !(before > -25.0 && after > -25.0) {
		t.Fatalf("talkspurts at %.1f then %.1f dBFS", before, after)
	}
	if absF32(after-before) >= 6.0 {
		t.Fatalf("talkspurt after silence %.1f vs %.1f dBFS", after, before)
	}
	if !(silence < before-20.0) {
		t.Fatalf("inactive stretch at %.1f dBFS", silence)
	}
}

func TestEncoderRejectsBadFrameLengthAndSanitizesInput(t *testing.T) {
	enc := NewEncoder()
	if _, err := enc.Encode(make([]float32, 100)); err == nil {
		t.Fatal("expected error")
	}
	pcm := make([]float32, 960)
	for i := range pcm {
		switch i % 4 {
		case 0:
			pcm[i] = float32(math.NaN())
		case 1:
			pcm[i] = float32(math.Inf(1))
		case 2:
			pcm[i] = float32(math.Inf(-1))
		default:
			pcm[i] = 7.5
		}
	}
	for k := 0; k < 4; k++ {
		f, err := enc.Encode(pcm)
		if err != nil {
			t.Fatal(err)
		}
		if len(f) < 1 {
			t.Fatal("empty frame")
		}
	}
}
