package mlow

import (
	"math"
	"testing"
)

const fftTestPercN = 512 + 64

type refFftScratch struct {
	arena []cpx
	cin   []cpx
	spec  []cpx
	tout  []cpx
	twFwd fftTwiddles
	twBwd fftTwiddles
}

func newRefFftScratch(n int) *refFftScratch {
	return &refFftScratch{
		arena: make([]cpx, fftArenaLen(n)),
		cin:   make([]cpx, n),
		spec:  make([]cpx, n),
		tout:  make([]cpx, n),
		twFwd: newFftTwiddles(n, -1.0),
		twBwd: newFftTwiddles(n, 1.0),
	}
}

func rfftForwardOrderedRefSc(time, f []float32, sc *refFftScratch) {
	n := len(time)
	for i := range n {
		sc.cin[i] = cpx{re: time[i]}
	}
	cfft(sc.cin, sc.spec, sc.arena, &sc.twFwd)
	f[0] = sc.spec[0].re
	f[1] = sc.spec[n/2].re
	for i := 1; i < n/2; i++ {
		f[2*i] = sc.spec[i].re
		f[2*i+1] = sc.spec[i].im
	}
}

func rfftBackwardOrderedRefSc(f, time []float32, sc *refFftScratch) {
	n := len(f)
	sc.spec[0] = cpx{re: f[0]}
	sc.spec[n/2] = cpx{re: f[1]}
	for i := 1; i < n/2; i++ {
		re := f[2*i]
		im := f[2*i+1]
		sc.spec[i] = cpx{re: re, im: im}
		sc.spec[n-i] = cpx{re: re, im: -im}
	}
	cfft(sc.spec, sc.tout, sc.arena, &sc.twBwd)
	for i := range n {
		time[i] = sc.tout[i].re
	}
}

func rfftForwardOrdered(time, f []float32) {
	rfftForwardOrderedSc(time, f, newFftScratch(len(time)))
}

func rfftBackwardOrdered(f, time []float32) {
	rfftBackwardOrderedSc(f, time, newFftScratch(len(f)))
}

func TestTwiddleTableIsBitExact(t *testing.T) {
	for _, top := range []int{fftTestPercN, 512} {
		for _, sign := range []float32{-1.0, 1.0} {
			tw := newFftTwiddles(top, sign)
			n := top
			for n > 1 {
				p := smallestFactor(n)
				if p == n {
					bt := tw.baseFor(n)
					if bt == nil {
						t.Fatalf("base twiddle table missing for n=%d", n)
					}
					for k := range n {
						for j := range n {
							want := baseTwiddle(n, k, j, sign)
							got := bt[k*n+j]
							if math.Float32bits(got.re) != math.Float32bits(want.re) || math.Float32bits(got.im) != math.Float32bits(want.im) {
								t.Fatalf("base mismatch n=%d k=%d j=%d sign=%v", n, k, j, sign)
							}
						}
					}
					break
				}
				ct := tw.combineFor(n)
				if ct == nil {
					t.Fatalf("combine twiddle table missing for n=%d", n)
				}
				for k := range n {
					for q := range p {
						want := combineTwiddle(n, k, q, sign)
						got := ct[k*p+q]
						if math.Float32bits(got.re) != math.Float32bits(want.re) || math.Float32bits(got.im) != math.Float32bits(want.im) {
							t.Fatalf("combine mismatch n=%d k=%d q=%d sign=%v", n, k, q, sign)
						}
					}
				}
				n /= p
			}
		}
	}
}

func TestFftOfLengthOneIsTheIdentity(t *testing.T) {
	sc := newFftScratch(1)
	input := []cpx{{re: 0.25, im: -0.5}}
	out := []cpx{{}}
	cfft(input, out, sc.arena, &sc.twFwd)
	if math.Float32bits(out[0].re) != math.Float32bits(input[0].re) || math.Float32bits(out[0].im) != math.Float32bits(input[0].im) {
		t.Fatal("length-1 transform must be the identity")
	}
}

func TestPercwNfftIs576NonPow2(t *testing.T) {
	if fftTestPercN != 576 || fftTestPercN&(fftTestPercN-1) == 0 {
		t.Fatal("576 is not a power of two")
	}
}

type fftSignal struct {
	name string
	x    []float32
}

func rfftTestSignals(n int) []fftSignal {
	noise := make([]float32, n)
	seed := uint32(12345)
	for i := range noise {
		seed = seed*196314165 + 907633515
		noise[i] = float32(seed>>8)/float32(uint32(1)<<23) - 1.0
	}
	tone := make([]float32, n)
	for i := range tone {
		tt := float32(i) / float32(n)
		tone[i] = sinf(2.0*smplPi*13.0*tt) * (0.5 - 0.5*cosf(2.0*smplPi*tt))
	}
	impulse := make([]float32, n)
	impulse[n/3] = 1.0
	step := make([]float32, n)
	for i := range step {
		if i < n/2 {
			step[i] = 1.0
		} else {
			step[i] = -1.0
		}
	}
	return []fftSignal{{"tone", tone}, {"noise", noise}, {"impulse", impulse}, {"step", step}}
}

func rmsF32(v []float32) float32 {
	var s float64
	for _, x := range v {
		s += float64(x * x)
	}
	return float32(math.Sqrt(s / float64(len(v))))
}

func maxAbsDiff(a, b []float32) float32 {
	var m float32
	for i := range a {
		m = max(m, absf(a[i]-b[i]))
	}
	return m
}

func TestRfftMatchesFullLengthImplementation(t *testing.T) {
	const tol float32 = 1e-4
	for _, n := range []int{512, fftTestPercN} {
		sc := newFftScratch(n)
		rsc := newRefFftScratch(n)
		for _, sig := range rfftTestSignals(n) {
			want := make([]float32, n)
			rfftForwardOrderedRefSc(sig.x, want, rsc)
			got := make([]float32, n)
			rfftForwardOrderedSc(sig.x, got, sc)
			if rms, err := rmsF32(want), maxAbsDiff(want, got); err > tol*rms {
				t.Fatalf("forward n=%d %s: max abs error %e exceeds %e * rms %e", n, sig.name, err, tol, rms)
			}
			wantT := make([]float32, n)
			rfftBackwardOrderedRefSc(want, wantT, rsc)
			gotT := make([]float32, n)
			rfftBackwardOrderedSc(want, gotT, sc)
			if trms, terr := rmsF32(wantT), maxAbsDiff(wantT, gotT); terr > tol*trms {
				t.Fatalf("backward n=%d %s: max abs error %e exceeds %e * rms %e", n, sig.name, terr, tol, trms)
			}
		}
	}
}

func exactRfftOrdered(x []float32) []float64 {
	n := len(x)
	out := make([]float64, n)
	bin := func(k int) (float64, float64) {
		var re, im float64
		for j, v := range x {
			ang := -2.0 * math.Pi * float64(k) * float64(j) / float64(n)
			re += float64(v) * math.Cos(ang)
			im += float64(v) * math.Sin(ang)
		}
		return re, im
	}
	out[0], _ = bin(0)
	out[1], _ = bin(n / 2)
	for k := 1; k < n/2; k++ {
		out[2*k], out[2*k+1] = bin(k)
	}
	return out
}

func TestRfftErrorIsAtFullLengthLevel(t *testing.T) {
	const maxRel = 1e-4
	const maxRatio = 8.0
	for _, n := range []int{512, fftTestPercN} {
		sc := newFftScratch(n)
		rsc := newRefFftScratch(n)
		for _, sig := range rfftTestSignals(n) {
			exact := exactRfftOrdered(sig.x)
			r := make([]float32, n)
			rfftForwardOrderedRefSc(sig.x, r, rsc)
			sp := make([]float32, n)
			rfftForwardOrderedSc(sig.x, sp, sc)
			dist := func(got []float32) float64 {
				var m float64
				for i := range got {
					m = max(m, math.Abs(float64(got[i])-exact[i]))
				}
				return m
			}
			dr, ds := dist(r), dist(sp)
			var ss float64
			for _, v := range exact {
				ss += v * v
			}
			rms := math.Sqrt(ss / float64(n))
			if dr > maxRel*rms || ds > maxRel*rms {
				t.Fatalf("n=%d %s: distance to the exact DFT exceeds bound (reference %e, split %e)", n, sig.name, dr, ds)
			}
			if ds > maxRatio*max(dr, math.SmallestNonzeroFloat64) {
				t.Fatalf("n=%d %s: split path is %.2fx further from the exact DFT", n, sig.name, ds/dr)
			}
		}
	}
}

func TestRfftRoundtripIsUnnormalizedIdentity(t *testing.T) {
	for _, n := range []int{512, fftTestPercN} {
		sc := newFftScratch(n)
		for _, sig := range rfftTestSignals(n) {
			f := make([]float32, n)
			rfftForwardOrderedSc(sig.x, f, sc)
			back := make([]float32, n)
			rfftBackwardOrderedSc(f, back, sc)
			for i := range back {
				expected := sig.x[i] * float32(n)
				if absf(back[i]-expected) >= 1e-1*(1.0+absf(expected)) {
					t.Fatalf("n=%d %s idx %d: got %v want %v", n, sig.name, i, back[i], expected)
				}
			}
		}
	}
}

func TestFftRoundtrip(t *testing.T) {
	n := fftTestPercN
	x := make([]float32, n)
	s := uint32(12345)
	for i := range x {
		s = s*196314165 + 907633515
		x[i] = float32(s>>8)/float32(uint32(1)<<23) - 1.0
	}
	f := make([]float32, n)
	rfftForwardOrdered(x, f)
	back := make([]float32, n)
	rfftBackwardOrdered(f, back)
	for i := range x {
		expected := x[i] * float32(n)
		if absf(back[i]-expected) >= 1e-1*(1.0+absf(expected)) {
			t.Fatalf("idx %d: got %v want %v", i, back[i], expected)
		}
	}
}

func TestPowerSpectrumOfCosine(t *testing.T) {
	n := fftTestPercN
	k := 9
	x := make([]float32, n)
	for i := range x {
		x[i] = cosf(2.0 * smplPi * float32(k) * float32(i) / float32(n))
	}
	f := make([]float32, n)
	rfftForwardOrdered(x, f)
	pk := f[2*k]*f[2*k] + f[2*k+1]*f[2*k+1]
	expected := (float32(n) / 2.0) * (float32(n) / 2.0)
	if absf(pk-expected) >= 1e-2*expected {
		t.Fatalf("bin %d power %v, want %v", k, pk, expected)
	}
	m := 40
	pm := f[2*m]*f[2*m] + f[2*m+1]*f[2*m+1]
	if pm >= 1e-2*expected {
		t.Fatalf("bin %d power %v not ~0", m, pm)
	}
}
