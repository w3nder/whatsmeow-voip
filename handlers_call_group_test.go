package voip

import (
	"context"
	"reflect"
	"strconv"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func connectedState() *string {
	state := "connected"
	return &state
}

func rosterMember(jid types.JID, connected bool, devices ...types.JID) signaling.GroupCallParticipant {
	group := make([]signaling.GroupCallDevice, 0, len(devices))
	for _, device := range devices {
		group = append(group, signaling.NewGroupCallDevice(device))
	}
	member := signaling.NewGroupCallParticipant(jid, group)
	if connected {
		member.State = connectedState()
	}
	return member
}

func groupSnapshot(callID string, creator types.JID, transactionID uint32, mediaKind string, participants ...signaling.GroupCallParticipant) signaling.GroupCallUpdate {
	return signaling.GroupCallUpdate{
		CallID: callID, CallCreator: creator, TransactionID: transactionID, Media: mediaKind,
		ConnectedLimit: 32, Joinable: true, AVUpgradable: true, Participants: participants,
	}
}

func groupInfoChild(transactionID, connectedLimit string, extra waBinary.Attrs, users ...waBinary.Node) waBinary.Node {
	attrs := waBinary.Attrs{"transaction-id": transactionID, "connected-limit": connectedLimit, "media": "audio", "joinable": "1"}
	for key, value := range extra {
		attrs[key] = value
	}
	return waBinary.Node{Tag: "group_info", Attrs: attrs, Content: users}
}

func groupUser(jid, device types.JID, pid string) waBinary.Node {
	return waBinary.Node{Tag: "user", Attrs: waBinary.Attrs{"jid": jid, "state": "connected"}, Content: []waBinary.Node{
		{Tag: "device", Attrs: waBinary.Attrs{"jid": device, "pid": pid}},
	}}
}

func activeGroupOfferStanza(connectedLimit string) *waBinary.Node {
	caller := fakeCallerLID()
	return callStanza(caller, "STANZA-GROUP", nil, waBinary.Node{
		Tag:   "offer",
		Attrs: waBinary.Attrs{"call-creator": caller, "call-id": "GROUP-CALL", "joinable": "1"},
		Content: []waBinary.Node{
			opusAudio("16000"),
			{Tag: "net", Attrs: waBinary.Attrs{"medium": "2"}},
			groupInfoChild("7", connectedLimit, waBinary.Attrs{"rekey": "0"}, groupUser(caller, withDevice(caller, 1), "4")),
		},
	})
}

func activeGroupUpdateStanza(transactionID uint32) *waBinary.Node {
	caller := fakeCallerLID()
	tx := strconv.FormatUint(uint64(transactionID), 10)
	return callStanza(caller, "STANZA-GROUP-UPDATE-"+tx, nil, waBinary.Node{
		Tag:     "group_update",
		Attrs:   waBinary.Attrs{"call-id": "GROUP-CALL", "call-creator": caller},
		Content: []waBinary.Node{groupInfoChild(tx, "32", waBinary.Attrs{"rekey": "0"}, groupUser(caller, withDevice(caller, 1), "4"))},
	})
}

func raiseHandChild(callID string, creator types.JID) waBinary.Node {
	return waBinary.Node{
		Tag:     "user_action",
		Attrs:   waBinary.Attrs{"call-id": callID, "call-creator": creator, "action": "raise_hand"},
		Content: []waBinary.Node{{Tag: "raise_hand", Attrs: waBinary.Attrs{"raise-hand-state": "1"}}},
	}
}

func groupVideoChild(callID string, creator types.JID, state, orientation string) waBinary.Node {
	attrs := waBinary.Attrs{"call-id": callID, "call-creator": creator, "state": state}
	if orientation != "" {
		attrs["device_orientation"] = orientation
	}
	return waBinary.Node{Tag: "video", Attrs: attrs}
}

type doneProbe struct {
	context.Context
	called chan struct{}
}

func newDoneProbe() *doneProbe {
	return &doneProbe{Context: context.Background(), called: make(chan struct{}, 1)}
}

func (p *doneProbe) Done() <-chan struct{} {
	select {
	case p.called <- struct{}{}:
	default:
	}
	return p.Context.Done()
}

func TestTimestamplessRekeyDecryptsAndReachesGroupMedia(t *testing.T) {
	ctx := context.Background()
	creator := fakeCallerLID()
	senderJID := withDevice(creator, 1)
	recipientJID := withDevice(handlerPeerLID(), 2)
	receiver := newSignalPeer(recipientJID, 22)
	sender := newSignalPeer(senderJID, 11)
	sender.processBundle(t, receiver)
	client := NewClient(receiver.host, ClientOptions{})

	const callID = "REKEY-NO-T"
	registry := client.CallRegistry()
	generation, applied, ok := registry.InsertCallLinkChecked(signaling.NewOutgoingCallSession(callID, callServiceTestJID(callID), creator))
	if !ok {
		t.Fatalf("call link %v", applied)
	}
	rx := engine.NewBoundedMailbox[engine.GroupControl](4)
	if !registry.SetGroupControlSender(callID, generation, nil, rx) {
		t.Fatal("group control sender")
	}
	for _, transactionID := range []uint32{7, 8} {
		key := make([]byte, 32)
		for i := range key {
			key[i] = byte(transactionID)
		}
		padded := encodeCallKey(key)
		keys, err := sender.host.EncryptKnownCallKeys(ctx, []types.JID{recipientJID}, nil, padded)
		if err != nil {
			t.Fatal(err)
		}
		deviceKey := keys.DeviceKeys[0]
		stanza := &waBinary.Node{
			Tag:   "call",
			Attrs: waBinary.Attrs{"from": senderJID, "id": "REKEY-" + strconv.Itoa(int(transactionID))},
			Content: []waBinary.Node{{
				Tag:   "enc_rekey",
				Attrs: waBinary.Attrs{"call-id": callID, "call-creator": creator, "transaction-id": strconv.Itoa(int(transactionID))},
				Content: []waBinary.Node{
					{Tag: "encopt", Attrs: waBinary.Attrs{"keygen": "2"}},
					{Tag: "enc", Attrs: waBinary.Attrs{"type": deviceKey.EncType, "v": "2"}, Content: deviceKey.Ciphertext},
				},
			}},
		}
		malformed := *stanza
		malformed.Attrs = waBinary.Attrs{"from": senderJID, "id": stanza.Attrs["id"], "t": "invalid"}
		client.HandleCallStanza(ctx, &malformed)
		if _, err := rx.TryRecv(); err == nil {
			t.Fatal("invalid t must not rotate keys")
		}
		client.HandleCallStanza(ctx, stanza)
		control, err := rx.TryRecv()
		if err != nil {
			t.Fatalf("rekey reached media: %v", err)
		}
		epoch, ok := control.(engine.GroupRawEpochControl)
		if !ok {
			t.Fatalf("expected a media epoch, got %T", control)
		}
		if epoch.Epoch.TransactionID != transactionID {
			t.Fatalf("transaction %d", epoch.Epoch.TransactionID)
		}
		if !reflect.DeepEqual(epoch.Epoch, engine.NewGroupRawEpoch(transactionID, key)) {
			t.Fatal("the decrypted epoch is the encrypted call key")
		}
	}
	registry.RemoveIfCurrent(callID, generation)
}

func TestDecryptedEpochIsCommittedWhenRegistrationOvertakesPendingBuffering(t *testing.T) {
	client, _, _ := newSendingClient()
	creator := fakeCallerLID()
	sender := withDevice(creator, 1)
	const callID = "CALL-LINK-EPOCH-RACE"
	registry := client.CallRegistry()
	generation, _, ok := registry.InsertCallLinkChecked(signaling.NewOutgoingCallSession(callID, callServiceTestJID(callID), creator))
	if !ok {
		t.Fatal("registration won while Signal decryption was in flight")
	}
	rekey := &signaling.GroupCallEncRekey{CallID: callID, CallCreator: creator, TransactionID: 7, KeyGeneration: 2, EncryptionType: "msg", EncryptionVersion: 2, Ciphertext: []byte{0xff}}
	rawEpoch := make([]byte, 32)
	for i := range rawEpoch {
		rawEpoch[i] = 7
	}
	if client.BufferPendingCallLinkEpoch(callID, rekey.CallCreator, sender, rekey.TransactionID, rawEpoch).SuppressesDispatch() {
		t.Fatal("the published generation must win before the pending buffer can retain the key")
	}
	client.applyCurrentDecryptedGroupEpoch(context.Background(), rekey, sender, rawEpoch)
	if tx, ok := registry.PendingGroupEpochTransactionIfCurrent(callID, generation); !ok || tx != 7 {
		t.Fatalf("the already decrypted key must reach the generation: %d %v", tx, ok)
	}
	registry.RemoveIfCurrent(callID, generation)
}

func TestWaitingRoomUpdateRechecksAGenerationPublishedDuringRegistration(t *testing.T) {
	client, _, _ := newSendingClient()
	creator := fakeCallerLID()
	const callID = "CALL-LINK-RACE"
	registry := client.CallRegistry()
	generation, _, ok := registry.InsertCallLinkChecked(signaling.NewOutgoingCallSession(callID, callServiceTestJID(callID), creator))
	if !ok {
		t.Fatal("valid call-link session")
	}
	tx := uint32(2)
	room := &signaling.WaitingRoom{CallID: callID, CallCreator: creator, LinkToken: "TEST-CALL-LINK", Media: signaling.CallLinkAudio, Enabled: true, IsAdmin: true, TransactionID: &tx}
	call := signaling.NewIncomingCallForTest(callServiceTestJID(callID), "WAITING-ROOM-RACE", time.Unix(1766847151, 0), signaling.WaitingRoomUpdateAction{Room: room})
	participant := withDevice(creator, 1)
	call.Participant = &participant
	if !client.applyCurrentWaitingRoomUpdate(context.Background(), room, &call) {
		t.Fatal("the update applies")
	}
	state := registry.GroupStateIfCurrent(callID, generation)
	if state == nil || state.WaitingRoom() == nil || state.WaitingRoom().TransactionID == nil || *state.WaitingRoom().TransactionID != 2 || !state.WaitingRoom().IsAdmin {
		t.Fatal("the update must apply to the generation that appeared after the initial lookup")
	}
	registry.RemoveIfCurrent(callID, generation)
}

func TestTypedControlAfterUnknownChildSuppressesTheGenericAck(t *testing.T) {
	client, host, _ := newSendingClient()
	creator := fakeCallerLID()
	stanza := callStanza(creator, "FORWARD-COMPAT-CONTROL", nil, waBinary.Node{Tag: "future_call_action"}, raiseHandChild("GROUP-CALL", creator))
	if !client.HandleCallStanza(context.Background(), stanza) {
		t.Fatal("a known typed control after a future child must suppress the generic ACK")
	}
	for _, node := range host.sentNodes() {
		if node.Tag == "ack" {
			if node.Attrs["type"] != "user_action" {
				t.Fatalf("ack type %v", node.Attrs["type"])
			}
			return
		}
	}
	t.Fatal("typed control ACK")
}

func TestRoutedGroupControlRejectsSenderOutsideAuthoritativeRoster(t *testing.T) {
	client, _, log := newSendingClient()
	creator := fakeCallerLID()
	registry := client.CallRegistry()
	session := signaling.NewOutgoingCallSession("GROUP-CALL", callServiceTestJID("GROUP-CALL"), creator)
	session.IsVideo = true
	generation := registry.Insert(session)
	if applied := registry.ApplyGroupUpdate(groupSnapshot("GROUP-CALL", creator, 1, "video", rosterMember(creator, false, withDevice(creator, 1)))); applied != signaling.GroupStateApplied {
		t.Fatalf("apply %v", applied)
	}
	outsider := lidJID("999999999999999", 9)
	stanza := callStanza(callServiceTestJID("GROUP-CALL"), "UNAUTHORIZED-CONTROL", waBinary.Attrs{"participant": outsider}, raiseHandChild("GROUP-CALL", creator))
	if !client.HandleCallStanza(context.Background(), stanza) {
		t.Fatal("the typed control must still receive its typed ACK")
	}
	if hands := registry.GroupState("GROUP-CALL").RaisedHands(); len(hands) != 0 {
		t.Fatalf("raised hands %v", hands)
	}
	if events := log.all(); len(events) != 0 {
		t.Fatalf("an unauthorized control must not reach the public event bus: %v", events)
	}
	video := callStanza(callServiceTestJID("GROUP-CALL"), "UNAUTHORIZED-VIDEO", waBinary.Attrs{"participant": outsider}, groupVideoChild("GROUP-CALL", creator, "0", ""))
	client.HandleCallStanza(context.Background(), video)
	self, peer, ok := registry.VideoStates("GROUP-CALL", generation)
	if !ok || self != signaling.VideoEnabled || peer != signaling.VideoEnabled {
		t.Fatalf("an outsider must not disable the group video plane: %v %v %v", self, peer, ok)
	}
	if events := log.all(); len(events) != 0 {
		t.Fatalf("unauthorized video state must not reach the public event bus: %v", events)
	}
	registry.RemoveIfCurrent("GROUP-CALL", generation)
}

func TestRemoteScreenShareStartIsRejectedForAnAudioOnlyGroup(t *testing.T) {
	client, _, log := newSendingClient()
	creator := fakeCallerLID()
	participant := handlerPeerLID()
	participantDevice := withDevice(participant, 2)
	const callID = "AUDIO-GROUP-CALL"
	registry := client.CallRegistry()
	generation := registry.Insert(signaling.NewOutgoingCallSession(callID, callServiceTestJID(callID), creator))
	if applied := registry.ApplyGroupUpdate(groupSnapshot(callID, creator, 1, "audio",
		rosterMember(creator, true, withDevice(creator, 1)),
		rosterMember(participant, true, participantDevice))); applied != signaling.GroupStateApplied {
		t.Fatalf("apply %v", applied)
	}
	stanza := callStanza(callServiceTestJID(callID), "AUDIO-GROUP-SCREEN-SHARE", waBinary.Attrs{"participant": participantDevice}, waBinary.Node{
		Tag:   signaling.ActionScreenShare.String(),
		Attrs: waBinary.Attrs{"call-id": callID, "call-creator": creator, "screenshare_state": "1", "version": "2", "screen_share_id": "7"},
	})
	if !client.HandleCallStanza(context.Background(), stanza) {
		t.Fatal("the typed control must still receive its ACK")
	}
	if shares := registry.GroupStateIfCurrent(callID, generation).ScreenShares(); len(shares) != 0 {
		t.Fatalf("an audio-only roster must not retain a remote screen-share start: %v", shares)
	}
	if events := log.all(); len(events) != 0 {
		t.Fatalf("the rejected screen-share start must not reach the public event bus: %v", events)
	}
	registry.RemoveIfCurrent(callID, generation)
}

func TestRoutedGroupVideoIsParticipantScopedAndCanonicalizesAPnAlias(t *testing.T) {
	client, _, _ := newSendingClient()
	creator := fakeCallerLID()
	participant := handlerPeerLID()
	participantPN := types.NewJID("12025550112", types.DefaultUserServer)
	registry := client.CallRegistry()
	session := signaling.NewOutgoingCallSession("GROUP-CALL", callServiceTestJID("GROUP-CALL"), creator)
	session.IsVideo = true
	generation := registry.Insert(session)
	peer := rosterMember(participant, true, withDevice(participant, 2), withDevice(participant, 3))
	peer.PN = &participantPN
	if applied := registry.ApplyGroupUpdate(groupSnapshot("GROUP-CALL", creator, 1, "video", rosterMember(creator, false, withDevice(creator, 1)), peer)); applied != signaling.GroupStateApplied {
		t.Fatalf("apply %v", applied)
	}
	events := engine.NewUnboundedMailbox[engine.MediaEvent]()
	control, controls := engine.NewVideoControlChannel()
	registry.SetVideoChannels("GROUP-CALL", generation, events, control, func() {})
	stanza := callStanza(callServiceTestJID("GROUP-CALL"), "PN-ORIENTATION", waBinary.Attrs{"participant": participantPN}, groupVideoChild("GROUP-CALL", creator, "0", "3"))
	if !client.HandleCallStanza(context.Background(), stanza) {
		t.Fatal("the typed video ack suppresses the generic ack")
	}
	self, peerState, ok := registry.VideoStates("GROUP-CALL", generation)
	if !ok || self != signaling.VideoEnabled || peerState != signaling.VideoEnabled {
		t.Fatal("one participant's disabled state must not downgrade the whole group")
	}
	if snapshot, ok := registry.Snapshot("GROUP-CALL"); !ok || !snapshot.IsVideo {
		t.Fatal("participant signaling must not tear down the local group video plane")
	}
	event, err := events.TryRecv()
	changed, isChanged := event.(engine.PeerVideoStateChangedEvent)
	if err != nil || !isChanged || changed.Source != participantPN || changed.CallCreator != fakeCallerLID() ||
		changed.State != signaling.VideoDisabled || changed.Orientation == nil || *changed.Orientation != 3 || changed.UpgradeToken != nil {
		t.Fatalf("event %#v %v", event, err)
	}
	if _, err := events.TryRecv(); err == nil {
		t.Fatal("groups must not emit the call-wide legacy event")
	}
	got := drainControls(controls)
	if !hasControl(got, engine.SetParticipantOrientationControl(participant, 3)) {
		t.Fatalf("video orientation must be keyed by the roster LID, not the routed PN alias: %v", got)
	}
	if hasControl(got, engine.SimpleVideoControl(engine.VideoControlDisable)) {
		t.Fatal("participant signaling cannot disable the call-wide video plane")
	}
	routedDevice := withDevice(participant, 3)
	stanza = callStanza(callServiceTestJID("GROUP-CALL"), "DEVICE-ORIENTATION", waBinary.Attrs{"participant": routedDevice}, groupVideoChild("GROUP-CALL", fakeCallerLID(), "0", "1"))
	client.HandleCallStanza(context.Background(), stanza)
	deviceControls := drainControls(controls)
	event, err = events.TryRecv()
	changed, isChanged = event.(engine.PeerVideoStateChangedEvent)
	if err != nil || !isChanged || changed.Source != routedDevice || changed.State != signaling.VideoDisabled ||
		changed.Orientation == nil || *changed.Orientation != 1 || changed.UpgradeToken != nil {
		t.Fatalf("event %#v %v", event, err)
	}
	if _, err := events.TryRecv(); err == nil {
		t.Fatal("exactly one participant event")
	}
	if !hasControl(deviceControls, engine.SetParticipantOrientationControl(routedDevice, 1)) {
		t.Fatalf("a routed device control must not overwrite its sibling's orientation: %v", deviceControls)
	}
}

func TestGroupVideoReauthorizesTheSenderAfterTheTypedAck(t *testing.T) {
	client, _, log, transport := newBlockingSendingClient()
	creator := fakeCallerLID()
	participant := withDevice(handlerPeerLID(), 2)
	registry := client.CallRegistry()
	session := signaling.NewOutgoingCallSession("GROUP-CALL", callServiceTestJID("GROUP-CALL"), creator)
	session.IsVideo = true
	generation := registry.Insert(session)
	creatorMember := rosterMember(creator, true, withDevice(creator, 1))
	if applied := registry.ApplyGroupUpdate(groupSnapshot("GROUP-CALL", creator, 1, "video", creatorMember, rosterMember(participant.ToNonAD(), true, participant))); applied != signaling.GroupStateApplied {
		t.Fatalf("apply %v", applied)
	}
	control, controls := engine.NewVideoControlChannel()
	registry.SetVideoChannels("GROUP-CALL", generation, engine.NewUnboundedMailbox[engine.MediaEvent](), control, func() {})
	stanza := callStanza(callServiceTestJID("GROUP-CALL"), "REMOVED-DURING-VIDEO-ACK", waBinary.Attrs{"participant": participant}, groupVideoChild("GROUP-CALL", creator, "0", "3"))
	done := handleAsync(client, context.Background(), stanza)
	transport.waitStarted(t, done)
	if applied := registry.ApplyGroupUpdate(groupSnapshot("GROUP-CALL", creator, 2, "video", creatorMember)); applied != signaling.GroupStateApplied {
		t.Fatalf("apply %v", applied)
	}
	transport.releaseOne()
	if !awaitHandled(t, done) {
		t.Fatal("the typed ack suppresses the generic ack")
	}
	for _, control := range drainControls(controls) {
		if control.Kind == engine.VideoControlSetParticipantOrientation {
			t.Fatal("a sender removed while the ACK is in flight cannot publish video controls")
		}
	}
	if events := log.all(); len(events) != 0 {
		t.Fatalf("a removed sender cannot reach the public event bus after the ACK: %v", events)
	}
}

func TestRoutedGroupSnapshotsRejectNonCreatorRosterWritesAndOutsiders(t *testing.T) {
	client, _, log := newSendingClient()
	creator := fakeCallerLID()
	registry := client.CallRegistry()
	generation, _, ok := registry.InsertCallLinkChecked(signaling.NewOutgoingCallSession("GROUP-CALL", callServiceTestJID("GROUP-CALL"), creator))
	if !ok {
		t.Fatal("valid call-link session")
	}
	participant := withDevice(handlerPeerLID(), 2)
	if applied := registry.ApplyGroupUpdate(groupSnapshot("GROUP-CALL", creator, 1, "audio",
		rosterMember(creator, false, withDevice(creator, 1)),
		rosterMember(participant.ToNonAD(), false, participant))); applied != signaling.GroupStateApplied {
		t.Fatalf("apply %v", applied)
	}
	tx := uint32(1)
	if applied := registry.ApplyWaitingRoom(signaling.WaitingRoom{CallID: "GROUP-CALL", CallCreator: creator, LinkToken: "TEST-CALL-LINK", Media: signaling.CallLinkAudio, Enabled: true, IsAdmin: true, TransactionID: &tx}); applied != signaling.GroupStateApplied {
		t.Fatalf("waiting room %v", applied)
	}
	outsider := lidJID("999999999999999", 9)
	update := callStanza(callServiceTestJID("GROUP-CALL"), "UNAUTHORIZED-GROUP-SNAPSHOT", waBinary.Attrs{"participant": participant}, waBinary.Node{
		Tag:     "group_update",
		Attrs:   waBinary.Attrs{"call-id": "GROUP-CALL", "call-creator": creator},
		Content: []waBinary.Node{groupInfoChild("2", "32", nil, groupUser(outsider.ToNonAD(), outsider, "9"))},
	})
	client.HandleCallStanza(context.Background(), update)
	if snapshot := registry.GroupState("GROUP-CALL").Snapshot(); snapshot == nil || snapshot.TransactionID != 1 {
		t.Fatal("a connected participant must not replace the creator-authoritative roster")
	}
	room := callStanza(callServiceTestJID("GROUP-CALL"), "UNAUTHORIZED-WAITING-SNAPSHOT", waBinary.Attrs{"participant": participant}, waBinary.Node{
		Tag:   "waiting_room_update",
		Attrs: waBinary.Attrs{"call-id": "GROUP-CALL", "call-creator": creator},
		Content: []waBinary.Node{{Tag: "waiting_room", Attrs: waBinary.Attrs{
			"call-id": "GROUP-CALL", "call-creator": creator, "link-token": "TEST-CALL-LINK", "media": "audio",
			"enabled": "1", "is_admin": "1", "transaction-id": "2",
		}}},
	})
	client.HandleCallStanza(context.Background(), room)
	if current := registry.GroupState("GROUP-CALL").WaitingRoom(); current == nil || current.TransactionID == nil || *current.TransactionID != 1 {
		t.Fatal("a connected non-creator must not replace the waiting-room state")
	}
	if events := log.all(); len(events) != 0 {
		t.Fatalf("unauthorized snapshots must not reach the public event bus: %v", events)
	}
	registry.RemoveIfCurrent("GROUP-CALL", generation)
}

func TestQueuedGroupTransitionCannotCommitToAReplacementGeneration(t *testing.T) {
	client, _, _ := newSendingClient()
	const callID = "GROUP-LOCK-GENERATION"
	creator := fakeCallerLID()
	registry := client.CallRegistry()
	stale := registry.Insert(signaling.NewOutgoingCallSession(callID, callServiceTestJID(callID), creator))
	lock, ok := registry.GroupTransitionLock(callID, stale)
	if !ok || !lock.Lock(nil) {
		t.Fatal("stale generation lock")
	}
	update := callStanza(creator, "STALE-GROUP-UPDATE", nil, waBinary.Node{
		Tag:   "group_update",
		Attrs: waBinary.Attrs{"call-id": callID, "call-creator": creator},
		Content: []waBinary.Node{{
			Tag:     "group_info",
			Attrs:   waBinary.Attrs{"transaction-id": "2", "media": "audio", "connected-limit": "32"},
			Content: []waBinary.Node{groupUser(creator, withDevice(creator, 1), "1")},
		}},
	})
	probe := newDoneProbe()
	done := handleAsync(client, probe, update)
	select {
	case <-probe.called:
	case <-time.After(2 * time.Second):
		t.Fatal("handler must retain the stale transition lock")
	}
	replacement := registry.Insert(signaling.NewOutgoingCallSession(callID, callServiceTestJID(callID), creator))
	if replacement == stale {
		t.Fatal("replacement generation")
	}
	lock.Unlock()
	awaitHandled(t, done)
	if registry.GroupStateIfCurrent(callID, replacement) != nil {
		t.Fatal("a transition queued on the removed lock must not mutate the replacement")
	}
	registry.RemoveIfCurrent(callID, replacement)
}

func TestRelayOnlyUpdateDoesNotReplayAnOldRekeyRequest(t *testing.T) {
	client, host, _ := newSendingClient()
	host.noOwnLID.Store(true)
	registry := client.CallRegistry()
	creator := fakeCallerLID()
	const callID = "RELAY-ONLY-EPOCH"
	initial := groupSnapshot(callID, creator, 15, "audio")
	session := signaling.NewOutgoingCallSession(callID, callServiceTestJID(callID), creator)
	session.Group = &initial
	generation, _, ok := registry.InsertGroupChecked(session)
	if !ok {
		t.Fatal("group")
	}
	older := groupSnapshot(callID, creator, 13, "audio")
	older.RekeyRequested = true
	relayTx, selfPID, tagLen, port := uint32(1), uint32(0), uint32(4), uint16(3478)
	ipv4 := "203.0.113.7"
	older.Relay = &signaling.GroupCallRelay{
		TransactionID: &relayTx, SelfPID: &selfPID, UUID: "TEST-RELAY", ParticipantUUID: "TEST-PARTICIPANT",
		WarpMITagLen: &tagLen, Key: make([]byte, 32), Tokens: [][]byte{make([]byte, 16)},
		Endpoints: []signaling.GroupCallRelayEndpoint{{RelayID: 1, RelayName: "test-relay", IPv4: &ipv4, Port: &port}},
	}
	call := signaling.NewIncomingCallForTest(creator, "RELAY-ONLY-STANZA", time.Unix(1_700_000_000, 0), signaling.GroupUpdateAction{Update: &older})
	if !client.applyGroupControl(context.Background(), &call, generation) {
		t.Fatal("relay adoption applies")
	}
	if current, ok := registry.GenerationOf(callID); !ok || current != generation {
		t.Fatal("relay adoption is not a new epoch request; missing own LID must never enter fanout teardown")
	}
	committed := registry.GroupStateIfCurrent(callID, generation).Snapshot()
	if committed.TransactionID != 15 || committed.Relay == nil {
		t.Fatalf("committed %+v", committed)
	}
	if _, ok := registry.PendingGroupEpochTransactionIfCurrent(callID, generation); ok {
		t.Fatal("no epoch is pending")
	}
	registry.RemoveIfCurrent(callID, generation)
}

func TestRekeyGroupUpdateIsAcknowledgedBeforeEpochFanout(t *testing.T) {
	client, host, _, transport := newBlockingSendingClient()
	creator := fakeCallerLID()
	const callID = "GROUP-REKEY-ACK"
	registry := client.CallRegistry()
	generation := registry.Insert(signaling.NewOutgoingCallSession(callID, callServiceTestJID(callID), creator))
	if applied := registry.ApplyGroupUpdate(groupSnapshot(callID, creator, 1, "audio")); applied != signaling.GroupStateApplied {
		t.Fatalf("apply %v", applied)
	}
	stanza := callStanza(creator, "GROUP-REKEY-ACK-STANZA", nil, waBinary.Node{
		Tag:     "group_update",
		Attrs:   waBinary.Attrs{"call-id": callID, "call-creator": creator},
		Content: []waBinary.Node{groupInfoChild("2", "32", waBinary.Attrs{"rekey": "1"})},
	})
	done := handleAsync(client, context.Background(), stanza)
	transport.waitStarted(t, done)
	if snapshot := registry.GroupStateIfCurrent(callID, generation).Snapshot(); snapshot == nil || snapshot.TransactionID != 1 {
		t.Fatal("the transport ACK must start before the roster commit and epoch fanout")
	}
	transport.releaseOne()
	if !awaitHandled(t, done) {
		t.Fatal("the router must not send a duplicate generic ACK")
	}
	if acked := host.ackedNodes(); len(acked) != 1 || acked[0].Attrs["id"] != "GROUP-REKEY-ACK-STANZA" {
		t.Fatalf("acked %v", acked)
	}
	if snapshot := registry.GroupStateIfCurrent(callID, generation).Snapshot(); snapshot == nil || snapshot.TransactionID != 2 {
		t.Fatal("the roster commits after the ack")
	}
	if tx, ok := registry.PendingGroupEpochTransactionIfCurrent(callID, generation); !ok || tx != 2 {
		t.Fatalf("the requested epoch must still commit after the early transport receipt: %d %v", tx, ok)
	}
	registry.RemoveIfCurrent(callID, generation)
}

func TestTransactionZeroAckRekeyIsAnsweredByTheFirstFreshRoster(t *testing.T) {
	client, _, _ := newSendingClient()
	creator := fakeCallerLID()
	const callID = "TX0-ACK-REKEY"
	registry := client.CallRegistry()
	generation := registry.Insert(signaling.NewOutgoingCallSession(callID, callServiceTestJID(callID), creator))
	ack := groupSnapshot(callID, creator, 0, "audio")
	ack.ConnectedLimit = 0
	ack.RekeyRequested = true
	if applied := registry.ApplyInitialOfferAckIfCurrent(ack, generation); applied != signaling.GroupStateApplied {
		t.Fatalf("ack %v", applied)
	}
	ordered := groupSnapshot(callID, creator, 2, "audio")
	call := signaling.NewIncomingCallForTest(creator, "TX0-ACK-REKEY-STANZA", time.Unix(1_700_000_000, 0), signaling.GroupUpdateAction{Update: &ordered})
	if !client.applyGroupControl(context.Background(), &call, generation) {
		t.Fatal("the ordered roster applies")
	}
	if snapshot := registry.GroupStateIfCurrent(callID, generation).Snapshot(); snapshot == nil || snapshot.TransactionID != 2 {
		t.Fatal("the ordered roster committed normally")
	}
	if tx, ok := registry.PendingGroupEpochTransactionIfCurrent(callID, generation); !ok || tx != 2 {
		t.Fatalf("this roster answered the ack's outstanding request although its own flag is false: %d %v", tx, ok)
	}
	if registry.TakeGroupRekeyRequestIfCurrent(callID, generation) {
		t.Fatal("the request was consumed by the roster that answered it")
	}
	registry.RemoveIfCurrent(callID, generation)
}

func TestInitialGroupControlWaitsInABoundedBufferForItsOffer(t *testing.T) {
	client, _, _ := newSendingClient()
	client.HandleCallStanza(context.Background(), activeGroupUpdateStanza(8))
	registry := client.CallRegistry()
	if _, ok := registry.GenerationOf("GROUP-CALL"); ok {
		t.Fatal("a control cannot fabricate a call before its offer")
	}
	if entries := registry.MemoryStats().Entries; entries != 1 {
		t.Fatalf("the control must be retained as bounded registry state, not a waiting task: %d", entries)
	}
	client.HandleCallStanza(context.Background(), activeGroupOfferStanza("32"))
	if snapshot := registry.GroupState("GROUP-CALL").Snapshot(); snapshot == nil || snapshot.TransactionID != 8 {
		t.Fatal("the control that overtook registration must apply after the matching offer")
	}
}

func TestGroupUpdatedEventCarriesTheCommittedInheritedSnapshot(t *testing.T) {
	client, _, _ := newSendingClient()
	registry := client.CallRegistry()
	const callID = "COMMITTED-GROUP-EVENT"
	creator := fakeCallerLID()
	groupJID := types.NewJID("120363000000001", types.GroupServer)
	creatorMember := rosterMember(creator.ToNonAD(), true, withDevice(creator, 1))
	relayTx, selfPID, port := uint32(1), uint32(1), uint16(3480)
	ipv4 := "203.0.113.7"
	relay := signaling.GroupCallRelay{
		TransactionID: &relayTx, SelfPID: &selfPID, UUID: "relay", ParticipantUUID: "participant",
		Key: []byte("relay-key"), Tokens: [][]byte{{1}}, AuthTokens: [][]byte{{2}},
		Endpoints: []signaling.GroupCallRelayEndpoint{{RelayID: 1, RelayName: "relay-1", IPv4: &ipv4, Port: &port}},
	}
	initial := groupSnapshot(callID, creator, 1, "audio", creatorMember)
	initial.GroupJID = &groupJID
	initialRelay := relay
	initial.Relay = &initialRelay
	session := signaling.NewOutgoingCallSession(callID, creator, creator)
	session.Group = &initial
	generation, _, ok := registry.InsertGroupChecked(session)
	if !ok {
		t.Fatal("group session")
	}
	tagLen := 4
	if !registry.SetGroupControlSender(callID, generation, &tagLen, engine.NewBoundedMailbox[engine.GroupControl](1)) {
		t.Fatal("group control sender")
	}
	events := engine.NewUnboundedMailbox[engine.MediaEvent]()
	video, _ := engine.NewVideoControlChannel()
	registry.SetVideoChannels(callID, generation, events, video, func() {})
	update := groupSnapshot(callID, creator, 2, "audio", creatorMember)
	call := signaling.NewIncomingCallForTest(creator, "COMMITTED-GROUP-EVENT-STANZA", time.Unix(1766847151, 0), signaling.GroupUpdateAction{Update: &update})
	participant := withDevice(creator, 1)
	call.Participant = &participant
	if !client.applyGroupControl(context.Background(), &call, generation) {
		t.Fatal("the update applies")
	}
	event, err := events.TryRecv()
	updated, isUpdated := event.(engine.GroupUpdatedEvent)
	if err != nil || !isUpdated {
		t.Fatalf("expected a group update event: %#v %v", event, err)
	}
	if updated.Update.GroupJID == nil || *updated.Update.GroupJID != groupJID {
		t.Fatalf("group jid %v", updated.Update.GroupJID)
	}
	if updated.Update.Relay == nil || !reflect.DeepEqual(*updated.Update.Relay, relay) {
		t.Fatalf("relay %v", updated.Update.Relay)
	}
	registry.RemoveIfCurrent(callID, generation)
}
