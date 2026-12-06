package engine

import (
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/appdata"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

const (
	MaxPendingInitialGroupControls     = 64
	MaxPendingInitialGroupControlBytes = 1024 * 1024
	PendingInitialGroupControlTTL      = 10 * time.Second
	PeerCapabilityDeviceCap            = 8
	MaxRingingGroupCalls               = 64
	MaxRingingCalls                    = 256
	MaxRingingCallIDBytes              = 64 * 1024
	MaxRingingGroupCallBytes           = 1024 * 1024
)

type peerOrientation struct {
	announcer     types.JID
	orientation   uint8
	announcedAt   uint64
	namedByRoster bool
}

func upsertPeerOrientation(orientations []peerOrientation, announced peerOrientation) []peerOrientation {
	for i := range orientations {
		entry := &orientations[i]
		if !jidEq(entry.announcer, announced.announcer) {
			continue
		}
		entry.namedByRoster = entry.namedByRoster || announced.namedByRoster
		if announced.announcedAt >= entry.announcedAt {
			entry.orientation = announced.orientation
			entry.announcedAt = announced.announcedAt
		}
		return orientations
	}
	return append(orientations, announced)
}

type callEntry struct {
	session               signaling.CallSession
	directMediaConnected  bool
	media                 VoipMediaSession
	closeReason           MediaCloseReason
	waitingRoomTask       func()
	generation            uint64
	groupWarpMITagLen     *int
	videoTeardown         func()
	videoTransitionLock   *TransitionLock
	groupTransitionLock   *TransitionLock
	groupUpdateEvent      *Notifier
	selfVideoOrientation  uint8
	peerVideoOrientations []peerOrientation
	peerOrientationSeq    uint64
	isGroupCall           bool
	isCallLink            bool
	group                 *signaling.GroupCallState
	groupInviteSelfDevice *signaling.GroupCallDevice
	onTerminal            func()

	eventPublicationReserved *atomic.Bool
	video                    videoNegotiation
	groupInvitePeerDevice    *signaling.GroupCallDevice
	groupInvitePeerSelected  bool
	peerAnnouncedCapability  []peerCapability
}

func (e *callEntry) adoptSession(session *signaling.CallSession) {
	if session.PeerVideoOrientation != nil {
		e.retainPeerOrientation(session.PeerVideoOrientation.Announcer, session.PeerVideoOrientation.Orientation)
	}
	e.session = *session
}

func (e *callEntry) retainPeerOrientation(announcer types.JID, orientation uint8) {
	named := false
	if known, ok := e.rosterNameFor(announcer); ok {
		announcer, named = known, true
	}
	if e.peerOrientationSeq != ^uint64(0) {
		e.peerOrientationSeq++
	}
	e.peerVideoOrientations = upsertPeerOrientation(e.peerVideoOrientations, peerOrientation{
		announcer:     announcer,
		orientation:   orientation,
		namedByRoster: named,
		announcedAt:   e.peerOrientationSeq,
	})
}

func (e *callEntry) peerOrientationControl(peer types.JID, orientation uint8) VideoControl {
	if e.isGroupCall {
		return SetParticipantOrientationControl(e.canonicalGroupAnnouncer(peer), orientation)
	}
	return SetOrientationControl(orientation)
}

func (e *callEntry) canonicalGroupAnnouncer(sender types.JID) types.JID {
	if known, ok := e.rosterNameFor(sender); ok {
		return known
	}
	return sender
}

func (e *callEntry) snapshot() *signaling.GroupCallUpdate {
	if e.group == nil {
		return nil
	}
	return e.group.Snapshot()
}

func (e *callEntry) rosterNameFor(sender types.JID) (types.JID, bool) {
	if sender.Device != 0 {
		if device, ok := e.canonicalGroupDevice(sender); ok {
			return device, true
		}
		if device, ok := e.rosterNameForPNDevice(sender); ok {
			return device, true
		}
	}
	return e.canonicalGroupParticipant(sender)
}

func (e *callEntry) rosterNameForPNDevice(sender types.JID) (types.JID, bool) {
	snapshot := e.snapshot()
	if snapshot == nil {
		return types.JID{}, false
	}
	for i := range snapshot.Participants {
		participant := &snapshot.Participants[i]
		if !participant.IsConnected() || participant.PN == nil || !sameNonAD(*participant.PN, sender) {
			continue
		}
		for _, device := range participant.Devices {
			if device.JID.Device == sender.Device {
				return device.JID, true
			}
		}
		return types.JID{}, false
	}
	return types.JID{}, false
}

func (e *callEntry) canonicalGroupDevice(sender types.JID) (types.JID, bool) {
	snapshot := e.snapshot()
	if snapshot == nil {
		return types.JID{}, false
	}
	for i := range snapshot.Participants {
		participant := &snapshot.Participants[i]
		if !participant.IsConnected() {
			continue
		}
		for _, device := range participant.Devices {
			if deviceEq(device.JID, sender) {
				return device.JID, true
			}
		}
	}
	return types.JID{}, false
}

func (e *callEntry) canonicalGroupParticipant(sender types.JID) (types.JID, bool) {
	snapshot := e.snapshot()
	if snapshot == nil {
		return types.JID{}, false
	}
	for i := range snapshot.Participants {
		participant := &snapshot.Participants[i]
		if !participant.IsConnected() {
			continue
		}
		authorized := false
		if sender.Device == 0 {
			authorized = sameNonAD(participant.JID, sender) || (participant.PN != nil && sameNonAD(*participant.PN, sender))
		} else {
			for _, device := range participant.Devices {
				if deviceEq(device.JID, sender) {
					authorized = true
					break
				}
			}
		}
		if authorized {
			return nonAD(participant.JID), true
		}
	}
	return types.JID{}, false
}

func (e *callEntry) groupMut() *signaling.GroupCallState {
	e.isGroupCall = true
	if e.group == nil {
		e.group = signaling.NewGroupCallState(e.session.CallID, e.session.CallCreator)
	}
	return e.group
}

func (e *callEntry) previewGroup() *signaling.GroupCallState {
	if e.group == nil {
		return signaling.NewGroupCallState(e.session.CallID, e.session.CallCreator)
	}
	return e.group.Clone()
}

func (e *callEntry) heapBytes() int {
	queued := 0
	if e.media != nil {
		queued = e.media.RetainedBytes()
	}
	n := callSessionHeapBytes(&e.session) + groupCallStateHeapBytes(e.group) + groupCallDeviceOptHeapBytes(e.groupInviteSelfDevice) + groupCallDeviceOptHeapBytes(e.groupInvitePeerDevice)
	n += cap(e.peerVideoOrientations) * sizeOfPeerOrientation
	for _, announced := range e.peerVideoOrientations {
		n += jidHeapBytes(announced.announcer)
	}
	n += cap(e.peerAnnouncedCapability) * sizeOfPeerCapability
	for _, stated := range e.peerAnnouncedCapability {
		n += jidHeapBytes(stated.device)
	}
	return n + sizeOfAsyncMutex*2 + sizeOfNotifier + queued
}

func (e *callEntry) retainedBytes(callID string) int {
	return sizeOfStringHeader + len(callID) + sizeOfCallEntry + e.heapBytes()
}

func (e *callEntry) release() {
	e.groupUpdateEvent.NotifyAll()
	if teardown := e.videoTeardown; teardown != nil {
		e.videoTeardown = nil
		teardown()
	}
	if media := e.media; media != nil {
		e.media = nil
		reason := e.closeReason
		e.closeReason = LocalClose()
		media.Close(reason)
	}
	if task := e.waitingRoomTask; task != nil {
		e.waitingRoomTask = nil
		task()
	}
	if notify := e.onTerminal; notify != nil {
		e.onTerminal = nil
		notify()
	}
}

func releaseEntry(entry *callEntry) {
	if entry != nil {
		entry.release()
	}
}

func routedCallSender(call *signaling.IncomingCall) types.JID {
	if call.Participant != nil {
		return *call.Participant
	}
	return call.From
}

type pendingInitialGroupControl struct {
	call      signaling.IncomingCall
	expiresAt time.Time
}

func callIdentity(call *signaling.IncomingCall) (signaling.CallRef, bool) {
	if call.Action == nil {
		return signaling.CallRef{}, false
	}
	return call.Action.Identity(), true
}

func pendingInitialGroupControlHeapBytes(call *signaling.IncomingCall) int {
	n := jidHeapBytes(call.From) + len(call.StanzaID) + optStringHeapBytes(call.Notify) + optStringHeapBytes(call.Platform) + optStringHeapBytes(call.Version) + optJIDHeapBytes(call.Participant) + optJIDHeapBytes(call.Recipient)
	switch action := call.Action.(type) {
	case signaling.GroupUpdateAction:
		if action.Update != nil {
			n += sizeOfGroupCallUpdate + groupCallUpdateHeapBytes(action.Update)
		}
	case signaling.EncRekeyAction:
		if rekey := action.Rekey; rekey != nil {
			n += sizeOfGroupCallEncRekey + len(rekey.CallID) + jidHeapBytes(rekey.CallCreator) + len(rekey.EncryptionType) + cap(rekey.Ciphertext)
		}
	}
	return n
}

func pendingInitialGroupControlRetainedBytes(call *signaling.IncomingCall) int {
	return sizeOfPendingInitialGroupControl + pendingInitialGroupControlHeapBytes(call)
}

func pendingInitialGroupControlMatches(call *signaling.IncomingCall, callID string, callCreator types.JID) bool {
	identity, ok := callIdentity(call)
	return ok && identity.CallID == callID && sameNonAD(identity.CallCreator, callCreator)
}

type CallRegistry struct {
	mu                          sync.Mutex
	inner                       map[string]*callEntry
	nextGen                     atomic.Uint64
	backendMu                   sync.Mutex
	backend                     VoipMediaBackend
	pendingMu                   sync.Mutex
	pendingInitialGroupControls []pendingInitialGroupControl
	registrationEvent           *Notifier
	ringingMu                   sync.Mutex
	ringing                     map[string]uint64
}

func NewCallRegistry() *CallRegistry {
	return &CallRegistry{
		inner:             make(map[string]*callEntry),
		registrationEvent: NewNotifier(),
		ringing:           make(map[string]uint64),
	}
}

func NewCallRegistryWithBackend(backend VoipMediaBackend) *CallRegistry {
	r := NewCallRegistry()
	r.backend = backend
	return r
}

func (r *CallRegistry) InstallBackend(backend VoipMediaBackend) bool {
	r.backendMu.Lock()
	defer r.backendMu.Unlock()
	if r.backend != nil {
		return false
	}
	r.backend = backend
	return true
}

func (r *CallRegistry) Backend() VoipMediaBackend {
	r.backendMu.Lock()
	defer r.backendMu.Unlock()
	if r.backend == nil {
		r.backend = NoMediaBackend{}
	}
	return r.backend
}

func (r *CallRegistry) ringingGroupUpdateFits(callID string, entry *callEntry, preview *signaling.GroupCallState, previewSession *signaling.CallSession) bool {
	if _, ok := r.ringing[callID]; !ok || !entry.isGroupCall || entry.session.Phase() != signaling.CallPhaseRinging {
		return true
	}
	currentState := groupCallStateHeapBytes(entry.group) + callSessionHeapBytes(&entry.session)
	previewState := groupCallStateHeapBytes(preview) + callSessionHeapBytes(previewSession)
	prospective := satSubInt(entry.retainedBytes(callID), currentState) + previewState
	total := 0
	for candidateID, candidate := range r.inner {
		if _, ok := r.ringing[candidateID]; ok && candidate.isGroupCall && candidate.session.Phase() == signaling.CallPhaseRinging {
			total += candidate.retainedBytes(candidateID)
		}
	}
	return satSubInt(total, entry.retainedBytes(callID))+prospective <= MaxRingingGroupCallBytes
}

func satSubInt(a, b int) int {
	if a < b {
		return 0
	}
	return a - b
}

func (r *CallRegistry) MemoryStats() CollectionStats {
	return r.MemoryStatsWithNow(time.Now)
}

func (r *CallRegistry) MemoryStatsWithNow(now func() time.Time) CollectionStats {
	r.mu.Lock()
	activeEntries, activeBytes := len(r.inner), 0
	for callID, entry := range r.inner {
		activeBytes += entry.retainedBytes(callID)
	}
	r.mu.Unlock()
	r.pendingMu.Lock()
	r.expirePendingLocked(now())
	pendingEntries, pendingBytes := len(r.pendingInitialGroupControls), 0
	for i := range r.pendingInitialGroupControls {
		pendingBytes += pendingInitialGroupControlRetainedBytes(&r.pendingInitialGroupControls[i].call)
	}
	r.pendingMu.Unlock()
	r.ringingMu.Lock()
	ringingEntries, ringingBytes := len(r.ringing), 0
	for callID := range r.ringing {
		ringingBytes += sizeOfRingingEntry + len(callID)
	}
	r.ringingMu.Unlock()
	return CollectionStats{
		Entries: uint64(activeEntries + pendingEntries + ringingEntries),
		Bytes:   uint64(activeBytes + pendingBytes + ringingBytes),
	}
}

func (r *CallRegistry) expirePendingLocked(now time.Time) {
	kept := r.pendingInitialGroupControls[:0]
	for _, queued := range r.pendingInitialGroupControls {
		if queued.expiresAt.After(now) {
			kept = append(kept, queued)
		}
	}
	clear(r.pendingInitialGroupControls[len(kept):])
	r.pendingInitialGroupControls = kept
}

func (r *CallRegistry) BufferInitialGroupControl(call signaling.IncomingCall) bool {
	return r.BufferInitialGroupControlWithNow(call, time.Now)
}

func (r *CallRegistry) BufferInitialGroupControlWithNow(call signaling.IncomingCall, now func() time.Time) bool {
	switch call.Action.(type) {
	case signaling.GroupUpdateAction, signaling.EncRekeyAction:
	default:
		return false
	}
	identity, ok := callIdentity(&call)
	if !ok || identity.CallID == "" || !sameNonAD(routedCallSender(&call), identity.CallCreator) {
		return false
	}
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	at := now()
	r.expirePendingLocked(at)
	r.mu.Lock()
	_, active := r.inner[identity.CallID]
	r.mu.Unlock()
	if active {
		return false
	}
	if call.StanzaID != "" {
		for i := range r.pendingInitialGroupControls {
			queued := &r.pendingInitialGroupControls[i].call
			if queued.StanzaID == call.StanzaID && pendingInitialGroupControlMatches(queued, identity.CallID, identity.CallCreator) {
				return true
			}
		}
	}
	retained := pendingInitialGroupControlRetainedBytes(&call)
	if retained > MaxPendingInitialGroupControlBytes {
		return false
	}
	pendingBytes, matchingEntries, matchingBytes := 0, 0, 0
	for i := range r.pendingInitialGroupControls {
		queued := &r.pendingInitialGroupControls[i].call
		size := pendingInitialGroupControlRetainedBytes(queued)
		pendingBytes += size
		if pendingInitialGroupControlMatches(queued, identity.CallID, identity.CallCreator) {
			matchingEntries++
			matchingBytes += size
		}
	}
	if len(r.pendingInitialGroupControls)-matchingEntries >= MaxPendingInitialGroupControls || pendingBytes-matchingBytes+retained > MaxPendingInitialGroupControlBytes {
		return false
	}
	for len(r.pendingInitialGroupControls) >= MaxPendingInitialGroupControls || pendingBytes+retained > MaxPendingInitialGroupControlBytes {
		index := -1
		for i := range r.pendingInitialGroupControls {
			if pendingInitialGroupControlMatches(&r.pendingInitialGroupControls[i].call, identity.CallID, identity.CallCreator) {
				index = i
				break
			}
		}
		if index < 0 {
			return false
		}
		pendingBytes -= pendingInitialGroupControlRetainedBytes(&r.pendingInitialGroupControls[index].call)
		r.pendingInitialGroupControls = append(r.pendingInitialGroupControls[:index], r.pendingInitialGroupControls[index+1:]...)
	}
	r.pendingInitialGroupControls = append(r.pendingInitialGroupControls, pendingInitialGroupControl{call: call, expiresAt: at.Add(PendingInitialGroupControlTTL)})
	return true
}

func (r *CallRegistry) TakeInitialGroupControls(callID string, callCreator types.JID) []signaling.IncomingCall {
	return r.TakeInitialGroupControlsWithNow(callID, callCreator, time.Now)
}

func (r *CallRegistry) TakeInitialGroupControlsWithNow(callID string, callCreator types.JID, now func() time.Time) []signaling.IncomingCall {
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	r.expirePendingLocked(now())
	retained := make([]pendingInitialGroupControl, 0, len(r.pendingInitialGroupControls))
	var matched []signaling.IncomingCall
	for _, queued := range r.pendingInitialGroupControls {
		if pendingInitialGroupControlMatches(&queued.call, callID, callCreator) {
			matched = append(matched, queued.call)
		} else {
			retained = append(retained, queued)
		}
	}
	r.pendingInitialGroupControls = retained
	return matched
}

func (r *CallRegistry) ListenRegistration() <-chan struct{} {
	return r.registrationEvent.Listen()
}

func (r *CallRegistry) mediaOf(callID string, generation *uint64) VoipMediaSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.inner[callID]
	if entry == nil || (generation != nil && entry.generation != *generation) {
		return nil
	}
	return entry.media
}

func (r *CallRegistry) SendCallEvent(callID string, event CallEvent) bool {
	media := r.mediaOf(callID, nil)
	return media != nil && media.Publish(event)
}

func (r *CallRegistry) SendCallEventIfCurrent(callID string, generation uint64, event CallEvent) bool {
	media := r.mediaOf(callID, &generation)
	return media != nil && media.Publish(event)
}

func (r *CallRegistry) ApplyGroupUpdate(update signaling.GroupCallUpdate) signaling.GroupStateApply {
	applied, _ := r.applyGroupUpdateInner(update, nil, false)
	return applied
}

func (r *CallRegistry) ApplyGroupUpdateIfCurrent(update signaling.GroupCallUpdate, generation uint64) signaling.GroupStateApply {
	applied, _ := r.applyGroupUpdateInner(update, &generation, false)
	return applied
}

func (r *CallRegistry) ApplyInitialOfferAckIfCurrent(update signaling.GroupCallUpdate, generation uint64) signaling.GroupStateApply {
	applied, _ := r.applyGroupUpdateInner(update, &generation, true)
	return applied
}

func (r *CallRegistry) ApplyGroupUpdateIfCurrentWithRoster(update signaling.GroupCallUpdate, generation uint64) (signaling.GroupStateApply, *signaling.GroupCallUpdate) {
	return r.applyGroupUpdateInner(update, &generation, false)
}

func (r *CallRegistry) TakeGroupRekeyRequestIfCurrent(callID string, generation uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.inner[callID]
	if entry == nil || entry.generation != generation || entry.group == nil {
		return false
	}
	return entry.group.TakeOwedRekey()
}

func (r *CallRegistry) applyGroupUpdateInner(update signaling.GroupCallUpdate, generation *uint64, initialOfferAck bool) (signaling.GroupStateApply, *signaling.GroupCallUpdate) {
	if signaling.ValidateGroupRelayUpdate(&update) != nil {
		return signaling.GroupStateInvalidSnapshot, nil
	}
	callID := update.CallID
	r.ringingMu.Lock()
	r.mu.Lock()
	entry := r.inner[callID]
	if entry == nil || (generation != nil && entry.generation != *generation) {
		r.mu.Unlock()
		r.ringingMu.Unlock()
		return signaling.GroupStateUnknownCall, nil
	}
	if entry.groupWarpMITagLen != nil && update.Relay != nil && warpMITagLenOf(update.Relay) != *entry.groupWarpMITagLen {
		r.mu.Unlock()
		r.ringingMu.Unlock()
		return signaling.GroupStateInvalidSnapshot, nil
	}
	hadVideo := entry.session.IsVideo
	if snapshot := entry.snapshot(); snapshot != nil && snapshot.Media == "video" {
		hadVideo = true
	}
	preview := entry.previewGroup()
	var previousTransaction *uint32
	if snapshot := preview.Snapshot(); snapshot != nil {
		tx := snapshot.TransactionID
		previousTransaction = &tx
	}
	var applied signaling.GroupStateApply
	if initialOfferAck {
		applied = preview.ApplyInitialOfferAck(update)
	} else {
		applied = preview.ApplyUpdate(update)
	}
	committed := preview.Snapshot()
	localMember := committed != nil && entry.groupInviteSelfDevice != nil && groupUpdateContainsConnectedDevice(committed, entry.groupInviteSelfDevice.JID)
	downgradesVideo := hadVideo && committed != nil && committed.Media == "audio"
	var roster *signaling.GroupCallUpdate
	if applied == signaling.GroupStateApplied && committed != nil && (previousTransaction == nil || committed.TransactionID > *previousTransaction) {
		clone := *committed.Clone()
		roster = &clone
	}
	if applied == signaling.GroupStateApplied {
		if entry.isGroupCall && entry.session.Phase() == signaling.CallPhaseRinging {
			previewSession := entry.session
			if committed != nil {
				clone := *committed.Clone()
				previewSession.Group = &clone
			}
			if !r.ringingGroupUpdateFits(callID, entry, preview, &previewSession) {
				r.mu.Unlock()
				r.ringingMu.Unlock()
				return signaling.GroupStateInvalidSnapshot, nil
			}
		}
		clone := *committed.Clone()
		if entry.media == nil || !entry.media.GroupUpdateFits(&clone, entry.isCallLink) {
			r.mu.Unlock()
			r.ringingMu.Unlock()
			return signaling.GroupStateInvalidSnapshot, nil
		}
	}
	entry.isGroupCall = true
	entry.group = preview
	if applied == signaling.GroupStateApplied {
		announced := entry.peerVideoOrientations
		entry.peerVideoOrientations = nil
		renamed := make([]peerOrientation, 0, len(announced))
		for _, a := range announced {
			if known, ok := entry.rosterNameFor(a.announcer); ok {
				a.announcer = known
				a.namedByRoster = true
				renamed = upsertPeerOrientation(renamed, a)
			} else if !a.namedByRoster && len(renamed) < signaling.GroupCallMaxParticipants {
				renamed = append(renamed, a)
			}
		}
		entry.peerVideoOrientations = renamed
		if entry.media != nil {
			for _, a := range entry.peerVideoOrientations {
				entry.media.Submit(videoControlToCommand(entry.peerOrientationControl(a.announcer, a.orientation)))
			}
		}
	}
	admitted := applied == signaling.GroupStateApplied && entry.isCallLink && entry.session.Phase() == signaling.CallPhaseWaitingRoom && localMember
	if admitted {
		entry.session.TransitionTo(signaling.CallPhaseConnecting)
	}
	var waitingRoomTask, videoTeardown func()
	if admitted {
		waitingRoomTask, entry.waitingRoomTask = entry.waitingRoomTask, nil
	}
	if applied == signaling.GroupStateApplied && downgradesVideo {
		entry.video = newVideoNegotiation(false)
		entry.session.IsVideo = false
		videoTeardown, entry.videoTeardown = entry.videoTeardown, nil
	}
	var event *Notifier
	if applied == signaling.GroupStateApplied {
		event = entry.groupUpdateEvent
	}
	r.mu.Unlock()
	r.ringingMu.Unlock()
	if waitingRoomTask != nil {
		waitingRoomTask()
	}
	if videoTeardown != nil {
		videoTeardown()
	}
	if event != nil {
		event.NotifyAll()
	}
	return applied, roster
}

func (r *CallRegistry) ApplyWaitingRoom(room signaling.WaitingRoom) signaling.GroupStateApply {
	return r.applyWaitingRoomInner(room, nil)
}

func (r *CallRegistry) ApplyWaitingRoomIfCurrent(room signaling.WaitingRoom, generation uint64) signaling.GroupStateApply {
	return r.applyWaitingRoomInner(room, &generation)
}

func (r *CallRegistry) applyWaitingRoomInner(room signaling.WaitingRoom, generation *uint64) signaling.GroupStateApply {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.inner[room.CallID]
	if entry == nil || (generation != nil && entry.generation != *generation) {
		return signaling.GroupStateUnknownCall
	}
	if !entry.isCallLink && (entry.group == nil || entry.group.WaitingRoom() == nil) {
		return signaling.GroupStateInvalidSnapshot
	}
	return entry.groupMut().ApplyWaitingRoom(room)
}

func (r *CallRegistry) current(callID string, generation *uint64) *callEntry {
	entry := r.inner[callID]
	if entry == nil || (generation != nil && entry.generation != *generation) {
		return nil
	}
	return entry
}

func (r *CallRegistry) SetWaitingRoomEnabledIfCurrent(callID string, generation uint64, enabled bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	return entry != nil && entry.group != nil && entry.group.SetWaitingRoomEnabled(enabled)
}

func (r *CallRegistry) setRaisedHand(callID string, generation *uint64, participant types.JID, raised bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, generation)
	if entry == nil || entry.group == nil {
		return false
	}
	entry.group.SetRaisedHand(participant, raised)
	return true
}

func (r *CallRegistry) SetRaisedHand(callID string, participant types.JID, raised bool) bool {
	return r.setRaisedHand(callID, nil, participant, raised)
}

func (r *CallRegistry) SetRaisedHandIfCurrent(callID string, generation uint64, participant types.JID, raised bool) bool {
	return r.setRaisedHand(callID, &generation, participant, raised)
}

func (r *CallRegistry) setScreenShare(callID string, generation *uint64, participant types.JID, share signaling.ScreenShare) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, generation)
	if entry == nil || entry.group == nil {
		return false
	}
	entry.group.SetScreenShare(participant, share)
	return true
}

func (r *CallRegistry) SetScreenShare(callID string, participant types.JID, share signaling.ScreenShare) bool {
	return r.setScreenShare(callID, nil, participant, share)
}

func (r *CallRegistry) SetScreenShareIfCurrent(callID string, generation uint64, participant types.JID, share signaling.ScreenShare) bool {
	return r.setScreenShare(callID, &generation, participant, share)
}

func (r *CallRegistry) GroupState(callID string) *signaling.GroupCallState {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.inner[callID]; entry != nil {
		return entry.group.Clone()
	}
	return nil
}

func (r *CallRegistry) GroupStateIfCurrent(callID string, generation uint64) *signaling.GroupCallState {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.current(callID, &generation); entry != nil {
		return entry.group.Clone()
	}
	return nil
}

func (r *CallRegistry) IsGroupCall(callID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.inner[callID]
	return entry != nil && entry.isGroupCall
}

func (r *CallRegistry) IsGroupCallIfCurrent(callID string, generation uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	return entry != nil && entry.isGroupCall
}

func (r *CallRegistry) RingingGroupGeneration(callID string, callCreator types.JID) (uint64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.inner[callID]
	if entry == nil || !entry.isGroupCall || entry.session.Phase() != signaling.CallPhaseRinging || !jidEq(entry.session.CallCreator, callCreator) {
		return 0, false
	}
	return entry.generation, true
}

func (r *CallRegistry) GroupAttachReplay(callID string, generation uint64) (*signaling.GroupCallUpdate, *int, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil {
		return nil, nil, false
	}
	snapshot := entry.snapshot()
	if snapshot == nil {
		return nil, nil, true
	}
	committed := *snapshot.Clone()
	var established *int
	if snapshot.Relay != nil {
		tag := warpMITagLenOf(snapshot.Relay)
		established = &tag
	}
	return &committed, established, true
}

func (r *CallRegistry) GroupCreatorMatchesIfCurrent(callID string, generation uint64, callCreator types.JID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	return entry != nil && entry.isGroupCall && jidEq(entry.session.CallCreator, callCreator)
}

func (r *CallRegistry) GroupSenderAuthorized(callID string, callCreator, sender types.JID) bool {
	if sameNonAD(sender, callCreator) {
		r.mu.Lock()
		entry := r.inner[callID]
		ok := entry != nil && jidEq(entry.session.CallCreator, callCreator)
		r.mu.Unlock()
		if ok {
			return true
		}
	}
	_, ok := r.CanonicalGroupParticipant(callID, callCreator, sender)
	return ok
}

func (r *CallRegistry) GroupSenderAuthorizedIfCurrent(callID string, generation uint64, callCreator, sender types.JID) bool {
	if sameNonAD(sender, callCreator) {
		r.mu.Lock()
		entry := r.current(callID, &generation)
		ok := entry != nil && jidEq(entry.session.CallCreator, callCreator)
		r.mu.Unlock()
		if ok {
			return true
		}
	}
	_, ok := r.CanonicalGroupParticipantIfCurrent(callID, generation, callCreator, sender)
	return ok
}

func (r *CallRegistry) GroupCreatorAuthorizedIfCurrent(callID string, generation uint64, callCreator, sender types.JID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	return entry != nil && jidEq(entry.session.CallCreator, callCreator) && sameNonAD(sender, callCreator)
}

func (r *CallRegistry) CanonicalGroupParticipant(callID string, callCreator, sender types.JID) (types.JID, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.inner[callID]
	if entry == nil || !jidEq(entry.session.CallCreator, callCreator) {
		return types.JID{}, false
	}
	return entry.canonicalGroupParticipant(sender)
}

func (r *CallRegistry) CanonicalGroupParticipantIfCurrent(callID string, generation uint64, callCreator, sender types.JID) (types.JID, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil || !jidEq(entry.session.CallCreator, callCreator) {
		return types.JID{}, false
	}
	return entry.canonicalGroupParticipant(sender)
}

func (r *CallRegistry) CanonicalGroupDeviceIfCurrent(callID string, generation uint64, callCreator, sender types.JID) (types.JID, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil || !jidEq(entry.session.CallCreator, callCreator) {
		return types.JID{}, false
	}
	return entry.canonicalGroupDevice(sender)
}

func (r *CallRegistry) Insert(session *signaling.CallSession) uint64 {
	return r.insertInner(session, true, false, false)
}

func (r *CallRegistry) InsertGroup(session *signaling.CallSession) uint64 {
	return r.insertInner(session, true, true, false)
}

func (r *CallRegistry) InsertGroupChecked(session *signaling.CallSession) (uint64, signaling.GroupStateApply, bool) {
	return r.insertGroupCheckedInner(session, false)
}

func (r *CallRegistry) InsertCallLinkChecked(session *signaling.CallSession) (uint64, signaling.GroupStateApply, bool) {
	return r.insertGroupCheckedInner(session, true)
}

func (r *CallRegistry) insertGroupCheckedInner(session *signaling.CallSession, isCallLink bool) (uint64, signaling.GroupStateApply, bool) {
	if initial := session.Group; initial != nil {
		if signaling.ValidateGroupRelayUpdate(initial) != nil {
			return 0, signaling.GroupStateInvalidSnapshot, false
		}
		state := signaling.NewGroupCallState(session.CallID, session.CallCreator)
		if applied := state.ApplyUpdate(*initial.Clone()); applied != signaling.GroupStateApplied {
			return 0, applied, false
		}
		if isCallLink {
			committed := *state.Snapshot().Clone()
			if !GroupControlAcceptsWithCapacity(GroupUpdateControl{Update: &committed}, defaultCallEventQueueCapacity) {
				return 0, signaling.GroupStateInvalidSnapshot, false
			}
		}
	}
	return r.insertInner(session, true, true, isCallLink), signaling.GroupStateApplied, true
}

func (r *CallRegistry) InsertRingingGroup(session *signaling.CallSession) uint64 {
	return r.insertInner(session, false, true, false)
}

func (r *CallRegistry) InsertRingingGroupIfInactive(session *signaling.CallSession) (uint64, bool, signaling.GroupStateApply) {
	initial := session.Group
	if initial == nil || signaling.ValidateGroupRelayUpdate(initial) != nil {
		return 0, false, signaling.GroupStateInvalidSnapshot
	}
	state := signaling.NewGroupCallState(session.CallID, session.CallCreator)
	if applied := state.ApplyUpdate(*initial.Clone()); applied != signaling.GroupStateApplied {
		return 0, false, applied
	}
	callID := session.CallID
	r.ringingMu.Lock()
	r.mu.Lock()
	generation, ok, result := r.insertRingingGroupLocked(callID, *session)
	r.mu.Unlock()
	r.ringingMu.Unlock()
	if !ok || result != signaling.GroupStateApplied {
		return generation, ok, result
	}
	r.registrationEvent.NotifyAll()
	return generation, true, signaling.GroupStateApplied
}

func (r *CallRegistry) insertRingingGroupLocked(callID string, session signaling.CallSession) (uint64, bool, signaling.GroupStateApply) {
	if entry := r.inner[callID]; entry != nil {
		if entry.session.Phase() != signaling.CallPhaseRinging {
			return 0, false, signaling.GroupStateApplied
		}
		if !jidEq(entry.session.CallCreator, session.CallCreator) {
			return 0, false, signaling.GroupStateIdentityMismatch
		}
		update := session.Group
		session.Group = nil
		if update != nil {
			preview := entry.previewGroup()
			switch applied := preview.ApplyUpdate(*update.Clone()); applied {
			case signaling.GroupStateApplied:
				previewSession := entry.session
				previewSession.Group = nil
				if snapshot := preview.Snapshot(); snapshot != nil {
					clone := *snapshot.Clone()
					previewSession.Group = &clone
				}
				if !r.ringingGroupUpdateFits(callID, entry, preview, &previewSession) {
					return 0, false, signaling.GroupStateInvalidSnapshot
				}
				entry.session.Group = previewSession.Group
				entry.group = preview
			case signaling.GroupStateStale:
			default:
				return 0, false, applied
			}
		}
		if snapshot := entry.snapshot(); snapshot != nil {
			clone := *snapshot.Clone()
			session.Group = &clone
		}
		entry.video = newVideoNegotiation(session.IsVideo)
		entry.adoptSession(&session)
		r.ringing[callID] = entry.generation
		return entry.generation, true, signaling.GroupStateApplied
	}
	if !r.ringingAdmits(callID) {
		return 0, false, signaling.GroupStateInvalidSnapshot
	}
	entries, bytes := 0, 0
	for candidateID, candidate := range r.inner {
		if _, ok := r.ringing[candidateID]; ok && candidate.isGroupCall && candidate.session.Phase() == signaling.CallPhaseRinging {
			entries++
			bytes += candidate.retainedBytes(candidateID)
		}
	}
	generation := r.nextGen.Add(1) - 1
	entry := r.newEntry(&session, generation, true, false)
	if entries >= MaxRingingGroupCalls || bytes+entry.retainedBytes(callID) > MaxRingingGroupCallBytes {
		entry.release()
		return 0, false, signaling.GroupStateInvalidSnapshot
	}
	r.ringing[callID] = generation
	r.inner[callID] = entry
	return generation, true, signaling.GroupStateApplied
}

func (r *CallRegistry) insertInner(session *signaling.CallSession, consumeRinging, forceGroup, isCallLink bool) uint64 {
	generation := r.nextGen.Add(1) - 1
	if consumeRinging {
		r.TakeRinging(session.CallID)
	}
	entry := r.newEntry(session, generation, forceGroup, isCallLink)
	r.mu.Lock()
	previous := r.inner[session.CallID]
	r.inner[session.CallID] = entry
	r.mu.Unlock()
	releaseEntry(previous)
	r.registrationEvent.NotifyAll()
	return generation
}

func (r *CallRegistry) InsertDirectForOffer(session *signaling.CallSession, token uint64) (uint64, bool) {
	r.ringingMu.Lock()
	if current, ok := r.ringing[session.CallID]; !ok || current != token {
		r.ringingMu.Unlock()
		return 0, false
	}
	r.mu.Lock()
	if _, exists := r.inner[session.CallID]; exists {
		r.mu.Unlock()
		r.ringingMu.Unlock()
		return 0, false
	}
	generation := r.nextGen.Add(1) - 1
	delete(r.ringing, session.CallID)
	r.inner[session.CallID] = r.newEntry(session, generation, false, false)
	r.mu.Unlock()
	r.ringingMu.Unlock()
	r.registrationEvent.NotifyAll()
	return generation, true
}

func (r *CallRegistry) AcceptRingingIfCurrent(callID string, generation uint64) bool {
	r.ringingMu.Lock()
	defer r.ringingMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil || !entry.session.TransitionTo(signaling.CallPhaseConnecting) {
		return false
	}
	delete(r.ringing, callID)
	return true
}

func (r *CallRegistry) RejectRingingIfCurrent(callID string, generation uint64) bool {
	r.ringingMu.Lock()
	r.mu.Lock()
	var removed *callEntry
	if entry := r.current(callID, &generation); entry != nil && entry.session.Phase() == signaling.CallPhaseRinging {
		delete(r.ringing, callID)
		delete(r.inner, callID)
		removed = entry
	}
	r.mu.Unlock()
	r.ringingMu.Unlock()
	releaseEntry(removed)
	return removed != nil
}

func (r *CallRegistry) newEntry(session *signaling.CallSession, generation uint64, forceGroup, isCallLink bool) *callEntry {
	key := MediaSessionKey{CallID: session.CallID, Generation: generation}
	entry := &callEntry{
		session:             *session,
		media:               r.Backend().Reserve(key, session.Direction),
		closeReason:         LocalClose(),
		generation:          generation,
		videoTransitionLock: NewTransitionLock(),
		groupTransitionLock: NewTransitionLock(),
		groupUpdateEvent:    NewNotifier(),
		isGroupCall:         forceGroup || session.Group != nil,
		isCallLink:          isCallLink,

		eventPublicationReserved: new(atomic.Bool),
		video:                    newVideoNegotiation(session.IsVideo),
	}
	if session.Group != nil {
		state := signaling.NewGroupCallState(session.CallID, session.CallCreator)
		state.ApplyUpdate(*session.Group.Clone())
		entry.group = state
	}
	if announced := session.PeerVideoOrientation; announced != nil {
		entry.retainPeerOrientation(announced.Announcer, announced.Orientation)
	}
	return entry
}

func promotable(entry *callEntry, session *signaling.CallSession) bool {
	phase := entry.session.Phase()
	return (phase == signaling.CallPhaseRinging || phase == signaling.CallPhaseConnecting) && jidEq(entry.session.CallCreator, session.CallCreator) && entry.group != nil
}

func (e *callEntry) promote(session signaling.CallSession) {
	if snapshot := e.snapshot(); snapshot != nil {
		clone := *snapshot.Clone()
		session.Group = &clone
	}
	e.video = newVideoNegotiation(session.IsVideo)
	e.adoptSession(&session)
}

func (r *CallRegistry) PromoteRingingGroup(session *signaling.CallSession) (uint64, bool) {
	callID := session.CallID
	r.mu.Lock()
	entry := r.inner[callID]
	if entry == nil || !promotable(entry, session) {
		r.mu.Unlock()
		return 0, false
	}
	entry.promote(*session)
	generation := entry.generation
	r.mu.Unlock()
	r.TakeRinging(callID)
	return generation, true
}

func (r *CallRegistry) PromoteRingingGroupIfCurrent(session *signaling.CallSession, generation uint64) bool {
	r.ringingMu.Lock()
	defer r.ringingMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(session.CallID, &generation)
	if entry == nil || !promotable(entry, session) {
		return false
	}
	entry.promote(*session)
	delete(r.ringing, session.CallID)
	return true
}

func (r *CallRegistry) MediaStats(callID string, generation uint64) MediaStats {
	media := r.mediaOf(callID, &generation)
	if media == nil {
		return MediaStats{}
	}
	return media.Stats()
}

func (r *CallRegistry) ResidentSession(callID string, generation uint64) *ResidentMediaSession {
	resident, _ := r.mediaOf(callID, &generation).(*ResidentMediaSession)
	return resident
}

type PeerVideoOrientationEntry struct {
	Participant *types.JID
	Orientation uint8
}

func (r *CallRegistry) PeerVideoOrientations(callID string, generation uint64) ([]PeerVideoOrientationEntry, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil {
		return nil, false
	}
	out := make([]PeerVideoOrientationEntry, 0, len(entry.peerVideoOrientations))
	for _, announced := range entry.peerVideoOrientations {
		control := entry.peerOrientationControl(announced.announcer, announced.orientation)
		if control.Kind == VideoControlSetParticipantOrientation {
			participant := control.Participant
			out = append(out, PeerVideoOrientationEntry{Participant: &participant, Orientation: control.Orientation})
		} else {
			out = append(out, PeerVideoOrientationEntry{Orientation: control.Orientation})
		}
	}
	return out, true
}

func (r *CallRegistry) SetMediaTask(callID string, generation uint64, cancel func()) {
	if resident := r.ResidentSession(callID, generation); resident != nil {
		resident.InstallMediaTask(cancel)
		return
	}
	if cancel != nil {
		cancel()
	}
}

func (r *CallRegistry) MediaSession(callID string, generation uint64) VoipMediaSession {
	return r.mediaOf(callID, &generation)
}

func (r *CallRegistry) SetWaitingRoomTask(callID string, generation uint64, cancel func()) {
	r.mu.Lock()
	entry := r.current(callID, &generation)
	if entry == nil || entry.session.Phase() != signaling.CallPhaseWaitingRoom {
		r.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return
	}
	replaced := entry.waitingRoomTask
	entry.waitingRoomTask = cancel
	r.mu.Unlock()
	if replaced != nil {
		replaced()
	}
}

func (r *CallRegistry) ListenGroupUpdate(callID string, generation uint64) (<-chan struct{}, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil {
		return nil, false
	}
	return entry.groupUpdateEvent.Listen(), true
}

func (r *CallRegistry) SetGroupInviteSelfDevice(callID string, generation uint64, device signaling.GroupCallDevice) bool {
	r.mu.Lock()
	entry := r.current(callID, &generation)
	if entry == nil {
		r.mu.Unlock()
		return false
	}
	snapshot := entry.snapshot()
	admitted := entry.isCallLink && entry.session.Phase() == signaling.CallPhaseWaitingRoom && snapshot != nil && groupUpdateContainsConnectedDevice(snapshot, device.JID)
	entry.groupInviteSelfDevice = &device
	var task func()
	var event *Notifier
	if admitted {
		entry.session.TransitionTo(signaling.CallPhaseConnecting)
		task, entry.waitingRoomTask = entry.waitingRoomTask, nil
		event = entry.groupUpdateEvent
	}
	r.mu.Unlock()
	if task != nil {
		task()
	}
	if event != nil {
		event.NotifyAll()
	}
	return true
}

func (r *CallRegistry) SetEndedNotify(callID string, generation uint64, notify func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.current(callID, &generation); entry != nil && entry.onTerminal == nil {
		entry.onTerminal = notify
	}
}

func (r *CallRegistry) SetPeerVideoOrientation(callID string, generation uint64, peer types.JID, orientation uint8) bool {
	if orientation > 3 {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil {
		return false
	}
	if !entry.isGroupCall && entry.session.AnsweringDevice != nil && !jidEq(*entry.session.AnsweringDevice, peer) {
		return false
	}
	control := entry.peerOrientationControl(peer, orientation)
	entry.retainPeerOrientation(peer, orientation)
	if entry.media != nil {
		entry.media.Submit(videoControlToCommand(control))
	}
	return true
}

func (r *CallRegistry) SendGroupUpdateIfCurrent(callID string, generation uint64, update signaling.GroupCallUpdate) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil || entry.media == nil {
		return false
	}
	if committed := entry.snapshot(); committed != nil && committed.TransactionID >= update.TransactionID {
		update = *committed.Clone()
	}
	return entry.media.DeliverGroupUpdate(&update)
}

func (r *CallRegistry) SendGroupEpochIfCurrent(callID string, generation uint64, transactionID uint32, rawEpoch []byte) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil || entry.media == nil {
		return false
	}
	var committed *signaling.GroupCallUpdate
	if snapshot := entry.snapshot(); snapshot != nil {
		clone := *snapshot.Clone()
		committed = &clone
	}
	return entry.media.DeliverGroupEpoch(transactionID, NewMediaGroupEpoch(rawEpoch), committed)
}

func (r *CallRegistry) PendingGroupEpochTransactionIfCurrent(callID string, generation uint64) (uint32, bool) {
	media := r.mediaOf(callID, &generation)
	if media == nil {
		return 0, false
	}
	return media.PendingGroupEpoch()
}

func (r *CallRegistry) sendGroupReaction(callID string, generation *uint64, emoji string) bool {
	if _, err := appdata.EncodeReaction(1, emoji); err != nil {
		return false
	}
	r.mu.Lock()
	entry := r.current(callID, generation)
	var media VoipMediaSession
	if entry != nil && entry.group != nil {
		media = entry.media
	}
	r.mu.Unlock()
	return media != nil && media.Submit(SendGroupReactionCommand{Emoji: emoji})
}

func (r *CallRegistry) SendGroupReaction(callID string, emoji string) bool {
	return r.sendGroupReaction(callID, nil, emoji)
}

func (r *CallRegistry) SendGroupReactionIfCurrent(callID string, generation uint64, emoji string) bool {
	return r.sendGroupReaction(callID, &generation, emoji)
}

func (r *CallRegistry) SetVideoTeardown(callID string, generation uint64, teardown func()) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil {
		return false
	}
	entry.videoTeardown = teardown
	return true
}

func (r *CallRegistry) RunVideoTeardown(callID string, generation uint64) bool {
	r.mu.Lock()
	var hook func()
	if entry := r.current(callID, &generation); entry != nil {
		hook, entry.videoTeardown = entry.videoTeardown, nil
	}
	r.mu.Unlock()
	if hook == nil {
		return false
	}
	hook()
	return true
}

func (r *CallRegistry) transitionLock(callID string, group bool) (uint64, *TransitionLock, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.inner[callID]
	if entry == nil {
		return 0, nil, false
	}
	if group {
		return entry.generation, entry.groupTransitionLock, true
	}
	return entry.generation, entry.videoTransitionLock, true
}

func (r *CallRegistry) CurrentVideoTransition(callID string) (uint64, *TransitionLock, bool) {
	return r.transitionLock(callID, false)
}

func (r *CallRegistry) CurrentGroupTransition(callID string) (uint64, *TransitionLock, bool) {
	return r.transitionLock(callID, true)
}

func (r *CallRegistry) LocalVideoOrientation(callID string, generation uint64) (uint8, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil {
		return 0, false
	}
	return entry.selfVideoOrientation, true
}

func (r *CallRegistry) SetLocalVideoOrientation(callID string, generation uint64, orientation uint8) bool {
	if orientation > 3 {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil {
		return false
	}
	entry.selfVideoOrientation = orientation
	return true
}

func (r *CallRegistry) SendVideoCtl(callID string, generation uint64, control VideoControl) {
	if media := r.mediaOf(callID, &generation); media != nil {
		media.Submit(videoControlToCommand(control))
	}
}

func (r *CallRegistry) IsCurrent(callID string, generation uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.current(callID, &generation) != nil
}

func (r *CallRegistry) SetAnsweringDevice(callID string, device types.JID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.inner[callID]; entry != nil && entry.session.AnsweringDevice == nil {
		entry.session.AnsweringDevice = &device
	}
}

func (r *CallRegistry) AnsweringDeviceIfCurrent(callID string, generation uint64) (types.JID, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil || entry.session.AnsweringDevice == nil {
		return types.JID{}, false
	}
	return *entry.session.AnsweringDevice, true
}

func (r *CallRegistry) GenerationOf(callID string) (uint64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.inner[callID]; entry != nil {
		return entry.generation, true
	}
	return 0, false
}

func (r *CallRegistry) Phase(callID string) (signaling.CallPhase, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.inner[callID]; entry != nil {
		return entry.session.Phase(), true
	}
	return 0, false
}

func (r *CallRegistry) PhaseIfCurrent(callID string, generation uint64) (signaling.CallPhase, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.current(callID, &generation); entry != nil {
		return entry.session.Phase(), true
	}
	return 0, false
}

func (r *CallRegistry) Transition(callID string, next signaling.CallPhase) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.inner[callID]
	return entry != nil && entry.session.TransitionTo(next)
}

func (r *CallRegistry) TransitionIfCurrent(callID string, generation uint64, next signaling.CallPhase) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	return entry != nil && entry.session.TransitionTo(next)
}

func (r *CallRegistry) DirectMediaConnectedIfCurrent(callID string, generation uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil || entry.isGroupCall || entry.isCallLink || !entry.session.TransitionTo(signaling.CallPhaseActive) {
		return false
	}
	entry.directMediaConnected = true
	return true
}

func (r *CallRegistry) MediaConnectedIfCurrent(callID string, generation uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	return entry != nil && !entry.isGroupCall && !entry.isCallLink && !entry.session.IsEnded() && entry.directMediaConnected
}

func (r *CallRegistry) DirectMediaConnectedHook(key MediaSessionKey) func() bool {
	registry := weak.Make(r)
	return func() bool {
		strong := registry.Value()
		return strong != nil && strong.DirectMediaConnectedIfCurrent(key.CallID, key.Generation)
	}
}

func (r *CallRegistry) Snapshot(callID string) (signaling.CallSession, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.inner[callID]; entry != nil {
		return entry.session, true
	}
	return signaling.CallSession{}, false
}

func (r *CallRegistry) SnapshotIfCurrent(callID string, generation uint64) (signaling.CallSession, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.current(callID, &generation); entry != nil {
		return entry.session, true
	}
	return signaling.CallSession{}, false
}

func (r *CallRegistry) TakeDismissTargets(callID string) (types.JID, []types.JID, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.inner[callID]
	if entry == nil || len(entry.session.RingDevices) == 0 {
		return types.JID{}, nil, false
	}
	devices := entry.session.RingDevices
	entry.session.RingDevices = nil
	return entry.session.CallCreator, devices, true
}

func (r *CallRegistry) ActiveCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.inner)
}

func (r *CallRegistry) MarkIncomingRinging(callID string) {
	r.TryMarkIncomingRinging(callID)
}

func (r *CallRegistry) TryMarkIncomingRinging(callID string) bool {
	_, ok := r.admitRinging(callID, false)
	return ok
}

func (r *CallRegistry) AdmitIncomingOffer(callID string) (uint64, bool) {
	return r.admitRinging(callID, true)
}

func (r *CallRegistry) admitRinging(callID string, replace bool) (uint64, bool) {
	r.ringingMu.Lock()
	defer r.ringingMu.Unlock()
	if token, ok := r.ringing[callID]; ok && !replace {
		return token, true
	}
	if !r.ringingAdmits(callID) {
		return 0, false
	}
	token := r.nextGen.Add(1) - 1
	r.ringing[callID] = token
	return token, true
}

func (r *CallRegistry) ringingAdmits(callID string) bool {
	if _, ok := r.ringing[callID]; ok {
		return true
	}
	if len(r.ringing) >= MaxRingingCalls || len(callID) > MaxRingingCallIDBytes {
		return false
	}
	total := 0
	for id := range r.ringing {
		total += len(id)
	}
	return total <= MaxRingingCallIDBytes-len(callID)
}

func (r *CallRegistry) IsCurrentRingingOffer(callID string, token uint64) bool {
	r.ringingMu.Lock()
	defer r.ringingMu.Unlock()
	current, ok := r.ringing[callID]
	return ok && current == token
}

func (r *CallRegistry) TakeCurrentRingingOffer(callID string, token uint64) bool {
	r.ringingMu.Lock()
	defer r.ringingMu.Unlock()
	if current, ok := r.ringing[callID]; !ok || current != token {
		return false
	}
	delete(r.ringing, callID)
	return true
}

func (r *CallRegistry) IsRinging(callID string) bool {
	r.ringingMu.Lock()
	defer r.ringingMu.Unlock()
	_, ok := r.ringing[callID]
	return ok
}

func (r *CallRegistry) TakeRinging(callID string) bool {
	r.ringingMu.Lock()
	defer r.ringingMu.Unlock()
	_, ok := r.ringing[callID]
	delete(r.ringing, callID)
	return ok
}

func (r *CallRegistry) Remove(callID string) bool {
	r.mu.Lock()
	entry := r.inner[callID]
	delete(r.inner, callID)
	r.mu.Unlock()
	releaseEntry(entry)
	return entry != nil
}

func (r *CallRegistry) RemoveIfCurrent(callID string, generation uint64) bool {
	_, ok := r.RemoveIfCurrentWithPhase(callID, generation)
	return ok
}

func (r *CallRegistry) RemoveIfCurrentWithPhase(callID string, generation uint64) (signaling.CallPhase, bool) {
	r.mu.Lock()
	entry := r.current(callID, &generation)
	if entry != nil {
		delete(r.inner, callID)
	}
	r.mu.Unlock()
	if entry == nil {
		return 0, false
	}
	phase := entry.session.Phase()
	entry.release()
	return phase, true
}

func (r *CallRegistry) AbortAll() int {
	r.ringingMu.Lock()
	clear(r.ringing)
	r.ringingMu.Unlock()
	r.pendingMu.Lock()
	r.pendingInitialGroupControls = nil
	r.pendingMu.Unlock()
	r.mu.Lock()
	drained := make([]*callEntry, 0, len(r.inner))
	for _, entry := range r.inner {
		entry.closeReason = RelayDisconnectedClose()
		drained = append(drained, entry)
	}
	clear(r.inner)
	r.mu.Unlock()
	for _, entry := range drained {
		entry.release()
	}
	return len(drained)
}

func (r *CallRegistry) SetCloseReason(callID string, generation uint64, reason MediaCloseReason) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.current(callID, &generation); entry != nil {
		entry.closeReason = reason
	}
}
