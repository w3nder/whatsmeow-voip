package mlow

import (
	"errors"
	"fmt"
)

const (
	smplEncodeBufBytes = 512
)

var ErrBufferOverflow = errors.New("mlow encode: range-encoder buffer overflow")

type FrameLengthError struct {
	Expected int
	Got      int
}

func (e *FrameLengthError) Error() string {
	return fmt.Sprintf("mlow encode: expected %d samples (60 ms @16 kHz), got %d", e.Expected, e.Got)
}

type Encoder struct {
	state *smplEncoderState
	clean []float32
	rng   *RangeEncoder
}

func NewEncoder() *Encoder {
	return &Encoder{
		state: newSmplEncoderState(),
		clean: make([]float32, 0, opusFrameSamps),
		rng:   NewRangeEncoder(1 + smplEncodeBufBytes),
	}
}

func (e *Encoder) Reset() {
	e.state = newSmplEncoderState()
	e.clean = e.clean[:0]
	e.rng.Reset()
}

func (e *Encoder) Encode(pcm []float32) ([]byte, error) {
	return e.EncodeInto(make([]byte, 0, 1+smplEncodeBufBytes), pcm)
}

func (e *Encoder) EncodeInto(dst []byte, pcm []float32) ([]byte, error) {
	if len(pcm) != opusFrameSamps {
		return dst, &FrameLengthError{Expected: opusFrameSamps, Got: len(pcm)}
	}
	e.clean = e.clean[:0]
	for _, s := range pcm {
		if s != s {
			e.clean = append(e.clean, 0.0)
		} else {
			e.clean = append(e.clean, min(max(s, -1.0), 1.0))
		}
	}
	return e.encodeClean(nil, dst)
}

func (e *Encoder) EncodeInt16Into(dst []byte, pcm []int16) ([]byte, error) {
	if len(pcm) != opusFrameSamps {
		return dst, &FrameLengthError{Expected: opusFrameSamps, Got: len(pcm)}
	}
	e.clean = e.clean[:0]
	for _, s := range pcm {
		e.clean = append(e.clean, float32(s)/32768.0)
	}
	return e.encodeClean(pcm, dst)
}

func (e *Encoder) encodeClean(originalPcm []int16, dst []byte) ([]byte, error) {
	fp := smplAnalyzeFrameSt(e.state, e.clean, originalPcm)
	return encodeSmplFrameInto(&fp, e.rng, dst)
}

func encodeSmplFrameInto(fp *smplFrameParams, enc *RangeEncoder, dst []byte) ([]byte, error) {
	const p2, p3 int32 = 320, 4
	var p4 int32
	if fp.codedAsActiveVoice {
		p4 = 1
	}
	p6 := int32(fp.config)
	tbl := loadSmplTables()
	mem := loadSmplMem()
	cc := loadCcTables()
	enc.Reset()
	var st smplLsfState
	for f := 0; f < 3; f++ {
		ip := &fp.internal[f]
		encodeSmplLsf(enc, tbl, &st, fp.config, f, &ip.lsf, fp.codedAsActiveVoice)
		encodeSmplPulses(enc, cc, p2, p3, p4, p6, ip.lsf.stage1, &ip.pulses)
		if ip.lsf.stage1 == 1 {
			encodeSmplPitch(enc, mem, cc, &st, p3, p6, ip.pulses.subfr, &ip.pitch)
		} else {
			encodeSmplGains(enc, cc, p3, ip.pulses.subfr, &ip.gains)
		}
	}
	enc.Done()
	if enc.Err() != 0 {
		return dst, ErrBufferOverflow
	}
	n := enc.ConsumedLen()
	body := enc.Bytes()
	if n > len(body) {
		return dst, ErrBufferOverflow
	}
	out := append(dst[:0], fp.toc)
	out = append(out, body[:n]...)
	return out, nil
}

func encodeSmplLsf(enc *RangeEncoder, t *smplTables, st *smplLsfState, config, intf int, lsf *smplLsfParams, codedAsActiveVoice bool) {
	sel := 0
	if intf != 0 {
		if st.prevStage1 != 0 {
			sel = 2
		} else {
			sel = 1
		}
	}
	stage1 := lsf.stage1
	if codedAsActiveVoice {
		var cdf []uint16
		if sel < len(t.lsfSel) {
			cdf = t.lsfSel[sel]
		}
		enc.EncodeCdf(int(stage1), cdf)
	}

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
	enc.EncodeCdf(int(lsf.grid), gridCdf)
	st.prevMatch = m
	st.havePrev = true

	st2 := lsfStage2Row(t, stage1, config, lsf.grid)
	if len(st2) < 16 {
		enc.err = -1
	} else {
		for k := 0; k < 16; k++ {
			enc.EncodeCdf(int(lsf.stage2[k]), st2[k])
		}
	}
	if codedAsActiveVoice {
		enc.EncodeCdf(int(lsf.extra), t.lsfExtra)
	}
}

func encodeSmplPulses(enc *RangeEncoder, cc *ccTables, p2, p3, p4, p6, s1 int32, pp *smplPulseParams) {
	idx := p4 + s1
	bByte := int32(mem8Static(0xe8990 + uint32(p6*3+idx)))
	frameLen4k := bByte * p2 / 320
	subfrLen16 := frameLen4k / p3
	total := pp.total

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
	var fl uint32
	if total > 0 {
		fl = triT(uint32(total - 1))
	}
	fh := triT(uint32(total))
	enc.Encode(fl, fh, ft)

	if total == 0 {
		return
	}

	finalSum := pp.subfr[0] + pp.subfr[1]
	initSum := max(total-subfrLen16*2, 0)
	lo := max(total-80, 0)
	if initSum < lo {
		return
	}
	hiBound := total - lo
	if initSum < hiBound {
		n := int((hiBound - initSum) + 2)
		enc.EncodeCdfWindow(int(finalSum-initSum), cc.splitCmf(total), int(initSum-lo), n)
	}
	if finalSum > 0 {
		encodeSplit3537(enc, cc, finalSum, subfrLen16, pp.subfr[0])
	}
	if finalSum < total {
		encodeSplit3537(enc, cc, total-finalSum, subfrLen16, pp.subfr[2])
	}

	posPer := p2 / p3
	magIdx := 0
	for subfr := int32(0); subfr < p3; subfr++ {
		cnt := pp.subfr[subfr]
		if cnt <= 0 {
			continue
		}
		pos := posPer
		c := cnt
		for k := int32(0); k < cnt; k++ {
			oct := (pos + 7) / 8
			bucket := cc.runlenBucket(oct)
			start := int(bucket.maxSamplesValue() - pos)
			if magIdx >= len(pp.magRuns) {
				enc.err = -1
				return
			}
			m := pp.magRuns[magIdx]
			magIdx++
			enc.EncodeCdfWindow(int(m), bucket.cmf(c), start, int(pos+1))
			if m > 0 || k == 0 {
				pos -= m
			}
			c--
		}
	}

	for _, rs := range pp.signSyms {
		enc.EncodeRawSymbol(rs.sym, rs.nbits)
	}
}

func encodeSplit3537(enc *RangeEncoder, cc *ccTables, count, granularity, s0 int32) {
	lo := min(count, granularity)
	minSplit := max(count-granularity, 0)
	if lo < minSplit || minSplit == lo {
		return
	}
	n := int((lo - minSplit) + 2)
	enc.EncodeCdfWindow(int(s0-minSplit), cc.splitCmf(count), int(minSplit), n)
}

func encodeSmplGains(enc *RangeEncoder, cc *ccTables, p3 int32, subfrCounts [4]int32, gp *smplGainParams) {
	gainMain := gp.gainMain
	gainDelta := gp.gainDelta
	enc.EncodeCdf(int(gainMain), cc.nrgresGain4Cdf())
	enc.EncodeCdf(int(gainDelta), cc.nrgresShape4Cdf())
	const cfgSel int32 = 2

	off6 := p3 * gainDelta
	base7 := gainMain*cc.nrgStep(cfgSel) - 0x154000
	var gainQ [4]int32
	for sf := 0; sf < int(min(p3, 4)); sf++ {
		cbv := cc.gainReconValue(p3 == 4, int32(sf)+off6)
		gainQ[sf] = base7 + (cbv << 4)
	}
	for sf := 0; sf < int(min(p3, 4)); sf++ {
		cnt := subfrCounts[sf]
		if cnt <= 0 {
			continue
		}
		bucket := int32(3)
		if cnt < 30 {
			bucket = (cnt & 0xffff) / 10
		}
		g := (gainQ[sf] + 8192) >> 14
		if g < -85 {
			g = -85
		}
		negPart := (g >> 31) & g
		minOffset := int(-negPart)
		enc.EncodeCdf(int(gp.nrgRes[sf]), cc.fcbgOffsetCdf(int(cfgSel), int(bucket), minOffset))
	}
}

func encodeSmplPitch(enc *RangeEncoder, mem *smplMem, cc *ccTables, st *smplLsfState, p3, p6 int32, subfrCounts [4]int32, pp *smplPitchParams) {
	gp := mem.gPitch
	weightTab := uint32(0xe85b0)
	gainCdfBase := gp + 0x302
	if p6 != 0 {
		weightTab = 0xe8460
		gainCdfBase = gp + 0xc0
	}
	filtCdf0 := gp + 0xdc4
	filtCdf1 := gp + 0xe4c

	var gainAccum int32
	for sf := 0; sf < int(min(p3, 4)); sf++ {
		cnt := subfrCounts[sf]
		gi := pp.gainIdx[sf]
		if p6 != 0 {
			row := gainCdfBase + uint32(st.prevGainIdx*0x22) + 0x22
			enc.EncodeCdf(int(gi), mem.cdfAt(row, 17))
		} else {
			enc.EncodeCdf(int(gi), cc.acbgainRow(st.prevGainIdx))
		}
		st.prevGainIdx = gi
		var w0, w2 int32
		if p6 != 0 {
			w0 = int32(mem.i16(weightTab + uint32(gi)*4))
			w2 = int32(mem.i16(weightTab + uint32(gi)*4 + 2))
		} else {
			w0, w2 = cc.acbgainWeights(gi)
		}
		gainAccum += w0 + 2*w2
		if cnt > 0 {
			fi := pp.filtIdx[sf]
			switch {
			case p6 != 0 && st.prevFiltIdx == -1:
				enc.EncodeCdf(int(fi), mem.cdfAt(filtCdf0, 35))
			case p6 != 0:
				enc.EncodeCdf(int(fi), mem.cdfAt(filtCdf1-uint32(st.prevFiltIdx)*2, 35))
			case st.prevFiltIdx == -1:
				enc.EncodeCdf(int(fi), cc.fcbgainV())
			default:
				enc.EncodeCdf(int(fi), cc.fcbgainVDelta(st.prevFiltIdx))
			}
			st.prevFiltIdx = fi
		}
	}
	avgGain := int32(0)
	if p3 != 0 {
		avgGain = gainAccum / p3
	}
	mode := 2
	if avgGain < 10007 {
		mode = 0
	} else if avgGain < 14085 {
		mode = 1
	}
	tab := loadPitchTables()
	smplEncodeLagsWire(tab, enc, pp.blocksegIdx, &pp.laginds, st.prevLagblk, st.prevLagidx, mode)
	nblk, nidx := smplLagsPredictorAfter(tab, pp.blocksegIdx, &pp.laginds)
	st.prevLagblk = nblk
	st.prevLagidx = nidx
}
