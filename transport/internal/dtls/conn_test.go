package dtls

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

func pair(t *testing.T) (*Conn, *Conn, time.Time) {
	t.Helper()
	cc, err := GenerateSelfSigned("wa-voip")
	if err != nil {
		t.Fatal(err)
	}
	sc, err := GenerateSelfSigned("wa-voip")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	client, err := NewClient(Config{Certificate: cc, ServerName: "localhost"}, now)
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(Config{Certificate: sc})
	if err != nil {
		t.Fatal(err)
	}
	return client, server, now
}

func pump(t *testing.T, now time.Time, a, b *Conn) ([]Event, []Event) {
	t.Helper()
	var ea, eb []Event
	for i := 0; i < 64; i++ {
		moved := false
		for {
			d, ok := a.PollTransmit()
			if !ok {
				break
			}
			moved = true
			evs, err := b.Handle(now, d)
			if err != nil {
				t.Fatalf("b: %v", err)
			}
			eb = append(eb, evs...)
		}
		for {
			d, ok := b.PollTransmit()
			if !ok {
				break
			}
			moved = true
			evs, err := a.Handle(now, d)
			if err != nil {
				t.Fatalf("a: %v", err)
			}
			ea = append(ea, evs...)
		}
		if !moved {
			break
		}
	}
	return ea, eb
}

func TestHandshakeAndApplicationData(t *testing.T) {
	client, server, now := pair(t)
	ec, es := pump(t, now, client, server)
	if len(ec) != 1 || ec[0].Kind != EventHandshakeComplete || len(es) != 1 || es[0].Kind != EventHandshakeComplete {
		t.Fatalf("handshake events %v %v", ec, es)
	}
	if err := client.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if err := server.Write([]byte("pong")); err != nil {
		t.Fatal(err)
	}
	ec, es = pump(t, now, client, server)
	if len(es) != 1 || !bytes.Equal(es[0].Data, []byte("ping")) {
		t.Fatalf("server got %v", es)
	}
	if len(ec) != 1 || !bytes.Equal(ec[0].Data, []byte("pong")) {
		t.Fatalf("client got %v", ec)
	}
	if _, ok := client.PollTimeout(); ok {
		t.Fatal("established client must not want a timer")
	}
}

func TestEveryCipherSuiteNegotiates(t *testing.T) {
	for _, s := range clientSuites {
		if !s.ecdsa {
			continue
		}
		client, server, now := pair(t)
		saved := clientSuites
		clientSuites = []suite{s}
		client.outbound = nil
		client.sendMsgSeq = 0
		client.transcript = nil
		ch := client.newMessage(hsClientHello, client.clientHelloBody())
		client.transcript = appendMessage(nil, ch)
		client.sendFlight(now, []outRecord{{msg: ch}}, true)
		pump(t, now, client, server)
		clientSuites = saved
		if !client.IsEstablished() || !server.IsEstablished() || client.suite.id != s.id {
			t.Fatalf("suite %04x did not negotiate", s.id)
		}
		if err := client.Write([]byte{1, 2, 3}); err != nil {
			t.Fatal(err)
		}
		_, es := pump(t, now, client, server)
		if len(es) != 1 || !bytes.Equal(es[0].Data, []byte{1, 2, 3}) {
			t.Fatalf("suite %04x data %v", s.id, es)
		}
	}
}

func TestCorruptRecordIsAnError(t *testing.T) {
	client, _, now := pair(t)
	if _, err := client.Handle(now, bytes.Repeat([]byte{0xff}, 48)); err == nil {
		t.Fatal("junk must fail")
	}
}

func TestCloseNotifyReachesPeer(t *testing.T) {
	client, server, now := pair(t)
	pump(t, now, client, server)
	server.Close()
	d, ok := server.PollTransmit()
	if !ok {
		t.Fatal("no close_notify")
	}
	evs, err := client.Handle(now, d)
	if err != nil || len(evs) != 1 || evs[0].Kind != EventPeerClosed {
		t.Fatalf("got %v %v", evs, err)
	}
	if _, ok := client.PollTransmit(); !ok {
		t.Fatal("the close_notify must be answered")
	}
}

func TestFatalAlertIsAnError(t *testing.T) {
	client, server, now := pair(t)
	pump(t, now, client, server)
	r := server.sealRecord(contentAlert, 1, []byte{alertFatal, 40})
	if _, err := client.Handle(now, r); !errors.Is(err, ErrAlertFatalOrClose) {
		t.Fatalf("got %v", err)
	}
}

func TestLostFlightIsRetransmitted(t *testing.T) {
	client, server, _ := pair(t)
	if _, ok := client.PollTransmit(); !ok {
		t.Fatal("no hello")
	}
	at, ok := client.PollTimeout()
	if !ok {
		t.Fatal("no timer")
	}
	if err := client.HandleTimeout(at); err != nil {
		t.Fatal(err)
	}
	pump(t, at, client, server)
	if !client.IsEstablished() {
		t.Fatal("handshake did not recover")
	}
}

func TestHandshakeTimesOut(t *testing.T) {
	client, _, now := pair(t)
	var err error
	for i := 0; i < 20 && err == nil; i++ {
		now = now.Add(2 * time.Second)
		err = client.HandleTimeout(now)
	}
	if !errors.Is(err, ErrHandshakeTimeout) {
		t.Fatalf("got %v", err)
	}
}

func TestClientCertificateIsSentWhenRequested(t *testing.T) {
	cc, _ := GenerateSelfSigned("wa-voip")
	sc, _ := GenerateSelfSigned("wa-voip")
	now := time.Now()
	client, err := NewClient(Config{Certificate: cc}, now)
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(Config{Certificate: sc, RequestClientCert: true})
	if err != nil {
		t.Fatal(err)
	}
	pump(t, now, client, server)
	if !client.IsEstablished() || !server.IsEstablished() || server.peerCert == nil {
		t.Fatal("mutual handshake failed")
	}
}
