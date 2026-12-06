package mlow

import "sync"

const (
	hpFrameLen             = 320
	hpPitchMaf             = float32(0.1)
	hpDefMaf               = float32(0.1)
	hpDefFcornerHz         = float32(50.0)
	hpLagChangeThreshold   = float32(1.25)
	hpPostfTransitionSpeed = float32(2.0)
	hpLoEmph1              = float32(-0.995)
	hpFcornerMinHz         = float32(5.0)
	hpFcornerMaxHz         = float32(1500.0)
	hpSampleRateHz         = float32(16000.0)
	hpTwoPi                = 2.0 * smplPiF32
	hpRampDenominator      = 2.0 * (float32(hpFrameLen) + 1.0)
)

var (
	hpPitchArf = [2]float32{0.608057355, 0.070939485}
	hpPitchArr = [2]float32{-2.187380512, 2.291030664}
	hpDefArf   = [2]float32{0.728508218, 0.476039848}
	hpDefArr   = [2]float32{-4.363803713, 8.441854006}
)

type hpPostfilterState struct {
	stateLoEmph1 float32
	stateLoEmph2 float32
	stateHp      [4]float32
	lagOld       float32
	xOld         [hpFrameLen]float32
	coefMa       [3]float32
	coefAr       [3]float32
	scratchX     [hpFrameLen]float32
	scratchYOld  [hpFrameLen]float32
	scratchYTmp  [hpFrameLen]float32
	scratchDummy [hpFrameLen]float32
}

func newHpPostfilterState() *hpPostfilterState {
	return &hpPostfilterState{lagOld: -1.0}
}

func (s *hpPostfilterState) copyStateFrom(src *hpPostfilterState) {
	s.stateLoEmph1 = src.stateLoEmph1
	s.stateLoEmph2 = src.stateLoEmph2
	s.stateHp = src.stateHp
	s.lagOld = src.lagOld
	s.xOld = src.xOld
	s.coefMa = src.coefMa
	s.coefAr = src.coefAr
}

func cosApprox(x float32) float32 {
	return 1.0 - float32(float32(0.5*x)*x)
}

func clampF32(x, lo, hi float32) float32 {
	if x < lo {
		x = lo
	}
	if x > hi {
		x = hi
	}
	return x
}

func smplPfFir3(input []float32, n int, coef [3]float32, state *[2]float32, out []float32) {
	xm1 := state[0]
	xm2 := state[1]
	for i := 0; i < n; i++ {
		var p1, p2 float32
		if i >= 1 {
			p1 = input[i-1]
		} else {
			p1 = xm1
		}
		switch {
		case i >= 2:
			p2 = input[i-2]
		case i == 1:
			p2 = xm1
		default:
			p2 = xm2
		}
		out[i] = float32(coef[0]*input[i]) + float32(coef[1]*p1) + float32(coef[2]*p2)
	}
	if n >= 2 {
		state[0] = input[n-1]
		state[1] = input[n-2]
	} else if n == 1 {
		state[1] = xm1
		state[0] = input[0]
	}
}

func hpFiltAr2(input []float32, n int, c1, c2 float32, state *[2]float32, out []float32) {
	ytmp0 := state[1]
	ytmp1 := state[0]
	ar1 := -c1
	ar2 := -c2
	ar12 := float32(ar1 * ar1)
	ar13 := float32(ar1 * ar12)
	ar14 := float32(ar1 * ar13)
	imp1 := ar1
	imp2 := ar12 + ar2
	imp3 := ar13 + float32(float32(2.0*ar1)*ar2)
	imp4 := ar14 + float32(ar2*ar2) + float32(float32(3.0*ar12)*ar2)
	ymp1 := ar2
	ymp2 := float32(ar2 * imp1)
	ymp3 := float32(ar2 * imp2)
	ymp4 := float32(ar2 * imp3)
	nn := 0
	for nn+3 < n {
		x0 := input[nn]
		x1 := input[nn+1]
		x2 := input[nn+2]
		out[nn+2] = x2 + float32(imp1*x1) + float32(imp2*x0) + float32(imp3*ytmp1) + float32(ymp3*ytmp0)
		x3 := input[nn+3]
		out[nn+3] = x3 + float32(imp1*x2) + float32(imp2*x1) + float32(imp3*x0) + float32(imp4*ytmp1) + float32(ymp4*ytmp0)
		out[nn] = x0 + float32(imp1*ytmp1) + float32(ymp1*ytmp0)
		out[nn+1] = x1 + float32(imp1*x0) + float32(imp2*ytmp1) + float32(ymp2*ytmp0)
		ytmp0 = out[nn+2]
		ytmp1 = out[nn+3]
		nn += 4
	}
	for nn < n {
		out[nn] = input[nn] + float32(ar1*ytmp1) + float32(ar2*ytmp0)
		ytmp0 = ytmp1
		ytmp1 = out[nn]
		nn++
	}
	state[1] = ytmp0
	state[0] = ytmp1
}

func hpFiltAr1(input []float32, n int, c1 float32, state *float32, out []float32) {
	ar1 := -c1
	ar12 := float32(ar1 * ar1)
	ar13 := float32(ar1 * ar12)
	ar14 := float32(ar1 * ar13)
	ar15 := float32(ar1 * ar14)
	ytmp := *state
	nn := 0
	for nn+4 < n {
		x0 := input[nn]
		x1 := input[nn+1]
		x2 := input[nn+2]
		x3 := input[nn+3]
		x4 := input[nn+4]
		out[nn+4] = x4 + float32(ar1*x3) + float32(ar12*x2) + float32(ar13*x1) + float32(ar14*x0) + float32(ar15*ytmp)
		out[nn] = x0 + float32(ar1*ytmp)
		out[nn+1] = x1 + float32(ar1*x0) + float32(ar12*ytmp)
		out[nn+2] = x2 + float32(ar1*x1) + float32(ar12*x0) + float32(ar13*ytmp)
		out[nn+3] = x3 + float32(ar1*x2) + float32(ar12*x1) + float32(ar13*x0) + float32(ar14*ytmp)
		ytmp = out[nn+4]
		nn += 5
	}
	for nn < n {
		ytmp = input[nn] + float32(ytmp*ar1)
		out[nn] = ytmp
		nn++
	}
	*state = ytmp
}

func hpFiltMa1(input []float32, n int, c1 float32, state *float32, out []float32) {
	prev := *state
	for i := n - 1; i >= 1; i-- {
		out[i] = input[i] + float32(c1*input[i-1])
	}
	if n > 0 {
		out[0] = input[0] + float32(c1*prev)
		*state = input[n-1]
	}
}

func smplGetHpCoefs(fcornerHz float32) ([3]float32, [3]float32) {
	fc := clampF32(fcornerHz, hpFcornerMinHz, hpFcornerMaxHz)
	return smplCalcHpCoefs(hpDefMaf, hpDefArf, hpDefArr, fc/hpSampleRateHz)
}

func smplFiltArma2(input []float32, n int, coefMa, coefAr [3]float32, state *[4]float32, out []float32) {
	tmp := make([]float32, n)
	maSt := [2]float32{state[0], state[1]}
	smplPfFir3(input, n, coefMa, &maSt, tmp)
	state[0] = maSt[0]
	state[1] = maSt[1]
	arSt := [2]float32{state[2], state[3]}
	hpFiltAr2(tmp, n, coefAr[1], coefAr[2], &arSt, out)
	state[2] = arSt[0]
	state[3] = arSt[1]
}

func smplCalcHpCoefs(maf float32, arf, arr [2]float32, f float32) ([3]float32, [3]float32) {
	twoPi := float32(hpTwoPi)
	coefMa := [3]float32{1.0, float32(-2.0 * cosApprox(float32(float32(twoPi*maf)*f))), 1.0}
	far := float32(arf[0]*f) + float32(float32(arf[1]*f)*f)
	rar := float32(arr[0]*f) + float32(float32(arr[1]*f)*f)
	coefAr := [3]float32{
		1.0,
		float32(float32(-2.0*cosApprox(float32(twoPi*far))) * (1.0 + rar)),
		1.0 + (float32(2.0*rar) + float32(rar*rar)),
	}
	sc := (1.0 - coefAr[1] + coefAr[2]) / (1.0 - coefMa[1] + coefMa[2])
	for i := range coefMa {
		coefMa[i] = float32(coefMa[i] * sc)
	}
	return coefMa, coefAr
}

func hpNewCoefsInto(coefMa, coefAr *[3]float32, lag float32) {
	if lag > 0.0 {
		f := 1.0 / lag
		*coefMa, *coefAr = smplCalcHpCoefs(hpPitchMaf, hpPitchArf, hpPitchArr, f)
		return
	}
	fc := clampF32(hpDefFcornerHz, hpFcornerMinHz, hpFcornerMaxHz)
	*coefMa, *coefAr = smplCalcHpCoefs(hpDefMaf, hpDefArf, hpDefArr, fc/hpSampleRateHz)
}

var hpRampDn = sync.OnceValue(func() []float32 {
	dOmega := smplPiF32 / float32(hpRampDenominator)
	omega := dOmega
	v := make([]float32, hpFrameLen)
	for i := range v {
		v[i] = powf(cosf(omega), hpPostfTransitionSpeed)
		omega += dOmega
	}
	return v
})

func smplHpPostfilter(st *hpPostfilterState, xIn []float32, n int, lag float32, out []float32) {
	hpFiltAr1(xIn, n, hpLoEmph1, &st.stateLoEmph1, st.scratchX[:n])

	overlap := false
	switch {
	case st.lagOld < 0.0:
		hpNewCoefsInto(&st.coefMa, &st.coefAr, lag)
		st.lagOld = lag
	case lag > float32(hpLagChangeThreshold*st.lagOld) || float32(hpLagChangeThreshold*lag) < st.lagOld:
		overlap = true
		smplFiltArma2(st.scratchX[:n], n, st.coefMa, st.coefAr, &st.stateHp, st.scratchYOld[:n])
		hpNewCoefsInto(&st.coefMa, &st.coefAr, lag)
		st.lagOld = lag
		smplFiltArma2(st.xOld[:n], n, st.coefMa, st.coefAr, &st.stateHp, st.scratchDummy[:n])
	case lag != st.lagOld:
		hpNewCoefsInto(&st.coefMa, &st.coefAr, lag)
		st.lagOld = lag
	}
	copy(st.xOld[:n], st.scratchX[:n])

	smplFiltArma2(st.scratchX[:n], n, st.coefMa, st.coefAr, &st.stateHp, st.scratchYTmp[:n])

	if overlap {
		ramp := hpRampDn()
		for i := 0; i < n; i++ {
			st.scratchYTmp[i] = st.scratchYTmp[i] + float32((st.scratchYOld[i]-st.scratchYTmp[i])*ramp[i])
		}
	}

	hpFiltMa1(st.scratchYTmp[:n], n, hpLoEmph1, &st.stateLoEmph2, out)
}
