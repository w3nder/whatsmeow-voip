package mlow

import (
	"math"
	"slices"
	"testing"
)

func referenceMaxiK(x []float32, idx []int32, xLen, k int) {
	var taken [celpMaxSfLen]bool
	for d := 0; d < k; d++ {
		best := float32(-math.MaxFloat32)
		bestIndex := 0
		found := false
		for i := 0; i < xLen; i++ {
			if !taken[i] && (!found || x[i] > best) {
				best = x[i]
				bestIndex = i
				found = true
			}
		}
		taken[bestIndex] = true
		idx[d] = int32(bestIndex)
	}
}

func checkMaxiK(t *testing.T, x []float32, xLen, k int) {
	t.Helper()
	var expected [celpMaxNumsurv]int32
	for i := range expected {
		expected[i] = -123
	}
	actual := expected
	referenceMaxiK(x, expected[:], xLen, k)
	celpGetMaxiK(x, actual[:], xLen, k)
	if actual != expected {
		t.Fatalf("k=%d live=%v: got %v want %v", k, x[:xLen], actual, expected)
	}
}

func TestTopKMatchesSelectionForExhaustiveTiesAndNonfiniteValues(t *testing.T) {
	values := []float32{-1.0, float32(math.Copysign(0, -1)), 0.0, 1.0, float32(math.Inf(-1)), float32(math.Inf(1)), float32(math.NaN())}
	checkMaxiK(t, nil, 0, 0)
	for l := 1; l <= 5; l++ {
		total := 1
		for i := 0; i < l; i++ {
			total *= 7
		}
		for key := 0; key < total; key++ {
			var x [8]float32
			for i := range x {
				x[i] = float32(math.Inf(1))
			}
			kk := key
			for i := 0; i < l; i++ {
				x[i] = values[kk%7]
				kk /= 7
			}
			for k := 0; k <= celpMaxNumsurv; k++ {
				checkMaxiK(t, x[:], l, k)
			}
		}
	}
}

func TestTopKMatchesSelectionOverAMillionVectors(t *testing.T) {
	seed := uint32(0x715fba91)
	next := func() uint32 {
		seed ^= seed << 13
		seed ^= seed >> 17
		seed ^= seed << 5
		return seed
	}
	var x [celpMaxSfLen]float32
	cases := 1000000
	if testing.Short() {
		cases = 100000
	}
	for c := 0; c < cases; c++ {
		l := 1 + int(next()%celpMaxSfLen)
		k := int(next() % (celpMaxNumsurv + 1))
		for i := 0; i < l; i++ {
			bits := next()
			if c%4 == 0 {
				x[i] = float32(int32(bits) % 5)
			} else {
				x[i] = math.Float32frombits(bits)
			}
		}
		checkMaxiK(t, x[:], l, k)
	}
}

func TestCelpTablesBuildAndHaveExpectedShapes(t *testing.T) {
	tb := loadCelpTables()
	if absF32(tb.fcbgainsV[0]-powf(10, 0.05*-100.0)) >= 1e-9 {
		t.Fatalf("fcbgainsV[0] = %v", tb.fcbgainsV[0])
	}
	if absF32(tb.fcbgainsV[33]-powf(10, 0.05*(33.0*3.0-100.0))) >= 1e-6 {
		t.Fatalf("fcbgainsV[33] = %v", tb.fcbgainsV[33])
	}
	if absF32(tb.fcbgainsUv[90]-1.0) >= 1e-6 {
		t.Fatalf("fcbgainsUv[90] = %v", tb.fcbgainsUv[90])
	}
	if absF32(tb.fcbgainsUv[0]-powf(10, 0.05*-90.0)) >= 1e-9 {
		t.Fatalf("fcbgainsUv[0] = %v", tb.fcbgainsUv[0])
	}
	if slices.ContainsFunc(tb.acbgInvProbLr[:], func(v float32) bool { return !(v > 0) }) {
		t.Fatal("acbgInvProbLr must be positive")
	}
	if slices.ContainsFunc(tb.fcbgVInvProb[:], func(v float32) bool { return !(v > 0) }) {
		t.Fatal("fcbgVInvProb must be positive")
	}
}

func TestCelpDcmfToCmfIsIntegerExact(t *testing.T) {
	var cmf [smplAcbgN + 1]uint16
	smplDcmfToCmf(smplAcbgainsDcmfHr[:smplAcbgN], smplAcbgN, cmf[:])
	if cmf[0] != 0 {
		t.Fatalf("cmf[0] = %d", cmf[0])
	}
	for i := 1; i < len(cmf); i++ {
		if cmf[i] <= cmf[i-1] {
			t.Fatalf("cmf not strictly increasing at %d", i)
		}
	}
}

func celpTestInputs(scale, freq, a1 float32) ([]float32, [17]float32, []float32) {
	res := make([]float32, 80)
	for i := range res {
		res[i] = float32(sinf(float32(float32(i)*freq)) * scale)
	}
	var pc [17]float32
	pc[0] = 1.0
	pc[1] = a1
	resp := make([]float32, 32)
	resp[0] = 1.0
	return res, pc, resp
}

func TestCelpEncodeUnvoicedRuns(t *testing.T) {
	enc := newCelpEncoder(false, 32, 80, 4)
	res, pc, resp := celpTestInputs(0.1, 0.3, -0.5)
	var surv [smplMaxPulsesPerSf]int16
	for i := range surv {
		surv[i] = 1
	}
	out := enc.encodeSubframe(res, &pc, resp, []float32{0, 0, 0}, [2]float32{1, 1}, [2]int16{8, 8}, surv[:])
	if out.acbIdx[celpIdxMain] != -1 {
		t.Fatalf("acbIdx = %d", out.acbIdx[celpIdxMain])
	}
	if len(out.excLpc) != 80 || out.nPulses[celpIdxMain] < 0 {
		t.Fatalf("bad output: len %d n %d", len(out.excLpc), out.nPulses[celpIdxMain])
	}
}

func TestCelpEncodeVoicedRuns(t *testing.T) {
	enc := newCelpEncoder(false, 32, 80, 4)
	for i := range enc.acbState {
		enc.acbState[i] = sinf(float32(i) * 0.2)
	}
	res, pc, resp := celpTestInputs(0.2, 0.25, -0.4)
	var surv [smplMaxPulsesPerSf]int16
	for i := range surv {
		surv[i] = 2
	}
	out := enc.encodeSubframe(res, &pc, resp, []float32{60, 60, 60}, [2]float32{1, 1}, [2]int16{6, 6}, surv[:])
	if out.acbIdx[celpIdxMain] < 0 || len(out.excLpc) != 80 {
		t.Fatalf("acbIdx %d len %d", out.acbIdx[celpIdxMain], len(out.excLpc))
	}
}

func TestCelpEncodeVoicedFractionalLagGreedyRuns(t *testing.T) {
	enc := newCelpEncoder(false, 32, 80, 4)
	for i := range enc.acbState {
		enc.acbState[i] = sinf(float32(i) * 0.17)
	}
	res, pc, resp := celpTestInputs(0.2, 0.25, -0.4)
	var surv [smplMaxPulsesPerSf]int16
	for i := range surv {
		surv[i] = 1
	}
	out := enc.encodeSubframe(res, &pc, resp, []float32{55.5, 55.5, 55.5}, [2]float32{1, 1}, [2]int16{4, 4}, surv[:])
	if out.acbIdx[celpIdxMain] < 0 || len(out.excLpc) != 80 {
		t.Fatalf("acbIdx %d len %d", out.acbIdx[celpIdxMain], len(out.excLpc))
	}
}

func TestCelpDistributeFcbSurv(t *testing.T) {
	var ns [smplMaxPulsesPerSf]int16
	smplDistributeFcbSurv(ns[:], 23, 25)
	var sum int32
	for _, v := range ns[:23] {
		sum += int32(v)
	}
	if sum != 25 {
		t.Fatalf("sum %d", sum)
	}
	var one [smplMaxPulsesPerSf]int16
	smplDistributeFcbSurv(one[:], 1, 25)
	if one[0] != 1 {
		t.Fatalf("one[0] = %d", one[0])
	}
}
