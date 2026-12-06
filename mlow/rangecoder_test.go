package mlow

import (
	"bytes"
	"testing"
)

var rcTestIcdf = []byte{255, 200, 150, 90, 30, 0}

func rcVectors(t *testing.T) map[string]any {
	t.Helper()
	return fxMap(t, fixtureDecode(t, "rc_vectors.cbor.zst"))
}

func rcCdfTables(t *testing.T, v map[string]any) [][]uint16 {
	t.Helper()
	var out [][]uint16
	for _, row := range fxSlice(t, v["cdfTables"]) {
		var tab []uint16
		for _, x := range fxSlice(t, row) {
			tab = append(tab, uint16(fxInt(t, x)))
		}
		out = append(out, tab)
	}
	return out
}

func TestRangeDecoderMatchesGoVectors(t *testing.T) {
	v := rcVectors(t)
	d := NewRangeDecoder(fxHex(t, v["bytesHex"]))
	for i, opv := range fxSlice(t, v["ops"]) {
		op := fxMap(t, opv)
		kind := fxInt(t, op["kind"])
		a := uint32(fxInt(t, op["a"]))
		b := uint32(fxInt(t, op["b"]))
		switch kind {
		case 0:
			if got := d.DecodeIcdf(rcTestIcdf, 8); got != int(a) {
				t.Fatalf("op %d icdf: got %d want %d", i, got, a)
			}
		case 1:
			if got := d.BitsN(a); got != b {
				t.Fatalf("op %d bits(%d): got %d want %d", i, a, got, b)
			}
		case 2:
			if got := d.BitLogp(a); uint32(got) != b {
				t.Fatalf("op %d bit_logp(%d): got %d want %d", i, a, got, b)
			}
		case 3:
			if got := d.DecodeUint(a); got != b {
				t.Fatalf("op %d uint(ft=%d): got %d want %d", i, a, got, b)
			}
		default:
			t.Fatalf("bad op kind %d", kind)
		}
	}
	if d.Err() != 0 {
		t.Fatal("decode error")
	}
}

func TestRangeDecoderCdfMatchesGoVectors(t *testing.T) {
	v := rcVectors(t)
	tables := rcCdfTables(t, v)
	d := NewRangeDecoder(fxHex(t, v["cdfBytesHex"]))
	for i, opv := range fxSlice(t, v["cdfOps"]) {
		op := fxMap(t, opv)
		ti := fxInt(t, op["kind"])
		sym := int(fxInt(t, op["a"]))
		if got := d.DecodeCdf(tables[ti]); got != sym {
			t.Fatalf("cdf op %d table %d: got %d want %d", i, ti, got, sym)
		}
	}
	if d.Err() != 0 {
		t.Fatal("decode error")
	}
}

func TestRangeEncoderMatchesGoBytes(t *testing.T) {
	v := rcVectors(t)
	want := fxHex(t, v["bytesHex"])
	e := NewRangeEncoder(len(want))
	for _, opv := range fxSlice(t, v["ops"]) {
		op := fxMap(t, opv)
		kind := fxInt(t, op["kind"])
		a := uint32(fxInt(t, op["a"]))
		b := uint32(fxInt(t, op["b"]))
		switch kind {
		case 0:
			e.EncodeIcdf(int(a), rcTestIcdf, 8)
		case 1:
			e.BitsN(b, a)
		case 2:
			e.BitLogp(int(b), a)
		case 3:
			e.EncodeUint(b, a)
		default:
			t.Fatalf("bad op kind %d", kind)
		}
	}
	e.Done()
	if e.Err() != 0 {
		t.Fatal("encoder error")
	}
	if !bytes.Equal(e.Bytes(), want) {
		t.Fatal("encoder output differs from captured vectors")
	}
}

func TestRangeEncoderCdfMatchesGoBytes(t *testing.T) {
	v := rcVectors(t)
	tables := rcCdfTables(t, v)
	want := fxHex(t, v["cdfBytesHex"])
	e := NewRangeEncoder(len(want))
	for _, opv := range fxSlice(t, v["cdfOps"]) {
		op := fxMap(t, opv)
		e.EncodeCdf(int(fxInt(t, op["a"])), tables[fxInt(t, op["kind"])])
	}
	e.Done()
	if e.Err() != 0 {
		t.Fatal("encoder error")
	}
	if !bytes.Equal(e.Bytes(), want) {
		t.Fatal("cdf encoder output differs from captured vectors")
	}
}

type rcOp struct {
	kind  int
	sym   int
	fl    uint32
	n     uint32
	nbits uint32
	ft0   uint32
}

const (
	rcOpIcdf = iota
	rcOpCdf0
	rcOpCdf1
	rcOpBits
	rcOpRawSym
	rcOpFine
	rcOpUint
)

func TestRangeCoderRoundTripsRandomScripts(t *testing.T) {
	cdf0 := []uint16{0, 3, 7, 12, 20}
	cdf1 := []uint16{5, 8, 14, 30}

	build := func(seed0 uint32) []rcOp {
		s := seed0
		next := func() uint32 {
			s = s*1664525 + 1013904223
			return s
		}
		ops := make([]rcOp, 0, 256)
		for range 256 {
			r := next()
			var op rcOp
			switch r % 7 {
			case 0:
				op = rcOp{kind: rcOpIcdf, sym: int(int32(r>>8) % 5)}
			case 1:
				op = rcOp{kind: rcOpCdf0, sym: int(int32(r>>8) % 4)}
			case 2:
				op = rcOp{kind: rcOpCdf1, sym: int(int32(r>>8) % 3)}
			case 3:
				n := 1 + (r>>8)%16
				op = rcOp{kind: rcOpBits, fl: next() & ((1 << n) - 1), n: n}
			case 4:
				nbits := 1 + (r>>8)%6
				op = rcOp{kind: rcOpRawSym, fl: next() & ((1 << nbits) - 1), nbits: nbits}
			case 5:
				op = rcOp{kind: rcOpFine, sym: int(int32(r>>8) % 64)}
			default:
				ft0 := uint32(2000)
				if r&1 == 0 {
					ft0 = 200
				}
				op = rcOp{kind: rcOpUint, fl: next() % ft0, ft0: ft0}
			}
			ops = append(ops, op)
		}
		return ops
	}

	for _, seed := range []uint32{0x13579bdf, 0x2468ace0, 0xdeadbeef, 0x0badf00d} {
		ops := build(seed)
		e := NewRangeEncoder(4096)
		for _, op := range ops {
			switch op.kind {
			case rcOpIcdf:
				e.EncodeIcdf(op.sym, rcTestIcdf, 8)
			case rcOpCdf0:
				e.EncodeCdf(op.sym, cdf0)
			case rcOpCdf1:
				e.EncodeCdf(op.sym, cdf1)
			case rcOpBits:
				e.BitsN(op.fl, op.n)
			case rcOpRawSym:
				e.EncodeRawSymbol(op.fl, op.nbits)
			case rcOpFine:
				e.Encode64FineSym(op.sym)
			case rcOpUint:
				e.EncodeUint(op.fl, op.ft0)
			}
		}
		e.Done()
		if e.Err() != 0 {
			t.Fatalf("seed %#x: encoder error", seed)
		}
		buf := append([]byte(nil), e.Bytes()...)
		d := NewRangeDecoder(buf)
		for i, op := range ops {
			var ok bool
			switch op.kind {
			case rcOpIcdf:
				ok = d.DecodeIcdf(rcTestIcdf, 8) == op.sym
			case rcOpCdf0:
				ok = d.DecodeCdf(cdf0) == op.sym
			case rcOpCdf1:
				ok = d.DecodeCdf(cdf1) == op.sym
			case rcOpBits:
				ok = d.BitsN(op.n) == op.fl
			case rcOpRawSym:
				ok = d.DecodeRawSymbol(op.nbits) == op.fl
			case rcOpFine:
				ok = d.Decode64FineSym() == op.sym
			case rcOpUint:
				ok = d.DecodeUint(op.ft0) == op.fl
			}
			if !ok {
				t.Fatalf("seed %#x op %d mismatch", seed, i)
			}
		}
		if d.Err() != 0 {
			t.Fatalf("seed %#x: decoder error", seed)
		}
	}
}

func TestRangeCoderWindowedCdfMatchesMaterialized(t *testing.T) {
	base := []uint16{0, 4, 9, 15, 30, 31, 50, 70}
	window := func(start, n int) []uint16 {
		out := make([]uint16, n)
		for i := range n {
			if start+i < len(base) {
				out[i] = base[start+i]
			}
		}
		return out
	}
	type item struct{ start, n, sym int }
	script := []item{{0, 4, 2}, {2, 5, 3}, {3, 5, 1}, {4, 4, 2}, {1, 7, 5}}
	e := NewRangeEncoder(64)
	for _, it := range script {
		e.EncodeCdfWindow(it.sym, base, it.start, it.n)
	}
	e.Done()
	e2 := NewRangeEncoder(64)
	for _, it := range script {
		e2.EncodeCdf(it.sym, window(it.start, it.n))
	}
	e2.Done()
	if !bytes.Equal(e.Bytes(), e2.Bytes()) || e.Err() != 0 {
		t.Fatal("windowed encode differs from materialized encode")
	}
	d := NewRangeDecoder(e.Bytes())
	for i, it := range script {
		if got := d.DecodeCdfWindow(base, it.start, it.n); got != it.sym {
			t.Fatalf("item %d: got %d want %d", i, got, it.sym)
		}
	}
	d2 := NewRangeDecoder(e.Bytes())
	for i, it := range script {
		w := window(it.start, it.n)
		le := make([]byte, 0, 2*len(w))
		for _, x := range w {
			le = append(le, byte(x), byte(x>>8))
		}
		if got := d2.DecodeCdfLe16(le); got != it.sym {
			t.Fatalf("le16 item %d: got %d want %d", i, got, it.sym)
		}
	}
	if d.Err() != 0 || d2.Err() != 0 {
		t.Fatal("decoder error")
	}
}

func TestRangeDecoderDegenerateTablesSetError(t *testing.T) {
	d := NewRangeDecoder(nil)
	if d.DecodeCdf([]uint16{3}) != 0 || d.Err() != 1 {
		t.Fatal("short cdf must set err")
	}
	d = NewRangeDecoder([]byte{1, 2, 3})
	if d.DecodeCdf([]uint16{5, 5}) != 0 || d.Err() != 1 {
		t.Fatal("flat cdf must set err")
	}
	d = NewRangeDecoder([]byte{1, 2, 3})
	if d.Decode(0) != 0 || d.Err() != 1 {
		t.Fatal("zero total must set err")
	}
	d = NewRangeDecoder([]byte{1, 2, 3})
	if d.DecodeIcdf(nil, 8) != 0 || d.Err() != 1 {
		t.Fatal("empty icdf must set err")
	}
	d = NewRangeDecoder([]byte{1, 2, 3})
	if d.DecodeCdfWindow(nil, 0, 4) != 0 || d.Err() != 1 {
		t.Fatal("out-of-range window must set err")
	}
}
