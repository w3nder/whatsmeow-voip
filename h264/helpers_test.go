package h264

import (
	"bytes"
	"slices"
	"testing"
)

const ms uint32 = 90

type result struct {
	ts   uint32
	data []byte
	ok   bool
}

func r(ts uint32, data []byte, ok bool) result {
	return result{ts, data, ok}
}

func some(ts uint32, data []byte) result {
	return result{ts, data, true}
}

var none = result{}

func (a result) eq(b result) bool {
	if a.ok != b.ok {
		return false
	}
	return !a.ok || (a.ts == b.ts && bytes.Equal(a.data, b.data))
}

func expect(t *testing.T, got, want result, msg ...any) {
	t.Helper()
	if !got.eq(want) {
		t.Fatalf("got (%d,%x,%v) want (%d,%x,%v) %v", got.ts, trunc(got.data), got.ok, want.ts, trunc(want.data), want.ok, msg)
	}
}

func trunc(b []byte) []byte {
	if len(b) > 32 {
		return b[:32]
	}
	return b
}

func off(v int16) optOffset {
	return optOffset{ms: v, valid: true}
}

var noOff = optOffset{}

func pwo(d *Depacketizer, seq uint16, ts uint32, o optOffset, payload []byte, marker bool) result {
	return r(d.PushWithTimeOffset(seq, ts, o.ms, o.valid, payload, marker))
}

func push(d *Depacketizer, seq uint16, ts uint32, payload []byte, marker bool) result {
	return r(d.Push(seq, ts, payload, marker))
}

func pop(d *Depacketizer) result {
	return r(d.PopReady())
}

func nal(t byte, n int) []byte {
	out := []byte{0x60 | t}
	for i := 0; i < n-1; i++ {
		out = append(out, byte(i%251))
	}
	return out
}

func auFromNals(nals ...[]byte) []byte {
	var au []byte
	for _, n := range nals {
		au = append(au, startCode[:]...)
		au = append(au, n...)
	}
	return au
}

func depacketizeAll(payloads [][]byte) []byte {
	var d Depacketizer
	last := len(payloads) - 1
	var au []byte
	for i, p := range payloads {
		if _, got, ok := d.Push(uint16(i), 9000, p, i == last); ok {
			au = got
		}
	}
	return au
}

func payloadTypes(p *PacketizedAu) []byte {
	var out []byte
	for _, b := range p.All() {
		out = append(out, NalUnitType(b))
	}
	return out
}

func splitTypes(au []byte) []byte {
	var out []byte
	for n := range SplitAnnexB(au) {
		out = append(out, NalUnitType(n))
	}
	return out
}

func splitAll(au []byte) [][]byte {
	return slices.Collect(SplitAnnexB(au))
}

func sizes(p *PacketizedAu) []int {
	var out []int
	for _, b := range p.All() {
		out = append(out, len(b))
	}
	return out
}

func slice(mb byte, body byte) []byte {
	code := map[byte]byte{0: 0x80, 1: 0x40, 2: 0x60}[mb]
	return []byte{0x41, code, body, body}
}

func cat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func repeat(b byte, n int) []byte {
	return bytes.Repeat([]byte{b}, n)
}

func fragmentsOf(t *testing.T, nalLen int) *PacketizedAu {
	t.Helper()
	var p PacketizedAu
	PacketizeAu(auFromNals(nal(5, nalLen)), &p)
	if p.Len() < 3 {
		t.Fatal("the NAL must span FU-A fragments")
	}
	return &p
}

func stapOf(nals ...[]byte) []byte {
	out := []byte{0x78}
	for _, n := range nals {
		out = append(out, byte(len(n)>>8), byte(len(n)))
		out = append(out, n...)
	}
	return out
}

func vcl(first ...byte) []byte {
	n := append([]byte{0x41}, first...)
	for i := range 30 {
		n = append(n, byte(i%251))
	}
	return n
}

func equalAUs(a, b [][]byte) bool {
	return slices.EqualFunc(a, b, bytes.Equal)
}
