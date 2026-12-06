package mlow

import (
	"context"
	"log/slog"
)

const (
	opusFrameSamps       = 960
	outputSamplesPerMs   = 16
	maxPacketSamps       = 1920
	malformedLogInterval = 100
	LevelTrace           = slog.LevelDebug - 4
)

func silenceSamps(declared int) int {
	return min(max(declared, 1), maxPacketSamps)
}

func internalFrames(frameMs int) (int, bool) {
	if frameMs > 10 {
		return (frameMs + 10) / 20, true
	}
	return 0, false
}

func endpointIsValid(storage, consumed uint32) bool {
	return storage <= consumed && uint64(consumed) <= uint64(storage)+4
}

type FrameReport struct {
	Decoded       uint8
	Concealed     uint8
	OffPoint      uint8
	InactiveOrSid uint8
}

func satAddU8(a uint8, n int) uint8 {
	if n < 0 {
		return a
	}
	if int(a)+n > 255 {
		return 255
	}
	return a + uint8(n)
}

type Decoder struct {
	state              *smplDecoderState
	redundancy         int32
	hadError           bool
	droppedUnsupported uint32
	malformed          uint32
	stateBackup        *smplDecodeRollback
	report             FrameReport
	lastPacketSamps    int
	logger             *slog.Logger
}

func NewDecoder() *Decoder {
	return &Decoder{
		state:           newSmplDecoderState(),
		stateBackup:     newSmplDecodeRollback(),
		lastPacketSamps: opusFrameSamps,
	}
}

func (d *Decoder) SetLogger(l *slog.Logger) {
	d.logger = l
}

func (d *Decoder) log(level slog.Level, msg string, args ...any) {
	if d.logger == nil {
		return
	}
	ctx := context.Background()
	if !d.logger.Enabled(ctx, level) {
		return
	}
	d.logger.Log(ctx, level, msg, args...)
}

func (d *Decoder) LastPacketSamps() int {
	return d.lastPacketSamps
}

func (d *Decoder) TakeFrameReport() FrameReport {
	r := d.report
	d.report = FrameReport{}
	return r
}

func (d *Decoder) SetRedundancy(n int32) {
	d.redundancy = n
}

func (d *Decoder) Reset() {
	d.state = newSmplDecoderState()
	d.stateBackup = newSmplDecodeRollback()
	d.hadError = false
}

func (d *Decoder) Decode(payload []byte) []float32 {
	d.report = FrameReport{}
	if len(payload) == 0 {
		d.report.Concealed = satAddU8(d.report.Concealed, 1)
		return make([]float32, opusFrameSamps)
	}
	if d.redundancy > 0 {
		frames, err := DepackSplitRed(payload)
		if err != nil {
			d.log(slog.LevelWarn, "mlow RED depacketization failed", "err", err)
			d.report.Concealed = satAddU8(d.report.Concealed, 1)
			return make([]float32, opusFrameSamps)
		}
		if len(frames) == 0 {
			return d.decodeFrame(nil)
		}
		d.log(slog.LevelDebug, "mlow RED: redundant + 1 main frame", "redundant", len(frames)-1, "main_bytes", len(frames[len(frames)-1].Data))
		return d.decodeInner(frames[len(frames)-1].Data)
	}
	return d.decodeInner(payload)
}

func (d *Decoder) decodeInner(payload []byte) []float32 {
	if IsMultiframe(payload) {
		return d.decodeMultiframe(payload)
	}
	return d.decodeFrame(payload)
}

func (d *Decoder) noteMalformed() bool {
	d.malformed++
	return d.malformed == 1 || d.malformed%malformedLogInterval == 0
}

func (d *Decoder) decodeMultiframe(payload []byte) []float32 {
	frames, err := SplitMultiframe(payload)
	if err != nil {
		if d.noteMalformed() {
			d.log(slog.LevelWarn, "mlow: failed to parse multiframe packet", "count", d.malformed, "indicator", payload[0], "err", err)
		}
		d.report.Concealed = satAddU8(d.report.Concealed, 1)
		d.lastPacketSamps = opusFrameSamps
		return make([]float32, opusFrameSamps)
	}
	declared := 0
	for _, frame := range frames {
		ms := 0
		if len(frame) > 0 {
			ms = ParseToc(frame[0]).FrameMs
		}
		declared += silenceSamps(16 * max(ms, 0))
	}
	if declared == 0 || declared > maxPacketSamps {
		if d.noteMalformed() {
			d.log(slog.LevelWarn, "mlow: multiframe packet declares samples past the ceiling", "count", d.malformed, "declared", declared, "ceiling", maxPacketSamps)
		}
		d.report.Concealed = satAddU8(d.report.Concealed, 1)
		d.lastPacketSamps = opusFrameSamps
		return make([]float32, opusFrameSamps)
	}

	out := make([]float32, 0, declared)
	for _, frame := range frames {
		out = append(out, d.decodeFrame(frame)...)
	}
	d.lastPacketSamps = declared
	return out
}

func (d *Decoder) decodeFrame(frame []byte) []float32 {
	if len(frame) == 0 {
		d.report.Concealed = satAddU8(d.report.Concealed, 1)
		return make([]float32, opusFrameSamps)
	}
	toc := ParseToc(frame[0])
	if toc.FrameMs > 0 {
		d.lastPacketSamps = outputSamplesPerMs * toc.FrameMs
	}
	if toc.StdOpus {
		outLen := silenceSamps(outputSamplesPerMs * toc.FrameMs)
		d.log(slog.LevelDebug, "mlow: standard-opus TOC -> samples silence", "toc", frame[0], "samples", outLen)
		d.report.OffPoint = satAddU8(d.report.OffPoint, 1)
		return make([]float32, outLen)
	}
	if toc.Sid {
		samps := silenceSamps(d.lastPacketSamps)
		d.log(LevelTrace, "mlow: SID TOC -> samples of silence", "toc", frame[0], "samples", samps)
		d.report.InactiveOrSid = satAddU8(d.report.InactiveOrSid, 1)
		return make([]float32, samps)
	}
	frames, ok := internalFrames(toc.FrameMs)
	dim, val := "", 0
	switch {
	case toc.SampleRate != 16000:
		dim, val = "rate", toc.SampleRate/1000
	case !ok:
		dim, val = "frame_ms", toc.FrameMs
	}
	if dim != "" {
		d.droppedUnsupported++
		if d.droppedUnsupported == 1 || d.droppedUnsupported%malformedLogInterval == 0 {
			d.log(slog.LevelWarn, "mlow: dropping out-of-operating-point frame; the decoder runs 16kHz / 20-120ms", "count", d.droppedUnsupported, dim, val, "toc", frame[0])
		}
		d.report.OffPoint = satAddU8(d.report.OffPoint, 1)
		return make([]float32, silenceSamps(d.lastPacketSamps))
	}
	return d.decodeActiveFrame(frame, frames*smplIntfLen, frames, toc.Active)
}

func (d *Decoder) decodeActiveFrame(frame []byte, outLen, frames int, codedAsActiveVoice bool) []float32 {
	config := int(frame[0]>>2) & 1
	tbl := loadSmplTables()
	synthT := loadSmplSynthTables()
	mem := loadSmplMem()
	cc := loadCcTables()
	dec := NewRangeDecoder(frame[1:])

	lowRate := (frame[0]>>2)&1 != 0
	subframes := 4
	if lowRate {
		subframes = 2
	}

	d.stateBackup.save(d.state)

	out := make([]float32, 0, frames*smplIntfLen)
	packetLags := make([]float32, 0, frames*8)
	var avgNormBr float32
	activeVoice := int32(0)
	if codedAsActiveVoice {
		activeVoice = 1
	}
	for f := 0; f < frames; f++ {
		lsf := decodeSmplLsf(dec, tbl, &d.state.lstate, config, f, codedAsActiveVoice)
		pulses := decodeSmplPulses(dec, cc, smplIntfLen, int32(subframes), activeVoice, int32(config), lsf.stage1)
		voiced := lsf.stage1 == 1
		params := celpDecParams{
			voiced:   voiced,
			sfPulses: pulses.subfr,
		}
		for _, c := range pulses.subfr {
			params.totalPulses += c
		}
		if voiced {
			pr := decodeSmplPitch(dec, mem, cc, &d.state.lstate, smplIntfLen, int32(subframes), int32(config), pulses.subfr)
			for b := 0; b < 8; b++ {
				params.blockLags[b] = float32(min(float64(float64(pr.blockLags[b])*0.5)+32.0, 320.0))
			}
			for sf := 0; sf < 4; sf++ {
				params.acbgIdx[sf] = pr.gainIdx[sf]
				params.fcbgIdx[sf] = max(pr.filtIdx[sf], 0)
			}
		} else {
			g := decodeSmplGains(dec, cc, int32(subframes), pulses.subfr)
			params.nrgresDbqQ14 = g.gainQ
			params.fcbgIdx = g.nrgRes
		}
		packetLags = append(packetLags, params.blockLags[:]...)
		avgNormBr += smplGetNormalizedBitrate(params.totalPulses, smplIntfLen)

		nlsf := smplReconstructNlsf(synthT, int(lsf.stage1), config, int(lsf.grid), &lsf.stage2, d.state.prevNlsf)
		var sig [smplIntfLen]float32
		d.state.celp.synthFrame(nlsf, int(lsf.extra), pulses.pulses, &params, lowRate, smplIntfLen, subframes, sig[:])
		d.state.prevNlsf = nlsf
		out = append(out, sig[:]...)
	}

	consumedBytes := (uint32(max(dec.Tell(), 0)) + 7) / 8
	body := dec.Storage()
	if !endpointIsValid(body, consumedBytes) || dec.Err() != 0 {
		if dec.Err() != 0 {
			d.hadError = true
		}
		d.stateBackup.restore(d.state)
		if d.noteMalformed() {
			d.log(slog.LevelWarn, "mlow: concealing malformed frame", "count", d.malformed, "toc", frame[0], "consumed", consumedBytes, "body", body)
		}
		d.report.Concealed = satAddU8(d.report.Concealed, 1)
		return make([]float32, outLen)
	}
	d.report.Decoded = satAddU8(d.report.Decoded, frames)

	smplHarmPostfilter(d.state.harm, out, len(out), packetLags, len(packetLags), avgNormBr/float32(frames))

	for i, v := range out {
		if v < -1.0 {
			out[i] = -1.0
		} else if v > 1.0 {
			out[i] = 1.0
		}
	}
	if outLen > 0 && outLen != len(out) {
		resized := make([]float32, outLen)
		copy(resized, out)
		out = resized
	}
	if dec.Err() != 0 {
		d.hadError = true
		d.log(slog.LevelWarn, "mlow: range decoder raised its error flag after active-frame decode")
	}
	d.log(LevelTrace, "mlow: active frame decoded", "samples", len(out), "config", config)
	return out
}
