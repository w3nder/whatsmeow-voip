package engine

import (
	"bytes"
	"crypto/subtle"
	"errors"
	"slices"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/appdata"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/srtp"
	"github.com/w3nder/whatsmeow-voip/stun"
)

const (
	maxBufferedEpochs     = 8
	relayStreamSlotCount  = 9
	groupMediaEpochLength = 32
)

type epochKey struct {
	key []byte
}

func newEpochKey(value []byte) (epochKey, bool) {
	if len(value) != groupMediaEpochLength {
		return epochKey{}, false
	}
	return epochKey{key: bytes.Clone(value)}, true
}

func (k epochKey) equals(other []byte) bool {
	return len(other) == groupMediaEpochLength && subtle.ConstantTimeCompare(k.key, other) == 1
}

func (k *epochKey) scrub() {
	clear(k.key)
	k.key = nil
}

type GroupRosterApply uint8

const (
	GroupRosterApplied GroupRosterApply = iota
	GroupRosterStale
)

type GroupEpochApply uint8

const (
	GroupEpochInstalled GroupEpochApply = iota
	GroupEpochBuffered
	GroupEpochStale
	GroupEpochDuplicate
)

var (
	ErrGroupMediaIdentityMismatch        = errors.New("group media call identity mismatch")
	ErrGroupMediaInvalidSnapshot         = errors.New("group media snapshot is invalid")
	ErrGroupMediaInvalidEpoch            = errors.New("group media epoch must contain exactly 32 bytes")
	ErrGroupMediaConflictingEpoch        = errors.New("group media epoch conflicts with an existing transaction")
	ErrGroupMediaLocalParticipantRemoved = errors.New("the local participant is no longer connected to the group call")
	ErrGroupMediaPipeline                = errors.New("group media pipeline could not be constructed")
)

type ParticipantMedia struct {
	ParticipantID string
	UserJID       types.JID
	DeviceJID     types.JID
	PID           *uint32
	Header        media.RTPHeader
	Payload       []byte
}

type ParticipantVideo struct {
	ParticipantID string
	UserJID       types.JID
	DeviceJID     types.JID
	PID           *uint32
	Header        media.RTPHeader
	AccessUnits   []TimestampedAccessUnit
	payloadLen    int
}

type participantReceiver struct {
	participantID string
	userJID       types.JID
	deviceJID     types.JID
	pid           *uint32
	audioSSRC     uint32
	videoSSRC     uint32
	appDataSSRC   uint32
	videoEnabled  bool
	audio         *MediaPipeline
	appData       *MediaPipeline
	video         *VideoPipeline
}

type groupMediaStream uint8

const (
	groupMediaStreamAudio groupMediaStream = iota
	groupMediaStreamVideo
)

type GroupAudioReject uint8

const (
	GroupAudioUnroutable GroupAudioReject = iota
	GroupAudioUnprotect
)

func (r GroupAudioReject) Error() string {
	if r == GroupAudioUnprotect {
		return "group audio packet did not authenticate"
	}
	return "group audio packet has no route"
}

type installedEpoch struct {
	set         bool
	transaction uint32
	key         epochKey
}

type GroupMediaRegistry struct {
	callID            string
	callCreator       types.JID
	selfLID           string
	selfDevice        types.JID
	samplesPerPacket  uint32
	warpMITagLen      int
	videoTSStride     uint32
	rosterTransaction uint32
	hasRoster         bool
	receivers         map[string]*participantReceiver
	audioRoutes       map[uint32]string
	videoRoutes       map[uint32]string
	appDataRoutes     map[uint32]string
	rtcpRoutes        map[uint32]string
	installedEpoch    installedEpoch
	pendingEpochs     map[uint32]epochKey
}

func NewGroupMediaRegistry(callID string, callCreator types.JID, selfLID types.JID, samplesPerPacket uint32, warpMITagLen int, videoTSStride uint32) (*GroupMediaRegistry, error) {
	if samplesPerPacket == 0 || videoTSStride == 0 || !validWarpMITagLen(warpMITagLen) {
		return nil, ErrGroupMediaPipeline
	}
	return &GroupMediaRegistry{
		callID:           callID,
		callCreator:      callCreator,
		selfLID:          stun.FormatE2ESRTPParticipantID(selfLID.String()),
		selfDevice:       selfLID,
		samplesPerPacket: samplesPerPacket,
		warpMITagLen:     warpMITagLen,
		videoTSStride:    videoTSStride,
		receivers:        make(map[string]*participantReceiver),
		audioRoutes:      make(map[uint32]string),
		videoRoutes:      make(map[uint32]string),
		appDataRoutes:    make(map[uint32]string),
		rtcpRoutes:       make(map[uint32]string),
		pendingEpochs:    make(map[uint32]epochKey),
	}, nil
}

func (g *GroupMediaRegistry) SeedDirectPeer(callKey []byte, userJID, deviceJID types.JID, video bool) error {
	receiver, err := g.buildReceiver(callKey, userJID, deviceJID, nil, video)
	if err != nil {
		return err
	}
	g.receivers[receiver.participantID] = receiver
	return g.rebuildRoutes()
}

func (g *GroupMediaRegistry) signalingOrientationChanged(participant types.JID, orientation uint8, orientations map[types.JID]uint8) {
	for _, receiver := range g.receivers {
		old, ok := orientations[receiver.deviceJID]
		if !ok {
			old = orientations[receiver.userJID]
		}
		newValue := old
		_, deviceKnown := orientations[receiver.deviceJID]
		if receiver.deviceJID == participant || (receiver.userJID == participant && !deviceKnown) {
			newValue = orientation
		}
		if old != newValue && receiver.video != nil {
			receiver.video.clearFrameOrientation()
		}
	}
}

func (g *GroupMediaRegistry) RosterTransaction() (uint32, bool) {
	return g.rosterTransaction, g.hasRoster
}

func (g *GroupMediaRegistry) InstalledEpochTransaction() (uint32, bool) {
	return g.installedEpoch.transaction, g.installedEpoch.set
}

func (g *GroupMediaRegistry) installedEpochBytes() (uint32, []byte, bool) {
	if !g.installedEpoch.set {
		return 0, nil, false
	}
	return g.installedEpoch.transaction, g.installedEpoch.key.key, true
}

func (g *GroupMediaRegistry) ActiveParticipantIDs() []string {
	ids := make([]string, 0, len(g.receivers))
	for _, receiver := range g.receivers {
		if receiver.audio != nil {
			ids = append(ids, receiver.participantID)
		}
	}
	slices.Sort(ids)
	return ids
}

func (g *GroupMediaRegistry) activePIDs() []uint32 {
	pids := make([]uint32, 0, len(g.receivers))
	for _, receiver := range g.receivers {
		if receiver.pid != nil {
			pids = append(pids, *receiver.pid)
		}
	}
	slices.Sort(pids)
	return slices.Compact(pids)
}

func (g *GroupMediaRegistry) activeDeviceIDs() []string {
	ids := make([]string, 0, len(g.receivers))
	for id := range g.receivers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (g *GroupMediaRegistry) participantsWithPIDChanges(update *signaling.GroupCallUpdate) []string {
	var out []string
	for _, active := range activeDevices(update, g.selfDevice) {
		participantID := stun.FormatE2ESRTPParticipantID(active.device.JID.String())
		if receiver, ok := g.receivers[participantID]; ok && pidMigrated(receiver.pid, active.device.PID) {
			out = append(out, participantID)
		}
	}
	return out
}

func (g *GroupMediaRegistry) senderReportStream(participantID string, senderSSRC uint32) (groupMediaStream, bool) {
	receiver, ok := g.receivers[participantID]
	if !ok {
		return 0, false
	}
	if receiver.audio != nil && receiver.audioSSRC == senderSSRC {
		return groupMediaStreamAudio, true
	}
	if receiver.videoEnabled && receiver.video != nil && receiver.videoSSRC == senderSSRC {
		return groupMediaStreamVideo, true
	}
	return 0, false
}

func copyPID(pid *uint32) *uint32 {
	if pid == nil {
		return nil
	}
	v := *pid
	return &v
}

func (g *GroupMediaRegistry) ApplyGroupUpdate(update *signaling.GroupCallUpdate) (GroupRosterApply, error) {
	if err := g.validateUpdate(update); err != nil {
		return 0, err
	}
	if g.hasRoster && update.TransactionID <= g.rosterTransaction {
		return GroupRosterStale, nil
	}
	active := activeDevices(update, g.selfDevice)
	if len(active) == 0 {
		g.receivers = make(map[string]*participantReceiver)
		if err := g.rebuildRoutes(); err != nil {
			return 0, err
		}
		g.rosterTransaction = update.TransactionID
		g.hasRoster = true
		if err := g.installBestPendingEpoch(); err != nil {
			return 0, err
		}
		return GroupRosterApplied, nil
	}
	isVideo := update.Media == "video"
	previous := g.receivers
	g.receivers = make(map[string]*participantReceiver)
	next := make(map[string]*participantReceiver, len(active))
	for _, entry := range active {
		participant, device := entry.participant, entry.device
		participantID := stun.FormatE2ESRTPParticipantID(device.JID.String())
		var receiver *participantReceiver
		var err error
		if existing, ok := previous[participantID]; ok {
			delete(previous, participantID)
			switch {
			case pidMigrated(existing.pid, device.PID):
				if g.installedEpoch.set {
					receiver, err = g.buildReceiver(g.installedEpoch.key.key, participant.JID, device.JID, device.PID, isVideo)
				} else {
					receiver = g.receiverWithoutKeys(participant.JID, device.JID, device.PID)
				}
			case isVideo && existing.video == nil && g.installedEpoch.set:
				receiver, err = g.buildReceiver(g.installedEpoch.key.key, participant.JID, device.JID, device.PID, true)
				if err == nil {
					receiver.audio = existing.audio
					receiver.appData = existing.appData
				}
			default:
				receiver = existing
			}
		} else if g.installedEpoch.set {
			receiver, err = g.buildReceiver(g.installedEpoch.key.key, participant.JID, device.JID, device.PID, isVideo)
		} else {
			receiver = g.receiverWithoutKeys(participant.JID, device.JID, device.PID)
		}
		if err != nil {
			return 0, err
		}
		receiver.userJID = participant.JID
		receiver.deviceJID = device.JID
		receiver.pid = copyPID(device.PID)
		if update.Media == "audio" && receiver.videoEnabled && receiver.video != nil {
			receiver.video.resetDepacketizer()
		}
		receiver.videoEnabled = isVideo
		next[participantID] = receiver
	}
	g.receivers = next
	g.rosterTransaction = update.TransactionID
	g.hasRoster = true
	if err := g.installBestPendingEpoch(); err != nil {
		return 0, err
	}
	if err := g.rebuildRoutes(); err != nil {
		return 0, err
	}
	return GroupRosterApplied, nil
}

func (g *GroupMediaRegistry) ApplyRawEpoch(transactionID uint32, rawEpoch []byte) (GroupEpochApply, error) {
	if transactionID == 0 || len(rawEpoch) != groupMediaEpochLength {
		return 0, ErrGroupMediaInvalidEpoch
	}
	if g.installedEpoch.set {
		if transactionID < g.installedEpoch.transaction {
			return GroupEpochStale, nil
		}
		if transactionID == g.installedEpoch.transaction {
			if g.installedEpoch.key.equals(rawEpoch) {
				return GroupEpochDuplicate, nil
			}
			return 0, ErrGroupMediaConflictingEpoch
		}
	}
	if pending, ok := g.pendingEpochs[transactionID]; ok {
		if pending.equals(rawEpoch) {
			return GroupEpochDuplicate, nil
		}
		return 0, ErrGroupMediaConflictingEpoch
	}
	if !g.hasRoster || transactionID > g.rosterTransaction {
		key, ok := newEpochKey(rawEpoch)
		if !ok {
			return 0, ErrGroupMediaInvalidEpoch
		}
		g.pendingEpochs[transactionID] = key
		if len(g.pendingEpochs) > maxBufferedEpochs {
			farthest, found := maxPendingTransaction(g.pendingEpochs, ^uint32(0))
			if !found {
				return 0, ErrGroupMediaInvalidEpoch
			}
			evicted := g.pendingEpochs[farthest]
			evicted.scrub()
			delete(g.pendingEpochs, farthest)
		}
		return GroupEpochBuffered, nil
	}
	if err := g.installEpoch(transactionID, rawEpoch); err != nil {
		return 0, err
	}
	return GroupEpochInstalled, nil
}

func maxPendingTransaction(pending map[uint32]epochKey, ceiling uint32) (uint32, bool) {
	var best uint32
	found := false
	for transaction := range pending {
		if transaction <= ceiling && (!found || transaction > best) {
			best = transaction
			found = true
		}
	}
	return best, found
}

func (g *GroupMediaRegistry) UnprotectAudio(packet []byte) (ParticipantMedia, error) {
	header, ok := media.ParseRTPHeader(packet)
	if !ok {
		return ParticipantMedia{}, GroupAudioUnroutable
	}
	participantID, ok := g.audioRoutes[header.SSRC]
	if !ok {
		return ParticipantMedia{}, GroupAudioUnroutable
	}
	receiver, ok := g.receivers[participantID]
	if !ok || receiver.audio == nil {
		return ParticipantMedia{}, GroupAudioUnroutable
	}
	header, payload, ok := receiver.audio.UnprotectAudio(packet)
	if !ok {
		return ParticipantMedia{}, GroupAudioUnprotect
	}
	return ParticipantMedia{
		ParticipantID: participantID,
		UserJID:       receiver.userJID,
		DeviceJID:     receiver.deviceJID,
		PID:           copyPID(receiver.pid),
		Header:        header,
		Payload:       payload,
	}, nil
}

type participantStream struct {
	participantID string
	ssrc          uint32
}

func (g *GroupMediaRegistry) videoStreams() []participantStream {
	var streams []participantStream
	for ssrc, id := range g.videoRoutes {
		receiver, ok := g.receivers[id]
		if !ok || !receiver.videoEnabled || receiver.video == nil {
			continue
		}
		if _, has := receiver.video.inboundSSRC(); !has {
			continue
		}
		streams = append(streams, participantStream{participantID: id, ssrc: ssrc})
	}
	slices.SortFunc(streams, func(a, b participantStream) int {
		switch {
		case a.ssrc < b.ssrc:
			return -1
		case a.ssrc > b.ssrc:
			return 1
		default:
			return 0
		}
	})
	return streams
}

func (g *GroupMediaRegistry) UnprotectVideo(packet []byte) (ParticipantVideo, bool) {
	header, ok := media.ParseRTPHeader(packet)
	if !ok {
		return ParticipantVideo{}, false
	}
	participantID, ok := g.videoRoutes[header.SSRC]
	if !ok {
		return ParticipantVideo{}, false
	}
	receiver, ok := g.receivers[participantID]
	if !ok || !receiver.videoEnabled || receiver.video == nil {
		return ParticipantVideo{}, false
	}
	split, err := receiver.video.unprotectVideoPacketSplit(packet)
	if err != nil {
		return ParticipantVideo{}, false
	}
	return ParticipantVideo{
		ParticipantID: participantID,
		UserJID:       receiver.userJID,
		DeviceJID:     receiver.deviceJID,
		PID:           copyPID(receiver.pid),
		Header:        split.header,
		AccessUnits:   split.completed,
		payloadLen:    split.payloadLen,
	}, true
}

func (g *GroupMediaRegistry) UnprotectAppData(packet []byte) (ParticipantMedia, bool) {
	header, ok := media.ParseRTPHeader(packet)
	if !ok {
		return ParticipantMedia{}, false
	}
	participantID, ok := g.appDataRoutes[header.SSRC]
	if !ok {
		return ParticipantMedia{}, false
	}
	receiver, ok := g.receivers[participantID]
	if !ok || receiver.appData == nil {
		return ParticipantMedia{}, false
	}
	header, payload, ok := receiver.appData.UnprotectAudio(packet)
	if !ok || header.PayloadType != media.RTPPayloadTypeAppData {
		return ParticipantMedia{}, false
	}
	return ParticipantMedia{
		ParticipantID: participantID,
		UserJID:       receiver.userJID,
		DeviceJID:     receiver.deviceJID,
		PID:           copyPID(receiver.pid),
		Header:        header,
		Payload:       payload,
	}, true
}

func (g *GroupMediaRegistry) UnprotectRTCP(packet []byte) (ParticipantMedia, bool) {
	ssrc, ok := media.ParseRTCPSenderSSRC(packet)
	if !ok {
		return ParticipantMedia{}, false
	}
	participantID, ok := g.rtcpRoutes[ssrc]
	if !ok {
		return ParticipantMedia{}, false
	}
	receiver, ok := g.receivers[participantID]
	if !ok || receiver.audio == nil {
		return ParticipantMedia{}, false
	}
	payload, ok := receiver.audio.UnprotectRTCP(packet)
	if !ok {
		return ParticipantMedia{}, false
	}
	return ParticipantMedia{
		ParticipantID: participantID,
		UserJID:       receiver.userJID,
		DeviceJID:     receiver.deviceJID,
		PID:           copyPID(receiver.pid),
		Header:        media.RTPHeader{SSRC: ssrc},
		Payload:       payload,
	}, true
}

func (g *GroupMediaRegistry) installBestPendingEpoch() error {
	if !g.hasRoster {
		return nil
	}
	transaction, found := maxPendingTransaction(g.pendingEpochs, g.rosterTransaction)
	if !found {
		return nil
	}
	epoch, ok := g.pendingEpochs[transaction]
	if !ok {
		return ErrGroupMediaInvalidEpoch
	}
	delete(g.pendingEpochs, transaction)
	err := g.installEpoch(transaction, epoch.key)
	epoch.scrub()
	if err != nil {
		return err
	}
	for pending, key := range g.pendingEpochs {
		if pending <= transaction {
			key.scrub()
			delete(g.pendingEpochs, pending)
		}
	}
	return nil
}

func (g *GroupMediaRegistry) installEpoch(transactionID uint32, rawEpoch []byte) error {
	epoch, ok := newEpochKey(rawEpoch)
	if !ok {
		return ErrGroupMediaInvalidEpoch
	}
	for _, receiver := range g.receivers {
		if _, ok := srtp.DeriveE2EKeysFromRaw(epoch.key, receiver.participantID); !ok {
			return ErrGroupMediaInvalidEpoch
		}
		if _, ok := srtp.DeriveSRTCPKeysFromRaw(epoch.key, receiver.participantID); !ok {
			return ErrGroupMediaInvalidEpoch
		}
	}
	receiverIDs := make([]string, 0, len(g.receivers))
	for id := range g.receivers {
		receiverIDs = append(receiverIDs, id)
	}
	for _, participantID := range receiverIDs {
		receiver, ok := g.receivers[participantID]
		if !ok {
			return ErrGroupMediaPipeline
		}
		if receiver.audio == nil {
			rebuilt, err := g.buildReceiver(epoch.key, receiver.userJID, receiver.deviceJID, receiver.pid, receiver.videoEnabled)
			if err != nil {
				return err
			}
			g.receivers[participantID] = rebuilt
			continue
		}
		if !receiver.audio.RekeyRecvFromRawPreservingROC(epoch.key, receiver.participantID) {
			return ErrGroupMediaPipeline
		}
		if receiver.appData == nil || !receiver.appData.RekeyRecvFromRawPreservingROC(epoch.key, receiver.participantID) {
			return ErrGroupMediaPipeline
		}
		if receiver.video != nil && !receiver.video.RekeyRecvFromRawPreservingROC(epoch.key, receiver.participantID) {
			return ErrGroupMediaPipeline
		}
	}
	if g.installedEpoch.set {
		g.installedEpoch.key.scrub()
	}
	g.installedEpoch = installedEpoch{set: true, transaction: transactionID, key: epoch}
	return g.rebuildRoutes()
}

func (g *GroupMediaRegistry) buildReceiver(key []byte, userJID, deviceJID types.JID, pid *uint32, video bool) (*participantReceiver, error) {
	participantID := stun.FormatE2ESRTPParticipantID(deviceJID.String())
	audioSSRC := stun.DeriveWasmParticipantSSRC(g.callID, participantID, 0)
	videoSSRC := stun.DeriveVideoParticipantSSRC(g.callID, participantID)
	appDataSSRC := stun.DeriveWasmParticipantSSRC(g.callID, participantID, stun.AppDataSSRCSlotWord)
	audio, ok := NewMediaPipeline(MediaPipelineParams{
		CallKey:          key,
		SelfLID:          g.selfLID,
		PeerLID:          participantID,
		SSRC:             audioSSRC,
		SamplesPerPacket: g.samplesPerPacket,
		WarpMITagLen:     g.warpMITagLen,
	})
	if !ok {
		return nil, ErrGroupMediaPipeline
	}
	appData, ok := NewMediaPipeline(MediaPipelineParams{
		CallKey:          key,
		SelfLID:          g.selfLID,
		PeerLID:          participantID,
		SSRC:             appDataSSRC,
		SamplesPerPacket: appdata.AppDataRTPTimestampStride,
		WarpMITagLen:     g.warpMITagLen,
	})
	if !ok {
		return nil, ErrGroupMediaPipeline
	}
	if !appData.SetAudioPayloadType(media.RTPPayloadTypeAppData) {
		return nil, ErrGroupMediaPipeline
	}
	appData.SetAudioMLOWProfile(false)
	var videoPipeline *VideoPipeline
	if video {
		videoPipeline, ok = NewVideoPipeline(VideoPipelineParams{
			CallKey:      key,
			SelfLID:      g.selfLID,
			PeerLID:      participantID,
			SSRC:         videoSSRC,
			TSStride:     g.videoTSStride,
			WarpMITagLen: g.warpMITagLen,
		})
		if !ok {
			return nil, ErrGroupMediaPipeline
		}
	}
	return &participantReceiver{
		participantID: participantID,
		userJID:       userJID,
		deviceJID:     deviceJID,
		pid:           copyPID(pid),
		audioSSRC:     audioSSRC,
		videoSSRC:     videoSSRC,
		appDataSSRC:   appDataSSRC,
		videoEnabled:  videoPipeline != nil,
		audio:         audio,
		appData:       appData,
		video:         videoPipeline,
	}, nil
}

func (g *GroupMediaRegistry) receiverWithoutKeys(userJID, deviceJID types.JID, pid *uint32) *participantReceiver {
	participantID := stun.FormatE2ESRTPParticipantID(deviceJID.String())
	return &participantReceiver{
		participantID: participantID,
		userJID:       userJID,
		deviceJID:     deviceJID,
		pid:           copyPID(pid),
		audioSSRC:     stun.DeriveWasmParticipantSSRC(g.callID, participantID, 0),
		videoSSRC:     stun.DeriveVideoParticipantSSRC(g.callID, participantID),
		appDataSSRC:   stun.DeriveWasmParticipantSSRC(g.callID, participantID, stun.AppDataSSRCSlotWord),
	}
}

func insertUniqueRoute(routes map[uint32]string, ssrc uint32, participantID string) bool {
	if _, exists := routes[ssrc]; exists {
		routes[ssrc] = participantID
		return false
	}
	routes[ssrc] = participantID
	return true
}

func (g *GroupMediaRegistry) rebuildRoutes() error {
	audioRoutes := make(map[uint32]string)
	videoRoutes := make(map[uint32]string)
	appDataRoutes := make(map[uint32]string)
	rtcpRoutes := make(map[uint32]string)
	for _, receiver := range g.receivers {
		if receiver.audio != nil && !insertUniqueRoute(audioRoutes, receiver.audioSSRC, receiver.participantID) {
			return ErrGroupMediaInvalidSnapshot
		}
		if receiver.videoEnabled && receiver.video != nil && !insertUniqueRoute(videoRoutes, receiver.videoSSRC, receiver.participantID) {
			return ErrGroupMediaInvalidSnapshot
		}
		if receiver.appData != nil && !insertUniqueRoute(appDataRoutes, receiver.appDataSSRC, receiver.participantID) {
			return ErrGroupMediaInvalidSnapshot
		}
		if receiver.audio != nil {
			for slot := uint32(0); slot < relayStreamSlotCount; slot++ {
				ssrc := stun.DeriveWasmParticipantSSRC(g.callID, receiver.participantID, slot)
				if !insertUniqueRoute(rtcpRoutes, ssrc, receiver.participantID) {
					return ErrGroupMediaInvalidSnapshot
				}
			}
		}
	}
	g.audioRoutes = audioRoutes
	g.videoRoutes = videoRoutes
	g.appDataRoutes = appDataRoutes
	g.rtcpRoutes = rtcpRoutes
	return nil
}

func (g *GroupMediaRegistry) validateUpdate(update *signaling.GroupCallUpdate) error {
	if update.CallID != g.callID || update.CallCreator != g.callCreator {
		return ErrGroupMediaIdentityMismatch
	}
	if len(update.Participants) > signaling.GroupCallMaxParticipants || (update.Media != "audio" && update.Media != "video") {
		return ErrGroupMediaInvalidSnapshot
	}
	return validateGroupMediaSnapshot(update)
}

func pidMigrated(existing, incoming *uint32) bool {
	if existing == nil {
		return false
	}
	return incoming == nil || *existing != *incoming
}

func validateGroupMediaSnapshot(update *signaling.GroupCallUpdate) error {
	if signaling.ValidateGroupSnapshotForMedia(update) != nil {
		return ErrGroupMediaInvalidSnapshot
	}
	return nil
}

type activeDevice struct {
	participant *signaling.GroupCallParticipant
	device      *signaling.GroupCallDevice
}

func activeDevices(update *signaling.GroupCallUpdate, localDevice types.JID) []activeDevice {
	var out []activeDevice
	for i := range update.Participants {
		participant := &update.Participants[i]
		if !participant.IsConnected() {
			continue
		}
		for j := range participant.Devices {
			device := &participant.Devices[j]
			if device.PID == nil {
				continue
			}
			if signaling.GroupDeviceIsLocal(participant, device, localDevice) {
				continue
			}
			out = append(out, activeDevice{participant: participant, device: device})
		}
	}
	return out
}
