package transport

import (
	"errors"
	"net/netip"
)

type NativeRelayErrorKind uint8

const (
	ErrDtlsConnect NativeRelayErrorKind = iota
	ErrDtlsProvider
	ErrDtlsCertificate
	ErrDtlsConfig
	ErrBindUDP
	ErrConnectUDP
	ErrLocalAddress
	ErrDialer
	ErrHandshake
	ErrDriverStopped
	ErrCandidate
	ErrBothFailed
	ErrTimeout
	ErrAllCandidatesFailed
)

type NativeRelayError struct {
	Kind   NativeRelayErrorKind
	Err    error
	Detail string
	Addr   netip.AddrPort
	Other  error
	Tried  string
}

func (e *NativeRelayError) Error() string {
	switch e.Kind {
	case ErrDtlsConnect:
		return "dtls connect: " + errorString(e.Err)
	case ErrDtlsProvider:
		return "dtls crypto provider: " + errorString(e.Err)
	case ErrDtlsCertificate:
		return "dtls self-signed cert: " + errorString(e.Err)
	case ErrDtlsConfig:
		return "dtls config: " + errorString(e.Err)
	case ErrBindUDP:
		return "bind udp: " + errorString(e.Err)
	case ErrConnectUDP:
		return "connect udp to relay: " + errorString(e.Err)
	case ErrLocalAddress:
		return "local udp addr: " + errorString(e.Err)
	case ErrDialer:
		return "datagram dialer: " + e.Detail
	case ErrHandshake:
		return e.Detail
	case ErrDriverStopped:
		return "relay media driver stopped before the channel opened"
	case ErrCandidate:
		return e.Addr.String() + ": " + errorString(e.Err)
	case ErrBothFailed:
		return errorString(e.Err) + "; " + errorString(e.Other)
	case ErrTimeout:
		return "relay connect timed out after " + relayConnectTimeout.String() + " (DTLS/SCTP didn't complete); tried " + e.Tried
	case ErrAllCandidatesFailed:
		return "relay connect: " + errorString(e.Err) + "; tried " + e.Tried
	}
	return "native relay error"
}

func (e *NativeRelayError) Unwrap() error {
	return e.Err
}

func errorString(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

func dialerFailure(source error) *NativeRelayError {
	detail := errorString(source)
	previous := detail
	cause := errors.Unwrap(source)
	for i := 0; i < 16 && cause != nil; i++ {
		next := cause.Error()
		if next != previous {
			detail += ": " + next
		}
		previous = next
		cause = errors.Unwrap(cause)
	}
	return &NativeRelayError{Kind: ErrDialer, Detail: detail, Err: source}
}

func handshakeError(detail string) *NativeRelayError {
	return &NativeRelayError{Kind: ErrHandshake, Detail: detail}
}
