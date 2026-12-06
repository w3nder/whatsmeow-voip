package media

import (
	"encoding/binary"
	"slices"
)

const (
	RTCPPTSR             uint8  = 200
	RTCPPTRR             uint8  = 201
	RTCPPTSDES           uint8  = 202
	RTCPPTRTPFB          uint8  = 205
	RTCPPTPSFB           uint8  = 206
	RTCPPTWACompact      uint8  = 208
	RTCPPTWACompact2     uint8  = 209
	RTCPHeaderLen               = 8
	SRTCPTrailerLen             = 14
	WhatsAppRTCPCNAMELen        = 18
	NTPUnixOffsetSecs    uint64 = 2_208_988_800

	whatsAppReceptionReportExtensionLen = 24
)

func IsRTCPPacket(data []byte) bool {
	return len(data) >= RTCPHeaderLen && (data[0]>>6)&0x03 == 2 && data[1] >= 192 && data[1] <= 223
}

func RTCPPayloadType(data []byte) (uint8, bool) {
	if !IsRTCPPacket(data) {
		return 0, false
	}
	return data[1], true
}

func ParseRTCPSenderSSRC(data []byte) (uint32, bool) {
	if !IsRTCPPacket(data) {
		return 0, false
	}
	return binary.BigEndian.Uint32(data[4:]), true
}

type RTCPSummary struct {
	PacketTypes                  []uint8
	SenderSSRC                   uint32
	ReferencedSSRCs              []uint32
	ReportBlocks                 []RTCPReportBlock
	Feedback                     []RTCPFeedback
	SDESCNAMELengths             []int
	UsesWhatsAppProfileExtension bool
}

func parseSDESCNAMELengths(packet []byte, sourceCount int) ([]int, bool) {
	cursor := 4
	lengths := []int{}
	for range sourceCount {
		cursor += 4
		if cursor > len(packet) {
			return nil, false
		}
		for {
			if cursor >= len(packet) {
				return nil, false
			}
			itemType := packet[cursor]
			cursor++
			if itemType == 0 {
				for cursor&3 != 0 {
					if cursor >= len(packet) || packet[cursor] != 0 {
						return nil, false
					}
					cursor++
				}
				break
			}
			if cursor >= len(packet) {
				return nil, false
			}
			itemLen := int(packet[cursor])
			cursor++
			if cursor+itemLen > len(packet) {
				return nil, false
			}
			if itemType == 1 {
				lengths = append(lengths, itemLen)
			}
			cursor += itemLen
		}
	}
	if cursor != len(packet) {
		return nil, false
	}
	return lengths, true
}

func parseReportBlocks(packet []byte, start, rawCount int) ([]RTCPReportBlock, bool, bool) {
	if start > len(packet) {
		return nil, false, false
	}
	available := len(packet) - start
	reportCount := rawCount
	usesProfile := false
	if available < reportCount*24 && rawCount&0x10 != 0 {
		reportCount = rawCount & 0x0f
		usesProfile = true
	}
	if reportCount == 0 {
		if available != 0 {
			return nil, false, false
		}
		return []RTCPReportBlock{}, usesProfile, true
	}
	if available < reportCount*24 {
		return nil, false, false
	}
	stride := 24
	if available%reportCount == 0 {
		stride = available / reportCount
	}
	if stride < 24 {
		return nil, false, false
	}
	reports := make([]RTCPReportBlock, 0, reportCount)
	for index := range reportCount {
		at := start + index*stride
		if at+stride > len(packet) {
			return nil, false, false
		}
		block := packet[at : at+stride]
		cumulative := int32(uint32(block[5])<<16 | uint32(block[6])<<8 | uint32(block[7]))
		if cumulative&0x80_0000 != 0 {
			cumulative |= ^int32(0x00ff_ffff)
		}
		reports = append(reports, RTCPReportBlock{
			SSRC:                       binary.BigEndian.Uint32(block[0:]),
			FractionLost:               block[4],
			CumulativeLost:             cumulative,
			ExtendedHighestSequence:    binary.BigEndian.Uint32(block[8:]),
			Jitter:                     binary.BigEndian.Uint32(block[12:]),
			LastSenderReport:           binary.BigEndian.Uint32(block[16:]),
			DelaySinceLastSenderReport: binary.BigEndian.Uint32(block[20:]),
			ProfileExtension:           append([]byte{}, block[24:]...),
		})
	}
	return reports, usesProfile, true
}

func SummarizeRTCP(data []byte) (RTCPSummary, bool) {
	offset := 0
	summary := RTCPSummary{
		PacketTypes:      []uint8{},
		ReferencedSSRCs:  []uint32{},
		ReportBlocks:     []RTCPReportBlock{},
		Feedback:         []RTCPFeedback{},
		SDESCNAMELengths: []int{},
	}
	haveSender := false
	for offset < len(data) {
		if offset+4 > len(data) {
			return RTCPSummary{}, false
		}
		header := data[offset : offset+4]
		if (header[0]>>6)&0x03 != 2 || header[1] < 192 || header[1] > 223 {
			return RTCPSummary{}, false
		}
		packetLen := (int(binary.BigEndian.Uint16(header[2:])) + 1) * 4
		if offset+packetLen > len(data) {
			return RTCPSummary{}, false
		}
		packet := data[offset : offset+packetLen]
		if len(packet) < RTCPHeaderLen {
			return RTCPSummary{}, false
		}
		if packet[0]&0x20 != 0 {
			padding := int(packet[len(packet)-1])
			if offset+packetLen != len(data) ||
				padding == 0 ||
				padding%4 != 0 ||
				padding > len(packet)-RTCPHeaderLen {
				return RTCPSummary{}, false
			}
			packet = packet[:len(packet)-padding]
		}

		packetType := packet[1]
		rawCount := int(packet[0] & 0x1f)
		thisSender := binary.BigEndian.Uint32(packet[4:])
		if !haveSender {
			summary.SenderSSRC = thisSender
			haveSender = true
		}
		summary.PacketTypes = append(summary.PacketTypes, packetType)

		reportStart := -1
		switch packetType {
		case RTCPPTSR:
			reportStart = 28
		case RTCPPTRR:
			reportStart = 8
		}
		if reportStart >= 0 {
			parsed, usesProfile, ok := parseReportBlocks(packet, reportStart, rawCount)
			if !ok {
				return RTCPSummary{}, false
			}
			summary.UsesWhatsAppProfileExtension = summary.UsesWhatsAppProfileExtension || usesProfile
			for _, report := range parsed {
				summary.ReferencedSSRCs = append(summary.ReferencedSSRCs, report.SSRC)
			}
			summary.ReportBlocks = append(summary.ReportBlocks, parsed...)
		}

		switch {
		case (packetType == RTCPPTRTPFB || packetType == RTCPPTPSFB) && len(packet) >= 12:
			fmt := rawCount
			if rawCount&0x10 != 0 {
				summary.UsesWhatsAppProfileExtension = true
				fmt = rawCount & 0x0f
			}
			mediaSSRC := binary.BigEndian.Uint32(packet[8:])
			summary.Feedback = append(summary.Feedback, RTCPFeedback{
				PacketType: packetType,
				Fmt:        uint8(fmt),
				SenderSSRC: thisSender,
				MediaSSRC:  mediaSSRC,
				FCI:        append([]byte{}, packet[12:]...),
			})
			if mediaSSRC != 0 {
				summary.ReferencedSSRCs = append(summary.ReferencedSSRCs, mediaSSRC)
			}
			if packetType == RTCPPTPSFB && fmt == 4 {
				fci := packet[12:]
				for i := 0; i+8 <= len(fci); i += 8 {
					summary.ReferencedSSRCs = append(summary.ReferencedSSRCs, binary.BigEndian.Uint32(fci[i:]))
				}
			}
		case packetType == RTCPPTWACompact && len(packet) >= 12:
			summary.ReferencedSSRCs = append(summary.ReferencedSSRCs, binary.BigEndian.Uint32(packet[8:]))
		case packetType == RTCPPTSDES:
			parsed, ok := parseSDESCNAMELengths(packet, rawCount)
			usesProfile := false
			if !ok {
				if rawCount&0x10 == 0 {
					return RTCPSummary{}, false
				}
				parsed, ok = parseSDESCNAMELengths(packet, rawCount&0x0f)
				if !ok {
					return RTCPSummary{}, false
				}
				usesProfile = true
			}
			summary.UsesWhatsAppProfileExtension = summary.UsesWhatsAppProfileExtension || usesProfile
			summary.SDESCNAMELengths = append(summary.SDESCNAMELengths, parsed...)
		}

		offset += packetLen
	}
	if !haveSender {
		return RTCPSummary{}, false
	}
	slices.Sort(summary.ReferencedSSRCs)
	summary.ReferencedSSRCs = slices.Compact(summary.ReferencedSSRCs)
	return summary, true
}

type RTCPSenderStats struct {
	PacketsSent  uint32
	OctetsSent   uint32
	RTPTimestamp uint32
}

type RTCPReceptionReport struct {
	SSRC                       uint32
	FractionLost               uint8
	CumulativeLost             int32
	ExtendedHighestSequence    uint32
	Jitter                     uint32
	LastSenderReport           uint32
	DelaySinceLastSenderReport uint32
	BytesReceived              uint32
	ReceiveRateBps             uint32
}

type RTPReceptionStats struct {
	ssrc                  uint32
	hasSSRC               bool
	baseSequence          uint16
	maxSequence           uint16
	sequenceCycles        uint32
	received              uint32
	expectedPrior         uint32
	receivedPrior         uint32
	transit               uint32
	hasTransit            bool
	lastRTPTimestamp      uint32
	hasLastRTPTimestamp   bool
	frameSpan             uint32
	hasFrameSpan          bool
	jitterQ4              uint64
	lastSenderReport      uint32
	lastSenderReportAtMs  uint64
	hasLastSenderReportAt bool
	payloadBytes          uint64
	payloadBytesPrior     uint64
	reportedAtMs          uint64
	hasReportedAt         bool
}

func (s *RTPReceptionStats) CountPayload(ssrc uint32, bytes int) {
	if s.hasSSRC && s.ssrc == ssrc {
		s.payloadBytes = saturatingAddU64(s.payloadBytes, uint64(bytes))
	}
}

func (s *RTPReceptionStats) Observe(ssrc uint32, sequence uint16, rtpTimestamp uint32, arrivalMs uint64, clockRate uint32) {
	var isNewest bool
	if !s.hasSSRC || s.ssrc != ssrc {
		*s = RTPReceptionStats{
			ssrc:         ssrc,
			hasSSRC:      true,
			baseSequence: sequence,
			maxSequence:  sequence,
			received:     1,
		}
		isNewest = true
	} else {
		delta := sequence - s.maxSequence
		isNewest = delta != 0 && delta < 0x8000
		if isNewest {
			if sequence < s.maxSequence {
				s.sequenceCycles += 1 << 16
			}
			s.maxSequence = sequence
		}
		s.received++
	}

	_, lo := mulDiv128(arrivalMs, uint64(clockRate), 1000)
	arrivalRTP := uint32(lo)
	transit := arrivalRTP - rtpTimestamp
	if s.hasTransit {
		delta := int32(transit - s.transit)
		distance := uint64(delta)
		if delta < 0 {
			distance = uint64(-int64(delta))
		}
		decay := (s.jitterQ4 + 8) >> 4
		s.jitterQ4 = saturatingSubU64(saturatingAddU64(s.jitterQ4, distance), decay)
	}
	s.transit = transit
	s.hasTransit = true

	if isNewest {
		if s.hasLastRTPTimestamp {
			delta := rtpTimestamp - s.lastRTPTimestamp
			s.frameSpan = delta
			s.hasFrameSpan = delta > 0 && delta <= clockRate
		}
		s.lastRTPTimestamp = rtpTimestamp
		s.hasLastRTPTimestamp = true
	} else {
		s.hasFrameSpan = false
	}
	if !s.hasFrameSpan {
		s.frameSpan = 0
	}
}

func (s *RTPReceptionStats) SSRC() (uint32, bool) {
	return s.ssrc, s.hasSSRC
}

func (s *RTPReceptionStats) IsAtOrBeforeLatestTimestamp(ssrc, timestamp uint32) bool {
	return s.hasSSRC && s.ssrc == ssrc && s.hasLastRTPTimestamp && int32(timestamp-s.lastRTPTimestamp) <= 0
}

func (s *RTPReceptionStats) FrameSpan() (uint32, bool) {
	return s.frameSpan, s.hasFrameSpan
}

func (s *RTPReceptionStats) ObserveSenderReport(senderSSRC, ntpSeconds, ntpFraction uint32, arrivalMs uint64) {
	if !s.hasSSRC || s.ssrc != senderSSRC {
		return
	}
	s.lastSenderReport = ntpSeconds<<16 | ntpFraction>>16
	s.lastSenderReportAtMs = arrivalMs
	s.hasLastSenderReportAt = true
}

func (s *RTPReceptionStats) Report(nowMs uint64) (RTCPReceptionReport, bool) {
	if !s.hasSSRC {
		return RTCPReceptionReport{}, false
	}
	expected := s.sequenceCycles + uint32(s.maxSequence) - uint32(s.baseSequence) + 1
	expectedInterval := expected - s.expectedPrior
	receivedInterval := s.received - s.receivedPrior
	lostInterval := int64(expectedInterval) - int64(receivedInterval)
	var fractionLost uint8
	if expectedInterval != 0 && lostInterval > 0 {
		fraction := lostInterval * 256 / int64(expectedInterval)
		if fraction > 255 {
			fraction = 255
		}
		fractionLost = uint8(fraction)
	}
	s.expectedPrior = expected
	s.receivedPrior = s.received
	var receiveRate uint32
	if s.hasReportedAt && nowMs > s.reportedAtMs {
		bits := saturatingSubU64(s.payloadBytes, s.payloadBytesPrior) * 8
		receiveRate = mulDivSaturate32(bits, 1000, nowMs-s.reportedAtMs)
	}
	s.payloadBytesPrior = s.payloadBytes
	s.reportedAtMs = nowMs
	s.hasReportedAt = true

	lost := int64(expected) - int64(s.received)
	if lost < -0x80_0000 {
		lost = -0x80_0000
	} else if lost > 0x7f_ffff {
		lost = 0x7f_ffff
	}
	var dlsr uint32
	if s.hasLastSenderReportAt {
		elapsed := saturatingSubU64(nowMs, s.lastSenderReportAtMs)
		dlsr = mulDivSaturate32(elapsed, 65_536, 1000)
	}
	jitter := s.jitterQ4 >> 4
	if jitter > 0xffff_ffff {
		jitter = 0xffff_ffff
	}
	return RTCPReceptionReport{
		SSRC:                       s.ssrc,
		FractionLost:               fractionLost,
		CumulativeLost:             int32(lost),
		ExtendedHighestSequence:    s.sequenceCycles | uint32(s.maxSequence),
		Jitter:                     uint32(jitter),
		LastSenderReport:           s.lastSenderReport,
		DelaySinceLastSenderReport: dlsr,
		BytesReceived:              uint32(s.payloadBytes),
		ReceiveRateBps:             receiveRate,
	}, true
}

func ParseSenderReportTiming(data []byte) (ssrc, ntpSeconds, ntpFraction uint32, ok bool) {
	offset := 0
	for offset < len(data) {
		if offset+4 > len(data) {
			return 0, 0, 0, false
		}
		header := data[offset : offset+4]
		packetLen := (int(binary.BigEndian.Uint16(header[2:])) + 1) * 4
		if offset+packetLen > len(data) {
			return 0, 0, 0, false
		}
		packet := data[offset : offset+packetLen]
		if header[1] == RTCPPTSR && len(packet) >= 28 {
			return binary.BigEndian.Uint32(packet[4:]), binary.BigEndian.Uint32(packet[8:]), binary.BigEndian.Uint32(packet[12:]), true
		}
		offset += packetLen
	}
	return 0, 0, 0, false
}

func BuildWhatsAppRTCPCNAME(entropy [12]byte) [WhatsAppRTCPCNAMELen]byte {
	const hexDigits = "0123456789abcdef"
	var randomHex [11]byte
	for nibble := range randomHex {
		b := entropy[6+nibble/2]
		value := b & 0x0f
		if nibble&1 == 0 {
			value = b >> 4
		}
		randomHex[nibble] = hexDigits[value]
	}
	var cname [WhatsAppRTCPCNAMELen]byte
	copy(cname[:5], randomHex[:5])
	copy(cname[5:8], "@pj")
	copy(cname[8:14], randomHex[5:])
	copy(cname[14:], ".org")
	return cname
}

func BuildCompactRTCP208(localSSRC, remoteSSRC uint32) [12]byte {
	var buf [12]byte
	buf[0] = 0x81
	buf[1] = RTCPPTWACompact
	buf[3] = 2
	binary.BigEndian.PutUint32(buf[4:], localSSRC)
	binary.BigEndian.PutUint32(buf[8:], remoteSSRC)
	return buf
}

func BuildCompactRTCP209(localSSRC uint32) [8]byte {
	var buf [8]byte
	buf[0] = 0x81
	buf[1] = RTCPPTWACompact2
	buf[3] = 1
	binary.BigEndian.PutUint32(buf[4:], localSSRC)
	return buf
}

func BuildPictureLossIndication(senderSSRC, mediaSSRC uint32) [12]byte {
	var buf [12]byte
	buf[0] = 0x81
	buf[1] = RTCPPTPSFB
	buf[3] = 2
	binary.BigEndian.PutUint32(buf[4:], senderSSRC)
	binary.BigEndian.PutUint32(buf[8:], mediaSSRC)
	return buf
}

func BuildWhatsAppPictureLossIndication(senderSSRC, mediaSSRC uint32, profileExtension bool) [12]byte {
	packet := BuildPictureLossIndication(senderSSRC, mediaSSRC)
	if profileExtension {
		packet[0] |= 0x10
	}
	return packet
}

func BuildSenderReport(localSSRC uint32, stats RTCPSenderStats, nowMs uint64) [28]byte {
	var buf [28]byte
	buf[0] = 0x80
	buf[1] = RTCPPTSR
	buf[3] = 6
	binary.BigEndian.PutUint32(buf[4:], localSSRC)
	ntpSec := uint32(nowMs/1000 + NTPUnixOffsetSecs)
	ntpFrac := uint32(float64(nowMs%1000) / 1000.0 * 4_294_967_296.0)
	binary.BigEndian.PutUint32(buf[8:], ntpSec)
	binary.BigEndian.PutUint32(buf[12:], ntpFrac)
	binary.BigEndian.PutUint32(buf[16:], stats.RTPTimestamp)
	binary.BigEndian.PutUint32(buf[20:], stats.PacketsSent)
	binary.BigEndian.PutUint32(buf[24:], stats.OctetsSent)
	return buf
}

func appendReceptionReport(out []byte, report RTCPReceptionReport) []byte {
	out = binary.BigEndian.AppendUint32(out, report.SSRC)
	out = append(out, report.FractionLost)
	lost := uint32(report.CumulativeLost)
	out = append(out, byte(lost>>16), byte(lost>>8), byte(lost))
	out = binary.BigEndian.AppendUint32(out, report.ExtendedHighestSequence)
	out = binary.BigEndian.AppendUint32(out, report.Jitter)
	out = binary.BigEndian.AppendUint32(out, report.LastSenderReport)
	return binary.BigEndian.AppendUint32(out, report.DelaySinceLastSenderReport)
}

func appendWhatsAppReceptionReport(out []byte, report RTCPReceptionReport) []byte {
	out = appendReceptionReport(out, report)
	var extension [whatsAppReceptionReportExtensionLen]byte
	binary.BigEndian.PutUint32(extension[0:], report.BytesReceived)
	binary.BigEndian.PutUint32(extension[20:], report.ReceiveRateBps)
	return append(out, extension[:]...)
}

func buildSenderReportWithReports(localSSRC uint32, stats RTCPSenderStats, nowMs uint64, reports []RTCPReceptionReport) []byte {
	if len(reports) > 31 {
		reports = reports[:31]
	}
	sr := BuildSenderReport(localSSRC, stats, nowMs)
	packet := append([]byte{}, sr[:]...)
	packet[0] |= uint8(len(reports))
	for _, report := range reports {
		packet = appendReceptionReport(packet, report)
	}
	binary.BigEndian.PutUint16(packet[2:], uint16(len(packet)/4-1))
	return packet
}

func BuildSourceDescription(localSSRC uint32, cname [WhatsAppRTCPCNAMELen]byte) [32]byte {
	var packet [32]byte
	packet[0] = 0x81
	packet[1] = RTCPPTSDES
	binary.BigEndian.PutUint16(packet[2:], 7)
	binary.BigEndian.PutUint32(packet[4:], localSSRC)
	packet[8] = 1
	packet[9] = WhatsAppRTCPCNAMELen
	copy(packet[10:28], cname[:])
	return packet
}

func BuildWhatsAppSourceDescription(localSSRC uint32, cname [WhatsAppRTCPCNAMELen]byte, profileExtension bool) [32]byte {
	packet := BuildSourceDescription(localSSRC, cname)
	if profileExtension {
		packet[0] |= 0x10
	}
	return packet
}

func BuildEmptySourceDescription(localSSRC uint32) [12]byte {
	var packet [12]byte
	packet[0] = 0x81
	packet[1] = RTCPPTSDES
	binary.BigEndian.PutUint16(packet[2:], 2)
	binary.BigEndian.PutUint32(packet[4:], localSSRC)
	return packet
}

func BuildSenderReportWithSDES(localSSRC uint32, stats RTCPSenderStats, nowMs uint64, cname [WhatsAppRTCPCNAMELen]byte) []byte {
	return BuildSenderReportWithSDESAndReports(localSSRC, stats, nowMs, cname, nil)
}

func BuildSenderReportWithSDESAndReports(localSSRC uint32, stats RTCPSenderStats, nowMs uint64, cname [WhatsAppRTCPCNAMELen]byte, reports []RTCPReceptionReport) []byte {
	sdes := BuildSourceDescription(localSSRC, cname)
	senderReport := buildSenderReportWithReports(localSSRC, stats, nowMs, reports)
	compound := make([]byte, 0, len(senderReport)+len(sdes))
	compound = append(compound, senderReport...)
	return append(compound, sdes[:]...)
}

func BuildWhatsAppSenderReportWithSDES(localSSRC uint32, stats RTCPSenderStats, nowMs uint64, cname [WhatsAppRTCPCNAMELen]byte, report *RTCPReceptionReport, profileExtension bool) []byte {
	sr := BuildSenderReport(localSSRC, stats, nowMs)
	senderReport := append([]byte{}, sr[:]...)
	if profileExtension {
		senderReport[0] |= 0x10
	}
	if report != nil {
		senderReport[0] |= 1
		senderReport = appendWhatsAppReceptionReport(senderReport, *report)
		binary.BigEndian.PutUint16(senderReport[2:], uint16(len(senderReport)/4-1))
	}
	sdes := BuildWhatsAppSourceDescription(localSSRC, cname, profileExtension)
	return append(senderReport, sdes[:]...)
}
