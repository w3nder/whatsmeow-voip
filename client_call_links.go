package voip

import (
	"context"
	"hash/maphash"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type PendingCallLinkBuffer uint8

const (
	PendingCallLinkNotPending PendingCallLinkBuffer = iota
	PendingCallLinkBuffered
	PendingCallLinkSaturated
)

func (b PendingCallLinkBuffer) SuppressesDispatch() bool {
	return b != PendingCallLinkNotPending
}

type pendingCallLinkTransitionKind uint8

const (
	pendingCallLinkGroup pendingCallLinkTransitionKind = iota
	pendingCallLinkWaitingRoom
	pendingCallLinkRawEpoch
	pendingCallLinkTerminated
	pendingCallLinkSaturated
)

type pendingCallLinkTransition struct {
	kind          pendingCallLinkTransitionKind
	group         *signaling.GroupCallUpdate
	room          *signaling.WaitingRoom
	callCreator   types.JID
	sender        types.JID
	transactionID uint32
	rawEpoch      []byte
}

const (
	sizeOfString                    = 24
	sizeOfPendingCallLinkTransition = 112
	sizeOfU64                       = 8
	heapCompactStringInlineCap      = 24
	heapSizeOfVec                   = 24
	heapSizeOfGroupCallUpdate       = 352
	heapSizeOfGroupCallParticipant  = 144
	heapSizeOfGroupCallDevice       = 96
	heapSizeOfGroupCallRelayEnd     = 128
	heapSizeOfWaitingRoomUser       = 88
)

func heapJID(j types.JID) int {
	if len(j.User) > heapCompactStringInlineCap {
		return len(j.User)
	}
	return 0
}

func heapOptJID(j *types.JID) int {
	if j == nil {
		return 0
	}
	return heapJID(*j)
}

func heapOptString(s *string) int {
	if s == nil {
		return 0
	}
	return len(*s)
}

func heapNested(values [][]byte) int {
	n := cap(values) * heapSizeOfVec
	for _, v := range values {
		n += cap(v)
	}
	return n
}

func groupUpdateHeapBytes(u *signaling.GroupCallUpdate) int {
	if u == nil {
		return 0
	}
	n := len(u.CallID) + heapJID(u.CallCreator) + heapOptJID(u.GroupJID) + len(u.Media)
	n += cap(u.Participants) * heapSizeOfGroupCallParticipant
	for i := range u.Participants {
		p := &u.Participants[i]
		n += heapJID(p.JID) + heapOptJID(p.PN) + heapOptString(p.State) + heapOptString(p.ParticipantType)
		n += cap(p.Devices) * heapSizeOfGroupCallDevice
		for j := range p.Devices {
			d := &p.Devices[j]
			n += heapJID(d.JID) + heapOptString(d.Platform) + cap(d.Capability)
		}
	}
	if r := u.Relay; r != nil {
		n += len(r.UUID) + len(r.ParticipantUUID) + cap(r.Key) + cap(r.HBHKey) + heapNested(r.Tokens) + heapNested(r.AuthTokens)
		n += cap(r.Endpoints) * heapSizeOfGroupCallRelayEnd
		for i := range r.Endpoints {
			e := &r.Endpoints[i]
			n += len(e.RelayName) + heapOptString(e.DomainName) + cap(e.Address) + heapOptString(e.IPv4)
		}
	}
	return n
}

func waitingRoomHeapBytes(w *signaling.WaitingRoom) int {
	if w == nil {
		return 0
	}
	n := len(w.CallID) + heapJID(w.CallCreator) + len(w.LinkToken)
	n += cap(w.Users) * heapSizeOfWaitingRoomUser
	for i := range w.Users {
		u := &w.Users[i]
		n += heapJID(u.JID) + heapOptJID(u.PN) + len(u.State)
	}
	return n
}

func pendingGroupHeapBytes(update *signaling.GroupCallUpdate) int {
	return heapSizeOfGroupCallUpdate + groupUpdateHeapBytes(update)
}

func pendingWaitingRoomHeapBytes(room *signaling.WaitingRoom) int {
	return waitingRoomHeapBytes(room)
}

func satAdd(a, b int) int {
	if s := a + b; s >= a {
		return s
	}
	return int(^uint(0) >> 1)
}

func (t *pendingCallLinkTransition) heapBytes() int {
	switch t.kind {
	case pendingCallLinkGroup:
		return pendingGroupHeapBytes(t.group)
	case pendingCallLinkWaitingRoom:
		return pendingWaitingRoomHeapBytes(t.room)
	case pendingCallLinkRawEpoch:
		return satAdd(satAdd(heapJID(t.callCreator), heapJID(t.sender)), cap(t.rawEpoch))
	case pendingCallLinkTerminated:
		return satAdd(heapJID(t.callCreator), heapJID(t.sender))
	default:
		return 0
	}
}

func (t *pendingCallLinkTransition) scrub() {
	clear(t.rawEpoch)
}

type pendingCallLinkJoins struct {
	active                 int
	boundCallID            *string
	transitions            map[string][]pendingCallLinkTransition
	saturationFingerprints []uint64
	seed                   maphash.Seed
	untrackedSaturation    bool
}

func (s *pendingCallLinkJoins) reset() {
	s.boundCallID = nil
	for _, transitions := range s.transitions {
		for i := range transitions {
			transitions[i].scrub()
		}
	}
	s.transitions = make(map[string][]pendingCallLinkTransition)
	s.saturationFingerprints = nil
	s.untrackedSaturation = false
	if s.seed == (maphash.Seed{}) {
		s.seed = maphash.MakeSeed()
	}
}

func (s *pendingCallLinkJoins) accepts(callID string) bool {
	return s.boundCallID == nil || *s.boundCallID == callID
}

func (s *pendingCallLinkJoins) entries() int {
	n := 0
	for _, transitions := range s.transitions {
		n += len(transitions)
	}
	return n
}

func (s *pendingCallLinkJoins) canBufferTransition(callID string, payloadBytes int) bool {
	if s.entries() >= MaxPendingCallLinkTransitions {
		return false
	}
	newKeyBytes := 0
	if _, ok := s.transitions[callID]; !ok {
		newKeyBytes = sizeOfString + len(callID)
	}
	structuralReserve := MaxPendingCallLinkTransitions * sizeOfPendingCallLinkTransition
	total := uint64(s.memoryStats().Bytes)
	total += uint64(payloadBytes)
	total += uint64(newKeyBytes)
	total += uint64(structuralReserve)
	return total <= MaxPendingCallLinkTransitionBytes
}

func (s *pendingCallLinkJoins) bindCallID(callID string) {
	fingerprint := s.callIDFingerprint(callID)
	bound := callID
	s.boundCallID = &bound
	for retained, transitions := range s.transitions {
		if retained != callID {
			for i := range transitions {
				transitions[i].scrub()
			}
			delete(s.transitions, retained)
		}
	}
	kept := s.saturationFingerprints[:0]
	for _, retained := range s.saturationFingerprints {
		if retained == fingerprint {
			kept = append(kept, retained)
		}
	}
	s.saturationFingerprints = kept
}

func (s *pendingCallLinkJoins) prepareBoundRetry(callID string) bool {
	if !s.untrackedSaturation || s.boundCallID == nil || *s.boundCallID != callID {
		return false
	}
	for _, transitions := range s.transitions {
		for i := range transitions {
			transitions[i].scrub()
		}
	}
	s.transitions = make(map[string][]pendingCallLinkTransition)
	s.saturationFingerprints = nil
	s.untrackedSaturation = false
	return true
}

func (s *pendingCallLinkJoins) isSaturated(callID string) bool {
	if s.untrackedSaturation {
		return true
	}
	fingerprint := s.callIDFingerprint(callID)
	for _, retained := range s.saturationFingerprints {
		if retained == fingerprint {
			return true
		}
	}
	for _, transition := range s.transitions[callID] {
		if transition.kind == pendingCallLinkSaturated {
			return true
		}
	}
	return false
}

func (s *pendingCallLinkJoins) callIDFingerprint(callID string) uint64 {
	return maphash.String(s.seed, callID)
}

func (s *pendingCallLinkJoins) markSaturated(callID string) {
	if transitions, ok := s.transitions[callID]; ok {
		for i := range transitions {
			transitions[i].scrub()
		}
		delete(s.transitions, callID)
	}
	if s.canBufferTransition(callID, 0) {
		s.transitions[callID] = []pendingCallLinkTransition{{kind: pendingCallLinkSaturated}}
		return
	}
	fingerprint := s.callIDFingerprint(callID)
	for _, retained := range s.saturationFingerprints {
		if retained == fingerprint {
			return
		}
	}
	if len(s.saturationFingerprints) < MaxPendingCallLinkSaturationFingerprints {
		s.saturationFingerprints = append(s.saturationFingerprints, fingerprint)
	} else {
		s.untrackedSaturation = true
	}
}

func (s *pendingCallLinkJoins) memoryStats() engine.CollectionStats {
	transitionBytes := 0
	entries := 0
	for callID, transitions := range s.transitions {
		transitionBytes += sizeOfString + len(callID) + cap(transitions)*sizeOfPendingCallLinkTransition
		for i := range transitions {
			transitionBytes = satAdd(transitionBytes, transitions[i].heapBytes())
		}
		entries += len(transitions)
	}
	bytes := satAdd(transitionBytes, cap(s.saturationFingerprints)*sizeOfU64)
	entries = satAdd(entries, len(s.saturationFingerprints))
	if s.untrackedSaturation {
		entries = satAdd(entries, 1)
	}
	return engine.CollectionStats{Entries: uint64(entries), Bytes: uint64(bytes)}
}

func (c *Client) PendingCallLinkMemoryStats() engine.CollectionStats {
	c.callLinkMu.Lock()
	defer c.callLinkMu.Unlock()
	return c.callLinks.memoryStats()
}

type pendingCallLinkJoinGuard struct {
	client   *Client
	released bool
}

func (g *pendingCallLinkJoinGuard) release() {
	if g == nil || g.released {
		return
	}
	g.released = true
	g.client.callLinkMu.Lock()
	defer g.client.callLinkMu.Unlock()
	if g.client.callLinks.active > 0 {
		g.client.callLinks.active--
	}
	if g.client.callLinks.active == 0 {
		g.client.callLinks.reset()
	}
}

func (c *Client) beginCallLinkJoin() *pendingCallLinkJoinGuard {
	c.callLinkMu.Lock()
	if c.callLinks.active == 0 {
		c.callLinks.reset()
	}
	c.callLinks.active++
	c.callLinkMu.Unlock()
	return &pendingCallLinkJoinGuard{client: c}
}

func (c *Client) PendingCallLinkControlCandidate(callID string, creator, sender types.JID) bool {
	c.callLinkMu.Lock()
	defer c.callLinkMu.Unlock()
	if c.callLinks.active == 0 || callID == "" || !c.callLinks.accepts(callID) || sender.ToNonAD() != creator.ToNonAD() {
		return false
	}
	_, registered := c.CallRegistry().GenerationOf(callID)
	return !registered
}

func (c *Client) BindPendingCallLinkJoinAck(response *waBinary.Node) {
	callID, err := signaling.ParseCallLinkJoinCallID(response)
	if err != nil {
		return
	}
	c.callLinkMu.Lock()
	defer c.callLinkMu.Unlock()
	if c.callLinks.active != 0 {
		c.callLinks.bindCallID(callID)
	}
}

func (c *Client) preparePendingCallLinkJoinRetry(callID string) bool {
	c.callLinkMu.Lock()
	defer c.callLinkMu.Unlock()
	return c.callLinks.prepareBoundRetry(callID)
}

func cloneGroupUpdate(update *signaling.GroupCallUpdate) *signaling.GroupCallUpdate {
	clone := *update
	if update.GroupJID != nil {
		jid := *update.GroupJID
		clone.GroupJID = &jid
	}
	if update.Participants != nil {
		clone.Participants = append([]signaling.GroupCallParticipant(nil), update.Participants...)
	}
	return &clone
}

func cloneWaitingRoom(room *signaling.WaitingRoom) *signaling.WaitingRoom {
	clone := *room
	if room.TransactionID != nil {
		tx := *room.TransactionID
		clone.TransactionID = &tx
	}
	if room.Users != nil {
		clone.Users = append([]signaling.WaitingRoomUser(nil), room.Users...)
	}
	return &clone
}

func (c *Client) pendingRejects(callID string, creator, sender types.JID) bool {
	if c.callLinks.active == 0 || callID == "" || !c.callLinks.accepts(callID) || sender.ToNonAD() != creator.ToNonAD() {
		return true
	}
	_, registered := c.CallRegistry().GenerationOf(callID)
	return registered
}

func (c *Client) BufferPendingCallLinkUpdate(update *signaling.GroupCallUpdate, sender types.JID) PendingCallLinkBuffer {
	c.callLinkMu.Lock()
	defer c.callLinkMu.Unlock()
	if c.pendingRejects(update.CallID, update.CallCreator, sender) {
		return PendingCallLinkNotPending
	}
	state := &c.callLinks
	if state.isSaturated(update.CallID) {
		return PendingCallLinkSaturated
	}
	retained := state.transitions[update.CallID]
	for i := len(retained) - 1; i >= 0; i-- {
		if retained[i].kind == pendingCallLinkGroup {
			if retained[i].group.TransactionID >= update.TransactionID {
				return PendingCallLinkBuffered
			}
			break
		}
	}
	if !state.canBufferTransition(update.CallID, pendingGroupHeapBytes(update)) {
		state.markSaturated(update.CallID)
		return PendingCallLinkSaturated
	}
	state.transitions[update.CallID] = append(state.transitions[update.CallID], pendingCallLinkTransition{kind: pendingCallLinkGroup, group: cloneGroupUpdate(update)})
	return PendingCallLinkBuffered
}

func (c *Client) BufferPendingCallLinkEpoch(callID string, creator, sender types.JID, transactionID uint32, rawEpoch []byte) PendingCallLinkBuffer {
	c.callLinkMu.Lock()
	defer c.callLinkMu.Unlock()
	if c.pendingRejects(callID, creator, sender) {
		return PendingCallLinkNotPending
	}
	state := &c.callLinks
	if state.isSaturated(callID) {
		return PendingCallLinkSaturated
	}
	retained := state.transitions[callID]
	for i := len(retained) - 1; i >= 0; i-- {
		t := &retained[i]
		if t.kind == pendingCallLinkRawEpoch && t.callCreator == creator && t.sender == sender {
			if t.transactionID >= transactionID {
				return PendingCallLinkBuffered
			}
			break
		}
	}
	if !state.canBufferTransition(callID, len(rawEpoch)) {
		state.markSaturated(callID)
		return PendingCallLinkSaturated
	}
	state.transitions[callID] = append(state.transitions[callID], pendingCallLinkTransition{
		kind:          pendingCallLinkRawEpoch,
		callCreator:   creator,
		sender:        sender,
		transactionID: transactionID,
		rawEpoch:      append([]byte(nil), rawEpoch...),
	})
	return PendingCallLinkBuffered
}

func (c *Client) BufferPendingCallLinkTerminate(callID string, creator, sender types.JID) PendingCallLinkBuffer {
	c.callLinkMu.Lock()
	defer c.callLinkMu.Unlock()
	if c.pendingRejects(callID, creator, sender) {
		return PendingCallLinkNotPending
	}
	state := &c.callLinks
	if state.isSaturated(callID) {
		return PendingCallLinkSaturated
	}
	for _, t := range state.transitions[callID] {
		if t.kind == pendingCallLinkTerminated && t.callCreator == creator && t.sender == sender {
			return PendingCallLinkBuffered
		}
	}
	if !state.canBufferTransition(callID, 0) {
		state.markSaturated(callID)
		return PendingCallLinkSaturated
	}
	state.transitions[callID] = append(state.transitions[callID], pendingCallLinkTransition{kind: pendingCallLinkTerminated, callCreator: creator, sender: sender})
	return PendingCallLinkBuffered
}

func (c *Client) RetainOrApplyPendingCallLinkTerminate(ctx context.Context, callID string, creator, sender types.JID) bool {
	unlock, err := c.LockAnswerTransition(ctx, callID)
	if err != nil {
		return false
	}
	defer unlock()
	if c.BufferPendingCallLinkTerminate(callID, creator, sender).SuppressesDispatch() {
		return true
	}
	registry := c.CallRegistry()
	generation, ok := registry.GenerationOf(callID)
	if !ok {
		return false
	}
	if !registry.GroupCreatorAuthorizedIfCurrent(callID, generation, creator, sender) {
		return false
	}
	return registry.RemoveIfCurrent(callID, generation)
}

func (c *Client) BufferPendingCallLinkWaitingRoom(room *signaling.WaitingRoom, sender types.JID) PendingCallLinkBuffer {
	c.callLinkMu.Lock()
	defer c.callLinkMu.Unlock()
	if _, registered := c.CallRegistry().GenerationOf(room.CallID); registered {
		return PendingCallLinkNotPending
	}
	state := &c.callLinks
	if state.active == 0 || room.CallID == "" || !state.accepts(room.CallID) || room.LinkToken == "" || sender.ToNonAD() != room.CallCreator.ToNonAD() {
		return PendingCallLinkNotPending
	}
	if state.isSaturated(room.CallID) {
		return PendingCallLinkSaturated
	}
	if !state.canBufferTransition(room.CallID, pendingWaitingRoomHeapBytes(room)) {
		state.markSaturated(room.CallID)
		return PendingCallLinkSaturated
	}
	state.transitions[room.CallID] = append(state.transitions[room.CallID], pendingCallLinkTransition{kind: pendingCallLinkWaitingRoom, room: cloneWaitingRoom(room)})
	return PendingCallLinkBuffered
}

func (c *Client) registerCallLinkSession(ctx context.Context, session *signaling.CallSession, waitingRoom *signaling.WaitingRoom, expectedMedia signaling.CallLinkMedia, expectedToken string) (uint64, signaling.GroupStateApply, bool) {
	callID := session.CallID
	creator := session.CallCreator
	rekeyPending := session.Group != nil && session.Group.RekeyRequested
	unlock, err := c.LockAnswerTransition(ctx, callID)
	if err != nil {
		return 0, signaling.GroupStateUnknownCall, false
	}
	defer unlock()
	c.callLinkMu.Lock()
	defer c.callLinkMu.Unlock()
	state := &c.callLinks
	state.bindCallID(callID)
	saturated := state.isSaturated(callID)
	staged := state.transitions[callID]
	delete(state.transitions, callID)
	defer func() {
		for i := range staged {
			staged[i].scrub()
		}
	}()
	if saturated {
		return 0, signaling.GroupStateInvalidSnapshot, false
	}
	registry := c.CallRegistry()
	generation, applied, ok := registry.InsertCallLinkChecked(session)
	if !ok {
		return 0, applied, false
	}
	if waitingRoom != nil {
		if applied := registry.ApplyWaitingRoomIfCurrent(*waitingRoom, generation); applied != signaling.GroupStateApplied {
			registry.RemoveIfCurrent(callID, generation)
			return 0, applied, false
		}
	}
	for _, transition := range staged {
		switch transition.kind {
		case pendingCallLinkGroup:
			if transition.group.CallCreator != creator || transition.group.Media != expectedMedia.String() {
				continue
			}
			update := *transition.group
			update.RekeyRequested = update.RekeyRequested || rekeyPending
			stagedRekey := update.RekeyRequested
			switch applied := registry.ApplyGroupUpdateIfCurrent(update, generation); applied {
			case signaling.GroupStateApplied:
				rekeyPending = stagedRekey
			case signaling.GroupStateStale:
			default:
				registry.RemoveIfCurrent(callID, generation)
				return 0, applied, false
			}
		case pendingCallLinkWaitingRoom:
			room := transition.room
			if room.CallCreator != creator || room.Media != expectedMedia || room.LinkToken != expectedToken {
				continue
			}
			applied := registry.ApplyWaitingRoomIfCurrent(*room, generation)
			if applied != signaling.GroupStateApplied && applied != signaling.GroupStateStale {
				registry.RemoveIfCurrent(callID, generation)
				return 0, applied, false
			}
		case pendingCallLinkRawEpoch:
			if !registry.GroupSenderAuthorizedIfCurrent(callID, generation, transition.callCreator, transition.sender) {
				continue
			}
			if !registry.SendGroupEpochIfCurrent(callID, generation, transition.transactionID, append([]byte(nil), transition.rawEpoch...)) {
				registry.RemoveIfCurrent(callID, generation)
				return 0, signaling.GroupStateUnknownCall, false
			}
		case pendingCallLinkTerminated:
			if !registry.GroupCreatorAuthorizedIfCurrent(callID, generation, transition.callCreator, transition.sender) {
				continue
			}
			registry.RemoveIfCurrent(callID, generation)
			return 0, signaling.GroupStateInvalidSnapshot, false
		case pendingCallLinkSaturated:
			registry.RemoveIfCurrent(callID, generation)
			return 0, signaling.GroupStateInvalidSnapshot, false
		}
	}
	return generation, signaling.GroupStateApplied, true
}
