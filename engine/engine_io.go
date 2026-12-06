package engine

import (
	"net/netip"

	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/stats"
)

type Input interface {
	isInput()
}

type RelayPacketInput struct {
	Packet []byte
}

type MicFrameInput struct {
	PCM []int16
}

type EncodedAudioInput struct {
	Payload []byte
}

type VideoFrameInput struct {
	AccessUnit []byte
}

type TimeoutInput struct{}

func (RelayPacketInput) isInput()  {}
func (MicFrameInput) isInput()     {}
func (EncodedAudioInput) isInput() {}
func (VideoFrameInput) isInput()   {}
func (TimeoutInput) isInput()      {}

type Output interface {
	isOutput()
}

type TransmitOutput struct {
	Packet []byte
}

type RetransmitVideoOutput struct {
	Packet []byte
}

type PlayoutOutput struct {
	PCM []int16
}

type EncodedAudioOutput struct {
	Frame EncodedAudioFrame
}

type VideoPlayoutOutput struct {
	Frame h264.VideoFrame
}

type EventOutput struct {
	Event CallEvent
}

type ReconnectRelayOutput struct {
	Addr netip.AddrPort
}

type TimeoutOutput struct {
	Deadline stats.Millis
}

func (TransmitOutput) isOutput()        {}
func (RetransmitVideoOutput) isOutput() {}
func (PlayoutOutput) isOutput()         {}
func (EncodedAudioOutput) isOutput()    {}
func (VideoPlayoutOutput) isOutput()    {}
func (EventOutput) isOutput()           {}
func (ReconnectRelayOutput) isOutput()  {}
func (TimeoutOutput) isOutput()         {}
