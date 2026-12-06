package voip

import (
	"context"
	"errors"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

const answerSignalingCallID = "CALL-ANSWER-SIGNALING"

func answerCaller() types.JID {
	return types.NewJID("222222222222222", types.HiddenUserServer)
}

func answerOfferWithAudio(callID string, video bool, rate uint32) *signaling.IncomingCall {
	call := signaling.NewIncomingCallForTest(answerCaller(), "STANZA-ANSWER-SIGNALING", time.Unix(1_700_000_000, 0), signaling.OfferAction{
		CallRef: signaling.CallRef{CallID: callID, CallCreator: answerCaller()},
		IsVideo: video,
		Audio:   []signaling.CallAudioCodec{{Enc: "opus", Rate: rate}},
	})
	return &call
}

func answerOffer(video bool) *signaling.IncomingCall {
	return answerOfferWithAudio(answerSignalingCallID, video, 16_000)
}

func encodedAcceptOptions(format media.AudioFormat) AcceptOptions {
	audio := NewEncodedAudio(1, 1)
	return AcceptOptions{CallOptions: CallOptions{EncodedSource: audio, EncodedSink: audio, EncodedFormat: format}}
}

func registerAnswer(t *testing.T, host DirectCallHost, incoming *signaling.IncomingCall) *registeredCall {
	t.Helper()
	offer, _ := offerOf(incoming)
	session := signaling.NewIncomingCallSession(offer.CallID, incoming.From, offer.CallCreator)
	format := media.AudioFormatMLOW16kHz60ms
	session.AudioFormat = &format
	registration, err := newRegisteredCall(context.Background(), host, session, false)
	if err != nil {
		t.Fatal(err)
	}
	return registration
}

func sendAnswerSignalingWithIDs(ctx context.Context, host DirectCallHost, incoming *signaling.IncomingCall, audio media.AudioFormat, video bool, registration *registeredCall, teardown *answerTeardown, preacceptID, acceptID string) error {
	preaccept, accept, err := buildAnswerSignaling(incoming, audio, video, incoming.Group != nil, preacceptID, acceptID)
	if err != nil {
		return err
	}
	if err := sendAnswerNode(ctx, host, registration, teardown, preaccept); err != nil {
		return err
	}
	return sendAnswerNode(ctx, host, registration, teardown, accept)
}

func registerRelaylessGroupOffer(t *testing.T, registry *engine.CallRegistry) *signaling.IncomingCall {
	t.Helper()
	incoming := answerOffer(false)
	update := ringingGroupUpdate(answerSignalingCallID, answerCaller())
	incoming.Group = &update
	generation := insertRingingGroup(t, registry, answerSignalingCallID, answerCaller(), update)
	incoming.SetRingingGeneration(generation)
	return incoming
}

func actionTag(node waBinary.Node) string {
	children := node.GetChildren()
	if len(children) == 0 {
		return ""
	}
	return children[0].Tag
}

func waitSentCount(t *testing.T, h *fakeHost, n int, done <-chan struct{}) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(h.sentNodes()) < n {
		select {
		case <-done:
			t.Fatal("start finished before the invitation was answered")
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("sent %d stanzas, want %d", len(h.sentNodes()), n)
		}
		time.Sleep(time.Millisecond)
	}
}

type acceptResult struct {
	handle *CallHandle
	err    error
}

func acceptAsync(ctx context.Context, client *Client, incoming *signaling.IncomingCall, opts AcceptOptions) (<-chan acceptResult, chan struct{}) {
	out := make(chan acceptResult, 1)
	done := make(chan struct{})
	go func() {
		handle, err := client.Accept(ctx, incoming, opts)
		out <- acceptResult{handle: handle, err: err}
		close(done)
	}()
	return out, done
}

func awaitAccept(t *testing.T, out <-chan acceptResult) acceptResult {
	t.Helper()
	select {
	case r := <-out:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("accept never returned")
		return acceptResult{}
	}
}

func TestAcceptRejectsAnAudioProfileThePeerDidNotOffer(t *testing.T) {
	client, _, _ := newTestClient()
	incoming := answerOfferWithAudio("CALL-AUDIO-MISMATCH", false, 8_000)
	_, err := client.Accept(context.Background(), incoming, encodedAcceptOptions(media.AudioFormatOpus16kHz60ms))
	var callErr *CallError
	if !errors.As(err, &callErr) || callErr.Kind != CallErrorAudioFormatNotOffered || callErr.Rate != 16_000 {
		t.Fatalf("err = %v", err)
	}
}

func TestAcceptRefusesAFixedEncodedCodecThePeerDidNotNegotiate(t *testing.T) {
	client, _, _ := newTestClient()
	device := signaling.NewGroupCallDevice(answerCaller()).WithCapability(1, signaling.CapabilityStandardOpusOffer[:])
	outside := answerOffer(false).WithPeerDeviceForTest(&device)
	_, err := client.Accept(context.Background(), &outside, encodedAcceptOptions(media.AudioFormatMLOW16kHz60ms))
	var callErr *CallError
	if !errors.As(err, &callErr) || callErr.Kind != CallErrorEncodedAudioCodecNotNegotiated || callErr.Configured != media.AudioCodecMLOW || callErr.Selected != media.AudioCodecOpus {
		t.Fatalf("expected the mismatch to be refused, got %v", err)
	}
}

func TestAudioOfferRejectsFromStartVideoEndpoints(t *testing.T) {
	client, _, _ := newTestClient()
	opts := encodedAcceptOptions(media.AudioFormatOpus16kHz60ms)
	video := NewVideoPipe(3000, false)
	opts.VideoSource, opts.VideoSink = video, video
	_, err := client.Accept(context.Background(), answerOffer(false), opts)
	if !errors.Is(err, ErrVideoNotOffered) {
		t.Fatalf("err = %v", err)
	}
	if client.CallRegistry().ActiveCount() != 0 {
		t.Fatal("invalid video configuration must fail before registration")
	}
}

func TestRelaylessGroupInviteIsAnsweredBeforeWaitingForTheRelay(t *testing.T) {
	client, host, _ := newTestClient()
	incoming := registerRelaylessGroupOffer(t, client.CallRegistry())
	ctx, cancel := context.WithCancel(context.Background())
	out, done := acceptAsync(ctx, client, incoming, encodedAcceptOptions(media.AudioFormatMLOW16kHz60ms))
	waitSentCount(t, host, 2, done)
	sent := host.sentNodes()
	for i, expected := range []string{"preaccept", "accept"} {
		if to, _ := sent[i].Attrs["to"].(types.JID); to != callServiceJID(answerSignalingCallID) {
			t.Fatalf("stanza %d addressed to %v", i, sent[i].Attrs["to"])
		}
		if actionTag(sent[i]) != expected {
			t.Fatalf("stanza %d = %s", i, actionTag(sent[i]))
		}
	}
	cancel()
	awaitAccept(t, out)
}

func TestIncomingGroupOfferRejectsConflictingRosterMedia(t *testing.T) {
	client, _, _ := newTestClient()
	incoming := answerOffer(true)
	update := ringingGroupUpdate(answerSignalingCallID, answerCaller())
	update.Relay = sampleGroupRelay(1)
	incoming.Group = &update
	session := signaling.NewIncomingCallSession(answerSignalingCallID, incoming.From, answerCaller())
	session.IsVideo = true
	group := update
	session.Group = &group
	generation, ok, applied := client.CallRegistry().InsertRingingGroupIfInactive(session)
	if !ok || applied != signaling.GroupStateApplied {
		t.Fatal("ringing group generation")
	}
	incoming.SetRingingGeneration(generation)
	_, err := client.Accept(context.Background(), incoming, encodedAcceptOptions(media.AudioFormatMLOW16kHz60ms))
	if !isResponseError(err, "group offer signaling and roster media modes differ") {
		t.Fatalf("err = %v", err)
	}
	if !client.CallRegistry().IsCurrent(answerSignalingCallID, generation) {
		t.Fatal("conflicting media must fail before accepting or replacing the ringing generation")
	}
}

func sampleGroupRelay(transactionID uint32) *signaling.GroupCallRelay {
	pid, tag := uint32(1), uint32(4)
	ipv4, port := "203.0.113.7", uint16(3478)
	key := make([]byte, 32)
	token := make([]byte, 16)
	for i := range key {
		key[i] = 7
	}
	for i := range token {
		token[i] = 9
	}
	return &signaling.GroupCallRelay{
		TransactionID: &transactionID, SelfPID: &pid, UUID: "TEST-RELAY", ParticipantUUID: "TEST-PARTICIPANT",
		WarpMITagLen: &tag, Key: key, Tokens: [][]byte{token},
		Endpoints: []signaling.GroupCallRelayEndpoint{{RelayID: 1, RelayName: "test-relay", IPv4: &ipv4, Port: &port}},
	}
}

func TestLocalOnlyRelaylessGroupSetupErrorsStillTerminate(t *testing.T) {
	for _, timeout := range []bool{true, false} {
		client, host, _ := newTestClient()
		if timeout {
			client.relayAckTimeout = 50 * time.Millisecond
		}
		incoming := registerRelaylessGroupOffer(t, client.CallRegistry())
		generation, _ := incoming.RingingGeneration()
		conflicting := *incoming.Group
		opts := encodedAcceptOptions(media.AudioFormatMLOW16kHz60ms)
		opts.LocalOnlyOnCancel = true
		out, done := acceptAsync(context.Background(), client, incoming, opts)
		waitSentCount(t, host, 2, done)
		if !timeout {
			conflicting.TransactionID = 2
			conflicting.Media = "video"
			conflicting.Relay = sampleGroupRelay(1)
			if got := client.CallRegistry().ApplyGroupUpdateIfCurrent(conflicting, generation); got != signaling.GroupStateApplied {
				t.Fatalf("apply = %v", got)
			}
		}
		result := awaitAccept(t, out)
		if timeout {
			if !errors.Is(result.err, ErrResponseTimeout) {
				t.Fatalf("err = %v", result.err)
			}
		} else if !isResponseError(result.err, "group offer signaling and roster media modes differ") {
			t.Fatalf("err = %v", result.err)
		}
		if client.CallRegistry().ActiveCount() != 0 {
			t.Fatal("the failed setup must be reaped")
		}
		sent := host.sentNodes()
		if len(sent) != 3 {
			t.Fatalf("normal errors await exactly one terminate, sent %d", len(sent))
		}
		if to, _ := sent[2].Attrs["to"].(types.JID); to != callServiceJID(answerSignalingCallID) || actionTag(sent[2]) != "terminate" {
			t.Fatalf("third stanza = %s to %v", actionTag(sent[2]), sent[2].Attrs["to"])
		}
	}
}

func TestLocalOnlyRelaylessGroupCancellationSendsNoTerminate(t *testing.T) {
	client, host, _ := newTestClient()
	client.relayAckTimeout = 50 * time.Millisecond
	incoming := registerRelaylessGroupOffer(t, client.CallRegistry())
	opts := encodedAcceptOptions(media.AudioFormatMLOW16kHz60ms)
	opts.LocalOnlyOnCancel = true
	ctx, cancel := context.WithCancel(context.Background())
	out, done := acceptAsync(ctx, client, incoming, opts)
	waitSentCount(t, host, 2, done)
	cancel()
	if result := awaitAccept(t, out); !errors.Is(result.err, context.Canceled) {
		t.Fatalf("err = %v", result.err)
	}
	if client.CallRegistry().ActiveCount() != 0 {
		t.Fatal("cancellation must reap the generation")
	}
	time.Sleep(4 * client.relayAckTimeout)
	if n := len(host.sentNodes()); n != 2 {
		t.Fatalf("cancellation cannot send terminate, sent %d", n)
	}
}

func TestLocalOnlyCancellationDuringSetupErrorTerminateNeverRetries(t *testing.T) {
	client, host, _ := newTestClient()
	client.relayAckTimeout = 50 * time.Millisecond
	gate := newSendAttemptGate(2, false)
	host.attemptGate = gate
	incoming := registerRelaylessGroupOffer(t, client.CallRegistry())
	opts := encodedAcceptOptions(media.AudioFormatMLOW16kHz60ms)
	opts.LocalOnlyOnCancel = true
	ctx, cancel := context.WithCancel(context.Background())
	out, _ := acceptAsync(ctx, client, incoming, opts)
	gate.awaitEntered(t)
	if client.CallRegistry().ActiveCount() != 0 {
		t.Fatal("timeout cleanup claims the generation before the terminate")
	}
	cancel()
	if result := awaitAccept(t, out); result.err == nil {
		t.Fatal("the cancelled setup must fail")
	}
	lock := client.AnswerTransitionLock(answerSignalingCallID)
	if !lock.TryLock() {
		t.Fatal("cancellation must release the answer transition lane")
	}
	lock.Unlock()
	gate.release <- struct{}{}
	if err := host.SendNode(context.Background(), waBinary.Node{Tag: "presence"}); err != nil {
		t.Fatal(err)
	}
	if n := host.sendAttempts(); n != 4 {
		t.Fatalf("send attempts = %d", n)
	}
}

func TestStaleDirectAcceptCannotBorrowOrReplaceAGroupOffer(t *testing.T) {
	client, _, _ := newTestClient()
	incoming := answerOffer(false)
	groupCreator := types.NewJID("15550003333", types.HiddenUserServer)
	generation := insertRingingGroup(t, client.CallRegistry(), answerSignalingCallID, groupCreator, ringingGroupUpdate(answerSignalingCallID, groupCreator))
	_, err := client.Accept(context.Background(), incoming, encodedAcceptOptions(media.AudioFormatMLOW16kHz60ms))
	if !errors.Is(err, ErrCallEndedDuringSetup) {
		t.Fatalf("err = %v", err)
	}
	if !client.CallRegistry().IsCurrent(answerSignalingCallID, generation) {
		t.Fatal("the newer ringing group generation must survive a stale direct accept")
	}
}

func TestStaleGroupAcceptCannotBorrowTheReplacementGeneration(t *testing.T) {
	client, _, _ := newTestClient()
	incoming := answerOffer(false)
	creator := answerCaller()
	update := ringingGroupUpdate(answerSignalingCallID, creator)
	update.Relay = sampleGroupRelay(1)
	incoming.Group = &update
	stale := insertRingingGroup(t, client.CallRegistry(), answerSignalingCallID, creator, update)
	incoming.SetRingingGeneration(stale)
	replacementSession := signaling.NewIncomingCallSession(answerSignalingCallID, creator, creator)
	group := update
	replacementSession.Group = &group
	replacement := client.CallRegistry().InsertRingingGroup(replacementSession)
	_, err := client.Accept(context.Background(), incoming, encodedAcceptOptions(media.AudioFormatMLOW16kHz60ms))
	if !errors.Is(err, ErrCallEndedDuringSetup) {
		t.Fatalf("err = %v", err)
	}
	if !client.CallRegistry().IsCurrent(answerSignalingCallID, replacement) {
		t.Fatal("a retained offer event must not claim a newer same-id group generation")
	}
}

func TestActiveGroupInviteWaitsForItsUsableRelaySnapshot(t *testing.T) {
	registry := engine.NewCallRegistry()
	callID := "ACTIVE-GROUP-INVITE"
	creator := answerCaller()
	update := ringingGroupUpdate(callID, creator)
	generation := insertRingingGroup(t, registry, callID, creator, update)
	type waited struct {
		update *signaling.GroupCallUpdate
		err    error
	}
	out := make(chan waited, 1)
	go func() {
		relayed, err := waitForGroupRelay(context.Background(), registry, callID, generation)
		out <- waited{relayed, err}
	}()
	select {
	case <-out:
		t.Fatal("media attachment must not reject while the invitation relay is still racing in")
	case <-time.After(20 * time.Millisecond):
	}
	admitted := update
	admitted.TransactionID = 2
	admitted.Relay = sampleGroupRelay(2)
	if got := registry.ApplyGroupUpdateIfCurrent(admitted, generation); got != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", got)
	}
	select {
	case w := <-out:
		if w.err != nil || w.update == nil || w.update.Relay == nil {
			t.Fatalf("the waiter must return the newly committed usable relay: %v", w.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("relay update never woke the waiter")
	}
}

func TestOfferWithoutMediaReportsMediaError(t *testing.T) {
	client, _, _ := newTestClient()
	_, err := client.Accept(context.Background(), answerOffer(false), encodedAcceptOptions(media.AudioFormatMLOW16kHz60ms))
	if !isMediaError(err, "offer carried no media block") {
		t.Fatalf("err = %v", err)
	}
}

func TestPeerTerminateBeforePreacceptReapsPendingAnswer(t *testing.T) {
	client, host, _ := newTestClient()
	incoming := answerOffer(false)
	client.CallRegistry().MarkIncomingRinging(answerSignalingCallID)
	registration := registerAnswer(t, host, incoming)
	teardown := newAnswerTeardown(host, registration)
	client.TerminateCall(answerSignalingCallID)
	err := sendAnswerSignalingWithIDs(context.Background(), host, incoming, media.AudioFormatMLOW16kHz60ms, false, registration, teardown, "PREACCEPT-TERMINATED-ID", "ACCEPT-TERMINATED-ID")
	if !errors.Is(err, ErrCallEndedDuringSetup) {
		t.Fatalf("err = %v", err)
	}
	if host.sendAttempts() != 0 {
		t.Fatal("neither preaccept nor accept may be sent after the caller terminates")
	}
	if client.CallRegistry().ActiveCount() != 0 {
		t.Fatal("the terminated answer must be reaped")
	}
}

func TestAnswerSignalingSendsPreacceptBeforeAccept(t *testing.T) {
	client, host, _ := newTestClient()
	gate := newSendAttemptGate(0, false)
	host.attemptGate = gate
	incoming := answerOffer(false)
	registration := registerAnswer(t, host, incoming)
	teardown := newAnswerTeardown(host, registration)
	result := make(chan error, 1)
	go func() {
		result <- sendAnswerSignalingWithIDs(context.Background(), host, incoming, media.AudioFormatMLOW16kHz60ms, false, registration, teardown, "PREACCEPT-ORDER-ID", "ACCEPT-ORDER-ID")
	}()
	gate.awaitEntered(t)
	time.Sleep(20 * time.Millisecond)
	if n := len(host.sentNodes()); n != 0 {
		t.Fatalf("accept must not be emitted while the preaccept transport write is blocked, sent %d", n)
	}
	if phase, _ := client.CallRegistry().Phase(answerSignalingCallID); phase != signaling.CallPhaseRinging {
		t.Fatalf("phase = %v", phase)
	}
	gate.release <- struct{}{}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("answer signaling never finished")
	}
	sent := host.sentNodes()
	if len(sent) != 2 || sent[0].Attrs["id"] != "PREACCEPT-ORDER-ID" || actionTag(sent[0]) != "preaccept" || sent[1].Attrs["id"] != "ACCEPT-ORDER-ID" || actionTag(sent[1]) != "accept" {
		t.Fatalf("sent %+v", sent)
	}
	if phase, _ := client.CallRegistry().Phase(answerSignalingCallID); phase != signaling.CallPhaseConnecting {
		t.Fatalf("phase = %v", phase)
	}
	teardown.disarm()
}

func TestPreacceptPrecedesSlowAnswerPreparation(t *testing.T) {
	_, host, _ := newTestClient()
	incoming := answerOffer(false)
	registration := registerAnswer(t, host, incoming)
	teardown := newAnswerTeardown(host, registration)
	preaccept, _, err := buildAnswerSignaling(incoming, media.AudioFormatMLOW16kHz60ms, false, false, "PREACCEPT-EARLY-ID", "ACCEPT-AFTER-PREPARE-ID")
	if err != nil {
		t.Fatal(err)
	}
	_, err = sendPreacceptThenPrepare(context.Background(), host, registration, teardown, &preaccept, func() (struct{}, error) {
		sent := host.sentNodes()
		if len(sent) != 1 || sent[0].Attrs["id"] != "PREACCEPT-EARLY-ID" {
			t.Errorf("preaccept must be sent while answer preparation is still pending, sent %d", len(sent))
		}
		return struct{}{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	teardown.disarm()
}

func TestPeerTerminateDuringPreparationStopsBeforeAccept(t *testing.T) {
	client, host, _ := newTestClient()
	incoming := answerOffer(false)
	registration := registerAnswer(t, host, incoming)
	teardown := newAnswerTeardown(host, registration)
	preaccept, accept, err := buildAnswerSignaling(incoming, media.AudioFormatMLOW16kHz60ms, false, false, "PREACCEPT-PEER-END-ID", "ACCEPT-PEER-END-ID")
	if err != nil {
		t.Fatal(err)
	}
	err = func() error {
		if _, err := sendPreacceptThenPrepare(context.Background(), host, registration, teardown, &preaccept, func() (struct{}, error) {
			if len(host.sentNodes()) != 1 {
				t.Error("preaccept precedes the preparation")
			}
			client.TerminateCall(answerSignalingCallID)
			return struct{}{}, nil
		}); err != nil {
			return err
		}
		if err := registration.ensureCurrent(); err != nil {
			return err
		}
		return sendAnswerNode(context.Background(), host, registration, teardown, accept)
	}()
	if !errors.Is(err, ErrCallEndedDuringSetup) {
		t.Fatalf("err = %v", err)
	}
	if n := host.sendAttempts(); n != 1 {
		t.Fatalf("peer termination after preaccept must suppress the final accept, attempts %d", n)
	}
}

func TestAcceptSendFailureTerminatesAfterPreaccept(t *testing.T) {
	_, host, _ := newTestClient()
	gate := newSendAttemptGate(1, true)
	host.attemptGate = gate
	incoming := answerOffer(false)
	registration := registerAnswer(t, host, incoming)
	teardown := newAnswerTeardown(host, registration)
	result := make(chan error, 1)
	go func() {
		result <- sendAnswerSignalingWithIDs(context.Background(), host, incoming, media.AudioFormatMLOW16kHz60ms, false, registration, teardown, "PREACCEPT-FAIL-ID", "ACCEPT-FAIL-ID")
	}()
	gate.awaitEntered(t)
	if sent := host.sentNodes(); len(sent) != 1 || sent[0].Attrs["id"] != "PREACCEPT-FAIL-ID" {
		t.Fatalf("preaccept precedes the gated accept, sent %d", len(sent))
	}
	gate.release <- struct{}{}
	var err error
	select {
	case err = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("answer signaling never finished")
	}
	var callErr *CallError
	if !errors.As(err, &callErr) || callErr.Kind != CallErrorSend {
		t.Fatalf("err = %v", err)
	}
	sent := host.sentNodes()
	if len(sent) != 2 || actionTag(sent[1]) != "terminate" {
		t.Fatalf("terminate must follow the failed accept, sent %d", len(sent))
	}
}

func TestPeerJIDUpgradesToTheAnsweringDevice(t *testing.T) {
	h := newDirectHost()
	registry := h.state.Registry()
	generation := registry.Insert(mkFacadeSession())
	handle := registryHandle(h, generation)
	if handle.PeerJID() != facadeCaller() {
		t.Fatal("bare peer before any accept")
	}
	device := facadeCaller()
	device.Device = 2
	registry.SetAnsweringDevice(facadeCallID, device)
	if handle.PeerJID() != device {
		t.Fatal("after the accept the terminate target is the answering device")
	}
	applyFacadeGroupState(t, h)
	if handle.PeerJID() != callServiceJID(facadeCallID) {
		t.Fatal("promotion must retarget later signaling to the call scope")
	}
}

func TestFailedOpenRecordsSetupFailedCloseReason(t *testing.T) {
	h := newDirectHost()
	h.backend.failOpen.Store(true)
	registration, err := newRegisteredCall(context.Background(), h, mkFacadeSession(), false)
	if err != nil {
		t.Fatal(err)
	}
	key := engine.MediaSessionKey{CallID: facadeCallID, Generation: registration.generation}
	spec := facadeSpec(t, key)
	audio := NewPCMAudio(1, 1)
	endpoints, err := CallOptions{AudioSource: audio, AudioSink: audio}.endpoints()
	if err != nil {
		t.Fatal(err)
	}
	_, err = openRegisteredMediaHost(context.Background(), h, registration, spec, endpoints.audio, nil, nil, nil)
	var callErr *CallError
	if !errors.As(err, &callErr) || callErr.Kind != CallErrorSetup {
		t.Fatalf("a refused open must surface a Setup error, got %v", err)
	}
	session := h.backend.Session(key)
	if session == nil {
		t.Fatal("reserved session")
	}
	registration.drop()
	if h.state.Registry().ActiveCount() != 0 {
		t.Fatal("a refused open must not leak the registry entry")
	}
	closed := session.Record().Closed
	if closed == nil || closed.Kind != engine.MediaCloseSetupFailed {
		t.Fatalf("the session close must carry the setup failure, got %+v", closed)
	}
}
