package mlow

import (
	"math"
	"testing"
)

func TestDecoderReconstructsCQlsf(t *testing.T) {
	recs := fxSlice(t, fixtureDecode(t, "lsf_quant_io.cbor.zst"))
	st := loadSmplSynthTables()
	var prevNlsf []float32
	var worst float32
	for n, rv := range recs {
		r := fxMap(t, rv)
		a := fxF32s(t, r["A"])
		lsf := fxF32s(t, r["lsf"])
		voiced := int(fxInt(t, r["voiced"]))
		lowRate := int(fxInt(t, r["lowRate"]))
		surv := int(fxInt(t, r["surv"]))
		rdW := float32(fxFloat(t, r["RDw_adj"]))
		cond := fxInt(t, r["cond_coding"]) != 0
		prevLsf := fxF32s(t, r["prev_lsf"])
		var res lsfQuantResult
		if cond {
			res = lsfQuantCond(a, lsf, prevLsf, voiced, lowRate, rdW, surv)
		} else {
			res = lsfQuant(a, lsf, voiced, lowRate, rdW, surv)
		}
		grid := int(res.qi[0])
		var stage2 [16]int32
		copy(stage2[:], res.qi[1:17])
		rec := smplReconstructNlsf(st, voiced, 0, grid, &stage2, prevNlsf)
		want := fxF32s(t, r["qlsf"])
		var rd float32
		for k := 0; k < smplLpcOrder; k++ {
			rd = fmaxf(rd, absf(rec[k]-want[k]))
		}
		if rd >= 1e-3 {
			t.Fatalf("rec %d cond=%v grid=%d reconstruct vs qlsf %.2e", n, cond, grid, rd)
		}
		worst = fmaxf(worst, rd)
		prevNlsf = rec
	}
	if worst >= 2e-3 {
		t.Fatalf("decoder reconstruct vs C qlsf worst %.3e", worst)
	}
}

func TestSmplNlsf2aMatchesDecoderCopy(t *testing.T) {
	nlsf := make([]float32, 16)
	for i := range nlsf {
		nlsf[i] = float32(i+1) * 0.18
	}
	a := smplNlsf2a(nlsf)
	b := cdNlsf2a(nlsf)
	if len(a) != 17 || a[0] != 1 {
		t.Fatalf("bad nlsf2a output %v", a)
	}
	for i := range a {
		if math.Float32bits(a[i]) != math.Float32bits(b[i]) {
			t.Fatalf("coefficient %d differs: %v vs %v", i, a[i], b[i])
		}
	}
}

func TestSynthInternalFrameRunsBothPaths(t *testing.T) {
	st := loadSmplSynthTables()
	fs := newSmplFrameSynth()
	var stage2 [16]int32
	pulses := make([]int32, smplIntfLen)
	for i := 0; i < smplIntfLen; i += 17 {
		pulses[i] = int32(i%3) - 1
	}
	gainQ := [4]int32{-200000, -190000, -180000, -170000}
	var prev []float32
	for _, voiced := range []bool{false, true, true} {
		pitch := smplPitchSynth{voiced: voiced, lagSubfr: [4]float64{60.5, 61, 62.25, 63}, normGain: smplVoicedNormGain}
		s1 := 0
		if voiced {
			s1 = 1
		}
		out, nlsf := synthInternalFrame(st, fs, s1, 0, 3, &stage2, prev, pulses, &gainQ, &pitch)
		if len(out) != smplIntfLen || len(nlsf) != smplOrder {
			t.Fatalf("bad lengths %d %d", len(out), len(nlsf))
		}
		for _, v := range out {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				t.Fatal("non-finite synthesis output")
			}
		}
		prev = nlsf
	}
}
