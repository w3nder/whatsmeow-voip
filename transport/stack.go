package transport

import (
	"errors"
	"log/slog"
	"net/netip"
	"strconv"
	"time"

	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/transport/internal/dtls"
	"github.com/w3nder/whatsmeow-voip/transport/internal/sctp"
)

const (
	dataChannelLabel    = "pre-negotiated"
	sctpPort            = 5000
	mediaStreamID       = 0
	mediaMaxRetransmits = 0
)

type channelType uint8

const (
	channelTypeReliable                       channelType = 0x00
	channelTypeReliableUnordered              channelType = 0x80
	channelTypePartialReliableRexmit          channelType = 0x01
	channelTypePartialReliableRexmitUnordered channelType = 0x81
	channelTypePartialReliableTimed           channelType = 0x02
	channelTypePartialReliableTimedUnordered  channelType = 0x82
	mediaChannelType                                      = channelTypePartialReliableRexmitUnordered
)

func reliabilityParams(t channelType) (bool, sctp.ReliabilityType) {
	unordered := false
	reliability := sctp.ReliabilityReliable
	switch t {
	case channelTypeReliableUnordered:
		unordered = true
	case channelTypePartialReliableRexmit:
		reliability = sctp.ReliabilityRexmit
	case channelTypePartialReliableRexmitUnordered:
		unordered = true
		reliability = sctp.ReliabilityRexmit
	case channelTypePartialReliableTimed:
		reliability = sctp.ReliabilityTimed
	case channelTypePartialReliableTimedUnordered:
		unordered = true
		reliability = sctp.ReliabilityTimed
	}
	return unordered, reliability
}

type stackError struct {
	peerClosed bool
	msg        string
}

func (e *stackError) Error() string {
	if e.peerClosed {
		return "relay closed the media channel: " + e.msg
	}
	return e.msg
}

func (e *stackError) reason() relay.DisconnectReason {
	if e.peerClosed {
		return relay.DisconnectReason{Kind: relay.DisconnectClosed}
	}
	return relay.DisconnectReason{Kind: relay.DisconnectReadError, Message: e.msg}
}

func peerClosed(msg string) *stackError {
	return &stackError{peerClosed: true, msg: msg}
}

func stackFailed(msg string) *stackError {
	return &stackError{msg: msg}
}

type relayStack struct {
	remote    netip.AddrPort
	dtls      *dtls.Conn
	sctpCfg   sctp.Config
	initiator bool
	assoc     *sctp.Association
	open      bool
	inbound   [][]byte
	stopped   bool
	logger    *slog.Logger
}

func sctpTransportConfig() sctp.Config {
	cfg := sctp.DefaultConfig()
	cfg.Port = sctpPort
	cfg.MaxMessageSize = relaySCTPMaxMessage
	return cfg
}

func dtlsConfig() (dtls.Config, error) {
	cert, err := dtls.GenerateSelfSigned("wa-voip")
	if err != nil {
		return dtls.Config{}, &NativeRelayError{Kind: ErrDtlsCertificate, Err: err}
	}
	return dtls.Config{Certificate: cert, ServerName: "localhost"}, nil
}

func connectStack(_ netip.AddrPort, remote netip.AddrPort, now time.Time) (*relayStack, error) {
	cfg, err := dtlsConfig()
	if err != nil {
		return nil, err
	}
	conn, err := dtls.NewClient(cfg, now)
	if err != nil {
		return nil, &NativeRelayError{Kind: ErrDtlsConnect, Err: err}
	}
	return &relayStack{remote: remote, dtls: conn, sctpCfg: sctpTransportConfig(), initiator: true}, nil
}

func acceptStack(_ netip.AddrPort, remote netip.AddrPort) (*relayStack, error) {
	cfg, err := dtlsConfig()
	if err != nil {
		return nil, err
	}
	conn, err := dtls.NewServer(cfg)
	if err != nil {
		return nil, &NativeRelayError{Kind: ErrDtlsConfig, Err: err}
	}
	return &relayStack{remote: remote, dtls: conn, sctpCfg: sctpTransportConfig()}, nil
}

func (s *relayStack) debug(msg string) {
	if s.logger != nil {
		s.logger.Debug(msg)
	}
}

func (s *relayStack) isOpen() bool {
	return s.open
}

func (s *relayStack) hasUnackedMedia() bool {
	if !s.open || s.assoc == nil {
		return false
	}
	n, err := s.assoc.BufferedAmount(mediaStreamID)
	return err == nil && n > 0
}

func (s *relayStack) handleDatagram(now time.Time, data []byte) error {
	if s.stopped {
		return nil
	}
	events, err := s.dtls.Handle(now, data)
	if err != nil {
		if errors.Is(err, dtls.ErrAlertFatalOrClose) {
			s.stopped = true
			return peerClosed("alert")
		}
		if s.assoc == nil {
			s.stopped = true
			return stackFailed("dtls handshake: " + err.Error())
		}
		s.debug("voip: dropping unusable relay datagram: " + err.Error())
		return nil
	}
	for _, ev := range events {
		switch ev.Kind {
		case dtls.EventHandshakeComplete:
			if s.initiator {
				s.startAssociation(now)
			}
		case dtls.EventApplicationData:
			s.feedAssociation(now, ev.Data)
		case dtls.EventPeerClosed:
			s.stopped = true
			s.open = false
			return peerClosed("close_notify")
		}
	}
	return s.pump(now)
}

func (s *relayStack) writeMedia(now time.Time, data []byte) error {
	if !s.open {
		return stackFailed("media channel is not open")
	}
	if s.assoc == nil {
		return stackFailed("no sctp association")
	}
	ppi := sctp.PPIBinary
	if len(data) == 0 {
		ppi = sctp.PPIBinaryEmpty
	}
	if _, err := s.assoc.Write(now, mediaStreamID, data, ppi); err != nil {
		return stackFailed("media write: " + err.Error())
	}
	return s.pump(now)
}

func (s *relayStack) startAssociation(now time.Time) {
	s.assoc = sctp.NewClient(s.sctpCfg, now)
}

func (s *relayStack) feedAssociation(now time.Time, packet []byte) {
	if s.assoc != nil {
		s.assoc.Handle(now, packet)
		return
	}
	if s.initiator {
		return
	}
	if a, ok := sctp.Accept(s.sctpCfg, now, packet); ok {
		s.assoc = a
	}
}

func (s *relayStack) pump(now time.Time) error {
	if s.assoc == nil {
		return nil
	}
	connected := false
	readable := false
	var ended *stackError
	for {
		ev, ok := s.assoc.PollEvent()
		if !ok {
			break
		}
		switch ev.Kind {
		case sctp.EventConnected:
			connected = true
		case sctp.EventStreamReadable:
			if ev.StreamID == mediaStreamID {
				readable = true
			}
		case sctp.EventAssociationLost:
			ended = peerClosed(ev.Reason.Error())
		case sctp.EventHandshakeFailed:
			ended = stackFailed("sctp handshake: " + ev.Reason.Error())
		}
	}
	if connected {
		if err := openMediaStream(s.assoc); err != nil {
			return err
		}
		s.debug("voip: media channel '" + dataChannelLabel + "' open on stream " + strconv.Itoa(mediaStreamID))
		s.open = true
	}
	if readable && s.open {
		s.inbound = drainMediaStream(s.assoc, s.inbound)
	}
	for {
		packets := s.assoc.PollTransmit(now)
		if len(packets) == 0 {
			break
		}
		for _, p := range packets {
			if err := s.dtls.Write(p); err != nil {
				return stackFailed("dtls write: " + err.Error())
			}
		}
	}
	if ended != nil {
		s.stopped = true
		s.open = false
		return ended
	}
	return nil
}

func (s *relayStack) pollTransmit() ([]byte, bool) {
	return s.dtls.PollTransmit()
}

func (s *relayStack) pollInbound() ([]byte, bool) {
	if len(s.inbound) == 0 {
		return nil, false
	}
	p := s.inbound[0]
	s.inbound[0] = nil
	s.inbound = s.inbound[1:]
	return p, true
}

func (s *relayStack) pollTimeout() (time.Time, bool) {
	if s.stopped {
		return time.Time{}, false
	}
	d, dok := s.dtls.PollTimeout()
	var a time.Time
	aok := false
	if s.assoc != nil {
		a, aok = s.assoc.PollTimeout()
	}
	switch {
	case dok && aok:
		if a.Before(d) {
			return a, true
		}
		return d, true
	case dok:
		return d, true
	case aok:
		return a, true
	}
	return time.Time{}, false
}

func (s *relayStack) handleTimeout(now time.Time) error {
	if s.stopped {
		return nil
	}
	if err := s.dtls.HandleTimeout(now); err != nil {
		s.stopped = true
		return stackFailed("dtls handshake timeout: " + err.Error())
	}
	if s.assoc != nil {
		s.assoc.HandleTimeout(now)
	}
	return s.pump(now)
}

func (s *relayStack) closeMediaStream(now time.Time) error {
	if s.assoc != nil {
		if err := s.assoc.CloseStream(now, mediaStreamID); err != nil {
			return stackFailed("close media stream: " + err.Error())
		}
	}
	return s.pump(now)
}

func (s *relayStack) close(now time.Time) {
	if s.stopped {
		return
	}
	s.stopped = true
	s.open = false
	if s.assoc != nil {
		_ = s.assoc.Shutdown()
	}
	_ = s.pump(now)
	s.dtls.Close()
}

func openMediaStream(a *sctp.Association) error {
	unordered, rel := reliabilityParams(mediaChannelType)
	if err := a.OpenStream(mediaStreamID, sctp.PPIBinary); err != nil {
		return stackFailed("open sctp media stream: " + err.Error())
	}
	if err := a.SetReliabilityParams(mediaStreamID, unordered, rel, mediaMaxRetransmits); err != nil {
		return stackFailed("media reliability: " + err.Error())
	}
	return nil
}

func drainMediaStream(a *sctp.Association, inbound [][]byte) [][]byte {
	for {
		chunks, err := a.Read(mediaStreamID)
		if err != nil || chunks == nil {
			return inbound
		}
		if chunks.PPI != sctp.PPIBinary && chunks.PPI != sctp.PPIString {
			continue
		}
		if payload, err := chunks.Payload(int(relaySCTPMaxMessage)); err == nil {
			inbound = append(inbound, payload)
		}
	}
}
