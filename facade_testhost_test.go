package voip

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type facadeHost struct {
	state     *DirectCallState
	backend   *engine.FakeMediaBackend
	connected atomic.Bool
	nextID    atomic.Uint64
	mu        sync.Mutex
	sent      []waBinary.Node
	acks      map[string]chan *waBinary.Node
	sendErr   error
	devices   map[types.JID][]types.JID
}

func newFacadeHost() *facadeHost {
	backend := engine.NewFakeMediaBackend()
	h := &facadeHost{
		state:   NewDirectCallState(engine.NewCallRegistryWithBackend(backend)),
		backend: backend,
		acks:    make(map[string]chan *waBinary.Node),
		devices: make(map[types.JID][]types.JID),
	}
	h.connected.Store(true)
	return h
}

func facadeOwnLID() types.JID {
	return types.NewJID("100000000000001", types.HiddenUserServer)
}

func facadePeerLID() types.JID {
	return types.NewJID("200000000000002", types.HiddenUserServer)
}

func (h *facadeHost) CallState() *DirectCallState { return h.state }
func (h *facadeHost) OwnLID() (types.JID, bool)   { return facadeOwnLID(), true }
func (h *facadeHost) OwnPN() (types.JID, bool) {
	return types.NewJID("15550000001", types.DefaultUserServer), true
}
func (h *facadeHost) NamespaceAlias(context.Context, types.JID) (types.JID, bool) {
	return types.JID{}, false
}
func (h *facadeHost) LearnIdentity(context.Context, types.JID, types.JID, bool, bool) error {
	return nil
}
func (h *facadeHost) IsConnected() bool { return h.connected.Load() }
func (h *facadeHost) GenerateRequestID() string {
	return fmt.Sprintf("REQ-%d", h.nextID.Add(1))
}
func (h *facadeHost) ResolvePeer(_ context.Context, peer types.JID) (types.JID, error) {
	if peer.Server == types.HiddenUserServer {
		return peer, nil
	}
	return facadePeerLID(), nil
}
func (h *facadeHost) PrepareKeys(_ context.Context, peer types.JID, _ []byte) (DirectCallKeys, error) {
	device := peer
	device.Device = 1
	return DirectCallKeys{
		DeviceKeys:  []signaling.OfferDeviceKey{{DeviceJID: device, Ciphertext: []byte{1, 2, 3}, EncType: "msg"}},
		RingDevices: []types.JID{device},
	}, nil
}
func (h *facadeHost) Decrypt(context.Context, types.JID, EncType, []byte) ([]byte, error) {
	return nil, errors.New("facade host cannot decrypt")
}
func (h *facadeHost) ReadToken(context.Context, types.JID) ([]byte, error) { return nil, nil }
func (h *facadeHost) IssueToken(context.Context, types.JID)                {}

func (h *facadeHost) SendNode(_ context.Context, node waBinary.Node) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sendErr != nil {
		return h.sendErr
	}
	h.sent = append(h.sent, node)
	return nil
}

func (h *facadeHost) WatchAck(id string) (*CallAck, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.acks[id]; ok {
		return nil, ErrDuplicateCallRequestID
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

func (h *facadeHost) ResolveRecipientToLID(_ context.Context, target types.JID) (types.JID, bool) {
	if target.Server == types.HiddenUserServer {
		return target, true
	}
	return types.JID{}, false
}

func (h *facadeHost) GetUserDevices(_ context.Context, jids []types.JID) ([]types.JID, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []types.JID
	for _, jid := range jids {
		out = append(out, h.devices[jid]...)
	}
	return out, nil
}

func (h *facadeHost) EncryptKnownCallKeys(_ context.Context, devices, ringDevices []types.JID, _ []byte) (DirectCallKeys, error) {
	keys := DirectCallKeys{RingDevices: ringDevices}
	for _, device := range devices {
		keys.DeviceKeys = append(keys.DeviceKeys, signaling.OfferDeviceKey{DeviceJID: device, Ciphertext: []byte{9}, EncType: "msg"})
	}
	return keys, nil
}

func (h *facadeHost) SendingIdentityRole() signaling.SenderIdentityRole {
	return signaling.CompanionRole()
}

func (h *facadeHost) sentNodes() []waBinary.Node {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]waBinary.Node(nil), h.sent...)
}

func (h *facadeHost) sentWithChild(tag string) []waBinary.Node {
	var out []waBinary.Node
	for _, node := range h.sentNodes() {
		if _, ok := node.GetOptionalChildByTag(tag); ok {
			out = append(out, node)
		}
	}
	return out
}

func (h *facadeHost) pendingAckIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := make([]string, 0, len(h.acks))
	for id := range h.acks {
		ids = append(ids, id)
	}
	return ids
}

func (h *facadeHost) deliverAck(id string, node *waBinary.Node) bool {
	h.mu.Lock()
	ch, ok := h.acks[id]
	h.mu.Unlock()
	if !ok {
		return false
	}
	ch <- node
	return true
}

func facadeTestOptions() CallOptions {
	audio := NewPCMAudio(4, 4)
	return CallOptions{AudioSource: audio, AudioSink: audio}
}

var _ NativeCallHost = (*facadeHost)(nil)
var _ NativeCallHost = (*WhatsmeowHost)(nil)
var _ engine.AudioSource = (*PCMAudio)(nil)
var _ engine.AudioSink = (*PCMAudio)(nil)
var _ engine.EncodedAudioSource = (*EncodedAudio)(nil)
var _ engine.EncodedAudioSink = (*EncodedAudio)(nil)
var _ engine.VideoSource = (*VideoPipe)(nil)
var _ engine.VideoSink = (*VideoPipe)(nil)
var _ engine.VoipMediaBackend = (*MediaBackend)(nil)
var _ GroupEpochFanouter = (*NativeGroupEpochFanout)(nil)
var _ GroupRoutingResolver = (*WhatsmeowHost)(nil)
