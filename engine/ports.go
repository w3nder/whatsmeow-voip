package engine

import (
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/stats"
)

type AudioSource interface {
	Frames() *Mailbox[[]int16]
}

type AudioSink interface {
	Playout() *Mailbox[[]int16]
}

type EncodedAudioSource interface {
	EncodedFrames() *Mailbox[[]byte]
}

type EncodedAudioSink interface {
	EncodedSink() *Mailbox[MediaEncodedFrame]
}

type TimedVideoFrame struct {
	Data       []byte
	Timestamp  uint32
	CapturedAt time.Time
}

type VideoInput struct {
	Data       []byte
	Timestamp  uint32
	Generation uint64
	CapturedAt time.Time
}

type VideoSource interface {
	VideoFrames() *Mailbox[[]byte]
	TimedVideoFrames() *Mailbox[TimedVideoFrame]
	RTPTimestampStride() uint32
}

type VideoSink interface {
	VideoPlayout() *Mailbox[h264.VideoFrame]
}

type mailboxAudioSource struct{ m *Mailbox[[]int16] }

func (s mailboxAudioSource) Frames() *Mailbox[[]int16] { return s.m }

func AudioSourceFromMailbox(m *Mailbox[[]int16]) AudioSource {
	return mailboxAudioSource{m: m}
}

type mailboxAudioSink struct{ m *Mailbox[[]int16] }

func (s mailboxAudioSink) Playout() *Mailbox[[]int16] { return s.m }

func AudioSinkFromMailbox(m *Mailbox[[]int16]) AudioSink {
	return mailboxAudioSink{m: m}
}

type mailboxEncodedSource struct{ m *Mailbox[[]byte] }

func (s mailboxEncodedSource) EncodedFrames() *Mailbox[[]byte] { return s.m }

func EncodedAudioSourceFromMailbox(m *Mailbox[[]byte]) EncodedAudioSource {
	return mailboxEncodedSource{m: m}
}

type mailboxEncodedSink struct{ m *Mailbox[MediaEncodedFrame] }

func (s mailboxEncodedSink) EncodedSink() *Mailbox[MediaEncodedFrame] { return s.m }

func EncodedAudioSinkFromMailbox(m *Mailbox[MediaEncodedFrame]) EncodedAudioSink {
	return mailboxEncodedSink{m: m}
}

type mailboxVideoSource struct{ m *Mailbox[[]byte] }

func (s mailboxVideoSource) VideoFrames() *Mailbox[[]byte]             { return s.m }
func (mailboxVideoSource) TimedVideoFrames() *Mailbox[TimedVideoFrame] { return nil }
func (mailboxVideoSource) RTPTimestampStride() uint32                  { return media.VideoTSStride15FPS }

func VideoSourceFromMailbox(m *Mailbox[[]byte]) VideoSource {
	return mailboxVideoSource{m: m}
}

type mailboxVideoSink struct{ m *Mailbox[h264.VideoFrame] }

func (s mailboxVideoSink) VideoPlayout() *Mailbox[h264.VideoFrame] { return s.m }

func VideoSinkFromMailbox(m *Mailbox[h264.VideoFrame]) VideoSink {
	return mailboxVideoSink{m: m}
}

type MediaAudioPorts struct {
	IO            media.AudioIO
	Source        AudioSource
	Sink          AudioSink
	EncodedSource EncodedAudioSource
	EncodedSink   EncodedAudioSink
}

func PCMAudioPorts(source AudioSource, sink AudioSink) MediaAudioPorts {
	return MediaAudioPorts{IO: media.AudioIOPCM, Source: source, Sink: sink}
}

func EncodedAudioPorts(source EncodedAudioSource, sink EncodedAudioSink) MediaAudioPorts {
	return MediaAudioPorts{IO: media.AudioIOEncoded, EncodedSource: source, EncodedSink: sink}
}

type MediaVideoChannels struct {
	Control       *VideoControlReceiver
	ControlSender *VideoControlSender
	VideoIn       *Mailbox[[]byte]
	TimedVideoIn  *Mailbox[VideoInput]
	VideoOut      *Mailbox[h264.VideoFrame]
}

type VideoTeardownHook func()

type PeerVideoOrientation struct {
	Participant *types.JID
	Orientation uint8
}

type GroupEpochInit struct {
	TransactionID uint32
	Epoch         MediaGroupEpoch
}

type MediaOpenContext struct {
	Audio                 MediaAudioPorts
	OnMediaConnected      stats.MediaConnectedHook
	VideoChannels         MediaVideoChannels
	VideoTeardown         VideoTeardownHook
	PeerVideoOrientations []PeerVideoOrientation
	Muted                 *atomic.Bool
	GroupEpoch            *GroupEpochInit
	InitialCodec          *media.AudioCodec
}

func MediaOpenContextForTest() MediaOpenContext {
	mic := NewBoundedMailbox[[]int16](1)
	mic.Close()
	speaker := NewBoundedMailbox[[]int16](1)
	speaker.Close()
	controlSender, control := NewVideoControlChannel()
	videoIn := NewBoundedMailbox[[]byte](1)
	videoIn.Close()
	timedVideoIn := NewBoundedMailbox[VideoInput](1)
	timedVideoIn.Close()
	videoOut := NewBoundedMailbox[h264.VideoFrame](1)
	videoOut.Close()
	return MediaOpenContext{
		Audio: PCMAudioPorts(AudioSourceFromMailbox(mic), AudioSinkFromMailbox(speaker)),
		VideoChannels: MediaVideoChannels{
			Control:       control,
			ControlSender: controlSender,
			VideoIn:       videoIn,
			TimedVideoIn:  timedVideoIn,
			VideoOut:      videoOut,
		},
		PeerVideoOrientations: nil,
		Muted:                 new(atomic.Bool),
	}
}
