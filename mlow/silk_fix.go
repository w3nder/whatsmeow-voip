package mlow

import "math/bits"

func silkSmulbb(a, b int32) int32 {
	return int32(int16(a)) * int32(int16(b))
}

func silkSmlawb(a, b, c int32) int32 {
	return int32(int64(a) + ((int64(b) * int64(int16(c))) >> 16))
}

func silkClzFrac(in int32) (int32, int32) {
	lz := int32(bits.LeadingZeros32(uint32(in)))
	fracQ7 := int32(bits.RotateLeft32(uint32(in), -int((24-lz)&31))) & 0x7f
	return lz, fracQ7
}

func silkLin2log(inLin int32) int32 {
	lz, fracQ7 := silkClzFrac(inLin)
	return silkSmlawb(fracQ7, fracQ7*(128-fracQ7), 179) + ((31 - lz) << 7)
}

func silkLog2lin(inLogQ7 int32) int32 {
	if inLogQ7 < 0 {
		return 0
	}
	if inLogQ7 >= 3967 {
		return 2147483647
	}
	out := int32(1) << (inLogQ7 >> 7)
	fracQ7 := inLogQ7 & 0x7f
	inner := silkSmlawb(fracQ7, silkSmulbb(fracQ7, 128-fracQ7), -174)
	if inLogQ7 < 2048 {
		out += (out * inner) >> 7
	} else {
		out += (out >> 7) * inner
	}
	return out
}

var (
	silkSigmSlope = [6]int32{237, 153, 73, 30, 12, 7}
	silkSigmPos   = [6]int32{16384, 23955, 28861, 31213, 32178, 32548}
	silkSigmNeg   = [6]int32{16384, 8812, 3906, 1554, 589, 219}
)

func silkSigmQ15(inQ5 int32) int32 {
	if inQ5 < 0 {
		inQ5 = -inQ5
		if inQ5 >= 6*32 {
			return 0
		}
		ind := inQ5 >> 5
		return silkSigmNeg[ind] - silkSmulbb(silkSigmSlope[ind], inQ5&0x1f)
	}
	if inQ5 >= 6*32 {
		return 32767
	}
	ind := inQ5 >> 5
	return silkSigmPos[ind] + silkSmulbb(silkSigmSlope[ind], inQ5&0x1f)
}
