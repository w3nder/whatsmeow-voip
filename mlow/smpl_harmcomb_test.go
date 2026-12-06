package mlow

import (
	"encoding/binary"
	"math"
	"testing"
)

type rawReader struct {
	b []byte
	o int
}

func (r *rawReader) f32() float32 {
	v := math.Float32frombits(binary.LittleEndian.Uint32(r.b[r.o:]))
	r.o += 4
	return v
}

func (r *rawReader) i32() int32 {
	v := int32(binary.LittleEndian.Uint32(r.b[r.o:]))
	r.o += 4
	return v
}

func (r *rawReader) f32s(n int) []float32 {
	out := make([]float32, n)
	for i := range out {
		out[i] = r.f32()
	}
	return out
}

func seedHpState(lo1, lo2 float32, hp [4]float32, lagOld float32, xOld []float32, coefMa, coefAr [3]float32) *hpPostfilterState {
	st := newHpPostfilterState()
	st.stateLoEmph1 = lo1
	st.stateLoEmph2 = lo2
	st.stateHp = hp
	st.lagOld = lagOld
	copy(st.xOld[:], xOld)
	st.coefMa = coefMa
	st.coefAr = coefAr
	return st
}

func TestHpPostfilterMatchesC(t *testing.T) {
	const i16Lsb = float32(1.0 / 32768.0)
	data, err := fixtureInflate(fixtureBytes(t, "hp_postfilter_vectors.raw.zst"))
	if err != nil {
		t.Fatal(err)
	}
	r := &rawReader{b: data}
	count := r.i32()
	var worst float32
	for k := int32(0); k < count; k++ {
		r.i32()
		r.i32()
		lags := r.f32s(8)
		lo1 := r.f32()
		lo2 := r.f32()
		var hp [4]float32
		copy(hp[:], r.f32s(4))
		lagOld := r.f32()
		xOld := r.f32s(hpFrameLen)
		var coefMa, coefAr [3]float32
		copy(coefMa[:], r.f32s(3))
		copy(coefAr[:], r.f32s(3))
		yPre := r.f32s(hpFrameLen)
		yPost := r.f32s(hpFrameLen)

		var lag float32
		if lags[0] > 0.0 {
			var sl, sll float32
			for _, l := range lags {
				sl += l
				sll = sll + float32(l*l)
			}
			lag = sll / sl
		}
		st := seedHpState(lo1, lo2, hp, lagOld, xOld, coefMa, coefAr)
		out := make([]float32, hpFrameLen)
		smplHpPostfilter(st, yPre, hpFrameLen, lag, out)
		for i := range out {
			worst = fmaxf(worst, absf(out[i]-yPost[i]))
		}
	}
	t.Logf("hp_postfilter vs reference: frames=%d worst_abs_diff=%.2e", count, worst)
	if worst >= i16Lsb {
		t.Fatalf("hp_postfilter diverges from reference by %.2e", worst)
	}
}

func TestHpPostfilterMatchesShippedWasm(t *testing.T) {
	recs := fxSlice(t, fixtureDecode(t, "wasm_hp_postfilter.cbor.zst"))
	if len(recs) != 330 {
		t.Fatalf("wasm HP postfilter has %d records", len(recs))
	}
	for i, rv := range recs {
		r := fxMap(t, rv)
		s := fxF32s(t, r["state_in"])
		var hp [4]float32
		copy(hp[:], s[2:6])
		var coefMa, coefAr [3]float32
		copy(coefMa[:], s[327:330])
		copy(coefAr[:], s[330:333])
		st := seedHpState(s[0], s[1], hp, s[6], s[7:327], coefMa, coefAr)
		input := fxF32s(t, r["input"])
		out := make([]float32, hpFrameLen)
		smplHpPostfilter(st, input, hpFrameLen, float32(fxFloat(t, r["lag"])), out)
		next := []float32{st.stateLoEmph1, st.stateLoEmph2}
		next = append(next, st.stateHp[:]...)
		next = append(next, st.lagOld)
		next = append(next, st.xOld[:]...)
		next = append(next, st.coefMa[:]...)
		next = append(next, st.coefAr[:]...)
		want := fxF32s(t, r["state_out"])
		for k := 0; k < len(next) && k < len(want); k++ {
			if absf(next[k]-want[k]) >= 1.0/32768.0 {
				t.Fatalf("frame %d: HP state[%d] %v vs %v", i, k, next[k], want[k])
			}
		}
		wantOut := fxF32s(t, r["output"])
		for k := 0; k < len(out) && k < len(wantOut); k++ {
			if absf(out[k]-wantOut[k]) >= 1.0/32768.0 {
				t.Fatalf("frame %d: HP output[%d] %v vs %v", i, k, out[k], wantOut[k])
			}
		}
	}
}
