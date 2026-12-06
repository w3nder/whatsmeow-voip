package engine

import (
	"encoding/binary"
	"errors"

	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/srtp"
	"github.com/w3nder/whatsmeow-voip/stun"
	"github.com/w3nder/whatsmeow-voip/warp"
)

const (
	srtcpIndexMask           uint32 = 0x7fff_ffff
	srtcpIndexHalfRange      uint32 = 1 << 30
	srtcpReplayWindowBits    uint32 = 64
	srtcpReplayStreamCap            = 16
	retiredSSRCGracePackets  uint32 = 64
	retiredSSRCMemory               = 4
	retiredSSRCResumePackets uint32 = 3
	srtpReplayWindowBits     uint64 = 64
	srtpReplayStreamCap             = 16
	videoCaptureTimesKept           = 32
)

type srtcpReplayWindow struct {
	highest    uint32
	hasHighest bool
	seen       uint64
}

func (w *srtcpReplayWindow) accept(index uint32) bool {
	index &= srtcpIndexMask
	if !w.hasHighest {
		w.highest = index
		w.hasHighest = true
		w.seen = 1
		return true
	}
	forward := (index - w.highest) & srtcpIndexMask
	if forward == 0 {
		return false
	}
	if forward < srtcpIndexHalfRange {
		if forward >= srtcpReplayWindowBits {
			w.seen = 1
		} else {
			w.seen = w.seen<<forward | 1
		}
		w.highest = index
		return true
	}
	behind := (w.highest - index) & srtcpIndexMask
	if behind >= srtcpReplayWindowBits {
		return false
	}
	bit := uint64(1) << behind
	if w.seen&bit != 0 {
		return false
	}
	w.seen |= bit
	return true
}

type srtcpReplayStream struct {
	ssrc   uint32
	window srtcpReplayWindow
}

type srtcpReplayState struct {
	streams []srtcpReplayStream
}

func (s *srtcpReplayState) accept(senderSSRC, index uint32) bool {
	for i := range s.streams {
		if s.streams[i].ssrc == senderSSRC {
			return s.streams[i].window.accept(index)
		}
	}
	if len(s.streams) >= srtcpReplayStreamCap {
		return false
	}
	var window srtcpReplayWindow
	accepted := window.accept(index)
	s.streams = append(s.streams, srtcpReplayStream{ssrc: senderSSRC, window: window})
	return accepted
}

type srtpReplayWindow struct {
	highest    uint64
	hasHighest bool
	seen       uint64
}

func (w *srtpReplayWindow) accept(index uint64) bool {
	if !w.hasHighest {
		w.highest = index
		w.hasHighest = true
		w.seen = 1
		return true
	}
	if index > w.highest {
		forward := index - w.highest
		if forward >= srtpReplayWindowBits {
			w.seen = 1
		} else {
			w.seen = w.seen<<forward | 1
		}
		w.highest = index
		return true
	}
	behind := w.highest - index
	if behind >= srtpReplayWindowBits {
		return false
	}
	bit := uint64(1) << behind
	if w.seen&bit != 0 {
		return false
	}
	w.seen |= bit
	return true
}

type srtpRecvStream struct {
	ssrc   uint32
	roc    srtp.RecvROCTracker
	replay srtpReplayWindow
}

type srtpRecvStreams struct {
	primary  *srtpRecvStream
	overflow []*srtpRecvStream
}

func (s *srtpRecvStreams) find(ssrc uint32) *srtpRecvStream {
	if s.primary != nil && s.primary.ssrc == ssrc {
		return s.primary
	}
	for _, stream := range s.overflow {
		if stream.ssrc == ssrc {
			return stream
		}
	}
	return nil
}

func (s *srtpRecvStreams) estimateROC(ssrc uint32, seq uint16) uint32 {
	if stream := s.find(ssrc); stream != nil {
		return stream.roc.EstimateROC(seq)
	}
	var fresh srtp.RecvROCTracker
	return fresh.EstimateROC(seq)
}

func (s *srtpRecvStreams) commit(ssrc uint32) *srtpRecvStream {
	if s.primary == nil {
		s.primary = &srtpRecvStream{ssrc: ssrc}
		return s.primary
	}
	if s.primary.ssrc == ssrc {
		return s.primary
	}
	for _, stream := range s.overflow {
		if stream.ssrc == ssrc {
			return stream
		}
	}
	if len(s.overflow)+1 >= srtpReplayStreamCap {
		return nil
	}
	stream := &srtpRecvStream{ssrc: ssrc}
	s.overflow = append(s.overflow, stream)
	return stream
}

func (s *srtpRecvStreams) accept(ssrc uint32, seq uint16, roc uint32) bool {
	stream := s.commit(ssrc)
	if stream == nil {
		return false
	}
	if !stream.replay.accept(uint64(roc)<<16 | uint64(seq)) {
		return false
	}
	stream.roc.CommitROC(roc, seq)
	return true
}

type srtcpSender struct {
	keys             srtp.E2EKeys
	cname            [media.WhatsAppRTCPCNAMELen]byte
	index            uint32
	packetsSent      uint32
	octetsSent       uint32
	profileExtension bool
}

func newSRTCPSender(callKey []byte, selfLID string, cname [media.WhatsAppRTCPCNAMELen]byte, profileExtension bool) (*srtcpSender, bool) {
	keys, ok := srtp.DeriveSRTCPKeys(callKey, stun.FormatE2ESRTPParticipantID(selfLID))
	if !ok {
		return nil, false
	}
	return srtcpSenderFromKeys(keys, cname, profileExtension), true
}

func srtcpSenderFromKeys(keys srtp.E2EKeys, cname [media.WhatsAppRTCPCNAMELen]byte, profileExtension bool) *srtcpSender {
	return &srtcpSender{keys: keys, cname: cname, index: 1, profileExtension: profileExtension}
}

func (s *srtcpSender) record(packets uint32, octets int) {
	s.packetsSent += packets
	s.octetsSent += uint32(octets)
}

func (s *srtcpSender) replaceKeys(keys srtp.E2EKeys) {
	s.keys = keys
}

func (s *srtcpSender) protect(ssrc uint32, plain []byte) []byte {
	out := srtp.ProtectSRTCP(&s.keys, ssrc, s.index, plain)
	s.index++
	return out
}

func (s *srtcpSender) pictureLossIndication(ssrc, mediaSSRC uint32) []byte {
	pli := media.BuildWhatsAppPictureLossIndication(ssrc, mediaSSRC, s.profileExtension)
	return s.protect(ssrc, pli[:])
}

func (s *srtcpSender) sourceDescription(ssrc uint32) []byte {
	sdes := media.BuildWhatsAppSourceDescription(ssrc, s.cname, s.profileExtension)
	return s.protect(ssrc, sdes[:])
}

func (s *srtcpSender) senderReport(ssrc, rtpTimestamp uint32, nowMs uint64, report *media.RTCPReceptionReport) []byte {
	st := media.RTCPSenderStats{PacketsSent: s.packetsSent, OctetsSent: s.octetsSent, RTPTimestamp: rtpTimestamp}
	plain := media.BuildWhatsAppSenderReportWithSDES(ssrc, st, nowMs, s.cname, report, s.profileExtension)
	return s.protect(ssrc, plain)
}

type audioClockAnchor struct {
	set  bool
	sent uint32
	next uint32
	at   uint64
}

type MediaPipeline struct {
	sendKeys         srtp.E2EKeys
	recvKeys         srtp.E2EKeys
	warpMITagLen     int
	rtp              *media.RTPStream
	sendROC          srtp.ROCTracker
	recvStreams      srtpRecvStreams
	auxRecvStreams   srtpRecvStreams
	videoRecvStreams srtpRecvStreams
	srtcp            *srtcpSender
	recvSRTCPKeys    srtp.E2EKeys
	recvSRTCPReplay  srtcpReplayState
	audioClockAnchor audioClockAnchor
}

type sendRekey struct {
	rtp  srtp.E2EKeys
	rtcp srtp.E2EKeys
}

type MediaPipelineParams struct {
	CallKey          []byte
	SelfLID          string
	PeerLID          string
	SSRC             uint32
	SamplesPerPacket uint32
	WarpMITagLen     int
}

func cnameEntropy(ssrc uint32, callKey []byte) [12]byte {
	var entropy [12]byte
	binary.BigEndian.PutUint32(entropy[6:10], ssrc)
	if len(callKey) >= 2 {
		copy(entropy[10:], callKey[:2])
	}
	return entropy
}

func NewMediaPipeline(p MediaPipelineParams) (*MediaPipeline, bool) {
	return newMediaPipelineWithRTCPCNAME(p, media.BuildWhatsAppRTCPCNAME(cnameEntropy(p.SSRC, p.CallKey)))
}

func validWarpMITagLen(n int) bool {
	return n >= 1 && n <= 20
}

func newMediaPipelineWithRTCPCNAME(p MediaPipelineParams, cname [media.WhatsAppRTCPCNAMELen]byte) (*MediaPipeline, bool) {
	if !validWarpMITagLen(p.WarpMITagLen) {
		return nil, false
	}
	sendKeys, ok := srtp.DeriveE2EKeys(p.CallKey, stun.FormatE2ESRTPParticipantID(p.SelfLID))
	if !ok {
		return nil, false
	}
	peerID := stun.FormatE2ESRTPParticipantID(p.PeerLID)
	recvKeys, ok := srtp.DeriveE2EKeys(p.CallKey, peerID)
	if !ok {
		return nil, false
	}
	sender, ok := newSRTCPSender(p.CallKey, p.SelfLID, cname, false)
	if !ok {
		return nil, false
	}
	recvSRTCPKeys, ok := srtp.DeriveSRTCPKeys(p.CallKey, peerID)
	if !ok {
		return nil, false
	}
	return &MediaPipeline{
		sendKeys:      sendKeys,
		recvKeys:      recvKeys,
		warpMITagLen:  p.WarpMITagLen,
		rtp:           media.NewRTPStream(p.SSRC, p.SamplesPerPacket, false),
		srtcp:         sender,
		recvSRTCPKeys: recvSRTCPKeys,
	}, true
}

func (m *MediaPipeline) SendSSRC() uint32 {
	return m.rtp.SSRC
}

func (m *MediaPipeline) setSendSSRC(ssrc uint32) {
	m.rtp.SSRC = ssrc
}

func (m *MediaPipeline) SetAudioPayloadType(payloadType uint8) bool {
	return m.rtp.SetPayloadType(payloadType)
}

func (m *MediaPipeline) SetAudioMLOWProfile(enabled bool) {
	m.rtp.SetMLOWProfile(enabled)
}

func (m *MediaPipeline) audioSenderReport(wallclockMs, monotonicMs uint64, clockRate uint32, report *media.RTCPReceptionReport) []byte {
	timestamp := m.audioReportTimestamp(monotonicMs, clockRate)
	return m.srtcp.senderReport(m.rtp.SSRC, timestamp, wallclockMs, report)
}

func (m *MediaPipeline) audioReportTimestamp(monotonicMs uint64, clockRate uint32) uint32 {
	if !m.audioClockAnchor.set || clockRate == 0 {
		return m.rtp.RTPTimestamp()
	}
	var elapsed uint64
	if monotonicMs > m.audioClockAnchor.at {
		elapsed = monotonicMs - m.audioClockAnchor.at
	}
	return media.RTPTimestampAfter(m.audioClockAnchor.next, elapsed, clockRate)
}

func (m *MediaPipeline) noteAudioHandedOver(nowMs uint64) {
	sent, next, ok := m.rtp.SentAndNextTimestamp()
	if !ok {
		return
	}
	if !m.audioClockAnchor.set || m.audioClockAnchor.sent != sent {
		m.audioClockAnchor = audioClockAnchor{set: true, sent: sent, next: next, at: nowMs}
	}
}

func (m *MediaPipeline) AudioSourceDescription() []byte {
	return m.srtcp.sourceDescription(m.rtp.SSRC)
}

func (m *MediaPipeline) RekeyRecv(callKey []byte, answeringPeerLID string) bool {
	participantID := stun.FormatE2ESRTPParticipantID(answeringPeerLID)
	keys, ok := srtp.DeriveE2EKeys(callKey, participantID)
	if !ok {
		return false
	}
	srtcpKeys, ok := srtp.DeriveSRTCPKeys(callKey, participantID)
	if !ok {
		return false
	}
	m.recvKeys = keys
	m.recvSRTCPKeys = srtcpKeys
	m.recvStreams = srtpRecvStreams{}
	m.auxRecvStreams = srtpRecvStreams{}
	m.videoRecvStreams = srtpRecvStreams{}
	m.recvSRTCPReplay = srtcpReplayState{}
	return true
}

func (m *MediaPipeline) RekeySendFromRaw(rawEpoch []byte, selfLID string) bool {
	rekey, ok := prepareSendRekey(rawEpoch, selfLID)
	if !ok {
		return false
	}
	m.commitSendRekey(rekey)
	return true
}

func prepareSendRekey(rawEpoch []byte, selfLID string) (sendRekey, bool) {
	participantID := stun.FormatE2ESRTPParticipantID(selfLID)
	rtpKeys, ok := srtp.DeriveE2EKeysFromRaw(rawEpoch, participantID)
	if !ok {
		return sendRekey{}, false
	}
	rtcpKeys, ok := srtp.DeriveSRTCPKeysFromRaw(rawEpoch, participantID)
	if !ok {
		return sendRekey{}, false
	}
	return sendRekey{rtp: rtpKeys, rtcp: rtcpKeys}, true
}

func (m *MediaPipeline) commitSendRekey(rekey sendRekey) {
	m.sendKeys = rekey.rtp
	m.srtcp.replaceKeys(rekey.rtcp)
}

func (m *MediaPipeline) RekeyRecvFromRawPreservingROC(rawEpoch []byte, peerLID string) bool {
	participantID := stun.FormatE2ESRTPParticipantID(peerLID)
	recvKeys, ok := srtp.DeriveE2EKeysFromRaw(rawEpoch, participantID)
	if !ok {
		return false
	}
	srtcpKeys, ok := srtp.DeriveSRTCPKeysFromRaw(rawEpoch, participantID)
	if !ok {
		return false
	}
	m.recvKeys = recvKeys
	m.recvSRTCPKeys = srtcpKeys
	return true
}

func (m *MediaPipeline) ProtectAudio(opusPayload []byte) []byte {
	header := m.rtp.NextPacket(opusPayload, false)
	roc := m.sendROC.Advance(header.SequenceNumber)
	m.srtcp.record(1, len(opusPayload))
	return protectSRTPPacket(&m.sendKeys, header, roc, m.warpMITagLen, opusPayload)
}

func (m *MediaPipeline) UnprotectAudio(packet []byte) (media.RTPHeader, []byte, bool) {
	header, payload, err := m.unprotectAudioChecked(packet)
	return header, payload, err == nil
}

func (m *MediaPipeline) unprotectAudioChecked(packet []byte) (media.RTPHeader, []byte, error) {
	return unprotectSRTPPacketChecked(&m.recvKeys, &m.recvStreams, m.warpMITagLen, packet)
}

func (m *MediaPipeline) acceptCarriedAudio(header media.RTPHeader) bool {
	roc := m.recvStreams.estimateROC(header.SSRC, header.SequenceNumber)
	if roc == ^uint32(0) {
		return false
	}
	return m.recvStreams.accept(header.SSRC, header.SequenceNumber, roc)
}

func (m *MediaPipeline) unprotectAuxiliary(packet []byte) (media.RTPHeader, []byte, error) {
	return unprotectSRTPPacketChecked(&m.recvKeys, &m.auxRecvStreams, m.warpMITagLen, packet)
}

func (m *MediaPipeline) unprotectVideoWithoutPlane(packet []byte) (media.RTPHeader, []byte, error) {
	return unprotectSRTPPacketChecked(&m.recvKeys, &m.videoRecvStreams, m.warpMITagLen, packet)
}

func (m *MediaPipeline) UnprotectRTCP(packet []byte) ([]byte, bool) {
	senderSSRC, ok := media.ParseRTCPSenderSSRC(packet)
	if !ok {
		return nil, false
	}
	plain, index, ok := srtp.UnprotectSRTCP(&m.recvSRTCPKeys, senderSSRC, packet)
	if !ok {
		return nil, false
	}
	if !m.recvSRTCPReplay.accept(senderSSRC, index) {
		return nil, false
	}
	return plain, true
}

func protectSRTPPacket(sendKeys *srtp.E2EKeys, header media.RTPHeader, roc uint32, warpMITagLen int, payload []byte) []byte {
	packet := make([]byte, 0, header.ByteSize()+len(payload)+warpMITagLen)
	packet = media.AppendRTPHeader(packet, header)
	payloadStart := len(packet)
	packet = append(packet, payload...)
	srtp.CryptPayloadInPlace(sendKeys, header.SSRC, header.SequenceNumber, roc, packet[payloadStart:])
	return warp.AppendMITag(sendKeys.AuthKey[:], packet, roc, warpMITagLen)
}

var (
	errSRTPInvalidPacket        = errors.New("invalid SRTP packet")
	errSRTPAuthenticationFailed = errors.New("SRTP authentication failed")
	errSRTPRejected             = errors.New("SRTP packet rejected by replay window or stream capacity")
)

func unprotectSRTPPacketChecked(recvKeys *srtp.E2EKeys, recvStreams *srtpRecvStreams, warpMITagLen int, packet []byte) (media.RTPHeader, []byte, error) {
	if warpMITagLen < 0 || len(packet) < media.RTPFixedHeaderLen+warpMITagLen {
		return media.RTPHeader{}, nil, errSRTPInvalidPacket
	}
	split := len(packet) - warpMITagLen
	withoutTag := packet[:split]
	receivedTag := packet[split:]
	header, ok := media.ParseRTPHeader(withoutTag)
	if !ok {
		return media.RTPHeader{}, nil, errSRTPInvalidPacket
	}
	headerLen, ok := media.RTPHeaderByteLength(withoutTag)
	if !ok || len(withoutTag) <= headerLen {
		return media.RTPHeader{}, nil, errSRTPInvalidPacket
	}
	roc := recvStreams.estimateROC(header.SSRC, header.SequenceNumber)
	if !warp.VerifyMITag(recvKeys.AuthKey[:], withoutTag, roc, warpMITagLen, receivedTag) {
		return media.RTPHeader{}, nil, errSRTPAuthenticationFailed
	}
	if !recvStreams.accept(header.SSRC, header.SequenceNumber, roc) {
		return media.RTPHeader{}, nil, errSRTPRejected
	}
	plain := srtp.CryptPayload(recvKeys, header.SSRC, header.SequenceNumber, roc, withoutTag[headerLen:])
	return header, plain, nil
}

type TimestampedAccessUnit struct {
	Timestamp      uint32
	Data           []byte
	Orientation    uint8
	HasOrientation bool
}

type videoPacketSplit struct {
	header     media.RTPHeader
	completed  []TimestampedAccessUnit
	audio      []byte
	payloadLen int
}

type VideoReassemblyStats struct {
	Depacketizer             h264.DepacketizerStats
	SSRCSwitches             uint32
	SSRCSwitchPartialDropped uint32
	RetiredSSRCIgnored       uint32
	FEC                      media.InboundFECStats
}

type optRotation struct {
	value uint8
	ok    bool
}

type frameOrientation struct {
	set       bool
	timestamp uint32
	rotation  optRotation
}

type captureTime struct {
	timestamp uint32
	captured  uint64
}

type videoClockAnchor struct {
	set       bool
	timestamp uint32
	at        uint64
}

type VideoPipeline struct {
	sendKeys                 srtp.E2EKeys
	recvKeys                 srtp.E2EKeys
	warpMITagLen             int
	rtp                      *media.VideoRTPStream
	sendROC                  srtp.ROCTracker
	recvStreams              srtpRecvStreams
	depacketizer             h264.Depacketizer
	frameOrientation         frameOrientation
	frameOrientationExplicit bool
	inheritFrameOrientation  bool
	depacketizerSSRC         uint32
	hasDepacketizerSSRC      bool
	retiredSSRCs             []uint32
	contenderSSRC            uint32
	hasContenderSSRC         bool
	packetsSinceStreamChange uint32
	retiredSSRCRun           uint32
	ssrcSwitches             uint32
	ssrcSwitchPartialDropped uint32
	retiredSSRCIgnored       uint32
	inboundFEC               media.InboundFEC
	recoveredAudio           [][]byte
	pktScratch               h264.PacketizedAu
	srtcp                    *srtcpSender
	fec                      *videoFECStream
	captureTimes             []captureTime
	clockAnchor              videoClockAnchor
}

type videoFECStream struct {
	sender *media.VideoFECSender
	ssrc   uint32
	seq    uint16
	roc    srtp.ROCTracker
	plain  []byte
}

func newVideoFECStream(ssrc uint32, config media.VideoFECConfig) *videoFECStream {
	return &videoFECStream{sender: media.NewVideoFECSender(config), ssrc: ssrc, seq: 1}
}

func (f *videoFECStream) protect(keys *srtp.E2EKeys, warpMITagLen int, last media.RTPHeader, payload []byte) []byte {
	seq := f.seq
	f.seq++
	roc := f.roc.Advance(seq)
	packet := make([]byte, 0, 28+len(payload)+warpMITagLen)
	first := byte(0x80)
	if last.HasVideoExtension {
		first |= 0x10
	}
	packet = append(packet, first, 0x80|media.RTPPayloadTypeVideoFEC)
	packet = binary.BigEndian.AppendUint16(packet, seq)
	packet = binary.BigEndian.AppendUint32(packet, last.Timestamp)
	packet = binary.BigEndian.AppendUint32(packet, f.ssrc)
	if last.HasVideoExtension {
		extension := last.VideoExtension
		packet = binary.BigEndian.AppendUint16(packet, media.WhatsAppRTPExtensionProfile)
		packet = binary.BigEndian.AppendUint16(packet, 3)
		packet = append(packet, 0x51)
		packet = binary.BigEndian.AppendUint16(packet, extension.InitialBandwidth)
		packet = append(packet, 0x61)
		packet = binary.BigEndian.AppendUint16(packet, uint16(extension.ShortOffset))
		packet = append(packet, 0x91)
		packet = binary.BigEndian.AppendUint16(packet, extension.TransportSequence)
		packet = append(packet, 0, 0, 0)
	}
	start := len(packet)
	packet = append(packet, payload...)
	srtp.CryptPayloadInPlace(keys, f.ssrc, seq, roc, packet[start:])
	return warp.AppendMITag(keys.AuthKey[:], packet, roc, warpMITagLen)
}

type VideoPipelineParams struct {
	CallKey      []byte
	SelfLID      string
	PeerLID      string
	SSRC         uint32
	TSStride     uint32
	WarpMITagLen int
}

func NewVideoPipeline(p VideoPipelineParams) (*VideoPipeline, bool) {
	return newVideoPipelineWithRTCPCNAME(p, media.BuildWhatsAppRTCPCNAME(cnameEntropy(p.SSRC, p.CallKey)))
}

func newVideoPipelineWithRTCPCNAME(p VideoPipelineParams, cname [media.WhatsAppRTCPCNAMELen]byte) (*VideoPipeline, bool) {
	if !validWarpMITagLen(p.WarpMITagLen) || p.TSStride == 0 {
		return nil, false
	}
	sendKeys, ok := srtp.DeriveE2EKeys(p.CallKey, stun.FormatE2ESRTPParticipantID(p.SelfLID))
	if !ok {
		return nil, false
	}
	recvKeys, ok := srtp.DeriveE2EKeys(p.CallKey, stun.FormatE2ESRTPParticipantID(p.PeerLID))
	if !ok {
		return nil, false
	}
	stream, ok := media.NewVideoRTPStream(p.SSRC, p.TSStride)
	if !ok {
		return nil, false
	}
	sender, ok := newSRTCPSender(p.CallKey, p.SelfLID, cname, true)
	if !ok {
		return nil, false
	}
	return &VideoPipeline{
		sendKeys:                sendKeys,
		recvKeys:                recvKeys,
		warpMITagLen:            p.WarpMITagLen,
		rtp:                     stream,
		inheritFrameOrientation: true,
		srtcp:                   sender,
	}, true
}

func (v *VideoPipeline) resetSendFEC() {
	if v.fec != nil {
		v.fec.sender.Reset()
	}
}

func (v *VideoPipeline) configureFEC(ssrc uint32, config media.VideoFECConfig) {
	if v.fec != nil {
		v.fec.sender.SetConfig(config)
		return
	}
	v.fec = newVideoFECStream(ssrc, config)
}

func (v *VideoPipeline) FECSSRC() (uint32, bool) {
	if v.fec == nil {
		return 0, false
	}
	return v.fec.ssrc, true
}

func (v *VideoPipeline) observeSendLoss(fractionLost uint8) {
	if v.fec != nil {
		v.fec.sender.ObserveLoss(fractionLost)
	}
}

func (v *VideoPipeline) FECGroupSize() (int, bool) {
	if v.fec == nil || !v.fec.sender.Enabled() {
		return 0, false
	}
	return v.fec.sender.GroupSize(), true
}

func (v *VideoPipeline) videoSenderReport(wallclockMs, monotonicMs uint64, report *media.RTCPReceptionReport) []byte {
	timestamp := v.reportTimestamp(monotonicMs)
	return v.srtcp.senderReport(v.rtp.SSRC, timestamp, wallclockMs, report)
}

func (v *VideoPipeline) reportTimestamp(monotonicMs uint64) uint32 {
	if !v.clockAnchor.set {
		return v.rtp.RTPTimestamp()
	}
	var elapsed uint64
	if monotonicMs > v.clockAnchor.at {
		elapsed = monotonicMs - v.clockAnchor.at
	}
	return media.RTPTimestampAfter(v.clockAnchor.timestamp, elapsed, media.VideoClockRate)
}

func (v *VideoPipeline) SendSSRC() uint32 {
	return v.rtp.SSRC
}

func (v *VideoPipeline) inboundSSRC() (uint32, bool) {
	return v.depacketizerSSRC, v.hasDepacketizerSSRC
}

func (v *VideoPipeline) pictureLossIndication() ([]byte, bool) {
	if !v.hasDepacketizerSSRC {
		return nil, false
	}
	return v.srtcp.pictureLossIndication(v.rtp.SSRC, v.depacketizerSSRC), true
}

func (v *VideoPipeline) pictureLossIndicationFor(mediaSSRC uint32) []byte {
	return v.srtcp.pictureLossIndication(v.rtp.SSRC, mediaSSRC)
}

func (v *VideoPipeline) setSendSSRC(ssrc uint32) {
	v.rtp.SSRC = ssrc
}

func (v *VideoPipeline) setTimestampStride(tsStride uint32) bool {
	return v.rtp.SetTimestampStride(tsStride)
}

func (v *VideoPipeline) setVideoTimestamp(timestamp uint32) bool {
	return v.rtp.SetTimestamp(timestamp)
}

func (v *VideoPipeline) RekeyRecv(callKey []byte, answeringPeerLID string) bool {
	keys, ok := srtp.DeriveE2EKeys(callKey, stun.FormatE2ESRTPParticipantID(answeringPeerLID))
	if !ok {
		return false
	}
	v.recvKeys = keys
	v.recvStreams = srtpRecvStreams{}
	v.resetDepacketizer()
	return true
}

func (v *VideoPipeline) RekeySendFromRaw(rawEpoch []byte, selfLID string) bool {
	rekey, ok := prepareSendRekey(rawEpoch, selfLID)
	if !ok {
		return false
	}
	v.commitSendRekey(rekey)
	return true
}

func (v *VideoPipeline) commitSendRekey(rekey sendRekey) {
	v.sendKeys = rekey.rtp
	v.srtcp.replaceKeys(rekey.rtcp)
}

func (v *VideoPipeline) RekeyRecvFromRawPreservingROC(rawEpoch []byte, peerLID string) bool {
	recvKeys, ok := srtp.DeriveE2EKeysFromRaw(rawEpoch, stun.FormatE2ESRTPParticipantID(peerLID))
	if !ok {
		return false
	}
	v.recvKeys = recvKeys
	return true
}

func (v *VideoPipeline) resetReassembly() {
	v.inboundFEC.Reset()
	v.depacketizer.Reset()
	v.frameOrientation = frameOrientation{}
	v.hasDepacketizerSSRC = false
	v.depacketizerSSRC = 0
	v.hasContenderSSRC = false
	v.contenderSSRC = 0
	v.packetsSinceStreamChange = 0
	v.retiredSSRCRun = 0
}

func (v *VideoPipeline) clearFrameOrientation() {
	if v.depacketizer.HoldsPartial() {
		if !v.frameOrientationExplicit && v.frameOrientation.set {
			v.frameOrientation.rotation = optRotation{}
		}
		v.inheritFrameOrientation = false
	} else {
		v.frameOrientation = frameOrientation{}
	}
}

func (v *VideoPipeline) resetDepacketizer() {
	v.resetReassembly()
	v.retiredSSRCs = v.retiredSSRCs[:0]
}

func (v *VideoPipeline) TakeReassemblyStats() VideoReassemblyStats {
	s := VideoReassemblyStats{
		Depacketizer:             v.depacketizer.TakeStats(),
		SSRCSwitches:             v.ssrcSwitches,
		SSRCSwitchPartialDropped: v.ssrcSwitchPartialDropped,
		RetiredSSRCIgnored:       v.retiredSSRCIgnored,
		FEC:                      v.inboundFEC.TakeStats(),
	}
	v.ssrcSwitches = 0
	v.ssrcSwitchPartialDropped = 0
	v.retiredSSRCIgnored = 0
	return s
}

func (v *VideoPipeline) ProtectVideo(au []byte) [][]byte {
	return v.ProtectVideoCaptured(au, 0, 0, false)
}

func (v *VideoPipeline) ProtectVideoCaptured(au []byte, nowMs uint64, capturedMs uint64, hasCaptured bool) [][]byte {
	if len(au) > h264.MaxAuBytes {
		return nil
	}
	payloads := &v.pktScratch
	h264.PacketizeAu(au, payloads)
	mediaFrameInfo := media.VideoMediaFrameInfoDelta
	if h264.AuHasIDR(au) {
		mediaFrameInfo = media.VideoMediaFrameInfoIDR
	}
	var shortOffset int16
	if hasCaptured {
		var elapsed uint64
		if nowMs > capturedMs {
			elapsed = nowMs - capturedMs
		}
		shortOffset = media.VideoShortOffset(elapsed)
	}
	count := payloads.Len()
	packets := make([][]byte, 0, count)
	fec := v.fec
	if fec != nil && !fec.sender.Enabled() {
		fec = nil
	}
	if fec != nil {
		fec.sender.BeginAccessUnit(count)
	}
	last := 0
	if count > 0 {
		last = count - 1
	}
	for i := 0; i < count; i++ {
		payload := payloads.At(i)
		header := v.rtp.NextVideoPacketWithOffset(i == last, mediaFrameInfo, shortOffset)
		if i == 0 {
			at := nowMs
			if hasCaptured {
				at = capturedMs
			}
			v.clockAnchor = videoClockAnchor{set: true, timestamp: header.Timestamp, at: at}
		}
		if i == 0 && fec == nil && hasCaptured {
			if len(v.captureTimes) == videoCaptureTimesKept {
				v.captureTimes = append(v.captureTimes[:0], v.captureTimes[1:]...)
			}
			v.captureTimes = append(v.captureTimes, captureTime{timestamp: header.Timestamp, captured: capturedMs})
		}
		roc := v.sendROC.Advance(header.SequenceNumber)
		v.srtcp.record(1, len(payload))
		packets = append(packets, protectSRTPPacket(&v.sendKeys, header, roc, v.warpMITagLen, payload))
		if fec != nil {
			fec.plain = media.AppendRTPHeader(fec.plain[:0], header)
			fec.plain = append(fec.plain, payload...)
			for _, repair := range fec.sender.Push(fec.plain) {
				packets = append(packets, fec.protect(&v.sendKeys, v.warpMITagLen, header, repair))
			}
		}
	}
	return packets
}

func (v *VideoPipeline) StampDeparture(nowMs uint64, packet []byte) ([]byte, bool) {
	header, ok := media.ParseRTPHeader(packet)
	if !ok || header.SSRC != v.rtp.SSRC || !header.HasVideoExtension {
		return nil, false
	}
	var captured uint64
	found := false
	for i := len(v.captureTimes) - 1; i >= 0; i-- {
		if v.captureTimes[i].timestamp == header.Timestamp {
			captured = v.captureTimes[i].captured
			found = true
			break
		}
	}
	if !found {
		return nil, false
	}
	start, end, ok := media.VideoShortOffsetRange(packet)
	if !ok {
		return nil, false
	}
	split := len(packet) - v.warpMITagLen
	if split < 0 || split <= end {
		return nil, false
	}
	roc := v.sendROC.ROCOf(header.SequenceNumber)
	withoutTag, tag := packet[:split], packet[split:]
	if !warp.VerifyMITag(v.sendKeys.AuthKey[:], withoutTag, roc, v.warpMITagLen, tag) {
		return nil, false
	}
	var elapsed uint64
	if nowMs > captured {
		elapsed = nowMs - captured
	}
	offset := media.VideoShortOffset(elapsed)
	stamped := make([]byte, len(withoutTag), len(packet))
	copy(stamped, withoutTag)
	binary.BigEndian.PutUint16(stamped[start:end], uint16(offset))
	return warp.AppendMITag(v.sendKeys.AuthKey[:], stamped, roc, v.warpMITagLen), true
}

func (v *VideoPipeline) UnprotectVideo(packet []byte) ([][]byte, bool) {
	_, completed, ok := v.unprotectVideoPacket(packet)
	if !ok || len(completed) == 0 {
		return nil, false
	}
	out := make([][]byte, len(completed))
	for i, au := range completed {
		out[i] = au.Data
	}
	return out, true
}

func (v *VideoPipeline) adoptRecvState(m *MediaPipeline) {
	v.recvStreams = m.videoRecvStreams
	m.videoRecvStreams = srtpRecvStreams{}
}

func (v *VideoPipeline) unprotectWithoutPicture(packet []byte) (media.RTPHeader, []byte, error) {
	return unprotectSRTPPacketChecked(&v.recvKeys, &v.recvStreams, v.warpMITagLen, packet)
}

func (v *VideoPipeline) unprotectVideoPacket(packet []byte) (media.RTPHeader, []TimestampedAccessUnit, bool) {
	split, err := v.unprotectVideoPacketSplit(packet)
	if err != nil {
		return media.RTPHeader{}, nil, false
	}
	return split.header, split.completed, true
}

func (v *VideoPipeline) unprotectVideoPacketSplit(packet []byte) (videoPacketSplit, error) {
	return v.unprotectVideoPacketInner(packet, 0, false)
}

func (v *VideoPipeline) unprotectVideoPacketHeld(packet []byte, nowMs uint64) (videoPacketSplit, error) {
	return v.unprotectVideoPacketInner(packet, nowMs, true)
}

func (v *VideoPipeline) repairVideo(payload []byte, nowMs uint64) []TimestampedAccessUnit {
	if !v.hasDepacketizerSSRC {
		return nil
	}
	ready := v.inboundFEC.Repair(nowMs, v.depacketizerSSRC, payload)
	return v.reassemble(ready)
}

func (v *VideoPipeline) videoHoldDeadline() (uint64, bool) {
	return v.inboundFEC.Deadline()
}

func (v *VideoPipeline) pollVideoHold(nowMs uint64) []TimestampedAccessUnit {
	return v.reassemble(v.inboundFEC.Poll(nowMs))
}

func (v *VideoPipeline) takeRecoveredAudio() [][]byte {
	out := v.recoveredAudio
	v.recoveredAudio = nil
	return out
}

func (v *VideoPipeline) isRetired(ssrc uint32) bool {
	for _, retired := range v.retiredSSRCs {
		if retired == ssrc {
			return true
		}
	}
	return false
}

func (v *VideoPipeline) removeRetired(ssrc uint32) {
	kept := v.retiredSSRCs[:0]
	for _, retired := range v.retiredSSRCs {
		if retired != ssrc {
			kept = append(kept, retired)
		}
	}
	v.retiredSSRCs = kept
}

func satAdd(a uint32) uint32 {
	if a == ^uint32(0) {
		return a
	}
	return a + 1
}

func (v *VideoPipeline) unprotectVideoPacketInner(packet []byte, heldAt uint64, held bool) (videoPacketSplit, error) {
	header, payload, err := unprotectSRTPPacketChecked(&v.recvKeys, &v.recvStreams, v.warpMITagLen, packet)
	if err != nil {
		return videoPacketSplit{}, err
	}
	payloadLen := media.ReceivedPayloadLen(packet, payload)
	var payloadWithAudio []byte
	if held {
		payloadWithAudio = append([]byte(nil), payload...)
	}
	var piggybackedAudio []byte
	if mediaPart, audio, ok := media.SplitWhatsAppAudioPiggyback(packet, payload); ok {
		payload = mediaPart
		piggybackedAudio = audio
	}
	v.packetsSinceStreamChange = satAdd(v.packetsSinceStreamChange)
	if v.hasDepacketizerSSRC && v.depacketizerSSRC == header.SSRC {
		v.retiredSSRCRun = 0
	} else {
		if v.isRetired(header.SSRC) {
			if !v.hasContenderSSRC || v.contenderSSRC != header.SSRC {
				v.contenderSSRC = header.SSRC
				v.hasContenderSSRC = true
				v.retiredSSRCRun = 0
			}
			v.retiredSSRCRun = satAdd(v.retiredSSRCRun)
			if v.packetsSinceStreamChange <= retiredSSRCGracePackets || v.retiredSSRCRun < retiredSSRCResumePackets {
				v.retiredSSRCIgnored = satAdd(v.retiredSSRCIgnored)
				return videoPacketSplit{header: header, audio: piggybackedAudio, payloadLen: payloadLen}, nil
			}
		}
		if v.hasDepacketizerSSRC {
			v.ssrcSwitches = satAdd(v.ssrcSwitches)
			if v.depacketizer.HoldsPartial() {
				v.ssrcSwitchPartialDropped = satAdd(v.ssrcSwitchPartialDropped)
			}
			v.depacketizer.Reset()
			v.inboundFEC.Reset()
			v.frameOrientation = frameOrientation{}
			left := v.depacketizerSSRC
			v.removeRetired(left)
			if len(v.retiredSSRCs) == retiredSSRCMemory {
				v.retiredSSRCs = append(v.retiredSSRCs[:0], v.retiredSSRCs[1:]...)
			}
			v.retiredSSRCs = append(v.retiredSSRCs, left)
		}
		v.removeRetired(header.SSRC)
		v.depacketizerSSRC = header.SSRC
		v.hasDepacketizerSSRC = true
		v.packetsSinceStreamChange = 0
		v.retiredSSRCRun = 0
		v.hasContenderSSRC = false
		v.contenderSSRC = 0
	}
	var completed []TimestampedAccessUnit
	if !held {
		v.depacketize(packet, header, payload, &completed)
	} else {
		headerLen, ok := media.RTPHeaderByteLength(packet)
		if !ok {
			headerLen = media.RTPFixedHeaderLen
		}
		plain := make([]byte, 0, headerLen+len(payloadWithAudio)+64)
		plain = append(plain, packet[:headerLen]...)
		plain = append(plain, payloadWithAudio...)
		completed = v.reassemble(v.inboundFEC.Arrive(heldAt, header.SequenceNumber, plain))
	}
	return videoPacketSplit{header: header, completed: completed, audio: piggybackedAudio, payloadLen: payloadLen}, nil
}

func (v *VideoPipeline) reassemble(packets []media.Released) []TimestampedAccessUnit {
	var completed []TimestampedAccessUnit
	for _, released := range packets {
		plain := released.Packet
		header, ok := media.ParseRTPHeader(plain)
		if !ok {
			continue
		}
		headerLen, ok := media.RTPHeaderByteLength(plain)
		if !ok {
			continue
		}
		payload := append([]byte(nil), plain[headerLen:]...)
		mediaPart, audio, split := media.SplitWhatsAppAudioPiggyback(plain, payload)
		if split {
			payload = mediaPart
			if released.Rebuilt {
				v.recoveredAudio = append(v.recoveredAudio, audio)
			}
		}
		v.depacketize(plain, header, payload, &completed)
	}
	return completed
}

func (v *VideoPipeline) depacketize(packet []byte, header media.RTPHeader, payload []byte, completed *[]TimestampedAccessUnit) {
	offset, hasOffset := media.ParseWhatsAppMediaTimeOffset(packet)
	ts, au, ok := v.depacketizer.PushWithTimeOffset(header.SequenceNumber, header.Timestamp, offset, hasOffset, payload, header.Marker)
	previous := v.frameOrientation
	if picture, has := v.depacketizer.LastPacketTimestamp(); has {
		var rotation optRotation
		if info, hasInfo := media.ParseWhatsAppMediaFrameInfo(packet); hasInfo {
			rotation = optRotation{value: info & 3, ok: true}
		}
		current := v.frameOrientation
		switch {
		case current.set && current.timestamp == picture:
			if rotation.ok {
				v.frameOrientation.rotation = rotation
				v.frameOrientationExplicit = true
				v.inheritFrameOrientation = true
			}
		case current.set && int32(picture-current.timestamp) <= 0:
		default:
			v.frameOrientationExplicit = rotation.ok
			if !rotation.ok && v.inheritFrameOrientation && current.set {
				rotation = current.rotation
			}
			v.inheritFrameOrientation = true
			v.frameOrientation = frameOrientation{set: true, timestamp: picture, rotation: rotation}
		}
	}
	for ok {
		var rotation optRotation
		if v.frameOrientation.set && v.frameOrientation.timestamp == ts {
			rotation = v.frameOrientation.rotation
		} else if previous.set && previous.timestamp == ts {
			rotation = previous.rotation
		}
		*completed = append(*completed, TimestampedAccessUnit{Timestamp: ts, Data: au, Orientation: rotation.value, HasOrientation: rotation.ok})
		ts, au, ok = v.depacketizer.PopReady()
	}
}
