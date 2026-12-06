package mlow

import (
	"slices"
	"testing"
)

func fixtureFrames(t testing.TB, name string) [][]byte {
	t.Helper()
	list := fxSlice(t, fixtureJSON(t, name))
	out := make([][]byte, len(list))
	for i, v := range list {
		out[i] = fxHex(t, v)
	}
	return out
}

func TestLsfFrame0MatchesGo(t *testing.T) {
	recs := fxSlice(t, fixtureJSON(t, "lsf_vectors.json"))
	if len(recs) == 0 {
		t.Fatal("empty lsf vectors")
	}
	tbl := loadSmplTables()
	for n, rv := range recs {
		rec := fxMap(t, rv)
		frame := fxHex(t, rec["frame"])
		var st smplLsfState
		dec := NewRangeDecoder(frame[1:])
		idx := decodeSmplLsf(dec, tbl, &st, 0, 0, true)
		if idx.stage1 != int32(fxInt(t, rec["stage1"])) {
			t.Fatalf("rec %d stage1 %d", n, idx.stage1)
		}
		if idx.grid != int32(fxInt(t, rec["grid"])) {
			t.Fatalf("rec %d grid %d", n, idx.grid)
		}
		if idx.extra != int32(fxInt(t, rec["extra"])) {
			t.Fatalf("rec %d extra %d", n, idx.extra)
		}
		if want := fxI32s(t, rec["stage2"]); !slices.Equal(idx.stage2[:], want) {
			t.Fatalf("rec %d stage2 %v want %v", n, idx.stage2, want)
		}
		if dec.Err() != 0 {
			t.Fatalf("rec %d decode error", n)
		}
	}
}

func TestGainsMatchGo(t *testing.T) {
	recs := fxSlice(t, fixtureJSON(t, "gains_vectors.json"))
	if len(recs) == 0 {
		t.Fatal("empty gains vectors")
	}
	tbl := loadSmplTables()
	cc := loadCcTables()
	for n, rv := range recs {
		rec := fxMap(t, rv)
		frame := fxHex(t, rec["frame"])
		var st smplLsfState
		dec := NewRangeDecoder(frame[1:])
		lsf := decodeSmplLsf(dec, tbl, &st, 0, 0, true)
		pulses := decodeSmplPulses(dec, cc, 320, 4, 1, 0, lsf.stage1)
		g := decodeSmplGains(dec, cc, 4, pulses.subfr)
		if want := fxI32s(t, rec["gain_q"]); !slices.Equal(g.gainQ[:], want) {
			t.Fatalf("rec %d gain_q %v want %v", n, g.gainQ, want)
		}
		if want := fxI32s(t, rec["nrg_res"]); !slices.Equal(g.nrgRes[:], want) {
			t.Fatalf("rec %d nrg_res %v want %v", n, g.nrgRes, want)
		}
	}
}

func TestPulsesMatchGo(t *testing.T) {
	recs := fxSlice(t, fixtureDecode(t, "pulse_vectors.cbor.zst"))
	if len(recs) == 0 {
		t.Fatal("empty pulse vectors")
	}
	tbl := loadSmplTables()
	cc := loadCcTables()
	for n, rv := range recs {
		rec := fxMap(t, rv)
		frame := fxHex(t, rec["frame"])
		var st smplLsfState
		dec := NewRangeDecoder(frame[1:])
		lsf := decodeSmplLsf(dec, tbl, &st, 0, 0, true)
		pr := decodeSmplPulses(dec, cc, 320, 4, 1, 0, lsf.stage1)
		if want := fxI32s(t, rec["subfr"]); !slices.Equal(pr.subfr[:], want) {
			t.Fatalf("rec %d subfr %v want %v", n, pr.subfr, want)
		}
		want := make([]int32, len(pr.pulses))
		for _, pv := range fxSlice(t, rec["pulses"]) {
			pu := fxMap(t, pv)
			want[fxInt(t, pu["pos"])] = int32(fxInt(t, pu["val"]))
		}
		if !slices.Equal(pr.pulses, want) {
			t.Fatalf("rec %d pulse vector mismatch", n)
		}
	}
}

func TestAdvanceLsfStateMirrorsDecode(t *testing.T) {
	st := smplLsfState{prevStage1: 1, prevGainIdx: 3, prevFiltIdx: 4, prevLag: 5, prevFracLag: 6, prevLagblk: 7, prevLagidx: 8}
	smplAdvanceLsfState(&st, 1, 1)
	if !st.prevMatch || st.prevLag != 5 || st.prevLagblk != 7 {
		t.Fatalf("a matching frame must keep the predictor: %+v", st)
	}
	smplAdvanceLsfState(&st, 0, 1)
	if st.prevMatch || st.prevGainIdx != -1 || st.prevFiltIdx != -1 || st.prevLag != -1 || st.prevFracLag != -1 || st.prevLagblk != -1 || st.prevLagidx != -1 {
		t.Fatalf("the first internal frame must reset the predictor: %+v", st)
	}
	if !st.havePrev || st.prevStage1 != 1 {
		t.Fatalf("state not recorded: %+v", st)
	}
}
