package media

import "math/bits"

func mulDiv128(a, b, d uint64) (hi, lo uint64) {
	ph, pl := bits.Mul64(a, b)
	hi = ph / d
	r := ph % d
	lo, _ = bits.Div64(r, pl, d)
	return hi, lo
}

func mulDivSaturate32(a, b, d uint64) uint32 {
	hi, lo := mulDiv128(a, b, d)
	if hi != 0 || lo > 0xffff_ffff {
		return 0xffff_ffff
	}
	return uint32(lo)
}

func saturatingAddU32(a, b uint32) uint32 {
	s := a + b
	if s < a {
		return 0xffff_ffff
	}
	return s
}

func saturatingAddU64(a, b uint64) uint64 {
	s := a + b
	if s < a {
		return ^uint64(0)
	}
	return s
}

func saturatingSubU64(a, b uint64) uint64 {
	if b > a {
		return 0
	}
	return a - b
}
