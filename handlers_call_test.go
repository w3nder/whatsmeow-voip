package voip

import (
	"context"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func fakeCallerLID() types.JID {
	return types.NewJID("111111111111111", types.HiddenUserServer)
}

func handlerPeerLID() types.JID {
	return types.NewJID("222222222222222", types.HiddenUserServer)
}

func handlerOfferStanza() *waBinary.Node {
	return &waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"from": fakeCallerLID(), "id": "STANZA-ID-0001", "t": "1766847151"},
		Content: []waBinary.Node{{
			Tag:     "offer",
			Attrs:   waBinary.Attrs{"call-creator": fakeCallerLID(), "call-id": "CALL-ID-0001"},
			Content: []waBinary.Node{{Tag: "audio", Attrs: waBinary.Attrs{"enc": "opus", "rate": "16000"}}},
		}},
	}
}

func handlerTerminateStanza(from, creator types.JID, id string, reason string) *waBinary.Node {
	attrs := waBinary.Attrs{"call-creator": creator, "call-id": id}
	if reason != "" {
		attrs["reason"] = reason
	}
	return &waBinary.Node{
		Tag:     "call",
		Attrs:   waBinary.Attrs{"from": from, "id": "STANZA-TERM", "t": "1766847151"},
		Content: []waBinary.Node{{Tag: "terminate", Attrs: attrs}},
	}
}

func withDevice(jid types.JID, device uint16) types.JID {
	jid.Device = device
	return jid
}

func handle(t *testing.T, client *Client, node *waBinary.Node) {
	t.Helper()
	if client.HandleCallStanza(context.Background(), node) {
		t.Fatal("a non-typed control must not cancel the generic ack")
	}
}

func countMissed(events []any, id string) int {
	n := 0
	for _, evt := range events {
		if missed, ok := evt.(*signaling.MissedCall); ok && missed.CallID == id && missed.Reason == signaling.MissedRemote {
			n++
		}
	}
	return n
}

func TestCallServiceSenderIsTheExactCallAddress(t *testing.T) {
	const id = "GROUP-CALL"
	if !IsCallServiceSender(types.NewJID(id, signaling.CallServer), id) {
		t.Fatal("exact call address")
	}
	for _, sender := range []types.JID{
		types.NewJID("OTHER-CALL", signaling.CallServer),
		types.NewJID(id, types.HiddenUserServer),
		withDevice(types.NewJID(id, signaling.CallServer), 2),
		{User: id, Server: signaling.CallServer, RawAgent: 1},
		{User: id, Server: signaling.CallServer, Integrator: 1},
	} {
		if IsCallServiceSender(sender, id) {
			t.Fatalf("%+v must not be the call service", sender)
		}
	}
}

func TestRoutedCallSenderPrefersParticipantMetadata(t *testing.T) {
	wrapper := types.NewJID("GROUP-CALL", signaling.CallServer)
	participant := withDevice(handlerPeerLID(), 2)
	call := signaling.NewIncomingCallForTest(wrapper, "STANZA-GROUP-CONTROL", time.Unix(1766847151, 0), signaling.RaiseHandAction{CallRef: signaling.CallRef{CallID: "GROUP-CALL", CallCreator: fakeCallerLID()}, Raised: true})
	if got := RoutedCallSender(&call); got != wrapper {
		t.Fatalf("sender = %v", got)
	}
	call.Participant = &participant
	if got := RoutedCallSender(&call); got != participant {
		t.Fatalf("sender = %v", got)
	}
}

func TestGroupEpochKeysRequireTheExactProtocolLength(t *testing.T) {
	if ValidateGroupEpochKey(make([]byte, 32)) != nil {
		t.Fatal("32 bytes is valid")
	}
	if ValidateGroupEpochKey(make([]byte, 31)) == nil || ValidateGroupEpochKey(make([]byte, 33)) == nil {
		t.Fatal("other lengths are invalid")
	}
}

func TestNonVideoActionsKeepTheGenericAck(t *testing.T) {
	client, _, _ := newTestClient()
	handle(t, client, handlerOfferStanza())
}

func TestOfferDispatchesEvent(t *testing.T) {
	client, host, events := newTestClient()
	handle(t, client, handlerOfferStanza())
	seen := false
	for _, evt := range *events {
		if call, ok := evt.(*signaling.IncomingCall); ok && callID(call) == "CALL-ID-0001" {
			seen = true
		}
	}
	if !seen {
		t.Fatal("IncomingCall event must be dispatched")
	}
	if len(host.sentNodes()) < 1 {
		t.Fatal("handler must invoke the outbound send path for offer ack receipts")
	}
}

func TestUnrecognizedActionDoesNotDispatch(t *testing.T) {
	client, _, events := newTestClient()
	handle(t, client, &waBinary.Node{
		Tag:     "call",
		Attrs:   waBinary.Attrs{"from": fakeCallerLID(), "id": "S", "t": "1766847151"},
		Content: []waBinary.Node{{Tag: "surprise"}},
	})
	for _, evt := range *events {
		if _, ok := evt.(*signaling.IncomingCall); ok {
			t.Fatal("must not dispatch IncomingCall for unknown action")
		}
	}
}

func TestMalformedStanzaDoesNotErrorOrDispatch(t *testing.T) {
	client, _, events := newTestClient()
	handle(t, client, &waBinary.Node{
		Tag:     "call",
		Attrs:   waBinary.Attrs{"from": fakeCallerLID(), "id": "S"},
		Content: []waBinary.Node{{Tag: "offer", Attrs: waBinary.Attrs{"call-creator": fakeCallerLID(), "call-id": "X"}}},
	})
	for _, evt := range *events {
		if _, ok := evt.(*signaling.IncomingCall); ok {
			t.Fatal("a malformed offer must not dispatch")
		}
	}
}

func identityOrderOffer(id string) *waBinary.Node {
	return &waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"from": fakeCallerLID(), "id": "OFFER-" + id, "t": "1766847151"},
		Content: []waBinary.Node{{
			Tag:   "offer",
			Attrs: waBinary.Attrs{"call-id": id, "call-creator": fakeCallerLID(), "caller_pn": types.NewJID("15550000001", types.DefaultUserServer)},
		}},
	}
}

func TestOfferReceiptIsSentBeforeWaitingForIdentityLearning(t *testing.T) {
	client, host, _ := newTestClient()
	receipt := newTestGate()
	learn := newTestGate()
	host.receiptGate = receipt
	host.learnGate = learn
	done := make(chan bool, 1)
	go func() {
		done <- client.HandleCallStanza(context.Background(), identityOrderOffer("CALL-IDENTITY-ACK-ORDER"))
	}()
	select {
	case <-receipt.entered:
	case <-time.After(time.Second):
		t.Fatal("offer receipt send must start before identity learning waits")
	}
	if !client.CallRegistry().TakeRinging("CALL-IDENTITY-ACK-ORDER") {
		t.Fatal("the offer must ring before the receipt completes")
	}
	receipt.release <- struct{}{}
	select {
	case <-learn.entered:
	case <-time.After(time.Second):
		t.Fatal("identity learning never started")
	}
	select {
	case <-done:
		t.Fatal("after the receipt send, identity learning may wait")
	default:
	}
	learn.release <- struct{}{}
	if <-done {
		t.Fatal("offer cancelled the generic ack")
	}
}

func TestTerminatedOfferIsNotDispatchedAfterIdentityLearningWaits(t *testing.T) {
	client, host, events := newTestClient()
	learn := newTestGate()
	host.learnGate = learn
	done := make(chan bool, 1)
	go func() {
		done <- client.HandleCallStanza(context.Background(), identityOrderOffer("CALL-IDENTITY-TERMINATE-RACE"))
	}()
	select {
	case <-learn.entered:
	case <-time.After(time.Second):
		t.Fatal("identity learning never started")
	}
	if !client.CallRegistry().TakeRinging("CALL-IDENTITY-TERMINATE-RACE") {
		t.Fatal("a racing terminate must see the offer as ringing before identity learning waits")
	}
	learn.release <- struct{}{}
	<-done
	for _, evt := range *events {
		if _, ok := evt.(*signaling.IncomingCall); ok {
			t.Fatal("an offer terminated while identity learning waited must not be dispatched")
		}
	}
}

func TestAcceptDismissesOtherCalleeDevice(t *testing.T) {
	client, host, _ := newTestClient()
	peer := handlerPeerLID()
	creator := fakeCallerLID()
	sibling, accepting := withDevice(peer, 1), withDevice(peer, 2)
	session := signaling.NewOutgoingCallSession("CALL-ID-0001", peer, creator)
	session.RingDevices = []types.JID{sibling, accepting}
	client.CallRegistry().Insert(session)
	handle(t, client, &waBinary.Node{
		Tag:     "call",
		Attrs:   waBinary.Attrs{"from": types.NewJID("CALL-ID-0001", signaling.CallServer), "participant": accepting, "id": "STANZA-ACCEPT", "t": "1766847151"},
		Content: []waBinary.Node{{Tag: "accept", Attrs: waBinary.Attrs{"call-creator": creator, "call-id": "CALL-ID-0001"}}},
	})
	var calls []waBinary.Node
	for _, node := range host.sentNodes() {
		if node.Tag == "call" {
			calls = append(calls, node)
		}
	}
	var dismiss *waBinary.Node
	for i := range calls {
		if children := calls[i].GetChildren(); len(children) > 0 && children[0].Tag == "terminate" {
			dismiss = &calls[i]
		}
	}
	if dismiss == nil {
		t.Fatal("a dismiss <terminate> must be sent")
	}
	if to, _ := dismiss.Attrs["to"].(types.JID); to != sibling {
		t.Fatalf("dismiss to %v", dismiss.Attrs["to"])
	}
	if _, ok := dismiss.Attrs["id"]; !ok {
		t.Fatal("wrapper needs an id")
	}
	term := dismiss.GetChildren()[0]
	if term.Attrs["reason"] != "accepted_elsewhere" {
		t.Fatalf("reason %v", term.Attrs["reason"])
	}
	if _, ok := term.GetOptionalChildByTag("destination"); ok {
		t.Fatal("terminate must not use a <destination> block")
	}
	if _, _, ok := client.CallRegistry().TakeDismissTargets("CALL-ID-0001"); ok {
		t.Fatal("the rung device set must be consumed one-shot")
	}
	if len(calls) != 2 {
		t.Fatalf("the routed answerer must not receive accepted_elsewhere: %d call stanzas", len(calls))
	}
}

func perDeviceReject(t *testing.T, device types.JID, reason string, children []waBinary.Node) {
	t.Helper()
	client, _, _ := newTestClient()
	peer := handlerPeerLID()
	creator := fakeCallerLID()
	session := signaling.NewOutgoingCallSession("CALL-ID-0001", peer, creator)
	session.RingDevices = []types.JID{device, withDevice(peer, 2)}
	client.CallRegistry().Insert(session)
	handle(t, client, &waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"from": device, "id": "STANZA-REJECT", "t": "1766847151"},
		Content: []waBinary.Node{{
			Tag:     "reject",
			Attrs:   waBinary.Attrs{"call-creator": creator, "call-id": "CALL-ID-0001", "count": "0", "reason": reason},
			Content: children,
		}},
	})
	if _, ok := client.CallRegistry().GenerationOf("CALL-ID-0001"); !ok {
		t.Fatalf("a %s reject must not end the call for the others", reason)
	}
	if _, _, ok := client.CallRegistry().TakeDismissTargets("CALL-ID-0001"); !ok {
		t.Fatalf("the one-shot rung set must survive a %s reject", reason)
	}
}

func TestBusyRejectKeepsTheCallAndTheRungSet(t *testing.T) {
	perDeviceReject(t, withDevice(handlerPeerLID(), 1), "busy", nil)
}

func TestEncRejectKeepsTheCallAndTheRungSet(t *testing.T) {
	perDeviceReject(t, withDevice(handlerPeerLID(), 75), "enc", []waBinary.Node{{Tag: "registration", Content: []byte{0x12, 0x34, 0x56, 0x78}}})
}

func TestRejectWithoutBusyStillEndsTheCall(t *testing.T) {
	client, _, _ := newTestClient()
	peer := handlerPeerLID()
	creator := fakeCallerLID()
	client.CallRegistry().Insert(signaling.NewOutgoingCallSession("CALL-ID-0001", peer, creator))
	handle(t, client, &waBinary.Node{
		Tag:     "call",
		Attrs:   waBinary.Attrs{"from": withDevice(peer, 1), "id": "STANZA-DECLINE", "t": "1766847151"},
		Content: []waBinary.Node{{Tag: "reject", Attrs: waBinary.Attrs{"call-creator": creator, "call-id": "CALL-ID-0001"}}},
	})
	if _, ok := client.CallRegistry().GenerationOf("CALL-ID-0001"); ok {
		t.Fatal("an explicit decline must still end the call")
	}
}

func audioGroupUpdate(id string, creator types.JID) *signaling.GroupCallUpdate {
	return &signaling.GroupCallUpdate{
		CallID:         id,
		CallCreator:    creator,
		TransactionID:  1,
		Media:          "audio",
		ConnectedLimit: 32,
		Joinable:       true,
		AVUpgradable:   true,
	}
}

func TestParticipantRejectKeepsTheActiveGroupCall(t *testing.T) {
	client, _, _ := newTestClient()
	creator := fakeCallerLID()
	const id = "GROUP-CALL"
	session := signaling.NewOutgoingCallSession(id, types.NewJID(id, signaling.CallServer), creator)
	session.Group = audioGroupUpdate(id, creator)
	generation := client.CallRegistry().Insert(session)
	handle(t, client, &waBinary.Node{
		Tag:     "call",
		Attrs:   waBinary.Attrs{"from": handlerPeerLID(), "id": "STANZA-GROUP-DECLINE", "t": "1766847151"},
		Content: []waBinary.Node{{Tag: "reject", Attrs: waBinary.Attrs{"call-creator": creator, "call-id": id}}},
	})
	if current, ok := client.CallRegistry().GenerationOf(id); !ok || current != generation {
		t.Fatal("one participant declining an invite must not terminate group media")
	}
	client.CallRegistry().RemoveIfCurrent(id, generation)
}

func TestParticipantRejectKeepsAPreAckOutgoingGroupCall(t *testing.T) {
	client, _, _ := newTestClient()
	creator := fakeCallerLID()
	const id = "PRE-ACK-GROUP-CALL"
	generation := client.CallRegistry().InsertGroup(signaling.NewOutgoingCallSession(id, types.NewJID(id, signaling.CallServer), creator))
	handle(t, client, &waBinary.Node{
		Tag:     "call",
		Attrs:   waBinary.Attrs{"from": handlerPeerLID(), "id": "STANZA-PRE-ACK-GROUP-DECLINE", "t": "1766847151"},
		Content: []waBinary.Node{{Tag: "reject", Attrs: waBinary.Attrs{"call-creator": creator, "call-id": id}}},
	})
	if current, ok := client.CallRegistry().GenerationOf(id); !ok || current != generation {
		t.Fatal("the explicit group marker must protect the pre-ACK generation")
	}
	client.CallRegistry().RemoveIfCurrent(id, generation)
}

func TestOnlyTheCreatorCanTerminateAnActiveGroupCall(t *testing.T) {
	client, _, _ := newTestClient()
	creator := fakeCallerLID()
	const id = "GROUP-CALL"
	session := signaling.NewOutgoingCallSession(id, types.NewJID(id, signaling.CallServer), creator)
	session.Group = audioGroupUpdate(id, creator)
	generation := client.CallRegistry().Insert(session)
	routed := func(participant types.JID, stanza string) *waBinary.Node {
		return &waBinary.Node{
			Tag:     "call",
			Attrs:   waBinary.Attrs{"from": types.NewJID(id, signaling.CallServer), "participant": participant, "id": stanza, "t": "1766847151"},
			Content: []waBinary.Node{{Tag: "terminate", Attrs: waBinary.Attrs{"call-creator": creator, "call-id": id}}},
		}
	}
	handle(t, client, routed(withDevice(handlerPeerLID(), 2), "STANZA-PARTICIPANT-TERM"))
	if current, ok := client.CallRegistry().GenerationOf(id); !ok || current != generation {
		t.Fatal("one participant must not terminate the whole group call")
	}
	handle(t, client, routed(withDevice(creator, 1), "STANZA-CREATOR-TERM"))
	if _, ok := client.CallRegistry().GenerationOf(id); ok {
		t.Fatal("the creator's terminate must still end the group call")
	}
}

func TestTerminateTearsDownTheCall(t *testing.T) {
	client, _, _ := newTestClient()
	peer := handlerPeerLID()
	creator := fakeCallerLID()
	client.CallRegistry().Insert(signaling.NewOutgoingCallSession("CALL-ID-0001", peer, creator))
	handle(t, client, handlerTerminateStanza(withDevice(peer, 1), creator, "CALL-ID-0001", ""))
	if _, ok := client.CallRegistry().GenerationOf("CALL-ID-0001"); ok {
		t.Fatal("a peer <terminate> must remove the call from the registry")
	}
}

func TestUnansweredIncomingTerminateSurfacesMissedCall(t *testing.T) {
	client, _, events := newTestClient()
	handle(t, client, handlerOfferStanza())
	handle(t, client, handlerTerminateStanza(fakeCallerLID(), fakeCallerLID(), "CALL-ID-0001", ""))
	if n := countMissed(*events, "CALL-ID-0001"); n != 1 {
		t.Fatalf("missed = %d", n)
	}
}

func TestDuplicateTerminateDoesNotRefireMissedCall(t *testing.T) {
	client, _, events := newTestClient()
	handle(t, client, handlerOfferStanza())
	for range 2 {
		handle(t, client, handlerTerminateStanza(fakeCallerLID(), fakeCallerLID(), "CALL-ID-0001", ""))
	}
	if n := countMissed(*events, "CALL-ID-0001"); n != 1 {
		t.Fatalf("missed = %d", n)
	}
}

func TestOutgoingCallTerminateDoesNotSurfaceMissedCall(t *testing.T) {
	client, _, events := newTestClient()
	peer := handlerPeerLID()
	creator := fakeCallerLID()
	client.CallRegistry().Insert(signaling.NewOutgoingCallSession("CALL-ID-OUT", peer, creator))
	for range 2 {
		handle(t, client, handlerTerminateStanza(withDevice(peer, 1), creator, "CALL-ID-OUT", ""))
	}
	if n := countMissed(*events, "CALL-ID-OUT"); n != 0 {
		t.Fatalf("missed = %d", n)
	}
}

func TestElsewhereTerminateSurfacesCallEndedElsewhereNotMissed(t *testing.T) {
	for _, tc := range []struct {
		reason   string
		expected signaling.ElsewhereOutcome
	}{
		{"accepted_elsewhere", signaling.ElsewhereAccepted},
		{"rejected_elsewhere", signaling.ElsewhereRejected},
	} {
		client, _, events := newTestClient()
		handle(t, client, handlerOfferStanza())
		handle(t, client, handlerTerminateStanza(fakeCallerLID(), fakeCallerLID(), "CALL-ID-0001", tc.reason))
		missed := 0
		var elsewhere []signaling.ElsewhereOutcome
		for _, evt := range *events {
			switch e := evt.(type) {
			case *signaling.MissedCall:
				if e.CallID == "CALL-ID-0001" {
					missed++
				}
			case *signaling.CallEndedElsewhere:
				if e.CallID == "CALL-ID-0001" {
					elsewhere = append(elsewhere, e.Outcome)
				}
			}
		}
		if missed != 0 {
			t.Fatalf("%s: missed = %d", tc.reason, missed)
		}
		if len(elsewhere) != 1 || elsewhere[0] != tc.expected {
			t.Fatalf("%s: elsewhere = %v", tc.reason, elsewhere)
		}
	}
}

func TestTimeoutTerminateSurfacesMissedCall(t *testing.T) {
	client, _, events := newTestClient()
	handle(t, client, handlerOfferStanza())
	handle(t, client, handlerTerminateStanza(fakeCallerLID(), fakeCallerLID(), "CALL-ID-0001", "timeout"))
	if n := countMissed(*events, "CALL-ID-0001"); n != 1 {
		t.Fatalf("missed = %d", n)
	}
}

func TestLocalRejectThenCallerTerminateIsNotMissed(t *testing.T) {
	client, _, events := newTestClient()
	handle(t, client, handlerOfferStanza())
	incoming, err := signaling.ParseCallStanza(handlerOfferStanza())
	if err != nil || incoming == nil {
		t.Fatalf("offer parses: %v", err)
	}
	if err := client.Reject(context.Background(), incoming); err != nil {
		t.Fatalf("reject sends the <reject>: %v", err)
	}
	handle(t, client, handlerTerminateStanza(fakeCallerLID(), fakeCallerLID(), "CALL-ID-0001", ""))
	if n := countMissed(*events, "CALL-ID-0001"); n != 0 {
		t.Fatalf("missed = %d", n)
	}
}

func TestAnsweredCallThenCallerTerminateIsNotMissed(t *testing.T) {
	client, _, events := newTestClient()
	handle(t, client, handlerOfferStanza())
	creator := fakeCallerLID()
	client.CallRegistry().Insert(signaling.NewIncomingCallSession("CALL-ID-0001", handlerPeerLID(), creator))
	handle(t, client, handlerTerminateStanza(creator, creator, "CALL-ID-0001", ""))
	if n := countMissed(*events, "CALL-ID-0001"); n != 0 {
		t.Fatalf("missed = %d", n)
	}
}

func audioSelectionStanza(rate string, leading ...waBinary.Node) *waBinary.Node {
	capability := signaling.CapabilityOffer
	children := append(leading, waBinary.Node{
		Tag:   "accept",
		Attrs: waBinary.Attrs{"call-creator": fakeCallerLID(), "call-id": "CALL-ID-0001"},
		Content: []waBinary.Node{
			{Tag: "audio", Attrs: waBinary.Attrs{"enc": "opus", "rate": rate}},
			{Tag: "capability", Attrs: waBinary.Attrs{"ver": "1"}, Content: capability[:]},
		},
	})
	return &waBinary.Node{
		Tag:     "call",
		Attrs:   waBinary.Attrs{"from": fakeCallerLID(), "id": "STANZA-ID-AUDIO", "t": "1766847151"},
		Content: children,
	}
}

func registerNativeOpusCall(t *testing.T, client *Client, ringDevices []types.JID) (*engine.Mailbox[engine.MediaEvent], uint64) {
	t.Helper()
	registry := client.CallRegistry()
	session := signaling.NewOutgoingCallSession("CALL-ID-0001", fakeCallerLID(), fakeCallerLID())
	format := media.AudioFormatOpus16kHz60ms
	session.AudioFormat = &format
	session.RingDevices = ringDevices
	generation := registry.Insert(session)
	if !registry.SetGroupInviteSelfDevice("CALL-ID-0001", generation, signaling.NewGroupCallDevice(withDevice(fakeCallerLID(), 1)).WithCapability(1, signaling.CapabilityOffer[:])) {
		t.Fatal("self device")
	}
	events := engine.NewUnboundedMailbox[engine.MediaEvent]()
	control, _ := engine.NewVideoControlChannel()
	registry.SetVideoChannels("CALL-ID-0001", generation, events, control, func() {})
	return events, generation
}

func TestIncompatibleAudioSelectionEmitsEventAndTerminatesCall(t *testing.T) {
	client, host, _ := newTestClient()
	accepting := fakeCallerLID()
	events, _ := registerNativeOpusCall(t, client, []types.JID{accepting, withDevice(accepting, 1)})
	handle(t, client, audioSelectionStanza("8000"))
	event, err := events.TryRecv()
	mismatch, ok := event.(engine.AudioFormatMismatchEvent)
	if err != nil || !ok || mismatch.ExpectedRate != 16_000 || len(mismatch.ReceivedRates) != 1 || mismatch.ReceivedRates[0] != 8_000 {
		t.Fatalf("event %#v %v", event, err)
	}
	if n := len(host.sentNodes()); n != 2 {
		t.Fatalf("sent %d", n)
	}
	if _, ok := client.CallRegistry().Snapshot("CALL-ID-0001"); ok {
		t.Fatal("the incompatible call must end")
	}
}

func TestCompatibleAudioSelectionKeepsCallActive(t *testing.T) {
	client, host, global := newTestClient()
	events, generation := registerNativeOpusCall(t, client, nil)
	handle(t, client, audioSelectionStanza("16000"))
	if _, err := events.TryRecv(); err == nil {
		t.Fatal("a compatible selection publishes nothing")
	}
	if _, ok := client.CallRegistry().Snapshot("CALL-ID-0001"); !ok {
		t.Fatal("the call stays active")
	}
	fallback, ok := client.CallRegistry().GroupInviteFallbackRoster("CALL-ID-0001", generation)
	if !ok || len(fallback) != 2 {
		t.Fatalf("accepted 1:1 call retains both active device capabilities: %v", fallback)
	}
	if fallback[1].Devices[0].JID != fakeCallerLID() {
		t.Fatalf("peer device %v", fallback[1].Devices[0].JID)
	}
	if n := len(host.sentNodes()); n != 1 {
		t.Fatalf("only the caller-side <transport> answers the accept: %d", n)
	}
	if len(*global) == 0 {
		t.Fatal("the accept must be dispatched")
	}
	call, ok := (*global)[0].(*signaling.IncomingCall)
	if !ok {
		t.Fatalf("event %T", (*global)[0])
	}
	if _, ok := call.Action.(signaling.AcceptAction); !ok {
		t.Fatalf("action %T", call.Action)
	}
}

func TestAcceptCapabilityFollowsTheForwardCompatibleTypedAction(t *testing.T) {
	client, _, _ := newTestClient()
	_, generation := registerNativeOpusCall(t, client, nil)
	handle(t, client, audioSelectionStanza("16000", waBinary.Node{Tag: "future_call_action"}))
	fallback, ok := client.CallRegistry().GroupInviteFallbackRoster("CALL-ID-0001", generation)
	if !ok {
		t.Fatal("the accepted device keeps its parsed capability")
	}
	version := fallback[1].Devices[0].CapabilityVersion
	if version == nil || *version != 1 {
		t.Fatal("a leading unknown child cannot hide the typed accept capability")
	}
	client.CallRegistry().RemoveIfCurrent("CALL-ID-0001", generation)
}

func videoStanza(state string) *waBinary.Node {
	return &waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"from": fakeCallerLID(), "id": "STANZA-ID-0002", "t": "1766847151"},
		Content: []waBinary.Node{{
			Tag:   "video",
			Attrs: waBinary.Attrs{"call-creator": fakeCallerLID(), "call-id": "CALL-ID-0001", "state": state, "device_orientation": "1"},
		}},
	}
}

func beginLocalUpgrade(t *testing.T, registry *engine.CallRegistry, generation uint64) {
	t.Helper()
	lock, ok := registry.VideoTransitionLock("CALL-ID-0001", generation)
	if !ok {
		t.Fatal("active call")
	}
	if !lock.Lock(nil) {
		t.Fatal("lock")
	}
	defer lock.Unlock()
	if _, ok := registry.BeginLocalVideoRequest("CALL-ID-0001", generation); !ok {
		t.Fatal("begin local video request")
	}
}

type videoCall struct {
	generation uint64
	events     *engine.Mailbox[engine.MediaEvent]
	controls   *engine.VideoControlReceiver
	torn       *int
}

func registerVideoCall(t *testing.T, client *Client, outgoing bool, events *engine.Mailbox[engine.MediaEvent]) videoCall {
	t.Helper()
	registry := client.CallRegistry()
	session := signaling.NewIncomingCallSession("CALL-ID-0001", fakeCallerLID(), fakeCallerLID())
	if outgoing {
		session = signaling.NewOutgoingCallSession("CALL-ID-0001", fakeCallerLID(), fakeCallerLID())
	}
	generation := registry.Insert(session)
	if events == nil {
		events = engine.NewUnboundedMailbox[engine.MediaEvent]()
	}
	control, receiver := engine.NewVideoControlChannel()
	torn := new(int)
	registry.SetVideoChannels("CALL-ID-0001", generation, events, control, func() { *torn++ })
	return videoCall{generation: generation, events: events, controls: receiver, torn: torn}
}

func drainControls(r *engine.VideoControlReceiver) []engine.VideoControl {
	var out []engine.VideoControl
	for {
		control, err := r.TryRecv()
		if err != nil {
			return out
		}
		out = append(out, control)
	}
}

func hasControl(controls []engine.VideoControl, want engine.VideoControl) bool {
	for _, control := range controls {
		if control == want {
			return true
		}
	}
	return false
}

func TestVideoStateSendsTypedAckAndCancelsGeneric(t *testing.T) {
	client, host, _ := newTestClient()
	registerVideoCall(t, client, false, nil)
	if !client.HandleCallStanza(context.Background(), videoStanza("11")) {
		t.Fatal("the generic (untyped) ack must be suppressed")
	}
	var ack *waBinary.Node
	for _, node := range host.sentNodes() {
		if node.Tag == "ack" {
			ack = &node
			break
		}
	}
	if ack == nil {
		t.Fatal("typed ack must be sent")
	}
	if ack.Attrs["class"] != "call" || ack.Attrs["type"] != "video" || ack.Attrs["id"] != "STANZA-ID-0002" {
		t.Fatalf("ack %+v", ack.Attrs)
	}
}

func TestVideoStateForwardsEventAndSteersThePlane(t *testing.T) {
	client, host, global := newTestClient()
	call := registerVideoCall(t, client, false, nil)
	registry := client.CallRegistry()
	beginLocalUpgrade(t, registry, call.generation)
	client.HandleCallStanza(context.Background(), videoStanza("4"))
	event, err := call.events.TryRecv()
	changed, ok := event.(engine.PeerVideoStateChangedEvent)
	if err != nil || !ok || changed.Source != fakeCallerLID() || changed.CallCreator != fakeCallerLID() ||
		changed.State != signaling.VideoUpgradeAccept || changed.Orientation == nil || *changed.Orientation != 1 || changed.UpgradeToken != nil {
		t.Fatalf("event %#v %v", event, err)
	}
	if _, err := call.events.TryRecv(); err == nil {
		t.Fatal("exactly one committed accept event")
	}
	controls := drainControls(call.controls)
	if !hasControl(controls, engine.SetOrientationControl(1)) {
		t.Fatalf("controls %+v", controls)
	}
	if !hasControl(controls, engine.SimpleVideoControl(engine.VideoControlEnable)) {
		t.Fatal("an accept must enable our plane so the peer's video decodes")
	}
	if session, _ := registry.Snapshot("CALL-ID-0001"); !session.IsVideo {
		t.Fatal("UpgradeAccept marks the call as video")
	}
	dispatched := false
	for _, evt := range *global {
		if incoming, ok := evt.(*signaling.IncomingCall); ok {
			if _, ok := incoming.Action.(signaling.VideoStateAction); ok {
				dispatched = true
			}
		}
	}
	if !dispatched {
		t.Fatal("the committed video state must be dispatched")
	}
	var enabled *waBinary.Node
	for _, node := range host.sentNodes() {
		if node.Tag == "call" {
			enabled = &node
			break
		}
	}
	if enabled == nil {
		t.Fatal("Enabled stanza must be sent")
	}
	video := enabled.GetChildren()[0]
	if video.Tag != "video" || video.Attrs["state"] != "1" || video.Attrs["dec"] != "H264" || video.Attrs["device_orientation"] != "0" {
		t.Fatalf("enabled %+v", video.Attrs)
	}
	client.HandleCallStanza(context.Background(), videoStanza("6"))
	if session, _ := registry.Snapshot("CALL-ID-0001"); !session.IsVideo {
		t.Fatal("peer Stopped must preserve our enabled video direction")
	}
	if hasControl(drainControls(call.controls), engine.SimpleVideoControl(engine.VideoControlDisable)) {
		t.Fatal("the peer stopping ITS video must not tear our plane down")
	}
}

func TestRefusedUpgradeRunsLocalVideoTeardown(t *testing.T) {
	for _, state := range []string{"5", "8"} {
		client, _, _ := newTestClient()
		registry := client.CallRegistry()
		session := signaling.NewOutgoingCallSession("CALL-ID-0001", fakeCallerLID(), fakeCallerLID())
		generation := registry.Insert(session)
		beginLocalUpgrade(t, registry, generation)
		torn := 0
		control, _ := engine.NewVideoControlChannel()
		registry.SetVideoChannels("CALL-ID-0001", generation, engine.NewUnboundedMailbox[engine.MediaEvent](), control, func() { torn++ })
		client.HandleCallStanza(context.Background(), videoStanza(state))
		if torn != 1 {
			t.Fatalf("state %s: a refused upgrade must run the local video teardown (%d)", state, torn)
		}
		if session, _ := registry.Snapshot("CALL-ID-0001"); session.IsVideo {
			t.Fatalf("state %s: a refused upgrade must clear the video flag", state)
		}
	}
}

func TestRefusedUpgradeTearsDownWhenTypedAckSendFails(t *testing.T) {
	client, host, _ := newTestClient()
	host.sendErr = errUnexpectedHostCall
	registry := client.CallRegistry()
	generation := registry.Insert(signaling.NewOutgoingCallSession("CALL-ID-0001", fakeCallerLID(), fakeCallerLID()))
	beginLocalUpgrade(t, registry, generation)
	torn := 0
	control, _ := engine.NewVideoControlChannel()
	registry.SetVideoChannels("CALL-ID-0001", generation, engine.NewUnboundedMailbox[engine.MediaEvent](), control, func() { torn++ })
	if !client.HandleCallStanza(context.Background(), videoStanza("5")) {
		t.Fatal("a built typed ack suppresses the generic ack")
	}
	if torn != 1 {
		t.Fatalf("torn = %d", torn)
	}
	if session, _ := registry.Snapshot("CALL-ID-0001"); session.IsVideo {
		t.Fatal("a refused upgrade must clear the video flag")
	}
}

func TestUnackedVideoStateIsNotDispatchedGlobally(t *testing.T) {
	client, host, global := newTestClient()
	host.sendErr = errUnexpectedHostCall
	call := registerVideoCall(t, client, false, nil)
	beginLocalUpgrade(t, client.CallRegistry(), call.generation)
	if !client.HandleCallStanza(context.Background(), videoStanza("4")) {
		t.Fatal("the attempted typed ack suppresses the generic ack")
	}
	if len(*global) != 0 {
		t.Fatalf("global events %v", *global)
	}
	if controls := drainControls(call.controls); len(controls) != 0 {
		t.Fatalf("controls %+v", controls)
	}
}

func TestCommittedVideoStateSupersedesDiagnosticsWhenEventQueueIsFull(t *testing.T) {
	client, _, _ := newTestClient()
	events := engine.NewBoundedMailbox[engine.MediaEvent](1)
	if err := events.TrySend(engine.RelayAllocatedEvent{}); err != nil {
		t.Fatal(err)
	}
	call := registerVideoCall(t, client, false, events)
	registry := client.CallRegistry()
	beginLocalUpgrade(t, registry, call.generation)
	if !client.HandleCallStanza(context.Background(), videoStanza("4")) {
		t.Fatal("the typed ack must suppress the generic ack")
	}
	if session, _ := registry.Snapshot("CALL-ID-0001"); !session.IsVideo {
		t.Fatal("the accept marks the call as video")
	}
	event, err := events.TryRecv()
	changed, ok := event.(engine.PeerVideoStateChangedEvent)
	if err != nil || !ok || changed.State != signaling.VideoUpgradeAccept || changed.Orientation == nil || *changed.Orientation != 1 {
		t.Fatalf("event %#v %v", event, err)
	}
	if _, err := events.TryRecv(); err == nil {
		t.Fatal("one-slot queue retains the canonical event")
	}
	if !hasControl(drainControls(call.controls), engine.SimpleVideoControl(engine.VideoControlEnable)) {
		t.Fatal("the committed transition must steer the local plane")
	}
}
