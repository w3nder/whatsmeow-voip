package voip

import (
	"context"
	"errors"
	"fmt"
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

type testGate struct {
	entered chan struct{}
	release chan struct{}
}

func newTestGate() *testGate {
	return &testGate{entered: make(chan struct{}, 1), release: make(chan struct{}, 1)}
}

type learnedIdentity struct {
	lid, pn             types.JID
	offline, hasUsrname bool
}

type fakeHost struct {
	nativeTestHost
	state       *DirectCallState
	connected   atomic.Bool
	mu          sync.Mutex
	sent        []waBinary.Node
	aliases     map[types.JID]types.JID
	learned     []learnedIdentity
	receiptGate *testGate
	aliasGate   *testGate
	learnGate   *testGate
	acks        map[string]chan *waBinary.Node
	sendErr     error
	lidToPN     map[string]string
	noOwnLID    atomic.Bool
	attempts    atomic.Int64
	failFrom    atomic.Int64
	blocking    *blockingTransport
	attemptGate *sendAttemptGate
	nextID      atomic.Uint64
	tokenless   atomic.Bool
}

type sendAttemptGate struct {
	attempt int64
	fail    bool
	entered chan struct{}
	release chan struct{}
}

func newSendAttemptGate(attempt int64, fail bool) *sendAttemptGate {
	return &sendAttemptGate{attempt: attempt, fail: fail, entered: make(chan struct{}, 1), release: make(chan struct{}, 1)}
}

func (g *sendAttemptGate) awaitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-g.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the gated send attempt never started")
	}
}

type blockingTransport struct {
	started chan struct{}
	release chan struct{}
	gated   *atomic.Bool
}

func newBlockingTransport() *blockingTransport {
	return &blockingTransport{started: make(chan struct{}, 1), release: make(chan struct{}, 1)}
}

func (b *blockingTransport) waitStarted(t *testing.T, done <-chan bool) {
	t.Helper()
	select {
	case <-b.started:
	case <-done:
		t.Fatal("handler completed before the blocked send")
	case <-time.After(5 * time.Second):
		t.Fatal("send never started")
	}
}

func (b *blockingTransport) releaseOne() {
	b.release <- struct{}{}
}

var errUnexpectedHostCall = errors.New("unexpected host call")

func newFakeHost() *fakeHost {
	h := &fakeHost{
		state:   NewDirectCallState(engine.NewCallRegistry()),
		aliases: make(map[types.JID]types.JID),
		acks:    make(map[string]chan *waBinary.Node),
		lidToPN: make(map[string]string),
	}
	h.connected.Store(true)
	return h
}

func (h *fakeHost) addLIDPNMapping(lid, pn string) {
	h.mu.Lock()
	h.lidToPN[lid] = pn
	h.mu.Unlock()
}

func (h *fakeHost) failSendsFrom(attempt int64) {
	h.failFrom.Store(attempt + 1)
}

func (h *fakeHost) sendAttempts() int64 {
	return h.attempts.Load()
}

func (h *fakeHost) transport(ctx context.Context) error {
	attempt := h.attempts.Add(1) - 1
	if limit := h.failFrom.Load(); limit > 0 && attempt >= limit-1 {
		return errors.New("injected transport send failure")
	}
	if g := h.attemptGate; g != nil && attempt == g.attempt {
		g.entered <- struct{}{}
		select {
		case <-g.release:
		case <-ctx.Done():
			return ctx.Err()
		}
		if g.fail {
			return errors.New("injected gated send failure")
		}
	}
	if b := h.blocking; b != nil && (b.gated == nil || b.gated.Swap(false)) {
		select {
		case b.started <- struct{}{}:
		default:
		}
		select {
		case <-b.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (h *fakeHost) SendAck(ctx context.Context, node *waBinary.Node) error {
	if err := h.transport(ctx); err != nil {
		return err
	}
	return h.nativeTestHost.SendAck(ctx, node)
}

func (h *fakeHost) CallState() *DirectCallState { return h.state }
func (h *fakeHost) OwnLID() (types.JID, bool) {
	if h.noOwnLID.Load() {
		return types.JID{}, false
	}
	return ownTestJID(), true
}
func (h *fakeHost) OwnPN() (types.JID, bool) {
	pn := types.NewJID("15550000001", types.DefaultUserServer)
	pn.Device = 1
	return pn, true
}
func (h *fakeHost) IsConnected() bool { return h.connected.Load() }
func (h *fakeHost) GenerateRequestID() string {
	return fmt.Sprintf("INGRESS-OUT-%d", h.nextID.Add(1))
}

func (h *fakeHost) LearnIdentity(ctx context.Context, lid, pn types.JID, offline, hasUsername bool) error {
	h.mu.Lock()
	gate := h.learnGate
	h.learnGate = nil
	h.mu.Unlock()
	if gate != nil {
		gate.entered <- struct{}{}
		select {
		case <-gate.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	h.mu.Lock()
	h.learned = append(h.learned, learnedIdentity{lid, pn, offline, hasUsername})
	h.mu.Unlock()
	return nil
}

func (h *fakeHost) NamespaceAlias(_ context.Context, jid types.JID) (types.JID, bool) {
	h.mu.Lock()
	gate := h.aliasGate
	h.aliasGate = nil
	h.mu.Unlock()
	if gate != nil {
		gate.entered <- struct{}{}
		<-gate.release
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if alias, ok := h.aliases[jid]; ok {
		return alias, true
	}
	switch jid.Server {
	case types.HiddenUserServer:
		if pn, ok := h.lidToPN[jid.User]; ok {
			return types.JID{User: pn, Server: types.DefaultUserServer, Device: jid.Device}, true
		}
	case types.DefaultUserServer:
		for lid, pn := range h.lidToPN {
			if pn == jid.User {
				return types.JID{User: lid, Server: types.HiddenUserServer, Device: jid.Device}, true
			}
		}
	}
	return types.JID{}, false
}

func (h *fakeHost) ResolvePeer(context.Context, types.JID) (types.JID, error) {
	return types.JID{}, errUnexpectedHostCall
}

func (h *fakeHost) PrepareKeys(context.Context, types.JID, []byte) (DirectCallKeys, error) {
	return DirectCallKeys{}, errUnexpectedHostCall
}

func (h *fakeHost) Decrypt(context.Context, types.JID, EncType, []byte) ([]byte, error) {
	return nil, errUnexpectedHostCall
}

func (h *fakeHost) ReadToken(context.Context, types.JID) ([]byte, error) {
	if h.tokenless.Load() {
		return nil, nil
	}
	return nil, errUnexpectedHostCall
}

func (h *fakeHost) IssueToken(context.Context, types.JID) {}

func (h *fakeHost) SendNode(ctx context.Context, node waBinary.Node) error {
	if err := h.transport(ctx); err != nil {
		return err
	}
	h.mu.Lock()
	if h.sendErr != nil {
		h.mu.Unlock()
		return h.sendErr
	}
	h.sent = append(h.sent, node)
	gate := h.receiptGate
	h.receiptGate = nil
	h.mu.Unlock()
	if gate != nil {
		gate.entered <- struct{}{}
		select {
		case <-gate.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (h *fakeHost) WatchAck(id string) (*CallAck, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.acks[id]; ok {
		return nil, ResponseError("duplicate call request id")
	}
	ch := make(chan *waBinary.Node, 1)
	h.acks[id] = ch
	return NewCallAck(func(ctx context.Context) (*waBinary.Node, error) {
		select {
		case node := <-ch:
			return node, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}, func() {
		h.mu.Lock()
		delete(h.acks, id)
		h.mu.Unlock()
	}), nil
}

func (h *fakeHost) deliverAck(id string, node *waBinary.Node) bool {
	h.mu.Lock()
	ch, ok := h.acks[id]
	h.mu.Unlock()
	if ok {
		ch <- node
	}
	return ok
}

func (h *fakeHost) sentNodes() []waBinary.Node {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]waBinary.Node(nil), h.sent...)
}

func (h *fakeHost) learnedIdentities() []learnedIdentity {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]learnedIdentity(nil), h.learned...)
}

func (h *fakeHost) registry() *engine.CallRegistry {
	return h.state.Registry()
}

func lidJID(user string, device uint16) types.JID {
	jid := types.NewJID(user, types.HiddenUserServer)
	jid.Device = device
	return jid
}

func pnJID(user string, device uint16) types.JID {
	jid := types.NewJID(user, types.DefaultUserServer)
	jid.Device = device
	return jid
}

func ownTestJID() types.JID  { return lidJID("100000000000001", 1) }
func peerTestJID() types.JID { return lidJID("100000000000002", 0) }

func ingressStanza(tag string, from, creator types.JID, extra map[string]any) *waBinary.Node {
	attrs := waBinary.Attrs{"call-id": "DIRECT-INGRESS", "call-creator": creator}
	for key, value := range extra {
		attrs[key] = value
	}
	return &waBinary.Node{
		Tag:     "call",
		Attrs:   waBinary.Attrs{"id": "DIRECT-IN", "from": from, "t": "1766847151"},
		Content: []waBinary.Node{{Tag: tag, Attrs: attrs}},
	}
}

func registerIngress(h *fakeHost) uint64 {
	return h.registry().Insert(signaling.NewOutgoingCallSession("DIRECT-INGRESS", peerTestJID(), ownTestJID()))
}

func callServiceTestJID(id string) types.JID {
	return types.JID{User: id, Server: signaling.CallServer}
}

func mustIngest(t *testing.T, h *fakeHost, node *waBinary.Node) *signaling.IncomingCall {
	t.Helper()
	call, err := IngestDirectCall(context.Background(), h, node)
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	return call
}

func TestUnknownNamespacePreacceptCachesOnlyWithATrustedCreator(t *testing.T) {
	for _, tc := range []struct{ validCreator, oppositeNamespace bool }{{false, true}, {true, true}, {true, false}} {
		h := newFakeHost()
		registerIngress(h)
		phone := lidJID("100000000000099", 4)
		if tc.oppositeNamespace {
			phone = pnJID("15550000002", 4)
		}
		creator := peerTestJID()
		if tc.validCreator {
			creator = ownTestJID()
		}
		capability := signaling.CapabilityStandardOpusOffer
		node := &waBinary.Node{
			Tag:   "call",
			Attrs: waBinary.Attrs{"id": "PENDING-CAPABILITY", "from": phone, "t": "1766847151"},
			Content: []waBinary.Node{{
				Tag:   "preaccept",
				Attrs: waBinary.Attrs{"call-id": "DIRECT-INGRESS", "call-creator": creator},
				Content: []waBinary.Node{{
					Tag:     "capability",
					Attrs:   waBinary.Attrs{"ver": "1"},
					Content: capability[:],
				}},
			}},
		}
		if call := mustIngest(t, h, node); call != nil {
			t.Fatalf("%+v: unexpected event", tc)
		}
		want := signaling.CapabilityUnknown
		if tc.validCreator && tc.oppositeNamespace {
			want = signaling.CapabilityClear
		}
		if got := h.state.Registry().ResolvePeerCapability("DIRECT-INGRESS", phone, signaling.CapabilityUnknown); got != want {
			t.Fatalf("%+v: capability = %v, want %v", tc, got, want)
		}
		if len(h.sentNodes()) != 0 {
			t.Fatalf("%+v: unexpected sends", tc)
		}
	}
}

func TestServiceAuthorityIsLimitedToMatchingUnroutedTermination(t *testing.T) {
	stranger := lidJID("100000000000099", 0)
	for _, tc := range []struct {
		tag         string
		serviceID   string
		creator     types.JID
		participant *types.JID
		accepted    bool
	}{
		{"terminate", "DIRECT-INGRESS", ownTestJID(), nil, true},
		{"terminate", "FOREIGN", ownTestJID(), nil, false},
		{"terminate", "DIRECT-INGRESS", peerTestJID(), nil, false},
		{"terminate", "DIRECT-INGRESS", ownTestJID(), &stranger, false},
		{"reject", "DIRECT-INGRESS", ownTestJID(), nil, false},
		{"preaccept", "DIRECT-INGRESS", ownTestJID(), nil, false},
	} {
		h := newFakeHost()
		generation := registerIngress(h)
		node := ingressStanza(tc.tag, callServiceTestJID(tc.serviceID), tc.creator, nil)
		if tc.participant != nil {
			node.Attrs["participant"] = *tc.participant
		}
		call := mustIngest(t, h, node)
		if (call != nil) != tc.accepted {
			t.Fatalf("%s/%s: accepted = %v", tc.tag, tc.serviceID, call != nil)
		}
		if h.registry().IsCurrent("DIRECT-INGRESS", generation) == tc.accepted {
			t.Fatalf("%s/%s: registry state mismatch", tc.tag, tc.serviceID)
		}
		if len(h.sentNodes()) != 0 {
			t.Fatalf("%s/%s: unexpected sends", tc.tag, tc.serviceID)
		}
	}
}

func TestForgedTerminalAndPreacceptStanzasCannotPublishOrMutate(t *testing.T) {
	for _, tag := range []string{"reject", "terminate", "preaccept"} {
		for _, forgedCreator := range []bool{false, true} {
			h := newFakeHost()
			generation := registerIngress(h)
			stranger := lidJID("100000000000099", 0)
			from, creator := stranger, ownTestJID()
			if forgedCreator {
				from, creator = lidJID("100000000000002", 2), stranger
			}
			if call := mustIngest(t, h, ingressStanza(tag, from, creator, nil)); call != nil {
				t.Fatalf("%s/%v: forged stanza published", tag, forgedCreator)
			}
			if !h.registry().IsCurrent("DIRECT-INGRESS", generation) {
				t.Fatalf("%s/%v: forged stanza mutated the call", tag, forgedCreator)
			}
			if len(h.sentNodes()) != 0 {
				t.Fatalf("%s/%v: unexpected sends", tag, forgedCreator)
			}
		}
	}
}

func TestCodecMismatchTerminationTargetsTheServiceEnvelopeParticipant(t *testing.T) {
	h := newFakeHost()
	session := signaling.NewOutgoingCallSession("DIRECT-INGRESS", peerTestJID(), ownTestJID())
	format := media.AudioFormatOpus16kHz60ms
	session.AudioFormat = &format
	h.registry().Insert(session)
	participant := lidJID("100000000000002", 2)
	node := &waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"id": "ROUTED-MISMATCH", "from": callServiceTestJID("DIRECT-INGRESS"), "participant": participant, "t": "1766847151"},
		Content: []waBinary.Node{{
			Tag:   "preaccept",
			Attrs: waBinary.Attrs{"call-id": "DIRECT-INGRESS", "call-creator": ownTestJID()},
			Content: []waBinary.Node{{
				Tag:   "audio",
				Attrs: waBinary.Attrs{"enc": "opus", "rate": "48000"},
			}},
		}},
	}
	if call := mustIngest(t, h, node); call != nil {
		t.Fatal("mismatched preaccept published")
	}
	found := false
	for _, sent := range h.sentNodes() {
		if _, ok := sent.GetOptionalChildByTag("terminate"); !ok {
			continue
		}
		if to, ok := sent.Attrs["to"].(types.JID); ok && to == participant {
			found = true
		}
	}
	if !found {
		t.Fatal("termination did not target the envelope participant")
	}
}

func TestRejectsAcceptTrustedPeerAliasesAndOurLinkedSiblings(t *testing.T) {
	for _, sibling := range []bool{false, true} {
		h := newFakeHost()
		registerIngress(h)
		phone := pnJID("15550000002", 2)
		expected := lidJID(peerTestJID().User, 2)
		if sibling {
			phone = pnJID("15550000001", 2)
			expected = lidJID(ownTestJID().User, 2)
		}
		h.aliases[phone] = expected
		call := mustIngest(t, h, ingressStanza("reject", phone, ownTestJID(), map[string]any{"reason": "decline"}))
		if call == nil {
			t.Fatalf("sibling=%v: reject not published", sibling)
		}
		if _, ok := h.registry().Snapshot("DIRECT-INGRESS"); ok {
			t.Fatalf("sibling=%v: call retained", sibling)
		}
	}
}

func TestOfferSendsOneDistinctReceiptAndLeavesGenericAckWithHost(t *testing.T) {
	h := newFakeHost()
	call := mustIngest(t, h, ingressStanza("offer", lidJID(peerTestJID().User, 2), peerTestJID(), nil))
	if call == nil {
		t.Fatal("offer not published")
	}
	if _, ok := call.Action.(signaling.OfferAction); !ok {
		t.Fatalf("action = %T", call.Action)
	}
	if !h.registry().IsRinging("DIRECT-INGRESS") {
		t.Fatal("offer not ringing")
	}
	sent := h.sentNodes()
	if len(sent) != 1 || sent[0].Tag != "receipt" {
		t.Fatalf("sent = %v", sent)
	}
	if id, _ := sent[0].Attrs["id"].(string); id != "DIRECT-IN" {
		t.Fatalf("receipt id = %q", id)
	}
	if _, ok := sent[0].GetOptionalChildByTag("offer"); !ok {
		t.Fatal("receipt has no offer child")
	}
}

func TestOfflineOfferNeverRingsOrSendsAReceipt(t *testing.T) {
	h := newFakeHost()
	node := &waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"id": "OFFLINE", "from": peerTestJID(), "offline": "1", "t": "1766847151"},
		Content: []waBinary.Node{{
			Tag:   "offer",
			Attrs: waBinary.Attrs{"call-id": "DIRECT-INGRESS", "call-creator": peerTestJID()},
		}},
	}
	if call := mustIngest(t, h, node); call != nil {
		t.Fatal("offline offer published")
	}
	if h.registry().IsRinging("DIRECT-INGRESS") {
		t.Fatal("offline offer rings")
	}
	if len(h.sentNodes()) != 0 {
		t.Fatal("offline offer sent a receipt")
	}
}

type ingestResult struct {
	call *signaling.IncomingCall
	err  error
}

func ingestAsync(h *fakeHost, node *waBinary.Node) chan ingestResult {
	out := make(chan ingestResult, 1)
	go func() {
		call, err := IngestDirectCall(context.Background(), h, node)
		out <- ingestResult{call, err}
	}()
	return out
}

func TestTerminationDuringReceiptSendSuppressesTheLateOfferEvent(t *testing.T) {
	h := newFakeHost()
	gate := newTestGate()
	h.receiptGate = gate
	offer := ingestAsync(h, ingressStanza("offer", lidJID(peerTestJID().User, 2), peerTestJID(), nil))
	<-gate.entered
	if call := mustIngest(t, h, ingressStanza("terminate", lidJID(peerTestJID().User, 2), peerTestJID(), nil)); call == nil {
		t.Fatal("terminate not published")
	}
	gate.release <- struct{}{}
	result := <-offer
	if result.err != nil || result.call != nil {
		t.Fatalf("late offer = %+v", result)
	}
	if h.registry().IsRinging("DIRECT-INGRESS") {
		t.Fatal("terminated offer still rings")
	}
}

func TestASameIDRedeliverySupersedesASuspendedOfferWithoutStealingItsMarker(t *testing.T) {
	h := newFakeHost()
	gate := newTestGate()
	h.receiptGate = gate
	first := ingestAsync(h, ingressStanza("offer", lidJID(peerTestJID().User, 2), peerTestJID(), nil))
	<-gate.entered
	accepted := mustIngest(t, h, ingressStanza("offer", lidJID(peerTestJID().User, 3), peerTestJID(), nil))
	if accepted == nil || accepted.From.Device != 3 {
		t.Fatalf("newer offer = %+v", accepted)
	}
	gate.release <- struct{}{}
	result := <-first
	if result.err != nil || result.call != nil {
		t.Fatalf("stale offer = %+v", result)
	}
	if !h.registry().IsRinging("DIRECT-INGRESS") {
		t.Fatal("newer offer lost its ringing marker")
	}
}

func TestFullOfferAdmissionNeverSendsAReceiptOrPublishesAnOffer(t *testing.T) {
	h := newFakeHost()
	for index := 0; index < 256; index++ {
		if !h.registry().TryMarkIncomingRinging(fmt.Sprintf("RING-%d", index)) {
			t.Fatalf("mark %d failed", index)
		}
	}
	if call := mustIngest(t, h, ingressStanza("offer", lidJID(peerTestJID().User, 2), peerTestJID(), nil)); call != nil {
		t.Fatal("overflow offer published")
	}
	if h.registry().IsRinging("DIRECT-INGRESS") {
		t.Fatal("overflow offer rings")
	}
	if len(h.sentNodes()) != 0 || len(h.learnedIdentities()) != 0 {
		t.Fatal("overflow offer had side effects")
	}
}

func TestIdentityCandidateComesFromOfferSenderAndNeverAnAccept(t *testing.T) {
	h := newFakeHost()
	phone := pnJID("15550000002", 7)
	sender := lidJID(peerTestJID().User, 2)
	creator := lidJID("100000000000003", 0)
	mustIngest(t, h, ingressStanza("offer", sender, creator, map[string]any{"caller_pn": phone, "username": "synthetic-name"}))
	learned := h.learnedIdentities()
	if len(learned) != 1 || learned[0] != (learnedIdentity{sender, phone, false, true}) {
		t.Fatalf("learned = %+v", learned)
	}
	accepted := ingressStanza("accept", lidJID(peerTestJID().User, 2), ownTestJID(), map[string]any{"caller_pn": "15550000003@s.whatsapp.net"})
	if _, err := IngestDirectCall(context.Background(), h, accepted); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if len(h.learnedIdentities()) != 1 {
		t.Fatal("accept learned an identity")
	}
}

func TestDisconnectDuringReceiptWaitDoesNotPublishOrRetainAnOffer(t *testing.T) {
	h := newFakeHost()
	gate := newTestGate()
	h.receiptGate = gate
	offer := ingestAsync(h, ingressStanza("offer", lidJID(peerTestJID().User, 2), peerTestJID(), nil))
	<-gate.entered
	h.connected.Store(false)
	gate.release <- struct{}{}
	result := <-offer
	if result.err != nil || result.call != nil {
		t.Fatalf("disconnected offer = %+v", result)
	}
	if h.registry().IsRinging("DIRECT-INGRESS") {
		t.Fatal("offer retained after disconnect")
	}
	if _, err := IngestDirectCall(context.Background(), h, ingressStanza("offer", peerTestJID(), peerTestJID(), nil)); !errors.Is(err, ErrCallConnect) {
		t.Fatalf("err = %v", err)
	}
	if len(h.sentNodes()) != 1 {
		t.Fatalf("sent = %d", len(h.sentNodes()))
	}
}

func TestTypedVideoAndGroupOffersAreRejectedWithoutAckOrStateMutation(t *testing.T) {
	h := newFakeHost()
	generation := registerIngress(h)
	video := ingressStanza("video", lidJID(peerTestJID().User, 2), ownTestJID(), map[string]any{"state": "11", "dec": "H264"})
	group := ingressStanza("offer", peerTestJID(), peerTestJID(), map[string]any{"group-jid": types.NewJID("100000000000001-100000000000002", types.GroupServer)})
	for _, unsupported := range []*waBinary.Node{video, group} {
		if _, err := IngestDirectCall(context.Background(), h, unsupported); !errors.Is(err, ErrCallMedia) {
			t.Fatalf("err = %v", err)
		}
	}
	if !h.registry().IsCurrent("DIRECT-INGRESS", generation) {
		t.Fatal("unsupported stanza mutated the call")
	}
	if len(h.sentNodes()) != 0 {
		t.Fatal("unsupported stanza sent a node")
	}
}

func TestAForeignAcceptCannotChooseTheAnsweringDevice(t *testing.T) {
	h := newFakeHost()
	generation := registerIngress(h)
	if call := mustIngest(t, h, ingressStanza("accept", lidJID("100000000000003", 7), ownTestJID(), nil)); call != nil {
		t.Fatal("foreign accept published")
	}
	session, ok := h.registry().SnapshotIfCurrent("DIRECT-INGRESS", generation)
	if !ok {
		t.Fatal("call replaced")
	}
	if session.AnsweringDevice != nil {
		t.Fatal("foreign accept chose the answering device")
	}
	if len(h.sentNodes()) != 0 {
		t.Fatal("foreign accept sent a node")
	}
}

func TestTrustedNamespaceLookupPreservesTheDeviceAndRechecksGeneration(t *testing.T) {
	h := newFakeHost()
	registerIngress(h)
	phone := pnJID("15550000002", 7)
	h.aliases[phone] = lidJID(peerTestJID().User, 7)
	gate := newTestGate()
	h.aliasGate = gate
	accepting := ingestAsync(h, ingressStanza("accept", phone, ownTestJID(), nil))
	<-gate.entered
	replacement := registerIngress(h)
	gate.release <- struct{}{}
	result := <-accepting
	if result.err != nil || result.call != nil {
		t.Fatalf("stale answer = %+v", result)
	}
	current, ok := h.registry().SnapshotIfCurrent("DIRECT-INGRESS", replacement)
	if !ok {
		t.Fatal("replacement missing")
	}
	if current.AnsweringDevice != nil {
		t.Fatal("stale answer chose the replacement device")
	}
	if len(h.sentNodes()) != 0 {
		t.Fatal("stale answer sent a node")
	}
}

func TestNamespaceLookupFromAPreviousConnectionCannotPublishAPreaccept(t *testing.T) {
	h := newFakeHost()
	registerIngress(h)
	phone := pnJID("15550000002", 2)
	h.aliases[phone] = lidJID(peerTestJID().User, 2)
	gate := newTestGate()
	h.aliasGate = gate
	previous := ingestAsync(h, ingressStanza("preaccept", phone, ownTestJID(), nil))
	<-gate.entered
	Disconnect(h)
	replacement := registerIngress(h)
	gate.release <- struct{}{}
	result := <-previous
	if result.err != nil || result.call != nil {
		t.Fatalf("previous connection = %+v", result)
	}
	if !h.registry().IsCurrent("DIRECT-INGRESS", replacement) {
		t.Fatal("replacement retired")
	}
	if len(h.sentNodes()) != 0 {
		t.Fatal("previous connection sent a node")
	}
}

func TestSiblingDismissStopsBeforeASecondWriteAfterReconnect(t *testing.T) {
	h := newFakeHost()
	outgoing := signaling.NewOutgoingCallSession("DIRECT-INGRESS", peerTestJID(), ownTestJID())
	outgoing.RingDevices = []types.JID{peerTestJID(), lidJID(peerTestJID().User, 2), lidJID(peerTestJID().User, 3)}
	h.registry().Insert(outgoing)
	gate := newTestGate()
	h.receiptGate = gate
	previous := ingestAsync(h, ingressStanza("reject", peerTestJID(), ownTestJID(), nil))
	<-gate.entered
	Disconnect(h)
	replacement := registerIngress(h)
	gate.release <- struct{}{}
	result := <-previous
	if result.err != nil || result.call != nil {
		t.Fatalf("previous connection = %+v", result)
	}
	if len(h.sentNodes()) != 1 {
		t.Fatalf("sent = %d", len(h.sentNodes()))
	}
	if !h.registry().IsCurrent("DIRECT-INGRESS", replacement) {
		t.Fatal("replacement retired")
	}
}

func TestDeviceBusyKeepsTheCallButDeclineRetiresIt(t *testing.T) {
	h := newFakeHost()
	generation := registerIngress(h)
	if _, err := IngestDirectCall(context.Background(), h, ingressStanza("reject", lidJID(peerTestJID().User, 2), ownTestJID(), map[string]any{"reason": "busy"})); err != nil {
		t.Fatalf("busy: %v", err)
	}
	if !h.registry().IsCurrent("DIRECT-INGRESS", generation) {
		t.Fatal("device busy retired the call")
	}
	if _, err := IngestDirectCall(context.Background(), h, ingressStanza("reject", lidJID(peerTestJID().User, 2), ownTestJID(), nil)); err != nil {
		t.Fatalf("decline: %v", err)
	}
	if _, ok := h.registry().GenerationOf("DIRECT-INGRESS"); ok {
		t.Fatal("decline kept the call")
	}
}

func TestCancellingAPendingOfferReleasesOnlyItsOwnRingingMarker(t *testing.T) {
	h := newFakeHost()
	gate := newTestGate()
	h.receiptGate = gate
	node := ingressStanza("offer", lidJID(peerTestJID().User, 2), peerTestJID(), nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *signaling.IncomingCall, 1)
	go func() {
		call, _ := IngestDirectCall(ctx, h, node)
		done <- call
	}()
	<-gate.entered
	if !h.registry().IsRinging("DIRECT-INGRESS") {
		t.Fatal("the offer rings while its receipt is in flight")
	}
	cancel()
	if call := <-done; call != nil {
		t.Fatal("a cancelled ingress must not publish an offer")
	}
	if h.registry().IsRinging("DIRECT-INGRESS") {
		t.Fatal("cancellation must release the offer's own ringing marker")
	}
}
