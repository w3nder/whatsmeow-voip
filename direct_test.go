package voip

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func directOwn() types.JID {
	return lidJID("111111111111111", 1)
}

func directPeer() types.JID {
	return types.NewJID("222222222222222", types.HiddenUserServer)
}

func directPeerDevice(device uint16) types.JID {
	jid := directPeer()
	jid.Device = device
	return jid
}

type directBackend struct {
	*engine.FakeMediaBackend
	mu       sync.Mutex
	opened   []engine.MediaSessionSpec
	failOpen atomic.Bool
	signal   chan struct{}
}

func (b *directBackend) Open(_ context.Context, spec engine.MediaSessionSpec, octx engine.MediaOpenContext) error {
	if b.failOpen.Load() {
		return engine.NewMediaSetupError(engine.MediaSetupBackend, "synthetic media setup failure")
	}
	b.mu.Lock()
	b.opened = append(b.opened, spec)
	b.mu.Unlock()
	select {
	case b.signal <- struct{}{}:
	default:
	}
	if octx.OnMediaConnected != nil {
		octx.OnMediaConnected()
	}
	return nil
}

func (b *directBackend) openedSpecs() []engine.MediaSessionSpec {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]engine.MediaSessionSpec(nil), b.opened...)
}

type directAckEntry struct {
	generation uint64
	ch         chan *waBinary.Node
}

type decryption struct {
	peer       types.JID
	encType    EncType
	ciphertext []byte
}

type directHost struct {
	nativeTestHost
	state                 *DirectCallState
	backend               *directBackend
	mu                    sync.Mutex
	sent                  []waBinary.Node
	plaintexts            [][]byte
	decryptions           []decryption
	next                  atomic.Uint64
	ownIdentity           *types.JID
	resolvedPeer          types.JID
	resolutions           atomic.Uint64
	connected             atomic.Bool
	failKeys              atomic.Bool
	failToken             atomic.Bool
	failDecrypt           atomic.Bool
	failSend              atomic.Bool
	gateOffer             atomic.Bool
	disconnectDuringKeys  atomic.Bool
	disconnectDuringToken atomic.Bool
	disconnectDuringWatch atomic.Bool
	ackMu                 sync.Mutex
	ack                   map[string]directAckEntry
	ackViolation          atomic.Bool
	released              chan string
	sendCount             atomic.Int64
	failAfter             atomic.Int64
}

func newDirectHost() *directHost {
	backend := &directBackend{FakeMediaBackend: engine.NewFakeMediaBackend(), signal: make(chan struct{}, 16)}
	registry := engine.NewCallRegistry()
	if !registry.InstallBackend(backend) {
		panic("backend install")
	}
	own := directOwn()
	h := &directHost{
		state:        NewDirectCallState(registry),
		backend:      backend,
		ownIdentity:  &own,
		resolvedPeer: directPeer(),
		ack:          make(map[string]directAckEntry),
		released:     make(chan string, 64),
	}
	h.connected.Store(true)
	h.failAfter.Store(-1)
	return h
}

func (h *directHost) assertEmpty(t *testing.T) {
	t.Helper()
	if entries := h.state.Registry().MemoryStats().Entries; entries != 0 {
		t.Fatalf("registry entries = %d", entries)
	}
	if n := h.state.PendingOutgoingLen(); n != 0 {
		t.Fatalf("pending outgoing = %d", n)
	}
	h.ackMu.Lock()
	n := len(h.ack)
	h.ackMu.Unlock()
	if n != 0 {
		t.Fatalf("ack observers = %d", n)
	}
	if h.ackViolation.Load() {
		t.Fatal("an offer was written before its ACK observation")
	}
}

func (h *directHost) forgetAck(id string) {
	h.ackMu.Lock()
	delete(h.ack, id)
	h.ackMu.Unlock()
}

func (h *directHost) hasAck(id string) bool {
	h.ackMu.Lock()
	defer h.ackMu.Unlock()
	_, ok := h.ack[id]
	return ok
}

func (h *directHost) sentNodes() []waBinary.Node {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]waBinary.Node(nil), h.sent...)
}

func (h *directHost) plaintextList() [][]byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([][]byte(nil), h.plaintexts...)
}

func (h *directHost) decryptionList() []decryption {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]decryption(nil), h.decryptions...)
}

func (h *directHost) reconnect() {
	h.connected.Store(false)
	Disconnect(h)
	h.connected.Store(true)
}

func (h *directHost) CallState() *DirectCallState { return h.state }

func (h *directHost) OwnLID() (types.JID, bool) {
	if h.ownIdentity == nil {
		return types.JID{}, false
	}
	return *h.ownIdentity, true
}

func (h *directHost) OwnPN() (types.JID, bool) {
	return pnJID("15550001111", 1), true
}

func (h *directHost) NamespaceAlias(context.Context, types.JID) (types.JID, bool) {
	return types.JID{}, false
}

func (h *directHost) LearnIdentity(context.Context, types.JID, types.JID, bool, bool) error {
	return nil
}

func (h *directHost) IsConnected() bool { return h.connected.Load() }

func (h *directHost) GenerateRequestID() string {
	return fmt.Sprintf("DIRECT-%d", h.next.Add(1)-1)
}

func (h *directHost) ResolvePeer(context.Context, types.JID) (types.JID, error) {
	h.resolutions.Add(1)
	return h.resolvedPeer, nil
}

func (h *directHost) PrepareKeys(_ context.Context, _ types.JID, plaintext []byte) (DirectCallKeys, error) {
	if h.failKeys.Load() {
		return DirectCallKeys{}, SetupError("synthetic key commit failure")
	}
	if h.disconnectDuringKeys.Load() {
		h.reconnect()
	}
	h.mu.Lock()
	h.plaintexts = append(h.plaintexts, append([]byte(nil), plaintext...))
	h.mu.Unlock()
	return DirectCallKeys{
		DeviceKeys:  []signaling.OfferDeviceKey{{DeviceJID: directPeerDevice(2), Ciphertext: []byte{0x21, 0x22}, EncType: "msg"}},
		RingDevices: []types.JID{directPeerDevice(0), directPeerDevice(2)},
	}, nil
}

func (h *directHost) Decrypt(_ context.Context, peer types.JID, encType EncType, ciphertext []byte) ([]byte, error) {
	h.mu.Lock()
	h.decryptions = append(h.decryptions, decryption{peer: peer, encType: encType, ciphertext: append([]byte(nil), ciphertext...)})
	h.mu.Unlock()
	if h.failDecrypt.Load() {
		return nil, DecryptError("synthetic decrypt failure")
	}
	return encodeCallKey(bytes.Repeat([]byte{0x55}, 32)), nil
}

func (h *directHost) ReadToken(context.Context, types.JID) ([]byte, error) {
	if h.failToken.Load() {
		return nil, SetupError("synthetic token store failure")
	}
	if h.disconnectDuringToken.Load() {
		h.reconnect()
	}
	return []byte{0x31, 0x32}, nil
}

func (h *directHost) IssueToken(context.Context, types.JID) {}

func (h *directHost) SendNode(ctx context.Context, node waBinary.Node) error {
	_, isOffer := node.GetOptionalChildByTag("offer")
	isOutgoingOffer := node.Tag == "call" && isOffer
	if isOutgoingOffer {
		id, _ := node.Attrs["id"].(string)
		if !h.hasAck(id) {
			h.ackViolation.Store(true)
		}
	}
	h.mu.Lock()
	h.sent = append(h.sent, node)
	h.mu.Unlock()
	count := h.sendCount.Add(1)
	if limit := h.failAfter.Load(); limit >= 0 && count > limit {
		return SetupError("synthetic transport failure")
	}
	if h.failSend.Load() {
		return SetupError("synthetic transport failure")
	}
	if isOutgoingOffer && h.gateOffer.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (h *directHost) WatchAck(id string) (*CallAck, error) {
	if h.disconnectDuringWatch.CompareAndSwap(true, false) {
		h.reconnect()
	}
	ch := make(chan *waBinary.Node, 1)
	generation := h.next.Add(1) - 1
	h.ackMu.Lock()
	if _, ok := h.ack[id]; ok {
		h.ackMu.Unlock()
		return nil, ResponseError("duplicate synthetic ACK id")
	}
	h.ack[id] = directAckEntry{generation: generation, ch: ch}
	h.ackMu.Unlock()
	return NewCallAck(func(ctx context.Context) (*waBinary.Node, error) {
		select {
		case node, ok := <-ch:
			if !ok {
				return nil, ResponseError("synthetic ACK channel closed")
			}
			return node, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}, func() {
		h.ackMu.Lock()
		if entry, ok := h.ack[id]; ok && entry.generation == generation {
			delete(h.ack, id)
		}
		h.ackMu.Unlock()
		select {
		case h.released <- id:
		default:
		}
	}), nil
}

func (h *directHost) takeOnlyAck(t *testing.T) (string, chan *waBinary.Node) {
	t.Helper()
	h.ackMu.Lock()
	defer h.ackMu.Unlock()
	if len(h.ack) != 1 {
		t.Fatalf("expected one ACK observer, got %d", len(h.ack))
	}
	for id, entry := range h.ack {
		delete(h.ack, id)
		return id, entry.ch
	}
	return "", nil
}

func (h *directHost) awaitReleased(t *testing.T) string {
	t.Helper()
	select {
	case id := <-h.released:
		return id
	case <-time.After(5 * time.Second):
		t.Fatal("ACK observer was never released")
		return ""
	}
}

func directPorts() CallOptions {
	audio := NewPCMAudio(1, 1)
	return CallOptions{AudioSource: audio, AudioSink: audio}
}

func directAcceptPorts() AcceptOptions {
	return AcceptOptions{CallOptions: directPorts()}
}

func directRelay() waBinary.Node {
	return waBinary.Node{Tag: "relay", Content: []waBinary.Node{
		{Tag: "key", Content: []byte("cmVsYXkta2V5")},
		{Tag: "warp_mi_tag_len", Content: []byte("4")},
		{Tag: "token", Attrs: waBinary.Attrs{"id": "0"}, Content: bytes.Repeat([]byte{0x41}, 16)},
		{Tag: "auth_token", Attrs: waBinary.Attrs{"id": "1"}, Content: bytes.Repeat([]byte{0x42}, 16)},
		{Tag: "te2", Attrs: waBinary.Attrs{"relay_id": "1", "relay_name": "test-relay", "token_id": "0", "auth_token_id": "1"}, Content: []byte{203, 0, 113, 7, 0x0d, 0x96}},
	}}
}

func directIncomingNode() *waBinary.Node {
	capability := signaling.CapabilityOffer
	return &waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"from": directPeer(), "id": "INCOMING-STANZA", "t": "1700000000"},
		Content: []waBinary.Node{
			{
				Tag:   "offer",
				Attrs: waBinary.Attrs{"call-id": "DIRECT-INCOMING", "call-creator": directPeer()},
				Content: []waBinary.Node{
					{Tag: "audio", Attrs: waBinary.Attrs{"enc": "opus", "rate": "16000"}},
					{Tag: "enc", Attrs: waBinary.Attrs{"v": "2", "type": "msg"}, Content: []byte{0x61, 0x62}},
					{Tag: "capability", Attrs: waBinary.Attrs{"ver": "1"}, Content: capability[:]},
				},
			},
			directRelay(),
		},
	}
}

func directIncoming(t *testing.T) *signaling.IncomingCall {
	t.Helper()
	call, err := signaling.ParseCallStanza(directIncomingNode())
	if err != nil || call == nil {
		t.Fatalf("valid synthetic offer: %v", err)
	}
	return call
}

func waitHandleEnded(t *testing.T, handle *CallHandle) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := handle.WaitEnded(ctx); err != nil {
		t.Fatalf("wait ended: %v", err)
	}
}

func allSessionsClosed(t *testing.T, h *directHost) {
	t.Helper()
	for _, session := range h.backend.Sessions() {
		if session.Record().Closed == nil {
			t.Fatal("a reserved session was left open")
		}
	}
}

func TestOutgoingUsesHostKeysAndRegistersAckBeforeSend(t *testing.T) {
	h := newDirectHost()
	handle, err := CallDirectHost(context.Background(), h, types.NewJID("15550002222", types.DefaultUserServer), directPorts())
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	sent := h.sentNodes()
	offer := sent[0]
	if to, _ := offer.Attrs["to"].(types.JID); to.String() != directPeer().String() {
		t.Fatalf("offer to %v", offer.Attrs["to"])
	}
	action, ok := offer.GetOptionalChildByTag("offer")
	if !ok {
		t.Fatal("offer child")
	}
	destinations, ok := action.GetOptionalChildByTag("destination")
	if !ok {
		t.Fatal("full ring set retains addressed form")
	}
	destination := destinations.GetChildren()[0]
	if jid, _ := destination.Attrs["jid"].(types.JID); jid.String() != directPeerDevice(2).String() {
		t.Fatalf("destination jid %v", destination.Attrs["jid"])
	}
	enc, _ := destination.GetOptionalChildByTag("enc")
	if content, _ := enc.Content.([]byte); !bytes.Equal(content, []byte{0x21, 0x22}) {
		t.Fatalf("enc %v", enc.Content)
	}
	privacy, _ := action.GetOptionalChildByTag("privacy")
	if content, _ := privacy.Content.([]byte); !bytes.Equal(content, []byte{0x31, 0x32}) {
		t.Fatalf("privacy %v", privacy.Content)
	}
	padded := h.plaintextList()[0]
	unpadded, err := UnpadMessage(padded, 2)
	if err != nil {
		t.Fatal(err)
	}
	key, ok, err := DecodeCallKeyMessage(unpadded)
	if err != nil || !ok || len(key) != 32 {
		t.Fatalf("call key %x %v %v", key, ok, err)
	}
	if handle.MediaConnected() {
		t.Fatal("a dormant call is not media connected")
	}
	if term := handle.Terminate(context.Background()); term.Kind != CallTerminationPeerNotified {
		t.Fatalf("termination %+v", term)
	}
	waitHandleEnded(t, handle)
	h.awaitReleased(t)
	h.assertEmpty(t)
}

func TestFailedKeysOrTokenStoreNeverSendOrReserveMedia(t *testing.T) {
	for _, failKeys := range []bool{true, false} {
		h := newDirectHost()
		h.failKeys.Store(failKeys)
		h.failToken.Store(!failKeys)
		if _, err := CallDirectHost(context.Background(), h, directPeer(), directPorts()); err == nil {
			t.Fatal("expected failure")
		}
		if len(h.sentNodes()) != 0 {
			t.Fatal("nothing may be sent")
		}
		if len(h.backend.Sessions()) != 0 {
			t.Fatal("no media may be reserved")
		}
		h.assertEmpty(t)
	}
}

func TestFailedOfferWriteReleasesRegistrationAndAckWithoutBackgroundTimeout(t *testing.T) {
	h := newDirectHost()
	h.failSend.Store(true)
	if _, err := CallDirectHost(context.Background(), h, directPeer(), directPorts()); err == nil {
		t.Fatal("expected failure")
	}
	h.assertEmpty(t)
	if h.backend.Sessions()[0].Record().Closed == nil {
		t.Fatal("the reserved session must be closed")
	}
}

func startGatedCall(t *testing.T, h *directHost) (context.CancelFunc, chan error) {
	t.Helper()
	h.gateOffer.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := CallDirectHost(ctx, h, directPeer(), directPorts())
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(h.sentNodes()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the offer write never started")
		}
		time.Sleep(time.Millisecond)
	}
	return cancel, done
}

func TestCancellationWhileOfferWriteIsPendingRetiresOnlyItsGeneration(t *testing.T) {
	h := newDirectHost()
	cancel, done := startGatedCall(t, h)
	if n := h.state.PendingOutgoingLen(); n != 1 {
		t.Fatalf("pending outgoing = %d", n)
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("a cancelled start must fail")
	}
	h.assertEmpty(t)
	if h.backend.Sessions()[0].Record().Closed == nil {
		t.Fatal("the reserved session must be closed")
	}
}

func TestDisconnectEndsADormantCallAndDropsItsResponseObserver(t *testing.T) {
	h := newDirectHost()
	handle, err := CallDirectHost(context.Background(), h, directPeer(), directPorts())
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	h.connected.Store(false)
	Disconnect(h)
	waitHandleEnded(t, handle)
	h.awaitReleased(t)
	h.assertEmpty(t)
	if _, err := CallDirectHost(context.Background(), h, directPeer(), directPorts()); !errors.Is(err, ErrCallConnect) {
		t.Fatalf("err = %v", err)
	}
}

func TestIncomingDecryptsThroughHostAndOpensTheSameNeutralBackend(t *testing.T) {
	h := newDirectHost()
	handle, err := AcceptDirect(context.Background(), h, directIncoming(t), directAcceptPorts())
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	decryptions := h.decryptionList()
	if len(decryptions) != 1 || decryptions[0].peer != directPeer() || decryptions[0].encType != EncTypeMessage || !bytes.Equal(decryptions[0].ciphertext, []byte{0x61, 0x62}) {
		t.Fatalf("decryptions %+v", decryptions)
	}
	opened := h.backend.openedSpecs()
	if len(opened) != 1 || !bytes.Equal(opened[0].CallKey, bytes.Repeat([]byte{0x55}, 32)) || opened[0].Direction != signaling.CallDirectionIncoming {
		t.Fatalf("opened %+v", opened)
	}
	if !handle.MediaConnected() {
		t.Fatal("open reported media connected")
	}
	if term := handle.Terminate(context.Background()); term.Kind != CallTerminationPeerNotified {
		t.Fatalf("termination %+v", term)
	}
	h.assertEmpty(t)
}

func actionTags(nodes []waBinary.Node) []string {
	var out []string
	for _, node := range nodes {
		if children := node.GetChildren(); len(children) > 0 {
			out = append(out, children[0].Tag)
		}
	}
	return out
}

func TestFailedIncomingDecryptionDoesNotOpenMediaOrLeaveARingingCall(t *testing.T) {
	h := newDirectHost()
	h.failDecrypt.Store(true)
	if _, err := AcceptDirect(context.Background(), h, directIncoming(t), directAcceptPorts()); err == nil {
		t.Fatal("expected failure")
	}
	if len(h.backend.openedSpecs()) != 0 {
		t.Fatal("no media may open")
	}
	if got := strings.Join(actionTags(h.sentNodes()), ","); got != "preaccept,terminate" {
		t.Fatalf("actions %s", got)
	}
	h.assertEmpty(t)
}

func TestDroppingOldAckRegistrationCannotCancelAReusedID(t *testing.T) {
	h := newDirectHost()
	first, err := h.WatchAck("REUSED")
	if err != nil {
		t.Fatal(err)
	}
	h.forgetAck("REUSED")
	second, err := h.WatchAck("REUSED")
	if err != nil {
		t.Fatal(err)
	}
	first.Release()
	if !h.hasAck("REUSED") {
		t.Fatal("the old lease removed the new observer")
	}
	second.Release()
	h.assertEmpty(t)
}

func TestCancellingAnOldStartCannotRemoveAReplacementWithTheSameCallID(t *testing.T) {
	h := newDirectHost()
	cancel, done := startGatedCall(t, h)
	h.state.pendingMu.Lock()
	var id string
	for key := range h.state.pendingOutgoing {
		id = key
	}
	h.state.pendingMu.Unlock()
	registry := h.state.Registry()
	old, ok := registry.GenerationOf(id)
	if !ok {
		t.Fatal("original generation")
	}
	replacement := registry.Insert(signaling.NewOutgoingCallSession(id, directPeer(), directOwn()))
	if replacement == old {
		t.Fatal("replacement must get a fresh generation")
	}
	cancel()
	<-done
	if current, ok := registry.GenerationOf(id); !ok || current != replacement {
		t.Fatalf("generation = %d %v", current, ok)
	}
	if h.state.PendingOutgoingLen() != 0 {
		t.Fatal("pending entry must be retired")
	}
	h.ackMu.Lock()
	n := len(h.ack)
	h.ackMu.Unlock()
	if n != 0 {
		t.Fatal("ACK observer must be released")
	}
	Disconnect(h)
	h.assertEmpty(t)
}

func TestAnErrorAckWithAValidRelayDoesNotOpenMedia(t *testing.T) {
	h := newDirectHost()
	handle, err := CallDirectHost(context.Background(), h, directPeer(), directPorts())
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	events := handle.TakeEvents()
	id, ch := h.takeOnlyAck(t)
	ch <- &waBinary.Node{
		Tag:     "ack",
		Attrs:   waBinary.Attrs{"id": id, "class": "call", "type": "offer", "error": "503"},
		Content: []waBinary.Node{directRelay()},
	}
	ended := make(chan struct{})
	go func() {
		_ = handle.WaitEnded(context.Background())
		close(ended)
	}()
	select {
	case <-ended:
	case <-h.backend.signal:
		t.Fatal("an error ACK must not open the otherwise valid relay")
	case <-time.After(5 * time.Second):
		t.Fatal("the call never ended")
	}
	event, err := events.TryRecv()
	failed, ok := event.(engine.MediaSetupFailedEvent)
	if err != nil || !ok || !strings.Contains(failed.Reason, "503") {
		t.Fatalf("event %#v %v", event, err)
	}
	h.awaitReleased(t)
	if len(h.backend.openedSpecs()) != 0 {
		t.Fatal("no media may open")
	}
	h.assertEmpty(t)
}

func TestReconnectDuringKeyOrTokenCallbackDoesNotSendAnOldOffer(t *testing.T) {
	for _, duringKeys := range []bool{true, false} {
		h := newDirectHost()
		h.disconnectDuringKeys.Store(duringKeys)
		h.disconnectDuringToken.Store(!duringKeys)
		if _, err := CallDirectHost(context.Background(), h, directPeer(), directPorts()); err == nil {
			t.Fatal("expected failure")
		}
		if !h.IsConnected() {
			t.Fatal("the host already reports its new connection")
		}
		if len(h.sentNodes()) != 0 || len(h.backend.Sessions()) != 0 {
			t.Fatal("nothing may be sent or reserved")
		}
		h.assertEmpty(t)
	}
}

func TestIncomingBackendSetupFailureEndsTheCallAfterAcceptance(t *testing.T) {
	h := newDirectHost()
	h.backend.failOpen.Store(true)
	_, err := AcceptDirect(context.Background(), h, directIncoming(t), directAcceptPorts())
	if !errors.Is(err, ErrCallSetup) {
		t.Fatalf("err = %v", err)
	}
	if len(h.backend.openedSpecs()) != 0 {
		t.Fatal("no media may open")
	}
	if h.backend.Sessions()[0].Record().Closed == nil {
		t.Fatal("the reserved session must be closed")
	}
	h.assertEmpty(t)
}

func TestIngressSendsOnlyTheDistinctOfferReceiptAndRetainsAnAcceptableOffer(t *testing.T) {
	h := newDirectHost()
	offer, err := Ingest(context.Background(), h, directIncomingNode())
	if err != nil || offer == nil {
		t.Fatalf("ingress: %v", err)
	}
	sent := h.sentNodes()
	if len(sent) != 1 {
		t.Fatalf("sent %d nodes", len(sent))
	}
	receipt := sent[0]
	if receipt.Tag != "receipt" || receipt.Attrs["id"] != "INCOMING-STANZA" {
		t.Fatalf("receipt %+v", receipt)
	}
	child, ok := receipt.GetOptionalChildByTag("offer")
	if !ok || child.Attrs["call-id"] != "DIRECT-INCOMING" {
		t.Fatalf("receipt child %+v", child)
	}
	for _, node := range sent {
		if node.Tag == "ack" {
			t.Fatal("the existing host dispatcher remains the generic ACK owner")
		}
	}
	h.ackMu.Lock()
	n := len(h.ack)
	h.ackMu.Unlock()
	if n != 0 {
		t.Fatal("offer receipts do not reserve an outgoing-offer ACK observer")
	}
	handle, err := AcceptDirect(context.Background(), h, offer, directAcceptPorts())
	if err != nil {
		t.Fatalf("accept retained offer: %v", err)
	}
	if !handle.MediaConnected() {
		t.Fatal("media connected")
	}
	if term := handle.Terminate(context.Background()); term.Kind != CallTerminationPeerNotified {
		t.Fatalf("termination %+v", term)
	}
	h.assertEmpty(t)
}

func TestAnOldRetainedOfferCannotAcceptASameIDRedelivery(t *testing.T) {
	h := newDirectHost()
	stale, err := Ingest(context.Background(), h, directIncomingNode())
	if err != nil || stale == nil {
		t.Fatalf("first ingress: %v", err)
	}
	second := directIncomingNode()
	second.Attrs["id"] = "INCOMING-REPLACEMENT"
	current, err := Ingest(context.Background(), h, second)
	if err != nil || current == nil {
		t.Fatalf("replacement ingress: %v", err)
	}
	currentToken, ok := current.RingingGeneration()
	if !ok {
		t.Fatal("retained offer token")
	}
	if staleToken, ok := stale.RingingGeneration(); ok && staleToken == currentToken {
		t.Fatal("tokens must differ")
	}
	sentBefore := len(h.sentNodes())
	if _, err := AcceptDirect(context.Background(), h, stale, directAcceptPorts()); !errors.Is(err, ErrCallEndedDuringSetup) {
		t.Fatalf("stale accept err = %v", err)
	}
	if len(h.sentNodes()) != sentBefore || len(h.decryptionList()) != 0 || len(h.backend.Sessions()) != 0 {
		t.Fatal("a stale accept must not touch the wire, keys or media")
	}
	if !h.state.Registry().IsCurrentRingingOffer("DIRECT-INCOMING", currentToken) {
		t.Fatal("the latest offer must remain ringing")
	}
	handle, err := AcceptDirect(context.Background(), h, current, directAcceptPorts())
	if err != nil {
		t.Fatalf("the latest offer remains acceptable: %v", err)
	}
	if term := handle.Terminate(context.Background()); term.Kind != CallTerminationPeerNotified {
		t.Fatalf("termination %+v", term)
	}
	h.assertEmpty(t)
}

func TestNonUserOrEmptyCallTargetsAreRejectedBeforeHostResolution(t *testing.T) {
	for _, target := range []types.JID{
		types.NewJID("SYNTHETIC-GROUP", types.GroupServer),
		types.NewJID("SYNTHETIC-CALL", signaling.CallServer),
		types.NewJID("status", types.BroadcastServer),
		types.NewJID("SYNTHETIC-CHANNEL", types.NewsletterServer),
		types.NewJID("", types.DefaultUserServer),
		types.NewJID("", types.HiddenUserServer),
	} {
		h := newDirectHost()
		if _, err := CallDirectHost(context.Background(), h, target, directPorts()); !errors.Is(err, ErrCallMedia) {
			t.Fatalf("%v: err = %v", target, err)
		}
		if h.resolutions.Load() != 0 {
			t.Fatal("unsupported targets must not be normalized into a valid peer by the host")
		}
		if len(h.plaintextList()) != 0 || len(h.sentNodes()) != 0 || len(h.backend.Sessions()) != 0 {
			t.Fatal("nothing may be encrypted, sent or reserved")
		}
		h.assertEmpty(t)
	}
}

func TestAHostCannotResolveTheMediaPeerToANonLIDOrEmptyUser(t *testing.T) {
	for _, resolved := range []types.JID{
		types.NewJID("15550002222", types.DefaultUserServer),
		types.NewJID("SYNTHETIC-GROUP", types.GroupServer),
		types.NewJID("", types.HiddenUserServer),
	} {
		h := newDirectHost()
		h.resolvedPeer = resolved
		if _, err := CallDirectHost(context.Background(), h, directPeer(), directPorts()); !errors.Is(err, ErrCallMedia) {
			t.Fatalf("%v: err = %v", resolved, err)
		}
		if h.resolutions.Load() != 1 {
			t.Fatalf("resolutions = %d", h.resolutions.Load())
		}
		if len(h.plaintextList()) != 0 {
			t.Fatal("no envelope encryption may start with an invalid resolved identity")
		}
		if len(h.sentNodes()) != 0 || len(h.backend.Sessions()) != 0 {
			t.Fatal("nothing may be sent or reserved")
		}
		h.assertEmpty(t)
	}
}

func TestMissingOrInvalidOwnLIDIsRejectedBeforeResolvingOrEncrypting(t *testing.T) {
	pn := types.NewJID("15550001111", types.DefaultUserServer)
	empty := types.NewJID("", types.HiddenUserServer)
	for _, identity := range []*types.JID{nil, &pn, &empty} {
		h := newDirectHost()
		h.ownIdentity = identity
		if _, err := CallDirectHost(context.Background(), h, directPeer(), directPorts()); !errors.Is(err, ErrCallMedia) {
			t.Fatalf("err = %v", err)
		}
		if h.resolutions.Load() != 0 || len(h.plaintextList()) != 0 || len(h.sentNodes()) != 0 || len(h.backend.Sessions()) != 0 {
			t.Fatal("nothing may be resolved, encrypted, sent or reserved")
		}
		h.assertEmpty(t)
	}
}

func TestASynchronousDisconnectInAckRegistrationCannotPublishAStaleOffer(t *testing.T) {
	h := newDirectHost()
	h.disconnectDuringWatch.Store(true)
	if _, err := CallDirectHost(context.Background(), h, directPeer(), directPorts()); err == nil {
		t.Fatal("expected failure")
	}
	if h.disconnectDuringWatch.Load() {
		t.Fatal("the synchronous watch callback was exercised")
	}
	if !h.IsConnected() {
		t.Fatal("the socket already reports a new connection")
	}
	if len(h.plaintextList()) != 1 {
		t.Fatal("keys were prepared once")
	}
	if len(h.sentNodes()) != 0 {
		t.Fatal("an observer installation must not let an old offer reach the new transport")
	}
	allSessionsClosed(t, h)
	h.assertEmpty(t)
}
