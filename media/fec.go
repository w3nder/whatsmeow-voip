package media

import (
	"encoding/binary"
	"math/bits"
)

const (
	RTPPayloadTypeVideoFEC uint8 = 103
	FECMaxGroup                  = 15
	FECHeaderLen                 = 20

	fecRTPFixedLen = 12
	fecFixedLen    = 12
	fecStreamLen   = 6
	fecMaxMaskBits = 109
	fecGroupMin    = 2
	fecGroupMax    = 8
	fecDepthMin    = 1
	fecDepthMax    = 8
)

var (
	fecMaskBlockBits = [3]int{15, 31, 63}
	fecMaskLens      = [3]int{2, 6, 14}
)

type FECMask struct {
	Lo uint64
	Hi uint64
}

func FECMaskBit(i int) FECMask {
	var m FECMask
	return m.With(i)
}

func FECMaskLowBits(n int) FECMask {
	var m FECMask
	for i := range n {
		m = m.With(i)
	}
	return m
}

func (m FECMask) Bit(i int) bool {
	switch {
	case i < 0 || i >= 128:
		return false
	case i < 64:
		return m.Lo>>uint(i)&1 == 1
	default:
		return m.Hi>>uint(i-64)&1 == 1
	}
}

func (m FECMask) With(i int) FECMask {
	switch {
	case i < 0 || i >= 128:
	case i < 64:
		m.Lo |= 1 << uint(i)
	default:
		m.Hi |= 1 << uint(i-64)
	}
	return m
}

func (m FECMask) Or(o FECMask) FECMask {
	return FECMask{Lo: m.Lo | o.Lo, Hi: m.Hi | o.Hi}
}

func (m FECMask) IsZero() bool {
	return m.Lo == 0 && m.Hi == 0
}

func (m FECMask) highest() (int, bool) {
	if m.Hi != 0 {
		return 127 - bits.LeadingZeros64(m.Hi), true
	}
	if m.Lo != 0 {
		return 63 - bits.LeadingZeros64(m.Lo), true
	}
	return 0, false
}

type FECHeader struct {
	Padding       bool
	Extension     bool
	CSRCCount     uint8
	Marker        bool
	PayloadType   uint8
	Length        uint16
	Timestamp     uint32
	ProtectedSSRC uint32
	SequenceBase  uint16
	Mask          FECMask
}

func (h FECHeader) maskBlocks() (int, bool) {
	highest, ok := h.Mask.highest()
	if !ok {
		return 0, false
	}
	capacity := 0
	for blocks, width := range fecMaskBlockBits {
		capacity += width
		if highest < capacity {
			return blocks + 1, true
		}
	}
	return 0, false
}

func (h FECHeader) ByteLen() (int, bool) {
	blocks, ok := h.maskBlocks()
	if !ok {
		return 0, false
	}
	return fecFixedLen + fecStreamLen + fecMaskLens[blocks-1], true
}

func (h FECHeader) AppendTo(out []byte) ([]byte, bool) {
	blocks, ok := h.maskBlocks()
	if !ok {
		return out, false
	}
	var b0, b1 byte
	if h.Padding {
		b0 |= 1 << 5
	}
	if h.Extension {
		b0 |= 1 << 4
	}
	b0 |= h.CSRCCount & 0x0f
	if h.Marker {
		b1 = 1 << 7
	}
	b1 |= h.PayloadType & 0x7f
	out = append(out, b0, b1)
	out = binary.BigEndian.AppendUint16(out, h.Length)
	out = binary.BigEndian.AppendUint32(out, h.Timestamp)
	out = append(out, 1, 0, 0, 0)
	out = binary.BigEndian.AppendUint32(out, h.ProtectedSSRC)
	out = binary.BigEndian.AppendUint16(out, h.SequenceBase)
	maskLen := fecMaskLens[blocks-1]
	mask := make([]byte, maskLen)
	position := 0
	put := func(bit bool) {
		if bit {
			mask[position/8] |= 0x80 >> uint(position%8)
		}
		position++
	}
	index := 0
	for block := range blocks {
		put(block+1 == blocks)
		for range fecMaskBlockBits[block] {
			put(h.Mask.Bit(index))
			index++
		}
	}
	return append(out, mask...), true
}

func ParseFECHeader(data []byte) (FECHeader, int, bool) {
	if len(data) < fecFixedLen+fecStreamLen {
		return FECHeader{}, 0, false
	}
	fixed := data[:fecFixedLen+fecStreamLen]
	if fixed[0]&0xc0 != 0 || fixed[8] != 1 {
		return FECHeader{}, 0, false
	}
	offset := fecFixedLen + fecStreamLen
	blocks := 0
	for {
		if blocks >= len(fecMaskLens) {
			return FECHeader{}, 0, false
		}
		start := 0
		if blocks > 0 {
			start = fecMaskLens[blocks-1]
		}
		end := fecMaskLens[blocks]
		if offset+end > len(data) {
			return FECHeader{}, 0, false
		}
		last := data[offset+start]&0x80 != 0
		blocks++
		if last {
			break
		}
	}
	maskBytes := data[offset : offset+fecMaskLens[blocks-1]]
	bitAt := func(position int) bool {
		return maskBytes[position/8]&(0x80>>uint(position%8)) != 0
	}
	var mask FECMask
	position := 0
	index := 0
	for block := range blocks {
		position++
		for range fecMaskBlockBits[block] {
			if bitAt(position) {
				mask = mask.With(index)
			}
			position++
			index++
		}
	}
	offset += fecMaskLens[blocks-1]
	return FECHeader{
		Padding:       fixed[0]&0x20 != 0,
		Extension:     fixed[0]&0x10 != 0,
		CSRCCount:     fixed[0] & 0x0f,
		Marker:        fixed[1]&0x80 != 0,
		PayloadType:   fixed[1] & 0x7f,
		Length:        binary.BigEndian.Uint16(fixed[2:]),
		Timestamp:     binary.BigEndian.Uint32(fixed[4:]),
		ProtectedSSRC: binary.BigEndian.Uint32(fixed[12:]),
		SequenceBase:  binary.BigEndian.Uint16(fixed[16:]),
		Mask:          mask,
	}, offset, true
}

func (h FECHeader) Protected() []uint16 {
	out := []uint16{}
	for bit := range 128 {
		if h.Mask.Bit(bit) {
			out = append(out, h.SequenceBase+uint16(bit))
		}
	}
	return out
}

func (h FECHeader) protects(sequence uint16) bool {
	return h.Mask.Bit(int(sequence - h.SequenceBase))
}

func rtpIdentity(packet []byte) (uint16, uint32, bool) {
	if len(packet) < fecRTPFixedLen {
		return 0, 0, false
	}
	return binary.BigEndian.Uint16(packet[2:]), binary.BigEndian.Uint32(packet[8:]), true
}

type parity struct {
	head         [8]byte
	length       uint16
	body         []byte
	count        int
	sequenceBase uint16
	ssrc         uint32
	mask         FECMask
}

func (p *parity) add(packet []byte) bool {
	sequence, ssrc, ok := rtpIdentity(packet)
	if !ok {
		return false
	}
	body := packet[fecRTPFixedLen:]
	if len(body) > 0xffff {
		return false
	}
	length := uint16(len(body))
	if p.count == 0 {
		p.sequenceBase = sequence
		p.ssrc = ssrc
	}
	bit := int(sequence - p.sequenceBase)
	if bit >= fecMaxMaskBits {
		return false
	}
	for i := range p.head {
		p.head[i] ^= packet[i]
	}
	p.length ^= length
	if len(p.body) < len(body) {
		p.body = append(p.body, make([]byte, len(body)-len(p.body))...)
	}
	for i, b := range body {
		p.body[i] ^= b
	}
	p.mask = p.mask.With(bit)
	p.count++
	return true
}

func (p *parity) reset() {
	p.head = [8]byte{}
	p.length = 0
	p.body = p.body[:0]
	p.count = 0
	p.mask = FECMask{}
}

func (p *parity) take() ([]byte, bool) {
	if p.count == 0 {
		return nil, false
	}
	header := FECHeader{
		Padding:       p.head[0]&0x20 != 0,
		Extension:     p.head[0]&0x10 != 0,
		CSRCCount:     p.head[0] & 0x0f,
		Marker:        p.head[1]&0x80 != 0,
		PayloadType:   p.head[1] & 0x7f,
		Length:        p.length,
		Timestamp:     binary.BigEndian.Uint32(p.head[4:]),
		ProtectedSSRC: p.ssrc,
		SequenceBase:  p.sequenceBase,
		Mask:          p.mask,
	}
	headerLen, ok := header.ByteLen()
	if !ok {
		return nil, false
	}
	out, _ := header.AppendTo(make([]byte, 0, headerLen+len(p.body)))
	out = append(out, p.body...)
	p.reset()
	return out, true
}

func EncodeFECPayload(packets [][]byte) ([]byte, bool) {
	var p parity
	for _, packet := range packets {
		sequence, ssrc, ok := rtpIdentity(packet)
		if !ok {
			return nil, false
		}
		if p.count != 0 && (ssrc != p.ssrc || sequence != p.sequenceBase+uint16(p.count)) {
			return nil, false
		}
		if !p.add(packet) {
			return nil, false
		}
	}
	return p.take()
}

func RecoverPacket(fecPayload []byte, received [][]byte) ([]byte, bool) {
	header, headerLen, ok := ParseFECHeader(fecPayload)
	if !ok {
		return nil, false
	}
	parityBytes := fecPayload[headerLen:]
	sequenceOf := func(packet []byte) (uint16, bool) {
		if len(packet) < fecRTPFixedLen || binary.BigEndian.Uint32(packet[8:]) != header.ProtectedSSRC {
			return 0, false
		}
		return binary.BigEndian.Uint16(packet[2:]), true
	}
	isReceived := func(sequence uint16) bool {
		for _, p := range received {
			if s, ok := sequenceOf(p); ok && s == sequence {
				return true
			}
		}
		return false
	}
	var lost uint16
	missing := 0
	for _, sequence := range header.Protected() {
		if isReceived(sequence) {
			continue
		}
		missing++
		if missing > 1 {
			return nil, false
		}
		lost = sequence
	}
	if missing != 1 {
		return nil, false
	}
	var head [8]byte
	head[0] = fecPayload[0] & 0x3f
	head[1] = fecPayload[1]
	copy(head[4:8], fecPayload[4:8])
	length := header.Length
	body := append([]byte(nil), parityBytes...)
	for _, packet := range received {
		sequence, ok := sequenceOf(packet)
		if !ok || !header.protects(sequence) {
			continue
		}
		for i := range head {
			head[i] ^= packet[i]
		}
		tail := packet[fecRTPFixedLen:]
		if len(tail) > 0xffff {
			return nil, false
		}
		length ^= uint16(len(tail))
		if len(body) < len(tail) {
			return nil, false
		}
		for i, b := range tail {
			body[i] ^= b
		}
	}
	n := int(length)
	if n > len(body) {
		return nil, false
	}
	packet := make([]byte, 0, fecRTPFixedLen+n)
	packet = append(packet, 0x80|head[0]&0x3f, head[1])
	packet = binary.BigEndian.AppendUint16(packet, lost)
	packet = append(packet, head[4:8]...)
	packet = binary.BigEndian.AppendUint32(packet, header.ProtectedSSRC)
	packet = append(packet, body[:n]...)
	return packet, true
}

func fecMaxSpan(depth int) int {
	return depth * ((FECMaxGroup-1)/depth + 1)
}

func clampU8(v, lo, hi uint8) uint8 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

type VideoFECSender struct {
	config       VideoFECConfig
	fractionLost uint8
	groups       []parity
	spanCount    int
	spanBase     uint16
	spanSSRC     uint32
	plan         []int
}

func NewVideoFECSender(config VideoFECConfig) *VideoFECSender {
	return &VideoFECSender{config: config}
}

func (s *VideoFECSender) Enabled() bool {
	return s.config.Enabled
}

func (s *VideoFECSender) SetConfig(config VideoFECConfig) {
	s.config = config
	if !config.Enabled {
		s.Reset()
	}
}

func (s *VideoFECSender) ObserveLoss(fractionLost uint8) {
	s.fractionLost = fractionLost
}

func (s *VideoFECSender) lossy() bool {
	return s.fractionLost > s.config.LossThreshold
}

func (s *VideoFECSender) Depth() int {
	wanted := s.config.CleanInterleave
	if s.lossy() {
		wanted = s.config.LossyInterleave
	}
	return int(clampU8(wanted, fecDepthMin, fecDepthMax))
}

func (s *VideoFECSender) SpanSize() int {
	wanted := s.config.CleanGroup
	if s.lossy() {
		wanted = s.config.LossyGroup
	}
	group := int(clampU8(wanted, fecGroupMin, fecGroupMax))
	depth := s.Depth()
	return min(depth*group, fecMaxSpan(depth))
}

func (s *VideoFECSender) GroupSize() int {
	return s.SpanSize() / s.Depth()
}

func (s *VideoFECSender) BeginAccessUnit(packets int) {
	s.plan = s.plan[:0]
	if !s.config.Enabled {
		return
	}
	span := s.SpanSize()
	depth := s.Depth()
	if s.spanCount >= span || (s.spanCount != 0 && len(s.groups) != depth) {
		s.resetSpan()
	}
	total := s.spanCount + packets
	if total < span {
		return
	}
	maxSpan := fecMaxSpan(depth)
	spans := total / span
	if (total+spans-1)/spans <= maxSpan {
		each, extra := total/spans, total%spans
		for index := range spans {
			size := each
			if index < extra {
				size++
			}
			s.plan = append(s.plan, size)
		}
	} else {
		for range spans {
			s.plan = append(s.plan, span)
		}
	}
}

func (s *VideoFECSender) resetSpan() {
	for i := range s.groups {
		s.groups[i].reset()
	}
	s.spanCount = 0
}

func (s *VideoFECSender) Reset() {
	s.resetSpan()
	s.plan = s.plan[:0]
}

func (s *VideoFECSender) continues(packet []byte) bool {
	if s.spanCount == 0 {
		return true
	}
	sequence, ssrc, ok := rtpIdentity(packet)
	return ok && ssrc == s.spanSSRC && sequence == s.spanBase+uint16(s.spanCount)
}

func (s *VideoFECSender) Push(packet []byte) [][]byte {
	if !s.config.Enabled {
		return nil
	}
	if !s.continues(packet) {
		s.Reset()
	}
	if s.spanCount == 0 {
		sequence, ssrc, ok := rtpIdentity(packet)
		if !ok {
			s.Reset()
			return nil
		}
		s.spanBase = sequence
		s.spanSSRC = ssrc
		depth := s.Depth()
		for len(s.groups) < depth {
			s.groups = append(s.groups, parity{})
		}
		s.groups = s.groups[:depth]
	}
	depth := len(s.groups)
	if !s.groups[s.spanCount%depth].add(packet) {
		s.Reset()
		return nil
	}
	s.spanCount++
	if len(s.plan) == 0 && s.spanCount >= s.SpanSize() {
		s.resetSpan()
		return nil
	}
	if len(s.plan) > 0 && s.plan[0] == s.spanCount {
		s.plan = s.plan[1:]
		first := s.spanCount % depth
		s.spanCount = 0
		var out [][]byte
		for i := range depth {
			if payload, ok := s.groups[(first+i)%depth].take(); ok {
				out = append(out, payload)
			}
		}
		return out
	}
	return nil
}
