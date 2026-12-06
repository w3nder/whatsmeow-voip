package media

import (
	"encoding/binary"
	"math"

	"github.com/w3nder/whatsmeow-voip/warp"
)

const (
	RTPPayloadTypeH264          uint8  = 97
	RTPPayloadTypeAppData       uint8  = 119
	VideoClockRate              uint32 = 90_000
	VideoTSStride15FPS          uint32 = VideoClockRate / 15
	VideoTSStride20FPS          uint32 = VideoClockRate / 20
	WhatsAppRTPExtensionProfile uint16 = 0xdebe

	RTPFixedHeaderLen          = 12
	WhatsAppRTPHeaderSize      = 16
	WhatsAppRTPHeaderDTXSize   = 20
	WhatsAppVideoRTPHeaderSize = 28

	VideoMediaFrameInfoIDR   uint8 = 0x08
	VideoMediaFrameInfoDelta uint8 = 0x00

	WhatsAppRTPExtensionDTXWord uint32 = 0x3001_0000

	RFC8285OneByteExtensionProfile uint16 = 0xbede

	WhatsAppRTPExtensionAudioPiggybackID uint8 = 7
)

const (
	rtpVersion            = 2
	srtpAuthTagLen        = 10
	srtpAuthTagLenShort   = 4
	videoShortOffsetStart = 22
	videoShortOffsetEnd   = 24
)

var (
	OpusPrimingFrame1 = [18]byte{
		0x12, 0x36, 0x26, 0x2b, 0x4a, 0xc8, 0x2b, 0x09, 0xc9, 0x1f, 0x34, 0xc2, 0xd6, 0x7a, 0x01, 0x73,
		0x1b, 0x2e,
	}
	OpusPrimingFrame1WASM = [24]byte{
		0x32, 0x36, 0x26, 0x2b, 0x4a, 0xcb, 0x1b, 0x5f, 0xba, 0x91, 0x68, 0x7e, 0xb8, 0x50, 0x93, 0x58,
		0xe6, 0xd0, 0xa3, 0xa9, 0xd7, 0x1d, 0x81, 0x8c,
	}
	OpusPrimingFrame2 = [5]byte{0x90, 0xb8, 0x14, 0x14, 0xc4}
)

type VideoRTPExtension struct {
	MediaFrameInfo    uint8
	InitialBandwidth  uint16
	ShortOffset       int16
	TransportSequence uint16
}

func (e VideoRTPExtension) encode() [12]byte {
	return [12]byte{
		0x30,
		e.MediaFrameInfo,
		0x51,
		byte(e.InitialBandwidth >> 8),
		byte(e.InitialBandwidth),
		0x61,
		byte(uint16(e.ShortOffset) >> 8),
		byte(uint16(e.ShortOffset)),
		0x91,
		byte(e.TransportSequence >> 8),
		byte(e.TransportSequence),
		0,
	}
}

func RTPTimestampAfter(timestamp uint32, elapsedMs uint64, clockRate uint32) uint32 {
	_, lo := mulDiv128(elapsedMs, uint64(clockRate), 1000)
	return timestamp + uint32(lo)
}

func VideoShortOffset(elapsedMs uint64) int16 {
	if elapsedMs > math.MaxInt16 {
		return math.MaxInt16
	}
	return int16(elapsedMs)
}

func VideoShortOffsetRange(packet []byte) (start, end int, ok bool) {
	if len(packet) < WhatsAppVideoRTPHeaderSize {
		return 0, 0, false
	}
	h := packet[:WhatsAppVideoRTPHeaderSize]
	if h[0]&0x1f == 0x10 &&
		h[12] == 0xde && h[13] == 0xbe && h[14] == 0x00 && h[15] == 0x03 &&
		h[videoShortOffsetStart-1] == 0x61 {
		return videoShortOffsetStart, videoShortOffsetEnd, true
	}
	return 0, 0, false
}

func IsWhatsAppOpusRTPPayload(payloadType uint8) bool {
	switch payloadType {
	case RTPPayloadTypeOpus, RTPPayloadTypeMLOW, RTPPayloadTypeMLOWRed, RTPPayloadTypeMLOWSeparate:
		return true
	}
	return false
}

func IsOpusDTXPayload(payload []byte) bool {
	n := len(payload)
	switch {
	case n == 0:
		return false
	case n <= 2:
		return true
	case n <= 15:
		b0 := payload[0]
		if b0&0xf8 == 0x08 || b0 == 0x0a {
			return true
		}
		return b0&0xf0 == 0x30 && n <= 6
	default:
		return false
	}
}

func isMLOWDTXPayload(payload []byte) bool {
	return len(payload) > 0 && payload[0]&0xC0 == 0x80
}

func IsOpusMLOWSpeechPayload(payload []byte) bool {
	if len(payload) < 18 {
		return false
	}
	b0 := payload[0]
	return b0&0xf8 == 0x48 || b0&0xf8 == 0x50
}

func IsOpusPrimingPayload(payload []byte) bool {
	return string(payload) == string(OpusPrimingFrame1[:]) || string(payload) == string(OpusPrimingFrame2[:])
}

func EstimateSRTPRTPWireBytes(opusPayload []byte) int {
	dtx := IsOpusDTXPayload(opusPayload)
	headerSize := WhatsAppRTPHeaderSize
	if dtx {
		headerSize = WhatsAppRTPHeaderDTXSize
	}
	shortTag := dtx || IsOpusPrimingPayload(opusPayload) || len(opusPayload) <= 18
	tagLen := srtpAuthTagLen
	if shortTag {
		tagLen = srtpAuthTagLenShort
	}
	return headerSize + len(opusPayload) + tagLen
}

type RTPHeader struct {
	Marker            bool
	PayloadType       uint8
	SequenceNumber    uint16
	Timestamp         uint32
	SSRC              uint32
	ExtensionWord     uint32
	HasExtensionWord  bool
	VideoExtension    VideoRTPExtension
	HasVideoExtension bool
}

func (h RTPHeader) ByteSize() int {
	switch {
	case h.HasVideoExtension:
		return WhatsAppVideoRTPHeaderSize
	case h.HasExtensionWord:
		return WhatsAppRTPHeaderDTXSize
	default:
		return WhatsAppRTPHeaderSize
	}
}

func RTPHeaderByteLength(data []byte) (int, bool) {
	if len(data) < RTPFixedHeaderLen {
		return 0, false
	}
	if (data[0]>>6)&0x03 != rtpVersion {
		return 0, false
	}
	cc := int(data[0] & 0x0f)
	headerLen := RTPFixedHeaderLen + cc*4
	if len(data) < headerLen {
		return 0, false
	}
	if (data[0]>>4)&1 == 1 {
		if len(data) < headerLen+4 {
			return 0, false
		}
		extWords := int(data[headerLen+2])<<8 | int(data[headerLen+3])
		headerLen += 4 + extWords*4
		if len(data) < headerLen {
			return 0, false
		}
	}
	return headerLen, true
}

func RTPExtensionProfileAndData(data []byte) (profile uint16, hasProfile bool, extension []byte, ok bool) {
	if len(data) < RTPFixedHeaderLen || (data[0]>>6)&0x03 != rtpVersion {
		return 0, false, nil, false
	}
	extensionOffset := RTPFixedHeaderLen + int(data[0]&0x0f)*4
	if len(data) < extensionOffset {
		return 0, false, nil, false
	}
	if data[0]&0x10 == 0 {
		return 0, false, []byte{}, true
	}
	if len(data) < extensionOffset+4 {
		return 0, false, nil, false
	}
	words := int(binary.BigEndian.Uint16(data[extensionOffset+2:]))
	dataStart := extensionOffset + 4
	dataEnd := dataStart + words*4
	if dataEnd > len(data) {
		return 0, false, nil, false
	}
	return binary.BigEndian.Uint16(data[extensionOffset:]), true, data[dataStart:dataEnd], true
}

func whatsAppExtension(data []byte) ([]byte, bool) {
	profile, hasProfile, extension, ok := RTPExtensionProfileAndData(data)
	if !ok || !hasProfile || profile != WhatsAppRTPExtensionProfile {
		return nil, false
	}
	return extension, true
}

func ParseWhatsAppMediaFrameInfo(data []byte) (uint8, bool) {
	extension, ok := whatsAppExtension(data)
	if !ok {
		return 0, false
	}
	var info [3]uint8
	var present [3]bool
	for len(extension) > 0 {
		header := extension[0]
		extension = extension[1:]
		id := header >> 4
		if id == 0 {
			continue
		}
		n := int(header&0x0f) + 1
		if n > len(extension) {
			break
		}
		value := extension[:n]
		extension = extension[n:]
		if id == 3 {
			format := 2
			switch {
			case n <= 2:
				format = 0
			case n <= 5:
				format = 1
			}
			info[format] = value[0]
			present[format] = true
		}
	}
	for i := range info {
		if present[i] {
			return info[i], true
		}
	}
	return 0, false
}

func ParseWhatsAppMediaTimeOffset(data []byte) (int16, bool) {
	extension, ok := whatsAppExtension(data)
	if !ok {
		return 0, false
	}
	for len(extension) > 0 {
		header := extension[0]
		extension = extension[1:]
		id := header >> 4
		if id == 0 {
			continue
		}
		n := int(header&0x0f) + 1
		if n > len(extension) {
			return 0, false
		}
		value := extension[:n]
		extension = extension[n:]
		if id == 6 && n == 2 {
			return int16(binary.BigEndian.Uint16(value)), true
		}
	}
	return 0, false
}

func ParseWhatsAppAudioPiggybackOffset(data []byte) (int, bool) {
	profile, hasProfile, extension, ok := RTPExtensionProfileAndData(data)
	if !ok || !hasProfile {
		return 0, false
	}
	if profile != WhatsAppRTPExtensionProfile && profile != RFC8285OneByteExtensionProfile {
		return 0, false
	}
	for len(extension) > 0 {
		header := extension[0]
		extension = extension[1:]
		id := header >> 4
		if id == 0 {
			continue
		}
		if id == 15 {
			break
		}
		n := int(header&0x0f) + 1
		if n > len(extension) {
			break
		}
		value := extension[:n]
		extension = extension[n:]
		if id == WhatsAppRTPExtensionAudioPiggybackID && n == 2 {
			return int(binary.BigEndian.Uint16(value)), true
		}
	}
	return 0, false
}

func SplitWhatsAppAudioPiggyback(packet, payload []byte) (media, audio []byte, ok bool) {
	offset, found := ParseWhatsAppAudioPiggybackOffset(packet)
	if !found || offset == 0 || offset >= len(payload) {
		return payload, nil, false
	}
	audio = append([]byte(nil), payload[offset:]...)
	media = payload[:offset]
	if len(packet) > 0 && packet[0]&0x20 != 0 && len(media) > 0 {
		padding := int(media[len(media)-1])
		if padding <= len(media) {
			media = media[:len(media)-padding]
		}
	}
	return media, audio, true
}

func ReceivedPayloadLen(packet, payload []byte) int {
	mediaEnd := len(payload)
	if offset, ok := ParseWhatsAppAudioPiggybackOffset(packet); ok && offset > 0 && offset < len(payload) {
		mediaEnd = offset
	}
	padding := 0
	if len(packet) > 0 && packet[0]&0x20 != 0 && mediaEnd > 0 && mediaEnd <= len(payload) {
		p := int(payload[mediaEnd-1])
		if p <= mediaEnd {
			padding = p
		}
	}
	return len(payload) - padding
}

func PlainRTPPayload(packet []byte) ([]byte, bool) {
	headerLen, ok := RTPHeaderByteLength(packet)
	if !ok || headerLen > len(packet) {
		return nil, false
	}
	payload := packet[headerLen:]
	if packet[0]&0x20 != 0 {
		if len(payload) == 0 {
			return nil, false
		}
		padding := int(payload[len(payload)-1])
		if padding > len(payload) {
			return nil, false
		}
		payload = payload[:len(payload)-padding]
	}
	if len(payload) == 0 {
		return nil, false
	}
	return payload, true
}

func ParseWhatsAppVideoExtension(data []byte) (VideoRTPExtension, bool) {
	profile, hasProfile, e, ok := RTPExtensionProfileAndData(data)
	if !ok || !hasProfile {
		return VideoRTPExtension{}, false
	}
	if profile != WhatsAppRTPExtensionProfile ||
		len(e) != 12 ||
		e[0] != 0x30 ||
		e[2] != 0x51 ||
		e[5] != 0x61 ||
		e[8] != 0x91 ||
		e[11] != 0 {
		return VideoRTPExtension{}, false
	}
	return VideoRTPExtension{
		MediaFrameInfo:    e[1],
		InitialBandwidth:  binary.BigEndian.Uint16(e[3:]),
		ShortOffset:       int16(binary.BigEndian.Uint16(e[6:])),
		TransportSequence: binary.BigEndian.Uint16(e[9:]),
	}, true
}

func IsRTPVersion2(data []byte) bool {
	return len(data) >= RTPFixedHeaderLen && (data[0]>>6)&0x03 == rtpVersion
}

func ParseRTPHeader(data []byte) (RTPHeader, bool) {
	if _, ok := RTPHeaderByteLength(data); !ok {
		return RTPHeader{}, false
	}
	h := RTPHeader{
		Marker:         (data[1]>>7)&1 == 1,
		PayloadType:    data[1] & 0x7f,
		SequenceNumber: binary.BigEndian.Uint16(data[2:]),
		Timestamp:      binary.BigEndian.Uint32(data[4:]),
		SSRC:           binary.BigEndian.Uint32(data[8:]),
	}
	h.VideoExtension, h.HasVideoExtension = ParseWhatsAppVideoExtension(data)
	return h, true
}

func AppendRTPHeader(out []byte, header RTPHeader) []byte {
	size := header.ByteSize()
	var b [WhatsAppVideoRTPHeaderSize]byte
	b[0] = rtpVersion << 6
	if size > RTPFixedHeaderLen {
		b[0] |= 0x10
	}
	var marker byte
	if header.Marker {
		marker = 1
	}
	b[1] = marker<<7 | header.PayloadType&0x7f
	binary.BigEndian.PutUint16(b[2:], header.SequenceNumber)
	binary.BigEndian.PutUint32(b[4:], header.Timestamp)
	binary.BigEndian.PutUint32(b[8:], header.SSRC)
	if size >= 16 {
		binary.BigEndian.PutUint16(b[12:], WhatsAppRTPExtensionProfile)
		switch {
		case header.HasVideoExtension:
			b[15] = 3
		case header.HasExtensionWord:
			b[15] = 1
		}
	}
	if header.HasVideoExtension {
		encoded := header.VideoExtension.encode()
		copy(b[16:28], encoded[:])
	} else if size >= 20 && header.HasExtensionWord {
		binary.BigEndian.PutUint32(b[16:], header.ExtensionWord)
	}
	return append(out, b[:size]...)
}

func EncodeRTPHeader(header RTPHeader) []byte {
	return AppendRTPHeader(make([]byte, 0, header.ByteSize()), header)
}

type RTPStream struct {
	SSRC               uint32
	seq                uint16
	timestamp          uint32
	lastSentTimestamp  uint32
	hasLastSent        bool
	samplesPerPacket   uint32
	speechStarted      bool
	speechStartMarkers bool
	mlowProfile        bool
	audioPacketIndex   int
	warpPiggyback      bool
	payloadType        uint8
}

func NewRTPStream(ssrc, samplesPerPacket uint32, warpPiggyback bool) *RTPStream {
	return &RTPStream{
		SSRC:               ssrc,
		seq:                1,
		samplesPerPacket:   samplesPerPacket,
		speechStartMarkers: true,
		mlowProfile:        true,
		warpPiggyback:      warpPiggyback,
		payloadType:        RTPPayloadTypeMLOW,
	}
}

func (s *RTPStream) SetPayloadType(payloadType uint8) bool {
	if payloadType > 127 {
		return false
	}
	s.payloadType = payloadType
	return true
}

func (s *RTPStream) SetMLOWProfile(enabled bool) {
	s.mlowProfile = enabled
	s.speechStartMarkers = enabled
}

func (s *RTPStream) RTPTimestamp() uint32 {
	if s.hasLastSent {
		return s.lastSentTimestamp
	}
	return s.timestamp
}

func (s *RTPStream) SentAndNextTimestamp() (sent, next uint32, ok bool) {
	if !s.hasLastSent {
		return 0, 0, false
	}
	return s.lastSentTimestamp, s.timestamp, true
}

func (s *RTPStream) resolveWarpExtension(dtx bool) (uint32, bool) {
	if dtx {
		return WhatsAppRTPExtensionDTXWord, true
	}
	if !s.warpPiggyback {
		return 0, false
	}
	idx := s.audioPacketIndex
	s.audioPacketIndex++
	return warp.AudioPiggybackExtensionFor(idx, true, warp.PiggybackStartPacket)
}

func (s *RTPStream) NextPacket(payload []byte, marker bool) RTPHeader {
	var dtx bool
	if s.mlowProfile {
		dtx = isMLOWDTXPayload(payload)
	} else {
		dtx = IsOpusDTXPayload(payload)
	}
	priming := IsOpusPrimingPayload(payload)
	speech := !dtx && !priming
	useMarker := marker || (s.speechStartMarkers && speech && !s.speechStarted)
	if dtx {
		s.speechStarted = false
	} else if speech {
		s.speechStarted = true
	}
	header := RTPHeader{
		Marker:         useMarker,
		PayloadType:    s.payloadType,
		SequenceNumber: s.seq,
		Timestamp:      s.timestamp,
		SSRC:           s.SSRC,
	}
	header.ExtensionWord, header.HasExtensionWord = s.resolveWarpExtension(dtx)
	s.advance(header.Timestamp)
	return header
}

func (s *RTPStream) NextPreSpeechPacket() RTPHeader {
	header := RTPHeader{
		PayloadType:    s.payloadType,
		SequenceNumber: s.seq,
		Timestamp:      s.timestamp,
		SSRC:           s.SSRC,
	}
	header.ExtensionWord, header.HasExtensionWord = s.resolveWarpExtension(false)
	s.advance(header.Timestamp)
	return header
}

func (s *RTPStream) advance(sent uint32) {
	s.lastSentTimestamp = sent
	s.hasLastSent = true
	s.seq++
	s.timestamp += s.samplesPerPacket
}

type VideoRTPStream struct {
	SSRC              uint32
	seq               uint16
	timestamp         uint32
	lastSentTimestamp uint32
	hasLastSent       bool
	tsStride          uint32
	transportSequence uint16
}

func NewVideoRTPStream(ssrc, tsStride uint32) (*VideoRTPStream, bool) {
	if tsStride == 0 {
		return nil, false
	}
	return &VideoRTPStream{SSRC: ssrc, tsStride: tsStride}, true
}

func (s *VideoRTPStream) RTPTimestamp() uint32 {
	if s.hasLastSent {
		return s.lastSentTimestamp
	}
	return s.timestamp
}

func (s *VideoRTPStream) SetTimestampStride(tsStride uint32) bool {
	if tsStride == 0 {
		return false
	}
	s.tsStride = tsStride
	return true
}

func (s *VideoRTPStream) SetTimestamp(timestamp uint32) bool {
	if s.hasLastSent && timestamp-s.lastSentTimestamp > 0x8000_0000 {
		return false
	}
	s.timestamp = timestamp
	return true
}

func (s *VideoRTPStream) NextVideoPacket(lastInAU bool, mediaFrameInfo uint8) RTPHeader {
	return s.NextVideoPacketWithOffset(lastInAU, mediaFrameInfo, 0)
}

func (s *VideoRTPStream) NextVideoPacketWithOffset(lastInAU bool, mediaFrameInfo uint8, shortOffset int16) RTPHeader {
	header := RTPHeader{
		Marker:         lastInAU,
		PayloadType:    RTPPayloadTypeH264,
		SequenceNumber: s.seq,
		Timestamp:      s.timestamp,
		SSRC:           s.SSRC,
		VideoExtension: VideoRTPExtension{
			MediaFrameInfo:    mediaFrameInfo,
			ShortOffset:       shortOffset,
			TransportSequence: s.transportSequence,
		},
		HasVideoExtension: true,
	}
	s.lastSentTimestamp = header.Timestamp
	s.hasLastSent = true
	s.seq++
	s.transportSequence++
	if lastInAU {
		s.timestamp += s.tsStride
	}
	return header
}
