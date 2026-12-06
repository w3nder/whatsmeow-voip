package sctp

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
)

const (
	commonHeaderSize   = 12
	chunkHeaderSize    = 4
	dataChunkHeader    = 16
	payloadDataHeader  = 12
	selectiveAckHeader = 12
	initChunkMinLength = 16
)

const (
	ctPayloadData      uint8 = 0
	ctInit             uint8 = 1
	ctInitAck          uint8 = 2
	ctSack             uint8 = 3
	ctHeartbeat        uint8 = 4
	ctHeartbeatAck     uint8 = 5
	ctAbort            uint8 = 6
	ctShutdown         uint8 = 7
	ctShutdownAck      uint8 = 8
	ctError            uint8 = 9
	ctCookieEcho       uint8 = 10
	ctCookieAck        uint8 = 11
	ctShutdownComplete uint8 = 14
	ctReconfig         uint8 = 130
	ctForwardTSN       uint8 = 192
)

const (
	ptHeartbeatInfo        uint16 = 1
	ptStateCookie          uint16 = 7
	ptOutgoingResetRequest uint16 = 13
	ptReconfigResponse     uint16 = 16
	ptSupportedExtensions  uint16 = 0x8008
)

const (
	causeUnrecognizedChunkType uint16 = 6
	causeUserInitiatedAbort    uint16 = 12
)

const (
	reconfigSuccessNOP       uint32 = 0
	reconfigSuccessPerformed uint32 = 1
	reconfigDenied           uint32 = 2
	reconfigInProgress       uint32 = 6
)

var (
	errPacketTooSmall      = errors.New("raw is smaller than the minimum length for a SCTP packet")
	errChecksumMismatch    = errors.New("checksum mismatch theirs")
	errChunkTooShort       = errors.New("chunk too short")
	errChunkLength         = errors.New("chunk length exceeds the packet")
	errUnknownChunkType    = errors.New("unmarshal unknown chunk type")
	errParamTooShort       = errors.New("param too short")
	errSourcePortZero      = errors.New("sctp packet must not have a source port of 0")
	errDestinationPortZero = errors.New("sctp packet must not have a destination port of 0")
	errInitBundled         = errors.New("init chunk must not be bundled with any other chunk")
	errInitTagNotZero      = errors.New("init chunk expects a verification tag of 0 on the packet when out-of-the-blue")
	errInitTagZero         = errors.New("chunk Value isn't long enough for mandatory parameters exp")
	errInitInboundZero     = errors.New("init inbound stream request must be > 0")
	errInitOutboundZero    = errors.New("init outbound stream request must be > 0")
	errInitRwnd            = errors.New("init advertised receiver window credit should be at least 1500")
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

type errorCause struct {
	code uint16
	raw  []byte
}

type gapAckBlock struct {
	start uint16
	end   uint16
}

type forwardStream struct {
	identifier uint16
	sequence   uint16
}

type outgoingResetRequest struct {
	requestSeq  uint32
	responseSeq uint32
	senderLast  uint32
	streams     []uint16
}

type reconfigResponse struct {
	responseSeq uint32
	result      uint32
}

type reconfigParam struct {
	reset    *outgoingResetRequest
	response *reconfigResponse
}

type chunk struct {
	typ   uint8
	flags uint8

	initiateTag      uint32
	arwnd            uint32
	numOutbound      uint16
	numInbound       uint16
	initialTSN       uint32
	cookie           []byte
	hasCookie        bool
	forwardTSNPeer   bool
	heartbeatInfo    []byte
	hasHeartbeatInfo bool

	data *dataChunk

	cumulativeTSN uint32
	gapBlocks     []gapAckBlock
	duplicates    []uint32

	causes []errorCause

	newCumulativeTSN uint32
	streams          []forwardStream

	paramA *reconfigParam
	paramB *reconfigParam
}

type packet struct {
	sourcePort      uint16
	destinationPort uint16
	verificationTag uint32
	chunks          []*chunk
}

func padding(n int) int {
	return (4 - n%4) % 4
}

func checksum(raw []byte) uint32 {
	c := crc32.Update(0, castagnoli, raw[:8])
	c = crc32.Update(c, castagnoli, []byte{0, 0, 0, 0})
	return crc32.Update(c, castagnoli, raw[12:])
}

func peekHeader(raw []byte) (sourcePort, destinationPort uint16, tag uint32, firstType uint8, initiateTag uint32, hasInitiate bool, err error) {
	if len(raw) < commonHeaderSize {
		return 0, 0, 0, 0, 0, false, errPacketTooSmall
	}
	if binary.LittleEndian.Uint32(raw[8:12]) != checksum(raw) {
		return 0, 0, 0, 0, 0, false, errChecksumMismatch
	}
	sourcePort = binary.BigEndian.Uint16(raw[0:2])
	destinationPort = binary.BigEndian.Uint16(raw[2:4])
	tag = binary.BigEndian.Uint32(raw[4:8])
	if len(raw) < commonHeaderSize+chunkHeaderSize {
		return 0, 0, 0, 0, 0, false, errChunkTooShort
	}
	firstType = raw[commonHeaderSize]
	if firstType == ctInit || firstType == ctInitAck {
		length := int(binary.BigEndian.Uint16(raw[commonHeaderSize+2:]))
		if length-chunkHeaderSize < 4 || len(raw) < commonHeaderSize+chunkHeaderSize+4 {
			return 0, 0, 0, 0, 0, false, errChunkTooShort
		}
		initiateTag = binary.BigEndian.Uint32(raw[commonHeaderSize+chunkHeaderSize:])
		hasInitiate = true
	}
	return sourcePort, destinationPort, tag, firstType, initiateTag, hasInitiate, nil
}

func unmarshalPacket(raw []byte) (*packet, error) {
	if len(raw) < commonHeaderSize {
		return nil, errPacketTooSmall
	}
	if binary.LittleEndian.Uint32(raw[8:12]) != checksum(raw) {
		return nil, errChecksumMismatch
	}
	p := &packet{
		sourcePort:      binary.BigEndian.Uint16(raw[0:2]),
		destinationPort: binary.BigEndian.Uint16(raw[2:4]),
		verificationTag: binary.BigEndian.Uint32(raw[4:8]),
	}
	offset := commonHeaderSize
	for offset != len(raw) {
		if offset+chunkHeaderSize > len(raw) {
			return nil, errChunkTooShort
		}
		length := int(binary.BigEndian.Uint16(raw[offset+2:]))
		if length < chunkHeaderSize || offset+length > len(raw) {
			return nil, errChunkLength
		}
		c, err := unmarshalChunk(raw[offset], raw[offset+1], raw[offset+chunkHeaderSize:offset+length])
		if err != nil {
			return nil, err
		}
		p.chunks = append(p.chunks, c)
		offset += length + padding(length)
		if offset > len(raw) {
			offset = len(raw)
		}
	}
	return p, nil
}

func parseParams(value []byte, visit func(typ uint16, body []byte) error) error {
	offset := 0
	for offset+4 <= len(value) {
		typ := binary.BigEndian.Uint16(value[offset:])
		length := int(binary.BigEndian.Uint16(value[offset+2:]))
		if length < 4 || offset+length > len(value) {
			return errParamTooShort
		}
		if err := visit(typ, value[offset+4:offset+length]); err != nil {
			return err
		}
		offset += length + padding(length)
	}
	return nil
}

func unmarshalReconfigParam(typ uint16, body []byte) (*reconfigParam, error) {
	switch typ {
	case ptOutgoingResetRequest:
		if len(body) < 12 {
			return nil, errParamTooShort
		}
		r := &outgoingResetRequest{
			requestSeq:  binary.BigEndian.Uint32(body[0:]),
			responseSeq: binary.BigEndian.Uint32(body[4:]),
			senderLast:  binary.BigEndian.Uint32(body[8:]),
		}
		for i := 12; i+2 <= len(body); i += 2 {
			r.streams = append(r.streams, binary.BigEndian.Uint16(body[i:]))
		}
		return &reconfigParam{reset: r}, nil
	case ptReconfigResponse:
		if len(body) < 8 {
			return nil, errParamTooShort
		}
		return &reconfigParam{response: &reconfigResponse{
			responseSeq: binary.BigEndian.Uint32(body[0:]),
			result:      binary.BigEndian.Uint32(body[4:]),
		}}, nil
	default:
		return nil, errors.New("unhandled ParamType")
	}
}

func unmarshalChunk(typ, flags uint8, value []byte) (*chunk, error) {
	c := &chunk{typ: typ, flags: flags}
	switch typ {
	case ctInit, ctInitAck:
		if len(value) < initChunkMinLength {
			return nil, errChunkTooShort
		}
		c.initiateTag = binary.BigEndian.Uint32(value[0:])
		c.arwnd = binary.BigEndian.Uint32(value[4:])
		c.numOutbound = binary.BigEndian.Uint16(value[8:])
		c.numInbound = binary.BigEndian.Uint16(value[10:])
		c.initialTSN = binary.BigEndian.Uint32(value[12:])
		err := parseParams(value[initChunkMinLength:], func(pt uint16, body []byte) error {
			switch pt {
			case ptStateCookie:
				c.cookie = append([]byte(nil), body...)
				c.hasCookie = true
			case ptSupportedExtensions:
				for _, t := range body {
					if t == ctForwardTSN {
						c.forwardTSNPeer = true
					}
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	case ctSack:
		if len(value) < selectiveAckHeader {
			return nil, errChunkTooShort
		}
		c.cumulativeTSN = binary.BigEndian.Uint32(value[0:])
		c.arwnd = binary.BigEndian.Uint32(value[4:])
		gaps := int(binary.BigEndian.Uint16(value[8:]))
		dups := int(binary.BigEndian.Uint16(value[10:]))
		if len(value) < selectiveAckHeader+4*gaps+4*dups {
			return nil, errChunkTooShort
		}
		offset := selectiveAckHeader
		for i := 0; i < gaps; i++ {
			c.gapBlocks = append(c.gapBlocks, gapAckBlock{
				start: binary.BigEndian.Uint16(value[offset:]),
				end:   binary.BigEndian.Uint16(value[offset+2:]),
			})
			offset += 4
		}
		for i := 0; i < dups; i++ {
			c.duplicates = append(c.duplicates, binary.BigEndian.Uint32(value[offset:]))
			offset += 4
		}
	case ctPayloadData:
		if len(value) < payloadDataHeader {
			return nil, errChunkTooShort
		}
		c.data = &dataChunk{
			immediateSack: flags&8 != 0,
			unordered:     flags&4 != 0,
			beginning:     flags&2 != 0,
			ending:        flags&1 != 0,
			tsn:           binary.BigEndian.Uint32(value[0:]),
			streamID:      binary.BigEndian.Uint16(value[4:]),
			ssn:           binary.BigEndian.Uint16(value[6:]),
			ppi:           PPI(binary.BigEndian.Uint32(value[8:])),
			userData:      append([]byte(nil), value[payloadDataHeader:]...),
		}
	case ctHeartbeat:
		err := parseParams(value, func(pt uint16, body []byte) error {
			if pt == ptHeartbeatInfo && !c.hasHeartbeatInfo {
				c.heartbeatInfo = append([]byte(nil), body...)
				c.hasHeartbeatInfo = true
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	case ctAbort, ctError:
		offset := 0
		for offset+4 <= len(value) {
			code := binary.BigEndian.Uint16(value[offset:])
			length := int(binary.BigEndian.Uint16(value[offset+2:]))
			if length < 4 || offset+length > len(value) {
				return nil, errChunkTooShort
			}
			c.causes = append(c.causes, errorCause{code: code, raw: append([]byte(nil), value[offset+4:offset+length]...)})
			offset += length + padding(length)
		}
	case ctShutdown:
		if len(value) < 4 {
			return nil, errChunkTooShort
		}
		c.cumulativeTSN = binary.BigEndian.Uint32(value)
	case ctShutdownAck, ctShutdownComplete, ctCookieAck:
	case ctCookieEcho:
		c.cookie = append([]byte(nil), value...)
		c.hasCookie = true
	case ctForwardTSN:
		if len(value) < 4 {
			return nil, errChunkTooShort
		}
		c.newCumulativeTSN = binary.BigEndian.Uint32(value)
		for offset := 4; offset < len(value); offset += 4 {
			if offset+4 > len(value) {
				return nil, errChunkTooShort
			}
			c.streams = append(c.streams, forwardStream{
				identifier: binary.BigEndian.Uint16(value[offset:]),
				sequence:   binary.BigEndian.Uint16(value[offset+2:]),
			})
		}
	case ctReconfig:
		count := 0
		err := parseParams(value, func(pt uint16, body []byte) error {
			p, err := unmarshalReconfigParam(pt, body)
			if err != nil {
				return err
			}
			switch count {
			case 0:
				c.paramA = p
			case 1:
				c.paramB = p
			}
			count++
			return nil
		})
		if err != nil {
			return nil, err
		}
	default:
		return nil, errUnknownChunkType
	}
	return c, nil
}

func (p *packet) check() error {
	if p.sourcePort == 0 {
		return errSourcePortZero
	}
	if p.destinationPort == 0 {
		return errDestinationPortZero
	}
	for _, c := range p.chunks {
		if c.typ == ctInit {
			if len(p.chunks) != 1 {
				return errInitBundled
			}
			if p.verificationTag != 0 {
				return errInitTagNotZero
			}
		}
	}
	return nil
}

func (c *chunk) check() error {
	if c.typ == ctInit || c.typ == ctInitAck {
		if c.initiateTag == 0 {
			return errInitTagZero
		}
		if c.numInbound == 0 {
			return errInitInboundZero
		}
		if c.numOutbound == 0 {
			return errInitOutboundZero
		}
		if c.arwnd < 1500 {
			return errInitRwnd
		}
	}
	return nil
}

func appendParam(out []byte, typ uint16, body []byte) []byte {
	out = binary.BigEndian.AppendUint16(out, typ)
	out = binary.BigEndian.AppendUint16(out, uint16(4+len(body)))
	out = append(out, body...)
	for i := 0; i < padding(4+len(body)); i++ {
		out = append(out, 0)
	}
	return out
}

func appendReconfigParam(out []byte, p *reconfigParam) []byte {
	if p == nil {
		return out
	}
	if p.reset != nil {
		body := make([]byte, 0, 12+2*len(p.reset.streams))
		body = binary.BigEndian.AppendUint32(body, p.reset.requestSeq)
		body = binary.BigEndian.AppendUint32(body, p.reset.responseSeq)
		body = binary.BigEndian.AppendUint32(body, p.reset.senderLast)
		for _, s := range p.reset.streams {
			body = binary.BigEndian.AppendUint16(body, s)
		}
		return appendParam(out, ptOutgoingResetRequest, body)
	}
	if p.response != nil {
		body := make([]byte, 0, 8)
		body = binary.BigEndian.AppendUint32(body, p.response.responseSeq)
		body = binary.BigEndian.AppendUint32(body, p.response.result)
		return appendParam(out, ptReconfigResponse, body)
	}
	return out
}

func (c *chunk) value() []byte {
	var v []byte
	switch c.typ {
	case ctInit, ctInitAck:
		v = binary.BigEndian.AppendUint32(v, c.initiateTag)
		v = binary.BigEndian.AppendUint32(v, c.arwnd)
		v = binary.BigEndian.AppendUint16(v, c.numOutbound)
		v = binary.BigEndian.AppendUint16(v, c.numInbound)
		v = binary.BigEndian.AppendUint32(v, c.initialTSN)
		if c.hasCookie {
			v = appendParam(v, ptStateCookie, c.cookie)
		}
		v = appendParam(v, ptSupportedExtensions, []byte{ctReconfig, ctForwardTSN})
	case ctSack:
		v = binary.BigEndian.AppendUint32(v, c.cumulativeTSN)
		v = binary.BigEndian.AppendUint32(v, c.arwnd)
		v = binary.BigEndian.AppendUint16(v, uint16(len(c.gapBlocks)))
		v = binary.BigEndian.AppendUint16(v, uint16(len(c.duplicates)))
		for _, g := range c.gapBlocks {
			v = binary.BigEndian.AppendUint16(v, g.start)
			v = binary.BigEndian.AppendUint16(v, g.end)
		}
		for _, d := range c.duplicates {
			v = binary.BigEndian.AppendUint32(v, d)
		}
	case ctPayloadData:
		d := c.data
		v = make([]byte, 0, payloadDataHeader+len(d.userData))
		v = binary.BigEndian.AppendUint32(v, d.tsn)
		v = binary.BigEndian.AppendUint16(v, d.streamID)
		v = binary.BigEndian.AppendUint16(v, d.ssn)
		v = binary.BigEndian.AppendUint32(v, uint32(d.ppi))
		v = append(v, d.userData...)
	case ctHeartbeat, ctHeartbeatAck:
		if c.hasHeartbeatInfo {
			v = appendParam(v, ptHeartbeatInfo, c.heartbeatInfo)
		}
	case ctAbort, ctError:
		for _, e := range c.causes {
			v = binary.BigEndian.AppendUint16(v, e.code)
			v = binary.BigEndian.AppendUint16(v, uint16(4+len(e.raw)))
			v = append(v, e.raw...)
			for i := 0; i < padding(4+len(e.raw)); i++ {
				v = append(v, 0)
			}
		}
	case ctShutdown:
		v = binary.BigEndian.AppendUint32(v, c.cumulativeTSN)
	case ctCookieEcho:
		v = append(v, c.cookie...)
	case ctForwardTSN:
		v = binary.BigEndian.AppendUint32(v, c.newCumulativeTSN)
		for _, s := range c.streams {
			v = binary.BigEndian.AppendUint16(v, s.identifier)
			v = binary.BigEndian.AppendUint16(v, s.sequence)
		}
	case ctReconfig:
		v = appendReconfigParam(v, c.paramA)
		v = appendReconfigParam(v, c.paramB)
	}
	return v
}

func (c *chunk) flagsByte() uint8 {
	if c.typ != ctPayloadData {
		return c.flags
	}
	var f uint8
	if c.data.ending {
		f |= 1
	}
	if c.data.beginning {
		f |= 2
	}
	if c.data.unordered {
		f |= 4
	}
	if c.data.immediateSack {
		f |= 8
	}
	return f
}

func (c *chunk) appendTo(out []byte) []byte {
	v := c.value()
	out = append(out, c.typ, c.flagsByte())
	out = binary.BigEndian.AppendUint16(out, uint16(chunkHeaderSize+len(v)))
	out = append(out, v...)
	for i := 0; i < padding(len(v)); i++ {
		out = append(out, 0)
	}
	return out
}

func marshalPacket(sourcePort, destinationPort uint16, tag uint32, chunks []*chunk) []byte {
	out := make([]byte, commonHeaderSize, 64)
	binary.BigEndian.PutUint16(out[0:], sourcePort)
	binary.BigEndian.PutUint16(out[2:], destinationPort)
	binary.BigEndian.PutUint32(out[4:], tag)
	for _, c := range chunks {
		out = c.appendTo(out)
	}
	binary.LittleEndian.PutUint32(out[8:], checksum(out))
	return out
}
