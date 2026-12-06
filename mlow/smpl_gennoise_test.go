package mlow

import (
	"math"
	"testing"
)

func ngFrom(t *testing.T, v any) noiseGenerator {
	t.Helper()
	m := fxMap(t, v)
	g := func(k string) float32 { return float32(fxFloat(t, m[k])) }
	a2 := func(k string) [2]float32 {
		a := fxF32s(t, m[k])
		return [2]float32{a[0], a[1]}
	}
	a3 := func(k string) [3]float32 {
		a := fxF32s(t, m[k])
		return [3]float32{a[0], a[1], a[2]}
	}
	return noiseGenerator{
		envSmth:       g("env_smth"),
		envLast:       g("env_last"),
		outStateUv:    a2("out_state_uv"),
		outStateV:     a2("out_state_v"),
		corrSmth:      a3("corr_smth"),
		shapeState:    a2("shape_state"),
		prevVoiced:    fxInt(t, m["prev_voiced"]) != 0,
		sinceUnvoiced: int32(fxInt(t, m["since_unvoiced"])),
		randSeed:      int32(fxInt(t, m["rand_seed"])),
	}
}

func checkGennoise(t *testing.T, recs []any) {
	fcbgainsUv := make([]float32, 91)
	for ix := range fcbgainsUv {
		fcbgainsUv[ix] = float32(math.Pow(10, float64(float32(0.05*(float32(ix)-90.0)))))
	}
	if len(recs) == 0 {
		t.Fatal("empty gennoise vectors")
	}
	vChecked, uv0Checked, uvpChecked := 0, 0, 0
	for n, rv := range recs {
		rec := fxMap(t, rv)
		voiced := fxInt(t, rec["voiced"]) == 1
		exc := fxF32s(t, rec["exc_pre"])
		lsf := fxF32s(t, rec["lsf"])
		noiseExpected := fxF32s(t, rec["noise"])
		nrgres := float32(fxFloat(t, rec["nrgres"]))
		fcbg := int32(fxInt(t, rec["fcbg_idx"]))
		np := int32(fxInt(t, rec["sf_pulses"]))
		nbr := float32(fxFloat(t, rec["norm_br"]))
		seedOut := int32(fxInt(t, rec["seed_out"]))

		ng := ngFrom(t, rec["ng_in"])
		want := ngFrom(t, rec["ng_out"])
		var noise [smplMaxSfLen]float32
		smplCelpGenNoise(&ng, exc, 80, voiced, np, nrgres, fcbg, lsf, nbr, fcbgainsUv, noise[:])

		if ng.randSeed != seedOut || ng.randSeed != want.randSeed {
			t.Fatalf("rec %d seed_out %d want %d (voiced=%v np=%d)", n, ng.randSeed, seedOut, voiced, np)
		}
		for i := 0; i < 80; i++ {
			if absf(noise[i]-noiseExpected[i]) >= 1e-6 {
				t.Fatalf("rec %d noise[%d] mismatch (voiced=%v np=%d): go=%v ref=%v", n, i, voiced, np, noise[i], noiseExpected[i])
			}
		}
		if absf(ng.envLast-want.envLast) >= 1e-6 {
			t.Fatalf("rec %d env_last go=%v ref=%v", n, ng.envLast, want.envLast)
		}
		for k := 0; k < 2; k++ {
			if absf(ng.outStateUv[k]-want.outStateUv[k]) >= 1e-6 {
				t.Fatalf("rec %d out_state_uv[%d]", n, k)
			}
			if absf(ng.outStateV[k]-want.outStateV[k]) >= 1e-6 {
				t.Fatalf("rec %d out_state_v[%d]", n, k)
			}
		}
		switch {
		case voiced:
			vChecked++
		case np == 0:
			uv0Checked++
		default:
			uvpChecked++
		}
	}
	if vChecked == 0 || uv0Checked == 0 || uvpChecked == 0 {
		t.Fatalf("vectors must exercise all three paths: voiced=%d uv0=%d uvp=%d", vChecked, uv0Checked, uvpChecked)
	}
}

func TestGenNoiseMatchesC(t *testing.T) {
	checkGennoise(t, fxSlice(t, fixtureDecode(t, "gennoise_vectors.cbor.zst")))
}

func TestGenNoiseMatchesShippedWasm(t *testing.T) {
	recs := fxSlice(t, fixtureDecode(t, "wasm_gennoise.cbor.zst"))
	if len(recs) != 1320 {
		t.Fatalf("wasm gennoise has %d records", len(recs))
	}
	checkGennoise(t, recs)
}
