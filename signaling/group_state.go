package signaling

import (
	"errors"
	"net/netip"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/stun"
)

type GroupStateApply uint8

const (
	GroupStateApplied GroupStateApply = iota
	GroupStateStale
	GroupStateUnknownCall
	GroupStateIdentityMismatch
	GroupStateInvalidSnapshot
)

func (a GroupStateApply) String() string {
	switch a {
	case GroupStateApplied:
		return "Applied"
	case GroupStateStale:
		return "Stale"
	case GroupStateUnknownCall:
		return "UnknownCall"
	case GroupStateIdentityMismatch:
		return "IdentityMismatch"
	case GroupStateInvalidSnapshot:
		return "InvalidSnapshot"
	default:
		return "Unknown"
	}
}

var (
	ErrGroupSnapshotMediaCollision = errors.New("signaling: group snapshot collides on a participant identity or SSRC")
	ErrUnusableGroupRelay          = errors.New("signaling: group relay is not usable for media")
)

type snapshotAdmission uint8

const (
	admissionStrict snapshotAdmission = iota
	admissionInitialOfferAck
)

type GroupCallState struct {
	callID                 string
	callCreator            types.JID
	snapshot               *GroupCallUpdate
	waitingRoom            *WaitingRoom
	waitingRoomTransaction *uint32
	raisedHands            map[types.JID]struct{}
	screenShares           map[types.JID]ScreenShare
	owedRekey              bool
}

func NewGroupCallState(callID string, callCreator types.JID) *GroupCallState {
	return &GroupCallState{
		callID:       callID,
		callCreator:  callCreator,
		raisedHands:  make(map[types.JID]struct{}),
		screenShares: make(map[types.JID]ScreenShare),
	}
}

func jidKey(j types.JID) types.JID {
	j.RawAgent = identityAgent(j)
	return j
}

func (s *GroupCallState) CallID() string {
	return s.callID
}

func (s *GroupCallState) CallCreator() types.JID {
	return s.callCreator
}

func (s *GroupCallState) Snapshot() *GroupCallUpdate {
	return s.snapshot
}

func (s *GroupCallState) WaitingRoom() *WaitingRoom {
	return s.waitingRoom
}

func (s *GroupCallState) RaisedHands() []types.JID {
	out := make([]types.JID, 0, len(s.raisedHands))
	for j := range s.raisedHands {
		out = append(out, j)
	}
	return out
}

func (s *GroupCallState) IsHandRaised(participant types.JID) bool {
	_, ok := s.raisedHands[jidKey(participant)]
	return ok
}

func (s *GroupCallState) ScreenShares() map[types.JID]ScreenShare {
	out := make(map[types.JID]ScreenShare, len(s.screenShares))
	for j, share := range s.screenShares {
		out[j] = share
	}
	return out
}

func (s *GroupCallState) ScreenShareOf(participant types.JID) (ScreenShare, bool) {
	share, ok := s.screenShares[jidKey(participant)]
	return share, ok
}

func (s *GroupCallState) ApplyUpdate(update GroupCallUpdate) GroupStateApply {
	return s.applySnapshot(update, admissionStrict)
}

func (s *GroupCallState) ApplyInitialOfferAck(update GroupCallUpdate) GroupStateApply {
	return s.applySnapshot(update, admissionInitialOfferAck)
}

func cloneParticipants(participants []GroupCallParticipant) []GroupCallParticipant {
	if participants == nil {
		return nil
	}
	out := make([]GroupCallParticipant, len(participants))
	for i, p := range participants {
		if p.Devices != nil {
			p.Devices = append([]GroupCallDevice(nil), p.Devices...)
		}
		out[i] = p
	}
	return out
}

func (s *GroupCallState) applySnapshot(update GroupCallUpdate, admission snapshotAdmission) GroupStateApply {
	if !s.matchesIdentity(update.CallID, update.CallCreator) {
		return GroupStateIdentityMismatch
	}
	update.Participants = cloneParticipants(update.Participants)
	if s.snapshot != nil && s.snapshot.GroupJID != nil {
		current := *s.snapshot.GroupJID
		if update.GroupJID == nil {
			update.GroupJID = &current
		} else if !jidEqual(*update.GroupJID, current) {
			return GroupStateIdentityMismatch
		}
	}
	if admission == admissionInitialOfferAck {
		if s.snapshot != nil {
			if update.TransactionID == 0 || update.ConnectedLimit == 0 {
				return GroupStateStale
			}
			admission = admissionStrict
		}
	} else {
		admission = admissionStrict
	}
	if !validGroupSnapshot(&update, admission) {
		return GroupStateInvalidSnapshot
	}

	advancesRelay := false
	if incoming := update.Relay; incoming != nil {
		if s.snapshot == nil || s.snapshot.Relay == nil {
			advancesRelay = true
		} else if incoming.TransactionID != nil {
			held := s.snapshot.Relay
			advancesRelay = held.TransactionID == nil || *incoming.TransactionID > *held.TransactionID
		}
	}
	if current := s.snapshot; current != nil && update.TransactionID <= current.TransactionID {
		if advancesRelay {
			current.Relay = update.Relay
			return GroupStateApplied
		}
		return GroupStateStale
	}
	if previous := s.snapshot; previous != nil {
		known := make(map[types.JID]uint32)
		for _, participant := range previous.Participants {
			for _, device := range participant.Devices {
				if device.PID != nil {
					known[jidKey(device.JID)] = *device.PID
				}
			}
		}
		for _, participant := range previous.Participants {
			for _, device := range participant.Devices {
				if device.PID == nil {
					continue
				}
				alias, ok := mappedGroupDevice(participant.JID, participant.PN, device.JID)
				if !ok {
					continue
				}
				if _, exists := known[jidKey(alias)]; !exists {
					known[jidKey(alias)] = *device.PID
				}
			}
		}
		for pi := range update.Participants {
			participant := &update.Participants[pi]
			if !participant.IsConnected() {
				continue
			}
			for di := range participant.Devices {
				device := &participant.Devices[di]
				if device.PID != nil {
					continue
				}
				if pid, ok := known[jidKey(device.JID)]; ok {
					device.PID = &pid
					continue
				}
				if alias, ok := mappedGroupDevice(participant.JID, participant.PN, device.JID); ok {
					if pid, ok := known[jidKey(alias)]; ok {
						device.PID = &pid
					}
				}
			}
		}
	}
	if !advancesRelay {
		update.Relay = nil
		if s.snapshot != nil {
			update.Relay = s.snapshot.Relay
		}
	}
	if !validGroupSnapshot(&update, admission) {
		return GroupStateInvalidSnapshot
	}
	canonical := make(map[types.JID]types.JID)
	for _, participant := range update.Participants {
		if !participant.IsConnected() {
			continue
		}
		jid := toNonAD(participant.JID)
		canonical[jidKey(jid)] = jid
		if participant.PN != nil {
			canonical[jidKey(toNonAD(*participant.PN))] = jid
		}
	}
	raised := make(map[types.JID]struct{}, len(s.raisedHands))
	for participant := range s.raisedHands {
		if c, ok := canonical[participant]; ok {
			raised[jidKey(c)] = struct{}{}
		}
	}
	s.raisedHands = raised
	if update.Media == "audio" {
		s.screenShares = make(map[types.JID]ScreenShare)
	} else {
		shares := make(map[types.JID]ScreenShare, len(s.screenShares))
		for participant, share := range s.screenShares {
			if c, ok := canonical[participant]; ok {
				shares[jidKey(c)] = share
			}
		}
		s.screenShares = shares
	}
	owedRekey := admission == admissionInitialOfferAck && update.RekeyRequested && update.TransactionID == 0
	committed := update
	s.snapshot = &committed
	if owedRekey {
		s.owedRekey = true
	}
	return GroupStateApplied
}

func (s *GroupCallState) TakeOwedRekey() bool {
	owed := s.owedRekey
	s.owedRekey = false
	return owed
}

func (s *GroupCallState) ApplyWaitingRoom(room WaitingRoom) GroupStateApply {
	if !s.matchesIdentity(room.CallID, room.CallCreator) {
		return GroupStateIdentityMismatch
	}
	if current := s.waitingRoom; current != nil && (current.LinkToken != room.LinkToken || current.Media != room.Media) {
		return GroupStateIdentityMismatch
	}
	if s.waitingRoomTransaction != nil && room.TransactionID != nil && *room.TransactionID <= *s.waitingRoomTransaction {
		return GroupStateStale
	}
	if room.TransactionID != nil {
		next := *room.TransactionID
		if s.waitingRoomTransaction != nil && *s.waitingRoomTransaction > next {
			next = *s.waitingRoomTransaction
		}
		s.waitingRoomTransaction = &next
	}
	s.waitingRoom = room.clone()
	return GroupStateApplied
}

func (s *GroupCallState) SetWaitingRoomEnabled(enabled bool) bool {
	if s.waitingRoom == nil {
		return false
	}
	s.waitingRoom.Enabled = enabled
	return true
}

func (s *GroupCallState) SetRaisedHand(participant types.JID, raised bool) {
	key := jidKey(toNonAD(participant))
	if raised {
		s.raisedHands[key] = struct{}{}
	} else {
		delete(s.raisedHands, key)
	}
}

func (s *GroupCallState) SetScreenShare(participant types.JID, screenShare ScreenShare) {
	key := jidKey(toNonAD(participant))
	if screenShare.State == ScreenShareStopped {
		delete(s.screenShares, key)
	} else {
		s.screenShares[key] = screenShare
	}
}

func (s *GroupCallState) matchesIdentity(callID string, creator types.JID) bool {
	return s.callID == callID && jidEqual(s.callCreator, creator)
}

func mappedGroupDevice(owner types.JID, pn *types.JID, device types.JID) (types.JID, bool) {
	if pn == nil {
		return types.JID{}, false
	}
	if owner.Server != types.HiddenUserServer || pn.Server != types.DefaultUserServer || owner.Integrator != pn.Integrator {
		return types.JID{}, false
	}
	user := toNonAD(device)
	var alternate types.JID
	switch {
	case jidEqual(user, toNonAD(owner)):
		alternate = *pn
	case jidEqual(user, toNonAD(*pn)):
		alternate = owner
	default:
		return types.JID{}, false
	}
	alias := device
	alias.User = alternate.User
	alias.Server = alternate.Server
	return alias, true
}

func validGroupSnapshot(update *GroupCallUpdate, admission snapshotAdmission) bool {
	partial := admission == admissionInitialOfferAck
	connected := 0
	activeDevices := 0
	for _, participant := range update.Participants {
		if !participant.IsConnected() {
			continue
		}
		connected++
		for _, device := range participant.Devices {
			if device.PID != nil {
				activeDevices++
			}
		}
	}
	if (!partial && (update.TransactionID == 0 || update.ConnectedLimit == 0)) ||
		uint64(update.ConnectedLimit) > GroupCallMaxParticipants ||
		len(update.Participants) > GroupCallMaxParticipants ||
		activeDevices > GroupCallMaxParticipants ||
		(update.ConnectedLimit != 0 && uint64(connected) > uint64(update.ConnectedLimit)) ||
		(update.Media != "audio" && update.Media != "video") {
		return false
	}
	users := make(map[types.JID]struct{}, len(update.Participants))
	pids := make(map[uint32]struct{})
	devices := make(map[types.JID]struct{})
	insert := func(set map[types.JID]struct{}, j types.JID) bool {
		k := jidKey(j)
		if _, ok := set[k]; ok {
			return false
		}
		set[k] = struct{}{}
		return true
	}
	for _, participant := range update.Participants {
		if !insert(users, toNonAD(participant.JID)) {
			return false
		}
		if participant.PN != nil && !insert(users, toNonAD(*participant.PN)) {
			return false
		}
		owner := toNonAD(participant.JID)
		for _, device := range participant.Devices {
			deviceUser := toNonAD(device.JID)
			if !jidEqual(deviceUser, owner) && (participant.PN == nil || !jidEqual(deviceUser, toNonAD(*participant.PN))) {
				return false
			}
			if !insert(devices, device.JID) {
				return false
			}
			if device.PID != nil {
				if _, ok := pids[*device.PID]; ok {
					return false
				}
				pids[*device.PID] = struct{}{}
			}
		}
	}
	return ValidateGroupSnapshotForMedia(update) == nil
}

const relayStreamSlotCount uint32 = 9

func ValidateGroupSnapshotForMedia(update *GroupCallUpdate) error {
	pids := make(map[uint32]struct{})
	devices := make(map[string]struct{})
	audio := make(map[uint32]struct{})
	video := make(map[uint32]struct{})
	appData := make(map[uint32]struct{})
	rtcp := make(map[uint32]struct{})
	insert := func(set map[uint32]struct{}, v uint32) bool {
		if _, ok := set[v]; ok {
			return false
		}
		set[v] = struct{}{}
		return true
	}
	for _, participant := range update.Participants {
		if !participant.IsConnected() {
			continue
		}
		for _, device := range participant.Devices {
			if device.PID == nil {
				continue
			}
			participantID := stun.FormatE2ESRTPParticipantID(jidString(device.JID))
			if !insert(pids, *device.PID) {
				return ErrGroupSnapshotMediaCollision
			}
			if _, ok := devices[participantID]; ok {
				return ErrGroupSnapshotMediaCollision
			}
			devices[participantID] = struct{}{}
			audioSSRC := stun.DeriveWasmParticipantSSRC(update.CallID, participantID, 0)
			videoSSRC := stun.DeriveWasmParticipantSSRC(update.CallID, participantID, stun.VideoSSRCSlotWord)
			appDataSSRC := stun.DeriveWasmParticipantSSRC(update.CallID, participantID, stun.AppDataSSRCSlotWord)
			if !insert(audio, audioSSRC) || !insert(video, videoSSRC) || !insert(appData, appDataSSRC) {
				return ErrGroupSnapshotMediaCollision
			}
			for slotWord := uint32(0); slotWord < relayStreamSlotCount; slotWord++ {
				if !insert(rtcp, stun.DeriveWasmParticipantSSRC(update.CallID, participantID, slotWord)) {
					return ErrGroupSnapshotMediaCollision
				}
			}
		}
	}
	return nil
}

func GroupDeviceIsLocal(participant *GroupCallParticipant, device *GroupCallDevice, localDevice types.JID) bool {
	ownsLocalUser := participant.JID.User == localDevice.User ||
		(participant.PN != nil && participant.PN.User == localDevice.User)
	return ownsLocalUser &&
		device.JID.Device == localDevice.Device &&
		(device.JID.User == participant.JID.User ||
			(participant.PN != nil && device.JID.User == participant.PN.User))
}

func ValidateGroupRelayUpdate(update *GroupCallUpdate) error {
	r := update.Relay
	if r == nil {
		return nil
	}
	warpMITagLen := uint32(4)
	if r.WarpMITagLen != nil {
		warpMITagLen = *r.WarpMITagLen
	}
	if warpMITagLen < 1 || warpMITagLen > 20 || len(r.Key) == 0 {
		return ErrUnusableGroupRelay
	}
	usable := func(endpoint *GroupCallRelayEndpoint) bool {
		return !endpoint.IsFNA &&
			endpoint.IPv4 != nil &&
			endpoint.Port != nil && *endpoint.Port != 0 &&
			uint64(endpoint.TokenID) < uint64(len(r.Tokens)) &&
			len(r.Tokens[endpoint.TokenID]) != 0
	}
	var endpoint *GroupCallRelayEndpoint
	for i := range r.Endpoints {
		candidate := &r.Endpoints[i]
		if usable(candidate) && *candidate.Port == relay.WebClientRelayPort {
			endpoint = candidate
			break
		}
	}
	if endpoint == nil {
		for i := range r.Endpoints {
			if usable(&r.Endpoints[i]) {
				endpoint = &r.Endpoints[i]
				break
			}
		}
	}
	if endpoint == nil || endpoint.IPv4 == nil {
		return ErrUnusableGroupRelay
	}
	addr, err := netip.ParseAddr(*endpoint.IPv4)
	if err != nil || !addr.Is4() {
		return ErrUnusableGroupRelay
	}
	return nil
}
