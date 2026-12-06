package mlow

const (
	percwNfft            = 512 + 64
	percwFsKhz   float32 = 16.0
	percMaskSmth float32 = 0.1158
	percMelFcHz  float32 = 320.0

	percWinnextWbLen     = 16 * 2
	percWinnextWbLongLen = 16 * 4
	percWin3ShortLen     = percWinnextWbLen
	percWin3LongLen      = percWinnextWbLongLen
	percWinprevLen       = 16 * 12
	percWin1Len10ms      = 192
	percWin1Len20ms      = 352

	percMaxLResp         = 32 + 1
	percRespLen          = 16 * 2
	smplPercReg  float32 = 1e-3

	celpIdxFec   = 0
	celpIdxMain  = 1
	celpMaxRates = celpIdxMain + 1

	percRateContScale float32 = 26.0
	percE             float32 = 2.7182818284590

	frameTypeBackgroundNoise = 0
	frameTypeUnvoiced        = 1
	frameTypeVoiced          = 2
)

var percMaxPulsesPerFrame = [2][3]uint8{{80, 160, 160}, {16, 32, 32}}

var percRateControlModelComp5 = [4][2][8]float32{
	{
		{5.166876656946171, -8.981699804753452, 0.07280811614105594, 0.1301196310618402, -0.01597680442864421, 1.7601470147884113, -3.8161195433141755, 0.3038629198331684},
		{-71.71229978402292, 14.197572549553076, -0.9863630205846172, 0.032124893286072924, -0.0003538411576874928, 1.803705259861388e-11, 10.0, 1.2454667523627154},
	},
	{
		{32.5371190670542, -41.270234279452104, 10.490270829170875, -1.102121269442237, 0.03848319274046071, 3.405326741403831, -5.102658181889428, 0.2141935195026695},
		{-177.10486363500775, 43.952329593498376, -3.7049735533247454, 0.14239771116996938, -0.001919963993993193, 7.953695588409639e-6, 5.220317075476664, 0.6435364076926223},
	},
	{
		{-79.2663194911617, 45.00981883522089, -10.063311543498518, 1.2311531056576501, -0.06023559069137118, 0.059204788212259364, 3.033961466462233, 1.0111383197827808},
		{-122.04861900525415, 31.62096398905459, -2.613237037423586, 0.10050433143234094, -0.0013233009240188039, 2.14859438836692e-7, 1.9077791307787761, 0.7059420500333776},
	},
	{
		{-182.64255084224325, 122.90780796179816, -31.308790671748525, 3.7850563849431462, -0.1750480676903051, 0.05399618467364628, 3.009451055091342, 1.1243365512229038},
		{-132.4565456943888, 34.361297004632966, -2.7956546289118887, 0.10428149547078584, -0.001322667891395693, 2.678747426340249e-6, 6.9940208056381925, 0.7551244069345737},
	},
}

var percRateControlThrsComp5 = [4][2]uint16{{7500, 10000}, {4500, 5750}, {4000, 5000}, {4000, 4750}}

var (
	smplPercEmphV  = [2]float32{-0.72, -0.77}
	smplPercEmphUv = [2]float32{-0.55, -0.6}
)

func percFiltMa2(x []float32, n int, coef *[3]float32, state *[2]float32, y []float32) {
	if coef[0] == 1.0 {
		for i := 0; i < n-1; i++ {
			y[1+i] = x[1+i] + float32(coef[1]*x[i])
		}
	} else {
		for i := 0; i < n; i++ {
			y[i] = float32(x[i] * coef[0])
		}
		for i := 0; i < n-1; i++ {
			y[1+i] = y[1+i] + float32(coef[1]*x[i])
		}
	}
	for i := 0; i < n-2; i++ {
		y[2+i] = y[2+i] + float32(coef[2]*x[i])
	}
	y[0] = float32(coef[0]*x[0]) + float32(coef[1]*state[0]) + float32(coef[2]*state[1])
	y[1] = y[1] + float32(coef[2]*state[0])
}

func percAc2rcDbl(corr []float64, order int, reg float64, rc []float32) {
	if order <= 0 || order >= percMaxLResp {
		return
	}
	var c0, c1 [percMaxLResp]float64
	copy(c0[:order+1], corr[:order+1])
	c0[0] *= 1.0 + reg
	copy(c1[:order+1], c0[:order+1])
	for i := 0; i < order; i++ {
		rc[i] = 0.0
	}
	for k := 0; k < order; k++ {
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
		for n := 0; n < order-k; n++ {
			ctmp1 := c0[n+k+1]
			ctmp2 := c1[n]
			c0[n+k+1] = ctmp1 + float64(ctmp2*rcTmp)
			c1[n] = ctmp2 + float64(ctmp1*rcTmp)
		}
	}
}

func percAc2rc(corr []float32, order int, reg float32, rc []float32) {
	if order <= 0 || order >= percMaxLResp {
		return
	}
	var corrDbl [percMaxLResp]float64
	for i := 0; i < order+1; i++ {
		corrDbl[i] = float64(corr[i])
	}
	percAc2rcDbl(corrDbl[:], order, float64(reg), rc)
}

type percWindows struct {
	win1For10ms []float32
	win1For20ms []float32
	win3Short   []float32
	win3Long    []float32
}

func percGenSinWin(n int) []float32 {
	w := make([]float32, n)
	for i := range w {
		w[i] = sinf((float32(i) + 1.0) / (float32(n) + 1.0) * smplPi / 2.0)
	}
	return w
}

func percGenCosWin(n int) []float32 {
	w := make([]float32, n)
	for i := range w {
		w[i] = cosf((float32(i) + 1.0) / (float32(n) + 1.0) * smplPi / 2.0)
	}
	return w
}

func newPercWindows() *percWindows {
	return &percWindows{
		win1For10ms: percGenSinWin(percWin1Len10ms),
		win1For20ms: percGenSinWin(percWin1Len20ms),
		win3Short:   percGenCosWin(percWin3ShortLen),
		win3Long:    percGenCosWin(percWin3LongLen),
	}
}

func percMulVec(in, win, out []float32, l int) {
	for i := 0; i < l; i++ {
		out[i] = win[i] * in[i]
	}
}

func smplWindowPerc(win *percWindows, in, out []float32, n int, frameMs int, useLongWin bool) {
	win1len, win1 := percWin1Len20ms, win.win1For20ms
	if frameMs == 10 {
		win1len, win1 = percWin1Len10ms, win.win1For10ms
	}
	win3len, win3 := percWin3ShortLen, win.win3Short
	if useLongWin {
		win3len, win3 = percWin3LongLen, win.win3Long
	}
	percMulVec(in, win1, out, win1len)
	mid := n - win1len - percWin3LongLen
	copy(out[win1len:win1len+mid], in[win1len:win1len+mid])
	percMulVec(in[n-percWin3LongLen:], win3, out[n-percWin3LongLen:], win3len)
	if !useLongWin {
		for i := n - percWin3LongLen + percWin3ShortLen; i < n; i++ {
			out[i] = 0.0
		}
	}
}

func percSmthFilt(f []float32, smthcoef []float32) {
	half := percwNfft / 2
	f2smth := f[0]
	for i := 1; i < half; i++ {
		f2new := f[2*i]
		f2smth = f2new + float32(smthcoef[i]*(f2smth-f2new))
		f[2*i] = f2smth
	}
	f[1] = f[1] + float32(smthcoef[half]*(f2smth-f[1]))
	f2smth = f[1]
	for i := half - 1; i > 0; i-- {
		f2new := f[2*i]
		f2smth = f2new + float32(smthcoef[i]*(f2smth-f2new))
		f[2*i] = f2smth
	}
	f[0] = f[0] + float32(smthcoef[0]*(f2smth-f[0]))
}

type percModelState struct {
	buf      [percwNfft]float32
	smthcoef []float32
	windows  *percWindows
	fft      *fftScratch
	bufWin   []float32
	f        []float32
}

func newPercModelState() *percModelState {
	fsStep := (percwFsKhz * 1000.0) / float32(percwNfft)
	smthcoef := make([]float32, percwNfft/2+1)
	for i := range smthcoef {
		w := percMaskSmth * (float32(fsStep*float32(i)) + percMelFcHz) / fsStep
		smthcoef[i] = w / (w + 1.0)
	}
	return &percModelState{
		smthcoef: smthcoef,
		windows:  newPercWindows(),
		fft:      newFftScratch(percwNfft),
		bufWin:   make([]float32, percwNfft),
		f:        make([]float32, percwNfft),
	}
}

func smplPercModel(st *percModelState, xsubfr []float32, xsubfrLen, frameMs int, isLastSubfr bool, lenR int) []float32 {
	r := make([]float32, lenR)
	if xsubfrLen > percwNfft || xsubfrLen < percWinnextWbLongLen-percWinnextWbLen || len(xsubfr) < xsubfrLen {
		return r
	}
	srcOff := xsubfrLen - (percWinnextWbLongLen - percWinnextWbLen)
	keep := percwNfft - xsubfrLen
	copy(st.buf[:keep], st.buf[srcOff:srcOff+keep])
	copy(st.buf[keep:keep+xsubfrLen], xsubfr[:xsubfrLen])

	winlen := percWinprevLen + frameMs*16 + percWin3LongLen
	skip := percwNfft - winlen
	if skip < 0 {
		return r
	}
	clear(st.bufWin)
	smplWindowPerc(st.windows, st.buf[skip:], st.bufWin[skip:], winlen, frameMs, !isLastSubfr)

	rfftForwardOrderedSc(st.bufWin, st.f, st.fft)
	f := st.f
	f[0] = f[0] * f[0]
	f[1] = f[1] * f[1]
	for i := 1; i < percwNfft/2; i++ {
		f[2*i] = float32(f[2*i]*f[2*i]) + float32(f[2*i+1]*f[2*i+1])
		f[2*i+1] = 0.0
	}
	percSmthFilt(f, st.smthcoef)
	rfftBackwardOrderedSc(st.f, st.bufWin, st.fft)

	g := 1.0 / float32(percwNfft)
	for i := 0; i < lenR && i < len(st.bufWin); i++ {
		r[i] = st.bufWin[i] * g
	}
	return r
}

func smplPercAc2a(r []float32, lenR int, percEmph float32, respLen int, reg float32) []float32 {
	a := make([]float32, respLen)
	smplPercAc2aInto(r, lenR, percEmph, respLen, reg, a)
	return a
}

func smplPercAc2aInto(r []float32, lenR int, percEmph float32, respLen int, reg float32, a []float32) {
	if respLen < 2 || respLen > percMaxLResp || lenR < respLen+1 || len(r) < respLen+1 || len(a) < respLen {
		return
	}
	b := [3]float32{percEmph, 1.0 + float32(percEmph*percEmph), percEmph}
	state := [2]float32{r[0], r[1]}
	var rr [percMaxLResp]float32
	percFiltMa2(r[1:], respLen, &b, &state, rr[:])
	var rc [percMaxLResp]float32
	percAc2rc(rr[:], respLen-1, reg, rc[:])
	lpcRc2a(rc[:], respLen-1, a)
}

func percBitrate2pulses(rateKbps float32, coeff *[8]float32) float32 {
	return coeff[0] +
		float32(coeff[1]*rateKbps) +
		float32(float32(coeff[2]*rateKbps)*rateKbps) +
		float32(coeff[3]*powf(rateKbps, 3.0)) +
		float32(coeff[4]*powf(rateKbps, 4.0)) +
		float32(coeff[5]*powf(percE, float32((rateKbps-coeff[6])*coeff[7])))
}

func percBitrate2pulsesHrFec(rateKbps float32, coeff *[8]float32, onePulseRateBps float32) float32 {
	const rateThresKbps float32 = 9.0
	if rateKbps >= rateThresKbps {
		return percBitrate2pulses(rateKbps, coeff)
	}
	if onePulseRateBps >= rateThresKbps*1000.0 {
		return 1.0
	}
	pulsesThres := percBitrate2pulses(rateThresKbps, coeff)
	sc := (rateThresKbps - rateKbps) / (rateThresKbps - onePulseRateBps/1000.0)
	return pulsesThres - float32(sc*(pulsesThres-1.0))
}

type bitrateControllerInputs struct {
	internalSampleRate       int32
	payloadSizeMs            int32
	fecBitRate               int32
	mainBitRate              int32
	complexity               int32
	useFecRateCompensation   int32
	useDtx                   int32
	subFrameImportanceFactor float32
}

type bitrateController struct {
	prevVoiced           int32
	rateContWnrgSmth     float32
	rateContBitrateScale [celpMaxRates]float32
	bitrateDeltaSmth     [celpMaxRates]float32
	rateContBitrate      [celpMaxRates]float32
	adjustmentFactor     [celpMaxRates]float32
}

func newBitrateController() *bitrateController {
	return &bitrateController{adjustmentFactor: [celpMaxRates]float32{1.0, 1.0}}
}

func (b *bitrateController) control(enc *bitrateControllerInputs, dtxSidFrame, codedAsActiveVoice int32, spActProb, nonflatness, voicingStrength float32, voiced int32, wnrg, wnrgNext float32, lowRate, framelen, subfrlen int32) ([celpMaxRates]int16, [celpMaxRates]float32) {
	var bweBitrate int32
	if enc.internalSampleRate > 16000 {
		if lowRate != 0 {
			bweBitrate += 450
		} else {
			bweBitrate += 750
		}
		if enc.payloadSizeMs == 10 {
			bweBitrate += 450
		}
	}

	b.rateContWnrgSmth = b.rateContWnrgSmth + float32(0.6*(wnrg-b.rateContWnrgSmth))

	framelenIdx := 3
	switch enc.payloadSizeMs {
	case 10:
		framelenIdx = 0
	case 20:
		framelenIdx = 1
	case 60:
		framelenIdx = 2
	}

	var maxPulses [celpMaxRates]int16
	var importance [celpMaxRates]float32

	startR := 0
	if enc.fecBitRate == 0 || enc.fecBitRate == enc.mainBitRate {
		startR = 1
	}
	lrIdx := 1
	if lowRate != 0 {
		lrIdx = 0
	}
	if framelen <= 0 || subfrlen <= 0 {
		return maxPulses, importance
	}

	for r := startR; r <= celpIdxMain; r++ {
		bitRate := float32(enc.mainBitRate)
		if r == celpIdxFec {
			bitRate = float32(enc.fecBitRate)
		}
		bitRate = fminf(bitRate, 30000.0)
		rateKbps := (bitRate - float32(bweBitrate)) / 1000.0
		if lowRate == 0 {
			switch enc.complexity {
			case 1, 2:
				rateKbps = float32(rateKbps * 0.9900990)
			case 3, 4:
				rateKbps = float32(rateKbps * 1.0101010)
			}
		}

		var pulsesMax float32
		thr := float32(percRateControlThrsComp5[framelenIdx][lrIdx])
		if bitRate-float32(bweBitrate) < thr {
			pulsesMax = 1.0
		} else {
			coeff := &percRateControlModelComp5[framelenIdx][lrIdx]
			if r == celpIdxFec && lowRate == 0 && enc.useFecRateCompensation != 0 {
				pulsesMax = fmaxf(percBitrate2pulsesHrFec(rateKbps, coeff, thr), 1.0)
			} else {
				pulsesMax = fmaxf(percBitrate2pulses(rateKbps, coeff), 1.0)
			}
		}

		relPulserate := float32(pulsesMax/16.0) * (320.0 / float32(framelen))
		relLog := lnf(relPulserate)
		if b.rateContBitrate[r] != bitRate {
			b.rateContBitrateScale[r] = float32(percRateContScale*relPulserate) * (1.0 + float32(float32(0.4*relLog)*relLog))
			b.rateContBitrate[r] = bitRate
		}

		numsubfrs := framelen / subfrlen
		mpps := 1 + roundF32ToI32(float32(pulsesMax*(1.0+0.5))/float32(numsubfrs))
		if enc.useDtx != 0 && dtxSidFrame != 0 {
			mpps = 0
		} else {
			mpps = roundF32ToI32(float32(mpps) * (0.5 + float32(0.5*sqrtf(spActProb+1e-12))))
			frameType := frameTypeUnvoiced
			if codedAsActiveVoice == 0 {
				frameType = frameTypeBackgroundNoise
			} else if voiced == 1 {
				frameType = frameTypeVoiced
			}
			lr := 0
			if lowRate != 0 {
				lr = 1
			}
			mp := int32(percMaxPulsesPerFrame[lr][frameType]) * framelen / 320
			if numsubfrs != 0 {
				mpps = min(mpps, mp/numsubfrs)
			}
		}
		maxPulses[r] = int16(mpps)

		imp := (wnrg + float32(0.01*wnrgNext)) / (b.rateContWnrgSmth + float32(0.02*wnrgNext) + 1e-12)
		if voiced != 0 {
			if bitRate <= 9000.0 {
				imp = sqrtf(imp + 1e-12)
			}
		} else {
			imp *= 0.9 + float32(0.3*smplSigmoid(nonflatness-2.0))
			imp *= 0.8
		}
		if voiced != b.prevVoiced {
			imp *= 1.1
		}
		imp *= 0.9 + 0.3*1.0/(1.0+float32(float32(25.0*voicingStrength)*voicingStrength))

		impFactor := enc.subFrameImportanceFactor
		switch {
		case impFactor <= 1.0:
			imp *= (1.0 - impFactor) + float32(impFactor*sqrtf(spActProb+1e-12))
		case impFactor <= 2.0:
			impFactor -= 1.0
			imp *= (1.0 - impFactor) + float32(impFactor*spActProb)
		default:
			impFactor -= 2.0
			imp *= (1.0 - impFactor) + float32(float32(impFactor*spActProb)*spActProb)
		}
		imp *= float32(b.adjustmentFactor[r] * b.rateContBitrateScale[r])
		importance[r] = imp
		b.prevVoiced = voiced
	}
	return maxPulses, importance
}
