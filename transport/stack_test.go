package transport

import (
	"bytes"
	"net/netip"
	"testing"
	"time"

	"github.com/w3nder/whatsmeow-voip/relay"
)

var (
	stackClientAddr = netip.MustParseAddrPort("127.0.0.1:5001")
	stackRelayAddr  = netip.MustParseAddrPort("127.0.0.1:5002")
)

type exchanged struct {
	atRelay  error
	atClient error
}

type stackPair struct {
	client *relayStack
	relay  *relayStack
	now    time.Time
}

func newStackPair(t *testing.T) *stackPair {
	t.Helper()
	now := time.Now()
	client, err := connectStack(stackClientAddr, stackRelayAddr, now)
	if err != nil {
		t.Fatalf("client stack: %v", err)
	}
	relayStack, err := acceptStack(stackRelayAddr, stackClientAddr)
	if err != nil {
		t.Fatalf("relay stack: %v", err)
	}
	return &stackPair{client: client, relay: relayStack, now: now}
}

func (p *stackPair) exchange() exchanged {
	var out exchanged
	for i := 0; i < 64; i++ {
		moved := false
		for {
			d, ok := p.client.pollTransmit()
			if !ok {
				break
			}
			moved = true
			if out.atRelay == nil {
				out.atRelay = p.relay.handleDatagram(p.now, d)
			}
		}
		for {
			d, ok := p.relay.pollTransmit()
			if !ok {
				break
			}
			moved = true
			if out.atClient == nil {
				out.atClient = p.client.handleDatagram(p.now, d)
			}
		}
		if !moved {
			break
		}
	}
	return out
}

func connectedStackPair(t *testing.T) *stackPair {
	t.Helper()
	pair := newStackPair(t)
	ex := pair.exchange()
	if ex.atRelay != nil {
		t.Fatalf("relay accepted the handshake: %v", ex.atRelay)
	}
	if ex.atClient != nil {
		t.Fatalf("client completed the handshake: %v", ex.atClient)
	}
	if !pair.client.isOpen() || !pair.relay.isOpen() {
		t.Fatal("both halves must be open")
	}
	return pair
}

func TestBothHalvesReachAnOpenMediaChannel(t *testing.T) {
	pair := connectedStackPair(t)
	if !pair.client.isOpen() {
		t.Fatal("the dialling half must open")
	}
	if !pair.relay.isOpen() {
		t.Fatal("the accepting half must open")
	}
}

func TestMediaCrossesTheOpenChannel(t *testing.T) {
	pair := connectedStackPair(t)
	if err := pair.client.writeMedia(pair.now, []byte("hello relay")); err != nil {
		t.Fatalf("client write: %v", err)
	}
	pair.exchange()
	got, ok := pair.relay.pollInbound()
	if !ok || !bytes.Equal(got, []byte("hello relay")) {
		t.Fatalf("relay read %q", got)
	}
}

func TestAPeerStreamResetClosesTheChannel(t *testing.T) {
	pair := connectedStackPair(t)
	if err := pair.relay.closeMediaStream(pair.now); err != nil {
		t.Fatalf("relay resets its media stream: %v", err)
	}
	err := pair.exchange().atClient
	if err == nil {
		t.Fatal("the client must not keep the channel open after the peer reset the stream")
	}
	if disconnectReason(err).Kind != relay.DisconnectClosed {
		t.Fatalf("a peer reset is the peer hanging up, not a transport error: %v", err)
	}
	if pair.client.isOpen() {
		t.Fatal("client still open")
	}
}

func TestAClosedStackWantsNoTimer(t *testing.T) {
	pair := connectedStackPair(t)
	pair.client.close(pair.now)
	if _, ok := pair.client.pollTimeout(); ok {
		t.Fatal("a closed stack must want no timer")
	}
}

func TestAPeerCloseIsReportedAsClosed(t *testing.T) {
	pair := connectedStackPair(t)
	pair.relay.close(pair.now)
	err := pair.exchange().atClient
	if err == nil {
		t.Fatal("the client must notice the relay closing the channel")
	}
	if disconnectReason(err).Kind != relay.DisconnectClosed {
		t.Fatalf("got %v", err)
	}
	if pair.client.isOpen() {
		t.Fatal("client still open")
	}
	if pair.client.writeMedia(pair.now, []byte("closed")) == nil {
		t.Fatal("a write after the close must fail")
	}
}

func TestACorruptDatagramAfterTheHandshakeIsDroppedNotFatal(t *testing.T) {
	pair := connectedStackPair(t)
	if err := pair.client.handleDatagram(pair.now, bytes.Repeat([]byte{0xff}, 48)); err != nil {
		t.Fatalf("a corrupt record must not end the channel: %v", err)
	}
	if !pair.client.isOpen() {
		t.Fatal("client closed")
	}
	if err := pair.relay.writeMedia(pair.now, []byte("still here")); err != nil {
		t.Fatalf("relay write: %v", err)
	}
	pair.exchange()
	got, ok := pair.client.pollInbound()
	if !ok || !bytes.Equal(got, []byte("still here")) {
		t.Fatalf("client read %q", got)
	}
}

func TestACorruptDatagramDuringTheHandshakeIsFatal(t *testing.T) {
	pair := newStackPair(t)
	if pair.client.handleDatagram(pair.now, bytes.Repeat([]byte{0xff}, 48)) == nil {
		t.Fatal("a handshake that cannot proceed must fail rather than wait")
	}
}
