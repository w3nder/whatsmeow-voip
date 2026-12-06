package mlow

import "testing"

func f2From(t testing.TB, v any) *[smplFLen]float32 {
	t.Helper()
	s := fxF32s(t, v)
	if len(s) != smplFLen {
		t.Fatalf("F2 length %d", len(s))
	}
	var f2 [smplFLen]float32
	copy(f2[:], s)
	return &f2
}

func TestSignalModeMatchesCGroundTruth(t *testing.T) {
	recs := fxSlice(t, fixtureDecode(t, "sigmode_ground_truth.cbor.zst"))
	if len(recs) < 12 {
		t.Fatalf("records %d", len(recs))
	}
	var vuv vuvMode
	var maxErr, maxHarmErr float32
	for _, rv := range recs {
		rec := fxMap(t, rv)
		pitchcorr := float32(fxFloat(t, rec["pitchcorr"]))
		avgLag := float32(fxFloat(t, rec["avg_lag"]))
		harm := float32(fxFloat(t, rec["harm"]))
		sp := float32(fxFloat(t, rec["sp_act_prob"]))
		vstrC := float32(fxFloat(t, rec["vstr"]))
		voicedC := fxInt(t, rec["voiced"]) != 0
		lags := fxF32s(t, rec["lags"])
		f2 := f2From(t, rec["F2"])
		if avgLag > 33.0 {
			f2w := buildF2w(f2)
			maxHarmErr = max(maxHarmErr, absF32(harmStrengthAt(avgLag, &f2w)-harm))
		}
		vstr := smSignalModeWithBias(pitchcorr, lags, avgLag, harm, f2, sp, &vuv, -0.1038)
		maxErr = max(maxErr, absF32(vstr-vstrC))
		if (vstr > 0.0) != voicedC {
			t.Fatalf("voiced flip frame vstr=%v vstr_c=%v", vstr, vstrC)
		}
	}
	if maxErr >= 1e-4 {
		t.Fatalf("voicing_strength diverges from reference: max_err=%v", maxErr)
	}
	if maxHarmErr >= 0.05 {
		t.Fatalf("harm_strength diverges: %v", maxHarmErr)
	}
}

func TestSignalModeMatchesShippedWasm(t *testing.T) {
	records := fxSlice(t, fixtureDecode(t, "wasm_signal_mode.cbor.zst"))
	if len(records) != 330 {
		t.Fatalf("records %d", len(records))
	}
	for i, rv := range records {
		r := fxMap(t, rv)
		initial := fxF32s(t, r["vuv_in"])
		st := vuvMode{voicingPrev: initial[0], lastLagPrev: initial[1], nrgLoBgn: initial[2], nrgHiBgn: initial[3]}
		value := smplGetSignalMode(
			float32(fxFloat(t, r["pitchcorr"])),
			fxF32s(t, r["lags"]),
			float32(fxFloat(t, r["avg_lag"])),
			float32(fxFloat(t, r["harm"])),
			f2From(t, r["F2"]),
			float32(fxFloat(t, r["sp_act_prob"])),
			&st,
		)
		expected := float32(fxFloat(t, r["vstr"]))
		if absF32(value-expected) >= 1e-5 {
			t.Fatalf("frame %d: strength %v vs %v", i, value, expected)
		}
		actual := [4]float32{st.voicingPrev, st.lastLagPrev, st.nrgLoBgn, st.nrgHiBgn}
		for k, want := range fxF32s(t, r["vuv_out"]) {
			if absF32(actual[k]-want) >= 1e-5*max(absF32(want), 1.0) {
				t.Fatalf("frame %d: VUV state %v vs %v", i, actual[k], want)
			}
		}
		voiced := int64(0)
		if value > 0.0 && fxInt(t, r["cav"]) != 0 {
			voiced = 1
		}
		if voiced != fxInt(t, r["voiced"]) {
			t.Fatalf("frame %d: voiced", i)
		}
	}
}
