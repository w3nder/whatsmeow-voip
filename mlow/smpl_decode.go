package mlow

type smplLsfState struct {
	prevStage1     int32
	prevMatch      bool
	havePrev       bool
	prevGainIdx    int32
	prevFiltIdx    int32
	prevLag        int32
	prevFracLag    int32
	prevLagSamples float32
	prevLagblk     int32
	prevLagidx     int32
}

func smplAdvanceLsfState(st *smplLsfState, intf int, stage1 int32) {
	m := intf != 0 && stage1 == st.prevStage1
	if !m {
		st.prevGainIdx = -1
		st.prevFiltIdx = -1
		st.prevLag = -1
		st.prevFracLag = -1
		st.prevLagblk = -1
		st.prevLagidx = -1
	}
	st.prevStage1 = stage1
	st.prevMatch = m
	st.havePrev = true
}

type smplLsfIndices struct {
	stage1 int32
	grid   int32
	stage2 [16]int32
	extra  int32
}

func lsfStage2Row(t *smplTables, stage1 int32, config int, grid int32) [][]uint16 {
	if stage1 < 0 || int(stage1) >= len(t.lsfStage2) {
		return nil
	}
	byConfig := t.lsfStage2[stage1]
	if config < 0 || config >= len(byConfig) {
		return nil
	}
	byGrid := byConfig[config]
	if grid < 0 || int(grid) >= len(byGrid) {
		return nil
	}
	return byGrid[grid]
}

func decodeSmplLsf(dec *RangeDecoder, t *smplTables, st *smplLsfState, config, intf int, codedAsActiveVoice bool) smplLsfIndices {
	var idx smplLsfIndices

	sel := 0
	if intf != 0 {
		if st.prevStage1 != 0 {
			sel = 2
		} else {
			sel = 1
		}
	}
	var stage1 int32
	if codedAsActiveVoice {
		var cdf []uint16
		if sel < len(t.lsfSel) {
			cdf = t.lsfSel[sel]
		}
		stage1 = int32(dec.DecodeCdf(cdf))
	}
	idx.stage1 = stage1

	enterMatch := intf != 0
	m := enterMatch && stage1 == st.prevStage1
	if !m {
		st.prevGainIdx = -1
		st.prevFiltIdx = -1
		st.prevLag = -1
		st.prevFracLag = -1
	}
	st.prevStage1 = stage1

	var gridCdf []uint16
	switch {
	case m && stage1 != 0:
		gridCdf = t.lsfGrid.match1
	case m:
		gridCdf = t.lsfGrid.match1Alt
	case stage1 != 0:
		gridCdf = t.lsfGrid.match0Alt
	default:
		gridCdf = t.lsfGrid.match0
	}
	grid := int32(dec.DecodeCdf(gridCdf))
	idx.grid = grid
	st.prevMatch = m
	st.havePrev = true

	st2 := lsfStage2Row(t, stage1, config, grid)
	if st2 == nil {
		dec.DecodeCdf(nil)
	}
	for k := 0; k < len(st2) && k < 16; k++ {
		idx.stage2[k] = int32(dec.DecodeCdf(st2[k]))
	}

	if codedAsActiveVoice {
		idx.extra = int32(dec.DecodeCdf(t.lsfExtra))
	}
	return idx
}
