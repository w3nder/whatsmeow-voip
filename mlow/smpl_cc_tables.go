package mlow

import "sync"

func pdfToCmf(pdf []int32) []uint16 {
	n := int64(len(pdf))
	const maxval int64 = 32767
	var sump int64
	for _, x := range pdf {
		sump += int64(x)
	}
	cmf := make([]uint16, len(pdf)+1)
	if sump == 0 {
		return cmf
	}
	for i := range pdf {
		p := ((int64(pdf[i]) * (maxval - n)) / sump) + 1
		cmf[i+1] = uint16(int32(cmf[i]) + int32(p))
	}
	return cmf
}

const (
	log2Exp1Q15 int32 = 47274
	log22PiQ14  int32 = 43442
)

func stirling(n int32) int32 {
	if n == 0 {
		return 0
	}
	ret := ((n << 1) + 1) * (silkLin2log(n) << 7)
	ret -= log2Exp1Q15 * n
	ret += log22PiQ14
	return ret + log2Exp1Q15/(12*n)
}

func probSplitFast(k, n int32) int32 {
	tmp := stirling(n) - stirling(k) - stirling(n-k) - n*(1<<15)
	if tmp == 0 {
		return 1 << 30
	}
	ret := silkLog2lin((-tmp) >> 8)
	if ret == 0 {
		return 0
	}
	return (1 << 30) / ret
}

func createSplitCmfs() [][]uint16 {
	out := make([][]uint16, 0, splitNumTables)
	for numPulses := int32(1); numPulses <= splitNumTables; numPulses++ {
		minSplit := max(numPulses-smplMaxPulsesPerSf*2, 0)
		maxSplit := numPulses - minSplit
		p := make([]int32, 0, maxSplit-minSplit+1)
		for k := minSplit; k <= maxSplit; k++ {
			p = append(p, probSplitFast(k, numPulses))
		}
		out = append(out, pdfToCmf(p))
	}
	return out
}

const oneQ31 int64 = 1 << 31

func createRunlenTable(maxSamples int32) runlenCmfs {
	ms := maxSamples
	cmfs := make([][]uint16, 0, smplMaxPulsesPerSf)
	for nump := int32(1); nump <= smplMaxPulsesPerSf; nump++ {
		plongerQ31 := oneQ31
		p := make([]int32, ms)
		for nums := int32(1); nums <= ms; nums++ {
			tmp := oneQ31 - (oneQ31 / int64(ms-nums+1))
			p1Q31 := tmp
			for i := int32(0); i < nump-1; i++ {
				p1Q31 = (p1Q31 * tmp) >> 31
			}
			p1Q31 = oneQ31 - p1Q31
			p1Q31 = min(p1Q31, 2147376274)
			var logOutQ7 int32
			if nump > ms {
				logOutQ7 = silkLin2log((nump<<10)/ms) - 10*128
			} else {
				logOutQ7 = -(silkLin2log((ms<<10)/nump) - 10*128)
			}
			const sigmBiasQ5 int32 = 146
			const scaleMaxQ15 int32 = 36000
			const scaleMinQ15 int32 = 26000
			scaleFacQ15 := scaleMaxQ15 - (((scaleMaxQ15 - scaleMinQ15) * silkSigmQ15((logOutQ7>>2)+sigmBiasQ5)) >> 15)
			p1Q31 = oneQ31 - int64(silkLog2lin(((scaleFacQ15*(silkLin2log(int32(oneQ31-p1Q31))-31*128))>>15)+31*128))
			p1Q31 = min(p1Q31, 2147376274)
			p[nums-1] = int32((plongerQ31 * p1Q31) >> 31)
			plongerQ31 = (plongerQ31 * (oneQ31 - p1Q31)) >> 31
		}
		cmfs = append(cmfs, pdfToCmf(p))
	}
	return runlenCmfs{maxSamples: ms, cmfs: cmfs}
}

const nrgresGain4N = 84

var nrgresGain2Dcmf = [71]byte{
	139, 194, 196, 200, 209, 225, 239, 243, 246, 246, 253, 255, 253, 249, 244, 239, 233, 231, 230,
	228, 219, 216, 214, 214, 213, 211, 214, 215, 220, 223, 230, 234, 237, 240, 242, 244, 245, 245,
	246, 242, 237, 230, 220, 210, 190, 170, 148, 125, 104, 83, 64, 49, 36, 22, 14, 8, 8, 8, 8, 8,
	8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8,
}

var nrgresShape2Dcmf = [22]byte{
	47, 52, 137, 58, 61, 21, 73, 240, 55, 95, 255, 68, 83, 108, 48, 50, 49, 45, 35, 155, 31, 41,
}

const (
	nrgresShape4N      = 98
	fcbgOffsetSteps    = 176
	fcbgOffsetBuckets  = 4
	acbgN              = 16
	acbgRows           = acbgN + 1
	fcbgVN             = 34
	fcbgVDeltaN        = 67
	smplMaxPulsesPerSf = 40
	runlengthStep      = 8
	numRunlenCmfs      = 20
	splitNumTables     = smplMaxPulsesPerSf*4 - 1
)

type ccTables struct {
	nrgresGain4     []uint16
	nrgresGain2     []uint16
	nrgresShape2    []uint16
	nrgresShape4    []uint16
	fcbgOffset      [][]uint16
	acbgainsHr      []uint16
	acbgainsLr      []uint16
	fcbgainsV       []uint16
	fcbgainsVDelta  []uint16
	acbgainsCbHrQ14 []int16
	acbgainsCbLrQ14 []int16
	gainRecon       []int16
	gainReconBase   uint32
	nPulseCmfs      [3][]uint16
	splitCmfs       [][]uint16
	runlen          []runlenCmfs
}

type runlenCmfs struct {
	maxSamples int32
	cmfs       [][]uint16
}

func chunks(b []byte, size int) [][]byte {
	out := make([][]byte, 0, len(b)/size)
	for i := 0; i+size <= len(b); i += size {
		out = append(out, b[i:i+size])
	}
	return out
}

func (s *ccSeed) build() *ccTables {
	var fcbgOffset [][]uint16
	for _, c := range chunks(s.fcbgOffsetDcmf, fcbgOffsetSteps) {
		fcbgOffset = append(fcbgOffset, dcmfToCmf(c))
	}
	var acbgainsHr []uint16
	for _, c := range chunks(s.acbgainsHrDcmf, acbgN) {
		acbgainsHr = append(acbgainsHr, dcmfToCmf(c)...)
	}
	var acbgainsLr []uint16
	for _, c := range chunks(smplAcbgainsDcmfLr[:], acbgN) {
		acbgainsLr = append(acbgainsLr, dcmfToCmf(c)...)
	}
	acbgainsCbHrQ14 := make([]int16, len(s.acbgainsCbHrQ14))
	for i, x := range s.acbgainsCbHrQ14 {
		acbgainsCbHrQ14[i] = int16(x)
	}
	acbgainsCbLrQ14 := append([]int16(nil), smplCbAcbgainsLrQ14[:]...)
	gainRecon := make([]int16, 0, len(s.gainRecon)/2)
	for _, b := range chunks(s.gainRecon, 2) {
		gainRecon = append(gainRecon, int16(uint16(b[0])|uint16(b[1])<<8))
	}
	runlen := make([]runlenCmfs, 0, numRunlenCmfs)
	for oct := int32(1); oct <= numRunlenCmfs; oct++ {
		runlen = append(runlen, createRunlenTable(oct*runlengthStep))
	}
	return &ccTables{
		nrgresGain4:     dcmfToCmf(s.nrgresGain4Dcmf),
		nrgresGain2:     dcmfToCmf(nrgresGain2Dcmf[:]),
		nrgresShape2:    dcmfToCmf(nrgresShape2Dcmf[:]),
		nrgresShape4:    dcmfToCmf(s.nrgresShape4Dcmf),
		fcbgOffset:      fcbgOffset,
		acbgainsHr:      acbgainsHr,
		acbgainsLr:      acbgainsLr,
		fcbgainsV:       dcmfToCmf(s.fcbgainsVDcmf),
		fcbgainsVDelta:  dcmfToCmf(s.fcbgainsVDeltaDcmf),
		acbgainsCbHrQ14: acbgainsCbHrQ14,
		acbgainsCbLrQ14: acbgainsCbLrQ14,
		gainRecon:       gainRecon,
		gainReconBase:   s.gainReconBase,
		nPulseCmfs: [3][]uint16{
			dcmfToCmf(s.nPulsesDcmfBgn),
			dcmfToCmf(s.nPulsesDcmfUv),
			dcmfToCmf(s.nPulsesDcmfV),
		},
		splitCmfs: createSplitCmfs(),
		runlen:    runlen,
	}
}

var loadCcTables = sync.OnceValue(func() *ccTables {
	seed := mustLoadBlob("cc_seed.bin", ccSeedBlob, decodeCcSeed)
	return seed.build()
})

func (c *ccTables) nrgresGain4Cdf() []uint16 {
	return c.nrgresGain4
}

func (c *ccTables) nrgresGain2Cdf() []uint16 {
	return c.nrgresGain2
}

func (c *ccTables) nrgresShape2Cdf() []uint16 {
	return c.nrgresShape2
}

func (c *ccTables) nrgresShape4Cdf() []uint16 {
	return c.nrgresShape4
}

func (c *ccTables) fcbgOffsetCdf(tableIx, bucket, minOffset int) []uint16 {
	i := tableIx*fcbgOffsetBuckets + bucket
	if tableIx < 0 || bucket < 0 || bucket >= fcbgOffsetBuckets || i >= len(c.fcbgOffset) {
		return nil
	}
	row := c.fcbgOffset[i]
	if minOffset < 0 || minOffset+92 > len(row) {
		return nil
	}
	return row[minOffset : minOffset+92]
}

func (c *ccTables) acbgainRowFrom(tab []uint16, prev int32) []uint16 {
	r := int(prev) + 1
	base := r * (acbgN + 1)
	if r < 0 || base+acbgN+1 > len(tab) {
		return nil
	}
	return tab[base : base+acbgN+1]
}

func (c *ccTables) acbgainRow(prev int32) []uint16 {
	return c.acbgainRowFrom(c.acbgainsHr, prev)
}

func (c *ccTables) acbgainRowLr(prev int32) []uint16 {
	return c.acbgainRowFrom(c.acbgainsLr, prev)
}

func acbgainWeightsFrom(tab []int16, gi int32) (int32, int32) {
	i := int(gi) * 2
	if gi < 0 || i+1 >= len(tab) {
		return 0, 0
	}
	return int32(tab[i]), int32(tab[i+1])
}

func (c *ccTables) acbgainWeightsLr(gi int32) (int32, int32) {
	return acbgainWeightsFrom(c.acbgainsCbLrQ14, gi)
}

func (c *ccTables) acbgainWeights(gi int32) (int32, int32) {
	return acbgainWeightsFrom(c.acbgainsCbHrQ14, gi)
}

func (c *ccTables) fcbgainV() []uint16 {
	return c.fcbgainsV
}

func (c *ccTables) fcbgainVDelta(prevFilt int32) []uint16 {
	start := int(fcbgVN - 1 - prevFilt)
	if start < 0 || start+35 > len(c.fcbgainsVDelta) {
		return nil
	}
	return c.fcbgainsVDelta[start : start+35]
}

func (c *ccTables) nrgStep(cfg int32) int32 {
	return c.gainReconAt(c.gainReconBase + uint32(cfg)*2)
}

func (c *ccTables) gainReconValue(p4 bool, idx int32) int32 {
	base := uint32(0xf3970)
	if p4 {
		base = 0xf35f0
	}
	return c.gainReconAt(base + uint32(idx)*2)
}

func (c *ccTables) gainReconAt(addr uint32) int32 {
	off := uint64(addr - c.gainReconBase)
	if off/2 < uint64(len(c.gainRecon)) && off%2 == 0 {
		return int32(c.gainRecon[off/2])
	}
	return 0
}

func (c *ccTables) nPulseCount(idx int32) []uint16 {
	if idx < 0 || int(idx) >= len(c.nPulseCmfs) {
		return nil
	}
	return c.nPulseCmfs[idx]
}

func (c *ccTables) splitCmf(total int32) []uint16 {
	i := int(total) - 1
	if i < 0 || i >= len(c.splitCmfs) {
		return nil
	}
	return c.splitCmfs[i]
}

func (c *ccTables) runlenBucket(oct int32) *runlenCmfs {
	i := int(oct) - 1
	if i < 0 || i >= len(c.runlen) {
		return &runlenCmfs{}
	}
	return &c.runlen[i]
}

func (r *runlenCmfs) maxSamplesValue() int32 {
	return r.maxSamples
}

func (r *runlenCmfs) cmf(c int32) []uint16 {
	i := int(c) - 1
	if i < 0 || i >= len(r.cmfs) {
		return nil
	}
	return r.cmfs[i]
}
