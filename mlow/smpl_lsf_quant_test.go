package mlow

import (
	"math"
	"slices"
	"testing"
)

func absf(x float32) float32 {
	return float32(math.Abs(float64(x)))
}

func TestLsfQuantMatchesC(t *testing.T) {
	recs := fxSlice(t, fixtureDecode(t, "lsf_quant_io.cbor.zst"))
	if len(recs) < 12 {
		t.Fatal("need vectors")
	}
	bad := 0
	for n, rv := range recs {
		r := fxMap(t, rv)
		lsf := fxF32s(t, r["lsf"])
		a := fxF32s(t, r["A"])
		voiced := int(fxInt(t, r["voiced"]))
		lowRate := int(fxInt(t, r["lowRate"]))
		surv := int(fxInt(t, r["surv"]))
		rdW := float32(fxFloat(t, r["RDw_adj"]))
		cond := fxInt(t, r["cond_coding"]) != 0
		prevLsf := fxF32s(t, r["prev_lsf"])
		wantQi := fxI32s(t, r["qi"])
		wantQlsf := fxF32s(t, r["qlsf"])
		var res lsfQuantResult
		if cond {
			res = lsfQuantCond(a, lsf, prevLsf, voiced, lowRate, rdW, surv)
		} else {
			res = lsfQuant(a, lsf, voiced, lowRate, rdW, surv)
		}
		if !slices.Equal(res.qi[:], wantQi) {
			bad++
			if bad <= 6 {
				t.Logf("rec %d qi mismatch voiced=%d cond=%v got %v want %v", n, voiced, cond, res.qi, wantQi)
			}
			continue
		}
		for k := range smplLpcOrder {
			if absf(res.qlsf[k]-wantQlsf[k]) >= 1e-4 {
				t.Fatalf("rec %d qlsf[%d] %.6f != ref %.6f", n, k, res.qlsf[k], wantQlsf[k])
			}
		}
	}
	if bad != 0 {
		t.Fatalf("lsf_quant qi mismatch vs reference: %d", bad)
	}
}

func TestLsfQuantMatchesShippedWasm(t *testing.T) {
	records := fxSlice(t, fixtureDecode(t, "wasm_lsf_quant.cbor.zst"))
	if len(records) != 330 {
		t.Fatalf("want 330 records, got %d", len(records))
	}
	previous := make([]float32, 16)
	conditional := 0
	for i, rv := range records {
		r := fxMap(t, rv)
		a := fxF32s(t, r["A"])
		nlsf := smplA2nlsf16(a)
		voiced := int(fxInt(t, r["voiced"]))
		lowRate := int(fxInt(t, r["lowRate"]))
		weight := float32(fxFloat(t, r["RDw_adj"]))
		survivors := int(fxInt(t, r["surv"]))
		var result lsfQuantResult
		if r["cond"] == nil {
			result = lsfQuant(a, nlsf[:], voiced, lowRate, weight, survivors)
		} else {
			conditional++
			result = lsfQuantCond(a, nlsf[:], previous, voiced, lowRate, weight, survivors)
		}
		if want := fxI32s(t, r["qi"]); !slices.Equal(result.qi[:], want) {
			t.Fatalf("case %d: quantized indices %v want %v", i, result.qi, want)
		}
		expected := fxF32s(t, r["qlsf"])
		for k := range result.qlsf {
			if absf(result.qlsf[k]-expected[k]) >= 1e-4 {
				t.Fatalf("case %d: quantized LSF", i)
			}
		}
		previous = expected
	}
	if conditional != 219 {
		t.Fatalf("conditional records %d, want 219", conditional)
	}
}
