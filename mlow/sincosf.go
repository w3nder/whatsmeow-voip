package mlow

import "math"

type sincosfTable struct {
	sign                           [4]float64
	hpiInv, hpi                    float64
	c0, c1, c2, c3, c4, s1, s2, s3 float64
}

var sincosfTab = [2]sincosfTable{
	{
		sign:   [4]float64{1.0, -1.0, -1.0, 1.0},
		hpiInv: 0x1.45F306DC9C883p-1,
		hpi:    0x1.921FB54442D18p0,
		c0:     0x1p0,
		c1:     -0x1.ffffffd0c621cp-2,
		c2:     0x1.55553e1068f19p-5,
		c3:     -0x1.6c087e89a359dp-10,
		c4:     0x1.99343027bf8c3p-16,
		s1:     -0x1.555545995a603p-3,
		s2:     0x1.1107605230bc4p-7,
		s3:     -0x1.994eb3774cf24p-13,
	},
	{
		sign:   [4]float64{1.0, -1.0, -1.0, 1.0},
		hpiInv: 0x1.45F306DC9C883p-1,
		hpi:    0x1.921FB54442D18p0,
		c0:     -0x1p0,
		c1:     0x1.ffffffd0c621cp-2,
		c2:     -0x1.55553e1068f19p-5,
		c3:     0x1.6c087e89a359dp-10,
		c4:     -0x1.99343027bf8c3p-16,
		s1:     -0x1.555545995a603p-3,
		s2:     0x1.1107605230bc4p-7,
		s3:     -0x1.994eb3774cf24p-13,
	},
}

func sincosfPoly(x, x2 float64, p *sincosfTable, n int64) float32 {
	if n&1 == 0 {
		x3 := float64(x * x2)
		s1 := math.FMA(x2, p.s3, p.s2)
		x7 := float64(x3 * x2)
		s := math.FMA(x3, p.s1, x)
		return float32(math.FMA(x7, s1, s))
	}
	x4 := float64(x2 * x2)
	c2 := math.FMA(x2, p.c4, p.c3)
	c1 := math.FMA(x2, p.c1, p.c0)
	x6 := float64(x4 * x2)
	c := math.FMA(x4, p.c2, c1)
	return float32(math.FMA(x6, c2, c))
}

func sincosfAbsTop12(x float32) uint32 {
	return (math.Float32bits(x) >> 20) & 0x7ff
}

func sincosfReduce(x float64, p *sincosfTable) (float64, int64) {
	r := float64(x * p.hpiInv)
	k := math.Round(r)
	return math.FMA(-k, p.hpi, x), int64(k)
}

var sincosfInvPio4 = [24]uint32{
	0xa2, 0xa2f9, 0xa2f983, 0xa2f9836e,
	0xf9836e4e, 0x836e4e44, 0x6e4e4415, 0x4e441529,
	0x441529fc, 0x1529fc27, 0x29fc2757, 0xfc2757d1,
	0x2757d1f5, 0x57d1f534, 0xd1f534dd, 0xf534ddc0,
	0x34ddc0db, 0xddc0db62, 0xc0db6295, 0xdb629599,
	0x6295993c, 0x95993c43, 0x993c4390, 0x3c439041,
}

func sincosfReduceLarge(xi uint32) (float64, int64) {
	arr := sincosfInvPio4[(xi>>26)&15:]
	shift := (xi >> 23) & 7
	xi = (xi & 0xffffff) | 0x800000
	xi <<= shift
	res0 := uint64(xi * arr[0])
	res1 := uint64(xi) * uint64(arr[4])
	res2 := uint64(xi) * uint64(arr[8])
	res0 = (res2 >> 32) | (res0 << 32)
	res0 += res1
	n := (res0 + (1 << 61)) >> 62
	res0 -= n << 62
	return float64(float64(int64(res0)) * 0x1.921FB54442D18p-62), int64(n)
}

func sincosfLarge(y float32, odd int64) float32 {
	xi := math.Float32bits(y)
	sign := int64(xi >> 31)
	r, n := sincosfReduceLarge(xi)
	p := &sincosfTab[0]
	s := p.sign[(n+sign)&3]
	if (n+sign)&2 != 0 {
		p = &sincosfTab[1]
	}
	return sincosfPoly(float64(r*s), float64(r*r), p, n^odd)
}

func sinf(y float32) float32 {
	x := float64(y)
	p := &sincosfTab[0]
	top := sincosfAbsTop12(y)
	switch {
	case top < sincosfAbsTop12(0x1.921FB6p-1):
		if top < sincosfAbsTop12(0x1p-12) {
			return y
		}
		return sincosfPoly(x, float64(x*x), p, 0)
	case top < sincosfAbsTop12(120.0):
		r, n := sincosfReduce(x, p)
		s := p.sign[n&3]
		if n&2 != 0 {
			p = &sincosfTab[1]
		}
		return sincosfPoly(float64(r*s), float64(r*r), p, n)
	case top < sincosfAbsTop12(float32(math.Inf(1))):
		return sincosfLarge(y, 0)
	default:
		return float32(math.NaN())
	}
}

func cosf(y float32) float32 {
	x := float64(y)
	p := &sincosfTab[0]
	top := sincosfAbsTop12(y)
	switch {
	case top < sincosfAbsTop12(0x1.921FB6p-1):
		if top < sincosfAbsTop12(0x1p-12) {
			return 1.0
		}
		return sincosfPoly(x, float64(x*x), p, 1)
	case top < sincosfAbsTop12(120.0):
		r, n := sincosfReduce(x, p)
		s := p.sign[n&3]
		if n&2 != 0 {
			p = &sincosfTab[1]
		}
		return sincosfPoly(float64(r*s), float64(r*r), p, n^1)
	case top < sincosfAbsTop12(float32(math.Inf(1))):
		return sincosfLarge(y, 1)
	default:
		return float32(math.NaN())
	}
}
