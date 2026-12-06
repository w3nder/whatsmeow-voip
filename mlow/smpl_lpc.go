package mlow

import (
	"math"
	"sync"
)

const (
	smplLpcNfft         = 512
	smplPiF64           = float64(smplPi)
	smplLpcReg  float32 = 5e-7
	smplLpcBwe  float32 = 0.9985

	smplLpcWin120msLen = 264
	lpcWin3LongLen     = 64
	lpcWin3ShortLen    = 32
	smplLpcBufLen      = 448

	lpcNfft4 = smplLpcNfft / 4
	smplFLen = smplLpcNfft/2 + 1
)

func lpcGenSinWin(n int) []float32 {
	out := make([]float32, n)
	for i := range n {
		out[i] = sinf((float32(i) + 1.0) / (float32(n) + 1.0) * smplPi / 2.0)
	}
	return out
}

func lpcGenCosWin(n int) []float32 {
	out := make([]float32, n)
	for i := range n {
		out[i] = cosf((float32(i) + 1.0) / (float32(n) + 1.0) * smplPi / 2.0)
	}
	return out
}

type lpcWindowSet struct {
	leading       []float32
	trailingLong  []float32
	trailingShort []float32
}

var lpcWindows = sync.OnceValue(func() *lpcWindowSet {
	return &lpcWindowSet{
		leading:       lpcGenSinWin(smplLpcWin120msLen),
		trailingLong:  lpcGenCosWin(lpcWin3LongLen),
		trailingShort: lpcGenCosWin(lpcWin3ShortLen),
	}
})

func smplWindowLpc20(input *[smplLpcBufLen]float32, useLongWin bool) [smplLpcBufLen]float32 {
	windows := lpcWindows()
	win1 := windows.leading
	win3 := windows.trailingShort
	if useLongWin {
		win3 = windows.trailingLong
	}
	var out [smplLpcBufLen]float32
	for i := range smplLpcWin120msLen {
		out[i] = input[i] * win1[i]
	}
	mid := smplLpcBufLen - smplLpcWin120msLen - lpcWin3LongLen
	copy(out[smplLpcWin120msLen:smplLpcWin120msLen+mid], input[smplLpcWin120msLen:smplLpcWin120msLen+mid])
	base := smplLpcBufLen - lpcWin3LongLen
	for i := range win3 {
		out[base+i] = input[base+i] * win3[i]
	}
	if !useLongWin {
		for i := base + lpcWin3ShortLen; i < base+lpcWin3LongLen; i++ {
			out[i] = 0.0
		}
	}
	return out
}

func remEuclid(a, b float64) float64 {
	r := math.Mod(a, b)
	if r < 0.0 {
		return r + math.Abs(b)
	}
	return r
}

func genCosRow(domega, scale float64) [lpcNfft4]float64 {
	var row [lpcNfft4]float64
	omega := 0.0
	twoPi := 2.0 * smplPiF64
	for k := range lpcNfft4 {
		row[k] = crCos(omega) * scale
		omega = remEuclid(omega+domega, twoPi)
	}
	return row
}

type dctTables struct {
	cdif     [smplLpcOrder / 2][lpcNfft4]float64
	csumdiff [smplLpcOrder / 4][lpcNfft4]float64
	csumsum  [smplLpcOrder / 4][lpcNfft4]float64
}

func buildDctTables() *dctTables {
	twoPi := 2.0 * smplPiF64
	t := &dctTables{}
	for j := range smplLpcOrder / 2 {
		t.cdif[j] = genCosRow(float64(1+j*2)*twoPi/smplLpcNfft, 2.0/smplLpcNfft)
	}
	for j := range smplLpcOrder / 4 {
		t.csumdiff[j] = genCosRow(float64(2+j*4)*twoPi/smplLpcNfft, 1.0/smplLpcNfft)
	}
	for j := range smplLpcOrder / 4 {
		t.csumsum[j] = genCosRow(float64(4+j*4)*twoPi/smplLpcNfft, 1.0/smplLpcNfft)
	}
	return t
}

var lpcDctTables = sync.OnceValue(buildDctTables)

func bruteDct(t *dctTables, f2 []float64, order int, r []float64) {
	const half = smplLpcNfft / 2
	var f2sum float64
	var f2Dif, f2Sumsum, f2Sumdif [lpcNfft4]float64
	for n := range lpcNfft4 {
		f2sum += f2[n] + f2[lpcNfft4+n]
		f2Dif[n] = f2[n] - f2[half-n]
		f2Sumsum[n] = f2[n] + f2[half-n] + f2[lpcNfft4+n] + f2[lpcNfft4-n]
		f2Sumdif[n] = f2[n] + f2[half-n] - f2[lpcNfft4+n] - f2[lpcNfft4-n]
	}
	f2Dif[0] *= 0.5
	r[0] = (float64(2.0*f2sum) - f2[0] + f2[half]) / smplLpcNfft

	for j := range order / 2 {
		var rtmp float64
		row := &t.cdif[j]
		for k := range lpcNfft4 {
			rtmp += float64(row[k] * f2Dif[k])
		}
		r[1+j*2] = rtmp
	}
	for j := range order / 4 {
		var rtmp float64
		row := &t.csumdiff[j]
		for k := range lpcNfft4 {
			rtmp += float64(row[k] * f2Sumdif[k])
		}
		r[2+j*4] = rtmp
	}
	for j := range order / 4 {
		var rtmp float64
		row := &t.csumsum[j]
		for k := range lpcNfft4 {
			rtmp += float64(row[k] * f2Sumsum[k])
		}
		r[4+j*4] = rtmp
	}
}

func lpcAc2rcDbl(corr []float64, order int, reg float32, rc []float32) {
	var c0, c1 [smplLpcOrder + 1]float64
	copy(c0[:order+1], corr[:order+1])
	c0[0] *= 1.0 + float64(reg)
	copy(c1[:order+1], c0[:order+1])
	for i := range order {
		rc[i] = 0.0
	}
	for k := range order {
		if c0[k+1] > c1[0] {
			rc[k] = -1.0
			break
		}
		if c0[k+1] < -c1[0] {
			rc[k] = 1.0
			break
		}
		if c1[0] == 0.0 {
			break
		}
		rcTmp := -c0[k+1] / c1[0]
		rc[k] = float32(rcTmp)
		for n := range order - k {
			ctmp1 := c0[n+k+1]
			ctmp2 := c1[n]
			c0[n+k+1] = ctmp1 + float64(ctmp2*rcTmp)
			c1[n] = ctmp2 + float64(ctmp1*rcTmp)
		}
	}
}

func lpcRc2a(rc []float32, order int, a []float32) {
	for i := 1; i < order+1; i++ {
		a[i] = 0.0
	}
	a[0] = 1.0
	for k := range order {
		rcTmp := rc[k]
		for n := range (k + 1) / 2 {
			tmp1 := a[n+1]
			tmp2 := a[k-n]
			a[n+1] = tmp1 + float32(tmp2*rcTmp)
			a[k-n] = tmp2 + float32(tmp1*rcTmp)
		}
		a[k+1] = rcTmp
	}
}

func lpcBweExpand(a []float32, order int, bwe float32) {
	c := bwe
	for i := 1; i < order+1; i++ {
		a[i] *= c
		c *= bwe
	}
}

func newLpcFftScratch() *fftScratch {
	return newFftScratch(smplLpcNfft)
}

func smplLpcAnalyzeWithF2(windowed *[smplLpcBufLen]float32, fft *fftScratch) ([smplLpcOrder + 1]float32, [smplFLen]float32) {
	a, f2 := lpcAnalyzeUnexpanded(windowed, fft)
	lpcBweExpand(a[:], smplLpcOrder, smplLpcBwe)
	return a, f2
}

func lpcAnalyzeUnexpanded(windowed *[smplLpcBufLen]float32, fft *fftScratch) ([smplLpcOrder + 1]float32, [smplFLen]float32) {
	var xbuf [smplLpcNfft]float32
	copy(xbuf[:smplLpcBufLen], windowed[:])
	var f [smplLpcNfft]float32
	rfftForwardOrderedSc(xbuf[:], f[:], fft)

	var f2 [smplFLen]float32
	f2[0] = f[0] * f[0]
	f2[smplLpcNfft/2] = f[1] * f[1]
	for i := 1; i < smplLpcNfft/2; i++ {
		f2[i] = float32(f[2*i]*f[2*i]) + float32(f[2*i+1]*f[2*i+1])
	}
	var f2d [smplFLen]float64
	for i, v := range f2 {
		f2d[i] = float64(v)
	}

	var r [smplLpcOrder + 1]float64
	bruteDct(lpcDctTables(), f2d[:], smplLpcOrder, r[:])

	var rc [smplLpcOrder]float32
	lpcAc2rcDbl(r[:], smplLpcOrder, smplLpcReg, rc[:])
	var a [smplLpcOrder + 1]float32
	lpcRc2a(rc[:], smplLpcOrder, a[:])
	return a, f2
}

const (
	smplSubfrs          = 4
	maxRcStable float32 = 0.9995
)

var smplLsfInterpol4Tbl = [2][smplSubfrs]float32{{0.55, 0.88, 1.0, 1.0}, {0.3, 0.65, 0.95, 1.0}}

func lpcIsStable(a []float32) bool {
	const order = smplLpcOrder
	if a[order]*a[order] > maxRcStable {
		return false
	}
	var a0, a1 [smplLpcOrder]float64
	for i := range order {
		a0[i] = float64(a[i+1])
	}
	m := order - 1
	for {
		den := 1.0 - float64(a0[m]*a0[m])
		if den == 0.0 {
			return false
		}
		inv := 1.0 / den
		for k := range m {
			a1[k] = (a0[k] - float64(a0[m]*a0[m-k-1])) * inv
		}
		if a1[m-1]*a1[m-1] > float64(maxRcStable) {
			return false
		}
		if m == 1 {
			return true
		}
		m--
		den = 1.0 - float64(a1[m]*a1[m])
		if den == 0.0 {
			return false
		}
		inv = 1.0 / den
		for k := range m {
			a0[k] = (a1[k] - float64(a1[m]*a1[m-k-1])) * inv
		}
		if a0[m-1]*a0[m-1] > float64(maxRcStable) {
			return false
		}
		if m == 1 {
			return true
		}
		m--
	}
}

func lpcStabilize(a []float32) {
	if lpcIsStable(a) {
		return
	}
	iter := 0
	for {
		iter++
		lpcBweExpand(a, smplLpcOrder, 1.0-float32(float32(iter)*0.001))
		if lpcIsStable(a) {
			return
		}
	}
}

func smplLpcInterpol(lsf, prevLsf []float32, nlsf2a func([]float32) []float32) ([smplSubfrs][smplLpcOrder + 1]float32, [smplLpcOrder]float32) {
	return smplLpcInterpolIdx(lsf, prevLsf, 0, nlsf2a)
}

func smplLpcInterpolIdx(lsf, prevLsf []float32, interpolIdx int, nlsf2a func([]float32) []float32) ([smplSubfrs][smplLpcOrder + 1]float32, [smplLpcOrder]float32) {
	interp := &smplLsfInterpol4Tbl[min(max(interpolIdx, 0), 1)]
	var prev [smplLpcOrder]float32
	if len(prevLsf) == smplLpcOrder && prevLsf[smplLpcOrder-1] != 0.0 {
		copy(prev[:], prevLsf)
	} else {
		copy(prev[:], lsf[:smplLpcOrder])
	}
	var predcoefs [smplSubfrs][smplLpcOrder + 1]float32
	var ilsf [smplLpcOrder]float32
	for j := range smplSubfrs {
		w := interp[j]
		if w == 1.0 {
			copy(ilsf[:], lsf[:smplLpcOrder])
		} else {
			for k := range smplLpcOrder {
				ilsf[k] = float32((1.0-w)*prev[k]) + float32(w*lsf[k])
			}
		}
		a := nlsf2a(ilsf[:])
		var pc [smplLpcOrder + 1]float32
		for i := 0; i < len(a) && i < smplLpcOrder+1; i++ {
			pc[i] = a[i]
		}
		pc[0] = 1.0
		lpcStabilize(pc[:])
		predcoefs[j] = pc
	}
	return predcoefs, ilsf
}

const (
	lsfCosTabSzFix         = 128
	binDivStepsA2nlsfFix   = 3
	maxIterationsA2nlsfFix = 16
	silkInt16Max           = 32767
)

func silkRshiftRound(a, shift int32) int32 {
	if shift == 1 {
		return (a >> 1) + (a & 1)
	}
	return ((a >> (shift - 1)) + 1) >> 1
}

func silkSmlaww(a32, b32, c32 int32) int32 {
	return int32(int64(a32) + ((int64(b32) * int64(c32)) >> 16))
}

func silkDiv32(a, b int32) int32 {
	if b == 0 {
		return 0
	}
	return a / b
}

func silkBwexpander32(ar []int32, d int, chirpQ16 int32) {
	chirp := chirpQ16
	chirpMinusOne := chirpQ16 - 65536
	for i := 0; i < d-1; i++ {
		ar[i] = int32((int64(chirp) * int64(ar[i])) >> 16)
		mul := chirp * chirpMinusOne
		chirp += silkRshiftRound(mul, 16)
	}
	ar[d-1] = int32((int64(chirp) * int64(ar[d-1])) >> 16)
}

func silkA2nlsfTransPoly(p []int32, dd int) {
	for k := 2; k <= dd; k++ {
		for n := dd; n > k; n-- {
			p[n-2] -= p[n]
		}
		p[k-2] -= p[k] << 1
	}
}

func silkA2nlsfEvalPoly(p []int32, x int32, dd int) int32 {
	xQ16 := x << 4
	y32 := p[dd]
	for n := dd - 1; n >= 0; n-- {
		y32 = silkSmlaww(p[n], y32, xQ16)
	}
	return y32
}

func silkA2nlsfInit(aQ16, p, q []int32, dd int) {
	p[dd] = 1 << 16
	q[dd] = 1 << 16
	for k := range dd {
		p[k] = -aQ16[dd-k-1] - aQ16[dd+k]
		q[k] = -aQ16[dd-k-1] + aQ16[dd+k]
	}
	for k := dd; k >= 1; k-- {
		p[k-1] -= p[k]
		q[k-1] += q[k]
	}
	silkA2nlsfTransPoly(p, dd)
	silkA2nlsfTransPoly(q, dd)
}

func silkA2nlsf(nlsf, aQ16 []int32, d int) {
	dd := d >> 1
	p := make([]int32, dd+1)
	q := make([]int32, dd+1)

	silkA2nlsfInit(aQ16, p, q, dd)

	poly := func(useQ bool) []int32 {
		if useQ {
			return q
		}
		return p
	}

	useQ := false
	xlo := silkLsfCosTabFixQ12[0]
	ylo := silkA2nlsfEvalPoly(poly(useQ), xlo, dd)

	var rootIx int
	if ylo < 0 {
		nlsf[0] = 0
		useQ = true
		ylo = silkA2nlsfEvalPoly(q, xlo, dd)
		rootIx = 1
	} else {
		rootIx = 0
	}
	k := 1
	i := int32(0)
	thr := int32(0)
	for {
		xhi := silkLsfCosTabFixQ12[k]
		yhi := silkA2nlsfEvalPoly(poly(useQ), xhi, dd)

		if (ylo <= 0 && yhi >= thr) || (ylo >= 0 && yhi <= -thr) {
			if yhi == 0 {
				thr = 1
			} else {
				thr = 0
			}
			xloL := xlo
			yloL := ylo
			xhiL := xhi
			ffrac := int32(-256)
			for m := int32(0); m < binDivStepsA2nlsfFix; m++ {
				xmid := silkRshiftRound(xloL+xhiL, 1)
				ymid := silkA2nlsfEvalPoly(poly(useQ), xmid, dd)
				if (yloL <= 0 && ymid >= 0) || (yloL >= 0 && ymid <= 0) {
					xhiL = xmid
					yhi = ymid
				} else {
					xloL = xmid
					yloL = ymid
					ffrac += 128 >> m
				}
			}
			absYlo := yloL
			if absYlo < 0 {
				absYlo = -absYlo
			}
			if absYlo < 65536 {
				den := yloL - yhi
				nom := (yloL << (8 - binDivStepsA2nlsfFix)) + (den >> 1)
				if den != 0 {
					ffrac += silkDiv32(nom, den)
				}
			} else {
				ffrac += silkDiv32(yloL, (yloL-yhi)>>(8-binDivStepsA2nlsfFix))
			}
			nlsf[rootIx] = min((int32(k)<<8)+ffrac, silkInt16Max)

			rootIx++
			if rootIx >= d {
				break
			}
			useQ = rootIx&1 != 0
			xlo = silkLsfCosTabFixQ12[k-1]
			ylo = (1 - (int32(rootIx) & 2)) << 12
		} else {
			k++
			xlo = xhi
			ylo = yhi
			thr = 0
			if k > lsfCosTabSzFix {
				i++
				if i > maxIterationsA2nlsfFix {
					nlsf[0] = (1 << 15) / int32(d+1)
					for kk := 1; kk < d; kk++ {
						nlsf[kk] = nlsf[kk-1] + nlsf[0]
					}
					return
				}
				silkBwexpander32(aQ16, d, 65536-(int32(1)<<i))
				silkA2nlsfInit(aQ16, p, q, dd)
				useQ = false
				xlo = silkLsfCosTabFixQ12[0]
				ylo = silkA2nlsfEvalPoly(p, xlo, dd)
				if ylo < 0 {
					nlsf[0] = 0
					useQ = true
					ylo = silkA2nlsfEvalPoly(q, xlo, dd)
					rootIx = 1
				} else {
					rootIx = 0
				}
				k = 1
			}
		}
	}
}

func smplA2nlsf16(a []float32) [smplLpcOrder]float32 {
	var aQ16 [smplLpcOrder]int32
	for i := range smplLpcOrder {
		aQ16[i] = roundF32ToI32(-a[i+1] * 65536.0)
	}
	var lsfQ15 [smplLpcOrder]int32
	silkA2nlsf(lsfQ15[:], aQ16[:], smplLpcOrder)
	var nlsf [smplLpcOrder]float32
	for i := range smplLpcOrder {
		nlsf[i] = float32(lsfQ15[i]) / 32768.0 * smplPi
	}
	return nlsf
}

var silkLsfCosTabFixQ12 = [129]int32{
	8192, 8190, 8182, 8170, 8152, 8130, 8104, 8072,
	8034, 7994, 7946, 7896, 7840, 7778, 7714, 7644,
	7568, 7490, 7406, 7318, 7226, 7128, 7026, 6922,
	6812, 6698, 6580, 6458, 6332, 6204, 6070, 5934,
	5792, 5648, 5502, 5352, 5198, 5040, 4880, 4718,
	4552, 4382, 4212, 4038, 3862, 3684, 3502, 3320,
	3136, 2948, 2760, 2570, 2378, 2186, 1990, 1794,
	1598, 1400, 1202, 1002, 802, 602, 402, 202,
	0, -202, -402, -602, -802, -1002, -1202, -1400,
	-1598, -1794, -1990, -2186, -2378, -2570, -2760, -2948,
	-3136, -3320, -3502, -3684, -3862, -4038, -4212, -4382,
	-4552, -4718, -4880, -5040, -5198, -5352, -5502, -5648,
	-5792, -5934, -6070, -6204, -6332, -6458, -6580, -6698,
	-6812, -6922, -7026, -7128, -7226, -7318, -7406, -7490,
	-7568, -7644, -7714, -7778, -7840, -7896, -7946, -7994,
	-8034, -8072, -8104, -8130, -8152, -8170, -8182, -8190,
	-8192,
}
