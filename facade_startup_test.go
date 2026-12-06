package voip

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type devicesHost struct {
	*fakeHost
	devices map[types.JID][]types.JID
}

func (h *devicesHost) GetUserDevices(_ context.Context, jids []types.JID) ([]types.JID, error) {
	var out []types.JID
	for _, jid := range jids {
		out = append(out, h.devices[jid]...)
	}
	return out, nil
}

func newDevicesHost(targets ...types.JID) *devicesHost {
	host := &devicesHost{fakeHost: newFakeHost(), devices: make(map[types.JID][]types.JID)}
	for _, target := range targets {
		host.devices[target] = []types.JID{target}
	}
	return host
}

func waitSendAttempts(t *testing.T, h *fakeHost, n int64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for h.sendAttempts() < n {
		if time.Now().After(deadline) {
			t.Fatalf("send attempts = %d, want %d", h.sendAttempts(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

func waitTerminateFor(t *testing.T, h *fakeHost, callID string) waBinary.Node {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		for _, node := range h.sentNodes() {
			children := node.GetChildren()
			if len(children) > 0 && children[0].Tag == "terminate" && children[0].AttrGetter().OptionalString("call-id") == callID {
				return node
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no terminate for %s", callID)
		}
		time.Sleep(time.Millisecond)
	}
}

func hasTerminateFor(h *fakeHost, callID string) bool {
	for _, node := range h.sentNodes() {
		for _, child := range node.GetChildren() {
			if child.Tag == "terminate" && child.AttrGetter().OptionalString("call-id") == callID {
				return true
			}
		}
	}
	return false
}

func waitNoGeneration(t *testing.T, registry *engine.CallRegistry, callID string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, ok := registry.GenerationOf(callID); !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is still registered", callID)
		}
		time.Sleep(time.Millisecond)
	}
}

func outgoingGroupSession(callID string, creator types.JID) *signaling.CallSession {
	session := signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator)
	session.TransitionTo(signaling.CallPhaseCalling)
	return session
}

func TestFailedGroupOfferStartupTerminatesTheCallScope(t *testing.T) {
	host := newFakeHost()
	callID := "GROUP-OFFER-FAILED"
	registration, err := newRegisteredCall(context.Background(), host, outgoingGroupSession(callID, lidJID("111111111111111", 0)), false)
	if err != nil {
		t.Fatal(err)
	}
	newGroupOfferTeardown(host, registration).drop()
	node := waitTerminateFor(t, host, callID)
	if to, _ := node.Attrs["to"].(types.JID); to != callServiceJID(callID) {
		t.Fatalf("terminate to = %v", node.Attrs["to"])
	}
}

func (h *fakeHost) ackWaiterIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := make([]string, 0, len(h.acks))
	for id := range h.acks {
		ids = append(ids, id)
	}
	return ids
}

func TestGroupOfferTeardownSerializesReofferUntilTerminateIsSent(t *testing.T) {
	host := newFakeHost()
	gate := newSendAttemptGate(0, false)
	host.attemptGate = gate
	registration, err := newRegisteredCall(context.Background(), host, mkFacadeSession(), false)
	if err != nil {
		t.Fatal(err)
	}
	stale := registration.generation
	newGroupOfferTeardown(host, registration).drop()
	gate.awaitEntered(t)
	if _, ok := host.registry().GenerationOf(facadeCallID); ok {
		t.Fatal("the failed generation is claimed before its terminal send")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	if _, err := newRegisteredCall(ctx, host, mkFacadeSession(), false); err == nil {
		cancel()
		t.Fatal("a same-call-id re-offer must wait while group termination is in flight")
	}
	cancel()
	gate.release <- struct{}{}
	replacement, err := newRegisteredCall(context.Background(), host, mkFacadeSession(), false)
	if err != nil {
		t.Fatal(err)
	}
	if replacement.generation == stale {
		t.Fatal("a fresh generation")
	}
	if current, ok := host.registry().GenerationOf(facadeCallID); !ok || current != replacement.generation {
		t.Fatal("the replacement is current")
	}
}

type callLinkStart struct {
	client     *Client
	host       *fakeHost
	cancel     context.CancelFunc
	done       <-chan openedCall
	own        types.JID
	creator    types.JID
	generation uint64
}

func startWaitingRoomCallLink(t *testing.T, callID string) *callLinkStart {
	t.Helper()
	client, host, _ := newTestClient()
	own := ownTestJID()
	creator := linkCreator()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan openedCall, 1)
	go func() {
		audio := NewPCMAudio(1, 1)
		handle, err := client.JoinCallLinkCall(ctx, "TEST-CALL-LINK", signaling.CallLinkAudio, CallOptions{AudioSource: audio, AudioSink: audio})
		done <- openedCall{handle, err}
	}()
	id := sentRequestID(t, waitSentNode(t, host, 0))
	answerCallService(t, host, id, callServiceAck(id, "link_join", waitingRoomAckChild(callID, creator, "TEST-CALL-LINK", "audio", "1", "0", "1")))
	var generation uint64
	deadline := time.Now().Add(2 * time.Second)
	for {
		if g, ok := client.CallRegistry().GenerationOf(callID); ok {
			generation = g
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("call-link generation never registered")
		}
		time.Sleep(time.Millisecond)
	}
	if phase, ok := client.CallRegistry().PhaseIfCurrent(callID, generation); !ok || phase != signaling.CallPhaseWaitingRoom {
		t.Fatalf("phase = %v %v", phase, ok)
	}
	return &callLinkStart{client: client, host: host, cancel: cancel, done: done, own: own, creator: creator, generation: generation}
}

func (s *callLinkStart) admit(t *testing.T, callID string) {
	t.Helper()
	participant := signaling.NewGroupCallParticipant(s.own.ToNonAD(), []signaling.GroupCallDevice{signaling.NewGroupCallDevice(s.own)})
	participant.State = connectedState()
	if applied := s.client.CallRegistry().ApplyGroupUpdate(groupSnapshot(callID, s.creator, 2, "audio", participant)); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if phase, _ := s.client.CallRegistry().PhaseIfCurrent(callID, s.generation); phase == signaling.CallPhaseConnecting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the admitted snapshot must drive the call into Connecting")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestCancellingCallLinkInWaitingRoomSendsNoTerminate(t *testing.T) {
	start := startWaitingRoomCallLink(t, "WAITING-CANCELLATION")
	start.cancel()
	if result := awaitOpened(t, start.done); !errors.Is(result.err, context.Canceled) {
		t.Fatalf("call-link start must cancel, got %v", result.err)
	}
	start.client.Wait()
	waitNoGeneration(t, start.client.CallRegistry(), "WAITING-CANCELLATION")
	if hasTerminateFor(start.host, "WAITING-CANCELLATION") {
		t.Fatal("leaving a waiting room is local and must not terminate a call scope")
	}
}

func TestCancellingCallLinkAfterRelaylessAdmissionTerminatesTheCallScope(t *testing.T) {
	callID := "RELAYLESS-ADMISSION"
	start := startWaitingRoomCallLink(t, callID)
	start.admit(t, callID)
	start.cancel()
	if result := awaitOpened(t, start.done); !errors.Is(result.err, context.Canceled) {
		t.Fatalf("call-link start must be cancelled, got %v", result.err)
	}
	waitTerminateFor(t, start.host, callID)
	waitNoGeneration(t, start.client.CallRegistry(), callID)
}

func TestRelaylessCallLinkAdmissionTimesOutAndTerminates(t *testing.T) {
	callID := "RELAYLESS-TIMEOUT"
	client, host, _ := newTestClient()
	client.relayAckTimeout = 100 * time.Millisecond
	start := &callLinkStart{client: client, host: host}
	creator := linkCreator()
	done := make(chan openedCall, 1)
	go func() {
		audio := NewPCMAudio(1, 1)
		handle, err := client.JoinCallLinkCall(context.Background(), "TEST-CALL-LINK", signaling.CallLinkAudio, CallOptions{AudioSource: audio, AudioSink: audio})
		done <- openedCall{handle, err}
	}()
	id := sentRequestID(t, waitSentNode(t, host, 0))
	answerCallService(t, host, id, callServiceAck(id, "link_join", waitingRoomAckChild(callID, creator, "TEST-CALL-LINK", "audio", "1", "0", "1")))
	deadline := time.Now().Add(2 * time.Second)
	for {
		if g, ok := client.CallRegistry().GenerationOf(callID); ok {
			start.generation = g
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("call-link generation never registered")
		}
		time.Sleep(time.Millisecond)
	}
	start.own, start.creator = ownTestJID(), creator
	start.admit(t, callID)
	result := awaitOpened(t, done)
	if !errors.Is(result.err, ErrResponseTimeout) {
		t.Fatalf("the bounded relay setup timeout must complete the call-link task, got %v", result.err)
	}
	waitTerminateFor(t, host, callID)
	waitNoGeneration(t, client.CallRegistry(), callID)
}

func TestCancellingGroupOfferDuringSendTerminatesTheCallScope(t *testing.T) {
	targets := []types.JID{lidJID("222222222222222", 0), lidJID("333333333333333", 0)}
	host := newDevicesHost(targets...)
	gate := newSendAttemptGate(0, false)
	host.attemptGate = gate
	client := NewClient(host, ClientOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := client.GroupCall(ctx, targets, GroupCallOptions{CallOptions: facadeTestOptions()})
		done <- err
	}()
	gate.awaitEntered(t)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("start must be cancelled, got %v", err)
	}
	waitSendAttempts(t, host.fakeHost, 2)
	sent := host.sentNodes()
	if len(sent) == 0 || actionTag(sent[len(sent)-1]) != "terminate" {
		t.Fatalf("cancellation must schedule a terminate send: %v", sent)
	}
}

func TestOutgoingGroupOfferRegistersBeforeItsAckCanBeOvertaken(t *testing.T) {
	targets := []types.JID{lidJID("222222222222222", 0), lidJID("333333333333333", 0)}
	host := newDevicesHost(targets...)
	client := NewClient(host, ClientOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := client.GroupCall(ctx, targets, GroupCallOptions{CallOptions: facadeTestOptions()})
		done <- err
	}()
	offer := waitSentNode(t, host.fakeHost, 0)
	callID := offer.GetChildren()[0].AttrGetter().String("call-id")
	registry := client.CallRegistry()
	generation, ok := registry.GenerationOf(callID)
	if !ok {
		t.Fatal("group call must be registered before awaiting its ACK")
	}
	if !registry.IsGroupCall(callID) {
		t.Fatal("the pre-ACK generation must already reject direct-call teardown semantics")
	}
	own, _ := host.OwnLID()
	if applied := registry.ApplyGroupUpdateIfCurrent(groupSnapshot(callID, own, 2, "audio"), generation); applied != signaling.GroupStateApplied {
		t.Fatalf("a group update that overtakes the ACK must be retained, got %v", applied)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("start should be cancelled, got %v", err)
	}
	waitNoGeneration(t, registry, callID)
}

func TestRegisteredOutgoingGroupRetainsRosterBeforeMediaAttach(t *testing.T) {
	host := newFakeHost()
	callID := "OUTGOING-GROUP-SETUP"
	creator := lidJID("111111111111111", 0)
	registration, err := newRegisteredCall(context.Background(), host, outgoingGroupSession(callID, creator), false)
	if err != nil {
		t.Fatal(err)
	}
	registry := host.registry()
	if applied := registry.ApplyGroupUpdate(groupSnapshot(callID, creator, 2, "audio")); applied != signaling.GroupStateApplied {
		t.Fatalf("an update arriving during epoch fan-out must find the early registration, got %v", applied)
	}
	if applied := registry.ApplyGroupUpdateIfCurrent(groupSnapshot(callID, creator, 1, "audio"), registration.generation); applied != signaling.GroupStateStale {
		t.Fatalf("the older ACK snapshot must not replace an overtaking group update, got %v", applied)
	}
	tx := engine.NewBoundedMailbox[engine.GroupControl](4)
	tag := 4
	registry.SetGroupControlSender(callID, registration.generation, &tag, tx)
	control, err := tx.TryRecv()
	if err != nil {
		t.Fatal("latest roster reaches attached media")
	}
	update, ok := control.(engine.GroupUpdateControl)
	if !ok || update.Update.TransactionID != 2 {
		t.Fatalf("expected the retained roster, got %#v", control)
	}
}

func TestCallLinkMediaAttachmentPreservesRegisteredGenerationAndEpoch(t *testing.T) {
	host := newFakeHost()
	callID := "CALL-LINK-ATTACH"
	creator := lidJID("111111111111111", 0)
	update := groupSnapshot(callID, creator, 7, "audio")
	update.RekeyRequested = true
	session := signaling.NewOutgoingCallSession(callID, callServiceJID(callID), creator)
	session.Group = &update
	registry := host.registry()
	generation, _, ok := registry.InsertCallLinkChecked(session)
	if !ok {
		t.Fatal("valid call-link session")
	}
	tx7 := uint32(7)
	room := signaling.WaitingRoom{CallID: callID, CallCreator: creator, LinkToken: "TEST-CALL-LINK", Media: signaling.CallLinkAudio, Enabled: false, IsAdmin: true, TransactionID: &tx7}
	if applied := registry.ApplyWaitingRoom(room); applied != signaling.GroupStateApplied {
		t.Fatalf("waiting room = %v", applied)
	}
	epoch := make([]byte, 32)
	for i := range epoch {
		epoch[i] = 7
	}
	if !registry.SendGroupEpochIfCurrent(callID, generation, 7, epoch) {
		t.Fatal("the epoch is retained")
	}
	registration, err := registeredFromExisting(registry, callID, generation)
	if err != nil {
		t.Fatal(err)
	}
	if current, ok := registry.GenerationOf(callID); !ok || current != generation {
		t.Fatal("media attachment must not replace the admitted call-link generation")
	}
	state := registry.GroupStateIfCurrent(callID, generation)
	if state == nil || state.WaitingRoom() == nil || !state.WaitingRoom().IsAdmin {
		t.Fatal("the retained waiting-room/admin snapshot must survive media attachment")
	}
	tx := engine.NewBoundedMailbox[engine.GroupControl](4)
	tag := 4
	registry.SetGroupControlSender(callID, generation, &tag, tx)
	control, err := tx.TryRecv()
	if err != nil {
		t.Fatal("the transition reaches attached media")
	}
	transition, ok := control.(engine.GroupTransitionControl)
	if !ok || transition.Update.TransactionID != 7 || transition.Epoch.TransactionID != 7 {
		t.Fatalf("control = %#v", control)
	}
	if _, err := tx.TryRecv(); err == nil {
		t.Fatal("exactly one control is replayed")
	}
	registration.disarm()
	registry.RemoveIfCurrent(callID, generation)
}

func TestAnsweredCallSupersessionDoesNotTerminateReplacement(t *testing.T) {
	client, host := backendClient()
	client.SetRelayTransportProvider(fixedRelayProvider{factory: newGatedRelayFactory()})
	registration, err := newRegisteredCall(context.Background(), host, mkFacadeSession(), false)
	if err != nil {
		t.Fatal(err)
	}
	stale := registration.generation
	teardown := newAnswerTeardown(host, registration)
	teardown.arm()
	replaced := make(chan *registeredCall, 1)
	go func() {
		time.Sleep(20 * time.Millisecond)
		replacement, _ := newRegisteredCall(context.Background(), host, mkFacadeSession(), false)
		replaced <- replacement
	}()
	spec := facadeSpec(t, engine.MediaSessionKey{CallID: registration.callID, Generation: registration.generation})
	_, err = client.openRegisteredMedia(context.Background(), registration, spec, encodedAudioEndpoints(t, media.AudioFormatOpus16kHz60ms), nil, nil, nil)
	if err == nil {
		t.Fatal("a superseded answer must not open")
	}
	teardown.terminate(context.Background())
	if !isConnectError(err) {
		t.Fatalf("err = %v", err)
	}
	replacement := <-replaced
	if replacement == nil || replacement.generation == stale {
		t.Fatal("a fresh replacement generation")
	}
	if current, ok := client.CallRegistry().GenerationOf(facadeCallID); !ok || current != replacement.generation {
		t.Fatal("the replacement generation must remain registered")
	}
	if host.sendAttempts() != 0 {
		t.Fatal("supersession must not send a terminate for the replacement call")
	}
}

func TestAnswerTeardownSerializesReofferUntilTerminateIsSent(t *testing.T) {
	host := newFakeHost()
	gate := newSendAttemptGate(0, false)
	host.attemptGate = gate
	registration, err := newRegisteredCall(context.Background(), host, mkFacadeSession(), false)
	if err != nil {
		t.Fatal(err)
	}
	stale := registration.generation
	teardown := newAnswerTeardown(host, registration)
	teardown.arm()
	terminated := make(chan struct{})
	go func() {
		teardown.terminate(context.Background())
		close(terminated)
	}()
	gate.awaitEntered(t)
	if _, ok := host.registry().GenerationOf(facadeCallID); ok {
		t.Fatal("the failed generation is claimed before its terminal send")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	if _, err := newRegisteredCall(ctx, host, mkFacadeSession(), false); err == nil {
		cancel()
		t.Fatal("a same-call-id re-offer must wait while terminate is in flight")
	}
	cancel()
	if _, ok := host.registry().GenerationOf(facadeCallID); ok {
		t.Fatal("the replacement must not enter the registry before terminate is written")
	}
	gate.release <- struct{}{}
	replacement, err := newRegisteredCall(context.Background(), host, mkFacadeSession(), false)
	if err != nil {
		t.Fatal(err)
	}
	<-terminated
	if replacement.generation == stale {
		t.Fatal("a fresh generation")
	}
	if current, ok := host.registry().GenerationOf(facadeCallID); !ok || current != replacement.generation {
		t.Fatal("the replacement may register only after the stale terminal send completes")
	}
}

func TestCancellingAnsweredCallStartupTerminatesThePeer(t *testing.T) {
	client, host := backendClient()
	client.SetRelayTransportProvider(fixedRelayProvider{factory: newGatedRelayFactory()})
	registration, err := newRegisteredCall(context.Background(), host, mkFacadeSession(), false)
	if err != nil {
		t.Fatal(err)
	}
	teardown := newAnswerTeardown(host, registration)
	teardown.arm()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	spec := facadeSpec(t, engine.MediaSessionKey{CallID: registration.callID, Generation: registration.generation})
	if _, err := client.openRegisteredMedia(ctx, registration, spec, encodedAudioEndpoints(t, media.AudioFormatOpus16kHz60ms), nil, nil, nil); err == nil {
		t.Fatal("relay startup must still be pending")
	}
	teardown.terminate(ctx)
	waitTerminateFor(t, host, facadeCallID)
	if client.CallRegistry().ActiveCount() != 0 {
		t.Fatal("cancelled startup leaves no generation")
	}
}

func TestPlaceCallSendFailureCleansUpRegistration(t *testing.T) {
	host := newFakeHost()
	host.tokenless.Store(true)
	host.failSendsFrom(0)
	device := rekeyPeer()
	keys := DirectCallKeys{DeviceKeys: []signaling.OfferDeviceKey{{DeviceJID: device, EncType: "msg", Ciphertext: []byte{1}}}, RingDevices: []types.JID{device}}
	own := ownTestJID().ToNonAD()
	_, err := placeCallPrepared(context.Background(), host, "00abcdef0123456789abcdef0123dead", device.ToNonAD(), own, own, pcmAudioEndpoints(t), nil, randomCallKey(), keys, host.state.Epoch())
	var callErr *CallError
	if !errors.As(err, &callErr) || callErr.Kind != CallErrorSend {
		t.Fatalf("a send failure must surface as a Send error, got %v", err)
	}
	if host.state.PendingOutgoingLen() != 0 {
		t.Fatal("a send failure must drop the parked pending entry")
	}
	if host.registry().ActiveCount() != 0 {
		t.Fatal("a send failure must reap the registry generation")
	}
}

func expectCancelledStart(t *testing.T, events *engine.Mailbox[engine.MediaEvent]) {
	t.Helper()
	event, err := events.TryRecv()
	if err != nil {
		t.Fatal("the cancelled start must report its uncertainty")
	}
	failed, ok := event.(engine.MediaSetupFailedEvent)
	if !ok || failed.Reason != cancelledStartReason {
		t.Fatalf("event = %#v", event)
	}
}

func TestLocalOnlyBuilderCancellationDuringPreacceptReapsSynchronously(t *testing.T) {
	client, host, _ := newTestClient()
	gate := newSendAttemptGate(0, false)
	host.attemptGate = gate
	incoming := answerOffer(false).WithPeerDeviceForTest(nil)
	ctx, cancel := context.WithCancel(context.Background())
	audio := NewPCMAudio(1, 1)
	out, _ := acceptAsync(ctx, client, &incoming, AcceptOptions{CallOptions: CallOptions{AudioSource: audio, AudioSink: audio}, LocalOnlyOnCancel: true})
	gate.awaitEntered(t)
	registry := client.CallRegistry()
	generation, ok := registry.GenerationOf(answerSignalingCallID)
	if !ok {
		t.Fatal("registered before the preaccept")
	}
	events := registry.MediaSession(answerSignalingCallID, generation).Subscribe()
	cancel()
	if result := awaitAccept(t, out); !errors.Is(result.err, context.Canceled) {
		t.Fatalf("cancelled startup, got %v", result.err)
	}
	if registry.ActiveCount() != 0 {
		t.Fatal("local-only cancellation reaps synchronously")
	}
	expectCancelledStart(t, events)
	time.Sleep(10 * time.Millisecond)
	if host.sendAttempts() != 1 {
		t.Fatalf("a detached terminate would perform a second transport write, attempts %d", host.sendAttempts())
	}
}

func TestCancellingDirectOfferSendReapsPendingWaiterAndReportsUncertainty(t *testing.T) {
	host := newFakeHost()
	host.tokenless.Store(true)
	gate := newSendAttemptGate(0, false)
	host.attemptGate = gate
	device := rekeyPeer()
	keys := DirectCallKeys{DeviceKeys: []signaling.OfferDeviceKey{{DeviceJID: device, EncType: "msg", Ciphertext: []byte{1}}}, RingDevices: []types.JID{device}}
	own := ownTestJID().ToNonAD()
	callID := "00abcdef0123456789abcdef0123cafe"
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := placeCallPrepared(ctx, host, callID, device.ToNonAD(), own, own, pcmAudioEndpoints(t), nil, randomCallKey(), keys, host.state.Epoch())
		done <- err
	}()
	gate.awaitEntered(t)
	registry := host.registry()
	generation, ok := registry.GenerationOf(callID)
	if !ok {
		t.Fatal("registered before offer await")
	}
	events := registry.MediaSession(callID, generation).Subscribe()
	waiters := host.ackWaiterIDs()
	if len(waiters) != 1 {
		t.Fatalf("the offer ack waiter is registered: %v", waiters)
	}
	offerID := waiters[0]
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled startup, got %v", err)
	}
	if _, ok := registry.GenerationOf(callID); ok {
		t.Fatal("the generation is reaped")
	}
	if host.state.PendingOutgoingLen() != 0 {
		t.Fatal("the pending entry is reaped")
	}
	if host.hasAckWaiter(offerID) {
		t.Fatal("the offer ack waiter is released")
	}
	expectCancelledStart(t, events)
}

func TestCancellingOwnedDirectAnswerStartupIsLocalOnlyAndReportsUncertainty(t *testing.T) {
	host := newFakeHost()
	incoming := answerOffer(false)
	registration := registerAnswer(t, host, incoming)
	teardown := newAnswerTeardown(host, registration)
	teardown.localOnlyOnCancel = true
	registration.disarm()
	events := registration.registry.MediaSession(registration.callID, registration.generation).Subscribe()
	_, accept, err := buildAnswerSignaling(incoming, media.AudioFormatMLOW16kHz60ms, false, false, "CANCEL-PREACCEPT", "CANCEL-ACCEPT")
	if err != nil {
		t.Fatal(err)
	}
	if err := sendAnswerNode(context.Background(), host, registration, teardown, accept); err != nil {
		t.Fatalf("accept committed: %v", err)
	}
	if host.sendAttempts() != 1 {
		t.Fatal("only the accepted answer was sent")
	}
	teardown.drop()
	if host.registry().ActiveCount() != 0 {
		t.Fatal("local teardown finishes before the cancelled task returns")
	}
	expectCancelledStart(t, events)
	time.Sleep(10 * time.Millisecond)
	if host.sendAttempts() != 1 {
		t.Fatal("cancellation must not enqueue detached wire cleanup")
	}
}

func TestCancelledStartGuardDoesNotTouchAReplacementGeneration(t *testing.T) {
	host := newFakeHost()
	registration, err := newRegisteredCall(context.Background(), host, mkFacadeSession(), false)
	if err != nil {
		t.Fatal(err)
	}
	teardown := newAnswerTeardown(host, registration)
	teardown.localOnlyOnCancel = true
	teardown.arm()
	replacement := host.registry().Insert(mkFacadeSession())
	events := host.registry().MediaSession(facadeCallID, replacement).Subscribe()
	teardown.drop()
	registration.drop()
	if current, ok := host.registry().GenerationOf(facadeCallID); !ok || current != replacement {
		t.Fatal("the replacement survives")
	}
	if _, err := events.TryRecv(); err == nil {
		t.Fatal("a stale cancellation cannot publish failure into the replacement")
	}
	if host.sendAttempts() != 0 {
		t.Fatal("nothing is sent")
	}
}

func TestARefusedTransportProviderReachesTheHandle(t *testing.T) {
	client, _ := backendClient()
	handle := placeDormantOutgoing(t, client)
	client.SetRelayTransportProvider(refusingRelayProvider{reason: "this browser has no WebRTC"})
	_, err := attachOutgoingRelayHost(context.Background(), client.host, dormantOutgoingCallID, sampleRelay())
	var callErr *CallError
	if !errors.As(err, &callErr) || callErr.Kind != CallErrorSetup {
		t.Fatalf("a refusing provider must surface as a Setup error, got %v", err)
	}
	events := handle.TakeEvents()
	if events == nil {
		t.Fatal("first acquisition")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	event, err := events.Recv(ctx)
	if err != nil {
		t.Fatal("the reason must reach the handle rather than only the log")
	}
	failed, ok := event.(engine.MediaSetupFailedEvent)
	if !ok {
		t.Fatalf("expected MediaSetupFailed, got %#v", event)
	}
	if !strings.Contains(failed.Reason, "this browser has no WebRTC") {
		t.Fatalf("the provider's own reason has to survive to the caller, got: %s", failed.Reason)
	}
	if strings.Contains(failed.Reason, "call setup failed: media session setup failed") {
		t.Fatalf("the reason must not stack error types inside each other, got: %s", failed.Reason)
	}
	waitEndedWithin(t, handle)
}

func TestRelayWaiterNoAckRemovesResponseWaiter(t *testing.T) {
	host := newFakeHost()
	ack, err := host.WatchAck("OFFER-STANZA-J")
	if err != nil {
		t.Fatal(err)
	}
	spawnDirectRelayWaiter(host, "00absent00absent00absent00absent", 0, ack, nil)
	deadline := time.Now().Add(time.Second)
	for host.hasAckWaiter("OFFER-STANZA-J") {
		if time.Now().After(deadline) {
			t.Fatal("a no-ack relay-waiter must drop its response waiter")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
