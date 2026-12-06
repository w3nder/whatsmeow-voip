package voip

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func newTestClient() (*Client, *fakeHost, *[]any) {
	host := newFakeHost()
	var mu sync.Mutex
	events := &[]any{}
	client := NewClient(host, ClientOptions{
		Dispatch: func(evt any) {
			mu.Lock()
			*events = append(*events, evt)
			mu.Unlock()
		},
		SendAck: func(context.Context, *waBinary.Node) error { return nil },
	})
	return client, host, events
}

func testCaller() types.JID      { return lidJID("111111111111111", 0) }
func testCallCreator() types.JID { return lidJID("222222222222222", 0) }

func incomingReject() *signaling.IncomingCall {
	ts := time.Unix(1766847151, 0)
	return &signaling.IncomingCall{
		From:      testCaller(),
		StanzaID:  "STANZA-ID-0001",
		Timestamp: &ts,
		Action:    signaling.OfferAction{CallRef: signaling.CallRef{CallID: "CALL-ID-0001", CallCreator: testCaller()}},
	}
}

func TestCallLinkURLsStripQueryAndFragmentWithoutRelaxingValidation(t *testing.T) {
	token, err := NormalizeCallLinkToken("https://call.whatsapp.com/video/TEST-TOKEN?utm_source=test#join", signaling.CallLinkVideo)
	if err != nil || token != "TEST-TOKEN" {
		t.Fatalf("token = %q, err = %v", token, err)
	}
	if _, err := NormalizeCallLinkToken("https://call.whatsapp.com/audio/TEST-TOKEN?x=1", signaling.CallLinkVideo); err == nil {
		t.Fatal("media mismatch accepted")
	}
	if _, err := NormalizeCallLinkToken("https://call.whatsapp.com/video/?x=1", signaling.CallLinkVideo); err == nil {
		t.Fatal("empty token accepted")
	}
	for _, invalid := range []string{"", "   ", "ftp://x", "a/b", "https://call.whatsapp.com/video/A/B"} {
		if _, err := NormalizeCallLinkToken(invalid, signaling.CallLinkVideo); !errors.Is(err, ErrCallResponse) {
			t.Fatalf("%q accepted: %v", invalid, err)
		}
	}
	if token, err := NormalizeCallLinkToken("  PLAIN-TOKEN  ", signaling.CallLinkAudio); err != nil || token != "PLAIN-TOKEN" {
		t.Fatalf("plain token = %q, err = %v", token, err)
	}
}

func TestAnswerTransitionLanesAreLazyAndSharedOnConcurrentFirstUse(t *testing.T) {
	client, _, _ := newTestClient()
	locks := make([]*engine.TransitionLock, 8)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range locks {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			locks[i] = client.AnswerTransitionLock("LAZY-ANSWER")
		}(i)
	}
	close(start)
	wg.Wait()
	for _, lock := range locks {
		if lock != locks[0] {
			t.Fatal("lanes differ")
		}
	}
	if !locks[0].TryLock() {
		t.Fatal("lane unexpectedly held")
	}
	if client.AnswerTransitionLock("LAZY-ANSWER").TryLock() {
		t.Fatal("lane not exclusive")
	}
	locks[0].Unlock()
	if !client.AnswerTransitionLock("LAZY-ANSWER").TryLock() {
		t.Fatal("lane not released")
	}
	client.AnswerTransitionLock("LAZY-ANSWER").Unlock()
	Disconnect(client.Host())
	if client.AnswerTransitionLock("LAZY-ANSWER") != locks[0] {
		t.Fatal("lane replaced after disconnect")
	}
}

func TestRustDefaultHasherSelectsTheSameLane(t *testing.T) {
	for input, want := range map[string]uint64{
		"":               3476900567878811119,
		"CALL-TEST":      3023811216780052533,
		"DIRECT-INGRESS": 10806683203544102367,
		"a-much-longer-call-identifier-0123456789": 2134569926567749495,
	} {
		if got := defaultHashString(input); got != want {
			t.Fatalf("%q: %d != %d", input, got, want)
		}
	}
}

func TestRejectSendsStanza(t *testing.T) {
	client, host, _ := newTestClient()
	if err := client.Reject(context.Background(), incomingReject()); err != nil {
		t.Fatalf("reject: %v", err)
	}
	if len(host.sentNodes()) != 1 {
		t.Fatalf("sent = %d", len(host.sentNodes()))
	}
}

func TestDirectRejectConsumesOnlyTheRetainedOfferToken(t *testing.T) {
	client, host, _ := newTestClient()
	incoming := incomingReject()
	token, ok := client.CallRegistry().AdmitIncomingOffer("CALL-ID-0001")
	if !ok {
		t.Fatal("admit failed")
	}
	incoming.SetRingingGeneration(token)
	if err := client.Reject(context.Background(), incoming); err != nil {
		t.Fatalf("reject: %v", err)
	}
	if len(host.sentNodes()) != 1 {
		t.Fatalf("sent = %d", len(host.sentNodes()))
	}
	if client.CallRegistry().IsRinging("CALL-ID-0001") {
		t.Fatal("offer still rings")
	}
}

func TestStaleDirectRejectNeverSendsToTheReplacementOffer(t *testing.T) {
	client, host, _ := newTestClient()
	incoming := incomingReject()
	stale, _ := client.CallRegistry().AdmitIncomingOffer("CALL-ID-0001")
	incoming.SetRingingGeneration(stale)
	current, ok := client.CallRegistry().AdmitIncomingOffer("CALL-ID-0001")
	if !ok {
		t.Fatal("replacement admit failed")
	}
	if err := client.Reject(context.Background(), incoming); !errors.Is(err, ErrCallEndedDuringSetup) {
		t.Fatalf("err = %v", err)
	}
	if len(host.sentNodes()) != 0 {
		t.Fatal("stale reject sent")
	}
	if !client.CallRegistry().IsCurrentRingingOffer("CALL-ID-0001", current) {
		t.Fatal("replacement offer consumed")
	}
}

func TestRejectCallSendsStanzaWithoutEventContext(t *testing.T) {
	client, host, _ := newTestClient()
	peer, creator := testCaller(), testCallCreator()
	if err := client.RejectCall(context.Background(), "CALL-ID-0001", peer, creator); err != nil {
		t.Fatalf("reject: %v", err)
	}
	sent := host.sentNodes()
	if len(sent) != 1 || sent[0].Tag != "call" {
		t.Fatalf("sent = %v", sent)
	}
	if to, _ := sent[0].Attrs["to"].(types.JID); to != peer {
		t.Fatalf("to = %v", sent[0].Attrs["to"])
	}
	children := sent[0].GetChildren()
	if len(children) == 0 || children[0].Tag != "reject" {
		t.Fatalf("children = %v", children)
	}
	attrs := children[0].AttrGetter()
	if attrs.OptionalString("call-id") != "CALL-ID-0001" || attrs.OptionalJIDOrEmpty("call-creator") != creator || attrs.OptionalString("count") != "0" {
		t.Fatalf("reject attrs = %v", children[0].Attrs)
	}
}

func TestTerminateSendsStanza(t *testing.T) {
	client, host, _ := newTestClient()
	if err := client.Terminate(context.Background(), "CALL-ID-0001", testCaller(), testCaller()); err != nil {
		t.Fatalf("terminate: %v", err)
	}
	if len(host.sentNodes()) != 1 {
		t.Fatalf("sent = %d", len(host.sentNodes()))
	}
}

func TestTerminateAbortsTheLocalCall(t *testing.T) {
	client, _, _ := newTestClient()
	registry := client.CallRegistry()
	registry.Insert(signaling.NewOutgoingCallSession("CALL-ID-0001", testCaller(), testCaller()))
	if registry.ActiveCount() != 1 {
		t.Fatal("call not inserted")
	}
	if err := client.Terminate(context.Background(), "CALL-ID-0001", testCaller(), testCaller()); err != nil {
		t.Fatalf("terminate: %v", err)
	}
	if registry.ActiveCount() != 0 {
		t.Fatal("terminate left the local call running")
	}
}

func TestTerminateTearsDownLocalEvenWhenSendFails(t *testing.T) {
	client, host, _ := newTestClient()
	host.sendErr = errors.New("transport closed")
	registry := client.CallRegistry()
	registry.Insert(signaling.NewOutgoingCallSession("CALL-ID-0001", testCaller(), testCaller()))
	if err := client.Terminate(context.Background(), "CALL-ID-0001", testCaller(), testCaller()); err == nil {
		t.Fatal("failed send was not surfaced")
	}
	if registry.ActiveCount() != 0 {
		t.Fatal("failed send left the local call running")
	}
}

func TestRejectEmptyCallIDErrors(t *testing.T) {
	client, _, _ := newTestClient()
	call := incomingReject()
	call.Action = signaling.RejectAction{CallRef: signaling.CallRef{CallID: "", CallCreator: testCaller()}}
	if err := client.Reject(context.Background(), call); err == nil {
		t.Fatal("empty call id accepted")
	}
}

func TestCallServiceRequestsRoundTripThroughBoundedResponseWaiters(t *testing.T) {
	client, host, _ := newTestClient()
	request := waBinary.Node{Tag: "call", Attrs: waBinary.Attrs{"id": "REQ-1"}}
	type result struct {
		node *waBinary.Node
		err  error
	}
	done := make(chan result, 1)
	go func() {
		node, err := executeCallServiceRequest(context.Background(), client, "REQ-1", request, func(node *waBinary.Node) (*waBinary.Node, error) {
			return node, nil
		})
		done <- result{node, err}
	}()
	ack := &waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"id": "REQ-1", "class": "call"}}
	deadline := time.Now().Add(2 * time.Second)
	for !host.deliverAck("REQ-1", ack) {
		if time.Now().After(deadline) {
			t.Fatal("waiter was never registered")
		}
		time.Sleep(time.Millisecond)
	}
	got := <-done
	if got.err != nil || got.node != ack {
		t.Fatalf("result = %+v", got)
	}
	if _, err := host.WatchAck("REQ-1"); err != nil {
		t.Fatalf("waiter not released: %v", err)
	}
}

func TestCallServiceRequestTimesOutAndReleasesItsWaiter(t *testing.T) {
	client, host, _ := newTestClient()
	client.serviceTimeout = 10 * time.Millisecond
	_, err := executeCallServiceRequest(context.Background(), client, "REQ-2", waBinary.Node{Tag: "call"}, func(node *waBinary.Node) (struct{}, error) {
		return struct{}{}, nil
	})
	if !errors.Is(err, ErrResponseTimeout) {
		t.Fatalf("err = %v", err)
	}
	if _, err := host.WatchAck("REQ-2"); err != nil {
		t.Fatalf("waiter not released: %v", err)
	}
}

func TestCancellingCallServiceRequestRemovesResponseWaiter(t *testing.T) {
	client, host, _ := newTestClient()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := executeCallServiceRequest(ctx, client, "REQ-3", waBinary.Node{Tag: "call"}, func(node *waBinary.Node) (struct{}, error) {
		return struct{}{}, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if _, err := host.WatchAck("REQ-3"); err != nil {
		t.Fatalf("waiter not released: %v", err)
	}
}

func pendingTestUpdate(transactionID uint32) *signaling.GroupCallUpdate {
	return &signaling.GroupCallUpdate{
		CallID:        "LINK-CALL",
		CallCreator:   testCallCreator(),
		TransactionID: transactionID,
		Media:         "audio",
	}
}

func TestPendingCallLinkTransitionsAreBoundedByCount(t *testing.T) {
	client, _, _ := newTestClient()
	guard := client.beginCallLinkJoin()
	defer guard.release()
	sender := testCallCreator()
	for i := uint32(1); i < MaxPendingCallLinkTransitions-1; i++ {
		if got := client.BufferPendingCallLinkUpdate(pendingTestUpdate(i), sender); got != PendingCallLinkBuffered {
			t.Fatalf("update %d = %v", i, got)
		}
	}
	saturated := false
	for i := uint32(MaxPendingCallLinkTransitions); i < MaxPendingCallLinkTransitions*2; i++ {
		if client.BufferPendingCallLinkUpdate(pendingTestUpdate(i), sender) == PendingCallLinkSaturated {
			saturated = true
			break
		}
	}
	if !saturated {
		t.Fatal("transition buffer never saturated")
	}
	if got := client.BufferPendingCallLinkUpdate(pendingTestUpdate(1000), sender); got != PendingCallLinkSaturated {
		t.Fatalf("after saturation = %v", got)
	}
	stats := client.PendingCallLinkMemoryStats()
	if stats.Bytes > MaxPendingCallLinkTransitionBytes {
		t.Fatalf("retained bytes = %d", stats.Bytes)
	}
}

func TestPendingCallLinkUpdatesRequireAnActiveJoinAndTheCreator(t *testing.T) {
	client, _, _ := newTestClient()
	if got := client.BufferPendingCallLinkUpdate(pendingTestUpdate(1), testCallCreator()); got != PendingCallLinkNotPending {
		t.Fatalf("without join = %v", got)
	}
	guard := client.beginCallLinkJoin()
	if got := client.BufferPendingCallLinkUpdate(pendingTestUpdate(1), testCaller()); got != PendingCallLinkNotPending {
		t.Fatalf("foreign sender = %v", got)
	}
	if got := client.BufferPendingCallLinkUpdate(pendingTestUpdate(2), testCallCreator()); got != PendingCallLinkBuffered {
		t.Fatalf("creator = %v", got)
	}
	if got := client.BufferPendingCallLinkUpdate(pendingTestUpdate(1), testCallCreator()); got != PendingCallLinkBuffered {
		t.Fatalf("stale = %v", got)
	}
	if stats := client.PendingCallLinkMemoryStats(); stats.Entries != 1 {
		t.Fatalf("entries = %d", stats.Entries)
	}
	guard.release()
	if stats := client.PendingCallLinkMemoryStats(); stats.Entries != 0 {
		t.Fatalf("entries after release = %d", stats.Entries)
	}
}

func TestCallLinkTerminationBeforeRegistrationRejectsTheJoin(t *testing.T) {
	client, _, _ := newTestClient()
	guard := client.beginCallLinkJoin()
	defer guard.release()
	if !client.RetainOrApplyPendingCallLinkTerminate(context.Background(), "LINK-CALL", testCallCreator(), testCallCreator()) {
		t.Fatal("terminate not retained")
	}
	session := signaling.NewOutgoingCallSession("LINK-CALL", callServiceJID("LINK-CALL"), testCallCreator())
	session.Group = pendingTestUpdate(1)
	session.TransitionTo(signaling.CallPhaseCalling)
	session.TransitionTo(signaling.CallPhaseConnecting)
	if _, _, ok := client.registerCallLinkSession(context.Background(), session, nil, signaling.CallLinkAudio, "TOKEN"); ok {
		t.Fatal("terminated call link registered")
	}
	if _, ok := client.CallRegistry().GenerationOf("LINK-CALL"); ok {
		t.Fatal("terminated call link retained")
	}
}

func TestPaddingAndCallKeyDecoding(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	message := EncodeCallKeyMessage(key)
	padded := append(append([]byte(nil), message...), 3, 3, 3)
	unpadded, err := UnpadMessage(padded, 2)
	if err != nil || !bytes.Equal(unpadded, message) {
		t.Fatalf("unpad = %x, %v", unpadded, err)
	}
	if same, _ := UnpadMessage(padded, 3); !bytes.Equal(same, padded) {
		t.Fatal("version 3 must not unpad")
	}
	if _, err := UnpadMessage(nil, 2); !errors.Is(err, ErrPaddingEmpty) {
		t.Fatalf("empty = %v", err)
	}
	var lengthErr *PaddingLengthError
	if _, err := UnpadMessage([]byte{1, 0}, 2); !errors.As(err, &lengthErr) || lengthErr.Length != 0 {
		t.Fatalf("zero = %v", err)
	}
	if _, err := UnpadMessage([]byte{1, 9}, 2); !errors.As(err, &lengthErr) || lengthErr.Length != 9 {
		t.Fatalf("long = %v", err)
	}
	if _, err := UnpadMessage([]byte{1, 2, 3, 3}, 2); !errors.Is(err, ErrPaddingInvalidBytes) {
		t.Fatalf("bytes = %v", err)
	}
	decoded, found, err := DecodeCallKeyMessage(unpadded)
	if err != nil || !found || !bytes.Equal(decoded, key) {
		t.Fatalf("decode = %x, %v, %v", decoded, found, err)
	}
	if err := ValidateGroupEpochKey(decoded); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if err := ValidateGroupEpochKey(decoded[:31]); err == nil {
		t.Fatal("short key accepted")
	}
	if _, found, err := DecodeCallKeyMessage([]byte{0x08, 0x01}); err != nil || found {
		t.Fatalf("no call = %v, %v", found, err)
	}
	for _, malformed := range [][]byte{{0x52, 0x05, 0x0a}, {0x52}, {0x50, 0x01}, {0x0f}, bytes.Repeat([]byte{0xff}, 11)} {
		if _, _, err := DecodeCallKeyMessage(malformed); err == nil {
			t.Fatalf("%x decoded", malformed)
		}
	}
}

func TestDecryptGroupEpochRejectsUnsupportedEnvelopes(t *testing.T) {
	client, _, _ := newTestClient()
	_, err := client.decryptGroupEpoch(context.Background(), &signaling.GroupCallEncRekey{CallID: "X", EncryptionType: "bogus"}, testCaller())
	var decryptErr *GroupEpochDecryptError
	if !errors.As(err, &decryptErr) || decryptErr.Kind != GroupEpochUnsupportedEnvelopeType {
		t.Fatalf("err = %v", err)
	}
}

func TestHandleCallStanzaDispatchesAnIncomingOfferOnce(t *testing.T) {
	client, host, events := newTestClient()
	node := ingressStanza("offer", lidJID(peerTestJID().User, 2), peerTestJID(), nil)
	if client.HandleCallStanza(context.Background(), node) {
		t.Fatal("offer cancelled the generic ack")
	}
	if len(*events) != 1 {
		t.Fatalf("events = %d", len(*events))
	}
	if _, ok := (*events)[0].(*signaling.IncomingCall); !ok {
		t.Fatalf("event = %T", (*events)[0])
	}
	if !client.CallRegistry().IsRinging("DIRECT-INGRESS") {
		t.Fatal("offer not ringing")
	}
	sent := host.sentNodes()
	if len(sent) != 1 || sent[0].Tag != "receipt" {
		t.Fatalf("sent = %v", sent)
	}
	if client.PendingCallOffers().Len() != 0 {
		t.Fatal("pending offer leaked")
	}
}

func TestHandleCallStanzaOfflineOfferBecomesAMissedCall(t *testing.T) {
	client, host, events := newTestClient()
	node := ingressStanza("offer", lidJID(peerTestJID().User, 2), peerTestJID(), nil)
	node.Attrs["offline"] = "1"
	client.HandleCallStanza(context.Background(), node)
	if len(*events) != 1 {
		t.Fatalf("events = %d", len(*events))
	}
	if _, ok := (*events)[0].(*signaling.MissedCall); !ok {
		t.Fatalf("event = %T", (*events)[0])
	}
	if client.CallRegistry().IsRinging("DIRECT-INGRESS") || len(host.sentNodes()) != 0 {
		t.Fatal("offline offer rang or sent")
	}
}

func TestHandleCallStanzaTerminateOfRingingOfferIsAMissedCall(t *testing.T) {
	client, _, events := newTestClient()
	sender := lidJID(peerTestJID().User, 2)
	client.HandleCallStanza(context.Background(), ingressStanza("offer", sender, peerTestJID(), nil))
	client.HandleCallStanza(context.Background(), ingressStanza("terminate", sender, peerTestJID(), nil))
	missed := 0
	for _, evt := range *events {
		if _, ok := evt.(*signaling.MissedCall); ok {
			missed++
		}
	}
	if missed != 1 {
		t.Fatalf("missed = %d (%v)", missed, *events)
	}
	if client.CallRegistry().IsRinging("DIRECT-INGRESS") {
		t.Fatal("terminated offer still rings")
	}
}
