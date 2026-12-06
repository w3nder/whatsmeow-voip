package mlow

import (
	"math"
	"sync"
)

const (
	cdLpcOrder           = 16
	cdSubfrLen           = 80
	cdMaxSfLen           = 160
	cdNumSubfr           = 4
	cdFrameLen           = 320
	cdLagSubfrLen        = 40
	cdLtpInterpolDelay   = 8
	cdMaxPitchLag        = 320
	cdAcbgM              = 2
	cdPitchSharpeningCoe = float32(0.9881)
	cdFcbgVN             = 34
	cdUvGainIdxLen       = 90
	cdVGainMinDb         = float32(-100.0)
	cdVGainStepDb        = float32(3.0)
	cdUvGainMinDb        = float32(-90.0)
	cdUvGainStepDb       = float32(1.0)
)

var smplCbAcbgainsHrQ14 = [smplAcbgN * smplAcbgM]int16{
	16039, 91,
	0, 0,
	4310, 4930,
	-1431, 2862,
	2893, 0,
	8009, 4075,
	2754, 4223,
	8367, 354,
	4640, 1254,
	-176, 2734,
	-1222, 5017,
	-476, 1506,
	11351, 567,
	1243, 0,
	10601, 22,
	14088, 108,
}

var (
	smplDecAcbHighBoost = [2]float32{0.35, 0.18}
	smplLsfInterpol4    = [2][4]float32{{0.55, 0.88, 1.0, 1.0}, {0.3, 0.65, 0.95, 1.0}}
	smplLrVoicedTilt    = [2]float32{0.84, 0.16}
	smplLsfInterpol2    = [2][2]float32{{0.75, 1.0}, {0.4, 0.95}}
	smplInterpolKernel  = [2 * cdLtpInterpolDelay]float32{
		-6.3925986e-6, 0.00011064114, -0.0009153038, 0.00484772, -0.018698348, 0.05759091, -0.15997477, 0.6170455,
		0.61704546, -0.15997475, 0.057590906, -0.018698348, 0.00484772, -0.0009153038, 0.000110641144, -6.392598e-6,
	}
)

type fcbGainTables struct {
	uv [cdUvGainIdxLen + 1]float32
	v  [cdFcbgVN]float32
}

var fcbGains = sync.OnceValue(func() *fcbGainTables {
	var t fcbGainTables
	for ix := 0; ix <= cdUvGainIdxLen; ix++ {
		t.uv[ix] = powf(10.0, float32(0.05*(float32(float32(ix)*cdUvGainStepDb)+cdUvGainMinDb)))
	}
	for ix := 0; ix < cdFcbgVN; ix++ {
		t.v[ix] = powf(10.0, float32(0.05*(float32(float32(ix)*cdVGainStepDb)+cdVGainMinDb)))
	}
	return &t
})

func cdDotProd(a, b []float32, l int) float32 {
	var r float32
	for i := 0; i < l; i++ {
		r = r + float32(a[i]*b[i])
	}
	return r
}

func cdNlsf2a(nlsf []float32) [cdLpcOrder + 1]float32 {
	const order = cdLpcOrder
	const half = order / 2
	cosv := make([]float64, len(nlsf))
	for i, x := range nlsf {
		cosv[i] = crCos(float64(x))
	}
	var p, q [cdLpcOrder/2 + 1]float64
	smplNlsfPoly(p[:], cosv, half, 0)
	smplNlsfPoly(q[:], cosv, half, 1)
	var a [cdLpcOrder + 1]float32
	a[0] = 1.0
	for k := 0; k < half; k++ {
		pt := p[k+1] + p[k]
		qt := q[k+1] - q[k]
		a[k+1] = float32(0.5 * (pt + qt))
		a[order-k] = float32(0.5 * (pt - qt))
	}
	return a
}

func cdLpcInterpol(lsf []float32, prevLsf *[cdLpcOrder]float32, interpol []float32, aOut *[cdNumSubfr][cdLpcOrder + 1]float32, lsfsOut *[cdNumSubfr][cdLpcOrder]float32) {
	if prevLsf[cdLpcOrder-1] == 0.0 {
		copy(prevLsf[:], lsf[:cdLpcOrder])
	}
	var ilsf [cdLpcOrder]float32
	prevFactor := float32(-1.0)
	for j := range interpol {
		if interpol[j] == prevFactor {
			aOut[j] = aOut[j-1]
		} else {
			if interpol[j] == 1.0 {
				copy(ilsf[:], lsf[:cdLpcOrder])
			} else {
				w := interpol[j]
				for k := 0; k < cdLpcOrder; k++ {
					ilsf[k] = float32(prevLsf[k]*(1.0-w)) + float32(lsf[k]*w)
				}
			}
			aOut[j] = cdNlsf2a(ilsf[:])
		}
		prevFactor = interpol[j]
		lsfsOut[j] = ilsf
	}
	*prevLsf = ilsf
}

func cdAcbDequant(lowRate bool, acbIdx int32, acbG *[cdAcbgM]float32) {
	cb := smplCbAcbgainsHrQ14[:]
	if lowRate {
		cb = smplCbAcbgainsLrQ14[:]
	}
	const sc = float32(1.0) / float32(1<<14)
	for m := 0; m < cdAcbgM; m++ {
		i := int(acbIdx)*cdAcbgM + m
		if acbIdx < 0 || i >= len(cb) {
			acbG[m] = 0
			continue
		}
		acbG[m] = float32(float32(cb[i]) * sc)
	}
}

func cdAcbSynthesize(fcbSubfrlen int, acbBasis []float32, acbGIn *[cdAcbgM]float32, highBoost float32, acb []float32) {
	acbG := *acbGIn
	if highBoost != 0.0 {
		f0 := acbG[0] + float32(2.0*acbG[1])
		f1 := acbG[0] - acbG[1]
		absF2new := fminf(absF32(f1)+highBoost, absF32(f0))
		f1 = float32(f1 * (absF2new / (absF32(f1) + 1e-12)))
		acbG[0] = (f0 + float32(2.0*f1)) / 3.0
		acbG[1] = (f0 - f1) / 3.0
	}
	for i := 0; i < fcbSubfrlen; i++ {
		acb[i] = float32(acbG[0] * acbBasis[i])
	}
	for i := 0; i < fcbSubfrlen; i++ {
		acb[i] = acb[i] + float32(acbG[1]*acbBasis[fcbSubfrlen+i])
	}
}

func cdPitchSharp(x []float32, lag int32, l int) {
	if lag < 0 {
		return
	}
	for i := int(lag); i < l; i++ {
		x[i] = x[i] + float32(x[i-int(lag)]*cdPitchSharpeningCoe)
	}
}

func cdSafeLag(lag float32) float32 {
	if !(lag >= 0) {
		return 0
	}
	if lag > cdMaxPitchLag {
		return cdMaxPitchLag
	}
	return lag
}

func cdSynLtpBasis(lags []float32, nLags int, state []float32, stateLen int, acbBasis []float32) {
	p := stateLen - nLags*cdLagSubfrLen
	for subfr := 0; subfr < nLags; subfr++ {
		lag := cdSafeLag(lags[subfr])
		iLag := f64ToI32Sat(math.Floor(float64(lag)))
		if float32(iLag) == lag {
			il := int(iLag)
			for i := 0; i < cdLagSubfrLen; i++ {
				state[p+i] = state[p+i-il]
			}
			for i := 0; i < cdLagSubfrLen; i++ {
				acbBasis[subfr*cdLagSubfrLen+i] = state[p+i]
			}
			for i := 0; i < cdLagSubfrLen; i++ {
				a := state[p+i-il-1]
				b := state[p+i-il+1]
				acbBasis[(nLags+subfr)*cdLagSubfrLen+i] = a + b
			}
		} else {
			il := int(iLag)
			baseFirst := p + (-1 - il - cdLtpInterpolDelay)
			first := cdDotProd(state[baseFirst:], smplInterpolKernel[:], 2*cdLtpInterpolDelay)
			srcBase := p + (-il - cdLtpInterpolDelay)
			for nn := 0; nn < cdLagSubfrLen; nn++ {
				var ret float32
				for i := 0; i < 8; i++ {
					s0 := state[srcBase+nn+i]
					s1 := state[srcBase+nn+15-i]
					ret = ret + float32((s0+s1)*smplInterpolKernel[i])
				}
				state[p+nn] = ret
			}
			baseLast := p + (cdLagSubfrLen - il - cdLtpInterpolDelay)
			last := cdDotProd(state[baseLast:], smplInterpolKernel[:], 2*cdLtpInterpolDelay)
			for i := 0; i < cdLagSubfrLen; i++ {
				acbBasis[subfr*cdLagSubfrLen+i] = state[p+i]
			}
			b1 := (nLags + subfr) * cdLagSubfrLen
			acbBasis[b1] = first + state[p+1]
			for i := 0; i < cdLagSubfrLen-2; i++ {
				acbBasis[b1+1+i] = state[p+i] + state[p+i+2]
			}
			iLast := cdLagSubfrLen - 1
			acbBasis[b1+iLast] = state[p+iLast-1] + last
		}
		p += cdLagSubfrLen
	}
}

func cdCelpDecode(acbState []float32, acbStateLen int, voiced bool, acbGainIdx int32, lags []float32, numLags, subfrlen int, lowRate bool, normalizedBitrate float32, lpcRes, acbBasis, acb []float32) {
	history := acbStateLen - 2*cdSubfrLen
	if voiced {
		highBoost := smplDecAcbHighBoost[0] + float32((smplDecAcbHighBoost[1]-smplDecAcbHighBoost[0])*normalizedBitrate)
		iLag := f64ToI32Sat(float64(lags[numLags-1]))
		if lowRate {
			cdPitchSharp(lpcRes, iLag, subfrlen)
		}
		basis := acbBasis[:subfrlen*cdAcbgM]
		acbv := acb[:subfrlen]
		clear(basis)
		clear(acbv)
		cdSynLtpBasis(lags, numLags, acbState, history+subfrlen, basis)
		var acbGain [cdAcbgM]float32
		cdAcbDequant(lowRate, acbGainIdx, &acbGain)
		cdAcbSynthesize(subfrlen, basis, &acbGain, highBoost, acbv)
		for i := 0; i < subfrlen; i++ {
			lpcRes[i] += acbv[i]
		}
	}
	copy(acbState[0:history-subfrlen], acbState[subfrlen:history])
	copy(acbState[history-subfrlen:history], lpcRes[:subfrlen])
}

func cdFiltAr16(x []float32, a *[cdLpcOrder + 1]float32, ybuf []float32, base, n int) {
	for nn := 0; nn < n; nn++ {
		res := x[nn]
		for i := 0; i < cdLpcOrder; i++ {
			res = res - float32(a[cdLpcOrder-i]*ybuf[base+nn-cdLpcOrder+i])
		}
		ybuf[base+nn] = res
	}
}

type celpDecParams struct {
	voiced       bool
	sfPulses     [cdNumSubfr]int32
	fcbgIdx      [cdNumSubfr]int32
	nrgresDbqQ14 [cdNumSubfr]int32
	acbgIdx      [cdNumSubfr]int32
	blockLags    [2 * cdNumSubfr]float32
	totalPulses  int32
}

type celpDecState struct {
	noise       noiseGenerator
	acbState    []float32
	acbStateLen int
	lpcSynthMem [cdLpcOrder]float32
	lsfPrev     [cdLpcOrder]float32
	prevNrgres  float32
	lrTilt      float32
	hp          *hpPostfilterState
	excTrace    *[]float32
}

func newCelpDecState() *celpDecState {
	n := 2*cdSubfrLen + 2*cdMaxPitchLag + cdLtpInterpolDelay
	return &celpDecState{
		acbState:    make([]float32, n),
		acbStateLen: n,
		hp:          newHpPostfilterState(),
	}
}

func (s *celpDecState) copyFrom(src *celpDecState) {
	s.noise = src.noise
	s.acbState = append(s.acbState[:0], src.acbState...)
	s.acbStateLen = src.acbStateLen
	s.lpcSynthMem = src.lpcSynthMem
	s.lsfPrev = src.lsfPrev
	s.prevNrgres = src.prevNrgres
	s.lrTilt = src.lrTilt
	if s.hp == nil {
		s.hp = newHpPostfilterState()
	}
	s.hp.copyStateFrom(src.hp)
}

func (s *celpDecState) synthFrame(nlsf []float32, lsfInterpolIdx int, pulses []int32, params *celpDecParams, lowRate bool, frameLength16 int32, subframes int, out []float32) {
	if subframes == 2 {
		s.synthFrameN(2, nlsf, lsfInterpolIdx, pulses, params, lowRate, frameLength16, out)
		return
	}
	s.synthFrameN(4, nlsf, lsfInterpolIdx, pulses, params, lowRate, frameLength16, out)
}

func (s *celpDecState) synthFrameN(subframes int, nlsf []float32, lsfInterpolIdx int, pulses []int32, params *celpDecParams, lowRate bool, frameLength16 int32, out []float32) {
	gains := fcbGains()
	subfrLen := cdFrameLen / subframes
	var a [cdNumSubfr][cdLpcOrder + 1]float32
	var lsfs [cdNumSubfr][cdLpcOrder]float32
	ii := min(max(lsfInterpolIdx, 0), 1)
	var interpol []float32
	if subframes == 2 {
		interpol = smplLsfInterpol2[ii][:]
	} else {
		interpol = smplLsfInterpol4[ii][:]
	}
	var nlsfBuf [cdLpcOrder]float32
	copy(nlsfBuf[:], nlsf)
	cdLpcInterpol(nlsfBuf[:], &s.lsfPrev, interpol, &a, &lsfs)

	normalizedBitrate := smplGetNormalizedBitrate(params.totalPulses, frameLength16)

	var lpcRes [cdFrameLen]float32
	gainTab := gains.uv[:]
	if params.voiced {
		gainTab = gains.v[:]
	}
	for pos := 0; pos < cdFrameLen && pos < len(pulses); pos++ {
		if pulses[pos] != 0 {
			sf := pos / subfrLen
			gi := params.fcbgIdx[sf]
			var g float32
			if gi >= 0 && int(gi) < len(gainTab) {
				g = gainTab[gi]
			}
			lpcRes[pos] = float32(float32(pulses[pos]) * g)
		}
	}

	lagsPerSubfr := subfrLen / cdLagSubfrLen
	var ybuf [cdLpcOrder + cdFrameLen]float32
	copy(ybuf[:cdLpcOrder], s.lpcSynthMem[:])
	var acbBasis [cdMaxSfLen * cdAcbgM]float32
	var acb [cdMaxSfLen]float32
	for sf := 0; sf < subframes; sf++ {
		base := sf * subfrLen
		first := base / cdLagSubfrLen
		cdCelpDecode(s.acbState, s.acbStateLen, params.voiced, params.acbgIdx[sf], params.blockLags[first:first+lagsPerSubfr], lagsPerSubfr, subfrLen, lowRate, normalizedBitrate, lpcRes[base:base+subfrLen], acbBasis[:], acb[:])

		if s.excTrace != nil {
			*s.excTrace = append(*s.excTrace, lpcRes[base:base+subfrLen]...)
		}

		nrgres := smplDecodeResnrg(params.nrgresDbqQ14[sf], int32(subfrLen))
		if !params.voiced {
			s.prevNrgres = nrgres
		}

		var noise [cdMaxSfLen]float32
		smplCelpGenNoise(&s.noise, lpcRes[base:base+subfrLen], subfrLen, params.voiced, params.sfPulses[sf], nrgres, params.fcbgIdx[sf], lsfs[sf][:], normalizedBitrate, gains.uv[:], noise[:])
		for i := 0; i < subfrLen; i++ {
			lpcRes[base+i] += noise[i]
		}
		if lowRate && params.voiced {
			for i := base; i < base+subfrLen; i++ {
				x := lpcRes[i]
				lpcRes[i] = float32(smplLrVoicedTilt[0]*x) + float32(smplLrVoicedTilt[1]*s.lrTilt)
				s.lrTilt = x
			}
		} else {
			s.lrTilt = lpcRes[base+subfrLen-1]
		}

		cdFiltAr16(lpcRes[base:base+subfrLen], &a[sf], ybuf[:], cdLpcOrder+base, subfrLen)
	}
	copy(out[:cdFrameLen], ybuf[cdLpcOrder:])
	copy(s.lpcSynthMem[:], ybuf[cdLpcOrder+cdFrameLen-cdLpcOrder:])

	var lag float32
	if params.voiced {
		var sl, sll float32
		for _, l := range params.blockLags {
			sl += l
			sll = sll + float32(l*l)
		}
		if sl > 0.0 {
			lag = sll / sl
		}
	}
	var hpOut [cdFrameLen]float32
	smplHpPostfilter(s.hp, out[:cdFrameLen], cdFrameLen, lag, hpOut[:])
	copy(out[:cdFrameLen], hpOut[:])
}
