package mlow

import (
	"slices"
	"testing"
)

func TestPitchMatchGo(t *testing.T) {
	recs := fxSlice(t, fixtureJSON(t, "pitch_vectors.json"))
	if len(recs) == 0 {
		t.Fatal("empty pitch vectors")
	}
	tbl := loadSmplTables()
	mem := loadSmplMem()
	cc := loadCcTables()
	for n, rv := range recs {
		rec := fxMap(t, rv)
		frame := fxHex(t, rec["frame"])
		var st smplLsfState
		dec := NewRangeDecoder(frame[1:])
		lsf := decodeSmplLsf(dec, tbl, &st, 0, 0, true)
		pulses := decodeSmplPulses(dec, cc, 320, 4, 1, 0, lsf.stage1)
		pr := decodeSmplPitch(dec, mem, cc, &st, 320, 4, 0, pulses.subfr)
		if pr.lag != int32(fxInt(t, rec["lag"])) {
			t.Fatalf("rec %d lag %d", n, pr.lag)
		}
		if pr.contour != int32(fxInt(t, rec["contour"])) {
			t.Fatalf("rec %d contour %d", n, pr.contour)
		}
		if want := fxI32s(t, rec["gain_idx"]); !slices.Equal(pr.gainIdx[:], want) {
			t.Fatalf("rec %d gain_idx %v want %v", n, pr.gainIdx, want)
		}
		if want := fxI32s(t, rec["filt_idx"]); !slices.Equal(pr.filtIdx[:], want) {
			t.Fatalf("rec %d filt_idx %v want %v", n, pr.filtIdx, want)
		}
		if want := fxI32s(t, rec["int_lag_q6"]); !slices.Equal(pr.intLagQ6[:], want) {
			t.Fatalf("rec %d int_lag_q6 %v want %v", n, pr.intLagQ6, want)
		}
		if dec.Err() != 0 {
			t.Fatalf("rec %d decode error", n)
		}
	}
}
