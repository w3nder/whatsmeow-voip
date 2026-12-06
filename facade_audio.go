package voip

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
)

const (
	WASampleRate       uint32 = 16_000
	WAFrameSamples            = 960
	WADecodeMaxSamples        = 1_920
)

type audioEndpointsKind uint8

const (
	audioEndpointsPCM audioEndpointsKind = iota
	audioEndpointsPCMOpus
	audioEndpointsEncoded
)

type audioEndpoints struct {
	kind          audioEndpointsKind
	format        media.AudioFormat
	source        engine.AudioSource
	sink          engine.AudioSink
	encodedSource engine.EncodedAudioSource
	encodedSink   engine.EncodedAudioSink
}

func (a *audioEndpoints) config() engine.MediaAudioSpec {
	switch a.kind {
	case audioEndpointsPCMOpus:
		return engine.MediaAudioSpec{Format: media.AudioFormatOpus16kHz60ms, IO: media.AudioIOPCM}
	case audioEndpointsEncoded:
		return engine.MediaAudioSpec{Format: a.format, IO: media.AudioIOEncoded}
	default:
		return engine.MediaAudioSpec{Format: media.AudioFormatMLOW16kHz60ms, IO: media.AudioIOPCM}
	}
}

func (a *audioEndpoints) signalingRate() uint32 {
	return a.config().Format.SignalingRate
}

func (a *audioEndpoints) isEncoded() bool {
	return a.kind == audioEndpointsEncoded
}

func (a *audioEndpoints) ports() engine.MediaAudioPorts {
	if a.kind == audioEndpointsEncoded {
		return engine.EncodedAudioPorts(a.encodedSource, a.encodedSink)
	}
	return engine.PCMAudioPorts(a.source, a.sink)
}

type mediaEndpoints struct {
	audio *audioEndpoints
	video *videoEndpoints
}

func (m *mediaEndpoints) setAudio(source engine.AudioSource, sink engine.AudioSink) {
	m.audio = &audioEndpoints{kind: audioEndpointsPCM, source: source, sink: sink}
}

func (m *mediaEndpoints) setAudioOpus(source engine.AudioSource, sink engine.AudioSink) {
	m.audio = &audioEndpoints{kind: audioEndpointsPCMOpus, source: source, sink: sink}
}

func (m *mediaEndpoints) setEncodedAudio(format media.AudioFormat, source engine.EncodedAudioSource, sink engine.EncodedAudioSink) {
	m.audio = &audioEndpoints{kind: audioEndpointsEncoded, format: format, encodedSource: source, encodedSink: sink}
}

func (m *mediaEndpoints) setVideo(source engine.VideoSource, sink engine.VideoSink) {
	m.video = newVideoEndpoints(source, sink)
}

var ErrPCMFrameSize = errors.New("voip: PCM frames must hold exactly 960 samples")

type PCMAudio struct {
	mic     *engine.Mailbox[[]int16]
	speaker *engine.Mailbox[[]int16]
}

func NewPCMAudio(micCapacity, speakerCapacity int) *PCMAudio {
	if micCapacity < 1 {
		micCapacity = 1
	}
	if speakerCapacity < 1 {
		speakerCapacity = 1
	}
	return &PCMAudio{
		mic:     engine.NewBoundedMailbox[[]int16](micCapacity),
		speaker: engine.NewBoundedMailbox[[]int16](speakerCapacity),
	}
}

func (p *PCMAudio) Frames() *engine.Mailbox[[]int16] {
	return p.mic
}

func (p *PCMAudio) Playout() *engine.Mailbox[[]int16] {
	return p.speaker
}

func (p *PCMAudio) WriteFrame(ctx context.Context, frame []int16) error {
	if len(frame) != WAFrameSamples {
		return ErrPCMFrameSize
	}
	return p.mic.Send(ctx, append([]int16(nil), frame...))
}

func (p *PCMAudio) WriteFloat32(ctx context.Context, frame []float32) error {
	if len(frame) != WAFrameSamples {
		return ErrPCMFrameSize
	}
	return p.mic.Send(ctx, Float32ToPCM16(frame))
}

func (p *PCMAudio) ReadFrame(ctx context.Context) ([]int16, error) {
	return p.speaker.Recv(ctx)
}

func (p *PCMAudio) ReadFloat32(ctx context.Context) ([]float32, error) {
	frame, err := p.speaker.Recv(ctx)
	if err != nil {
		return nil, err
	}
	return PCM16ToFloat32(frame), nil
}

func (p *PCMAudio) Close() {
	p.mic.Close()
	p.speaker.Close()
}

func Float32ToPCM16(frame []float32) []int16 {
	out := make([]int16, len(frame))
	for i, sample := range frame {
		v := float64(sample)
		if math.IsNaN(v) {
			v = 0
		}
		v = math.Max(-1, math.Min(1, v))
		out[i] = int16(math.Round(v * 32767))
	}
	return out
}

func PCM16ToFloat32(frame []int16) []float32 {
	out := make([]float32, len(frame))
	for i, sample := range frame {
		out[i] = float32(sample) / 32768
	}
	return out
}

func StreamPCM16(ctx context.Context, src io.Reader, audio *PCMAudio) error {
	buf := make([]byte, WAFrameSamples*2)
	for {
		if _, err := io.ReadFull(src, buf); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil
			}
			return err
		}
		frame := make([]int16, WAFrameSamples)
		for i := range frame {
			frame[i] = int16(binary.LittleEndian.Uint16(buf[2*i:]))
		}
		if err := audio.mic.Send(ctx, frame); err != nil {
			return err
		}
	}
}

func DrainPCM16(ctx context.Context, audio *PCMAudio, dst io.Writer) error {
	for {
		frame, err := audio.speaker.Recv(ctx)
		if err != nil {
			if errors.Is(err, engine.ErrMailboxClosed) {
				return nil
			}
			return err
		}
		buf := make([]byte, 2*len(frame))
		for i, sample := range frame {
			binary.LittleEndian.PutUint16(buf[2*i:], uint16(sample))
		}
		if _, err := dst.Write(buf); err != nil {
			return err
		}
	}
}

type EncodedAudio struct {
	frames *engine.Mailbox[[]byte]
	sink   *engine.Mailbox[engine.MediaEncodedFrame]
}

func NewEncodedAudio(sourceCapacity, sinkCapacity int) *EncodedAudio {
	if sourceCapacity < 1 {
		sourceCapacity = 1
	}
	if sinkCapacity < 1 {
		sinkCapacity = 1
	}
	return &EncodedAudio{
		frames: engine.NewBoundedMailbox[[]byte](sourceCapacity),
		sink:   engine.NewBoundedMailbox[engine.MediaEncodedFrame](sinkCapacity),
	}
}

func (e *EncodedAudio) EncodedFrames() *engine.Mailbox[[]byte] {
	return e.frames
}

func (e *EncodedAudio) EncodedSink() *engine.Mailbox[engine.MediaEncodedFrame] {
	return e.sink
}

type VideoPipe struct {
	frames *engine.Mailbox[[]byte]
	timed  *engine.Mailbox[engine.TimedVideoFrame]
	sink   *engine.Mailbox[h264.VideoFrame]
	stride uint32
}

func NewVideoPipe(stride uint32, timed bool) *VideoPipe {
	p := &VideoPipe{
		frames: engine.NewBoundedMailbox[[]byte](VideoInChannelCap),
		sink:   engine.NewBoundedMailbox[h264.VideoFrame](VideoOutChannelCap),
		stride: stride,
	}
	if timed {
		p.timed = engine.NewBoundedMailbox[engine.TimedVideoFrame](VideoInChannelCap)
	}
	return p
}

func (p *VideoPipe) VideoFrames() *engine.Mailbox[[]byte] {
	return p.frames
}

func (p *VideoPipe) TimedVideoFrames() *engine.Mailbox[engine.TimedVideoFrame] {
	return p.timed
}

func (p *VideoPipe) RTPTimestampStride() uint32 {
	return p.stride
}

func (p *VideoPipe) VideoPlayout() *engine.Mailbox[h264.VideoFrame] {
	return p.sink
}

func (p *VideoPipe) SendAccessUnit(ctx context.Context, accessUnit []byte) error {
	return p.frames.Send(ctx, append([]byte(nil), accessUnit...))
}

func (p *VideoPipe) SendTimedAccessUnit(ctx context.Context, frame engine.TimedVideoFrame) error {
	if p.timed == nil {
		return errors.New("voip: video pipe was created without a timed source")
	}
	return p.timed.Send(ctx, frame)
}

func (p *VideoPipe) Receive(ctx context.Context) (h264.VideoFrame, error) {
	return p.sink.Recv(ctx)
}

func (p *VideoPipe) Close() {
	p.frames.Close()
	if p.timed != nil {
		p.timed.Close()
	}
	p.sink.Close()
}
