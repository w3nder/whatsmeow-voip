package mlow

import "math/bits"

const (
	vadInt32Max                 int32 = 0x7FFFFFFF
	vadInt16Max                 int32 = 0x7FFF
	vadInt16Min                 int32 = -0x8000
	vadUint8Max                 int32 = 0xFF
	vadNBands                         = 4
	vadInternalSubframesLog2          = 2
	vadInternalSubframes              = 1 << vadInternalSubframesLog2
	vadNoiseLevelSmoothCoefQ16  int32 = 1024
	vadNoiseLevelsBias          int32 = 50
	vadNegativeOffsetQ5         int32 = 128
	vadSnrFactorQ16             int32 = 45000
	vadAFb120                   int32 = 3894 << 1
	vadAFb121                   int32 = -29322
	vadSpeechActivityDtxThresQ8 int32 = 12
	vadDefaultHangoverMs        int32 = 60
	vadFramesPerPacket                = 3
	vadPacketMs                 int32 = 60
	vadTypeActive                     = 0
	vadTypeInactive                   = 1
	vadTypeHangover                   = 2
	vadHighpassANegQ16          int32 = 53084
)

var vadTiltWeights = [vadNBands]int32{30000, 6000, -12000, -12000}

func vadSat16(a int32) int32 {
	return min(max(a, vadInt16Min), vadInt16Max)
}

func vadSmulwb(a, b int32) int32 {
	return int32((int64(a) * int64(int16(b))) >> 16)
}

func vadSmulww(a, b int32) int32 {
	return int32((int64(a) * int64(b)) >> 16)
}

func vadSmlabb(a, b, c int32) int32 {
	return a + int32(int16(b))*int32(int16(c))
}

func vadAddPosSat32(a, b int32) int32 {
	if (uint32(a)+uint32(b))&0x80000000 != 0 {
		return vadInt32Max
	}
	return a + b
}

func vadDiv32(a, b int32) int32 {
	if b == 0 {
		return 0
	}
	return a / b
}

func vadSqrtApprox(x int32) int32 {
	if x <= 0 {
		return 0
	}
	lz := int32(bits.LeadingZeros32(uint32(x)))
	fracQ7 := int32(bits.RotateLeft32(uint32(x), -int((24-lz)&31))) & 0x7f
	var y int32 = 46214
	if lz&1 != 0 {
		y = 32768
	}
	y >>= lz >> 1
	return silkSmlawb(y, y, silkSmulbb(213, fracQ7))
}

type smplVadState struct {
	anaState            [2]int32
	anaState1           [2]int32
	anaState2           [2]int32
	xnrgSubfr           [vadNBands]int32
	nl                  [vadNBands]int32
	invNl               [vadNBands]int32
	noiseLevelBias      [vadNBands]int32
	counter             int32
	hpState             int32
	noiseLvlUpdateSpeed int32
	nonBinariness       int32
	highpassSharpness   int32
	remainingDtxHang    int32
	hangoverMs          int32
	scratch             []int32
	frame               []int32
}

type vadPacketResult struct {
	vadResults         [3]float32
	codedAsActiveVoice bool
	speechDetected     bool
}

func newSmplVadState() *smplVadState {
	s := &smplVadState{
		counter:          15,
		remainingDtxHang: vadDefaultHangoverMs,
		hangoverMs:       vadDefaultHangoverMs,
	}
	for b := 0; b < vadNBands; b++ {
		s.noiseLevelBias[b] = max(vadNoiseLevelsBias/int32(b+1), 1)
		s.nl[b] = 100 * s.noiseLevelBias[b]
		s.invNl[b] = vadInt32Max / s.nl[b]
	}
	return s
}

func (s *smplVadState) filtHp(x []int32, bQ16, aNegQ16 int32, n int) {
	for i := 0; i < n; i++ {
		inval := vadSmulwb(bQ16, x[i])
		outval := vadSat16(s.hpState - inval)
		s.hpState = silkSmlawb(inval, aNegQ16, outval)
		x[i] = outval
	}
}

func vadAnaFiltBank1(in []int32, st *[2]int32, outL, outH []int32, n int) {
	n2 := n >> 1
	for k := 0; k < n2; k++ {
		in32 := in[2*k] << 10
		y := in32 - st[0]
		x := silkSmlawb(y, y, vadAFb121)
		out1 := st[0] + x
		st[0] = in32 + x

		in32 = in[2*k+1] << 10
		y = in32 - st[1]
		x = vadSmulwb(y, vadAFb120)
		out2 := st[1] + x
		st[1] = in32 + x

		outL[k] = vadSat16(silkRshiftRound(out2+out1, 11))
		outH[k] = vadSat16(silkRshiftRound(out2-out1, 11))
	}
}

func vadAnaFiltBank1InPlace(x []int32, hiOff int, st *[2]int32, n int) {
	n2 := n >> 1
	for k := 0; k < n2; k++ {
		in32 := x[2*k] << 10
		y := in32 - st[0]
		xx := silkSmlawb(y, y, vadAFb121)
		out1 := st[0] + xx
		st[0] = in32 + xx

		in32 = x[2*k+1] << 10
		y = in32 - st[1]
		xx = vadSmulwb(y, vadAFb120)
		out2 := st[1] + xx
		st[1] = in32 + xx

		x[hiOff+k] = vadSat16(silkRshiftRound(out2-out1, 11))
		x[k] = vadSat16(silkRshiftRound(out2+out1, 11))
	}
}

func (s *smplVadState) getNoiseLevels(px *[vadNBands]int32) {
	var minCoef int32
	if s.counter < 1000 {
		minCoef = vadDiv32(vadInt16Max, (s.counter>>4)+1)
		s.counter++
	}
	for b := 0; b < vadNBands; b++ {
		nl := s.nl[b]
		nrg := vadAddPosSat32(px[b], s.noiseLevelBias[b])
		invNrg := vadDiv32(vadInt32Max, nrg)
		var coef int32
		switch {
		case nrg > nl<<3:
			coef = vadNoiseLevelSmoothCoefQ16 >> 3
		case nrg < nl:
			coef = vadNoiseLevelSmoothCoefQ16
		default:
			coef = vadSmulwb(vadSmulww(invNrg, nl), vadNoiseLevelSmoothCoefQ16<<1)
		}
		coef = (coef * (100 + s.noiseLvlUpdateSpeed)) / 100
		coef = max(coef, minCoef)
		s.invNl[b] = silkSmlawb(s.invNl[b], invNrg-s.invNl[b], coef)
		s.nl[b] = min(vadDiv32(vadInt32Max, s.invNl[b]), 0x00FFFFFF)
	}
}

func (s *smplVadState) getSaQ8(in []int32, framelen int) int32 {
	decFl1 := framelen >> 1
	decFl2 := framelen >> 2
	decFl3 := framelen >> 3

	var xOffset [vadNBands]int
	xOffset[1] = decFl3 + decFl2
	xOffset[2] = xOffset[1] + decFl3
	xOffset[3] = xOffset[2] + decFl2
	xTotal := xOffset[3] + decFl1
	if cap(s.scratch) < xTotal {
		s.scratch = make([]int32, xTotal)
	}
	x := s.scratch[:xTotal]
	clear(x)

	vadAnaFiltBank1(in, &s.anaState, x[:xOffset[3]], x[xOffset[3]:], framelen)
	vadAnaFiltBank1InPlace(x, xOffset[2], &s.anaState1, decFl1)
	vadAnaFiltBank1InPlace(x, xOffset[1], &s.anaState2, decFl2)

	aNegQ16 := vadHighpassANegQ16
	aNegQ16 = (aNegQ16 * (100 - s.highpassSharpness)) / 100
	bQ16 := (65536 + aNegQ16) / 2
	s.filtHp(x[:decFl3], bQ16, aNegQ16, decFl3)

	var xnrg [vadNBands]int32
	for b := 0; b < vadNBands; b++ {
		dec := framelen >> min(vadNBands-b, vadNBands-1)
		decSubfrLen := dec >> vadInternalSubframesLog2
		decSubfrOffset := 0
		xnrg[b] = s.xnrgSubfr[b]
		var sumSquared int32
		for sf := 0; sf < vadInternalSubframes; sf++ {
			sumSquared = 0
			for i := 0; i < decSubfrLen; i++ {
				xTmp := x[xOffset[b]+i+decSubfrOffset] >> 3
				sumSquared = vadSmlabb(sumSquared, xTmp, xTmp)
			}
			if sf < vadInternalSubframes-1 {
				xnrg[b] = vadAddPosSat32(xnrg[b], sumSquared)
			} else {
				xnrg[b] = vadAddPosSat32(xnrg[b], sumSquared>>1)
			}
			decSubfrOffset += decSubfrLen
		}
		s.xnrgSubfr[b] = sumSquared
	}

	s.getNoiseLevels(&xnrg)

	var sumSquared, inputTilt int32
	for b := 0; b < vadNBands; b++ {
		speechNrg := xnrg[b] - s.nl[b]
		if speechNrg > 0 {
			var ratioQ8 int32
			if uint32(xnrg[b])&0xFF800000 == 0 {
				ratioQ8 = vadDiv32(xnrg[b]<<8, s.nl[b]+1)
			} else {
				ratioQ8 = vadDiv32(xnrg[b], (s.nl[b]>>8)+1)
			}
			snrQ7 := silkLin2log(ratioQ8) - 8*128
			sumSquared = vadSmlabb(sumSquared, snrQ7, snrQ7)
			if speechNrg < 1<<20 {
				snrQ7 = vadSmulwb(vadSqrtApprox(speechNrg)<<6, snrQ7)
			}
			inputTilt = silkSmlawb(inputTilt, vadTiltWeights[b], snrQ7)
		}
	}
	_ = inputTilt
	sumSquared = vadDiv32(sumSquared, vadNBands)
	pSnrDbQ7 := int32(int16(3 * vadSqrtApprox(sumSquared)))

	snrFactorQ16 := (vadSnrFactorQ16 * (150 - s.nonBinariness)) / 150
	saQ15 := silkSigmQ15(vadSmulwb(snrFactorQ16, pSnrDbQ7) - vadNegativeOffsetQ5)
	return min(saQ15>>7, vadUint8Max)
}

func (s *smplVadState) processPacket(pcm []int16, framelen int) vadPacketResult {
	var res vadPacketResult
	if len(pcm) < vadFramesPerPacket*framelen {
		return res
	}
	if cap(s.frame) < framelen {
		s.frame = make([]int32, framelen)
	}
	frame := s.frame[:framelen]
	var vadType [vadFramesPerPacket]int
	for i := 0; i < vadFramesPerPacket; i++ {
		t := i * framelen
		for k := 0; k < framelen; k++ {
			frame[k] = int32(pcm[t+k])
		}
		saQ8 := s.getSaQ8(frame, framelen)
		res.vadResults[i] = float32(saQ8) / 256.0
		if saQ8 > vadSpeechActivityDtxThresQ8 {
			vadType[i] = vadTypeActive
		} else {
			vadType[i] = vadTypeInactive
		}
	}
	for i := range vadType {
		if vadType[i] == vadTypeActive {
			s.remainingDtxHang = s.hangoverMs
			res.speechDetected = true
		} else if s.remainingDtxHang > 0 {
			vadType[i] = vadTypeHangover
			s.remainingDtxHang -= vadPacketMs / vadFramesPerPacket
		}
		if vadType[i] != vadTypeInactive {
			res.codedAsActiveVoice = true
		}
	}
	return res
}
