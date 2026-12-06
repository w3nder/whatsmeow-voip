package transport

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"runtime"
	"sync"
	"time"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/relay"
)

type RelayMediaChannel struct {
	outbound *engine.Mailbox[[]byte]
	finished chan struct{}
	mu       sync.Mutex
	abortFn  context.CancelFunc
	dialer   DatagramDialer
	logger   *slog.Logger
}

var _ relay.Transport = (*RelayMediaChannel)(nil)

func ConnectRelayMedia(ctx context.Context, relayAddr netip.AddrPort, logger *slog.Logger) (*RelayMediaChannel, <-chan relay.TransportEvent, error) {
	return connectRelayMediaVia(ctx, relayAddr, nil, logger)
}

func connectRelayMediaVia(ctx context.Context, relayAddr netip.AddrPort, dialer DatagramDialer, logger *slog.Logger) (*RelayMediaChannel, <-chan relay.TransportEvent, error) {
	if dialer != nil {
		flow, err := dialer.Dial(ctx, relayAddr)
		if err != nil {
			return nil, nil, dialerFailure(err)
		}
		return startRelayMedia(ctx, flow, relayAddr, dialer, logger)
	}
	socket, err := dialUDP(ctx, relayAddr)
	if err != nil {
		return nil, nil, err
	}
	return startRelayMedia(ctx, socket, relayAddr, nil, logger)
}

func startRelayMedia(ctx context.Context, socket Datagram, relayAddr netip.AddrPort, dialer DatagramDialer, logger *slog.Logger) (*RelayMediaChannel, <-chan relay.TransportEvent, error) {
	localAddr, err := socket.LocalAddr()
	if err != nil {
		socket.Close()
		return nil, nil, &NativeRelayError{Kind: ErrLocalAddress, Err: err}
	}
	stack, err := connectStack(localAddr, relayAddr, time.Now())
	if err != nil {
		socket.Close()
		return nil, nil, err
	}
	stack.logger = logger
	ch := newDriverChannels()
	driverCtx, abort := context.WithCancel(context.Background())
	go relayDriver(driverCtx, socket, stack, ch, logger)
	channel := &RelayMediaChannel{
		outbound: ch.outbound,
		finished: ch.finished,
		abortFn:  abort,
		dialer:   dialer,
		logger:   logger,
	}
	runtime.AddCleanup(channel, func(abort context.CancelFunc) { abort() }, abort)
	select {
	case err, ok := <-ch.open:
		if !ok {
			channel.abort()
			return nil, nil, &NativeRelayError{Kind: ErrDriverStopped}
		}
		if err != nil {
			channel.abort()
			return nil, nil, handshakeError(err.Error())
		}
		return channel, ch.events, nil
	case <-ctx.Done():
		channel.abort()
		return nil, nil, context.Cause(ctx)
	}
}

func (c *RelayMediaChannel) abort() {
	c.mu.Lock()
	abort := c.abortFn
	c.abortFn = nil
	c.mu.Unlock()
	if abort != nil {
		abort()
	}
}

func (c *RelayMediaChannel) Send(ctx context.Context, data []byte) error {
	packet := append([]byte(nil), data...)
	err := c.outbound.TrySend(packet)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, engine.ErrMailboxFull):
		if media.ClassifyRelayPacket(packet) == media.RelayPacketStun {
			if serr := c.outbound.Send(ctx, packet); serr != nil {
				if errors.Is(serr, engine.ErrMailboxClosed) {
					return relay.NewTransportError(relay.ErrClosed, netip.AddrPort{})
				}
				return relay.AdapterError(serr)
			}
		}
		return nil
	default:
		return relay.NewTransportError(relay.ErrClosed, netip.AddrPort{})
	}
}

func (c *RelayMediaChannel) Disconnect(ctx context.Context) {
	c.outbound.Close()
	timer := time.NewTimer(relayDisconnectTimeout)
	select {
	case <-c.finished:
	case <-timer.C:
	case <-ctx.Done():
	}
	timer.Stop()
	c.abort()
}

func (c *RelayMediaChannel) Reconnect(ctx context.Context, endpoint netip.AddrPort) (relay.Transport, <-chan relay.TransportEvent, error) {
	return (&RelayMediaChannelFactory{addr: endpoint, dialer: c.dialer, logger: c.logger}).Connect(ctx)
}
