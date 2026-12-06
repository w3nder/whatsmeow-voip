package engine

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

func registrySession(id string) *signaling.CallSession {
	return signaling.NewOutgoingCallSession(id, lid("222222222222222"), lid("111111111111111"))
}

func registryGroupUpdate(transactionID uint32) signaling.GroupCallUpdate {
	return signaling.GroupCallUpdate{
		CallID:         "GROUP-CALL",
		CallCreator:    lid("111111111111111"),
		TransactionID:  transactionID,
		Media:          "audio",
		ConnectedLimit: 32,
		Joinable:       true,
		AVUpgradable:   true,
	}
}

func initialGroupUpdate(callID, stanzaID string, sender types.JID) signaling.IncomingCall {
	update := registryGroupUpdate(1)
	update.CallID = callID
	return signaling.NewIncomingCallForTest(sender, stanzaID, time.Unix(1, 0), signaling.GroupUpdateAction{Update: &update})
}

func initialGroupRekey(callID, stanzaID string, sender types.JID, ciphertextLen int) signaling.IncomingCall {
	return signaling.NewIncomingCallForTest(sender, stanzaID, time.Unix(1, 0), signaling.EncRekeyAction{Rekey: &signaling.GroupCallEncRekey{
		CallID:            callID,
		CallCreator:       lid("111111111111111"),
		TransactionID:     1,
		KeyGeneration:     1,
		EncryptionType:    "msg",
		EncryptionVersion: 2,
		Ciphertext:        bytesRepeat(7, ciphertextLen),
	}})
}

func withDevice(j types.JID, device uint16) types.JID {
	j.Device = device
	return j
}

func fakeSessionFor(t *testing.T, backend *FakeMediaBackend, callID string, generation uint64) *FakeMediaSession {
	t.Helper()
	session := backend.Session(MediaSessionKey{CallID: callID, Generation: generation})
	if session == nil {
		t.Fatal("the backend reserved a session for this generation")
	}
	return session
}

func hasCommand(record FakeSessionRecord, match func(MediaCommand) bool) bool {
	for _, c := range record.Commands {
		if match(c.Command) {
			return true
		}
	}
	return false
}

func isGroupUpdateCommand(c MediaCommand) bool {
	_, ok := c.(ApplyGroupUpdateCommand)
	return ok
}

func isGroupEpochCommand(c MediaCommand) bool {
	_, ok := c.(ApplyGroupEpochCommand)
	return ok
}

func TestAFakeBackendDrivesTheWholeVerticalSliceThroughTheContract(t *testing.T) {
	backend := NewFakeMediaBackend()
	registry := NewCallRegistryWithBackend(backend)
	generation := registry.Insert(registrySession("FAKE-CALL"))
	media := fakeSessionFor(t, backend, "FAKE-CALL", generation)
	if !registry.SendGroupEpochIfCurrent("FAKE-CALL", generation, 5, []byte{1, 2, 3}) {
		t.Fatal("epoch")
	}
	media.SetStats(MediaStats{RTPReceived: 11, AudioFramesDecoded: 7})
	got := registry.MediaStats("FAKE-CALL", generation)
	if got.RTPReceived != 11 || got.AudioFramesDecoded != 7 {
		t.Fatalf("stats %+v", got)
	}
	if !registry.SendGroupUpdateIfCurrent("FAKE-CALL", generation, registryGroupUpdate(1)) {
		t.Fatal("update")
	}
	if !registry.SendGroupEpochIfCurrent("FAKE-CALL", generation, 6, []byte{4, 5, 6}) {
		t.Fatal("epoch 2")
	}
	events := media.Subscribe()
	if !media.Publish(RelayAllocatedEvent{}) {
		t.Fatal("publish")
	}
	if ev, err := events.TryRecv(); err != nil || ev != (RelayAllocatedEvent{}) {
		t.Fatal("a backend event reaches a subscriber")
	}
	registry.RemoveIfCurrent("FAKE-CALL", generation)
	record := media.Record()
	if !hasCommand(record, isGroupUpdateCommand) {
		t.Fatal("the roster reached the neutral session")
	}
	if !hasCommand(record, isGroupEpochCommand) {
		t.Fatal("the decrypted epoch reached the neutral session")
	}
	if record.Closed == nil || *record.Closed != LocalClose() {
		t.Fatal("close reached the neutral session")
	}
}

func TestABackendOpenIsARealLifecycleStep(t *testing.T) {
	spec := bridgeSpec(1, seqKey())
	err := NewRefusingFakeMediaBackend().Open(context.Background(), spec, MediaOpenContext{})
	if err == nil || !errorsIsKind(err, MediaSetupBackend) {
		t.Fatalf("refusing open: %v", err)
	}
	if err := NewFakeMediaBackend().Open(context.Background(), spec, MediaOpenContext{}); err != nil {
		t.Fatal(err)
	}
}

func errorsIsKind(err error, kind MediaSetupErrorKind) bool {
	setup, ok := err.(*MediaSetupError)
	return ok && setup.Kind == kind
}

func TestAGenerationABAReplacementDoesNotCrossSessions(t *testing.T) {
	backend := NewFakeMediaBackend()
	registry := NewCallRegistryWithBackend(backend)
	g10 := registry.Insert(registrySession("X"))
	old := fakeSessionFor(t, backend, "X", g10)
	g11 := registry.Insert(registrySession("X"))
	if g10 == g11 {
		t.Fatal("generations must differ")
	}
	live := fakeSessionFor(t, backend, "X", g11)
	if registry.SendGroupEpochIfCurrent("X", g10, 1, []byte{9}) {
		t.Fatal("stale generation accepted")
	}
	if !registry.SendGroupEpochIfCurrent("X", g11, 2, []byte{8}) {
		t.Fatal("live generation refused")
	}
	if hasCommand(old.Record(), isGroupEpochCommand) {
		t.Fatal("a superseded generation must not receive commands")
	}
	if !hasCommand(live.Record(), isGroupEpochCommand) {
		t.Fatal("the live generation receives its own command")
	}
}

func TestDroppingACallClosesItsSessionThroughTheSeam(t *testing.T) {
	backend := NewFakeMediaBackend()
	registry := NewCallRegistryWithBackend(backend)
	generation := registry.Insert(registrySession("CLOSE-CALL"))
	media := fakeSessionFor(t, backend, "CLOSE-CALL", generation)
	if registry.AbortAll() != 1 {
		t.Fatal("abort count")
	}
	if closed := media.Record().Closed; closed == nil || *closed != RelayDisconnectedClose() {
		t.Fatalf("closed %v", closed)
	}
}

func TestASupersededGenerationIsClosedWithTheLocalReason(t *testing.T) {
	backend := NewFakeMediaBackend()
	registry := NewCallRegistryWithBackend(backend)
	first := registry.Insert(registrySession("X"))
	media := fakeSessionFor(t, backend, "X", first)
	registry.Insert(registrySession("X"))
	if closed := media.Record().Closed; closed == nil || *closed != LocalClose() {
		t.Fatalf("closed %v", closed)
	}
}

func TestARecordedFailureReasonReachesTheClosedSession(t *testing.T) {
	backend := NewFakeMediaBackend()
	registry := NewCallRegistryWithBackend(backend)
	generation := registry.Insert(registrySession("FAIL-CALL"))
	media := fakeSessionFor(t, backend, "FAIL-CALL", generation)
	registry.SetCloseReason("FAIL-CALL", generation, SendFailedClose("sctp write failed"))
	if !registry.RemoveIfCurrent("FAIL-CALL", generation) {
		t.Fatal("remove")
	}
	if closed := media.Record().Closed; closed == nil || *closed != SendFailedClose("sctp write failed") {
		t.Fatalf("the failure reason reaches close, not Local: %v", closed)
	}
}

func TestAStaleGenerationCloseReasonIsIgnored(t *testing.T) {
	backend := NewFakeMediaBackend()
	registry := NewCallRegistryWithBackend(backend)
	old := registry.Insert(registrySession("GEN"))
	live := registry.Insert(registrySession("GEN"))
	media := fakeSessionFor(t, backend, "GEN", live)
	registry.SetCloseReason("GEN", old, SendFailedClose("stale"))
	if !registry.RemoveIfCurrent("GEN", live) {
		t.Fatal("remove")
	}
	if closed := media.Record().Closed; closed == nil || *closed != LocalClose() {
		t.Fatalf("closed %v", closed)
	}
}

func TestInitialGroupControlBufferIsAuthenticatedBoundedAndDrainedByIdentity(t *testing.T) {
	reg := NewCallRegistry()
	creator := lid("111111111111111")
	if reg.BufferInitialGroupControl(initialGroupUpdate("UNAUTHORIZED", "UNAUTHORIZED-STANZA", lid("999999999999999"))) {
		t.Fatal("unauthenticated control buffered")
	}
	for i := 0; i < MaxPendingInitialGroupControls; i++ {
		if !reg.BufferInitialGroupControl(initialGroupUpdate(fmt.Sprintf("GROUP-%d", i), fmt.Sprintf("STANZA-%d", i), withDevice(creator, 1))) {
			t.Fatalf("buffer %d", i)
		}
	}
	if reg.MemoryStats().Entries != MaxPendingInitialGroupControls {
		t.Fatal("fabricated call IDs must not grow the pending-control buffer without bound")
	}
	if reg.BufferInitialGroupControl(initialGroupUpdate("OVER-CAPACITY", "OVER-CAPACITY-STANZA", withDevice(creator, 1))) {
		t.Fatal("a new prospective identity cannot evict an already-retained call")
	}
	if !reg.BufferInitialGroupControl(initialGroupUpdate("GROUP-0", "REPLACEMENT-STANZA", withDevice(creator, 1))) {
		t.Fatal("replacement")
	}
	latest := reg.TakeInitialGroupControls("GROUP-0", creator)
	if len(latest) != 1 || latest[0].StanzaID != "REPLACEMENT-STANZA" {
		t.Fatalf("same-identity replacement should retain the newest control: %d", len(latest))
	}
	reg.AbortAll()
	if reg.MemoryStats().Entries != 0 {
		t.Fatal("abort clears")
	}
}

func TestInitialGroupControlBufferPreservesUpdateAndEpochOrder(t *testing.T) {
	reg := NewCallRegistry()
	creator := lid("111111111111111")
	if !reg.BufferInitialGroupControl(initialGroupUpdate("GROUP-CALL", "UPDATE", withDevice(creator, 1))) {
		t.Fatal("update")
	}
	rekey := initialGroupRekey("GROUP-CALL", "EPOCH", withDevice(creator, 1), 32)
	if !reg.BufferInitialGroupControl(rekey) {
		t.Fatal("epoch")
	}
	drained := reg.TakeInitialGroupControls("GROUP-CALL", creator)
	if len(drained) != 2 {
		t.Fatalf("drained %d", len(drained))
	}
	if _, ok := drained[0].Action.(signaling.GroupUpdateAction); !ok {
		t.Fatal("update first")
	}
	if _, ok := drained[1].Action.(signaling.EncRekeyAction); !ok {
		t.Fatal("epoch second")
	}
}

func TestInitialGroupControlBufferIsBoundedByRetainedBytes(t *testing.T) {
	reg := NewCallRegistry()
	creator := lid("111111111111111")
	chunk := MaxPendingInitialGroupControlBytes / 3
	accepted := 0
	for i := 0; i < 4; i++ {
		if reg.BufferInitialGroupControl(initialGroupRekey(fmt.Sprintf("GROUP-%d", i), fmt.Sprintf("EPOCH-%d", i), withDevice(creator, 1), chunk)) {
			accepted++
		}
	}
	if accepted >= 4 {
		t.Fatal("the byte cap must reject excess identities")
	}
	if reg.MemoryStats().Bytes > MaxPendingInitialGroupControlBytes {
		t.Fatal("retained bootstrap controls must stay within the aggregate byte budget")
	}
	if len(reg.TakeInitialGroupControls("GROUP-0", creator)) == 0 {
		t.Fatal("byte pressure from unrelated identities must preserve the first control")
	}
	if reg.BufferInitialGroupControl(initialGroupRekey("OVERSIZED", "OVERSIZED-EPOCH", withDevice(creator, 1), MaxPendingInitialGroupControlBytes)) {
		t.Fatal("one oversized control cannot consume the entire bootstrap budget")
	}
}

func TestUnrelatedPreOfferControlsCannotEvictARetainedEpoch(t *testing.T) {
	reg := NewCallRegistry()
	creator := lid("111111111111111")
	if !reg.BufferInitialGroupControl(initialGroupRekey("PROTECTED-GROUP", "PROTECTED-EPOCH", withDevice(creator, 1), 32)) {
		t.Fatal("protected")
	}
	for i := 1; i < MaxPendingInitialGroupControls; i++ {
		if !reg.BufferInitialGroupControl(initialGroupUpdate(fmt.Sprintf("UNRELATED-GROUP-%d", i), fmt.Sprintf("UNRELATED-STANZA-%d", i), withDevice(creator, 1))) {
			t.Fatalf("unrelated %d", i)
		}
	}
	if reg.BufferInitialGroupControl(initialGroupUpdate("OVERFLOW-GROUP", "OVERFLOW-STANZA", withDevice(creator, 1))) {
		t.Fatal("a new identity must be dropped once the global bound is occupied")
	}
	retained := reg.TakeInitialGroupControls("PROTECTED-GROUP", creator)
	if len(retained) != 1 {
		t.Fatal("retained")
	}
	if _, ok := retained[0].Action.(signaling.EncRekeyAction); !ok {
		t.Fatal("epoch kept")
	}
}

func TestExpiredPreOfferControlsReleaseCapacityForNewIdentity(t *testing.T) {
	reg := NewCallRegistry()
	creator := lid("111111111111111")
	for i := 0; i < MaxPendingInitialGroupControls; i++ {
		if !reg.BufferInitialGroupControl(initialGroupUpdate(fmt.Sprintf("STALE-GROUP-%d", i), fmt.Sprintf("STALE-STANZA-%d", i), withDevice(creator, 1))) {
			t.Fatalf("stale %d", i)
		}
	}
	reg.pendingMu.Lock()
	reg.pendingInitialGroupControls[0].expiresAt = time.Time{}
	reg.pendingMu.Unlock()
	if !reg.BufferInitialGroupControl(initialGroupUpdate("LEGITIMATE-GROUP", "LEGITIMATE-STANZA", withDevice(creator, 1))) {
		t.Fatal("legitimate")
	}
	if len(reg.TakeInitialGroupControls("STALE-GROUP-0", creator)) != 0 {
		t.Fatal("expired reservations must be removed before capacity is evaluated")
	}
	if len(reg.TakeInitialGroupControls("LEGITIMATE-GROUP", creator)) != 1 {
		t.Fatal("legitimate retained")
	}
}

func TestRegistrationListenerClosesOfferControlRace(t *testing.T) {
	reg := NewCallRegistry()
	listener := reg.ListenRegistration()
	select {
	case <-listener:
		t.Fatal("no registration yet")
	default:
	}
	reg.InsertGroup(registrySession("GROUP-CALL"))
	select {
	case <-listener:
	default:
		t.Fatal("a registration wakes an armed listener")
	}
}

func TestSessionAndGroupSnapshotsAreGenerationScoped(t *testing.T) {
	reg := NewCallRegistry()
	old := reg.Insert(registrySession("GROUP-CALL"))
	live := reg.InsertGroup(registrySession("GROUP-CALL"))
	if _, ok := reg.SnapshotIfCurrent("GROUP-CALL", old); ok {
		t.Fatal("stale snapshot")
	}
	if _, ok := reg.SnapshotIfCurrent("GROUP-CALL", live); !ok {
		t.Fatal("live snapshot")
	}
	if reg.ApplyGroupUpdateIfCurrent(registryGroupUpdate(1), old) != signaling.GroupStateUnknownCall {
		t.Fatal("stale update")
	}
	if reg.ApplyGroupUpdateIfCurrent(registryGroupUpdate(1), live) != signaling.GroupStateApplied {
		t.Fatal("live update")
	}
	if reg.GroupStateIfCurrent("GROUP-CALL", old) != nil {
		t.Fatal("stale group state")
	}
	state := reg.GroupStateIfCurrent("GROUP-CALL", live)
	if state == nil || state.Snapshot() == nil || state.Snapshot().TransactionID != 1 {
		t.Fatal("live group state")
	}
}

func TestDirectCallsRejectWaitingRoomPromotion(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("GROUP-CALL"))
	room := signaling.WaitingRoom{CallID: "GROUP-CALL", CallCreator: lid("111111111111111"), LinkToken: "token", Media: signaling.CallLinkAudio}
	if reg.ApplyWaitingRoomIfCurrent(room, generation) != signaling.GroupStateInvalidSnapshot {
		t.Fatal("a direct call must not adopt waiting-room state")
	}
	if reg.IsGroupCall("GROUP-CALL") {
		t.Fatal("still direct")
	}
}

func TestAnsweringDeviceIsSetOnceAndGenerationGuarded(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CALL"))
	first := withDevice(lid("222222222222222"), 1)
	second := withDevice(lid("222222222222222"), 2)
	reg.SetAnsweringDevice("CALL", first)
	reg.SetAnsweringDevice("CALL", second)
	if got, ok := reg.AnsweringDeviceIfCurrent("CALL", generation); !ok || got != first {
		t.Fatal("first device wins")
	}
	if _, ok := reg.AnsweringDeviceIfCurrent("CALL", generation+1); ok {
		t.Fatal("generation guarded")
	}
}

func TestMediaReadinessHookIsWeakAndGenerationScoped(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CALL"))
	stale := reg.DirectMediaConnectedHook(MediaSessionKey{CallID: "CALL", Generation: generation + 1})
	if stale() {
		t.Fatal("a stale hook must not mark readiness")
	}
	if !reg.TransitionIfCurrent("CALL", generation, signaling.CallPhaseCalling) || !reg.TransitionIfCurrent("CALL", generation, signaling.CallPhaseConnecting) {
		t.Fatal("transitions")
	}
	hook := reg.DirectMediaConnectedHook(MediaSessionKey{CallID: "CALL", Generation: generation})
	if !hook() {
		t.Fatal("the live hook marks readiness")
	}
	if !reg.MediaConnectedIfCurrent("CALL", generation) {
		t.Fatal("media connected")
	}
}

func TestGroupCallCannotBorrowDirectMediaReadiness(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.InsertGroup(registrySession("GROUP-CALL"))
	if reg.DirectMediaConnectedIfCurrent("GROUP-CALL", generation) || reg.MediaConnectedIfCurrent("GROUP-CALL", generation) {
		t.Fatal("group readiness")
	}
}

func TestVideoTeardownRunsAfterRegistryUnlock(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CALL"))
	var ran atomic.Bool
	reg.SetVideoTeardown("CALL", generation, func() {
		reg.IsCurrent("CALL", generation)
		ran.Store(true)
	})
	if !reg.RunVideoTeardown("CALL", generation) || !ran.Load() {
		t.Fatal("teardown ran")
	}
}

func TestVideoTeardownIsOneShotUntilRearmed(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CALL"))
	var runs atomic.Int32
	reg.SetVideoTeardown("CALL", generation, func() { runs.Add(1) })
	if !reg.RunVideoTeardown("CALL", generation) || reg.RunVideoTeardown("CALL", generation) {
		t.Fatal("one shot")
	}
	reg.SetVideoTeardown("CALL", generation, func() { runs.Add(1) })
	if !reg.RunVideoTeardown("CALL", generation) || runs.Load() != 2 {
		t.Fatal("rearmed")
	}
}

func TestRemovalReleasesVideoEndpointsAfterRegistryUnlock(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CALL"))
	var ran atomic.Bool
	reg.SetVideoTeardown("CALL", generation, func() {
		reg.ActiveCount()
		ran.Store(true)
	})
	if !reg.RemoveIfCurrent("CALL", generation) || !ran.Load() {
		t.Fatal("removal runs teardown")
	}
}

func TestEndedNotifyFiresOnRemovalEvenWithoutAMediaTask(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CALL"))
	var fired atomic.Bool
	reg.SetEndedNotify("CALL", generation, func() { fired.Store(true) })
	if !reg.Remove("CALL") || !fired.Load() {
		t.Fatal("ended notify")
	}
}

func TestEndedNotifyIsGenerationGuardedAndFiresViaAbortAll(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CALL"))
	var stale, live atomic.Bool
	reg.SetEndedNotify("CALL", generation+1, func() { stale.Store(true) })
	reg.SetEndedNotify("CALL", generation, func() { live.Store(true) })
	reg.AbortAll()
	if stale.Load() || !live.Load() {
		t.Fatal("generation guarded notify")
	}
}

func TestRingingAdmissionIsBoundedByCountAndBytes(t *testing.T) {
	reg := NewCallRegistry()
	for i := 0; i < MaxRingingCalls; i++ {
		if !reg.TryMarkIncomingRinging(fmt.Sprintf("RING-%d", i)) {
			t.Fatalf("ring %d", i)
		}
	}
	if reg.TryMarkIncomingRinging("RING-OVER") {
		t.Fatal("count bound")
	}
	if !reg.TryMarkIncomingRinging("RING-0") {
		t.Fatal("an already-ringing call stays admitted")
	}
	reg.AbortAll()
	big := string(bytesRepeat('a', MaxRingingCallIDBytes+1))
	if reg.TryMarkIncomingRinging(big) {
		t.Fatal("byte bound")
	}
	token, ok := reg.AdmitIncomingOffer("OFFER")
	if !ok || !reg.IsCurrentRingingOffer("OFFER", token) {
		t.Fatal("offer token")
	}
	replacement, _ := reg.AdmitIncomingOffer("OFFER")
	if reg.IsCurrentRingingOffer("OFFER", token) || !reg.TakeCurrentRingingOffer("OFFER", replacement) {
		t.Fatal("replacement token")
	}
}

func TestInsertDirectForOfferRequiresTheCurrentRingingToken(t *testing.T) {
	reg := NewCallRegistry()
	token, _ := reg.AdmitIncomingOffer("CALL")
	if _, ok := reg.InsertDirectForOffer(registrySession("CALL"), token+100); ok {
		t.Fatal("stale token")
	}
	generation, ok := reg.InsertDirectForOffer(registrySession("CALL"), token)
	if !ok || !reg.IsCurrent("CALL", generation) || reg.IsRinging("CALL") {
		t.Fatal("current token inserts")
	}
	if _, ok := reg.InsertDirectForOffer(registrySession("CALL"), token); ok {
		t.Fatal("consumed")
	}
}

func TestAcceptingAStaleRingingGenerationLeavesReplacementUntouched(t *testing.T) {
	reg := NewCallRegistry()
	incoming := signaling.NewIncomingCallSession("CALL", lid("222222222222222"), lid("222222222222222"))
	stale := reg.InsertRingingGroup(incoming)
	incoming2 := signaling.NewIncomingCallSession("CALL", lid("222222222222222"), lid("222222222222222"))
	live := reg.InsertRingingGroup(incoming2)
	reg.MarkIncomingRinging("CALL")
	if reg.AcceptRingingIfCurrent("CALL", stale) {
		t.Fatal("stale accept")
	}
	if phase, _ := reg.PhaseIfCurrent("CALL", live); phase != signaling.CallPhaseRinging || !reg.IsRinging("CALL") {
		t.Fatal("replacement untouched")
	}
	if reg.RejectRingingIfCurrent("CALL", stale) {
		t.Fatal("stale reject")
	}
	if !reg.RejectRingingIfCurrent("CALL", live) || reg.IsRinging("CALL") || reg.ActiveCount() != 0 {
		t.Fatal("live reject")
	}
}

func TestMemoryStatsIncludeActiveGroupStateAndClearOnRemoval(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.InsertGroup(registrySession("GROUP-CALL"))
	before := reg.MemoryStats()
	if reg.ApplyGroupUpdateIfCurrent(registryGroupUpdate(1), generation) != signaling.GroupStateApplied {
		t.Fatal("apply")
	}
	after := reg.MemoryStats()
	if after.Entries != 1 || after.Bytes <= before.Bytes {
		t.Fatalf("stats %+v -> %+v", before, after)
	}
	reg.RemoveIfCurrent("GROUP-CALL", generation)
	if stats := reg.MemoryStats(); stats.Entries != 0 || stats.Bytes != 0 {
		t.Fatalf("cleared %+v", stats)
	}
}

func TestReactionEnqueueRejectsDirectCallsAndOversizedPayloads(t *testing.T) {
	backend := NewFakeMediaBackend()
	reg := NewCallRegistryWithBackend(backend)
	direct := reg.Insert(registrySession("DIRECT"))
	if reg.SendGroupReactionIfCurrent("DIRECT", direct, "👍") {
		t.Fatal("direct reaction")
	}
	group := reg.InsertGroup(registrySession("GROUP-CALL"))
	reg.ApplyGroupUpdateIfCurrent(registryGroupUpdate(1), group)
	if reg.SendGroupReactionIfCurrent("GROUP-CALL", group, string(bytesRepeat('x', 4096))) {
		t.Fatal("oversized reaction")
	}
	if !reg.SendGroupReactionIfCurrent("GROUP-CALL", group, "👍") {
		t.Fatal("group reaction")
	}
}

func TestPeerOrientationIsRetainedAndRoutedByCallKind(t *testing.T) {
	backend := NewFakeMediaBackend()
	reg := NewCallRegistryWithBackend(backend)
	generation := reg.Insert(registrySession("CALL"))
	peer := withDevice(lid("222222222222222"), 1)
	if reg.SetPeerVideoOrientation("CALL", generation, peer, 4) {
		t.Fatal("orientation out of range")
	}
	if !reg.SetPeerVideoOrientation("CALL", generation, peer, 1) {
		t.Fatal("orientation")
	}
	got, ok := reg.PeerVideoOrientations("CALL", generation)
	if !ok || len(got) != 1 || got[0].Participant != nil || got[0].Orientation != 1 {
		t.Fatalf("orientations %+v", got)
	}
	reg.SetAnsweringDevice("CALL", peer)
	if reg.SetPeerVideoOrientation("CALL", generation, withDevice(peer, 2), 2) {
		t.Fatal("a sibling device cannot rotate the answered stream")
	}
	if !hasCommand(fakeSessionFor(t, backend, "CALL", generation).Record(), func(c MediaCommand) bool {
		v, ok := c.(SetVideoOrientationCommand)
		return ok && v.Participant == nil && v.Orientation == 1
	}) {
		t.Fatal("the plane received the rotation")
	}
}

func TestAbortAllClearsRingingAndPendingAndCloses(t *testing.T) {
	reg := NewCallRegistry()
	reg.Insert(registrySession("A"))
	reg.Insert(registrySession("B"))
	reg.MarkIncomingRinging("C")
	if reg.AbortAll() != 2 || reg.IsRinging("C") || reg.ActiveCount() != 0 {
		t.Fatal("abort all")
	}
}

func incomingGroupSession(creator types.JID, update signaling.GroupCallUpdate) *signaling.CallSession {
	session := signaling.NewIncomingCallSession("GROUP-CALL", creator, creator)
	update.CallCreator = creator
	session.Group = &update
	return session
}

func TestDuplicateGroupOfferCannotReplaceAnActiveGeneration(t *testing.T) {
	reg := NewCallRegistry()
	creator := lid("111111111111111")
	generation, ok, result := reg.InsertRingingGroupIfInactive(incomingGroupSession(creator, registryGroupUpdate(1)))
	if !ok || result != signaling.GroupStateApplied {
		t.Fatal("first offer registers")
	}
	if !reg.Transition("GROUP-CALL", signaling.CallPhaseConnecting) || !reg.TakeRinging("GROUP-CALL") {
		t.Fatal("accept")
	}
	for i := 0; i < MaxRingingCalls; i++ {
		if !reg.TryMarkIncomingRinging(fmt.Sprintf("SATURATED-%d", i)) {
			t.Fatalf("saturate %d", i)
		}
	}
	if _, ok, result := reg.InsertRingingGroupIfInactive(incomingGroupSession(creator, registryGroupUpdate(1))); ok || result != signaling.GroupStateApplied {
		t.Fatal("duplicate is ignored")
	}
	if got, _ := reg.GenerationOf("GROUP-CALL"); got != generation {
		t.Fatal("generation kept")
	}
	if reg.TakeRinging("GROUP-CALL") {
		t.Fatal("the duplicate must not mark an active call as ringing")
	}
}

func TestRingingGroupOfferCannotChangeTheCallCreator(t *testing.T) {
	reg := NewCallRegistry()
	original := lid("111111111111111")
	generation, ok, _ := reg.InsertRingingGroupIfInactive(incomingGroupSession(original, registryGroupUpdate(1)))
	if !ok {
		t.Fatal("first offer registers")
	}
	if _, _, result := reg.InsertRingingGroupIfInactive(incomingGroupSession(lid("222222222222222"), registryGroupUpdate(1))); result != signaling.GroupStateIdentityMismatch {
		t.Fatalf("result %v", result)
	}
	if got, _ := reg.GenerationOf("GROUP-CALL"); got != generation {
		t.Fatal("generation kept")
	}
	if snapshot, _ := reg.Snapshot("GROUP-CALL"); snapshot.CallCreator != original {
		t.Fatal("a conflicting redelivery must leave the original signaling/media identity intact")
	}
}

func TestRingingGroupRedeliveryRejectsConflictingGroupJID(t *testing.T) {
	reg := NewCallRegistry()
	creator := lid("111111111111111")
	withGroup := func(tx uint32, user string) signaling.GroupCallUpdate {
		update := registryGroupUpdate(tx)
		jid := types.NewJID(user, types.GroupServer)
		update.GroupJID = &jid
		return update
	}
	generation, ok, _ := reg.InsertRingingGroupIfInactive(incomingGroupSession(creator, withGroup(1, "120363000000000001")))
	if !ok {
		t.Fatal("first offer registers")
	}
	if _, _, result := reg.InsertRingingGroupIfInactive(incomingGroupSession(creator, withGroup(2, "120363000000000002"))); result != signaling.GroupStateIdentityMismatch {
		t.Fatalf("result %v", result)
	}
	if got, _ := reg.GenerationOf("GROUP-CALL"); got != generation {
		t.Fatal("generation kept")
	}
	state := reg.GroupState("GROUP-CALL")
	if state == nil || state.Snapshot() == nil || state.Snapshot().GroupJID == nil || state.Snapshot().GroupJID.User != "120363000000000001" {
		t.Fatal("a conflicting redelivery must leave the original group identity intact")
	}
}

func TestRingingGroupRegistrationsAreBoundedByCount(t *testing.T) {
	reg := NewCallRegistry()
	creator := lid("111111111111111")
	for i := 0; i < MaxRingingGroupCalls; i++ {
		update := registryGroupUpdate(1)
		update.CallID = fmt.Sprintf("GROUP-%d", i)
		session := incomingGroupSession(creator, update)
		session.CallID = update.CallID
		if _, ok, result := reg.InsertRingingGroupIfInactive(session); !ok || result != signaling.GroupStateApplied {
			t.Fatalf("ringing group %d: %v", i, result)
		}
	}
	update := registryGroupUpdate(1)
	update.CallID = "GROUP-OVER"
	session := incomingGroupSession(creator, update)
	session.CallID = update.CallID
	if _, ok, result := reg.InsertRingingGroupIfInactive(session); ok || result != signaling.GroupStateInvalidSnapshot {
		t.Fatal("the ringing group count is bounded")
	}
	if reg.ActiveCount() != MaxRingingGroupCalls || reg.IsRinging("GROUP-OVER") {
		t.Fatal("a refused ringing group leaves no trace")
	}
}

func TestRelayTagChangeDoesNotConsumeTheRegistryTransaction(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("GROUP-CALL"))
	initial := registryGroupUpdate(1)
	initial.Relay = driverGroupRelay(1, "203.0.113.7", 3478)
	if reg.ApplyGroupUpdate(initial) != signaling.GroupStateApplied {
		t.Fatal("initial")
	}
	established := 4
	reg.mu.Lock()
	reg.inner["GROUP-CALL"].groupWarpMITagLen = &established
	reg.mu.Unlock()
	incompatible := registryGroupUpdate(2)
	incompatible.Relay = driverGroupRelay(2, "203.0.113.7", 3478)
	incompatible.Relay.WarpMITagLen = u32p(6)
	if reg.ApplyGroupUpdateIfCurrent(incompatible, generation) != signaling.GroupStateInvalidSnapshot {
		t.Fatal("incompatible tag")
	}
	if state := reg.GroupStateIfCurrent("GROUP-CALL", generation); state.Snapshot().TransactionID != 1 {
		t.Fatal("an unsupported media-boundary change must not advance registry state")
	}
	corrected := registryGroupUpdate(2)
	corrected.Relay = driverGroupRelay(2, "203.0.113.7", 3478)
	if reg.ApplyGroupUpdateIfCurrent(corrected, generation) != signaling.GroupStateApplied {
		t.Fatal("the corrected same-transaction refresh must remain retryable")
	}
}

type refusingFitSession struct {
	*FakeMediaSession
}

func (refusingFitSession) GroupUpdateFits(*signaling.GroupCallUpdate, bool) bool { return false }

func TestRelayOnlyRefreshRefusedByMediaLeavesTheCommittedRelay(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.InsertGroup(registrySession("GROUP-CALL"))
	initial := registryGroupUpdate(2)
	initial.Relay = driverGroupRelay(1, "203.0.113.7", 3478)
	if reg.ApplyGroupUpdate(initial) != signaling.GroupStateApplied {
		t.Fatal("initial")
	}
	reg.mu.Lock()
	reg.inner["GROUP-CALL"].media = refusingFitSession{FakeMediaSession: mustFakeSession("GROUP-CALL", generation)}
	reg.mu.Unlock()
	refresh := registryGroupUpdate(1)
	refresh.Relay = driverGroupRelay(2, "203.0.113.9", 3478)
	if reg.ApplyGroupUpdateIfCurrent(refresh, generation) != signaling.GroupStateInvalidSnapshot {
		t.Fatal("refused by media")
	}
	held := reg.GroupStateIfCurrent("GROUP-CALL", generation).Snapshot().Relay
	if held == nil || *held.TransactionID != 1 || *held.Endpoints[0].IPv4 != "203.0.113.7" {
		t.Fatal("a refused relay refresh must not leak into the committed snapshot")
	}
}

func mustFakeSession(callID string, generation uint64) *FakeMediaSession {
	session, _ := NewFakeMediaSession(MediaSessionKey{CallID: callID, Generation: generation})
	return session
}

func TestAGroupCallRoutesThePeersRotationToItsParticipantSlot(t *testing.T) {
	backend := NewFakeMediaBackend()
	reg := NewCallRegistryWithBackend(backend)
	creator := lid("111111111111111")
	session := signaling.NewIncomingCallSession("GID", types.NewJID("GID", "call"), creator)
	offering := withDevice(creator, 4)
	session.PeerVideoOrientation = &signaling.PeerVideoOrientation{Announcer: offering, Orientation: 2}
	update := registryGroupUpdate(1)
	update.CallID = "GID"
	session.Group = &update
	generation := reg.Insert(session)
	got, _ := reg.PeerVideoOrientations("GID", generation)
	if len(got) != 1 || got[0].Participant == nil || *got[0].Participant != offering || got[0].Orientation != 2 {
		t.Fatalf("the rotation belongs to the device that announced it, not its user: %+v", got)
	}
	joiner := withDevice(lid("333333333333333"), 2)
	reg.SetAnsweringDevice("GID", lid("444444444444444"))
	if !reg.SetPeerVideoOrientation("GID", generation, joiner, 1) {
		t.Fatal("group rotation")
	}
	if !hasCommand(fakeSessionFor(t, backend, "GID", generation).Record(), func(c MediaCommand) bool {
		v, ok := c.(SetVideoOrientationCommand)
		return ok && v.Participant != nil && *v.Participant == joiner && v.Orientation == 1
	}) {
		t.Fatal("participant orientation reached the plane")
	}
}
