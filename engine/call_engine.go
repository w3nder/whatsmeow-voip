package engine

import (
	"bytes"
	"errors"
	"log/slog"
	"net/netip"
	"slices"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/appdata"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/mlow"
	"github.com/w3nder/whatsmeow-voip/sframe"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/stun"
)

type groupKeyframeRequest struct {
	askedAt    stats.Millis
	hasAskedAt bool
	pending    stats.Millis
	hasPending bool
}

type reactionWatermark struct {
	pid           *uint32
	transactionID uint64
}

type pendingReaction struct {
	payload   []byte
	remaining uint8
	nextAt    stats.Millis
}

type groupEngineState struct {
	registry                 *GroupMediaRegistry
	localDevice              types.JID
	hasRelayTransaction      bool
	relayTransaction         *uint32
	localEpochTransaction    uint32
	hasLocalEpoch            bool
	requiredEpochTransaction uint32
	hasRequiredEpoch         bool
	directFallbackActive     bool
	streamSSRCs              [9]uint32
	appDataSSRC              uint32
	hbhFECSSRCs              [2]uint32
	appData                  *MediaPipeline
	reactionTransaction      uint64
	reactionLastSeen         map[string]*reactionWatermark
	pendingReactions         []pendingReaction
	mixer                    *ParticipantAudioMixer
	videoOrientations        map[types.JID]uint8
	audioReception           map[string]*media.RTPReceptionStats
	videoReception           map[string]*media.RTPReceptionStats
	keyframeRequests         map[string]*groupKeyframeRequest
	decoders                 map[string]*mlow.Decoder
	foreignDecoders          map[string]ForeignAudioCodec
	codecProbes              map[string]*media.InboundCodecProbe
	foreignParticipants      map[string]struct{}
}

type CallEngine struct {
	callID                   string
	direction                signaling.CallDirection
	relayToken               []byte
	endpointXOR              [6]byte
	relayAddr                netip.AddrPort
	integrityKey             []byte
	allocate                 []byte
	allocateTransactionID    [12]byte
	hasAllocateTransactionID bool
	txIDs                    TxIDSource
	keepaliveDeadline        stats.Millis
	rtcpDeadline             stats.Millis
	rtcpMonotonicOrigin      stats.Millis
	rtcpWallclockOriginMs    uint64
	allocateDeadline         stats.Millis
	allocatePending          bool
	allocated                bool
	peerHasAnswered          bool
	answerRecvKeysInstalled  bool
	mediaConnectedNotified   bool
	started                  bool
	terminated               bool
	selfParticipantID        string
	group                    *groupEngineState
	foreignAudioFactory      ForeignAudioCodecFactory
	media                    *mediaState
	peerVideoOrientation     uint8
	videoFEC                 media.VideoFECConfig
	mediaStats               stats.MediaStats
	health                   *stats.AudioHealthWatch
	outbox                   []Output
	logger                   *slog.Logger
}

func NewCallEngine(config CallConfig, txIDs TxIDSource) (*CallEngine, error) {
	if config.EnableMedia && !config.Audio.Format.IsValid() {
		return nil, ErrBadAudioFormat
	}
	if config.EnableMedia && config.Audio.IO == media.AudioIOPCM && config.Audio.Format != media.AudioFormatMLOW16kHz60ms && config.Audio.Format != media.AudioFormatOpus16kHz60ms {
		return nil, ErrUnsupportedPCMAudio
	}
	endpointXOR, ok := stun.EncodeXORRelayEndpoint(config.RelayIP, config.RelayPort)
	if !ok {
		return nil, ErrBadEndpoint
	}
	relayIP, err := netip.ParseAddr(config.RelayIP)
	if err != nil || !relayIP.Is4() {
		return nil, ErrBadEndpoint
	}
	relayAddr := netip.AddrPortFrom(relayIP, config.RelayPort)

	var mediaPlane *mediaState
	if config.EnableMedia {
		audioCNAME := media.BuildWhatsAppRTCPCNAME(txIDs.NextTxID())
		pipe, ok := newMediaPipelineWithRTCPCNAME(MediaPipelineParams{
			CallKey:          config.CallKey,
			SelfLID:          config.SelfLID,
			PeerLID:          config.PeerLID,
			SSRC:             config.SSRC,
			SamplesPerPacket: config.Audio.Format.RTPTimestampStep,
			WarpMITagLen:     config.WarpMITagLen,
		}, audioCNAME)
		if !ok {
			return nil, ErrBadCallKey
		}
		if !pipe.SetAudioPayloadType(config.Audio.Format.RTPPayloadType) {
			return nil, ErrBadAudioFormat
		}
		pipe.SetAudioMLOWProfile(config.Audio.Format.RTPProfile == media.AudioRTPProfileMLOW)
		var session *sframe.Session
		if config.EnableSframe {
			if s, ok := sframe.NewSession(config.CallKey, config.SelfLID, config.PeerLID); ok {
				session = s
			}
		}
		var video *videoPlaneState
		if config.EnableVideo {
			videoCNAME := media.BuildWhatsAppRTCPCNAME(txIDs.NextTxID())
			v, ok := makeVideoPlane(config.CallID, config.CallKey, config.SelfLID, config.PeerLID, config.WarpMITagLen, media.VideoTSStride15FPS, videoCNAME)
			if !ok {
				return nil, ErrBadCallKey
			}
			video = v
		}
		var pcm *pcmAudioState
		if config.Audio.IO == media.AudioIOPCM {
			pcm = newPCMAudioState()
		}
		mediaPlane = &mediaState{
			pipe:            pipe,
			audio:           config.Audio,
			activeFormat:    config.Audio.Format,
			callKey:         append([]byte(nil), config.CallKey...),
			selfLID:         config.SelfLID,
			recvPeerLID:     config.PeerLID,
			warpMITagLen:    config.WarpMITagLen,
			videoTSStride:   media.VideoTSStride15FPS,
			video:           video,
			sframe:          session,
			pcm:             pcm,
			playoutDeadline: stats.Never,
		}
	}

	e := &CallEngine{
		callID:            config.CallID,
		direction:         config.Direction,
		relayToken:        config.RelayToken,
		endpointXOR:       endpointXOR,
		relayAddr:         relayAddr,
		integrityKey:      config.IntegrityKey,
		txIDs:             txIDs,
		rtcpDeadline:      stats.Never,
		selfParticipantID: stun.FormatE2ESRTPParticipantID(config.SelfLID),
		media:             mediaPlane,
		videoFEC:          media.DefaultVideoFECConfig(),
		health:            stats.NewAudioHealthWatch(),
	}
	e.announceVideoKeyframe()
	return e, nil
}

func (e *CallEngine) SetLogger(logger *slog.Logger) {
	e.logger = logger
}

func (e *CallEngine) logDebug(msg string, args ...any) {
	if e.logger != nil {
		e.logger.Debug(msg, args...)
	}
}

func (e *CallEngine) push(o Output) {
	e.outbox = append(e.outbox, o)
}

func (e *CallEngine) pushEvent(ev CallEvent) {
	e.outbox = append(e.outbox, EventOutput{Event: ev})
}

func (e *CallEngine) CallID() string {
	return e.callID
}

func (e *CallEngine) MediaWarpMITagLen() (int, bool) {
	if e.media == nil {
		return 0, false
	}
	return e.media.warpMITagLen, true
}

func (e *CallEngine) Direction() signaling.CallDirection {
	return e.direction
}

func (e *CallEngine) IsGroup() bool {
	return e.group != nil
}

func (e *CallEngine) GroupEpochTransaction() (uint32, bool) {
	if e.group == nil || !e.group.hasLocalEpoch {
		return 0, false
	}
	return e.group.localEpochTransaction, true
}

func (e *CallEngine) ConfigureGroup(config GroupEngineConfig) error {
	if e.started {
		return groupMediaEngineError(ErrGroupMediaPipeline)
	}
	return e.configureGroupAt(0, config)
}

func (e *CallEngine) configureGroupAt(now stats.Millis, config GroupEngineConfig) error {
	localDevice := groupRosterLocalDevice(&config.InitialUpdate, config.SelfJID)
	if localDevice == nil {
		return groupMediaEngineError(ErrGroupMediaLocalParticipantRemoved)
	}
	localSenderJID := localDevice.JID
	relayRefresh, err := prepareGroupRelayRefresh(&config.InitialUpdate)
	if err != nil {
		return groupMediaEngineError(err)
	}
	if e.media == nil {
		return groupMediaEngineError(ErrGroupMediaPipeline)
	}
	audio := e.media.audio
	registry, err := NewGroupMediaRegistry(e.callID, config.CallCreator, config.SelfJID, audio.Format.RTPTimestampStep, e.media.warpMITagLen, media.VideoTSStride15FPS)
	if err != nil {
		return groupMediaEngineError(err)
	}
	directFallbackActive := config.DirectPeer != nil
	if peer := config.DirectPeer; peer != nil {
		err := registry.SeedDirectPeer(peer.CallKey, peer.UserJID, peer.DeviceJID, e.media.video != nil)
		if err != nil {
			return groupMediaEngineError(err)
		}
		clear(peer.CallKey)
	}
	if _, err := registry.ApplyGroupUpdate(&config.InitialUpdate); err != nil {
		return groupMediaEngineError(err)
	}

	liveSender := e.started || e.allocated || e.allocatePending
	localSender := localSenderJID.String()
	if liveSender {
		localSender = e.media.selfLID
	}
	localParticipantID := stun.FormatE2ESRTPParticipantID(localSender)
	derived := stun.DeriveWasmRelayStreamSSRCs(e.callID, localParticipantID)
	if liveSender {
		unchanged := e.selfParticipantID == localParticipantID && e.media.pipe.SendSSRC() == derived[0] && (e.media.video == nil || e.media.video.pipe.SendSSRC() == derived[3])
		if !unchanged {
			return groupMediaEngineError(ErrGroupMediaPipeline)
		}
	}
	appDataSSRC := stun.DeriveWasmParticipantSSRC(e.callID, localParticipantID, stun.AppDataSSRCSlotWord)
	streamSSRCs, err := e.prepareGroupStreamSSRCs(localParticipantID, appDataSSRC)
	if err != nil {
		return groupMediaEngineError(err)
	}
	appData, ok := NewMediaPipeline(MediaPipelineParams{
		CallKey:          e.media.callKey,
		SelfLID:          localSender,
		PeerLID:          e.media.recvPeerLID,
		SSRC:             appDataSSRC,
		SamplesPerPacket: appdata.AppDataRTPTimestampStride,
		WarpMITagLen:     e.media.warpMITagLen,
	})
	if !ok {
		return groupMediaEngineError(ErrGroupMediaPipeline)
	}
	if !appData.SetAudioPayloadType(media.RTPPayloadTypeAppData) {
		return groupMediaEngineError(ErrGroupMediaPipeline)
	}
	appData.SetAudioMLOWProfile(false)
	hbhFECSSRCs := [2]uint32{
		stun.DeriveWasmParticipantSSRC(e.callID, localParticipantID, stun.HBHFECTxSSRCSlotWord),
		stun.DeriveWasmParticipantSSRC(e.callID, localParticipantID, stun.HBHFECRxSSRCSlotWord),
	}
	e.selfParticipantID = localParticipantID
	e.media.selfLID = localSender
	e.media.pipe.setSendSSRC(streamSSRCs[0])
	if e.media.video != nil {
		e.media.video.pipe.setSendSSRC(streamSSRCs[3])
	}
	group := &groupEngineState{
		registry:             registry,
		localDevice:          config.SelfJID,
		directFallbackActive: directFallbackActive,
		streamSSRCs:          streamSSRCs,
		appDataSSRC:          appDataSSRC,
		hbhFECSSRCs:          hbhFECSSRCs,
		appData:              appData,
		reactionLastSeen:     make(map[string]*reactionWatermark),
		mixer:                NewParticipantAudioMixer(),
		videoOrientations:    make(map[types.JID]uint8),
		audioReception:       make(map[string]*media.RTPReceptionStats),
		videoReception:       make(map[string]*media.RTPReceptionStats),
		keyframeRequests:     make(map[string]*groupKeyframeRequest),
		decoders:             make(map[string]*mlow.Decoder),
		foreignDecoders:      make(map[string]ForeignAudioCodec),
		codecProbes:          make(map[string]*media.InboundCodecProbe),
		foreignParticipants:  make(map[string]struct{}),
	}
	if r := config.InitialUpdate.Relay; r != nil {
		group.hasRelayTransaction = true
		group.relayTransaction = copyPID(r.TransactionID)
	}
	if config.InitialUpdate.RekeyRequested {
		group.requiredEpochTransaction = config.InitialUpdate.TransactionID
		group.hasRequiredEpoch = true
	}
	group.mixer.Retain(group.registry.ActiveParticipantIDs())
	e.group = group
	if err := e.commitGroupAllocate(now, relayRefresh, true); err != nil {
		return groupMediaEngineError(err)
	}
	if err := e.syncGroupEpoch(); err != nil {
		return groupMediaEngineError(err)
	}
	return nil
}

func (e *CallEngine) ApplyGroupUpdate(now stats.Millis, update *signaling.GroupCallUpdate) (GroupRosterApply, error) {
	if e.group == nil {
		if e.media == nil {
			return 0, groupMediaEngineError(ErrGroupMediaPipeline)
		}
		selfJID, err := types.ParseJID(e.media.selfLID)
		if err != nil {
			return 0, groupMediaEngineError(ErrGroupMediaPipeline)
		}
		peerDevice, err := types.ParseJID(e.media.recvPeerLID)
		if err != nil {
			return 0, groupMediaEngineError(ErrGroupMediaPipeline)
		}
		callKey := append([]byte(nil), e.media.callKey...)
		err = e.configureGroupAt(now, GroupEngineConfig{
			CallCreator:   update.CallCreator,
			SelfJID:       selfJID,
			InitialUpdate: cloneGroupCallUpdate(update),
			DirectPeer: &DirectPeer{
				UserJID:   peerDevice.ToNonAD(),
				DeviceJID: peerDevice,
				CallKey:   callKey,
			},
		})
		if err != nil {
			return 0, err
		}
		return GroupRosterApplied, nil
	}
	var relayTransaction *uint32
	hasRelay := update.Relay != nil
	if hasRelay {
		relayTransaction = update.Relay.TransactionID
	}
	advancesRelay := false
	if hasRelay {
		if !e.group.hasRelayTransaction {
			advancesRelay = true
		} else if relayTransaction != nil {
			held := e.group.relayTransaction
			advancesRelay = held == nil || *relayTransaction > *held
		}
	}
	relayRefresh, err := prepareGroupRelayRefresh(update)
	if err != nil {
		return 0, groupMediaEngineError(err)
	}
	if !advancesRelay {
		relayRefresh = nil
	}
	if e.media == nil {
		return 0, groupMediaEngineError(ErrGroupMediaPipeline)
	}
	if relayRefresh != nil && relayRefresh.warpMITagLen != e.media.warpMITagLen {
		return 0, groupMediaEngineError(ErrGroupMediaPipeline)
	}
	group := e.group
	previousPIDs := group.registry.activePIDs()
	previousDevices := group.registry.activeDeviceIDs()
	changedPIDParticipants := group.registry.participantsWithPIDChanges(update)
	result, err := group.registry.ApplyGroupUpdate(update)
	if err != nil {
		return 0, groupMediaEngineError(err)
	}
	if result == GroupRosterApplied {
		if !groupRosterContainsParticipant(update, group.localDevice) {
			e.terminated = true
			return 0, groupMediaEngineError(ErrGroupMediaLocalParticipantRemoved)
		}
		if update.RekeyRequested {
			if group.hasRequiredEpoch {
				group.requiredEpochTransaction = max(group.requiredEpochTransaction, update.TransactionID)
			} else {
				group.requiredEpochTransaction = update.TransactionID
			}
			group.hasRequiredEpoch = true
			group.pendingReactions = nil
		}
		active := group.registry.ActiveParticipantIDs()
		activeSet := make(map[string]struct{}, len(active))
		for _, id := range active {
			activeSet[id] = struct{}{}
		}
		for _, participant := range changedPIDParticipants {
			group.mixer.Reset(participant)
			delete(group.decoders, participant)
			delete(group.foreignDecoders, participant)
			delete(group.codecProbes, participant)
			delete(group.foreignParticipants, participant)
			delete(group.audioReception, participant)
			delete(group.videoReception, participant)
			delete(group.keyframeRequests, participant)
		}
		videoSources := make(map[string]struct{})
		for _, stream := range group.registry.videoStreams() {
			videoSources[stream.participantID] = struct{}{}
		}
		for participant := range group.keyframeRequests {
			if _, ok := videoSources[participant]; !ok {
				delete(group.keyframeRequests, participant)
			}
		}
		group.mixer.Retain(active)
		retainActive(group.audioReception, activeSet)
		retainActive(group.videoReception, activeSet)
		retainActive(group.reactionLastSeen, activeSet)
		for jid := range group.videoOrientations {
			if !groupUpdateMentionsConnected(update, jid) {
				delete(group.videoOrientations, jid)
			}
		}
		retainActive(group.decoders, activeSet)
		retainActive(group.foreignDecoders, activeSet)
		retainActive(group.codecProbes, activeSet)
		retainActive(group.foreignParticipants, activeSet)
		currentPIDs := group.registry.activePIDs()
		subscriptionsChanged := !equalUint32s(currentPIDs, previousPIDs)
		currentDevices := group.registry.activeDeviceIDs()
		participantAdded := false
		if update.Media == "video" {
			previous := make(map[string]struct{}, len(previousDevices))
			for _, device := range previousDevices {
				previous[device] = struct{}{}
			}
			for _, device := range currentDevices {
				if _, ok := previous[device]; !ok {
					participantAdded = true
					break
				}
			}
		}
		if update.Media == "audio" {
			e.DisableVideo()
			e.purgeQueuedVideoOutputs()
		} else if participantAdded {
			e.RequireVideoKeyframe()
		}
		if err := e.commitGroupAllocate(now, relayRefresh, subscriptionsChanged); err != nil {
			return 0, groupMediaEngineError(err)
		}
		if err := e.syncGroupEpoch(); err != nil {
			return 0, groupMediaEngineError(err)
		}
	} else if advancesRelay {
		if err := e.commitGroupAllocate(now, relayRefresh, false); err != nil {
			return 0, groupMediaEngineError(err)
		}
	}
	if advancesRelay {
		if e.group == nil {
			return 0, groupMediaEngineError(ErrGroupMediaPipeline)
		}
		e.group.hasRelayTransaction = true
		e.group.relayTransaction = copyPID(relayTransaction)
	}
	return result, nil
}

func retainActive[V any](m map[string]V, active map[string]struct{}) {
	for key := range m {
		if _, ok := active[key]; !ok {
			delete(m, key)
		}
	}
}

func equalUint32s(a, b []uint32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func groupUpdateMentionsConnected(update *signaling.GroupCallUpdate, jid types.JID) bool {
	for i := range update.Participants {
		participant := &update.Participants[i]
		if !participant.IsConnected() {
			continue
		}
		if participant.JID == jid {
			return true
		}
		for _, device := range participant.Devices {
			if device.JID == jid {
				return true
			}
		}
	}
	return false
}

func cloneGroupCallUpdate(update *signaling.GroupCallUpdate) signaling.GroupCallUpdate {
	clone := *update
	clone.Participants = make([]signaling.GroupCallParticipant, len(update.Participants))
	for i, participant := range update.Participants {
		participant.Devices = append([]signaling.GroupCallDevice(nil), participant.Devices...)
		clone.Participants[i] = participant
	}
	return clone
}

func (e *CallEngine) ApplyGroupRawEpoch(transactionID uint32, rawEpoch []byte) (GroupEpochApply, error) {
	if e.group == nil {
		return 0, ErrGroupMediaPipeline
	}
	result, err := e.group.registry.ApplyRawEpoch(transactionID, rawEpoch)
	if err != nil {
		return 0, err
	}
	if err := e.syncGroupEpoch(); err != nil {
		return 0, err
	}
	return result, nil
}

func (e *CallEngine) SendGroupReaction(now stats.Millis, emoji string) error {
	if !e.groupEpochReady() {
		return ErrGroupMediaPipeline
	}
	group := e.group
	if group == nil {
		return ErrGroupMediaPipeline
	}
	group.reactionTransaction = max(group.reactionTransaction+1, 1)
	payload, err := appdata.EncodeReaction(group.reactionTransaction, emoji)
	if err != nil {
		return ErrGroupMediaPipeline
	}
	packet := group.appData.ProtectAudio(payload)
	e.push(TransmitOutput{Packet: packet})
	if len(group.pendingReactions) == maxPendingReactions {
		group.pendingReactions = append(group.pendingReactions[:0], group.pendingReactions[1:]...)
	}
	group.pendingReactions = append(group.pendingReactions, pendingReaction{
		payload:   payload,
		remaining: appDataRetransmitCount - 1,
		nextAt:    now + appDataRetransmitMS,
	})
	return nil
}

func (e *CallEngine) prepareGroupStreamSSRCs(participantID string, appDataSSRC uint32) ([9]uint32, error) {
	streamSSRCs := stun.DeriveWasmRelayStreamSSRCs(e.callID, participantID)
	used := make(map[uint32]struct{}, 10)
	for _, s := range streamSSRCs[:6] {
		used[s] = struct{}{}
	}
	used[appDataSSRC] = struct{}{}
	for i := 6; i < len(streamSSRCs); i++ {
		selected := uint32(0)
		found := false
		for attempt := 0; attempt < 64; attempt++ {
			random := e.txIDs.NextTxID()
			candidate := uint32(random[4])<<24 | uint32(random[5])<<16 | uint32(random[6])<<8 | uint32(random[7])
			if candidate == 0 {
				continue
			}
			if _, taken := used[candidate]; taken {
				continue
			}
			used[candidate] = struct{}{}
			selected = candidate
			found = true
			break
		}
		if !found {
			return streamSSRCs, ErrGroupMediaPipeline
		}
		streamSSRCs[i] = selected
	}
	return streamSSRCs, nil
}

func (e *CallEngine) commitGroupAllocate(now stats.Millis, refresh *groupRelayRefresh, subscriptionsChanged bool) error {
	var reconnect netip.AddrPort
	hasReconnect := false
	relayMaterialChanged := refresh != nil && (refresh.relayAddr != e.relayAddr ||
		!bytes.Equal(refresh.relayToken, e.relayToken) ||
		refresh.endpointXOR != e.endpointXOR ||
		!bytes.Equal(refresh.integrityKey, e.integrityKey))
	if !relayMaterialChanged && !subscriptionsChanged {
		return nil
	}
	if refresh != nil {
		if refresh.relayAddr != e.relayAddr {
			e.relayAddr = refresh.relayAddr
			reconnect = refresh.relayAddr
			hasReconnect = true
		}
		e.relayToken = refresh.relayToken
		e.endpointXOR = refresh.endpointXOR
		e.integrityKey = refresh.integrityKey
	}
	if relayMaterialChanged {
		e.allocated = false
	}
	e.allocatePending = true
	if e.started && !hasReconnect {
		e.allocateDeadline = now + allocateTimeoutMS
	} else if hasReconnect {
		e.allocateDeadline = stats.Never
	}
	group := e.group
	if group == nil {
		return ErrGroupMediaPipeline
	}
	pids := group.registry.activePIDs()
	transactionID := e.txIDs.NextTxID()
	allocate := stun.BuildWasmGroupAllocateRequest(&stun.WasmGroupAllocateRequest{
		TransactionID:   transactionID,
		RelayToken:      e.relayToken,
		EndpointXOR:     e.endpointXOR,
		IntegrityKey:    e.integrityKey,
		StreamSSRCs:     group.streamSSRCs,
		AppDataSSRC:     group.appDataSSRC,
		HBHFECSSRCs:     group.hbhFECSSRCs,
		ParticipantPIDs: pids,
	})
	e.allocate = allocate
	e.allocateTransactionID = transactionID
	e.hasAllocateTransactionID = true
	if e.started {
		if hasReconnect {
			e.push(ReconnectRelayOutput{Addr: reconnect})
		}
		e.push(TransmitOutput{Packet: allocate})
	}
	return nil
}

func (e *CallEngine) purgeQueuedVideoOutputs() {
	kept := e.outbox[:0]
	for _, output := range e.outbox {
		if transmit, ok := output.(TransmitOutput); ok {
			if header, ok := media.ParseRTPHeader(transmit.Packet); ok && header.PayloadType == media.RTPPayloadTypeH264 {
				continue
			}
		}
		kept = append(kept, output)
	}
	e.outbox = kept
}

func (e *CallEngine) syncGroupEpoch() error {
	if e.group == nil {
		return nil
	}
	transactionID, installed, ok := e.group.registry.installedEpochBytes()
	if !ok {
		return nil
	}
	epoch := append([]byte(nil), installed...)
	defer clear(epoch)
	if e.group.hasLocalEpoch && transactionID <= e.group.localEpochTransaction {
		return nil
	}
	if e.media == nil {
		return ErrGroupMediaPipeline
	}
	m := e.media
	group := e.group
	audioRekey, ok := prepareSendRekey(epoch, m.selfLID)
	if !ok {
		return ErrGroupMediaInvalidEpoch
	}
	var videoRekey sendRekey
	hasVideoRekey := false
	if m.video != nil {
		rekey, ok := prepareSendRekey(epoch, m.selfLID)
		if !ok {
			return ErrGroupMediaInvalidEpoch
		}
		videoRekey = rekey
		hasVideoRekey = true
	}
	appDataRekey, ok := prepareSendRekey(epoch, m.selfLID)
	if !ok {
		return ErrGroupMediaInvalidEpoch
	}
	m.pipe.commitSendRekey(audioRekey)
	if m.video != nil && hasVideoRekey {
		m.video.pipe.commitSendRekey(videoRekey)
		m.video.keyframeRequired = true
	}
	group.appData.commitSendRekey(appDataRekey)
	clear(m.callKey)
	m.callKey = append(m.callKey[:0], epoch...)
	group.localEpochTransaction = transactionID
	group.hasLocalEpoch = true
	group.directFallbackActive = false
	group.mixer.Retain(group.registry.ActiveParticipantIDs())
	e.announceVideoKeyframe()
	if e.allocated {
		e.announceAudioRTCPSession()
	}
	return nil
}

func (e *CallEngine) groupEpochReady() bool {
	group := e.group
	if group == nil {
		return true
	}
	if group.hasRequiredEpoch {
		return group.hasLocalEpoch && group.localEpochTransaction >= group.requiredEpochTransaction
	}
	return group.hasLocalEpoch || group.directFallbackActive
}

func (e *CallEngine) IsAllocated() bool {
	return e.allocated
}

func (e *CallEngine) IsTerminated() bool {
	return e.terminated
}

func (e *CallEngine) RekeyRecv(answeringPeerLID string) bool {
	m := e.media
	if m == nil {
		return true
	}
	if !m.pipe.RekeyRecv(m.callKey, answeringPeerLID) {
		return false
	}
	m.recvPeerLID = answeringPeerLID
	if v := m.video; v != nil {
		rekeyed := v.pipe.RekeyRecv(m.callKey, answeringPeerLID)
		if rekeyed {
			v.clearInboundRate()
		}
		if !rekeyed {
			return false
		}
	}
	e.answerRecvKeysInstalled = true
	e.maybePublishMediaConnected()
	return true
}

func (e *CallEngine) AcceptPeerAnswer(now stats.Millis, answeringPeerLID string) bool {
	if !e.RekeyRecv(answeringPeerLID) {
		return false
	}
	e.PeerAnswered(now)
	return true
}

func (e *CallEngine) VideoSendActive() bool {
	return e.media != nil && e.media.video != nil && e.media.video.active && !e.media.video.sendGated
}

func (e *CallEngine) VideoKeyframeRequired() bool {
	return e.VideoSendActive() && e.media.video.keyframeRequired
}

func (e *CallEngine) PeerAnswered(now stats.Millis) {
	e.peerHasAnswered = true
	if e.group == nil && e.allocated {
		e.health.MediaStarted(now)
	}
	e.maybePublishMediaConnected()
}

func (e *CallEngine) maybePublishMediaConnected() {
	if !e.mediaConnectedNotified && !e.terminated && e.allocated && e.media != nil && e.group == nil &&
		(e.direction == signaling.CallDirectionIncoming || (e.peerHasAnswered && e.answerRecvKeysInstalled)) {
		e.mediaConnectedNotified = true
		e.pushEvent(MediaConnectedEvent{})
	}
}

func (e *CallEngine) IsVideoEnabled() bool {
	return e.media != nil && e.media.video != nil && e.media.video.active
}

func (e *CallEngine) announceVideoKeyframe() {
	if e.media == nil || e.media.video == nil {
		return
	}
	video := e.media.video
	if !video.keyframeRequired || video.keyframeAnnounced || !video.active || video.sendGated {
		return
	}
	video.keyframeAnnounced = true
	e.pushEvent(VideoKeyframeNeededEvent{})
}

func (e *CallEngine) SetVideoFEC(config media.VideoFECConfig) {
	e.videoFEC = config
}

func (e *CallEngine) VideoFECGroupSize() (int, bool) {
	if e.group != nil || e.media == nil || e.media.video == nil {
		return 0, false
	}
	return e.media.video.pipe.FECGroupSize()
}

func (e *CallEngine) RequireVideoKeyframe() {
	if e.media != nil && e.media.video != nil {
		e.media.video.keyframeRequired = true
		e.media.video.keyframeAnnounced = false
	}
	e.announceVideoKeyframe()
}

func keyframeInterval(urgency MediaKeyframeUrgency) stats.Millis {
	if urgency == MediaKeyframeImmediate {
		return minImmediatePeerKeyframeIntervalMS
	}
	return minPeerKeyframeIntervalMS
}

func (e *CallEngine) RequestPeerKeyframe(now stats.Millis, urgency MediaKeyframeUrgency) bool {
	if e.terminated {
		return false
	}
	if e.group != nil {
		return e.requestGroupKeyframes(now, urgency)
	}
	if e.media == nil || e.media.video == nil {
		return false
	}
	video := e.media.video
	if !video.active {
		return false
	}
	inbound, ok := video.pipe.inboundSSRC()
	if !ok {
		return false
	}
	interval := keyframeInterval(urgency)
	if video.hasPeerKeyframeAskedAt && video.peerKeyframeAskedAt.ssrc == inbound && stats.SatSub64(now, video.peerKeyframeAskedAt.deadline) < interval {
		if urgency == MediaKeyframeCoalesced {
			video.peerKeyframePending = ssrcDeadline{ssrc: inbound, deadline: stats.SatAdd64(video.peerKeyframeAskedAt.deadline, interval)}
			video.hasPeerKeyframePending = true
		}
		return false
	}
	pli, ok := video.pipe.pictureLossIndication()
	if !ok {
		return false
	}
	video.peerKeyframeAskedAt = ssrcDeadline{ssrc: inbound, deadline: now}
	video.hasPeerKeyframeAskedAt = true
	video.hasPeerKeyframePending = false
	video.peerKeyframePending = ssrcDeadline{}
	e.push(TransmitOutput{Packet: pli})
	e.mediaStats.PeerKeyframeRequests = stats.SatAdd32(e.mediaStats.PeerKeyframeRequests, 1)
	return true
}

func (e *CallEngine) requestGroupKeyframes(now stats.Millis, urgency MediaKeyframeUrgency) bool {
	return e.emitGroupKeyframes(now, urgency, false)
}

func (e *CallEngine) emitGroupKeyframes(now stats.Millis, urgency MediaKeyframeUrgency, dueOnly bool) bool {
	if !e.groupEpochReady() {
		return false
	}
	group := e.group
	if group == nil {
		return false
	}
	if e.media == nil || e.media.video == nil || !e.media.video.active {
		return false
	}
	video := e.media.video
	interval := keyframeInterval(urgency)
	emitted := false
	for _, stream := range group.registry.videoStreams() {
		request, ok := group.keyframeRequests[stream.participantID]
		if !ok {
			request = &groupKeyframeRequest{}
			group.keyframeRequests[stream.participantID] = request
		}
		if dueOnly && !(request.hasPending && now >= request.pending) {
			continue
		}
		if request.hasAskedAt && stats.SatSub64(now, request.askedAt) < interval {
			if urgency == MediaKeyframeCoalesced {
				request.pending = stats.SatAdd64(request.askedAt, interval)
				request.hasPending = true
			}
			continue
		}
		request.askedAt = now
		request.hasAskedAt = true
		request.hasPending = false
		request.pending = 0
		e.push(TransmitOutput{Packet: video.pipe.pictureLossIndicationFor(stream.ssrc)})
		emitted = true
	}
	if emitted {
		e.mediaStats.PeerKeyframeRequests = stats.SatAdd32(e.mediaStats.PeerKeyframeRequests, 1)
	}
	return emitted
}

func (e *CallEngine) groupKeyframeDeadline() (stats.Millis, bool) {
	if !e.groupEpochReady() || e.media == nil || e.media.video == nil || !e.media.video.active {
		return 0, false
	}
	if e.group == nil {
		return 0, false
	}
	var best stats.Millis
	found := false
	for _, request := range e.group.keyframeRequests {
		if request.hasPending && (!found || request.pending < best) {
			best = request.pending
			found = true
		}
	}
	return best, found
}

func (e *CallEngine) SetVideoTimestampStride(tsStride uint32) bool {
	if tsStride == 0 || e.media == nil {
		return false
	}
	e.media.videoTSStride = tsStride
	if e.media.video != nil {
		e.media.video.pipe.setTimestampStride(tsStride)
	}
	return true
}

func (e *CallEngine) EnableVideo() bool {
	return e.enableVideoInner(false)
}

func (e *CallEngine) EnableVideoGated() bool {
	return e.enableVideoInner(true)
}

func (e *CallEngine) enableVideoInner(sendGated bool) bool {
	m := e.media
	if m == nil {
		return false
	}
	if v := m.video; v != nil {
		wasOff := !v.active
		needsRecovery := wasOff || (v.sendGated && !sendGated)
		v.active = true
		v.sendGated = sendGated
		if wasOff {
			v.forgetInboundStream()
		}
		if needsRecovery {
			v.keyframeRequired = true
			v.keyframeAnnounced = false
		}
		e.announceVideoKeyframe()
		return true
	}
	cname := media.BuildWhatsAppRTCPCNAME(e.txIDs.NextTxID())
	v, ok := makeVideoPlane(e.callID, m.callKey, m.selfLID, m.recvPeerLID, m.warpMITagLen, m.videoTSStride, cname)
	if !ok {
		return false
	}
	v.sendGated = sendGated
	v.pipe.adoptRecvState(m.pipe)
	m.video = v
	e.announceVideoKeyframe()
	return true
}

func (e *CallEngine) GateVideoOutbound() {
	if e.media != nil && e.media.video != nil {
		e.media.video.sendGated = true
	}
}

func (e *CallEngine) DisableVideo() {
	if e.group != nil {
		clear(e.group.keyframeRequests)
	}
	if e.media != nil && e.media.video != nil {
		e.media.video.active = false
	}
}

func (e *CallEngine) SetPeerVideoOrientation(orientation uint8) {
	orientation &= 0x03
	if e.peerVideoOrientation != orientation && e.media != nil && e.media.video != nil {
		e.media.video.pipe.clearFrameOrientation()
	}
	e.peerVideoOrientation = orientation
}

func (e *CallEngine) SetParticipantVideoOrientation(participant types.JID, orientation uint8) {
	group := e.group
	if group == nil {
		return
	}
	orientation &= 0x03
	group.registry.signalingOrientationChanged(participant, orientation, group.videoOrientations)
	group.videoOrientations[participant] = orientation
}

func (e *CallEngine) Start(now stats.Millis, wallclockMs uint64) {
	if e.started {
		return
	}
	e.started = true
	e.rtcpMonotonicOrigin = now
	e.rtcpWallclockOriginMs = wallclockMs
	if len(e.allocate) == 0 {
		tx := e.txIDs.NextTxID()
		e.allocate = stun.BuildWasmAllocateRequest(tx, e.relayToken, e.endpointXOR, e.integrityKey, e.callID, e.selfParticipantID)
		e.allocateTransactionID = tx
		e.hasAllocateTransactionID = true
	}
	e.push(TransmitOutput{Packet: e.allocate})
	e.keepaliveDeadline = now + keepaliveMS
	e.allocatePending = true
	e.allocateDeadline = now + allocateTimeoutMS
	if e.media != nil && e.media.audio.IO == media.AudioIOPCM {
		e.media.playoutDeadline = now + PlayoutMS
	}
}

func (e *CallEngine) RelayReconnected(now stats.Millis) {
	if e.started && e.allocatePending && e.allocateDeadline == stats.Never {
		e.allocateDeadline = now + allocateTimeoutMS
	}
}

func (e *CallEngine) HandleInput(now stats.Millis, input Input) {
	if e.terminated {
		return
	}
	switch in := input.(type) {
	case TimeoutInput:
		e.onTimeout(now)
	case RelayPacketInput:
		e.onPacket(now, in.Packet)
	case MicFrameInput:
		e.onMic(in.PCM)
		e.noteAudioHandedOver(now)
	case EncodedAudioInput:
		e.onEncodedAudio(in.Payload)
		e.noteAudioHandedOver(now)
	case VideoFrameInput:
		e.onVideo(in.AccessUnit, now, 0, false)
	}
}

func (e *CallEngine) HandleVideoFrameAt(now stats.Millis, au []byte, timestamp uint32) {
	e.HandleCapturedVideoFrameAt(now, au, timestamp, 0, false)
}

func (e *CallEngine) HandleCapturedVideoFrameAt(now stats.Millis, au []byte, timestamp uint32, captured stats.Millis, hasCaptured bool) {
	if !e.terminated {
		e.onVideoAt(au, timestamp, now, captured, hasCaptured)
	}
}

func (e *CallEngine) StampVideoDeparture(now stats.Millis, packet []byte) []byte {
	if e.media == nil || e.media.video == nil {
		return packet
	}
	if stamped, ok := e.media.video.pipe.StampDeparture(now, packet); ok {
		return stamped
	}
	return packet
}

func (e *CallEngine) PrepareVideoDeparture(now stats.Millis, packet []byte) []byte {
	stamped := e.StampVideoDeparture(now, packet)
	if !bytes.Equal(stamped, packet) && e.media != nil && e.media.video != nil {
		e.media.video.sent.replace(packet, stamped)
	}
	return stamped
}

func (e *CallEngine) PollOutput() Output {
	if len(e.outbox) == 0 {
		deadline, ok := e.PollTimeout()
		if !ok {
			deadline = stats.Never
		}
		return TimeoutOutput{Deadline: deadline}
	}
	out := e.outbox[0]
	e.outbox[0] = nil
	e.outbox = e.outbox[1:]
	if len(e.outbox) == 0 {
		e.outbox = nil
	}
	return out
}

func (e *CallEngine) PollTimeout() (stats.Millis, bool) {
	if !e.started || e.terminated {
		return 0, false
	}
	next := e.keepaliveDeadline
	if deadline, ok := e.groupKeyframeDeadline(); ok {
		next = min(next, deadline)
	}
	if e.allocatePending && e.allocateDeadline != stats.Never {
		next = min(next, e.allocateDeadline)
	}
	if m := e.media; m != nil {
		next = min(next, m.playoutDeadline)
		next = min(next, e.rtcpDeadline)
		if e.group == nil && m.video != nil && m.video.active && m.video.hasPeerKeyframePending && m.video.inboundMatches(m.video.peerKeyframePending.ssrc) {
			next = min(next, m.video.peerKeyframePending.deadline)
		}
		if e.group == nil && m.video != nil && m.video.active {
			if deadline, ok := m.video.pipe.videoHoldDeadline(); ok {
				next = min(next, deadline)
			}
		}
		next = min(next, e.health.Deadline())
	}
	if e.group != nil && len(e.group.pendingReactions) > 0 {
		next = min(next, e.group.pendingReactions[0].nextAt)
	}
	return next, true
}

func (e *CallEngine) jitterLen() int {
	if e.media == nil || e.media.pcm == nil {
		return 0
	}
	return len(e.media.pcm.jitter)
}

func (e *CallEngine) onTimeout(now stats.Millis) {
	if e.allocatePending && e.started && e.allocateDeadline != stats.Never && now >= e.allocateDeadline {
		e.allocateDeadline = stats.Never
		e.allocatePending = false
		e.allocated = false
		e.terminated = true
		e.logDebug("voip relay allocate timed out", "call_id", e.callID)
		e.pushEvent(RelayAllocateTimedOutEvent{})
		return
	}
	if e.started && now >= e.keepaliveDeadline {
		e.push(TransmitOutput{Packet: e.allocate})
		ping := stun.BuildWhatsAppPing(e.txIDs.NextTxID())
		e.push(TransmitOutput{Packet: append([]byte(nil), ping[:]...)})
		e.keepaliveDeadline = nextTick(e.keepaliveDeadline, now, keepaliveMS)
	}
	playoutDue := e.media != nil && e.started && e.media.audio.IO == media.AudioIOPCM && now >= e.media.playoutDeadline
	if playoutDue {
		var groupFrame []int16
		hasGroupFrame := false
		if e.group != nil {
			groupFrame = make([]int16, 0, playoutDrain)
			for i := 0; i < 2; i++ {
				if chunk, ok := e.group.mixer.MixChunk(); ok {
					groupFrame = append(groupFrame, chunk...)
				} else {
					groupFrame = append(groupFrame, make([]int16, playoutDrain/2)...)
				}
			}
			hasGroupFrame = true
		}
		if m := e.media; m != nil {
			var frame []int16
			switch {
			case hasGroupFrame:
				frame = groupFrame
			case m.pcm != nil:
				frame = drainPlayout(&m.pcm.jitter, &m.pcm.priming, &m.pcm.primingTicks, m.pcm.packetSamps, m.pcm.playoutCap)
			default:
				frame = []int16{}
			}
			m.playoutDeadline = nextTick(m.playoutDeadline, now, PlayoutMS)
			e.push(PlayoutOutput{PCM: frame})
		}
	}
	e.expireVideoHold(now)
	if e.started && e.allocated && e.media != nil && now >= e.rtcpDeadline {
		e.emitSenderReports(now, e.rtcpWallclockAt(now))
		e.rtcpDeadline = nextTick(e.rtcpDeadline, now, rtcpMS)
	}
	keyframeDue := false
	if e.group == nil && e.media != nil && e.media.video != nil {
		v := e.media.video
		keyframeDue = v.active && v.hasPeerKeyframePending && now >= v.peerKeyframePending.deadline && v.inboundMatches(v.peerKeyframePending.ssrc)
	}
	if keyframeDue {
		e.RequestPeerKeyframe(now, MediaKeyframeCoalesced)
	}
	if deadline, ok := e.groupKeyframeDeadline(); ok && now >= deadline {
		e.emitGroupKeyframes(now, MediaKeyframeCoalesced, true)
	}
	e.pollAudioHealth(now)
	e.retransmitGroupReactions(now)
}

func (e *CallEngine) MediaStats() stats.MediaStats {
	return e.mediaStats
}

func (e *CallEngine) WithForeignAudioCodec(codec ForeignAudioCodec) *CallEngine {
	if e.media != nil {
		e.media.foreignAudio = codec
	}
	return e
}

func (e *CallEngine) WithForeignAudioCodecFactory(factory ForeignAudioCodecFactory) *CallEngine {
	e.foreignAudioFactory = factory
	return e
}

func (e *CallEngine) SwitchAudioCodec(to media.AudioCodec, source MediaCodecDecisionSource) error {
	packetsObserved := e.mediaStats.RTPReceived
	m := e.media
	if m == nil {
		return ErrCodecSwitchNoMedia
	}
	from := m.activeFormat.Codec
	target, ok := m.audio.Format.SiblingFor(to)
	if !ok {
		if from == to {
			return nil
		}
		return ErrCodecSwitchNotASiblingFormat
	}
	if m.activeFormat == target {
		return nil
	}
	outboundStranded := m.audio.IO == media.AudioIOEncoded && m.audio.Format.Codec != to
	if e.mediaStats.CodecSwitches >= stats.CodecFlapLimit {
		return ErrCodecSwitchLatched
	}
	m.activeFormat = target
	m.pipe.SetAudioMLOWProfile(target.RTPProfile == media.AudioRTPProfileMLOW)
	if pcm := m.pcm; pcm != nil {
		pcm.decoder.Reset()
		if source == MediaCodecDecisionContent && !pcm.lastPacketDecoded {
			pcm.jitter = pcm.jitter[:0]
			pcm.priming = true
			pcm.primingTicks = 0
		}
	}
	if e.mediaStats.CodecSwitches != ^uint16(0) {
		e.mediaStats.CodecSwitches++
	}
	if e.logger != nil {
		e.logger.Info("voip audio codec switched", "call_id", e.callID, "from", from, "to", to, "source", source)
	}
	e.pushEvent(AudioCodecSwitchedEvent{From: from, To: to, Source: source, PacketsObserved: packetsObserved})
	if outboundStranded {
		e.pushEvent(AudioCodecSourceIsFixedEvent{Sending: m.audio.Format.Codec, PeerExpects: to, Source: source})
	}
	return nil
}

func (e *CallEngine) ActiveAudioCodec() (media.AudioCodec, bool) {
	if e.media == nil {
		return 0, false
	}
	return e.media.activeFormat.Codec, true
}

func (e *CallEngine) ActiveAudioFormat() (media.AudioFormat, bool) {
	if e.media == nil {
		return media.AudioFormat{}, false
	}
	return e.media.activeFormat, true
}

func (e *CallEngine) NoteAudioSinkDropped(frames uint32) {
	e.mediaStats.AudioSinkDropped = stats.SatAdd32(e.mediaStats.AudioSinkDropped, frames)
}

func (e *CallEngine) NoteVideoSinkDropped(accessUnits uint32) {
	e.mediaStats.VideoSinkDropped = stats.SatAdd32(e.mediaStats.VideoSinkDropped, accessUnits)
}

func (e *CallEngine) ResetVideoFEC() {
	if e.media != nil && e.media.video != nil {
		e.media.video.pipe.resetSendFEC()
	}
}

func (e *CallEngine) NoteVideoFECSent(bytesSent int) {
	e.mediaStats.VideoFECSent = stats.SatAdd32(e.mediaStats.VideoFECSent, 1)
	e.mediaStats.VideoFECBytesSent = stats.SatAdd64(e.mediaStats.VideoFECBytesSent, uint64(bytesSent))
}

func (e *CallEngine) NoteInboundDropped(packets uint32) {
	e.mediaStats.InboundPipeDropped = stats.SatAdd32(e.mediaStats.InboundPipeDropped, packets)
}

func (e *CallEngine) pollAudioHealth(now stats.Millis) {
	alarm, ok := e.health.Poll(now, &e.mediaStats)
	if !ok {
		return
	}
	var event CallEvent
	if alarm.Kind == stats.AlarmSilent {
		event = AudioSilentEvent{
			SilentForMS:    alarm.SilentForMS,
			RTPReceived:    alarm.RTPReceived,
			FramesProduced: alarm.FramesProduced,
			DominantReason: alarm.DominantReason,
		}
	} else {
		event = AudioReceptionStalledEvent{SilentForMS: alarm.SilentForMS}
	}
	if e.logger != nil {
		e.logger.Warn("voip audio health", "call_id", e.callID, "event", event)
	}
	e.pushEvent(event)
}

func (e *CallEngine) retransmitGroupReactions(now stats.Millis) {
	for {
		group := e.group
		if group == nil || len(group.pendingReactions) == 0 || now < group.pendingReactions[0].nextAt {
			return
		}
		pending := group.pendingReactions[0]
		group.pendingReactions = append(group.pendingReactions[:0], group.pendingReactions[1:]...)
		packet := group.appData.ProtectAudio(pending.payload)
		e.push(TransmitOutput{Packet: packet})
		if pending.remaining > 0 {
			pending.remaining--
		}
		if pending.remaining != 0 {
			pending.nextAt = nextTick(pending.nextAt, now, appDataRetransmitMS)
			group.pendingReactions = append(group.pendingReactions, pending)
		}
	}
}

func (e *CallEngine) rtcpWallclockAt(monotonicNow stats.Millis) uint64 {
	return stats.SatAdd64(e.rtcpWallclockOriginMs, stats.SatSub64(monotonicNow, e.rtcpMonotonicOrigin))
}

func (e *CallEngine) announceAudioRTCPSession() {
	if !e.groupEpochReady() {
		return
	}
	m := e.media
	if m == nil || m.audioRTCPAnnounced {
		return
	}
	packet := m.pipe.AudioSourceDescription()
	m.audioRTCPAnnounced = true
	e.push(TransmitOutput{Packet: packet})
}

func (e *CallEngine) noteAudioHandedOver(now stats.Millis) {
	if e.media != nil {
		e.media.pipe.noteAudioHandedOver(now)
	}
}

func sortedReports(m map[string]*media.RTPReceptionStats, now stats.Millis) []media.RTCPReceptionReport {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var reports []media.RTCPReceptionReport
	for _, key := range keys {
		if report, ok := m[key].Report(now); ok {
			reports = append(reports, report)
		}
	}
	return reports
}

func (e *CallEngine) emitSenderReports(monotonicMs stats.Millis, wallclockMs uint64) {
	if !e.groupEpochReady() {
		return
	}
	var audioReports, videoReports []media.RTCPReceptionReport
	isGroup := e.group != nil
	if isGroup {
		audioReports = sortedReports(e.group.audioReception, monotonicMs)
		videoReports = sortedReports(e.group.videoReception, monotonicMs)
	}
	m := e.media
	if m == nil {
		return
	}
	clockRate := m.audio.Format.RTPClockRate
	if isGroup {
		if len(audioReports) == 0 {
			e.push(TransmitOutput{Packet: m.pipe.audioSenderReport(wallclockMs, monotonicMs, clockRate, nil)})
		} else {
			for i := range audioReports {
				e.push(TransmitOutput{Packet: m.pipe.audioSenderReport(wallclockMs, monotonicMs, clockRate, &audioReports[i])})
			}
		}
		if v := m.video; v != nil && v.active && !v.sendGated {
			if len(videoReports) == 0 {
				e.push(TransmitOutput{Packet: v.pipe.videoSenderReport(wallclockMs, monotonicMs, nil)})
			} else {
				for i := range videoReports {
					e.push(TransmitOutput{Packet: v.pipe.videoSenderReport(wallclockMs, monotonicMs, &videoReports[i])})
				}
			}
		}
		return
	}
	var audioReport *media.RTCPReceptionReport
	if report, ok := m.audioReception.Report(monotonicMs); ok {
		audioReport = &report
	}
	e.push(TransmitOutput{Packet: m.pipe.audioSenderReport(wallclockMs, monotonicMs, clockRate, audioReport)})
	if v := m.video; v != nil && v.active && !v.sendGated {
		var videoReport *media.RTCPReceptionReport
		if report, ok := v.reception.Report(monotonicMs); ok {
			videoReport = &report
		}
		e.push(TransmitOutput{Packet: v.pipe.videoSenderReport(wallclockMs, monotonicMs, videoReport)})
	}
}

func (e *CallEngine) onPacket(now stats.Millis, pkt []byte) {
	unwrapped, err := media.UnwrapGroupForwardingPacket(pkt)
	if err != nil {
		e.mediaStats.ForwardingEnvelopeRejected = stats.SatAdd32(e.mediaStats.ForwardingEnvelopeRejected, 1)
		return
	}
	payload := unwrapped.Payload
	switch media.ClassifyRelayPacket(payload) {
	case media.RelayPacketStun:
		e.onStun(now, payload)
	case media.RelayPacketRTP:
		e.onRTP(now, payload)
	case media.RelayPacketRTCP:
		e.onRTCP(now, payload)
	default:
		e.mediaStats.RelayPacketUnclassified = stats.SatAdd32(e.mediaStats.RelayPacketUnclassified, 1)
	}
}

func containsUint32(values []uint32, v uint32) bool {
	for _, x := range values {
		if x == v {
			return true
		}
	}
	return false
}

func (e *CallEngine) onRTCP(now stats.Millis, pkt []byte) {
	if e.group != nil {
		if !e.groupEpochReady() {
			return
		}
		if e.media == nil {
			return
		}
		audioSSRC := e.media.pipe.SendSSRC()
		var videoSSRC uint32
		hasVideo := e.media.video != nil
		if hasVideo {
			videoSSRC = e.media.video.pipe.SendSSRC()
		}
		participant, ok := e.group.registry.UnprotectRTCP(pkt)
		if !ok {
			return
		}
		summary, ok := media.SummarizeRTCP(participant.Payload)
		if !ok {
			return
		}
		if hasVideo && requestsKeyframe(summary.Feedback, videoSSRC) && e.media.video != nil {
			e.media.video.keyframeRequired = true
			e.announceVideoKeyframe()
		}
		if sender, ntpSeconds, ntpFraction, ok := media.ParseSenderReportTiming(participant.Payload); ok && e.group != nil {
			if stream, ok := e.group.registry.senderReportStream(participant.ParticipantID, sender); ok {
				target := e.group.audioReception
				if stream == groupMediaStreamVideo {
					target = e.group.videoReception
				}
				reception, ok := target[participant.ParticipantID]
				if !ok {
					reception = &media.RTPReceptionStats{}
					target[participant.ParticipantID] = reception
				}
				reception.ObserveSenderReport(sender, ntpSeconds, ntpFraction, now)
			}
		}
		e.pushEvent(RTCPReceivedEvent{
			ReportsAudio:    containsUint32(summary.ReferencedSSRCs, audioSSRC),
			ReportsVideo:    hasVideo && containsUint32(summary.ReferencedSSRCs, videoSSRC),
			PacketTypes:     summary.PacketTypes,
			SenderSSRC:      summary.SenderSSRC,
			ReferencedSSRCs: summary.ReferencedSSRCs,
			ReportBlocks:    summary.ReportBlocks,
			Feedback:        summary.Feedback,
		})
		return
	}
	m := e.media
	if m == nil {
		return
	}
	newlyNeedsKeyframe := false
	audioSSRC := m.pipe.SendSSRC()
	var videoSSRC uint32
	hasVideo := m.video != nil
	if hasVideo {
		videoSSRC = m.video.pipe.SendSSRC()
	}
	plain, ok := m.pipe.UnprotectRTCP(pkt)
	if !ok {
		return
	}
	summary, ok := media.SummarizeRTCP(plain)
	if !ok {
		return
	}
	if hasVideo && requestsKeyframe(summary.Feedback, videoSSRC) {
		newlyNeedsKeyframe = true
		m.video.keyframeRequired = true
	}
	if hasVideo {
		for i := len(summary.ReportBlocks) - 1; i >= 0; i-- {
			if summary.ReportBlocks[i].SSRC == videoSSRC {
				m.video.pipe.observeSendLoss(summary.ReportBlocks[i].FractionLost)
				break
			}
		}
		for _, sequence := range nackedVideoSequences(summary.Feedback, videoSSRC) {
			e.mediaStats.VideoNACKRequested = stats.SatAdd32(e.mediaStats.VideoNACKRequested, 1)
			if m.video.active && !m.video.sendGated {
				if packet, ok := m.video.sent.resend(sequence); ok {
					e.mediaStats.VideoRetransmitted = stats.SatAdd32(e.mediaStats.VideoRetransmitted, 1)
					e.push(RetransmitVideoOutput{Packet: packet})
				}
			}
		}
	}
	if sender, ntpSeconds, ntpFraction, ok := media.ParseSenderReportTiming(plain); ok {
		m.audioReception.ObserveSenderReport(sender, ntpSeconds, ntpFraction, now)
		if m.video != nil {
			m.video.reception.ObserveSenderReport(sender, ntpSeconds, ntpFraction, now)
		}
	}
	event := RTCPReceivedEvent{
		ReportsAudio:    containsUint32(summary.ReferencedSSRCs, audioSSRC),
		ReportsVideo:    hasVideo && containsUint32(summary.ReferencedSSRCs, videoSSRC),
		PacketTypes:     summary.PacketTypes,
		SenderSSRC:      summary.SenderSSRC,
		ReferencedSSRCs: summary.ReferencedSSRCs,
		ReportBlocks:    summary.ReportBlocks,
		Feedback:        summary.Feedback,
	}
	if newlyNeedsKeyframe {
		e.announceVideoKeyframe()
	}
	e.pushEvent(event)
}

func (e *CallEngine) onStun(now stats.Millis, pkt []byte) {
	if msgType, ok := stun.MessageType(pkt); ok && msgType == stun.MsgBindingRequest {
		if reqTx, ok := stun.TransactionID(pkt); ok && len(reqTx) == 12 {
			var tx12 [12]byte
			copy(tx12[:], reqTx)
			key := e.integrityKey
			if key == nil {
				key = []byte{}
			}
			resp := stun.EncodeRequest(stun.MsgBindingSuccess, tx12, nil, key, true)
			e.push(TransmitOutput{Packet: resp})
		}
	}
	matchesAllocation := false
	if e.hasAllocateTransactionID {
		if tx, ok := stun.TransactionID(pkt); ok && bytes.Equal(tx, e.allocateTransactionID[:]) {
			matchesAllocation = true
		}
	}
	if e.allocatePending && matchesAllocation && stun.IsAllocateOrBindingSuccess(pkt) {
		wasAllocated := e.allocated
		e.allocatePending = false
		e.allocated = true
		e.allocateDeadline = stats.Never
		e.logDebug("voip relay allocated", "call_id", e.callID)
		if !wasAllocated {
			e.pushEvent(RelayAllocatedEvent{})
			if e.group == nil {
				e.RequireVideoKeyframe()
			}
			if e.media != nil {
				e.rtcpDeadline = now + rtcpMS
				if e.group == nil && (e.direction == signaling.CallDirectionIncoming || e.peerHasAnswered) {
					e.health.MediaStarted(now)
				}
				e.announceAudioRTCPSession()
			}
			e.maybePublishMediaConnected()
		}
		return
	}
	if e.allocatePending && matchesAllocation && e.allocateDeadline != stats.Never && stun.IsAllocateError(pkt) {
		if code, ok := stun.ParseErrorCode(pkt); ok {
			e.allocateDeadline = stats.Never
			e.allocatePending = false
			e.allocated = false
			e.terminated = true
			e.logDebug("voip relay allocate failed", "call_id", e.callID, "code", code)
			e.pushEvent(RelayAllocateFailedEvent{Code: code})
		}
	}
}

func (e *CallEngine) onRTP(now stats.Millis, pkt []byte) {
	wireHeader, ok := media.ParseRTPHeader(pkt)
	if !ok {
		e.mediaStats.RelayPacketUnclassified = stats.SatAdd32(e.mediaStats.RelayPacketUnclassified, 1)
		return
	}
	if e.group != nil {
		e.onGroupRTP(now, pkt, wireHeader)
		return
	}
	m := e.media
	if m == nil {
		return
	}
	audioCarrier := false
	if headerLen, ok := media.RTPHeaderByteLength(pkt); ok && len(pkt) >= headerLen && len(pkt)-headerLen >= m.warpMITagLen {
		payloadLen := len(pkt) - headerLen - m.warpMITagLen
		if offset, ok := media.ParseWhatsAppAudioPiggybackOffset(pkt); ok {
			audioCarrier = offset > 0 && offset < payloadLen
		}
	}
	if wireHeader.PayloadType == media.RTPPayloadTypeH264 {
		var piggybacked []byte
		hasPiggybacked := false
		var videoLost uint16
		var reassembly VideoReassemblyStats
		hasReassembly := false
		if audioCarrier {
			e.health.MediaStarted(now)
			e.health.OnRTP(now)
		}
		var err error
		switch v := m.video; {
		case v != nil && v.active:
			var split videoPacketSplit
			split, err = v.pipe.unprotectVideoPacketHeld(pkt, now)
			if err == nil {
				reassembly = v.pipe.TakeReassemblyStats()
				hasReassembly = true
				header := split.header
				if v.inboundMatches(header.SSRC) {
					v.reception.Observe(header.SSRC, header.SequenceNumber, header.Timestamp, now, media.VideoClockRate)
					v.reception.CountPayload(header.SSRC, split.payloadLen)
				}
				videoLost = v.missingBefore(header.SSRC, header.SequenceNumber)
				if videoLost > 0 {
					v.inboundGapTimestamp = header.Timestamp
					v.hasInboundGapTimestamp = true
				}
				playOutVideo(&e.outbox, v, split.completed, e.peerVideoOrientation)
				if split.audio != nil {
					piggybacked = split.audio
					hasPiggybacked = true
				}
			}
		case v != nil:
			var payload []byte
			_, payload, err = v.pipe.unprotectWithoutPicture(pkt)
			if err == nil {
				if _, audio, ok := media.SplitWhatsAppAudioPiggyback(pkt, payload); ok {
					piggybacked = audio
					hasPiggybacked = true
				}
			}
		default:
			var payload []byte
			_, payload, err = m.pipe.unprotectVideoWithoutPlane(pkt)
			if err == nil {
				if _, audio, ok := media.SplitWhatsAppAudioPiggyback(pkt, payload); ok {
					piggybacked = audio
					hasPiggybacked = true
				}
			}
		}
		if err == nil {
			e.mediaStats.VideoRTPReceived = stats.SatAdd32(e.mediaStats.VideoRTPReceived, 1)
		} else if errors.Is(err, errSRTPAuthenticationFailed) {
			e.mediaStats.VideoSRTPUnprotectFailed = stats.SatAdd32(e.mediaStats.VideoSRTPUnprotectFailed, 1)
			if audioCarrier {
				e.mediaStats.SRTPUnprotectFailed = stats.SatAdd32(e.mediaStats.SRTPUnprotectFailed, 1)
			}
		}
		unrepaired := hasReassembly && reassembly.FEC.GapsSkipped > 0
		if hasReassembly {
			foldVideoReassembly(&e.mediaStats, &reassembly)
		}
		e.playRecoveredAudio(now, piggybacked, hasPiggybacked)
		if videoLost > 0 {
			e.mediaStats.VideoRTPLost = stats.SatAdd32(e.mediaStats.VideoRTPLost, uint32(videoLost))
		}
		if unrepaired {
			e.RequestPeerKeyframe(now, MediaKeyframeCoalesced)
		}
		return
	}
	if e.group == nil {
		e.health.MediaStarted(now)
	}
	e.health.OnRTP(now)
	if !m.activeFormat.AcceptsRTPPayloadType(wireHeader.PayloadType) {
		e.mediaStats.RTPPayloadTypeUnexpected = stats.SatAdd32(e.mediaStats.RTPPayloadTypeUnexpected, 1)
		e.mediaStats.LastUnexpectedPayloadType = wireHeader.PayloadType
		var piggybacked []byte
		hasPiggybacked := false
		var repaired VideoReassemblyStats
		hasRepaired := false
		_, payload, err := m.pipe.unprotectAuxiliary(pkt)
		switch {
		case err == nil:
			e.mediaStats.AuxiliaryRTPAuthenticated = stats.SatAdd32(e.mediaStats.AuxiliaryRTPAuthenticated, 1)
			mediaPart := payload
			if part, audio, ok := media.SplitWhatsAppAudioPiggyback(pkt, payload); ok {
				mediaPart = part
				piggybacked = audio
				hasPiggybacked = true
			}
			if wireHeader.PayloadType == media.RTPPayloadTypeVideoFEC && m.video != nil && m.video.active {
				v := m.video
				completed := v.pipe.repairVideo(mediaPart, now)
				playOutVideo(&e.outbox, v, completed, e.peerVideoOrientation)
				repaired = v.pipe.TakeReassemblyStats()
				hasRepaired = true
			}
		case errors.Is(err, errSRTPAuthenticationFailed) && audioCarrier:
			e.mediaStats.SRTPUnprotectFailed = stats.SatAdd32(e.mediaStats.SRTPUnprotectFailed, 1)
		}
		unrepaired := hasRepaired && repaired.FEC.GapsSkipped > 0
		if hasRepaired {
			foldVideoReassembly(&e.mediaStats, &repaired)
		}
		if unrepaired {
			e.RequestPeerKeyframe(now, MediaKeyframeCoalesced)
		}
		e.playRecoveredAudio(now, piggybacked, hasPiggybacked)
		return
	}
	header, payload, err := m.pipe.unprotectAudioChecked(pkt)
	switch {
	case err == nil:
		e.onAudioRTP(now, header, payload, media.ReceivedPayloadLen(pkt, payload))
	case errors.Is(err, errSRTPAuthenticationFailed):
		e.mediaStats.SRTPUnprotectFailed = stats.SatAdd32(e.mediaStats.SRTPUnprotectFailed, 1)
	case errors.Is(err, errSRTPInvalidPacket):
		e.mediaStats.RelayPacketUnclassified = stats.SatAdd32(e.mediaStats.RelayPacketUnclassified, 1)
	}
}

func (e *CallEngine) playRecoveredAudio(now stats.Millis, carrier []byte, hasCarrier bool) {
	var recovered [][]byte
	if e.media != nil && e.media.video != nil {
		recovered = e.media.video.pipe.takeRecoveredAudio()
	}
	for _, audio := range recovered {
		if hasCarrier {
			current, okCurrent := media.ParseRTPHeader(carrier)
			rebuilt, okRebuilt := media.ParseRTPHeader(audio)
			if okCurrent && okRebuilt && current.SSRC == rebuilt.SSRC && int32(current.Timestamp-rebuilt.Timestamp) <= 0 {
				hasCarrier = false
				e.onPiggybackedAudio(now, carrier)
			}
		}
		e.onRecoveredAudio(now, audio)
	}
	if hasCarrier {
		e.onPiggybackedAudio(now, carrier)
	}
}

func (e *CallEngine) onRecoveredAudio(now stats.Millis, packet []byte) {
	if header, ok := media.ParseRTPHeader(packet); ok && e.media != nil && e.media.audioReception.IsAtOrBeforeLatestTimestamp(header.SSRC, header.Timestamp) {
		return
	}
	e.onPiggybackedAudio(now, packet)
}

func (e *CallEngine) expireVideoHold(now stats.Millis) {
	if e.group != nil || e.media == nil {
		return
	}
	v := e.media.video
	if v == nil || !v.active {
		return
	}
	deadline, ok := v.pipe.videoHoldDeadline()
	if !ok || now < deadline {
		return
	}
	completed := v.pipe.pollVideoHold(now)
	playOutVideo(&e.outbox, v, completed, e.peerVideoOrientation)
	reassembly := v.pipe.TakeReassemblyStats()
	foldVideoReassembly(&e.mediaStats, &reassembly)
	e.playRecoveredAudio(now, nil, false)
	if reassembly.FEC.GapsSkipped > 0 {
		e.RequestPeerKeyframe(now, MediaKeyframeCoalesced)
	}
}

func (e *CallEngine) onPiggybackedAudio(now stats.Millis, packet []byte) {
	header, ok := media.ParseRTPHeader(packet)
	if !ok {
		e.mediaStats.RelayPacketUnclassified = stats.SatAdd32(e.mediaStats.RelayPacketUnclassified, 1)
		return
	}
	m := e.media
	if m == nil {
		return
	}
	if !m.activeFormat.AcceptsRTPPayloadType(header.PayloadType) {
		e.mediaStats.RTPPayloadTypeUnexpected = stats.SatAdd32(e.mediaStats.RTPPayloadTypeUnexpected, 1)
		e.mediaStats.LastUnexpectedPayloadType = header.PayloadType
		return
	}
	payload, ok := media.PlainRTPPayload(packet)
	if !ok {
		return
	}
	if !m.pipe.acceptCarriedAudio(header) {
		return
	}
	e.mediaStats.PiggybackedAudioReceived = stats.SatAdd32(e.mediaStats.PiggybackedAudioReceived, 1)
	e.onAudioRTP(now, header, append([]byte(nil), payload...), len(payload))
}
