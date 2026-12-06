package relay

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"strings"
	"testing"
)

func TestRelayErrorPreservesAdapterCause(t *testing.T) {
	cause := errors.New("synthetic relay failure")
	err := error(AdapterError(cause))
	if !errors.Is(err, cause) {
		t.Fatal("adapter cause lost")
	}
	if err.Error() != "synthetic relay failure" {
		t.Fatal(err.Error())
	}
	wrapped := AdapterError(io.ErrUnexpectedEOF)
	if !errors.Is(wrapped, io.ErrUnexpectedEOF) {
		t.Fatal("io cause lost")
	}
}

func TestRelayErrorMessages(t *testing.T) {
	addr := netip.MustParseAddrPort("192.0.2.1:3478")
	if got := NewTransportError(ErrReconnectUnsupported, addr).Error(); got != "relay transport does not support reconnecting to 192.0.2.1:3478" {
		t.Fatal(got)
	}
	if got := NewTransportError(ErrTapRuntimeUnavailable, netip.MustParseAddrPort("[2001:db8::1]:3480")).Error(); got != "tapped transport was built without a runtime and cannot rewrap [2001:db8::1]:3480" {
		t.Fatal(got)
	}
	if got := NewTransportError(ErrClosed, netip.AddrPort{}).Error(); got != "relay media channel closed" {
		t.Fatal(got)
	}
	if !errors.Is(NewTransportError(ErrClosed, netip.AddrPort{}), &TransportError{Kind: ErrClosed}) {
		t.Fatal("kind match")
	}
}

type stubTransport struct{ NoReconnect }

func (stubTransport) Send(context.Context, []byte) error { return nil }
func (stubTransport) Disconnect(context.Context)         {}

func TestDefaultReconnectIsUnsupported(t *testing.T) {
	var tr Transport = stubTransport{}
	addr := netip.MustParseAddrPort("192.0.2.9:3480")
	next, events, err := tr.Reconnect(context.Background(), addr)
	var te *TransportError
	if next != nil || events != nil || !errors.As(err, &te) || te.Kind != ErrReconnectUnsupported || te.Addr != addr {
		t.Fatalf("reconnect %v", err)
	}
}

func TestDisconnectReasonDisplay(t *testing.T) {
	if DisconnectedEvent(DisconnectReason{Kind: DisconnectClosed}).Reason.String() != "channel closed" {
		t.Fatal("closed")
	}
	if (DisconnectReason{Kind: DisconnectReadError, Message: "boom"}).String() != "read error: boom" {
		t.Fatal("read error")
	}
	if (DisconnectReason{Kind: DisconnectUnknown}).String() != "unknown" {
		t.Fatal("unknown")
	}
}

func TestEndpointParams(t *testing.T) {
	p, ok := NewEndpointParams("192.0.2.1", 3480, []byte{0xaa, 0xbb, 0xcc}, []byte("cGFzc3dvcmQ="))
	if !ok || p.Addr != netip.MustParseAddrPort("192.0.2.1:3480") || p.ICEUfrag != "qrvM" || p.ICEPwd != "cGFzc3dvcmQ=" {
		t.Fatalf("params %#v", p)
	}
	if strings.Contains(p.String(), "cGFzc3dvcmQ=") {
		t.Fatal("pwd leaked")
	}
	if _, ok := NewEndpointParams("not-an-ip", 1, nil, nil); ok {
		t.Fatal("bad ip accepted")
	}
	if _, ok := NewEndpointParams("::1", 1, nil, nil); ok {
		t.Fatal("bare ipv6 accepted")
	}
	if p, ok := NewEndpointParams("[fe80::1%3]", 80, nil, nil); !ok || p.Addr.String() != "[fe80::1%3]:80" {
		t.Fatal("numeric scope id rejected")
	}
	for _, ip := range []string{"[fe80::1%eth0]", "[fe80::1%+3]", "[fe80::1%4294967296]"} {
		if _, ok := NewEndpointParams(ip, 80, nil, nil); ok {
			t.Fatalf("%s accepted", ip)
		}
	}
}

func TestLossyUTF8(t *testing.T) {
	cases := []struct {
		in   []byte
		want string
	}{
		{[]byte("abc"), "abc"},
		{[]byte{0xff, 0xff}, "��"},
		{[]byte{'a', 0xe2, 0x82, 'b'}, "a�b"},
		{[]byte{0xed, 0xa0, 0x80}, "���"},
		{[]byte{0xf0, 0x9f, 0x98}, "�"},
		{[]byte("�"), "�"},
		{[]byte{0xc0, 0x80}, "��"},
	}
	for _, c := range cases {
		if got := lossyUTF8(c.in); got != c.want {
			t.Fatalf("%x: %q want %q", c.in, got, c.want)
		}
	}
}
