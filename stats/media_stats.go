package stats

import "math"

type Millis = uint64

const Never Millis = math.MaxUint64

type MediaSilenceReason uint8

const (
	NoDecoderForNegotiatedCodec MediaSilenceReason = iota
	AuthenticationFailing
	UnexpectedPayloadType
	CodecRejectingFrames
	CodecFlapping
	SilenceUnknown
)

func (r MediaSilenceReason) String() string {
	switch r {
	case NoDecoderForNegotiatedCodec:
		return "NoDecoderForNegotiatedCodec"
	case AuthenticationFailing:
		return "AuthenticationFailing"
	case UnexpectedPayloadType:
		return "UnexpectedPayloadType"
	case CodecRejectingFrames:
		return "CodecRejectingFrames"
	case CodecFlapping:
		return "CodecFlapping"
	default:
		return "Unknown"
	}
}

type AudioSilenceReason = MediaSilenceReason

type MediaStats struct {
	RTPReceived                     uint32
	RTPPayloadTypeUnexpected        uint32
	SRTPUnprotectFailed             uint32
	SFrameDecryptFailed             uint32
	AudioFramesDecoded              uint32
	AudioFramesDelivered            uint32
	AudioFramesConcealed            uint32
	MLowOffPointDropped             uint32
	MLowInactiveOrSID               uint32
	ForeignFramesDecoded            uint32
	AudioFramesWithoutDecoder       uint32
	OutboundFramesWithoutEncoder    uint32
	PlayoutTrimmedSamples           uint32
	InboundPipeDropped              uint32
	AudioSinkDropped                uint32
	VideoSinkDropped                uint32
	PeerKeyframeRequests            uint32
	RelayPacketUnclassified         uint32
	ForwardingEnvelopeRejected      uint32
	CodecSwitches                   uint16
	VideoRTPReceived                uint32
	VideoSRTPUnprotectFailed        uint32
	PiggybackedAudioReceived        uint32
	AuxiliaryRTPAuthenticated       uint32
	LastUnexpectedPayloadType       uint8
	VideoRTPLost                    uint32
	VideoNACKRequested              uint32
	VideoRetransmitted              uint32
	VideoAccessUnitsCompleted       uint32
	VideoAccessUnitsWithoutMarker   uint32
	VideoAccessUnitsEmpty           uint32
	VideoAccessUnitsEvicted         uint32
	VideoRTPStaleTimestamp          uint32
	VideoRTPCompletedTimestamp      uint32
	VideoAccessUnitsSharedTimestamp uint32
	VideoFUDroppedSequenceGap       uint32
	VideoFUDroppedTimestampBoundary uint32
	VideoFUDroppedUnterminated      uint32
	VideoFUOrphanFragments          uint32
	VideoNALOversizeDropped         uint32
	VideoPayloadUnusable            uint32
	VideoSSRCSwitches               uint32
	VideoSSRCSwitchPartialDropped   uint32
	VideoRetiredSSRCIgnored         uint32
	VideoFECRepairsReceived         uint32
	VideoFECRecovered               uint32
	VideoFECParityMatched           uint32
	VideoFECParityMismatched        uint32
	VideoFECInsufficient            uint32
	VideoFECLate                    uint32
	VideoFECRejected                uint32
	VideoGapsSkipped                uint32
	VideoPacketsSkipped             uint32
	VideoPacketsLate                uint32
	VideoFECSent                    uint32
	VideoFECBytesSent               uint64
}

type CallMediaStats = MediaStats

func (s MediaStats) AudioProduced() uint32 {
	return SatAdd32(SatAdd32(s.AudioFramesDecoded, s.AudioFramesDelivered), s.ForeignFramesDecoded)
}

func SatAdd32(a, b uint32) uint32 {
	c := a + b
	if c < a {
		return math.MaxUint32
	}
	return c
}

func SatSub32(a, b uint32) uint32 {
	if b > a {
		return 0
	}
	return a - b
}

func SatAdd64(a, b uint64) uint64 {
	c := a + b
	if c < a {
		return math.MaxUint64
	}
	return c
}

func SatSub64(a, b uint64) uint64 {
	if b > a {
		return 0
	}
	return a - b
}
