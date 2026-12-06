package voip

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type eventLog struct {
	mu     sync.Mutex
	events []any
}

func (l *eventLog) add(evt any) {
	l.mu.Lock()
	l.events = append(l.events, evt)
	l.mu.Unlock()
}

func (l *eventLog) all() []any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]any(nil), l.events...)
}

func (l *eventLog) incomingCalls() []*signaling.IncomingCall {
	var calls []*signaling.IncomingCall
	for _, evt := range l.all() {
		if call, ok := evt.(*signaling.IncomingCall); ok {
			calls = append(calls, call)
		}
	}
	return calls
}

func newSendingClient() (*Client, *fakeHost, *eventLog) {
	host := newFakeHost()
	log := &eventLog{}
	host.setDispatch(log.add)
	return NewClient(host, ClientOptions{}), host, log
}

func newBlockingSendingClient() (*Client, *fakeHost, *eventLog, *blockingTransport) {
	client, host, log := newSendingClient()
	host.blocking = newBlockingTransport()
	return client, host, log, host.blocking
}

func handleAsync(client *Client, ctx context.Context, node *waBinary.Node) <-chan bool {
	done := make(chan bool, 1)
	go func() {
		done <- client.HandleCallStanza(ctx, node)
	}()
	return done
}

func awaitHandled(t *testing.T, done <-chan bool) bool {
	t.Helper()
	select {
	case cancelled := <-done:
		return cancelled
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not complete")
		return false
	}
}

func callStanza(from types.JID, id string, attrs waBinary.Attrs, children ...waBinary.Node) *waBinary.Node {
	stanza := waBinary.Attrs{"from": from, "id": id, "t": "1766847151"}
	for key, value := range attrs {
		stanza[key] = value
	}
	return &waBinary.Node{Tag: "call", Attrs: stanza, Content: children}
}

func answerChild(tag, id string, creator types.JID, children ...waBinary.Node) waBinary.Node {
	return waBinary.Node{Tag: tag, Attrs: waBinary.Attrs{"call-creator": creator, "call-id": id}, Content: children}
}

func opusAudio(rate string) waBinary.Node {
	return waBinary.Node{Tag: "audio", Attrs: waBinary.Attrs{"enc": "opus", "rate": rate}}
}

func capabilityChild(version string, capability []byte) waBinary.Node {
	return waBinary.Node{Tag: "capability", Attrs: waBinary.Attrs{"ver": version}, Content: capability}
}

func TestDirectAcceptIdentityUsesOnlyTrustedNamespaceAliases(t *testing.T) {
	ctx := context.Background()
	peer := newSignalPeer(lidJID("100000000000009", 1), 9)
	lid := types.NewJID("222222222222222", types.HiddenUserServer)
	pn := pnJID("12025550112", 4)
	if _, ok := CanonicalCallIdentity(ctx, peer.host, pn, lid); ok {
		t.Fatal("an unknown phone alias is not trusted")
	}
	if err := peer.wa.Store.LIDs.PutLIDMapping(ctx, lid, pn.ToNonAD()); err != nil {
		t.Fatal(err)
	}
	if got, ok := CanonicalCallIdentity(ctx, peer.host, pn, lid); !ok || got != withDevice(lid, 4) {
		t.Fatalf("trusted alias = %v %v", got, ok)
	}
	if _, ok := CanonicalCallIdentity(ctx, peer.host, pn, fakeCallerLID()); ok {
		t.Fatal("an alias of a different identity must not match")
	}
	if _, ok := CanonicalCallIdentity(ctx, peer.host, types.NewJID("GROUP", signaling.CallServer), lid); ok {
		t.Fatal("a call-service address has no namespace alias")
	}
}

func TestDirectAcceptRejectsForgedSenderAndCreatorBeforeRekey(t *testing.T) {
	client, _, _ := newSendingClient()
	_, generation := registerNativeOpusCall(t, client, nil)
	registry := client.CallRegistry()
	rx := registry.ResidentSession("CALL-ID-0001", generation).TakeRekeyReceiver()
	outsider := handlerPeerLID()
	for _, tc := range [][2]types.JID{{outsider, fakeCallerLID()}, {fakeCallerLID(), outsider}} {
		client.HandleCallStanza(context.Background(), callStanza(tc[0], "FORGED-ACCEPT", nil, answerChild("accept", "CALL-ID-0001", tc[1])))
		if _, err := rx.TryRecv(); err == nil {
			t.Fatalf("%v: a forged accept reached the rekey lane", tc)
		}
		if _, ok := registry.AnsweringDeviceIfCurrent("CALL-ID-0001", generation); ok {
			t.Fatalf("%v: a forged accept recorded an answering device", tc)
		}
	}
}

func TestDirectAcceptParticipantRequiresItsOwnCallServiceEnvelope(t *testing.T) {
	client, host, log := newSendingClient()
	_, generation := registerNativeOpusCall(t, client, nil)
	registry := client.CallRegistry()
	rekey := registry.ResidentSession("CALL-ID-0001", generation).TakeRekeyReceiver()
	for _, sender := range []types.JID{
		handlerPeerLID(),
		fakeCallerLID(),
		types.NewJID("OTHER-CALL", signaling.CallServer),
		types.NewJID("CALL-ID-0001", types.HiddenUserServer),
	} {
		accept := callStanza(sender, "FORGED-ROUTED-ACCEPT", waBinary.Attrs{"participant": withDevice(fakeCallerLID(), 4)}, answerChild("accept", "CALL-ID-0001", fakeCallerLID()))
		client.HandleCallStanza(context.Background(), accept)
		if _, err := rekey.TryRecv(); err == nil {
			t.Fatalf("%v: forged routed accept reached the rekey lane", sender)
		}
		if events := log.all(); len(events) != 0 {
			t.Fatalf("%v: events %v", sender, events)
		}
		if _, ok := registry.AnsweringDeviceIfCurrent("CALL-ID-0001", generation); ok {
			t.Fatalf("%v: answering device recorded", sender)
		}
	}
	if n := host.sendAttempts(); n != 0 {
		t.Fatalf("sends = %d", n)
	}
}

func TestUnmanagedAcceptPreservesSignalingObservationWithoutOwnedEffects(t *testing.T) {
	client, host, log := newSendingClient()
	if client.HandleCallStanza(context.Background(), audioSelectionStanza("16000")) {
		t.Fatal("the router still owns the generic ACK")
	}
	events := log.all()
	if len(events) != 1 {
		t.Fatalf("events %v", events)
	}
	call, ok := events[0].(*signaling.IncomingCall)
	if !ok {
		t.Fatalf("event %T", events[0])
	}
	if _, ok := call.Action.(signaling.AcceptAction); !ok || call.From != fakeCallerLID() {
		t.Fatalf("observed %+v", call)
	}
	if n := client.CallRegistry().ActiveCount(); n != 0 {
		t.Fatalf("active = %d", n)
	}
	if n := host.sendAttempts(); n != 0 {
		t.Fatalf("sends = %d", n)
	}
}

func TestCapabilitylessAcceptPreservesTheTrustedPnDevicesPreacceptCodec(t *testing.T) {
	for _, mappingBeforePreaccept := range []bool{true, false} {
		for _, acceptAsPN := range []bool{true, false} {
			for _, answeringDevice := range []uint16{4, 5} {
				client, host, _ := newSendingClient()
				peer := handlerPeerLID()
				pn := types.NewJID("12025550112", types.DefaultUserServer)
				creator := fakeCallerLID()
				registry := client.CallRegistry()
				session := signaling.NewOutgoingCallSession("ALIAS-CODEC", peer, creator)
				format := media.AudioFormatMLOW16kHz60ms
				session.AudioFormat = &format
				generation := registry.Insert(session)
				rekey := registry.ResidentSession("ALIAS-CODEC", generation).TakeRekeyReceiver()
				if mappingBeforePreaccept {
					host.addLIDPNMapping(peer.User, pn.User)
				}
				stanza := func(tag string, sender types.JID, capability bool) *waBinary.Node {
					children := []waBinary.Node{opusAudio("16000")}
					if capability {
						children = append(children, capabilityChild("1", signaling.CapabilityStandardOpusOffer[:]))
					}
					return callStanza(sender, "ALIAS-"+tag, nil, answerChild(tag, "ALIAS-CODEC", creator, children...))
				}
				client.HandleCallStanza(context.Background(), stanza("preaccept", withDevice(pn, 4), true))
				if !mappingBeforePreaccept {
					host.addLIDPNMapping(peer.User, pn.User)
				}
				answering := withDevice(peer, answeringDevice)
				if acceptAsPN {
					answering = withDevice(pn, answeringDevice)
				}
				client.HandleCallStanza(context.Background(), stanza("accept", answering, false))
				answer, err := rekey.TryRecv()
				if err != nil {
					t.Fatalf("mapping=%v pn=%v device=%d: authenticated answer reaches media: %v", mappingBeforePreaccept, acceptAsPN, answeringDevice, err)
				}
				if answer.AnsweringLID != withDevice(peer, answeringDevice).String() {
					t.Fatalf("answering lid %s", answer.AnsweringLID)
				}
				if answeringDevice == 4 {
					if answer.AudioCodec == nil || *answer.AudioCodec != media.AudioCodecOpus {
						t.Fatalf("mapping=%v pn=%v: a trusted alias keeps its own codec statement: %v", mappingBeforePreaccept, acceptAsPN, answer.AudioCodec)
					}
				} else if answer.AudioCodec != nil {
					t.Fatalf("mapping=%v pn=%v: a sibling's codec statement must not apply: %v", mappingBeforePreaccept, acceptAsPN, *answer.AudioCodec)
				}
			}
		}
	}
}

func TestIncompatibleGroupInviteeDoesNotTerminateTheActiveCall(t *testing.T) {
	client, host, _ := newSendingClient()
	events, generation := registerNativeOpusCall(t, client, nil)
	creator := fakeCallerLID()
	registry := client.CallRegistry()
	update := signaling.GroupCallUpdate{
		CallID: "CALL-ID-0001", CallCreator: creator, TransactionID: 1, Media: "audio", ConnectedLimit: 32,
		Joinable: true, AVUpgradable: true,
		Participants: []signaling.GroupCallParticipant{signaling.NewGroupCallParticipant(creator, []signaling.GroupCallDevice{signaling.NewGroupCallDevice(withDevice(creator, 1))})},
	}
	if applied := registry.ApplyGroupUpdate(update); applied != signaling.GroupStateApplied {
		t.Fatalf("apply %v", applied)
	}
	client.HandleCallStanza(context.Background(), audioSelectionStanza("8000"))
	event, err := events.TryRecv()
	mismatch, ok := event.(engine.AudioFormatMismatchEvent)
	if err != nil || !ok || mismatch.ExpectedRate != 16_000 || len(mismatch.ReceivedRates) != 1 || mismatch.ReceivedRates[0] != 8_000 {
		t.Fatalf("event %#v %v", event, err)
	}
	if !registry.IsCurrent("CALL-ID-0001", generation) {
		t.Fatal("one incompatible invitee cannot tear down shared group media")
	}
	if n := host.sendAttempts(); n != 1 {
		t.Fatalf("only the incompatible invitee should receive a terminal stanza: %d", n)
	}
	unrouted := callStanza(callServiceTestJID("CALL-ID-0001"), "UNROUTED-CODEC-MISMATCH", nil, answerChild("accept", "CALL-ID-0001", creator, opusAudio("8000")))
	client.HandleCallStanza(context.Background(), unrouted)
	if n := host.sendAttempts(); n != 1 {
		t.Fatalf("an unrouted sender must not receive a call-scoped terminate: %d", n)
	}
	if !registry.IsCurrent("CALL-ID-0001", generation) {
		t.Fatal("an unrouted mismatch cannot end the active group generation")
	}
	registry.RemoveIfCurrent("CALL-ID-0001", generation)
}

func TestCapabilitylessAcceptRetainsTheSameDevicesPreacceptCapability(t *testing.T) {
	client, _, _ := newSendingClient()
	_, generation := registerNativeOpusCall(t, client, nil)
	peer := withDevice(fakeCallerLID(), 3)
	stanza := func(tag string, capability bool, id string) *waBinary.Node {
		children := []waBinary.Node{opusAudio("16000")}
		if capability {
			children = append(children, capabilityChild("7", []byte{7, 8, 9}))
		}
		return callStanza(peer, id, nil, answerChild(tag, "CALL-ID-0001", fakeCallerLID(), children...))
	}
	client.HandleCallStanza(context.Background(), stanza("preaccept", true, "PREACCEPT-CAPABILITY"))
	client.HandleCallStanza(context.Background(), stanza("accept", false, "ACCEPT-NO-CAPABILITY"))
	fallback, ok := client.CallRegistry().GroupInviteFallbackRoster("CALL-ID-0001", generation)
	if !ok {
		t.Fatal("same-device preaccept capability remains available")
	}
	device := fallback[1].Devices[0]
	if device.JID.User != peer.User || device.JID.Device != peer.Device {
		t.Fatalf("device %v", device.JID)
	}
	if device.CapabilityVersion == nil || *device.CapabilityVersion != 7 {
		t.Fatalf("capability version %v", device.CapabilityVersion)
	}
	client.CallRegistry().RemoveIfCurrent("CALL-ID-0001", generation)
}

func TestTheDeferredOrientationGoesToTheDeviceThatAnswered(t *testing.T) {
	client, host, _ := newSendingClient()
	_, generation := registerNativeOpusCall(t, client, nil)
	registry := client.CallRegistry()
	if !registry.SetIsVideo("CALL-ID-0001", generation, true) || !registry.SetLocalVideoOrientation("CALL-ID-0001", generation, 3) {
		t.Fatal("video setup")
	}
	answering := withDevice(fakeCallerLID(), 4)
	accept := callStanza(callServiceTestJID("CALL-ID-0001"), "STANZA-ID-ORIENTATION-ACCEPT", waBinary.Attrs{"participant": answering}, answerChild("accept", "CALL-ID-0001", fakeCallerLID(), opusAudio("16000")))
	client.HandleCallStanza(context.Background(), accept)
	deadline := time.Now().Add(2 * time.Second)
	for {
		for _, node := range host.sentNodes() {
			if node.Tag != "call" {
				continue
			}
			video, ok := node.GetOptionalChildByTag("video")
			if !ok {
				continue
			}
			if to, _ := node.Attrs["to"].(types.JID); to != answering {
				t.Fatalf("the rotation must be addressed to the device that answered: %v", node.Attrs["to"])
			}
			if video.Attrs["device_orientation"] != "3" {
				t.Fatalf("orientation %v", video.Attrs["device_orientation"])
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the deferred rotation must be announced on accept")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCallScopedAcceptRecordsTheRoutedParticipantDevice(t *testing.T) {
	client, _, _ := newSendingClient()
	_, generation := registerNativeOpusCall(t, client, nil)
	registry := client.CallRegistry()
	rekey := registry.ResidentSession("CALL-ID-0001", generation).TakeRekeyReceiver()
	participant := withDevice(fakeCallerLID(), 4)
	accept := callStanza(callServiceTestJID("CALL-ID-0001"), "STANZA-ID-GROUP-ACCEPT", waBinary.Attrs{"participant": participant},
		answerChild("accept", "CALL-ID-0001", fakeCallerLID(), opusAudio("16000"), capabilityChild("1", signaling.CapabilityOffer[:])))
	parsed, err := signaling.ParseCallStanza(accept)
	if err != nil || parsed == nil || parsed.Participant == nil {
		t.Fatalf("parse %v %v", parsed, err)
	}
	routed := *parsed.Participant
	client.HandleCallStanza(context.Background(), accept)
	fallback, ok := registry.GroupInviteFallbackRoster("CALL-ID-0001", generation)
	if !ok || fallback[1].Devices[0].JID != routed {
		t.Fatalf("fallback %v", fallback)
	}
	if device, ok := registry.AnsweringDeviceIfCurrent("CALL-ID-0001", generation); !ok || device != routed {
		t.Fatalf("answering device %v %v", device, ok)
	}
	answer, err := rekey.TryRecv()
	if err != nil {
		t.Fatal("the receive pipeline must rekey to the actual answering device")
	}
	if answer.AnsweringLID != routed.String() {
		t.Fatalf("answering lid %s", answer.AnsweringLID)
	}
	if answer.AudioCodec != nil {
		t.Fatal("a peer that announced MLow changes nothing")
	}
	registry.RemoveIfCurrent("CALL-ID-0001", generation)
}

func screenShareStanza(from types.JID, id string) *waBinary.Node {
	return callStanza(from, id, nil, waBinary.Node{Tag: signaling.ActionScreenShare.String(), Attrs: waBinary.Attrs{
		"call-id": "CALL-ID-0001", "call-creator": fakeCallerLID(), "screenshare_state": "1", "version": "2",
	}})
}

func TestAOneToOnePeerScreenShareReachesTheCallEvents(t *testing.T) {
	client, _, _ := newSendingClient()
	registry := client.CallRegistry()
	session := signaling.NewIncomingCallSession("CALL-ID-0001", fakeCallerLID(), fakeCallerLID())
	session.IsVideo = true
	generation := registry.Insert(session)
	events := engine.NewUnboundedMailbox[engine.MediaEvent]()
	control, _ := engine.NewVideoControlChannel()
	registry.SetVideoChannels("CALL-ID-0001", generation, events, control, func() {})
	client.HandleCallStanza(context.Background(), screenShareStanza(fakeCallerLID(), "STANZA-ID-RINGING"))
	if _, err := events.TryRecv(); err == nil {
		t.Fatal("an unanswered call cannot share")
	}
	if !registry.TransitionIfCurrent("CALL-ID-0001", generation, signaling.CallPhaseConnecting) {
		t.Fatal("connecting")
	}
	outsider := types.NewJID("333333333333333", types.HiddenUserServer)
	caller := fakeCallerLID()
	for _, tc := range []struct {
		from        types.JID
		participant *types.JID
		id          string
	}{
		{outsider, nil, "STANZA-ID-0003"},
		{outsider, &caller, "STANZA-ID-0005"},
		{caller, &caller, "STANZA-ID-0006"},
		{caller, nil, "STANZA-ID-0004"},
	} {
		node := screenShareStanza(tc.from, tc.id)
		if tc.participant != nil {
			node.Attrs["participant"] = *tc.participant
		}
		client.HandleCallStanza(context.Background(), node)
	}
	event, err := events.TryRecv()
	changed, ok := event.(engine.ScreenShareChangedEvent)
	if err != nil || !ok || changed.Participant != fakeCallerLID() || changed.ScreenShare.State != signaling.ScreenShareStarted {
		t.Fatalf("only the peer's share comes through: %#v %v", event, err)
	}
	if _, err := events.TryRecv(); err == nil {
		t.Fatal("exactly one share event")
	}
	if !registry.TransitionIfCurrent("CALL-ID-0001", generation, signaling.CallPhaseActive) {
		t.Fatal("active")
	}
	client.HandleCallStanza(context.Background(), screenShareStanza(fakeCallerLID(), "STANZA-ID-ACTIVE"))
	if event, err := events.TryRecv(); err != nil {
		t.Fatalf("active share: %v", err)
	} else if _, ok := event.(engine.ScreenShareChangedEvent); !ok {
		t.Fatalf("event %T", event)
	}
	registry.RemoveIfCurrent("CALL-ID-0001", generation)
}

func TestVideoStateIsNotVisibleBeforeTypedAckCompletes(t *testing.T) {
	client, _, _, transport := newBlockingSendingClient()
	registry := client.CallRegistry()
	generation := registry.Insert(signaling.NewIncomingCallSession("CALL-ID-0001", fakeCallerLID(), fakeCallerLID()))
	events := engine.NewBoundedMailbox[engine.MediaEvent](1)
	control, _ := engine.NewVideoControlChannel()
	registry.SetVideoChannels("CALL-ID-0001", generation, events, control, func() {})
	done := handleAsync(client, context.Background(), videoStanza("11"))
	transport.waitStarted(t, done)
	if !events.IsEmpty() {
		t.Fatal("the application must not observe an uncommitted video state")
	}
	if err := events.TrySend(engine.RelayAllocatedEvent{}); err != nil {
		t.Fatalf("fill the queue while the typed ack is in flight: %v", err)
	}
	transport.releaseOne()
	if !awaitHandled(t, done) {
		t.Fatal("the typed ack suppresses the generic ack")
	}
	event, err := events.TryRecv()
	changed, ok := event.(engine.PeerVideoStateChangedEvent)
	if err != nil || !ok || changed.State != signaling.VideoUpgradeRequestV2 || changed.UpgradeToken == nil ||
		changed.Source != fakeCallerLID() || changed.CallCreator != fakeCallerLID() {
		t.Fatalf("event %#v %v", event, err)
	}
	if !events.IsEmpty() {
		t.Fatal("exactly one committed event")
	}
}

func TestClosedVideoReceiverDoesNotUndoAnAckedTransition(t *testing.T) {
	for _, closeBeforeAck := range []bool{true, false} {
		client, _, log, transport := newBlockingSendingClient()
		registry := client.CallRegistry()
		generation := registry.Insert(signaling.NewIncomingCallSession("CALL-ID-0001", fakeCallerLID(), fakeCallerLID()))
		events := engine.NewBoundedMailbox[engine.MediaEvent](1)
		control, controls := engine.NewVideoControlChannel()
		registry.SetVideoChannels("CALL-ID-0001", generation, events, control, func() {})
		beginLocalUpgrade(t, registry, generation)
		if closeBeforeAck {
			events.Close()
		}
		done := handleAsync(client, context.Background(), videoStanza("4"))
		transport.waitStarted(t, done)
		if !closeBeforeAck {
			events.Close()
		}
		transport.releaseOne()
		transport.waitStarted(t, done)
		transport.releaseOne()
		if !awaitHandled(t, done) {
			t.Fatalf("close before ack %v: closed receiver does not restore the generic ack", closeBeforeAck)
		}
		if _, err := events.TryRecv(); !errors.Is(err, engine.ErrMailboxClosed) {
			t.Fatalf("receiver %v", err)
		}
		self, peer, ok := registry.VideoStates("CALL-ID-0001", generation)
		if !ok || self != signaling.VideoEnabled || peer != signaling.VideoEnabled {
			t.Fatalf("video states %v %v %v", self, peer, ok)
		}
		if session, ok := registry.Snapshot("CALL-ID-0001"); !ok || !session.IsVideo {
			t.Fatal("the session keeps video")
		}
		if !hasControl(drainControls(controls), engine.SimpleVideoControl(engine.VideoControlEnable)) {
			t.Fatal("the plane is enabled")
		}
		calls := log.incomingCalls()
		if len(calls) == 0 {
			t.Fatal("the committed state reaches the public event bus")
		}
		if _, ok := calls[0].Action.(signaling.VideoStateAction); !ok {
			t.Fatalf("action %T", calls[0].Action)
		}
		permit, ok := registry.ReserveCallEvent("CALL-ID-0001")
		if !ok {
			t.Fatal("the transition lane is free again")
		}
		permit.Release()
	}
}

func TestCancelledPeerRequestInvalidatesItsAcceptanceToken(t *testing.T) {
	client, _, _ := newSendingClient()
	registry := client.CallRegistry()
	generation := registry.Insert(signaling.NewIncomingCallSession("CALL-ID-0001", fakeCallerLID(), fakeCallerLID()))
	events := engine.NewUnboundedMailbox[engine.MediaEvent]()
	control, _ := engine.NewVideoControlChannel()
	registry.SetVideoChannels("CALL-ID-0001", generation, events, control, func() {})
	client.HandleCallStanza(context.Background(), videoStanza("11"))
	event, err := events.TryRecv()
	request, ok := event.(engine.PeerVideoStateChangedEvent)
	if err != nil || !ok || request.State != signaling.VideoUpgradeRequestV2 || request.UpgradeToken == nil {
		t.Fatalf("upgrade request event %#v %v", event, err)
	}
	token := *request.UpgradeToken
	if !registry.PeerVideoRequestIsCurrent("CALL-ID-0001", token) {
		t.Fatal("the request token is current")
	}
	if !events.IsEmpty() {
		t.Fatal("exactly one request event")
	}
	client.HandleCallStanza(context.Background(), videoStanza("0"))
	if registry.PeerVideoRequestIsCurrent("CALL-ID-0001", token) {
		t.Fatal("the cancelled request token is no longer current")
	}
	event, err = events.TryRecv()
	cancel, ok := event.(engine.PeerVideoStateChangedEvent)
	if err != nil || !ok || cancel.State != signaling.VideoDisabled || cancel.UpgradeToken != nil {
		t.Fatalf("cancellation event %#v %v", event, err)
	}
	if !events.IsEmpty() {
		t.Fatal("exactly one cancellation event")
	}
}

func TestVideoTransitionStaysSerializedThroughEnabledAnnouncement(t *testing.T) {
	client, _, _, transport := newBlockingSendingClient()
	registry := client.CallRegistry()
	generation := registry.Insert(signaling.NewIncomingCallSession("CALL-ID-0001", fakeCallerLID(), fakeCallerLID()))
	events := engine.NewBoundedMailbox[engine.MediaEvent](1)
	control, _ := engine.NewVideoControlChannel()
	registry.SetVideoChannels("CALL-ID-0001", generation, events, control, func() {})
	beginLocalUpgrade(t, registry, generation)
	done := handleAsync(client, context.Background(), videoStanza("4"))
	transport.waitStarted(t, done)
	transport.releaseOne()
	transport.waitStarted(t, done)
	if permit, ok := registry.ReserveCallEvent("CALL-ID-0001"); ok {
		permit.Release()
		t.Fatal("the next transition must not overtake committed effects")
	}
	if !events.IsEmpty() {
		t.Fatal("publication must wait for Enabled send")
	}
	transport.releaseOne()
	if !awaitHandled(t, done) {
		t.Fatal("the typed ack suppresses the generic ack")
	}
	event, err := events.TryRecv()
	if changed, ok := event.(engine.PeerVideoStateChangedEvent); err != nil || !ok || changed.State != signaling.VideoUpgradeAccept {
		t.Fatalf("event %#v %v", event, err)
	}
	if !events.IsEmpty() {
		t.Fatal("exactly one event after Enabled send")
	}
	permit, ok := registry.ReserveCallEvent("CALL-ID-0001")
	if !ok {
		t.Fatal("the lane is released after the transition")
	}
	permit.Release()
}

func TestFailedEnabledAnnouncementRollsBackTheVideoUpgrade(t *testing.T) {
	client, host, log := newSendingClient()
	host.failSendsFrom(1)
	registry := client.CallRegistry()
	generation := registry.Insert(signaling.NewOutgoingCallSession("CALL-ID-0001", fakeCallerLID(), fakeCallerLID()))
	beginLocalUpgrade(t, registry, generation)
	events := engine.NewUnboundedMailbox[engine.MediaEvent]()
	control, controls := engine.NewVideoControlChannel()
	var teardowns atomic.Int64
	registry.SetVideoChannels("CALL-ID-0001", generation, events, control, func() {
		teardowns.Add(1)
		control.Send(engine.SimpleVideoControl(engine.VideoControlDisable))
	})
	if !client.HandleCallStanza(context.Background(), videoStanza("4")) {
		t.Fatal("the successful typed ack suppresses the generic ack")
	}
	if n := host.sendAttempts(); n != 2 {
		t.Fatalf("sends = %d", n)
	}
	if n := teardowns.Load(); n != 1 {
		t.Fatalf("teardowns = %d", n)
	}
	if _, err := events.TryRecv(); err == nil {
		t.Fatal("a rolled-back upgrade publishes nothing")
	}
	got := drainControls(controls)
	if len(got) != 1 || got[0] != engine.SimpleVideoControl(engine.VideoControlDisable) {
		t.Fatalf("controls %v", got)
	}
	if session, _ := registry.Snapshot("CALL-ID-0001"); session.IsVideo {
		t.Fatal("the upgrade is rolled back")
	}
	if events := log.all(); len(events) != 0 {
		t.Fatalf("global events %v", events)
	}
	permit, ok := registry.ReserveCallEvent("CALL-ID-0001")
	if !ok {
		t.Fatal("the lane is released")
	}
	permit.Release()
}

func TestVideoStateDoesNotMutateASameIdReplacementAfterAckAwait(t *testing.T) {
	client, _, log, transport := newBlockingSendingClient()
	registry := client.CallRegistry()
	stale := registry.Insert(signaling.NewIncomingCallSession("CALL-ID-0001", fakeCallerLID(), fakeCallerLID()))
	staleEvents := engine.NewUnboundedMailbox[engine.MediaEvent]()
	staleControl, _ := engine.NewVideoControlChannel()
	registry.SetVideoChannels("CALL-ID-0001", stale, staleEvents, staleControl, func() {})
	beginLocalUpgrade(t, registry, stale)
	done := handleAsync(client, context.Background(), videoStanza("4"))
	transport.waitStarted(t, done)
	replacement := registry.Insert(signaling.NewIncomingCallSession("CALL-ID-0001", fakeCallerLID(), fakeCallerLID()))
	replacementControl, replacementControls := engine.NewVideoControlChannel()
	var replacementTeardowns atomic.Int64
	registry.SetVideoChannels("CALL-ID-0001", replacement, engine.NewUnboundedMailbox[engine.MediaEvent](), replacementControl, func() {
		replacementTeardowns.Add(1)
	})
	transport.releaseOne()
	select {
	case cancelled := <-done:
		if !cancelled {
			t.Fatal("the typed ack suppresses the generic ack")
		}
	case <-transport.started:
		t.Fatal("stale handler must not start an Enabled send")
	case <-time.After(2 * time.Second):
		t.Fatal("stale handler must complete")
	}
	if _, err := staleEvents.TryRecv(); err == nil {
		t.Fatal("the stale generation publishes nothing")
	}
	if controls := drainControls(replacementControls); len(controls) != 0 {
		t.Fatalf("replacement controls %v", controls)
	}
	if session, _ := registry.Snapshot("CALL-ID-0001"); session.IsVideo {
		t.Fatal("the replacement keeps its own video state")
	}
	if n := replacementTeardowns.Load(); n != 0 {
		t.Fatalf("replacement teardowns = %d", n)
	}
	if events := log.all(); len(events) != 0 {
		t.Fatalf("global events %v", events)
	}
}

func TestActiveGroupOfferRegistersRingingSessionBeforeDispatch(t *testing.T) {
	client, host, log := newSendingClient()
	if client.HandleCallStanza(context.Background(), activeGroupOfferStanza("32")) {
		t.Fatal("an offer keeps the generic ack")
	}
	registry := client.CallRegistry()
	session, ok := registry.Snapshot("GROUP-CALL")
	if !ok {
		t.Fatal("active group offer must register a session")
	}
	generation, _ := registry.GenerationOf("GROUP-CALL")
	if session.Phase() != signaling.CallPhaseRinging || session.Group == nil || session.Group.TransactionID != 7 {
		t.Fatalf("session phase %v group %+v", session.Phase(), session.Group)
	}
	if !registry.TakeRinging("GROUP-CALL") {
		t.Fatal("the offer must remain unanswered after its delivery receipt")
	}
	if n := host.sendAttempts(); n != 1 {
		t.Fatalf("sends = %d", n)
	}
	calls := log.incomingCalls()
	if len(calls) != 1 || calls[0].Group == nil || calls[0].Group.TransactionID != 7 {
		t.Fatalf("incoming group offer event %v", calls)
	}
	if ringing, ok := calls[0].RingingGeneration(); !ok || ringing != generation {
		t.Fatal("the dispatched event must retain the exact eagerly registered generation")
	}
}

func TestInvalidInitialGroupOfferIsNotRegisteredOrDispatched(t *testing.T) {
	client, _, log := newSendingClient()
	client.HandleCallStanza(context.Background(), activeGroupOfferStanza("0"))
	if _, ok := client.CallRegistry().GenerationOf("GROUP-CALL"); ok {
		t.Fatal("an invalid initial roster must not create a generation")
	}
	if calls := log.incomingCalls(); len(calls) != 0 {
		t.Fatal("an invalid initial roster must not reach application fallback")
	}
}

func TestDuplicateGroupOfferPreservesAnActiveGeneration(t *testing.T) {
	client, host, _ := newSendingClient()
	client.HandleCallStanza(context.Background(), activeGroupOfferStanza("32"))
	registry := client.CallRegistry()
	generation, ok := registry.GenerationOf("GROUP-CALL")
	if !ok {
		t.Fatal("first offer generation")
	}
	if !registry.Transition("GROUP-CALL", signaling.CallPhaseConnecting) || !registry.TakeRinging("GROUP-CALL") {
		t.Fatal("accept the first offer")
	}
	log := &eventLog{}
	host.setDispatch(log.add)
	client.HandleCallStanza(context.Background(), activeGroupOfferStanza("32"))
	if current, ok := registry.GenerationOf("GROUP-CALL"); !ok || current != generation {
		t.Fatal("the active generation survives the redelivery")
	}
	if phase, ok := registry.Phase("GROUP-CALL"); !ok || phase != signaling.CallPhaseConnecting {
		t.Fatalf("phase %v", phase)
	}
	if registry.TakeRinging("GROUP-CALL") {
		t.Fatal("a redelivery must not make an accepted call ring again")
	}
	if calls := log.incomingCalls(); len(calls) != 0 {
		t.Fatal("a redelivery for the active generation must not publish a second offer")
	}
}

func TestOfferTriggersOutboundSend(t *testing.T) {
	client, host, _ := newSendingClient()
	client.HandleCallStanza(context.Background(), handlerOfferStanza())
	if host.sendAttempts() < 1 {
		t.Fatal("handler must invoke the outbound send path for offer ack receipts")
	}
}

func TestCancelledNativeOfferReleasesItsExactRingingMarker(t *testing.T) {
	client, host, _ := newSendingClient()
	gate := newTestGate()
	host.learnGate = gate
	ctx, cancel := context.WithCancel(context.Background())
	node := callStanza(fakeCallerLID(), "OFFER-CANCELLED", nil, waBinary.Node{Tag: "offer", Attrs: waBinary.Attrs{
		"call-id": "CALL-CANCELLED", "call-creator": fakeCallerLID(), "caller_pn": types.NewJID("15550000001", types.DefaultUserServer),
	}})
	done := handleAsync(client, ctx, node)
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("identity learning never started")
	}
	if !client.CallRegistry().IsRinging("CALL-CANCELLED") {
		t.Fatal("the pending offer rings")
	}
	cancel()
	awaitHandled(t, done)
	if client.CallRegistry().IsRinging("CALL-CANCELLED") {
		t.Fatal("a cancelled offer releases its ringing marker")
	}
}
