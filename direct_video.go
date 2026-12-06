package voip

import (
	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type PeerVideoTransitionKind = engine.PeerVideoTransitionKind

const (
	PeerVideoIgnored          = engine.PeerVideoIgnored
	PeerVideoUpgradeRequested = engine.PeerVideoUpgradeRequested
	PeerVideoApplied          = engine.PeerVideoApplied
)

type PeerVideoTransition = engine.PeerVideoTransition

func (s *DirectCallState) ApplyPeerVideoState(callID string, generation uint64, state signaling.VideoState) PeerVideoTransition {
	return s.registry.ApplyPeerVideoState(callID, generation, state)
}

func (s *DirectCallState) BeginLocalVideoRequest(callID string, generation uint64) (uint64, bool) {
	return s.registry.BeginLocalVideoRequest(callID, generation)
}

func (s *DirectCallState) ReRequestLocalVideo(callID string, generation uint64) (*uint64, uint64, bool) {
	return s.registry.ReRequestLocalVideo(callID, generation)
}

func (s *DirectCallState) RollbackReRequest(callID string, generation uint64, previous *uint64, current uint64) bool {
	return s.registry.RollbackReRequest(callID, generation, previous, current)
}

func (s *DirectCallState) CompletePeerVideoRequest(callID string, token engine.MediaVideoUpgradeToken) bool {
	return s.registry.CompletePeerVideoRequest(callID, token)
}

func (s *DirectCallState) PeerVideoRequestIsCurrent(callID string, token engine.MediaVideoUpgradeToken) bool {
	return s.registry.PeerVideoRequestIsCurrent(callID, token)
}

func (s *DirectCallState) EndLocalVideoRequest(callID string, generation, epoch uint64) bool {
	return s.registry.EndLocalVideoRequest(callID, generation, epoch)
}

func (s *DirectCallState) AbortLocalVideoRequest(callID string, generation, epoch uint64) bool {
	return s.registry.AbortLocalVideoRequest(callID, generation, epoch)
}

func (s *DirectCallState) ResetVideo(callID string, generation uint64) bool {
	return s.registry.ResetVideo(callID, generation)
}

func (s *DirectCallState) StopLocalVideo(callID string, generation uint64) bool {
	return s.registry.StopLocalVideo(callID, generation)
}

func (s *DirectCallState) ResumeLocalVideo(callID string, generation uint64) (signaling.VideoState, bool) {
	return s.registry.ResumeLocalVideo(callID, generation)
}

func (s *DirectCallState) RestoreSelfVideoState(callID string, generation uint64, state signaling.VideoState) bool {
	return s.registry.RestoreSelfVideoState(callID, generation, state)
}

func (s *DirectCallState) VideoStates(callID string, generation uint64) (signaling.VideoState, signaling.VideoState, bool) {
	return s.registry.VideoStates(callID, generation)
}

func (s *DirectCallState) SetIsVideo(callID string, generation uint64, isVideo bool) bool {
	return s.registry.SetIsVideo(callID, generation, isVideo)
}
