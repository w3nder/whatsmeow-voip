package voip

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func ringingGroupUpdate(callID string, creator types.JID) signaling.GroupCallUpdate {
	return groupSnapshot(callID, creator, 1, "audio")
}

func incomingGroupOffer(callID, stanzaID string, creator types.JID, update signaling.GroupCallUpdate) *signaling.IncomingCall {
	ts := time.Unix(1766847151, 0)
	group := update
	return &signaling.IncomingCall{
		From:      creator,
		StanzaID:  stanzaID,
		Timestamp: &ts,
		Action:    signaling.OfferAction{CallRef: signaling.CallRef{CallID: callID, CallCreator: creator}, Joinable: true},
		Group:     &group,
	}
}

func insertRingingGroup(t *testing.T, registry *engine.CallRegistry, callID string, creator types.JID, update signaling.GroupCallUpdate) uint64 {
	t.Helper()
	session := signaling.NewIncomingCallSession(callID, creator, creator)
	group := update
	session.Group = &group
	generation, ok, applied := registry.InsertRingingGroupIfInactive(session)
	if !ok || applied != signaling.GroupStateApplied {
		t.Fatalf("ringing group = %v %v", ok, applied)
	}
	return generation
}

func TestRejectingAnIncomingGroupOfferRemovesItsRingingGeneration(t *testing.T) {
	client, _, _ := newTestClient()
	creator := testCaller()
	callID := "INCOMING-GROUP-CALL"
	generation := insertRingingGroup(t, client.CallRegistry(), callID, creator, ringingGroupUpdate(callID, creator))
	if err := client.RejectCall(context.Background(), callID, creator, creator); err != nil {
		t.Fatalf("reject: %v", err)
	}
	if current, ok := client.CallRegistry().GenerationOf(callID); ok && current == generation {
		t.Fatal("reject must reap the exact eagerly registered group offer")
	}
}

func TestRejectingAStaleGroupOfferEventPreservesTheReplacementGeneration(t *testing.T) {
	client, host, _ := newTestClient()
	registry := client.CallRegistry()
	creator := testCaller()
	callID := "REPLACED-INCOMING-GROUP-CALL"
	update := ringingGroupUpdate(callID, creator)
	stale := insertRingingGroup(t, registry, callID, creator, update)
	incoming := incomingGroupOffer(callID, "STALE-GROUP-OFFER", creator, update)
	incoming.SetRingingGeneration(stale)
	replacementSession := signaling.NewIncomingCallSession(callID, creator, creator)
	group := update
	replacementSession.Group = &group
	replacement := registry.InsertRingingGroup(replacementSession)
	if err := client.Reject(context.Background(), incoming); !errors.Is(err, ErrCallEndedDuringSetup) {
		t.Fatalf("err = %v", err)
	}
	if host.sendAttempts() != 0 {
		t.Fatal("a stale application event must not reject the replacement on the wire")
	}
	if current, ok := registry.GenerationOf(callID); !ok || current != replacement {
		t.Fatal("a retained application event must not reap a newer same-id generation")
	}
	if ringing, ok := registry.RingingGroupGeneration(callID, creator); !ok || ringing != replacement {
		t.Fatal("the newer offer must remain available for the application to answer or reject")
	}
	registry.RemoveIfCurrent(callID, replacement)
	registry.TakeRinging(callID)
}

func groupControlSession(callID string, creator, participant types.JID, mediaKind string) *signaling.CallSession {
	session := signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator)
	update := groupSnapshot(callID, creator, 1, mediaKind, rosterMember(participant, false, ownTestJID()))
	session.Group = &update
	return session
}

func TestLocalGroupControlsCommitStateEventsAndScreenKeyframeGate(t *testing.T) {
	client, host, _ := newTestClient()
	ctx := context.Background()
	participant := ownTestJID().ToNonAD()
	creator := participant
	callID := "TEST-GROUP-CONTROLS"
	registry := client.CallRegistry()
	generation := registry.Insert(groupControlSession(callID, creator, participant, "video"))
	events := engine.NewBoundedMailbox[engine.MediaEvent](4)
	videoTx, videoRx := engine.NewVideoControlChannel()
	registry.SetVideoChannels(callID, generation, events, videoTx, func() {})

	if err := client.SetHandRaised(ctx, callID, creator, true); err != nil {
		t.Fatalf("raise hand: %v", err)
	}
	if !registry.GroupState(callID).IsHandRaised(participant) {
		t.Fatal("hand not raised")
	}
	if evt, err := events.TryRecv(); err != nil {
		t.Fatalf("hand event: %v", err)
	} else if raised, ok := evt.(engine.HandRaisedEvent); !ok || raised.Participant != participant || !raised.Raised {
		t.Fatalf("hand event = %#v", evt)
	}

	id := uint32(7)
	if err := client.SetScreenShare(ctx, callID, creator, signaling.ScreenShareStarted, &id); err == nil {
		t.Fatal("a call without a local video plane must not advertise an unsendable screen share")
	}
	if host.sendAttempts() != 1 {
		t.Fatal("the rejected screen-share transition must stay off the wire")
	}
	if !registry.SetIsVideo(callID, generation, true) {
		t.Fatal("set video")
	}
	if err := client.SetScreenShare(ctx, callID, creator, signaling.ScreenShareStarted, &id); err != nil {
		t.Fatalf("start screen share: %v", err)
	}
	share, ok := registry.GroupState(callID).ScreenShareOf(participant)
	if !ok || share.State != signaling.ScreenShareStarted || share.Version != 2 || share.ScreenShareID == nil || *share.ScreenShareID != 7 {
		t.Fatalf("share = %+v %v", share, ok)
	}
	if evt, err := events.TryRecv(); err != nil {
		t.Fatalf("share event: %v", err)
	} else if changed, ok := evt.(engine.ScreenShareChangedEvent); !ok || changed.Participant != participant || changed.ScreenShare.State != share.State || changed.ScreenShare.Version != share.Version || *changed.ScreenShare.ScreenShareID != 7 {
		t.Fatalf("share event = %#v", evt)
	}
	if control, err := videoRx.TryRecv(); err != nil || control.Kind != engine.VideoControlRequireKeyframe {
		t.Fatalf("starting a replacement screen source must re-arm the H.264 recovery gate: %+v %v", control, err)
	}

	if err := client.SetScreenShare(ctx, callID, creator, signaling.ScreenShareStopped, nil); err != nil {
		t.Fatalf("stop screen share: %v", err)
	}
	if len(registry.GroupState(callID).ScreenShares()) != 0 {
		t.Fatal("screen share retained after stop")
	}
	if evt, err := events.TryRecv(); err != nil {
		t.Fatalf("stop event: %v", err)
	} else if changed, ok := evt.(engine.ScreenShareChangedEvent); !ok || changed.Participant != participant || changed.ScreenShare.State != signaling.ScreenShareStopped {
		t.Fatalf("stop event = %#v", evt)
	}
	if control, err := videoRx.TryRecv(); err != nil || control.Kind != engine.VideoControlRequireKeyframe {
		t.Fatalf("returning to the camera must re-arm the H.264 recovery gate: %+v %v", control, err)
	}
	if host.sendAttempts() != 3 {
		t.Fatalf("sent = %d", host.sendAttempts())
	}

	audioOnly := *registry.GroupStateIfCurrent(callID, generation).Snapshot()
	audioOnly.TransactionID = 2
	audioOnly.Media = "audio"
	if applied := registry.ApplyGroupUpdateIfCurrent(audioOnly, generation); applied != signaling.GroupStateApplied {
		t.Fatalf("downgrade = %v", applied)
	}
	other := uint32(8)
	if err := client.SetScreenShare(ctx, callID, creator, signaling.ScreenShareStarted, &other); err == nil {
		t.Fatal("an authoritative audio downgrade must disable screen sharing even if local video was negotiated")
	}
	if host.sendAttempts() != 3 {
		t.Fatal("the rejected post-downgrade transition must stay off the wire")
	}

	replacementCreator := lidJID("222222222222222", 0)
	replacement := registry.Insert(groupControlSession(callID, replacementCreator, participant, "video"))
	if err := client.SetHandRaised(ctx, callID, creator, true); err == nil {
		t.Fatal("stale creator metadata cannot mutate a replacement generation")
	}
	if host.sendAttempts() != 3 {
		t.Fatal("a stale group identity must be rejected before signaling")
	}
	registry.RemoveIfCurrent(callID, replacement)
}

func TestLocalGroupControlsWaitForTheAuthoritativeTransitionLane(t *testing.T) {
	client, host, _ := newTestClient()
	participant := ownTestJID().ToNonAD()
	creator := participant
	callID := "TEST-GROUP-CONTROL-SERIALIZATION"
	registry := client.CallRegistry()
	generation := registry.Insert(groupControlSession(callID, creator, participant, "video"))
	if !registry.SetIsVideo(callID, generation, true) {
		t.Fatal("set video")
	}
	lock, ok := registry.GroupTransitionLock(callID, generation)
	if !ok {
		t.Fatal("group transition lane")
	}

	lock.Lock(nil)
	hand := make(chan error, 1)
	go func() {
		hand <- client.SetHandRaisedForGeneration(context.Background(), callID, creator, generation, true)
	}()
	time.Sleep(20 * time.Millisecond)
	if host.sendAttempts() != 0 {
		t.Fatal("raise-hand signaling must wait for an authoritative transition")
	}
	lock.Unlock()
	if err := <-hand; err != nil {
		t.Fatalf("raise hand: %v", err)
	}

	lock.Lock(nil)
	screen := make(chan error, 1)
	id := uint32(7)
	go func() {
		screen <- client.SetScreenShareForGeneration(context.Background(), callID, creator, generation, signaling.ScreenShareStarted, &id)
	}()
	time.Sleep(20 * time.Millisecond)
	if host.sendAttempts() != 1 {
		t.Fatal("screen-share signaling must wait for an authoritative transition")
	}
	lock.Unlock()
	if err := <-screen; err != nil {
		t.Fatalf("screen share: %v", err)
	}
	if host.sendAttempts() != 2 {
		t.Fatalf("sent = %d", host.sendAttempts())
	}
	registry.RemoveIfCurrent(callID, generation)
}

func TestDirectCallsRejectGroupControlsBeforeSending(t *testing.T) {
	client, host, _ := newTestClient()
	callID := "TEST-DIRECT-CONTROLS"
	creator := ownTestJID().ToNonAD()
	generation := client.CallRegistry().Insert(signaling.NewOutgoingCallSession(callID, lidJID("222222222222222", 0), creator))
	if err := client.SetHandRaised(context.Background(), callID, creator, true); err == nil {
		t.Fatal("raise hand accepted on a direct call")
	}
	id := uint32(7)
	if err := client.SetScreenShare(context.Background(), callID, creator, signaling.ScreenShareStarted, &id); err == nil {
		t.Fatal("screen share accepted on a direct call")
	}
	if host.sendAttempts() != 0 {
		t.Fatal("group-only controls must not be emitted for a direct call")
	}
	if client.CallRegistry().GroupState(callID) != nil {
		t.Fatal("direct call grew group state")
	}
	client.CallRegistry().RemoveIfCurrent(callID, generation)
}

func TestEarlyGroupInviteAcceptPreservesMediaAttachmentGeneration(t *testing.T) {
	client, _, _ := newTestClient()
	registry := client.CallRegistry()
	creator := testCallCreator()
	callID := "ATTACHABLE-GROUP-INVITE"
	update := ringingGroupUpdate(callID, creator)
	incoming := incomingGroupOffer(callID, "ATTACHABLE-GROUP-INVITE-STANZA", creator, update)
	generation := insertRingingGroup(t, registry, callID, creator, update)
	incoming.SetRingingGeneration(generation)
	if err := client.AcceptGroupInvite(context.Background(), incoming); err != nil {
		t.Fatalf("early accept: %v", err)
	}
	if ringing, ok := registry.RingingGroupGeneration(callID, creator); !ok || ringing != generation {
		t.Fatal("the media accept builder must still be able to claim the exact ringing generation")
	}
	if phase, ok := registry.PhaseIfCurrent(callID, generation); !ok || phase != signaling.CallPhaseRinging {
		t.Fatalf("phase = %v %v", phase, ok)
	}
	if !registry.TakeRinging(callID) {
		t.Fatal("not ringing")
	}
	registry.RemoveIfCurrent(callID, generation)
}

func TestGroupInvitePreacceptAndAcceptAreBoundToTheRetainedOfferGeneration(t *testing.T) {
	client, _, _ := newTestClient()
	registry := client.CallRegistry()
	creator := testCallCreator()
	callID := "REPLACED-GROUP-INVITE"
	update := ringingGroupUpdate(callID, creator)
	incoming := incomingGroupOffer(callID, "RETAINED-GROUP-INVITE", creator, update)
	retained := signaling.NewIncomingCallSession(callID, creator, creator)
	retainedGroup := update
	retained.Group = &retainedGroup
	stale := registry.InsertRingingGroup(retained)
	incoming.SetRingingGeneration(stale)
	replacement := signaling.NewIncomingCallSession(callID, creator, creator)
	replacementGroup := update
	replacement.Group = &replacementGroup
	current := registry.InsertRingingGroup(replacement)
	if err := client.PreacceptGroupInvite(context.Background(), incoming); !errors.Is(err, ErrCallEndedDuringSetup) {
		t.Fatalf("preaccept = %v", err)
	}
	if err := client.AcceptGroupInvite(context.Background(), incoming); !errors.Is(err, ErrCallEndedDuringSetup) {
		t.Fatalf("accept = %v", err)
	}
	if generation, ok := registry.GenerationOf(callID); !ok || generation != current {
		t.Fatal("replacement lost")
	}
	if phase, ok := registry.PhaseIfCurrent(callID, current); !ok || phase != signaling.CallPhaseRinging {
		t.Fatalf("phase = %v %v", phase, ok)
	}
}

func TestGroupInviteAcceptDoesNotConsumeAReplacementGeneration(t *testing.T) {
	client, host, _ := newTestClient()
	host.blocking = newBlockingTransport()
	registry := client.CallRegistry()
	creator := testCallCreator()
	callID := "ACTIVE-GROUP-INVITE"
	update := ringingGroupUpdate(callID, creator)
	incoming := incomingGroupOffer(callID, "GROUP-INVITE-STANZA", creator, update)
	stale := insertRingingGroup(t, registry, callID, creator, update)
	incoming.SetRingingGeneration(stale)
	done := make(chan error, 1)
	go func() {
		done <- client.AcceptGroupInvite(context.Background(), incoming)
	}()
	select {
	case <-host.blocking.started:
	case <-time.After(5 * time.Second):
		t.Fatal("accept send never entered")
	}
	replacement := signaling.NewIncomingCallSession(callID, creator, creator)
	group := update
	replacement.Group = &group
	current := registry.InsertRingingGroup(replacement)
	if current == stale {
		t.Fatal("replacement reused the generation")
	}
	host.blocking.releaseOne()
	if err := <-done; !errors.Is(err, ErrCallEndedDuringSetup) {
		t.Fatalf("accept = %v", err)
	}
	if generation, ok := registry.GenerationOf(callID); !ok || generation != current {
		t.Fatal("replacement lost")
	}
	if phase, ok := registry.PhaseIfCurrent(callID, current); !ok || phase != signaling.CallPhaseRinging {
		t.Fatalf("phase = %v %v", phase, ok)
	}
	if !registry.TakeRinging(callID) {
		t.Fatal("the stale accept must leave the replacement ringing")
	}
}
