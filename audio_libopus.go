package voip

import (
	"runtime"
	"slices"
	"strconv"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/opus"
)

const (
	waBitrate          = 24_000
	waComplexity       = 5
	opusMaxPacketBytes = 1_275
)

type OpusAudioErrorKind uint8

const (
	OpusAudioEncoderInit OpusAudioErrorKind = iota
	OpusAudioMLOWEncoderInit
	OpusAudioMaxBandwidth
	OpusAudioBandwidth
	OpusAudioBitrate
	OpusAudioComplexity
	OpusAudioDTX
	OpusAudioFrameSize
	OpusAudioEncode
	OpusAudioPacketize
	OpusAudioDecoderInit
	OpusAudioDecode
	OpusAudioDepacketize
)

type OpusAudioError struct {
	Kind     OpusAudioErrorKind
	Expected int
	Actual   int
	Err      error
}

func (e *OpusAudioError) Error() string {
	var prefix string
	switch e.Kind {
	case OpusAudioEncoderInit:
		prefix = "opus encoder init"
	case OpusAudioMLOWEncoderInit:
		prefix = "opus MLOW-escape encoder init"
	case OpusAudioMaxBandwidth:
		prefix = "opus set_max_bandwidth"
	case OpusAudioBandwidth:
		prefix = "opus set_bandwidth"
	case OpusAudioBitrate:
		prefix = "opus set_bitrate"
	case OpusAudioComplexity:
		prefix = "opus set_complexity"
	case OpusAudioDTX:
		prefix = "opus set_dtx"
	case OpusAudioFrameSize:
		return "WAOpusEncoder expects exactly " + strconv.Itoa(e.Expected) + " samples, got " + strconv.Itoa(e.Actual)
	case OpusAudioEncode:
		prefix = "opus encode"
	case OpusAudioPacketize:
		prefix = "packetize Opus for MLOW"
	case OpusAudioDecoderInit:
		prefix = "opus decoder init"
	case OpusAudioDecode:
		prefix = "opus decode"
	default:
		prefix = "depacketize Opus from MLOW"
	}
	if e.Err == nil {
		return prefix
	}
	return prefix + ": " + e.Err.Error()
}

func (e *OpusAudioError) Unwrap() error {
	return e.Err
}

func (e *OpusAudioError) Is(target error) bool {
	t, ok := target.(*OpusAudioError)
	if !ok || t.Kind != e.Kind {
		return false
	}
	return e.Kind != OpusAudioFrameSize || (t.Expected == e.Expected && t.Actual == e.Actual)
}

func opusAudioError(kind OpusAudioErrorKind, err error) *OpusAudioError {
	return &OpusAudioError{Kind: kind, Err: err}
}

type WAOpusEncoder struct {
	enc               *opus.Encoder
	frameSamples      int
	requireMLOWEscape bool
}

func NewWAOpusEncoder() (*WAOpusEncoder, error) {
	enc, err := opus.NewEncoder(int(WASampleRate), opus.Mono, opus.ApplicationVoIP)
	if err != nil {
		return nil, opusAudioError(OpusAudioEncoderInit, err)
	}
	if err := finishOpusEncoderInit(enc); err != nil {
		_ = enc.Close()
		return nil, err
	}
	return newWAOpusEncoder(enc, false), nil
}

func NewWAOpusEncoderMLOWEscape() (*WAOpusEncoder, error) {
	enc, err := opus.NewEncoder(int(WASampleRate), opus.Mono, opus.ApplicationLowDelay)
	if err != nil {
		return nil, opusAudioError(OpusAudioMLOWEncoderInit, err)
	}
	if err := configureMLOWEscapeEncoder(enc); err != nil {
		_ = enc.Close()
		return nil, err
	}
	return newWAOpusEncoder(enc, true), nil
}

func configureMLOWEscapeEncoder(enc *opus.Encoder) error {
	if err := finishOpusEncoderInit(enc); err != nil {
		return err
	}
	if err := enc.SetMaxBandwidth(opus.BandwidthWideband); err != nil {
		return opusAudioError(OpusAudioMaxBandwidth, err)
	}
	if err := enc.SetBandwidth(opus.BandwidthWideband); err != nil {
		return opusAudioError(OpusAudioBandwidth, err)
	}
	return nil
}

func finishOpusEncoderInit(enc *opus.Encoder) error {
	if err := enc.SetBitrate(opus.Bitrate(waBitrate)); err != nil {
		return opusAudioError(OpusAudioBitrate, err)
	}
	if err := enc.SetComplexity(waComplexity); err != nil {
		return opusAudioError(OpusAudioComplexity, err)
	}
	if err := enc.SetDTX(true); err != nil {
		return opusAudioError(OpusAudioDTX, err)
	}
	return nil
}

func newWAOpusEncoder(enc *opus.Encoder, requireMLOWEscape bool) *WAOpusEncoder {
	encoder := &WAOpusEncoder{enc: enc, frameSamples: WAFrameSamples, requireMLOWEscape: requireMLOWEscape}
	runtime.AddCleanup(encoder, closeOpusEncoder, enc)
	return encoder
}

func closeOpusEncoder(enc *opus.Encoder) {
	_ = enc.Close()
}

func (e *WAOpusEncoder) Encode(pcm []int16) ([]byte, error) {
	if len(pcm) != e.frameSamples {
		return nil, &OpusAudioError{Kind: OpusAudioFrameSize, Expected: e.frameSamples, Actual: len(pcm)}
	}
	payload := make([]byte, opusMaxPacketBytes)
	n, err := e.enc.Encode(pcm, payload)
	if err != nil {
		return nil, opusAudioError(OpusAudioEncode, err)
	}
	payload = payload[:n]
	if e.requireMLOWEscape {
		payload, err = engine.PacketizeOpusForMLOW(payload)
		if err != nil {
			return nil, opusAudioError(OpusAudioPacketize, err)
		}
	}
	return payload, nil
}

type WAOpusDecoder struct {
	dec           *opus.Decoder
	packetScratch []byte
	pcmScratch    []int16
}

func NewWAOpusDecoder() (*WAOpusDecoder, error) {
	dec, err := opus.NewDecoder(int(WASampleRate), opus.Mono)
	if err != nil {
		return nil, opusAudioError(OpusAudioDecoderInit, err)
	}
	decoder := &WAOpusDecoder{
		dec:           dec,
		packetScratch: make([]byte, 0, opusMaxPacketBytes),
		pcmScratch:    make([]int16, WADecodeMaxSamples),
	}
	runtime.AddCleanup(decoder, closeOpusDecoder, dec)
	return decoder, nil
}

func closeOpusDecoder(dec *opus.Decoder) {
	_ = dec.Close()
}

func (d *WAOpusDecoder) Decode(packet []byte) ([]int16, error) {
	return d.decodePacket(packet)
}

func (d *WAOpusDecoder) DecodeMLOWEscape(packet []byte) ([]int16, error) {
	d.packetScratch = append(d.packetScratch[:0], packet...)
	if err := engine.DepacketizeOpusFromMLOW(d.packetScratch); err != nil {
		return nil, opusAudioError(OpusAudioDepacketize, err)
	}
	return d.decodePacket(d.packetScratch)
}

func (d *WAOpusDecoder) decodePacket(packet []byte) ([]int16, error) {
	d.pcmScratch = d.pcmScratch[:WADecodeMaxSamples]
	n, err := d.dec.Decode(packet, d.pcmScratch, false)
	if err != nil {
		return nil, opusAudioError(OpusAudioDecode, err)
	}
	d.pcmScratch = d.pcmScratch[:n]
	return d.pcmScratch, nil
}

type libopusAudioCodec struct {
	decoder *WAOpusDecoder
	encoder *WAOpusEncoder
}

func newLibopusAudioCodec() (*libopusAudioCodec, error) {
	decoder, err := NewWAOpusDecoder()
	if err != nil {
		return nil, err
	}
	encoder, err := NewWAOpusEncoder()
	if err != nil {
		return nil, err
	}
	return &libopusAudioCodec{decoder: decoder, encoder: encoder}, nil
}

func newLibopusDecoderOnlyCodec() (*libopusAudioCodec, error) {
	decoder, err := NewWAOpusDecoder()
	if err != nil {
		return nil, err
	}
	return &libopusAudioCodec{decoder: decoder}, nil
}

func (c *libopusAudioCodec) Decode(payload []byte, out []int16) ([]int16, error) {
	pcm, err := c.decoder.Decode(payload)
	if err != nil {
		return out, engine.ErrForeignInvalidPayload
	}
	return append(out, pcm...), nil
}

func (c *libopusAudioCodec) Conceal(samples int, out []int16) []int16 {
	if samples <= 0 {
		return out
	}
	n := len(out)
	out = slices.Grow(out, samples)[:n+samples]
	clear(out[n:])
	return out
}

func (c *libopusAudioCodec) Encode(pcm []int16, out []byte) ([]byte, error) {
	if c.encoder == nil {
		return out, engine.ErrForeignBadFrameSize
	}
	payload, err := c.encoder.Encode(pcm)
	if err != nil {
		return out, engine.ErrForeignBadFrameSize
	}
	return append(out, payload...), nil
}

type libopusCodecFactory struct{}

func (libopusCodecFactory) Create() (engine.ForeignAudioCodec, bool) {
	codec, err := newLibopusDecoderOnlyCodec()
	if err != nil {
		vlog().Warn("voip: libopus unavailable for a group participant", "error", err)
		return nil, false
	}
	return codec, true
}

func withPlatformAudioCodec(callEngine *engine.CallEngine) *engine.CallEngine {
	callEngine = callEngine.WithForeignAudioCodecFactory(libopusCodecFactory{})
	codec, err := newLibopusAudioCodec()
	if err != nil {
		vlog().Warn("voip: libopus unavailable for this call, Opus will not decode", "error", err)
		return callEngine
	}
	return callEngine.WithForeignAudioCodec(codec)
}
