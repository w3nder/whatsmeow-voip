package engine

import (
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

func lpPN(user string) types.JID {
	return types.NewJID(user, types.DefaultUserServer)
}

func lpCallJID() types.JID {
	return types.NewJID("GID", "call")
}

func lpParticipant(jid types.JID, pn *types.JID, devices ...signaling.GroupCallDevice) signaling.GroupCallParticipant {
	state := "connected"
	participant := signaling.NewGroupCallParticipant(jid, devices)
	participant.PN = pn
	participant.State = &state
	return participant
}

func lpDevice(jid types.JID, pid uint32) signaling.GroupCallDevice {
	device := signaling.NewGroupCallDevice(jid)
	device.PID = &pid
	return device
}

func lpGIDUpdate(transactionID uint32, participants ...signaling.GroupCallParticipant) signaling.GroupCallUpdate {
	update := registryGroupUpdate(transactionID)
	update.CallID = "GID"
	update.Participants = participants
	return update
}

func lpGroupSession(update *signaling.GroupCallUpdate) *signaling.CallSession {
	session := signaling.NewOutgoingCallSession("GID", lpCallJID(), lid("111111111111111"))
	session.Group = update
	return session
}

func lpAttach(reg *CallRegistry, callID string, generation uint64, teardown VideoTeardownHook) *VideoControlReceiver {
	tx, rx := NewVideoControlChannel()
	reg.SetVideoChannels(callID, generation, NewBoundedMailbox[MediaEvent](1), tx, teardown)
	return rx
}

func lpDrain(rx *VideoControlReceiver) []VideoControl {
	var out []VideoControl
	for {
		control, err := rx.TryRecv()
		if err != nil {
			return out
		}
		out = append(out, control)
	}
}

func lpOrientation(orientation uint8) VideoControl {
	return SetOrientationControl(orientation)
}

func lpParticipantOrientation(participant types.JID, orientation uint8) VideoControl {
	return SetParticipantOrientationControl(participant, orientation)
}

func lpSameControl(a, b VideoControl) bool {
	return a.Kind == b.Kind && a.Orientation == b.Orientation && a.Participant == b.Participant && a.Generation == b.Generation && a.Stride == b.Stride && a.Urgency == b.Urgency
}

func lpExpectNext(t *testing.T, rx *VideoControlReceiver, want VideoControl, why string) {
	t.Helper()
	got, err := rx.TryRecv()
	if err != nil || !lpSameControl(got, want) {
		t.Fatalf("%s: got %+v (%v), want %+v", why, got, err, want)
	}
}

func lpExpectEmpty(t *testing.T, rx *VideoControlReceiver, why string) {
	t.Helper()
	if got, err := rx.TryRecv(); err == nil {
		t.Fatalf("%s: unexpected %+v", why, got)
	}
}

func lpExpectOnly(t *testing.T, rx *VideoControlReceiver, want VideoControl, why string) {
	t.Helper()
	got := lpDrain(rx)
	if len(got) != 1 || !lpSameControl(got[0], want) {
		t.Fatalf("%s: got %+v, want [%+v]", why, got, want)
	}
}

func lpRegistryLockFree(reg *CallRegistry) bool {
	if !reg.mu.TryLock() {
		return false
	}
	reg.mu.Unlock()
	return true
}

func lpFlagHandle(flag *atomic.Bool) func() {
	return func() { flag.Store(true) }
}

func lpReentrantHandle(reg *CallRegistry) func() {
	registry := weak.Make(reg)
	return func() {
		if strong := registry.Value(); strong != nil {
			strong.ActiveCount()
		}
	}
}

func lpWithinFiveSeconds(t *testing.T, name string, body func() string) {
	t.Helper()
	done := make(chan string, 1)
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				done <- fmt.Sprintf("panicked: %v", recovered)
			}
		}()
		done <- body()
	}()
	select {
	case failure := <-done:
		if failure != "" {
			t.Fatalf("%s: %s", name, failure)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%s deadlocked: the abort ran while the registry lock was held", name)
	}
}

func TestVideoTeardownRunsAfterRegistryUnlockThroughVideoChannels(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	var lockWasFree atomic.Bool
	lpAttach(reg, "CID", generation, func() { lockWasFree.Store(lpRegistryLockFree(reg)) })
	if !reg.RunVideoTeardown("CID", generation) {
		t.Fatal("teardown ran")
	}
	if !lockWasFree.Load() {
		t.Fatal("the teardown ran outside the registry lock")
	}
	if reg.RunVideoTeardown("CID", generation) {
		t.Fatal("one shot")
	}
}

func TestAuthoritativeGroupAudioDowngradeRunsVideoTeardownAfterUnlock(t *testing.T) {
	reg := NewCallRegistry()
	active := registrySession("GROUP-CALL")
	active.IsVideo = true
	generation := reg.InsertGroup(active)
	video := registryGroupUpdate(1)
	video.Media = "video"
	if reg.ApplyGroupUpdateIfCurrent(video, generation) != signaling.GroupStateApplied {
		t.Fatal("video roster applies")
	}
	var calls atomic.Int32
	var lockedDuringTeardown atomic.Bool
	lpAttach(reg, "GROUP-CALL", generation, func() {
		if !lpRegistryLockFree(reg) {
			lockedDuringTeardown.Store(true)
		}
		calls.Add(1)
	})
	if reg.ApplyGroupUpdateIfCurrent(registryGroupUpdate(2), generation) != signaling.GroupStateApplied {
		t.Fatal("audio roster applies")
	}
	if lockedDuringTeardown.Load() {
		t.Fatal("video teardown must run outside the registry lock")
	}
	self, peer, ok := reg.VideoStates("GROUP-CALL", generation)
	if !ok || self != signaling.VideoDisabled || peer != signaling.VideoDisabled {
		t.Fatalf("video states %v %v %v", self, peer, ok)
	}
	session, _ := reg.Snapshot("GROUP-CALL")
	if session.IsVideo {
		t.Fatal("the session is audio")
	}
	if calls.Load() != 1 {
		t.Fatalf("teardown calls %d", calls.Load())
	}
	if reg.RunVideoTeardown("GROUP-CALL", generation) {
		t.Fatal("the downgrade hook is one-shot until video endpoints are reattached")
	}
}

func TestVideoTeardownIsOneShotUntilRearmedThroughVideoChannels(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	var calls atomic.Int32
	hook := func() { calls.Add(1) }
	lpAttach(reg, "CID", generation, hook)
	if !reg.RunVideoTeardown("CID", generation) || reg.RunVideoTeardown("CID", generation) || calls.Load() != 1 {
		t.Fatal("one shot")
	}
	if !reg.SetVideoTeardown("CID", generation, hook) || !reg.RunVideoTeardown("CID", generation) || calls.Load() != 2 {
		t.Fatal("rearmed")
	}
	if !reg.RemoveIfCurrent("CID", generation) || calls.Load() != 2 {
		t.Fatal("removal does not rerun a consumed hook")
	}
}

func TestPeerOrientationWaitsForAPlaneAndGoesStraightThroughOnceThereIsOne(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	peer := withDevice(lid("222222222222222"), 3)
	if !reg.SetPeerVideoOrientation("CID", generation, peer, 3) {
		t.Fatal("retained")
	}
	if reg.SetPeerVideoOrientation("CID", generation, peer, 4) {
		t.Fatal("out of range is not announced, never folded")
	}
	rx := lpAttach(reg, "CID", generation, func() {})
	lpExpectNext(t, rx, lpOrientation(3), "the pending rotation is replayed")
	reg.SetAnsweringDevice("CID", peer)
	if !reg.SetPeerVideoOrientation("CID", generation, peer, 1) {
		t.Fatal("accept rotation")
	}
	lpExpectNext(t, rx, lpOrientation(1), "the accept's rotation reaches the attached plane")
	sibling := withDevice(lid("222222222222222"), 9)
	if reg.SetPeerVideoOrientation("CID", generation, sibling, 2) {
		t.Fatal("a sibling cannot rotate the winner")
	}
	lpExpectEmpty(t, rx, "a device that lost the answer race must not rotate the winner's picture")
	replacement := lpAttach(reg, "CID", generation, func() {})
	lpExpectNext(t, replacement, lpOrientation(1), "the rotation already delivered once is still the peer's rotation")
	newer := reg.Insert(registrySession("CID"))
	if reg.SetPeerVideoOrientation("CID", generation, peer, 2) {
		t.Fatal("stale generation")
	}
	if !reg.SetPeerVideoOrientation("CID", newer, peer, 2) {
		t.Fatal("current generation")
	}
}

func TestARotationWaitsThroughARosterThatDoesNotNameItsSenderYet(t *testing.T) {
	reg := NewCallRegistry()
	other := lid("444444444444444")
	latecomer := lid("222222222222222")
	pn := lpPN("5511999990000")
	alone := lpGIDUpdate(1)
	generation := reg.Insert(lpGroupSession(&alone))
	if !reg.SetPeerVideoOrientation("GID", generation, pn, 3) {
		t.Fatal("retained")
	}
	interim := lpGIDUpdate(2, lpParticipant(other, nil, lpDevice(withDevice(other, 1), 9)))
	if reg.ApplyGroupUpdate(interim) != signaling.GroupStateApplied {
		t.Fatal("interim")
	}
	admitted := lpGIDUpdate(3,
		lpParticipant(other, nil, lpDevice(withDevice(other, 1), 9)),
		lpParticipant(latecomer, &pn, lpDevice(withDevice(latecomer, 1), 1)),
	)
	if reg.ApplyGroupUpdate(admitted) != signaling.GroupStateApplied {
		t.Fatal("admitted")
	}
	rx := lpAttach(reg, "GID", generation, func() {})
	lpExpectNext(t, rx, lpParticipantOrientation(latecomer, 3), "the announcement survived the snapshot that could not name it")
}

func TestARosterThatRenamesARotationSaysItAgainToThePlane(t *testing.T) {
	reg := NewCallRegistry()
	participant := lid("222222222222222")
	pn := lpPN("5511999990000")
	alone := lpGIDUpdate(1)
	generation := reg.Insert(lpGroupSession(&alone))
	rx := lpAttach(reg, "GID", generation, func() {})
	if !reg.SetPeerVideoOrientation("GID", generation, pn, 3) {
		t.Fatal("alias announcement")
	}
	lpExpectNext(t, rx, lpParticipantOrientation(pn, 3), "the engine hears the alias")
	joined := lpGIDUpdate(2, lpParticipant(participant, &pn, lpDevice(withDevice(participant, 1), 1)))
	if reg.ApplyGroupUpdate(joined) != signaling.GroupStateApplied {
		t.Fatal("joined")
	}
	lpExpectNext(t, rx, lpParticipantOrientation(participant, 3), "the rotation is restated under the name the engine keeps")
}

func TestARotationAnnouncedBeforeTheRosterTakesTheRostersName(t *testing.T) {
	reg := NewCallRegistry()
	participant := lid("222222222222222")
	pn := lpPN("5511999990000")
	alone := lpGIDUpdate(1)
	generation := reg.Insert(lpGroupSession(&alone))
	if !reg.SetPeerVideoOrientation("GID", generation, pn, 3) {
		t.Fatal("alias announcement")
	}
	joined := lpGIDUpdate(2, lpParticipant(participant, &pn, lpDevice(withDevice(participant, 1), 1)))
	if reg.ApplyGroupUpdate(joined) != signaling.GroupStateApplied {
		t.Fatal("joined")
	}
	rx := lpAttach(reg, "GID", generation, func() {})
	lpExpectNext(t, rx, lpParticipantOrientation(participant, 3), "the roster renamed it rather than leaving it under the alias")
	if !reg.SetPeerVideoOrientation("GID", generation, participant, 1) {
		t.Fatal("lid announcement")
	}
	lpDrain(rx)
	replacement := lpAttach(reg, "GID", generation, func() {})
	lpExpectOnly(t, replacement, lpParticipantOrientation(participant, 1), "one participant, one slot")
}

func TestADepartedParticipantsRotationRetiresWithTheRoster(t *testing.T) {
	reg := NewCallRegistry()
	creator := lid("111111111111111")
	stayer := lid("222222222222222")
	leaver := lid("333333333333333")
	roster := func(transactionID uint32, present ...types.JID) signaling.GroupCallUpdate {
		participants := make([]signaling.GroupCallParticipant, 0, len(present))
		for index, jid := range present {
			participants = append(participants, lpParticipant(jid, nil, lpDevice(withDevice(jid, 1), uint32(index)+1)))
		}
		return lpGIDUpdate(transactionID, participants...)
	}
	initial := roster(1, creator, stayer, leaver)
	generation := reg.Insert(lpGroupSession(&initial))
	if !reg.SetPeerVideoOrientation("GID", generation, withDevice(stayer, 1), 1) || !reg.SetPeerVideoOrientation("GID", generation, withDevice(leaver, 1), 2) {
		t.Fatal("rotations retained")
	}
	if reg.ApplyGroupUpdate(roster(2, creator, stayer)) != signaling.GroupStateApplied {
		t.Fatal("departure roster")
	}
	rx := lpAttach(reg, "GID", generation, func() {})
	lpExpectOnly(t, rx, lpParticipantOrientation(withDevice(stayer, 1), 1), "only the participant still on the call is replayed")
}

func TestARotationSeededByTheOfferRetiresWithItsParticipant(t *testing.T) {
	reg := NewCallRegistry()
	creator := lid("111111111111111")
	leaver := lid("222222222222222")
	initial := lpGIDUpdate(1, lpParticipant(creator, nil), lpParticipant(leaver, nil))
	session := lpGroupSession(&initial)
	session.PeerVideoOrientation = &signaling.PeerVideoOrientation{Announcer: leaver, Orientation: 2}
	generation := reg.Insert(session)
	if reg.ApplyGroupUpdate(lpGIDUpdate(2, lpParticipant(creator, nil))) != signaling.GroupStateApplied {
		t.Fatal("departure roster")
	}
	rx := lpAttach(reg, "GID", generation, func() {})
	lpExpectEmpty(t, rx, "a participant that left takes its rotation with it")
}

func TestASingleSlotQueueKeepsTheRequestAndSaysTheEventWasLost(t *testing.T) {
	tx := NewBoundedMailbox[CallEvent](1)
	if !ForceSendCallEvent(tx, VideoKeyframeNeededEvent{}) {
		t.Fatal("request queued")
	}
	if ForceSendCallEvent(tx, RelayAllocatedEvent{}) {
		t.Fatal("the lifecycle event did not survive the request going back")
	}
	if got, err := tx.TryRecv(); err != nil || got != (VideoKeyframeNeededEvent{}) {
		t.Fatalf("kept %v %v", got, err)
	}
	if _, err := tx.TryRecv(); err != ErrMailboxEmpty {
		t.Fatalf("empty %v", err)
	}
	tx = NewBoundedMailbox[CallEvent](2)
	if !ForceSendCallEvent(tx, VideoKeyframeNeededEvent{}) || !ForceSendCallEvent(tx, GroupControlRejectedEvent{Control: MediaGroupControlUpdate}) || !ForceSendCallEvent(tx, RelayAllocatedEvent{}) {
		t.Fatal("forced events land")
	}
	var kept []CallEvent
	for {
		event, err := tx.TryRecv()
		if err != nil {
			break
		}
		kept = append(kept, event)
	}
	if len(kept) != 2 || kept[0] != (RelayAllocatedEvent{}) || kept[1] != (VideoKeyframeNeededEvent{}) {
		t.Fatalf("the diagnostic is what the lifecycle event cost, not the request: %+v", kept)
	}
}

func TestMergingTwoPreRosterAliasesKeepsTheNewestRotation(t *testing.T) {
	reg := NewCallRegistry()
	participant := lid("222222222222222")
	pn := lpPN("5511999990000")
	empty := lpGIDUpdate(1)
	generation := reg.Insert(lpGroupSession(&empty))
	if !reg.SetPeerVideoOrientation("GID", generation, participant, 1) || !reg.SetPeerVideoOrientation("GID", generation, pn, 2) || !reg.SetPeerVideoOrientation("GID", generation, participant, 3) {
		t.Fatal("held as announced")
	}
	if reg.ApplyGroupUpdate(lpGIDUpdate(2, lpParticipant(participant, &pn))) != signaling.GroupStateApplied {
		t.Fatal("admitted")
	}
	rx := lpAttach(reg, "GID", generation, func() {})
	lpExpectOnly(t, rx, lpParticipantOrientation(participant, 3), "one slot, holding what the participant announced last")
}

func TestADeviceQualifiedPNAliasLandsOnTheRostersDevice(t *testing.T) {
	reg := NewCallRegistry()
	participant := lid("222222222222222")
	pn := lpPN("5511999990000")
	initial := lpGIDUpdate(1, lpParticipant(participant, &pn, lpDevice(withDevice(participant, 3), 3)))
	generation := reg.Insert(lpGroupSession(&initial))
	rx := lpAttach(reg, "GID", generation, func() {})
	if !reg.SetPeerVideoOrientation("GID", generation, withDevice(pn, 3), 1) {
		t.Fatal("alias device")
	}
	lpExpectNext(t, rx, lpParticipantOrientation(withDevice(participant, 3), 1), "the alias lands on the roster's device")
	if !reg.SetPeerVideoOrientation("GID", generation, withDevice(pn, 9), 2) {
		t.Fatal("unadmitted device")
	}
	lpExpectNext(t, rx, lpParticipantOrientation(withDevice(pn, 9), 2), "a device the roster does not carry keeps its own identity")
	admitted := lpGIDUpdate(2, lpParticipant(participant, &pn,
		lpDevice(withDevice(participant, 3), 3),
		lpDevice(withDevice(participant, 9), 9),
	))
	if reg.ApplyGroupUpdate(admitted) != signaling.GroupStateApplied {
		t.Fatal("admitted")
	}
	replayed := lpDrain(rx)
	found := false
	for _, control := range replayed {
		if lpSameControl(control, lpParticipantOrientation(withDevice(participant, 9), 2)) {
			found = true
		}
	}
	if !found {
		t.Fatalf("the admitted device takes over the rotation its alias was holding: %+v", replayed)
	}
}

func TestAnAliasAndTheRostersNameShareOneRetainedRotation(t *testing.T) {
	reg := NewCallRegistry()
	participant := lid("222222222222222")
	pn := lpPN("5511999990000")
	roster := func(transactionID uint32) signaling.GroupCallUpdate {
		return lpGIDUpdate(transactionID, lpParticipant(participant, &pn))
	}
	initial := roster(1)
	generation := reg.Insert(lpGroupSession(&initial))
	if !reg.SetPeerVideoOrientation("GID", generation, participant, 2) || !reg.SetPeerVideoOrientation("GID", generation, pn, 1) || !reg.SetPeerVideoOrientation("GID", generation, participant, 3) {
		t.Fatal("announcements")
	}
	if reg.ApplyGroupUpdate(roster(2)) != signaling.GroupStateApplied {
		t.Fatal("fresh snapshot")
	}
	rx := lpAttach(reg, "GID", generation, func() {})
	lpExpectOnly(t, rx, lpParticipantOrientation(participant, 3), "one slot, holding the rotation announced last")
}

func TestAGroupRotationIsFiledUnderTheRostersNameForTheAnnouncer(t *testing.T) {
	reg := NewCallRegistry()
	participant := lid("222222222222222")
	pn := lpPN("5511999990000")
	initial := lpGIDUpdate(1, lpParticipant(participant, &pn, lpDevice(withDevice(participant, 4), 4)))
	generation := reg.Insert(lpGroupSession(&initial))
	rx := lpAttach(reg, "GID", generation, func() {})
	if !reg.SetPeerVideoOrientation("GID", generation, withDevice(participant, 4), 1) {
		t.Fatal("device announcement")
	}
	lpExpectNext(t, rx, lpParticipantOrientation(withDevice(participant, 4), 1), "keyed by that device")
	if !reg.SetPeerVideoOrientation("GID", generation, pn, 2) {
		t.Fatal("pn announcement")
	}
	lpExpectNext(t, rx, lpParticipantOrientation(participant, 2), "keyed by the roster's LID")
}

func TestEveryGroupParticipantThatAnnouncedEarlyIsReplayedToThePlane(t *testing.T) {
	reg := NewCallRegistry()
	update := registryGroupUpdate(1)
	generation := reg.Insert(lpGroupSession(&update))
	first := withDevice(lid("222222222222222"), 1)
	second := withDevice(lid("333333333333333"), 5)
	if !reg.SetPeerVideoOrientation("GID", generation, first, 1) || !reg.SetPeerVideoOrientation("GID", generation, second, 3) || !reg.SetPeerVideoOrientation("GID", generation, first, 2) {
		t.Fatal("announcements")
	}
	rx := lpAttach(reg, "GID", generation, func() {})
	type delivered struct {
		participant types.JID
		orientation uint8
	}
	var got []delivered
	for {
		control, err := rx.TryRecv()
		if err != nil || control.Kind != VideoControlSetParticipantOrientation {
			break
		}
		got = append(got, delivered{control.Participant, control.Orientation})
	}
	sort.Slice(got, func(i, j int) bool { return got[i].participant.String() < got[j].participant.String() })
	if len(got) != 2 || got[0] != (delivered{first, 2}) || got[1] != (delivered{second, 3}) {
		t.Fatalf("delivered %+v", got)
	}
}

func TestVideoMutationsAreGenerationGuardedAndOrientationIsAdvisory(t *testing.T) {
	reg := NewCallRegistry()
	stale := reg.Insert(registrySession("CID"))
	current := reg.Insert(registrySession("CID"))
	var teardownCalls atomic.Int32
	rx := lpAttach(reg, "CID", current, func() { teardownCalls.Add(1) })
	if !reg.SetIsVideo("CID", current, true) || reg.SetIsVideo("CID", stale, false) {
		t.Fatal("set is video is generation guarded")
	}
	if session, _ := reg.Snapshot("CID"); !session.IsVideo {
		t.Fatal("current generation is video")
	}
	if reg.RunVideoTeardown("CID", stale) || teardownCalls.Load() != 0 {
		t.Fatal("stale teardown")
	}
	reg.SendVideoCtl("CID", current, SimpleVideoControl(VideoControlDisable))
	for orientation := 0; orientation < 100; orientation++ {
		reg.SendVideoCtl("CID", current, SetOrientationControl(uint8(orientation%4)))
	}
	reg.SendVideoCtl("CID", current, SimpleVideoControl(VideoControlEnable))
	reg.SendVideoCtl("CID", current, SimpleVideoControl(VideoControlRequireKeyframe))
	lpExpectNext(t, rx, SimpleVideoControl(VideoControlDisable), "disable")
	lpExpectNext(t, rx, SimpleVideoControl(VideoControlEnable), "enable")
	lpExpectNext(t, rx, SimpleVideoControl(VideoControlRequireKeyframe), "keyframe")
	lpExpectNext(t, rx, lpOrientation(3), "only the latest orientation survives")
	reg.SendVideoCtl("CID", stale, SimpleVideoControl(VideoControlDisable))
	lpExpectEmpty(t, rx, "stale control")
}

func TestSendRekeyIsOneShotOnTheSession(t *testing.T) {
	session := NewResidentMediaSession()
	rx := session.TakeRekeyReceiver()
	if rx == nil {
		t.Fatal("the session owns a rekey receiver")
	}
	if !session.Submit(RekeyRecvCommand{AnsweringLID: "222222222222222:2@lid"}) {
		t.Fatal("first answer")
	}
	answer, err := rx.TryRecv()
	if err != nil || answer.AnsweringLID != "222222222222222:2@lid" {
		t.Fatalf("first answer wins %+v %v", answer, err)
	}
	session.Submit(RekeyRecvCommand{AnsweringLID: "333333333333333:3@lid"})
	if session.TakeRekeyReceiver() != nil {
		t.Fatal("the receiver is one-shot")
	}
}

func TestRingingIsOneShotAndDistinguishesMissedFromEnded(t *testing.T) {
	reg := NewCallRegistry()
	reg.MarkIncomingRinging("RING")
	if !reg.TakeRinging("RING") {
		t.Fatal("an unanswered offer is missed")
	}
	if reg.TakeRinging("RING") {
		t.Fatal("one-shot: a duplicate terminate is ended, not a second missed")
	}
	if reg.TakeRinging("NEVER") {
		t.Fatal("never rung")
	}
}

func TestRingingAdmissionBoundsCountPreservesDuplicatesAndReleasesSlots(t *testing.T) {
	reg := NewCallRegistry()
	for index := 0; index < MaxRingingCalls; index++ {
		if !reg.TryMarkIncomingRinging(fmt.Sprintf("RING-%d", index)) {
			t.Fatalf("ring %d", index)
		}
	}
	if !reg.TryMarkIncomingRinging("RING-0") {
		t.Fatal("duplicate")
	}
	if reg.TryMarkIncomingRinging("OVERFLOW") || reg.IsRinging("OVERFLOW") {
		t.Fatal("overflow")
	}
	if !reg.TakeRinging("RING-0") || !reg.TryMarkIncomingRinging("REPLACEMENT") {
		t.Fatal("released slot")
	}
	if stats := reg.MemoryStats(); stats.Entries != MaxRingingCalls {
		t.Fatalf("entries %d", stats.Entries)
	}
	reg.AbortAll()
	if stats := reg.MemoryStats(); stats.Entries != 0 {
		t.Fatalf("entries after abort %d", stats.Entries)
	}
	if !reg.TryMarkIncomingRinging("AFTER-DISCONNECT") {
		t.Fatal("after disconnect")
	}
}

func TestRingingOfferTokensFenceSupersessionAndCleanup(t *testing.T) {
	reg := NewCallRegistry()
	first, ok := reg.AdmitIncomingOffer("SAME-ID")
	if !ok {
		t.Fatal("first")
	}
	reg.MarkIncomingRinging("SAME-ID")
	if !reg.IsCurrentRingingOffer("SAME-ID", first) {
		t.Fatal("marking keeps the token")
	}
	second, ok := reg.AdmitIncomingOffer("SAME-ID")
	if !ok || second == first {
		t.Fatal("second")
	}
	if reg.IsCurrentRingingOffer("SAME-ID", first) || reg.TakeCurrentRingingOffer("SAME-ID", first) {
		t.Fatal("first superseded")
	}
	if !reg.IsCurrentRingingOffer("SAME-ID", second) || !reg.TakeCurrentRingingOffer("SAME-ID", second) || reg.IsRinging("SAME-ID") {
		t.Fatal("second current then taken")
	}
}

func TestDirectOfferAcceptanceAtomicallyConsumesOnlyTheRetainedToken(t *testing.T) {
	reg := NewCallRegistry()
	stale, _ := reg.AdmitIncomingOffer("CID")
	current, _ := reg.AdmitIncomingOffer("CID")
	if _, ok := reg.InsertDirectForOffer(registrySession("CID"), stale); ok {
		t.Fatal("stale token")
	}
	if !reg.IsCurrentRingingOffer("CID", current) || reg.ActiveCount() != 0 {
		t.Fatal("untouched")
	}
	active, ok := reg.InsertDirectForOffer(registrySession("CID"), current)
	if !ok || reg.IsRinging("CID") {
		t.Fatal("new answer")
	}
	if generation, _ := reg.GenerationOf("CID"); generation != active {
		t.Fatal("generation")
	}
	if _, ok := reg.InsertDirectForOffer(registrySession("CID"), current); ok {
		t.Fatal("consumed")
	}
	if generation, _ := reg.GenerationOf("CID"); generation != active {
		t.Fatal("generation unchanged")
	}
}

func TestRingingAdmissionBoundsTotalCallIDBytes(t *testing.T) {
	reg := NewCallRegistry()
	large := strings.Repeat("X", MaxRingingCallIDBytes)
	if !reg.TryMarkIncomingRinging(large) || !reg.TryMarkIncomingRinging(large) {
		t.Fatal("large admitted and duplicate kept")
	}
	if reg.TryMarkIncomingRinging("Y") {
		t.Fatal("total bound")
	}
	if !reg.TakeRinging(large) {
		t.Fatal("take")
	}
	if reg.TryMarkIncomingRinging(large + "Y") {
		t.Fatal("single id bound")
	}
	if !reg.TryMarkIncomingRinging("Y") {
		t.Fatal("released")
	}
}

func TestMemoryStatsIncludeRingingEntries(t *testing.T) {
	reg := NewCallRegistry()
	reg.MarkIncomingRinging("FIRST-RING")
	reg.MarkIncomingRinging("SECOND-RING")
	stats := reg.MemoryStats()
	if stats.Entries != 2 || stats.Bytes == 0 {
		t.Fatalf("stats %+v", stats)
	}
	if !reg.TakeRinging("FIRST-RING") || reg.MemoryStats().Entries != 1 {
		t.Fatal("take")
	}
	reg.AbortAll()
	if reg.MemoryStats().Entries != 0 {
		t.Fatal("abort all")
	}
}

func TestAnsweringAnIncomingOfferClearsItsRingingFlag(t *testing.T) {
	reg := NewCallRegistry()
	reg.MarkIncomingRinging("CID")
	reg.Insert(registrySession("CID"))
	if reg.TakeRinging("CID") {
		t.Fatal("an answered call must not surface a missed call on terminate")
	}
}

func TestInsertTransitionRemove(t *testing.T) {
	reg := NewCallRegistry()
	reg.Insert(registrySession("CID"))
	if phase, ok := reg.Phase("CID"); !ok || phase != signaling.CallPhaseIdle {
		t.Fatal("idle")
	}
	if !reg.Transition("CID", signaling.CallPhaseCalling) {
		t.Fatal("calling")
	}
	if phase, _ := reg.Phase("CID"); phase != signaling.CallPhaseCalling {
		t.Fatal("phase")
	}
	if reg.Transition("UNKNOWN", signaling.CallPhaseCalling) {
		t.Fatal("unknown")
	}
	if !reg.Remove("CID") || reg.Remove("CID") || reg.ActiveCount() != 0 {
		t.Fatal("remove")
	}
}

func TestTakeDismissTargetsOneShotAndDroppedOnRemove(t *testing.T) {
	reg := NewCallRegistry()
	peer := lid("222222222222222")
	devices := []types.JID{withDevice(peer, 1), withDevice(peer, 2)}
	session := registrySession("CID")
	session.RingDevices = append([]types.JID(nil), devices...)
	reg.Insert(session)
	creator, taken, ok := reg.TakeDismissTargets("CID")
	if !ok || creator != lid("111111111111111") || len(taken) != 2 || taken[0] != devices[0] || taken[1] != devices[1] {
		t.Fatalf("first take %v %v %v", creator, taken, ok)
	}
	if _, _, ok := reg.TakeDismissTargets("CID"); ok {
		t.Fatal("one-shot")
	}
	second := registrySession("CID2")
	second.RingDevices = append([]types.JID(nil), devices...)
	reg.Insert(second)
	if !reg.Remove("CID2") {
		t.Fatal("remove")
	}
	if _, _, ok := reg.TakeDismissTargets("CID2"); ok {
		t.Fatal("removed entry leaves no tracking to leak")
	}
	if _, _, ok := reg.TakeDismissTargets("UNKNOWN"); ok {
		t.Fatal("unknown")
	}
}

func TestRemoveAbortsMediaTask(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("A"))
	var flag atomic.Bool
	reg.SetMediaTask("A", generation, lpFlagHandle(&flag))
	if !reg.Remove("A") || !flag.Load() {
		t.Fatal("removing a call must abort its media task")
	}
}

func TestAbortAllAbortsMediaTasks(t *testing.T) {
	reg := NewCallRegistry()
	flags := []*atomic.Bool{new(atomic.Bool), new(atomic.Bool)}
	for i, id := range []string{"A", "B"} {
		generation := reg.Insert(registrySession(id))
		reg.SetMediaTask(id, generation, lpFlagHandle(flags[i]))
	}
	if reg.ActiveCount() != 2 || reg.AbortAll() != 2 || reg.ActiveCount() != 0 {
		t.Fatal("abort all")
	}
	if !flags[0].Load() || !flags[1].Load() {
		t.Fatal("abort_all must abort every media task")
	}
}

func TestReplaceAbortsTheOldMediaTask(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("A"))
	var old, replacement atomic.Bool
	reg.SetMediaTask("A", generation, lpFlagHandle(&old))
	reg.SetMediaTask("A", generation, lpFlagHandle(&replacement))
	if !old.Load() {
		t.Fatal("replaced task must be aborted")
	}
	if replacement.Load() {
		t.Fatal("the replacement stays live")
	}
	reg.Remove("A")
	if !replacement.Load() {
		t.Fatal("replacement aborted on remove")
	}
}

func TestReplacingAMediaTaskDoesNotAbortUnderTheRegistryLock(t *testing.T) {
	lpWithinFiveSeconds(t, "replacing a media task", func() string {
		reg := NewCallRegistry()
		generation := reg.Insert(registrySession("CID"))
		reg.SetMediaTask("CID", generation, lpReentrantHandle(reg))
		var installed atomic.Bool
		reg.SetMediaTask("CID", generation, lpFlagHandle(&installed))
		if installed.Load() {
			return "the replacement must stay live"
		}
		if !reg.RemoveIfCurrent("CID", generation) || !installed.Load() {
			return "removal aborts the replacement"
		}
		return ""
	})
}

func TestRejectingAStaleMediaTaskDoesNotAbortUnderTheRegistryLock(t *testing.T) {
	lpWithinFiveSeconds(t, "rejecting a stale media task", func() string {
		reg := NewCallRegistry()
		stale := reg.Insert(registrySession("CID"))
		current := reg.Insert(registrySession("CID"))
		if stale == current {
			return "generations differ"
		}
		reg.SetMediaTask("CID", stale, lpReentrantHandle(reg))
		reg.SetMediaTask("GONE", 0, lpReentrantHandle(reg))
		if reg.ActiveCount() != 1 {
			return "one active call"
		}
		return ""
	})
}

func TestAPanicUnderTheRegistryLockLeavesTheRegistryUsable(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	reg.MarkIncomingRinging("RINGING")
	recovered := func() (value any) {
		defer func() { value = recover() }()
		reg.withCurrentEntry("CID", generation, func(*callEntry) {
			panic("intentional panic under the registry lock; this test asserts on the recovery")
		})
		return nil
	}()
	if recovered == nil {
		t.Fatal("the panic propagated")
	}
	if reg.ActiveCount() != 1 || !reg.IsCurrent("CID", generation) || !reg.TakeRinging("RINGING") || reg.AbortAll() != 1 {
		t.Fatal("the registry stays usable after a panic under its lock")
	}
}

func TestSetMediaTaskOnUnknownCallAbortsImmediately(t *testing.T) {
	reg := NewCallRegistry()
	var flag atomic.Bool
	reg.SetMediaTask("GONE", 0, lpFlagHandle(&flag))
	if !flag.Load() {
		t.Fatal("an orphan media task must be aborted immediately")
	}
}

func TestReplacementSupersedesAndOldGenerationCannotReapIt(t *testing.T) {
	reg := NewCallRegistry()
	first := reg.Insert(registrySession("CID"))
	var a atomic.Bool
	reg.SetMediaTask("CID", first, lpFlagHandle(&a))
	second := reg.Insert(registrySession("CID"))
	if first == second || !a.Load() {
		t.Fatal("the superseded call's task must be aborted on replacement")
	}
	var b atomic.Bool
	reg.SetMediaTask("CID", second, lpFlagHandle(&b))
	if reg.RemoveIfCurrent("CID", first) || b.Load() || reg.ActiveCount() != 1 {
		t.Fatal("the old generation must not reap the replacement")
	}
	var stale atomic.Bool
	reg.SetMediaTask("CID", first, lpFlagHandle(&stale))
	if !stale.Load() || b.Load() {
		t.Fatal("a stale-generation media task is aborted and the live one is untouched")
	}
	if !reg.RemoveIfCurrent("CID", second) || !b.Load() || reg.ActiveCount() != 0 {
		t.Fatal("the current generation reap aborts the live task")
	}
}
