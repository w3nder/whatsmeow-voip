package relay

import (
	"context"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"unicode/utf8"
)

type ErrorKind uint8

const (
	ErrReconnectUnsupported ErrorKind = iota
	ErrTapRuntimeUnavailable
	ErrClosed
	ErrAdapter
)

type TransportError struct {
	Kind ErrorKind
	Addr netip.AddrPort
	Err  error
}

func NewTransportError(kind ErrorKind, addr netip.AddrPort) *TransportError {
	return &TransportError{Kind: kind, Addr: addr}
}

func AdapterError(err error) *TransportError {
	return &TransportError{Kind: ErrAdapter, Err: err}
}

func (e *TransportError) Error() string {
	switch e.Kind {
	case ErrReconnectUnsupported:
		return "relay transport does not support reconnecting to " + e.Addr.String()
	case ErrTapRuntimeUnavailable:
		return "tapped transport was built without a runtime and cannot rewrap " + e.Addr.String()
	case ErrClosed:
		return "relay media channel closed"
	case ErrAdapter:
		if e.Err == nil {
			return "<nil>"
		}
		return e.Err.Error()
	default:
		return "relay transport error " + strconv.Itoa(int(e.Kind))
	}
}

func (e *TransportError) Unwrap() error {
	return e.Err
}

func (e *TransportError) Is(target error) bool {
	t, ok := target.(*TransportError)
	if !ok {
		return false
	}
	return t.Kind == e.Kind && (!t.Addr.IsValid() || t.Addr == e.Addr) && t.Err == nil
}

type DisconnectKind uint8

const (
	DisconnectClosed DisconnectKind = iota
	DisconnectReadError
	DisconnectUnknown
)

type DisconnectReason struct {
	Kind    DisconnectKind
	Message string
}

func (r DisconnectReason) String() string {
	switch r.Kind {
	case DisconnectClosed:
		return "channel closed"
	case DisconnectReadError:
		return "read error: " + r.Message
	default:
		return "unknown"
	}
}

type EventKind uint8

const (
	EventConnected EventKind = iota
	EventPacketReceived
	EventInboundDropped
	EventDisconnected
)

type TransportEvent struct {
	Kind    EventKind
	Packet  []byte
	Dropped uint32
	Reason  DisconnectReason
}

func ConnectedEvent() TransportEvent {
	return TransportEvent{Kind: EventConnected}
}

func PacketEvent(packet []byte) TransportEvent {
	return TransportEvent{Kind: EventPacketReceived, Packet: packet}
}

func InboundDroppedEvent(n uint32) TransportEvent {
	return TransportEvent{Kind: EventInboundDropped, Dropped: n}
}

func DisconnectedEvent(reason DisconnectReason) TransportEvent {
	return TransportEvent{Kind: EventDisconnected, Reason: reason}
}

type Transport interface {
	Send(ctx context.Context, data []byte) error
	Disconnect(ctx context.Context)
	Reconnect(ctx context.Context, endpoint netip.AddrPort) (Transport, <-chan TransportEvent, error)
}

type NoReconnect struct{}

func (NoReconnect) Reconnect(_ context.Context, endpoint netip.AddrPort) (Transport, <-chan TransportEvent, error) {
	return nil, nil, NewTransportError(ErrReconnectUnsupported, endpoint)
}

type EndpointParams struct {
	Addr     netip.AddrPort
	ICEUfrag string
	ICEPwd   string
}

func NewEndpointParams(relayIP string, relayPort uint16, authToken, integrityKey []byte) (EndpointParams, bool) {
	addr, err := netip.ParseAddrPort(relayIP + ":" + strconv.FormatUint(uint64(relayPort), 10))
	if err != nil {
		return EndpointParams{}, false
	}
	if zone := addr.Addr().Zone(); zone != "" {
		if _, ok := parseU32(zone); !ok || zone[0] == '+' {
			return EndpointParams{}, false
		}
	}
	return EndpointParams{
		Addr:     addr,
		ICEUfrag: TokenToICEUfrag(authToken),
		ICEPwd:   lossyUTF8(integrityKey),
	}, true
}

func (p EndpointParams) String() string {
	return fmt.Sprintf("RelayEndpointParams { addr: %s, ice_ufrag: %q, ice_pwd: \"[redacted]\" }", p.Addr, p.ICEUfrag)
}

func (p EndpointParams) GoString() string {
	return p.String()
}

type TransportProvider interface {
	Factory(ctx context.Context, relay *EndpointParams) (TransportFactory, error)
}

type TransportFactory interface {
	Connect(ctx context.Context) (Transport, <-chan TransportEvent, error)
}

func lossyUTF8(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if r != utf8.RuneError || size > 1 {
			sb.Write(b[i : i+size])
			i += size
			continue
		}
		sb.WriteRune(utf8.RuneError)
		i += invalidPrefixLen(b[i:])
	}
	return sb.String()
}

func invalidPrefixLen(b []byte) int {
	lead := b[0]
	var need int
	lo, hi := byte(0x80), byte(0xBF)
	switch {
	case lead >= 0xC2 && lead <= 0xDF:
		need = 1
	case lead == 0xE0:
		need, lo = 2, 0xA0
	case lead == 0xED:
		need, hi = 2, 0x9F
	case lead >= 0xE1 && lead <= 0xEF:
		need = 2
	case lead == 0xF0:
		need, lo = 3, 0x90
	case lead == 0xF4:
		need, hi = 3, 0x8F
	case lead >= 0xF1 && lead <= 0xF3:
		need = 3
	default:
		return 1
	}
	n := 1
	for k := 0; k < need && n < len(b); k++ {
		c := b[n]
		if k == 0 {
			if c < lo || c > hi {
				break
			}
		} else if c < 0x80 || c > 0xBF {
			break
		}
		n++
	}
	return n
}
