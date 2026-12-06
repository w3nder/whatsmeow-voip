package mlow

import (
	"math"
	"testing"
)

func TestCachedLpcWindowsMatchPerCallGenerationBitwise(t *testing.T) {
	for _, useLong := range []bool{true, false, true, false} {
		trailing := lpcWin3ShortLen
		if useLong {
			trailing = lpcWin3LongLen
		}
		leading := make([]float32, smplLpcWin120msLen)
		for i := range leading {
			leading[i] = sinf((float32(i) + 1.0) / (float32(smplLpcWin120msLen) + 1.0) * smplPi / 2.0)
		}
		ending := make([]float32, trailing)
		for i := range ending {
			ending[i] = cosf((float32(i) + 1.0) / (float32(trailing) + 1.0) * smplPi / 2.0)
		}
		for _, scale := range []float32{0.0, float32(math.Copysign(0, -1)), 0.001, -1.0, 32768.0} {
			var input [smplLpcBufLen]float32
			for i := range input {
				input[i] = (float32(i) - 224.0) * scale
			}
			actual := smplWindowLpc20(&input, useLong)
			for i := range smplLpcBufLen {
				var expected float32
				switch {
				case i < smplLpcWin120msLen:
					expected = input[i] * leading[i]
				case i < smplLpcBufLen-lpcWin3LongLen:
					expected = input[i]
				case i < smplLpcBufLen-lpcWin3LongLen+trailing:
					expected = input[i] * ending[i-(smplLpcBufLen-lpcWin3LongLen)]
				default:
					expected = 0.0
				}
				if math.Float32bits(actual[i]) != math.Float32bits(expected) {
					t.Fatalf("long=%v scale=%v sample=%d", useLong, scale, i)
				}
			}
		}
	}
}

func TestA2nlsfMatchesC(t *testing.T) {
	recs := fxSlice(t, fixtureDecode(t, "lsf_quant_io.cbor.zst"))
	var worst float32
	for n, rv := range recs {
		r := fxMap(t, rv)
		a := fxF32s(t, r["A"])
		want := fxF32s(t, r["lsf"])
		got := smplA2nlsf16(a)
		for k := range smplLpcOrder {
			d := absf(got[k] - want[k])
			worst = max(worst, d)
			if d >= 1e-4 {
				t.Fatalf("rec %d nlsf[%d] %.7f != ref %.7f (d=%.2e)", n, k, got[k], want[k], d)
			}
		}
	}
	t.Logf("a2nlsf worst abs error = %.3e", worst)
}

func TestFrontEndAMatchesC(t *testing.T) {
	recs := fxSlice(t, fixtureDecode(t, "fe_dump.cbor.zst"))
	if len(recs) < 12 {
		t.Fatal("need front-end vectors")
	}
	var worst, worstWin float32
	for n, rv := range recs {
		r := fxMap(t, rv)
		lpcbuf := fxF32s(t, r["lpcbuf"])
		numframe := fxInt(t, r["numframe"])
		if len(lpcbuf) != smplLpcBufLen {
			t.Fatalf("lpcbuf len %d", len(lpcbuf))
		}
		var buf [smplLpcBufLen]float32
		copy(buf[:], lpcbuf)
		win := smplWindowLpc20(&buf, numframe < 2)
		wantWin := fxF32s(t, r["windowed"])
		for k := range smplLpcBufLen {
			worstWin = max(worstWin, absf(win[k]-wantWin[k]))
		}
		a, _ := lpcAnalyzeUnexpanded(&win, newLpcFftScratch())
		lpcBweExpand(a[:], smplLpcOrder, 0.9999)
		wantA := fxF32s(t, r["A"])
		r0 := fxFloat(t, fxSlice(t, r["R"])[0])
		var rd float32
		for k := 0; k <= smplLpcOrder; k++ {
			rd = max(rd, absf(a[k]-wantA[k]))
		}
		worst = max(worst, rd)
		if r0 > 1e-7 && rd >= 5e-3 {
			t.Fatalf("rec %d (nf %d, R0=%.2e) |dA|=%.2e too large", n, numframe, r0, rd)
		}
	}
	if worstWin >= 1e-6 {
		t.Fatalf("windowing |dwin|=%.2e", worstWin)
	}
	t.Logf("front-end worst |dA| = %.3e", worst)
}

func TestFrontEndMatchesShippedWasm(t *testing.T) {
	records := fxSlice(t, fixtureDecode(t, "wasm_fe.cbor.zst"))
	if len(records) != 330 {
		t.Fatalf("want 330 records, got %d", len(records))
	}
	for i, rv := range records {
		r := fxMap(t, rv)
		lpcbuf := fxF32s(t, r["lpcbuf"])
		if len(lpcbuf) != smplLpcBufLen {
			t.Fatalf("case %d: lpcbuf len %d", i, len(lpcbuf))
		}
		var input [smplLpcBufLen]float32
		copy(input[:], lpcbuf)
		window := smplWindowLpc20(&input, fxInt(t, r["numframe"]) < 2)
		for k, want := range fxF32s(t, r["windowed"]) {
			if absf(window[k]-want) >= 1e-6 {
				t.Fatalf("window case %d", i)
			}
		}
		a, f2 := smplLpcAnalyzeWithF2(&window, newLpcFftScratch())
		expectedA := fxF32s(t, r["A"])
		var maxErr, errSum float32
		for k := range a {
			e := absf(a[k] - expectedA[k])
			maxErr = max(maxErr, e)
			errSum += e
		}
		var inputPeak float32
		for _, x := range window {
			inputPeak = max(inputPeak, absf(x))
		}
		if !(maxErr < 5e-3 || errSum*inputPeak < 1.0/32768.0) {
			t.Fatalf("case %d: LPC coefficient error %v, prediction bound %v", i, maxErr, errSum*inputPeak)
		}
		oracleR := fxF64s(t, r["R"])
		var rc [smplLpcOrder]float32
		var solved [smplLpcOrder + 1]float32
		lpcAc2rcDbl(oracleR, smplLpcOrder, smplLpcReg, rc[:])
		lpcRc2a(rc[:], smplLpcOrder, solved[:])
		for k, want := range fxF32s(t, r["A_before_bwe"]) {
			if absf(solved[k]-want) >= 1e-5 {
				t.Fatalf("case %d: LPC solve %v vs %v", i, solved[k], want)
			}
		}
		expected := fxF32s(t, r["F2"])
		scale := float32(1e-8)
		for _, x := range expected {
			scale = max(scale, x)
		}
		for k, want := range expected {
			if absf(f2[k]-want) >= scale*1e-5 {
				t.Fatalf("spectrum case %d bin %d", i, k)
			}
		}
	}
}

func TestLpcInterpolStabilizesAndCarriesLastLsf(t *testing.T) {
	lsf := make([]float32, smplLpcOrder)
	for i := range lsf {
		lsf[i] = float32(i+1) * 0.18
	}
	identity := func(x []float32) []float32 {
		out := make([]float32, smplLpcOrder+1)
		out[0] = 1.0
		for i := range smplLpcOrder {
			out[i+1] = 0.05 * x[i]
		}
		return out
	}
	pred, last := smplLpcInterpol(lsf, make([]float32, smplLpcOrder), identity)
	for j := range pred {
		if pred[j][0] != 1.0 || !lpcIsStable(pred[j][:]) {
			t.Fatalf("subframe %d not monic/stable", j)
		}
	}
	for i := range last {
		if last[i] != lsf[i] {
			t.Fatal("last interpolated lsf must equal lsf when weight is 1")
		}
	}
	unstable := make([]float32, smplLpcOrder+1)
	unstable[0] = 1.0
	unstable[smplLpcOrder] = 0.99999
	lpcStabilize(unstable)
	if !lpcIsStable(unstable) {
		t.Fatal("stabilize must yield a stable filter")
	}
}
