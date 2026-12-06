package mlow

import "math"

var exp2fTab = [32]uint64{
	0x3ff0000000000000, 0x3fefd9b0d3158574, 0x3fefb5586cf9890f, 0x3fef9301d0125b51,
	0x3fef72b83c7d517b, 0x3fef54873168b9aa, 0x3fef387a6e756238, 0x3fef1e9df51fdee1,
	0x3fef06fe0a31b715, 0x3feef1a7373aa9cb, 0x3feedea64c123422, 0x3feece086061892d,
	0x3feebfdad5362a27, 0x3feeb42b569d4f82, 0x3feeab07dd485429, 0x3feea47eb03a5585,
	0x3feea09e667f3bcd, 0x3fee9f75e8ec5f74, 0x3feea11473eb0187, 0x3feea589994cce13,
	0x3feeace5422aa0db, 0x3feeb737b0cdc5e5, 0x3feec49182a3f090, 0x3feed503b23e255d,
	0x3feee89f995ad3ad, 0x3feeff76f2fb5e47, 0x3fef199bdd85529c, 0x3fef3720dcef9069,
	0x3fef5818dcfba487, 0x3fef7c97337b9b5f, 0x3fefa4afa2a490da, 0x3fefd0765b6e4540,
}

const (
	exp2fN        = 32
	exp2fInvLn2N  = 0x1.71547652b82fep+0 * exp2fN
	exp2fC0       = 0x1.c6af84b912394p-5 / exp2fN / exp2fN / exp2fN
	exp2fC1       = 0x1.ebfce50fac4f3p-3 / exp2fN / exp2fN
	exp2fC2       = 0x1.62e42ff0c52d6p-1 / exp2fN
	logfLn2       = 0x1.62e42fefa39efp-1
	logfOff       = 0x3f330000
	powfScale     = 32.0
	powfSignBias  = 1 << 16
	powfScaleBits = 5
)

var logfInvc = [16]float64{
	0x1.661ec79f8f3bep+0, 0x1.571ed4aaf883dp+0, 0x1.49539f0f010bp+0, 0x1.3c995b0b80385p+0,
	0x1.30d190c8864a5p+0, 0x1.25e227b0b8eap+0, 0x1.1bb4a4a1a343fp+0, 0x1.12358f08ae5bap+0,
	0x1.0953f419900a7p+0, 0x1p+0, 0x1.e608cfd9a47acp-1, 0x1.ca4b31f026aap-1,
	0x1.b2036576afce6p-1, 0x1.9c2d163a1aa2dp-1, 0x1.886e6037841edp-1, 0x1.767dcf5534862p-1,
}

var logfLogc = [16]float64{
	-0x1.57bf7808caadep-2, -0x1.2bef0a7c06ddbp-2, -0x1.01eae7f513a67p-2, -0x1.b31d8a68224e9p-3,
	-0x1.6574f0ac07758p-3, -0x1.1aa2bc79c81p-3, -0x1.a4e76ce8c0e5ep-4, -0x1.1973c5a611cccp-4,
	-0x1.252f438e10c1ep-5, 0x0p+0, 0x1.aa5aa5df25984p-5, 0x1.c5e53aa362eb4p-4,
	0x1.526e57720db08p-3, 0x1.bc2860d22477p-3, 0x1.1058bc8a07ee1p-2, 0x1.4043057b6ee09p-2,
}

var logfPoly = [3]float64{-0x1.00ea348b88334p-2, 0x1.5575b0be00b6ap-2, -0x1.ffffef20a4123p-2}

var log2fLogc = [16]float64{
	-0x1.efec65b963019p-2, -0x1.b0b6832d4fca4p-2, -0x1.7418b0a1fb77bp-2, -0x1.39de91a6dcf7bp-2,
	-0x1.01d9bf3f2b631p-2, -0x1.97c1d1b3b7afp-3, -0x1.2f9e393af3c9fp-3, -0x1.960cbbf788d5cp-4,
	-0x1.a6f9db6475fcep-5, 0x0p+0, 0x1.338ca9f24f53dp-4, 0x1.476a9543891bap-3,
	0x1.e840b4ac4e4d2p-3, 0x1.40645f0c6651cp-2, 0x1.88e9c2c1b9ff8p-2, 0x1.ce0a44eb17bccp-2,
}

var log2fPoly = [4]float64{-0x1.712b6f70a7e4dp-2, 0x1.ecabf496832ep-2, -0x1.715479ffae3dep-1, 0x1.715475f35c8b8p0}

var powfPoly = [5]float64{
	0x1.27616c9496e0bp-2 * powfScale, -0x1.71969a075c67ap-2 * powfScale,
	0x1.ec70a6ca7baddp-2 * powfScale, -0x1.7154748bef6c8p-1 * powfScale,
	0x1.71547652ab82bp0 * powfScale,
}

func exp2fInline(xd float64, signBias uint64) float64 {
	kd := math.Round(xd)
	ki := uint64(int64(kd))
	r := xd - kd
	t := exp2fTab[ki%exp2fN]
	t += (ki + signBias) << 47
	s := math.Float64frombits(t)
	z := math.FMA(exp2fC0, r, exp2fC1)
	r2 := float64(r * r)
	y := math.FMA(exp2fC2, r, 1)
	y = math.FMA(z, r2, y)
	return float64(y * s)
}

func expf(x float32) float32 {
	abstop := (math.Float32bits(x) >> 20) & 0x7ff
	if abstop >= math.Float32bits(88.0)>>20 {
		switch {
		case math.IsInf(float64(x), -1):
			return 0
		case abstop >= math.Float32bits(float32(math.Inf(1)))>>20:
			return x + x
		case x > 0x1.62e42ep6:
			return float32(math.Inf(1))
		case x < -0x1.9fe368p6:
			return 0
		case x < -0x1.9d1d9ep6:
			return math.Float32frombits(1)
		}
	}
	z := float64(exp2fInvLn2N * float64(x))
	return float32(exp2fInline(z, 0))
}

func logfSplit(x float32) (uint32, bool) {
	ix := math.Float32bits(x)
	if ix-0x00800000 >= 0x7f800000-0x00800000 {
		if ix*2 == 0 || ix == 0x7f800000 || ix&0x80000000 != 0 || ix*2 >= 0xff000000 {
			return ix, false
		}
		ix = math.Float32bits(x * 0x1p23)
		ix -= 23 << 23
	}
	return ix, true
}

func logfSpecial(x float32) float32 {
	ix := math.Float32bits(x)
	switch {
	case ix*2 == 0:
		return float32(math.Inf(-1))
	case ix == 0x7f800000:
		return x
	default:
		return float32(math.NaN())
	}
}

func lnf(x float32) float32 {
	if math.Float32bits(x) == 0x3f800000 {
		return 0
	}
	ix, ok := logfSplit(x)
	if !ok {
		return logfSpecial(x)
	}
	tmp := ix - logfOff
	i := (tmp >> 19) % 16
	k := int32(tmp) >> 23
	iz := ix - (tmp & (0x1ff << 23))
	z := float64(math.Float32frombits(iz))
	r := math.FMA(z, logfInvc[i], -1)
	y0 := math.FMA(float64(k), logfLn2, logfLogc[i])
	r2 := float64(r * r)
	y := math.FMA(logfPoly[1], r, logfPoly[2])
	y = math.FMA(logfPoly[0], r2, y)
	y = math.FMA(y, r2, y0+r)
	return float32(y)
}

func log2f(x float32) float32 {
	if math.Float32bits(x) == 0x3f800000 {
		return 0
	}
	ix, ok := logfSplit(x)
	if !ok {
		return logfSpecial(x)
	}
	tmp := ix - logfOff
	i := (tmp >> 19) % 16
	top := tmp & 0xff800000
	iz := ix - top
	k := int32(tmp) >> 23
	z := float64(math.Float32frombits(iz))
	r := math.FMA(z, logfInvc[i], -1)
	y0 := log2fLogc[i] + float64(k)
	r2 := float64(r * r)
	y := math.FMA(log2fPoly[1], r, log2fPoly[2])
	y = math.FMA(log2fPoly[0], r2, y)
	p := math.FMA(log2fPoly[3], r, y0)
	y = math.FMA(y, r2, p)
	return float32(y)
}

func log10f(x float32) float32 {
	return float32(math.Log10(float64(x)))
}

func powfLog2Inline(ix uint32) float64 {
	tmp := ix - logfOff
	i := (tmp >> 19) % 16
	top := tmp & 0xff800000
	iz := ix - top
	k := int32(top) >> (23 - powfScaleBits)
	z := float64(math.Float32frombits(iz))
	r := math.FMA(z, logfInvc[i], -1)
	y0 := float64(log2fLogc[i]*powfScale) + float64(k)
	r2 := float64(r * r)
	y := math.FMA(powfPoly[0], r, powfPoly[1])
	p := math.FMA(powfPoly[2], r, powfPoly[3])
	r4 := float64(r2 * r2)
	q := math.FMA(powfPoly[4], r, y0)
	q = math.FMA(p, r2, q)
	return math.FMA(y, r4, q)
}

func powfCheckint(iy uint32) int {
	e := int(iy >> 23 & 0xff)
	switch {
	case e < 0x7f:
		return 0
	case e > 0x7f+23:
		return 2
	case iy&((1<<(0x7f+23-e))-1) != 0:
		return 0
	case iy&(1<<(0x7f+23-e)) != 0:
		return 1
	default:
		return 2
	}
}

func powfZeroInfNan(ix uint32) bool {
	return 2*ix-1 >= 2*0x7f800000-1
}

func powf(x, y float32) float32 {
	var signBias uint64
	ix := math.Float32bits(x)
	iy := math.Float32bits(y)
	if ix-0x00800000 >= 0x7f800000-0x00800000 || powfZeroInfNan(iy) {
		if powfZeroInfNan(iy) {
			switch {
			case 2*iy == 0:
				return 1
			case ix == 0x3f800000:
				return 1
			case 2*ix > 2*0x7f800000 || 2*iy > 2*0x7f800000:
				return x + y
			case 2*ix == 2*0x3f800000:
				return 1
			case (2*ix < 2*0x3f800000) == (iy&0x80000000 == 0):
				return 0
			default:
				return y * y
			}
		}
		if powfZeroInfNan(ix) {
			x2 := x * x
			if ix&0x80000000 != 0 && powfCheckint(iy) == 1 {
				x2 = -x2
			}
			if iy&0x80000000 != 0 {
				return 1 / x2
			}
			return x2
		}
		if ix&0x80000000 != 0 {
			switch powfCheckint(iy) {
			case 0:
				return float32(math.NaN())
			case 1:
				signBias = powfSignBias
			}
			ix &= 0x7fffffff
		}
		if ix < 0x00800000 {
			ix = math.Float32bits(math.Float32frombits(ix) * 0x1p23)
			ix &= 0x7fffffff
			ix -= 23 << 23
		}
	}
	logx := powfLog2Inline(ix)
	ylogx := float64(float64(y) * logx)
	if (math.Float64bits(ylogx)>>47)&0xffff >= math.Float64bits(126.0*powfScale)>>47 {
		if ylogx > 0x1.fffffffd1d571p+6*powfScale {
			if signBias != 0 {
				return float32(math.Inf(-1))
			}
			return float32(math.Inf(1))
		}
		if ylogx <= -150.0*powfScale {
			if signBias != 0 {
				return float32(math.Copysign(0, -1))
			}
			return 0
		}
	}
	return float32(exp2fInline(ylogx, signBias))
}
