package engine

import (
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stats"
)

type CallEvent interface {
	HeapBytes() int
	isCallEvent()
}

type RelayAllocatedEvent struct{}

type MediaConnectedEvent struct{}

type ForeignAudioEvent struct {
	Data []byte
}

type ForeignGroupAudioEvent struct {
	Frame MediaEncodedFrame
}

type AudioFormatMismatchEvent struct {
	ExpectedRate  uint32
	ReceivedRates []uint32
}

type RelayAllocateFailedEvent struct {
	Code uint16
}

type RelayAllocateTimedOutEvent struct{}

type MediaSetupFailedEvent struct {
	Reason string
}

type RelayReconnectTimedOutEvent struct{}

type PeerVideoStateChangedEvent struct {
	Source       types.JID
	CallCreator  types.JID
	State        signaling.VideoState
	Orientation  *uint8
	UpgradeToken *MediaVideoUpgradeToken
}

type VideoKeyframeNeededEvent struct{}

type GroupUpdatedEvent struct {
	Update *signaling.GroupCallUpdate
}

type WaitingRoomUpdatedEvent struct {
	Room *signaling.WaitingRoom
}

type WaitingRoomHeartbeatFailedEvent struct{}

type GroupControlRejectedEvent struct {
	Control MediaGroupControlKind
}

type GroupRekeyFailedEvent struct{}

type HandRaisedEvent struct {
	Participant types.JID
	Raised      bool
}

type ScreenShareChangedEvent struct {
	Participant types.JID
	ScreenShare signaling.ScreenShare
}

type PeerMuteChangedEvent struct {
	Participant types.JID
	Muted       bool
}

type ReactionEvent struct {
	Participant types.JID
	Device      types.JID
	PID         *uint32
	Emoji       *string
	Removed     bool
}

type RTCPReceivedEvent struct {
	PacketTypes     []uint8
	SenderSSRC      uint32
	ReferencedSSRCs []uint32
	ReportsAudio    bool
	ReportsVideo    bool
	ReportBlocks    []media.RTCPReportBlock
	Feedback        []media.RTCPFeedback
}

type OutboundMediaDroppedEvent struct {
	VideoAccessUnits uint32
	Packets          uint32
}

type AudioSilentEvent struct {
	SilentForMS    stats.Millis
	RTPReceived    uint32
	FramesProduced uint32
	DominantReason stats.MediaSilenceReason
}

type AudioCodecSwitchedEvent struct {
	From            media.AudioCodec
	To              media.AudioCodec
	Source          MediaCodecDecisionSource
	PacketsObserved uint32
}

type AudioCodecSourceIsFixedEvent struct {
	Sending     media.AudioCodec
	PeerExpects media.AudioCodec
	Source      MediaCodecDecisionSource
}

type AudioReceptionStalledEvent struct {
	SilentForMS stats.Millis
}

type ClosedEvent struct {
	Reason MediaCloseReason
}

func (RelayAllocatedEvent) isCallEvent()             {}
func (MediaConnectedEvent) isCallEvent()             {}
func (ForeignAudioEvent) isCallEvent()               {}
func (ForeignGroupAudioEvent) isCallEvent()          {}
func (AudioFormatMismatchEvent) isCallEvent()        {}
func (RelayAllocateFailedEvent) isCallEvent()        {}
func (RelayAllocateTimedOutEvent) isCallEvent()      {}
func (MediaSetupFailedEvent) isCallEvent()           {}
func (RelayReconnectTimedOutEvent) isCallEvent()     {}
func (PeerVideoStateChangedEvent) isCallEvent()      {}
func (VideoKeyframeNeededEvent) isCallEvent()        {}
func (GroupUpdatedEvent) isCallEvent()               {}
func (WaitingRoomUpdatedEvent) isCallEvent()         {}
func (WaitingRoomHeartbeatFailedEvent) isCallEvent() {}
func (GroupControlRejectedEvent) isCallEvent()       {}
func (GroupRekeyFailedEvent) isCallEvent()           {}
func (HandRaisedEvent) isCallEvent()                 {}
func (ScreenShareChangedEvent) isCallEvent()         {}
func (PeerMuteChangedEvent) isCallEvent()            {}
func (ReactionEvent) isCallEvent()                   {}
func (RTCPReceivedEvent) isCallEvent()               {}
func (OutboundMediaDroppedEvent) isCallEvent()       {}
func (AudioSilentEvent) isCallEvent()                {}
func (AudioCodecSwitchedEvent) isCallEvent()         {}
func (AudioCodecSourceIsFixedEvent) isCallEvent()    {}
func (AudioReceptionStalledEvent) isCallEvent()      {}
func (ClosedEvent) isCallEvent()                     {}

func (RelayAllocatedEvent) HeapBytes() int             { return 0 }
func (MediaConnectedEvent) HeapBytes() int             { return 0 }
func (RelayAllocateFailedEvent) HeapBytes() int        { return 0 }
func (RelayAllocateTimedOutEvent) HeapBytes() int      { return 0 }
func (RelayReconnectTimedOutEvent) HeapBytes() int     { return 0 }
func (VideoKeyframeNeededEvent) HeapBytes() int        { return 0 }
func (WaitingRoomHeartbeatFailedEvent) HeapBytes() int { return 0 }
func (GroupControlRejectedEvent) HeapBytes() int       { return 0 }
func (GroupRekeyFailedEvent) HeapBytes() int           { return 0 }
func (OutboundMediaDroppedEvent) HeapBytes() int       { return 0 }
func (AudioSilentEvent) HeapBytes() int                { return 0 }
func (AudioCodecSwitchedEvent) HeapBytes() int         { return 0 }
func (AudioCodecSourceIsFixedEvent) HeapBytes() int    { return 0 }
func (AudioReceptionStalledEvent) HeapBytes() int      { return 0 }

func (e ForeignAudioEvent) HeapBytes() int {
	return len(e.Data)
}

func (e ForeignGroupAudioEvent) HeapBytes() int {
	return len(e.Frame.Data) + optJIDHeapBytes(e.Frame.Sender) + optJIDHeapBytes(e.Frame.Device)
}

func (e AudioFormatMismatchEvent) HeapBytes() int {
	return cap(e.ReceivedRates) * 4
}

func (e MediaSetupFailedEvent) HeapBytes() int {
	return len(e.Reason)
}

func (e PeerVideoStateChangedEvent) HeapBytes() int {
	return jidHeapBytes(e.Source) + jidHeapBytes(e.CallCreator)
}

func (e GroupUpdatedEvent) HeapBytes() int {
	return sizeOfGroupCallUpdate + groupCallUpdateHeapBytes(e.Update)
}

func (e WaitingRoomUpdatedEvent) HeapBytes() int {
	return sizeOfWaitingRoom + waitingRoomHeapBytes(e.Room)
}

func (e HandRaisedEvent) HeapBytes() int {
	return jidHeapBytes(e.Participant)
}

func (e ScreenShareChangedEvent) HeapBytes() int {
	return jidHeapBytes(e.Participant)
}

func (e PeerMuteChangedEvent) HeapBytes() int {
	return jidHeapBytes(e.Participant)
}

func (e ReactionEvent) HeapBytes() int {
	return jidHeapBytes(e.Participant) + jidHeapBytes(e.Device) + optStringHeapBytes(e.Emoji)
}

func (e RTCPReceivedEvent) HeapBytes() int {
	n := cap(e.PacketTypes) + cap(e.ReferencedSSRCs)*4 + cap(e.ReportBlocks)*sizeOfRTCPReportBlock
	for i := range e.ReportBlocks {
		n += cap(e.ReportBlocks[i].ProfileExtension)
	}
	n += cap(e.Feedback) * sizeOfRTCPFeedback
	for i := range e.Feedback {
		n += cap(e.Feedback[i].FCI)
	}
	return n
}

func (e ClosedEvent) HeapBytes() int {
	switch e.Reason.Kind {
	case MediaCloseSendFailed, MediaCloseSetupFailed:
		return len(e.Reason.Message)
	default:
		return 0
	}
}
