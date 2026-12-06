package engine

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func vtGroupRelay(transactionID uint32) *signaling.GroupCallRelay {
	selfPID, tagLen := uint32(1), uint32(4)
	ipv4, port := "203.0.113.7", uint16(3478)
	return &signaling.GroupCallRelay{
		TransactionID:   &transactionID,
		SelfPID:         &selfPID,
		UUID:            "TEST-RELAY",
		ParticipantUUID: "TEST-PARTICIPANT",
		WarpMITagLen:    &tagLen,
		Key:             bytesRepeat(7, 32),
		Tokens:          [][]byte{bytesRepeat(9, 16)},
		Endpoints: []signaling.GroupCallRelayEndpoint{{
			RelayID:   1,
			RelayName: "test-relay",
			IPv4:      &ipv4,
			Port:      &port,
		}},
	}
}

func vtTagLen(n int) *int {
	return &n
}

func vtRequestToken(t *testing.T, reg *CallRegistry, generation uint64, state signaling.VideoState) VideoUpgradeToken {
	t.Helper()
	transition := reg.ApplyPeerVideoState("CID", generation, state)
	if transition.Kind != PeerVideoUpgradeRequested {
		t.Fatalf("unexpected transition: %+v", transition)
	}
	return transition.Token
}

func vtStates(t *testing.T, reg *CallRegistry, generation uint64, self, peer signaling.VideoState) {
	t.Helper()
	gotSelf, gotPeer, ok := reg.VideoStates("CID", generation)
	if !ok || gotSelf != self || gotPeer != peer {
		t.Fatalf("video states = (%v, %v, %v), want (%v, %v)", gotSelf, gotPeer, ok, self, peer)
	}
}

func vtIsVideo(t *testing.T, reg *CallRegistry) bool {
	t.Helper()
	session, ok := reg.Snapshot("CID")
	if !ok {
		t.Fatal("session")
	}
	return session.IsVideo
}

func vtDevice(user string, device uint16, version uint32, capability ...byte) signaling.GroupCallDevice {
	return signaling.NewGroupCallDevice(withDevice(lid(user), device)).WithCapability(version, capability)
}

func vtSameDevices(got []signaling.GroupCallDevice, want signaling.GroupCallDevice) bool {
	return len(got) == 1 && got[0].JID == want.JID && *got[0].CapabilityVersion == *want.CapabilityVersion && string(got[0].Capability) == string(want.Capability)
}

func TestAcceptedPeerCapabilitySurvivesDelayedSiblingPreaccept(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("GROUP-CALL"))
	if !reg.SetGroupInviteSelfDevice("GROUP-CALL", generation, vtDevice("111111111111111", 1, 1, 1)) {
		t.Fatal("self device")
	}
	if !reg.SetGroupInvitePeerDevice("GROUP-CALL", generation, vtDevice("222222222222222", 2, 1, 2)) {
		t.Fatal("early sibling")
	}
	accepted := vtDevice("222222222222222", 3, 1, 3)
	if !reg.SelectGroupInvitePeerDevice("GROUP-CALL", generation, &accepted) {
		t.Fatal("accepted device")
	}
	if reg.SetGroupInvitePeerDevice("GROUP-CALL", generation, vtDevice("222222222222222", 4, 1, 4)) {
		t.Fatal("a delayed sibling preaccept cannot replace the accepted device")
	}
	other := signaling.NewGroupCallDevice(withDevice(lid("222222222222222"), 5))
	if reg.SelectGroupInvitePeerDevice("GROUP-CALL", generation, &other) {
		t.Fatal("the first accept wins")
	}
	roster, ok := reg.GroupInviteFallbackRoster("GROUP-CALL", generation)
	if !ok || !vtSameDevices(roster[1].Devices, accepted) {
		t.Fatalf("promotion roster: %+v", roster)
	}
}

func TestCapabilitylessAcceptRetainsOnlyTheSameDevicesPreaccept(t *testing.T) {
	reg := NewCallRegistry()
	self := vtDevice("111111111111111", 1, 1, 1)
	preaccepted := vtDevice("222222222222222", 2, 7, 2, 3)

	same := reg.Insert(registrySession("SAME-DEVICE"))
	if !reg.SetGroupInviteSelfDevice("SAME-DEVICE", same, self) || !reg.SetGroupInvitePeerDevice("SAME-DEVICE", same, preaccepted) {
		t.Fatal("seed same-device call")
	}
	if !reg.SelectGroupInvitePeerWithoutCapability("SAME-DEVICE", same, preaccepted.JID) {
		t.Fatal("select without capability")
	}
	roster, ok := reg.GroupInviteFallbackRoster("SAME-DEVICE", same)
	if !ok || !vtSameDevices(roster[1].Devices, preaccepted) {
		t.Fatal("same-device preaccept remains usable")
	}
	if roster[0].JID != lid("111111111111111") || !roster[0].IsConnected() || roster[1].JID != lid("222222222222222") || !roster[1].IsConnected() {
		t.Fatalf("fallback roster names connected non-AD users: %+v", roster)
	}

	sibling := reg.Insert(registrySession("SIBLING-DEVICE"))
	if !reg.SetGroupInviteSelfDevice("SIBLING-DEVICE", sibling, self) || !reg.SetGroupInvitePeerDevice("SIBLING-DEVICE", sibling, preaccepted) {
		t.Fatal("seed sibling call")
	}
	if !reg.SelectGroupInvitePeerWithoutCapability("SIBLING-DEVICE", sibling, withDevice(lid("222222222222222"), 3)) {
		t.Fatal("select sibling")
	}
	if _, ok := reg.GroupInviteFallbackRoster("SIBLING-DEVICE", sibling); ok {
		t.Fatal("a sibling accept cannot borrow another device's capability")
	}
}

func TestDirectCallsRejectGroupStateMutations(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("DIRECT-CALL"))
	participant := lid("111111111111111")
	id := uint32(7)
	share := signaling.NewScreenShare(signaling.ScreenShareStarted, &id)
	if reg.SetRaisedHand("DIRECT-CALL", participant, true) || reg.SetRaisedHandIfCurrent("DIRECT-CALL", generation, participant, true) {
		t.Fatal("raised hand on a direct call")
	}
	if reg.SetScreenShare("DIRECT-CALL", participant, share) || reg.SetScreenShareIfCurrent("DIRECT-CALL", generation, participant, share) {
		t.Fatal("screen share on a direct call")
	}
	if reg.GroupState("DIRECT-CALL") != nil {
		t.Fatal("direct call has no group state")
	}
}

func vtWaitingRoom(enabled, isAdmin bool) signaling.WaitingRoom {
	tx := uint32(1)
	return signaling.WaitingRoom{
		CallID:        "GROUP-CALL",
		CallCreator:   lid("111111111111111"),
		LinkToken:     "TEST-CALL-LINK",
		Media:         signaling.CallLinkAudio,
		Enabled:       enabled,
		IsAdmin:       isAdmin,
		TransactionID: &tx,
		Users:         []signaling.WaitingRoomUser{},
	}
}

func TestLocalGroupCommitsRejectStaleGenerations(t *testing.T) {
	reg := NewCallRegistry()
	stale, _, ok := reg.InsertCallLinkChecked(registrySession("GROUP-CALL"))
	if !ok {
		t.Fatal("valid stale call link")
	}
	current, _, ok := reg.InsertCallLinkChecked(registrySession("GROUP-CALL"))
	if !ok {
		t.Fatal("valid current call link")
	}
	if reg.ApplyGroupUpdate(registryGroupUpdate(1)) != signaling.GroupStateApplied {
		t.Fatal("roster")
	}
	if reg.ApplyWaitingRoom(vtWaitingRoom(false, true)) != signaling.GroupStateApplied {
		t.Fatal("waiting room")
	}
	if reg.SetWaitingRoomEnabledIfCurrent("GROUP-CALL", stale, true) || !reg.SetWaitingRoomEnabledIfCurrent("GROUP-CALL", current, true) {
		t.Fatal("waiting room toggle is generation guarded")
	}
	rx := NewBoundedMailbox[GroupControl](4)
	reg.SetGroupControlSender("GROUP-CALL", current, vtTagLen(4), rx)
	_, _ = rx.TryRecv()
	if reg.SendGroupUpdateIfCurrent("GROUP-CALL", stale, registryGroupUpdate(2)) || reg.SendGroupEpochIfCurrent("GROUP-CALL", stale, 2, bytesRepeat(2, 32)) {
		t.Fatal("stale generation delivered")
	}
	if _, err := rx.TryRecv(); err == nil {
		t.Fatal("stale delivery reached the mailbox")
	}
	if reg.ApplyGroupUpdateIfCurrent(registryGroupUpdate(2), current) != signaling.GroupStateApplied {
		t.Fatal("current update")
	}
	if !reg.SendGroupUpdateIfCurrent("GROUP-CALL", current, registryGroupUpdate(2)) || !reg.SendGroupEpochIfCurrent("GROUP-CALL", current, 2, bytesRepeat(2, 32)) {
		t.Fatal("current delivery")
	}
	first, err := rx.TryRecv()
	if update, ok := first.(GroupUpdateControl); err != nil || !ok || update.Update.TransactionID != 2 {
		t.Fatalf("first control: %#v %v", first, err)
	}
	second, err := rx.TryRecv()
	if transition, ok := second.(GroupTransitionControl); err != nil || !ok || transition.Update.TransactionID != 2 || transition.Epoch.TransactionID != 2 {
		t.Fatalf("second control: %#v %v", second, err)
	}
}

func TestNewestGroupStateSurvivesControlQueueBackpressure(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("GROUP-CALL"))
	if reg.ApplyGroupUpdate(registryGroupUpdate(1)) != signaling.GroupStateApplied {
		t.Fatal("first roster")
	}
	rx := NewBoundedMailbox[GroupControl](2)
	reg.SetGroupControlSender("GROUP-CALL", generation, vtTagLen(4), rx)
	expectUpdate := func(tx uint32) {
		t.Helper()
		control, err := rx.TryRecv()
		if update, ok := control.(GroupUpdateControl); err != nil || !ok || update.Update.TransactionID != tx {
			t.Fatalf("want update %d, got %#v %v", tx, control, err)
		}
	}
	expectUpdate(1)
	if reg.ApplyGroupUpdate(registryGroupUpdate(2)) != signaling.GroupStateApplied || !reg.SendGroupUpdateIfCurrent("GROUP-CALL", generation, registryGroupUpdate(2)) {
		t.Fatal("second roster")
	}
	expectUpdate(2)
	if reg.ApplyGroupUpdate(registryGroupUpdate(3)) != signaling.GroupStateApplied {
		t.Fatal("third roster")
	}
	if !reg.SendGroupUpdateIfCurrent("GROUP-CALL", generation, registryGroupUpdate(3)) || !reg.SendGroupEpochIfCurrent("GROUP-CALL", generation, 3, bytesRepeat(3, 32)) {
		t.Fatal("third delivery")
	}
	expectUpdate(3)
	control, err := rx.TryRecv()
	if transition, ok := control.(GroupTransitionControl); err != nil || !ok || transition.Update.TransactionID != 3 || transition.Epoch.TransactionID != 3 {
		t.Fatalf("transition: %#v %v", control, err)
	}
}

func TestRosterOnlyUpdatePreservesCommittedRelayUnderBackpressure(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("GROUP-CALL"))
	initial := registryGroupUpdate(1)
	initial.Relay = vtGroupRelay(1)
	if reg.ApplyGroupUpdate(initial) != signaling.GroupStateApplied {
		t.Fatal("initial")
	}
	rx := NewBoundedMailbox[GroupControl](1)
	reg.SetGroupControlSender("GROUP-CALL", generation, vtTagLen(4), rx)
	if _, err := rx.TryRecv(); err != nil {
		t.Fatal("initial authoritative snapshot")
	}
	refresh := registryGroupUpdate(2)
	refresh.Relay = vtGroupRelay(2)
	if reg.ApplyGroupUpdate(*refresh.Clone()) != signaling.GroupStateApplied || !reg.SendGroupUpdateIfCurrent("GROUP-CALL", generation, refresh) {
		t.Fatal("relay refresh")
	}
	rosterOnly := registryGroupUpdate(3)
	if reg.ApplyGroupUpdate(*rosterOnly.Clone()) != signaling.GroupStateApplied || !reg.SendGroupUpdateIfCurrent("GROUP-CALL", generation, rosterOnly) {
		t.Fatal("roster only")
	}
	control, err := rx.TryRecv()
	update, ok := control.(GroupUpdateControl)
	if err != nil || !ok || update.Update.TransactionID != 3 || update.Update.Relay == nil || update.Update.Relay.TransactionID == nil || *update.Update.Relay.TransactionID != 2 {
		t.Fatalf("coalesced update: %#v %v", control, err)
	}
	if _, err := rx.TryRecv(); err == nil {
		t.Fatal("the later committed snapshot must coalesce the relay refresh into one update")
	}
}

func TestPromotionRejectsADelayedDirectReadinessHook(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("PROMOTED"))
	hook := reg.DirectMediaConnectedHook(MediaSessionKey{CallID: "PROMOTED", Generation: generation})
	reg.mu.Lock()
	reg.inner["PROMOTED"].isGroupCall = true
	reg.mu.Unlock()
	if hook() || reg.MediaConnectedIfCurrent("PROMOTED", generation) {
		t.Fatal("a promoted call cannot borrow direct readiness")
	}
}

func vtAnswer(device types.JID) PeerAnswer {
	return PeerAnswer{AnsweringLID: device.String()}
}

func TestRefusedDirectRekeyDoesNotLatchAnAnsweringDevice(t *testing.T) {
	reg := NewCallRegistry()
	peer, creator := lid("222222222222222"), lid("111111111111111")
	generation := reg.Insert(signaling.NewOutgoingCallSession("REFUSED", peer, creator))
	reg.MediaSession("REFUSED", generation).Close(LocalClose())
	if reg.AcceptDirectIfCurrent(context.Background(), "REFUSED", generation, creator, peer, vtAnswer(peer)) {
		t.Fatal("a refused rekey cannot accept")
	}
	if _, ok := reg.AnsweringDeviceIfCurrent("REFUSED", generation); ok {
		t.Fatal("no answering device latched")
	}
}

func TestDirectAcceptRejectsForgedIdentitiesAndStaleGenerations(t *testing.T) {
	reg := NewCallRegistry()
	peer, creator := lid("222222222222222"), lid("111111111111111")
	session := func() *signaling.CallSession {
		s := signaling.NewOutgoingCallSession("DIRECT-ANSWER", peer, creator)
		if !s.TransitionTo(signaling.CallPhaseCalling) {
			t.Fatal("calling")
		}
		return s
	}
	stale := reg.Insert(session())
	current := reg.Insert(session())
	rx := reg.ResidentSession("DIRECT-ANSWER", current).TakeRekeyReceiver()
	ctx := context.Background()
	answering := withDevice(peer, 2)
	if reg.AcceptDirectIfCurrent(ctx, "DIRECT-ANSWER", stale, creator, answering, vtAnswer(answering)) {
		t.Fatal("stale generation")
	}
	if reg.AcceptDirectIfCurrent(ctx, "DIRECT-ANSWER", current, peer, answering, vtAnswer(answering)) {
		t.Fatal("forged creator")
	}
	forged := withDevice(creator, 2)
	if reg.AcceptDirectIfCurrent(ctx, "DIRECT-ANSWER", current, creator, forged, vtAnswer(forged)) {
		t.Fatal("forged device")
	}
	if _, err := rx.TryRecv(); err == nil {
		t.Fatal("rejected answers never reach the current media")
	}
	if phase, _ := reg.Phase("DIRECT-ANSWER"); phase != signaling.CallPhaseCalling {
		t.Fatalf("phase = %v", phase)
	}
	if !reg.AcceptDirectIfCurrent(ctx, "DIRECT-ANSWER", current, creator, answering, vtAnswer(answering)) {
		t.Fatal("genuine answer")
	}
	got, err := rx.TryRecv()
	if err != nil || got.AnsweringLID != answering.String() {
		t.Fatalf("rekey = %+v %v", got, err)
	}
	if phase, _ := reg.Phase("DIRECT-ANSWER"); phase != signaling.CallPhaseConnecting {
		t.Fatalf("phase = %v", phase)
	}
	sibling := withDevice(peer, 3)
	if reg.AcceptDirectIfCurrent(ctx, "DIRECT-ANSWER", current, creator, sibling, vtAnswer(sibling)) {
		t.Fatal("first answering device wins")
	}
	if _, err := rx.TryRecv(); err == nil {
		t.Fatal("a sibling answer reached the media")
	}
}

type vtGatedAnswerMedia struct {
	*FakeMediaSession
	mu    sync.Mutex
	first func() bool
}

func (m *vtGatedAnswerMedia) Submit(command MediaCommand) bool {
	m.mu.Lock()
	first := m.first
	m.first = nil
	m.mu.Unlock()
	if first != nil && !first() {
		return false
	}
	return m.FakeMediaSession.Submit(command)
}

func TestConcurrentDirectAnswersWaitForBackendAcceptanceAndKeepTheirGeneration(t *testing.T) {
	for _, firstAccepted := range []bool{false, true} {
		for _, replacedWhilePending := range []bool{false, true} {
			reg := NewCallRegistry()
			peer, creator := lid("222222222222222"), lid("111111111111111")
			generation := reg.Insert(registrySession("PENDING-ANSWER"))
			fake, _ := NewFakeMediaSession(MediaSessionKey{CallID: "PENDING-ANSWER", Generation: generation})
			entered := make(chan struct{})
			release := make(chan struct{})
			gated := &vtGatedAnswerMedia{FakeMediaSession: fake, first: func() bool {
				close(entered)
				select {
				case <-release:
				case <-time.After(5 * time.Second):
				}
				return firstAccepted
			}}
			reg.mu.Lock()
			reg.inner["PENDING-ANSWER"].media = gated
			reg.mu.Unlock()
			firstDevice, secondDevice := withDevice(peer, 2), withDevice(peer, 3)
			firstDone := make(chan bool, 1)
			go func() {
				firstDone <- reg.AcceptDirectIfCurrent(context.Background(), "PENDING-ANSWER", generation, creator, firstDevice, vtAnswer(firstDevice))
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("first answer never reached the backend")
			}
			if _, ok := reg.AnsweringDeviceIfCurrent("PENDING-ANSWER", generation); ok {
				t.Fatal("the registry stays readable and exposes no provisional winner")
			}
			secondDone := make(chan bool, 1)
			go func() {
				secondDone <- reg.AcceptDirectIfCurrent(context.Background(), "PENDING-ANSWER", generation, creator, secondDevice, vtAnswer(secondDevice))
			}()
			select {
			case <-secondDone:
				t.Fatal("a contender must wait instead of being discarded")
			case <-time.After(50 * time.Millisecond):
			}
			var replacement *uint64
			if replacedWhilePending {
				current := reg.Insert(registrySession("PENDING-ANSWER"))
				replacementDevice := withDevice(peer, 4)
				if !reg.AcceptDirectIfCurrent(context.Background(), "PENDING-ANSWER", current, creator, replacementDevice, vtAnswer(replacementDevice)) {
					t.Fatal("a replacement has its own transition lock")
				}
				replacement = &current
			}
			close(release)
			if got := <-firstDone; got != (firstAccepted && replacement == nil) {
				t.Fatalf("first = %v (accepted=%v replaced=%v)", got, firstAccepted, replacedWhilePending)
			}
			if got := <-secondDone; got != (!firstAccepted && replacement == nil) {
				t.Fatalf("second = %v (accepted=%v replaced=%v)", got, firstAccepted, replacedWhilePending)
			}
			current, expected := generation, secondDevice
			if replacement != nil {
				current, expected = *replacement, withDevice(peer, 4)
			} else if firstAccepted {
				expected = firstDevice
			}
			if got, ok := reg.AnsweringDeviceIfCurrent("PENDING-ANSWER", current); !ok || got != expected {
				t.Fatalf("answering device = %v %v, want %v", got, ok, expected)
			}
			want := 0
			if firstAccepted || replacement == nil {
				want = 1
			}
			if got := len(fake.Record().Commands); got != want {
				t.Fatalf("only an accepted answer reaches its captured media: %d commands, want %d", got, want)
			}
		}
	}
}

func TestSignalingEventCommitSurvivesQueueBackpressure(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	events := NewBoundedMailbox[MediaEvent](1)
	ctl, _ := NewVideoControlChannel()
	reg.SetVideoChannels("CID", generation, events, ctl, func() {})
	event := PeerVideoStateChangedEvent{Source: lid("222222222222222"), CallCreator: lid("111111111111111"), State: signaling.VideoEnabled}
	permit, ok := reg.ReserveCallEvent("CID")
	if !ok {
		t.Fatal("first reservation")
	}
	if _, ok := reg.ReserveCallEvent("CID"); ok {
		t.Fatal("only one typed ack may own the signaling slot")
	}
	if !events.IsEmpty() {
		t.Fatal("reservation must not publish the event")
	}
	if err := events.TrySend(RelayAllocatedEvent{}); err != nil {
		t.Fatal("fill the queue while the typed ack is in flight")
	}
	if !permit.Send(event) {
		t.Fatal("permit send")
	}
	if got, err := events.TryRecv(); err != nil {
		t.Fatal(err)
	} else if _, ok := got.(PeerVideoStateChangedEvent); !ok {
		t.Fatalf("got %#v", got)
	}
	if _, ok := reg.ReserveCallEvent("CID"); ok {
		t.Fatal("publishing must not release the transition before its effects finish")
	}
	permit.Release()
	permit.Release()
	again, ok := reg.ReserveCallEvent("CID")
	if !ok {
		t.Fatal("released slot")
	}
	again.Release()
	if _, ok := reg.ReserveCallEvent("UNKNOWN"); ok {
		t.Fatal("unknown call")
	}
}

func TestPeerVideoEventAccountsForBothJIDsAndSurvivesCapacityOne(t *testing.T) {
	for _, capacity := range []int{1, 2} {
		reg := NewCallRegistry()
		generation := reg.Insert(registrySession("CID"))
		events := NewBoundedMailbox[MediaEvent](capacity)
		ctl, _ := NewVideoControlChannel()
		reg.SetVideoChannels("CID", generation, events, ctl, func() {})
		source, creator := lid(strings.Repeat("3", 64)), lid(strings.Repeat("4", 64))
		expectedHeap := jidHeapBytes(source) + jidHeapBytes(creator)
		orientation := uint8(2)
		sourced := PeerVideoStateChangedEvent{Source: source, CallCreator: creator, State: signaling.VideoStopped, Orientation: &orientation}
		if sourced.HeapBytes() != expectedHeap || expectedHeap <= 0 {
			t.Fatalf("heap bytes = %d, want %d", sourced.HeapBytes(), expectedHeap)
		}
		permit, ok := reg.ReserveCallEvent("CID")
		if !ok || !permit.Send(sourced) {
			t.Fatal("send")
		}
		got, err := events.TryRecv()
		if err != nil || got.(PeerVideoStateChangedEvent).Source != source || !events.IsEmpty() {
			t.Fatalf("got %#v %v", got, err)
		}
		permit.Release()
	}
}

func TestPeerUpgradeTokensRejectCancelRequestABA(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	first := vtRequestToken(t, reg, generation, signaling.VideoUpgradeRequestV2)
	if !reg.PeerVideoRequestIsCurrent("CID", first) {
		t.Fatal("first current")
	}
	if transition := reg.ApplyPeerVideoState("CID", generation, signaling.VideoUpgradeCancel); transition.Kind != PeerVideoApplied || !transition.TeardownLocal {
		t.Fatalf("cancel: %+v", transition)
	}
	second := vtRequestToken(t, reg, generation, signaling.VideoUpgradeRequestV2)
	if first == second {
		t.Fatal("fresh token")
	}
	if reg.PeerVideoRequestIsCurrent("CID", first) || !reg.PeerVideoRequestIsCurrent("CID", second) {
		t.Fatal("currency")
	}
	if reg.CompletePeerVideoRequest("CID", first) || !reg.PeerVideoRequestIsCurrent("CID", second) {
		t.Fatal("stale token completed")
	}
	if !reg.CompletePeerVideoRequest("CID", second) {
		t.Fatal("complete")
	}
	vtStates(t, reg, generation, signaling.VideoEnabled, signaling.VideoEnabled)
}

func TestDuplicatePeerRequestKeepsTheSameToken(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	if vtRequestToken(t, reg, generation, signaling.VideoUpgradeRequest) != vtRequestToken(t, reg, generation, signaling.VideoUpgradeRequestV2) {
		t.Fatal("duplicate request minted a new token")
	}
}

func TestStoppedIsDirectionalButDisabledIsAFullDowngrade(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	token := vtRequestToken(t, reg, generation, signaling.VideoUpgradeRequestV2)
	if !reg.CompletePeerVideoRequest("CID", token) {
		t.Fatal("complete")
	}
	if transition := reg.ApplyPeerVideoState("CID", generation, signaling.VideoStopped); transition.Kind != PeerVideoApplied || transition.TeardownLocal {
		t.Fatalf("stopped: %+v", transition)
	}
	vtStates(t, reg, generation, signaling.VideoEnabled, signaling.VideoStopped)
	if !vtIsVideo(t, reg) {
		t.Fatal("still video")
	}
	if transition := reg.ApplyPeerVideoState("CID", generation, signaling.VideoDisabled); transition.Kind != PeerVideoApplied || !transition.TeardownLocal {
		t.Fatalf("disabled: %+v", transition)
	}
	vtStates(t, reg, generation, signaling.VideoDisabled, signaling.VideoDisabled)
	if vtIsVideo(t, reg) {
		t.Fatal("full downgrade")
	}
}

func TestBeginRefusesAnUpgradeThePeerCannotAnswer(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	if reg.ApplyPeerVideoState("CID", generation, signaling.VideoPaused).Kind != PeerVideoApplied {
		t.Fatal("paused")
	}
	vtStates(t, reg, generation, signaling.VideoDisabled, signaling.VideoPaused)
	if _, ok := reg.BeginLocalVideoRequest("CID", generation); ok {
		t.Fatal("a paused peer is still video: the 11 would be ignored and the timeout would kill both directions")
	}
}

func TestReRequestRefusesWhenThePeerWentVideoMidHandshake(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	first, ok := reg.BeginLocalVideoRequest("CID", generation)
	if !ok {
		t.Fatal("begin on an audio call")
	}
	if reg.ApplyPeerVideoState("CID", generation, signaling.VideoPaused).Kind != PeerVideoApplied {
		t.Fatal("paused")
	}
	if _, _, ok := reg.ReRequestLocalVideo("CID", generation); ok {
		t.Fatal("re-asking an active peer is as unanswerable as asking")
	}
	if !reg.EndLocalVideoRequest("CID", generation, first) {
		t.Fatal("the refusal must not disturb the outstanding request")
	}
}

func TestAbortStandsDownOnlyOurDirectionAgainstAnActivePeer(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	epoch, ok := reg.BeginLocalVideoRequest("CID", generation)
	if !ok {
		t.Fatal("begin on an audio call")
	}
	if reg.AbortLocalVideoRequest("CID", generation, epoch+1) || reg.AbortLocalVideoRequest("CID", generation, epoch) {
		t.Fatal("abort without an active peer")
	}
	if reg.ApplyPeerVideoState("CID", generation, signaling.VideoPaused).Kind != PeerVideoApplied {
		t.Fatal("paused")
	}
	if !reg.AbortLocalVideoRequest("CID", generation, epoch) {
		t.Fatal("abort")
	}
	vtStates(t, reg, generation, signaling.VideoStopped, signaling.VideoPaused)
	if !vtIsVideo(t, reg) {
		t.Fatal("the peer's direction keeps the call video")
	}
	if reg.EndLocalVideoRequest("CID", generation, epoch) {
		t.Fatal("the genuine kill must find no outstanding request")
	}
}

func TestResumeReAddsAStoppedDirectionWithoutAHandshake(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	if !reg.StopLocalVideo("CID", generation) || reg.ApplyPeerVideoState("CID", generation, signaling.VideoEnabled).Kind != PeerVideoApplied {
		t.Fatal("setup")
	}
	vtStates(t, reg, generation, signaling.VideoStopped, signaling.VideoEnabled)
	if previous, ok := reg.ResumeLocalVideo("CID", generation); !ok || previous != signaling.VideoStopped {
		t.Fatalf("resume = %v %v", previous, ok)
	}
	vtStates(t, reg, generation, signaling.VideoEnabled, signaling.VideoEnabled)
	if !vtIsVideo(t, reg) {
		t.Fatal("video")
	}
}

func TestResumeReAddsAgainstAnyActivePeerDirection(t *testing.T) {
	for _, peer := range []signaling.VideoState{signaling.VideoPaused, signaling.VideoUnknownPeer} {
		reg := NewCallRegistry()
		generation := reg.Insert(registrySession("CID"))
		if reg.ApplyPeerVideoState("CID", generation, peer).Kind != PeerVideoApplied {
			t.Fatal("peer state")
		}
		if previous, ok := reg.ResumeLocalVideo("CID", generation); !ok || previous != signaling.VideoDisabled {
			t.Fatalf("%v: an active peer keeps the call video whatever it sends", peer)
		}
		vtStates(t, reg, generation, signaling.VideoEnabled, peer)
	}
}

func TestResumeRefusesWithoutAResumableDirection(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	if _, ok := reg.ResumeLocalVideo("CID", generation); ok {
		t.Fatal("audio-only")
	}
	epoch, ok := reg.BeginLocalVideoRequest("CID", generation)
	if !ok {
		t.Fatal("begin on an audio call")
	}
	if _, ok := reg.ResumeLocalVideo("CID", generation); ok {
		t.Fatal("in-flight upgrade")
	}
	if !reg.EndLocalVideoRequest("CID", generation, epoch) {
		t.Fatal("end")
	}
	token := vtRequestToken(t, reg, generation, signaling.VideoUpgradeRequestV2)
	if _, ok := reg.ResumeLocalVideo("CID", generation); ok {
		t.Fatal("pending peer request")
	}
	if !reg.CompletePeerVideoRequest("CID", token) {
		t.Fatal("complete")
	}
	if _, ok := reg.ResumeLocalVideo("CID", generation); ok {
		t.Fatal("already enabled")
	}
}

func TestRestoreReturnsAFailedResumeToItsPreviousDirection(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	if !reg.StopLocalVideo("CID", generation) || reg.ApplyPeerVideoState("CID", generation, signaling.VideoEnabled).Kind != PeerVideoApplied {
		t.Fatal("setup")
	}
	if previous, ok := reg.ResumeLocalVideo("CID", generation); !ok || previous != signaling.VideoStopped {
		t.Fatal("resume")
	}
	if !reg.RestoreSelfVideoState("CID", generation, signaling.VideoStopped) {
		t.Fatal("restore")
	}
	vtStates(t, reg, generation, signaling.VideoStopped, signaling.VideoEnabled)
	if !vtIsVideo(t, reg) {
		t.Fatal("video")
	}
	if reg.RestoreSelfVideoState("NOPE", generation, signaling.VideoStopped) {
		t.Fatal("unknown call")
	}
}

func TestReRequestMintsAFreshEpochWithoutLeavingRequestedState(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	if _, _, ok := reg.ReRequestLocalVideo("CID", generation); ok {
		t.Fatal("audio-only has nothing to re-request")
	}
	first, ok := reg.BeginLocalVideoRequest("CID", generation)
	if !ok {
		t.Fatal("begin")
	}
	previous, second, ok := reg.ReRequestLocalVideo("CID", generation)
	if !ok || previous == nil || *previous != first || first == second {
		t.Fatalf("re-request = %v %d %v", previous, second, ok)
	}
	if reg.EndLocalVideoRequest("CID", generation, first) {
		t.Fatal("stale epoch")
	}
	vtStates(t, reg, generation, signaling.VideoUpgradeRequestV2, signaling.VideoDisabled)
	if !reg.EndLocalVideoRequest("CID", generation, second) {
		t.Fatal("current epoch")
	}
}

func TestRollbackReRequestRestoresThePreviousEpochOnly(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	first, ok := reg.BeginLocalVideoRequest("CID", generation)
	if !ok {
		t.Fatal("begin")
	}
	previous, second, ok := reg.ReRequestLocalVideo("CID", generation)
	if !ok {
		t.Fatal("re-request")
	}
	if reg.RollbackReRequest("CID", generation, previous, first) || !reg.RollbackReRequest("CID", generation, previous, second) {
		t.Fatal("rollback")
	}
	if !reg.EndLocalVideoRequest("CID", generation, first) {
		t.Fatal("restored epoch")
	}
}

func TestLocalRequestTimeoutEpochCannotEndANewerRequest(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	first, ok := reg.BeginLocalVideoRequest("CID", generation)
	if !ok || !reg.EndLocalVideoRequest("CID", generation, first) {
		t.Fatal("first request")
	}
	second, ok := reg.BeginLocalVideoRequest("CID", generation)
	if !ok || first == second {
		t.Fatal("second request")
	}
	if reg.EndLocalVideoRequest("CID", generation, first) {
		t.Fatal("stale epoch")
	}
	vtStates(t, reg, generation, signaling.VideoUpgradeRequestV2, signaling.VideoDisabled)
	if !reg.EndLocalVideoRequest("CID", generation, second) {
		t.Fatal("current epoch")
	}
}

func TestCancellingALocalRequestIsAFullNativeDowngrade(t *testing.T) {
	reg := NewCallRegistry()
	session := registrySession("CID")
	session.IsVideo = true
	generation := reg.Insert(session)
	if !reg.StopLocalVideo("CID", generation) || reg.ApplyPeerVideoState("CID", generation, signaling.VideoStopped).Kind != PeerVideoApplied {
		t.Fatal("setup")
	}
	epoch, ok := reg.BeginLocalVideoRequest("CID", generation)
	if !ok || !reg.EndLocalVideoRequest("CID", generation, epoch) {
		t.Fatal("local request")
	}
	vtStates(t, reg, generation, signaling.VideoDisabled, signaling.VideoDisabled)
	if vtIsVideo(t, reg) {
		t.Fatal("full downgrade")
	}
}

func TestAPeerThatClearsTheMLowBitSelectsOpusForALiveCall(t *testing.T) {
	reg := NewCallRegistry()
	session := registrySession("CID")
	format := media.AudioFormatMLOW16kHz60ms
	session.AudioFormat = &format
	reg.Insert(session)
	if codec, ok := reg.PeerSelectedAudioCodec("CID", signaling.CapabilityClear); !ok || codec != media.AudioCodecOpus {
		t.Fatalf("clear = %v %v", codec, ok)
	}
	if _, ok := reg.PeerSelectedAudioCodec("CID", signaling.CapabilitySet); ok {
		t.Fatal("both sides asked for MLow, so nothing changes")
	}
	if _, ok := reg.PeerSelectedAudioCodec("CID", signaling.CapabilityUnknown); ok {
		t.Fatal("a peer that announced nothing resets nothing")
	}
}

func TestALocallyChosenOpusCallIsNeverPulledBackToMLow(t *testing.T) {
	reg := NewCallRegistry()
	session := registrySession("CID")
	format := media.AudioFormatOpus16kHz60ms
	session.AudioFormat = &format
	reg.Insert(session)
	for _, peer := range []signaling.CapabilityBit{signaling.CapabilitySet, signaling.CapabilityClear, signaling.CapabilityUnknown} {
		if _, ok := reg.PeerSelectedAudioCodec("CID", peer); ok {
			t.Fatalf("%v pulled an Opus call", peer)
		}
	}
}

func TestASupersededGenerationCannotStateACapabilityForItsReplacement(t *testing.T) {
	reg := NewCallRegistry()
	stale := reg.Insert(registrySession("CID"))
	device := withDevice(lid("222222222222222"), 2)
	current := reg.Insert(registrySession("CID"))
	if stale == current {
		t.Fatal("generations")
	}
	reg.NotePeerCapability("CID", stale, device, signaling.CapabilityClear)
	if got := reg.ResolvePeerCapability("CID", device, signaling.CapabilityUnknown); got != signaling.CapabilityUnknown {
		t.Fatalf("the replacement has heard nothing from this device: %v", got)
	}
	reg.NotePeerCapability("CID", current, device, signaling.CapabilityClear)
	if got := reg.ResolvePeerCapability("CID", device, signaling.CapabilityUnknown); got != signaling.CapabilityClear {
		t.Fatalf("live generation: %v", got)
	}
}

func TestAnAcceptWithoutACapabilityReadsTheSameDevicePreaccept(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	answering, sibling := withDevice(lid("222222222222222"), 2), withDevice(lid("222222222222222"), 3)
	reg.NotePeerCapability("CID", generation, answering, signaling.CapabilityClear)
	reg.NotePeerCapability("CID", generation, sibling, signaling.CapabilitySet)
	check := func(callID string, device types.JID, stated, want signaling.CapabilityBit) {
		t.Helper()
		if got := reg.ResolvePeerCapability(callID, device, stated); got != want {
			t.Fatalf("resolve(%s, %v, %v) = %v, want %v", callID, device, stated, got, want)
		}
	}
	check("CID", answering, signaling.CapabilityUnknown, signaling.CapabilityClear)
	check("CID", sibling, signaling.CapabilityUnknown, signaling.CapabilitySet)
	check("CID", answering, signaling.CapabilitySet, signaling.CapabilitySet)
	reg.NotePeerCapability("CID", generation, answering, signaling.CapabilityUnknown)
	check("CID", answering, signaling.CapabilityUnknown, signaling.CapabilityClear)
	check("CID", withDevice(lid("333333333333333"), 1), signaling.CapabilityUnknown, signaling.CapabilityUnknown)
	check("NOPE", answering, signaling.CapabilityUnknown, signaling.CapabilityUnknown)
}

func TestPeerCapabilityIsBoundedPerCall(t *testing.T) {
	reg := NewCallRegistry()
	generation := reg.Insert(registrySession("CID"))
	for device := uint16(1); device <= PeerCapabilityDeviceCap+1; device++ {
		reg.NotePeerCapability("CID", generation, withDevice(lid("222222222222222"), device), signaling.CapabilityClear)
	}
	if got := reg.ResolvePeerCapability("CID", withDevice(lid("222222222222222"), PeerCapabilityDeviceCap), signaling.CapabilityUnknown); got != signaling.CapabilityClear {
		t.Fatalf("within the cap: %v", got)
	}
	if got := reg.ResolvePeerCapability("CID", withDevice(lid("222222222222222"), PeerCapabilityDeviceCap+1), signaling.CapabilityUnknown); got != signaling.CapabilityUnknown {
		t.Fatalf("beyond the cap: %v", got)
	}
}

func TestACallWithNoNegotiatedFormatSelectsNothing(t *testing.T) {
	reg := NewCallRegistry()
	reg.Insert(registrySession("CID"))
	if _, ok := reg.PeerSelectedAudioCodec("CID", signaling.CapabilityClear); ok {
		t.Fatal("no format")
	}
	if _, ok := reg.PeerSelectedAudioCodec("UNKNOWN", signaling.CapabilityClear); ok {
		t.Fatal("unknown call")
	}
}

func TestGroupStateIsADeepClone(t *testing.T) {
	reg := NewCallRegistry()
	reg.Insert(registrySession("GROUP-CALL"))
	update := registryGroupUpdate(1)
	update.Relay = vtGroupRelay(1)
	if reg.ApplyGroupUpdate(update) != signaling.GroupStateApplied {
		t.Fatal("roster")
	}
	read := reg.GroupState("GROUP-CALL")
	read.SetRaisedHand(lid("111111111111111"), true)
	*read.Snapshot().Relay.TransactionID = 99
	read.Snapshot().Relay.Key[0] = 0
	held := reg.GroupState("GROUP-CALL")
	if len(held.RaisedHands()) != 0 || *held.Snapshot().Relay.TransactionID != 1 || held.Snapshot().Relay.Key[0] != 7 {
		t.Fatal("a returned group state shares storage with the registry")
	}
}
