package engine

import (
	"fmt"
	"sync/atomic"
	"testing"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

func gpRelay(transactionID uint32) *signaling.GroupCallRelay {
	return &signaling.GroupCallRelay{
		TransactionID:    u32p(transactionID),
		SelfPID:          u32p(1),
		UUID:             "TEST-RELAY",
		ParticipantUUID:  "TEST-PARTICIPANT",
		AttributePadding: false,
		WarpMITagLen:     u32p(4),
		Key:              bytesRepeat(7, 32),
		Tokens:           [][]byte{bytesRepeat(9, 16)},
		Endpoints: []signaling.GroupCallRelayEndpoint{{
			RelayID:   1,
			RelayName: "test-relay",
			IPv4:      strp("203.0.113.7"),
			Port:      u16p(3478),
		}},
	}
}

func gpIncoming(callID string, creator types.JID, transactionID uint32) *signaling.CallSession {
	session := signaling.NewIncomingCallSession(callID, creator, creator)
	update := registryGroupUpdate(transactionID)
	update.CallID = callID
	update.CallCreator = creator
	session.Group = &update
	return session
}

func gpConnected(jid types.JID, devices ...types.JID) signaling.GroupCallParticipant {
	list := make([]signaling.GroupCallDevice, len(devices))
	for i, d := range devices {
		list[i] = signaling.NewGroupCallDevice(d)
	}
	participant := signaling.NewGroupCallParticipant(jid, list)
	participant.State = strp("connected")
	return participant
}

func gpPaddedParticipant(capability []byte) signaling.GroupCallParticipant {
	return signaling.GroupCallParticipant{
		JID:   lid("222222222222222"),
		State: strp("connected"),
		Devices: []signaling.GroupCallDevice{{
			JID:               withDevice(lid("222222222222222"), 1),
			Platform:          strp("web"),
			PID:               u32p(2),
			CapabilityVersion: u32p(1),
			Capability:        capability,
		}},
	}
}

func gpTransactionOf(state *signaling.GroupCallState) (uint32, bool) {
	if state == nil || state.Snapshot() == nil {
		return 0, false
	}
	return state.Snapshot().TransactionID, true
}

func gpWaitingCallLink(t *testing.T, reg *CallRegistry) uint64 {
	t.Helper()
	waiting := registrySession("GROUP-CALL")
	if !waiting.TransitionTo(signaling.CallPhaseCalling) || !waiting.TransitionTo(signaling.CallPhaseWaitingRoom) {
		t.Fatal("waiting-room transitions")
	}
	generation, _, ok := reg.InsertCallLinkChecked(waiting)
	if !ok {
		t.Fatal("valid call-link registration")
	}
	return generation
}

func gpIntp(v int) *int { return &v }

func gpRinging(reg *CallRegistry, callID string) bool {
	reg.ringingMu.Lock()
	defer reg.ringingMu.Unlock()
	_, ok := reg.ringing[callID]
	return ok
}

func TestFreshGroupCommitExposesOnlyPIDStabilizedRekeyRosters(t *testing.T) {
	reg := NewCallRegistry()
	initial := registryGroupUpdate(15)
	initial.Media = "video"
	initial.Participants = []signaling.GroupCallParticipant{{
		JID:     lid("100001"),
		State:   strp("connected"),
		Devices: []signaling.GroupCallDevice{{JID: withDevice(lid("100001"), 1), PID: u32p(0)}},
	}}
	session := signaling.NewOutgoingCallSession(initial.CallID, types.NewJID(initial.CallID, "call"), initial.CallCreator)
	session.IsVideo = true
	session.Group = initial.Clone()
	generation, _, ok := reg.InsertGroupChecked(session)
	if !ok {
		t.Fatal("group")
	}
	older := registryGroupUpdate(13)
	older.RekeyRequested = true
	older.Relay = gpRelay(1)
	applied, roster := reg.ApplyGroupUpdateIfCurrentWithRoster(older, generation)
	if applied != signaling.GroupStateApplied {
		t.Fatalf("applied %v", applied)
	}
	if roster != nil {
		t.Fatal("relay-only adoption cannot request a new key epoch")
	}
	if snap, _ := reg.SnapshotIfCurrent(initial.CallID, generation); !snap.IsVideo {
		t.Fatal("an old relay-carrying audio roster cannot downgrade committed video")
	}
	next := initial
	next.TransactionID = 16
	next.RekeyRequested = true
	next.Participants = []signaling.GroupCallParticipant{{
		JID:     lid("100001"),
		State:   strp("connected"),
		Devices: []signaling.GroupCallDevice{{JID: withDevice(lid("100001"), 1)}},
	}}
	applied, roster = reg.ApplyGroupUpdateIfCurrentWithRoster(next, generation)
	if applied != signaling.GroupStateApplied || roster == nil {
		t.Fatal("fresh committed roster")
	}
	if roster.TransactionID != 16 {
		t.Fatal("never substitute a key transaction")
	}
	if !roster.RekeyRequested {
		t.Fatal("rekey requested")
	}
	device := roster.Participants[0].Devices[0]
	if device.PID == nil || *device.PID != 0 {
		t.Fatal("pid stabilized")
	}
	if device.JID != withDevice(lid("100001"), 1) {
		t.Fatal("crypto namespace stays authoritative")
	}
}

func TestRingingGroupRegistrationsAreBoundedByCountAndBytes(t *testing.T) {
	creator := lid("111111111111111")
	reg := NewCallRegistry()
	var first uint64
	for i := 0; i < MaxRingingGroupCalls; i++ {
		generation, ok, applied := reg.InsertRingingGroupIfInactive(gpIncoming(fmt.Sprintf("GROUP-CALL-%d", i), creator, 1))
		if !ok || applied != signaling.GroupStateApplied {
			t.Fatalf("offer %d registers", i)
		}
		if i == 0 {
			first = generation
		}
	}
	if _, _, applied := reg.InsertRingingGroupIfInactive(gpIncoming("GROUP-CALL-OVERFLOW", creator, 1)); applied != signaling.GroupStateInvalidSnapshot {
		t.Fatal("overflow refused")
	}
	if reg.ActiveCount() != MaxRingingGroupCalls {
		t.Fatal("active count")
	}
	if !reg.TakeRinging("GROUP-CALL-0") || !reg.RemoveIfCurrent("GROUP-CALL-0", first) {
		t.Fatal("release first")
	}
	if _, ok, applied := reg.InsertRingingGroupIfInactive(gpIncoming("GROUP-CALL-RECOVERED", creator, 1)); !ok || applied != signaling.GroupStateApplied {
		t.Fatal("recovered capacity")
	}

	oversized := NewCallRegistry()
	session := gpIncoming("GROUP-CALL-OVERSIZED", creator, 1)
	relay := gpRelay(1)
	relay.Tokens = [][]byte{bytesRepeat(9, MaxRingingGroupCallBytes)}
	session.Group.Relay = relay
	if _, _, applied := oversized.InsertRingingGroupIfInactive(session); applied != signaling.GroupStateInvalidSnapshot {
		t.Fatal("oversized refused")
	}
	if oversized.ActiveCount() != 0 || oversized.TakeRinging("GROUP-CALL-OVERSIZED") {
		t.Fatal("oversized retained nothing")
	}

	growing := NewCallRegistry()
	generation, ok, _ := growing.InsertRingingGroupIfInactive(gpIncoming("GROUP-CALL-GROWING", creator, 1))
	if !ok {
		t.Fatal("growing registers")
	}
	redelivery := gpIncoming("GROUP-CALL-GROWING", creator, 2)
	relay = gpRelay(2)
	relay.Tokens = [][]byte{bytesRepeat(9, MaxRingingGroupCallBytes)}
	redelivery.Group.Relay = relay
	if _, _, applied := growing.InsertRingingGroupIfInactive(redelivery); applied != signaling.GroupStateInvalidSnapshot {
		t.Fatal("oversized redelivery refused")
	}
	if tx, ok := gpTransactionOf(growing.GroupState("GROUP-CALL-GROWING")); !ok || tx != 1 {
		t.Fatal("an oversized redelivery must not consume the authoritative transaction")
	}
	if got, ok, applied := growing.InsertRingingGroupIfInactive(gpIncoming("GROUP-CALL-GROWING", creator, 2)); !ok || applied != signaling.GroupStateApplied || got != generation {
		t.Fatal("a corrected same-transaction redelivery must remain admissible")
	}

	generic := NewCallRegistry()
	genericGeneration, ok, _ := generic.InsertRingingGroupIfInactive(gpIncoming("GROUP-CALL-GENERIC", creator, 1))
	if !ok {
		t.Fatal("generic registers")
	}
	unmarked := gpIncoming("GROUP-CALL-UNMARKED", creator, 1)
	relay = gpRelay(1)
	relay.Tokens = [][]byte{bytesRepeat(9, MaxRingingGroupCallBytes)}
	unmarked.Group.Relay = relay
	generic.InsertRingingGroup(unmarked)
	oversizedUpdate := *gpIncoming("GROUP-CALL-GENERIC", creator, 2).Group
	relay = gpRelay(2)
	relay.Tokens = [][]byte{bytesRepeat(9, MaxRingingGroupCallBytes)}
	oversizedUpdate.Relay = relay
	if generic.ApplyGroupUpdateIfCurrent(oversizedUpdate, genericGeneration) != signaling.GroupStateInvalidSnapshot {
		t.Fatal("generic signaling updates must not bypass the ringing aggregate byte budget")
	}
	if tx, ok := gpTransactionOf(generic.GroupState("GROUP-CALL-GENERIC")); !ok || tx != 1 {
		t.Fatal("generic transaction kept")
	}
	corrected := *gpIncoming("GROUP-CALL-GENERIC", creator, 2).Group
	if generic.ApplyGroupUpdateIfCurrent(corrected, genericGeneration) != signaling.GroupStateApplied {
		t.Fatal("a corrected same-transaction update must ignore group entries not in the ringing set")
	}
}

func TestGroupUpdateAdmissionBoundaryAndAccountingAreUnchangedByTheSharedPreview(t *testing.T) {
	creator := lid("111111111111111")
	reg := NewCallRegistry()
	generation, ok, _ := reg.InsertRingingGroupIfInactive(gpIncoming("GROUP-CALL", creator, 1))
	if !ok {
		t.Fatal("offer registers")
	}
	baseline := reg.MemoryStats().Bytes
	oversized := registryGroupUpdate(2)
	relay := gpRelay(2)
	relay.Tokens = [][]byte{bytesRepeat(9, MaxRingingGroupCallBytes)}
	oversized.Relay = relay
	if reg.ApplyGroupUpdateIfCurrent(oversized, generation) != signaling.GroupStateInvalidSnapshot {
		t.Fatal("oversized refused")
	}
	if tx, ok := gpTransactionOf(reg.GroupState("GROUP-CALL")); !ok || tx != 1 {
		t.Fatal("a rejected transaction must not be consumed")
	}
	if reg.MemoryStats().Bytes != baseline {
		t.Fatal("a rejected preview must not be accounted")
	}
	if reg.ApplyGroupUpdateIfCurrent(registryGroupUpdate(2), generation) != signaling.GroupStateApplied {
		t.Fatal("a corrected same-transaction update stays admissible")
	}
	if tx, ok := gpTransactionOf(reg.GroupState("GROUP-CALL")); !ok || tx != 2 {
		t.Fatal("advanced")
	}
	if reg.ApplyGroupUpdateIfCurrent(registryGroupUpdate(2), generation) != signaling.GroupStateStale {
		t.Fatal("stale")
	}

	plain := NewCallRegistry()
	plainGeneration := plain.Insert(registrySession("CID"))
	foreign := registryGroupUpdate(1)
	foreign.CallID = "CID"
	foreign.CallCreator = lid("999999999999999")
	if plain.ApplyGroupUpdateIfCurrent(foreign, plainGeneration) != signaling.GroupStateIdentityMismatch {
		t.Fatal("identity mismatch")
	}
	if !plain.IsGroupCall("CID") {
		t.Fatal("claimed as group media")
	}
	if state := plain.GroupState("CID"); state == nil || state.Snapshot() != nil {
		t.Fatal("the rejected transaction leaves an empty authoritative state behind")
	}
}

func TestOutgoingGroupIdentityExistsBeforeTheFirstRoster(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.InsertGroup(registrySession("GROUP-CALL"))
	if !reg.IsGroupCall("GROUP-CALL") || reg.GroupState("GROUP-CALL") != nil || !reg.RemoveIfCurrent("GROUP-CALL", generation) {
		t.Fatal("group identity without roster")
	}
}

func TestAPartialOfferAckIsAdmittedForTheOutgoingCallItAnswers(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.InsertGroup(registrySession("GROUP-CALL"))
	partial := registryGroupUpdate(0)
	partial.ConnectedLimit = 0
	if reg.ApplyGroupUpdateIfCurrent(partial, generation) != signaling.GroupStateInvalidSnapshot {
		t.Fatal("an ordered roster still states both update-plane integers")
	}
	if reg.ApplyInitialOfferAckIfCurrent(partial, generation+1) != signaling.GroupStateUnknownCall {
		t.Fatal("a superseded generation cannot admit the ack")
	}
	if reg.ApplyInitialOfferAckIfCurrent(partial, generation) != signaling.GroupStateApplied {
		t.Fatal("ack admitted")
	}
	if tx, ok := gpTransactionOf(reg.GroupState("GROUP-CALL")); !ok || tx != 0 {
		t.Fatal("the ack's roster is the call's snapshot until the service orders one")
	}
	if reg.ApplyInitialOfferAckIfCurrent(partial, generation) != signaling.GroupStateStale {
		t.Fatal("the call already holds an ordered roster, so the partial ack is reported overtaken")
	}
	if reg.ApplyGroupUpdateIfCurrent(registryGroupUpdate(1), generation) != signaling.GroupStateApplied {
		t.Fatal("the first ordered roster still advances the call")
	}
}

func TestAnAdmittedAckParksItsRekeyRequestUntilTheUpdatePathTakesIt(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.InsertGroup(registrySession("GROUP-CALL"))
	partial := registryGroupUpdate(0)
	partial.ConnectedLimit = 0
	partial.RekeyRequested = true
	if reg.ApplyInitialOfferAckIfCurrent(partial, generation) != signaling.GroupStateApplied {
		t.Fatal("ack admitted")
	}
	if reg.TakeGroupRekeyRequestIfCurrent("GROUP-CALL", generation+1) {
		t.Fatal("a superseded generation holds nothing to take")
	}
	if !reg.TakeGroupRekeyRequestIfCurrent("GROUP-CALL", generation) {
		t.Fatal("the admitted ack's request is available to the update path")
	}
	if reg.TakeGroupRekeyRequestIfCurrent("GROUP-CALL", generation) {
		t.Fatal("and is consumed exactly once")
	}
	if reg.TakeGroupRekeyRequestIfCurrent("OTHER-CALL", generation) || !reg.RemoveIfCurrent("GROUP-CALL", generation) {
		t.Fatal("other call")
	}
	reg = NewCallRegistry()
	generation = reg.InsertGroup(registrySession("GROUP-CALL"))
	quiet := registryGroupUpdate(0)
	quiet.ConnectedLimit = 0
	if reg.ApplyInitialOfferAckIfCurrent(quiet, generation) != signaling.GroupStateApplied || reg.TakeGroupRekeyRequestIfCurrent("GROUP-CALL", generation) {
		t.Fatal("an ack that asked for nothing parks nothing")
	}
}

func TestInvalidInitialGroupSnapshotIsNotRegistered(t *testing.T) {
	reg := NewCallRegistry()
	incoming := gpIncoming("GROUP-CALL", lid("111111111111111"), 1)
	incoming.Group.ConnectedLimit = 0
	if _, _, applied := reg.InsertRingingGroupIfInactive(incoming); applied != signaling.GroupStateInvalidSnapshot {
		t.Fatal("invalid")
	}
	if reg.ActiveCount() != 0 || reg.TakeRinging("GROUP-CALL") {
		t.Fatal("nothing registered")
	}
}

func TestRedeliveredRingingGroupPreservesRosterEpochAndGeneration(t *testing.T) {
	reg := NewCallRegistry()
	creator := lid("111111111111111")
	generation, ok, _ := reg.InsertRingingGroupIfInactive(gpIncoming("GROUP-CALL", creator, 1))
	if !ok {
		t.Fatal("first offer registers")
	}
	if reg.ApplyGroupUpdate(registryGroupUpdate(2)) != signaling.GroupStateApplied {
		t.Fatal("update")
	}
	if !reg.SendGroupEpochIfCurrent("GROUP-CALL", generation, 2, bytesRepeat(2, 32)) {
		t.Fatal("epoch")
	}
	if got, ok, applied := reg.InsertRingingGroupIfInactive(gpIncoming("GROUP-CALL", creator, 1)); !ok || applied != signaling.GroupStateApplied || got != generation {
		t.Fatal("redelivery refreshes the ringing entry instead of replacing it")
	}
	if tx, ok := gpTransactionOf(reg.GroupState("GROUP-CALL")); !ok || tx != 2 {
		t.Fatal("the stale redelivery must not roll back the accumulated roster")
	}
	rx := NewBoundedMailbox[GroupControl](2)
	reg.SetGroupControlSender("GROUP-CALL", generation, gpIntp(4), rx)
	control, err := rx.TryRecv()
	transition, isTransition := control.(GroupTransitionControl)
	if err != nil || !isTransition || transition.Update.TransactionID != 2 || transition.Epoch.TransactionID != 2 {
		t.Fatalf("replayed transition %#v", control)
	}
	if _, err := rx.TryRecv(); err == nil {
		t.Fatal("only one control")
	}
}

func TestRejectingAStaleRingingGenerationLeavesReplacementUntouched(t *testing.T) {
	reg := NewCallRegistry()
	incoming := func() *signaling.CallSession {
		return signaling.NewIncomingCallSession("GROUP-CALL", lid("222222222222222"), lid("111111111111111"))
	}
	stale := reg.InsertRingingGroup(incoming())
	current := reg.InsertRingingGroup(incoming())
	reg.MarkIncomingRinging("GROUP-CALL")
	if reg.RejectRingingIfCurrent("GROUP-CALL", stale) {
		t.Fatal("stale reject")
	}
	if got, _ := reg.GenerationOf("GROUP-CALL"); got != current {
		t.Fatal("current kept")
	}
	if phase, _ := reg.Phase("GROUP-CALL"); phase != signaling.CallPhaseRinging {
		t.Fatal("still ringing")
	}
	if !gpRinging(reg, "GROUP-CALL") {
		t.Fatal("a stale reject must not consume the replacement's ringing marker")
	}
}

func TestRingingGroupPromotionPreservesNewerRosterAndLatestPendingEpoch(t *testing.T) {
	reg := NewCallRegistry()
	creator := lid("111111111111111")
	reg.MarkIncomingRinging("GROUP-CALL")
	generation := reg.InsertRingingGroup(gpIncoming("GROUP-CALL", creator, 1))
	if !gpRinging(reg, "GROUP-CALL") {
		t.Fatal("registering the enriched offer must not mark it answered")
	}
	if reg.ApplyGroupUpdate(registryGroupUpdate(2)) != signaling.GroupStateApplied {
		t.Fatal("update")
	}
	for _, epoch := range []struct {
		tx   uint32
		fill byte
	}{{2, 2}, {3, 3}, {3, 9}, {2, 9}} {
		if !reg.SendGroupEpochIfCurrent("GROUP-CALL", generation, epoch.tx, bytesRepeat(epoch.fill, 32)) {
			t.Fatal("epoch")
		}
	}
	if !reg.Transition("GROUP-CALL", signaling.CallPhaseConnecting) {
		t.Fatal("connecting")
	}
	if got, ok := reg.PromoteRingingGroup(gpIncoming("GROUP-CALL", creator, 1)); !ok || got != generation {
		t.Fatal("promotion")
	}
	if reg.TakeRinging("GROUP-CALL") {
		t.Fatal("ringing consumed")
	}
	if tx, ok := gpTransactionOf(reg.GroupState("GROUP-CALL")); !ok || tx != 2 {
		t.Fatal("newer roster kept")
	}
	rx := NewUnboundedMailbox[GroupControl]()
	reg.SetGroupControlSender("GROUP-CALL", generation, gpIntp(4), rx)
	control, _ := rx.TryRecv()
	transition, ok := control.(GroupTransitionControl)
	if !ok || transition.Update.TransactionID != 2 || transition.Epoch.TransactionID != 3 {
		t.Fatalf("expected buffered group transition %#v", control)
	}
	if string(transition.Epoch.bytes()) != string(bytesRepeat(3, 32)) {
		t.Fatal("a duplicate transaction must preserve the first authenticated epoch")
	}
	if !reg.SendGroupEpochIfCurrent("GROUP-CALL", generation, 4, bytesRepeat(4, 32)) {
		t.Fatal("live epoch")
	}
	control, _ = rx.TryRecv()
	transition, ok = control.(GroupTransitionControl)
	if !ok || transition.Update.TransactionID != 2 || transition.Epoch.TransactionID != 4 {
		t.Fatalf("expected live group transition %#v", control)
	}
	if _, err := rx.TryRecv(); err == nil {
		t.Fatal("drained")
	}
}

func TestCallLinkAdmissionTransitionsWakesAndReleasesHeartbeat(t *testing.T) {
	reg := NewCallRegistry()
	generation := gpWaitingCallLink(t, reg)
	var heartbeat, stale atomic.Bool
	reg.SetWaitingRoomTask("GROUP-CALL", generation, func() { heartbeat.Store(true) })
	reg.SetWaitingRoomTask("GROUP-CALL", generation+1, func() { stale.Store(true) })
	if !stale.Load() {
		t.Fatal("a stale generation cannot retain a heartbeat")
	}
	localDevice := withDevice(lid("222222222222222"), 1)
	withoutLocal := registryGroupUpdate(1)
	withoutLocal.Participants = []signaling.GroupCallParticipant{gpConnected(lid("111111111111111"), withDevice(lid("111111111111111"), 1))}
	if reg.ApplyGroupUpdateIfCurrent(withoutLocal, generation) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	if phase, _ := reg.Phase("GROUP-CALL"); phase != signaling.CallPhaseWaitingRoom || heartbeat.Load() {
		t.Fatal("a roster that omits the local device cannot admit the call link")
	}
	if !reg.SetGroupInviteSelfDevice("GROUP-CALL", generation, signaling.NewGroupCallDevice(localDevice).WithCapability(1, []byte{1})) {
		t.Fatal("self device")
	}
	if phase, _ := reg.Phase("GROUP-CALL"); phase != signaling.CallPhaseWaitingRoom {
		t.Fatal("recording a local device absent from the roster must not admit it")
	}
	wrongDevice := registryGroupUpdate(2)
	wrongDevice.Participants = []signaling.GroupCallParticipant{gpConnected(nonAD(localDevice), withDevice(localDevice, 2))}
	if reg.ApplyGroupUpdateIfCurrent(wrongDevice, generation) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	if phase, _ := reg.Phase("GROUP-CALL"); phase != signaling.CallPhaseWaitingRoom {
		t.Fatal("a sibling device is not proof that this device was admitted")
	}
	listener, ok := reg.ListenGroupUpdate("GROUP-CALL", generation)
	if !ok {
		t.Fatal("live listener")
	}
	admitted := registryGroupUpdate(3)
	admitted.Participants = []signaling.GroupCallParticipant{gpConnected(nonAD(localDevice), localDevice)}
	if reg.ApplyGroupUpdateIfCurrent(admitted, generation) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	if phase, _ := reg.Phase("GROUP-CALL"); phase != signaling.CallPhaseConnecting {
		t.Fatal("admitted")
	}
	if !heartbeat.Load() {
		t.Fatal("admission releases the waiting-room heartbeat")
	}
	select {
	case <-listener:
	default:
		t.Fatal("admission wakes the media attachment waiter")
	}
}

func TestRelayOnlyOldRosterCannotAdmitAWaitingRoomDevice(t *testing.T) {
	reg := NewCallRegistry()
	generation := gpWaitingCallLink(t, reg)
	var heartbeat atomic.Bool
	reg.SetWaitingRoomTask("GROUP-CALL", generation, func() { heartbeat.Store(true) })
	if reg.ApplyGroupUpdateIfCurrent(registryGroupUpdate(15), generation) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	localDevice := withDevice(lid("222222222222222"), 1)
	if !reg.SetGroupInviteSelfDevice("GROUP-CALL", generation, signaling.NewGroupCallDevice(localDevice).WithCapability(1, []byte{1})) {
		t.Fatal("self device")
	}
	older := registryGroupUpdate(13)
	older.Relay = gpRelay(1)
	older.Participants = []signaling.GroupCallParticipant{gpConnected(nonAD(localDevice), localDevice)}
	if reg.ApplyGroupUpdateIfCurrent(older, generation) != signaling.GroupStateApplied {
		t.Fatal("relay adopted")
	}
	if phase, _ := reg.Phase("GROUP-CALL"); phase != signaling.CallPhaseWaitingRoom {
		t.Fatal("only the committed roster can authorize local admission")
	}
	if heartbeat.Load() {
		t.Fatal("stale roster cannot cancel heartbeat")
	}
	committed := reg.GroupStateIfCurrent("GROUP-CALL", generation).Snapshot()
	if committed.TransactionID != 15 || len(committed.Participants) != 0 || committed.Relay == nil {
		t.Fatalf("committed %+v", committed)
	}
}

func TestCallLinkAdmissionAcceptsTheLocalDeviceThroughItsPNAlias(t *testing.T) {
	reg := NewCallRegistry()
	generation := gpWaitingCallLink(t, reg)
	localLID := withDevice(lid("222222222222222"), 1)
	localPN := withDevice(pnJID("12025550123"), 1)
	if !reg.SetGroupInviteSelfDevice("GROUP-CALL", generation, signaling.NewGroupCallDevice(localLID)) {
		t.Fatal("self device")
	}
	admitted := registryGroupUpdate(1)
	participant := gpConnected(lid("222222222222222"), localPN)
	pn := pnJID("12025550123")
	participant.PN = &pn
	admitted.Participants = []signaling.GroupCallParticipant{participant}
	if reg.ApplyGroupUpdateIfCurrent(admitted, generation) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	if phase, _ := reg.Phase("GROUP-CALL"); phase != signaling.CallPhaseConnecting {
		t.Fatal("the accepted PN alias represents the exact local LID device")
	}
}

func TestRecordingTheLocalDeviceRechecksARetainedAdmissionRoster(t *testing.T) {
	reg := NewCallRegistry()
	generation := gpWaitingCallLink(t, reg)
	localDevice := withDevice(lid("222222222222222"), 1)
	update := registryGroupUpdate(1)
	update.Participants = []signaling.GroupCallParticipant{gpConnected(nonAD(localDevice), localDevice)}
	if reg.ApplyGroupUpdateIfCurrent(update, generation) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	if phase, _ := reg.Phase("GROUP-CALL"); phase != signaling.CallPhaseWaitingRoom {
		t.Fatal("the registry cannot trust membership before the local device is known")
	}
	if !reg.SetGroupInviteSelfDevice("GROUP-CALL", generation, signaling.NewGroupCallDevice(localDevice).WithCapability(1, []byte{1})) {
		t.Fatal("self device")
	}
	if phase, _ := reg.Phase("GROUP-CALL"); phase != signaling.CallPhaseConnecting {
		t.Fatal("recording the exact retained roster member completes admission")
	}
}

func TestMemoryStatsIncludeQueuedGroupPayloadAllocations(t *testing.T) {
	reg := NewCallRegistry()
	active := registrySession("GROUP-CALL")
	initial := registryGroupUpdate(1)
	active.Group = &initial
	generation := reg.Insert(active)
	videoTx, _ := NewVideoControlChannel()
	reg.SetVideoChannels("GROUP-CALL", generation, NewBoundedMailbox[MediaEvent](2), videoTx, func() {})
	groupRx := NewBoundedMailbox[GroupControl](2)
	reg.SetGroupControlSender("GROUP-CALL", generation, gpIntp(4), groupRx)
	if _, err := groupRx.TryRecv(); err != nil {
		t.Fatal("initial roster")
	}
	baseline := reg.MemoryStats().Bytes
	update := registryGroupUpdate(2)
	payload := uint64(groupCallUpdateHeapBytes(&update))
	if !reg.SendGroupUpdateIfCurrent("GROUP-CALL", generation, *update.Clone()) {
		t.Fatal("update queued")
	}
	if !reg.SendCallEventIfCurrent("GROUP-CALL", generation, GroupUpdatedEvent{Update: update.Clone()}) {
		t.Fatal("event queued")
	}
	if reg.MemoryStats().Bytes < baseline+2*payload {
		t.Fatal("both queued boxes must include their retained roster allocations")
	}
}

func TestGroupControlQueueRejectsPayloadsThatBreakItsTotalByteBudget(t *testing.T) {
	rx := NewBoundedMailbox[GroupControl](defaultCallEventQueueCapacity)
	queue := NewGroupControlQueue(rx)
	update := registryGroupUpdate(1)
	update.Participants = append(update.Participants, gpPaddedParticipant(bytesRepeat(7, maxGroupControlQueueBytes)))
	if queue.ForceSendPreservingEpoch(GroupUpdateControl{Update: &update}) {
		t.Fatal("oversized roster refused")
	}
	if !rx.IsEmpty() || queue.RetainedBytes() != 0 {
		t.Fatal("nothing retained")
	}
	if !queue.ForceSendPreservingEpoch(GroupRawEpochControl{Epoch: NewGroupRawEpoch(1, bytesRepeat(7, 32))}) {
		t.Fatal("rejecting an oversized roster must leave capacity for an epoch")
	}
}

func gpPaddedUpdate(t *testing.T, budget int) signaling.GroupCallUpdate {
	t.Helper()
	update := registryGroupUpdate(1)
	update.Participants = append(update.Participants, gpPaddedParticipant(nil))
	base := GroupUpdateControl{Update: &update}
	padding := budget - (sizeOfGroupControl + base.HeapBytes())
	if padding < 0 {
		t.Fatal("fixture leaves room for capability padding")
	}
	update.Participants[0].Devices[0].Capability = bytesRepeat(7, padding)
	return update
}

func TestGroupMediaAttachmentSplitsAnOversizedStartupTransition(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("GROUP-CALL"))
	update := gpPaddedUpdate(t, maxGroupControlQueueBytes/defaultCallEventQueueCapacity)
	rx := NewBoundedMailbox[GroupControl](defaultCallEventQueueCapacity)
	queue := NewGroupControlQueue(rx)
	if !queue.Accepts(GroupUpdateControl{Update: &update}) {
		t.Fatal("standalone fits")
	}
	if queue.Accepts(GroupTransitionControl{Update: &update, Epoch: NewGroupRawEpoch(1, bytesRepeat(1, 32))}) {
		t.Fatal("the epoch must be what tips the retained roster over one slot's budget")
	}
	if reg.ApplyGroupUpdateIfCurrent(update, generation) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	if !reg.SendGroupEpochIfCurrent("GROUP-CALL", generation, 1, bytesRepeat(1, 32)) {
		t.Fatal("epoch")
	}
	if !reg.SetGroupControlSender("GROUP-CALL", generation, gpIntp(4), rx) {
		t.Fatal("attachment must replay the already-configured roster and its epoch separately")
	}
	first, _ := rx.TryRecv()
	if u, ok := first.(GroupUpdateControl); !ok || u.Update.TransactionID != 1 {
		t.Fatalf("roster first %#v", first)
	}
	second, _ := rx.TryRecv()
	if e, ok := second.(GroupRawEpochControl); !ok || e.Epoch.TransactionID != 1 {
		t.Fatalf("epoch second %#v", second)
	}
	if _, err := rx.TryRecv(); err == nil {
		t.Fatal("drained")
	}
}

func TestFailedGroupMediaAttachmentRetainsThePendingEpoch(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("GROUP-CALL"))
	if reg.ApplyGroupUpdateIfCurrent(registryGroupUpdate(1), generation) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	if !reg.SendGroupEpochIfCurrent("GROUP-CALL", generation, 1, bytesRepeat(1, 32)) {
		t.Fatal("epoch")
	}
	closed := NewBoundedMailbox[GroupControl](2)
	closed.Close()
	if reg.SetGroupControlSender("GROUP-CALL", generation, gpIntp(4), closed) {
		t.Fatal("a closed driver mailbox must reject attachment")
	}
	if tx, ok := reg.PendingGroupEpochTransactionIfCurrent("GROUP-CALL", generation); !ok || tx != 1 {
		t.Fatal("a failed handoff must leave the epoch available for a later attachment")
	}
	retry := NewBoundedMailbox[GroupControl](2)
	if !reg.SetGroupControlSender("GROUP-CALL", generation, gpIntp(4), retry) {
		t.Fatal("retry")
	}
	control, _ := retry.TryRecv()
	if tr, ok := control.(GroupTransitionControl); !ok || tr.Update.TransactionID != 1 || tr.Epoch.TransactionID != 1 {
		t.Fatalf("transition %#v", control)
	}
}

func TestPartialSplitReplayRetainsThePendingEpoch(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("GROUP-CALL"))
	update := gpPaddedUpdate(t, maxGroupControlQueueBytes)
	rx := NewBoundedMailbox[GroupControl](1)
	queue := NewGroupControlQueue(rx)
	if !queue.Accepts(GroupUpdateControl{Update: &update}) || queue.Accepts(GroupTransitionControl{Update: &update, Epoch: NewGroupRawEpoch(1, bytesRepeat(1, 32))}) {
		t.Fatal("fixture boundary")
	}
	if reg.ApplyGroupUpdateIfCurrent(update, generation) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	if !reg.SendGroupEpochIfCurrent("GROUP-CALL", generation, 1, bytesRepeat(1, 32)) {
		t.Fatal("epoch")
	}
	if reg.SetGroupControlSender("GROUP-CALL", generation, gpIntp(4), rx) {
		t.Fatal("a one-slot mailbox cannot accept both halves of a split replay")
	}
	control, _ := rx.TryRecv()
	if u, ok := control.(GroupUpdateControl); !ok || u.Update.TransactionID != 1 {
		t.Fatalf("roster half %#v", control)
	}
	if tx, ok := reg.PendingGroupEpochTransactionIfCurrent("GROUP-CALL", generation); !ok || tx != 1 {
		t.Fatal("pending epoch retained")
	}
	retry := NewUnboundedMailbox[GroupControl]()
	if !reg.SetGroupControlSender("GROUP-CALL", generation, gpIntp(4), retry) {
		t.Fatal("retry")
	}
	control, _ = retry.TryRecv()
	if u, ok := control.(GroupUpdateControl); !ok || u.Update.TransactionID != 1 {
		t.Fatalf("retry roster %#v", control)
	}
	control, _ = retry.TryRecv()
	if e, ok := control.(GroupRawEpochControl); !ok || e.Epoch.TransactionID != 1 {
		t.Fatalf("retry epoch %#v", control)
	}
}

func TestOversizedGroupUpdateDoesNotConsumeTheRegistryTransaction(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("GROUP-CALL"))
	if reg.ApplyGroupUpdateIfCurrent(registryGroupUpdate(1), generation) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	rx := NewBoundedMailbox[GroupControl](defaultCallEventQueueCapacity)
	reg.SetGroupControlSender("GROUP-CALL", generation, gpIntp(4), rx)
	if _, err := rx.TryRecv(); err != nil {
		t.Fatal("initial roster")
	}
	oversized := registryGroupUpdate(2)
	oversized.Participants = append(oversized.Participants, gpPaddedParticipant(bytesRepeat(7, maxGroupControlQueueBytes)))
	if reg.ApplyGroupUpdateIfCurrent(oversized, generation) != signaling.GroupStateInvalidSnapshot {
		t.Fatal("a snapshot that cannot fit one driver slot must be rejected before commit")
	}
	if tx, ok := gpTransactionOf(reg.GroupStateIfCurrent("GROUP-CALL", generation)); !ok || tx != 1 {
		t.Fatal("transaction kept")
	}
	if !rx.IsEmpty() {
		t.Fatal("nothing delivered")
	}
	corrected := registryGroupUpdate(2)
	if reg.ApplyGroupUpdateIfCurrent(corrected, generation) != signaling.GroupStateApplied {
		t.Fatal("a corrected redelivery at the same transaction must remain admissible")
	}
	if !reg.SendGroupUpdateIfCurrent("GROUP-CALL", generation, corrected) {
		t.Fatal("delivered")
	}
	control, _ := rx.TryRecv()
	if u, ok := control.(GroupUpdateControl); !ok || u.Update.TransactionID != 2 {
		t.Fatalf("corrected %#v", control)
	}
}

func TestOversizedPreAttachmentGroupUpdateDoesNotConsumeTheTransaction(t *testing.T) {
	reg := NewCallRegistry()
	generation, _, ok := reg.InsertCallLinkChecked(registrySession("GROUP-CALL"))
	if !ok {
		t.Fatal("call-link registration without media")
	}
	if reg.ApplyGroupUpdateIfCurrent(registryGroupUpdate(1), generation) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	oversized := registryGroupUpdate(2)
	oversized.Participants = append(oversized.Participants, gpPaddedParticipant(bytesRepeat(7, maxGroupControlQueueBytes)))
	if reg.ApplyGroupUpdateIfCurrent(oversized, generation) != signaling.GroupStateInvalidSnapshot {
		t.Fatal("a pre-attachment generation must not retain a snapshot too large for its future queue")
	}
	if tx, ok := gpTransactionOf(reg.GroupStateIfCurrent("GROUP-CALL", generation)); !ok || tx != 1 {
		t.Fatal("transaction kept")
	}
	if reg.ApplyGroupUpdateIfCurrent(registryGroupUpdate(2), generation) != signaling.GroupStateApplied {
		t.Fatal("a corrected same-transaction redelivery must remain admissible")
	}
}

func TestBoundedGroupMailboxPreservesEpochAcrossRosterBursts(t *testing.T) {
	rx := NewBoundedMailbox[GroupControl](2)
	tx := NewGroupControlQueue(rx)
	u7 := registryGroupUpdate(7)
	if !tx.ForceSendPreservingEpoch(GroupUpdateControl{Update: &u7}) || !tx.ForceSendPreservingEpoch(GroupReactionControl{Emoji: "queued"}) {
		t.Fatal("queued")
	}
	t7 := registryGroupUpdate(7)
	if !tx.ForceSendPreservingEpoch(GroupTransitionControl{Update: &t7, Epoch: NewGroupRawEpoch(7, bytesRepeat(7, 32))}) {
		t.Fatal("transition")
	}
	for id := uint32(8); id <= 9; id++ {
		update := registryGroupUpdate(id)
		if !tx.ForceSendPreservingEpoch(GroupUpdateControl{Update: &update}) {
			t.Fatal("update")
		}
	}
	a, _ := rx.TryRecv()
	b, _ := rx.TryRecv()
	controls := []GroupControl{a, b}
	hasTransition, hasNewest := false, false
	for _, c := range controls {
		if tr, ok := c.(GroupTransitionControl); ok && tr.Update.TransactionID == 7 && tr.Epoch.TransactionID == 7 {
			hasTransition = true
		}
		if u, ok := c.(GroupUpdateControl); ok && u.Update.TransactionID == 9 {
			hasNewest = true
		}
	}
	if !hasTransition {
		t.Fatal("the epoch and the roster required to install it must remain indivisible")
	}
	if !hasNewest {
		t.Fatal("roster coalescing must retain the newest independent update")
	}
}

func TestBoundedGroupMailboxPreservesRosterWhenEverySlotHasAnEpoch(t *testing.T) {
	rx := NewBoundedMailbox[GroupControl](2)
	tx := NewGroupControlQueue(rx)
	for id := uint32(8); id <= 9; id++ {
		if !tx.ForceSendPreservingEpoch(GroupRawEpochControl{Epoch: NewGroupRawEpoch(id, bytesRepeat(byte(id), 32))}) {
			t.Fatal("epoch")
		}
	}
	u10 := registryGroupUpdate(10)
	if !tx.ForceSendPreservingEpoch(GroupUpdateControl{Update: &u10}) {
		t.Fatal("roster")
	}
	a, _ := rx.TryRecv()
	b, _ := rx.TryRecv()
	hasRoster := false
	var maxEpoch uint32
	hasEpoch := false
	for _, c := range []GroupControl{a, b} {
		switch v := c.(type) {
		case GroupUpdateControl:
			hasRoster = hasRoster || v.Update.TransactionID == 10
		case GroupTransitionControl:
			hasRoster = hasRoster || v.Update.TransactionID == 10
		}
		if id, ok := c.EpochTransactionID(); ok {
			hasEpoch = true
			maxEpoch = max(maxEpoch, id)
		}
	}
	if !hasRoster {
		t.Fatal("epoch preservation must not evict the newest authoritative roster")
	}
	if !hasEpoch || maxEpoch != 9 {
		t.Fatal("the newest queued epoch must remain resident with the roster")
	}
}

func TestGroupSenderAuthorizationIsBoundToCreatorAndActiveRoster(t *testing.T) {
	reg := NewCallRegistry()
	reg.Insert(registrySession("GROUP-CALL"))
	creator := lid("111111111111111")
	if !reg.GroupSenderAuthorized("GROUP-CALL", creator, withDevice(creator, 7)) {
		t.Fatal("the creator must be able to install the first call-link admission snapshot")
	}
	if _, ok := reg.CanonicalGroupParticipant("GROUP-CALL", creator, withDevice(creator, 7)); ok {
		t.Fatal("creator bootstrap must not authorize participant-scoped controls before a roster")
	}
	if reg.GroupSenderAuthorized("GROUP-CALL", creator, lid("333333333333333")) {
		t.Fatal("stranger")
	}
	participant := lid("333333333333333")
	device := withDevice(participant, 3)
	participantPN := pnJID("12025550113")
	update := registryGroupUpdate(1)
	rosterParticipant := gpConnected(participant, device)
	rosterParticipant.PN = &participantPN
	update.Participants = []signaling.GroupCallParticipant{gpConnected(update.CallCreator, withDevice(update.CallCreator, 1)), rosterParticipant}
	if reg.ApplyGroupUpdate(update) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	if !reg.GroupSenderAuthorized("GROUP-CALL", creator, device) || !reg.GroupSenderAuthorized("GROUP-CALL", creator, participant) {
		t.Fatal("roster member authorized")
	}
	if got, ok := reg.CanonicalGroupParticipant("GROUP-CALL", creator, participantPN); !ok || got != participant {
		t.Fatal("pn alias canonical")
	}
	if reg.GroupSenderAuthorized("GROUP-CALL", creator, withDevice(participant, 4)) ||
		reg.GroupSenderAuthorized("GROUP-CALL", creator, withDevice(lid("444444444444444"), 4)) ||
		reg.GroupSenderAuthorized("GROUP-CALL", lid("555555555555555"), device) ||
		reg.GroupSenderAuthorized("OTHER-CALL", creator, device) {
		t.Fatal("unauthorized senders")
	}
	departed := registryGroupUpdate(2)
	departedParticipant := signaling.NewGroupCallParticipant(participant, []signaling.GroupCallDevice{signaling.NewGroupCallDevice(device)})
	departedParticipant.PN = &participantPN
	departedParticipant.State = strp("disconnected")
	departed.Participants = []signaling.GroupCallParticipant{departedParticipant}
	if reg.ApplyGroupUpdate(departed) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	if reg.GroupSenderAuthorized("GROUP-CALL", creator, device) {
		t.Fatal("a retained but disconnected device must lose control authorization")
	}
	if reg.GroupSenderAuthorized("GROUP-CALL", creator, participantPN) {
		t.Fatal("a disconnected participant's PN alias must lose control authorization")
	}
	if !reg.GroupSenderAuthorized("GROUP-CALL", creator, withDevice(creator, 7)) {
		t.Fatal("the explicit creator bootstrap exception remains valid")
	}
	if _, ok := reg.CanonicalGroupParticipant("GROUP-CALL", creator, withDevice(creator, 7)); ok {
		t.Fatal("a departed creator must not regain participant-scoped control authorization")
	}
}

func TestInvalidRelayDoesNotConsumeTheRegistryTransaction(t *testing.T) {
	reg := NewCallRegistry()
	reg.Insert(registrySession("GROUP-CALL"))
	if reg.ApplyGroupUpdate(registryGroupUpdate(1)) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	invalid := registryGroupUpdate(2)
	relay := gpRelay(2)
	relay.Key = relay.Key[:0]
	invalid.Relay = relay
	if reg.ApplyGroupUpdate(invalid) != signaling.GroupStateInvalidSnapshot {
		t.Fatal("invalid relay")
	}
	if tx, ok := gpTransactionOf(reg.GroupState("GROUP-CALL")); !ok || tx != 1 {
		t.Fatal("transaction kept")
	}
	corrected := registryGroupUpdate(2)
	corrected.Relay = gpRelay(2)
	if reg.ApplyGroupUpdate(corrected) != signaling.GroupStateApplied {
		t.Fatal("the corrected resend with the same transaction must remain retryable")
	}
}

func TestGroupMediaAttachmentRejectsARetainedRelayTagMismatch(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("GROUP-CALL"))
	update := registryGroupUpdate(1)
	relay := gpRelay(1)
	relay.WarpMITagLen = u32p(6)
	update.Relay = relay
	if reg.ApplyGroupUpdate(update) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	if reg.SetGroupControlSender("GROUP-CALL", generation, gpIntp(4), NewBoundedMailbox[GroupControl](4)) {
		t.Fatal("a snapshot that overtook media attachment cannot be replayed into incompatible pipelines")
	}
}

func TestGroupControlsAndInviteDevicesRejectStaleGenerations(t *testing.T) {
	reg := NewCallRegistry()
	stale := reg.Insert(registrySession("GROUP-CALL"))
	current := reg.Insert(registrySession("GROUP-CALL"))
	if reg.ApplyGroupUpdate(registryGroupUpdate(1)) != signaling.GroupStateApplied {
		t.Fatal("applied")
	}
	participant := lid("111111111111111")
	if reg.SetRaisedHandIfCurrent("GROUP-CALL", stale, participant, true) || !reg.SetRaisedHandIfCurrent("GROUP-CALL", current, participant, true) {
		t.Fatal("raised hand generation guard")
	}
	if !reg.GroupStateIfCurrent("GROUP-CALL", current).IsHandRaised(participant) {
		t.Fatal("hand raised")
	}
	selfDevice := signaling.NewGroupCallDevice(withDevice(participant, 1)).WithCapability(1, []byte{1})
	peerDevice := signaling.NewGroupCallDevice(withDevice(lid("222222222222222"), 2)).WithCapability(1, []byte{2})
	if !reg.SetGroupInviteSelfDevice("GROUP-CALL", current, selfDevice) {
		t.Fatal("self device")
	}
	if reg.SetGroupInvitePeerDevice("GROUP-CALL", stale, peerDevice) {
		t.Fatal("stale peer device")
	}
	if _, ok := reg.GroupInviteFallbackRoster("GROUP-CALL", current); ok {
		t.Fatal("no roster without peer")
	}
	if !reg.SetGroupInvitePeerDevice("GROUP-CALL", current, peerDevice) {
		t.Fatal("peer device")
	}
	if roster, ok := reg.GroupInviteFallbackRoster("GROUP-CALL", current); !ok || len(roster) != 2 {
		t.Fatal("current invite roster")
	}
}
