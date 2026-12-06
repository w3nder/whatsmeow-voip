package mlow

import "sync"

const (
	smplMaxSfLen        = 160
	smplNoiseCorrOrder  = 2
	smplNoiseDctOrder   = 16
	smplCelpFsKhz       = 16
	smplDecNoiseVGain   = float32(0.35)
	smplDecNoiseUvGain  = float32(0.8)
	smplDecNoiseUvFcHz  = float32(800.0)
	smplEnvSmthCoefV    = float32(0.95)
	smplEnvSmthCoefUv   = float32(0.995)
	smplEnvSmthCoefUvV  = float32(0.99)
	smplGenRandPulsesSc = float32(8.1e-10)
)

var coefMaV = [3]float32{0.25, -0.496, 0.25}

func smplRand(seed int32) int32 {
	return int32(uint32(907633515) + uint32(seed)*196314165)
}

func smplSigmoid(x float32) float32 {
	if x > 80.0 {
		return 1.0
	}
	if x < -80.0 {
		return 0.0
	}
	return 1.0 / (1.0 + expf(-x))
}

func smplNrg(x []float32) float32 {
	var nrg float32
	for _, v := range x {
		nrg = nrg + float32(v*v)
	}
	return nrg
}

func smplSum(x []float32) float32 {
	var s float32
	for _, v := range x {
		s += v
	}
	return s
}

func smplMaximum(x []float32) float32 {
	m := x[0]
	for _, v := range x[1:] {
		if v > m {
			m = v
		}
	}
	return m
}

func smplGenRandPulses(noise []float32, l int, seed *int32) {
	i := 0
	for i+3 < l {
		*seed = smplRand(*seed)
		s := uint32(*seed)
		noise[i] = float32(smplGenRandPulsesSc * float32(*seed))
		noise[i+1] = float32(smplGenRandPulsesSc * float32(int32(s<<8)))
		noise[i+2] = float32(smplGenRandPulsesSc * float32(int32(s<<16)))
		noise[i+3] = float32(smplGenRandPulsesSc * float32(int32(s<<24)))
		i += 4
	}
	for i < l {
		*seed = smplRand(*seed)
		noise[i] = float32(smplGenRandPulsesSc * float32(*seed))
		i++
	}
}

func smplGetEnv(exc []float32, l int, smthCoef float32, smthState *float32, env []float32) {
	smthCoef = float32(smthCoef * smthCoef)
	state := *smthState + 1e-8
	state = float32(state * state)
	gainCoef := 1.0 - smthCoef
	smthCoef2 := float32(smthCoef * smthCoef)
	gainSmthCoef := float32(gainCoef * smthCoef)
	i := 0
	for i+3 < l {
		tmp0 := float32(exc[i]*exc[i]) + float32(exc[i+1]*exc[i+1])
		tmp1 := float32(exc[i+2]*exc[i+2]) + float32(exc[i+3]*exc[i+3])
		y1 := float32(gainCoef*tmp1) + float32(gainSmthCoef*tmp0) + float32(smthCoef2*state)
		y0 := float32(gainCoef*tmp0) + float32(smthCoef*state)
		env[i] = sqrtf(y0)
		env[i+1] = env[i]
		env[i+2] = sqrtf(y1)
		env[i+3] = env[i+2]
		state = y1
		i += 4
	}
	*smthState = env[l-1]
}

func smplGetEnv0(l int, smthCoef float32, smthState *float32, env []float32) {
	smthCoef2 := float32(smthCoef * smthCoef)
	env[0] = float32((*smthState + 1e-8) * smthCoef)
	env[1] = env[0]
	i := 2
	for i+2 < l {
		env[i+2] = float32(env[i-1] * smthCoef2)
		env[i+3] = env[i+2]
		env[i] = float32(env[i-1] * smthCoef)
		env[i+1] = env[i]
		i += 4
	}
	env[l-2] = float32(env[l-3] * smthCoef)
	env[l-1] = env[l-2]
	*smthState = env[l-1]
}

func gnFiltMa1(x []float32, n int, coef *[2]float32, state *[1]float32, y []float32) {
	if coef[0] == 1.0 {
		for k := 1; k < n; k++ {
			y[k] = x[k] + float32(coef[1]*x[k-1])
		}
	} else {
		for k := 0; k < n; k++ {
			y[k] = float32(coef[0] * x[k])
		}
		for k := 1; k < n; k++ {
			y[k] = y[k] + float32(coef[1]*x[k-1])
		}
	}
	y[0] = float32(coef[0]*x[0]) + float32(coef[1]*state[0])
	state[0] = x[n-1]
}

func gnFiltAr1(x []float32, n int, coef *[2]float32, state *[1]float32, y []float32) {
	ar1 := -coef[1]
	ytmp := state[0]
	for nn := 0; nn < n; nn++ {
		ytmp = x[nn] + float32(ytmp*ar1)
		y[nn] = ytmp
	}
	state[0] = ytmp
}

func gnFiltArma1(x []float32, n int, coefMa, coefAr *[2]float32, state *[2]float32, y []float32) {
	var tmp [smplMaxSfLen]float32
	maState := [1]float32{state[0]}
	gnFiltMa1(x, n, coefMa, &maState, tmp[:])
	state[0] = maState[0]
	arState := [1]float32{state[1]}
	gnFiltAr1(tmp[:], n, coefAr, &arState, y)
	state[1] = arState[0]
}

func gnFiltMa2(x []float32, n int, coef *[3]float32, state *[2]float32, y []float32) {
	if coef[0] == 1.0 {
		for i := 1; i < n; i++ {
			y[i] = x[i] + float32(coef[1]*x[i-1])
		}
	} else {
		for i := 0; i < n; i++ {
			y[i] = float32(coef[0] * x[i])
		}
		for i := 1; i < n; i++ {
			y[i] = y[i] + float32(coef[1]*x[i-1])
		}
	}
	for i := 2; i < n; i++ {
		y[i] = y[i] + float32(coef[2]*x[i-2])
	}
	y[0] = float32(coef[0]*x[0]) + float32(coef[1]*state[0]) + float32(coef[2]*state[1])
	y[1] = y[1] + float32(coef[2]*state[0])
	state[0] = x[n-1]
	state[1] = x[n-2]
}

func smplSpecFact2(cIn *[3]float32, a *[3]float32) {
	c := *cIn
	c[0] += 1e-30
	invC0 := 1.0 / c[0]
	r2 := float32(c[2] * invC0)
	r1 := c[1] / float32(c[0]*(1.0+r2))
	for range 2 {
		v0 := 1.0 + float32(r1*r1) + float32(r2*r2)
		v1 := r1 + float32(r1*r2)
		s := -2.0 / v0
		da0 := float32(s * r1)
		da1 := float32(s * r2)
		s = float32(v0 * invC0)
		e1 := float32(s*c[1]) - v1
		e2 := float32(s*c[2]) - r2
		r0 := float32(2.0*r1) + float32(v0*da0)
		r3 := float32(2.0*r2) + float32(v0*da1)
		rr00 := float32(r0 * r0)
		rr01 := float32(r0 * r3)
		rr11 := float32(r3 * r3)
		rcap1 := 1.0 + r2 + float32(v1*da0)
		r4 := r1 + float32(v1*da1)
		rr00 = rr00 + float32(rcap1*rcap1)
		rr01 = rr01 + float32(rcap1*r4)
		rr11 = rr11 + float32(r4*r4)
		re0 := float32(rcap1 * e1)
		re1 := float32(r4 * e1)
		r2c := float32(r2 * da0)
		r5 := 1.0 + float32(r2*da1)
		rr00 = rr00 + float32(r2c*r2c)
		rr01 = rr01 + float32(r2c*r5)
		rr11 = rr11 + float32(r5*r5)
		re0 = re0 + float32(r2c*e2)
		re1 = re1 + float32(r5*e2)
		s = float32(rr00*rr11) - float32(rr01*rr01)
		if s < 1e-4 {
			break
		}
		s = 1.0 / s
		r1 = r1 + float32((float32(rr11*re0)-float32(rr01*re1))*s)
		r2 = r2 + float32((float32(-rr01*re0)+float32(rr00*re1))*s)
	}
	sc := sqrtf(c[0] / (1.0 + float32(r1*r1) + float32(r2*r2)))
	a[0] = sc
	a[1] = float32(sc * r1)
	a[2] = float32(sc * r2)
}

type noiseDctMat [smplNoiseCorrOrder + 1][smplNoiseDctOrder]float32

var noiseDct = sync.OnceValue(func() *noiseDctMat {
	var m noiseDctMat
	sc := 1.0 / sqrtf(float32(smplNoiseDctOrder))
	for i := 0; i < smplNoiseDctOrder; i++ {
		dOmega := float32((0.5+float32(i))*smplPi) / float32(smplNoiseDctOrder)
		var omega float32
		for j := 0; j < smplNoiseCorrOrder+1; j++ {
			m[j][i] = float32(cosf(omega) * sc)
			omega += dOmega
		}
	}
	return &m
})

func noiseMatrixMultTransp16(c *noiseDctMat, x []float32, y []float32, lenX int) {
	var yt [smplNoiseDctOrder]float32
	xtmp := x[0]
	for i := 0; i < smplNoiseDctOrder; i++ {
		yt[i] = float32(c[0][i] * xtmp)
	}
	for j := 1; j < lenX; j++ {
		xtmp := x[j]
		for i := 0; i < smplNoiseDctOrder; i++ {
			yt[i] = yt[i] + float32(c[j][i]*xtmp)
		}
	}
	copy(y[:smplNoiseDctOrder], yt[:])
}

func noiseMatrixMult(c *noiseDctMat, x []float32, y []float32) {
	for i := 0; i < smplNoiseCorrOrder+1; i++ {
		var acc float32
		for k := 0; k < smplNoiseDctOrder; k++ {
			acc = acc + float32(c[i][k]*x[k])
		}
		y[i] = acc
	}
}

func smplGetNormalizedBitrate(numPulses, frameLength16 int32) float32 {
	pulsesPer20ms := float32(numPulses*frameLength16) / (20.0 * 16.0)
	return smplSigmoid(float32(1.4*log2f(pulsesPer20ms+1.0)) - 6.5)
}

func smplDecodeResnrg(nrgresFrameDbqQ14, fcbSubfrlen int32) float32 {
	exp := float32(0.1 * (float32(nrgresFrameDbqQ14) / float32(int32(1)<<14)))
	resnrg := powf(10.0, exp) - smplResNrgBias
	if resnrg < 0.0 {
		resnrg = 0.0
	}
	return float32(resnrg * float32(fcbSubfrlen))
}

type noiseGenerator struct {
	envSmth       float32
	envLast       float32
	outStateUv    [2]float32
	outStateV     [2]float32
	corrSmth      [smplNoiseCorrOrder + 1]float32
	shapeState    [smplNoiseCorrOrder]float32
	prevVoiced    bool
	sinceUnvoiced int32
	randSeed      int32
}

func addNoiseUv(ng *noiseGenerator, excNoiseUv []float32, l int, lsf []float32, nrgRatio float32, noise []float32) {
	lsfHz := float32(16000.0*(lsf[0]+lsf[1])) / (4.0 * smplPi)
	minUvFcornerHz := float32(float32(lsfHz*3.0) * smplSigmoid(0.2/(lsf[1]-lsf[0]+1e-30)-3.0))
	uvFcornerHz := float32(smplDecNoiseUvFcHz * fminf(0.6+float32(0.4*nrgRatio), 1.0))
	uvFcornerHz = fmaxf(uvFcornerHz, minUvFcornerHz)
	uvFcornerHz = fminf(uvFcornerHz, 1500.0)
	coefTmp := float32(6.0*uvFcornerHz) / 16000.0
	g := float32((1.0 - float32(0.5*coefTmp)) * smplDecNoiseUvGain)
	coefMaUv := [2]float32{g, -g}
	coefArUv := [2]float32{1.0, -1.0 + coefTmp}
	var filtered [smplMaxSfLen]float32
	gnFiltArma1(excNoiseUv, l, &coefMaUv, &coefArUv, &ng.outStateUv, filtered[:])
	copy(excNoiseUv[:l], filtered[:l])
	for i := 0; i < l; i++ {
		noise[i] += excNoiseUv[i]
	}
}

func smplCelpGenNoise(ng *noiseGenerator, excLpc []float32, l int, voiced bool, numPulses int32, nrgres float32, fcbgIdx int32, lsf []float32, normalizedBitrate float32, fcbgainsUv []float32, noise []float32) {
	nrgRatio := float32(1.0)
	var noiseUv, noiseV, noiseV2, env [smplMaxSfLen]float32

	if voiced {
		var corrs, c, ctgt [smplNoiseCorrOrder + 1]float32
		for i := 0; i < smplNoiseCorrOrder+1; i++ {
			var acc float32
			for k := 0; k < l-i; k++ {
				acc = acc + float32(excLpc[k]*excLpc[k+i])
			}
			corrs[i] = acc
		}
		corrs[0] += 1e-12
		corrSmthCoef := float32(0.16)
		if l == smplCelpFsKhz*10 {
			corrSmthCoef = 0.4
		}
		for i := 0; i < smplNoiseCorrOrder+1; i++ {
			ng.corrSmth[i] = ng.corrSmth[i] + float32(corrSmthCoef*(corrs[i]-ng.corrSmth[i]))
		}
		vg := smplDecNoiseVGain
		scale := float32(float32(vg*vg)*corrs[0]) / ng.corrSmth[0]
		for i := 0; i < smplNoiseCorrOrder+1; i++ {
			c[i] = float32(ng.corrSmth[i] * scale)
		}
		c[1] *= 2.0
		c[2] *= 2.0

		dct := noiseDct()
		var f2, f2Tgt [smplNoiseDctOrder]float32
		noiseMatrixMultTransp16(dct, c[:], f2[:], smplNoiseCorrOrder+1)
		m := float32(smplMaximum(f2[:]) * 1.5)
		for i := 0; i < smplNoiseDctOrder; i++ {
			f2Tgt[i] = m - f2[i]
		}
		noiseMatrixMult(dct, f2Tgt[:], ctgt[:])
		smplGenRandPulses(noiseV[:], l, &ng.randSeed)
		if !ng.prevVoiced {
			ng.envSmth = ng.envLast
		}
		smplGetEnv(excLpc, l, smplEnvSmthCoefV, &ng.envSmth, env[:])
		for i := 0; i < l; i++ {
			noiseV[i] *= env[i]
		}
		nrgNoise := smplNrg(noiseV[:l])
		inv := 1.0 / (nrgNoise + 1e-12)
		for i := 0; i < smplNoiseCorrOrder+1; i++ {
			ctgt[i] *= inv
		}
		var coefMa [smplNoiseCorrOrder + 1]float32
		smplSpecFact2(&ctgt, &coefMa)
		gnFiltMa2(noiseV[:], l, &coefMa, &ng.shapeState, noiseV2[:])

		if !ng.prevVoiced {
			smplGenRandPulses(noiseUv[:], l, &ng.randSeed)
			uvv := smplEnvSmthCoefUvV
			envVal := float32(ng.envLast * uvv)
			step := float32(uvv * uvv)
			for i := 0; i < l; i += 2 {
				noiseUv[i] *= envVal
				noiseUv[i+1] *= float32(envVal * uvv)
				envVal *= step
			}
		} else if ng.sinceUnvoiced < 2 {
			for i := 0; i < l; i++ {
				noiseUv[i] = 0.0
			}
		}
		ng.envLast = env[l-1]
	} else {
		ng.corrSmth = [smplNoiseCorrOrder + 1]float32{}
		ng.shapeState = [smplNoiseCorrOrder]float32{}
		for i := 0; i < l; i++ {
			noiseV2[i] = 0.0
		}

		var nrgTgt float32
		if numPulses > 0 {
			nrgRatio = smplNrg(excLpc[:l]) / (nrgres + 1e-20)
			hardness := 10.0 + float32(20.0*normalizedBitrate)
			nrgTgt = float32(nrgres*lnf(expf(float32(hardness*(1.0-nrgRatio)))+1.0)) / hardness
			smplGetEnv(excLpc, l, smplEnvSmthCoefUv, &ng.envSmth, env[:])
		} else {
			nrgRatio = 0.0
			nrgTgt = nrgres
			smplGetEnv0(l, smplEnvSmthCoefUv, &ng.envSmth, env[:])
		}

		scale := 1.0 / float32(l)
		nrgTgt = float32(nrgTgt*scale) + 1e-30
		nrgEnv := float32(smplNrg(env[:l]) * scale)
		f := sqrtf(nrgTgt)
		g := sqrtf(nrgTgt / nrgEnv)
		ge := float32(g * env[0])
		envLast := ng.envLast
		switch {
		case envLast < fminf(f, ge):
			if f < ge {
				g = 0.0
			} else {
				f = 0.0
			}
		case envLast > fmaxf(f, ge):
			if f > ge {
				g = 0.0
			} else {
				f = 0.0
			}
		default:
			sumEnv := float32(smplSum(env[:l]) * scale)
			a := nrgEnv + float32(env[0]*env[0]) - float32(float32(2.0*sumEnv)*env[0])
			b := float32(float32(2.0*envLast) * (sumEnv - env[0]))
			cc := float32(envLast*envLast) - nrgTgt
			tmp := float32(b*b) - float32(float32(4.0*a)*cc)
			if tmp < 1e-35 || a < 1e-25 {
				f = 0.0
				g = 0.0
			} else {
				tmp = sqrtf(tmp)
				scale = 0.5 / a
				g = float32((-b + tmp) * scale)
				f = envLast - float32(env[0]*g)
				if f < 0.0 {
					g = float32((-b - tmp) * scale)
					f = envLast - float32(env[0]*g)
				}
			}
		}

		smplGenRandPulses(noiseUv[:], l, &ng.randSeed)
		if numPulses > 0 {
			var maxVal float32
			if fcbgIdx >= 0 && int(fcbgIdx) < len(fcbgainsUv) {
				maxVal = float32(fcbgainsUv[fcbgIdx] * 0.5)
			}
			for i := 0; i < l; i++ {
				if excLpc[i] == 0.0 {
					noiseUv[i] *= fminf(f+float32(g*env[i]), maxVal)
				} else {
					noiseUv[i] = 0.0
				}
			}
			ng.envLast = fminf(f+float32(g*env[l-1]), maxVal)
		} else {
			for i := 0; i < l; i++ {
				noiseUv[i] *= f + float32(g*env[i])
			}
			ng.envLast = f + float32(g*env[l-1])
		}
	}

	if ng.prevVoiced || voiced {
		gnFiltMa2(noiseV2[:], l, &coefMaV, &ng.outStateV, noise)
	} else {
		for i := 0; i < l; i++ {
			noise[i] = 0.0
		}
	}
	if ng.sinceUnvoiced < 2 || !voiced {
		addNoiseUv(ng, noiseUv[:], l, lsf, nrgRatio, noise)
	} else {
		ng.outStateUv = [2]float32{}
	}
	ng.prevVoiced = voiced
	if voiced {
		ng.sinceUnvoiced++
	} else {
		ng.sinceUnvoiced = 0
	}
}
