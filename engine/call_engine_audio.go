package engine

import (
	"net/netip"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/appdata"
	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/mlow"
	"github.com/w3nder/whatsmeow-voip/opuspkt"
	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/sframe"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/stun"
)

func (m *mediaState) trimJitter(s *stats.MediaStats) {
	pcm := m.pcm
	pcm.playoutCap = effectivePlayoutCap(pcm.playoutCap, pcm.packetSamps, len(pcm.jitter))
	if len(pcm.jitter) > pcm.playoutCap {
		dropN := len(pcm.jitter) - pcm.playoutCap
		pcm.jitter = drainFront(pcm.jitter, dropN)
		s.PlayoutTrimmedSamples = stats.SatAdd32(s.PlayoutTrimmedSamples, uint32(dropN))
	}
}

func (e *CallEngine) onAudioRTP(now stats.Millis, header media.RTPHeader, payload []byte, payloadLen int) {
	var probeVerdict media.AudioCodec
	hasProbeVerdict := false
	m := e.media
	if m == nil {
		return
	}
	e.mediaStats.RTPReceived = stats.SatAdd32(e.mediaStats.RTPReceived, 1)
	if ssrc, ok := m.audioReception.SSRC(); !ok || ssrc != header.SSRC {
		m.codecProbe.StreamRestarted()
	}
	m.audioReception.Observe(header.SSRC, header.SequenceNumber, header.Timestamp, now, m.audio.Format.RTPClockRate)
	m.audioReception.CountPayload(header.SSRC, payloadLen)
	unauthenticated := false
	encoded := payload
	if m.sframe != nil {
		plain, outcome := m.sframe.Decrypt(payload)
		switch {
		case outcome == sframe.Decrypted:
			m.sframeAuthenticated = true
			encoded = plain
		case outcome == sframe.AuthFailed && m.sframeAuthenticated:
			e.mediaStats.SFrameDecryptFailed = stats.SatAdd32(e.mediaStats.SFrameDecryptFailed, 1)
			unauthenticated = true
		}
	}
	codec := InboundCodec(m.activeFormat, header.PayloadType, encoded)
	if m.audio.IO == media.AudioIOPCM && !unauthenticated && codec == media.AudioCodecOpus && m.activeFormat.Codec == media.AudioCodecMLOW && !PayloadIsMLOWEscape(m.activeFormat, encoded) {
		probeVerdict, hasProbeVerdict = observeCodecContent(m, encoded)
	}
	if m.audio.IO == media.AudioIOPCM && codec == media.AudioCodecOpus {
		if foreign := m.foreignAudio; foreign != nil {
			m.foreignPCM = m.foreignPCM[:0]
			if PayloadIsMLOWEscape(m.activeFormat, encoded) {
				if err := DepacketizeOpusFromMLOW(encoded); err != nil {
					e.logDebug("voip: malformed MLOW Opus escape", "error", err)
					e.mediaStats.AudioFramesConcealed = stats.SatAdd32(e.mediaStats.AudioFramesConcealed, 1)
					return
				}
			}
			samples := int(m.activeFormat.SamplesPerFrame)
			if shape, ok := opuspkt.ParseShape(encoded); ok {
				if total, ok := shape.TotalSamples(m.activeFormat.RTPClockRate); ok {
					samples = int(total)
				}
			}
			decodedOK := false
			decoded, err := foreign.Decode(encoded, m.foreignPCM[:0])
			if err == nil {
				m.foreignPCM = decoded
				decodedOK = true
				if !unauthenticated {
					e.mediaStats.ForeignFramesDecoded = stats.SatAdd32(e.mediaStats.ForeignFramesDecoded, 1)
					e.health.OnAudioProduced()
				}
			} else {
				e.logDebug("voip: foreign audio decode failed", "error", err)
				m.foreignPCM = foreign.Conceal(samples, m.foreignPCM[:0])
				e.mediaStats.AudioFramesConcealed = stats.SatAdd32(e.mediaStats.AudioFramesConcealed, 1)
			}
			if pcm := m.pcm; pcm != nil {
				pcm.packetSamps = max(samples, 1)
				pcm.lastPacketDecoded = decodedOK
				pcm.jitter = append(pcm.jitter, m.foreignPCM...)
				m.trimJitter(&e.mediaStats)
			}
			e.applyCodecVerdict(probeVerdict, hasProbeVerdict)
			return
		}
		e.mediaStats.AudioFramesWithoutDecoder = stats.SatAdd32(e.mediaStats.AudioFramesWithoutDecoder, 1)
		e.pushEvent(ForeignAudioEvent{Data: encoded})
		e.applyCodecVerdict(probeVerdict, hasProbeVerdict)
		return
	}
	if m.audio.IO == media.AudioIOEncoded {
		var verdict media.AudioCodec
		hasVerdict := false
		if !unauthenticated {
			verdict, hasVerdict = observeCodecContent(m, encoded)
		}
		nativeNow := codec == media.AudioCodecOpus && !PayloadIsMLOWEscape(m.activeFormat, encoded)
		frameCodec := codec
		activeFormat := m.activeFormat
		candidate, hasCandidate := verdict, hasVerdict
		if !hasCandidate && nativeNow {
			candidate, hasCandidate = media.AudioCodecOpus, true
		}
		if hasCandidate {
			if format, ok := m.activeFormat.SiblingFor(candidate); ok {
				frameCodec = candidate
				activeFormat = format
			}
		}
		if !unauthenticated {
			e.mediaStats.AudioFramesDelivered = stats.SatAdd32(e.mediaStats.AudioFramesDelivered, 1)
			e.health.OnAudioProduced()
		}
		e.push(EncodedAudioOutput{Frame: EncodedAudioFrame{
			Format:         activeFormat,
			Codec:          frameCodec,
			Data:           encoded,
			PayloadType:    header.PayloadType,
			SequenceNumber: header.SequenceNumber,
			Timestamp:      header.Timestamp,
			Marker:         header.Marker,
		}})
		e.applyCodecVerdict(verdict, hasVerdict)
		return
	}
	pcm := m.pcm
	if pcm == nil {
		return
	}
	redundancy := int32(0)
	if header.PayloadType == media.RTPPayloadTypeMLOWRed {
		redundancy = 1
	}
	pcm.decoder.SetRedundancy(redundancy)
	decoded := pcm.decoder.Decode(encoded)
	pcm.packetSamps = pcm.decoder.LastPacketSamps()
	for _, s := range decoded {
		pcm.jitter = append(pcm.jitter, pcmSampleFromFloat(s))
	}
	report := pcm.decoder.TakeFrameReport()
	if !unauthenticated {
		e.mediaStats.AudioFramesDecoded = stats.SatAdd32(e.mediaStats.AudioFramesDecoded, uint32(report.Decoded))
	}
	e.mediaStats.AudioFramesConcealed = stats.SatAdd32(e.mediaStats.AudioFramesConcealed, uint32(report.Concealed))
	e.mediaStats.MLowOffPointDropped = stats.SatAdd32(e.mediaStats.MLowOffPointDropped, uint32(report.OffPoint))
	e.mediaStats.MLowInactiveOrSID = stats.SatAdd32(e.mediaStats.MLowInactiveOrSID, uint32(report.InactiveOrSid))
	if !unauthenticated && (report.Decoded > 0 || report.InactiveOrSid > 0) {
		e.health.OnAudioProduced()
	}
	pcm.lastPacketDecoded = report.Decoded > 0 || report.InactiveOrSid > 0
	m.trimJitter(&e.mediaStats)
	if report.Decoded == 0 && !unauthenticated && e.media != nil {
		probeVerdict, hasProbeVerdict = observeCodecContent(e.media, encoded)
	}
	e.applyCodecVerdict(probeVerdict, hasProbeVerdict)
}

func (e *CallEngine) applyCodecVerdict(verdict media.AudioCodec, ok bool) {
	if !ok {
		return
	}
	if err := e.SwitchAudioCodec(verdict, MediaCodecDecisionContent); err != nil {
		e.logDebug("voip: inbound bytes indicate another codec, not switching", "codec", verdict, "error", err)
	}
}

func (g *groupEngineState) reception(m map[string]*media.RTPReceptionStats, participantID string) *media.RTPReceptionStats {
	reception, ok := m[participantID]
	if !ok {
		reception = &media.RTPReceptionStats{}
		m[participantID] = reception
	}
	return reception
}

func jidPtr(j types.JID) *types.JID {
	return &j
}

func (e *CallEngine) onGroupRTP(now stats.Millis, pkt []byte, wireHeader media.RTPHeader) {
	if e.media == nil {
		return
	}
	audio := e.media.audio
	if !e.groupEpochReady() {
		return
	}
	group := e.group
	if group == nil {
		return
	}
	if wireHeader.PayloadType == media.RTPPayloadTypeH264 {
		video, ok := group.registry.UnprotectVideo(pkt)
		if !ok {
			return
		}
		reception := group.reception(group.videoReception, video.ParticipantID)
		reception.Observe(video.Header.SSRC, video.Header.SequenceNumber, video.Header.Timestamp, now, media.VideoClockRate)
		reception.CountPayload(video.Header.SSRC, video.payloadLen)
		orientation, ok := group.videoOrientations[video.DeviceJID]
		if !ok {
			orientation = group.videoOrientations[video.UserJID]
		}
		for _, unit := range video.AccessUnits {
			keyframe := h264.AuIsKeyframe(unit.Data)
			if keyframe && h264.AuHasIDR(unit.Data) {
				if request, ok := group.keyframeRequests[video.ParticipantID]; ok {
					request.hasPending = false
					request.pending = 0
				}
			}
			frameOrientation := deviceOrientationAsFrameRotation(orientation)
			if unit.HasOrientation {
				frameOrientation = unit.Orientation
			}
			e.push(VideoPlayoutOutput{Frame: h264.VideoFrame{
				Data:        unit.Data,
				Keyframe:    keyframe,
				Orientation: frameOrientation,
				Sender:      jidPtr(video.UserJID),
				Device:      jidPtr(video.DeviceJID),
				Pid:         copyPID(video.PID),
				Timestamp:   unit.Timestamp,
			}})
		}
		return
	}
	if wireHeader.PayloadType == media.RTPPayloadTypeAppData {
		participant, ok := group.registry.UnprotectAppData(pkt)
		if !ok {
			return
		}
		reactions, err := appdata.DecodeReactions(participant.Payload)
		if err != nil {
			return
		}
		lastSeen, ok := group.reactionLastSeen[participant.ParticipantID]
		if !ok {
			lastSeen = &reactionWatermark{pid: copyPID(participant.PID)}
			group.reactionLastSeen[participant.ParticipantID] = lastSeen
		}
		if !equalPID(lastSeen.pid, participant.PID) {
			lastSeen.pid = copyPID(participant.PID)
			lastSeen.transactionID = 0
		}
		for _, reaction := range reactions {
			if reaction.TransactionID <= lastSeen.transactionID {
				continue
			}
			lastSeen.transactionID = reaction.TransactionID
			var emoji *string
			if reaction.Emoji != "" {
				value := reaction.Emoji
				emoji = &value
			}
			e.pushEvent(ReactionEvent{
				Participant: participant.UserJID,
				Device:      participant.DeviceJID,
				PID:         copyPID(participant.PID),
				Removed:     emoji == nil,
				Emoji:       emoji,
			})
		}
		return
	}
	if !audio.Format.AcceptsRTPPayloadType(wireHeader.PayloadType) {
		e.mediaStats.RTPPayloadTypeUnexpected = stats.SatAdd32(e.mediaStats.RTPPayloadTypeUnexpected, 1)
		e.mediaStats.LastUnexpectedPayloadType = wireHeader.PayloadType
		return
	}
	participant, err := group.registry.UnprotectAudio(pkt)
	if err != nil {
		if reject, ok := err.(GroupAudioReject); ok && reject == GroupAudioUnprotect {
			e.mediaStats.SRTPUnprotectFailed = stats.SatAdd32(e.mediaStats.SRTPUnprotectFailed, 1)
		}
		return
	}
	e.mediaStats.RTPReceived = stats.SatAdd32(e.mediaStats.RTPReceived, 1)
	if existing, ok := group.audioReception[participant.ParticipantID]; ok {
		if ssrc, ok := existing.SSRC(); ok && ssrc != participant.Header.SSRC {
			if probe, ok := group.codecProbes[participant.ParticipantID]; ok {
				probe.StreamRestarted()
			}
		}
	}
	reception := group.reception(group.audioReception, participant.ParticipantID)
	reception.Observe(participant.Header.SSRC, participant.Header.SequenceNumber, participant.Header.Timestamp, now, audio.Format.RTPClockRate)
	reception.CountPayload(participant.Header.SSRC, media.ReceivedPayloadLen(pkt, participant.Payload))
	_, promoted := group.foreignParticipants[participant.ParticipantID]
	codec := media.AudioCodecOpus
	if !promoted {
		codec = InboundCodec(audio.Format, participant.Header.PayloadType, participant.Payload)
	}
	escaped := !promoted && PayloadIsMLOWEscape(audio.Format, participant.Payload)
	if codec == media.AudioCodecOpus && !escaped {
		if _, already := group.foreignParticipants[participant.ParticipantID]; !already {
			group.foreignParticipants[participant.ParticipantID] = struct{}{}
			delete(group.decoders, participant.ParticipantID)
			group.mixer.Reset(participant.ParticipantID)
		}
	}
	frameFormat := audio.Format
	if codec == media.AudioCodecOpus && !escaped {
		if sibling, ok := audio.Format.SiblingFor(media.AudioCodecOpus); ok {
			frameFormat = sibling
		}
	}
	if audio.IO == media.AudioIOEncoded {
		frameCodec := codec
		if !promoted {
			if verdict, ok := observeGroupCodecContent(group, &participant, audio.Format, codec); ok {
				frameCodec = verdict
				if sibling, ok := audio.Format.SiblingFor(verdict); ok {
					frameFormat = sibling
				} else {
					frameFormat = audio.Format
				}
			}
		}
		e.mediaStats.AudioFramesDelivered = stats.SatAdd32(e.mediaStats.AudioFramesDelivered, 1)
		e.push(EncodedAudioOutput{Frame: EncodedAudioFrame{
			Format:         frameFormat,
			Codec:          frameCodec,
			Data:           participant.Payload,
			PayloadType:    participant.Header.PayloadType,
			SequenceNumber: participant.Header.SequenceNumber,
			Timestamp:      participant.Header.Timestamp,
			Marker:         participant.Header.Marker,
			Sender:         jidPtr(participant.UserJID),
			Device:         jidPtr(participant.DeviceJID),
			PID:            copyPID(participant.PID),
		}})
		return
	}
	if codec == media.AudioCodecOpus {
		participantID := participant.ParticipantID
		if _, ok := group.foreignDecoders[participantID]; !ok && e.foreignAudioFactory != nil {
			if created, ok := e.foreignAudioFactory.Create(); ok && created != nil {
				group.foreignDecoders[participantID] = created
			}
		}
		decoder, ok := group.foreignDecoders[participantID]
		if !ok {
			e.mediaStats.AudioFramesWithoutDecoder = stats.SatAdd32(e.mediaStats.AudioFramesWithoutDecoder, 1)
			e.pushEvent(ForeignGroupAudioEvent{Frame: EncodedAudioFrame{
				Format:         frameFormat,
				Codec:          codec,
				Data:           participant.Payload,
				PayloadType:    participant.Header.PayloadType,
				SequenceNumber: participant.Header.SequenceNumber,
				Timestamp:      participant.Header.Timestamp,
				Marker:         participant.Header.Marker,
				Sender:         jidPtr(participant.UserJID),
				Device:         jidPtr(participant.DeviceJID),
				PID:            copyPID(participant.PID),
			}})
			return
		}
		encoded := participant.Payload
		if escaped {
			if err := DepacketizeOpusFromMLOW(encoded); err != nil {
				e.logDebug("voip: malformed MLOW Opus escape from a participant", "error", err)
				e.mediaStats.AudioFramesConcealed = stats.SatAdd32(e.mediaStats.AudioFramesConcealed, 1)
				return
			}
		}
		pcm, err := decoder.Decode(encoded, nil)
		if err == nil {
			e.mediaStats.ForeignFramesDecoded = stats.SatAdd32(e.mediaStats.ForeignFramesDecoded, 1)
		} else {
			e.logDebug("voip: participant foreign audio decode failed", "error", err)
			pcm = decoder.Conceal(int(audio.Format.SamplesPerFrame), nil)
			e.mediaStats.AudioFramesConcealed = stats.SatAdd32(e.mediaStats.AudioFramesConcealed, 1)
		}
		group.mixer.Push(participantID, pcm)
		return
	}
	decoder, ok := group.decoders[participant.ParticipantID]
	if !ok {
		decoder = mlow.NewDecoder()
		group.decoders[participant.ParticipantID] = decoder
	}
	redundancy := int32(0)
	if participant.Header.PayloadType == media.RTPPayloadTypeMLOWRed {
		redundancy = 1
	}
	decoder.SetRedundancy(redundancy)
	samples := decoder.Decode(participant.Payload)
	pcm := make([]int16, len(samples))
	for i, s := range samples {
		pcm[i] = pcmSampleFromFloat(s)
	}
	report := decoder.TakeFrameReport()
	e.mediaStats.AudioFramesDecoded = stats.SatAdd32(e.mediaStats.AudioFramesDecoded, uint32(report.Decoded))
	e.mediaStats.AudioFramesConcealed = stats.SatAdd32(e.mediaStats.AudioFramesConcealed, uint32(report.Concealed))
	e.mediaStats.MLowOffPointDropped = stats.SatAdd32(e.mediaStats.MLowOffPointDropped, uint32(report.OffPoint))
	e.mediaStats.MLowInactiveOrSID = stats.SatAdd32(e.mediaStats.MLowInactiveOrSID, uint32(report.InactiveOrSid))
	if report.Decoded == 0 {
		if verdict, ok := observeGroupCodecContent(group, &participant, audio.Format, codec); ok && verdict == media.AudioCodecOpus {
			delete(group.decoders, participant.ParticipantID)
			group.mixer.Reset(participant.ParticipantID)
			pcm = pcm[:0]
		}
	}
	group.mixer.Push(participant.ParticipantID, pcm)
}

func equalPID(a, b *uint32) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (e *CallEngine) onMic(pcm []int16) {
	if !e.groupEpochReady() {
		return
	}
	m := e.media
	if m == nil || m.audio.IO != media.AudioIOPCM {
		return
	}
	if len(pcm) != micFrameSamples {
		return
	}
	if m.activeFormat.Codec == media.AudioCodecOpus {
		foreign := m.foreignAudio
		if foreign == nil {
			e.mediaStats.OutboundFramesWithoutEncoder = stats.SatAdd32(e.mediaStats.OutboundFramesWithoutEncoder, 1)
			return
		}
		encoded, err := foreign.Encode(pcm, m.foreignEncoded[:0])
		if err != nil {
			e.logDebug("voip: foreign audio encode failed", "error", err)
			e.mediaStats.OutboundFramesWithoutEncoder = stats.SatAdd32(e.mediaStats.OutboundFramesWithoutEncoder, 1)
			return
		}
		m.foreignEncoded = encoded
		e.push(TransmitOutput{Packet: m.pipe.ProtectAudio(encoded)})
		return
	}
	e.encodeMLOWFrame(pcm)
}

func (e *CallEngine) encodeMLOWFrame(pcm []int16) {
	m := e.media
	if m == nil || m.pcm == nil {
		return
	}
	state := m.pcm
	silent := true
	for _, s := range pcm {
		if s != 0 {
			silent = false
			break
		}
	}
	if silent {
		e.push(TransmitOutput{Packet: m.pipe.ProtectAudio(mlowDTXCNG[:])})
		return
	}
	encoded, err := state.encoder.EncodeInt16Into(state.encoded, pcm)
	if err != nil {
		e.mediaStats.OutboundFramesWithoutEncoder = stats.SatAdd32(e.mediaStats.OutboundFramesWithoutEncoder, 1)
		return
	}
	state.encoded = encoded
	e.push(TransmitOutput{Packet: m.pipe.ProtectAudio(state.encoded)})
}

func (e *CallEngine) onEncodedAudio(payload []byte) {
	if !e.groupEpochReady() {
		return
	}
	m := e.media
	if m == nil || m.audio.IO != media.AudioIOEncoded {
		return
	}
	if m.audio.Format != m.activeFormat {
		translated, ok := translateEncodedForActiveFormat(m, payload)
		if !ok {
			e.mediaStats.OutboundFramesWithoutEncoder = stats.SatAdd32(e.mediaStats.OutboundFramesWithoutEncoder, 1)
			return
		}
		payload = translated
	}
	if !AcceptsEncodedPayload(m.activeFormat, payload) {
		if m.audioTxInvalidStreak < maxInvalidAudioWarnings {
			if e.logger != nil {
				var toc any
				if len(payload) > 0 {
					toc = payload[0]
				}
				e.logger.Warn("voip dropping encoded audio incompatible with the negotiated RTP profile",
					"call_id", e.callID, "codec", m.activeFormat.Codec, "profile", m.activeFormat.RTPProfile, "payload_len", len(payload), "toc", toc)
			}
			m.audioTxInvalidStreak++
		}
		return
	}
	m.audioTxInvalidStreak = 0
	e.push(TransmitOutput{Packet: m.pipe.ProtectAudio(payload)})
}

func (e *CallEngine) onVideoAt(au []byte, timestamp uint32, now stats.Millis, captured stats.Millis, hasCaptured bool) {
	if e.media != nil && e.media.video != nil {
		video := e.media.video
		if video.active && !video.sendGated && !video.pipe.setVideoTimestamp(timestamp) {
			return
		}
	}
	e.onVideo(au, now, captured, hasCaptured)
}

func (e *CallEngine) onVideo(au []byte, now stats.Millis, captured stats.Millis, hasCaptured bool) {
	if !e.groupEpochReady() {
		if e.media != nil && e.media.video != nil && e.media.video.keyframeRequired && h264.AuHasIDR(au) {
			e.media.video.keyframeAnnounced = false
		}
		return
	}
	if e.group == nil && !e.allocated {
		if e.media != nil && e.media.video != nil {
			e.media.video.keyframeRequired = true
			e.media.video.keyframeAnnounced = false
		}
		return
	}
	if e.media == nil || e.media.video == nil {
		return
	}
	v := e.media.video
	if !v.active || v.sendGated {
		return
	}
	if v.keyframeRequired && !h264.AuHasIDR(au) {
		return
	}
	fec := e.videoFEC
	if e.group != nil {
		fec = media.DisabledVideoFECConfig()
	}
	if _, has := v.pipe.FECSSRC(); fec.Enabled || has {
		fecSSRC, ok := v.pipe.FECSSRC()
		if !ok {
			fecSSRC = stun.DeriveWasmParticipantSSRC(e.callID, e.selfParticipantID, stun.VideoFECSSRCSlotWord)
		}
		v.pipe.configureFEC(fecSSRC, fec)
	}
	packets := v.pipe.ProtectVideoCaptured(au, now, captured, hasCaptured)
	if len(packets) == 0 {
		return
	}
	v.keyframeRequired = false
	v.keyframeAnnounced = false
	answersNACKs := e.group == nil
	for _, packet := range packets {
		if answersNACKs && !(len(packet) > 1 && packet[1]&0x7f == media.RTPPayloadTypeVideoFEC) {
			v.sent.record(packet)
		}
		e.push(TransmitOutput{Packet: packet})
	}
}

type groupRelayRefresh struct {
	relayAddr    netip.AddrPort
	relayToken   []byte
	endpointXOR  [6]byte
	integrityKey []byte
	warpMITagLen int
}

func prepareGroupRelayRefresh(update *signaling.GroupCallUpdate) (*groupRelayRefresh, error) {
	r := update.Relay
	if r == nil {
		return nil, nil
	}
	warpMITagLen := 4
	if r.WarpMITagLen != nil {
		warpMITagLen = int(*r.WarpMITagLen)
	}
	if !validTagLen(warpMITagLen) {
		return nil, ErrGroupMediaPipeline
	}
	token, endpointXOR, integrityKey, err := groupRelayAllocateMaterial(r)
	if err != nil {
		return nil, err
	}
	addr, err := groupRelaySocketAddr(r)
	if err != nil {
		return nil, err
	}
	return &groupRelayRefresh{
		relayAddr:    addr,
		relayToken:   token,
		endpointXOR:  endpointXOR,
		integrityKey: integrityKey,
		warpMITagLen: warpMITagLen,
	}, nil
}

func groupEndpointUsable(r *signaling.GroupCallRelay, endpoint *signaling.GroupCallRelayEndpoint) bool {
	return !endpoint.IsFNA && endpoint.IPv4 != nil && endpoint.Port != nil && *endpoint.Port != 0 &&
		uint64(endpoint.TokenID) < uint64(len(r.Tokens)) && len(r.Tokens[endpoint.TokenID]) != 0
}

func groupMediaRelayEndpoint(r *signaling.GroupCallRelay) *signaling.GroupCallRelayEndpoint {
	for i := range r.Endpoints {
		endpoint := &r.Endpoints[i]
		if groupEndpointUsable(r, endpoint) && *endpoint.Port == relay.WebClientRelayPort {
			return endpoint
		}
	}
	for i := range r.Endpoints {
		endpoint := &r.Endpoints[i]
		if groupEndpointUsable(r, endpoint) {
			return endpoint
		}
	}
	return nil
}

func groupRelayAllocateMaterial(r *signaling.GroupCallRelay) ([]byte, [6]byte, []byte, error) {
	if len(r.Key) == 0 {
		return nil, [6]byte{}, nil, ErrGroupMediaInvalidSnapshot
	}
	endpoint := groupMediaRelayEndpoint(r)
	if endpoint == nil || endpoint.IPv4 == nil || endpoint.Port == nil {
		return nil, [6]byte{}, nil, ErrGroupMediaInvalidSnapshot
	}
	if uint64(endpoint.TokenID) >= uint64(len(r.Tokens)) || len(r.Tokens[endpoint.TokenID]) == 0 {
		return nil, [6]byte{}, nil, ErrGroupMediaInvalidSnapshot
	}
	endpointXOR, ok := stun.EncodeXORRelayEndpoint(*endpoint.IPv4, *endpoint.Port)
	if !ok {
		return nil, [6]byte{}, nil, ErrGroupMediaInvalidSnapshot
	}
	return append([]byte(nil), r.Tokens[endpoint.TokenID]...), endpointXOR, append([]byte(nil), r.Key...), nil
}

func groupRelaySocketAddr(r *signaling.GroupCallRelay) (netip.AddrPort, error) {
	endpoint := groupMediaRelayEndpoint(r)
	if endpoint == nil || endpoint.IPv4 == nil || endpoint.Port == nil {
		return netip.AddrPort{}, ErrGroupMediaInvalidSnapshot
	}
	ip, err := netip.ParseAddr(*endpoint.IPv4)
	if err != nil || !ip.Is4() {
		return netip.AddrPort{}, ErrGroupMediaInvalidSnapshot
	}
	return netip.AddrPortFrom(ip, *endpoint.Port), nil
}

func groupRosterContainsParticipant(update *signaling.GroupCallUpdate, localDevice types.JID) bool {
	return groupRosterLocalDevice(update, localDevice) != nil
}

func groupRosterLocalDevice(update *signaling.GroupCallUpdate, localDevice types.JID) *signaling.GroupCallDevice {
	for i := range update.Participants {
		participant := &update.Participants[i]
		if !participant.IsConnected() {
			continue
		}
		for j := range participant.Devices {
			device := &participant.Devices[j]
			if signaling.GroupDeviceIsLocal(participant, device, localDevice) {
				return device
			}
		}
	}
	return nil
}
