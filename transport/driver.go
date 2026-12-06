package transport

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/netip"
	"time"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/relay"
)

const (
	relayEventCap          = 256
	relaySendCap           = 256
	relayDatagramBuf       = 8192
	relaySCTPMaxMessage    = 65536
	relayConnectTimeout    = 12 * time.Second
	relayStunHold          = 100 * time.Millisecond
	relayDisconnectTimeout = 2 * time.Second
)

type readResult struct {
	data []byte
	err  error
}

type driverChannels struct {
	outbound *engine.Mailbox[[]byte]
	events   chan relay.TransportEvent
	finished chan struct{}
	open     chan error
}

func newDriverChannels() driverChannels {
	return driverChannels{
		outbound: engine.NewBoundedMailbox[[]byte](relaySendCap),
		events:   make(chan relay.TransportEvent, relayEventCap),
		finished: make(chan struct{}),
		open:     make(chan error, 1),
	}
}

var closedSignal = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

func relayDriver(ctx context.Context, socket Datagram, stack *relayStack, ch driverChannels, logger *slog.Logger) {
	defer close(ch.finished)
	defer close(ch.open)
	defer close(ch.events)
	local, stop := context.WithCancel(ctx)
	defer stop()
	defer socket.Close()

	reads := make(chan readResult)
	go func() {
		buf := make([]byte, relayDatagramBuf)
		for {
			n, err := socket.Recv(buf)
			var r readResult
			if err != nil {
				r.err = err
			} else {
				r.data = append([]byte(nil), buf[:n]...)
			}
			select {
			case reads <- r:
			case <-local.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()

	sendReq := make(chan [][]byte)
	sendDone := make(chan error, 1)
	go func() {
		for {
			select {
			case batch := <-sendReq:
				var err error
				for _, d := range batch {
					if err = socket.Send(d); err != nil {
						break
					}
				}
				select {
				case sendDone <- err:
				case <-local.Done():
					return
				}
			case <-local.Done():
				return
			}
		}
	}()

	tally := newInboundTally(stack.remote)
	defer tally.report(logger)
	announced := false
	var droppedInbound uint32
	hungUp := false
	saidGoodbye := false
	unsent := false
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()

	for {
		if !unsent {
			var batch [][]byte
			for {
				d, ok := stack.pollTransmit()
				if !ok {
					break
				}
				batch = append(batch, d)
			}
			if len(batch) > 0 {
				select {
				case sendReq <- batch:
					unsent = true
				case <-ctx.Done():
					return
				}
			}
		}
		for {
			packet, ok := stack.pollInbound()
			if !ok {
				break
			}
			tally.count(packet)
			if !deliver(ctx, ch.events, packet, &droppedInbound) {
				return
			}
		}
		if !announced && stack.isOpen() {
			announced = true
			select {
			case ch.open <- nil:
			default:
			}
			select {
			case ch.events <- relay.ConnectedEvent():
			default:
			}
		}
		if hungUp && !saidGoodbye && !unsent && !stack.hasUnackedMedia() {
			stack.close(time.Now())
			saidGoodbye = true
			continue
		}
		if saidGoodbye && !unsent {
			select {
			case ch.events <- relay.DisconnectedEvent(relay.DisconnectReason{Kind: relay.DisconnectClosed}):
			default:
			}
			return
		}

		var timeout <-chan time.Time
		if deadline, ok := stack.pollTimeout(); ok {
			timer.Reset(time.Until(deadline))
			timeout = timer.C
		}
		var queued <-chan struct{}
		if !unsent && !hungUp {
			queued = ch.outbound.Changed()
			if ch.outbound.Len() > 0 || ch.outbound.IsClosed() {
				queued = closedSignal
			}
		}
		var step error
		select {
		case <-ctx.Done():
			return
		case r := <-reads:
			if r.err != nil {
				step = stackFailed("relay socket recv: " + r.err.Error())
			} else if err := stack.handleDatagram(time.Now(), r.data); err != nil {
				step = err
			}
		case <-queued:
			packet, err := ch.outbound.TryRecv()
			switch {
			case err == nil:
				if werr := stack.writeMedia(time.Now(), packet); werr != nil {
					step = werr
				}
			case errors.Is(err, engine.ErrMailboxClosed):
				hungUp = true
			}
		case <-timeout:
			timeout = nil
			if err := stack.handleTimeout(time.Now()); err != nil {
				step = err
			}
		case err := <-sendDone:
			unsent = false
			if err != nil {
				step = stackFailed("relay socket send: " + err.Error())
			}
		}
		if timeout != nil {
			timer.Stop()
		}

		if step != nil {
			if logger != nil {
				logger.Debug("voip: relay media channel ended: " + step.Error())
			}
			finish(ctx, ch.events, ch.open, announced, droppedInbound, disconnectReason(step))
			return
		}
	}
}

func disconnectReason(err error) relay.DisconnectReason {
	var se *stackError
	if errors.As(err, &se) {
		return se.reason()
	}
	return relay.DisconnectReason{Kind: relay.DisconnectReadError, Message: err.Error()}
}

type inboundTally struct {
	peer  netip.AddrPort
	stun  uint64
	rtp   uint64
	rtcp  uint64
	other uint64
}

func newInboundTally(peer netip.AddrPort) *inboundTally {
	return &inboundTally{peer: peer}
}

func saturatingInc(v *uint64) {
	if *v < math.MaxUint64 {
		*v++
	}
}

func (t *inboundTally) count(packet []byte) {
	kind := media.RelayPacketOther
	if unwrapped, err := media.UnwrapGroupForwardingPacket(packet); err == nil {
		kind = media.ClassifyRelayPacket(unwrapped.Payload)
	}
	switch kind {
	case media.RelayPacketStun:
		saturatingInc(&t.stun)
	case media.RelayPacketRTP:
		saturatingInc(&t.rtp)
	case media.RelayPacketRTCP:
		saturatingInc(&t.rtcp)
	default:
		saturatingInc(&t.other)
	}
}

func (t *inboundTally) message() string {
	counts := " received " + uitoa(t.rtp) + " RTP, " + uitoa(t.rtcp) + " RTCP, " + uitoa(t.stun) + " STUN and " + uitoa(t.other) + " other packets before decryption"
	if t.peer.IsValid() {
		return "voip: relay channel on " + t.peer.String() + counts
	}
	return "voip: relay channel" + counts
}

func (t *inboundTally) report(logger *slog.Logger) {
	if logger != nil {
		logger.Debug(t.message())
	}
}

func uitoa(v uint64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

func deliver(ctx context.Context, events chan<- relay.TransportEvent, packet []byte, dropped *uint32) bool {
	if ctx.Err() != nil {
		return false
	}
	kind := media.ClassifyRelayPacket(packet)
	if *dropped > 0 {
		select {
		case events <- relay.InboundDroppedEvent(*dropped):
			*dropped = 0
		default:
		}
	}
	event := relay.PacketEvent(packet)
	select {
	case events <- event:
		return true
	default:
	}
	if kind != media.RelayPacketStun {
		if *dropped < math.MaxUint32 {
			*dropped++
		}
		return true
	}
	hold := time.NewTimer(relayStunHold)
	defer hold.Stop()
	select {
	case events <- event:
		return true
	case <-hold.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func finish(ctx context.Context, events chan<- relay.TransportEvent, open chan<- error, announced bool, dropped uint32, reason relay.DisconnectReason) {
	if announced && dropped > 0 {
		select {
		case events <- relay.InboundDroppedEvent(dropped):
		case <-ctx.Done():
			return
		}
	}
	if announced {
		select {
		case events <- relay.DisconnectedEvent(reason):
		case <-ctx.Done():
		}
		return
	}
	select {
	case open <- errors.New(reason.String()):
	case <-ctx.Done():
	}
}
