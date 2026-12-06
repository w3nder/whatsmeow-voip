package mlow

import (
	"math"
	"testing"
)

const qmSampleRate = 16000.0

func qmDecodeCapture(t *testing.T) []float32 {
	t.Helper()
	d := NewDecoder()
	var out []float32
	for _, f := range fixtureFrames(t, "inbound_capture_frames.json") {
		out = append(out, d.Decode(f)...)
	}
	return out
}

func qmRms(x []float32) float64 {
	if len(x) == 0 {
		return 0
	}
	var ss float64
	for _, v := range x {
		ss += float64(v) * float64(v)
	}
	return math.Sqrt(ss / float64(len(x)))
}

func qmCorrAtLag(refp, out []float32, lag int) float64 {
	n := min(max(len(refp)-lag, 0), len(out))
	if n < 16 {
		return 0
	}
	r := refp[lag : lag+n]
	o := out[:n]
	var mr, mo float64
	for i := 0; i < n; i++ {
		mr += float64(r[i])
		mo += float64(o[i])
	}
	mr /= float64(n)
	mo /= float64(n)
	var sxy, sxx, syy float64
	for i := 0; i < n; i++ {
		dr := float64(r[i]) - mr
		dz := float64(o[i]) - mo
		sxy += dr * dz
		sxx += dr * dr
		syy += dz * dz
	}
	if sxx < 1e-12 || syy < 1e-12 {
		return 0
	}
	return sxy / math.Sqrt(sxx*syy)
}

func qmBestDelayCorr(refp, out []float32, maxLag int) (int, float64) {
	bestLag, best := 0, math.Inf(-1)
	for lag := 0; lag <= maxLag; lag++ {
		if c := qmCorrAtLag(refp, out, lag); c > best {
			bestLag, best = lag, c
		}
	}
	return bestLag, best
}

func qmNearZeroFraction(x []float32) float64 {
	const w = 960
	zeros, total := 0, 0
	for off := 0; off < len(x); off += w {
		chunk := x[off:min(off+w, len(x))]
		if qmRms(chunk) < 0.003 {
			continue
		}
		for _, v := range chunk {
			if math.Abs(float64(v)) < 1e-4 {
				zeros++
			}
			total++
		}
	}
	if total == 0 {
		return 0
	}
	return float64(zeros) / float64(total)
}

func qmGoertzel(x []float32, freqHz float64) float64 {
	w := 2.0 * math.Pi * freqHz / qmSampleRate
	c := 2.0 * math.Cos(w)
	var s1, s2 float64
	for _, v := range x {
		s0 := float64(v) + c*s1 - s2
		s2 = s1
		s1 = s0
	}
	return s1*s1 + s2*s2 - c*s1*s2
}

func qmBandEnergy(x []float32) (float64, float64, float64) {
	var lo, mid, hi float64
	for f := 100.0; f < 7900.0; f += 100.0 {
		p := qmGoertzel(x, f)
		switch {
		case f < 700.0:
			lo += p
		case f < 4000.0:
			mid += p
		default:
			hi += p
		}
	}
	return lo, mid, hi
}

func TestDecodeMatchesRefUsesmplMetrics(t *testing.T) {
	out := qmDecodeCapture(t)
	refp := pcmRef(t, "ref_usesmpl_expected.raw")
	if len(out) != len(refp) {
		t.Fatalf("decode length %d must match the reference %d", len(out), len(refp))
	}
	lo, mid, hi := qmBandEnergy(out)
	rlo, _, rhi := qmBandEnergy(refp)
	ourRms := qmRms(out)
	refRms := qmRms(refp)
	gap := qmNearZeroFraction(out)
	_, c := qmBestDelayCorr(refp, out, 128)
	hiRatio := hi / max(rhi, 1e-30)
	loRatio := lo / max(rlo, 1e-30)
	if hiRatio < 0.35 || hiRatio >= 3.0 {
		t.Errorf("hi-band ratio %.3f out of [0.35, 3.0): out=%.3e ref=%.3e mid=%.3e", hiRatio, hi, rhi, mid)
	}
	if loRatio >= 2.5 {
		t.Errorf("low-band ratio %.3f too boomy", loRatio)
	}
	if gap >= 0.32 {
		t.Errorf("inter-pulse gap fraction %.4f >= 0.32", gap)
	}
	if ourRms < refRms*0.4 || ourRms >= refRms*2.2 {
		t.Errorf("rms %.4f vs ref %.4f out of range", ourRms, refRms)
	}
	if c <= 0.55 {
		t.Errorf("delay-aligned corr %.4f <= 0.55", c)
	}
}
