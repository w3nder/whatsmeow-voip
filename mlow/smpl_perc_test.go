package mlow

import (
	"math"
	"testing"
)

func TestPerceptualResponseOverwritesReusedDestination(t *testing.T) {
	var reused [percMaxLResp]float32
	var corr [percMaxLResp]float32
	for i := range corr {
		corr[i] = float32(math.Pow(0.8, float64(i)))
	}
	for _, l := range []int{32, 17, 32} {
		expected := smplPercAc2a(corr[:], len(corr), -0.72, l, smplPercReg)
		for i := range reused {
			reused[i] = float32(math.NaN())
		}
		smplPercAc2aInto(corr[:], len(corr), -0.72, l, smplPercReg, reused[:l])
		for i := 0; i < l; i++ {
			if math.Float32bits(reused[i]) != math.Float32bits(expected[i]) {
				t.Fatalf("len %d idx %d: %v vs %v", l, i, reused[i], expected[i])
			}
		}
		for i := l; i < len(reused); i++ {
			if reused[i] == reused[i] {
				t.Fatalf("len %d: tail %d overwritten", l, i)
			}
		}
	}
}

func TestPercModelSmoke(t *testing.T) {
	st := newPercModelState()
	r := smplPercModel(st, make([]float32, 320), 320, 20, false, percMaxLResp)
	if len(r) != percMaxLResp {
		t.Fatalf("len %d", len(r))
	}
	for _, v := range r {
		if absF32(v) >= 1e-6 {
			t.Fatalf("zero input must give ~0 autocorr, got %v", v)
		}
	}
	st2 := newPercModelState()
	dc := make([]float32, 320)
	for i := range dc {
		dc[i] = 1.0
	}
	r2 := smplPercModel(st2, dc, 320, 20, false, percMaxLResp)
	if !(r2[0] > 0) {
		t.Fatalf("DC input must give positive R[0], got %v", r2[0])
	}
	a := smplPercAc2a(r2, percMaxLResp, smplPercEmphV[0], percRespLen, smplPercReg)
	if len(a) != percRespLen || a[0] != 1.0 {
		t.Fatalf("ac2a: len %d a0 %v", len(a), a[0])
	}
}

func TestPercModelRejectsBadLengths(t *testing.T) {
	st := newPercModelState()
	r := smplPercModel(st, make([]float32, 10), 600, 20, false, percMaxLResp)
	if len(r) != percMaxLResp {
		t.Fatalf("len %d", len(r))
	}
	a := make([]float32, 4)
	smplPercAc2aInto(make([]float32, 3), 3, -0.72, 32, smplPercReg, a)
}

func TestBitrateControllerRuns(t *testing.T) {
	bc := newBitrateController()
	enc := bitrateControllerInputs{
		internalSampleRate:       16000,
		payloadSizeMs:            20,
		fecBitRate:               0,
		mainBitRate:              16000,
		complexity:               5,
		subFrameImportanceFactor: 1.0,
	}
	mp, si := bc.control(&enc, 0, 1, 0.9, 1.5, 0.3, 1, 100.0, 80.0, 0, 320, 80)
	if mp[0] != 0 {
		t.Fatalf("mp[0] = %d", mp[0])
	}
	if mp[1] < 1 {
		t.Fatalf("mp[1] = %d", mp[1])
	}
	if math.IsInf(float64(si[1]), 0) || si[1] != si[1] {
		t.Fatalf("importance not finite: %v", si[1])
	}
}

func TestBitrateControllerActiveUnvoicedBudgetMatchesC(t *testing.T) {
	bc := newBitrateController()
	enc := bitrateControllerInputs{
		internalSampleRate:       16000,
		payloadSizeMs:            60,
		fecBitRate:               0,
		mainBitRate:              20000,
		complexity:               8,
		subFrameImportanceFactor: 1.0,
	}
	mp, _ := bc.control(&enc, 0, 1, 0.9961, 0.2, -0.18, 0, 3.0e-5, 5.0e-5, 0, 320, 80)
	if mp[1] != 23 {
		t.Fatalf("active-unvoiced max_pulses = %d, want 23", mp[1])
	}
}
