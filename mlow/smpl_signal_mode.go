package mlow

import "math"

const (
	smVuvBias          float32 = -0.13
	smVuvHyst          float32 = 0.05
	smTransitionIx             = smplFLen / 3
	smHarmonicityUndef float32 = -10000.0
	smNumHarms                 = 4
	smHarmCacheLen             = 50
	smWeightsLen               = 20
)

var (
	smVuvWeights       = [5]float32{1.0, 0.5, 0.5, 0.7, 0.3}
	smMagPeakWeights   = [3]float32{1.0, 10.0, 1.0}
	smMagValleyWeights = [3]float32{5.0, 2.0, 5.0}
)

type vuvMode struct {
	nrgLoBgn    float32
	nrgHiBgn    float32
	voicingPrev float32
	lastLagPrev float32
}

func smInvSigmoid(x float32) float32 {
	return -lnf(1.0/x - 1.0)
}

func smDotProd(a, b []float32, l int) float32 {
	var s float32
	for i := 0; i < l; i++ {
		s = s + float32(a[i]*b[i])
	}
	return s
}

func smSumVec(x []float32, l int) float32 {
	var s float32
	for i := 0; i < l && i < len(x); i++ {
		s += x[i]
	}
	return s
}

func smHarmIndex(avgLag float32) (int32, float32, float32) {
	invF2StepHz := float32(2.0*float32(smplFLen-1)) / 16000.0
	harmHz := 16000.0 / avgLag
	harmIx := roundF32ToI32(float32(harmHz*2.0) * invF2StepHz)
	return harmIx, harmHz, invF2StepHz
}

func smSpectralHarmonicity(avgLag float32, f2w []float32, cache []float32, reset bool) float32 {
	if reset {
		for i := range cache {
			cache[i] = smHarmonicityUndef
		}
	}
	harmIx, harmHz, inv := smHarmIndex(avgLag)
	if harmIx < 0 || int(harmIx) >= len(cache) {
		return smRecomputeHarmonicity(harmHz, inv, f2w)
	}
	if cache[harmIx] > smHarmonicityUndef {
		return cache[harmIx]
	}
	hs := smRecomputeHarmonicity(harmHz, inv, f2w)
	cache[harmIx] = hs
	return hs
}

func smRecomputeHarmonicity(harmHz, invF2StepHz float32, f2w []float32) float32 {
	harmWidth := float32(harmHz * invF2StepHz)
	harmStrength := float32(0.1)
	if harmWidth > 1.97 {
		var pvm [2*smNumHarms + 1]float32
		for numHarm := range pvm {
			ixStart := float32(float32(0.5*float32(numHarm)) * harmWidth)
			ixEnd := ixStart + harmWidth
			idxStart := f64ToI32Sat(math.Ceil(float64(ixStart)))
			idxEnd := f64ToI32Sat(math.Floor(float64(ixEnd)))
			weightsLen := int(max(idxEnd-idxStart+1, 0))
			var weights [smWeightsLen]float32
			invHarmWidth := 1.0 / harmWidth
			for i := 0; i < weightsLen && i < smWeightsLen; i++ {
				tmp := (float32(idxStart) - ixStart + float32(i)) * invHarmWidth
				tmp = tmp - float32(tmp*tmp)
				weights[i] = float32(tmp * tmp)
			}
			base := min(int(max(idxStart, 0)), len(f2w))
			avail := min(len(f2w)-base, weightsLen, smWeightsLen)
			peakValleyNrg := smDotProd(f2w[base:], weights[:], avail) / smSumVec(weights[:], weightsLen)
			pvm[numHarm] = sqrtf(peakValleyNrg + 1e-30)
		}
		var magRatiosLog, magWeights [smNumHarms]float32
		for h := 0; h < smNumHarms; h++ {
			magPeak := float32(smMagPeakWeights[0]*pvm[2*h]) + float32(smMagPeakWeights[1]*pvm[2*h+1]) + float32(smMagPeakWeights[2]*pvm[2*h+2])
			magValley := float32(smMagValleyWeights[0]*pvm[2*h]) + float32(smMagValleyWeights[1]*pvm[2*h+1]) + float32(smMagValleyWeights[2]*pvm[2*h+2])
			magRatiosLog[h] = lnf(magPeak / magValley)
			magWeights[h] = sqrtf(magPeak + magValley + 1e-30)
		}
		harmStrength = smDotProd(magWeights[:], magRatiosLog[:], smNumHarms) / smSumVec(magWeights[:], smNumHarms)
	}
	return harmStrength
}

func buildF2w(f2 *[smplFLen]float32) [smplFLen]float32 {
	var f2w [smplFLen]float32
	for i := 2; i < smplFLen; i++ {
		f2w[i] = f2[i] * float32(i+3)
	}
	return f2w
}

func harmStrengthAt(avgLag float32, f2w *[smplFLen]float32) float32 {
	var cache [smHarmCacheLen]float32
	return smSpectralHarmonicity(avgLag, f2w[:], cache[:], true)
}

func smplGetSignalMode(pitchcorr float32, lags []float32, avgLag, harmStrength float32, f2 *[smplFLen]float32, spActProb float32, vuv *vuvMode) float32 {
	return smSignalModeWithBias(pitchcorr, lags, avgLag, harmStrength, f2, spActProb, vuv, smVuvBias)
}

func smSignalModeWithBias(pitchcorr float32, lags []float32, avgLag, harmStrength float32, f2 *[smplFLen]float32, spActProb float32, vuv *vuvMode, bias float32) float32 {
	corrStrength := smInvSigmoid(0.1 + float32(0.75*clampF32(pitchcorr, 0.0, 1.0)))
	vadStrength := 0.04 * (1.0 - 1.04/(spActProb+0.04))

	var nrgLo float32
	for i := 2; i < smTransitionIx; i++ {
		tmp := float32(f2[i] * float32(i+3))
		nrgLo = nrgLo + float32(tmp*float32(smTransitionIx-i))
	}
	var nrgHi float32
	for i := smTransitionIx; i < smplFLen; i++ {
		tmp := float32(f2[i] * float32(i+3))
		nrgHi = nrgHi + float32(tmp*float32(i-smTransitionIx))
	}
	if vadStrength < -0.1 {
		smthCoef := -0.5 * vadStrength
		vuv.nrgLoBgn = vuv.nrgLoBgn + float32(smthCoef*(nrgLo-vuv.nrgLoBgn))
		vuv.nrgHiBgn = vuv.nrgHiBgn + float32(smthCoef*(nrgHi-vuv.nrgHiBgn))
	}
	tiltLin := (fmaxf(nrgLo-vuv.nrgLoBgn, 0.0) - fmaxf(nrgHi-vuv.nrgHiBgn, 0.0)) / (nrgLo + nrgHi + 1e-9)
	tiltStrength := tiltLin * tiltLin * tiltLin
	lagStrength := -smplSigmoid(0.25 * (38.0 - avgLag))

	num := float32(smVuvWeights[0]*corrStrength) + float32(smVuvWeights[1]*vadStrength) + float32(smVuvWeights[2]*tiltStrength) + float32(smVuvWeights[3]*harmStrength) + float32(smVuvWeights[4]*lagStrength)
	voicingStrength := num/smSumVec(smVuvWeights[:], 5) + bias

	if vuv.lastLagPrev > 0.0 && len(lags) > 0 {
		tmp := log2f(lags[0] / vuv.lastLagPrev)
		if tmp > 0.0 {
			tmp *= 0.5
		}
		vuv.voicingPrev /= 0.4 + float32(tmp*tmp)
	}
	voicingStrength = voicingStrength + float32(vuv.voicingPrev*smVuvHyst)
	vuv.voicingPrev = float32(math.Tanh(float64(3.0 * voicingStrength)))
	if len(lags) > 0 {
		vuv.lastLagPrev = lags[len(lags)-1]
	}
	return voicingStrength
}
