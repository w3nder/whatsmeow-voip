package transport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/w3nder/whatsmeow-voip/relay"
)

type countingFlow struct {
	conn     *net.UDPConn
	sent     *atomic.Int64
	received *atomic.Int64
	onClose  func()
	once     sync.Once
}

func (f *countingFlow) Send(b []byte) error {
	_, err := f.conn.Write(b)
	if err == nil && f.sent != nil {
		f.sent.Add(1)
	}
	return err
}

func (f *countingFlow) Recv(b []byte) (int, error) {
	n, err := f.conn.Read(b)
	if err == nil && f.received != nil {
		f.received.Add(1)
	}
	return n, err
}

func (f *countingFlow) LocalAddr() (netip.AddrPort, error) {
	return udpAddr(f.conn), nil
}

func (f *countingFlow) Close() error {
	f.once.Do(func() {
		if f.onClose != nil {
			f.onClose()
		}
	})
	return f.conn.Close()
}

func dialLoopback(to netip.AddrPort) (*net.UDPConn, error) {
	return net.DialUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}, net.UDPAddrFromAddrPort(to))
}

type routingDialer struct {
	mu       sync.Mutex
	routes   map[netip.AddrPort]netip.AddrPort
	dialed   []netip.AddrPort
	locals   []netip.AddrPort
	sent     atomic.Int64
	received atomic.Int64
}

func sameAddrs(a, b []netip.AddrPort) bool {
	if len(a) != len(b) {
		return false
	}
	x := append([]netip.AddrPort(nil), a...)
	y := append([]netip.AddrPort(nil), b...)
	slices.SortFunc(x, netip.AddrPort.Compare)
	slices.SortFunc(y, netip.AddrPort.Compare)
	return slices.Equal(x, y)
}

func newRoutingDialer() *routingDialer {
	return &routingDialer{routes: map[netip.AddrPort]netip.AddrPort{}}
}

func (d *routingDialer) route(relayAddr, to netip.AddrPort) {
	d.mu.Lock()
	d.routes[relayAddr] = to
	d.mu.Unlock()
}

func (d *routingDialer) dialedList() []netip.AddrPort {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]netip.AddrPort(nil), d.dialed...)
}

func (d *routingDialer) localList() []netip.AddrPort {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]netip.AddrPort(nil), d.locals...)
}

func (d *routingDialer) Dial(_ context.Context, relayAddr netip.AddrPort) (Datagram, error) {
	d.mu.Lock()
	d.dialed = append(d.dialed, relayAddr)
	to, ok := d.routes[relayAddr]
	d.mu.Unlock()
	if !ok {
		return nil, relay.AdapterError(fmt.Errorf("no route to %s", relayAddr))
	}
	conn, err := dialLoopback(to)
	if err != nil {
		return nil, relay.AdapterError(err)
	}
	d.mu.Lock()
	d.locals = append(d.locals, udpAddr(conn))
	d.mu.Unlock()
	return &countingFlow{conn: conn, sent: &d.sent, received: &d.received}, nil
}

func roundTrip(t *testing.T, chan_ relay.Transport, events <-chan relay.TransportEvent, r *acceptedRelay) {
	t.Helper()
	ctx := context.Background()
	if err := chan_.Send(ctx, []byte{0x90, 0x78, 1, 1}); err != nil {
		t.Fatalf("client writes into the open channel: %v", err)
	}
	if got := nextPacketWithin(t, r, 5*time.Second); !bytes.Equal(got, []byte{0x90, 0x78, 1, 1}) {
		t.Fatalf("the relay reads what the client wrote, got %v", got)
	}
	if err := r.outbound.Send(ctx, []byte{0x90, 0x78, 2, 2}); err != nil {
		t.Fatalf("relay writes into the open channel: %v", err)
	}
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatal("client event stream closed")
			}
			switch ev.Kind {
			case relay.EventPacketReceived:
				if !bytes.Equal(ev.Packet, []byte{0x90, 0x78, 2, 2}) {
					t.Fatalf("the client reads what the relay wrote, got %v", ev.Packet)
				}
				return
			case relay.EventDisconnected:
				t.Fatalf("channel ended before the relay's packet arrived: %v", ev.Reason)
			}
		case <-timeout:
			t.Fatal("the relay's packet never arrived")
		}
	}
}

func TestEveryCandidateAndAllMediaGoThroughTheDialer(t *testing.T) {
	relayAddr, relayCh := spawnRelay(t)
	advertised := netip.MustParseAddrPort("192.0.2.1:3478")
	dialer := newRoutingDialer()
	dialer.route(advertised, relayAddr)
	ctx := context.Background()
	chan_, events, err := NewRelayMediaChannelFactory(advertised).WithDialer(dialer).Connect(ctx)
	if err != nil {
		t.Fatalf("relay connect through the dialer: %v", err)
	}
	spawned := awaitRelay(t, relayCh)
	if got := dialer.dialedList(); !sameAddrs(got, dialCandidates(advertised)) {
		t.Fatalf("both candidates are dialled through the hook: %v", got)
	}
	if got := dialer.localList(); !reflect.DeepEqual(got, []netip.AddrPort{spawned.client}) {
		t.Fatalf("the relay only ever hears from the socket the dialer opened: %v vs %v", got, spawned.client)
	}
	roundTrip(t, chan_, events, spawned.relay)
	if dialer.sent.Load() == 0 {
		t.Fatal("nothing was sent through the dialer")
	}
	if dialer.received.Load() == 0 {
		t.Fatal("nothing was received through the dialer")
	}
	chan_.Disconnect(ctx)
}

func TestReconnectDialsTheNewRelayThroughTheSameDialer(t *testing.T) {
	firstAddr, firstCh := spawnRelay(t)
	secondAddr, secondCh := spawnRelay(t)
	first := netip.MustParseAddrPort("192.0.2.1:3480")
	second := netip.MustParseAddrPort("192.0.2.2:3480")
	dialer := newRoutingDialer()
	dialer.route(first, firstAddr)
	dialer.route(second, secondAddr)
	ctx := context.Background()
	chan_, _, err := NewRelayMediaChannelFactory(first).WithDialer(dialer).Connect(ctx)
	if err != nil {
		t.Fatalf("first relay connect: %v", err)
	}
	awaitRelay(t, firstCh)
	sentBefore := dialer.sent.Load()
	receivedBefore := dialer.received.Load()
	moved, movedEvents, err := chan_.Reconnect(ctx, second)
	if err != nil {
		t.Fatalf("reconnect through the dialer: %v", err)
	}
	spawned := awaitRelay(t, secondCh)
	if got := dialer.dialedList(); !reflect.DeepEqual(got, []netip.AddrPort{first, second}) {
		t.Fatalf("got %v", got)
	}
	locals := dialer.localList()
	if locals[len(locals)-1] != spawned.client {
		t.Fatal("the new relay only hears from the dialer's new socket")
	}
	roundTrip(t, moved, movedEvents, spawned.relay)
	if dialer.sent.Load() <= sentBefore || dialer.received.Load() <= receivedBefore {
		t.Fatal("the moved channel must use the dialer")
	}
	chan_.Disconnect(ctx)
	moved.Disconnect(ctx)
}

func TestARefusingDialerFailsTheConnectWithoutADirectDial(t *testing.T) {
	relayConn := listenLoopback(t)
	defer relayConn.Close()
	relayAddr := udpAddr(relayConn)
	dialer := newRoutingDialer()
	type result struct {
		err error
	}
	r, ok := withTimeout(5*time.Second, func() result {
		_, _, err := NewRelayMediaChannelFactory(relayAddr).WithDialer(dialer).Connect(context.Background())
		return result{err}
	})
	if !ok {
		t.Fatal("a refused dial must fail at once, not run out the connect timeout")
	}
	if r.err == nil {
		t.Fatal("a refusing dialer must not yield a channel")
	}
	want := fmt.Sprintf("%s: datagram dialer: no route to %s", relayAddr, relayAddr)
	if !strings.Contains(r.err.Error(), want) {
		t.Fatalf("the error names the relay and keeps the dialer's reason, got: %v", r.err)
	}
	if got := dialer.dialedList(); !sameAddrs(got, dialCandidates(relayAddr)) {
		t.Fatalf("got %v", got)
	}
	relayConn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	buf := make([]byte, relayDatagramBuf)
	if _, _, err := relayConn.ReadFromUDPAddrPort(buf); err == nil {
		t.Fatal("nothing may reach the relay outside the dialer")
	}
}

type census struct {
	started atomic.Int64
	live    atomic.Int64
}

func (c *census) alive() func() {
	c.started.Add(1)
	c.live.Add(1)
	var once sync.Once
	return func() { once.Do(func() { c.live.Add(-1) }) }
}

type answerKind int

const (
	answerNever answerKind = iota
	answerSilently
	answerVia
)

type answer struct {
	kind answerKind
	to   netip.AddrPort
}

func (a answer) String() string {
	switch a.kind {
	case answerNever:
		return "Never"
	case answerSilently:
		return "Silently"
	}
	return "Via(" + a.to.String() + ")"
}

type silentFlow struct {
	release func()
	closed  chan struct{}
	once    sync.Once
}

func (f *silentFlow) Send(b []byte) error {
	return nil
}

func (f *silentFlow) Recv(b []byte) (int, error) {
	<-f.closed
	return 0, net.ErrClosed
}

func (f *silentFlow) LocalAddr() (netip.AddrPort, error) {
	return netip.MustParseAddrPort("127.0.0.1:9"), nil
}

func (f *silentFlow) Close() error {
	f.once.Do(func() {
		close(f.closed)
		f.release()
	})
	return nil
}

type instrumentedDialer struct {
	answers map[netip.AddrPort]answer
	dials   census
	flows   census
}

func (d *instrumentedDialer) Dial(ctx context.Context, relayAddr netip.AddrPort) (Datagram, error) {
	done := d.dials.alive()
	defer done()
	a, ok := d.answers[relayAddr]
	if !ok {
		return nil, relay.AdapterError(fmt.Errorf("no route to %s", relayAddr))
	}
	switch a.kind {
	case answerNever:
		<-ctx.Done()
		return nil, relay.AdapterError(ctx.Err())
	case answerSilently:
		return &silentFlow{release: d.flows.alive(), closed: make(chan struct{})}, nil
	}
	conn, err := dialLoopback(a.to)
	if err != nil {
		return nil, relay.AdapterError(err)
	}
	return &countingFlow{conn: conn, onClose: d.flows.alive()}, nil
}

func TestALosingCandidateLeavesNoDialOrFlowBehind(t *testing.T) {
	advertised := netip.MustParseAddrPort("192.0.2.1:3478")
	webClient := netip.AddrPortFrom(advertised.Addr(), relay.WebClientRelayPort)
	for _, tc := range []struct {
		loser  netip.AddrPort
		answer answer
	}{
		{advertised, answer{kind: answerNever}},
		{advertised, answer{kind: answerSilently}},
		{webClient, answer{kind: answerNever}},
		{webClient, answer{kind: answerSilently}},
	} {
		winner := advertised
		if tc.loser == advertised {
			winner = webClient
		}
		relayAddr, relayCh := spawnRelay(t)
		dialer := &instrumentedDialer{answers: map[netip.AddrPort]answer{
			winner:   {kind: answerVia, to: relayAddr},
			tc.loser: tc.answer,
		}}
		ctx := context.Background()
		chan_, events, err := NewRelayMediaChannelFactory(advertised).WithDialer(dialer).Connect(ctx)
		if err != nil {
			t.Fatalf("relay connect with the losing candidate left hanging: %v", err)
		}
		spawned := awaitRelay(t, relayCh)
		if got := dialer.dials.started.Load(); got != 2 {
			t.Fatalf("both candidates are dialled, got %d", got)
		}
		if got := dialer.dials.live.Load(); got != 0 {
			t.Fatalf("no dial outlives the race; the loser %s answered %s", tc.loser, tc.answer)
		}
		opened := int64(1)
		if tc.answer.kind == answerSilently {
			opened = 2
		}
		if got := dialer.flows.started.Load(); got != opened {
			t.Fatalf("every candidate that completed its dial opened a flow, got %d", got)
		}
		waitFor(t, func() bool { return dialer.flows.live.Load() == 1 }, "every flow but the winner's to be dropped")
		roundTrip(t, chan_, events, spawned.relay)
		chan_.Disconnect(ctx)
		waitFor(t, func() bool { return dialer.flows.live.Load() == 0 }, "the winner's flow to be dropped after the hang-up")
	}
}

func TestAConnectTimeoutDropsEveryPendingDialAndFlow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		advertised := netip.MustParseAddrPort("192.0.2.1:3478")
		dialer := &instrumentedDialer{answers: map[netip.AddrPort]answer{
			advertised: {kind: answerNever},
			netip.AddrPortFrom(advertised.Addr(), relay.WebClientRelayPort): {kind: answerSilently},
		}}
		started := time.Now()
		type result struct {
			err error
		}
		r, ok := withTimeout(relayConnectTimeout+3*time.Second, func() result {
			_, _, err := NewRelayMediaChannelFactory(advertised).WithDialer(dialer).Connect(context.Background())
			return result{err}
		})
		if !ok {
			t.Fatal("connect must give up at its own timeout, not park the caller")
		}
		took := time.Since(started)
		if r.err == nil {
			t.Fatal("a connect nothing answered must not yield a channel")
		}
		if !strings.Contains(r.err.Error(), "relay connect timed out") {
			t.Fatalf("the connect ends on its timeout, got: %v", r.err)
		}
		if took < relayConnectTimeout {
			t.Fatalf("the connect gave up after %v", took)
		}
		if got := dialer.dials.started.Load(); got != 2 {
			t.Fatalf("both candidates are dialled, got %d", got)
		}
		if got := dialer.flows.started.Load(); got != 1 {
			t.Fatalf("the web-client candidate opened its silent flow, got %d", got)
		}
		if got := dialer.dials.live.Load(); got != 0 {
			t.Fatal("the dial that never completed is dropped with the connect")
		}
		synctest.Wait()
		if got := dialer.flows.live.Load(); got != 0 {
			t.Fatal("the silent flow must be dropped after the timeout")
		}
	})
}

type sendGate struct {
	mu      sync.Mutex
	holding bool
	release chan struct{}
	held    atomic.Int64
}

func newSendGate() *sendGate {
	return &sendGate{release: make(chan struct{})}
}

func (g *sendGate) hold() {
	g.mu.Lock()
	if !g.holding {
		g.holding = true
		g.release = make(chan struct{})
	}
	g.mu.Unlock()
}

func (g *sendGate) open() {
	g.mu.Lock()
	if g.holding {
		g.holding = false
		close(g.release)
	}
	g.mu.Unlock()
}

type gatedFlow struct {
	conn   *net.UDPConn
	gate   *sendGate
	closed chan struct{}
	once   sync.Once
}

func (f *gatedFlow) Send(b []byte) error {
	f.gate.mu.Lock()
	holding := f.gate.holding
	release := f.gate.release
	f.gate.mu.Unlock()
	if holding {
		f.gate.held.Add(1)
		select {
		case <-release:
		case <-f.closed:
			return net.ErrClosed
		}
	}
	_, err := f.conn.Write(b)
	return err
}

func (f *gatedFlow) Recv(b []byte) (int, error) {
	return f.conn.Read(b)
}

func (f *gatedFlow) LocalAddr() (netip.AddrPort, error) {
	return udpAddr(f.conn), nil
}

func (f *gatedFlow) Close() error {
	f.once.Do(func() { close(f.closed) })
	return f.conn.Close()
}

type gatedDialer struct {
	to   netip.AddrPort
	gate *sendGate
}

func (d *gatedDialer) Dial(_ context.Context, _ netip.AddrPort) (Datagram, error) {
	conn, err := dialLoopback(d.to)
	if err != nil {
		return nil, relay.AdapterError(err)
	}
	return &gatedFlow{conn: conn, gate: d.gate, closed: make(chan struct{})}, nil
}

func nextClientPacket(t *testing.T, events <-chan relay.TransportEvent) []byte {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatal("client event stream closed")
			}
			switch ev.Kind {
			case relay.EventPacketReceived:
				return ev.Packet
			case relay.EventDisconnected:
				t.Fatalf("channel ended while its send was held: %v", ev.Reason)
			}
		case <-timeout:
			t.Fatal("the driver kept reading while its send was held")
		}
	}
}

func TestASendTheFlowHoldsBackDoesNotStallTheDriver(t *testing.T) {
	relayAddr, relayCh := spawnRelay(t)
	gate := newSendGate()
	ctx := context.Background()
	chan_, events, err := NewRelayMediaChannelFactory(netip.MustParseAddrPort("192.0.2.1:3480")).WithDialer(&gatedDialer{to: relayAddr, gate: gate}).Connect(ctx)
	if err != nil {
		t.Fatalf("relay connect through the dialer: %v", err)
	}
	r := awaitRelay(t, relayCh).relay
	gate.hold()
	if err := chan_.Send(ctx, []byte{0x90, 0x78, 1, 1}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return gate.held.Load() > 0 }, "the driver to offer its datagram to the held flow")
	if err := r.outbound.Send(ctx, []byte{0x90, 0x78, 2, 2}); err != nil {
		t.Fatal(err)
	}
	if got := nextClientPacket(t, events); !bytes.Equal(got, []byte{0x90, 0x78, 2, 2}) {
		t.Fatalf("got %v", got)
	}
	gate.open()
	if got := nextPacketWithin(t, r, 5*time.Second); !bytes.Equal(got, []byte{0x90, 0x78, 1, 1}) {
		t.Fatalf("the held datagram goes out once the flow takes it, got %v", got)
	}
	chan_.Disconnect(ctx)
}

func TestAHeldSendLeavesMediaInTheBoundedQueue(t *testing.T) {
	relayAddr, relayCh := spawnRelay(t)
	gate := newSendGate()
	ctx := context.Background()
	chan_, _, err := connectRelayMediaVia(ctx, netip.MustParseAddrPort("192.0.2.1:3480"), &gatedDialer{to: relayAddr, gate: gate}, nil)
	if err != nil {
		t.Fatalf("relay connect through the dialer: %v", err)
	}
	awaitRelay(t, relayCh)
	gate.hold()
	if err := chan_.Send(ctx, []byte{0x90, 0x78, 1, 1}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return gate.held.Load() > 0 }, "the driver to offer its datagram to the held flow")
	for i := 0; i < 2*relaySendCap; i++ {
		if err := chan_.Send(ctx, []byte{0x90, 0x78, 3, 3}); err != nil {
			t.Fatalf("a full queue drops media rather than failing the send: %v", err)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if got := chan_.outbound.Len(); got != relaySendCap {
		t.Fatalf("nothing is taken off the queue while a datagram is held, len %d", got)
	}
	gate.open()
	chan_.Disconnect(ctx)
}

func mediaPacket(n uint16) []byte {
	return []byte{0x90, 0x78, byte(n >> 8), byte(n)}
}

func TestAHangUpBehindHeldMediaDrainsTheQueueBeforeGoodbye(t *testing.T) {
	relayAddr, relayCh := spawnRelay(t)
	gate := newSendGate()
	ctx := context.Background()
	chan_, _, err := connectRelayMediaVia(ctx, netip.MustParseAddrPort("192.0.2.1:3480"), &gatedDialer{to: relayAddr, gate: gate}, nil)
	if err != nil {
		t.Fatalf("relay connect through the dialer: %v", err)
	}
	r := awaitRelay(t, relayCh).relay
	received := make(chan [][]byte, 1)
	go func() {
		var got [][]byte
		for {
			p := nextPacket(r)
			if p == nil {
				break
			}
			got = append(got, p)
		}
		received <- got
	}()

	gate.hold()
	if err := chan_.Send(ctx, mediaPacket(0)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return gate.held.Load() > 0 }, "the driver to offer its datagram to the held flow")
	for n := uint16(1); n <= relaySendCap; n++ {
		if err := chan_.Send(ctx, mediaPacket(n)); err != nil {
			t.Fatal(err)
		}
	}
	if got := chan_.outbound.Len(); got != relaySendCap {
		t.Fatalf("the outbound queue is full behind the held datagram, len %d", got)
	}

	started := time.Now()
	hungUp := make(chan struct{})
	go func() {
		chan_.Disconnect(ctx)
		close(hungUp)
	}()
	waitFor(t, chan_.outbound.IsClosed, "disconnect to close the outbound queue")
	time.Sleep(100 * time.Millisecond)
	select {
	case <-hungUp:
		t.Fatal("disconnect waits for the held media rather than abandoning it")
	default:
	}
	if got := chan_.outbound.Len(); got != relaySendCap {
		t.Fatalf("closing the queue for the hang-up keeps the media already in it, len %d", got)
	}

	gate.open()
	var got [][]byte
	select {
	case got = <-received:
	case <-time.After(relayDisconnectTimeout):
		t.Fatal("the relay sees the channel close once the queue has drained")
	}
	if len(got) != relaySendCap+1 {
		t.Fatalf("the relay reads the held datagram and every queued packet before the close, got %d", len(got))
	}
	for n := range got {
		if !bytes.Equal(got[n], mediaPacket(uint16(n))) {
			t.Fatalf("the relay reads the held datagram first, then the queued packets in order; %d is %v", n, got[n])
		}
	}
	<-hungUp
	if time.Since(started) >= relayDisconnectTimeout {
		t.Fatal("disconnect returns once the queue has drained and the goodbye is out, not at its deadline")
	}
}

func TestAHangUpHeldByTheFlowStillSaysGoodbye(t *testing.T) {
	relayAddr, relayCh := spawnRelay(t)
	gate := newSendGate()
	ctx := context.Background()
	chan_, _, err := NewRelayMediaChannelFactory(netip.MustParseAddrPort("192.0.2.1:3480")).WithDialer(&gatedDialer{to: relayAddr, gate: gate}).Connect(ctx)
	if err != nil {
		t.Fatalf("relay connect through the dialer: %v", err)
	}
	r := awaitRelay(t, relayCh).relay
	gate.hold()
	started := time.Now()
	hungUp := make(chan struct{})
	go func() {
		chan_.Disconnect(ctx)
		close(hungUp)
	}()
	waitFor(t, func() bool { return gate.held.Load() > 0 }, "the driver to offer its goodbye to the held flow")
	time.Sleep(100 * time.Millisecond)
	select {
	case <-hungUp:
		t.Fatal("the driver waits for the held goodbye")
	default:
	}
	gate.open()
	if got := nextPacketWithin(t, r, time.Second); got != nil {
		t.Fatalf("the relay sees the channel close, with no media in between, got %v", got)
	}
	<-hungUp
	if time.Since(started) >= relayDisconnectTimeout {
		t.Fatal("disconnect returns once the goodbye is out, not at its deadline")
	}
}

func TestAHeldGoodbyeDoesNotSpinTheDriver(t *testing.T) {
	relayAddr, relayCh := spawnRelay(t)
	gate := newSendGate()
	ctx := context.Background()
	chan_, _, err := NewRelayMediaChannelFactory(netip.MustParseAddrPort("192.0.2.1:3480")).WithDialer(&gatedDialer{to: relayAddr, gate: gate}).Connect(ctx)
	if err != nil {
		t.Fatalf("relay connect through the dialer: %v", err)
	}
	r := awaitRelay(t, relayCh).relay
	gate.hold()
	hungUp := make(chan struct{})
	go func() {
		chan_.Disconnect(ctx)
		close(hungUp)
	}()
	waitFor(t, func() bool { return gate.held.Load() > 0 }, "the driver to offer its goodbye to the held flow")
	time.Sleep(1500 * time.Millisecond)
	if offers := gate.held.Load(); offers >= 50 {
		t.Fatalf("the held goodbye was offered %d times: the driver is spinning", offers)
	}
	gate.open()
	if got := nextPacketWithin(t, r, time.Second); got != nil {
		t.Fatalf("the relay sees the channel close after the held goodbye, got %v", got)
	}
	<-hungUp
}

func TestTheDialErrorIsAnAdapterError(t *testing.T) {
	_, _, err := NewRelayMediaChannelFactory(netip.MustParseAddrPort("192.0.2.9:3480")).WithDialer(newRoutingDialer()).Connect(context.Background())
	var te *relay.TransportError
	if !errors.As(err, &te) || te.Kind != relay.ErrAdapter {
		t.Fatalf("got %v", err)
	}
	var ne *NativeRelayError
	if !errors.As(err, &ne) || ne.Kind != ErrAllCandidatesFailed {
		t.Fatalf("got %v", err)
	}
}
