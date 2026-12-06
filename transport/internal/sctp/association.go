package sctp

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"time"
)

const (
	InitialMTU               uint32 = 1191
	InitialRecvBufSize       uint32 = 1024 * 1024
	DefaultMaxMessageSize    uint32 = 262144
	minDataPacketMTU         uint32 = commonHeaderSize + dataChunkHeader + 4
	defaultSCTPPort          uint16 = 5000
	stateCookieLength               = 32
	maxReceiveInboundStreams        = 65535
)

var (
	ErrStreamAlreadyExist   = errors.New("stream already exists")
	ErrStreamNotExisted     = errors.New("stream not existed")
	ErrStreamClosed         = errors.New("stream closed")
	ErrOutboundTooLarge     = errors.New("outbound packet larger than maximum message size")
	ErrShutdownNonEstab     = errors.New("shutdown called in non-established state")
	ErrResetNotEstablished  = errors.New("sending reset packet in non-established state")
	ErrPayloadNotEstablish  = errors.New("sending payload data in non-established state")
	errHandleInitState      = errors.New("todo: handle Init when in state")
	errInitAckNoCookie      = errors.New("no cookie in InitAck")
	errChunkTypeUnhandled   = errors.New("unhandled chunk type")
	errInflightQueueTSNPop  = errors.New("unable to be popped from inflight queue TSN")
	errTSNRequestNotExist   = errors.New("requested non-existent TSN")
	errHandshakeInitAck     = errors.New("handshake failed (INIT ACK)")
	errHandshakeCookieEcho  = errors.New("handshake failed (COOKIE ECHO)")
	errParameterType        = errors.New("unhandled ParamType")
	errMissingRetransmitTSN = errors.New("missing retransmission candidate")
)

type ErrorKind uint8

const (
	ErrorHandshakeFailed ErrorKind = iota
	ErrorTransport
	ErrorAssociationClosed
	ErrorApplicationClosed
	ErrorReset
	ErrorTimedOut
	ErrorLocallyClosed
)

type AssociationError struct {
	Kind   ErrorKind
	Detail string
}

func (e AssociationError) Error() string {
	switch e.Kind {
	case ErrorHandshakeFailed:
		return "handshake failed due to " + e.Detail
	case ErrorTransport:
		return "transport error"
	case ErrorAssociationClosed:
		return "aborted by peer"
	case ErrorApplicationClosed:
		return "closed by peer"
	case ErrorReset:
		return "reset by peer"
	case ErrorTimedOut:
		return "timed out"
	default:
		return "closed"
	}
}

type EventKind uint8

const (
	EventHandshakeFailed EventKind = iota
	EventConnected
	EventAssociationLost
	EventStreamOpened
	EventStreamReadable
	EventBufferedAmountLow
	EventBufferedAmountHigh
	EventBufferedAmountReleased
	EventDatagramReceived
)

type Event struct {
	Kind     EventKind
	Reason   AssociationError
	StreamID uint16
	Bytes    int
}

type Config struct {
	MaxReceiveBufferSize  uint32
	MaxMessageSize        uint32
	MaxNumOutboundStreams uint16
	MaxNumInboundStreams  uint16
	MaxPayloadSize        uint32
	Port                  uint16
}

func MaxPayloadSizeForMTU(mtu uint32) uint32 {
	mtu = max(mtu, minDataPacketMTU)
	return (mtu - (commonHeaderSize + dataChunkHeader)) &^ 3
}

func DefaultConfig() Config {
	return Config{
		MaxReceiveBufferSize:  InitialRecvBufSize,
		MaxMessageSize:        DefaultMaxMessageSize,
		MaxNumOutboundStreams: maxReceiveInboundStreams,
		MaxNumInboundStreams:  maxReceiveInboundStreams,
		MaxPayloadSize:        MaxPayloadSizeForMTU(InitialMTU),
		Port:                  defaultSCTPPort,
	}
}

type state uint8

const (
	stateClosed state = iota
	stateCookieWait
	stateCookieEchoed
	stateEstablished
	stateShutdownAckSent
	stateShutdownPending
	stateShutdownReceived
	stateShutdownSent
)

type ackState uint8

const (
	ackIdle ackState = iota
	ackImmediate
	ackDelay
)

type recvSendState uint8

const (
	streamClosed       recvSendState = 0
	streamReadable     recvSendState = 1
	streamWritable     recvSendState = 2
	streamReadWritable recvSendState = 3
)

type streamState struct {
	id                 uint16
	generation         uint64
	maxPayloadSize     uint32
	defaultPPI         PPI
	reassembly         reassemblyQueue
	sequence           uint16
	state              recvSendState
	unordered          bool
	reliabilityType    ReliabilityType
	reliabilityValue   uint32
	bufferedAmount     int
	bufferedAmountLow  int
	bufferedAmountHigh int
}

type Association struct {
	server           bool
	state            state
	handshakeDone    bool
	maxMessageSize   uint32
	willSendShutdown bool

	peerVerificationTag uint32
	myVerificationTag   uint32
	myNextTSN           uint32
	peerLastTSN         uint32
	minTSN2MeasureRTT   uint32
	willSendForwardTSN  bool
	willRetransmitFast  bool
	willRetransmitRecfg bool
	t3RetransmitPending bool

	willSendShutdownAck      bool
	willSendShutdownComplete bool

	myNextRSN         uint32
	reconfigs         map[uint32]*chunk
	reconfigRequests  map[uint32]*outgoingResetRequest
	sourcePort        uint16
	destinationPort   uint16
	myMaxNumInbound   uint16
	myMaxNumOutbound  uint16
	myCookie          []byte
	payloadQueue      payloadQueue
	inflightQueue     payloadQueue
	pendingQueue      pendingQueue
	controlQueue      [][]byte
	mtu               uint32
	maxPayloadSize    uint32
	cumulativeTSNAck  uint32
	advancedPeerTSN   uint32
	useForwardTSN     bool
	fwdTSNStreamMap   map[uint16]uint16
	rto               rtoManager
	timers            timerTable
	maxReceiveBuffer  uint32
	cwnd              uint32
	rwnd              uint32
	ssthresh          uint32
	partialBytesAcked uint32
	inFastRecovery    bool
	fastRecoverExit   uint32

	storedInit       *chunk
	storedCookieEcho *chunk
	nextGeneration   uint64
	nextMessageID    uint64
	streams          map[uint16]*streamState

	events []Event
	err    *AssociationError

	delayedAckTriggered   bool
	immediateAckTriggered bool
	ack                   ackState
}

func randomUint32() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:])
}

func randomNonZero() uint32 {
	for {
		if v := randomUint32(); v != 0 {
			return v
		}
	}
}

func newAssociation(cfg Config, server bool) *Association {
	mtu := cfg.MaxPayloadSize + commonHeaderSize + dataChunkHeader
	cwnd := min(max(mtu*2, 4380), mtu*4)
	tsn := randomUint32()
	if tsn == 0 {
		tsn = 1
	}
	a := &Association{
		server:            server,
		maxReceiveBuffer:  cfg.MaxReceiveBufferSize,
		maxMessageSize:    cfg.MaxMessageSize,
		myMaxNumOutbound:  cfg.MaxNumOutboundStreams,
		myMaxNumInbound:   cfg.MaxNumInboundStreams,
		maxPayloadSize:    cfg.MaxPayloadSize,
		rto:               newRTOManager(),
		timers:            newTimerTable(),
		mtu:               mtu,
		cwnd:              cwnd,
		myVerificationTag: randomNonZero(),
		myNextTSN:         tsn,
		myNextRSN:         tsn,
		minTSN2MeasureRTT: tsn,
		cumulativeTSNAck:  tsn - 1,
		advancedPeerTSN:   tsn - 1,
		reconfigs:         map[uint32]*chunk{},
		reconfigRequests:  map[uint32]*outgoingResetRequest{},
		payloadQueue:      newPayloadQueue(),
		inflightQueue:     newPayloadQueue(),
		fwdTSNStreamMap:   map[uint16]uint16{},
		streams:           map[uint16]*streamState{},
	}
	return a
}

func NewClient(cfg Config, now time.Time) *Association {
	a := newAssociation(cfg, false)
	a.storedInit = &chunk{
		typ:         ctInit,
		initialTSN:  a.myNextTSN,
		numOutbound: a.myMaxNumOutbound,
		numInbound:  a.myMaxNumInbound,
		initiateTag: a.myVerificationTag,
		arwnd:       a.maxReceiveBuffer,
	}
	a.state = stateCookieWait
	a.sendInit(cfg.Port)
	a.timers.start(timerT1Init, now, a.rto.rto)
	return a
}

func Accept(cfg Config, now time.Time, raw []byte) (*Association, bool) {
	_, _, _, first, _, hasInitiate, err := peekHeader(raw)
	if err != nil || first != ctInit || !hasInitiate {
		return nil, false
	}
	a := newAssociation(cfg, true)
	a.Handle(now, raw)
	return a, true
}

func (a *Association) VerificationTag() uint32 {
	return a.myVerificationTag
}

func (a *Association) PollEvent() (Event, bool) {
	if len(a.events) > 0 {
		e := a.events[0]
		a.events = a.events[1:]
		return e, true
	}
	if a.err != nil {
		e := Event{Kind: EventHandshakeFailed, Reason: *a.err}
		a.err = nil
		return e, true
	}
	return Event{}, false
}

func (a *Association) PollTimeout() (time.Time, bool) {
	return a.timers.next()
}

func (a *Association) PollTransmit(now time.Time) [][]byte {
	packets, _ := a.gatherOutbound(now)
	return packets
}

func (a *Association) HandleTimeout(now time.Time) {
	for id := timerID(0); id < timerCount; id++ {
		expired, failure, n := a.timers.isExpired(id, now)
		if !expired {
			continue
		}
		a.timers.set(id, time.Time{}, false)
		switch {
		case id == timerAck:
			a.ack = ackImmediate
		case failure:
			a.onRetransmissionFailure(id)
		default:
			a.onRetransmissionTimeout(id, n, now)
			if a.state == stateClosed {
				return
			}
			a.timers.start(id, now, a.rto.rto)
		}
	}
}

func (a *Association) Handle(now time.Time, raw []byte) {
	_, _, tag, first, _, _, err := peekHeader(raw)
	if err != nil {
		return
	}
	if tag != a.myVerificationTag && !(tag == 0 && first == ctInit && (a.server && a.state == stateClosed)) {
		return
	}
	p, err := unmarshalPacket(raw)
	if err != nil {
		return
	}
	if err := a.handleInbound(p, now); err != nil {
		a.close(AssociationError{Kind: ErrorTransport})
	}
}

func (a *Association) IsClosed() bool {
	return a.state == stateClosed
}

func (a *Association) IsHandshaking() bool {
	return !a.handshakeDone
}

func (a *Association) Shutdown() error {
	if a.state != stateEstablished {
		return ErrShutdownNonEstab
	}
	a.state = stateShutdownPending
	if a.inflightQueue.len() == 0 {
		a.willSendShutdown = true
		a.state = stateShutdownSent
	}
	return nil
}

func (a *Association) Abort() {
	if a.state == stateClosed {
		return
	}
	a.controlQueue = append(a.controlQueue, a.marshal(&chunk{typ: ctAbort, causes: []errorCause{{code: causeUserInitiatedAbort}}}))
	a.close(AssociationError{Kind: ErrorLocallyClosed})
}

func (a *Association) close(reason AssociationError) {
	if a.state == stateClosed {
		return
	}
	a.state = stateClosed
	for id := timerID(0); id < timerCount; id++ {
		a.timers.stop(id)
	}
	ids := make([]int, 0, len(a.streams))
	for id := range a.streams {
		ids = append(ids, int(id))
	}
	sort.Ints(ids)
	for _, id := range ids {
		a.unregisterStream(uint16(id), reason)
	}
}

func (a *Association) unregisterStream(id uint16, reason AssociationError) {
	s, ok := a.streams[id]
	if !ok {
		return
	}
	delete(a.streams, id)
	a.events = append(a.events, Event{Kind: EventAssociationLost, Reason: reason, StreamID: id})
	s.state = streamClosed
}

func (a *Association) OpenStream(id uint16, ppi PPI) error {
	if _, ok := a.streams[id]; ok {
		return ErrStreamAlreadyExist
	}
	a.createStream(id, false, ppi)
	return nil
}

func (a *Association) HasStream(id uint16) bool {
	_, ok := a.streams[id]
	return ok
}

func (a *Association) createStream(id uint16, accept bool, ppi PPI) *streamState {
	s := &streamState{
		id:                 id,
		generation:         a.nextGeneration,
		maxPayloadSize:     a.maxPayloadSize,
		defaultPPI:         ppi,
		reassembly:         reassemblyQueue{si: id},
		state:              streamReadWritable,
		bufferedAmountHigh: int(^uint32(0)),
	}
	a.nextGeneration++
	if accept {
		a.events = append(a.events, Event{Kind: EventStreamOpened, StreamID: id})
	}
	a.streams[id] = s
	return s
}

func (a *Association) getOrCreateStream(id uint16) *streamState {
	if s, ok := a.streams[id]; ok {
		return s
	}
	return a.createStream(id, true, 0)
}

func (a *Association) SetReliabilityParams(id uint16, unordered bool, typ ReliabilityType, value uint32) error {
	s, ok := a.streams[id]
	if !ok {
		return ErrStreamClosed
	}
	s.unordered = unordered
	s.reliabilityType = typ
	s.reliabilityValue = value
	return nil
}

func (a *Association) BufferedAmount(id uint16) (int, error) {
	s, ok := a.streams[id]
	if !ok {
		return 0, ErrStreamClosed
	}
	return s.bufferedAmount, nil
}

func (a *Association) Read(id uint16) (*Chunks, error) {
	s, ok := a.streams[id]
	if !ok || (s.state != streamReadWritable && s.state != streamReadable) {
		return nil, ErrStreamClosed
	}
	c := s.reassembly.read()
	if !s.reassembly.isReadable() {
		a.retryDeferredResets(id)
	}
	return c, nil
}

func (a *Association) Write(now time.Time, id uint16, data []byte, ppi PPI) (int, error) {
	s, ok := a.streams[id]
	if !ok || (s.state != streamWritable && s.state != streamReadWritable) {
		return 0, ErrStreamClosed
	}
	if len(data) > int(a.maxMessageSize) {
		return 0, ErrOutboundTooLarge
	}
	switch a.state {
	case stateShutdownSent, stateShutdownAckSent, stateShutdownPending, stateShutdownReceived:
		return 0, ErrStreamClosed
	}
	if a.state != stateEstablished {
		return 0, ErrPayloadNotEstablish
	}
	a.nextMessageID++
	msgID := a.nextMessageID
	high, chunks := s.packetize(now, data, ppi)
	if high {
		a.events = append(a.events, Event{Kind: EventBufferedAmountHigh, StreamID: id})
	}
	for _, c := range chunks {
		c.messageID = msgID
	}
	a.pendingQueue.pushMessage(chunks)
	return len(data), nil
}

func (a *Association) CloseStream(now time.Time, id uint16) error {
	s, ok := a.streams[id]
	if !ok {
		return nil
	}
	s.state = recvSendState(uint8(s.state) & 0x1)
	reset := s.state == streamReadable || s.state == streamReadWritable
	s.state = recvSendState(uint8(s.state) & 0x2)
	if reset {
		return a.sendResetRequest(id)
	}
	return nil
}

func (a *Association) sendResetRequest(id uint16) error {
	if a.state != stateEstablished {
		return ErrResetNotEstablished
	}
	a.pendingQueue.pushReset(id)
	return nil
}

func (s *streamState) packetize(now time.Time, raw []byte, ppi PPI) (bool, []*dataChunk) {
	unordered := ppi != PPIDcep && s.unordered
	rel := reliability{kind: ReliabilityReliable}
	if ppi != PPIDcep {
		switch s.reliabilityType {
		case ReliabilityRexmit:
			rel = reliability{kind: ReliabilityRexmit, maxRetransmits: s.reliabilityValue}
		case ReliabilityTimed:
			rel = reliability{kind: ReliabilityTimed, deadline: now.Add(time.Duration(s.reliabilityValue) * time.Millisecond)}
		}
	}
	var chunks []*dataChunk
	remaining := len(raw)
	i := 0
	for remaining != 0 {
		size := min(int(s.maxPayloadSize), remaining)
		chunks = append(chunks, &dataChunk{
			createdAt:   now,
			reliability: rel,
			generation:  s.generation,
			streamID:    s.id,
			userData:    append([]byte(nil), raw[i:i+size]...),
			unordered:   unordered,
			beginning:   i == 0,
			ending:      remaining-size == 0,
			ppi:         ppi,
			ssn:         s.sequence,
		})
		remaining -= size
		i += size
	}
	if !unordered {
		s.sequence++
	}
	old := s.bufferedAmount
	s.bufferedAmount += len(raw)
	return old < s.bufferedAmountHigh && s.bufferedAmount >= s.bufferedAmountHigh, chunks
}

func (s *streamState) onBufferReleased(n int) bool {
	if n <= 0 {
		return false
	}
	old := s.bufferedAmount
	if old < n {
		s.bufferedAmount = 0
	} else {
		s.bufferedAmount -= n
	}
	return old > s.bufferedAmountLow && s.bufferedAmount <= s.bufferedAmountLow
}

func (a *Association) marshal(c *chunk) []byte {
	return marshalPacket(a.sourcePort, a.destinationPort, a.peerVerificationTag, []*chunk{c})
}

func (a *Association) sendInit(port uint16) {
	if a.storedInit == nil {
		return
	}
	a.sourcePort = port
	a.destinationPort = port
	a.controlQueue = append(a.controlQueue, marshalPacket(a.sourcePort, a.destinationPort, a.peerVerificationTag, []*chunk{a.storedInit}))
}

func (a *Association) sendCookieEcho() {
	if a.storedCookieEcho == nil {
		return
	}
	a.controlQueue = append(a.controlQueue, a.marshal(a.storedCookieEcho))
}

func (a *Association) handleInbound(p *packet, now time.Time) error {
	if err := p.check(); err != nil {
		return nil
	}
	a.delayedAckTriggered = false
	a.immediateAckTriggered = false
	for _, c := range p.chunks {
		if err := a.handleChunk(p, c, now); err != nil {
			return err
		}
	}
	if a.immediateAckTriggered {
		a.ack = ackImmediate
		a.timers.stop(timerAck)
	} else if a.delayedAckTriggered {
		a.ack = ackDelay
		a.timers.start(timerAck, now, ackInterval)
	}
	return nil
}

func (a *Association) handleChunk(p *packet, c *chunk, now time.Time) error {
	if err := c.check(); err != nil {
		return err
	}
	var reply [][]byte
	var err error
	switch c.typ {
	case ctInit:
		reply, err = a.handleInit(p, c)
	case ctInitAck:
		err = a.handleInitAck(p, c, now)
	case ctAbort:
		detail := ""
		for _, e := range c.causes {
			if e.code == causeUserInitiatedAbort {
				a.close(AssociationError{Kind: ErrorReset})
				return nil
			}
			detail += fmt.Sprintf("(%d)", e.code)
		}
		return fmt.Errorf("abort chunk, with following errors: %s", detail)
	case ctError:
		detail := ""
		for _, e := range c.causes {
			detail += fmt.Sprintf("(%d)", e.code)
		}
		return fmt.Errorf("abort chunk, with following errors: %s", detail)
	case ctHeartbeat:
		if c.hasHeartbeatInfo {
			reply = [][]byte{a.marshal(&chunk{typ: ctHeartbeatAck, heartbeatInfo: c.heartbeatInfo, hasHeartbeatInfo: true})}
		}
	case ctCookieEcho:
		reply = a.handleCookieEcho(c)
	case ctCookieAck:
		a.handleCookieAck()
	case ctPayloadData:
		reply, err = a.handleData(c.data)
	case ctSack:
		err = a.handleSack(c, now)
	case ctReconfig:
		reply, err = a.handleReconfig(c)
	case ctForwardTSN:
		reply, err = a.handleForwardTSN(c)
	case ctShutdown:
		a.handleShutdown()
	case ctShutdownAck:
		if a.state == stateShutdownSent || a.state == stateShutdownAckSent {
			a.timers.stop(timerT2Shutdown)
			a.willSendShutdownComplete = true
		}
	case ctShutdownComplete:
		if a.state == stateShutdownAckSent {
			a.timers.stop(timerT2Shutdown)
			a.close(AssociationError{Kind: ErrorAssociationClosed})
		}
	default:
		return errChunkTypeUnhandled
	}
	if err != nil {
		return err
	}
	a.controlQueue = append(a.controlQueue, reply...)
	return nil
}

func (a *Association) handleInit(p *packet, c *chunk) ([][]byte, error) {
	if a.state != stateClosed && a.state != stateCookieWait && a.state != stateCookieEchoed {
		return nil, errHandleInitState
	}
	a.myMaxNumInbound = min(c.numInbound, a.myMaxNumInbound)
	a.myMaxNumOutbound = min(c.numOutbound, a.myMaxNumOutbound)
	a.peerVerificationTag = c.initiateTag
	a.sourcePort = p.destinationPort
	a.destinationPort = p.sourcePort
	if c.initialTSN == 0 {
		a.peerLastTSN = ^uint32(0)
	} else {
		a.peerLastTSN = c.initialTSN - 1
	}
	a.rwnd = c.arwnd
	a.ssthresh = a.rwnd
	if c.forwardTSNPeer {
		a.useForwardTSN = true
	}
	if a.myCookie == nil {
		a.myCookie = make([]byte, stateCookieLength)
		_, _ = rand.Read(a.myCookie)
	}
	ack := &chunk{
		typ:         ctInitAck,
		initialTSN:  a.myNextTSN,
		numOutbound: a.myMaxNumOutbound,
		numInbound:  a.myMaxNumInbound,
		initiateTag: a.myVerificationTag,
		arwnd:       a.maxReceiveBuffer,
		cookie:      a.myCookie,
		hasCookie:   true,
	}
	return [][]byte{a.marshal(ack)}, nil
}

func (a *Association) handleInitAck(p *packet, c *chunk, now time.Time) error {
	if a.state != stateCookieWait {
		return nil
	}
	a.myMaxNumInbound = min(c.numInbound, a.myMaxNumInbound)
	a.myMaxNumOutbound = min(c.numOutbound, a.myMaxNumOutbound)
	a.peerVerificationTag = c.initiateTag
	if c.initialTSN == 0 {
		a.peerLastTSN = ^uint32(0)
	} else {
		a.peerLastTSN = c.initialTSN - 1
	}
	if a.sourcePort != p.destinationPort || a.destinationPort != p.sourcePort {
		return nil
	}
	a.rwnd = c.arwnd
	a.ssthresh = a.rwnd
	a.timers.stop(timerT1Init)
	a.storedInit = nil
	if c.forwardTSNPeer {
		a.useForwardTSN = true
	}
	if !c.hasCookie {
		return errInitAckNoCookie
	}
	a.storedCookieEcho = &chunk{typ: ctCookieEcho, cookie: c.cookie, hasCookie: true}
	a.sendCookieEcho()
	a.timers.start(timerT1Cookie, now, a.rto.rto)
	a.state = stateCookieEchoed
	return nil
}

func (a *Association) handleCookieEcho(c *chunk) [][]byte {
	if a.myCookie == nil {
		return nil
	}
	switch a.state {
	case stateEstablished:
		if subtle.ConstantTimeCompare(a.myCookie, c.cookie) != 1 {
			return nil
		}
	case stateClosed, stateCookieWait, stateCookieEchoed:
		if subtle.ConstantTimeCompare(a.myCookie, c.cookie) != 1 {
			return nil
		}
		a.timers.stop(timerT1Init)
		a.storedInit = nil
		a.timers.stop(timerT1Cookie)
		a.storedCookieEcho = nil
		a.events = append(a.events, Event{Kind: EventConnected})
		a.state = stateEstablished
		a.handshakeDone = true
	default:
		return nil
	}
	return [][]byte{a.marshal(&chunk{typ: ctCookieAck})}
}

func (a *Association) handleCookieAck() {
	if a.state != stateCookieEchoed {
		return
	}
	a.timers.stop(timerT1Cookie)
	a.storedCookieEcho = nil
	a.events = append(a.events, Event{Kind: EventConnected})
	a.state = stateEstablished
	a.handshakeDone = true
}

func (a *Association) hasReadableData() bool {
	for _, s := range a.streams {
		if s.reassembly.isReadable() {
			return true
		}
	}
	return false
}

func (a *Association) myReceiverWindowCredit() uint32 {
	queued := uint32(0)
	for _, s := range a.streams {
		queued += uint32(s.reassembly.nBytes)
	}
	if queued > a.maxReceiveBuffer {
		return 0
	}
	return a.maxReceiveBuffer - queued
}

func (a *Association) handleData(d *dataChunk) ([][]byte, error) {
	canPush := a.payloadQueue.canPush(d, a.peerLastTSN)
	handled := false
	if canPush {
		a.getOrCreateStream(d.streamID)
		if a.myReceiverWindowCredit() > 0 {
			a.payloadQueue.push(d, a.peerLastTSN)
			handled = true
		} else {
			last, ok := a.payloadQueue.lastTSNReceived()
			fillsGap := ok && sna32LT(d.tsn, last)
			unblocks := d.tsn == a.peerLastTSN+1 && !a.hasReadableData()
			if fillsGap || unblocks {
				a.payloadQueue.push(d, a.peerLastTSN)
				handled = true
			}
		}
	}
	if handled {
		if s, ok := a.streams[d.streamID]; ok {
			a.events = append(a.events, Event{Kind: EventDatagramReceived})
			if s.reassembly.push(d) && s.reassembly.isReadable() {
				a.events = append(a.events, Event{Kind: EventStreamReadable, StreamID: s.id})
			}
		}
	}
	return a.handlePeerLastTSNAndAck(d.immediateSack)
}

func (a *Association) handlePeerLastTSNAndAck(immediate bool) ([][]byte, error) {
	var reply [][]byte
	for {
		if _, ok := a.payloadQueue.pop(a.peerLastTSN + 1); !ok {
			break
		}
		a.peerLastTSN++
		for _, req := range a.sortedResetRequests() {
			r, err := a.resetStreamsIfAny(req, false)
			if err != nil {
				return nil, err
			}
			reply = append(reply, r...)
		}
	}
	loss := a.payloadQueue.len() > 0
	if a.ack != ackImmediate && !immediate && !loss {
		if a.ack == ackIdle {
			a.delayedAckTriggered = true
		} else {
			a.immediateAckTriggered = true
		}
	} else {
		a.immediateAckTriggered = true
	}
	return reply, nil
}

func (a *Association) sortedResetRequests() []*outgoingResetRequest {
	keys := make([]uint32, 0, len(a.reconfigRequests))
	for k := range a.reconfigRequests {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	out := make([]*outgoingResetRequest, 0, len(keys))
	for _, k := range keys {
		out = append(out, a.reconfigRequests[k])
	}
	return out
}

func (a *Association) handleSack(c *chunk, now time.Time) error {
	st := a.state
	if st != stateEstablished && st != stateShutdownPending && st != stateShutdownReceived {
		return nil
	}
	if sna32GT(a.cumulativeTSNAck, c.cumulativeTSN) {
		return nil
	}
	perStream, total, htna, err := a.processSelectiveAck(c, now)
	if err != nil {
		return err
	}
	advanced := false
	if sna32LT(a.cumulativeTSNAck, c.cumulativeTSN) {
		a.cumulativeTSNAck = c.cumulativeTSN
		advanced = true
		a.onCumulativeAdvanced(total, now)
	}
	a.releaseStreamBuffers(perStream)
	outstanding := uint32(a.inflightQueue.nBytes)
	if outstanding >= c.arwnd {
		a.rwnd = 0
	} else {
		a.rwnd = c.arwnd - outstanding
	}
	if err := a.processFastRetransmission(c.cumulativeTSN, htna, advanced); err != nil {
		return err
	}
	if a.useForwardTSN {
		if sna32LT(a.advancedPeerTSN, a.cumulativeTSNAck) {
			a.advancedPeerTSN = a.cumulativeTSNAck
			clear(a.fwdTSNStreamMap)
		}
		a.advancePeerAckPoint()
	}
	a.postprocessSack(st, now)
	return nil
}

func (a *Association) isCurrentStreamData(c *dataChunk) bool {
	s, ok := a.streams[c.streamID]
	return ok && s.generation == c.generation
}

func (a *Association) measureRTT(c *dataChunk, now time.Time) {
	a.minTSN2MeasureRTT = a.myNextTSN
	if !c.since.IsZero() {
		a.rto.setNewRTT(uint64(now.Sub(c.since).Milliseconds()))
	}
}

func (a *Association) processSelectiveAck(d *chunk, now time.Time) (map[uint16]int, int, uint32, error) {
	perStream := map[uint16]int{}
	total := 0
	newlyAcked := false
	var earliest uint32
	hasEarliest := false
	for _, tsn := range a.inflightQueue.sorted {
		if c, ok := a.inflightQueue.get(tsn); ok && c.isOutstanding() {
			earliest = tsn
			hasEarliest = true
			break
		}
	}
	for i := a.cumulativeTSNAck + 1; sna32LTE(i, d.cumulativeTSN); i++ {
		c, ok := a.inflightQueue.pop(i)
		if !ok {
			return nil, 0, 0, errInflightQueueTSNPop
		}
		if c.acknowledge() {
			newlyAcked = newlyAcked || c.nsent > 0
			n := len(c.userData)
			total += n
			if a.isCurrentStreamData(c) {
				perStream[c.streamID] += n
			}
			if !c.abandoned && c.nsent == 1 && sna32GTE(c.tsn, a.minTSN2MeasureRTT) {
				a.measureRTT(c, now)
			}
		}
		if a.inFastRecovery && c.tsn == a.fastRecoverExit {
			a.inFastRecovery = false
		}
	}
	htna := d.cumulativeTSN
	for _, g := range d.gapBlocks {
		for i := uint32(g.start); i <= uint32(g.end); i++ {
			tsn := d.cumulativeTSN + i
			newly := a.inflightQueue.acknowledge(tsn)
			n := 0
			if newly {
				n = a.inflightQueue.releasePayload(tsn)
			}
			c, ok := a.inflightQueue.get(tsn)
			if !ok {
				return nil, 0, 0, errTSNRequestNotExist
			}
			if newly {
				newlyAcked = newlyAcked || c.nsent > 0
				total += n
				if a.isCurrentStreamData(c) {
					perStream[c.streamID] += n
				}
				if !c.abandoned && c.nsent == 1 {
					a.measureRTT(c, now)
				}
				if sna32LT(htna, tsn) {
					htna = tsn
				}
			}
		}
	}
	if newlyAcked {
		a.timers.retrans[timerT3RTX] = 0
	}
	if hasEarliest {
		c, ok := a.inflightQueue.get(earliest)
		if sna32LTE(earliest, d.cumulativeTSN) || (ok && c.acknowledged) {
			a.timers.set(timerT3RTX, time.Time{}, false)
		}
	}
	return perStream, total, htna, nil
}

func (a *Association) onCumulativeAdvanced(total int, now time.Time) {
	if a.inflightQueue.len() == 0 {
		a.timers.stop(timerT3RTX)
	} else {
		a.timers.startIfIdle(timerT3RTX, now, a.rto.rto)
	}
	if a.cwnd <= a.ssthresh {
		if !a.inFastRecovery && a.pendingQueue.len() > 0 {
			a.cwnd += min(uint32(total), a.cwnd)
		}
	} else {
		a.partialBytesAcked += uint32(total)
		if a.partialBytesAcked >= a.cwnd && a.pendingQueue.len() > 0 {
			a.partialBytesAcked -= a.cwnd
			a.cwnd += a.mtu
		}
	}
}

func (a *Association) processFastRetransmission(cum, htna uint32, advanced bool) error {
	if !a.inFastRecovery || advanced {
		maxTSN := htna
		if a.inFastRecovery {
			maxTSN = cum + uint32(a.inflightQueue.len()) + 1
		}
		for tsn := cum + 1; sna32LT(tsn, maxTSN); tsn++ {
			c, ok := a.inflightQueue.get(tsn)
			if !ok {
				return errTSNRequestNotExist
			}
			if c.isOutstanding() && c.missIndicator < 3 {
				c.missIndicator++
				if c.missIndicator == 3 && !a.inFastRecovery {
					a.inFastRecovery = true
					a.fastRecoverExit = htna
					a.ssthresh = max(a.cwnd/2, 4*a.mtu)
					a.cwnd = a.ssthresh
					a.partialBytesAcked = 0
					a.willRetransmitFast = true
				}
			}
		}
	}
	if a.inFastRecovery && advanced {
		a.willRetransmitFast = true
	}
	return nil
}

func (a *Association) postprocessSack(st state, now time.Time) {
	if a.inflightQueue.len() > 0 {
		a.timers.startIfIdle(timerT3RTX, now, a.rto.rto)
	} else if st == stateShutdownPending {
		a.willSendShutdown = true
		a.state = stateShutdownSent
	} else if st == stateShutdownReceived {
		a.willSendShutdownAck = true
		a.state = stateShutdownAckSent
	}
}

func (a *Association) releaseStreamBuffers(perStream map[uint16]int) {
	ids := make([]int, 0, len(perStream))
	for id := range perStream {
		ids = append(ids, int(id))
	}
	sort.Ints(ids)
	for _, i := range ids {
		id := uint16(i)
		n := perStream[id]
		if n > 0 {
			a.events = append(a.events, Event{Kind: EventBufferedAmountReleased, StreamID: id, Bytes: n})
		}
		if s, ok := a.streams[id]; ok && s.onBufferReleased(n) {
			a.events = append(a.events, Event{Kind: EventBufferedAmountLow, StreamID: id})
		}
	}
}

func (a *Association) handleReconfig(c *chunk) ([][]byte, error) {
	var reply [][]byte
	for _, p := range []*reconfigParam{c.paramA, c.paramB} {
		if p == nil {
			continue
		}
		r, err := a.handleReconfigParam(p)
		if err != nil {
			return nil, err
		}
		reply = append(reply, r...)
	}
	return reply, nil
}

func (a *Association) handleReconfigParam(p *reconfigParam) ([][]byte, error) {
	switch {
	case p.reset != nil:
		a.reconfigRequests[p.reset.requestSeq] = p.reset
		return a.resetStreamsIfAny(p.reset, true)
	case p.response != nil:
		delete(a.reconfigs, p.response.responseSeq)
		if len(a.reconfigs) == 0 {
			a.timers.stop(timerReconfig)
		}
		return nil, nil
	}
	return nil, errParameterType
}

func (a *Association) retryDeferredResets(id uint16) {
	var reply [][]byte
	for _, p := range a.sortedResetRequests() {
		named := false
		for _, s := range p.streams {
			if s == id {
				named = true
				break
			}
		}
		if !named {
			continue
		}
		if r, err := a.resetStreamsIfAny(p, true); err == nil {
			reply = append(reply, r...)
		}
	}
	a.controlQueue = append(a.controlQueue, reply...)
}

func (a *Association) resetStreamsIfAny(p *outgoingResetRequest, respond bool) ([][]byte, error) {
	result := reconfigSuccessPerformed
	var toReset []uint16
	if sna32LTE(p.senderLast, a.peerLastTSN) {
		draining := map[uint16]bool{}
		for _, id := range p.streams {
			if s, ok := a.streams[id]; ok && s.reassembly.isReadable() {
				draining[id] = true
			}
		}
		for _, id := range p.streams {
			if draining[id] {
				continue
			}
			if _, ok := a.streams[id]; ok {
				if respond {
					toReset = append(toReset, id)
				}
				a.unregisterStream(id, AssociationError{Kind: ErrorReset})
			}
		}
		if len(draining) == 0 {
			delete(a.reconfigRequests, p.requestSeq)
		} else {
			result = reconfigInProgress
		}
	} else {
		result = reconfigInProgress
	}
	var reply [][]byte
	if len(toReset) > 0 {
		rsn := a.myNextRSN
		a.myNextRSN++
		c := &chunk{typ: ctReconfig, paramA: &reconfigParam{reset: &outgoingResetRequest{
			requestSeq:  rsn,
			responseSeq: p.requestSeq,
			senderLast:  a.myNextTSN - 1,
			streams:     toReset,
		}}}
		a.reconfigs[rsn] = c
		reply = append(reply, a.marshal(c))
	}
	reply = append(reply, a.marshal(&chunk{typ: ctReconfig, paramA: &reconfigParam{response: &reconfigResponse{
		responseSeq: p.requestSeq,
		result:      result,
	}}}))
	return reply, nil
}

func (a *Association) handleForwardTSN(c *chunk) ([][]byte, error) {
	if !a.useForwardTSN {
		return [][]byte{a.marshal(&chunk{typ: ctError, causes: []errorCause{{code: causeUnrecognizedChunkType}}})}, nil
	}
	if sna32LTE(c.newCumulativeTSN, a.peerLastTSN) {
		a.ack = ackImmediate
		a.timers.stop(timerAck)
		return nil, nil
	}
	for sna32LT(a.peerLastTSN, c.newCumulativeTSN) {
		a.payloadQueue.pop(a.peerLastTSN + 1)
		a.peerLastTSN++
	}
	for _, f := range c.streams {
		if s, ok := a.streams[f.identifier]; ok {
			if !s.unordered {
				s.reassembly.forwardTSNForOrdered(f.sequence)
			}
			if s.reassembly.isReadable() {
				a.events = append(a.events, Event{Kind: EventStreamReadable, StreamID: s.id})
			}
		}
	}
	ids := make([]int, 0, len(a.streams))
	for id := range a.streams {
		ids = append(ids, int(id))
	}
	sort.Ints(ids)
	for _, i := range ids {
		s := a.streams[uint16(i)]
		if s.unordered {
			s.reassembly.forwardTSNForUnordered(c.newCumulativeTSN)
		}
		if s.reassembly.isReadable() {
			a.events = append(a.events, Event{Kind: EventStreamReadable, StreamID: s.id})
		}
	}
	return a.handlePeerLastTSNAndAck(false)
}

func (a *Association) handleShutdown() {
	switch a.state {
	case stateEstablished:
		if a.inflightQueue.len() > 0 {
			a.state = stateShutdownReceived
		} else {
			a.willSendShutdownAck = true
			a.state = stateShutdownAckSent
		}
	case stateShutdownSent:
		a.willSendShutdownAck = true
		a.state = stateShutdownAckSent
	}
}

func (a *Association) gatherOutbound(now time.Time) ([][]byte, bool) {
	raw := a.controlQueue
	a.controlQueue = nil
	switch a.state {
	case stateEstablished:
		raw = a.gatherRetransmit(raw, now)
		if a.state == stateClosed {
			return nil, false
		}
		raw = a.gatherDataAndReconfig(raw, now)
		if a.state == stateClosed {
			return nil, false
		}
		raw = a.gatherFastRetransmit(raw, now)
		if a.state == stateClosed {
			return nil, false
		}
		raw = a.gatherSack(raw)
		raw = a.gatherForwardTSN(raw)
		return raw, true
	case stateShutdownPending, stateShutdownSent, stateShutdownReceived:
		raw = a.gatherRetransmit(raw, now)
		if a.state == stateClosed {
			return nil, false
		}
		raw = a.gatherFastRetransmit(raw, now)
		if a.state == stateClosed {
			return nil, false
		}
		raw = a.gatherSack(raw)
		raw = a.gatherForwardTSN(raw)
		return a.gatherShutdown(raw, now)
	case stateShutdownAckSent:
		return a.gatherShutdown(raw, now)
	}
	return raw, true
}

func (a *Association) gatherRetransmit(raw [][]byte, now time.Time) [][]byte {
	if !a.t3RetransmitPending {
		return raw
	}
	if err := a.dataPacketsToRetransmit(now, &raw); err != nil {
		a.failMessageQueue()
		return nil
	}
	return raw
}

func (a *Association) dataPacketsToRetransmit(now time.Time, raw *[][]byte) error {
	awnd := min(a.cwnd, a.rwnd)
	var chunks []*dataChunk
	bytesToSend := 0
	remaining := false
	for i := uint32(0); ; i++ {
		tsn := a.cumulativeTSNAck + i + 1
		c, ok := a.inflightQueue.get(tsn)
		if !ok {
			break
		}
		if !c.retransmit {
			continue
		}
		abandoned, err := a.abandonRetransmitCandidate(tsn, now)
		if err != nil {
			return err
		}
		if abandoned {
			kept := chunks[:0]
			bytesToSend = 0
			for _, k := range chunks {
				if kc, ok := a.inflightQueue.get(k.tsn); ok && !kc.abandoned {
					kept = append(kept, k)
					bytesToSend += len(k.userData)
				}
			}
			chunks = kept
			continue
		}
		c, ok = a.inflightQueue.get(tsn)
		if !ok {
			break
		}
		done := false
		if i == 0 && a.rwnd < uint32(len(c.userData)) {
			done = true
			remaining = true
		} else if bytesToSend+len(c.userData) > int(awnd) {
			remaining = true
			break
		}
		bytesToSend += len(c.userData)
		chunks = append(chunks, c)
		if done {
			break
		}
	}
	a.t3RetransmitPending = remaining
	out := make([]*dataChunk, 0, len(chunks))
	for _, k := range chunks {
		if c, ok := a.inflightQueue.get(k.tsn); ok {
			c.retransmit = false
			c.nsent++
			out = append(out, c.clone())
		}
	}
	*raw = a.bundle(out, *raw)
	return nil
}

func (a *Association) gatherDataAndReconfig(raw [][]byte, now time.Time) [][]byte {
	chunks, toReset := a.popPendingToSend(now)
	if a.state == stateClosed {
		return nil
	}
	if len(chunks) > 0 {
		a.timers.startIfIdle(timerT3RTX, now, a.rto.rto)
		raw = a.bundle(chunks, raw)
	}
	if len(toReset) > 0 || a.willRetransmitRecfg {
		if a.willRetransmitRecfg {
			a.willRetransmitRecfg = false
			keys := make([]uint32, 0, len(a.reconfigs))
			for k := range a.reconfigs {
				keys = append(keys, k)
			}
			sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
			for _, k := range keys {
				raw = append(raw, a.marshal(a.reconfigs[k]))
			}
		}
		if len(toReset) > 0 {
			rsn := a.myNextRSN
			a.myNextRSN++
			c := &chunk{typ: ctReconfig, paramA: &reconfigParam{reset: &outgoingResetRequest{
				requestSeq: rsn,
				senderLast: a.myNextTSN - 1,
				streams:    toReset,
			}}}
			a.reconfigs[rsn] = c
			raw = append(raw, a.marshal(c))
		}
		if len(a.reconfigs) > 0 {
			a.timers.start(timerReconfig, now, a.rto.rto)
		}
	}
	return raw
}

func (a *Association) gatherFastRetransmit(raw [][]byte, now time.Time) [][]byte {
	if !a.willRetransmitFast {
		return raw
	}
	a.willRetransmitFast = false
	var toSend []*dataChunk
	size := uint32(commonHeaderSize)
	for i := uint32(0); ; i++ {
		tsn := a.cumulativeTSNAck + i + 1
		c, ok := a.inflightQueue.get(tsn)
		if !ok {
			break
		}
		if !c.isFastRetransmitCandidate() {
			continue
		}
		abandoned, err := a.abandonRetransmitCandidate(tsn, now)
		if err != nil {
			a.failMessageQueue()
			return nil
		}
		if abandoned {
			kept := toSend[:0]
			size = commonHeaderSize
			for _, k := range toSend {
				if kc, ok := a.inflightQueue.get(k.tsn); ok && !kc.abandoned {
					kept = append(kept, k)
					size += padded(dataChunkHeader + uint32(len(k.userData)))
				}
			}
			toSend = kept
			continue
		}
		c, ok = a.inflightQueue.get(tsn)
		if !ok {
			break
		}
		wire := padded(dataChunkHeader + uint32(len(c.userData)))
		if a.mtu < size+wire {
			break
		}
		size += wire
		toSend = append(toSend, c)
	}
	out := make([]*dataChunk, 0, len(toSend))
	for _, k := range toSend {
		if c, ok := a.inflightQueue.get(k.tsn); ok {
			c.nsent++
			out = append(out, c.clone())
		}
	}
	return a.bundle(out, raw)
}

func padded(n uint32) uint32 {
	return (n + 3) &^ 3
}

func (a *Association) gatherSack(raw [][]byte) [][]byte {
	if a.ack != ackImmediate {
		return raw
	}
	a.ack = ackIdle
	sack := &chunk{
		typ:           ctSack,
		cumulativeTSN: a.peerLastTSN,
		arwnd:         a.myReceiverWindowCredit(),
		gapBlocks:     a.payloadQueue.gapAckBlocks(a.peerLastTSN),
		duplicates:    a.payloadQueue.popDuplicates(),
	}
	return append(raw, a.marshal(sack))
}

func (a *Association) gatherForwardTSN(raw [][]byte) [][]byte {
	if !a.willSendForwardTSN {
		return raw
	}
	a.willSendForwardTSN = false
	if !sna32GT(a.advancedPeerTSN, a.cumulativeTSNAck) {
		return raw
	}
	f := &chunk{typ: ctForwardTSN, newCumulativeTSN: a.advancedPeerTSN}
	ids := make([]int, 0, len(a.fwdTSNStreamMap))
	for id := range a.fwdTSNStreamMap {
		ids = append(ids, int(id))
	}
	sort.Ints(ids)
	for _, id := range ids {
		f.streams = append(f.streams, forwardStream{identifier: uint16(id), sequence: a.fwdTSNStreamMap[uint16(id)]})
	}
	return append(raw, a.marshal(f))
}

func (a *Association) gatherShutdown(raw [][]byte, now time.Time) ([][]byte, bool) {
	ok := true
	switch {
	case a.willSendShutdown:
		a.willSendShutdown = false
		a.timers.start(timerT2Shutdown, now, a.rto.rto)
		raw = append(raw, a.marshal(&chunk{typ: ctShutdown, cumulativeTSN: a.cumulativeTSNAck}))
	case a.willSendShutdownAck:
		a.willSendShutdownAck = false
		a.timers.start(timerT2Shutdown, now, a.rto.rto)
		raw = append(raw, a.marshal(&chunk{typ: ctShutdownAck}))
	case a.willSendShutdownComplete:
		a.willSendShutdownComplete = false
		raw = append(raw, a.marshal(&chunk{typ: ctShutdownComplete}))
		ok = false
	}
	return raw, ok
}

func (a *Association) advancePeerAckPoint() {
	tsn := a.advancedPeerTSN + 1
	for {
		c, ok := a.inflightQueue.get(tsn)
		if !ok || !c.abandoned {
			break
		}
		a.advancedPeerTSN = tsn
		if !c.unordered {
			if cur, ok := a.fwdTSNStreamMap[c.streamID]; !ok || sna16LT(cur, c.ssn) {
				a.fwdTSNStreamMap[c.streamID] = c.ssn
			}
		}
		tsn++
	}
	if sna32GT(a.advancedPeerTSN, a.cumulativeTSNAck) {
		a.willSendForwardTSN = true
	} else {
		clear(a.fwdTSNStreamMap)
	}
}

func (a *Association) policyExhausted(c *dataChunk, now time.Time, candidate bool) bool {
	if !a.useForwardTSN {
		return false
	}
	switch c.reliability.kind {
	case ReliabilityTimed:
		return !now.Before(c.reliability.deadline) && (!c.reliability.deadline.Equal(c.createdAt) || candidate)
	case ReliabilityRexmit:
		return candidate && c.nsent > c.reliability.maxRetransmits
	}
	return false
}

func (a *Association) abandonRetransmitCandidate(tsn uint32, now time.Time) (bool, error) {
	c, ok := a.inflightQueue.get(tsn)
	if !ok {
		return false, errMissingRetransmitTSN
	}
	if !a.policyExhausted(c, now, true) {
		return false, nil
	}
	if a.abandonMessage(c.messageID, tsn, true) {
		a.onMessagesAbandoned(now)
	}
	return true, nil
}

func (a *Association) abandonMessage(id uint64, sentTSN uint32, hasSent bool) bool {
	var inflight []uint32
	if c, ok := a.inflightQueue.get(sentTSN); hasSent && ok && c.messageID == id && c.beginning && c.ending {
		inflight = []uint32{sentTSN}
	} else {
		inflight = a.inflightQueue.messageTSNs(id)
	}
	released := map[uint16]int{}
	changed := false
	tail := a.pendingQueue.drainMessage(id)
	assign := len(inflight) > 0 || (len(tail) > 0 && (!tail[0].beginning || !tail[0].unordered))
	for _, c := range tail {
		if assign {
			c.tsn = a.myNextTSN
			a.myNextTSN++
			inflight = append(inflight, c.tsn)
			a.inflightQueue.pushNoCheck(c)
		} else {
			if a.isCurrentStreamData(c) {
				released[c.streamID] += len(c.userData)
			}
			changed = true
		}
	}
	for _, tsn := range inflight {
		c, ok := a.inflightQueue.get(tsn)
		if !ok {
			continue
		}
		if !c.abandoned {
			changed = true
		}
		c.markAbandoned()
		n := a.inflightQueue.releasePayload(tsn)
		if n > 0 && a.isCurrentStreamData(c) {
			released[c.streamID] += n
		}
	}
	a.releaseStreamBuffers(released)
	return changed
}

func (a *Association) failMessageQueue() {
	a.close(AssociationError{Kind: ErrorTransport})
	a.controlQueue = nil
}

func (a *Association) onMessagesAbandoned(now time.Time) {
	a.advancePeerAckPoint()
	if sna32GT(a.advancedPeerTSN, a.cumulativeTSNAck) {
		a.timers.startIfIdle(timerT3RTX, now, a.rto.rto)
	}
}

func (a *Association) abandonUnretransmittable(now time.Time) {
	selected := map[uint64]bool{}
	type pick struct {
		id  uint64
		tsn uint32
	}
	var picks []pick
	for _, tsn := range a.inflightQueue.sorted {
		c, ok := a.inflightQueue.get(tsn)
		if !ok {
			continue
		}
		if c.isOutstanding() && a.policyExhausted(c, now, c.isOutstanding()) && c.messageID != 0 && !selected[c.messageID] {
			selected[c.messageID] = true
			picks = append(picks, pick{c.messageID, tsn})
		}
	}
	changed := false
	for _, p := range picks {
		if a.abandonMessage(p.id, p.tsn, true) {
			changed = true
		}
	}
	if changed {
		a.onMessagesAbandoned(now)
	}
}

func (a *Association) pendingMessageExpired(c *dataChunk, now time.Time) bool {
	return (!c.beginning || c.unordered) && c.reliability.kind == ReliabilityTimed && !c.reliability.deadline.Equal(c.createdAt) &&
		a.useForwardTSN && !now.Before(c.reliability.deadline)
}

func (a *Association) popPendingToSend(now time.Time) ([]*dataChunk, []uint16) {
	var chunks []*dataChunk
	var toReset []uint16
	if a.pendingQueue.len() == 0 {
		return nil, nil
	}
	for {
		c := a.pendingQueue.peek()
		if c == nil {
			if id, ok := a.pendingQueue.popReadyReset(); ok {
				toReset = append(toReset, id)
				continue
			}
			break
		}
		if len(c.userData) == 0 {
			a.failMessageQueue()
			return nil, nil
		}
		if a.pendingMessageExpired(c, now) {
			if a.abandonMessage(c.messageID, 0, false) {
				a.onMessagesAbandoned(now)
			}
			continue
		}
		dataLen := len(c.userData)
		if a.inflightQueue.nBytes+dataLen > int(a.cwnd) {
			break
		}
		if dataLen > int(a.rwnd) {
			break
		}
		moved := a.movePendingToInflight(c.beginning, c.unordered, now)
		if moved == nil {
			a.failMessageQueue()
			return nil, nil
		}
		a.rwnd -= uint32(dataLen)
		chunks = append(chunks, moved)
	}
	if len(chunks) == 0 && a.inflightQueue.len() == 0 {
		if c := a.pendingQueue.peek(); c != nil {
			moved := a.movePendingToInflight(c.beginning, c.unordered, now)
			if moved == nil {
				a.failMessageQueue()
				return nil, nil
			}
			chunks = append(chunks, moved)
		}
	}
	return chunks, toReset
}

func (a *Association) movePendingToInflight(beginning, unordered bool, now time.Time) *dataChunk {
	c := a.pendingQueue.pop(beginning, unordered)
	if c == nil {
		return nil
	}
	c.tsn = a.myNextTSN
	a.myNextTSN++
	c.since = now
	c.nsent = 1
	a.inflightQueue.pushNoCheck(c)
	return c.clone()
}

func (a *Association) bundle(chunks []*dataChunk, raw [][]byte) [][]byte {
	if len(chunks) == 0 {
		return raw
	}
	var bundle []*chunk
	size := uint32(commonHeaderSize)
	for _, c := range chunks {
		wire := padded(dataChunkHeader + uint32(len(c.userData)))
		if size+wire > a.mtu && len(bundle) > 0 {
			raw = append(raw, marshalPacket(a.sourcePort, a.destinationPort, a.peerVerificationTag, bundle))
			bundle = nil
			size = commonHeaderSize
		}
		size += wire
		bundle = append(bundle, &chunk{typ: ctPayloadData, data: c})
	}
	return append(raw, marshalPacket(a.sourcePort, a.destinationPort, a.peerVerificationTag, bundle))
}

func (a *Association) onRetransmissionTimeout(id timerID, _ int, now time.Time) {
	switch id {
	case timerT1Init:
		a.sendInit(a.sourcePort)
	case timerT1Cookie:
		a.sendCookieEcho()
	case timerT2Shutdown:
		switch a.state {
		case stateShutdownSent:
			a.willSendShutdown = true
		case stateShutdownAckSent:
			a.willSendShutdownAck = true
		}
	case timerT3RTX:
		a.rto.backoff()
		a.abandonUnretransmittable(now)
		if a.state == stateClosed {
			return
		}
		a.ssthresh = max(a.cwnd/2, 4*a.mtu)
		a.cwnd = a.mtu
		if a.useForwardTSN {
			a.advancePeerAckPoint()
		}
		a.inflightQueue.markAllToRetransmit()
		a.t3RetransmitPending = true
	case timerReconfig:
		a.willRetransmitRecfg = true
	}
}

func (a *Association) onRetransmissionFailure(id timerID) {
	switch id {
	case timerT1Init:
		a.err = &AssociationError{Kind: ErrorHandshakeFailed, Detail: errHandshakeInitAck.Error()}
	case timerT1Cookie:
		a.err = &AssociationError{Kind: ErrorHandshakeFailed, Detail: errHandshakeCookieEcho.Error()}
	}
}
