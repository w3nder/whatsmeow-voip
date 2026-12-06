package mlow

import (
	"encoding/binary"
	"math"
	"os"
	"testing"
)

const (
	goldenFrame          = 960
	goldenPackets        = 24
	goldenSamples        = 23040
	goldenClip           = float32(0.0)
	goldenRms            = float32(0.155180)
	goldenPeak           = float32(0.513214)
	goldenChecksum       = uint64(0x5f7aa0e3d0d95e7e)
	goldenFramesChecksum = uint64(0x83defbfbb2b868b2)
)

func goldenSynthInput() []float32 {
	const pi = float32(math.Pi)
	out := make([]float32, 0, goldenPackets*goldenFrame)
	seed := uint32(0x9e3779b9)
	for i := 0; i < goldenPackets*goldenFrame; i++ {
		t := float32(i) / 16000.0
		seed = seed*1664525 + 1013904223
		noise := float32(seed>>8)/8388608.0 - 1.0
		var v float32
		switch (i / goldenFrame) % 4 {
		case 0:
			v = float32(0.30*sinf(float32(float32(float32(2.0*pi)*150.0)*t))) + float32(0.10*sinf(float32(float32(float32(2.0*pi)*300.0)*t)))
		case 1:
			v = 0.18 * noise
		case 2:
			v = float32(0.25*sinf(float32(float32(float32(2.0*pi)*120.0)*t))) + float32(0.05*noise)
		}
		out = append(out, v)
	}
	return out
}

func perturbOneUlp(x []float32, seed uint32) []float32 {
	out := make([]float32, len(x))
	for i, v := range x {
		h := uint32(i)*0x9e3779b9 ^ seed*0x85ebca6b
		h ^= h >> 15
		h *= 0xc2b2ae35
		h ^= h >> 13
		bits := math.Float32bits(v)
		if h&1 == 0 {
			bits ^= 1
		}
		out[i] = math.Float32frombits(bits)
	}
	return out
}

func fnv1a(b []byte) uint64 {
	h := uint64(0xcbf29ce484222325)
	for _, c := range b {
		h ^= uint64(c)
		h *= 0x00000100000001b3
	}
	return h
}

type goldenDigest struct {
	samples  int
	rms      float32
	peak     float32
	clipPct  float32
	checksum uint64
}

func goldenDigestOf(out []int16) goldenDigest {
	n := max(len(out), 1)
	var sq float64
	var peak int32
	clip := 0
	b := make([]byte, 0, len(out)*2)
	for _, s := range out {
		a := int32(s)
		if a < 0 {
			a = -a
		}
		sq = sq + float64(float64(s)*float64(s))
		peak = max(peak, a)
		if a >= 32767 {
			clip++
		}
		b = binary.LittleEndian.AppendUint16(b, uint16(s))
	}
	return goldenDigest{
		samples:  len(out),
		rms:      float32(math.Sqrt(sq/float64(n)) / 32768.0),
		peak:     float32(peak) / 32768.0,
		clipPct:  100.0 * float32(clip) / float32(n),
		checksum: fnv1a(b),
	}
}

func goldenRoundtrip(t *testing.T, input []float32) ([]int16, []byte) {
	t.Helper()
	enc := NewEncoder()
	dec := NewDecoder()
	var out []int16
	var pkts []byte
	for off := 0; off+goldenFrame <= len(input); off += goldenFrame {
		pkt, err := enc.Encode(input[off : off+goldenFrame])
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		pkts = append(pkts, pkt...)
		for _, s := range dec.Decode(pkt) {
			v := clampF32(float32(s*32767.0), -32768.0, 32767.0)
			out = append(out, int16(f64ToI32Sat(float64(v))))
		}
		if dec.hadError {
			t.Fatal("clean corpus raised the range decoder error flag")
		}
	}
	return out, pkts
}

func snrDb(a, b []int16) float64 {
	var sig, e float64
	for i := 0; i < len(a) && i < len(b); i++ {
		x := float64(a[i])
		y := float64(b[i])
		sig += x * x
		d := x - y
		e += d * d
	}
	if e == 0 {
		return math.Inf(1)
	}
	return 10.0 * math.Log10(sig/e)
}

func TestGoldenRoundtripNoRegression(t *testing.T) {
	input := goldenSynthInput()
	out, pkts := goldenRoundtrip(t, input)
	d := goldenDigestOf(out)
	framesChecksum := fnv1a(pkts)
	if os.Getenv("VOIP_GOLDEN") != "" {
		t.Logf("GOLDEN_SAMPLES=%d GOLDEN_RMS=%.6f GOLDEN_PEAK=%.6f GOLDEN_CLIP=%.4f GOLDEN_CHECKSUM=%#016x GOLDEN_FRAMES_CHECKSUM=%#016x", d.samples, d.rms, d.peak, d.clipPct, d.checksum, framesChecksum)
	}
	if d.samples != goldenSamples {
		t.Fatalf("output length drifted: %d", d.samples)
	}
	const tol = 1e-3
	if absF32(d.rms-goldenRms) >= tol {
		t.Errorf("RMS drifted %.6f vs golden %.6f", d.rms, goldenRms)
	}
	if absF32(d.peak-goldenPeak) >= tol {
		t.Errorf("peak drifted %.6f vs golden %.6f", d.peak, goldenPeak)
	}
	if absF32(d.clipPct-goldenClip) >= 0.1 {
		t.Errorf("clip drifted %.4f vs golden %.4f", d.clipPct, goldenClip)
	}
	if framesChecksum != goldenFramesChecksum {
		t.Errorf("encoder bitstream drifted: %#016x vs %#016x", framesChecksum, goldenFramesChecksum)
	}
	if d.checksum != goldenChecksum {
		t.Errorf("output bytes drifted: %#016x vs %#016x (rms=%.6f peak=%.6f)", d.checksum, goldenChecksum, d.rms, d.peak)
	}
}

func TestEncoderOutputIsLastBitChaotic(t *testing.T) {
	input := goldenSynthInput()
	base, _ := goldenRoundtrip(t, input)
	for seed := uint32(1); seed <= 4; seed++ {
		near, _ := goldenRoundtrip(t, perturbOneUlp(input, seed))
		if len(near) != len(base) {
			t.Fatalf("seed %d: output length drifted", seed)
		}
		snr := snrDb(base, near)
		if snr < 10.0 || snr >= 40.0 {
			t.Errorf("seed %d: one-ULP input change gave %.2f dB", seed, snr)
		}
	}
}
