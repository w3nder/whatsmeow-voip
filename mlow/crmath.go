package mlow

import "math"

type ddNum struct {
	h, l float64
}

func ddTwoSum(a, b float64) ddNum {
	s := a + b
	bb := s - a
	e := (a - (s - bb)) + (b - bb)
	return ddNum{s, e}
}

func ddQuick(a, b float64) ddNum {
	s := a + b
	return ddNum{s, b - (s - a)}
}

func ddAdd(a, b ddNum) ddNum {
	s := ddTwoSum(a.h, b.h)
	t := ddTwoSum(a.l, b.l)
	s.l += t.h
	s = ddQuick(s.h, s.l)
	s.l += t.l
	return ddQuick(s.h, s.l)
}

func ddMul(a, b ddNum) ddNum {
	p := float64(a.h * b.h)
	e := math.FMA(a.h, b.h, -p)
	e += math.FMA(a.h, b.l, float64(a.l*b.h))
	return ddQuick(p, e)
}

func ddDivSmall(a ddNum, d float64) ddNum {
	q1 := a.h / d
	qd := float64(q1 * d)
	r := ddAdd(a, ddNum{-qd, -math.FMA(q1, d, -qd)})
	q2 := r.h / d
	return ddQuick(q1, q2)
}

var ddPio2 = [3]float64{1.5707963267948966, 6.123233995736766e-17, -1.4973849048591698e-33}

func ddSinCosSeries(r ddNum, cosine bool) ddNum {
	r2 := ddMul(r, r)
	var term ddNum
	var sum ddNum
	n := 1.0
	if cosine {
		term = ddNum{1, 0}
	} else {
		term = r
		n = 2.0
	}
	sum = term
	for i := 0; i < 40; i++ {
		term = ddMul(term, r2)
		term = ddDivSmall(term, float64(n*(n+1)))
		term = ddNum{-term.h, -term.l}
		sum = ddAdd(sum, term)
		n += 2
		if math.Abs(term.h) < 1e-40 {
			break
		}
	}
	return sum
}

func crCos(x float64) float64 {
	k := math.Float64bits(x) >> 32 & 0x7fffffff
	switch {
	case k < 0x3e400000:
		return 1.0
	case k < 0x3feb6000:
		return cosDoCos(x, 0)
	case k < 0x400368fd:
		y := cosHp0 - math.Abs(x)
		a := y + cosHp1
		da := (y - a) + cosHp1
		return cosDoSin(a, da)
	case k < 0x419921fb:
		a, da, n := cosReduce(x)
		return cosDoSinCos(a, da, n+1)
	default:
		return crSinCos(x, false)
	}
}

const (
	cosSn3   = -1.66666666666664880952546298448555e-01
	cosSn5   = 8.33333214285722277379541354343671e-03
	cosCs2   = 4.99999999999999999999950396842453e-01
	cosCs4   = -4.16666666666664434524222570944589e-02
	cosCs6   = 1.38888874007937613028114285595617e-03
	cosS1    = -0x1.5555555555555p-3
	cosS2    = 0x1.1111111110ECEp-7
	cosS3    = -0x1.A01A019DB08B8p-13
	cosS4    = 0x1.71DE27B9A7ED9p-19
	cosS5    = -0x1.ADDFFC2FCDF59p-26
	cosBig   = 0x1.8000000000000p45
	cosHp0   = 0x1.921FB54442D18p0
	cosHp1   = 0x1.1A62633145C07p-54
	cosMp1   = 0x1.921FB58000000p0
	cosMp2   = -0x1.DDE973C000000p-27
	cosPp3   = -0x1.CB3B398000000p-55
	cosPp4   = -0x1.d747f23e32ed7p-83
	cosHpinv = 0x1.45F306DC9C883p-1
	cosToint = 0x1.8000000000000p52
)

func cosLookup(u float64) (float64, float64, float64, float64) {
	k := (uint32(math.Float64bits(u)) << 2) % 440
	return math.Float64frombits(cosTab[k]), math.Float64frombits(cosTab[k+1]), math.Float64frombits(cosTab[k+2]), math.Float64frombits(cosTab[k+3])
}

func cosDoCos(x, dx float64) float64 {
	if x < 0 {
		dx = -dx
	}
	u := float64(cosBig + math.Abs(x))
	x = math.Abs(x) - (u - cosBig) + dx
	xx := float64(x * x)
	s := math.FMA(float64(x*xx), math.FMA(xx, cosSn5, cosSn3), x)
	c := float64(xx * math.FMA(xx, math.FMA(xx, cosCs6, cosCs4), cosCs2))
	sn, ssn, cs, ccs := cosLookup(u)
	cor := math.FMA(-sn, s, math.FMA(-cs, c, math.FMA(-s, ssn, ccs)))
	return cs + cor
}

func cosDoSin(x, dx float64) float64 {
	xold := x
	if math.Abs(x) < 0.126 {
		xx := float64(x * x)
		p := math.FMA(math.FMA(math.FMA(math.FMA(cosS5, xx, cosS4), xx, cosS3), xx, cosS2), xx, cosS1)
		t := math.FMA(math.FMA(p, x, -0.5*dx), xx, dx)
		return x + t
	}
	if x <= 0 {
		dx = -dx
	}
	u := float64(cosBig + math.Abs(x))
	x = math.Abs(x) - (u - cosBig)
	xx := float64(x * x)
	s := x + math.FMA(float64(x*xx), math.FMA(xx, cosSn5, cosSn3), dx)
	c := math.FMA(x, dx, float64(xx*math.FMA(xx, math.FMA(xx, cosCs6, cosCs4), cosCs2)))
	sn, ssn, cs, ccs := cosLookup(u)
	cor := math.FMA(cs, s, math.FMA(-sn, c, math.FMA(s, ccs, ssn)))
	return math.Copysign(sn+cor, xold)
}

func cosReduce(x float64) (float64, float64, int) {
	t := math.FMA(x, cosHpinv, cosToint)
	xn := t - cosToint
	n := int(uint32(math.Float64bits(t)) & 3)
	y := math.FMA(-xn, cosMp2, math.FMA(-xn, cosMp1, x))
	t1 := float64(xn * cosPp3)
	t2 := y - t1
	db := (y - t2) - t1
	t1 = float64(xn * cosPp4)
	b := t2 - t1
	db += (t2 - b) - t1
	return b, db, n
}

func cosDoSinCos(a, da float64, n int) float64 {
	var r float64
	if n&1 != 0 {
		r = cosDoCos(a, da)
	} else {
		r = cosDoSin(a, da)
	}
	if n&2 != 0 {
		return -r
	}
	return r
}

func crSin(x float64) float64 {
	return crSinCos(x, true)
}

func crSinCos(x float64, sine bool) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return math.NaN()
	}
	if x == 0 {
		if sine {
			return x
		}
		return 1
	}
	ax := math.Abs(x)
	if ax > 1e6 {
		if sine {
			return math.Sin(x)
		}
		return math.Cos(x)
	}
	k := math.Round(ax / ddPio2[0])
	r := ddNum{ax, 0}
	for _, p := range ddPio2 {
		pk := float64(p * k)
		pe := math.FMA(p, k, -pk)
		r = ddAdd(r, ddNum{-pk, -pe})
	}
	q := int64(k) & 3
	if sine {
		q = (q + 3) & 3
	}
	var v ddNum
	switch q {
	case 0:
		v = ddSinCosSeries(r, true)
	case 1:
		v = ddSinCosSeries(r, false)
		v = ddNum{-v.h, -v.l}
	case 2:
		v = ddSinCosSeries(r, true)
		v = ddNum{-v.h, -v.l}
	default:
		v = ddSinCosSeries(r, false)
	}
	res := v.h + v.l
	if sine && x < 0 {
		res = -res
	}
	return res
}
