package engine

import (
	"bytes"
	"encoding/binary"

	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/mlow"
	"github.com/w3nder/whatsmeow-voip/sframe"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/stun"
)

const (
	keepaliveMS                        stats.Millis = 1000
	rtcpMS                             stats.Millis = 1500
	minPeerKeyframeIntervalMS          stats.Millis = 1000
	minImmediatePeerKeyframeIntervalMS stats.Millis = 200
	allocateTimeoutMS                  stats.Millis = 10_000
	PlayoutMS                          stats.Millis = 20
	appDataRetransmitMS                stats.Millis = 50
	appDataRetransmitCount             uint8        = 10
	maxPendingReactions                             = 64
	playoutDrain                                    = 320
	opusFrameSamps60ms                              = 960
	playoutCap                                      = 6400
	playoutHeadroom                                 = 4480
	playoutTarget                                   = 1920
	maxPrimeTicks                      uint32       = 10
	micFrameSamples                                 = 960
	mlowEncodedCapacity                             = 513
	maxInvalidAudioWarnings            uint8        = 3
	sentVideoHistory                                = 512
	maxVideoResends                    uint8        = 2
)

var mlowDTXCNG = [1]byte{0x90}

func playoutBounds(packetSamps int) (int, int) {
	target := max(playoutTarget, satMulInt(packetSamps, 2))
	return target, max(playoutCap, target+playoutHeadroom)
}

func satMulInt(a, b int) int {
	if a > 0 && a > int(^uint(0)>>1)/b {
		return int(^uint(0) >> 1)
	}
	return a * b
}

func effectivePlayoutCap(current, packetSamps, queued int) int {
	_, want := playoutBounds(packetSamps)
	if want >= current || queued <= want {
		return want
	}
	step := max(packetSamps, 1)
	reduced := current - step
	if reduced < 0 {
		reduced = 0
	}
	return max(reduced, want)
}

func translateEncodedForActiveFormat(m *mediaState, payload []byte) ([]byte, bool) {
	escapeSource := m.audio.Format.Codec == media.AudioCodecOpus && m.audio.Format.RTPProfile == media.AudioRTPProfileMLOW
	if !escapeSource {
		return nil, false
	}
	sibling, ok := m.audio.Format.SiblingFor(media.AudioCodecOpus)
	if !ok || m.activeFormat != sibling {
		return nil, false
	}
	translated := append([]byte(nil), payload...)
	if err := DepacketizeOpusFromMLOW(translated); err != nil {
		return nil, false
	}
	return translated, true
}

func observeCodecContent(m *mediaState, payload []byte) (media.AudioCodec, bool) {
	span, hasSpan := m.audioReception.FrameSpan()
	return m.codecProbe.Observe(payload, m.activeFormat.Codec, span, hasSpan, m.activeFormat.RTPClockRate, m.audio.Format.RTPTimestampStep)
}

func observeGroupCodecContent(group *groupEngineState, participant *ParticipantMedia, format media.AudioFormat, classified media.AudioCodec) (media.AudioCodec, bool) {
	var span uint32
	var hasSpan bool
	if reception, ok := group.audioReception[participant.ParticipantID]; ok {
		span, hasSpan = reception.FrameSpan()
	}
	probe, ok := group.codecProbes[participant.ParticipantID]
	if !ok {
		probe = &media.InboundCodecProbe{}
		group.codecProbes[participant.ParticipantID] = probe
	}
	verdict, ok := probe.Observe(participant.Payload, classified, span, hasSpan, format.RTPClockRate, format.RTPTimestampStep)
	if !ok {
		return 0, false
	}
	group.foreignParticipants[participant.ParticipantID] = struct{}{}
	return verdict, true
}

type mediaState struct {
	pipe                 *MediaPipeline
	audio                AudioConfig
	activeFormat         media.AudioFormat
	audioReception       media.RTPReceptionStats
	callKey              []byte
	selfLID              string
	recvPeerLID          string
	warpMITagLen         int
	videoTSStride        uint32
	video                *videoPlaneState
	codecProbe           media.InboundCodecProbe
	foreignAudio         ForeignAudioCodec
	foreignPCM           []int16
	foreignEncoded       []byte
	audioRTCPAnnounced   bool
	audioTxInvalidStreak uint8
	sframe               *sframe.Session
	sframeAuthenticated  bool
	pcm                  *pcmAudioState
	playoutDeadline      stats.Millis
}

type pcmAudioState struct {
	encoder           *mlow.Encoder
	decoder           *mlow.Decoder
	encoded           []byte
	jitter            []int16
	priming           bool
	lastPacketDecoded bool
	primingTicks      uint32
	packetSamps       int
	playoutCap        int
}

func newPCMAudioState() *pcmAudioState {
	_, ceiling := playoutBounds(opusFrameSamps60ms)
	return &pcmAudioState{
		encoder:     mlow.NewEncoder(),
		decoder:     mlow.NewDecoder(),
		encoded:     make([]byte, 0, mlowEncodedCapacity),
		priming:     true,
		packetSamps: opusFrameSamps60ms,
		playoutCap:  ceiling,
	}
}

type ssrcDeadline struct {
	ssrc     uint32
	deadline stats.Millis
}

type ssrcSequence struct {
	ssrc     uint32
	sequence uint16
}

type videoPlaneState struct {
	pipe                   *VideoPipeline
	reception              media.RTPReceptionStats
	active                 bool
	sendGated              bool
	keyframeRequired       bool
	peerKeyframeAskedAt    ssrcDeadline
	hasPeerKeyframeAskedAt bool
	keyframeAnnounced      bool
	inboundExpected        ssrcSequence
	hasInboundExpected     bool
	peerKeyframePending    ssrcDeadline
	hasPeerKeyframePending bool
	inboundGapTimestamp    uint32
	hasInboundGapTimestamp bool
	sent                   sentVideoHistoryState
}

type sentVideoPacket struct {
	sequence uint16
	packet   []byte
	resends  uint8
}

type sentVideoHistoryState struct {
	packets []sentVideoPacket
}

func (h *sentVideoHistoryState) record(packet []byte) {
	if len(packet) < 4 {
		return
	}
	sequence := binary.BigEndian.Uint16(packet[2:4])
	if len(h.packets) == sentVideoHistory {
		h.packets = append(h.packets[:0], h.packets[1:]...)
	}
	h.packets = append(h.packets, sentVideoPacket{sequence: sequence, packet: packet})
}

func (h *sentVideoHistoryState) replace(original, stamped []byte) {
	if len(h.packets) == 0 || len(original) < 4 {
		return
	}
	first := h.packets[0].sequence
	sequence := binary.BigEndian.Uint16(original[2:4])
	index := int(sequence - first)
	if index >= len(h.packets) {
		return
	}
	entry := &h.packets[index]
	if entry.sequence == sequence && bytes.Equal(entry.packet, original) {
		entry.packet = stamped
	}
}

func (h *sentVideoHistoryState) resend(sequence uint16) ([]byte, bool) {
	if len(h.packets) == 0 {
		return nil, false
	}
	first := h.packets[0].sequence
	index := int(sequence - first)
	if index >= len(h.packets) {
		return nil, false
	}
	entry := &h.packets[index]
	if entry.sequence != sequence || entry.resends >= maxVideoResends {
		return nil, false
	}
	entry.resends++
	return entry.packet, true
}

func nackedVideoSequences(feedback []media.RTCPFeedback, videoSSRC uint32) []uint16 {
	var sequences []uint16
	for _, item := range feedback {
		if item.PacketType != media.RTCPPTRTPFB || item.Fmt != 1 || item.MediaSSRC != videoSSRC {
			continue
		}
		for i := 0; i+4 <= len(item.FCI); i += 4 {
			row := item.FCI[i : i+4]
			first := binary.BigEndian.Uint16(row[0:2])
			following := binary.BigEndian.Uint16(row[2:4])
			sequences = append(sequences, first)
			for bit := uint16(0); bit < 16; bit++ {
				if following&(1<<bit) != 0 {
					sequences = append(sequences, first+bit+1)
				}
			}
		}
	}
	return sequences
}

func requestsKeyframe(feedback []media.RTCPFeedback, videoSSRC uint32) bool {
	var target [4]byte
	binary.BigEndian.PutUint32(target[:], videoSSRC)
	for _, item := range feedback {
		if item.PacketType != media.RTCPPTPSFB {
			continue
		}
		switch item.Fmt {
		case 1:
			if item.MediaSSRC == videoSSRC {
				return true
			}
		case 4:
			if item.MediaSSRC == videoSSRC {
				return true
			}
			for i := 0; i+8 <= len(item.FCI); i += 8 {
				if bytes.Equal(item.FCI[i:i+4], target[:]) {
					return true
				}
			}
		}
	}
	return false
}

func (v *videoPlaneState) forgetInboundStream() {
	v.pipe.resetReassembly()
	v.clearInboundRate()
}

func (v *videoPlaneState) clearInboundRate() {
	v.hasPeerKeyframeAskedAt = false
	v.peerKeyframeAskedAt = ssrcDeadline{}
	v.hasInboundExpected = false
	v.inboundExpected = ssrcSequence{}
	v.hasPeerKeyframePending = false
	v.peerKeyframePending = ssrcDeadline{}
	v.hasInboundGapTimestamp = false
	v.inboundGapTimestamp = 0
}

func (v *videoPlaneState) missingBefore(ssrc uint32, sequence uint16) uint16 {
	inbound, ok := v.pipe.inboundSSRC()
	if !ok || inbound != ssrc {
		return 0
	}
	var missing uint16
	if v.hasInboundExpected && v.inboundExpected.ssrc == ssrc {
		ahead := sequence - v.inboundExpected.sequence
		if ahead >= 0x8000 {
			return 0
		}
		missing = ahead
	} else {
		v.hasPeerKeyframePending = false
		v.peerKeyframePending = ssrcDeadline{}
		v.hasInboundGapTimestamp = false
		v.inboundGapTimestamp = 0
	}
	v.inboundExpected = ssrcSequence{ssrc: ssrc, sequence: sequence + 1}
	v.hasInboundExpected = true
	return missing
}

func (v *videoPlaneState) inboundMatches(ssrc uint32) bool {
	inbound, ok := v.pipe.inboundSSRC()
	return ok && inbound == ssrc
}

func deviceOrientationAsFrameRotation(deviceOrientation uint8) uint8 {
	return (-deviceOrientation) & 0x03
}

func playOutVideo(outbox *[]Output, v *videoPlaneState, completed []TimestampedAccessUnit, peerOrientation uint8) {
	for _, unit := range completed {
		keyframe := h264.AuIsKeyframe(unit.Data)
		if keyframe && h264.AuHasIDR(unit.Data) && (!v.hasInboundGapTimestamp || int32(unit.Timestamp-v.inboundGapTimestamp) > 0) {
			v.hasPeerKeyframePending = false
			v.peerKeyframePending = ssrcDeadline{}
			v.hasInboundGapTimestamp = false
			v.inboundGapTimestamp = 0
		}
		orientation := deviceOrientationAsFrameRotation(peerOrientation)
		if unit.HasOrientation {
			orientation = unit.Orientation
		}
		*outbox = append(*outbox, VideoPlayoutOutput{Frame: h264.VideoFrame{
			Data:        unit.Data,
			Keyframe:    keyframe,
			Orientation: orientation,
			Timestamp:   unit.Timestamp,
		}})
	}
}

func foldVideoReassembly(s *stats.MediaStats, r *VideoReassemblyStats) {
	d := &r.Depacketizer
	add := func(total *uint32, delta uint32) {
		*total = stats.SatAdd32(*total, delta)
	}
	add(&s.VideoAccessUnitsCompleted, d.AccessUnitsCompleted)
	add(&s.VideoAccessUnitsWithoutMarker, d.AccessUnitsWithoutMarker)
	add(&s.VideoAccessUnitsEmpty, d.AccessUnitsEmpty)
	add(&s.VideoAccessUnitsEvicted, d.AccessUnitsEvicted)
	add(&s.VideoRTPStaleTimestamp, d.PacketsStaleTimestamp)
	add(&s.VideoRTPCompletedTimestamp, d.PacketsCompletedTimestamp)
	add(&s.VideoAccessUnitsSharedTimestamp, d.AccessUnitsSharedTimestamp)
	add(&s.VideoFUDroppedSequenceGap, d.FuDroppedSequenceGap)
	add(&s.VideoFUDroppedTimestampBoundary, d.FuDroppedTimestampBoundary)
	add(&s.VideoFUDroppedUnterminated, d.FuDroppedUnterminated)
	add(&s.VideoFUOrphanFragments, d.FuOrphanFragments)
	add(&s.VideoNALOversizeDropped, d.NalOversizeDropped)
	add(&s.VideoPayloadUnusable, d.PayloadUnusable)
	add(&s.VideoSSRCSwitches, r.SSRCSwitches)
	add(&s.VideoSSRCSwitchPartialDropped, r.SSRCSwitchPartialDropped)
	add(&s.VideoRetiredSSRCIgnored, r.RetiredSSRCIgnored)
	add(&s.VideoFECRepairsReceived, r.FEC.RepairsReceived)
	add(&s.VideoFECRecovered, r.FEC.PacketsRecovered)
	add(&s.VideoFECParityMatched, r.FEC.ParityMatched)
	add(&s.VideoFECParityMismatched, r.FEC.ParityMismatched)
	add(&s.VideoFECInsufficient, r.FEC.RepairsInsufficient)
	add(&s.VideoFECLate, r.FEC.RepairsLate)
	add(&s.VideoFECRejected, r.FEC.RecoveredRejected)
	add(&s.VideoGapsSkipped, r.FEC.GapsSkipped)
	add(&s.VideoPacketsSkipped, r.FEC.PacketsSkipped)
	add(&s.VideoPacketsLate, r.FEC.PacketsLate)
}

func makeVideoPlane(callID string, callKey []byte, selfLID, recvPeerLID string, warpMITagLen int, tsStride uint32, cname [media.WhatsAppRTCPCNAMELen]byte) (*videoPlaneState, bool) {
	videoSSRC := stun.DeriveVideoParticipantSSRC(callID, stun.FormatE2ESRTPParticipantID(selfLID))
	pipe, ok := newVideoPipelineWithRTCPCNAME(VideoPipelineParams{
		CallKey:      callKey,
		SelfLID:      selfLID,
		PeerLID:      recvPeerLID,
		SSRC:         videoSSRC,
		TSStride:     tsStride,
		WarpMITagLen: warpMITagLen,
	}, cname)
	if !ok {
		return nil, false
	}
	return &videoPlaneState{
		pipe:             pipe,
		active:           true,
		keyframeRequired: true,
	}, true
}

func nextTick(deadline, now, interval stats.Millis) stats.Millis {
	stepped := deadline + interval
	if stepped <= now {
		return now + interval
	}
	return stepped
}

func drainFront(jitter []int16, n int) []int16 {
	if n <= 0 {
		return jitter
	}
	remaining := copy(jitter, jitter[n:])
	return jitter[:remaining]
}

func drainPlayout(jitter *[]int16, priming *bool, primingTicks *uint32, packetSamps, ceiling int) []int16 {
	target, _ := playoutBounds(packetSamps)
	if len(*jitter) > ceiling {
		*jitter = drainFront(*jitter, len(*jitter)-ceiling)
	}
	if *priming {
		reachedTarget := len(*jitter) >= target
		timedOut := *primingTicks >= maxPrimeTicks && len(*jitter) != 0
		if reachedTarget || timedOut {
			*priming = false
			*primingTicks = 0
		} else {
			if len(*jitter) == 0 {
				*primingTicks = 0
			} else {
				*primingTicks++
			}
			return make([]int16, playoutDrain)
		}
	}
	take := min(len(*jitter), playoutDrain)
	frame := make([]int16, playoutDrain)
	copy(frame, (*jitter)[:take])
	*jitter = drainFront(*jitter, take)
	if take < playoutDrain {
		*priming = true
		*primingTicks = 0
	}
	return frame
}

func pcmSampleFromFloat(s float32) int16 {
	v := s * 32767.0
	if v != v {
		return 0
	}
	if v < -32768.0 {
		v = -32768.0
	}
	if v > 32767.0 {
		v = 32767.0
	}
	return int16(v)
}
