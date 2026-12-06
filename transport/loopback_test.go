package transport

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/relay"
)

type peerSocket struct {
	conn  *net.UDPConn
	peer  netip.AddrPort
	first []byte
	mu    sync.Mutex
}

func (p *peerSocket) Send(b []byte) error {
	_, err := p.conn.WriteToUDPAddrPort(b, p.peer)
	return err
}

func (p *peerSocket) Recv(b []byte) (int, error) {
	p.mu.Lock()
	first := p.first
	p.first = nil
	p.mu.Unlock()
	if first != nil {
		return copy(b, first), nil
	}
	for {
		n, from, err := p.conn.ReadFromUDPAddrPort(b)
		if err != nil {
			return 0, err
		}
		if from == p.peer {
			return n, nil
		}
	}
}

func (p *peerSocket) LocalAddr() (netip.AddrPort, error) {
	return p.conn.LocalAddr().(*net.UDPAddr).AddrPort(), nil
}

func (p *peerSocket) Close() error {
	return p.conn.Close()
}

type acceptedRelay struct {
	outbound *engine.Mailbox[[]byte]
	events   <-chan relay.TransportEvent
	abort    context.CancelFunc
	finished chan struct{}
}

func listenLoopback(t *testing.T) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func udpAddr(conn *net.UDPConn) netip.AddrPort {
	return conn.LocalAddr().(*net.UDPAddr).AddrPort()
}

func acceptFirst(conn *net.UDPConn) (*peerSocket, error) {
	buf := make([]byte, relayDatagramBuf)
	n, from, err := conn.ReadFromUDPAddrPort(buf)
	if err != nil {
		return nil, err
	}
	return &peerSocket{conn: conn, peer: from, first: append([]byte(nil), buf[:n]...)}, nil
}

func acceptRelay(socket Datagram, remote netip.AddrPort) (*acceptedRelay, error) {
	local, _ := socket.LocalAddr()
	stack, err := acceptStack(local, remote)
	if err != nil {
		return nil, err
	}
	ch := newDriverChannels()
	ctx, abort := context.WithCancel(context.Background())
	go relayDriver(ctx, socket, stack, ch, nil)
	err, ok := <-ch.open
	if !ok || err != nil {
		abort()
		if err == nil {
			err = errors.New("relay driver stopped")
		}
		return nil, err
	}
	return &acceptedRelay{outbound: ch.outbound, events: ch.events, abort: abort, finished: ch.finished}, nil
}

type spawnedRelay struct {
	client netip.AddrPort
	relay  *acceptedRelay
	err    error
}

func spawnRelay(t *testing.T) (netip.AddrPort, <-chan spawnedRelay) {
	t.Helper()
	conn := listenLoopback(t)
	out := make(chan spawnedRelay, 1)
	go func() {
		socket, err := acceptFirst(conn)
		if err != nil {
			out <- spawnedRelay{err: err}
			return
		}
		r, err := acceptRelay(socket, socket.peer)
		out <- spawnedRelay{client: socket.peer, relay: r, err: err}
	}()
	t.Cleanup(func() { conn.Close() })
	return udpAddr(conn), out
}

func awaitRelay(t *testing.T, ch <-chan spawnedRelay) spawnedRelay {
	t.Helper()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("relay accept: %v", r.err)
		}
		t.Cleanup(r.relay.abort)
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("relay never accepted")
	}
	return spawnedRelay{}
}

func nextPacket(r *acceptedRelay) []byte {
	for ev := range r.events {
		switch ev.Kind {
		case relay.EventPacketReceived:
			return ev.Packet
		case relay.EventDisconnected:
			return nil
		}
	}
	return nil
}

func nextPacketWithin(t *testing.T, r *acceptedRelay, d time.Duration) []byte {
	t.Helper()
	p, ok := withTimeout(d, func() []byte { return nextPacket(r) })
	if !ok {
		t.Fatal("timed out waiting for the relay")
	}
	return p
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

type reorderControl struct {
	holdTarget atomic.Int64
	held       atomic.Int64
}

func runReorderingProxy(front *net.UDPConn, relayAddr netip.AddrPort, ctl *reorderControl) {
	back, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(relayAddr))
	if err != nil {
		return
	}
	defer back.Close()
	var clientMu sync.Mutex
	var client netip.AddrPort
	go func() {
		buf := make([]byte, relayDatagramBuf)
		for {
			n, err := back.Read(buf)
			if err != nil {
				return
			}
			clientMu.Lock()
			peer := client
			clientMu.Unlock()
			if peer.IsValid() {
				front.WriteToUDPAddrPort(buf[:n], peer)
			}
		}
	}()
	var captured [][]byte
	buf := make([]byte, relayDatagramBuf)
	for {
		n, peer, err := front.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		clientMu.Lock()
		client = peer
		clientMu.Unlock()
		if ctl.holdTarget.Load() == 0 {
			back.Write(buf[:n])
			continue
		}
		captured = append(captured, append([]byte(nil), buf[:n]...))
		ctl.held.Store(int64(len(captured)))
		if int64(len(captured)) >= ctl.holdTarget.Load() {
			ctl.holdTarget.Store(0)
			for i := len(captured) - 1; i >= 0; i-- {
				back.Write(captured[i])
			}
			captured = nil
		}
	}
}

func TestMediaChannelDeliversOutOfOrderArrivalsImmediately(t *testing.T) {
	const messages = 4
	relayConn := listenLoopback(t)
	defer relayConn.Close()
	relayAddr := udpAddr(relayConn)
	front := listenLoopback(t)
	defer front.Close()
	proxyAddr := udpAddr(front)

	order := make(chan byte, 16)
	go func() {
		socket, err := acceptFirst(relayConn)
		if err != nil {
			return
		}
		r, err := acceptRelay(socket, socket.peer)
		if err != nil {
			return
		}
		defer r.abort()
		for {
			p := nextPacket(r)
			if p == nil {
				return
			}
			order <- p[0]
		}
	}()
	ctl := &reorderControl{}
	go runReorderingProxy(front, relayAddr, ctl)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	chan_, _, err := ConnectRelayMedia(ctx, proxyAddr, nil)
	if err != nil {
		t.Fatalf("relay media connect through the proxy: %v", err)
	}
	ctl.holdTarget.Store(messages)
	for i := 0; i < messages; i++ {
		payload := make([]byte, 8)
		for j := range payload {
			payload[j] = byte(i)
		}
		if err := chan_.Send(ctx, payload); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return ctl.held.Load() > int64(i) }, "the proxy to capture the datagram just written")
	}
	var delivered []byte
	for i := 0; i < messages; i++ {
		select {
		case id := <-order:
			delivered = append(delivered, id)
		case <-time.After(5 * time.Second):
			t.Fatal("the relay must receive every released message")
		}
	}
	want := []byte{3, 2, 1, 0}
	if string(delivered) != string(want) {
		t.Fatalf("the relay must read the messages in arrival order, got %v", delivered)
	}
	chan_.Disconnect(ctx)
}

func TestConnectFailsWhenTheHandshakeNeverCompletes(t *testing.T) {
	junk := listenLoopback(t)
	defer junk.Close()
	go func() {
		buf := make([]byte, relayDatagramBuf)
		for {
			_, peer, err := junk.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			junk.WriteToUDPAddrPort(make32(0xff), peer)
		}
	}()
	type result struct {
		err error
	}
	r, ok := withTimeout(5*time.Second, func() result {
		_, _, err := ConnectRelayMedia(context.Background(), udpAddr(junk), nil)
		return result{err}
	})
	if !ok {
		t.Fatal("connect must fail inside the bound rather than park the caller")
	}
	if r.err == nil {
		t.Fatal("an endpoint that never completes the DTLS handshake must not yield a channel")
	}
}

func make32(b byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}

func TestHangingUpDoesNotWaitOnABackedUpEventQueue(t *testing.T) {
	relayAddr, relayCh := spawnRelay(t)
	ctx := context.Background()
	chan_, events, err := ConnectRelayMedia(ctx, relayAddr, nil)
	if err != nil {
		t.Fatalf("relay media connect: %v", err)
	}
	r := awaitRelay(t, relayCh).relay
	deadline := time.Now().Add(20 * time.Second)
	for len(events) < relayEventCap {
		if time.Now().After(deadline) {
			t.Fatal("the event queue never filled")
		}
		if err := r.outbound.Send(ctx, []byte{0x90, 0x78, 7, 7}); err != nil {
			t.Fatalf("relay writes into the open channel: %v", err)
		}
		runtime.Gosched()
	}
	hangUp := time.Now()
	chan_.Disconnect(ctx)
	if took := time.Since(hangUp); took >= relayDisconnectTimeout/2 {
		t.Fatalf("hanging up took %v, so the driver blocked on the full event queue", took)
	}
}

func TestARelayThatDisappearsDisconnectsTheChannel(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("relies on a connected UDP socket reporting ICMP unreachable")
	}
	relayAddr, relayCh := spawnRelay(t)
	ctx := context.Background()
	chan_, events, err := ConnectRelayMedia(ctx, relayAddr, nil)
	if err != nil {
		t.Fatalf("relay media connect: %v", err)
	}
	if ev := <-events; ev.Kind != relay.EventConnected {
		t.Fatalf("got %+v", ev)
	}
	r := awaitRelay(t, relayCh).relay
	r.abort()
	<-r.finished
	deadline := time.After(10 * time.Second)
	for {
		if chan_.Send(ctx, []byte{0x90, 0x78, 0, 0}) != nil {
			t.Fatal("the channel must end with a Disconnected event, not by the send failing")
		}
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatal("the channel must end with a Disconnected event, not by the event stream closing")
			}
			if ev.Kind == relay.EventDisconnected {
				return
			}
		case <-time.After(50 * time.Millisecond):
		case <-deadline:
			t.Fatal("a vanished relay must disconnect the channel inside the bound")
		}
	}
}
