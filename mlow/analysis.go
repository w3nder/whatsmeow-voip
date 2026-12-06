package mlow

import "math"

const (
	smplLpcHistLen         = 144
	smplLpcPre             = 96
	smplLsfSurv            = 6
	smplWinnextWbLen       = 32
	smplLsfRdwAdj          = float32(1.1952286)
	smplMainBitRate        = 20000
	smplComplexity         = 8
	smplCelpLowRate        = false
	smplCelpPercRespLen    = 32
	smplCelpFcbSubfrlen    = 80
	smplCelpSubfrPerPacket = 12
	smplPercRLen           = smplCelpPercRespLen + 1
	smplFcbTotSurv20msMax  = 100
	smplEncHpFcornerHz     = float32(35.0)
	smplPercEmphPitch      = float32(-0.82)
	smplPitchPercRespLen   = 17
	smplPitchLagMax        = 320
	smplPitchLookaheadLen  = 7
	smplCelpMain           = 1
)

type smplEncoderState struct {
	hist          []float64
	vadPcm        []int16
	hp            []float32
	x             []float64
	xn            []float32
	hpFull        []float32
	hpCoefsSet    bool
	hpMa          [3]float32
	hpAr          [3]float32
	hpState       [4]float32
	celp          *celpEncoder
	perc          *percModelState
	percPrev      []float32
	bitrate       *bitrateController
	lpcHist       []float32
	prevLsfq      []float32
	prevVoiced    bool
	vad           *smplVadState
	vuv           vuvMode
	hpPitchHist   []float32
	ltpBuf        []float32
	pitchEst      pitchEstState
	pitchEstReady bool
	lpcFft        *fftScratch
}

func newSmplEncoderState() *smplEncoderState {
	return &smplEncoderState{pitchEst: newPitchEstState(), pitchEstReady: true}
}

func unvoicedPitch() smplPitchSynth {
	return smplPitchSynth{}
}

type smplCandidate struct {
	ip       smplInternalParams
	stage1   int32
	grid     int32
	qsym     [16]int32
	pulseVec [smplIntfLen]int32
	gainQ    [4]int32
	pitch    smplPitchSynth
	silent   bool
}

type celpFrameCtx struct {
	celp               *celpEncoder
	perc               *percModelState
	percPrev           *[]float32
	bitrate            *bitrateController
	hpN                []float32
	intf               int
	spActProb          float32
	codedAsActiveVoice bool
	f2                 [smplFLen]float32
	voicingStrength    float32
	vuv                *vuvMode
	hpPitchHist        []float32
	ltpBuf             []float32
	pitchEst           *pitchEstState
	percCorrs          [smplSubfrCount][]float32
	blockLags          [smplSubfrCount][2]float32
}

type frontEndLsf struct {
	a          [smplLpcOrder + 1]float32
	nlsf       [smplLpcOrder]float32
	prevLsfq   []float32
	prevVoiced bool
	intf       int
}

func (fe *frontEndLsf) quantize(synthT *smplSynthTables, voiced int, prevNlsf []float32) (int32, [16]int32, []float32) {
	cond := fe.prevVoiced == (voiced != 0) && fe.intf > 0
	var res lsfQuantResult
	if cond && len(fe.prevLsfq) == smplLpcOrder {
		res = lsfQuantCond(fe.a[:], fe.nlsf[:], fe.prevLsfq, voiced, 0, smplLsfRdwAdj, smplLsfSurv)
	} else {
		res = lsfQuant(fe.a[:], fe.nlsf[:], voiced, 0, smplLsfRdwAdj, smplLsfSurv)
	}
	grid := res.qi[0]
	var stage2 [16]int32
	copy(stage2[:], res.qi[1:smplLpcOrder+1])
	committed := smplReconstructNlsf(synthT, voiced, 0, int(grid), &stage2, prevNlsf)
	return grid, stage2, committed
}

func smplAnalyzeFrameSt(es *smplEncoderState, pcmIn []float32, originalPcm []int16) smplFrameParams {
	need := smplIntfLen * 3
	pcm := pcmIn
	if len(pcm) < need {
		owned := make([]float32, need)
		copy(owned, pcm)
		pcm = owned
	}
	if !es.pitchEstReady {
		es.pitchEst = newPitchEstState()
		es.pitchEstReady = true
	}
	synthT := loadSmplSynthTables()

	var vadPcm []int16
	if len(originalPcm) >= need {
		vadPcm = originalPcm[:need]
	} else {
		if cap(es.vadPcm) < need {
			es.vadPcm = make([]int16, need)
		}
		es.vadPcm = es.vadPcm[:need]
		for i := 0; i < need; i++ {
			v := clampF32(float32(math.Round(float64(float32(pcm[i]*32768.0)))), -32768.0, 32767.0)
			es.vadPcm[i] = int16(f64ToI32Sat(float64(v)))
		}
		vadPcm = es.vadPcm
	}
	if es.vad == nil {
		es.vad = newSmplVadState()
	}
	vad := es.vad.processPacket(vadPcm, smplIntfLen)
	spActProb := vad.vadResults
	codedAsActiveVoice := vad.codedAsActiveVoice
	speechDetected := vad.speechDetected

	if !es.hpCoefsSet {
		es.hpMa, es.hpAr = smplGetHpCoefs(smplEncHpFcornerHz)
		es.hpCoefsSet = true
	}
	es.hp = resizeF32(es.hp, need)
	smplFiltArma2(pcm[:need], need, es.hpMa, es.hpAr, &es.hpState, es.hp)

	es.x = resizeF64(es.x, smplOrder+need)
	if len(es.hist) >= smplOrder {
		copy(es.x[:smplOrder], es.hist[len(es.hist)-smplOrder:])
	}
	for i := 0; i < need; i++ {
		es.x[smplOrder+i] = float64(es.hp[i]) * 32768.0
	}

	shadow := newSmplFrameSynth()
	var prevNlsf []float32
	var lstate smplLsfState

	if es.celp == nil {
		es.celp = newCelpEncoder(smplCelpLowRate, smplCelpPercRespLen, smplCelpFcbSubfrlen, smplCelpSubfrPerPacket)
	}
	if es.perc == nil {
		es.perc = newPercModelState()
	}
	if es.bitrate == nil {
		es.bitrate = newBitrateController()
	}
	if len(es.percPrev) != smplPercRLen {
		es.percPrev = make([]float32, smplPercRLen)
	}

	resLead := smplOrder + smplWinnextWbLen
	es.xn = resizeF32(es.xn, resLead+need)
	if len(es.hist) >= resLead {
		for i := 0; i < resLead; i++ {
			es.xn[i] = float32(es.hist[len(es.hist)-resLead+i] / 32768.0)
		}
	}
	copy(es.xn[resLead:resLead+need], es.hp[:need])

	es.hpFull = resizeF32(es.hpFull, smplLpcHistLen+need+smplWinnextWbLen)
	if len(es.lpcHist) == smplLpcHistLen {
		copy(es.hpFull[:smplLpcHistLen], es.lpcHist)
	}
	copy(es.hpFull[smplLpcHistLen:smplLpcHistLen+need], es.hp[:need])

	hp := es.hp
	x := es.x
	xn := es.xn
	hpFull := es.hpFull

	hpPitchHist := es.hpPitchHist
	if len(hpPitchHist) != smplPitchLagMax {
		hpPitchHist = make([]float32, smplPitchLagMax)
	}
	es.hpPitchHist = nil

	if len(es.ltpBuf) != maxLtpBufLen {
		es.ltpBuf = make([]float32, maxLtpBufLen)
	}

	prevLsfq := es.prevLsfq
	es.prevLsfq = nil
	prevVoiced := es.prevVoiced

	if es.lpcFft == nil {
		es.lpcFft = newLpcFftScratch()
	}

	var internal [3]smplInternalParams
	for f := 0; f < 3; f++ {
		base := smplOrder + f*smplIntfLen
		win := x[base-smplOrder : base+smplIntfLen]
		nbase := resLead + f*smplIntfLen
		winN := xn[nbase-resLead : nbase+smplIntfLen]

		lpcStart := smplLpcHistLen - smplLpcPre + f*smplIntfLen
		var lpcbuf [smplLpcBufLen]float32
		copy(lpcbuf[:], hpFull[lpcStart:lpcStart+smplLpcBufLen])
		windowed := smplWindowLpc20(&lpcbuf, f < 2)
		a, f2 := smplLpcAnalyzeWithF2(&windowed, es.lpcFft)
		nlsf := smplA2nlsf16(a[:])

		cs := &celpFrameCtx{
			celp:               es.celp,
			perc:               es.perc,
			percPrev:           &es.percPrev,
			bitrate:            es.bitrate,
			hpN:                hp,
			intf:               f,
			spActProb:          spActProb[f],
			codedAsActiveVoice: codedAsActiveVoice,
			f2:                 f2,
			vuv:                &es.vuv,
			hpPitchHist:        hpPitchHist,
			ltpBuf:             es.ltpBuf,
			pitchEst:           &es.pitchEst,
		}
		fe := &frontEndLsf{
			a:          a,
			nlsf:       nlsf,
			prevLsfq:   prevLsfq,
			prevVoiced: prevVoiced,
			intf:       f,
		}
		ip, nlsfOut, voicedOut := smplAnalyzeInternal(synthT, shadow, &lstate, f, win, winN, prevNlsf, fe, cs)
		prevNlsf = append([]float32(nil), nlsfOut...)
		prevLsfq = nlsfOut
		prevVoiced = voicedOut
		internal[f] = ip
		if f == 2 {
			es.pitchEst.resetCond()
		}
	}

	tail := smplOrder + smplWinnextWbLen
	es.hist = append(es.hist[:0], x[len(x)-tail:]...)
	es.lpcHist = append(es.lpcHist[:0], hp[need-smplLpcHistLen:need]...)
	copy(hpPitchHist, hp[need-smplPitchLagMax:need])
	es.hpPitchHist = hpPitchHist
	es.prevLsfq = prevLsfq
	es.prevVoiced = prevVoiced

	const toc60ms16k byte = 0x10
	toc := toc60ms16k
	if speechDetected {
		toc = toc60ms16k | 0x40
	} else if codedAsActiveVoice {
		toc = toc60ms16k | 0x02
	}
	return smplFrameParams{
		toc:                toc,
		config:             0,
		codedAsActiveVoice: codedAsActiveVoice,
		internal:           internal,
	}
}

func resizeF32(s []float32, n int) []float32 {
	if cap(s) < n {
		return make([]float32, n)
	}
	s = s[:n]
	clear(s)
	return s
}

func resizeF64(s []float64, n int) []float64 {
	if cap(s) < n {
		return make([]float64, n)
	}
	s = s[:n]
	clear(s)
	return s
}

func commitCandidate(synthT *smplSynthTables, st *smplFrameSynth, cand *smplCandidate, prevNlsf []float32) []float32 {
	if cand.silent {
		nlsf := smplReconstructNlsf(synthT, 0, 0, int(cand.ip.lsf.grid), &cand.ip.lsf.stage2, prevNlsf)
		var pulseVec [smplIntfLen]int32
		synthInternalFrame(synthT, st, 0, 0, int(cand.ip.lsf.grid), &cand.ip.lsf.stage2, prevNlsf, pulseVec[:], &cand.gainQ, &cand.pitch)
		return nlsf
	}
	_, nlsf := synthInternalFrame(synthT, st, int(cand.stage1), 0, int(cand.grid), &cand.qsym, prevNlsf, cand.pulseVec[:], &cand.gainQ, &cand.pitch)
	return nlsf
}

func unpackCelpPulses(out *celpSubframeOut, sf int, pulseVec *[smplIntfLen]int32) {
	n := min(max(int(out.nPulses[smplCelpMain]), 0), celpMaxPulsesPerSf)
	for _, v := range out.pulses[smplCelpMain][:n] {
		sign := 1 + 2*(int32(v)>>15)
		pos := int32(v)*sign - 1
		if pos >= 0 && pos < smplSubfrLen {
			pulseVec[sf*smplSubfrLen+int(pos)] += sign
		}
	}
}

func smplUnvoicedCandidate(synthT *smplSynthTables, win []float64, winN []float32, prevNlsf []float32, fe *frontEndLsf, cs *celpFrameCtx) smplCandidate {
	frame := win[smplOrder:]
	var r0 float64
	for i := range frame {
		r0 = r0 + float64(frame[i]*frame[i])
	}
	if r0 <= 0.0 {
		var flat [smplSubfrCount][17]float32
		for i := range flat {
			flat[i][0] = 1.0
		}
		var zeros [smplIntfLen]float32
		var noLags [smplSubfrCount][2]float32
		runCelpSubframes(cs, &flat, zeros[:], &noLags, &cs.percCorrs, smplPercEmphUv, 0)
		return smplSilentInternal(synthT)
	}

	bgrid, bsym, brec := fe.quantize(synthT, 0, prevNlsf)
	predcoefs, resLpc, interpolIdx := smplLsfInterpolSearch(brec, fe.prevLsfq, winN, cs.codedAsActiveVoice)

	var noLags [smplSubfrCount][2]float32
	celpOut := runCelpSubframes(cs, &predcoefs, resLpc, &noLags, &cs.percCorrs, smplPercEmphUv, 0)

	var pulseVec [smplIntfLen]int32
	var fcbgIdx [4]int32
	for sf := 0; sf < smplSubfrCount; sf++ {
		unpackCelpPulses(&celpOut[sf], sf, &pulseVec)
		fcbgIdx[sf] = int32(celpOut[sf].gainIdx[smplCelpMain])
	}

	var nrgres [4]float32
	for sf := range nrgres {
		res := resLpc[sf*smplSubfrLen : (sf+1)*smplSubfrLen]
		var e float32
		for _, v := range res {
			e = e + float32(v*v)
		}
		nrgres[sf] = e / float32(smplSubfrLen)
	}
	nq := quantNrgRes4(&nrgres)

	pp := smplBuildPulseParams(pulseVec[:])
	gains := smplGainParams{gainMain: nq.frameQi, gainDelta: nq.shapeQi}
	for sf := 0; sf < 4; sf++ {
		if pp.subfr[sf] > 0 {
			gains.nrgRes[sf] = fcbgIdx[sf]
		} else {
			gains.nrgRes[sf] = -1
		}
	}
	return smplCandidate{
		ip: smplInternalParams{
			lsf:    smplLsfParams{stage1: 0, grid: bgrid, stage2: bsym, extra: interpolIdx},
			pulses: pp,
			gains:  gains,
		},
		stage1:   0,
		grid:     bgrid,
		qsym:     bsym,
		pulseVec: pulseVec,
		gainQ:    nq.dbqQ14,
		pitch:    unvoicedPitch(),
	}
}

func runCelpSubframes(cs *celpFrameCtx, predcoefs *[smplSubfrCount][17]float32, resLpc []float32, blockLags *[smplSubfrCount][2]float32, percCorrs *[smplSubfrCount][]float32, emph [2]float32, voiced int32) [smplSubfrCount]celpSubframeOut {
	percWght := percCorrsToWght(percCorrs, emph, smplCelpPercRespLen)
	var outs [smplSubfrCount]celpSubframeOut

	var wnrgs [smplSubfrCount]float32
	for sf := 0; sf < smplSubfrCount; sf++ {
		res := resLpc[sf*smplSubfrLen : (sf+1)*smplSubfrLen]
		const scale float32 = 32768.0
		var s float32
		for _, v := range res {
			a := float32(v * scale)
			s = s + float32(a*a)
		}
		wnrgs[sf] = s
	}

	enc := bitrateControllerInputs{
		internalSampleRate:       16000,
		payloadSizeMs:            60,
		fecBitRate:               0,
		mainBitRate:              smplMainBitRate,
		complexity:               smplComplexity,
		useFecRateCompensation:   0,
		useDtx:                   0,
		subFrameImportanceFactor: 1.0,
	}

	cav := int32(0)
	if cs.codedAsActiveVoice {
		cav = 1
	}
	for sf := 0; sf < smplSubfrCount; sf++ {
		wnrg := wnrgs[sf]
		wnrgNext := wnrgs[sf]
		if sf+1 < smplSubfrCount {
			wnrgNext = wnrgs[sf+1]
		}
		nonflatness := float32(2.0)
		if voiced != 0 {
			nonflatness = 0.0
		}
		maxPulses, importance := cs.bitrate.control(&enc, 0, cav, cs.spActProb, nonflatness, cs.voicingStrength, voiced, wnrg, wnrgNext, 0, 320, 80)
		var numsurv [smplMaxPulsesPerSf]int16
		for i := range numsurv {
			numsurv[i] = 1
		}
		totSurv := int32(1000 * (smplFcbTotSurv20msMax * smplCelpFcbSubfrlen) / (20 * 16000))
		smplDistributeFcbSurv(numsurv[:], int32(maxPulses[1]), totSurv)

		lags := [3]float32{blockLags[sf][0], blockLags[sf][1], blockLags[sf][1]}
		res := resLpc[sf*smplSubfrLen : (sf+1)*smplSubfrLen]
		outs[sf] = cs.celp.encodeSubframe(res, &predcoefs[sf], percWght[sf][:], lags[:], importance, maxPulses, numsurv[:])
	}
	return outs
}

func computePercCorrs(cs *celpFrameCtx) [smplSubfrCount][]float32 {
	const frameMs = 20
	const shorter = 32
	var corrs [smplSubfrCount][]float32
	for sf := 1; sf < smplSubfrCount; sf += 2 {
		start := cs.intf*smplIntfLen + (sf-1)*smplSubfrLen
		xlen := 2*smplSubfrLen + shorter
		xsubfr := make([]float32, xlen)
		for i := 0; i < xlen; i++ {
			idx := start + i
			if idx < len(cs.hpN) {
				xsubfr[i] = cs.hpN[idx]
			}
		}
		isLast := cs.intf == 2 && sf == smplSubfrCount-1
		r := smplPercModel(cs.perc, xsubfr, xlen, frameMs, isLast, smplPercRLen)
		even := make([]float32, smplPercRLen)
		prev := *cs.percPrev
		for i := 0; i < smplPercRLen; i++ {
			var p float32
			if i < len(prev) {
				p = prev[i]
			}
			even[i] = 0.5 * (r[i] + p)
		}
		corrs[sf-1] = even
		*cs.percPrev = append((*cs.percPrev)[:0], r...)
		corrs[sf] = r
	}
	return corrs
}

func percCorrsToWght(corrs *[smplSubfrCount][]float32, emph [2]float32, respLen int) [smplSubfrCount][smplCelpPercRespLen]float32 {
	var out [smplSubfrCount][smplCelpPercRespLen]float32
	e := emph[0]
	if smplCelpLowRate {
		e = emph[1]
	}
	for sf := 0; sf < smplSubfrCount; sf++ {
		if len(corrs[sf]) < smplPercRLen {
			continue
		}
		smplPercAc2aInto(corrs[sf], smplPercRLen, e, respLen, smplPercReg, out[sf][:respLen])
	}
	return out
}

func smplLsfInterpolSearch(brec, prevLsfq []float32, winN []float32, codedAsActiveVoice bool) ([smplSubfrCount][17]float32, []float32, int32) {
	residualFor := func(idx int) ([smplSubfrCount][17]float32, []float32, float32) {
		predcoefs, _ := smplLpcInterpolIdx(brec, prevLsfq, idx, smplNlsf2a)
		res := make([]float32, smplIntfLen)
		var sumRms float32
		for sf := 0; sf < smplSubfrCount; sf++ {
			r := smplAnalysisResidualSubfr(&predcoefs[sf], winN, sf)
			var nrg float32
			for _, v := range r {
				nrg = nrg + float32(v*v)
			}
			sumRms += sqrtf(nrg + 1e-30)
			copy(res[sf*smplSubfrLen:(sf+1)*smplSubfrLen], r[:])
		}
		return predcoefs, res, sumRms
	}
	pc0, res0, rms0 := residualFor(0)
	if !codedAsActiveVoice {
		return pc0, res0, 0
	}
	pc1, res1, rms1 := residualFor(1)
	if rms1 < float32(rms0*0.998) {
		return pc1, res1, 1
	}
	return pc0, res0, 0
}

func smplAnalysisResidualSubfr(aSyn *[17]float32, winN []float32, sf int) [smplSubfrLen]float32 {
	var res [smplSubfrLen]float32
	for n := range res {
		idx := smplOrder + sf*smplSubfrLen + n
		acc := winN[idx]
		for j := 1; j <= smplOrder; j++ {
			acc = acc + float32(aSyn[j]*winN[idx-j])
		}
		res[n] = acc
	}
	return res
}

func smplSilentInternal(synthT *smplSynthTables) smplCandidate {
	var sym [16]int32
	for k := range sym {
		sym[k] = int32(len(synthT.valtables[0][0][0][k]) / 2)
	}
	gm, gd, _ := smplRateControlGains(0.0)
	return smplCandidate{
		ip: smplInternalParams{
			lsf:   smplLsfParams{stage1: 0, grid: 0, stage2: sym, extra: 0},
			gains: smplGainParams{gainMain: gm, gainDelta: gd, nrgRes: [4]int32{-1, -1, -1, -1}},
		},
		qsym:   sym,
		pitch:  unvoicedPitch(),
		silent: true,
	}
}

func smplBuildPulseParams(pulse []int32) smplPulseParams {
	const p3 = 4
	posPer := smplIntfLen / p3
	var pp smplPulseParams
	for sf := 0; sf < p3; sf++ {
		var s int32
		for n := sf * posPer; n < (sf+1)*posPer; n++ {
			v := pulse[n]
			if v < 0 {
				v = -v
			}
			s += v
		}
		pp.subfr[sf] = s
	}
	pp.total = pp.subfr[0] + pp.subfr[1] + pp.subfr[2] + pp.subfr[3]

	var magRuns []int32
	var signs []int32
	for sf := 0; sf < p3; sf++ {
		if pp.subfr[sf] <= 0 {
			continue
		}
		basePos := posPer * sf
		runPos := int32(basePos)
		first := true
		for p := basePos; p < basePos+posPer; p++ {
			magv := pulse[p]
			if magv == 0 {
				continue
			}
			mag := magv
			if mag < 0 {
				mag = -mag
			}
			var m int32
			if first {
				m = int32(p - basePos)
			} else {
				m = int32(p) - runPos
			}
			magRuns = append(magRuns, m)
			runPos = int32(p)
			for k := int32(1); k < mag; k++ {
				magRuns = append(magRuns, 0)
			}
			if magv < 0 {
				signs = append(signs, -1)
			} else {
				signs = append(signs, 1)
			}
			first = false
		}
	}
	pp.magRuns = magRuns

	numPos := len(signs)
	var signSyms []smplRawSym
	for p := 0; p < numPos; {
		nbits := min(numPos-p, 15)
		var sym uint32
		for q := 0; q < nbits; q++ {
			if signs[p+q] > 0 {
				sym |= 1 << uint32(nbits-1-q)
			}
		}
		signSyms = append(signSyms, smplRawSym{sym: sym, nbits: uint32(nbits)})
		p += nbits
	}
	pp.signSyms = signSyms
	return pp
}

func smplRateControlGains(targetLinear float64) (int32, int32, int32) {
	cc := loadCcTables()
	cb1 := cc.nrgStep(2)
	bestD := float64(0)
	haveBest := false
	var bgm, bgd, bgq int32
	for gm := int32(0); gm < 84; gm++ {
		base7 := gm*cb1 - 0x154000
		for gd := int32(0); gd < 98; gd++ {
			cbv := cc.gainReconValue(true, 4*gd)
			gq := base7 + (cbv << 4)
			d := smplGainLin(gq) - targetLinear
			if d < 0 {
				d = -d
			}
			if !haveBest || d < bestD {
				bestD = d
				haveBest = true
				bgm, bgd, bgq = gm, gd, gq
			}
		}
	}
	return bgm, bgd, bgq
}

func buildLtpBuf(cs *celpFrameCtx, percCorrs *[smplSubfrCount][]float32) {
	respPitch := percCorrsToWght(percCorrs, [2]float32{smplPercEmphPitch, smplPercEmphPitch}, smplPitchPercRespLen)
	maxLen := maxLtpBufLen
	look := smplPitchLookaheadLen
	framelen := smplIntfLen
	keep := maxLen - framelen - look
	copy(cs.ltpBuf[0:keep], cs.ltpBuf[framelen:framelen+keep])
	frameStart := cs.intf*smplIntfLen - smplWinnextWbLen
	hist := smplPitchLagMax
	sample := func(rel int) float32 {
		idx := frameStart + rel
		if idx >= 0 {
			if idx < len(cs.hpN) {
				return cs.hpN[idx]
			}
			return 0.0
		}
		if len(cs.hpPitchHist) == hist {
			k := idx + hist
			if k >= 0 {
				return cs.hpPitchHist[k]
			}
		}
		return 0.0
	}
	wOrigin := maxLen - smplSubfrCount*smplSubfrLen - look
	for i := 0; i < smplSubfrCount; i++ {
		coef := &respPitch[i]
		for n := 0; n < smplSubfrLen; n++ {
			pos := i*smplSubfrLen + n
			res := sample(pos)
			for j := 1; j < smplPitchPercRespLen; j++ {
				res = res + float32(coef[j]*sample(pos-j))
			}
			cs.ltpBuf[wOrigin+i*smplSubfrLen+n] = res
		}
	}
	coef := &respPitch[smplSubfrCount-1]
	for n := 0; n < look; n++ {
		pos := framelen + n
		res := sample(pos)
		for j := 1; j < smplPitchPercRespLen; j++ {
			res = res + float32(coef[j]*sample(pos-j))
		}
		cs.ltpBuf[maxLen-look+n] = res
	}
}

func smplAnalyzeInternal(synthT *smplSynthTables, st *smplFrameSynth, lstate *smplLsfState, intf int, win []float64, winN []float32, prevNlsf []float32, fe *frontEndLsf, cs *celpFrameCtx) (smplInternalParams, []float32, bool) {
	cs.percCorrs = computePercCorrs(cs)
	buildLtpBuf(cs, &cs.percCorrs)
	f2 := cs.f2
	pr := smplPitch(cs.pitchEst, cs.ltpBuf, &f2, cs.codedAsActiveVoice)
	lags8 := pr.lags
	lagSamples := pr.lags[0]
	vstr := smplGetSignalMode(pr.pitchcorr, lags8[:], pr.avgLag, pr.harmStrength, &f2, cs.spActProb, cs.vuv)
	cs.voicingStrength = vstr
	isVoicedDecision := vstr > 0.0 && cs.codedAsActiveVoice
	if isVoicedDecision {
		lstate.prevLagSamples = lagSamples
	} else {
		lstate.prevLagSamples = 0.0
	}
	if !isVoicedDecision {
		cs.pitchEst.resetCond()
		lags8 = [numSubframes]float32{}
	}

	voicedLstate := *lstate
	smplAdvanceLsfState(&voicedLstate, intf, 1)

	var chosen smplCandidate
	isVoiced := false
	if isVoicedDecision {
		vd := smplVoicedDecisionForLag(pr.blocksegIdx, &pr.laginds, cs, &lags8)
		chosen = smplVoicedCandidate(synthT, winN, prevNlsf, fe, cs, &vd)
		isVoiced = true
	} else {
		chosen = smplUnvoicedCandidate(synthT, win, winN, prevNlsf, fe, cs)
	}
	committedNlsf := commitCandidate(synthT, st, &chosen, prevNlsf)
	if chosen.stage1 == 1 {
		*lstate = voicedLstate
		smplReplayPitchState(lstate, 4, chosen.ip.pulses.subfr, &chosen.ip.pitch)
	} else {
		smplAdvanceLsfState(lstate, intf, chosen.stage1)
	}
	return chosen.ip, committedNlsf, isVoiced
}

func smplReplayPitchState(st *smplLsfState, p3 int, subfrCounts [4]int32, pp *smplPitchParams) {
	for sf := 0; sf < min(p3, 4); sf++ {
		st.prevGainIdx = pp.gainIdx[sf]
		if subfrCounts[sf] > 0 {
			st.prevFiltIdx = pp.filtIdx[sf]
		}
	}
	nblk, nidx := smplLagsPredictorAfter(loadPitchTables(), pp.blocksegIdx, &pp.laginds)
	st.prevLagblk = nblk
	st.prevLagidx = nidx
}

type smplVoicedDecision struct {
	pp    smplPitchParams
	pitch smplPitchSynth
}

func smplVoicedDecisionForLag(blocksegIdx int, laginds *[numSubframes]int32, cs *celpFrameCtx, lags8 *[numSubframes]float32) smplVoicedDecision {
	var blockLags8 [numSubframes]float32
	for b := 0; b < numSubframes; b++ {
		blockLags8[b] = fminf(float32(float32(laginds[b])*0.5)+32.0, 320.0)
	}
	*lags8 = blockLags8
	for sf := 0; sf < smplSubfrCount; sf++ {
		cs.blockLags[sf] = [2]float32{blockLags8[2*sf], blockLags8[2*sf+1]}
	}
	var sum float32
	for _, v := range blockLags8 {
		sum += v
	}
	meanLag := sum / 8.0
	pp := smplPitchParams{
		gainIdx:     [4]int32{5, 5, 5, 5},
		blocksegIdx: blocksegIdx,
		laginds:     *laginds,
	}
	ml := float64(meanLag)
	return smplVoicedDecision{
		pp: pp,
		pitch: smplPitchSynth{
			voiced:   true,
			lagSubfr: [4]float64{ml, ml, ml, ml},
			normGain: smplVoicedNormGain,
		},
	}
}

func smplVoicedCandidate(synthT *smplSynthTables, winN []float32, prevNlsf []float32, fe *frontEndLsf, cs *celpFrameCtx, vd *smplVoicedDecision) smplCandidate {
	var gainQ [4]int32
	bgrid, bsym, brec := fe.quantize(synthT, 1, prevNlsf)
	predcoefs, _ := smplLpcInterpol(brec, fe.prevLsfq, smplNlsf2a)
	resLpc := make([]float32, smplIntfLen)
	for sf := 0; sf < smplSubfrCount; sf++ {
		r := smplAnalysisResidualSubfr(&predcoefs[sf], winN, sf)
		copy(resLpc[sf*smplSubfrLen:(sf+1)*smplSubfrLen], r[:])
	}
	blockLags := cs.blockLags
	celpOut := runCelpSubframes(cs, &predcoefs, resLpc, &blockLags, &cs.percCorrs, smplPercEmphV, 1)

	var pulseVec [smplIntfLen]int32
	var acbg, fcbg [4]int32
	for sf := 0; sf < smplSubfrCount; sf++ {
		out := &celpOut[sf]
		unpackCelpPulses(out, sf, &pulseVec)
		acbg[sf] = min(max(int32(out.acbIdx[smplCelpMain]), 0), 15)
		fcbg[sf] = max(int32(out.gainIdx[smplCelpMain]), 0)
	}
	ppPulses := smplBuildPulseParams(pulseVec[:])
	pp := vd.pp
	pp.gainIdx = acbg
	for sf := 0; sf < 4; sf++ {
		if ppPulses.subfr[sf] > 0 {
			pp.filtIdx[sf] = fcbg[sf]
		} else {
			pp.filtIdx[sf] = -1
		}
	}
	return smplCandidate{
		ip: smplInternalParams{
			lsf:    smplLsfParams{stage1: 1, grid: bgrid, stage2: bsym, extra: 0},
			pulses: ppPulses,
			pitch:  pp,
		},
		stage1:   1,
		grid:     bgrid,
		qsym:     bsym,
		pulseVec: pulseVec,
		gainQ:    gainQ,
		pitch:    vd.pitch,
	}
}
