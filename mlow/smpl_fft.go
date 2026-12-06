package mlow

import "fmt"

type cpx struct {
	re float32
	im float32
}

func (a cpx) add(o cpx) cpx {
	return cpx{re: a.re + o.re, im: a.im + o.im}
}

func (a cpx) mul(o cpx) cpx {
	return cpx{
		re: float32(a.re*o.re) - float32(a.im*o.im),
		im: float32(a.re*o.im) + float32(a.im*o.re),
	}
}

func smallestFactor(n int) int {
	if n%2 == 0 {
		return 2
	}
	p := 3
	for p*p <= n {
		if n%p == 0 {
			return p
		}
		p += 2
	}
	return n
}

type fftLevel struct {
	n  int
	p  int
	m  int
	tw []cpx
}

type fftTwiddles struct {
	levels []fftLevel
	baseN  int
	base   []cpx
}

func combineTwiddle(n, k, q int, sign float32) cpx {
	ang := sign * 2.0 * smplPi * float32(k) * float32(q) / float32(n)
	return cpx{re: cosf(ang), im: sinf(ang)}
}

func baseTwiddle(n, k, j int, sign float32) cpx {
	angK := sign * 2.0 * smplPi * float32(k) / float32(n)
	ang := angK * float32(j)
	return cpx{re: cosf(ang), im: sinf(ang)}
}

func newFftTwiddles(top int, sign float32) fftTwiddles {
	var levels []fftLevel
	n := top
	baseN := 1
	var base []cpx
	for n > 1 {
		p := smallestFactor(n)
		if p == n {
			baseN = n
			base = make([]cpx, 0, n*n)
			for k := range n {
				for j := range n {
					base = append(base, baseTwiddle(n, k, j, sign))
				}
			}
			break
		}
		tw := make([]cpx, 0, n*p)
		for k := range n {
			for q := range p {
				tw = append(tw, combineTwiddle(n, k, q, sign))
			}
		}
		levels = append(levels, fftLevel{n: n, p: p, m: n / p, tw: tw})
		n /= p
	}
	return fftTwiddles{levels: levels, baseN: baseN, base: base}
}

func (t *fftTwiddles) combineFor(n int) []cpx {
	for i := range t.levels {
		if t.levels[i].n == n {
			return t.levels[i].tw
		}
	}
	return nil
}

func (t *fftTwiddles) baseFor(n int) []cpx {
	if t.baseN != n {
		return nil
	}
	return t.base
}

type fftScratch struct {
	wn    []cpx
	twFwd fftTwiddles
	twBwd fftTwiddles
	arena []cpx
	z     []cpx
	zt    []cpx
}

func newFftScratch(n int) *fftScratch {
	m := n / 2
	wn := make([]cpx, m)
	for k := range m {
		wn[k] = combineTwiddle(n, k, 1, -1.0)
	}
	return &fftScratch{
		wn:    wn,
		twFwd: newFftTwiddles(m, -1.0),
		twBwd: newFftTwiddles(m, 1.0),
		arena: make([]cpx, fftArenaLen(m)),
		z:     make([]cpx, m),
		zt:    make([]cpx, m),
	}
}

func spLenMatches(sc *fftScratch, m int) bool {
	return len(sc.z) == m && len(sc.zt) == m && len(sc.wn) == m
}

func fftArenaLen(n int) int {
	if n <= 1 {
		return 0
	}
	p := smallestFactor(n)
	if p == n {
		return 0
	}
	return n + fftArenaLen(n/p)
}

func fftRec(x []cpx, stride, depth int, out, scratch []cpx, tw *fftTwiddles) {
	if depth >= len(tw.levels) {
		n := tw.baseN
		if n <= 1 {
			out[0] = x[0]
			return
		}
		bt := tw.base
		for k := range n {
			var acc cpx
			row := k * n
			for j := range n {
				acc = acc.add(x[j*stride].mul(bt[row+j]))
			}
			out[k] = acc
		}
		return
	}
	lvl := &tw.levels[depth]
	n, p, m := lvl.n, lvl.p, lvl.m
	sub := scratch[:n]
	rest := scratch[n:]
	for q := range p {
		fftRec(x[q*stride:], stride*p, depth+1, sub[q*m:(q+1)*m], rest, tw)
	}
	ct := lvl.tw
	for k := range n {
		kmod := k % m
		var acc cpx
		row := k * p
		for q := range p {
			acc = acc.add(sub[q*m+kmod].mul(ct[row+q]))
		}
		out[k] = acc
	}
}

func cfft(input, out []cpx, arena []cpx, tw *fftTwiddles) {
	fftRec(input, 1, 0, out, arena, tw)
}

func rfftForwardOrderedSc(time, f []float32, sc *fftScratch) {
	n := len(time)
	if len(f) != n {
		panic(fmt.Sprintf("rfft forward: output len %d != input len %d", len(f), n))
	}
	if n < 2 || n%2 != 0 {
		panic(fmt.Sprintf("rfft forward: length %d must be even and >= 2", n))
	}
	if !spLenMatches(sc, n/2) {
		panic(fmt.Sprintf("rfft forward: fftScratch built for a different length than %d", n))
	}
	m := n / 2
	for j := range m {
		sc.z[j] = cpx{re: time[2*j], im: time[2*j+1]}
	}
	fftRec(sc.z, 1, 0, sc.zt, sc.arena, &sc.twFwd)

	z0 := sc.zt[0]
	f[0] = z0.re + z0.im
	f[1] = z0.re - z0.im
	for k := 1; k < m; k++ {
		a := sc.zt[k]
		b := sc.zt[m-k]
		eRe := 0.5 * (a.re + b.re)
		eIm := 0.5 * (a.im - b.im)
		oRe := 0.5 * (a.im + b.im)
		oIm := 0.5 * (b.re - a.re)
		w := sc.wn[k]
		f[2*k] = eRe + (float32(oRe*w.re) - float32(oIm*w.im))
		f[2*k+1] = eIm + (float32(oRe*w.im) + float32(oIm*w.re))
	}
}

func rfftBackwardOrderedSc(f, time []float32, sc *fftScratch) {
	n := len(f)
	if len(time) != n {
		panic(fmt.Sprintf("rfft backward: output len %d != input len %d", len(time), n))
	}
	if n < 2 || n%2 != 0 {
		panic(fmt.Sprintf("rfft backward: length %d must be even and >= 2", n))
	}
	if !spLenMatches(sc, n/2) {
		panic(fmt.Sprintf("rfft backward: fftScratch built for a different length than %d", n))
	}
	m := n / 2
	sc.z[0] = cpx{re: 0.5 * (f[0] + f[1]), im: 0.5 * (f[0] - f[1])}
	for k := 1; k < m; k++ {
		aRe := f[2*k]
		aIm := f[2*k+1]
		cRe := f[2*(m-k)]
		cIm := -f[2*(m-k)+1]
		eRe := 0.5 * (aRe + cRe)
		eIm := 0.5 * (aIm + cIm)
		dRe := 0.5 * (aRe - cRe)
		dIm := 0.5 * (aIm - cIm)
		w := sc.wn[k]
		oRe := float32(dRe*w.re) + float32(dIm*w.im)
		oIm := float32(dIm*w.re) - float32(dRe*w.im)
		sc.z[k] = cpx{re: eRe - oIm, im: eIm + oRe}
	}
	fftRec(sc.z, 1, 0, sc.zt, sc.arena, &sc.twBwd)
	for j := range m {
		time[2*j] = 2.0 * sc.zt[j].re
		time[2*j+1] = 2.0 * sc.zt[j].im
	}
}
