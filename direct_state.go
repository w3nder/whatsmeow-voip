package voip

import (
	"context"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type CallEventPermit = engine.CallEventPermit

func (s *DirectCallState) NotePeerCapability(callID string, generation uint64, device types.JID, peer signaling.CapabilityBit) {
	s.registry.NotePeerCapability(callID, generation, device, peer)
}

func (s *DirectCallState) ResolvePeerCapability(callID string, device types.JID, stated signaling.CapabilityBit) signaling.CapabilityBit {
	return s.registry.ResolvePeerCapability(callID, device, stated)
}

func (s *DirectCallState) PeerSelectedAudioCodec(callID string, peer signaling.CapabilityBit) (media.AudioCodec, bool) {
	return s.registry.PeerSelectedAudioCodec(callID, peer)
}

func (s *DirectCallState) SetGroupInvitePeerDevice(callID string, generation uint64, device signaling.GroupCallDevice) bool {
	return s.registry.SetGroupInvitePeerDevice(callID, generation, device)
}

func (s *DirectCallState) SelectGroupInvitePeerDevice(callID string, generation uint64, device *signaling.GroupCallDevice) bool {
	return s.registry.SelectGroupInvitePeerDevice(callID, generation, device)
}

func (s *DirectCallState) SelectGroupInvitePeerWithoutCapability(callID string, generation uint64, acceptingDevice types.JID) bool {
	return s.registry.SelectGroupInvitePeerWithoutCapability(callID, generation, acceptingDevice)
}

func (s *DirectCallState) SendRekey(callID string, answer engine.PeerAnswer) {
	s.registry.SendRekey(callID, answer)
}

func (s *DirectCallState) AcceptDirectIfCurrent(ctx context.Context, callID string, generation uint64, creator, device types.JID, answer engine.PeerAnswer) bool {
	return s.registry.AcceptDirectIfCurrent(ctx, callID, generation, creator, device, answer)
}

func (s *DirectCallState) ReserveCallEvent(callID string) (*CallEventPermit, bool) {
	return s.registry.ReserveCallEvent(callID)
}

func deviceEq(a, b types.JID) bool {
	return a.User == b.User && a.Server == b.Server && a.Device == b.Device
}
