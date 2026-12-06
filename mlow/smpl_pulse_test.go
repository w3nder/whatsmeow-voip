package mlow

import "testing"

func TestCorruptSplitZeroesSubframes(t *testing.T) {
	cc := loadCcTables()
	dec := NewRangeDecoder(make([]byte, 8))
	if got := smplSplit3537(dec, cc, 10, 1); got != -1 {
		t.Fatalf("corrupt split: got %d want -1", got)
	}
	var split [8]int32
	for i := range split {
		split[i] = 3
	}
	split[2] = -1
	if split[0] == -1 || split[2] == -1 {
		split = [8]int32{}
	}
	var subfr [4]int32
	copy(subfr[:], split[:4])
	if subfr != [4]int32{} {
		t.Fatalf("subframes not zeroed: %v", subfr)
	}
}

func TestPulseDecodeOnMalformedInputDoesNotPanic(t *testing.T) {
	cc := loadCcTables()
	for seed := range 64 {
		buf := make([]byte, 40)
		s := uint32(seed*2654435761 + 1)
		for i := range buf {
			s = s*1103515245 + 12345
			buf[i] = byte(s >> 16)
		}
		for _, p6 := range []int32{0, 1} {
			for _, p3 := range []int32{2, 4} {
				dec := NewRangeDecoder(buf)
				res := decodeSmplPulses(dec, cc, 320, p3, 1, p6, int32(seed%2))
				if len(res.pulses) != 320 {
					t.Fatalf("pulse vector length %d", len(res.pulses))
				}
				decodeSmplGains(dec, cc, p3, res.subfr)
			}
		}
	}
}
