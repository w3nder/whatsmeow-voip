package voip

import (
	"context"
	"errors"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func muteStanza(from types.JID, id, callID string, creator types.JID, state string) *waBinary.Node {
	sent := signaling.BuildMuteV2(callID, from, creator, id, state == "1")
	child := sent.GetChildren()[0]
	child.Attrs["mute-state"] = state
	return callStanza(from, id, nil, child)
}

func TestParsePeerMuteReadsTheElementTheLibrarySends(t *testing.T) {
	creator := fakeCallerLID()
	for _, muted := range []bool{true, false} {
		node := signaling.BuildMuteV2("CALL-ID-0001", creator, creator, "MUTE-WRAPPER", muted)
		node.Attrs["from"] = creator
		mute, err := ParsePeerMute(&node)
		if err != nil {
			t.Fatalf("parse %v: %v", muted, err)
		}
		if mute.CallID != "CALL-ID-0001" || mute.CallCreator != creator || mute.From != creator || mute.Participant != nil || mute.Muted != muted {
			t.Fatalf("mute = %#v", mute)
		}
	}
}

func TestParsePeerMuteRejectsMalformedControls(t *testing.T) {
	creator := fakeCallerLID()
	for _, tc := range []struct {
		name string
		edit func(node *waBinary.Node)
		want error
	}{
		{"state", func(node *waBinary.Node) { node.GetChildren()[0].Attrs["mute-state"] = "2" }, ErrPeerMuteState},
		{"missing state", func(node *waBinary.Node) { delete(node.GetChildren()[0].Attrs, "mute-state") }, ErrPeerMuteState},
		{"call id", func(node *waBinary.Node) { delete(node.GetChildren()[0].Attrs, "call-id") }, ErrPeerMuteCallID},
		{"creator", func(node *waBinary.Node) { node.GetChildren()[0].Attrs["call-creator"] = 7 }, ErrPeerMuteCallCreator},
		{"from", func(node *waBinary.Node) { delete(node.Attrs, "from") }, ErrPeerMuteFrom},
		{"participant", func(node *waBinary.Node) { node.Attrs["participant"] = 7 }, ErrPeerMuteParticipant},
		{"missing", func(node *waBinary.Node) { node.Content = []waBinary.Node{{Tag: "future_call_action"}} }, ErrPeerMuteMissing},
	} {
		node := muteStanza(creator, "MUTE-MALFORMED", "CALL-ID-0001", creator, "1")
		tc.edit(node)
		if _, err := ParsePeerMute(node); !errors.Is(err, tc.want) {
			t.Fatalf("%s: err = %v", tc.name, err)
		}
	}
}

func TestKnownActionsTakePrecedenceOverPeerMute(t *testing.T) {
	creator := fakeCallerLID()
	node := muteStanza(creator, "MUTE-WITH-ACTION", "CALL-ID-0001", creator, "1")
	node.Content = append(node.GetChildren(), raiseHandChild("CALL-ID-0001", creator))
	if peerMuteChild(node) != nil {
		t.Fatal("a known call action owns the stanza")
	}
}

func TestADirectPeerMuteReachesTheCallEventsAndKeepsTheGenericAck(t *testing.T) {
	client, host, log := newSendingClient()
	registry := client.CallRegistry()
	caller := fakeCallerLID()
	generation := registry.Insert(signaling.NewIncomingCallSession("CALL-ID-0001", caller, caller))
	events := engine.NewUnboundedMailbox[engine.MediaEvent]()
	control, _ := engine.NewVideoControlChannel()
	registry.SetVideoChannels("CALL-ID-0001", generation, events, control, func() {})
	if client.HandleCallStanza(context.Background(), muteStanza(caller, "MUTE-RINGING", "CALL-ID-0001", caller, "1")) {
		t.Fatal("mute state leaves the generic ack to the router")
	}
	if _, err := events.TryRecv(); err == nil {
		t.Fatal("an unanswered call has no peer mute")
	}
	if !registry.TransitionIfCurrent("CALL-ID-0001", generation, signaling.CallPhaseActive) {
		t.Fatal("active")
	}
	outsider := types.NewJID("333333333333333", types.HiddenUserServer)
	if client.HandleCallStanza(context.Background(), muteStanza(outsider, "MUTE-OUTSIDER", "CALL-ID-0001", caller, "1")) {
		t.Fatal("an outsider's mute state still gets the generic ack")
	}
	if _, err := events.TryRecv(); err == nil {
		t.Fatal("an outsider cannot change the peer mute")
	}
	for _, state := range []string{"1", "0"} {
		if client.HandleCallStanza(context.Background(), muteStanza(caller, "MUTE-"+state, "CALL-ID-0001", caller, state)) {
			t.Fatal("mute state leaves the generic ack to the router")
		}
		event, err := events.TryRecv()
		changed, ok := event.(engine.PeerMuteChangedEvent)
		if err != nil || !ok || changed.Participant != caller || changed.Muted != (state == "1") {
			t.Fatalf("peer mute %s: %#v %v", state, event, err)
		}
	}
	if sent := host.sentNodes(); len(sent) != 0 {
		t.Fatalf("mute state sends nothing itself: %v", sent)
	}
	if len(log.all()) != 0 {
		t.Fatal("peer mute is a call-scoped event, not an application call event")
	}
	registry.RemoveIfCurrent("CALL-ID-0001", generation)
}

func TestMalformedPeerMuteKeepsTheGenericAckAndPublishesNothing(t *testing.T) {
	client, host, _ := newSendingClient()
	registry := client.CallRegistry()
	caller := fakeCallerLID()
	generation := registry.Insert(signaling.NewIncomingCallSession("CALL-ID-0001", caller, caller))
	registry.TransitionIfCurrent("CALL-ID-0001", generation, signaling.CallPhaseActive)
	events := engine.NewUnboundedMailbox[engine.MediaEvent]()
	control, _ := engine.NewVideoControlChannel()
	registry.SetVideoChannels("CALL-ID-0001", generation, events, control, func() {})
	if client.HandleCallStanza(context.Background(), muteStanza(caller, "MUTE-BAD", "CALL-ID-0001", caller, "x")) {
		t.Fatal("a malformed mute state leaves the generic ack to the router")
	}
	if len(host.sentNodes()) != 0 {
		t.Fatal("no typed ack exists for mute state")
	}
	if _, err := events.TryRecv(); err == nil {
		t.Fatal("a malformed mute state is not published")
	}
	registry.RemoveIfCurrent("CALL-ID-0001", generation)
}

func TestAGroupParticipantMuteReachesTheCallEvents(t *testing.T) {
	client, host, _ := newSendingClient()
	creator := fakeCallerLID()
	registry := client.CallRegistry()
	session := signaling.NewOutgoingCallSession("GROUP-CALL", callServiceTestJID("GROUP-CALL"), creator)
	generation := registry.Insert(session)
	if applied := registry.ApplyGroupUpdate(groupSnapshot("GROUP-CALL", creator, 1, "audio", rosterMember(creator, true, withDevice(creator, 1)))); applied != signaling.GroupStateApplied {
		t.Fatalf("apply %v", applied)
	}
	events := engine.NewUnboundedMailbox[engine.MediaEvent]()
	control, _ := engine.NewVideoControlChannel()
	registry.SetVideoChannels("GROUP-CALL", generation, events, control, func() {})
	outsider := lidJID("999999999999999", 9)
	for _, participant := range []types.JID{outsider, withDevice(creator, 1)} {
		node := muteStanza(callServiceTestJID("GROUP-CALL"), "GROUP-MUTE", "GROUP-CALL", creator, "1")
		node.Attrs["participant"] = participant
		if client.HandleCallStanza(context.Background(), node) {
			t.Fatal("mute state leaves the generic ack to the router")
		}
	}
	event, err := events.TryRecv()
	changed, ok := event.(engine.PeerMuteChangedEvent)
	if err != nil || !ok || changed.Participant.ToNonAD() != creator.ToNonAD() || !changed.Muted {
		t.Fatalf("participant mute: %#v %v", event, err)
	}
	if _, err := events.TryRecv(); err == nil {
		t.Fatal("only the roster member's mute comes through")
	}
	if len(host.sentNodes()) != 0 {
		t.Fatal("mute state sends nothing itself")
	}
	registry.RemoveIfCurrent("GROUP-CALL", generation)
}
