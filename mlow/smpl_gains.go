package mlow

type smplGainResult struct {
	gainQ  [4]int32
	nrgRes [4]int32
}

var gainRecon2 = [46]int16{
	-9672, 9672, -4437, 4437, -907, 907, 3610, -3610, -2857, 2857, 9345, -9345, -2220, 2220, 420,
	-420, -3565, 3565, -1577, 1577, -184, 184, 2973, -2973, 2389, -2389, 1774, -1774, -7315, 7315,
	4405, -4405, -5630, 5630, -12927, 12927, -17376, 17376, 1107, -1107, 7058, -7058, 5481, -5481,
	0, 0,
}

var nrgSteps = [3]int32{16384, 19843, 16686}

func decodeSmplGains(dec *RangeDecoder, cc *ccTables, p3 int32, subfrCounts [4]int32) smplGainResult {
	var res smplGainResult

	var gainMain, gainDelta int32
	if p3 == 2 {
		gainMain = int32(dec.DecodeCdf(cc.nrgresGain2Cdf()))
		gainDelta = int32(dec.DecodeCdf(cc.nrgresShape2Cdf()))
	} else {
		gainMain = int32(dec.DecodeCdf(cc.nrgresGain4Cdf()))
		gainDelta = int32(dec.DecodeCdf(cc.nrgresShape4Cdf()))
	}
	const cfgSel int32 = 2

	off6 := p3 * gainDelta
	step := cc.nrgStep(cfgSel)
	if p3 == 2 {
		step = nrgSteps[1]
	}
	base7 := gainMain*step - 0x154000
	take := int(min(max(p3, 0), 4))
	for sf := range take {
		var cbv int32
		if p3 == 2 {
			i := int(int32(sf) + off6)
			if i >= 0 && i < len(gainRecon2) {
				cbv = int32(gainRecon2[i])
			}
		} else {
			cbv = cc.gainReconValue(p3 == 4, int32(sf)+off6)
		}
		res.gainQ[sf] = base7 + (cbv << 4)
	}
	tableIx := int(cfgSel)
	if p3 == 2 {
		tableIx = 1
	}

	for sf := range take {
		cnt := subfrCounts[sf]
		if cnt <= 0 {
			continue
		}
		bucket := (cnt & 0xffff) / 10
		if cnt >= 30 {
			bucket = 3
		}
		g := (res.gainQ[sf] + 8192) >> 14
		if g < -85 {
			g = -85
		}
		negPart := (g >> 31) & g
		minOffset := int(-negPart)
		res.nrgRes[sf] = int32(dec.DecodeCdf(cc.fcbgOffsetCdf(tableIx, int(bucket), minOffset)))
	}
	return res
}
