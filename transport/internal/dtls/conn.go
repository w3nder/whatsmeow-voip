package dtls

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

const (
	contentChangeCipherSpec uint8 = 20
	contentAlert            uint8 = 21
	contentHandshake        uint8 = 22
	contentApplicationData  uint8 = 23

	hsHelloRequest       uint8 = 0
	hsClientHello        uint8 = 1
	hsServerHello        uint8 = 2
	hsHelloVerifyRequest uint8 = 3
	hsCertificate        uint8 = 11
	hsServerKeyExchange  uint8 = 12
	hsCertificateRequest uint8 = 13
	hsServerHelloDone    uint8 = 14
	hsCertificateVerify  uint8 = 15
	hsClientKeyExchange  uint8 = 16
	hsFinished           uint8 = 20

	extServerName           uint16 = 0x0000
	extSupportedGroups      uint16 = 0x000a
	extPointFormats         uint16 = 0x000b
	extSignatureAlgorithms  uint16 = 0x000d
	extUseSRTP              uint16 = 0x000e
	extExtendedMasterSecret uint16 = 0x0017
	extRenegotiationInfo    uint16 = 0xff01

	version12    uint16 = 0xfefd
	version10    uint16 = 0xfeff
	alertWarning uint8  = 1
	alertFatal   uint8  = 2
	alertClose   uint8  = 0
	handshakeHdr        = 12
	cookieLength        = 20
	replayWindow        = 64

	DefaultMTU                = 1200
	InitialRetransmitInterval = time.Second
	MaximumRetransmitNumber   = 7
)

var (
	ErrAlertFatalOrClose  = errors.New("alert is Fatal or Close Notify")
	ErrHandshakeTimeout   = errors.New("the connection timed out during the handshake")
	ErrConnClosed         = errors.New("conn is closed")
	ErrNotEstablished     = errors.New("handshake is not complete")
	errInvalidContentType = errors.New("invalid content type")
	errBufferTooSmall     = errors.New("buffer is too small")
	errUnsupportedVersion = errors.New("unsupported protocol version")
	errInvalidHandshake   = errors.New("invalid handshake message")
	errNoCipherSuite      = errors.New("server selected an unoffered cipher suite")
	errNoSharedSuite      = errors.New("no cipher suite in common")
)

type EventKind uint8

const (
	EventHandshakeComplete EventKind = iota
	EventApplicationData
	EventPeerClosed
)

type Event struct {
	Kind EventKind
	Data []byte
}

type Config struct {
	Certificate       Certificate
	ServerName        string
	MTU               int
	Retransmit        time.Duration
	MaxRetrans        int
	RequestClientCert bool
}

type hsState uint8

const (
	stateClientWaitHello hsState = iota
	stateClientWaitCertificate
	stateClientWaitKeyExchange
	stateClientWaitDone
	stateClientWaitFinished
	stateServerWaitHello
	stateServerWaitClientFlight
	stateEstablished
	stateClosed
)

type message struct {
	typ   uint8
	seq   uint16
	body  []byte
	epoch uint16
}

type fragmentBuffer struct {
	typ    uint8
	length int
	epoch  uint16
	data   []byte
	have   []bool
	count  int
}

type outRecord struct {
	ccs bool
	msg *message
}

type Conn struct {
	client bool
	cfg    Config
	state  hsState

	writeSeq    [2]uint64
	writeEpoch  uint16
	writeCipher *recordCipher
	readCipher  *recordCipher
	replayMax   uint64
	replayMask  uint64
	replaySeen  bool
	deferred    [][]byte

	sendMsgSeq uint16
	recvMsgSeq uint16
	fragments  map[uint16]*fragmentBuffer
	transcript []byte

	clientRandom [32]byte
	serverRandom [32]byte
	cookie       []byte
	suite        suite
	curve        uint16
	ecdhKey      *ecdh.PrivateKey
	peerCert     *x509.Certificate
	certRequest  bool
	reqSchemes   []uint16
	ems          bool
	master       []byte
	clientFlight bool

	flight          []outRecord
	peerFlightStart uint16
	retransmitAt    time.Time
	retransmitArmed bool
	retransmitCount int

	outbound [][]byte
}

func (c *Config) defaults() {
	if c.MTU == 0 {
		c.MTU = DefaultMTU
	}
	if c.Retransmit == 0 {
		c.Retransmit = InitialRetransmitInterval
	}
	if c.MaxRetrans == 0 {
		c.MaxRetrans = MaximumRetransmitNumber
	}
}

func newConn(client bool, cfg Config) *Conn {
	cfg.defaults()
	return &Conn{client: client, cfg: cfg, fragments: map[uint16]*fragmentBuffer{}}
}

func fillRandom(r *[32]byte) error {
	if _, err := rand.Read(r[:]); err != nil {
		return err
	}
	binary.BigEndian.PutUint32(r[:4], uint32(time.Now().Unix()))
	return nil
}

func NewClient(cfg Config, now time.Time) (*Conn, error) {
	c := newConn(true, cfg)
	if len(c.cfg.Certificate.DER) == 0 || c.cfg.Certificate.Key == nil {
		return nil, errNoCertificate
	}
	if err := fillRandom(&c.clientRandom); err != nil {
		return nil, err
	}
	c.state = stateClientWaitHello
	ch := c.newMessage(hsClientHello, c.clientHelloBody())
	c.transcript = appendMessage(c.transcript, ch)
	c.sendFlight(now, []outRecord{{msg: ch}}, true)
	return c, nil
}

func NewServer(cfg Config) (*Conn, error) {
	c := newConn(false, cfg)
	if len(c.cfg.Certificate.DER) == 0 || c.cfg.Certificate.Key == nil {
		return nil, errNoCertificate
	}
	c.state = stateServerWaitHello
	c.cookie = make([]byte, cookieLength)
	if _, err := rand.Read(c.cookie); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Conn) IsEstablished() bool {
	return c.state == stateEstablished
}

func (c *Conn) newMessage(typ uint8, body []byte) *message {
	m := &message{typ: typ, seq: c.sendMsgSeq, body: body}
	c.sendMsgSeq++
	return m
}

func appendMessage(out []byte, m *message) []byte {
	out = append(out, m.typ)
	out = appendUint24(out, len(m.body))
	out = binary.BigEndian.AppendUint16(out, m.seq)
	out = appendUint24(out, 0)
	out = appendUint24(out, len(m.body))
	return append(out, m.body...)
}

func appendUint24(out []byte, v int) []byte {
	return append(out, byte(v>>16), byte(v>>8), byte(v))
}

func uint24(b []byte) int {
	return int(b[0])<<16 | int(b[1])<<8 | int(b[2])
}

func (c *Conn) PollTransmit() ([]byte, bool) {
	if len(c.outbound) == 0 {
		return nil, false
	}
	d := c.outbound[0]
	c.outbound = c.outbound[1:]
	return d, true
}

func (c *Conn) PollTimeout() (time.Time, bool) {
	if !c.retransmitArmed || c.state == stateClosed {
		return time.Time{}, false
	}
	return c.retransmitAt, true
}

func (c *Conn) HandleTimeout(now time.Time) error {
	if !c.retransmitArmed || now.Before(c.retransmitAt) {
		return nil
	}
	c.retransmitCount++
	if c.retransmitCount > c.cfg.MaxRetrans {
		c.retransmitArmed = false
		c.state = stateClosed
		return ErrHandshakeTimeout
	}
	c.writeFlight()
	c.retransmitAt = now.Add(c.cfg.Retransmit)
	return nil
}

func (c *Conn) sendFlight(now time.Time, flight []outRecord, retransmit bool) {
	c.flight = flight
	c.retransmitCount = 0
	c.writeFlight()
	c.retransmitArmed = retransmit
	if retransmit {
		c.retransmitAt = now.Add(c.cfg.Retransmit)
	}
}

func (c *Conn) writeFlight() {
	var records [][]byte
	epoch := uint16(0)
	for _, r := range c.flight {
		if r.ccs {
			records = append(records, c.sealRecord(contentChangeCipherSpec, epoch, []byte{1}))
			epoch = 1
			continue
		}
		maxFrag := c.cfg.MTU - recordHeaderLength - handshakeHdr - 64
		if maxFrag < 1 {
			maxFrag = 1
		}
		body := r.msg.body
		offset := 0
		for {
			n := min(maxFrag, len(body)-offset)
			frag := make([]byte, 0, handshakeHdr+n)
			frag = append(frag, r.msg.typ)
			frag = appendUint24(frag, len(body))
			frag = binary.BigEndian.AppendUint16(frag, r.msg.seq)
			frag = appendUint24(frag, offset)
			frag = appendUint24(frag, n)
			frag = append(frag, body[offset:offset+n]...)
			records = append(records, c.sealRecord(contentHandshake, epoch, frag))
			offset += n
			if offset >= len(body) {
				break
			}
		}
	}
	c.packDatagrams(records)
}

func (c *Conn) packDatagrams(records [][]byte) {
	var cur []byte
	for _, r := range records {
		if r == nil {
			continue
		}
		if len(cur) > 0 && len(cur)+len(r) > c.cfg.MTU {
			c.outbound = append(c.outbound, cur)
			cur = nil
		}
		cur = append(cur, r...)
	}
	if len(cur) > 0 {
		c.outbound = append(c.outbound, cur)
	}
}

func (c *Conn) sealRecord(typ uint8, epoch uint16, payload []byte) []byte {
	seq := c.writeSeq[epoch]
	c.writeSeq[epoch]++
	body := payload
	if epoch == 1 {
		if c.writeCipher == nil {
			return nil
		}
		sealed, err := c.writeCipher.seal(epoch, seq, typ, version12, payload)
		if err != nil {
			return nil
		}
		body = sealed
	}
	out := make([]byte, recordHeaderLength, recordHeaderLength+len(body))
	out[0] = typ
	binary.BigEndian.PutUint16(out[1:], version12)
	binary.BigEndian.PutUint64(out[3:], seq)
	binary.BigEndian.PutUint16(out[3:], epoch)
	binary.BigEndian.PutUint16(out[11:], uint16(len(body)))
	return append(out, body...)
}

func (c *Conn) Write(data []byte) error {
	if c.state == stateClosed {
		return ErrConnClosed
	}
	if c.state != stateEstablished {
		return ErrNotEstablished
	}
	r := c.sealRecord(contentApplicationData, 1, data)
	if r == nil {
		return errInvalidCipherSuite
	}
	c.outbound = append(c.outbound, r)
	return nil
}

func (c *Conn) Close() {
	if c.state == stateClosed {
		return
	}
	if c.writeCipher != nil {
		if r := c.sealRecord(contentAlert, 1, []byte{alertWarning, alertClose}); r != nil {
			c.outbound = append(c.outbound, r)
		}
	}
	c.state = stateClosed
	c.retransmitArmed = false
}

func (c *Conn) Handle(now time.Time, datagram []byte) ([]Event, error) {
	if c.state == stateClosed {
		return nil, ErrConnClosed
	}
	var events []Event
	for len(datagram) > 0 {
		if len(datagram) < recordHeaderLength {
			return events, errBufferTooSmall
		}
		typ := datagram[0]
		if typ < contentChangeCipherSpec || typ > contentApplicationData {
			return events, errInvalidContentType
		}
		version := binary.BigEndian.Uint16(datagram[1:])
		if version != version12 && version != version10 {
			return events, errUnsupportedVersion
		}
		length := int(binary.BigEndian.Uint16(datagram[11:]))
		if recordHeaderLength+length > len(datagram) {
			return events, errBufferTooSmall
		}
		record := datagram[:recordHeaderLength+length]
		datagram = datagram[recordHeaderLength+length:]
		evs, err := c.handleRecord(now, record)
		events = append(events, evs...)
		if err != nil {
			return events, err
		}
		if c.state == stateClosed {
			break
		}
	}
	return events, nil
}

func (c *Conn) handleRecord(now time.Time, record []byte) ([]Event, error) {
	typ := record[0]
	version := binary.BigEndian.Uint16(record[1:])
	epoch := binary.BigEndian.Uint16(record[3:])
	seq := binary.BigEndian.Uint64(record[3:]) & (1<<48 - 1)
	payload := record[recordHeaderLength:]
	switch epoch {
	case 0:
		if typ == contentApplicationData {
			return nil, nil
		}
	case 1:
		if c.readCipher == nil {
			if len(c.deferred) < 16 {
				c.deferred = append(c.deferred, append([]byte(nil), record...))
			}
			return nil, nil
		}
		if c.replayed(seq) {
			return nil, nil
		}
		plain, err := c.readCipher.open(epoch, seq, typ, version, payload)
		if err != nil {
			return nil, err
		}
		c.markReplay(seq)
		payload = plain
	default:
		return nil, nil
	}
	switch typ {
	case contentChangeCipherSpec:
		return nil, nil
	case contentAlert:
		if len(payload) < 2 {
			return nil, errBufferTooSmall
		}
		if payload[1] == alertClose {
			reply := []byte{alertWarning, alertClose}
			var r []byte
			if c.state == stateEstablished && c.writeCipher != nil {
				r = c.sealRecord(contentAlert, 1, reply)
			} else {
				r = c.sealRecord(contentAlert, 0, reply)
			}
			if r != nil {
				c.outbound = append(c.outbound, r)
			}
			c.state = stateClosed
			c.retransmitArmed = false
			return []Event{{Kind: EventPeerClosed}}, nil
		}
		if payload[0] == alertFatal {
			c.state = stateClosed
			c.retransmitArmed = false
			return nil, ErrAlertFatalOrClose
		}
		return nil, nil
	case contentApplicationData:
		if c.state != stateEstablished {
			return nil, nil
		}
		return []Event{{Kind: EventApplicationData, Data: append([]byte(nil), payload...)}}, nil
	case contentHandshake:
		return c.handleHandshakeRecord(now, epoch, payload)
	}
	return nil, errInvalidContentType
}

func (c *Conn) replayed(seq uint64) bool {
	if !c.replaySeen {
		return false
	}
	if seq > c.replayMax {
		return false
	}
	diff := c.replayMax - seq
	if diff >= replayWindow {
		return true
	}
	return c.replayMask&(1<<diff) != 0
}

func (c *Conn) markReplay(seq uint64) {
	if !c.replaySeen {
		c.replaySeen = true
		c.replayMax = seq
		c.replayMask = 1
		return
	}
	if seq > c.replayMax {
		shift := seq - c.replayMax
		if shift >= replayWindow {
			c.replayMask = 1
		} else {
			c.replayMask = c.replayMask<<shift | 1
		}
		c.replayMax = seq
		return
	}
	c.replayMask |= 1 << (c.replayMax - seq)
}

func (c *Conn) handleHandshakeRecord(now time.Time, epoch uint16, payload []byte) ([]Event, error) {
	var events []Event
	for len(payload) > 0 {
		if len(payload) < handshakeHdr {
			return events, errBufferTooSmall
		}
		typ := payload[0]
		length := uint24(payload[1:])
		seq := binary.BigEndian.Uint16(payload[4:])
		offset := uint24(payload[6:])
		fragLen := uint24(payload[9:])
		if handshakeHdr+fragLen > len(payload) || offset+fragLen > length {
			return events, errBufferTooSmall
		}
		frag := payload[handshakeHdr : handshakeHdr+fragLen]
		payload = payload[handshakeHdr+fragLen:]
		if seq < c.recvMsgSeq {
			if seq == c.peerFlightStart && len(c.flight) > 0 && offset == 0 {
				c.retransmitDuplicate(now)
			}
			continue
		}
		buf, ok := c.fragments[seq]
		if !ok {
			if seq > c.recvMsgSeq+32 {
				continue
			}
			buf = &fragmentBuffer{typ: typ, length: length, epoch: epoch, data: make([]byte, length), have: make([]bool, length)}
			c.fragments[seq] = buf
		}
		if buf.typ != typ || buf.length != length {
			return events, errInvalidHandshake
		}
		for i := 0; i < fragLen; i++ {
			if !buf.have[offset+i] {
				buf.have[offset+i] = true
				buf.count++
			}
		}
		copy(buf.data[offset:], frag)
		for {
			next, ok := c.fragments[c.recvMsgSeq]
			if !ok || next.count != next.length {
				break
			}
			delete(c.fragments, c.recvMsgSeq)
			m := &message{typ: next.typ, seq: c.recvMsgSeq, body: next.data, epoch: next.epoch}
			c.recvMsgSeq++
			evs, err := c.processMessage(now, m)
			events = append(events, evs...)
			if err != nil {
				return events, err
			}
		}
	}
	return events, nil
}

func (c *Conn) retransmitDuplicate(now time.Time) {
	if len(c.flight) > 0 {
		c.retransmitCount++
		if c.retransmitCount > c.cfg.MaxRetrans {
			return
		}
		c.writeFlight()
		if c.retransmitArmed {
			c.retransmitAt = now.Add(c.cfg.Retransmit)
		}
	}
}

func (c *Conn) processMessage(now time.Time, m *message) ([]Event, error) {
	if c.client {
		return c.clientMessage(now, m)
	}
	return c.serverMessage(now, m)
}

func (c *Conn) clientHelloBody() []byte {
	var b []byte
	b = binary.BigEndian.AppendUint16(b, version12)
	b = append(b, c.clientRandom[:]...)
	b = append(b, 0)
	b = append(b, byte(len(c.cookie)))
	b = append(b, c.cookie...)
	b = binary.BigEndian.AppendUint16(b, uint16(2*len(clientSuites)))
	for _, s := range clientSuites {
		b = binary.BigEndian.AppendUint16(b, s.id)
	}
	b = append(b, 1, 0)
	var ext []byte
	sigs := make([]byte, 0, 2*len(defaultSignatureSchemes))
	for _, s := range defaultSignatureSchemes {
		sigs = binary.BigEndian.AppendUint16(sigs, s)
	}
	ext = appendExtension(ext, extSignatureAlgorithms, append(binary.BigEndian.AppendUint16(nil, uint16(len(sigs))), sigs...))
	ext = appendExtension(ext, extRenegotiationInfo, []byte{0})
	curves := make([]byte, 0, 2*len(defaultCurves))
	for _, cv := range defaultCurves {
		curves = binary.BigEndian.AppendUint16(curves, cv)
	}
	ext = appendExtension(ext, extSupportedGroups, append(binary.BigEndian.AppendUint16(nil, uint16(len(curves))), curves...))
	ext = appendExtension(ext, extPointFormats, []byte{1, 0})
	ext = appendExtension(ext, extExtendedMasterSecret, nil)
	if c.cfg.ServerName != "" {
		name := []byte(c.cfg.ServerName)
		sn := binary.BigEndian.AppendUint16(nil, uint16(len(name)+3))
		sn = append(sn, 0)
		sn = binary.BigEndian.AppendUint16(sn, uint16(len(name)))
		sn = append(sn, name...)
		ext = appendExtension(ext, extServerName, sn)
	}
	b = binary.BigEndian.AppendUint16(b, uint16(len(ext)))
	return append(b, ext...)
}

func appendExtension(out []byte, typ uint16, body []byte) []byte {
	out = binary.BigEndian.AppendUint16(out, typ)
	out = binary.BigEndian.AppendUint16(out, uint16(len(body)))
	return append(out, body...)
}

type reader struct {
	b   []byte
	err bool
}

func (r *reader) bytes(n int) []byte {
	if r.err || n < 0 || len(r.b) < n {
		r.err = true
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

func (r *reader) u8() uint8 {
	v := r.bytes(1)
	if v == nil {
		return 0
	}
	return v[0]
}

func (r *reader) u16() uint16 {
	v := r.bytes(2)
	if v == nil {
		return 0
	}
	return binary.BigEndian.Uint16(v)
}

func (r *reader) u24() int {
	v := r.bytes(3)
	if v == nil {
		return 0
	}
	return uint24(v)
}

func parseExtensions(r *reader, visit func(typ uint16, body []byte)) {
	if len(r.b) == 0 {
		return
	}
	ext := &reader{b: r.bytes(int(r.u16()))}
	for len(ext.b) > 0 && !ext.err {
		typ := ext.u16()
		body := ext.bytes(int(ext.u16()))
		if ext.err {
			r.err = true
			return
		}
		visit(typ, body)
	}
}

func (c *Conn) clientMessage(now time.Time, m *message) ([]Event, error) {
	switch c.state {
	case stateClientWaitHello:
		switch m.typ {
		case hsHelloVerifyRequest:
			r := &reader{b: m.body}
			r.u16()
			cookie := r.bytes(int(r.u8()))
			if r.err {
				return nil, errInvalidHandshake
			}
			c.cookie = append([]byte(nil), cookie...)
			ch := c.newMessage(hsClientHello, c.clientHelloBody())
			c.transcript = appendMessage(nil, ch)
			c.peerFlightStart = m.seq
			c.sendFlight(now, []outRecord{{msg: ch}}, true)
			return nil, nil
		case hsServerHello:
			c.peerFlightStart = m.seq
			return nil, c.clientServerHello(m)
		}
		return nil, errHandshakeOutOfOrder
	case stateClientWaitCertificate:
		if m.typ != hsCertificate {
			return nil, errHandshakeOutOfOrder
		}
		c.transcript = appendMessage(c.transcript, m)
		r := &reader{b: m.body}
		list := &reader{b: r.bytes(r.u24())}
		var first []byte
		for len(list.b) > 0 && !list.err {
			der := list.bytes(list.u24())
			if first == nil {
				first = der
			}
		}
		if r.err || list.err || first == nil {
			return nil, errNoCertificate
		}
		cert, err := x509.ParseCertificate(first)
		if err != nil {
			return nil, err
		}
		c.peerCert = cert
		c.state = stateClientWaitKeyExchange
		return nil, nil
	case stateClientWaitKeyExchange:
		if m.typ != hsServerKeyExchange {
			return nil, errHandshakeOutOfOrder
		}
		c.transcript = appendMessage(c.transcript, m)
		r := &reader{b: m.body}
		if r.u8() != 3 {
			return nil, errInvalidNamedCurve
		}
		curve := r.u16()
		pub := r.bytes(int(r.u8()))
		params := m.body[:len(m.body)-len(r.b)]
		scheme := r.u16()
		sig := r.bytes(int(r.u16()))
		if r.err {
			return nil, errInvalidHandshake
		}
		signed := make([]byte, 0, 64+len(params))
		signed = append(signed, c.clientRandom[:]...)
		signed = append(signed, c.serverRandom[:]...)
		signed = append(signed, params...)
		if err := verifySignature(c.peerCert, scheme, signed, sig); err != nil {
			return nil, err
		}
		key, err := curveFor(curve)
		if err != nil {
			return nil, err
		}
		priv, err := key.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		peer, err := key.NewPublicKey(pub)
		if err != nil {
			return nil, errInvalidPublicKey
		}
		c.curve = curve
		c.ecdhKey = priv
		pms, err := priv.ECDH(peer)
		if err != nil {
			return nil, err
		}
		c.master = pms
		c.state = stateClientWaitDone
		return nil, nil
	case stateClientWaitDone:
		switch m.typ {
		case hsCertificateRequest:
			c.transcript = appendMessage(c.transcript, m)
			r := &reader{b: m.body}
			r.bytes(int(r.u8()))
			list := &reader{b: r.bytes(int(r.u16()))}
			c.reqSchemes = nil
			for len(list.b) >= 2 {
				c.reqSchemes = append(c.reqSchemes, list.u16())
			}
			if r.err {
				return nil, errInvalidHandshake
			}
			c.certRequest = true
			return nil, nil
		case hsServerHelloDone:
			c.transcript = appendMessage(c.transcript, m)
			return nil, c.clientFlight5(now)
		}
		return nil, errHandshakeOutOfOrder
	case stateClientWaitFinished:
		if m.typ != hsFinished || m.epoch != 1 {
			return nil, errHandshakeOutOfOrder
		}
		expected := prf(c.master, "server finished", sha256Sum(c.transcript), verifyDataLength)
		if !hmac.Equal(expected, m.body) {
			return nil, errFinishedVerify
		}
		c.state = stateEstablished
		c.retransmitArmed = false
		return []Event{{Kind: EventHandshakeComplete}}, nil
	case stateEstablished:
		return nil, nil
	}
	return nil, errHandshakeOutOfOrder
}

func sha256Sum(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}

func curveFor(id uint16) (ecdh.Curve, error) {
	switch id {
	case namedCurveX25519:
		return ecdh.X25519(), nil
	case namedCurveP256:
		return ecdh.P256(), nil
	case namedCurveP384:
		return ecdh.P384(), nil
	}
	return nil, errInvalidNamedCurve
}

func (c *Conn) clientServerHello(m *message) error {
	r := &reader{b: m.body}
	version := r.u16()
	random := r.bytes(32)
	r.bytes(int(r.u8()))
	suiteID := r.u16()
	r.u8()
	ems := false
	parseExtensions(r, func(typ uint16, _ []byte) {
		if typ == extExtendedMasterSecret {
			ems = true
		}
	})
	if r.err {
		return errInvalidHandshake
	}
	if version != version12 {
		return errUnsupportedVersion
	}
	s, ok := suiteByID(suiteID)
	if !ok {
		return errNoCipherSuite
	}
	c.suite = s
	c.ems = ems
	copy(c.serverRandom[:], random)
	c.transcript = appendMessage(c.transcript, m)
	c.state = stateClientWaitCertificate
	return nil
}

func (c *Conn) deriveKeys() error {
	pms := c.master
	if c.ems {
		c.master = prf(pms, "extended master secret", sha256Sum(c.transcript), masterSecretLength)
	} else {
		seed := append(append([]byte(nil), c.clientRandom[:]...), c.serverRandom[:]...)
		c.master = prf(pms, "master secret", seed, masterSecretLength)
	}
	seed := append(append([]byte(nil), c.serverRandom[:]...), c.clientRandom[:]...)
	s := c.suite
	block := prf(c.master, "key expansion", seed, 2*s.macLen+2*s.keyLen+2*s.ivLen)
	clientMAC := block[:s.macLen]
	serverMAC := block[s.macLen : 2*s.macLen]
	block = block[2*s.macLen:]
	clientKey := block[:s.keyLen]
	serverKey := block[s.keyLen : 2*s.keyLen]
	block = block[2*s.keyLen:]
	clientIV := block[:s.ivLen]
	serverIV := block[s.ivLen : 2*s.ivLen]
	cw, err := newRecordCipher(s, clientKey, clientIV, clientMAC)
	if err != nil {
		return err
	}
	sw, err := newRecordCipher(s, serverKey, serverIV, serverMAC)
	if err != nil {
		return err
	}
	if c.client {
		c.writeCipher, c.readCipher = cw, sw
	} else {
		c.writeCipher, c.readCipher = sw, cw
	}
	return nil
}

func (c *Conn) flushDeferred(now time.Time) ([]Event, error) {
	pending := c.deferred
	c.deferred = nil
	var events []Event
	for _, r := range pending {
		evs, err := c.handleRecord(now, r)
		events = append(events, evs...)
		if err != nil {
			return events, err
		}
	}
	return events, nil
}

func certificateBody(ders [][]byte) []byte {
	var list []byte
	for _, d := range ders {
		list = appendUint24(list, len(d))
		list = append(list, d...)
	}
	return append(appendUint24(nil, len(list)), list...)
}

func (c *Conn) clientFlight5(now time.Time) error {
	var flight []outRecord
	if c.certRequest {
		cert := c.newMessage(hsCertificate, certificateBody(c.cfg.Certificate.DER))
		c.transcript = appendMessage(c.transcript, cert)
		flight = append(flight, outRecord{msg: cert})
	}
	pub := c.ecdhKey.PublicKey().Bytes()
	cke := c.newMessage(hsClientKeyExchange, append([]byte{byte(len(pub))}, pub...))
	c.transcript = appendMessage(c.transcript, cke)
	flight = append(flight, outRecord{msg: cke})
	if err := c.deriveKeys(); err != nil {
		return err
	}
	if c.certRequest {
		scheme := uint16(0)
		for _, s := range c.reqSchemes {
			if isECDSAScheme(s) {
				scheme = s
				break
			}
		}
		if scheme == 0 {
			return errNoSignatureScheme
		}
		sig, err := signMessage(c.cfg.Certificate.Key, scheme, c.transcript)
		if err != nil {
			return err
		}
		body := binary.BigEndian.AppendUint16(nil, scheme)
		body = binary.BigEndian.AppendUint16(body, uint16(len(sig)))
		body = append(body, sig...)
		cv := c.newMessage(hsCertificateVerify, body)
		c.transcript = appendMessage(c.transcript, cv)
		flight = append(flight, outRecord{msg: cv})
	}
	verify := prf(c.master, "client finished", sha256Sum(c.transcript), verifyDataLength)
	fin := c.newMessage(hsFinished, verify)
	fin.epoch = 1
	c.transcript = appendMessage(c.transcript, fin)
	flight = append(flight, outRecord{ccs: true}, outRecord{msg: fin})
	c.state = stateClientWaitFinished
	c.sendFlight(now, flight, true)
	return nil
}

func (c *Conn) serverMessage(now time.Time, m *message) ([]Event, error) {
	switch c.state {
	case stateServerWaitHello:
		if m.typ != hsClientHello {
			return nil, errHandshakeOutOfOrder
		}
		return nil, c.serverClientHello(now, m)
	case stateServerWaitClientFlight:
		switch m.typ {
		case hsCertificate:
			if !c.clientFlight {
				c.clientFlight = true
				c.peerFlightStart = m.seq
			}
			r := &reader{b: m.body}
			list := &reader{b: r.bytes(r.u24())}
			der := list.bytes(list.u24())
			if r.err || list.err {
				return nil, errNoCertificate
			}
			cert, err := x509.ParseCertificate(der)
			if err != nil {
				return nil, err
			}
			c.peerCert = cert
			c.transcript = appendMessage(c.transcript, m)
			return nil, nil
		case hsCertificateVerify:
			if c.peerCert == nil {
				return nil, errNoCertificate
			}
			r := &reader{b: m.body}
			scheme := r.u16()
			sig := r.bytes(int(r.u16()))
			if r.err {
				return nil, errInvalidHandshake
			}
			if err := verifySignature(c.peerCert, scheme, c.transcript, sig); err != nil {
				return nil, err
			}
			c.transcript = appendMessage(c.transcript, m)
			return nil, nil
		case hsClientKeyExchange:
			if !c.clientFlight {
				c.clientFlight = true
				c.peerFlightStart = m.seq
			}
			c.transcript = appendMessage(c.transcript, m)
			r := &reader{b: m.body}
			pub := r.bytes(int(r.u8()))
			if r.err {
				return nil, errInvalidHandshake
			}
			key, err := curveFor(c.curve)
			if err != nil {
				return nil, err
			}
			peer, err := key.NewPublicKey(pub)
			if err != nil {
				return nil, errInvalidPublicKey
			}
			pms, err := c.ecdhKey.ECDH(peer)
			if err != nil {
				return nil, err
			}
			c.master = pms
			if err := c.deriveKeys(); err != nil {
				return nil, err
			}
			return c.flushDeferred(now)
		case hsFinished:
			if m.epoch != 1 || c.readCipher == nil {
				return nil, errHandshakeOutOfOrder
			}
			expected := prf(c.master, "client finished", sha256Sum(c.transcript), verifyDataLength)
			if !hmac.Equal(expected, m.body) {
				return nil, errFinishedVerify
			}
			c.transcript = appendMessage(c.transcript, m)
			verify := prf(c.master, "server finished", sha256Sum(c.transcript), verifyDataLength)
			fin := c.newMessage(hsFinished, verify)
			fin.epoch = 1
			c.transcript = appendMessage(c.transcript, fin)
			c.state = stateEstablished
			c.sendFlight(now, []outRecord{{ccs: true}, {msg: fin}}, false)
			c.retransmitCount = 0
			return []Event{{Kind: EventHandshakeComplete}}, nil
		}
		return nil, errHandshakeOutOfOrder
	case stateEstablished:
		return nil, nil
	}
	return nil, errHandshakeOutOfOrder
}

func (c *Conn) serverClientHello(now time.Time, m *message) error {
	r := &reader{b: m.body}
	r.u16()
	random := r.bytes(32)
	r.bytes(int(r.u8()))
	cookie := r.bytes(int(r.u8()))
	suites := &reader{b: r.bytes(int(r.u16()))}
	r.bytes(int(r.u8()))
	ems := false
	var schemes, curves []uint16
	parseExtensions(r, func(typ uint16, body []byte) {
		br := &reader{b: body}
		switch typ {
		case extExtendedMasterSecret:
			ems = true
		case extSignatureAlgorithms:
			l := &reader{b: br.bytes(int(br.u16()))}
			for len(l.b) >= 2 {
				schemes = append(schemes, l.u16())
			}
		case extSupportedGroups:
			l := &reader{b: br.bytes(int(br.u16()))}
			for len(l.b) >= 2 {
				curves = append(curves, l.u16())
			}
		}
	})
	if r.err || suites.err {
		return errInvalidHandshake
	}
	if !bytes.Equal(cookie, c.cookie) {
		var hvr []byte
		hvr = binary.BigEndian.AppendUint16(hvr, version10)
		hvr = append(hvr, byte(len(c.cookie)))
		hvr = append(hvr, c.cookie...)
		msg := &message{typ: hsHelloVerifyRequest, seq: m.seq, body: hvr}
		c.peerFlightStart = m.seq
		c.flight = []outRecord{{msg: msg}}
		c.retransmitCount = 0
		c.writeFlight()
		return nil
	}
	chosen := suite{}
	found := false
	for len(suites.b) >= 2 && !found {
		id := suites.u16()
		if s, ok := suiteByID(id); ok && s.ecdsa {
			chosen = s
			found = true
		}
	}
	if !found {
		return errNoSharedSuite
	}
	c.suite = chosen
	c.ems = ems
	copy(c.clientRandom[:], random)
	c.curve = 0
	for _, cv := range curves {
		if _, err := curveFor(cv); err == nil {
			c.curve = cv
			break
		}
	}
	if c.curve == 0 {
		return errInvalidNamedCurve
	}
	scheme := uint16(0)
	for _, s := range schemes {
		if isECDSAScheme(s) {
			scheme = s
			break
		}
	}
	if scheme == 0 {
		return errNoSignatureScheme
	}
	if err := fillRandom(&c.serverRandom); err != nil {
		return err
	}
	key, _ := curveFor(c.curve)
	priv, err := key.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	c.ecdhKey = priv
	c.transcript = appendMessage(nil, m)
	c.sendMsgSeq = m.seq
	c.peerFlightStart = m.seq

	var sh []byte
	sh = binary.BigEndian.AppendUint16(sh, version12)
	sh = append(sh, c.serverRandom[:]...)
	sh = append(sh, 0)
	sh = binary.BigEndian.AppendUint16(sh, c.suite.id)
	sh = append(sh, 0)
	var ext []byte
	ext = appendExtension(ext, extRenegotiationInfo, []byte{0})
	if c.ems {
		ext = appendExtension(ext, extExtendedMasterSecret, nil)
	}
	ext = appendExtension(ext, extPointFormats, []byte{1, 0})
	sh = binary.BigEndian.AppendUint16(sh, uint16(len(ext)))
	sh = append(sh, ext...)
	serverHello := c.newMessage(hsServerHello, sh)
	c.transcript = appendMessage(c.transcript, serverHello)

	cert := c.newMessage(hsCertificate, certificateBody(c.cfg.Certificate.DER))
	c.transcript = appendMessage(c.transcript, cert)

	pub := priv.PublicKey().Bytes()
	params := []byte{3, byte(c.curve >> 8), byte(c.curve), byte(len(pub))}
	params = append(params, pub...)
	signed := make([]byte, 0, 64+len(params))
	signed = append(signed, c.clientRandom[:]...)
	signed = append(signed, c.serverRandom[:]...)
	signed = append(signed, params...)
	sig, err := signMessage(c.cfg.Certificate.Key, scheme, signed)
	if err != nil {
		return err
	}
	ske := append([]byte(nil), params...)
	ske = binary.BigEndian.AppendUint16(ske, scheme)
	ske = binary.BigEndian.AppendUint16(ske, uint16(len(sig)))
	ske = append(ske, sig...)
	keyExchange := c.newMessage(hsServerKeyExchange, ske)
	c.transcript = appendMessage(c.transcript, keyExchange)

	flight := []outRecord{{msg: serverHello}, {msg: cert}, {msg: keyExchange}}
	if c.cfg.RequestClientCert {
		cr := []byte{1, 64, 0, 2, byte(signatureECDSASHA256 >> 8), byte(signatureECDSASHA256 & 0xff), 0, 0}
		request := c.newMessage(hsCertificateRequest, cr)
		c.transcript = appendMessage(c.transcript, request)
		flight = append(flight, outRecord{msg: request})
	}
	done := c.newMessage(hsServerHelloDone, nil)
	c.transcript = appendMessage(c.transcript, done)
	flight = append(flight, outRecord{msg: done})

	c.state = stateServerWaitClientFlight
	c.sendFlight(now, flight, true)
	return nil
}

func (c *Conn) String() string {
	return fmt.Sprintf("dtls.Conn(client=%t)", c.client)
}
