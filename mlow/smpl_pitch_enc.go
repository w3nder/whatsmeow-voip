package mlow

import "math"

const (
	peFsKhz            int32   = 16
	peStage1FsKhz      int32   = 8
	peCoarseFsKhz      int32   = 16
	peTotInterpDelay   int32   = 6
	peMinpitchMs       int32   = 2
	peMaxpitchMs       int32   = 20
	peMinpitchLen      int32   = peMinpitchMs * peFsKhz
	peMaxpitchLen      int32   = peMaxpitchMs * peFsKhz
	peMinpitchStage1   int32   = peMinpitchMs*peStage1FsKhz - peTotInterpDelay
	peMaxpitchStage1   int32   = peMaxpitchMs*peStage1FsKhz + peTotInterpDelay
	pePitchDeltawght   float32 = 0.3
	pePitchShortwght1  float32 = 0.04
	peSpecHarmBias     float32 = 2.5
	pePrevwght         float32 = 0.7
	pePrevwghtSpan     float32 = 0.15
	peRatewghtHr       float32 = 0.022
	peRatewghtLr       float32 = 0.028
	peLagSubfrlen      int32   = 40
	peLagSubfrlenStg1  int32   = peStage1FsKhz * peLagSubfrlen / peFsKhz
	pePitchblockMs     int32   = 2
	pePitchLookahead           = 7
	maxLtpBufLen               = 659
	pePitchDownsampDly         = 7
	pePitchInterpDlyC          = 4
	pePitchblock               = int(pePitchblockMs * peFsKhz)
	peNumLagsStage1            = int(peMaxpitchStage1 - peMinpitchStage1 + 1)
	peNumlagsCoarse            = int(peCoarseFsKhz * (peMaxpitchMs - peMinpitchMs))
	peNumlagsFs                = int(peFsKhz * (peMaxpitchMs - peMinpitchMs))
	peNumstates1               = 24
	peLowComplexity            = false
	peLowRate                  = false
	peMaxSeglen                = 4
	peLagindCacheLen           = numSubframes * peMaxSeglen * pitchNumBlocks
	peHarmUndef        float32 = -10000.0
	peHarmCacheLen             = 50
	peBlocksize        int32   = pePitchblockMs * peFsKhz * 2
)

var peDownsampFilt = [2*pePitchDownsampDly + 1]float32{
	-0.045472838, 0.0, 0.06366198, 0.0, -0.10610329, 0.0, 0.31830987, 0.5,
	0.31830987, 0.0, -0.10610329, 0.0, 0.06366198, 0.0, -0.045472838,
}

var peInterpolFiltC = [2 * pePitchInterpDlyC]float32{
	-0.0024414062, 0.023925781, -0.119628906, 0.59814453, 0.59814453, -0.119628906, 0.023925783, -0.0024414062,
}

type pitchEstState struct {
	prevLag       float32
	prevPitchCorr float32
	prevLagblk    int32
	prevLagidx    int32
}

func newPitchEstState() pitchEstState {
	return pitchEstState{prevLagblk: -1, prevLagidx: -1}
}

func (s *pitchEstState) resetCond() {
	s.prevLagblk = -1
	s.prevLagidx = -1
}

type pitchResult struct {
	pitchcorr    float32
	lags         [numSubframes]float32
	laginds      [numSubframes]int32
	avgLag       float32
	harmStrength float32
	blocksegIdx  int
}

type pitchSearch struct {
	survivors      int
	lowComplexity  bool
	lowRate        bool
	previousWeight float32
	deltaWeight    float32
}

func pePitchHpFilter(x []float32, out []float32) {
	n := len(x)
	var stateMa float32
	for i := 0; i < n; i++ {
		out[i] = x[i] - stateMa
		stateMa = x[i]
	}
	ar1 := float32(0.96)
	ar12 := ar1 * ar1
	ar13 := ar1 * ar12
	ar14 := ar1 * ar13
	ar15 := ar1 * ar14
	var ytmp float32
	idx := 0
	for idx+4 < n {
		x0 := out[idx]
		x1 := out[idx+1]
		x2 := out[idx+2]
		x3 := out[idx+3]
		x4 := out[idx+4]
		out[idx+4] = x4 + float32(ar1*x3) + float32(ar12*x2) + float32(ar13*x1) + float32(ar14*x0) + float32(ar15*ytmp)
		out[idx] = x0 + float32(ar1*ytmp)
		out[idx+1] = x1 + float32(ar1*x0) + float32(ar12*ytmp)
		out[idx+2] = x2 + float32(ar1*x1) + float32(ar12*x0) + float32(ar13*ytmp)
		out[idx+3] = x3 + float32(ar1*x2) + float32(ar12*x1) + float32(ar13*x0) + float32(ar14*ytmp)
		ytmp = out[idx+4]
		idx += 5
	}
	for idx < n {
		ytmp = out[idx] + float32(ytmp*ar1)
		out[idx] = ytmp
		idx++
	}
}

func pePitchDownsample(in []float32, l int, out []float32) int {
	d := pePitchDownsampDly
	n := (l - 2*d) / 2
	for j := 0; j < n; j++ {
		tmp := float32(in[2*j+d] * peDownsampFilt[d])
		for i := 0; i < d; i += 2 {
			tmp = tmp + float32((in[2*j+i]+in[2*j+2*d-i])*peDownsampFilt[i])
		}
		out[j] = tmp
	}
	return n
}

func peUpsampECore(buf []float32, xEnd, yEnd, n int) {
	xi, yi := xEnd, yEnd
	for k := 0; k < n; k++ {
		buf[yi] = float32((buf[xi] + buf[xi+1]) * 0.5)
		yi--
		buf[yi] = buf[xi]
		yi--
		xi--
	}
}

func peUpsampCCore(buf []float32, xEnd, yEnd, n int) {
	xi, yi := xEnd, yEnd
	for k := 0; k < n; k++ {
		var tmp float32
		for j := 0; j < pePitchInterpDlyC; j++ {
			a := buf[xi+j-(pePitchInterpDlyC-1)]
			b := buf[xi+pePitchInterpDlyC-j]
			tmp = tmp + float32((a+b)*peInterpolFiltC[j])
		}
		buf[yi] = tmp
		yi--
		buf[yi] = buf[xi]
		yi--
		xi--
	}
}

func peNrg(x []float32) float32 {
	var s float32
	for _, v := range x {
		s = s + float32(v*v)
	}
	return s
}

func peGetMaxi(x []float32) int {
	bi := 0
	best := x[0]
	for n := 1; n < len(x); n++ {
		if x[n] > best {
			best = x[n]
			bi = n
		}
	}
	return bi
}

func peGetMaxiK(x []float32, k int) []int {
	taken := make([]bool, len(x))
	out := make([]int, 0, k)
	for range k {
		bi := -1
		best := float32(-math.MaxFloat32)
		for n := range x {
			if !taken[n] && (bi < 0 || x[n] > best) {
				best = x[n]
				bi = n
			}
		}
		if bi < 0 {
			break
		}
		taken[bi] = true
		out = append(out, bi)
	}
	return out
}

func peCalcE1Inner(ltpbuf []float32, t int, minpitch, maxpitch int32, lagSubfrlen int) []float32 {
	numlags := int(maxpitch - minpitch + 1)
	reg0 := t - int(minpitch)
	e1 := make([]float32, numlags)
	e1[0] = fmaxf(peNrg(ltpbuf[reg0:reg0+lagSubfrlen]), 1e-9)
	for i := 1; i < numlags; i++ {
		rm := ltpbuf[reg0-i]
		rs := ltpbuf[reg0+lagSubfrlen-i]
		e1[i] = fmaxf(float32(float32(e1[i-1]+float32(rm*rm))-float32(rs*rs)), 1e-9)
	}
	return e1
}

func peCalcE1Extended(ltpbuf []float32, ltpbufLen, numsubfrs int, minpitch, maxpitch int32, lagSubfrlen int) []float32 {
	maxpitchExt := maxpitch + int32(numsubfrs-1)*int32(lagSubfrlen)
	t := ltpbufLen - lagSubfrlen
	return peCalcE1Inner(ltpbuf, t, minpitch, maxpitchExt, lagSubfrlen)
}

func peDotProd(a, b []float32, n int) float32 {
	var r float32
	for i := 0; i < n; i++ {
		r = r + float32(a[i]*b[i])
	}
	return r
}

func peCalcCE2(c, e2, ltpbuf []float32, ltpbufLen, numsubfrs int) {
	t := ltpbufLen - int(peLagSubfrlenStg1)*numsubfrs
	for sf := 0; sf < numsubfrs; sf++ {
		tgt := ltpbuf[t : t+20]
		reg0 := t - int(peMinpitchStage1)
		for i := 0; i < peNumLagsStage1; i++ {
			c[sf*peNumLagsStage1+i] = peDotProd(tgt, ltpbuf[reg0-i:reg0-i+20], 20)
		}
		t += int(peLagSubfrlenStg1)
		e2[sf] = fmaxf(peDotProd(tgt, tgt, 20), 1e-9)
	}
}

func peUpsampEFast(buf []float32, numsubfrs int, minpitch *int32, numlags *int) {
	nin := *numlags
	nout := (nin - 1) * 2
	for sf := numsubfrs - 1; sf >= 0; sf-- {
		peUpsampECore(buf, sf*nin+nin-2, sf*nout+nout-1, nin-1)
	}
	*numlags = nout
	*minpitch *= 2
}

func peUpsampCFast(buf []float32, numsubfrs int, minpitch *int32, numlags *int) {
	nin := *numlags
	nout := (nin - pePitchInterpDlyC) * 2
	for sf := numsubfrs - 1; sf >= 0; sf-- {
		peUpsampCCore(buf, sf*nin+nin-1-pePitchInterpDlyC, sf*nout+nout-1, nin-(pePitchInterpDlyC*2-1))
	}
	*numlags = nout
	*minpitch *= 2
}

func peLagindCacheSlot(startSf, seglen, block int) int {
	if startSf >= numSubframes || seglen == 0 || seglen > peMaxSeglen || block >= pitchNumBlocks {
		return -1
	}
	return (startSf*peMaxSeglen+(seglen-1))*pitchNumBlocks + block
}

func peDotProd40(a, b []float32) float32 {
	return peDotProd(a, b, 40)
}

func peSumdeltas(laginds []int32, numsubfrs int) int32 {
	var ret int32
	for i := 1; i < numsubfrs; i++ {
		d := laginds[i] - laginds[i-1]
		if d < 0 {
			d = -d
		}
		ret += d
	}
	return ret
}

func peEcEncodeBits(fl, fh, ft uint32) float32 {
	p := (float32(fh) - float32(fl)) / float32(ft)
	if p <= 0.0 {
		return 0.0
	}
	return -log2f(p)
}

type peLagSink interface {
	symbol(fl, fh, ft uint32)
	uniform(fl, fh, ft uint32)
}

type peBitCounter struct {
	bits float32
}

func (b *peBitCounter) symbol(fl, fh, ft uint32) {
	b.bits += peEcEncodeBits(fl, fh, ft)
}

func (b *peBitCounter) uniform(fl, fh, ft uint32) {
	b.bits += 6.0
}

type peWireSink struct {
	enc *RangeEncoder
}

func (w peWireSink) symbol(fl, fh, ft uint32) {
	w.enc.Encode(fl, fh, ft)
}

func (w peWireSink) uniform(fl, fh, ft uint32) {
	w.enc.Encode(fl, fh, ft)
}

func peWalkLags(tab *pitchTables, sink peLagSink, blocksegsIx int, laginds []int32, prevLagblk, prevLagidx int32, mode int) bool {
	if blocksegsIx < 0 || blocksegsIx >= len(tab.blocksegs) || blocksegsIx >= len(tab.blocksegs2idx) || mode < 0 || mode >= len(tab.deltaLagCmfs) {
		return false
	}
	ixJulia := tab.blocksegs2idx[blocksegsIx]
	pblockseg := &tab.blocksegs[blocksegsIx]
	if pblockseg.nblocks < 1 || len(pblockseg.blocks) < pblockseg.nblocks || len(pblockseg.seglens) < pblockseg.nblocks {
		return false
	}
	if prevLagblk < 0 {
		cmf := tab.blocksegIdxCmf
		if ixJulia < 1 || ixJulia >= len(cmf) || len(tab.blocksegs) >= len(cmf) {
			return false
		}
		sink.symbol(cmf[ixJulia-1], cmf[ixJulia], cmf[len(tab.blocksegs)])
	} else {
		if int(prevLagblk) >= len(tab.blockTransitionCmf) {
			return false
		}
		cmf := tab.blockTransitionCmf[prevLagblk]
		b0 := pblockseg.blocks[0]
		if b0 < 0 || b0+1 >= len(cmf) || pitchNumBlocks >= len(cmf) || b0 >= len(tab.firstblockRange) {
			return false
		}
		sink.symbol(cmf[b0], cmf[b0+1], cmf[pitchNumBlocks])
		startIx := tab.firstblockRange[b0][0]
		cmfLen := tab.firstblockRange[b0][1] - tab.firstblockRange[b0][0] + 1
		if startIx < 0 || startIx+cmfLen >= len(tab.blocksegIdxCmf) {
			return false
		}
		sub := tab.blocksegIdxCmf[startIx:]
		lo := ixJulia - startIx - 1
		hi := ixJulia - startIx
		if lo < 0 || hi > cmfLen {
			return false
		}
		sink.symbol(sub[lo]-sub[0], sub[hi]-sub[0], sub[cmfLen]-sub[0])
	}

	blk := int32(pblockseg.blocks[0])
	deltaBlk := blk - prevLagblk
	startSeg := 0
	lagindsIx := 0
	if !(prevLagblk > -1 && deltaBlk >= -1 && deltaBlk <= 2) {
		idxMod := uint32(laginds[lagindsIx] - blk*peBlocksize)
		sink.uniform(idxMod, idxMod+1, uint32(peBlocksize))
		prevLagblk = blk
		prevLagidx = laginds[lagindsIx]
		lagindsIx += pblockseg.seglens[0]
		startSeg = 1
	}
	deltaLagCmf := tab.deltaLagCmfs[mode]
	for k := startSeg; k < pblockseg.nblocks; k++ {
		if lagindsIx >= len(laginds) {
			return false
		}
		blk = int32(pblockseg.blocks[k])
		idx := laginds[lagindsIx]
		lagindsIx += pblockseg.seglens[k]
		deltaBlk = blk - prevLagblk
		deltaIdx := idx - prevLagidx
		prevLagidxMod := prevLagidx - prevLagblk*peBlocksize
		deltaRangeStart := -prevLagidxMod + deltaBlk*peBlocksize
		cmfBase := int(deltaRangeStart + 2*peBlocksize - 1)
		ix := int(deltaIdx - deltaRangeStart)
		if cmfBase < 0 || ix < 0 || cmfBase+ix+1 >= len(deltaLagCmf) || cmfBase+int(peBlocksize) >= len(deltaLagCmf) {
			return false
		}
		p0 := deltaLagCmf[cmfBase]
		sink.symbol(deltaLagCmf[cmfBase+ix]-p0, deltaLagCmf[cmfBase+ix+1]-p0, deltaLagCmf[cmfBase+int(peBlocksize)]-p0)
		prevLagblk = blk
		prevLagidx = idx
	}
	return true
}

func peEncodeLagsBits(tab *pitchTables, blocksegsIx int, laginds []int32, prevLagblk, prevLagidx int32, mode int) float32 {
	var c peBitCounter
	peWalkLags(tab, &c, blocksegsIx, laginds, prevLagblk, prevLagidx, mode)
	return c.bits
}

func smplEncodeLagsWire(tab *pitchTables, enc *RangeEncoder, blocksegsIx int, laginds *[numSubframes]int32, prevLagblk, prevLagidx int32, mode int) {
	if !peWalkLags(tab, peWireSink{enc: enc}, blocksegsIx, laginds[:], prevLagblk, prevLagidx, mode) {
		enc.err = -1
	}
}

func smplLagsPredictorAfter(tab *pitchTables, blocksegsIx int, laginds *[numSubframes]int32) (int32, int32) {
	if blocksegsIx < 0 || blocksegsIx >= len(tab.blocksegs) {
		return -1, -1
	}
	pb := &tab.blocksegs[blocksegsIx]
	if pb.nblocks < 1 || pb.nblocks > len(pb.blocks) {
		return -1, -1
	}
	return int32(pb.blocks[pb.nblocks-1]), laginds[numSubframes-1]
}

func peSpectralHarmonicityCached(avgLag float32, f2w *[smplFLen]float32, cache []float32, reset bool) float32 {
	if reset {
		for i := range cache {
			cache[i] = peHarmUndef
		}
	}
	harmIx, _, _ := smHarmIndex(avgLag)
	if harmIx < 0 || int(harmIx) >= len(cache) {
		return harmStrengthAt(avgLag, f2w)
	}
	if cache[harmIx] > peHarmUndef {
		return cache[harmIx]
	}
	hs := harmStrengthAt(avgLag, f2w)
	cache[harmIx] = hs
	return hs
}

func smplPitch(st *pitchEstState, ltpBuf []float32, f2 *[smplFLen]float32, codedAsActiveVoice bool) pitchResult {
	return pitchWithSearch(st, ltpBuf, f2, codedAsActiveVoice, pitchSearch{
		survivors:      peNumstates1,
		lowComplexity:  peLowComplexity,
		lowRate:        peLowRate,
		previousWeight: pePrevwght,
		deltaWeight:    pePitchDeltawght,
	})
}

func pitchWithSearch(st *pitchEstState, ltpBuf []float32, f2 *[smplFLen]float32, codedAsActiveVoice bool, search pitchSearch) pitchResult {
	tab := loadPitchTables()
	const numsubfrs = numSubframes
	const l = maxLtpBufLen
	const look = pePitchLookahead

	if !codedAsActiveVoice || len(ltpBuf) < l {
		minLag := float32(peMinpitchMs * peFsKhz)
		st.prevLag = 0.0
		st.prevPitchCorr = 0.0
		st.prevLagblk = -1
		st.prevLagidx = -1
		var r pitchResult
		for i := range r.lags {
			r.lags[i] = minLag
		}
		r.avgLag = minLag
		return r
	}

	const offset = pePitchDownsampDly
	stage1 := make([]float32, l+offset+64)
	pePitchHpFilter(ltpBuf[:l], stage1[offset:offset+l])
	const hpLen = l - look
	ltpBufHp := stage1[offset : offset+hpLen]

	stage1Ds := make([]float32, (l+offset)/2+8)
	stage1Len := pePitchDownsample(stage1, l+offset, stage1Ds)

	numlags0 := peNumLagsStage1
	e1 := peCalcE1Extended(stage1Ds, stage1Len, numsubfrs, peMinpitchStage1, peMaxpitchStage1, int(peLagSubfrlenStg1))
	var e2 [numSubframes]float32
	capN := int(2*peFsKhz/peStage1FsKhz)*peNumLagsStage1*numsubfrs + 64
	c := make([]float32, capN)
	e := make([]float32, capN)
	peCalcCE2(c[:numlags0*numsubfrs], e2[:], stage1Ds, stage1Len, numsubfrs)

	numlags := numlags0
	for sf := 0; sf < numsubfrs; sf++ {
		sqrtE2 := sqrtf(e2[sf] + 1e-30)
		e1Sf := e1[(numsubfrs-1-sf)*int(peLagSubfrlenStg1):]
		for i := 0; i < numlags; i++ {
			sqrtE1 := sqrtf(e1Sf[i] + 1e-30)
			tmp := 0.5 * (sqrtE1 + sqrtE2)
			e[sf*numlags+i] = float32(tmp * tmp)
		}
	}

	minpitchC, numlagsC := peMinpitchStage1, numlags
	minpitchE, numlagsE := peMinpitchStage1, numlags
	if search.lowComplexity {
		peUpsampEFast(c, numsubfrs, &minpitchC, &numlagsC)
	} else {
		peUpsampCFast(c, numsubfrs, &minpitchC, &numlagsC)
	}
	peUpsampEFast(e, numsubfrs, &minpitchE, &numlagsE)

	minpitchCoarse := peCoarseFsKhz * peMinpitchMs
	numlagsCoarse := peNumlagsCoarse
	offsetC0 := int(minpitchCoarse - minpitchC)
	offsetE0 := int(minpitchCoarse - minpitchE)

	h := make([]float32, numlagsCoarse*numsubfrs*2+64)
	for sf := 0; sf < numsubfrs; sf++ {
		for i := 0; i < numlagsCoarse; i++ {
			h[sf*numlagsCoarse+i] = c[sf*numlagsC+offsetC0+i] / e[sf*numlagsE+offsetE0+i]
		}
	}

	pitchblockCoarse := int(pePitchblockMs * peCoarseFsKhz)
	var hblk [numSubframes][pitchNumBlocks]float32
	for sf := 0; sf < numsubfrs; sf++ {
		for block := 0; block < pitchNumBlocks; block++ {
			base := sf*numlagsCoarse + block*pitchblockCoarse
			hblk[sf][block] = smplMaximum(h[base : base+pitchblockCoarse])
		}
	}

	blocksizeFs := pePitchblock * 2
	reductionFactor := float32(0.7)
	pitchDeltawght := search.deltaWeight / float32(blocksizeFs)
	var sfWght [numSubframes]float32
	{
		var sumE2 float32
		for sf := 0; sf < numsubfrs; sf++ {
			sumE2 += e2[sf]
		}
		for sf := 0; sf < numsubfrs; sf++ {
			sfWght[sf] = e2[sf] / sumE2
		}
	}
	numBt := len(tab.blocktracks)
	utils := make([]float32, numBt)
	for i := 0; i < numBt; i++ {
		bt := &tab.blocktracks[i]
		var corr float32
		for sf := 0; sf < numsubfrs; sf++ {
			corr = corr + float32(hblk[sf][bt.track[sf]]*sfWght[sf])
		}
		shortlagbias1 := float32(float32(float32(peMaxpitchLen)/float32((bt.meanblock+1.5)*float32(pePitchblock))-1.0) * pePitchShortwght1)
		penalty := float32(float32(float32(reductionFactor*float32(pePitchblock))*pitchDeltawght) * bt.trackdeltas)
		utils[i] = float32(1.0/(1.1-corr)-penalty) + shortlagbias1
	}
	trackIdx := peGetMaxiK(utils, search.survivors)

	e1Fs := peCalcE1Extended(ltpBufHp, l-look, numsubfrs, minpitchE, minpitchE+int32(numlagsE)-1, int(peLagSubfrlen))

	var uniqueblocks [numSubframes]uint16
	for _, ti := range trackIdx {
		track := &tab.blocktracks[ti].track
		for sf := 0; sf < numsubfrs; sf++ {
			uniqueblocks[sf] |= 1 << uint(track[sf])
		}
	}

	hThres := float32(0.25)
	if search.lowComplexity {
		hThres = 0.0
	}
	offsetC := int(peMinpitchMs*peFsKhz - minpitchC)
	offsetE := int(peMinpitchMs*peFsKhz - minpitchE)
	for sf := 0; sf < numsubfrs; sf++ {
		mask := uint16(1)
		cPtr := offsetC + sf*numlagsC
		ePtr := offsetE + sf*numlagsE
		e1Ptr := offsetE + (numsubfrs-1-sf)*int(peLagSubfrlen)
		hPtr := sf * peNumlagsFs
		ltpOff := int(int32(l-look) + (int32(sf)-int32(numsubfrs))*peLagSubfrlen)
		e2Sf := fmaxf(peDotProd40(ltpBufHp[ltpOff:], ltpBufHp[ltpOff:]), 1e-9)
		e2[sf] = e2Sf
		sqrtE2 := sqrtf(e2Sf + 1e-30)
		for block := 0; block < pitchNumBlocks; block++ {
			if uniqueblocks[sf]&mask != 0 {
				var sqrtE1 [pePitchblock + 1]float32
				for i := 0; i < pePitchblock+1; i++ {
					sqrtE1[i] = sqrtf(e1Fs[e1Ptr+block*pePitchblock+i] + 1e-30)
				}
				for i := 0; i < pePitchblock+1; i++ {
					tmp := 0.5 * (sqrtE1[i] + sqrtE2)
					e[ePtr+block*pePitchblock+i] = float32(float32(0.5*tmp) * tmp)
				}
				for i := 0; i < pePitchblock; i++ {
					if h[hPtr+block*pePitchblock+i] > hThres {
						lag := int(peMinpitchLen) + block*pePitchblock + i
						c[cPtr+block*pePitchblock+i] = float32(0.5 * peDotProd40(ltpBufHp[ltpOff:], ltpBufHp[ltpOff-lag:]))
					}
				}
			}
			mask <<= 1
		}
	}

	strideC := pitchNumBlocks*2*pePitchblock + offsetC
	strideE := pitchNumBlocks*2*pePitchblock + offsetE
	for sf := numsubfrs - 1; sf >= 0; sf-- {
		cPtr := offsetC + sf*numlagsC
		cPtrFrac := offsetC + sf*strideC
		ePtr := offsetE + sf*numlagsE
		ePtrFrac := offsetE + sf*strideE
		hPtr := sf * 2 * pePitchblock * pitchNumBlocks
		mask := uint16(1) << (pitchNumBlocks - 1)
		for block := pitchNumBlocks - 1; block >= 0; block-- {
			if uniqueblocks[sf]&mask != 0 {
				ein := ePtr + block*pePitchblock
				eout := ePtrFrac + block*2*pePitchblock
				peUpsampECore(e, ein+pePitchblock-1, eout+2*pePitchblock-1, pePitchblock)
				cin := cPtr + block*pePitchblock
				cout := cPtrFrac + block*2*pePitchblock
				if search.lowComplexity {
					peUpsampECore(c, cin+pePitchblock-1, cout+2*pePitchblock-1, pePitchblock)
				} else {
					peUpsampCCore(c, cin+pePitchblock-1, cout+2*pePitchblock-1, pePitchblock)
				}
				for i := 0; i < 2*pePitchblock; i++ {
					h[hPtr+block*2*pePitchblock+i] = c[cout+i] / e[eout+i]
				}
			}
			mask >>= 1
		}
	}

	lagindsSurv := make([][numSubframes]int32, 0, len(trackIdx)*2)
	blocksegsIxList := make([]int, 0, len(trackIdx)*2)
	var hComb [2 * pePitchblock]float32
	var lagindCache [peLagindCacheLen]int32
	for i := range lagindCache {
		lagindCache[i] = -1
	}
	for _, idx := range trackIdx {
		rng := tab.blocksegsIx[idx]
		for j := 0; j < rng[1]; j++ {
			bsx := rng[0] + j
			pb := &tab.blocksegs[bsx]
			var row [numSubframes]int32
			startSf := 0
			for n := 0; n < pb.nblocks; n++ {
				slot := peLagindCacheSlot(startSf, pb.seglens[n], pb.blocks[n])
				var bestI int32
				if slot >= 0 && lagindCache[slot] >= 0 {
					bestI = lagindCache[slot]
				} else {
					hComb = [2 * pePitchblock]float32{}
					for sf := startSf; sf < startSf+pb.seglens[n]; sf++ {
						hp := sf*2*pePitchblock*pitchNumBlocks + pb.blocks[n]*2*pePitchblock
						for i := 0; i < 2*pePitchblock; i++ {
							hComb[i] = hComb[i] + float32(h[hp+i]*e2[sf])
						}
					}
					bestI = int32(peGetMaxi(hComb[:]))
					if slot >= 0 {
						lagindCache[slot] = bestI
					}
				}
				for sf := startSf; sf < startSf+pb.seglens[n]; sf++ {
					row[sf] = bestI + int32(pb.blocks[n]*2*pePitchblock)
				}
				startSf += pb.seglens[n]
			}
			lagindsSurv = append(lagindsSurv, row)
			blocksegsIxList = append(blocksegsIxList, bsx)
		}
	}
	nlaginds := len(lagindsSurv)

	pitchRatewght := peRatewghtHr
	if search.lowRate {
		pitchRatewght = peRatewghtLr
	}
	f2w := buildF2w(f2)
	maxIx := peGetMaxi(sfWght[:numsubfrs])
	var harmCache [peHarmCacheLen]float32

	var bestUtil, bestPitchcorr float32
	bestSurv := 0
	pitchDeltawghtFs := search.deltaWeight / float32(blocksizeFs)

	for surv := 0; surv < nlaginds; surv++ {
		var sumC, sumE float32
		for sf := 0; sf < numsubfrs; sf++ {
			li := int(lagindsSurv[surv][sf])
			sumC += c[offsetC+sf*strideC+li]
			sumE += e[offsetE+sf*strideE+li]
		}
		rateBias := float32(peEncodeLagsBits(tab, blocksegsIxList[surv], lagindsSurv[surv][:], st.prevLagblk, st.prevLagidx, 1) * pitchRatewght)
		meanLag := float32(float32(lagindsSurv[surv][maxIx])*0.5) + float32(peMinpitchLen)
		pitchcorr := sumC / sumE
		firstLag := float32(0.5*float32(lagindsSurv[surv][0])) + float32(peMinpitchLen)
		prevLagBias := peGetPrevLagBias(st, firstLag, search.previousWeight)
		spectralHarmBias := float32(peSpecHarmBias * peSpectralHarmonicityCached(meanLag, &f2w, harmCache[:], surv == 0))
		deltaPen := float32(pitchDeltawghtFs * float32(peSumdeltas(lagindsSurv[surv][:], numsubfrs)))
		util := float32(float32(float32(1.0/(1.1-pitchcorr)-deltaPen)+spectralHarmBias)+prevLagBias) - rateBias
		if surv == 0 || util > bestUtil {
			bestUtil = util
			bestSurv = surv
		}
		if surv == 0 || pitchcorr > bestPitchcorr {
			bestPitchcorr = pitchcorr
		}
	}

	var res pitchResult
	if nlaginds == 0 {
		return res
	}
	for sf := 0; sf < numsubfrs; sf++ {
		res.lags[sf] = float32(float32(lagindsSurv[bestSurv][sf])*0.5) + float32(peMinpitchLen)
		res.laginds[sf] = lagindsSurv[bestSurv][sf]
	}
	res.avgLag = float32(float32(lagindsSurv[bestSurv][maxIx])*0.5) + float32(peMinpitchLen)
	res.harmStrength = peSpectralHarmonicityCached(res.avgLag, &f2w, harmCache[:], false)
	res.pitchcorr = bestPitchcorr
	res.blocksegIdx = blocksegsIxList[bestSurv]

	st.prevLag = res.lags[numsubfrs-1]
	st.prevPitchCorr = bestPitchcorr
	st.prevLagidx = lagindsSurv[bestSurv][numsubfrs-1]
	st.prevLagblk = st.prevLagidx / int32(2*pePitchblock)
	return res
}

func peGetPrevLagBias(st *pitchEstState, lag, previousWeight float32) float32 {
	lagDiff := absF32(lag - st.prevLag)
	diffThres := pePrevwghtSpan * st.prevLag
	if lagDiff < diffThres {
		return float32(float32(st.prevPitchCorr*(1.0-lagDiff/diffThres)) * previousWeight)
	}
	return 0.0
}
