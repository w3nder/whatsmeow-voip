package stats

const (
	HealthTickMS           Millis = 500
	SilentWindowMS         Millis = 2_000
	SilentWindowMinPackets uint32 = 12
	StallAfterMS           Millis = 3_000
	RealarmMS              Millis = 10_000
	CodecFlapLimit         uint16 = 4
)

type AudioHealthAlarmKind uint8

const (
	AlarmSilent AudioHealthAlarmKind = iota + 1
	AlarmStalled
)

type AudioHealthAlarm struct {
	Kind           AudioHealthAlarmKind
	SilentForMS    Millis
	RTPReceived    uint32
	FramesProduced uint32
	DominantReason AudioSilenceReason
}

type AudioHealthWatch struct {
	startedAt      Millis
	deadline       Millis
	windowStart    Millis
	windowRTP      uint32
	windowProduced uint32
	totalArrivals  uint32
	lastArrival    Millis
	windowStats    MediaStats
	silentSince    Millis
	hasSilentSince bool
	lastAlarmAt    Millis
	hasLastAlarm   bool
	stallReported  bool
}

func NewAudioHealthWatch() *AudioHealthWatch {
	return &AudioHealthWatch{
		startedAt:   Never,
		deadline:    Never,
		lastArrival: Never,
	}
}

func (w *AudioHealthWatch) MediaStarted(now Millis) {
	if w.startedAt != Never {
		return
	}
	w.startedAt = now
	w.windowStart = now
	w.deadline = SatAdd64(now, HealthTickMS)
}

func (w *AudioHealthWatch) Deadline() Millis {
	return w.deadline
}

func (w *AudioHealthWatch) OnRTP(now Millis) {
	w.windowRTP = SatAdd32(w.windowRTP, 1)
	w.totalArrivals = SatAdd32(w.totalArrivals, 1)
	w.lastArrival = now
	w.stallReported = false
}

func (w *AudioHealthWatch) OnAudioProduced() {
	w.windowProduced = SatAdd32(w.windowProduced, 1)
}

func (w *AudioHealthWatch) Poll(now Millis, stats *MediaStats) (AudioHealthAlarm, bool) {
	if w.startedAt == Never || now < w.deadline {
		return AudioHealthAlarm{}, false
	}
	w.deadline = SatAdd64(now, HealthTickMS)

	quietSince := w.lastArrival
	if quietSince == Never {
		quietSince = w.startedAt
	}
	elapsed := SatSub64(now, quietSince)
	if !w.stallReported && elapsed >= StallAfterMS {
		w.stallReported = true
		return AudioHealthAlarm{Kind: AlarmStalled, SilentForMS: elapsed}, true
	}
	if w.totalArrivals == 0 {
		return AudioHealthAlarm{}, false
	}

	if SatSub64(now, w.windowStart) < SilentWindowMS {
		return AudioHealthAlarm{}, false
	}
	rtp, produced := w.windowRTP, w.windowProduced
	windowBegan := w.windowStart
	windowOpenedAt := w.windowStats
	w.windowStart = now
	w.windowRTP = 0
	w.windowProduced = 0
	w.windowStats = *stats

	if produced > 0 || rtp < SilentWindowMinPackets {
		w.hasSilentSince = false
		w.hasLastAlarm = false
		return AudioHealthAlarm{}, false
	}

	if !w.hasSilentSince {
		w.silentSince = windowBegan
		w.hasSilentSince = true
	}
	silentFor := SatSub64(now, w.silentSince)
	if w.hasLastAlarm && SatSub64(now, w.lastAlarmAt) < RealarmMS {
		return AudioHealthAlarm{}, false
	}
	w.lastAlarmAt = now
	w.hasLastAlarm = true
	delta := windowDelta(stats, &windowOpenedAt)
	return AudioHealthAlarm{
		Kind:           AlarmSilent,
		SilentForMS:    silentFor,
		RTPReceived:    rtp,
		FramesProduced: produced,
		DominantReason: dominantReason(&delta),
	}, true
}

func windowDelta(now, then *MediaStats) MediaStats {
	return MediaStats{
		RTPReceived:                     SatSub32(now.RTPReceived, then.RTPReceived),
		RTPPayloadTypeUnexpected:        SatSub32(now.RTPPayloadTypeUnexpected, then.RTPPayloadTypeUnexpected),
		SRTPUnprotectFailed:             SatSub32(now.SRTPUnprotectFailed, then.SRTPUnprotectFailed),
		SFrameDecryptFailed:             SatSub32(now.SFrameDecryptFailed, then.SFrameDecryptFailed),
		AudioFramesDecoded:              SatSub32(now.AudioFramesDecoded, then.AudioFramesDecoded),
		AudioFramesDelivered:            SatSub32(now.AudioFramesDelivered, then.AudioFramesDelivered),
		AudioFramesConcealed:            SatSub32(now.AudioFramesConcealed, then.AudioFramesConcealed),
		MLowOffPointDropped:             SatSub32(now.MLowOffPointDropped, then.MLowOffPointDropped),
		MLowInactiveOrSID:               SatSub32(now.MLowInactiveOrSID, then.MLowInactiveOrSID),
		ForeignFramesDecoded:            SatSub32(now.ForeignFramesDecoded, then.ForeignFramesDecoded),
		AudioFramesWithoutDecoder:       SatSub32(now.AudioFramesWithoutDecoder, then.AudioFramesWithoutDecoder),
		OutboundFramesWithoutEncoder:    SatSub32(now.OutboundFramesWithoutEncoder, then.OutboundFramesWithoutEncoder),
		PlayoutTrimmedSamples:           SatSub32(now.PlayoutTrimmedSamples, then.PlayoutTrimmedSamples),
		InboundPipeDropped:              SatSub32(now.InboundPipeDropped, then.InboundPipeDropped),
		AudioSinkDropped:                SatSub32(now.AudioSinkDropped, then.AudioSinkDropped),
		VideoSinkDropped:                SatSub32(now.VideoSinkDropped, then.VideoSinkDropped),
		PeerKeyframeRequests:            SatSub32(now.PeerKeyframeRequests, then.PeerKeyframeRequests),
		RelayPacketUnclassified:         SatSub32(now.RelayPacketUnclassified, then.RelayPacketUnclassified),
		ForwardingEnvelopeRejected:      SatSub32(now.ForwardingEnvelopeRejected, then.ForwardingEnvelopeRejected),
		CodecSwitches:                   now.CodecSwitches,
		VideoRTPReceived:                SatSub32(now.VideoRTPReceived, then.VideoRTPReceived),
		VideoSRTPUnprotectFailed:        SatSub32(now.VideoSRTPUnprotectFailed, then.VideoSRTPUnprotectFailed),
		PiggybackedAudioReceived:        SatSub32(now.PiggybackedAudioReceived, then.PiggybackedAudioReceived),
		AuxiliaryRTPAuthenticated:       SatSub32(now.AuxiliaryRTPAuthenticated, then.AuxiliaryRTPAuthenticated),
		LastUnexpectedPayloadType:       now.LastUnexpectedPayloadType,
		VideoRTPLost:                    SatSub32(now.VideoRTPLost, then.VideoRTPLost),
		VideoNACKRequested:              SatSub32(now.VideoNACKRequested, then.VideoNACKRequested),
		VideoRetransmitted:              SatSub32(now.VideoRetransmitted, then.VideoRetransmitted),
		VideoAccessUnitsCompleted:       SatSub32(now.VideoAccessUnitsCompleted, then.VideoAccessUnitsCompleted),
		VideoAccessUnitsWithoutMarker:   SatSub32(now.VideoAccessUnitsWithoutMarker, then.VideoAccessUnitsWithoutMarker),
		VideoAccessUnitsEmpty:           SatSub32(now.VideoAccessUnitsEmpty, then.VideoAccessUnitsEmpty),
		VideoAccessUnitsEvicted:         SatSub32(now.VideoAccessUnitsEvicted, then.VideoAccessUnitsEvicted),
		VideoRTPStaleTimestamp:          SatSub32(now.VideoRTPStaleTimestamp, then.VideoRTPStaleTimestamp),
		VideoRTPCompletedTimestamp:      SatSub32(now.VideoRTPCompletedTimestamp, then.VideoRTPCompletedTimestamp),
		VideoAccessUnitsSharedTimestamp: SatSub32(now.VideoAccessUnitsSharedTimestamp, then.VideoAccessUnitsSharedTimestamp),
		VideoFUDroppedSequenceGap:       SatSub32(now.VideoFUDroppedSequenceGap, then.VideoFUDroppedSequenceGap),
		VideoFUDroppedTimestampBoundary: SatSub32(now.VideoFUDroppedTimestampBoundary, then.VideoFUDroppedTimestampBoundary),
		VideoFUDroppedUnterminated:      SatSub32(now.VideoFUDroppedUnterminated, then.VideoFUDroppedUnterminated),
		VideoFUOrphanFragments:          SatSub32(now.VideoFUOrphanFragments, then.VideoFUOrphanFragments),
		VideoNALOversizeDropped:         SatSub32(now.VideoNALOversizeDropped, then.VideoNALOversizeDropped),
		VideoPayloadUnusable:            SatSub32(now.VideoPayloadUnusable, then.VideoPayloadUnusable),
		VideoSSRCSwitches:               SatSub32(now.VideoSSRCSwitches, then.VideoSSRCSwitches),
		VideoSSRCSwitchPartialDropped:   SatSub32(now.VideoSSRCSwitchPartialDropped, then.VideoSSRCSwitchPartialDropped),
		VideoRetiredSSRCIgnored:         SatSub32(now.VideoRetiredSSRCIgnored, then.VideoRetiredSSRCIgnored),
		VideoFECRepairsReceived:         SatSub32(now.VideoFECRepairsReceived, then.VideoFECRepairsReceived),
		VideoFECRecovered:               SatSub32(now.VideoFECRecovered, then.VideoFECRecovered),
		VideoFECParityMatched:           SatSub32(now.VideoFECParityMatched, then.VideoFECParityMatched),
		VideoFECParityMismatched:        SatSub32(now.VideoFECParityMismatched, then.VideoFECParityMismatched),
		VideoFECInsufficient:            SatSub32(now.VideoFECInsufficient, then.VideoFECInsufficient),
		VideoFECLate:                    SatSub32(now.VideoFECLate, then.VideoFECLate),
		VideoFECRejected:                SatSub32(now.VideoFECRejected, then.VideoFECRejected),
		VideoGapsSkipped:                SatSub32(now.VideoGapsSkipped, then.VideoGapsSkipped),
		VideoPacketsSkipped:             SatSub32(now.VideoPacketsSkipped, then.VideoPacketsSkipped),
		VideoPacketsLate:                SatSub32(now.VideoPacketsLate, then.VideoPacketsLate),
		VideoFECSent:                    SatSub32(now.VideoFECSent, then.VideoFECSent),
		VideoFECBytesSent:               SatSub64(now.VideoFECBytesSent, then.VideoFECBytesSent),
	}
}

func dominantReason(s *MediaStats) AudioSilenceReason {
	if s.AudioFramesWithoutDecoder > 0 {
		return NoDecoderForNegotiatedCodec
	}
	if s.SRTPUnprotectFailed > s.RTPReceived {
		return AuthenticationFailing
	}
	if s.SFrameDecryptFailed > 0 {
		return AuthenticationFailing
	}
	if s.RTPPayloadTypeUnexpected > s.RTPReceived {
		return UnexpectedPayloadType
	}
	if s.CodecSwitches >= CodecFlapLimit {
		return CodecFlapping
	}
	if s.MLowOffPointDropped > 0 || s.AudioFramesConcealed > 0 {
		return CodecRejectingFrames
	}
	return SilenceUnknown
}
