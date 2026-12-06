package mlow

import "sync"

const (
	harmFrameLen           = 320
	harmMaxFramesPerPacket = 6
	harmMinPitchLag        = 32
	harmMaxPitchLag        = 320
	harmMaxpitchLen        = 320
	harmFbDelay            = 8
	harmLagSubfrLen        = 40
	harmDelay              = harmLagSubfrLen
	harmTotPostfiltDelay   = harmFbDelay + harmDelay
	harmPitchNumSubframes  = 8
	harmCutoffHz           = float32(4000.0)
	harmNharmCutoff        = float32(6.3)
	harmReductionFac       = float32(0.0579)
	harmStateCombLen       = harmMaxpitchLen + harmFrameLen*harmMaxFramesPerPacket + harmDelay
	harmLpFiltRes          = 2500
	harmNumLpFilt          = (harmLpFiltRes / 80) - harmLpFiltRes/harmMaxPitchLag + 1
	harmKernelLen          = 2*harmFbDelay + 1
	harmDiffPrefix         = 2 * harmFbDelay
)

type harmTuning struct {
	feedback float32
	strength float32
}

var harmShippedTuning = harmTuning{feedback: 0.4, strength: 0.713}

func harmLagToFiltIx(lag int32) int {
	return int(harmLpFiltRes/max(lag+30, 80) - harmLpFiltRes/harmMaxPitchLag)
}

var harmLpFilters = sync.OnceValue(func() [][harmKernelLen]float32 {
	var filtWin [harmFbDelay]float32
	dOmega := float32(0.5*smplPiF32) / (float32(harmFbDelay) + 1.0)
	omega := dOmega
	for i := 0; i < harmFbDelay; i++ {
		filtWin[i] = cosf(omega) / (float32(i) + 1.0)
		omega += dOmega
	}
	lp := make([][harmKernelLen]float32, harmNumLpFilt)
	ixPrev := -1
	for lag := int32(harmMinPitchLag); lag <= harmMaxPitchLag; lag++ {
		ix := harmLagToFiltIx(lag)
		if ix != ixPrev {
			omega0 := float32(2.0*smplPiF32) / float32(lag)
			harmCreateLpFilter(omega0, &filtWin, &lp[ix])
			ixPrev = ix
		}
	}
	return lp
})

func harmCreateLpFilter(omega0 float32, filtWin *[harmFbDelay]float32, blp *[harmKernelLen]float32) {
	omegaC := fminf(float32(omega0*harmNharmCutoff), float32(harmCutoffHz/16000.0)*smplPiF32)
	var sumB float32
	omegaCSum := omegaC
	for i := 0; i < harmFbDelay; i++ {
		b := float32(filtWin[i] * sinf(omegaCSum))
		omegaCSum += omegaC
		blp[harmFbDelay+i+1] = b
		blp[harmFbDelay-i-1] = b
		sumB = sumB + float32(2.0*b)
	}
	blp[harmFbDelay] = omegaC
	sumB += omegaC
	sc := 1.0 / sumB
	for i := range blp {
		blp[i] *= sc
	}
}

type harmPostfilterState struct {
	state1        [2 * harmFbDelay]float32
	lpcoefs       [harmKernelLen]float32
	stateComb     []float32
	prevLag       int32
	prevDidFilter int32
}

func newHarmPostfilterState() *harmPostfilterState {
	return &harmPostfilterState{stateComb: make([]float32, harmStateCombLen)}
}

func harmDotProd(a, b []float32, l int) float32 {
	var r float32
	for i := 0; i < l; i++ {
		r = r + float32(a[i]*b[i])
	}
	return r
}

func harmNrg(x []float32, n int) float32 {
	var r float32
	for i := 0; i < n; i++ {
		r = r + float32(x[i]*x[i])
	}
	return r
}

func harmFiltMa16Sym(buf []float32, xBase, n int, coef *[harmKernelLen]float32, out []float32) {
	for nn := 0; nn < n; nn++ {
		c := xBase + nn
		res := float32(buf[c-8] * coef[8])
		for i := 0; i < 8; i++ {
			res = res + float32(coef[i]*(buf[c-i]+buf[c-16+i]))
		}
		out[nn] = res
	}
}

func harmPostfilterCore(lpcoefs *[harmKernelLen]float32, comb []float32, combX int, futureSamples, lag int32, diff []float32, diffBase int, out []float32, outOff, l int, fbStrength float32, prevDidFilter *int32, tuning harmTuning) {
	lagU := int(lag)
	var xy float32
	if lag > 0 {
		lookforward := int32(l) + lag - futureSamples
		if lookforward > 0 {
			l2 := int(max(int32(l)-lookforward, 0))
			for i := 0; i < l2; i++ {
				out[outOff+i] = comb[combX+i-lagU] + comb[combX+i+lagU]
			}
			for i := 0; i < l-l2; i++ {
				out[outOff+l2+i] = comb[combX+l2+i-lagU] + comb[combX+l2+i]
			}
		} else {
			for i := 0; i < l; i++ {
				out[outOff+i] = comb[combX+i-lagU] + comb[combX+i+lagU]
			}
		}
		xy = harmDotProd(comb[combX:], out[outOff:], l)
	}
	if lag > 0 && xy > 0.0 {
		xx := harmNrg(comb[combX:], l)
		yy := float32(0.25 * harmNrg(out[outOff:], l))
		strength := float32(0.5*xy) / fmaxf(yy, xx)
		highLagReduction := 1.0 - float32(harmReductionFac*(float32(lag-harmMinPitchLag)/float32(harmMaxPitchLag-harmMinPitchLag)))
		strength = float32(float32(strength*highLagReduction) * tuning.strength)
		half := float32(0.5 * strength)
		for i := 0; i < l; i++ {
			out[outOff+i] *= half
		}
		for i := 0; i < l; i++ {
			diff[diffBase+i] = out[outOff+i] + float32((-strength)*comb[combX+i])
		}
		kernel := &harmLpFilters()[harmLagToFiltIx(lag)]
		for k := 0; k < harmKernelLen; k++ {
			lpcoefs[k] = float32(kernel[k] * fbStrength)
		}
		coef17 := *lpcoefs
		var yh [harmLagSubfrLen]float32
		harmFiltMa16Sym(diff, diffBase, l, &coef17, yh[:])
		for i := 0; i < l; i++ {
			out[outOff+i] = yh[i] + comb[combX-harmFbDelay+i]
		}
		*prevDidFilter = 1
		return
	}
	clear(diff[diffBase : diffBase+harmLagSubfrLen])
	if *prevDidFilter != 0 {
		coef17 := *lpcoefs
		var yh [2 * harmFbDelay]float32
		harmFiltMa16Sym(diff, diffBase, 2*harmFbDelay, &coef17, yh[:])
		for i := 0; i < 2*harmFbDelay; i++ {
			out[outOff+i] = yh[i] + comb[combX-harmFbDelay+i]
		}
		for i := 2 * harmFbDelay; i < l; i++ {
			out[outOff+i] = comb[combX+harmFbDelay+i-2*harmFbDelay]
		}
	} else {
		for i := 0; i < l; i++ {
			out[outOff+i] = comb[combX-harmFbDelay+i]
		}
	}
	*prevDidFilter = 0
}

func smplHarmPostfilter(st *harmPostfilterState, x []float32, xLen int, lags []float32, nLags int, normalizedBitrate float32) {
	harmPostfilterWithTuning(st, x, xLen, lags, nLags, normalizedBitrate, harmShippedTuning)
}

func harmPostfilterWithTuning(st *harmPostfilterState, x []float32, xLen int, lags []float32, nLags int, normalizedBitrate float32, tuning harmTuning) {
	combCur := harmMaxPitchLag + harmDelay
	if xLen < 0 || xLen > len(x) || xLen+combCur > len(st.stateComb) || nLags*harmLagSubfrLen > xLen || nLags > len(lags) {
		return
	}
	var diff [harmFrameLen + harmDiffPrefix]float32

	lag := st.prevLag
	copy(st.stateComb[combCur:combCur+xLen], x[:xLen])

	fbStrength := 1.0 - float32(tuning.feedback*normalizedBitrate)
	offset1 := 0

	lagCtr := 0
	for lagCtr < nLags {
		offset2 := 0
		copy(diff[harmDiffPrefix-16:harmDiffPrefix], st.state1[:])
		lagCtrEnd := min(lagCtr+harmPitchNumSubframes, nLags)
		for lagCtr < lagCtrEnd {
			combX := harmMaxPitchLag + offset1
			futureSamples := int32(harmDelay + xLen - offset1)
			harmPostfilterCore(&st.lpcoefs, st.stateComb, combX, futureSamples, harmClampLag(lag), diff[:], harmDiffPrefix+offset2, x, offset1, harmLagSubfrLen, fbStrength, &st.prevDidFilter, tuning)
			offset1 += harmLagSubfrLen
			offset2 += harmLagSubfrLen
			lag = roundF32ToI32(lags[lagCtr])
			lagCtr++
		}
		copy(st.state1[:], diff[harmDiffPrefix+offset2-16:harmDiffPrefix+offset2])
	}

	st.prevLag = lag
	copy(st.stateComb[0:combCur], st.stateComb[xLen:xLen+combCur])
}

func harmClampLag(lag int32) int32 {
	if lag > harmMaxPitchLag {
		return harmMaxPitchLag
	}
	return lag
}
