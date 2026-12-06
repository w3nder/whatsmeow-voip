package mlow

type smplPitchResult struct {
	gainIdx     [4]int32
	filtIdx     [4]int32
	lag         int32
	contour     int32
	sampleLagQ6 [8]int32
	numSeg      int32
	intLagQ6    [4]int32
	blockLags   [8]int32
	numSubfr    int32
}

func decodeCdfMem(dec *RangeDecoder, mem *smplMem, addr uint32, n int) int32 {
	if b, ok := mem.cdfBytes(addr, n); ok {
		return int32(dec.DecodeCdfLe16(b))
	}
	return int32(dec.DecodeCdf(mem.cdfAt(addr, n)))
}

func decodeSmplPitch(dec *RangeDecoder, mem *smplMem, cc *ccTables, st *smplLsfState, p2, p3, p6 int32, subfrCounts [4]int32) smplPitchResult {
	res := smplPitchResult{filtIdx: [4]int32{-1, -1, -1, -1}}

	var gainAccum int32
	n := int(min(max(p3, 0), 4))
	for sf := 0; sf < n; sf++ {
		cnt := subfrCounts[sf]
		var gi int32
		if p6 != 0 {
			gi = int32(dec.DecodeCdf(cc.acbgainRowLr(st.prevGainIdx)))
		} else {
			gi = int32(dec.DecodeCdf(cc.acbgainRow(st.prevGainIdx)))
		}
		res.gainIdx[sf] = gi
		st.prevGainIdx = gi

		var w0, w2 int32
		if p6 != 0 {
			w0, w2 = cc.acbgainWeightsLr(gi)
		} else {
			w0, w2 = cc.acbgainWeights(gi)
		}
		gainAccum += w0 + 2*w2

		if cnt > 0 {
			var fi int32
			if st.prevFiltIdx == -1 {
				fi = int32(dec.DecodeCdf(cc.fcbgainV()))
			} else {
				fi = int32(dec.DecodeCdf(cc.fcbgainVDelta(st.prevFiltIdx)))
			}
			res.filtIdx[sf] = fi
			st.prevFiltIdx = fi
		}
	}
	var avgGain int32
	if p3 != 0 {
		avgGain = gainAccum / p3
	}

	pcfg := mem.gClk + 0x5704
	numContours := int32(mem.u32(pcfg + 22240))
	lagCdf := mem.u32(pcfg + 22248)
	contourMap := mem.u32(pcfg + 22244)
	fracBase := mem.u32(pcfg + 22252)
	deltaCdf := mem.u32(pcfg + 22268)

	var lag int32
	if st.prevLag < 0 {
		lag = decodeCdfMem(dec, mem, lagCdf, int(max(numContours+1, 0)))
	} else {
		di := decodeCdfMem(dec, mem, deltaCdf+uint32(st.prevLag)*20, 10)
		lo := int32(mem.u8(memDeltaBoundsAddr + uint32(di)*2))
		hi := int32(mem.u8(memDeltaBoundsAddr + uint32(di)*2 + 1))
		rN := (hi - lo) + 2
		if rN < 2 {
			res.lag = -1
			return res
		}
		sym := decodeCdfMem(dec, mem, lagCdf+uint32(lo)*2, int(rN))
		lag = sym + lo
	}

	target := lag + 1
	contour := int32(-1)
	for i := int32(0); i < memNumContours; i++ {
		if int32(mem.u8(contourMap+uint32(i))) == target {
			contour = i
			break
		}
	}
	res.lag = lag
	res.contour = contour
	if contour < 0 || contour >= numContours {
		return res
	}

	ctrBase := pcfg + uint32(contour)*0x44
	baseLag := mem.i32(ctrBase + 0x1d38)

	curLag2 := baseLag
	readFine := true
	if st.prevLag >= 0 {
		delta := baseLag - st.prevLag
		if delta >= -1 && delta < 3 {
			readFine = false
		}
	}
	var subfrW int32
	if readFine {
		sym := int32(dec.Decode64FineSym())
		curLag2 = (baseLag << 6) + sym
		st.prevFracLag = curLag2
		st.prevLag = baseLag
		segLen0 := mem.i32(ctrBase + 0x1d58)
		for k := int32(0); k < segLen0; k++ {
			if subfrW >= 0 && subfrW < 4 {
				res.intLagQ6[subfrW] = curLag2
			}
			if subfrW >= 0 && subfrW < 8 {
				res.blockLags[subfrW] = curLag2
			}
			subfrW++
		}
		if subfrW >= 0 && subfrW < 4 {
			res.intLagQ6[subfrW] = curLag2
		}
		if subfrW >= 0 && subfrW < 8 {
			res.blockLags[subfrW] = curLag2
		}
	}

	cnt2 := mem.i32(ctrBase + 0x1d78)
	segSel := uint32(0)
	if avgGain >= 10007 {
		if avgGain < 14085 {
			segSel = 1
		} else {
			segSel = 2
		}
	}
	fracSegBase := fracBase + segSel*0x280
	l3 := st.prevFracLag
	l2 := curLag2
	startSeg := int32(0)
	if readFine {
		startSeg = 1
	}
	res.numSeg = cnt2
	for seg := startSeg; seg < cnt2; seg++ {
		segLag := mem.i32(ctrBase + 0x1d38 + uint32(seg)*4)
		nl2 := ((l2 << 6) - l3) + ((segLag - l2) << 6)
		off := fracSegBase + uint32(nl2*2) + 0xfe
		sym := decodeCdfMem(dec, mem, off, 65)
		l3 = sym + st.prevFracLag + nl2
		if seg >= 0 && seg < 8 {
			res.sampleLagQ6[seg] = l3
		}
		segLen := mem.i32(ctrBase + 0x1d58 + uint32(seg)*4)
		for k := int32(0); k < segLen; k++ {
			if subfrW >= 0 && subfrW < 4 {
				res.intLagQ6[subfrW] = l3
			}
			if subfrW >= 0 && subfrW < 8 {
				res.blockLags[subfrW] = l3
			}
			subfrW++
		}
		l2 = segLag
		st.prevFracLag = l3
		st.prevLag = segLag
	}
	res.numSubfr = subfrW
	return res
}
