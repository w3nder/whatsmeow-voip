package mlow

import (
	"math"
	"sync"
)

const (
	celpMaxSfLen           = 160
	celpMaxLResp           = 33
	celpPercRespLen        = 32
	celpLpcOrder           = 16
	celpLtpInterpolDelay   = 8
	celpLagSubfrlen        = 40
	celpMaxpitchLen        = 320
	celpMaxPitchLag        = 320
	celpMaxPulsesPerSf     = 40
	celpGAcbRdMu           = float32(0.014999999664723873)
	celpFcbgVN             = 34
	celpFcbgVDeltaN        = 67
	celpUvGainIdxLen       = 90
	celpVGainMinDb         = float32(-100.0)
	celpVGainMaxDb         = float32(0.0)
	celpVGainStepDb        = float32(3.0)
	celpUvGainMinDb        = float32(-90.0)
	celpUvGainMaxDb        = float32(0.0)
	celpUvGainStepDb       = float32(1.0)
	celpRateAcbScale       = float32(0.9)
	celpPitchSharpeningCoe = float32(0.9881)
	celpFcbSrvMax          = 4
	celpMaxNumsurv         = 8
	celpNGainSteps         = 2
)

var smplAcbgainsDcmfHr = [(smplAcbgN + 1) * smplAcbgN]byte{
	254, 105, 212, 26, 110, 255, 202, 93, 152, 121, 110, 43, 150, 20, 81, 176,
	255, 28, 100, 5, 26, 184, 61, 29, 36, 26, 28, 9, 61, 4, 27, 116,
	121, 255, 161, 39, 195, 215, 191, 75, 186, 178, 119, 82, 68, 41, 43, 56,
	188, 65, 243, 15, 74, 255, 205, 79, 123, 84, 95, 26, 139, 13, 67, 154,
	81, 219, 173, 70, 219, 165, 234, 102, 231, 255, 191, 119, 87, 60, 62, 59,
	106, 255, 182, 49, 242, 196, 233, 95, 247, 228, 152, 96, 81, 45, 54, 61,
	236, 55, 178, 10, 56, 255, 131, 54, 85, 58, 59, 18, 93, 9, 43, 133,
	123, 95, 224, 24, 113, 202, 255, 105, 186, 134, 135, 38, 141, 18, 82, 111,
	126, 97, 204, 34, 126, 186, 255, 141, 210, 147, 149, 46, 165, 22, 113, 122,
	96, 156, 185, 42, 188, 178, 255, 116, 248, 199, 157, 66, 109, 29, 69, 75,
	102, 207, 194, 57, 224, 193, 255, 107, 253, 242, 180, 95, 97, 44, 60, 64,
	105, 119, 202, 39, 140, 189, 255, 110, 207, 173, 165, 54, 119, 24, 75, 85,
	74, 255, 142, 59, 214, 150, 182, 76, 194, 215, 138, 122, 61, 56, 41, 45,
	200, 53, 255, 17, 66, 238, 222, 109, 129, 78, 101, 21, 227, 11, 110, 243,
	74, 255, 128, 50, 187, 149, 154, 63, 165, 184, 115, 101, 52, 47, 37, 34,
	159, 66, 232, 26, 86, 196, 255, 146, 171, 113, 134, 31, 245, 16, 145, 190,
	255, 29, 182, 7, 33, 235, 115, 55, 59, 37, 47, 11, 139, 6, 60, 234,
}

var smplFcbgVDcmf = [celpFcbgVN]byte{
	107, 12, 17, 25, 31, 41, 52, 65, 83, 103, 122, 146, 169, 191, 210, 227,
	240, 249, 255, 253, 246, 229, 200, 161, 120, 82, 51, 29, 14, 6, 2, 2,
	2, 2,
}

var smplFcbgVDeltaDcmf = [celpFcbgVDeltaN]byte{
	1, 1, 1, 1, 1, 1, 1, 1, 2, 3, 4, 6, 8, 10, 12, 12,
	12, 13, 14, 14, 14, 13, 12, 11, 10, 9, 8, 9, 15, 33, 65, 119,
	196, 255, 220, 144, 90, 57, 36, 23, 17, 14, 12, 12, 12, 13, 12, 12,
	12, 12, 12, 11, 11, 10, 9, 7, 6, 4, 3, 2, 1, 1, 1, 1,
	1, 1, 1,
}

func celpDotProd(a, b []float32, l int) float32 {
	var r float32
	for i := 0; i < l; i++ {
		r = r + float32(a[i]*b[i])
	}
	return r
}

func celpNrg(x []float32, n int) float32 {
	var r float32
	for i := 0; i < n; i++ {
		r = r + float32(x[i]*x[i])
	}
	return r
}

func celpReverse(x []float32, l int) {
	for i := 0; i < l/2; i++ {
		x[i], x[l-i-1] = x[l-i-1], x[i]
	}
}

func smplMultSymtoepl2(c []float32, lResp int, x, y []float32, n int) {
	length := lResp
	nn := 0
	for nn < lResp-1 {
		y[nn] = celpDotProd(c[lResp-1-nn:], x, length)
		length++
		nn++
	}
	length = 2 * lResp
	for nn < n-lResp {
		y[nn] = celpDotProd(c, x[nn+1-lResp:], length)
		nn++
	}
	for nn < n {
		length--
		y[nn] = celpDotProd(c, x[nn+1-lResp:], length)
		nn++
	}
}

func smplFiltAr16(x []float32, n int, coef []float32, yBase int, y []float32) {
	for nn := 0; nn < n; nn++ {
		res := x[nn]
		for i := 0; i < 16; i++ {
			res = res - float32(coef[16-i]*y[yBase+nn-16+i])
		}
		y[yBase+nn] = res
	}
}

func smplFiltMa(x []float32, xBase, n int, coef []float32, coefLen int, y []float32) {
	var i int
	if coef[0] == 1.0 {
		c1 := coef[1]
		for k := 0; k < n; k++ {
			y[k] = x[xBase+k] + float32(c1*x[xBase-1+k])
		}
		i = 2
	} else {
		c0 := coef[0]
		for k := 0; k < n; k++ {
			y[k] = float32(c0 * x[xBase+k])
		}
		i = 1
	}
	for ; i < coefLen; i++ {
		ci := coef[i]
		for k := 0; k < n; k++ {
			y[k] = y[k] + float32(ci*x[xBase-i+k])
		}
	}
}

func smplFiltMa9(x []float32, xBase, n int, coef []float32, y []float32) {
	for nn := 0; nn < n; nn++ {
		var res float32
		for i := 0; i < 10; i++ {
			res = res + float32(coef[i]*x[xBase+nn-i])
		}
		y[nn] = res
	}
}

func smplCmfToBits(cmf []uint16, cmfLen int, bits []float32) {
	for i := 0; i < cmfLen-1; i++ {
		bits[i] = -log2f(float32(cmf[i+1]-cmf[i]) / float32(cmf[cmfLen-1]))
	}
}

func celpGetMaxi(x []float32, xLen int) int {
	i := 0
	maxtmp := x[0]
	for n := 1; n < max(xLen, 1); n++ {
		if x[n] > maxtmp {
			maxtmp = x[n]
			i = n
		}
	}
	return i
}

func celpGetMaxiK(x []float32, idx []int32, xLen, k int) {
	if k == 0 {
		return
	}
	if xLen == 0 {
		for i := 0; i < k; i++ {
			idx[i] = 0
		}
		return
	}
	values := x[:xLen]
	if k == 1 {
		idx[0] = int32(celpGetMaxi(values, xLen))
		return
	}
	for _, v := range values {
		if v != v {
			celpGetMaxiKScan(values, idx, xLen, k)
			return
		}
	}
	limit := min(k, xLen)
	n := 0
	for i, v := range values {
		if n == limit && v <= values[idx[limit-1]] {
			continue
		}
		pos := min(n, limit-1)
		for pos > 0 && v > values[idx[pos-1]] {
			idx[pos] = idx[pos-1]
			pos--
		}
		idx[pos] = int32(i)
		n = min(n+1, limit)
	}
	for i := limit; i < k; i++ {
		idx[i] = 0
	}
}

func celpGetMaxiKScan(x []float32, idx []int32, xLen, k int) {
	var taken [celpMaxSfLen]bool
	for kk := 0; kk < k; kk++ {
		best := float32(-math.MaxFloat32)
		bi := 0
		found := false
		for n := 0; n < xLen; n++ {
			if !taken[n] && (!found || x[n] > best) {
				best = x[n]
				bi = n
				found = true
			}
		}
		taken[bi] = true
		idx[kk] = int32(bi)
	}
}

type celpTables struct {
	acbgainsCmfLr     [(smplAcbgN + 1) * (smplAcbgN + 1)]uint16
	acbgainsCmfHr     [(smplAcbgN + 1) * (smplAcbgN + 1)]uint16
	acbgInvProbLr     [(smplAcbgN + 1) * smplAcbgN]float32
	acbgInvProbHr     [(smplAcbgN + 1) * smplAcbgN]float32
	fcbgainsVCmf      [celpFcbgVN + 1]uint16
	fcbgainsVDeltaCmf [celpFcbgVDeltaN + 1]uint16
	fcbgainsV         [celpFcbgVN]float32
	fcbgainsUv        [celpUvGainIdxLen + 1]float32
	fcbgVInvProb      [celpFcbgVN]float32
	fcbgVDeltaInvProb [celpFcbgVDeltaN]float32
}

var loadCelpTables = sync.OnceValue(buildCelpTables)

func buildCelpTables() *celpTables {
	t := &celpTables{}
	for i := 0; i < smplAcbgN+1; i++ {
		smplDcmfToCmf(smplAcbgainsDcmfLr[i*smplAcbgN:], smplAcbgN, t.acbgainsCmfLr[i*(smplAcbgN+1):])
		smplDcmfToCmf(smplAcbgainsDcmfHr[i*smplAcbgN:], smplAcbgN, t.acbgainsCmfHr[i*(smplAcbgN+1):])
	}
	for i := 0; i < smplAcbgN+1; i++ {
		smplCmfToBits(t.acbgainsCmfLr[i*(smplAcbgN+1):], smplAcbgN+1, t.acbgInvProbLr[i*smplAcbgN:])
		smplCmfToBits(t.acbgainsCmfHr[i*(smplAcbgN+1):], smplAcbgN+1, t.acbgInvProbHr[i*smplAcbgN:])
		for j := 0; j < smplAcbgN; j++ {
			t.acbgInvProbLr[i*smplAcbgN+j] = powf(2.0, float32(t.acbgInvProbLr[i*smplAcbgN+j]*celpGAcbRdMu))
			t.acbgInvProbHr[i*smplAcbgN+j] = powf(2.0, float32(t.acbgInvProbHr[i*smplAcbgN+j]*celpGAcbRdMu))
		}
	}
	smplDcmfToCmf(smplFcbgVDcmf[:], celpFcbgVN, t.fcbgainsVCmf[:])
	smplDcmfToCmf(smplFcbgVDeltaDcmf[:], celpFcbgVDeltaN, t.fcbgainsVDeltaCmf[:])
	smplCmfToBits(t.fcbgainsVCmf[:], celpFcbgVN+1, t.fcbgVInvProb[:])
	for i := range t.fcbgVInvProb {
		t.fcbgVInvProb[i] = powf(2.0, float32(t.fcbgVInvProb[i]*celpGAcbRdMu))
	}
	smplCmfToBits(t.fcbgainsVDeltaCmf[:], celpFcbgVDeltaN+1, t.fcbgVDeltaInvProb[:])
	for i := range t.fcbgVDeltaInvProb {
		t.fcbgVDeltaInvProb[i] = powf(2.0, float32(t.fcbgVDeltaInvProb[i]*celpGAcbRdMu))
	}
	for ix := 0; ix < celpFcbgVN; ix++ {
		db := float32(float32(ix)*celpVGainStepDb) + celpVGainMinDb
		t.fcbgainsV[ix] = powf(10.0, float32(0.05*db))
	}
	for ix := 0; ix <= celpUvGainIdxLen; ix++ {
		db := float32(float32(ix)*celpUvGainStepDb) + celpUvGainMinDb
		t.fcbgainsUv[ix] = powf(10.0, float32(0.05*db))
	}
	return t
}

func celpAcbCodebook(lowRate bool) []int16 {
	if lowRate {
		return smplCbAcbgainsLrQ14[:]
	}
	return smplCbAcbgainsHrQ14[:]
}

func celpAcbDequant(lowRate bool, acbIdx int32, acbG *[smplAcbgM]float32) {
	cb := celpAcbCodebook(lowRate)
	sc := float32(1.0) / float32(int32(1)<<14)
	if acbIdx < 0 || int(acbIdx) >= smplAcbgN {
		*acbG = [smplAcbgM]float32{}
		return
	}
	for m := 0; m < smplAcbgM; m++ {
		acbG[m] = float32(cb[int(acbIdx)*smplAcbgM+m]) * sc
	}
}

func celpAcbSynthesize(fcbSubfrlen int, acbBasis []float32, acbG *[smplAcbgM]float32, acb []float32) {
	for i := 0; i < fcbSubfrlen; i++ {
		acb[i] = float32(acbBasis[i] * acbG[0])
	}
	for i := 0; i < fcbSubfrlen; i++ {
		acb[i] = acb[i] + float32(acbG[1]*acbBasis[fcbSubfrlen+i])
	}
}

func celpPitchSharp(x []float32, lag, l int) {
	if lag <= 0 {
		return
	}
	for i := lag; i < l; i++ {
		x[i] = x[i] + float32(x[i-lag]*celpPitchSharpeningCoe)
	}
}

func smplSynLtpBasis(lags []float32, nLags int, state []float32, stateLen int, acbBasis []float32) {
	p := stateLen - nLags*celpLagSubfrlen
	for subfr := 0; subfr < nLags; subfr++ {
		lag := lags[subfr]
		if lag > celpMaxpitchLen {
			lag = celpMaxpitchLen
		}
		if lag < 0 {
			lag = 0
		}
		iLag := int(f64ToI32Sat(math.Floor(float64(lag))))
		if float32(iLag) == lag {
			il := iLag
			for i := 0; i < celpLagSubfrlen; i++ {
				state[p+i] = state[p+i-il]
			}
			for i := 0; i < celpLagSubfrlen; i++ {
				acbBasis[subfr*celpLagSubfrlen+i] = state[p+i]
			}
			for i := 0; i < celpLagSubfrlen; i++ {
				acbBasis[(nLags+subfr)*celpLagSubfrlen+i] = state[p+i-il-1] + state[p+i-il+1]
			}
		} else {
			il := iLag
			baseFirst := p - 1 - il - celpLtpInterpolDelay
			if baseFirst < 0 {
				p += celpLagSubfrlen
				continue
			}
			first := celpDotProd(state[baseFirst:], smplInterpolKernel[:], 2*celpLtpInterpolDelay)
			srcBase := p - il - celpLtpInterpolDelay
			for nn := 0; nn < celpLagSubfrlen; nn++ {
				var ret float32
				for i := 0; i < 8; i++ {
					s0 := state[srcBase+nn+i]
					s1 := state[srcBase+nn+15-i]
					ret = ret + float32((s0+s1)*smplInterpolKernel[i])
				}
				state[p+nn] = ret
			}
			baseLast := p + celpLagSubfrlen - il - celpLtpInterpolDelay
			last := celpDotProd(state[baseLast:], smplInterpolKernel[:], 2*celpLtpInterpolDelay)
			for i := 0; i < celpLagSubfrlen; i++ {
				acbBasis[subfr*celpLagSubfrlen+i] = state[p+i]
			}
			b1 := (nLags + subfr) * celpLagSubfrlen
			acbBasis[b1] = first + state[p+1]
			for i := 0; i < celpLagSubfrlen-2; i++ {
				acbBasis[b1+1+i] = state[p+i] + state[p+i+2]
			}
			iLast := celpLagSubfrlen - 1
			acbBasis[b1+iLast] = state[p+iLast-1] + last
		}
		p += celpLagSubfrlen
	}
}

type celpFcb struct {
	wnrg        float32
	nPulses     int32
	posNew      int32
	signNew     float32
	sgntr       uint64
	fcbStateIdx int
}

type celpFcbState struct {
	pulsePositions [celpMaxSfLen]int32
	pulseSigns     [celpMaxSfLen]float32
	num            [celpMaxSfLen]float32
	den            [celpMaxSfLen]float32
}

func celpCalcDAbsAndSign(d []float32, l int, dAbs, dSign []float32) {
	for i := 0; i < l; i++ {
		if d[i] > 0.0 {
			dAbs[i] = d[i]
			dSign[i] = 1.0
		} else {
			dAbs[i] = -d[i]
			dSign[i] = -1.0
		}
	}
}

func celpCheckIfBetter(wnrg float32, nrgThr *float32, wnrgPerPulse float32) bool {
	*nrgThr += wnrgPerPulse
	if wnrg > *nrgThr {
		*nrgThr = wnrg
		return true
	}
	return false
}

func celpPhiColOffset(col int32) int32 {
	return celpMaxSfLen - col
}

func celpNonZeroRange(col int32, percRespLen, fcbSubfrlen int) (int, int) {
	lo := int(max(col-int32(percRespLen)+1, 0))
	hi := int(min(col+int32(percRespLen), int32(fcbSubfrlen)))
	return lo, hi
}

type celpSubframeOut struct {
	pulses  [celpMaxRates][celpMaxPulsesPerSf]int16
	nPulses [celpMaxRates]int16
	acbIdx  [celpMaxRates]int16
	gainIdx [celpMaxRates]int16
	excLpc  []float32
}

type celpAcbgParams struct {
	werrIn      float32
	phiAcb      [smplAcbgM * smplAcbgM]float32
	dAcbLpc     [smplAcbgM]float32
	acbBasisPhi []float32
}

type celpFcbSearchScratch struct {
	statesRead        []celpFcbState
	statesWrite       []celpFcbState
	fcbs              [celpMaxNumsurv]celpFcb
	fcbsSize          int
	fcbCandidates     [celpMaxNumsurv * celpMaxNumsurv]celpFcb
	fcbCandidatesSize int
	uniqueSgntr       [celpMaxNumsurv * celpMaxNumsurv]uint64
	uniqueSgntrSize   int
	q                 [celpMaxSfLen]float32
	ddDen             [celpMaxSfLen]float32
	dNew              [celpMaxSfLen]float32
}

func newCelpFcbSearchScratch() *celpFcbSearchScratch {
	return &celpFcbSearchScratch{
		statesRead:  make([]celpFcbState, celpMaxNumsurv),
		statesWrite: make([]celpFcbState, celpMaxNumsurv),
	}
}

func (sc *celpFcbSearchScratch) reset() {
	sc.fcbsSize = 0
	sc.fcbCandidatesSize = 0
	sc.uniqueSgntrSize = 0
}

func (sc *celpFcbSearchScratch) swapRW() {
	sc.statesRead, sc.statesWrite = sc.statesWrite, sc.statesRead
}

func (sc *celpFcbSearchScratch) isUnique(sgntr uint64) bool {
	for i := 0; i < sc.uniqueSgntrSize; i++ {
		if sc.uniqueSgntr[i] == sgntr {
			return false
		}
	}
	return true
}

type celpEncoder struct {
	stateWghtBuf   []float32
	stateErrLpcSyn [celpLpcOrder]float32
	hanningWin     []float32
	sgntrs         []uint64
	acbState       []float32
	acbStateLen    int
	prevAcbIdx     [celpMaxRates]int32
	prevFcbIdx     [celpMaxRates]int32
	subfrCnt       int32
	subfrPerPacket int32
	fcbSubfrlen    int
	percRespLen    int
	lowRate        bool
	ignoreZir      bool
	fcbgain        float32
	useMa9         bool
	impLpcBuf      []float32
	phi            []float32
	phiFlip        []float32
	search         *celpFcbSearchScratch
}

func newCelpEncoder(lowRate bool, percRespLen, fcbSubfrlen, subfrPerPacket int) *celpEncoder {
	percRespLen = min(max(percRespLen, 2), celpMaxLResp)
	fcbSubfrlen = min(max(fcbSubfrlen, 2*percRespLen), celpMaxSfLen)
	loadCelpTables()
	sgntrs := make([]uint64, celpMaxSfLen)
	s := uint64(0x9E3779B97F4A7C15)
	for i := range sgntrs {
		s = s*6364136223846793005 + 1442695040888963407
		sgntrs[i] = s
	}
	hanning := make([]float32, percRespLen)
	scale := float32(1.0) / float32(2*celpPercRespLen+1)
	for i := range hanning {
		hanning[i] = sinf(float32(smplPi*float32(percRespLen+i+1)) * scale)
	}
	return &celpEncoder{
		stateWghtBuf:   make([]float32, celpMaxSfLen+celpLpcOrder),
		hanningWin:     hanning,
		sgntrs:         sgntrs,
		acbState:       make([]float32, celpMaxPitchLag+celpMaxSfLen+celpLtpInterpolDelay),
		acbStateLen:    fcbSubfrlen + celpMaxpitchLen + celpLtpInterpolDelay,
		prevAcbIdx:     [celpMaxRates]int32{-1, -1},
		prevFcbIdx:     [celpMaxRates]int32{-1, -1},
		subfrPerPacket: int32(subfrPerPacket),
		fcbSubfrlen:    fcbSubfrlen,
		percRespLen:    percRespLen,
		lowRate:        lowRate,
		useMa9:         percRespLen == 10,
		impLpcBuf:      make([]float32, celpMaxSfLen+celpLpcOrder),
		phi:            make([]float32, celpMaxSfLen),
		phiFlip:        make([]float32, 2*celpMaxSfLen),
		search:         newCelpFcbSearchScratch(),
	}
}

func (e *celpEncoder) percFiltMa(x []float32, xBase, n int, coef []float32, coefLen int, y []float32) {
	if e.useMa9 {
		smplFiltMa9(x, xBase, n, coef, y)
		return
	}
	smplFiltMa(x, xBase, n, coef, coefLen, y)
}

func (e *celpEncoder) fcbSearchGreedy(d []float32, wnrgPerPulse *[celpMaxRates]float32, fcbPulsesMax *[celpMaxRates]int16, pulses *[celpMaxRates][celpMaxPulsesPerSf]int16, nPulses *[celpMaxRates]int16, wnrg, gainFromSearch, fcbWnrg *[celpMaxRates]float32) {
	L := e.fcbSubfrlen
	lResp := e.percRespLen
	*nPulses = [celpMaxRates]int16{}
	phiFlip := e.phiFlip
	var dAbs, dSign, num, den, q [celpMaxSfLen]float32
	var positions [celpMaxPulsesPerSf]int32
	phi0 := e.phi[0]
	celpCalcDAbsAndSign(d, L, dAbs[:], dSign[:])
	for i := 0; i < L; i++ {
		den[i] = phi0 + 1e-16
	}
	copy(num[:L], dAbs[:L])
	positions[0] = int32(celpGetMaxi(num[:], L))
	var nrgThr [celpMaxRates]float32
	p0 := positions[0]
	ratio := num[p0] / den[p0]
	w := num[p0] * ratio
	if celpCheckIfBetter(w, &nrgThr[celpIdxMain], wnrgPerPulse[celpIdxMain]) {
		nPulses[celpIdxMain] = 1
		wnrg[celpIdxMain] = w
		wnrg[celpIdxFec] = w
		gainFromSearch[celpIdxMain] = ratio
		gainFromSearch[celpIdxFec] = ratio
		fcbWnrg[celpIdxMain] = den[p0]
		fcbWnrg[celpIdxFec] = den[p0]
		if fcbPulsesMax[celpIdxFec] > 0 {
			nPulses[celpIdxFec] = nPulses[celpIdxMain]
			wnrg[celpIdxFec] = wnrg[celpIdxMain]
			gainFromSearch[celpIdxFec] = gainFromSearch[celpIdxMain]
			fcbWnrg[celpIdxFec] = fcbWnrg[celpIdxMain]
		}
	}
	maxMain := min(int(fcbPulsesMax[celpIdxMain]), celpMaxPulsesPerSf)
	for pulseNr := 1; pulseNr < maxMain; pulseNr++ {
		position := positions[pulseNr-1]
		sgn := dSign[position]
		for i := 0; i < L; i++ {
			num[i] += dAbs[position]
		}
		nz0, nz1 := celpNonZeroRange(position, lResp, L)
		colOff := celpPhiColOffset(position)
		var dDen float32
		for i := 0; i < pulseNr-1; i++ {
			pi := positions[i]
			dDen = dDen + float32(phiFlip[colOff+pi]*dSign[pi])
		}
		dDen *= 2.0 * sgn
		dDen = float32(dDen) + phiFlip[colOff+position]
		for i := 0; i < L; i++ {
			den[i] += dDen
		}
		for i := nz0; i < nz1; i++ {
			den[i] = den[i] + float32(float32(float32(2.0*sgn)*dSign[i])*phiFlip[int(colOff)+i])
		}
		for i := 0; i < L; i++ {
			q[i] = float32(num[i]*num[i]) / den[i]
		}
		positions[pulseNr] = int32(celpGetMaxi(q[:], L))
		pp := positions[pulseNr]
		if celpCheckIfBetter(q[pp], &nrgThr[celpIdxMain], wnrgPerPulse[celpIdxMain]) {
			nPulses[celpIdxMain] = int16(pulseNr + 1)
			wnrg[celpIdxMain] = q[pp]
			gainFromSearch[celpIdxMain] = num[pp] / den[pp]
			fcbWnrg[celpIdxMain] = den[pp]
		}
		if int(fcbPulsesMax[celpIdxFec]) >= pulseNr && celpCheckIfBetter(q[pp], &nrgThr[celpIdxFec], wnrgPerPulse[celpIdxFec]) {
			nPulses[celpIdxFec] = int16(pulseNr + 1)
			wnrg[celpIdxFec] = q[pp]
			gainFromSearch[celpIdxFec] = num[pp] / den[pp]
			fcbWnrg[celpIdxFec] = den[pp]
		}
	}
	for r := celpIdxFec; r <= celpIdxMain; r++ {
		if nrgThr[r] > 0.0 {
			for i := 0; i < int(nPulses[r]); i++ {
				position := positions[i]
				if dSign[position] > 0.0 {
					pulses[r][i] = 1 + int16(position)
				} else {
					pulses[r][i] = -(1 + int16(position))
				}
			}
		} else {
			wnrg[r] = 0.0
			gainFromSearch[r] = 0.0
			fcbWnrg[r] = 0.0
			nPulses[r] = 0
		}
	}
}

func (e *celpEncoder) addPulse(sc *celpFcbSearchScratch, fcbIdxIn int, dAbs, dSign []float32, numsurv, idx int, lag int32, pitchSharp float32) {
	L := e.fcbSubfrlen
	lResp := e.percRespLen
	src := sc.fcbs[fcbIdxIn]
	posNew := src.posNew
	signNew := src.signNew
	np := int(src.nPulses)

	readSt := &sc.statesRead[src.fcbStateIdx]
	writeSt := &sc.statesWrite[idx]
	n := L
	nI := int32(n)
	add := dAbs[posNew]
	for i := 0; i < n; i++ {
		writeSt.num[i] = readSt.num[i] + add
	}
	copy(writeSt.den[:n], readSt.den[:n])

	if pitchSharp == 0.0 {
		nz0, nz1 := celpNonZeroRange(posNew, lResp, n)
		colOff := celpPhiColOffset(posNew)
		var dDen float32
		for k := 0; k < np; k++ {
			dDen = dDen + float32(e.phiFlip[colOff+readSt.pulsePositions[k]]*readSt.pulseSigns[k])
		}
		dDen *= 2.0 * signNew
		dDen = float32(dDen) + e.phiFlip[colOff+posNew]
		for i := 0; i < n; i++ {
			writeSt.den[i] += dDen
		}
		for i := nz0; i < nz1; i++ {
			writeSt.den[i] = writeSt.den[i] + float32(float32(float32(2.0*signNew)*dSign[i])*e.phiFlip[int(colOff)+i])
		}
	} else {
		var dDen float32
		g1 := float32(1.0)
		for pos := posNew; pos < nI; pos += lag {
			colOff := celpPhiColOffset(pos)
			for k := 0; k < np; k++ {
				pulsePos := readSt.pulsePositions[k]
				pulseSgn := readSt.pulseSigns[k]
				g2 := g1
				for p := pulsePos; p < nI; p += lag {
					dDen = dDen + float32(float32(g2*e.phiFlip[colOff+p])*pulseSgn)
					g2 *= pitchSharp
				}
			}
			g1 *= pitchSharp
		}
		dDen *= 2.0 * signNew
		g1 = 1.0
		for pos1 := posNew; pos1 < nI; pos1 += lag {
			colOff := celpPhiColOffset(pos1)
			g2 := g1
			for pos2 := posNew; pos2 < nI; pos2 += lag {
				dDen = float32(dDen) + float32(g2*e.phiFlip[colOff+pos2])
				g2 *= pitchSharp
			}
			g1 *= pitchSharp
		}
		for i := 0; i < n; i++ {
			writeSt.den[i] += dDen
		}
		for i := 0; i < n; i++ {
			sc.ddDen[i] = 0.0
		}
		g1 = 1.0
		for pos := posNew; pos < nI; pos += lag {
			nz0, nz1 := celpNonZeroRange(pos, lResp, n)
			colOff := celpPhiColOffset(pos)
			g2 := g1
			for k := int32(0); k < nI; k += lag {
				startI := max(int32(nz0)-k, 0)
				endI := min(nI-k, int32(nz1)-k)
				if startI < endI {
					base := int(colOff + startI + k)
					for i := startI; i < endI; i++ {
						sc.ddDen[i] = sc.ddDen[i] + float32(g2*e.phiFlip[base+int(i-startI)])
					}
				}
				g2 *= pitchSharp
			}
			g1 *= pitchSharp
		}
		for i := 0; i < n; i++ {
			writeSt.den[i] = writeSt.den[i] + float32(float32(float32(2.0*signNew)*dSign[i])*sc.ddDen[i])
		}
	}

	copy(writeSt.pulsePositions[:np], readSt.pulsePositions[:np])
	copy(writeSt.pulseSigns[:np], readSt.pulseSigns[:np])
	writeSt.pulsePositions[np] = posNew
	writeSt.pulseSigns[np] = signNew

	newNPulses := src.nPulses + 1
	for i := 0; i < L; i++ {
		sc.q[i] = float32(writeSt.num[i]*writeSt.num[i]) / writeSt.den[i]
	}
	var sortIx [celpMaxNumsurv]int32
	numsurv = min(numsurv, celpMaxNumsurv)
	celpGetMaxiK(sc.q[:], sortIx[:], L, numsurv)
	for i := 0; i < numsurv; i++ {
		pos := int(sortIx[i])
		sgntr := src.sgntr + e.sgntrs[pos]
		if sc.isUnique(sgntr) && sc.fcbCandidatesSize < len(sc.fcbCandidates) {
			sc.fcbCandidates[sc.fcbCandidatesSize] = celpFcb{
				wnrg:        sc.q[pos],
				nPulses:     newNPulses,
				posNew:      int32(pos),
				signNew:     dSign[pos],
				sgntr:       sgntr,
				fcbStateIdx: idx,
			}
			sc.fcbCandidatesSize++
			sc.uniqueSgntr[sc.uniqueSgntrSize] = sgntr
			sc.uniqueSgntrSize++
		}
	}
}

func (e *celpEncoder) checkIfBetterDeldec(sc *celpFcbSearchScratch, fcb *celpFcb, bestFcb *celpFcb, bestState *celpFcbState, nrgThr *float32, wnrgPerPulse float32) {
	*nrgThr += wnrgPerPulse
	if fcb.wnrg > *nrgThr {
		*nrgThr = fcb.wnrg
		*bestFcb = *fcb
		*bestState = sc.statesRead[fcb.fcbStateIdx]
	}
}

func (e *celpEncoder) fcbSearchDeldec(sc *celpFcbSearchScratch, d []float32, pitchSharp float32, lag int32, wnrgPerPulse *[celpMaxRates]float32, fcbPulsesMax *[celpMaxRates]int16, surv []int16, pulses *[celpMaxRates][celpMaxPulsesPerSf]int16, nPulses *[celpMaxRates]int16, wnrg, gainFromSearch, fcbWnrg *[celpMaxRates]float32) {
	L := e.fcbSubfrlen
	sc.reset()
	var dAbs, dSign [celpMaxSfLen]float32
	phi0 := e.phi[0]

	if pitchSharp != 0.0 && lag > 0 && lag < int32(L) {
		copy(sc.dNew[:L], d[:L])
		for j := 0; j < L; j++ {
			g := pitchSharp
			for i := lag + int32(j); i < int32(L); i += lag {
				sc.dNew[j] = sc.dNew[j] + float32(g*d[i])
				g *= pitchSharp
			}
		}
		celpCalcDAbsAndSign(sc.dNew[:], L, dAbs[:], dSign[:])
	} else {
		celpCalcDAbsAndSign(d, L, dAbs[:], dSign[:])
		pitchSharp = 0.0
	}

	var bestFcb [celpMaxRates]celpFcb
	var bestState [celpMaxRates]celpFcbState
	var nrgThr [celpMaxRates]float32

	{
		st := &sc.statesWrite[0]
		copy(st.num[:L], dAbs[:L])
		if pitchSharp == 0.0 {
			for i := 0; i < L; i++ {
				st.den[i] = phi0 + 1e-16
			}
		} else {
			offset := int32(L) - 1
			for i := int32(L) - 1; i >= 0; i -= lag {
				res := float32(1e-16)
				g1 := float32(1.0)
				for j := i; j < int32(L); j += lag {
					colOff := celpPhiColOffset(j)
					g2 := float32(1.0)
					for k := i; k < int32(L); k += lag {
						res = res + float32(float32(g1*g2)*e.phiFlip[colOff+k])
						g2 *= pitchSharp
					}
					g1 *= pitchSharp
				}
				n := min(lag, offset+1)
				for jj := int32(0); jj < n; jj++ {
					st.den[offset-jj] = res
				}
				offset -= n
			}
		}
	}

	sc.swapRW()
	{
		st := &sc.statesRead[0]
		if pitchSharp == 0.0 {
			copy(sc.q[:L], st.num[:L])
		} else {
			for i := 0; i < L; i++ {
				sc.q[i] = float32(st.num[i]*st.num[i]) / st.den[i]
			}
		}
	}

	var sortIx [celpMaxNumsurv]int32
	s0 := min(int(surv[0]), celpMaxNumsurv)
	celpGetMaxiK(sc.q[:], sortIx[:], L, s0)
	sc.fcbsSize = 0
	for i := 0; i < s0; i++ {
		pos := int(sortIx[i])
		st := &sc.statesRead[0]
		sc.fcbs[sc.fcbsSize] = celpFcb{
			sgntr:   e.sgntrs[pos],
			posNew:  int32(pos),
			signNew: dSign[pos],
			wnrg:    float32(st.num[pos]*st.num[pos]) / st.den[pos],
		}
		sc.fcbsSize++
	}

	e.checkIfBetterDeldec(sc, &sc.fcbs[0], &bestFcb[celpIdxMain], &bestState[celpIdxMain], &nrgThr[celpIdxMain], wnrgPerPulse[celpIdxMain])
	if fcbPulsesMax[celpIdxFec] > 0 {
		e.checkIfBetterDeldec(sc, &sc.fcbs[0], &bestFcb[celpIdxFec], &bestState[celpIdxFec], &nrgThr[celpIdxFec], wnrgPerPulse[celpIdxFec])
	}

	maxMain := min(int(fcbPulsesMax[celpIdxMain]), celpMaxPulsesPerSf)
	if maxMain > 1 {
		for pulseNr := 2; pulseNr < maxMain; pulseNr++ {
			sc.fcbCandidatesSize = 0
			sc.uniqueSgntrSize = 0
			ns := min(int(surv[pulseNr-1]), celpMaxNumsurv)
			fcbsSize := sc.fcbsSize
			for i := 0; i < fcbsSize; i++ {
				e.addPulse(sc, i, dAbs[:], dSign[:], ns, i, lag, pitchSharp)
			}
			sc.swapRW()
			candSize := sc.fcbCandidatesSize
			for i := 0; i < candSize; i++ {
				sc.q[i] = sc.fcbCandidates[i].wnrg
			}
			celpGetMaxiK(sc.q[:], sortIx[:], candSize, ns)
			sc.fcbsSize = 0
			for i := 0; i < ns; i++ {
				sc.fcbs[sc.fcbsSize] = sc.fcbCandidates[sortIx[i]]
				sc.fcbsSize++
			}
			e.checkIfBetterDeldec(sc, &sc.fcbs[0], &bestFcb[celpIdxMain], &bestState[celpIdxMain], &nrgThr[celpIdxMain], wnrgPerPulse[celpIdxMain])
			if int(fcbPulsesMax[celpIdxFec]) >= pulseNr {
				e.checkIfBetterDeldec(sc, &sc.fcbs[0], &bestFcb[celpIdxFec], &bestState[celpIdxFec], &nrgThr[celpIdxFec], wnrgPerPulse[celpIdxFec])
			}
		}
		sc.fcbCandidatesSize = 0
		sc.uniqueSgntrSize = 0
		fcbsSize := sc.fcbsSize
		for i := 0; i < fcbsSize; i++ {
			e.addPulse(sc, i, dAbs[:], dSign[:], 1, i, lag, pitchSharp)
		}
		sc.swapRW()
		if sc.fcbCandidatesSize > 0 {
			bestIdx := 0
			maxWnrg := sc.fcbCandidates[0].wnrg
			for i := 1; i < sc.fcbCandidatesSize; i++ {
				if sc.fcbCandidates[i].wnrg > maxWnrg {
					maxWnrg = sc.fcbCandidates[i].wnrg
					bestIdx = i
				}
			}
			e.checkIfBetterDeldec(sc, &sc.fcbCandidates[bestIdx], &bestFcb[celpIdxMain], &bestState[celpIdxMain], &nrgThr[celpIdxMain], wnrgPerPulse[celpIdxMain])
		}
	}

	for r := celpIdxFec; r <= celpIdxMain; r++ {
		bf := &bestFcb[r]
		bs := &bestState[r]
		np := min(int(bf.nPulses), celpMaxPulsesPerSf-1)
		for i := 0; i < np; i++ {
			if bs.pulseSigns[i] > 0.0 {
				pulses[r][i] = 1 + int16(bs.pulsePositions[i])
			} else {
				pulses[r][i] = -(1 + int16(bs.pulsePositions[i]))
			}
		}
		if bf.signNew > 0.0 {
			pulses[r][np] = 1 + int16(bf.posNew)
		} else {
			pulses[r][np] = -(1 + int16(bf.posNew))
		}
		if bf.wnrg > 0.0 {
			wnrg[r] = bf.wnrg
			pn := bf.posNew
			gainFromSearch[r] = bs.num[pn] / bs.den[pn]
			fcbWnrg[r] = bs.den[pn]
			nPulses[r] = int16(np) + 1
		} else {
			wnrg[r] = 0.0
			gainFromSearch[r] = 0.0
			fcbWnrg[r] = 0.0
			nPulses[r] = 0
		}
	}
}

func smplWnrg2(c, x []float32) float32 {
	return float32(x[0]*(float32(c[0]*x[0])+float32(c[1]*x[1]))) + float32(x[1]*(float32(c[2]*x[0])+float32(c[3]*x[1])))
}

func smplWnrg3(c, x []float32) float32 {
	r0 := float32(x[0] * (float32(c[0]*x[0]) + float32(c[1]*x[1]) + float32(c[2]*x[2])))
	r1 := float32(x[1] * (float32(c[3]*x[0]) + float32(c[4]*x[1]) + float32(c[5]*x[2])))
	r2 := float32(x[2] * (float32(c[6]*x[0]) + float32(c[7]*x[1]) + float32(c[8]*x[2])))
	return r0 + r1 + r2
}

func celpQuantGainUv(gainFromSearch float32) int16 {
	db := float32(20.0 * log10f(gainFromSearch+1.0e-16))
	db = fminf(fmaxf(db, celpUvGainMinDb), celpUvGainMaxDb)
	return int16(roundF32ToI32((db - celpUvGainMinDb) / celpUvGainStepDb))
}

func celpFcbSynthesize(fcbSubfrlen int, pulses []int16, nPulses int, fcb []float32) {
	for i := 0; i < fcbSubfrlen; i++ {
		fcb[i] = 0.0
	}
	for n := 0; n < nPulses && n < len(pulses); n++ {
		sign := 1 + 2*(int32(pulses[n])>>15)
		pos := int32(pulses[n])*sign - 1
		if pos >= 0 && int(pos) < fcbSubfrlen {
			fcb[pos] += float32(sign)
		}
	}
}

func (e *celpEncoder) calcAcbGain(lResp int, acbBasis, dLpc []float32, acbg *celpAcbgParams, dLtp []float32) int32 {
	tbl := loadCelpTables()
	L := e.fcbSubfrlen
	cOff := celpMaxSfLen - lResp + 1
	tmp := make([]float32, L)
	for m := 0; m < smplAcbgM; m++ {
		smplMultSymtoepl2(e.phiFlip[cOff:], lResp, acbBasis[m*L:], tmp, L)
		copy(acbg.acbBasisPhi[m*L:m*L+L], tmp)
		for i := 0; i < smplAcbgM; i++ {
			acbg.phiAcb[m*smplAcbgM+i] = celpDotProd(acbBasis[i*L:], acbg.acbBasisPhi[m*L:], L)
		}
		acbg.dAcbLpc[m] = celpDotProd(acbBasis[m*L:], dLpc, L)
	}

	bestRd := float32(1e30)
	var bestIdx int32
	transition := int32(0)
	if e.prevAcbIdx[celpIdxMain] != -1 {
		transition = e.prevAcbIdx[celpIdxMain] + 1
	}
	invFull := tbl.acbgInvProbHr[:]
	if e.lowRate {
		invFull = tbl.acbgInvProbLr[:]
	}
	transition = min(max(transition, 0), smplAcbgN)
	inv := invFull[int(transition)*smplAcbgN:]
	cb := celpAcbCodebook(e.lowRate)
	sc := float32(1.0) / float32(int32(1)<<14)
	var g [smplAcbgM]float32
	for n := 0; n < smplAcbgN; n++ {
		for m := 0; m < smplAcbgM; m++ {
			g[m] = float32(cb[n*smplAcbgM+m]) * sc
		}
		lin := float32(2.0 * (float32(acbg.dAcbLpc[0]*g[0]) + float32(acbg.dAcbLpc[1]*g[1])))
		werrOut := float32(acbg.werrIn+smplWnrg2(acbg.phiAcb[:], g[:])) - lin
		rd := werrOut * inv[n]
		if rd < bestRd {
			bestRd = rd
			bestIdx = int32(n)
		}
	}
	g0 := float32(-cb[int(bestIdx)*smplAcbgM]) * sc
	for i := 0; i < L; i++ {
		dLtp[i] = dLpc[i] + float32(g0*acbg.acbBasisPhi[i])
	}
	g1 := float32(-cb[int(bestIdx)*smplAcbgM+1]) * sc
	for i := 0; i < L; i++ {
		dLtp[i] = dLtp[i] + float32(g1*acbg.acbBasisPhi[L+i])
	}
	return bestIdx
}

func (e *celpEncoder) calcGainsV(fcbWnrg, gainFromSearch float32, excFcb, dLpc []float32, acbg *celpAcbgParams, rateIdx int, acbIdx, fcbIdx *[celpMaxRates]int16) float32 {
	tbl := loadCelpTables()
	L := e.fcbSubfrlen
	fcbgain := fmaxf(gainFromSearch, 0.0)
	db := float32(20.0 * log10f(fcbgain+1.0e-16))
	db = fminf(fmaxf(db, celpVGainMinDb), celpVGainMaxDb)
	maxGainIdx := roundF32ToI32((celpVGainMaxDb - celpVGainMinDb) / celpVGainStepDb)

	var bestAcbgIdx, bestFcbgIdx int32
	var acbFcb [smplAcbgM]float32
	for i := 0; i < smplAcbgM; i++ {
		acbFcb[i] = celpDotProd(acbg.acbBasisPhi[i*L:], excFcb, L)
	}
	const stride = smplAcbgM + 1
	var phiAll [stride * stride]float32
	for i := 0; i < smplAcbgM; i++ {
		for j := 0; j < smplAcbgM; j++ {
			phiAll[i*stride+j] = acbg.phiAcb[i*smplAcbgM+j]
		}
	}
	for i := 0; i < smplAcbgM; i++ {
		phiAll[i*stride+smplAcbgM] = acbFcb[i]
		phiAll[smplAcbgM*stride+i] = acbFcb[i]
	}
	phiAll[smplAcbgM*stride+smplAcbgM] = fcbWnrg

	var dall [smplAcbgM + 1]float32
	copy(dall[:smplAcbgM], acbg.dAcbLpc[:])
	dall[smplAcbgM] = celpDotProd(dLpc, excFcb, L)

	var gainIdxs [celpNGainSteps]int32
	var fcbgains, fcbgInvProb [celpNGainSteps]float32
	first := max(f64ToI32Sat(math.Floor(float64((db-celpVGainMinDb)/celpVGainStepDb)))-(celpNGainSteps-1)/2, 0)
	first = min(first, maxGainIdx-1)
	offset := f64ToI32Sat(math.Floor(float64((celpVGainMinDb - celpVGainMaxDb) / celpVGainStepDb)))
	for i := 0; i < celpNGainSteps; i++ {
		gi := min(max(first+int32(i), 0), celpFcbgVN-1)
		gainIdxs[i] = first + int32(i)
		fcbgains[i] = tbl.fcbgainsV[gi]
		if e.prevFcbIdx[rateIdx] == -1 {
			fcbgInvProb[i] = tbl.fcbgVInvProb[gi]
		} else {
			cmfIdx := e.prevFcbIdx[rateIdx] - gainIdxs[i] - offset
			cmfIdx = min(max(cmfIdx, 0), celpFcbgVDeltaN-1)
			fcbgInvProb[i] = tbl.fcbgVDeltaInvProb[cmfIdx]
		}
	}

	bestRd := float32(1e30)
	transition := int32(0)
	if e.prevAcbIdx[rateIdx] != -1 {
		transition = e.prevAcbIdx[rateIdx] + 1
	}
	transition = min(max(transition, 0), smplAcbgN)
	cb := celpAcbCodebook(e.lowRate)
	invFull := tbl.acbgInvProbHr[:]
	if e.lowRate {
		invFull = tbl.acbgInvProbLr[:]
	}
	inv := invFull[int(transition)*smplAcbgN:]
	sc := float32(1.0) / float32(int32(1)<<14)
	for n := 0; n < smplAcbgN; n++ {
		var gains [smplAcbgM + 1]float32
		for m := 0; m < smplAcbgM; m++ {
			gains[m] = float32(cb[n*smplAcbgM+m]) * sc
		}
		for i := 0; i < celpNGainSteps; i++ {
			gains[smplAcbgM] = fcbgains[i]
			lin := float32(2.0 * (float32(dall[0]*gains[0]) + float32(dall[1]*gains[1]) + float32(dall[2]*gains[2])))
			werrOut := float32(acbg.werrIn+smplWnrg3(phiAll[:], gains[:])) - lin
			rd := float32(werrOut*fcbgInvProb[i]) * inv[n]
			if rd < bestRd {
				bestRd = rd
				bestAcbgIdx = int32(n)
				bestFcbgIdx = gainIdxs[i]
			}
		}
	}
	acbIdx[rateIdx] = int16(bestAcbgIdx)
	fcbIdx[rateIdx] = int16(min(max(bestFcbgIdx, 0), maxGainIdx))
	return tbl.fcbgainsV[min(int(fcbIdx[rateIdx]), celpFcbgVN-1)]
}

func (e *celpEncoder) encodeSubframe(resLpc []float32, predcoef *[17]float32, percWghtResp []float32, lags []float32, subfrImportance [celpMaxRates]float32, fcbPulsesMax [celpMaxRates]int16, surv []int16) celpSubframeOut {
	lResp := e.percRespLen
	L := e.fcbSubfrlen
	voiced := len(lags) > 1 && lags[1] > 0.0

	smplFiltAr16(percWghtResp, lResp, predcoef[:], celpLpcOrder, e.impLpcBuf)
	imp := e.impLpcBuf[celpLpcOrder : celpLpcOrder+lResp]
	for i := 0; i < lResp; i++ {
		imp[i] *= e.hanningWin[i]
	}

	var impLpcRev [2*celpMaxLResp - 1]float32
	revBase := celpMaxLResp - 1
	for i := 0; i < lResp; i++ {
		impLpcRev[revBase+i] = imp[lResp-i-1]
	}
	for i := 0; i < lResp-1; i++ {
		impLpcRev[revBase-(lResp-1)+i] = 0.0
	}
	{
		var phi [celpMaxSfLen]float32
		e.percFiltMa(impLpcRev[:], revBase, lResp, imp, lResp, phi[:])
		celpReverse(phi[:], lResp)
		for i := lResp; i < L; i++ {
			phi[i] = 0.0
		}
		copy(e.phi, phi[:])
	}
	for i := range e.phiFlip {
		e.phiFlip[i] = 0.0
	}
	e.phiFlip[celpMaxSfLen] = e.phi[0]
	for i := 0; i < lResp+1; i++ {
		e.phiFlip[celpMaxSfLen-i] = e.phi[i]
		e.phiFlip[celpMaxSfLen+i] = e.phi[i]
	}

	resLpcPad := make([]float32, L+lResp+1)
	copy(resLpcPad[:L], resLpc[:L])
	var dLpc [celpMaxSfLen]float32
	cOff := celpMaxSfLen - lResp + 1
	smplMultSymtoepl2(e.phiFlip[cOff:], lResp, resLpcPad, dLpc[:], L)

	acbg := celpAcbgParams{acbBasisPhi: make([]float32, smplAcbgM*L)}
	var zirLpc [celpMaxSfLen]float32

	if !e.ignoreZir {
		var zirTmp [celpMaxSfLen + celpMaxLResp - 1]float32
		zt := celpMaxLResp - 1
		var htZir [2*celpMaxLResp - 1]float32
		ht := celpMaxLResp - 1
		stateLen := max(celpLpcOrder, lResp-1)
		for i := 0; i < stateLen; i++ {
			zirTmp[zt-stateLen+i] = e.stateWghtBuf[celpLpcOrder+(L-stateLen)+i]
		}
		for nn := 0; nn < lResp; nn++ {
			res := zirTmp[zt+nn]
			for i := 0; i < 16; i++ {
				res = res - float32(predcoef[16-i]*zirTmp[zt+nn-16+i])
			}
			zirTmp[zt+nn] = res
		}
		e.percFiltMa(zirTmp[:], zt, lResp, percWghtResp, lResp, zirLpc[:])
		for i := 0; i < lResp; i++ {
			zirTmp[zt+i] = zirLpc[lResp-i-1]
		}
		for i := 0; i < lResp-1; i++ {
			zirTmp[zt-(lResp-1)+i] = 0.0
		}
		e.percFiltMa(zirTmp[:], zt, lResp, imp, lResp, htZir[ht:])
		celpReverse(htZir[ht:], lResp)
		if voiced {
			acbg.werrIn = celpDotProd(dLpc[:], resLpc, L) + float32(2.0*celpDotProd(htZir[ht:], resLpc, lResp)) + celpNrg(zirLpc[:], lResp)
		}
		for i := 0; i < lResp; i++ {
			dLpc[i] += htZir[ht+i]
		}
	} else if voiced {
		acbg.werrIn = celpDotProd(dLpc[:], resLpc, L)
	}

	var acbBasis [celpMaxSfLen * smplAcbgM]float32
	var acb, dLtp [celpMaxSfLen]float32
	acbIdx := [celpMaxRates]int16{-1, -1}

	if voiced {
		smplSynLtpBasis(lags, L/celpLagSubfrlen, e.acbState, e.acbStateLen, acbBasis[:])
		idx := e.calcAcbGain(lResp, acbBasis[:], dLpc[:], &acbg, dLtp[:])
		acbIdx[celpIdxMain] = int16(idx)
		var g [smplAcbgM]float32
		celpAcbDequant(e.lowRate, int32(acbIdx[celpIdxMain]), &g)
		celpAcbSynthesize(L, acbBasis[:], &g, acb[:])
		acbIdx[celpIdxFec] = acbIdx[celpIdxMain]
	}

	var wtgtTmp [celpMaxSfLen + 2*celpMaxLResp - 1]float32
	wt := celpMaxLResp - 1
	var wtgt [celpMaxSfLen + celpMaxLResp]float32
	copy(wtgtTmp[wt:wt+L], resLpc[:L])
	if voiced {
		for i := 0; i < L; i++ {
			wtgtTmp[wt+i] = wtgtTmp[wt+i] + float32(-celpRateAcbScale*acb[i])
		}
	}
	for i := 0; i < lResp; i++ {
		wtgtTmp[wt+L+i] = 0.0
	}
	for i := 0; i < lResp-1; i++ {
		wtgtTmp[wt-(lResp-1)+i] = 0.0
	}
	e.percFiltMa(wtgtTmp[:], wt, L+lResp, imp, lResp, wtgt[:])
	for i := 0; i < lResp; i++ {
		wtgt[i] += zirLpc[i]
	}
	nrgWtgt := celpNrg(wtgt[:], L+lResp)
	var wnrgPerPulse [celpMaxRates]float32
	for r := 0; r < celpMaxRates; r++ {
		wnrgPerPulse[r] = nrgWtgt / (subfrImportance[r] + 1.0e-3)
	}
	lagIx := L/celpLagSubfrlen - 1
	var iLag int32
	if lagIx >= 0 && lagIx < len(lags) {
		iLag = f64ToI32Sat(float64(lags[lagIx]))
	}

	var out celpSubframeOut
	var gainFromSearch, fcbWnrg, wnrg [celpMaxRates]float32

	if fcbPulsesMax[celpIdxMain] > 0 {
		target := dLpc[:]
		if voiced {
			target = dLtp[:]
		}
		useGreedy := false
		if fcbPulsesMax[celpIdxMain]-1 > 0 && !e.lowRate {
			si := int(fcbPulsesMax[celpIdxMain] - 2)
			useGreedy = si < len(surv) && surv[si] == 1
		}
		if useGreedy {
			e.fcbSearchGreedy(target, &wnrgPerPulse, &fcbPulsesMax, &out.pulses, &out.nPulses, &wnrg, &gainFromSearch, &fcbWnrg)
		} else {
			var ps float32
			if e.lowRate {
				ps = celpPitchSharpeningCoe
			}
			e.fcbSearchDeldec(e.search, target, ps, iLag, &wnrgPerPulse, &fcbPulsesMax, surv, &out.pulses, &out.nPulses, &wnrg, &gainFromSearch, &fcbWnrg)
		}
	}

	gainIdx := [celpMaxRates]int16{-1, -1}
	var fcbgain float32
	var excFcb, excFcbRaw [celpMaxSfLen]float32
	tbl := loadCelpTables()
	for r := 0; r < celpMaxRates; r++ {
		celpFcbSynthesize(L, out.pulses[r][:], int(out.nPulses[r]), excFcbRaw[:])
		copy(excFcb[:L], excFcbRaw[:L])
		if out.nPulses[r] > 0 {
			if voiced {
				if e.lowRate {
					celpPitchSharp(excFcb[:], int(iLag), L)
				}
				fcbgain = e.calcGainsV(fcbWnrg[r], gainFromSearch[r], excFcb[:], dLpc[:], &acbg, r, &acbIdx, &gainIdx)
			} else {
				gainIdx[r] = celpQuantGainUv(gainFromSearch[r])
				fcbgain = tbl.fcbgainsUv[min(max(int(gainIdx[r]), 0), celpUvGainIdxLen)]
			}
			for i := 0; i < L; i++ {
				excFcb[i] *= fcbgain
			}
		}
	}

	excLpc := make([]float32, L)
	copy(excLpc, excFcb[:L])
	if voiced {
		var g [smplAcbgM]float32
		celpAcbDequant(e.lowRate, int32(acbIdx[celpIdxMain]), &g)
		celpAcbSynthesize(L, acbBasis[:], &g, acb[:])
		for i := 0; i < L; i++ {
			excLpc[i] += acb[i]
		}
	}

	copy(e.acbState[0:e.acbStateLen-2*L], e.acbState[L:e.acbStateLen-L])
	writeOff := e.acbStateLen - 2*L
	copy(e.acbState[writeOff:writeOff+L], excLpc[:L])

	if !e.ignoreZir {
		var lpcResErr [celpMaxSfLen]float32
		for i := 0; i < L; i++ {
			lpcResErr[i] = resLpc[i] - excLpc[i]
		}
		copy(e.stateWghtBuf[:celpLpcOrder], e.stateErrLpcSyn[:])
		smplFiltAr16(lpcResErr[:], L, predcoef[:], celpLpcOrder, e.stateWghtBuf)
		for i := 0; i < celpLpcOrder; i++ {
			e.stateErrLpcSyn[i] = e.stateWghtBuf[celpLpcOrder+(L-celpLpcOrder)+i]
		}
	}

	e.subfrCnt++
	if e.subfrCnt == e.subfrPerPacket {
		for r := 0; r < celpMaxRates; r++ {
			e.prevAcbIdx[r] = -1
			e.prevFcbIdx[r] = -1
		}
		e.subfrCnt = 0
	} else {
		for r := 0; r < celpMaxRates; r++ {
			if voiced {
				e.prevAcbIdx[r] = int32(acbIdx[r])
				e.prevFcbIdx[r] = int32(gainIdx[r])
			} else {
				e.prevAcbIdx[r] = -1
				e.prevFcbIdx[r] = -1
			}
		}
	}
	e.fcbgain = fcbgain

	out.acbIdx = acbIdx
	out.gainIdx = gainIdx
	out.excLpc = excLpc
	return out
}

func smplDistributeFcbSurv(numsurv []int16, maxPulses, totSurv int32) {
	if maxPulses <= 1 {
		if len(numsurv) > 0 {
			numsurv[0] = 1
		}
		return
	}
	maxPulses = min(maxPulses, int32(len(numsurv)))
	for i := int32(0); i < maxPulses; i++ {
		numsurv[i] = 1
	}
	sumSurv := maxPulses
	extraSurv := totSurv - maxPulses
	extra := min(extraSurv/(maxPulses-1), celpFcbSrvMax-1)
	for i := int32(0); i < maxPulses-1; i++ {
		numsurv[i] += int16(extra)
	}
	sumSurv += extra * (maxPulses - 1)
	ix := maxPulses - 2
	for sumSurv < totSurv {
		if int32(numsurv[ix]) < celpFcbSrvMax {
			numsurv[ix]++
			sumSurv++
		}
		ix--
		if ix < 0 {
			break
		}
	}
}
