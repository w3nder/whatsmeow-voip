package voip

import (
	"context"
	"encoding/binary"
	"math/bits"
	"sync"
	"sync/atomic"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

const answerTransitionLanes = 16

type EncType uint8

const (
	EncTypePreKeyMessage EncType = iota
	EncTypeMessage
	EncTypeSenderKey
	EncTypeMessageSecret
)

func ParseEncType(wire string) (EncType, bool) {
	switch wire {
	case "pkmsg":
		return EncTypePreKeyMessage, true
	case "msg":
		return EncTypeMessage, true
	case "skmsg":
		return EncTypeSenderKey, true
	case "msmsg":
		return EncTypeMessageSecret, true
	default:
		return 0, false
	}
}

func (t EncType) String() string {
	switch t {
	case EncTypePreKeyMessage:
		return "pkmsg"
	case EncTypeMessage:
		return "msg"
	case EncTypeSenderKey:
		return "skmsg"
	case EncTypeMessageSecret:
		return "msmsg"
	default:
		return ""
	}
}

type DirectCallKeys struct {
	DeviceKeys     []signaling.OfferDeviceKey
	RingDevices    []types.JID
	DeviceIdentity []byte
}

type CallAck struct {
	wait    func(ctx context.Context) (*waBinary.Node, error)
	release func()
	once    sync.Once
}

func NewCallAck(wait func(ctx context.Context) (*waBinary.Node, error), release func()) *CallAck {
	return &CallAck{wait: wait, release: release}
}

func (a *CallAck) Wait(ctx context.Context) (*waBinary.Node, error) {
	defer a.Release()
	return a.wait(ctx)
}

func (a *CallAck) Release() {
	a.once.Do(func() {
		if a.release != nil {
			a.release()
		}
	})
}

type DirectCallHost interface {
	CallState() *DirectCallState
	OwnLID() (types.JID, bool)
	OwnPN() (types.JID, bool)
	NamespaceAlias(ctx context.Context, peer types.JID) (types.JID, bool)
	LearnIdentity(ctx context.Context, lid, pn types.JID, offline, hasUsername bool) error
	IsConnected() bool
	GenerateRequestID() string
	ResolvePeer(ctx context.Context, peer types.JID) (types.JID, error)
	PrepareKeys(ctx context.Context, peer types.JID, plaintext []byte) (DirectCallKeys, error)
	Decrypt(ctx context.Context, peer types.JID, encType EncType, ciphertext []byte) ([]byte, error)
	ReadToken(ctx context.Context, peer types.JID) ([]byte, error)
	IssueToken(ctx context.Context, peer types.JID)
	SendNode(ctx context.Context, node waBinary.Node) error
	WatchAck(id string) (*CallAck, error)
}

func HostRegistry(host DirectCallHost) *engine.CallRegistry {
	return host.CallState().Registry()
}

func LockAnswerTransition(ctx context.Context, host DirectCallHost, id string) (func(), error) {
	lock := host.CallState().Transition(id)
	if !lock.Lock(ctx.Done()) {
		return nil, ctx.Err()
	}
	return lock.Unlock, nil
}

type PendingOutgoing interface {
	PendingGeneration() uint64
	PendingMedia() engine.VoipMediaSession
	NotifyEnded()
}

type DirectCallState struct {
	epoch           atomic.Uint64
	registry        *engine.CallRegistry
	pendingMu       sync.Mutex
	pendingOutgoing map[string]PendingOutgoing
	lanesOnce       sync.Once
	lanes           [answerTransitionLanes]*engine.TransitionLock
}

func NewDirectCallState(registry *engine.CallRegistry) *DirectCallState {
	return &DirectCallState{
		registry:        registry,
		pendingOutgoing: make(map[string]PendingOutgoing),
	}
}

func (s *DirectCallState) Epoch() uint64 {
	return s.epoch.Load()
}

func (s *DirectCallState) EnsureEpoch(epoch uint64) error {
	if s.Epoch() == epoch {
		return nil
	}
	return ConnectError("connection changed during call setup")
}

func (s *DirectCallState) Registry() *engine.CallRegistry {
	return s.registry
}

func (s *DirectCallState) Transition(id string) *engine.TransitionLock {
	s.lanesOnce.Do(func() {
		for i := range s.lanes {
			s.lanes[i] = engine.NewTransitionLock()
		}
	})
	return s.lanes[defaultHashString(id)%uint64(len(s.lanes))]
}

func (s *DirectCallState) PutPendingOutgoing(callID string, pending PendingOutgoing) {
	s.pendingMu.Lock()
	s.pendingOutgoing[callID] = pending
	s.pendingMu.Unlock()
}

func (s *DirectCallState) TakePendingOutgoingIfCurrent(callID string, generation uint64) (PendingOutgoing, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	pending, ok := s.pendingOutgoing[callID]
	if !ok || pending.PendingGeneration() != generation {
		return nil, false
	}
	delete(s.pendingOutgoing, callID)
	return pending, true
}

func (s *DirectCallState) PendingOutgoingLen() int {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return len(s.pendingOutgoing)
}

func (s *DirectCallState) drainPendingOutgoing() []PendingOutgoing {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	drained := make([]PendingOutgoing, 0, len(s.pendingOutgoing))
	for callID, pending := range s.pendingOutgoing {
		drained = append(drained, pending)
		delete(s.pendingOutgoing, callID)
	}
	return drained
}

func TerminateLocalIfCurrent(host DirectCallHost, callID string, generation uint64) {
	TerminateDirectLocal(host, callID, generation)
}

func TerminateDirectLocal(host DirectCallHost, callID string, generation uint64) {
	FailPendingOutgoingHost(host, callID, generation, nil)
}

func FailPendingOutgoingHost(host DirectCallHost, callID string, generation uint64, reason *string) {
	pending, ok := host.CallState().TakePendingOutgoingIfCurrent(callID, generation)
	if reason != nil && ok {
		if media := pending.PendingMedia(); media != nil {
			media.Publish(engine.MediaSetupFailedEvent{Reason: *reason})
		}
	}
	HostRegistry(host).RemoveIfCurrent(callID, generation)
	if ok {
		pending.NotifyEnded()
	}
}

func DrainDirectPending(host DirectCallHost) {
	for _, pending := range host.CallState().drainPendingOutgoing() {
		pending.NotifyEnded()
	}
}

func EnsureHostConnected(host DirectCallHost) error {
	if !host.IsConnected() {
		return ConnectError("host is disconnected")
	}
	return nil
}

func Disconnect(host DirectCallHost) {
	host.CallState().epoch.Add(1)
	HostRegistry(host).AbortAll()
	DrainDirectPending(host)
}

func Ingest(ctx context.Context, host DirectCallHost, node *waBinary.Node) (*signaling.IncomingCall, error) {
	return IngestDirectCall(ctx, host, node)
}

func IsHostedDevice(jid types.JID) bool {
	return jid.Device == 99 || jid.Server == types.HostedServer || jid.Server == types.HostedLIDServer
}

func DropHostedDevices(devices []types.JID) []types.JID {
	kept := devices[:0:0]
	for _, device := range devices {
		if !IsHostedDevice(device) {
			kept = append(kept, device)
		}
	}
	return kept
}

func KeepNonPkmsgDevices(devices []types.JID, wouldPkmsg []bool) ([]types.JID, error) {
	var kept []types.JID
	for i, device := range devices {
		if i < len(wouldPkmsg) && !wouldPkmsg[i] {
			kept = append(kept, device)
		}
	}
	if len(kept) == 0 {
		return nil, ErrMissingDeviceIdentity
	}
	return kept, nil
}

func defaultHashString(s string) uint64 {
	data := make([]byte, len(s)+1)
	copy(data, s)
	data[len(s)] = 0xff
	return sipHash13(0, 0, data)
}

func sipHash13(k0, k1 uint64, data []byte) uint64 {
	v0 := k0 ^ 0x736f6d6570736575
	v1 := k1 ^ 0x646f72616e646f6d
	v2 := k0 ^ 0x6c7967656e657261
	v3 := k1 ^ 0x7465646279746573
	round := func() {
		v0 += v1
		v1 = bits.RotateLeft64(v1, 13)
		v1 ^= v0
		v0 = bits.RotateLeft64(v0, 32)
		v2 += v3
		v3 = bits.RotateLeft64(v3, 16)
		v3 ^= v2
		v0 += v3
		v3 = bits.RotateLeft64(v3, 21)
		v3 ^= v0
		v2 += v1
		v1 = bits.RotateLeft64(v1, 17)
		v1 ^= v2
		v2 = bits.RotateLeft64(v2, 32)
	}
	length := len(data)
	for len(data) >= 8 {
		m := binary.LittleEndian.Uint64(data)
		v3 ^= m
		round()
		v0 ^= m
		data = data[8:]
	}
	var tail [8]byte
	copy(tail[:], data)
	b := binary.LittleEndian.Uint64(tail[:]) | uint64(length)<<56
	v3 ^= b
	round()
	v0 ^= b
	v2 ^= 0xff
	round()
	round()
	round()
	return v0 ^ v1 ^ v2 ^ v3
}
