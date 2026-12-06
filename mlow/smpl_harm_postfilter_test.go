package mlow

import "testing"

func TestHarmPostfilterMatchesC(t *testing.T) {
	const i16Lsb = float32(1.0 / 32768.0)
	const transitionTol = float32(6.0e-4)
	data, err := fixtureInflate(fixtureBytes(t, "harm_postfilter_vectors.raw.zst"))
	if err != nil {
		t.Fatal(err)
	}
	r := &rawReader{b: data}
	count := r.i32()
	st := newHarmPostfilterState()
	var worst, worstSteady float32
	for k := int32(0); k < count; k++ {
		r.i32()
		plen := int(r.i32())
		nlags := int(r.i32())
		nbr := r.f32()
		lags := r.f32s(nlags)
		inp := r.f32s(plen)
		cout := r.f32s(plen)
		transition := lags[0] == 0.0
		harmPostfilterWithTuning(st, inp, plen, lags, nlags, nbr, harmTuning{feedback: 0.4734, strength: 0.6438})
		for i := 0; i < plen; i++ {
			d := absf(inp[i] - cout[i])
			worst = fmaxf(worst, d)
			if !(transition && i < harmTotPostfiltDelay) {
				worstSteady = fmaxf(worstSteady, d)
			}
		}
	}
	t.Logf("harm_postfilter vs reference: packets=%d worst=%.2e worst_steady=%.2e", count, worst, worstSteady)
	if worstSteady >= i16Lsb {
		t.Fatalf("harm_postfilter steady-state diverges by %.2e", worstSteady)
	}
	if worst >= transitionTol {
		t.Fatalf("harm_postfilter transition residual %.2e exceeds %.2e", worst, transitionTol)
	}
}

func TestHarmPostfilterMatchesShippedWasm(t *testing.T) {
	recs := fxSlice(t, fixtureDecode(t, "wasm_harm_postfilter.cbor.zst"))
	if len(recs) != 110 {
		t.Fatalf("wasm harmonic postfilter has %d records", len(recs))
	}
	for i, rv := range recs {
		r := fxMap(t, rv)
		initial := fxF32s(t, r["state_in"])
		st := &harmPostfilterState{
			stateComb:     append([]float32(nil), initial[33:2313]...),
			prevLag:       int32(initial[2313]),
			prevDidFilter: int32(initial[2314]),
		}
		copy(st.state1[:], initial[:16])
		copy(st.lpcoefs[:], initial[16:33])
		out := fxF32s(t, r["input"])
		lags := fxF32s(t, r["lags"])
		smplHarmPostfilter(st, out, 960, lags, 24, float32(fxFloat(t, r["norm_br"])))
		want := fxF32s(t, r["state_out"])
		if st.prevLag != int32(want[2313]) {
			t.Fatalf("packet %d: previous lag %d vs %v", i, st.prevLag, want[2313])
		}
		if st.prevDidFilter != int32(want[2314]) {
			t.Fatalf("packet %d: filter state %d vs %v", i, st.prevDidFilter, want[2314])
		}
		got := make([]float32, 0, 2313)
		got = append(got, st.state1[:]...)
		got = append(got, st.lpcoefs[:]...)
		got = append(got, st.stateComb...)
		for k := 0; k < len(got) && k < 2313; k++ {
			if absf(got[k]-want[k]) >= 6e-4 {
				t.Fatalf("packet %d: harmonic state[%d] %v vs %v", i, k, got[k], want[k])
			}
		}
		wantOut := fxF32s(t, r["output"])
		for k := 0; k < len(out) && k < len(wantOut); k++ {
			if absf(out[k]-wantOut[k]) >= 6e-4 {
				t.Fatalf("packet %d: harmonic output[%d] %v vs %v", i, k, out[k], wantOut[k])
			}
		}
	}
}
