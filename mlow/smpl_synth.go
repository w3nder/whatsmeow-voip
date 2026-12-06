package mlow

import (
	"math"
)

const (
	smplOrder            = 16
	smplSubfrLen         = 80
	smplIntfLen          = 320
	smplSubfrCount       = 4
	smplLtpHist          = 728
	smplFracStateLen     = 728
	smplVoicedNormGain   = 1.0
	ltpHistLen           = smplLtpHist + smplIntfLen + 64
	smplNlsf2aMaxOrder   = 16
	smplStabilizeMaxLoop = 1000

	smplNlsfWeightWMax float32 = 999.9999
	smplNlsfWeightEps  float32 = 0.0009999999
	smplPiF32          float32 = 3.1415927410125
	smplStabilizeEps   float32 = 9.5367431640625e-07
)

var smplFir16 = [16]float32{
	-0.000006392598606907995,
	0.00011064113641623408,
	-0.0009153038263320923,
	0.0048477197997272015,
	-0.018698347732424736,
	0.05759090930223465,
	-0.15997476875782013,
	0.617045521736145,
	0.6170454621315002,
	-0.15997475385665894,
	0.05759090557694435,
	-0.018698347732424736,
	0.0048477197997272015,
	-0.0009153038263320923,
	0.00011064114369219169,
	-0.0000063925981521606445,
}

func smplNlsfWeightClamp(gap float32) float32 {
	if gap > smplNlsfWeightEps {
		return 1.0 / gap
	}
	return smplNlsfWeightWMax
}

func smplNlsfLaroiaWeights(nlsf []float32, out []float32) {
	var inv [smplOrder + 1]float32
	inv[0] = smplNlsfWeightClamp(nlsf[0])
	prev := nlsf[0]
	for k := 1; k < smplOrder; k++ {
		inv[k] = smplNlsfWeightClamp(nlsf[k] - prev)
		prev = nlsf[k]
	}
	inv[smplOrder] = smplNlsfWeightClamp(smplPiF32 - nlsf[smplOrder-1])
	for k := 0; k < smplOrder; k++ {
		out[k] = inv[k] + inv[k+1]
	}
}

func smplNlsfDecorr(mat, vec, out []float32) {
	var scr [smplOrder]float32
	v0 := vec[0]
	for r := 0; r < smplOrder; r++ {
		scr[r] = float32(v0 * mat[r])
	}
	for c := 1; c < smplOrder && c < len(vec); c++ {
		v := vec[c]
		base := c * smplOrder
		for r := 0; r < smplOrder; r++ {
			scr[r] = scr[r] + float32(mat[base+r]*v)
		}
	}
	copy(out[:smplOrder], scr[:])
}

func smplSynthTablesValid(t *smplSynthTables, stage1, config, grid int) bool {
	if stage1 < 0 || stage1 >= len(t.valtables) || stage1 >= len(t.minSpacing) || len(t.minSpacing[stage1]) < smplOrder+1 {
		return false
	}
	if config < 0 || config >= len(t.valtables[stage1]) {
		return false
	}
	if grid < 0 || grid >= len(t.valtables[stage1][config]) || len(t.valtables[stage1][config][grid]) < smplOrder {
		return false
	}
	if grid == 16 {
		if 1-stage1 < 0 || 1-stage1 >= len(t.grid16W) || len(t.grid16W[1-stage1]) < smplOrder {
			return false
		}
		if stage1 >= len(t.grid16Alpha) || stage1 >= len(t.grid16Matrices) || config >= len(t.grid16Matrices[stage1]) {
			return false
		}
		return len(t.grid16Matrices[stage1][config]) >= smplOrder*smplOrder
	}
	if stage1 >= len(t.centroids) || grid >= len(t.centroids[stage1]) || len(t.centroids[stage1][grid]) < smplOrder {
		return false
	}
	if stage1 >= len(t.matrices) || grid >= len(t.matrices[stage1]) || len(t.matrices[stage1][grid]) < smplOrder {
		return false
	}
	for _, row := range t.matrices[stage1][grid][:smplOrder] {
		if len(row) < smplOrder {
			return false
		}
	}
	return true
}

func smplReconstructNlsf(t *smplSynthTables, stage1, config, grid int, stage2 *[16]int32, prevNlsf []float32) []float32 {
	out := make([]float32, smplOrder)
	if !smplSynthTablesValid(t, stage1, config, grid) {
		copy(out, prevNlsf)
		return out
	}
	val := t.valtables[stage1][config][grid]
	var resid [smplOrder]float32
	for k := range resid {
		sym := stage2[k]
		if sym >= 0 && int(sym) < len(val[k]) {
			resid[k] = val[k][sym]
		}
	}

	if grid == 16 {
		var base [smplOrder]float32
		baseTbl := t.grid16W[1-stage1]
		alpha := t.grid16Alpha[stage1]
		for k := 0; k < smplOrder; k++ {
			var pv float32
			if k < len(prevNlsf) {
				pv = prevNlsf[k]
			}
			base[k] = pv + float32(alpha*(baseTbl[k]-pv))
		}
		var w [smplOrder]float32
		smplNlsfLaroiaWeights(base[:], w[:])
		for k := range w {
			w[k] = float32(math.Sqrt(float64(w[k])))
		}
		var decorr [smplOrder]float32
		smplNlsfDecorr(t.grid16Matrices[stage1][config], resid[:], decorr[:])
		for k := 0; k < smplOrder; k++ {
			out[k] = base[k] + decorr[k]/w[k]
		}
		smplStabilizeNlsf(out, t.minSpacing[stage1])
		return out
	}

	cent := t.centroids[stage1][grid]
	mat := t.matrices[stage1][grid]
	for r := 0; r < smplOrder; r++ {
		acc := float32(2.0 * cent[r])
		for c := 0; c < smplOrder; c++ {
			acc = acc + float32(mat[c][r]*resid[c])
		}
		out[r] = acc
	}
	smplStabilizeNlsf(out, t.minSpacing[stage1])
	return out
}

func smplNlsfArgmin(marg *[smplOrder + 1]float32) (float32, int) {
	m := marg[0]
	idx := 0
	for i := 1; i <= smplOrder; i++ {
		if marg[i] < m {
			m = marg[i]
			idx = i
		}
	}
	return m, idx
}

func smplStabilizeNlsf(nlsf []float32, minSpacing []float32) {
	const l = smplOrder
	var marg [l + 1]float32
	marg[0] = nlsf[0] - minSpacing[0]
	for i := 1; i < l; i++ {
		marg[i] = nlsf[i] - nlsf[i-1] - minSpacing[i]
	}
	marg[l] = smplPiF32 - nlsf[l-1] - minSpacing[l]

	mn, sel := smplNlsfArgmin(&marg)
	loopN := int32(0)
	for mn < 0.0 {
		d := float32(float32(loopN)*smplStabilizeEps) - mn
		switch sel {
		case 0:
			marg[0] += d
			marg[1] -= d
		case l:
			marg[l] += d
			marg[l-1] -= d
		default:
			marg[sel] += d
			half := float32(d * 0.5)
			marg[sel-1] -= half
			marg[sel+1] -= half
		}
		mn, sel = smplNlsfArgmin(&marg)
		if mn < 0.0 {
			loopN++
			if loopN == smplStabilizeMaxLoop {
				break
			}
		}
	}
	nlsf[0] = minSpacing[0] + marg[0]
	run := nlsf[0]
	for i := 1; i < l; i++ {
		run = run + marg[i] + minSpacing[i]
		nlsf[i] = run
	}
}

func smplNlsf2a(nlsf []float32) []float32 {
	order := min(len(nlsf), smplNlsf2aMaxOrder)
	half := order / 2
	var cosv [smplNlsf2aMaxOrder]float64
	for i := 0; i < order; i++ {
		cosv[i] = crCos(float64(nlsf[i]))
	}
	var p, q [smplNlsf2aMaxOrder/2 + 1]float64
	smplNlsfPoly(p[:], cosv[:order], half, 0)
	smplNlsfPoly(q[:], cosv[:order], half, 1)

	a := make([]float32, order+1)
	a[0] = 1.0
	for k := 0; k < half; k++ {
		pt := p[k+1] + p[k]
		qt := q[k+1] - q[k]
		a[k+1] = float32(0.5 * (pt + qt))
		a[order-k] = float32(0.5 * (pt - qt))
	}
	return a
}

func smplNlsfPoly(out, cosv []float64, half, parity int) {
	if half < 1 {
		return
	}
	out[0] = 1.0
	out[1] = float64(-2.0 * cosv[parity])
	for k := 1; k < half; k++ {
		c := float64(-2.0 * cosv[2*k+parity])
		out[k+1] = float64(2.0*out[k-1]) + float64(c*out[k])
		for n := k; n > 1; n-- {
			out[n] = out[n] + (out[n-2] + float64(c*out[n-1]))
		}
		out[1] += c
	}
}

func smplLpcSynthesis(ex, a, out, state []float32) {
	const order = smplOrder
	for n := range ex {
		acc := float64(ex[n])
		for j := 1; j <= order; j++ {
			var prev float64
			if n >= j {
				prev = float64(out[n-j])
			} else {
				prev = float64(state[order+n-j])
			}
			acc = acc - float64(float64(a[j])*prev)
		}
		out[n] = float32(acc)
	}
	if len(out) >= order {
		copy(state[:order], out[len(out)-order:])
	}
}

func smplGainLin(gainQ int32) float64 {
	y := float32(float32(float32(float32(gainQ)*float32(6.103515625e-05))*float32(0.10000000149011612))*float32(27749388.0)) + float32(1064866816.0)
	var i int32
	if y < 2147483648.0 && y > -2147483648.0 {
		i = int32(y)
	} else {
		i = math.MinInt32
	}
	f := math.Float32frombits(uint32(i)) - float32(3.1622775509276835e-09)
	if f < 0.0 {
		f = 0.0
	}
	return float64(f)
}

func smplFloorF32(x float32) float32 {
	i := f64ToI32Sat(float64(x))
	if float32(i) > x {
		i--
	}
	return float32(i)
}

func absF32(x float32) float32 {
	if x < 0.0 {
		return -x
	}
	return x
}

func smplFir8(sig []float32, inBase, outBase, cnt int32) {
	for jj := int32(0); jj < cnt; jj++ {
		var acc float32
		for i := int32(0); i < 8; i++ {
			acc = acc + float32((sig[inBase+jj+i]+sig[inBase+jj+15-i])*smplFir16[i])
		}
		sig[outBase+jj] = acc
	}
}

func smplFracLtp(lag []float32, numSubfr int32, sig []float32, sigEnd, stateLen int32, out []float32) {
	lb := sigEnd - (40*numSubfr - stateLen)
	for sf := int32(0); sf < numSubfr; sf++ {
		fl := smplFloorF32(lag[sf])
		intLag := f64ToI32Sat(float64(fl))
		if float32(intLag) == lag[sf] {
			for k := int32(0); k < 40; k++ {
				sig[lb+k] = sig[lb+k-intLag]
			}
			for k := int32(0); k < 40; k++ {
				out[sf*40+k] = sig[lb+k]
				out[(numSubfr+sf)*40+k] = sig[lb+k-intLag-1] + sig[lb+k-intLag+1]
			}
		} else {
			b := (numSubfr + sf) * 40
			for k := int32(0); k < 40; k++ {
				out[b+k] = sig[lb-intLag-1+k] + sig[lb-intLag+1+k]
			}
			var l10 float32
			for j := int32(0); j < 16; j++ {
				l10 = l10 + float32(sig[lb-9-intLag+j]*smplFir16[j])
			}
			smplFir8(sig, lb-intLag-8, lb, 40)
			var l11 float32
			for j := int32(0); j < 16; j++ {
				l11 = l11 + float32(sig[lb+32-intLag+j]*smplFir16[j])
			}
			for k := int32(0); k < 40; k++ {
				out[sf*40+k] = sig[lb+k]
			}
			out[b] = l10 + sig[lb+1]
			for k := int32(0); k < 38; k++ {
				out[b+1+k] = sig[lb+k] + sig[lb+2+k]
			}
			out[b+39] = l11 + sig[lb+38]
		}
		lb += 40
	}
}

type smplExcGainState struct {
	s0 float32
	s1 float32
}

func smplExcGainApply(subLen int, input []float32, st *smplExcGainState, out []float32, gain float32) {
	if gain != 0.0 {
		s5 := st.s1
		s6 := (s5 + s5) + st.s0
		d := st.s0 - s5
		absD := absF32(d)
		absS6 := absF32(s6)
		mn := absD + gain
		if absS6 < mn {
			mn = absS6
		}
		t := float32(d*mn) / (absD + 1e-12)
		st.s1 = (s6 - t) / 3.0
		st.s0 = (float32(2.0*t) + s6) / 3.0
	}
	if subLen == 0 {
		return
	}
	s0 := st.s0
	for n := 0; n < subLen; n++ {
		out[n] = float32(s0 * input[n])
	}
	s1 := st.s1
	for n := 0; n < subLen; n++ {
		out[n] = out[n] + float32(s1*input[subLen+n])
	}
}

func smplLtpFracGain(normGain float64) float32 {
	return float32(float32(normGain)*float32(-0.16999998688697815)) + float32(0.3499999940395355)
}

func smplLtpSubframePred(hist []float32, histPos int32, lagF, gainFrac float32, gst *smplExcGainState, predOut []float32) {
	var fracOut [2 * 2 * 40]float32
	lags := [2]float32{lagF, lagF}
	smplFracLtp(lags[:], 2, hist, histPos-648, smplFracStateLen, fracOut[:])
	smplExcGainApply(smplSubfrLen, fracOut[:], gst, predOut, gainFrac)
}

type smplPitchSynth struct {
	voiced   bool
	lagSubfr [4]float64
	normGain float64
}

type smplFrameSynth struct {
	lpcState [smplOrder]float32
	ltpHist  []float32
	gst      smplExcGainState
}

func newSmplFrameSynth() *smplFrameSynth {
	return &smplFrameSynth{ltpHist: make([]float32, ltpHistLen)}
}

func synthInternalFrame(t *smplSynthTables, st *smplFrameSynth, stage1, config, grid int, stage2 *[16]int32, prevNlsf []float32, pulses []int32, gainQ *[4]int32, pitch *smplPitchSynth) ([]float32, []float32) {
	nlsf := smplReconstructNlsf(t, stage1, config, grid, stage2, prevNlsf)
	a := smplNlsf2a(nlsf)

	subGain := func(sf int) float64 {
		var gq int32
		if sf < len(gainQ) {
			gq = gainQ[sf]
		}
		return float64(smplGainLin(gq) * smplSubfrLen)
	}

	ex := make([]float32, smplIntfLen)
	for n := 0; n < smplIntfLen; n++ {
		var p int32
		if n < len(pulses) {
			p = pulses[n]
		}
		ex[n] = float32(float64(p) * subGain(n/smplSubfrLen))
	}
	hist := st.ltpHist

	if pitch.voiced {
		const gLtp float32 = 0.949999988079071
		gainFrac := smplLtpFracGain(pitch.normGain)
		predOut := make([]float32, smplSubfrLen)
		st.gst = smplExcGainState{}
		for sf := 0; sf < smplSubfrCount; sf++ {
			lagF := float32(pitch.lagSubfr[sf])
			intLag := f64ToI32Sat(float64(lagF))
			if intLag <= 0 {
				from := sf * smplSubfrLen
				to := (sf + 1) * smplSubfrLen
				copy(hist[smplLtpHist+from:smplLtpHist+to], ex[from:to])
				continue
			}
			exBase := sf * smplSubfrLen
			histPos := int32(smplLtpHist + exBase)
			if int(intLag) < smplSubfrLen {
				for n := int(intLag); n < smplSubfrLen; n++ {
					ex[exBase+n] = ex[exBase+n] + float32(gLtp*ex[exBase+n-int(intLag)])
				}
			}
			smplLtpSubframePred(hist, histPos, lagF, gainFrac, &st.gst, predOut)
			for n := 0; n < smplSubfrLen; n++ {
				ex[exBase+n] += predOut[n]
			}
			copy(hist[histPos:int(histPos)+smplSubfrLen], ex[exBase:exBase+smplSubfrLen])
		}
	} else {
		copy(hist[smplLtpHist:smplLtpHist+smplIntfLen], ex)
	}

	out := make([]float32, smplIntfLen)
	smplLpcSynthesis(ex, a, out, st.lpcState[:])

	copy(hist[0:smplLtpHist], hist[smplIntfLen:smplLtpHist+smplIntfLen])
	for i := smplLtpHist + smplIntfLen; i < ltpHistLen && i < len(hist); i++ {
		hist[i] = 0.0
	}
	return out, nlsf
}

type smplDecoderState struct {
	lstate   smplLsfState
	prevNlsf []float32
	celp     *celpDecState
	harm     *harmPostfilterState
}

func newSmplDecoderState() *smplDecoderState {
	return &smplDecoderState{
		celp: newCelpDecState(),
		harm: newHarmPostfilterState(),
	}
}

type smplDecodeRollback struct {
	lstate   smplLsfState
	prevNlsf []float32
	celp     *celpDecState
}

func newSmplDecodeRollback() *smplDecodeRollback {
	return &smplDecodeRollback{
		prevNlsf: make([]float32, 0, smplOrder),
		celp:     newCelpDecState(),
	}
}

func (r *smplDecodeRollback) save(state *smplDecoderState) {
	r.lstate = state.lstate
	r.prevNlsf = append(r.prevNlsf[:0], state.prevNlsf...)
	r.celp.copyFrom(state.celp)
}

func (r *smplDecodeRollback) restore(state *smplDecoderState) {
	state.lstate = r.lstate
	state.prevNlsf = append(state.prevNlsf[:0], r.prevNlsf...)
	state.celp.copyFrom(r.celp)
}
