package mlow

var smplPulseCountByte = [8]byte{80, 160, 160, 16, 32, 32, 0, 0}

func mem8Static(addr uint32) uint8 {
	if addr >= 0xe8990 && addr < 0xe8998 {
		return smplPulseCountByte[addr-0xe8990]
	}
	return 0
}

type smplPulseResult struct {
	pulses []int32
	subfr  [4]int32
}

func decodeSmplPulses(dec *RangeDecoder, cc *ccTables, p2, p3, p4, p6, s1 int32) smplPulseResult {
	res := smplPulseResult{pulses: make([]int32, max(p2, 0))}

	idx := p4 + s1
	bByte := int32(mem8Static(0xe8990 + uint32(p6*3+idx)))
	frameLen4k := bByte * p2 / 320
	var subfrLen16, posPerSubfr int32
	if p3 != 0 {
		subfrLen16 = frameLen4k / p3
		posPerSubfr = p2 / p3
	}

	var total int32
	if p6 != 0 {
		total = int32(dec.DecodeCdf(cc.nPulseCount(idx)))
	} else {
		l := uint32(frameLen4k)
		triT := func(k uint32) uint32 {
			a := (k + 2) * (l + 1)
			b := ((k - 1) * (k + 131070)) >> 1
			return (a - b) & 0xffff
		}
		ft := triT(l)
		if ft == 0 {
			ft = 1
		}
		val := dec.Decode(ft)
		limit := uint32(frameLen4k) + 1
		var prevCum uint32
		var k uint32
		for k != limit {
			cum := triT(k)
			if prevCum <= val && val < cum {
				dec.Update(prevCum, cum, ft)
				break
			}
			prevCum = cum
			k++
		}
		total = int32(k)
	}

	var split [8]int32
	if total != 0 && p3 == 2 {
		s0 := smplSplit3537(dec, cc, total, subfrLen16)
		if s0 != -1 {
			split[0] = s0
			split[1] = total - s0
		}
	} else if total != 0 {
		sum := max(total-subfrLen16*2, 0)
		lo := max(total-80, 0)
		if sum < lo {
			return res
		}
		hiBound := total - lo
		if sum < hiBound {
			n := int((hiBound - sum) + 2)
			sum += int32(dec.DecodeCdfWindow(cc.splitCmf(total), int(sum-lo), n))
		}
		if sum > 0 {
			s0 := smplSplit3537(dec, cc, sum, subfrLen16)
			split[0] = s0
			split[1] = sum - s0
		}
		if sum < total {
			s2 := smplSplit3537(dec, cc, total-sum, subfrLen16)
			split[2] = s2
			split[3] = (total - sum) - s2
		}
		if split[0] == -1 || split[2] == -1 {
			split = [8]int32{}
		}
	}

	take := int(min(max(p3, 0), 4))
	copy(res.subfr[:take], split[:take])

	posPer := posPerSubfr
	var posList, magList []int32
	pulseIdx := int32(-1)
	for subfr := int32(0); subfr < p3 && subfr < int32(len(split)); subfr++ {
		cnt := split[subfr]
		if cnt <= 0 {
			continue
		}
		runPos := posPer * subfr
		pos := posPer
		c := cnt
		for k := int32(0); k < cnt; k++ {
			if pos < 0 {
				break
			}
			oct := (pos + 7) / 8
			bucket := cc.runlenBucket(oct)
			start := int(bucket.maxSamplesValue() - pos)
			m := int32(dec.DecodeCdfWindow(bucket.cmf(c), start, int(pos+1)))
			if m > 0 || k == 0 {
				pulseIdx++
				runPos += m
				posList = append(posList, runPos)
				magList = append(magList, 1)
				pos -= m
			} else if pulseIdx >= 0 {
				magList[pulseIdx]++
			}
			c--
		}
	}

	numPos := pulseIdx + 1

	if numPos > 0 {
		p := int32(0)
		for p <= pulseIdx {
			nbits := min(numPos-p, 15)
			if nbits <= 0 {
				break
			}
			sym := dec.DecodeRawSymbol(uint32(nbits))
			bitfield := sym << uint32(16-nbits)
			end := p + nbits
			for q := p; q < end; q++ {
				sign := int32((bitfield>>14)&2) - 1
				magList[q] *= sign
				bitfield <<= 1
			}
			p = end
		}
	}

	for i := int32(0); i < numPos; i++ {
		pp := posList[i]
		if pp >= 0 && int(pp) < len(res.pulses) {
			res.pulses[pp] = magList[i]
		}
	}
	return res
}

func smplSplit3537(dec *RangeDecoder, cc *ccTables, count, granularity int32) int32 {
	lo := min(count, granularity)
	minSplit := max(count-granularity, 0)
	if lo < minSplit {
		return -1
	}
	if minSplit == lo {
		return minSplit
	}
	n := int((lo - minSplit) + 2)
	return int32(dec.DecodeCdfWindow(cc.splitCmf(count), int(minSplit), n)) + minSplit
}
