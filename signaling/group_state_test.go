package signaling

import (
	"fmt"
	"reflect"
	"testing"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/stun"
)

func gsCreator() types.JID {
	return lidDevice("100001", 1)
}

func jidPtr(j types.JID) *types.JID { return &j }

func gsParticipant(user, state string, pid uint32) GroupCallParticipant {
	return GroupCallParticipant{
		JID:   lid(user),
		State: strPtr(state),
		Devices: []GroupCallDevice{{
			JID:      lidDevice(user, 1),
			Platform: strPtr("web"),
			PID:      u32Ptr(pid),
		}},
	}
}

func gsUpdate(transactionID uint32, users ...GroupCallParticipant) GroupCallUpdate {
	return GroupCallUpdate{
		CallID:         "CALL",
		CallCreator:    gsCreator(),
		TransactionID:  transactionID,
		Media:          "video",
		ConnectedLimit: 32,
		Joinable:       true,
		AVUpgradable:   true,
		Participants:   users,
	}
}

func gsWaitingRoom(transactionID *uint32) WaitingRoom {
	return WaitingRoom{
		CallID:        "CALL",
		CallCreator:   gsCreator(),
		LinkToken:     "TEST-CALL-LINK",
		Media:         CallLinkAudio,
		Enabled:       true,
		TransactionID: transactionID,
	}
}

func relayTx(transactionID uint32) *GroupCallRelay {
	return &GroupCallRelay{
		TransactionID:   u32Ptr(transactionID),
		SelfPID:         u32Ptr(1),
		UUID:            "RELAY-UUID",
		ParticipantUUID: "PARTICIPANT-UUID",
		WarpMITagLen:    u32Ptr(16),
		Endpoints:       []GroupCallRelayEndpoint{},
	}
}

func withoutPID(p GroupCallParticipant) GroupCallParticipant {
	p.Devices = append([]GroupCallDevice(nil), p.Devices...)
	for i := range p.Devices {
		p.Devices[i].PID = nil
	}
	return p
}

func startedShare(id uint32) ScreenShare {
	return ScreenShare{State: ScreenShareStarted, Version: 2, ScreenShareID: u32Ptr(id)}
}

func expectApply(t *testing.T, got, want GroupStateApply, msg string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v want %v", msg, got, want)
	}
}

func devicePID(t *testing.T, s *GroupCallState, participant, device int) *uint32 {
	t.Helper()
	snap := s.Snapshot()
	if snap == nil {
		t.Fatal("no snapshot")
	}
	return snap.Participants[participant].Devices[device].PID
}

func assertPID(t *testing.T, got *uint32, want *uint32, msg string) {
	t.Helper()
	if (got == nil) != (want == nil) || (got != nil && *got != *want) {
		t.Fatalf("%s: pid = %v want %v", msg, optFmt(got), optFmt(want))
	}
}

func TestSnapshotsAreTransactionOrderedAndClearDepartedControls(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	alice := lid("200002")
	expectApply(t, s.ApplyUpdate(gsUpdate(3, gsParticipant("100001", "connected", 1), gsParticipant("200002", "connected", 2))), GroupStateApplied, "initial")
	s.SetRaisedHand(alice, true)
	s.SetScreenShare(alice, startedShare(7))

	expectApply(t, s.ApplyUpdate(gsUpdate(3, gsParticipant("100001", "connected", 1))), GroupStateStale, "same transaction")
	if !s.IsHandRaised(alice) {
		t.Fatal("stale update cleared hand")
	}
	expectApply(t, s.ApplyUpdate(gsUpdate(4, gsParticipant("100001", "connected", 1))), GroupStateApplied, "newer")
	if len(s.RaisedHands()) != 0 || len(s.ScreenShares()) != 0 {
		t.Fatal("departed controls kept")
	}
}

func TestAudioDowngradeClearsScreenShareState(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	alice := lid("200002")
	expectApply(t, s.ApplyUpdate(gsUpdate(1, gsParticipant("100001", "connected", 1), gsParticipant("200002", "connected", 2))), GroupStateApplied, "initial")
	s.SetScreenShare(alice, startedShare(7))
	audio := gsUpdate(2, gsParticipant("100001", "connected", 1), gsParticipant("200002", "connected", 2))
	audio.Media = "audio"
	expectApply(t, s.ApplyUpdate(audio), GroupStateApplied, "audio")
	if len(s.ScreenShares()) != 0 {
		t.Fatal("audio snapshots cannot retain a call-wide screen-share claim")
	}
}

func TestRosterOnlyUpdatesRetainTheLastUsableRelay(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	held := &GroupCallRelay{
		TransactionID:   u32Ptr(1),
		SelfPID:         u32Ptr(7),
		UUID:            "RELAY-UUID",
		ParticipantUUID: "PARTICIPANT-UUID",
		WarpMITagLen:    u32Ptr(16),
		Endpoints:       []GroupCallRelayEndpoint{},
	}
	admitted := gsUpdate(1, gsParticipant("100001", "connected", 1))
	admitted.Relay = held
	expectApply(t, s.ApplyUpdate(admitted), GroupStateApplied, "admitted")
	expectApply(t, s.ApplyUpdate(gsUpdate(2, gsParticipant("100001", "connected", 1))), GroupStateApplied, "roster only")
	if !reflect.DeepEqual(s.Snapshot().Relay, held) {
		t.Fatal("an omitted relay is a roster-only update, not allocation revocation")
	}
}

func TestRelayTransactionIsIndependentOfTheRosterTransaction(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	snap := gsUpdate(13, gsParticipant("100001", "connected", 1))
	snap.Relay = relayTx(1)
	expectApply(t, s.ApplyUpdate(snap), GroupStateApplied, "snapshot")
	if got := s.Snapshot().Relay.TransactionID; got == nil || *got != 1 {
		t.Fatalf("relay transaction = %v", optFmt(got))
	}
}

func TestALateRelayOnAnOlderTransactionIsAdoptedWithoutRegressingTheRoster(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	expectApply(t, s.ApplyUpdate(gsUpdate(15, gsParticipant("100001", "connected", 1), gsParticipant("200002", "connected", 2))), GroupStateApplied, "newer")
	older := gsUpdate(13, gsParticipant("100001", "connected", 1))
	older.Relay = relayTx(1)
	expectApply(t, s.ApplyUpdate(older), GroupStateApplied, "older with relay")
	snap := s.Snapshot()
	if snap.TransactionID != 15 || len(snap.Participants) != 2 || snap.Relay == nil {
		t.Fatalf("snapshot = %+v", snap)
	}
	stale := gsUpdate(14, gsParticipant("100001", "connected", 1))
	stale.Relay = relayTx(0)
	expectApply(t, s.ApplyUpdate(stale), GroupStateStale, "an older relay never replaces one already held")
}

func TestNewerRelayAllocationDoesNotDependOnRosterFreshness(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	initial := gsUpdate(15, gsParticipant("100001", "connected", 0))
	initial.Relay = relayTx(1)
	expectApply(t, s.ApplyUpdate(initial), GroupStateApplied, "initial")
	olderRoster := gsUpdate(13, gsParticipant("100001", "invited", 0))
	olderRoster.Relay = relayTx(2)
	expectApply(t, s.ApplyUpdate(olderRoster), GroupStateApplied, "older roster")
	current := s.Snapshot()
	if current.TransactionID != 15 || !reflect.DeepEqual(current.Participants, initial.Participants) || !reflect.DeepEqual(current.Relay, relayTx(2)) {
		t.Fatalf("current = %+v", current)
	}
	newerRoster := gsUpdate(16, initial.Participants...)
	newerRoster.Relay = relayTx(1)
	expectApply(t, s.ApplyUpdate(newerRoster), GroupStateApplied, "newer roster")
	current = s.Snapshot()
	if current.TransactionID != 16 || !reflect.DeepEqual(current.Relay, relayTx(2)) {
		t.Fatal("roster progress cannot roll relay allocation backwards")
	}
}

func TestLateRelayCannotBypassAnEstablishedGroupIdentity(t *testing.T) {
	for _, transactionID := range []uint32{13, 15, 16} {
		s := NewGroupCallState("CALL", gsCreator())
		current := gsUpdate(15, gsParticipant("100001", "connected", 0))
		current.GroupJID = jidPtr(groupJID("100001-200002"))
		expectApply(t, s.ApplyUpdate(current), GroupStateApplied, "current")
		conflicting := gsUpdate(transactionID, current.Participants...)
		conflicting.GroupJID = jidPtr(groupJID("300003-400004"))
		conflicting.Relay = relayTx(1)
		expectApply(t, s.ApplyUpdate(conflicting), GroupStateIdentityMismatch, "conflicting")
		if !reflect.DeepEqual(*s.Snapshot(), current) {
			t.Fatal("rejection is mutation-free")
		}
		matching := gsUpdate(transactionID, current.Participants...)
		matching.Relay = relayTx(1)
		expectApply(t, s.ApplyUpdate(matching), GroupStateApplied, "matching")
		committed := s.Snapshot()
		wantTx := transactionID
		if wantTx < 15 {
			wantTx = 15
		}
		if committed.TransactionID != wantTx || !jidPtrEqual(committed.GroupJID, current.GroupJID) ||
			!reflect.DeepEqual(committed.Participants, current.Participants) || !reflect.DeepEqual(committed.Relay, relayTx(1)) {
			t.Fatalf("committed = %+v", committed)
		}
	}
}

func TestRestoredPIDCollisionsDoNotConsumeTransactionsOrControls(t *testing.T) {
	for _, pid := range []uint32{0, 1} {
		s := NewGroupCallState("CALL", gsCreator())
		current := gsUpdate(1, gsParticipant("100001", "connected", pid))
		expectApply(t, s.ApplyUpdate(current), GroupStateApplied, "current")
		hand := current.Participants[0].JID
		s.SetRaisedHand(hand, true)
		share := startedShare(7)
		s.SetScreenShare(hand, share)
		collision := gsUpdate(2, withoutPID(gsParticipant("100001", "connected", pid)), gsParticipant("200002", "connected", pid))
		collision.Media = "audio"
		collision.Relay = relayTx(9)
		expectApply(t, s.ApplyUpdate(collision), GroupStateInvalidSnapshot, "collision")
		if !reflect.DeepEqual(*s.Snapshot(), current) {
			t.Fatal("snapshot mutated")
		}
		if !s.IsHandRaised(hand) {
			t.Fatal("hand lost")
		}
		if got, ok := s.ScreenShareOf(hand); !ok || !reflect.DeepEqual(got, share) {
			t.Fatal("share lost")
		}
		if collision.Participants[0].Devices[0].PID != nil {
			t.Fatal("caller's update was mutated")
		}
		corrected := gsUpdate(2, withoutPID(gsParticipant("100001", "connected", pid)), gsParticipant("200002", "connected", pid+2))
		expectApply(t, s.ApplyUpdate(corrected), GroupStateApplied, "corrected")
		assertPID(t, devicePID(t, s, 0, 0), u32Ptr(pid), "restored")
		if err := ValidateGroupSnapshotForMedia(s.Snapshot()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPIDRestorationUsesOnlyExplicitPNLIDDeviceMapping(t *testing.T) {
	lidJID := lid("200002")
	pnJID := pn("15550002002")
	for _, pair := range [][2]types.JID{{lidJID, pnJID}, {pnJID, lidJID}} {
		oldIdentity, newIdentity := pair[0], pair[1]
		s := NewGroupCallState("CALL", gsCreator())
		old := gsParticipant("200002", "connected", 0)
		old.PN = jidPtr(pnJID)
		old.Devices[0].JID = withDevice(oldIdentity, 1)
		expectApply(t, s.ApplyUpdate(gsUpdate(1, old)), GroupStateApplied, "old")
		next := withoutPID(gsParticipant("200002", "connected", 0))
		next.PN = jidPtr(pnJID)
		next.Devices[0].JID = withDevice(newIdentity, 1)
		expectApply(t, s.ApplyUpdate(gsUpdate(2, next)), GroupStateApplied, "new")
		assertPID(t, devicePID(t, s, 0, 0), u32Ptr(0), "alias restore")
		assertJID(t, s.Snapshot().Participants[0].Devices[0].JID, next.Devices[0].JID)

		sibling := next
		sibling.Devices = []GroupCallDevice{next.Devices[0]}
		sibling.Devices[0].JID = withDevice(newIdentity, 2)
		expectApply(t, s.ApplyUpdate(gsUpdate(3, sibling)), GroupStateApplied, "sibling")
		assertPID(t, devicePID(t, s, 0, 0), nil, "a sibling device cannot inherit the other device's PID")
	}
	s := NewGroupCallState("CALL", gsCreator())
	expectApply(t, s.ApplyUpdate(gsUpdate(1, gsParticipant("200002", "connected", 0))), GroupStateApplied, "initial")
	unrelated := withoutPID(gsParticipant("200002", "connected", 0))
	unrelated.JID = types.JID{User: "200002", Server: types.DefaultUserServer}
	unrelated.Devices[0].JID = withDevice(unrelated.JID, 1)
	expectApply(t, s.ApplyUpdate(gsUpdate(2, unrelated)), GroupStateApplied, "unrelated")
	assertPID(t, devicePID(t, s, 0, 0), nil, "equal user text in different namespaces is not an identity mapping")
}

func withDevice(j types.JID, device uint16) types.JID {
	j.Device = device
	return j
}

func TestPIDRestorationPrefersExplicitNamespacePIDsOverAliases(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		owner := gsParticipant("100001", "connected", 0)
		owner.PN = jidPtr(pn("200002"))
		lidDev := owner.Devices[0].JID
		pnDevice := owner.Devices[0]
		pnDevice.JID = withDevice(pn("200002"), lidDev.Device)
		pnDevice.PID = u32Ptr(1)
		pnJID := pnDevice.JID
		owner.Devices = append(owner.Devices, pnDevice)
		if reverse {
			owner.Devices[0], owner.Devices[1] = owner.Devices[1], owner.Devices[0]
		}
		s := NewGroupCallState("CALL", gsCreator())
		expectApply(t, s.ApplyUpdate(gsUpdate(1, owner)), GroupStateApplied, "initial")
		expectApply(t, s.ApplyUpdate(gsUpdate(2, withoutPID(owner))), GroupStateApplied, "pidless")
		for _, device := range s.Snapshot().Participants[0].Devices {
			switch {
			case jidEqual(device.JID, lidDev):
				assertPID(t, device.PID, u32Ptr(0), "lid device")
			case jidEqual(device.JID, pnJID):
				assertPID(t, device.PID, u32Ptr(1), "pn device")
			default:
				t.Fatalf("unexpected device %+v", device.JID)
			}
		}
	}
}

func TestPIDZeroIsAValidParticipantID(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	expectApply(t, s.ApplyUpdate(gsUpdate(1, gsParticipant("100001", "connected", 0), gsParticipant("200002", "connected", 1))), GroupStateApplied, "the call creator is pid 0 on live calls")
	expectApply(t, s.ApplyUpdate(gsUpdate(2, gsParticipant("100001", "connected", 0), gsParticipant("200002", "connected", 0))), GroupStateInvalidSnapshot, "pids stay unique")
}

func TestRosterUpdatesWithoutPIDsKeepTheKnownPIDs(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	expectApply(t, s.ApplyUpdate(gsUpdate(1, gsParticipant("100001", "connected", 0), gsParticipant("200002", "connected", 1))), GroupStateApplied, "initial")
	expectApply(t, s.ApplyUpdate(gsUpdate(2,
		withoutPID(gsParticipant("100001", "connected", 0)),
		withoutPID(gsParticipant("200002", "connected", 1)),
		withoutPID(gsParticipant("300003", "invited", 9)),
	)), GroupStateApplied, "pidless")
	assertPID(t, devicePID(t, s, 0, 0), u32Ptr(0), "first")
	assertPID(t, devicePID(t, s, 1, 0), u32Ptr(1), "second")
	assertPID(t, devicePID(t, s, 2, 0), nil, "a device never seen with a pid stays pid-less")
}

func TestRosterOnlyUpdatesRetainGroupIdentityAndRejectRetagging(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	group := groupJID("1234567890-1111111111")
	admitted := gsUpdate(1, gsParticipant("100001", "connected", 1))
	admitted.GroupJID = jidPtr(group)
	expectApply(t, s.ApplyUpdate(admitted), GroupStateApplied, "admitted")
	expectApply(t, s.ApplyUpdate(gsUpdate(2, gsParticipant("100001", "connected", 1))), GroupStateApplied, "roster only")
	if !jidPtrEqual(s.Snapshot().GroupJID, &group) {
		t.Fatal("an omitted group_jid is a roster-only update, not an identity change")
	}
	conflicting := gsUpdate(3, gsParticipant("100001", "connected", 1))
	conflicting.GroupJID = jidPtr(groupJID("9876543210-2222222222"))
	expectApply(t, s.ApplyUpdate(conflicting), GroupStateIdentityMismatch, "conflicting")
	if s.Snapshot().TransactionID != 2 || !jidPtrEqual(s.Snapshot().GroupJID, &group) {
		t.Fatal("a conflicting group_jid must not consume the transaction or retag the call")
	}
}

func TestInvalidIdentityDuplicatePIDDeviceAndOversizedLimitAreRejected(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	wrong := gsUpdate(1, gsParticipant("100001", "connected", 1))
	wrong.CallID = "OTHER"
	expectApply(t, s.ApplyUpdate(wrong), GroupStateIdentityMismatch, "wrong call")

	expectApply(t, s.ApplyUpdate(gsUpdate(1, gsParticipant("100001", "connected", 1), gsParticipant("200002", "connected", 1))), GroupStateInvalidSnapshot, "duplicate pid")

	second := gsParticipant("200002", "connected", 2)
	second.Devices[0].JID = lidDevice("100001", 1)
	expectApply(t, s.ApplyUpdate(gsUpdate(1, gsParticipant("100001", "connected", 1), second)), GroupStateInvalidSnapshot, "one device identity cannot belong to two roster participants")

	sharedAlias := pn("12025550111")
	first := gsParticipant("100001", "connected", 1)
	first.PN = jidPtr(sharedAlias)
	second = gsParticipant("200002", "connected", 2)
	second.PN = jidPtr(sharedAlias)
	expectApply(t, s.ApplyUpdate(gsUpdate(1, first, second)), GroupStateInvalidSnapshot, "one PN alias cannot resolve to two canonical participants")

	canonicalPN := pn("12025550112")
	aliased := gsParticipant("100001", "connected", 1)
	aliased.PN = jidPtr(canonicalPN)
	canonical := gsParticipant("200002", "connected", 2)
	canonical.JID = canonicalPN
	expectApply(t, s.ApplyUpdate(gsUpdate(1, aliased, canonical)), GroupStateInvalidSnapshot, "a PN alias cannot collide with another participant's canonical identity")

	oversized := gsUpdate(1)
	oversized.ConnectedLimit = 33
	expectApply(t, s.ApplyUpdate(oversized), GroupStateInvalidSnapshot, "oversized")

	overLimit := gsUpdate(1, gsParticipant("100001", "connected", 1), gsParticipant("200002", "connected", 2))
	overLimit.ConnectedLimit = 1
	expectApply(t, s.ApplyUpdate(overLimit), GroupStateInvalidSnapshot, "the authoritative roster cannot already exceed its declared connected limit")

	fanout := gsParticipant("100001", "connected", 1)
	fanout.Devices = nil
	for index := 1; index <= GroupCallMaxParticipants+1; index++ {
		fanout.Devices = append(fanout.Devices, GroupCallDevice{
			JID:      lidDevice(fmt.Sprintf("200%03d", index), 1),
			Platform: strPtr("web"),
			PID:      u32Ptr(uint32(index)),
		})
	}
	expectApply(t, s.ApplyUpdate(gsUpdate(1, fanout)), GroupStateInvalidSnapshot, "one connected user cannot expand the active media registry past the call limit")
}

func partialUpdate(transactionID, limit uint32, users ...GroupCallParticipant) GroupCallUpdate {
	u := gsUpdate(transactionID, users...)
	u.ConnectedLimit = limit
	return u
}

func TestAPartialOfferAckIsAdmittedAsTheFirstSnapshot(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	expectApply(t, s.ApplyUpdate(partialUpdate(0, 0, gsParticipant("100001", "connected", 1))), GroupStateInvalidSnapshot, "an ordered roster must state both update-plane integers")
	if s.Snapshot() != nil {
		t.Fatal("snapshot committed")
	}
	expectApply(t, s.ApplyInitialOfferAck(partialUpdate(0, 0, gsParticipant("100001", "connected", 1))), GroupStateApplied, "ack")
	snap := s.Snapshot()
	if snap.TransactionID != 0 || snap.ConnectedLimit != 0 || len(snap.Participants) != 1 {
		t.Fatalf("snapshot = %+v", snap)
	}
	expectApply(t, s.ApplyUpdate(gsUpdate(1, gsParticipant("100001", "connected", 1))), GroupStateApplied, "first ordered")
	if s.Snapshot().TransactionID != 1 {
		t.Fatal("not advanced")
	}
}

func TestOnlyTheFirstSnapshotMayBeThePartialOfferAck(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	expectApply(t, s.ApplyInitialOfferAck(gsUpdate(5)), GroupStateApplied, "first")
	partial := partialUpdate(6, 0, gsParticipant("100001", "connected", 1))
	expectApply(t, s.ApplyInitialOfferAck(partial), GroupStateStale, "a late partial ack is superseded by the roster already ordered")
	expectApply(t, s.ApplyUpdate(partial), GroupStateInvalidSnapshot, "the ordinary path still refuses it as malformed")
	if s.Snapshot().TransactionID != 5 {
		t.Fatal("neither refusal consumed a transaction or replaced the roster")
	}
}

func TestAPartialAckOvertakenByAnOrderedRosterIsStaleAndChangesNothing(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	ordered := gsUpdate(3, gsParticipant("100001", "connected", 1), gsParticipant("200002", "connected", 2))
	ordered.Relay = relayTx(11)
	ordered.GroupJID = jidPtr(groupJID("100001-200002"))
	expectApply(t, s.ApplyUpdate(ordered), GroupStateApplied, "ordered")

	expectApply(t, s.ApplyInitialOfferAck(partialUpdate(0, 0, gsParticipant("100001", "connected", 1))), GroupStateStale, "late ack")
	held := s.Snapshot()
	if held.TransactionID != 3 || len(held.Participants) != 2 || held.Relay == nil || *held.Relay.TransactionID != 11 {
		t.Fatalf("held = %+v", held)
	}

	foreign := partialUpdate(0, 0)
	foreign.CallCreator = lid("999999")
	expectApply(t, s.ApplyInitialOfferAck(foreign), GroupStateIdentityMismatch, "foreign creator")

	foreignGroup := partialUpdate(0, 0, gsParticipant("100001", "connected", 1))
	foreignGroup.GroupJID = jidPtr(groupJID("5555555555-6666666666"))
	expectApply(t, s.ApplyInitialOfferAck(foreignGroup), GroupStateIdentityMismatch, "foreign group")

	sameGroup := partialUpdate(0, 0, gsParticipant("100001", "connected", 1))
	sameGroup.GroupJID = jidPtr(groupJID("100001-200002"))
	expectApply(t, s.ApplyInitialOfferAck(sameGroup), GroupStateStale, "same group")
	expectApply(t, s.ApplyInitialOfferAck(partialUpdate(0, 0, gsParticipant("100001", "connected", 1))), GroupStateStale, "no group")
}

func TestAPartialOfferAckStillAnswersToEveryOtherRosterRule(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	unknownMedia := partialUpdate(0, 0)
	unknownMedia.Media = "text"
	expectApply(t, s.ApplyInitialOfferAck(unknownMedia), GroupStateInvalidSnapshot, "unknown media")
	overLimit := partialUpdate(0, 1, gsParticipant("100001", "connected", 1), gsParticipant("200002", "connected", 2))
	expectApply(t, s.ApplyInitialOfferAck(overLimit), GroupStateInvalidSnapshot, "a limit the ack does declare still bounds the roster it names")
	oversized := partialUpdate(0, GroupCallMaxParticipants+1)
	expectApply(t, s.ApplyInitialOfferAck(oversized), GroupStateInvalidSnapshot, "oversized")
	foreign := partialUpdate(0, 0)
	foreign.CallCreator = lid("999999")
	expectApply(t, s.ApplyInitialOfferAck(foreign), GroupStateIdentityMismatch, "foreign")
	if s.Snapshot() != nil {
		t.Fatal("nothing partial was committed")
	}
}

func TestAnAdmittedPartialAckParksItsRekeyRequest(t *testing.T) {
	requesting := func() GroupCallUpdate {
		ack := partialUpdate(0, 0, gsParticipant("100001", "connected", 1))
		ack.RekeyRequested = true
		return ack
	}
	s := NewGroupCallState("CALL", gsCreator())
	expectApply(t, s.ApplyInitialOfferAck(requesting()), GroupStateApplied, "ack")
	if !s.TakeOwedRekey() {
		t.Fatal("the admitted ack's request is parked and available")
	}
	if s.TakeOwedRekey() {
		t.Fatal("and taken exactly once")
	}

	s = NewGroupCallState("CALL", gsCreator())
	rejected := requesting()
	rejected.Media = "text"
	expectApply(t, s.ApplyInitialOfferAck(rejected), GroupStateInvalidSnapshot, "rejected")
	if s.TakeOwedRekey() {
		t.Fatal("an unadmitted ack cannot owe a key")
	}

	s = NewGroupCallState("CALL", gsCreator())
	expectApply(t, s.ApplyInitialOfferAck(partialUpdate(0, 0)), GroupStateApplied, "quiet")
	if s.TakeOwedRekey() {
		t.Fatal("nothing was requested")
	}

	s = NewGroupCallState("CALL", gsCreator())
	expectApply(t, s.ApplyInitialOfferAck(requesting()), GroupStateApplied, "ack")
	expectApply(t, s.ApplyUpdate(gsUpdate(1, gsParticipant("100001", "connected", 1))), GroupStateApplied, "the first ordered roster commits")
	if !s.TakeOwedRekey() {
		t.Fatal("committing the answering roster leaves its own request for the caller to take")
	}
}

func TestAParticipantErrorRidesWithTheSnapshotItArrivedOn(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	roster := gsUpdate(1, gsParticipant("100001", "connected", 1))
	roster.Participants[0].Error = u32Ptr(487)
	expectApply(t, s.ApplyUpdate(roster), GroupStateApplied, "roster")
	snap := s.Snapshot()
	if snap.TransactionID != 1 || snap.Participants[0].Error == nil || *snap.Participants[0].Error != 487 {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestRosterDevicesMustBelongToTheirEnclosingParticipant(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	mismatched := gsParticipant("100001", "connected", 1)
	mismatched.Devices[0].JID = lidDevice("200002", 1)
	expectApply(t, s.ApplyUpdate(gsUpdate(1, mismatched)), GroupStateInvalidSnapshot, "a device cannot be attributed to an unrelated canonical participant")
	aliased := gsParticipant("100001", "connected", 1)
	alias := pn("12025550113")
	aliased.PN = jidPtr(alias)
	aliased.Devices[0].JID = withDevice(alias, 2)
	expectApply(t, s.ApplyUpdate(gsUpdate(1, aliased)), GroupStateApplied, "a device matching the participant's explicit PN alias remains valid")
}

func TestRouteCollisionsDoNotConsumeTheRosterTransaction(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	first, second := "37774", "53838"
	firstID := stun.FormatE2ESRTPParticipantID(jidString(lidDevice(first, 1)))
	secondID := stun.FormatE2ESRTPParticipantID(jidString(lidDevice(second, 1)))
	if stun.DeriveWasmParticipantSSRC("CALL", firstID, 0) != stun.DeriveWasmParticipantSSRC("CALL", secondID, 0) {
		t.Fatal("fixture must collide in the audio route")
	}
	expectApply(t, s.ApplyUpdate(gsUpdate(1, gsParticipant(first, "connected", 1), gsParticipant(second, "connected", 2))), GroupStateInvalidSnapshot, "collision")
	expectApply(t, s.ApplyUpdate(gsUpdate(1, gsParticipant(first, "connected", 1))), GroupStateApplied, "a corrected redelivery must retain the rejected transaction ID")
}

func TestStoppedScreenShareAndLoweredHandRemoveState(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	alice := lidDevice("200002", 3)
	s.SetRaisedHand(alice, true)
	s.SetScreenShare(alice, startedShare(9))
	if len(s.RaisedHands()) != 1 || len(s.ScreenShares()) != 1 {
		t.Fatal("controls not stored")
	}
	if !s.IsHandRaised(lid("200002")) {
		t.Fatal("hand not keyed by user")
	}
	s.SetRaisedHand(alice, false)
	s.SetScreenShare(alice, ScreenShare{State: ScreenShareStopped, Version: 2})
	if len(s.RaisedHands()) != 0 || len(s.ScreenShares()) != 0 {
		t.Fatal("controls not removed")
	}
}

func TestWaitingRoomIdentityAndTransactionOrderAreEnforced(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	expectApply(t, s.ApplyWaitingRoom(gsWaitingRoom(u32Ptr(4))), GroupStateApplied, "4")
	expectApply(t, s.ApplyWaitingRoom(gsWaitingRoom(u32Ptr(3))), GroupStateStale, "3")
	expectApply(t, s.ApplyWaitingRoom(gsWaitingRoom(nil)), GroupStateApplied, "transaction-less service updates always apply")
	expectApply(t, s.ApplyWaitingRoom(gsWaitingRoom(u32Ptr(3))), GroupStateStale, "transaction-less updates must not erase the numbered watermark")

	wrongCall := gsWaitingRoom(u32Ptr(5))
	wrongCall.CallID = "OTHER"
	expectApply(t, s.ApplyWaitingRoom(wrongCall), GroupStateIdentityMismatch, "call")
	wrongCreator := gsWaitingRoom(u32Ptr(5))
	wrongCreator.CallCreator = lid("999999")
	expectApply(t, s.ApplyWaitingRoom(wrongCreator), GroupStateIdentityMismatch, "creator")
	wrongLink := gsWaitingRoom(u32Ptr(5))
	wrongLink.LinkToken = "OTHER-CALL-LINK"
	expectApply(t, s.ApplyWaitingRoom(wrongLink), GroupStateIdentityMismatch, "link")
	wrongMedia := gsWaitingRoom(u32Ptr(5))
	wrongMedia.Media = CallLinkVideo
	expectApply(t, s.ApplyWaitingRoom(wrongMedia), GroupStateIdentityMismatch, "media")
	expectApply(t, s.ApplyWaitingRoom(gsWaitingRoom(u32Ptr(5))), GroupStateApplied, "conflicting link identities must not consume the transaction watermark")

	if !s.SetWaitingRoomEnabled(false) || s.WaitingRoom().Enabled {
		t.Fatal("enable toggle")
	}
	if NewGroupCallState("CALL", gsCreator()).SetWaitingRoomEnabled(true) {
		t.Fatal("toggle without a room")
	}
}

func TestPNAliasControlsAreCanonicalizedToTheCurrentRosterJID(t *testing.T) {
	s := NewGroupCallState("CALL", gsCreator())
	alice := gsParticipant("200002", "connected", 2)
	aliceJID := alice.JID
	alicePN := pn("12025550111")
	alice.PN = jidPtr(alicePN)
	initialAlice := alice
	initialAlice.Devices = append([]GroupCallDevice(nil), alice.Devices...)
	initialAlice.JID = alicePN
	initialAlice.PN = nil
	initialAlice.Devices[0].JID = withDevice(alicePN, 2)
	expectApply(t, s.ApplyUpdate(gsUpdate(1, gsParticipant("100001", "connected", 1), initialAlice)), GroupStateApplied, "initial")
	s.SetRaisedHand(alicePN, true)
	s.SetScreenShare(alicePN, startedShare(7))
	expectApply(t, s.ApplyUpdate(gsUpdate(2, gsParticipant("100001", "connected", 1), alice)), GroupStateApplied, "aliased")
	if !s.IsHandRaised(aliceJID) || s.IsHandRaised(alicePN) {
		t.Fatal("hand not canonicalized")
	}
	if _, ok := s.ScreenShareOf(aliceJID); !ok {
		t.Fatal("share not canonicalized")
	}
	if _, ok := s.ScreenShareOf(alicePN); ok {
		t.Fatal("share kept under alias")
	}
}

func TestGroupDeviceIsLocal(t *testing.T) {
	participant := gsParticipant("100001", "connected", 1)
	participant.PN = jidPtr(pn("15550001001"))
	local := lidDevice("100001", 1)
	if !GroupDeviceIsLocal(&participant, &participant.Devices[0], local) {
		t.Fatal("own device not local")
	}
	pnDevice := GroupCallDevice{JID: withDevice(pn("15550001001"), 1)}
	if !GroupDeviceIsLocal(&participant, &pnDevice, local) {
		t.Fatal("PN alias of the local account is still local")
	}
	if GroupDeviceIsLocal(&participant, &participant.Devices[0], lidDevice("100001", 2)) {
		t.Fatal("different device id is not local")
	}
	other := gsParticipant("200002", "connected", 2)
	if GroupDeviceIsLocal(&other, &other.Devices[0], lidDevice("200003", 1)) {
		t.Fatal("other account is not local")
	}
}

func TestValidateGroupRelayUpdate(t *testing.T) {
	port := func(p uint16) *uint16 { return &p }
	base := func() GroupCallUpdate {
		u := gsUpdate(1)
		u.Relay = &GroupCallRelay{
			Key:    []byte{1},
			Tokens: [][]byte{{9}},
			Endpoints: []GroupCallRelayEndpoint{
				{RelayName: "a", IPv4: strPtr("10.0.0.1"), Port: port(3478)},
			},
		}
		return u
	}
	if err := ValidateGroupRelayUpdate(&GroupCallUpdate{}); err != nil {
		t.Fatal("absent relay is valid")
	}
	u := base()
	if err := ValidateGroupRelayUpdate(&u); err != nil {
		t.Fatal(err)
	}
	u = base()
	u.Relay.WarpMITagLen = u32Ptr(21)
	if ValidateGroupRelayUpdate(&u) == nil {
		t.Fatal("tag len 21 accepted")
	}
	u = base()
	u.Relay.Key = nil
	if ValidateGroupRelayUpdate(&u) == nil {
		t.Fatal("empty key accepted")
	}
	u = base()
	u.Relay.Endpoints[0].TokenID = 1
	if ValidateGroupRelayUpdate(&u) == nil {
		t.Fatal("missing token accepted")
	}
	u = base()
	u.Relay.Endpoints[0].IsFNA = true
	if ValidateGroupRelayUpdate(&u) == nil {
		t.Fatal("fna accepted")
	}
	u = base()
	u.Relay.Endpoints[0].IPv4 = strPtr("::1")
	if ValidateGroupRelayUpdate(&u) == nil {
		t.Fatal("ipv6 accepted")
	}
	u = base()
	u.Relay.Endpoints = append(u.Relay.Endpoints, GroupCallRelayEndpoint{IPv4: strPtr("not-an-ip"), Port: port(relay.WebClientRelayPort)})
	if ValidateGroupRelayUpdate(&u) == nil {
		t.Fatal("web-client port endpoint is preferred and must parse")
	}
	u = base()
	u.Relay.Endpoints[0].Port = port(0)
	if ValidateGroupRelayUpdate(&u) == nil {
		t.Fatal("zero port accepted")
	}
}
