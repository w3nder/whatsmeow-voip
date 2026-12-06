package voip

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func groupCallClient(peers ...types.JID) (*Client, *facadeHost, types.JID) {
	host := newFacadeHost()
	ownPN, _ := host.OwnPN()
	members := []types.JID{ownPN, facadeOwnLID().ToNonAD()}
	for _, peer := range peers {
		device := peer
		device.Device = 0
		host.devices[peer] = []types.JID{device}
		members = append(members, peer)
	}
	host.participants = members
	return NewClient(host, ClientOptions{}), host, types.NewJID("120363000000000001", types.GroupServer)
}

func waitFacadeOffer(t *testing.T, host *facadeHost) waBinary.Node {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if offers := host.sentWithChild("offer"); len(offers) > 0 {
			return offers[0]
		}
		if time.Now().After(deadline) {
			t.Fatal("group offer never sent")
		}
		time.Sleep(time.Millisecond)
	}
}

func groupOfferUsers(t *testing.T, client *Client, host *facadeHost, group types.JID) []types.JID {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := client.GroupBoundCall(ctx, group, facadeTestOptions())
		done <- err
	}()
	node := waitFacadeOffer(t, host)
	offer := node.GetChildByTag("offer")
	if jid, _ := offer.Attrs["group-jid"].(types.JID); jid != group {
		t.Fatalf("the roster-derived call must remain bound to its source group: %v", offer.Attrs["group-jid"])
	}
	info, ok := offer.GetOptionalChildByTag("group_info")
	if !ok {
		t.Fatal("group info")
	}
	var users []types.JID
	for _, user := range info.GetChildren() {
		jid, ok := user.Attrs["jid"].(types.JID)
		if !ok {
			t.Fatalf("user jid: %v", user)
		}
		users = append(users, jid)
	}
	cancel()
	<-done
	return users
}

func sameJIDs(left, right []types.JID) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func isSetupError(err error, detail string) bool {
	var callErr *CallError
	return errors.As(err, &callErr) && callErr.Kind == CallErrorSetup && callErr.Detail == detail
}

func isMediaError(err error, detail string) bool {
	var callErr *CallError
	return errors.As(err, &callErr) && callErr.Kind == CallErrorMedia && callErr.Detail == detail
}

func isResponseError(err error, detail string) bool {
	var callErr *CallError
	return errors.As(err, &callErr) && callErr.Kind == CallErrorResponse && callErr.Detail == detail
}

func TestGroupCallByIDUsesCachedRosterAndExcludesEveryLocalIdentity(t *testing.T) {
	peerA := lidJID("222222222222222", 0)
	peerB := lidJID("333333333333333", 0)
	client, host, group := groupCallClient(peerA, peerB)
	if users := groupOfferUsers(t, client, host, group); !sameJIDs(users, []types.JID{facadeOwnLID().ToNonAD(), peerA, peerB}) {
		t.Fatalf("the own PN and LID roster entries must collapse into the single local participant: %v", users)
	}
}

func TestATwoPersonGroupCallRingsItsOtherMember(t *testing.T) {
	peer := lidJID("222222222222222", 0)
	client, host, group := groupCallClient(peer)
	if users := groupOfferUsers(t, client, host, group); !sameJIDs(users, []types.JID{facadeOwnLID().ToNonAD(), peer}) {
		t.Fatalf("a group-bound call needs only one other member: %v", users)
	}
}

func TestAGroupWithNoOtherMemberCannotBeCalled(t *testing.T) {
	client, _, group := groupCallClient()
	_, err := client.GroupBoundCall(context.Background(), group, facadeTestOptions())
	if !isSetupError(err, fmt.Sprintf("group-bound call requires 1..=%d remote users", signaling.GroupCallMaxRemoteParticipants)) {
		t.Fatalf("err = %v", err)
	}
}

func TestAnAdHocGroupCallStillNeedsTwoRemoteUsers(t *testing.T) {
	peer := lidJID("222222222222222", 0)
	client, _, _ := groupCallClient(peer)
	_, err := client.GroupCall(context.Background(), []types.JID{peer}, GroupCallOptions{CallOptions: facadeTestOptions()})
	if !isSetupError(err, fmt.Sprintf("group call requires 2..=%d remote users", signaling.GroupCallMaxRemoteParticipants)) {
		t.Fatalf("err = %v", err)
	}
}

func TestGroupCallByIDRejectsNonGroupJIDBeforeRosterLookup(t *testing.T) {
	host := newFacadeHost()
	client := NewClient(host, ClientOptions{})
	_, err := client.GroupBoundCall(context.Background(), lidJID("222222222222222", 0), facadeTestOptions())
	if !isSetupError(err, "group-bound call requires a valid group JID") {
		t.Fatalf("err = %v", err)
	}
}

type countingResolverHost struct {
	*facadeHost
	resolutions chan types.JID
}

func (h *countingResolverHost) ResolveRecipientToLID(ctx context.Context, target types.JID) (types.JID, bool) {
	h.resolutions <- target
	<-ctx.Done()
	return types.JID{}, false
}

func TestOversizedGroupTargetsAreRejectedBeforeRecipientResolution(t *testing.T) {
	host := &countingResolverHost{facadeHost: newFacadeHost(), resolutions: make(chan types.JID, signaling.GroupCallMaxRemoteParticipants+1)}
	client := NewClient(host, ClientOptions{})
	targets := make([]types.JID, 0, signaling.GroupCallMaxRemoteParticipants+1)
	for index := 0; index <= signaling.GroupCallMaxRemoteParticipants; index++ {
		targets = append(targets, types.NewJID(fmt.Sprintf("1202555%04d", 100+index), types.DefaultUserServer))
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := client.GroupCall(ctx, targets, GroupCallOptions{CallOptions: facadeTestOptions()})
	if ctx.Err() != nil {
		t.Fatal("oversized input must fail without waiting for recipient IQs")
	}
	if !isSetupError(err, fmt.Sprintf("group call requires 2..=%d remote users", signaling.GroupCallMaxRemoteParticipants)) {
		t.Fatalf("err = %v", err)
	}
	if len(host.resolutions) != 0 {
		t.Fatal("oversized input resolved recipients")
	}
}

func invitedParticipant(jid types.JID, state string) signaling.GroupCallParticipant {
	participant := signaling.NewGroupCallParticipant(jid, nil)
	participant.State = &state
	return participant
}

func TestGroupInvitesEnforceMembershipAndConnectedLimits(t *testing.T) {
	creator := lidJID("111111111111111", 0)
	participants := make([]signaling.GroupCallParticipant, 0, signaling.GroupCallMaxParticipants)
	for index := 0; index < signaling.GroupCallMaxParticipants; index++ {
		participants = append(participants, invitedParticipant(lidJID(fmt.Sprintf("200000000000%03d", index), 0), "disconnected"))
	}
	snapshot := groupSnapshot("GROUP-CALL", creator, 1, "audio", participants...)
	if err := ensureGroupInviteCapacity(&snapshot, false); !isMediaError(err, "group participant limit reached") {
		t.Fatalf("err = %v", err)
	}
	if err := ensureGroupInviteCapacity(&snapshot, true); err != nil {
		t.Fatalf("ringing an existing member does not add a membership slot: %v", err)
	}
	snapshot.Participants = snapshot.Participants[:2]
	for i := range snapshot.Participants {
		snapshot.Participants[i].State = connectedState()
	}
	snapshot.ConnectedLimit = 2
	if err := ensureGroupInviteCapacity(&snapshot, false); !isMediaError(err, "group connected-participant limit reached") {
		t.Fatalf("err = %v", err)
	}
	snapshot.ConnectedLimit = 0
	if err := ensureGroupInviteCapacity(&snapshot, false); err != nil {
		t.Fatalf("unlimited = %v", err)
	}
}

func insertGroupCall(registry *engine.CallRegistry, creator types.JID) uint64 {
	return registry.InsertGroup(signaling.NewOutgoingCallSession("GROUP-CALL", callServiceJID("GROUP-CALL"), creator))
}

func TestGroupInviteContextRevalidatesTheLatestRosterAndMedia(t *testing.T) {
	registry := engine.NewCallRegistry()
	creator := lidJID("111111111111111", 0)
	target := lidJID("222222222222222", 0)
	connected := lidJID("333333333333333", 0)
	generation := insertGroupCall(registry, creator)
	update := func(transactionID uint32, mediaKind, targetState string, connectedLimit uint32) signaling.GroupCallUpdate {
		snapshot := groupSnapshot("GROUP-CALL", creator, transactionID, mediaKind, invitedParticipant(connected, "connected"), invitedParticipant(target, targetState))
		snapshot.ConnectedLimit = connectedLimit
		return snapshot
	}
	if applied := registry.ApplyGroupUpdateIfCurrent(update(1, "audio", "disconnected", 32), generation); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	if _, video, err := currentGroupInviteOfferContext(registry, "GROUP-CALL", generation, target, target, true); err != nil || video {
		t.Fatalf("initial disconnected target = %v %v", video, err)
	}
	if applied := registry.ApplyGroupUpdateIfCurrent(update(2, "video", "disconnected", 32), generation); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	if _, video, err := currentGroupInviteOfferContext(registry, "GROUP-CALL", generation, target, target, true); err != nil || !video {
		t.Fatalf("a newer roster's video mode must replace the pre-await offer mode: %v %v", video, err)
	}
	if applied := registry.ApplyGroupUpdateIfCurrent(update(3, "video", "connected", 32), generation); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	if _, _, err := currentGroupInviteOfferContext(registry, "GROUP-CALL", generation, target, target, true); !isMediaError(err, "ring target is already connected") {
		t.Fatalf("err = %v", err)
	}
	if applied := registry.ApplyGroupUpdateIfCurrent(update(4, "video", "disconnected", 1), generation); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	outsider := lidJID("444444444444444", 0)
	if _, _, err := currentGroupInviteOfferContext(registry, "GROUP-CALL", generation, outsider, outsider, false); !isMediaError(err, "group connected-participant limit reached") {
		t.Fatalf("err = %v", err)
	}
	registry.RemoveIfCurrent("GROUP-CALL", generation)
}

func TestNewGroupInviteContextExcludesDisconnectedMembers(t *testing.T) {
	registry := engine.NewCallRegistry()
	creator := lidJID("111111111111111", 0)
	connected := lidJID("222222222222222", 0)
	disconnected := lidJID("333333333333333", 0)
	target := lidJID("444444444444444", 0)
	generation := insertGroupCall(registry, creator)
	snapshot := groupSnapshot("GROUP-CALL", creator, 1, "audio", invitedParticipant(connected, "connected"), invitedParticipant(disconnected, "disconnected"))
	if applied := registry.ApplyGroupUpdateIfCurrent(snapshot, generation); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	participants, video, err := currentGroupInviteOfferContext(registry, "GROUP-CALL", generation, target, target, false)
	if err != nil || video || len(participants) != 1 || participants[0].JID != connected {
		t.Fatalf("new target = %+v %v %v", participants, video, err)
	}
}

func TestGroupInviteContextMatchesPNAndLIDRosterAliases(t *testing.T) {
	registry := engine.NewCallRegistry()
	creator := lidJID("111111111111111", 0)
	connected := lidJID("222222222222222", 0)
	targetLID := lidJID("333333333333333", 0)
	targetPN := types.NewJID("12025550123", types.DefaultUserServer)
	generation := insertGroupCall(registry, creator)
	snapshot := groupSnapshot("GROUP-CALL", creator, 1, "audio", invitedParticipant(connected, "connected"), invitedParticipant(targetPN, "disconnected"))
	if applied := registry.ApplyGroupUpdateIfCurrent(snapshot, generation); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	participants, video, err := currentGroupInviteOfferContext(registry, "GROUP-CALL", generation, targetLID, targetPN, true)
	if err != nil || video || len(participants) != 1 || participants[0].JID != connected {
		t.Fatalf("the PN request and resolved LID identify the same disconnected member: %+v %v %v", participants, video, err)
	}
	if _, _, err := currentGroupInviteOfferContext(registry, "GROUP-CALL", generation, targetLID, targetPN, false); !isMediaError(err, "invite target already belongs to the call") {
		t.Fatalf("err = %v", err)
	}
}

func TestInitialGroupOfferAckMustPreserveRequestedMedia(t *testing.T) {
	update := func(mediaKind string) *signaling.GroupCallUpdate {
		snapshot := groupSnapshot("GROUP-CALL", lidJID("111111111111111", 0), 1, mediaKind)
		return &snapshot
	}
	if ensureGroupOfferMedia(update("audio"), false) != nil || ensureGroupOfferMedia(update("video"), true) != nil {
		t.Fatal("matching media refused")
	}
	if ensureGroupOfferMedia(update("audio"), true) == nil || ensureGroupOfferMedia(update("video"), false) == nil {
		t.Fatal("changed media accepted")
	}
}

func epochTransaction(update *signaling.GroupCallUpdate) (uint32, bool) {
	if update == nil {
		return 0, false
	}
	return update.TransactionID, true
}

func TestOvertakenGroupOfferAckKeepsItsUnfulfilledRekeyRequest(t *testing.T) {
	ack := groupSnapshot("GROUP-CALL", lidJID("111111111111111", 0), 5, "audio")
	ack.RekeyRequested = true
	current := ack
	current.TransactionID = 6
	current.RekeyRequested = false
	if tx, ok := epochTransaction(groupOfferEpochUpdate(&ack, &current, 0, false)); !ok || tx != 6 {
		t.Fatal("the ACK request must fan out against the authoritative overtaking roster")
	}
	if groupOfferEpochUpdate(&ack, &current, 4, true) == nil {
		t.Fatal("an older retained epoch must fan out")
	}
	if groupOfferEpochUpdate(&ack, &current, 5, true) != nil || groupOfferEpochUpdate(&ack, &current, 6, true) != nil {
		t.Fatal("a retained epoch at or after the request must suppress the fan-out")
	}
}

func TestATransactionZeroOfferAckDefersItsRekeyRequest(t *testing.T) {
	partial := func(transactionID uint32) signaling.GroupCallUpdate {
		update := groupSnapshot("GROUP-CALL", lidJID("111111111111111", 0), transactionID, "audio")
		update.ConnectedLimit = 0
		update.RekeyRequested = true
		return update
	}
	ack := partial(0)
	if groupOfferEpochUpdate(&ack, &ack, 0, false) != nil {
		t.Fatal("the partial roster carries no valid key transaction to fan out under")
	}
	ordered := partial(1)
	ordered.RekeyRequested = false
	if tx, ok := epochTransaction(groupOfferEpochUpdate(&ack, &ordered, 0, false)); !ok || tx != 1 {
		t.Fatal("an ordered roster overtaking the ack answers its request at its own transaction")
	}
	fulfilled := partial(1)
	if groupOfferEpochUpdate(&fulfilled, &ordered, 1, true) != nil {
		t.Fatal("a retained equal epoch still stands in for a new fan-out")
	}
	newer := partial(2)
	newer.RekeyRequested = false
	if tx, ok := epochTransaction(groupOfferEpochUpdate(&ack, &newer, 1, true)); !ok || tx != 2 {
		t.Fatal("a retained epoch older than the overtaking roster does not answer this request")
	}
	if groupOfferEpochUpdate(&ack, &newer, 2, true) != nil {
		t.Fatal("a retained epoch equal to the overtaking roster already answers it")
	}
}

func TestDelayedCallLinkAdmissionMustPreserveIdentityAndRequestedMedia(t *testing.T) {
	creator := lidJID("111111111111111", 0)
	update := func(mediaKind string) *signaling.GroupCallUpdate {
		snapshot := groupSnapshot("GROUP-CALL", creator, 1, mediaKind)
		return &snapshot
	}
	if ensureCallLinkAdmittedMedia(update("audio"), signaling.CallLinkAudio) != nil || ensureCallLinkAdmittedMedia(update("video"), signaling.CallLinkVideo) != nil {
		t.Fatal("matching media refused")
	}
	if ensureCallLinkAdmittedMedia(update("audio"), signaling.CallLinkVideo) == nil || ensureCallLinkAdmittedMedia(update("video"), signaling.CallLinkAudio) == nil {
		t.Fatal("changed media accepted")
	}
	if ensureCallLinkAdmittedSnapshot(update("audio"), creator, signaling.CallLinkAudio) != nil {
		t.Fatal("matching snapshot refused")
	}
	if ensureCallLinkAdmittedSnapshot(update("audio"), lidJID("222222222222222", 0), signaling.CallLinkAudio) == nil {
		t.Fatal("changed creator accepted")
	}
}
