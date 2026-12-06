package mlow

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
)

func qtGenTone(freqHz float64, n int, amp float32) []float32 {
	out := make([]float32, n)
	for i := range out {
		t := float64(i) / 16000.0
		out[i] = float32(float64(amp) * math.Cos(2.0*math.Pi*freqHz*t))
	}
	return out
}

func qtGenVoicedHarmonic(f0Hz float64, n int, amp float32) []float32 {
	const nHarm = 6
	out := make([]float32, n)
	for i := range out {
		var s float64
		for k := 1; k <= nHarm; k++ {
			t := float64(i) / 16000.0
			s += (1.0 / float64(k)) * math.Cos(2.0*math.Pi*float64(k)*f0Hz*t)
		}
		out[i] = float32(float64(amp) * s / 2.0)
	}
	return out
}

func qtGenWhiteNoise(n int, amp float32) []float32 {
	state := uint32(0x12345678)
	out := make([]float32, n)
	for i := range out {
		state = state*1664525 + 1013904223
		v := float64(int32(state)) / float64(math.MaxInt32)
		out[i] = float32(float64(amp) * v)
	}
	return out
}

func qtGenChirp(fLo, fHi float64, n int, amp float32) []float32 {
	out := make([]float32, n)
	phase := 0.0
	for i := range out {
		f := fLo + (fHi-fLo)*(float64(i)/float64(n))
		phase += 2.0 * math.Pi * f / 16000.0
		out[i] = float32(float64(amp) * math.Cos(phase))
	}
	return out
}

func synthMicPcm() []int16 {
	const sr = 16000.0
	const frame = 960
	const seg = 10
	lcg := uint32(0x12345678)
	nextUnit := func() float64 {
		lcg = lcg*1664525 + 1013904223
		return float64(int32(lcg)) / float64(math.MaxInt32)
	}
	out := make([]float32, 0, 11*seg*frame)
	voiced := func(f0, amp, noise float64) {
		t0 := len(out)
		for i := 0; i < seg*frame; i++ {
			t := float64(t0+i) / sr
			var s float64
			for k := 1; k <= 5; k++ {
				fk := float64(k) * f0
				d := (fk - 700.0) / 600.0
				g := (1.0 / math.Pow(float64(k), 1.3)) * (0.6 + 0.5*math.Exp(-(d*d)))
				s += g * math.Cos(2.0*math.Pi*fk*t)
			}
			n := nextUnit()
			out = append(out, float32((amp*s/2.0)+noise*n))
		}
	}
	noiseBlock := func(amp float64) {
		for i := 0; i < seg*frame; i++ {
			out = append(out, float32(amp*nextUnit()))
		}
	}
	silenceBlock := func() {
		out = append(out, make([]float32, seg*frame)...)
	}
	voiced(150.0, 0.30, 0.03)
	voiced(130.0, 0.30, 0.03)
	noiseBlock(0.12)
	voiced(150.0, 0.22, 0.04)
	voiced(130.0, 0.30, 0.03)
	voiced(150.0, 0.30, 0.03)
	silenceBlock()
	noiseBlock(0.06)
	voiced(130.0, 0.30, 0.03)
	noiseBlock(0.02)
	voiced(150.0, 0.30, 0.03)

	pcm := make([]int16, len(out))
	for i, v := range out {
		pcm[i] = int16(f64ToI32Sat(float64(clampF32(v*32767.0, -32768.0, 32767.0))))
	}
	return pcm
}

func synthMicBytes() []byte {
	pcm := synthMicPcm()
	b := make([]byte, 0, len(pcm)*2)
	for _, s := range pcm {
		b = binary.LittleEndian.AppendUint16(b, uint16(s))
	}
	return b
}

func qtCorr(a, b []float32) float64 {
	var sxy, sxx, syy float64
	for i := 0; i < len(a) && i < len(b); i++ {
		x, y := float64(a[i]), float64(b[i])
		sxy += x * y
		sxx += x * x
		syy += y * y
	}
	if sxx < 1e-12 || syy < 1e-12 {
		return 0
	}
	return sxy / math.Sqrt(sxx*syy)
}

func qtRms(x []float32) float64 {
	var ss float64
	for _, v := range x {
		ss += float64(v) * float64(v)
	}
	return math.Sqrt(ss / float64(len(x)))
}

func qtGoertzel(x []float32, freqHz, sr float64) float64 {
	w := 2.0 * math.Pi * freqHz / sr
	c := 2.0 * math.Cos(w)
	var s1, s2 float64
	for _, v := range x {
		s0 := float64(v) + c*s1 - s2
		s2 = s1
		s1 = s0
	}
	return s1*s1 + s2*s2 - c*s1*s2
}

func qtNormalizedAutocorr(x []float32, lag int) float64 {
	if lag >= len(x) {
		return 0
	}
	var num, e1, e2 float64
	for i := lag; i < len(x); i++ {
		a, b := float64(x[i]), float64(x[i-lag])
		num += a * b
		e1 += a * a
		e2 += b * b
	}
	if e1 < 1e-12 || e2 < 1e-12 {
		return 0
	}
	return num / math.Sqrt(e1*e2)
}

func qtPeakAutocorr(x []float32, lo, hi int) float64 {
	best := 0.0
	for lag := lo; lag <= hi; lag++ {
		best = max(best, math.Abs(qtNormalizedAutocorr(x, lag)))
	}
	return best
}

func qtRoundTrip(t *testing.T, pcm []float32) []float32 {
	t.Helper()
	const frame = 960
	enc := NewEncoder()
	dec := NewDecoder()
	out := make([]float32, 0, len(pcm))
	for i := 0; i+frame <= len(pcm); i += frame {
		f, err := enc.Encode(pcm[i : i+frame])
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, dec.Decode(f)...)
	}
	return out
}

func qtEnvelope(x []float32, win int) []float32 {
	out := make([]float32, len(x)/win)
	for i := range out {
		var s float32
		for _, v := range x[i*win : (i+1)*win] {
			s = s + float32(v*v)
		}
		out[i] = sqrtf(s / float32(win))
	}
	return out
}

func TestSynthMicRawMatchesGenerator(t *testing.T) {
	committed := fixtureBytes(t, "synth_mic.raw")
	generated := synthMicBytes()
	if len(generated) != len(committed) {
		t.Fatalf("synth_mic.raw length drifted: generator %d vs committed %d", len(generated), len(committed))
	}
	if !bytes.Equal(generated, committed) {
		t.Fatal("synthMicPcm no longer matches committed synth_mic.raw byte-for-byte")
	}
}

func TestSpeechEnergyContourTracksInput(t *testing.T) {
	raw := fixtureBytes(t, "synth_mic.raw")
	pcm := make([]float32, len(raw)/2)
	for i := range pcm {
		pcm[i] = float32(int16(binary.LittleEndian.Uint16(raw[2*i:]))) / 32768.0
	}
	out := qtRoundTrip(t, pcm)
	const delay = 48
	const win = 320
	ea := qtEnvelope(pcm, win)
	eb := qtEnvelope(out[min(delay, len(out)):], win)
	m := min(len(ea), len(eb))
	if ec := qtCorr(ea[:m], eb[:m]); ec <= 0.45 {
		t.Fatalf("envelope correlation %.3f too low", ec)
	}
	ri, ro := qtRms(pcm), qtRms(out)
	if !(ro > 0.3*ri && ro < 3.0*ri) {
		t.Fatalf("decoded RMS %.4f not within [0.3x,3x] of input RMS %.4f", ro, ri)
	}
}

func TestToneSpectralConcentration(t *testing.T) {
	const freq = 550.0
	const frame = 960
	out := qtRoundTrip(t, qtGenTone(freq, frame*5, 0.4))
	steady := out[frame:]
	sig := qtGoertzel(steady, freq, 16000.0)
	ctrl := 0.0
	for _, f := range []float64{freq / 2.0, freq * 1.7, freq*2.0 + 50.0, 1500.0} {
		ctrl = max(ctrl, qtGoertzel(steady, f, 16000.0))
	}
	ratio := math.Inf(1)
	if ctrl > 0 {
		ratio = sig / ctrl
	}
	if ratio <= 3.0 {
		t.Fatalf("spectral concentration ratio %.1fx < 3x", ratio)
	}
}

func TestSilenceStaysSilent(t *testing.T) {
	const frame = 960
	out := qtRoundTrip(t, make([]float32, frame*4))
	if r := qtRms(out[frame:]); r >= 0.01 {
		t.Fatalf("silence decoded RMS %.6f", r)
	}
}

func TestVoicedHarmonicHasPitchPeriodicity(t *testing.T) {
	const frame = 960
	for _, f0 := range []float64{150.0, 130.0, 120.0} {
		pcm := qtGenVoicedHarmonic(f0, frame*6, 0.3)
		out := qtRoundTrip(t, pcm)
		lag := int(math.Round(16000.0 / f0))
		if in := math.Abs(qtNormalizedAutocorr(pcm[frame:], lag)); in <= 0.5 {
			t.Fatalf("f0=%v: input autocorr %.3f", f0, in)
		}
		if ac := math.Abs(qtNormalizedAutocorr(out[frame:], lag)); ac <= 0.4 {
			t.Fatalf("f0=%v lag=%d: decoded autocorr %.3f < 0.4", f0, lag, ac)
		}
	}
}

func TestNoiseDoesNotProducePitchPeriodicity(t *testing.T) {
	const frame = 960
	out := qtRoundTrip(t, qtGenWhiteNoise(frame*4, 0.3))
	steady := out[frame:]
	if p := qtPeakAutocorr(steady, 80, 143); p >= 0.8 {
		t.Fatalf("noise peak autocorr %.3f >= 0.8", p)
	}
	if r := qtRms(steady); r <= 0.001 {
		t.Fatalf("noise decoded RMS %.6f too low", r)
	}
}

func TestChirpTracksFrequency(t *testing.T) {
	const nFrames = 8
	const frame = 960
	out := qtRoundTrip(t, qtGenChirp(300.0, 800.0, frame*nFrames, 0.3))
	dom := func(seg []float32) float64 {
		bestP, bestF := 0.0, 0.0
		for f := 100.0; f < 1500.0; f += 5.0 {
			if p := qtGoertzel(seg, f, 16000.0); p > bestP {
				bestP, bestF = p, f
			}
		}
		return bestF
	}
	if len(out) < nFrames*frame {
		t.Fatalf("decoded output too short: %d", len(out))
	}
	early := dom(out[frame : 3*frame])
	late := dom(out[(nFrames-3)*frame : nFrames*frame])
	if late <= early {
		t.Fatalf("dominant frequency did not rise: early=%.0f late=%.0f", early, late)
	}
}

func TestEnergyTracksInputLevel(t *testing.T) {
	const frame = 960
	prev := 0.0
	for _, amp := range []float32{0.05, 0.15, 0.35} {
		out := qtRoundTrip(t, qtGenWhiteNoise(frame*4, amp))
		r := qtRms(out[frame:])
		if r <= prev {
			t.Fatalf("energy not monotone: amp=%v rms=%.4f prev=%.4f", amp, r, prev)
		}
		prev = r
	}
	silent := qtRoundTrip(t, make([]float32, frame*4))
	if r := qtRms(silent[frame:]); r >= prev/5.0 {
		t.Fatalf("silence rms %.4f too close to loud %.4f", r, prev)
	}
}

func TestVoicedFundamentalSurvivesInSpectrum(t *testing.T) {
	const frame = 960
	for _, f0 := range []float64{150.0, 130.0, 120.0} {
		out := qtRoundTrip(t, qtGenVoicedHarmonic(f0, frame*6, 0.3))
		steady := out[frame:]
		ef0 := qtGoertzel(steady, f0, 16000.0)
		ctrl := 0.0
		for _, f := range []float64{f0 * 0.5, f0 * 1.5, f0 * 2.5} {
			ctrl = max(ctrl, qtGoertzel(steady, f, 16000.0))
		}
		ratio := math.Inf(1)
		if ctrl > 0 {
			ratio = ef0 / ctrl
		}
		if ratio <= 5.0 {
			t.Fatalf("f0=%v: fundamental ratio %.1fx < 5x", f0, ratio)
		}
	}
}

type qtE2eRec struct {
	frame []byte
	pcm   []float32
}

func qtE2eVectors(t *testing.T) []qtE2eRec {
	t.Helper()
	var out []qtE2eRec
	for _, r := range fxSlice(t, fixtureDecode(t, "e2e_vectors.cbor.zst")) {
		m := fxMap(t, r)
		out = append(out, qtE2eRec{frame: fxHex(t, m["frame"]), pcm: fxF32s(t, m["pcm"])})
	}
	return out
}

func TestDecoderTracksEnergyEnvelope(t *testing.T) {
	dec := NewDecoder()
	type pair struct{ ref, got float64 }
	var active []pair
	for _, rec := range qtE2eVectors(t) {
		got := dec.Decode(rec.frame)
		rr := qtRms(rec.pcm)
		if rr > 0.005 {
			active = append(active, pair{rr, qtRms(got)})
		}
	}
	if len(active) == 0 {
		t.Fatal("no active frames found")
	}
	failures := 0
	for i, p := range active {
		if p.got < p.ref/10.0 || p.got > p.ref*10.0 {
			t.Logf("active frame %d: ref RMS=%.4f got RMS=%.6f", i, p.ref, p.got)
			failures++
		}
	}
	if failures != 0 {
		t.Fatalf("%d/%d active frames >10x off the reference", failures, len(active))
	}
}

func TestDecoderSilenceFramesProduceZero(t *testing.T) {
	dec := NewDecoder()
	for i, rec := range qtE2eVectors(t) {
		rr := qtRms(rec.pcm)
		got := qtRms(dec.Decode(rec.frame))
		isSid := len(rec.frame) > 0 && rec.frame[0]&0x80 != 0
		if rr < 0.001 && isSid && got >= 0.001 {
			t.Fatalf("frame %d: reference silent but decoded RMS %.6f", i, got)
		}
	}
}

func TestVoicedHarmonicLowAmplitudeTracksInput(t *testing.T) {
	const frame = 960
	pcm := qtGenVoicedHarmonic(130.0, frame*8, 0.05)
	out := qtRoundTrip(t, pcm)
	steadyIn := pcm[frame:]
	best := 0.0
	for d := 0; d < 128; d++ {
		if frame+d >= len(out) {
			break
		}
		n := min(len(steadyIn), len(out)-frame-d)
		best = max(best, math.Abs(qtCorr(steadyIn[:n], out[frame+d:frame+d+n])))
	}
	if best <= 0.7 {
		t.Fatalf("low-amplitude harmonic best |corr| %.3f < 0.7", best)
	}
}

func TestVoicedHarmonicMultipleFramesNoPanic(t *testing.T) {
	const nFrames = 6
	const frame = 960
	pcm := qtGenVoicedHarmonic(130.0, frame*nFrames, 0.3)
	enc := NewEncoder()
	dec := NewDecoder()
	total := 0
	for i := 0; i < nFrames; i++ {
		f, err := enc.Encode(pcm[i*frame : (i+1)*frame])
		if err != nil {
			t.Fatal(err)
		}
		if f[0] != 0x50 {
			t.Fatalf("frame %d: TOC %#x", i, f[0])
		}
		total += len(dec.Decode(f))
	}
	if total != frame*nFrames {
		t.Fatalf("decoded %d samples", total)
	}
}

func TestCapturedInboundMlowDecodesClean(t *testing.T) {
	frames := fixtureFrames(t, "inbound_capture_frames.json")
	if len(frames) == 0 {
		t.Fatal("capture is empty")
	}
	dec := NewDecoder()
	var all []float32
	active := 0
	for _, f := range frames {
		pcm := dec.Decode(f)
		if len(pcm) == 0 {
			t.Fatal("every frame decodes to non-empty PCM")
		}
		if qtRms(pcm) > 0.005 {
			active++
		}
		all = append(all, pcm...)
	}
	overall := qtRms(all)
	var peak float32
	clip := 0
	for _, v := range all {
		peak = max(peak, absF32(v))
		if absF32(v) >= 0.999 {
			clip++
		}
	}
	clipPct := 100.0 * float64(clip) / float64(len(all))
	if overall < 0.01 || overall >= 0.20 {
		t.Fatalf("inbound RMS %.4f outside voice range", overall)
	}
	if peak >= 0.95 {
		t.Fatalf("inbound peak %.4f near full-scale", peak)
	}
	if clipPct >= 0.5 {
		t.Fatalf("inbound %.2f%% samples clipped", clipPct)
	}
	if active <= len(frames)/10 {
		t.Fatalf("only %d/%d active frames", active, len(frames))
	}
}

func TestInboundCaptureFramesCoverConfig1AndConfig2Tocs(t *testing.T) {
	frames := fixtureFrames(t, "inbound_capture_frames.json")
	has := func(want byte) bool {
		for _, f := range frames {
			if len(f) > 0 && f[0] == want {
				return true
			}
		}
		return false
	}
	for _, want := range []byte{0x10, 0x12, 0x50} {
		if !has(want) {
			t.Fatalf("fixture lost %#02x frames", want)
		}
	}
}

func TestWasmDerivedFramesDecodeToWasmReference(t *testing.T) {
	frames := fixtureFrames(t, "wasm_derived_frames.json")
	refp := pcmRef(t, "wasm_derived_ref.raw")
	if len(refp) != len(frames)*960 {
		t.Fatalf("ref must hold 960 samples/frame")
	}
	dec := NewDecoder()
	nActive := 0
	corrSum := 0.0
	worst := 1.0
	for k, f := range frames {
		out := dec.Decode(f)
		if len(out) != 960 {
			t.Fatalf("frame %d: decoded %d samples", k, len(out))
		}
		expected := refp[k*960 : (k+1)*960]
		eOut, eRef := qtRms(out), qtRms(expected)
		if eRef < 0.005 {
			if eOut >= 0.02 {
				t.Fatalf("frame %d: quiet ref %.4f decoded loud at %.4f", k, eRef, eOut)
			}
			continue
		}
		c := qtCorr(out, expected)
		worst = min(worst, c)
		corrSum += c
		nActive++
		if r := eOut / eRef; r < 0.25 || r >= 4.0 {
			t.Fatalf("frame %d: energy ratio %.4f vs %.4f outside 4x band", k, eOut, eRef)
		}
	}
	if nActive <= len(frames)/2 {
		t.Fatalf("only %d/%d active frames", nActive, len(frames))
	}
	if mean := corrSum / float64(nActive); mean <= 0.90 {
		t.Fatalf("mean active-frame correlation %.4f too low", mean)
	}
	if worst <= 0.70 {
		t.Fatalf("worst active-frame correlation %.4f too low", worst)
	}
}
