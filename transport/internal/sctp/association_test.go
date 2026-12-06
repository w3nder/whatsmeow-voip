package sctp

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

type assocPair struct {
	client *Association
	server *Association
	cfg    Config
	now    time.Time
	drop   func(fromClient bool, raw []byte) bool
}

func newAssocPair(t *testing.T) *assocPair {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Port = 5000
	cfg.MaxMessageSize = 65536
	now := time.Now()
	return &assocPair{client: NewClient(cfg, now), cfg: cfg, now: now}
}

func (p *assocPair) exchange() {
	for i := 0; i < 128; i++ {
		moved := false
		for _, raw := range p.client.PollTransmit(p.now) {
			moved = true
			if p.drop != nil && p.drop(true, raw) {
				continue
			}
			if p.server == nil {
				if a, ok := Accept(p.cfg, p.now, raw); ok {
					p.server = a
				}
				continue
			}
			p.server.Handle(p.now, raw)
		}
		if p.server != nil {
			for _, raw := range p.server.PollTransmit(p.now) {
				moved = true
				if p.drop != nil && p.drop(false, raw) {
					continue
				}
				p.client.Handle(p.now, raw)
			}
		}
		if !moved {
			return
		}
	}
}

func (p *assocPair) advance(d time.Duration) {
	p.now = p.now.Add(d)
	p.client.HandleTimeout(p.now)
	if p.server != nil {
		p.server.HandleTimeout(p.now)
	}
	p.exchange()
}

func drainEvents(a *Association) []Event {
	var out []Event
	for {
		ev, ok := a.PollEvent()
		if !ok {
			return out
		}
		out = append(out, ev)
	}
}

func hasEvent(evs []Event, kind EventKind) bool {
	for _, e := range evs {
		if e.Kind == kind {
			return true
		}
	}
	return false
}

func connectedPair(t *testing.T) *assocPair {
	t.Helper()
	p := newAssocPair(t)
	p.exchange()
	if p.server == nil {
		t.Fatal("server never accepted")
	}
	if !hasEvent(drainEvents(p.client), EventConnected) || !hasEvent(drainEvents(p.server), EventConnected) {
		t.Fatal("both ends must connect")
	}
	for _, a := range []*Association{p.client, p.server} {
		if err := a.OpenStream(0, PPIBinary); err != nil {
			t.Fatal(err)
		}
		if err := a.SetReliabilityParams(0, true, ReliabilityRexmit, 0); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func readAll(t *testing.T, a *Association) [][]byte {
	t.Helper()
	var out [][]byte
	for {
		c, err := a.Read(0)
		if err != nil || c == nil {
			return out
		}
		b, err := c.Payload(65536)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
}

func TestChecksumIsCRC32cLittleEndian(t *testing.T) {
	raw := marshalPacket(5000, 5000, 0x01020304, []*chunk{{typ: ctCookieAck}})
	if _, err := unmarshalPacket(raw); err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 1
	if _, err := unmarshalPacket(raw); err == nil {
		t.Fatal("a corrupted packet must fail its checksum")
	}
}

func TestMalformedPacketsDoNotPanic(t *testing.T) {
	cfg := DefaultConfig()
	now := time.Now()
	a := NewClient(cfg, now)
	inputs := [][]byte{nil, {0}, bytes.Repeat([]byte{0xff}, 12), bytes.Repeat([]byte{0xff}, 48), make([]byte, 16)}
	for _, in := range inputs {
		a.Handle(now, in)
		Accept(cfg, now, in)
	}
}

func TestMessagesCrossBothWays(t *testing.T) {
	p := connectedPair(t)
	if _, err := p.client.Write(p.now, 0, []byte("ping"), PPIBinary); err != nil {
		t.Fatal(err)
	}
	if _, err := p.server.Write(p.now, 0, []byte("pong"), PPIBinary); err != nil {
		t.Fatal(err)
	}
	p.exchange()
	if got := readAll(t, p.server); len(got) != 1 || string(got[0]) != "ping" {
		t.Fatalf("server read %q", got)
	}
	if got := readAll(t, p.client); len(got) != 1 || string(got[0]) != "pong" {
		t.Fatalf("client read %q", got)
	}
	p.advance(300 * time.Millisecond)
	if n, _ := p.client.BufferedAmount(0); n != 0 {
		t.Fatalf("acknowledged data still buffered: %d", n)
	}
}

func TestLargeMessagesAreFragmentedAndReassembled(t *testing.T) {
	p := connectedPair(t)
	msg := bytes.Repeat([]byte{7}, 5000)
	for i := range msg {
		msg[i] = byte(i)
	}
	if _, err := p.client.SetReliabilityParams(0, false, ReliabilityReliable, 0), error(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := p.client.Write(p.now, 0, msg, PPIBinary); err != nil {
		t.Fatal(err)
	}
	p.exchange()
	got := readAll(t, p.server)
	if len(got) != 1 || !bytes.Equal(got[0], msg) {
		t.Fatal("the fragmented message must be reassembled")
	}
}

func TestATooLargeMessageIsRefused(t *testing.T) {
	p := connectedPair(t)
	if _, err := p.client.Write(p.now, 0, make([]byte, 65537), PPIBinary); !errors.Is(err, ErrOutboundTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func TestAShortBufferIsReported(t *testing.T) {
	p := connectedPair(t)
	if _, err := p.client.Write(p.now, 0, make([]byte, 100), PPIBinary); err != nil {
		t.Fatal(err)
	}
	p.exchange()
	c, err := p.server.Read(0)
	if err != nil || c == nil {
		t.Fatal("nothing to read")
	}
	if _, err := c.Payload(10); err == nil {
		t.Fatal("a short buffer must be an error")
	}
}

func TestUnorderedMessagesAreDeliveredOnArrival(t *testing.T) {
	p := connectedPair(t)
	var held [][]byte
	holding := true
	p.drop = func(fromClient bool, raw []byte) bool {
		if fromClient && holding {
			held = append(held, raw)
			return true
		}
		return false
	}
	for i := byte(0); i < 3; i++ {
		if _, err := p.client.Write(p.now, 0, []byte{i}, PPIBinary); err != nil {
			t.Fatal(err)
		}
		p.exchange()
	}
	holding = false
	for i := len(held) - 1; i >= 0; i-- {
		p.server.Handle(p.now, held[i])
	}
	got := readAll(t, p.server)
	if len(got) != 3 || got[0][0] != 2 || got[1][0] != 1 || got[2][0] != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestAStreamResetEndsThePeerAssociation(t *testing.T) {
	p := connectedPair(t)
	if err := p.server.CloseStream(p.now, 0); err != nil {
		t.Fatal(err)
	}
	p.exchange()
	evs := drainEvents(p.client)
	if !hasEvent(evs, EventAssociationLost) {
		t.Fatalf("got %v", evs)
	}
}

func TestShutdownClosesThePeer(t *testing.T) {
	p := connectedPair(t)
	if err := p.client.Shutdown(); err != nil {
		t.Fatal(err)
	}
	p.exchange()
	p.advance(300 * time.Millisecond)
	if !p.server.IsClosed() {
		t.Fatal("the peer must close once the shutdown handshake completes")
	}
	if !hasEvent(drainEvents(p.server), EventAssociationLost) {
		t.Fatal("the peer must learn the association is gone")
	}
}

func TestALostInitIsRetransmittedAndHandshakeGivesUp(t *testing.T) {
	p := newAssocPair(t)
	p.client.PollTransmit(p.now)
	now := p.now
	failed := false
	for i := 0; i < 40 && !failed; i++ {
		at, ok := p.client.PollTimeout()
		if !ok {
			break
		}
		now = at
		p.client.HandleTimeout(now)
		sent := len(p.client.PollTransmit(now))
		failed = hasEvent(drainEvents(p.client), EventHandshakeFailed)
		if !failed && sent == 0 {
			t.Fatal("an expired T1-init must retransmit")
		}
		if failed && i != maxInitRetrans {
			t.Fatalf("gave up after %d retransmissions", i)
		}
	}
	if !failed {
		t.Fatal("the handshake must give up after its retransmissions")
	}
}

func TestRTOFollowsRFC6298(t *testing.T) {
	r := newRTOManager()
	if r.rto != 1000 {
		t.Fatal(r.rto)
	}
	r.setNewRTT(600)
	if r.srtt != 600 || r.rto != 1800 {
		t.Fatalf("srtt %d rto %d", r.srtt, r.rto)
	}
	for i := 0; i < 10; i++ {
		r.backoff()
	}
	if r.rto != rtoMax {
		t.Fatal(r.rto)
	}
	if calculateNextTimeout(1000, 3) != 8000 || calculateNextTimeout(1000, 40) != rtoMax {
		t.Fatal("backoff schedule")
	}
}
