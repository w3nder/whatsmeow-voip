package mlow

type smplLsfParams struct {
	stage1 int32
	grid   int32
	stage2 [16]int32
	extra  int32
}

type smplRawSym struct {
	sym   uint32
	nbits uint32
}

type smplPulseParams struct {
	total    int32
	subfr    [4]int32
	magRuns  []int32
	signSyms []smplRawSym
}

type smplGainParams struct {
	gainMain  int32
	gainDelta int32
	nrgRes    [4]int32
}

type smplPitchParams struct {
	gainIdx     [4]int32
	filtIdx     [4]int32
	blocksegIdx int
	laginds     [8]int32
}

type smplInternalParams struct {
	lsf    smplLsfParams
	pulses smplPulseParams
	pitch  smplPitchParams
	gains  smplGainParams
}

type smplFrameParams struct {
	toc                byte
	config             int
	codedAsActiveVoice bool
	internal           [3]smplInternalParams
}
