package engine

import (
	"context"
	"sync/atomic"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stats"
)

type peerCapability struct {
	device types.JID
	bit    signaling.CapabilityBit
}

type CallEventPermit struct {
	media      VoipMediaSession
	reserved   *atomic.Bool
	generation uint64
	released   atomic.Bool
}

func (p *CallEventPermit) Generation() uint64 {
	return p.generation
}

func (p *CallEventPermit) Send(event CallEvent) bool {
	return p.media.Publish(event)
}

func (p *CallEventPermit) Release() {
	if p == nil || !p.released.CompareAndSwap(false, true) {
		return
	}
	p.reserved.Store(false)
}

func (r *CallRegistry) ReserveCallEvent(callID string) (*CallEventPermit, bool) {
	r.mu.Lock()
	entry := r.inner[callID]
	if entry == nil || entry.media == nil {
		r.mu.Unlock()
		return nil, false
	}
	media, reserved, generation := entry.media, entry.eventPublicationReserved, entry.generation
	r.mu.Unlock()
	if !reserved.CompareAndSwap(false, true) {
		return nil, false
	}
	return &CallEventPermit{media: media, reserved: reserved, generation: generation}, true
}

func (r *CallRegistry) NotePeerCapability(callID string, generation uint64, device types.JID, peer signaling.CapabilityBit) {
	if peer == signaling.CapabilityUnknown {
		return
	}
	r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		for i := range entry.peerAnnouncedCapability {
			if jidEq(entry.peerAnnouncedCapability[i].device, device) {
				entry.peerAnnouncedCapability[i].bit = peer
				return
			}
		}
		if len(entry.peerAnnouncedCapability) < PeerCapabilityDeviceCap {
			entry.peerAnnouncedCapability = append(entry.peerAnnouncedCapability, peerCapability{device: device, bit: peer})
		}
	})
}

func (r *CallRegistry) ResolvePeerCapability(callID string, device types.JID, stated signaling.CapabilityBit) signaling.CapabilityBit {
	if stated != signaling.CapabilityUnknown {
		return stated
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.inner[callID]; entry != nil {
		for _, known := range entry.peerAnnouncedCapability {
			if jidEq(known.device, device) {
				return known.bit
			}
		}
	}
	return signaling.CapabilityUnknown
}

func (r *CallRegistry) PeerSelectedAudioCodec(callID string, peer signaling.CapabilityBit) (media.AudioCodec, bool) {
	r.mu.Lock()
	entry := r.inner[callID]
	var format *media.AudioFormat
	if entry != nil && entry.session.AudioFormat != nil {
		held := *entry.session.AudioFormat
		format = &held
	}
	r.mu.Unlock()
	if format == nil {
		return 0, false
	}
	localMLOW := format.RTPProfile == media.AudioRTPProfileMLOW
	effectiveMLOW := signaling.MLowAfterPeerCapability(localMLOW, peer)
	if effectiveMLOW == localMLOW {
		return 0, false
	}
	if effectiveMLOW {
		return media.AudioCodecMLOW, true
	}
	return media.AudioCodecOpus, true
}

func (r *CallRegistry) SendRekey(callID string, answer PeerAnswer) {
	media := r.mediaOf(callID, nil)
	if media != nil {
		media.Submit(RekeyRecvCommand{AnsweringLID: answer.AnsweringLID, AudioCodec: answer.AudioCodec})
	}
}

func (r *CallRegistry) AcceptDirectIfCurrent(ctx context.Context, callID string, generation uint64, creator, device types.JID, answer PeerAnswer) bool {
	if answer.AnsweringLID != device.String() {
		return false
	}
	transition, ok := r.GroupTransitionLock(callID, generation)
	if !ok || !transition.Lock(ctx.Done()) {
		return false
	}
	defer transition.Unlock()
	eligible := func(entry *callEntry) bool {
		return entry != nil &&
			entry.generation == generation &&
			!entry.isGroupCall &&
			entry.session.Phase() != signaling.CallPhaseEnded &&
			entry.session.Direction == signaling.CallDirectionOutgoing &&
			sameNonAD(entry.session.CallCreator, creator) &&
			sameNonAD(entry.session.PeerJID, device) &&
			entry.session.AnsweringDevice == nil
	}
	r.mu.Lock()
	entry := r.inner[callID]
	if !eligible(entry) {
		r.mu.Unlock()
		return false
	}
	media := entry.media
	r.mu.Unlock()
	if media == nil || !media.Submit(RekeyRecvCommand{AnsweringLID: answer.AnsweringLID, AudioCodec: answer.AudioCodec}) {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry = r.inner[callID]
	if !eligible(entry) {
		return false
	}
	entry.session.AnsweringDevice = &device
	entry.session.TransitionTo(signaling.CallPhaseConnecting)
	return true
}

func (r *CallRegistry) SetGroupInvitePeerDevice(callID string, generation uint64, device signaling.GroupCallDevice) bool {
	set := false
	r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		if entry.groupInvitePeerSelected {
			return
		}
		entry.groupInvitePeerDevice = &device
		set = true
	})
	return set
}

func (r *CallRegistry) SelectGroupInvitePeerDevice(callID string, generation uint64, device *signaling.GroupCallDevice) bool {
	selected := false
	r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		if entry.groupInvitePeerSelected {
			return
		}
		if device == nil {
			entry.groupInvitePeerDevice = nil
		} else {
			held := *device
			entry.groupInvitePeerDevice = &held
		}
		entry.groupInvitePeerSelected = true
		selected = true
	})
	return selected
}

func (r *CallRegistry) SelectGroupInvitePeerWithoutCapability(callID string, generation uint64, acceptingDevice types.JID) bool {
	selected := false
	r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		if entry.groupInvitePeerSelected {
			return
		}
		if entry.groupInvitePeerDevice == nil || !deviceEq(entry.groupInvitePeerDevice.JID, acceptingDevice) {
			entry.groupInvitePeerDevice = nil
		}
		entry.groupInvitePeerSelected = true
		selected = true
	})
	return selected
}

func connectedFallbackParticipant(device signaling.GroupCallDevice) signaling.GroupCallParticipant {
	state := "connected"
	participant := signaling.NewGroupCallParticipant(nonAD(device.JID), []signaling.GroupCallDevice{device})
	participant.State = &state
	return participant
}

func (r *CallRegistry) GroupInviteFallbackRoster(callID string, generation uint64) ([]signaling.GroupCallParticipant, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil || entry.groupInviteSelfDevice == nil || entry.groupInvitePeerDevice == nil {
		return nil, false
	}
	return []signaling.GroupCallParticipant{
		connectedFallbackParticipant(cloneGroupCallDevice(*entry.groupInviteSelfDevice)),
		connectedFallbackParticipant(cloneGroupCallDevice(*entry.groupInvitePeerDevice)),
	}, true
}

func cloneOptional[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneGroupCallDevice(device signaling.GroupCallDevice) signaling.GroupCallDevice {
	device.Platform = cloneOptional(device.Platform)
	device.PID = cloneOptional(device.PID)
	device.CapabilityVersion = cloneOptional(device.CapabilityVersion)
	if device.Capability != nil {
		capability := make([]byte, len(device.Capability))
		copy(capability, device.Capability)
		device.Capability = capability
	}
	return device
}

func (r *CallRegistry) SetGroupControlSender(callID string, generation uint64, warpMITagLen *int, tx *Mailbox[GroupControl]) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil {
		return false
	}
	var committed *signaling.GroupCallUpdate
	var established *int
	if snapshot := entry.snapshot(); snapshot != nil {
		committed = snapshot.Clone()
		if snapshot.Relay != nil {
			tag := warpMITagLenOf(snapshot.Relay)
			established = &tag
		}
	}
	resident, _ := entry.media.(*ResidentMediaSession)
	if resident == nil || !resident.InstallGroupSender(tx, warpMITagLen, committed, established) {
		return false
	}
	if warpMITagLen == nil {
		entry.groupWarpMITagLen = nil
	} else {
		tag := *warpMITagLen
		entry.groupWarpMITagLen = &tag
	}
	return true
}

func (r *CallRegistry) SetMediaStats(callID string, generation uint64, cell *stats.MediaStatsCell) {
	if resident := r.ResidentSession(callID, generation); resident != nil {
		resident.InstallStatsCell(cell)
	}
}
