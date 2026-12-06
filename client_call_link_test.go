package voip

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func linkCreator() types.JID { return lidJID("333333333333333", 0) }

func newGatedOnceTransport() *blockingTransport {
	b := newBlockingTransport()
	b.gated = &atomic.Bool{}
	return b
}

func waitSentNode(t *testing.T, h *fakeHost, index int) waBinary.Node {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if sent := h.sentNodes(); len(sent) > index {
			return sent[index]
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for sent node %d", index)
		}
		time.Sleep(time.Millisecond)
	}
}

func sentRequestID(t *testing.T, node waBinary.Node) string {
	t.Helper()
	id, ok := node.Attrs["id"].(string)
	if !ok || id == "" {
		t.Fatalf("request without id: %v", node)
	}
	return id
}

func firstActionTag(node waBinary.Node) string {
	children := node.GetChildren()
	if len(children) == 0 {
		return ""
	}
	return children[0].Tag
}

func callServiceAck(id, kind string, children ...waBinary.Node) *waBinary.Node {
	node := &waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"class": "call", "type": kind, "id": id}}
	if len(children) > 0 {
		node.Content = children
	}
	return node
}

func answerCallService(t *testing.T, h *fakeHost, id string, ack *waBinary.Node) {
	t.Helper()
	if !h.deliverAck(id, ack) {
		t.Fatalf("no waiter for %s", id)
	}
}

func (h *fakeHost) hasAckWaiter(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.acks[id]
	return ok
}

func waitingRoomAckChild(callID string, creator types.JID, token, linkMedia, enabled, admin, transactionID string, users ...waBinary.Node) waBinary.Node {
	node := waBinary.Node{Tag: "waiting_room", Attrs: waBinary.Attrs{
		"call-id": callID, "call-creator": creator, "link-token": token, "media": linkMedia,
		"enabled": enabled, "is_admin": admin, "transaction-id": transactionID,
	}}
	if len(users) > 0 {
		node.Content = users
	}
	return node
}

type joinResult struct {
	registration CallLinkJoinRegistration
	err          error
}

func joinAsync(ctx context.Context, client *Client, token string, linkMedia signaling.CallLinkMedia) <-chan joinResult {
	done := make(chan joinResult, 1)
	go func() {
		registration, err := client.JoinCallLinkRegistrationWithAudio(ctx, token, linkMedia, media.AudioFormatOpus16kHz60ms)
		done <- joinResult{registration, err}
	}()
	return done
}

func awaitJoin(t *testing.T, done <-chan joinResult) joinResult {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("join never finished")
		return joinResult{}
	}
}

func waitingRoomSession(callID string, creator types.JID, phase signaling.CallPhase) *signaling.CallSession {
	session := signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator)
	session.TransitionTo(signaling.CallPhaseCalling)
	session.TransitionTo(phase)
	return session
}

func admittedParticipant(local types.JID) signaling.GroupCallParticipant {
	return rosterMember(local.ToNonAD(), true, local)
}

func oversizedUpdate(callID string, creator, sender types.JID) *signaling.GroupCallUpdate {
	participant := signaling.NewGroupCallParticipant(creator, []signaling.GroupCallDevice{
		signaling.NewGroupCallDevice(sender).WithCapability(1, bytes.Repeat([]byte{7}, MaxPendingCallLinkTransitionBytes)),
	})
	update := groupSnapshot(callID, creator, 1, "audio", participant)
	return &update
}

func testWaitingRoom(callID string, creator types.JID, enabled, admin bool, transactionID uint32) signaling.WaitingRoom {
	tx := transactionID
	return signaling.WaitingRoom{
		CallID: callID, CallCreator: creator, LinkToken: "TEST-CALL-LINK", Media: signaling.CallLinkAudio,
		Enabled: enabled, IsAdmin: admin, TransactionID: &tx,
	}
}

func TestCallLinkRequestsRoundTripThroughBoundedResponseWaiters(t *testing.T) {
	client, host, _ := newTestClient()
	client.heartbeatInterval = 40 * time.Millisecond
	ctx := context.Background()
	creator := linkCreator()
	own := ownTestJID()

	created := make(chan error, 1)
	var link signaling.CallLink
	go func() {
		var err error
		link, err = client.CreateCallLink(ctx, signaling.CallLinkVideo)
		created <- err
	}()
	id := sentRequestID(t, waitSentNode(t, host, 0))
	answerCallService(t, host, id, callServiceAck(id, "link_create", waBinary.Node{Tag: "link_create", Attrs: waBinary.Attrs{"token": "TEST-CALL-LINK", "media": "video"}}))
	if err := <-created; err != nil || link.Token != "TEST-CALL-LINK" || link.Media != signaling.CallLinkVideo {
		t.Fatalf("create = %+v %v", link, err)
	}

	previewed := make(chan error, 1)
	var preview signaling.CallLinkPreview
	go func() {
		var err error
		preview, err = client.PreviewCallLink(ctx, "TEST-CALL-LINK", signaling.CallLinkVideo)
		previewed <- err
	}()
	id = sentRequestID(t, waitSentNode(t, host, 1))
	answerCallService(t, host, id, callServiceAck(id, "link_query", waBinary.Node{
		Tag:     "link_query",
		Attrs:   waBinary.Attrs{"token": "TEST-CALL-LINK", "media": "video", "link_creator": creator},
		Content: []waBinary.Node{{Tag: "waiting_room", Attrs: waBinary.Attrs{"enabled": "1", "is_admin": "0"}}},
	}))
	if err := <-previewed; err != nil || preview.Creator != creator || !preview.WaitingRoomEnabled || preview.IsAdmin {
		t.Fatalf("preview = %+v %v", preview, err)
	}

	joined := joinAsync(ctx, client, "TEST-CALL-LINK", signaling.CallLinkVideo)
	request := waitSentNode(t, host, 2)
	capability, ok := request.GetChildren()[0].GetOptionalChildByTag("capability")
	if !ok || !bytes.Equal(capability.Content.([]byte), signaling.CapabilityStandardOpusVideoOffer[:]) {
		t.Fatalf("join capability = %v", capability)
	}
	id = sentRequestID(t, request)
	answerCallService(t, host, id, callServiceAck(id, "link_join", waitingRoomAckChild("TEST-CALL-ID", creator, "TEST-CALL-LINK", "video", "1", "0", "7",
		waBinary.Node{Tag: "user", Attrs: waBinary.Attrs{"jid": lidJID("444444444444444", 0), "state": "pending"}})))
	result := awaitJoin(t, joined)
	if result.err != nil {
		t.Fatalf("join: %v", result.err)
	}
	join := result.registration.Join
	if !join.InWaitingRoom || !join.WaitingRoomEnabled || join.CallID != "TEST-CALL-ID" || join.Group != nil {
		t.Fatalf("join = %+v", join)
	}
	registry := client.CallRegistry()
	if phase, ok := registry.Phase("TEST-CALL-ID"); !ok || phase != signaling.CallPhaseWaitingRoom {
		t.Fatalf("phase = %v %v", phase, ok)
	}
	room := registry.GroupState("TEST-CALL-ID").WaitingRoom()
	if room == nil || room.TransactionID == nil || *room.TransactionID != 7 || len(room.Users) != 1 {
		t.Fatalf("room = %+v", room)
	}

	immediate := waitSentNode(t, host, 3)
	heartbeat := immediate.GetChildren()[0]
	if heartbeat.Tag != "heartbeat" || heartbeat.AttrGetter().OptionalString("type") != "waiting_room" {
		t.Fatalf("immediate heartbeat = %v", immediate)
	}
	if scheduled := waitSentNode(t, host, 4); firstActionTag(scheduled) != "heartbeat" {
		t.Fatalf("scheduled heartbeat = %v", scheduled)
	}

	admitted := waBinary.Node{
		Tag:   "group_update",
		Attrs: waBinary.Attrs{"call-id": "TEST-CALL-ID", "call-creator": creator},
		Content: []waBinary.Node{{
			Tag:   "group_info",
			Attrs: waBinary.Attrs{"transaction-id": "8", "connected-limit": "32", "media": "video"},
			Content: []waBinary.Node{{
				Tag:     "user",
				Attrs:   waBinary.Attrs{"jid": own.ToNonAD(), "state": "connected"},
				Content: []waBinary.Node{{Tag: "device", Attrs: waBinary.Attrs{"jid": own}}},
			}},
		}},
	}
	update, err := signaling.ParseGroupUpdate(&admitted)
	if err != nil {
		t.Fatalf("admitted snapshot: %v", err)
	}
	if applied := registry.ApplyGroupUpdate(*update); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	if phase, ok := registry.Phase("TEST-CALL-ID"); !ok || phase != signaling.CallPhaseConnecting {
		t.Fatalf("phase = %v %v", phase, ok)
	}
	time.Sleep(60 * time.Millisecond)
	count := len(host.sentNodes())
	time.Sleep(120 * time.Millisecond)
	if len(host.sentNodes()) != count {
		t.Fatal("admission must cancel the repeating heartbeat")
	}
	generation, ok := registry.GenerationOf("TEST-CALL-ID")
	if !ok {
		t.Fatal("registered call-link generation")
	}
	registry.RemoveIfCurrent("TEST-CALL-ID", generation)
	client.Wait()
}

func TestCallLinkPreviewRejectsAChangedTokenOrMedia(t *testing.T) {
	client, host, _ := newTestClient()
	creator := linkCreator()
	for index, response := range [][2]string{{"OTHER-CALL-LINK", "video"}, {"TEST-CALL-LINK", "audio"}} {
		done := make(chan error, 1)
		go func() {
			_, err := client.PreviewCallLink(context.Background(), "TEST-CALL-LINK", signaling.CallLinkVideo)
			done <- err
		}()
		id := sentRequestID(t, waitSentNode(t, host, index))
		answerCallService(t, host, id, callServiceAck(id, "link_query", waBinary.Node{
			Tag:   "link_query",
			Attrs: waBinary.Attrs{"token": response[0], "media": response[1], "link_creator": creator},
		}))
		err := <-done
		var callErr *CallError
		if !errors.As(err, &callErr) || callErr.Kind != CallErrorResponse || callErr.Detail != "call-link preview changed the requested link identity" {
			t.Fatalf("err = %v", err)
		}
	}
}

func TestCallLinkCreationRejectsAChangedMediaMode(t *testing.T) {
	client, host, _ := newTestClient()
	done := make(chan error, 1)
	go func() {
		_, err := client.CreateCallLink(context.Background(), signaling.CallLinkVideo)
		done <- err
	}()
	id := sentRequestID(t, waitSentNode(t, host, 0))
	answerCallService(t, host, id, callServiceAck(id, "link_create", waBinary.Node{Tag: "link_create", Attrs: waBinary.Attrs{"token": "TEST-CALL-LINK", "media": "audio"}}))
	err := <-done
	var callErr *CallError
	if !errors.As(err, &callErr) || callErr.Kind != CallErrorResponse || callErr.Detail != "call-link creation changed the requested media mode" {
		t.Fatalf("err = %v", err)
	}
}

func isReplacedGroupControl(err error) bool {
	var callErr *CallError
	return errors.As(err, &callErr) && callErr.Kind == CallErrorMedia && callErr.Detail == "call was replaced while applying group control"
}

func TestApprovalAckCannotCommitToAReplacementGeneration(t *testing.T) {
	client, host, _ := newTestClient()
	callID := "TEST-APPROVAL-GENERATION"
	creator := linkCreator()
	registry := client.CallRegistry()
	first, _, ok := registry.InsertCallLinkChecked(signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator))
	if !ok {
		t.Fatal("valid call-link session")
	}
	room := testWaitingRoom(callID, creator, false, true, 1)
	if applied := registry.ApplyWaitingRoom(room); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	done := make(chan error, 1)
	go func() {
		done <- client.SetApprovalRequired(context.Background(), callID, creator, true)
	}()
	id := sentRequestID(t, waitSentNode(t, host, 0))
	replacement := registry.Insert(signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator))
	if replacement == first {
		t.Fatal("replacement reused the generation")
	}
	answerCallService(t, host, id, callServiceAck(id, "waiting_room_toggle"))
	if err := <-done; !isReplacedGroupControl(err) {
		t.Fatalf("err = %v", err)
	}
	if registry.GroupState(callID) != nil {
		t.Fatal("the stale ACK must not synthesize waiting-room state on the replacement")
	}
	registry.RemoveIfCurrent(callID, replacement)
}

func TestApprovalToggleSerializesWithAuthoritativeWaitingRoomUpdates(t *testing.T) {
	client, host, _ := newTestClient()
	callID := "TEST-APPROVAL-SERIALIZATION"
	creator := linkCreator()
	registry := client.CallRegistry()
	generation, _, ok := registry.InsertCallLinkChecked(signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator))
	if !ok {
		t.Fatal("valid call-link session")
	}
	if applied := registry.ApplyWaitingRoom(testWaitingRoom(callID, creator, false, true, 1)); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	lock, ok := registry.GroupTransitionLock(callID, generation)
	if !ok {
		t.Fatal("active group transition")
	}
	toggle := make(chan error, 1)
	go func() {
		toggle <- client.SetApprovalRequiredForGeneration(context.Background(), callID, creator, generation, true)
	}()
	id := sentRequestID(t, waitSentNode(t, host, 0))
	authoritative := make(chan signaling.GroupStateApply, 1)
	go func() {
		lock.Lock(nil)
		defer lock.Unlock()
		authoritative <- registry.ApplyWaitingRoomIfCurrent(testWaitingRoom(callID, creator, false, true, 2), generation)
	}()
	select {
	case <-authoritative:
		t.Fatal("the authoritative snapshot must wait for the toggle ACK and local commit")
	case <-time.After(20 * time.Millisecond):
	}
	answerCallService(t, host, id, callServiceAck(id, "waiting_room_toggle"))
	if err := <-toggle; err != nil {
		t.Fatalf("toggle: %v", err)
	}
	if applied := <-authoritative; applied != signaling.GroupStateApplied {
		t.Fatalf("authoritative = %v", applied)
	}
	room := registry.GroupStateIfCurrent(callID, generation).WaitingRoom()
	if room == nil || room.TransactionID == nil || *room.TransactionID != 2 || room.Enabled {
		t.Fatalf("the newer authoritative snapshot must win after the serialized local toggle: %+v", room)
	}
	registry.RemoveIfCurrent(callID, generation)
}

func TestWaitingRoomUserAcksAreBoundToTheOriginatingGeneration(t *testing.T) {
	user := lidJID("444444444444444", 0)
	for index, action := range []waitingRoomUserAction{waitingRoomAdmit, waitingRoomDeny} {
		client, host, _ := newTestClient()
		callID := fmt.Sprintf("TEST-WAITING-ACTION-%d", index)
		creator := linkCreator()
		registry := client.CallRegistry()
		first, _, ok := registry.InsertCallLinkChecked(signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator))
		if !ok {
			t.Fatal("valid call-link session")
		}
		if applied := registry.ApplyWaitingRoom(testWaitingRoom(callID, creator, true, true, 1)); applied != signaling.GroupStateApplied {
			t.Fatalf("apply = %v", applied)
		}
		done := make(chan error, 1)
		go func() {
			if action == waitingRoomAdmit {
				done <- client.AdmitWaitingUserForGeneration(context.Background(), callID, creator, first, user)
			} else {
				done <- client.DenyWaitingUserForGeneration(context.Background(), callID, creator, first, user)
			}
		}()
		id := sentRequestID(t, waitSentNode(t, host, 0))
		replacement := registry.Insert(signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator))
		if replacement == first {
			t.Fatal("replacement reused the generation")
		}
		kind := "waiting_room_admit"
		if action == waitingRoomDeny {
			kind = "waiting_room_deny"
		}
		answerCallService(t, host, id, callServiceAck(id, kind))
		if err := <-done; !isReplacedGroupControl(err) {
			t.Fatalf("%s: err = %v", kind, err)
		}
		registry.RemoveIfCurrent(callID, replacement)
	}
}

func TestCallLinkAdmissionIsBufferedUntilAckRegistration(t *testing.T) {
	client, _, _ := newTestClient()
	creator := linkCreator()
	callID := "BUFFERED-ADMISSION"
	local := ownTestJID()
	update := groupSnapshot(callID, creator, 8, "audio", admittedParticipant(local))
	creatorSender := lidJID(creator.User, 1)
	pending := client.beginCallLinkJoin()
	if got := client.BufferPendingCallLinkUpdate(&update, creatorSender); got != PendingCallLinkBuffered {
		t.Fatalf("the creator's admission update must survive until the ACK registers its call id: %v", got)
	}
	if got := client.BufferPendingCallLinkUpdate(&update, lidJID("999999999999999", 0)); got != PendingCallLinkNotPending {
		t.Fatalf("an unrelated sender cannot populate the pre-registration buffer: %v", got)
	}
	if stats := client.PendingCallLinkMemoryStats(); stats.Entries != 1 || stats.Bytes == 0 {
		t.Fatalf("stats = %+v", stats)
	}
	generation, _, ok := client.registerCallLinkSession(context.Background(), waitingRoomSession(callID, creator, signaling.CallPhaseWaitingRoom), nil, signaling.CallLinkAudio, "TEST-CALL-LINK")
	if !ok {
		t.Fatal("valid buffered admission")
	}
	registry := client.CallRegistry()
	if !registry.SetGroupInviteSelfDevice(callID, generation, signaling.NewGroupCallDevice(local).WithCapability(1, []byte{1})) {
		t.Fatal("self device")
	}
	if phase, ok := registry.PhaseIfCurrent(callID, generation); !ok || phase != signaling.CallPhaseConnecting {
		t.Fatalf("consuming the buffered admission must perform the waiting-room transition: %v %v", phase, ok)
	}
	if snapshot := registry.GroupStateIfCurrent(callID, generation).Snapshot(); snapshot == nil || snapshot.TransactionID != 8 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if stats := client.PendingCallLinkMemoryStats(); stats.Entries != 0 {
		t.Fatalf("entries = %d", stats.Entries)
	}
	later := update
	later.TransactionID = 9
	if got := client.BufferPendingCallLinkUpdate(&later, creatorSender); got != PendingCallLinkNotPending {
		t.Fatalf("an already registered generation must dispatch instead of entering an orphan buffer: %v", got)
	}
	pending.release()
	registry.RemoveIfCurrent(callID, generation)
}

func TestCallLinkTerminationRemovesAGenerationThatWonRegistration(t *testing.T) {
	client, _, _ := newTestClient()
	creator := linkCreator()
	callID := "REGISTERED-THEN-TERMINATED-CALL-LINK"
	pending := client.beginCallLinkJoin()
	defer pending.release()
	generation, _, ok := client.registerCallLinkSession(context.Background(), waitingRoomSession(callID, creator, signaling.CallPhaseWaitingRoom), nil, signaling.CallLinkAudio, "TEST-CALL-LINK")
	if !ok {
		t.Fatal("registration wins the answer-transition lane")
	}
	if !client.RetainOrApplyPendingCallLinkTerminate(context.Background(), callID, creator, lidJID(creator.User, 1)) {
		t.Fatal("terminate not applied")
	}
	if _, ok := client.CallRegistry().GenerationOf(callID); ok {
		t.Fatal("the terminal control must remove the just-published generation")
	}
	if client.CallRegistry().IsCurrent(callID, generation) {
		t.Fatal("the removed generation cannot remain active")
	}
}

func TestCallLinkEpochBeforeRegistrationIsReplayedToTheGeneration(t *testing.T) {
	client, _, _ := newTestClient()
	creator := linkCreator()
	callID := "EPOCH-CALL-LINK"
	pending := client.beginCallLinkJoin()
	defer pending.release()
	if got := client.BufferPendingCallLinkEpoch(callID, creator, lidJID(creator.User, 1), 7, bytes.Repeat([]byte{7}, 32)); got != PendingCallLinkBuffered {
		t.Fatalf("epoch = %v", got)
	}
	generation, _, ok := client.registerCallLinkSession(context.Background(), waitingRoomSession(callID, creator, signaling.CallPhaseConnecting), nil, signaling.CallLinkAudio, "TEST-CALL-LINK")
	if !ok {
		t.Fatal("valid call-link generation")
	}
	if tx, ok := client.CallRegistry().PendingGroupEpochTransactionIfCurrent(callID, generation); !ok || tx != 7 {
		t.Fatalf("the decrypted epoch must survive until the media driver attaches: %d %v", tx, ok)
	}
	client.CallRegistry().RemoveIfCurrent(callID, generation)
}

func TestStagedCallLinkEpochAndTerminationRevalidateProvenance(t *testing.T) {
	client, _, _ := newTestClient()
	callID := "PROVENANCE-CALL-LINK"
	creator := linkCreator()
	assertedCreator := lidJID("999999999999999", 0)
	assertedSender := lidJID(assertedCreator.User, 7)
	pending := client.beginCallLinkJoin()
	defer pending.release()
	if got := client.BufferPendingCallLinkEpoch(callID, assertedCreator, assertedSender, 7, bytes.Repeat([]byte{7}, 32)); got != PendingCallLinkBuffered {
		t.Fatalf("epoch = %v", got)
	}
	if got := client.BufferPendingCallLinkTerminate(callID, assertedCreator, assertedSender); got != PendingCallLinkBuffered {
		t.Fatalf("terminate = %v", got)
	}
	generation, _, ok := client.registerCallLinkSession(context.Background(), waitingRoomSession(callID, creator, signaling.CallPhaseConnecting), nil, signaling.CallLinkAudio, "TEST-CALL-LINK")
	if !ok {
		t.Fatal("unauthorized staged controls must not abort the legitimate join")
	}
	registry := client.CallRegistry()
	if !registry.IsCurrent(callID, generation) {
		t.Fatal("the unauthorized terminal marker must be ignored after registration")
	}
	if _, ok := registry.PendingGroupEpochTransactionIfCurrent(callID, generation); ok {
		t.Fatal("the unauthorized epoch must not enter the registered generation")
	}
	registry.RemoveIfCurrent(callID, generation)
}

func TestConcurrentCallLinkJoinWaitsForTheUnknownCallIDLane(t *testing.T) {
	client, host, _ := newTestClient()
	firstCtx, cancelFirst := context.WithCancel(context.Background())
	first := joinAsync(firstCtx, client, "FIRST-CALL-LINK", signaling.CallLinkAudio)
	waitSentNode(t, host, 0)
	secondCtx, cancelSecond := context.WithCancel(context.Background())
	second := joinAsync(secondCtx, client, "SECOND-CALL-LINK", signaling.CallLinkAudio)
	time.Sleep(25 * time.Millisecond)
	if len(host.sentNodes()) != 1 {
		t.Fatal("a second unknown-call-id join must wait instead of sharing the first join's buffer")
	}
	cancelFirst()
	if result := awaitJoin(t, first); !errors.Is(result.err, context.Canceled) {
		t.Fatalf("first = %v", result.err)
	}
	if request := waitSentNode(t, host, 1); firstActionTag(request) != "link_join" {
		t.Fatalf("second request = %v", request)
	}
	cancelSecond()
	awaitJoin(t, second)
}

func TestRegisteredCallLinkReleasesTheUnknownIDLaneBeforeHeartbeat(t *testing.T) {
	client, host, _ := newTestClient()
	gate := newGatedOnceTransport()
	host.blocking = gate
	creator := linkCreator()
	first := joinAsync(context.Background(), client, "FIRST-CALL-LINK", signaling.CallLinkAudio)
	id := sentRequestID(t, waitSentNode(t, host, 0))
	gate.gated.Store(true)
	answerCallService(t, host, id, callServiceAck(id, "link_join", waitingRoomAckChild("FIRST-CALL-ID", creator, "FIRST-CALL-LINK", "audio", "1", "0", "1")))
	select {
	case <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first waiting-room heartbeat never entered the gated transport")
	}
	secondCtx, cancelSecond := context.WithCancel(context.Background())
	second := joinAsync(secondCtx, client, "SECOND-CALL-LINK", signaling.CallLinkAudio)
	if request := waitSentNode(t, host, 1); firstActionTag(request) != "link_join" {
		t.Fatalf("registration must release the lane while the heartbeat remains gated: %v", request)
	}
	secondUpdate := groupSnapshot("SECOND-CALL-ID", creator, 1, "audio")
	if got := client.BufferPendingCallLinkUpdate(&secondUpdate, lidJID(creator.User, 1)); got != PendingCallLinkBuffered {
		t.Fatalf("the second join must not inherit the first call id's provisional binding: %v", got)
	}
	gate.releaseOne()
	cancelSecond()
	awaitJoin(t, second)
	result := awaitJoin(t, first)
	if result.err != nil {
		t.Fatalf("first waiting-room registration: %v", result.err)
	}
	client.CallRegistry().RemoveIfCurrent("FIRST-CALL-ID", result.registration.Generation)
}

func TestPendingCallLinkTransitionsAreBoundedByRetainedBytes(t *testing.T) {
	client, _, _ := newTestClient()
	creator := linkCreator()
	sender := lidJID(creator.User, 1)
	pending := client.beginCallLinkJoin()
	defer pending.release()
	chunk := MaxPendingCallLinkTransitionBytes / 3
	accepted := 0
	for index := 0; index < 4; index++ {
		participant := signaling.NewGroupCallParticipant(creator, []signaling.GroupCallDevice{
			signaling.NewGroupCallDevice(sender).WithCapability(1, bytes.Repeat([]byte{7}, chunk)),
		})
		update := groupSnapshot(fmt.Sprintf("BUFFERED-BYTES-%d", index), creator, 1, "audio", participant)
		if client.BufferPendingCallLinkUpdate(&update, sender) == PendingCallLinkBuffered {
			accepted++
		}
	}
	stats := client.PendingCallLinkMemoryStats()
	if accepted >= 4 {
		t.Fatal("the aggregate byte budget must reject excess staged snapshots")
	}
	if stats.Bytes > MaxPendingCallLinkTransitionBytes {
		t.Fatalf("retained staged snapshots must stay within the aggregate byte budget: %d", stats.Bytes)
	}
	if got := client.BufferPendingCallLinkUpdate(oversizedUpdate("BUFFERED-OVERSIZED", creator, sender), sender); got != PendingCallLinkSaturated {
		t.Fatalf("one staged snapshot cannot consume the entire retained-byte budget: %v", got)
	}
}

func TestSaturatedCallLinkAdmissionFailsInsteadOfFallingBack(t *testing.T) {
	client, _, _ := newTestClient()
	creator := linkCreator()
	sender := lidJID(creator.User, 1)
	callID := "SATURATED-ADMISSION"
	pending := client.beginCallLinkJoin()
	defer pending.release()
	if got := client.BufferPendingCallLinkUpdate(oversizedUpdate(callID, creator, sender), sender); got != PendingCallLinkSaturated {
		t.Fatalf("the admission is handled locally even when it exceeds the staging budget: %v", got)
	}
	_, applied, ok := client.registerCallLinkSession(context.Background(), waitingRoomSession(callID, creator, signaling.CallPhaseWaitingRoom), nil, signaling.CallLinkAudio, "TEST-CALL-LINK")
	if ok || applied != signaling.GroupStateInvalidSnapshot {
		t.Fatalf("a saturated join must fail rather than wait forever for a discarded admission: %v %v", applied, ok)
	}
	if _, ok := client.CallRegistry().GenerationOf(callID); ok {
		t.Fatal("saturated join registered")
	}
}

func TestSaturatedAdmissionIsRetainedWhenUnrelatedCallIDsFillThePayloadBudget(t *testing.T) {
	client, _, _ := newTestClient()
	creator := linkCreator()
	sender := lidJID(creator.User, 1)
	pending := client.beginCallLinkJoin()
	defer pending.release()
	for index := 0; index < MaxPendingCallLinkTransitions; index++ {
		unrelatedCreator := lidJID(fmt.Sprintf("55555555555%04d", index), 0)
		if got := client.BufferPendingCallLinkTerminate(fmt.Sprintf("UNRELATED-%d", index), unrelatedCreator, lidJID(unrelatedCreator.User, 1)); got != PendingCallLinkBuffered {
			t.Fatalf("unrelated %d = %v", index, got)
		}
	}
	callID := "SATURATED-AFTER-UNRELATED"
	if got := client.BufferPendingCallLinkUpdate(oversizedUpdate(callID, creator, sender), sender); got != PendingCallLinkSaturated {
		t.Fatalf("oversized = %v", got)
	}
	_, applied, ok := client.registerCallLinkSession(context.Background(), waitingRoomSession(callID, creator, signaling.CallPhaseWaitingRoom), nil, signaling.CallLinkAudio, "TEST-CALL-LINK")
	if ok || applied != signaling.GroupStateInvalidSnapshot {
		t.Fatalf("binding the ACK must retain the exact overflow identity outside the full payload map: %v %v", applied, ok)
	}
	if _, ok := client.CallRegistry().GenerationOf(callID); ok {
		t.Fatal("saturated join registered")
	}
}

func TestUnrelatedSaturationDoesNotRejectTheValidCallLinkJoin(t *testing.T) {
	client, _, _ := newTestClient()
	unrelatedCreator := linkCreator()
	unrelatedSender := lidJID(unrelatedCreator.User, 1)
	pending := client.beginCallLinkJoin()
	defer pending.release()
	for index := 0; index < MaxPendingCallLinkTransitions; index++ {
		if !client.BufferPendingCallLinkTerminate(fmt.Sprintf("UNRELATED-%d", index), unrelatedCreator, unrelatedSender).SuppressesDispatch() {
			t.Fatalf("unrelated %d not suppressed", index)
		}
	}
	for index := 0; index <= MaxPendingCallLinkSaturationFingerprints; index++ {
		oversized := oversizedUpdate(fmt.Sprintf("UNRELATED-SATURATED-CALL-%d", index), unrelatedCreator, unrelatedSender)
		if got := client.BufferPendingCallLinkUpdate(oversized, unrelatedSender); got != PendingCallLinkSaturated {
			t.Fatalf("every oversized unrelated identity must remain handled locally: %d %v", index, got)
		}
	}
	callID := "VALID-CALL-LINK"
	callCreator := lidJID("444444444444444", 0)
	ack := callServiceAck("", "link_join", waBinary.Node{Tag: "waiting_room", Attrs: waBinary.Attrs{"call-id": callID}})
	delete(ack.Attrs, "id")
	client.BindPendingCallLinkJoinAck(ack)
	if !client.preparePendingCallLinkJoinRetry(callID) {
		t.Fatal("exhausted pre-ACK identity metadata requires one exact-call refresh")
	}
	if stats := client.PendingCallLinkMemoryStats(); stats.Entries != 0 {
		t.Fatalf("binding the ACK must discard every unrelated candidate bucket: %d", stats.Entries)
	}
	if got := client.BufferPendingCallLinkTerminate("LATE-UNRELATED", unrelatedSender.ToNonAD(), unrelatedSender); got != PendingCallLinkNotPending {
		t.Fatalf("later unrelated controls cannot consume the bound join's budget: %v", got)
	}
	admitted := groupSnapshot(callID, callCreator, 1, "audio", rosterMember(callCreator, true, lidJID(callCreator.User, 1)))
	if got := client.BufferPendingCallLinkUpdate(&admitted, lidJID(callCreator.User, 1)); got != PendingCallLinkBuffered {
		t.Fatalf("admitted = %v", got)
	}
	generation, _, ok := client.registerCallLinkSession(context.Background(), waitingRoomSession(callID, callCreator, signaling.CallPhaseWaitingRoom), nil, signaling.CallLinkAudio, "VALID-CALL-LINK")
	if !ok {
		t.Fatal("an unrelated saturated control cannot abort the ACK's actual call id")
	}
	registry := client.CallRegistry()
	if !registry.IsCurrent(callID, generation) {
		t.Fatal("the legitimate call-link generation must remain registered")
	}
	if snapshot := registry.GroupStateIfCurrent(callID, generation).Snapshot(); snapshot == nil || snapshot.TransactionID != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	registry.RemoveIfCurrent(callID, generation)
}

func TestAmbiguousPreAckSaturationRetriesAfterBindingTheExactCallID(t *testing.T) {
	client, host, _ := newTestClient()
	creator := linkCreator()
	sender := lidJID(creator.User, 1)
	join := joinAsync(context.Background(), client, "RETRIED-CALL-LINK", signaling.CallLinkAudio)
	firstID := sentRequestID(t, waitSentNode(t, host, 0))
	for index := 0; index < MaxPendingCallLinkTransitions; index++ {
		if got := client.BufferPendingCallLinkTerminate(fmt.Sprintf("UNRELATED-FILLED-%d", index), creator, sender); got != PendingCallLinkBuffered {
			t.Fatalf("filled %d = %v", index, got)
		}
	}
	for index := 0; index <= MaxPendingCallLinkSaturationFingerprints; index++ {
		if got := client.BufferPendingCallLinkUpdate(oversizedUpdate(fmt.Sprintf("UNRELATED-OVERFLOW-%d", index), creator, sender), sender); got != PendingCallLinkSaturated {
			t.Fatalf("overflow %d = %v", index, got)
		}
	}
	answerCallService(t, host, firstID, callServiceAck(firstID, "link_join", waitingRoomAckChild("RETRIED-CALL-ID", creator, "RETRIED-CALL-LINK", "audio", "1", "0", "1")))
	refreshed := waitSentNode(t, host, 1)
	if firstActionTag(refreshed) != "link_join" {
		t.Fatalf("refreshed = %v", refreshed)
	}
	refreshedID := sentRequestID(t, refreshed)
	answerCallService(t, host, refreshedID, callServiceAck(refreshedID, "link_join", waitingRoomAckChild("RETRIED-CALL-ID", creator, "RETRIED-CALL-LINK", "audio", "1", "0", "2")))
	result := awaitJoin(t, join)
	if result.err != nil {
		t.Fatalf("an unrelated overflow must recover through the bound retry: %v", result.err)
	}
	if result.registration.Join.CallID != "RETRIED-CALL-ID" || !client.CallRegistry().IsCurrent("RETRIED-CALL-ID", result.registration.Generation) {
		t.Fatalf("registration = %+v", result.registration)
	}
	client.CallRegistry().RemoveIfCurrent("RETRIED-CALL-ID", result.registration.Generation)
}

func TestCallLinkAckPathsBindBeforeWakingTheWaiter(t *testing.T) {
	client, host, _ := newTestClient()
	unrelatedCreator := linkCreator()
	unrelatedSender := lidJID(unrelatedCreator.User, 1)
	pending := client.beginCallLinkJoin()
	defer pending.release()
	if got := client.BufferPendingCallLinkTerminate("UNRELATED-CALL-LINK", unrelatedCreator, unrelatedSender); got != PendingCallLinkBuffered {
		t.Fatalf("unrelated = %v", got)
	}
	type result struct {
		join *signaling.CallLinkJoin
		err  error
	}
	done := make(chan result, 1)
	go func() {
		join, err := executeCallLinkJoinRequest(context.Background(), client, "ACTUAL-TOKEN", signaling.CallLinkAudio, []byte{1})
		done <- result{join, err}
	}()
	id := sentRequestID(t, waitSentNode(t, host, 0))
	answerCallService(t, host, id, callServiceAck(id, "link_join", waitingRoomAckChild("ACTUAL-CALL-LINK", unrelatedCreator, "ACTUAL-TOKEN", "audio", "1", "0", "1")))
	got := <-done
	if got.err != nil || got.join.CallID != "ACTUAL-CALL-LINK" {
		t.Fatalf("the ACK must resolve its registered waiter: %+v %v", got.join, got.err)
	}
	if stats := client.PendingCallLinkMemoryStats(); stats.Entries != 0 {
		t.Fatalf("the ACK call id must be bound before the waiter can observe the response: %d", stats.Entries)
	}
	if got := client.BufferPendingCallLinkTerminate("LATE-UNRELATED-CALL", unrelatedCreator, unrelatedSender); got != PendingCallLinkNotPending {
		t.Fatalf("later unrelated controls cannot consume the bound join's budget: %v", got)
	}
}

func TestCallLinkRegistrationReplaysStagedTransitionsInOrder(t *testing.T) {
	client, _, _ := newTestClient()
	creator := linkCreator()
	callID := "ORDERED-CALL-LINK"
	local := ownTestJID()
	participant := admittedParticipant(local)
	tx, pid, tag := uint32(8), uint32(1), uint32(4)
	ipv4, port := "203.0.113.7", uint16(3478)
	relay := &signaling.GroupCallRelay{
		TransactionID: &tx, SelfPID: &pid, UUID: "TEST-RELAY", ParticipantUUID: "TEST-PARTICIPANT",
		WarpMITagLen: &tag, Key: bytes.Repeat([]byte{7}, 32), Tokens: [][]byte{bytes.Repeat([]byte{9}, 16)},
		Endpoints: []signaling.GroupCallRelayEndpoint{{RelayID: 1, RelayName: "test-relay", IPv4: &ipv4, Port: &port}},
	}
	first := groupSnapshot(callID, creator, 8, "audio", participant)
	first.RekeyRequested = true
	first.Relay = relay
	second := groupSnapshot(callID, creator, 9, "audio", participant)
	initialRoom := testWaitingRoom(callID, creator, true, false, 1)
	newerRoom := testWaitingRoom(callID, creator, true, true, 2)

	pending := client.beginCallLinkJoin()
	sender := lidJID(creator.User, 1)
	if got := client.BufferPendingCallLinkUpdate(&first, sender); got != PendingCallLinkBuffered {
		t.Fatalf("first = %v", got)
	}
	if got := client.BufferPendingCallLinkWaitingRoom(&newerRoom, sender); got != PendingCallLinkBuffered {
		t.Fatalf("room = %v", got)
	}
	if got := client.BufferPendingCallLinkUpdate(&second, sender); got != PendingCallLinkBuffered {
		t.Fatalf("second = %v", got)
	}
	if stats := client.PendingCallLinkMemoryStats(); stats.Entries != 3 {
		t.Fatalf("entries = %d", stats.Entries)
	}
	unlock, err := client.LockAnswerTransition(context.Background(), callID)
	if err != nil {
		t.Fatal(err)
	}
	type registered struct {
		generation uint64
		ok         bool
	}
	done := make(chan registered, 1)
	go func() {
		generation, _, ok := client.registerCallLinkSession(context.Background(), waitingRoomSession(callID, creator, signaling.CallPhaseWaitingRoom), &initialRoom, signaling.CallLinkAudio, "TEST-CALL-LINK")
		done <- registered{generation, ok}
	}()
	time.Sleep(20 * time.Millisecond)
	registry := client.CallRegistry()
	if _, ok := registry.GenerationOf(callID); ok {
		t.Fatal("call-link insertion must share the call-id registration lane")
	}
	unlock()
	result := <-done
	if !result.ok {
		t.Fatal("valid staged transitions")
	}
	generation := result.generation
	if !registry.SetGroupInviteSelfDevice(callID, generation, signaling.NewGroupCallDevice(local).WithCapability(1, []byte{1})) {
		t.Fatal("self device")
	}
	state := registry.GroupStateIfCurrent(callID, generation)
	snapshot := state.Snapshot()
	if snapshot == nil || snapshot.TransactionID != 9 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if snapshot.Relay == nil {
		t.Fatal("roster-only update retains relay")
	}
	if !snapshot.RekeyRequested {
		t.Fatal("the earlier unfulfilled rekey obligation survives the roster-only update")
	}
	if room := state.WaitingRoom(); room == nil || room.TransactionID == nil || *room.TransactionID != 2 || !room.IsAdmin {
		t.Fatalf("room = %+v", room)
	}
	if phase, ok := registry.PhaseIfCurrent(callID, generation); !ok || phase != signaling.CallPhaseConnecting {
		t.Fatalf("phase = %v %v", phase, ok)
	}
	if stats := client.PendingCallLinkMemoryStats(); stats.Entries != 0 {
		t.Fatalf("entries = %d", stats.Entries)
	}
	pending.release()
	registry.RemoveIfCurrent(callID, generation)
}

func TestCallLinkRekeyTargetsTheLatestPostRegistrationRoster(t *testing.T) {
	client, _, _ := newTestClient()
	own := ownTestJID()
	creator := linkCreator()
	callID := "POST-REGISTRATION-REKEY"
	participant := admittedParticipant(own)
	initial := groupSnapshot(callID, creator, 1, "audio", participant)
	initial.RekeyRequested = true
	session := signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator)
	group := initial
	session.Group = &group
	session.TransitionTo(signaling.CallPhaseCalling)
	session.TransitionTo(signaling.CallPhaseConnecting)
	generation, _, ok := client.registerCallLinkSession(context.Background(), session, nil, signaling.CallLinkAudio, "TEST-CALL-LINK")
	if !ok {
		t.Fatal("registered admitted call link")
	}
	registry := client.CallRegistry()
	current := initial
	current.TransactionID = 2
	current.RekeyRequested = false
	if applied := registry.ApplyGroupUpdateIfCurrent(current, generation); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	joinGroup := initial
	join := &signaling.CallLinkJoin{Token: "TEST-CALL-LINK", Media: signaling.CallLinkAudio, CallID: callID, CallCreator: creator, Group: &joinGroup}
	stillWaiting, err := client.synchronizeCallLinkAdmission(context.Background(), join, generation, true)
	if err != nil || stillWaiting {
		t.Fatalf("latest admission state = %v %v", stillWaiting, err)
	}
	if join.Group == nil || join.Group.TransactionID != 2 {
		t.Fatalf("join group = %+v", join.Group)
	}
	if tx, ok := registry.PendingGroupEpochTransactionIfCurrent(callID, generation); !ok || tx != 2 {
		t.Fatalf("the ACK rekey obligation must publish against the latest serialized roster: %d %v", tx, ok)
	}
	registry.RemoveIfCurrent(callID, generation)
}

func TestInvalidAdmittedCallLinkSnapshotIsNotRegistered(t *testing.T) {
	client, _, _ := newTestClient()
	creator := linkCreator()
	callID := "INVALID-CALL-LINK"
	invalid := groupSnapshot(callID, creator, 1, "audio")
	invalid.ConnectedLimit = 0
	session := signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator)
	session.Group = &invalid
	_, applied, ok := client.registerCallLinkSession(context.Background(), session, nil, signaling.CallLinkAudio, "TEST-CALL-LINK")
	if ok || applied != signaling.GroupStateInvalidSnapshot {
		t.Fatalf("register = %v %v", applied, ok)
	}
	if _, ok := client.CallRegistry().GenerationOf(callID); ok {
		t.Fatal("invalid snapshot registered")
	}
}

func TestBufferedCallLinkAdmissionCannotCrossGenerations(t *testing.T) {
	client, _, _ := newTestClient()
	creator := linkCreator()
	callID := "BUFFERED-ADMISSION-GENERATION"
	update := groupSnapshot(callID, creator, 8, "audio", rosterMember(creator, true, lidJID(creator.User, 1)))
	registry := client.CallRegistry()
	stale := registry.Insert(signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator))
	replacement := registry.Insert(signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator))
	if stale == replacement {
		t.Fatal("replacement reused the generation")
	}
	if applied := registry.ApplyGroupUpdateIfCurrent(update, stale); applied != signaling.GroupStateUnknownCall {
		t.Fatalf("apply = %v", applied)
	}
	if registry.GroupStateIfCurrent(callID, replacement) != nil {
		t.Fatal("a buffered snapshot from the joining generation must not mutate its replacement")
	}
	registry.RemoveIfCurrent(callID, replacement)
}

func TestCallLinkWaitingRoomCannotCrossGenerations(t *testing.T) {
	client, _, _ := newTestClient()
	creator := linkCreator()
	callID := "WAITING-ROOM-GENERATION"
	registry := client.CallRegistry()
	stale := registry.Insert(signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator))
	replacement := registry.Insert(signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator))
	if applied := registry.ApplyWaitingRoomIfCurrent(testWaitingRoom(callID, creator, true, true, 1), stale); applied != signaling.GroupStateUnknownCall {
		t.Fatalf("apply = %v", applied)
	}
	if state := registry.GroupStateIfCurrent(callID, replacement); state != nil && state.WaitingRoom() != nil {
		t.Fatal("a stale join cannot grant waiting-room admin state to its replacement")
	}
	registry.RemoveIfCurrent(callID, replacement)
}

func TestCancellingCallLinkRequestRemovesResponseWaiter(t *testing.T) {
	client, host, _ := newTestClient()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := client.CreateCallLink(ctx, signaling.CallLinkAudio)
		done <- err
	}()
	id := sentRequestID(t, waitSentNode(t, host, 0))
	if !host.hasAckWaiter(id) {
		t.Fatal("the request must register its ACK waiter before sending")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if host.hasAckWaiter(id) {
		t.Fatal("cancelling a call-service request must not leak its waiter")
	}
}

func TestCancellingRegisteredCallLinkJoinRemovesItsGeneration(t *testing.T) {
	client, host, _ := newTestClient()
	gate := newGatedOnceTransport()
	host.blocking = gate
	ctx, cancel := context.WithCancel(context.Background())
	join := joinAsync(ctx, client, "CANCELLED-CALL-LINK", signaling.CallLinkAudio)
	id := sentRequestID(t, waitSentNode(t, host, 0))
	gate.gated.Store(true)
	answerCallService(t, host, id, callServiceAck(id, "link_join", waitingRoomAckChild("CANCELLED-CALL-ID", linkCreator(), "CANCELLED-CALL-LINK", "audio", "1", "0", "1")))
	select {
	case <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("heartbeat send must start")
	}
	if _, ok := client.CallRegistry().GenerationOf("CANCELLED-CALL-ID"); !ok {
		t.Fatal("the join must register before its heartbeat completes")
	}
	cancel()
	if result := awaitJoin(t, join); result.err == nil {
		t.Fatal("join should be cancelled")
	}
	client.Wait()
	if _, ok := client.CallRegistry().GenerationOf("CANCELLED-CALL-ID"); ok {
		t.Fatal("cancelling after registration must reap only that generation")
	}
}

func TestCancellingAnAdmittedCallLinkRegistrationSendsTerminate(t *testing.T) {
	client, host, _ := newTestClient()
	callID := "CANCELLED-ADMITTED-CALL"
	creator := linkCreator()
	registry := client.CallRegistry()
	generation := registry.Insert(waitingRoomSession(callID, creator, signaling.CallPhaseConnecting))
	client.cleanupCallLinkRegistration(callID, creator, generation)
	client.Wait()
	if host.sendAttempts() != 1 {
		t.Fatalf("admitted cancellation must send a call-scoped terminate: %d", host.sendAttempts())
	}
	if firstActionTag(host.sentNodes()[0]) != "terminate" {
		t.Fatalf("sent = %v", host.sentNodes())
	}
	if _, ok := registry.GenerationOf(callID); ok {
		t.Fatal("admitted call retained")
	}
}

func TestCallLinkJoinReportsAdmissionCommittedDuringHeartbeat(t *testing.T) {
	client, host, _ := newTestClient()
	gate := newGatedOnceTransport()
	host.blocking = gate
	own := ownTestJID()
	creator := linkCreator()
	join := joinAsync(context.Background(), client, "ADMISSION-RACE-LINK", signaling.CallLinkAudio)
	id := sentRequestID(t, waitSentNode(t, host, 0))
	gate.gated.Store(true)
	answerCallService(t, host, id, callServiceAck(id, "link_join", waitingRoomAckChild("ADMISSION-RACE-CALL", creator, "ADMISSION-RACE-LINK", "audio", "1", "0", "1")))
	select {
	case <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("heartbeat send started")
	}
	registry := client.CallRegistry()
	generation, ok := registry.GenerationOf("ADMISSION-RACE-CALL")
	if !ok {
		t.Fatal("registered waiting-room generation")
	}
	admitted := groupSnapshot("ADMISSION-RACE-CALL", creator, 2, "audio", admittedParticipant(own))
	lock, ok := registry.GroupTransitionLock("ADMISSION-RACE-CALL", generation)
	if !ok {
		t.Fatal("group transition lane")
	}
	lock.Lock(nil)
	if applied := registry.ApplyGroupUpdateIfCurrent(admitted, generation); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	if phase, ok := registry.PhaseIfCurrent("ADMISSION-RACE-CALL", generation); !ok || phase != signaling.CallPhaseConnecting {
		t.Fatalf("phase = %v %v", phase, ok)
	}
	lock.Unlock()
	gate.releaseOne()
	result := awaitJoin(t, join)
	if result.err != nil {
		t.Fatalf("join: %v", result.err)
	}
	if result.registration.Generation != generation || result.registration.Join.InWaitingRoom {
		t.Fatalf("registration = %+v", result.registration)
	}
	if group := result.registration.Join.Group; group == nil || group.TransactionID != 2 {
		t.Fatalf("the public result must report admission committed during the heartbeat: %+v", group)
	}
	registry.RemoveIfCurrent("ADMISSION-RACE-CALL", generation)
}

func TestImmediatelyAdmittedCallLinkPreservesTokenAndOriginGeneration(t *testing.T) {
	client, host, _ := newTestClient()
	creator := linkCreator()
	join := joinAsync(context.Background(), client, "REQUESTED-CALL-LINK", signaling.CallLinkVideo)
	id := sentRequestID(t, waitSentNode(t, host, 0))
	answerCallService(t, host, id, callServiceAck(id, "link_join",
		waitingRoomAckChild("ADMITTED-CALL-ID", creator, "REQUESTED-CALL-LINK", "video", "1", "1", "1"),
		waBinary.Node{Tag: "group_info", Attrs: waBinary.Attrs{
			"call-id": "ADMITTED-CALL-ID", "call-creator": creator, "transaction-id": "1", "connected-limit": "32", "media": "video",
		}},
	))
	result := awaitJoin(t, join)
	if result.err != nil {
		t.Fatalf("join: %v", result.err)
	}
	admitted := result.registration.Join
	if admitted.Token != "REQUESTED-CALL-LINK" || admitted.InWaitingRoom {
		t.Fatalf("admitted = %+v", admitted)
	}
	registry := client.CallRegistry()
	generation, ok := registry.GenerationOf("ADMITTED-CALL-ID")
	if !ok || result.registration.Generation != generation {
		t.Fatal("the join result must retain the generation it created")
	}
	if room := registry.GroupState("ADMITTED-CALL-ID").WaitingRoom(); room == nil || !room.IsAdmin || !room.Enabled {
		t.Fatalf("admitted joins must retain waiting-room admin state from the ACK: %+v", room)
	}
	replacement := registry.Insert(signaling.NewOutgoingCallSession("ADMITTED-CALL-ID", callServiceJID("ADMITTED-CALL-ID"), creator))
	if replacement == generation {
		t.Fatal("replacement reused the generation")
	}
	if _, ok := registry.SnapshotIfCurrent("ADMITTED-CALL-ID", generation); ok {
		t.Fatal("a stale starter must not attach through a replacement generation")
	}
	registry.RemoveIfCurrent("ADMITTED-CALL-ID", replacement)
}
