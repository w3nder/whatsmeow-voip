package signaling

import (
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
)

type CallDirection uint8

const (
	CallDirectionOutgoing CallDirection = iota
	CallDirectionIncoming
)

func (d CallDirection) String() string {
	switch d {
	case CallDirectionOutgoing:
		return "Outgoing"
	case CallDirectionIncoming:
		return "Incoming"
	default:
		return "Unknown"
	}
}

type CallPhase uint8

const (
	CallPhaseIdle CallPhase = iota
	CallPhaseCalling
	CallPhaseRinging
	CallPhaseWaitingRoom
	CallPhaseConnecting
	CallPhaseActive
	CallPhaseEnded
)

func (p CallPhase) String() string {
	switch p {
	case CallPhaseIdle:
		return "Idle"
	case CallPhaseCalling:
		return "Calling"
	case CallPhaseRinging:
		return "Ringing"
	case CallPhaseWaitingRoom:
		return "WaitingRoom"
	case CallPhaseConnecting:
		return "Connecting"
	case CallPhaseActive:
		return "Active"
	case CallPhaseEnded:
		return "Ended"
	default:
		return "Unknown"
	}
}

func phaseRank(p CallPhase) uint8 {
	switch p {
	case CallPhaseIdle:
		return 0
	case CallPhaseCalling:
		return 1
	case CallPhaseRinging, CallPhaseWaitingRoom:
		return 2
	case CallPhaseConnecting:
		return 3
	case CallPhaseActive:
		return 4
	default:
		return 5
	}
}

type PeerVideoOrientation struct {
	Announcer   types.JID
	Orientation uint8
}

type CallSession struct {
	CallID               string
	PeerJID              types.JID
	CallCreator          types.JID
	Direction            CallDirection
	IsVideo              bool
	AudioFormat          *media.AudioFormat
	RingDevices          []types.JID
	AnsweringDevice      *types.JID
	Group                *GroupCallUpdate
	PeerVideoOrientation *PeerVideoOrientation
	phase                CallPhase
}

func NewOutgoingCallSession(callID string, peerJID, callCreator types.JID) *CallSession {
	return &CallSession{
		CallID:      callID,
		PeerJID:     peerJID,
		CallCreator: callCreator,
		Direction:   CallDirectionOutgoing,
		phase:       CallPhaseIdle,
	}
}

func NewIncomingCallSession(callID string, peerJID, callCreator types.JID) *CallSession {
	return &CallSession{
		CallID:      callID,
		PeerJID:     peerJID,
		CallCreator: callCreator,
		Direction:   CallDirectionIncoming,
		phase:       CallPhaseRinging,
	}
}

func (s *CallSession) Phase() CallPhase {
	return s.phase
}

func (s *CallSession) IsActive() bool {
	return s.phase == CallPhaseActive
}

func (s *CallSession) IsEnded() bool {
	return s.phase == CallPhaseEnded
}

func (s *CallSession) TransitionTo(next CallPhase) bool {
	var ok bool
	switch {
	case s.phase == CallPhaseEnded:
		ok = false
	case next == CallPhaseEnded:
		ok = true
	case s.phase == next:
		ok = true
	case s.phase == CallPhaseIdle && next == CallPhaseCalling:
		ok = s.Direction == CallDirectionOutgoing
	case s.phase == CallPhaseIdle:
		ok = false
	default:
		ok = phaseRank(next) > phaseRank(s.phase)
	}
	if ok {
		s.phase = next
	}
	return ok
}
