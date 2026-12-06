package transport

import (
	"context"
	"net"
	"net/netip"
)

type Datagram interface {
	Send(b []byte) error
	Recv(b []byte) (int, error)
	LocalAddr() (netip.AddrPort, error)
	Close() error
}

type DatagramDialer interface {
	Dial(ctx context.Context, relay netip.AddrPort) (Datagram, error)
}

type UDPDatagram struct {
	Conn *net.UDPConn
}

func (u UDPDatagram) Send(b []byte) error {
	_, err := u.Conn.Write(b)
	return err
}

func (u UDPDatagram) Recv(b []byte) (int, error) {
	return u.Conn.Read(b)
}

func (u UDPDatagram) LocalAddr() (netip.AddrPort, error) {
	addr, ok := u.Conn.LocalAddr().(*net.UDPAddr)
	if !ok || addr == nil {
		return netip.AddrPort{}, net.UnknownNetworkError("udp")
	}
	return addr.AddrPort(), nil
}

func (u UDPDatagram) Close() error {
	return u.Conn.Close()
}

func dialUDP(ctx context.Context, relayAddr netip.AddrPort) (Datagram, error) {
	network := "udp4"
	bind := netip.AddrPortFrom(netip.IPv4Unspecified(), 0)
	if relayAddr.Addr().Is6() && !relayAddr.Addr().Is4In6() {
		network = "udp6"
		bind = netip.AddrPortFrom(netip.IPv6Unspecified(), 0)
	}
	d := net.Dialer{LocalAddr: net.UDPAddrFromAddrPort(bind)}
	conn, err := d.DialContext(ctx, network, relayAddr.String())
	if err != nil {
		return nil, &NativeRelayError{Kind: ErrConnectUDP, Err: err}
	}
	udp, ok := conn.(*net.UDPConn)
	if !ok {
		conn.Close()
		return nil, &NativeRelayError{Kind: ErrConnectUDP, Err: net.UnknownNetworkError(network)}
	}
	return UDPDatagram{Conn: udp}, nil
}
