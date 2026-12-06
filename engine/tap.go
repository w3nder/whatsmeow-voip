package engine

import (
	"bytes"
	"context"
	"net/netip"
	"sync"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/relay"
)

const tapForwardCap = 256

type PacketDir uint8

const (
	PacketOutbound PacketDir = iota
	PacketInbound
)

func (d PacketDir) String() string {
	if d == PacketInbound {
		return "Inbound"
	}
	return "Outbound"
}

type PacketTap interface {
	OnPacket(dir PacketDir, data []byte)
}

type TappedTransport struct {
	inner   relay.Transport
	tap     PacketTap
	runtime context.Context
}

func NewTappedTransport(inner relay.Transport, tap PacketTap) *TappedTransport {
	return &TappedTransport{inner: inner, tap: tap}
}

func NewTappedTransportWithRuntime(inner relay.Transport, tap PacketTap, runtime context.Context) *TappedTransport {
	return &TappedTransport{inner: inner, tap: tap, runtime: runtime}
}

func tapChannel(innerTransport relay.Transport, innerRx <-chan relay.TransportEvent, tap PacketTap, runtime context.Context) (relay.Transport, <-chan relay.TransportEvent) {
	if runtime == nil {
		runtime = context.Background()
	}
	transport := NewTappedTransportWithRuntime(innerTransport, tap, runtime)
	out := make(chan relay.TransportEvent, tapForwardCap)
	go tapForward(runtime, innerRx, out, tap)
	return transport, out
}

func (t *TappedTransport) Send(ctx context.Context, data []byte) error {
	t.tap.OnPacket(PacketOutbound, data)
	return t.inner.Send(ctx, data)
}

func (t *TappedTransport) Disconnect(ctx context.Context) {
	t.inner.Disconnect(ctx)
}

func (t *TappedTransport) Reconnect(ctx context.Context, endpoint netip.AddrPort) (relay.Transport, <-chan relay.TransportEvent, error) {
	if t.runtime == nil {
		return nil, nil, relay.NewTransportError(relay.ErrTapRuntimeUnavailable, endpoint)
	}
	innerTransport, innerRx, err := t.inner.Reconnect(ctx, endpoint)
	if err != nil {
		return nil, nil, err
	}
	transport, rx := tapChannel(innerTransport, innerRx, t.tap, t.runtime)
	return transport, rx, nil
}

func sendBlocking(ctx context.Context, out chan<- relay.TransportEvent, ev relay.TransportEvent) bool {
	select {
	case out <- ev:
		return true
	case <-ctx.Done():
		return false
	}
}

func tapForward(ctx context.Context, innerRx <-chan relay.TransportEvent, out chan<- relay.TransportEvent, tap PacketTap) {
	defer close(out)
	var localDrops uint32
	for {
		var ev relay.TransportEvent
		var ok bool
		select {
		case <-ctx.Done():
			return
		case ev, ok = <-innerRx:
		}
		if !ok {
			break
		}
		if ev.Kind == relay.EventPacketReceived {
			tap.OnPacket(PacketInbound, ev.Packet)
		}
		if localDrops > 0 {
			select {
			case out <- relay.InboundDroppedEvent(localDrops):
				localDrops = 0
			default:
			}
		}
		select {
		case out <- ev:
			continue
		default:
		}
		isControl := true
		if ev.Kind == relay.EventPacketReceived {
			isControl = media.ClassifyRelayPacket(ev.Packet) == media.RelayPacketStun
		}
		if !isControl {
			if localDrops < ^uint32(0) {
				localDrops++
			}
			continue
		}
		if ev.Kind == relay.EventDisconnected && localDrops > 0 {
			if !sendBlocking(ctx, out, relay.InboundDroppedEvent(localDrops)) {
				return
			}
			localDrops = 0
		}
		if !sendBlocking(ctx, out, ev) {
			return
		}
	}
	if localDrops > 0 {
		sendBlocking(ctx, out, relay.InboundDroppedEvent(localDrops))
	}
}

type TappedFactory struct {
	inner   relay.TransportFactory
	tap     PacketTap
	runtime context.Context
}

func NewTappedFactory(inner relay.TransportFactory, tap PacketTap, runtime context.Context) *TappedFactory {
	return &TappedFactory{inner: inner, tap: tap, runtime: runtime}
}

func (f *TappedFactory) Connect(ctx context.Context) (relay.Transport, <-chan relay.TransportEvent, error) {
	innerTransport, innerRx, err := f.inner.Connect(ctx)
	if err != nil {
		return nil, nil, err
	}
	transport, rx := tapChannel(innerTransport, innerRx, f.tap, f.runtime)
	return transport, rx, nil
}

type CapturedPacket struct {
	Dir  PacketDir
	Data []byte
}

type InMemoryTap struct {
	mu       sync.Mutex
	captured []CapturedPacket
}

func (t *InMemoryTap) Captured() []CapturedPacket {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]CapturedPacket, len(t.captured))
	for i, p := range t.captured {
		out[i] = CapturedPacket{Dir: p.Dir, Data: bytes.Clone(p.Data)}
	}
	return out
}

func (t *InMemoryTap) OnPacket(dir PacketDir, data []byte) {
	t.mu.Lock()
	t.captured = append(t.captured, CapturedPacket{Dir: dir, Data: bytes.Clone(data)})
	t.mu.Unlock()
}
