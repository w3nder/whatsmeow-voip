package mlow

import "testing"

func TestPitchEstimatorMatchesCGroundTruth(t *testing.T) {
	arr := fxSlice(t, fixtureDecode(t, "pitchio_ground_truth.cbor.zst"))
	if len(arr) < 30 {
		t.Fatalf("expected >=30 records, got %d", len(arr))
	}
	st := newPitchEstState()
	var maxPcErr, maxAvgErr, maxHarmErr float32
	lagMismatch, bsxMismatch, checked := 0, 0, 0
	for _, rv := range arr {
		rec := fxMap(t, rv)
		cav := fxInt(t, rec["cav"]) != 0
		st.prevLagblk = int32(fxInt(t, rec["prev_lagblk"]))
		st.prevLagidx = int32(fxInt(t, rec["prev_lagidx"]))
		ltp := fxF32s(t, rec["ltp_buf"])
		if len(ltp) != maxLtpBufLen {
			t.Fatalf("ltp_buf length %d", len(ltp))
		}
		res := pitchWithSearch(&st, ltp, f2From(t, rec["F2"]), cav, pitchSearch{
			survivors:      24,
			previousWeight: 0.7981,
			deltaWeight:    0.1439,
		})
		if !cav {
			continue
		}
		maxPcErr = max(maxPcErr, absF32(res.pitchcorr-float32(fxFloat(t, rec["pitchcorr"]))))
		maxAvgErr = max(maxAvgErr, absF32(res.avgLag-float32(fxFloat(t, rec["avg_lag"]))))
		maxHarmErr = max(maxHarmErr, absF32(res.harmStrength-float32(fxFloat(t, rec["harm"]))))
		want := fxI32s(t, rec["laginds"])
		for sf := 0; sf < numSubframes; sf++ {
			if res.laginds[sf] != want[sf] {
				lagMismatch++
				break
			}
		}
		if int64(res.blocksegIdx) != fxInt(t, rec["blockseg_idx"]) {
			bsxMismatch++
		}
		checked++
	}
	if checked < 20 {
		t.Fatalf("too few active frames checked: %d", checked)
	}
	if maxPcErr >= 1e-3 || maxAvgErr >= 1e-3 {
		t.Fatalf("pitchcorr err %v avg_lag err %v", maxPcErr, maxAvgErr)
	}
	if lagMismatch != 0 || bsxMismatch != 0 {
		t.Fatalf("laginds mismatches %d, blockseg mismatches %d", lagMismatch, bsxMismatch)
	}
	if maxHarmErr >= 0.05 {
		t.Fatalf("harm_strength err %v", maxHarmErr)
	}
}

func TestPitchEstimatorMatchesShippedWasm(t *testing.T) {
	records := fxSlice(t, fixtureDecode(t, "wasm_pitch.cbor.zst"))
	if len(records) != 330 {
		t.Fatalf("records %d", len(records))
	}
	for i, rv := range records {
		r := fxMap(t, rv)
		st := pitchEstState{
			prevLag:       float32(fxFloat(t, r["prev_lag"])),
			prevPitchCorr: float32(fxFloat(t, r["prev_pitch_corr"])),
			prevLagblk:    int32(fxInt(t, r["prev_lagblk"])),
			prevLagidx:    int32(fxInt(t, r["prev_lagidx"])),
		}
		ltp := fxF32s(t, r["ltp_buf"])
		if len(ltp) != maxLtpBufLen {
			t.Fatalf("ltp length %d", len(ltp))
		}
		res := pitchWithSearch(&st, ltp, f2From(t, r["F2"]), fxInt(t, r["cav"]) != 0, pitchSearch{
			survivors:      int(fxInt(t, r["numstates"])),
			lowComplexity:  fxInt(t, r["low_complexity"]) != 0,
			lowRate:        fxInt(t, r["low_rate"]) != 0,
			previousWeight: pePrevwght,
			deltaWeight:    pePitchDeltawght,
		})
		if absF32(res.pitchcorr-float32(fxFloat(t, r["pitchcorr"]))) >= 1e-3 {
			t.Fatalf("frame %d: pitch correlation %v vs %v", i, res.pitchcorr, r["pitchcorr"])
		}
		if absF32(res.avgLag-float32(fxFloat(t, r["avg_lag"]))) >= 1e-3 {
			t.Fatalf("frame %d: average lag %v vs %v", i, res.avgLag, r["avg_lag"])
		}
		if absF32(res.harmStrength-float32(fxFloat(t, r["harm"]))) >= 0.05 {
			t.Fatalf("frame %d: harmonicity", i)
		}
		for k, want := range fxI32s(t, r["laginds"]) {
			if res.laginds[k] != want {
				t.Fatalf("frame %d: lag index", i)
			}
		}
		if int64(res.blocksegIdx) != fxInt(t, r["blockseg_idx"]) {
			t.Fatalf("frame %d: contour", i)
		}
	}
}
