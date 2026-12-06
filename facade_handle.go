package voip

import (
	"context"
	"iter"
	"sync"
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

var errCallNoLongerActive = MediaError("call no longer active")

type CallTerminationKind uint8

const (
	CallTerminationPeerNotified CallTerminationKind = iota
	CallTerminationPartlyNotified
	CallTerminationLocalOnly
	CallTerminationAlreadyEnded
)

type CallTermination struct {
	Kind        CallTerminationKind
	Notified    int
	Unconfirmed int
	Err         error
}

func (t CallTermination) PeerNotified() bool {
	return t.Kind == CallTerminationPeerNotified
}

type CallEvents struct {
	mailbox *engine.Mailbox[engine.MediaEvent]
}

func (e *CallEvents) Recv(ctx context.Context) (engine.MediaEvent, error) {
	return e.mailbox.Recv(ctx)
}

func (e *CallEvents) TryRecv() (engine.MediaEvent, error) {
	return e.mailbox.TryRecv()
}

func (e *CallEvents) All(ctx context.Context) iter.Seq[engine.MediaEvent] {
	return func(yield func(engine.MediaEvent) bool) {
		for {
			event, err := e.mailbox.Recv(ctx)
			if err != nil || !yield(event) {
				return
			}
		}
	}
}

type CallHandle struct {
	client      *Client
	host        DirectCallHost
	callID      string
	generation  uint64
	peerJID     types.JID
	callCreator types.JID
	registry    *engine.CallRegistry
	state       *DirectCallState
	muted       *atomic.Bool
	video       *videoShared
	eventsMu    sync.Mutex
	events      *engine.Mailbox[engine.MediaEvent]
	ended       *endedFlag
	media       engine.VoipMediaSession
}

func (h *CallHandle) CallID() string {
	return h.callID
}

func (h *CallHandle) Generation() uint64 {
	return h.generation
}

func (h *CallHandle) Phase() (signaling.CallPhase, bool) {
	return h.registry.PhaseIfCurrent(h.callID, h.generation)
}

func (h *CallHandle) MediaConnected() bool {
	return h.registry.MediaConnectedIfCurrent(h.callID, h.generation)
}

func (h *CallHandle) MediaStats() engine.MediaStats {
	if h.media == nil {
		return engine.MediaStats{}
	}
	return h.media.Stats()
}

func (h *CallHandle) InitialPeerJID() types.JID {
	return h.peerJID
}

func (h *CallHandle) PeerJID() types.JID {
	if h.registry.GroupStateIfCurrent(h.callID, h.generation) != nil {
		return callServiceJID(h.callID)
	}
	if device, ok := h.registry.AnsweringDeviceIfCurrent(h.callID, h.generation); ok {
		return device
	}
	return h.peerJID
}

func (h *CallHandle) terminateTargets() []types.JID {
	if h.registry.GroupStateIfCurrent(h.callID, h.generation) != nil {
		return []types.JID{callServiceJID(h.callID)}
	}
	session, ok := h.registry.SnapshotIfCurrent(h.callID, h.generation)
	if !ok {
		return []types.JID{h.peerJID}
	}
	if session.AnsweringDevice != nil {
		return []types.JID{*session.AnsweringDevice}
	}
	if len(session.RingDevices) > 0 {
		return append([]types.JID(nil), session.RingDevices...)
	}
	return []types.JID{h.peerJID}
}

func (h *CallHandle) CallCreator() types.JID {
	return h.callCreator
}

func (h *CallHandle) GroupState() *signaling.GroupCallState {
	return h.registry.GroupStateIfCurrent(h.callID, h.generation)
}

func (h *CallHandle) IsVideo() bool {
	if self, peer, ok := h.registry.VideoStates(h.callID, h.generation); ok && (self == signaling.VideoEnabled || peer == signaling.VideoEnabled) {
		return true
	}
	session, ok := h.registry.SnapshotIfCurrent(h.callID, h.generation)
	return ok && session.IsVideo
}

func (h *CallHandle) IsGroup() bool {
	return h.registry.IsGroupCallIfCurrent(h.callID, h.generation)
}

func (h *CallHandle) ensureCurrent() error {
	if current, ok := h.registry.GenerationOf(h.callID); ok && current == h.generation {
		return nil
	}
	return errCallNoLongerActive
}

func (h *CallHandle) nativeClient() (*Client, error) {
	if h.client == nil {
		return nil, MediaError("operation requires native group/video call control")
	}
	return h.client, nil
}

func (h *CallHandle) nativeHost() (NativeCallHost, error) {
	if h.client == nil {
		return nil, MediaError("operation requires native group/video call control")
	}
	return h.client.host, nil
}

func ensureGroupInviteCapacity(snapshot *signaling.GroupCallUpdate, existingOnly bool) error {
	if !existingOnly && len(snapshot.Participants) >= signaling.GroupCallMaxParticipants {
		return MediaError("group participant limit reached")
	}
	connected := 0
	for _, participant := range snapshot.Participants {
		if participantConnected(participant) {
			connected++
		}
	}
	if snapshot.ConnectedLimit != 0 && connected >= int(snapshot.ConnectedLimit) {
		return MediaError("group connected-participant limit reached")
	}
	return nil
}

func participantConnected(participant signaling.GroupCallParticipant) bool {
	return participant.State != nil && *participant.State == "connected"
}

func groupInviteTargetMatches(participant signaling.GroupCallParticipant, target, requestedTarget types.JID) bool {
	matches := func(candidate types.JID) bool {
		for _, identity := range []types.JID{target, requestedTarget} {
			if candidate.User == identity.User && candidate.Server == identity.Server {
				return true
			}
		}
		return false
	}
	if matches(participant.JID) {
		return true
	}
	if participant.PN != nil && matches(*participant.PN) {
		return true
	}
	for _, device := range participant.Devices {
		if matches(device.JID) {
			return true
		}
	}
	return false
}

func currentGroupInviteOfferContext(registry *engine.CallRegistry, callID string, generation uint64, target, requestedTarget types.JID, existingOnly bool) ([]signaling.GroupCallParticipant, bool, error) {
	if state := registry.GroupStateIfCurrent(callID, generation); state != nil {
		if snapshot := state.Snapshot(); snapshot != nil {
			var member *signaling.GroupCallParticipant
			for i := range snapshot.Participants {
				if groupInviteTargetMatches(snapshot.Participants[i], target, requestedTarget) {
					member = &snapshot.Participants[i]
					break
				}
			}
			if err := ensureGroupInviteCapacity(snapshot, existingOnly); err != nil {
				return nil, false, err
			}
			var participants []signaling.GroupCallParticipant
			if existingOnly {
				if member == nil {
					return nil, false, MediaError("ring target does not belong to the call")
				}
				if participantConnected(*member) {
					return nil, false, MediaError("ring target is already connected")
				}
				for _, participant := range snapshot.Participants {
					if participantConnected(participant) && !groupInviteTargetMatches(participant, target, requestedTarget) {
						participants = append(participants, participant)
					}
				}
			} else {
				if member != nil {
					return nil, false, MediaError("invite target already belongs to the call")
				}
				for _, participant := range snapshot.Participants {
					if participantConnected(participant) {
						participants = append(participants, participant)
					}
				}
			}
			return participants, snapshot.Media == "video", nil
		}
	}
	if existingOnly {
		return nil, false, MediaError("ring target does not belong to an authoritative group roster")
	}
	session, ok := registry.SnapshotIfCurrent(callID, generation)
	if !ok {
		return nil, false, MediaError("call is no longer active")
	}
	participants, ok := registry.GroupInviteFallbackRoster(callID, generation)
	if !ok {
		return nil, false, MediaError("active device capabilities are not ready for group promotion")
	}
	return participants, session.IsVideo, nil
}

func groupVideoUpgradeAllowed(group *signaling.GroupCallState) bool {
	if room := group.WaitingRoom(); room != nil && room.Media == signaling.CallLinkAudio {
		return false
	}
	snapshot := group.Snapshot()
	return snapshot != nil && snapshot.Media == "video"
}

func (h *CallHandle) InviteParticipant(ctx context.Context, target types.JID) error {
	return h.sendParticipantInvite(ctx, target, false)
}

func (h *CallHandle) RingParticipant(ctx context.Context, target types.JID) error {
	return h.sendParticipantInvite(ctx, target, true)
}

func (h *CallHandle) lockGroupTransition(ctx context.Context) (func(), error) {
	lock, ok := h.registry.GroupTransitionLock(h.callID, h.generation)
	if !ok {
		return nil, MediaError("call is no longer active")
	}
	if !lock.Lock(ctx.Done()) {
		return nil, ctx.Err()
	}
	return lock.Unlock, nil
}

func (h *CallHandle) lockVideoTransition(ctx context.Context) (func(), error) {
	lock, ok := h.registry.VideoTransitionLock(h.callID, h.generation)
	if !ok {
		return nil, errCallNoLongerActive
	}
	if !lock.Lock(ctx.Done()) {
		return nil, ctx.Err()
	}
	return lock.Unlock, nil
}

func (h *CallHandle) sendParticipantInvite(ctx context.Context, target types.JID, existingOnly bool) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	native, err := h.nativeHost()
	if err != nil {
		return err
	}
	requestedTarget := target.ToNonAD()
	resolved, ok := native.ResolveRecipientToLID(ctx, target)
	if !ok {
		return ErrNoDevices
	}
	resolved = resolved.ToNonAD()
	initial, _, err := currentGroupInviteOfferContext(h.registry, h.callID, h.generation, resolved, requestedTarget, existingOnly)
	if err != nil {
		return err
	}
	if len(initial) == 0 {
		return MediaError("call has no connected invite roster")
	}
	devices, err := native.GetUserDevices(ctx, []types.JID{resolved})
	if err != nil {
		return SetupError(err.Error())
	}
	devices = DropHostedDevices(devices)
	if len(devices) == 0 {
		return ErrNoDevices
	}
	unlock, err := h.lockGroupTransition(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	participants, video, err := currentGroupInviteOfferContext(h.registry, h.callID, h.generation, resolved, requestedTarget, existingOnly)
	if err != nil {
		return err
	}
	if len(participants) == 0 {
		return MediaError("call has no connected invite roster")
	}
	node, err := signaling.BuildGroupInviteOffer(&signaling.GroupInviteOfferParams{
		CallID:            h.callID,
		ID:                h.host.GenerateRequestID(),
		To:                resolved,
		CallCreator:       h.callCreator,
		TargetDevices:     devices,
		Participants:      participants,
		Video:             video,
		DeviceOrientation: h.localVideoOrientation(),
	})
	if err != nil {
		return ResponseError(err.Error())
	}
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	if err := h.host.SendNode(ctx, node); err != nil {
		return asCallError(err)
	}
	return nil
}

func (h *CallHandle) SetHandRaised(ctx context.Context, raised bool) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	client, err := h.nativeClient()
	if err != nil {
		return err
	}
	return client.SetHandRaisedForGeneration(ctx, h.callID, h.callCreator, h.generation, raised)
}

func (h *CallHandle) SendReaction(emoji string) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	if h.registry.SendGroupReactionIfCurrent(h.callID, h.generation, emoji) {
		return nil
	}
	return MediaError("group app-data stream is unavailable")
}

func (h *CallHandle) StartScreenShare(ctx context.Context, screenShareID *uint32) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	client, err := h.nativeClient()
	if err != nil {
		return err
	}
	return client.SetScreenShareForGeneration(ctx, h.callID, h.callCreator, h.generation, signaling.ScreenShareStarted, screenShareID)
}

func (h *CallHandle) StopScreenShare(ctx context.Context) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	client, err := h.nativeClient()
	if err != nil {
		return err
	}
	return client.SetScreenShareForGeneration(ctx, h.callID, h.callCreator, h.generation, signaling.ScreenShareStopped, nil)
}

func (h *CallHandle) SetApprovalRequired(ctx context.Context, enabled bool) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	client, err := h.nativeClient()
	if err != nil {
		return err
	}
	return client.SetApprovalRequiredForGeneration(ctx, h.callID, h.callCreator, h.generation, enabled)
}

func (h *CallHandle) AdmitWaitingUser(ctx context.Context, user types.JID) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	client, err := h.nativeClient()
	if err != nil {
		return err
	}
	return client.AdmitWaitingUserForGeneration(ctx, h.callID, h.callCreator, h.generation, user)
}

func (h *CallHandle) DenyWaitingUser(ctx context.Context, user types.JID) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	client, err := h.nativeClient()
	if err != nil {
		return err
	}
	return client.DenyWaitingUserForGeneration(ctx, h.callID, h.callCreator, h.generation, user)
}

func (h *CallHandle) SetMuted(ctx context.Context, muted bool) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	unlock, err := LockAnswerTransition(ctx, h.host, h.callID)
	if err != nil {
		return err
	}
	defer unlock()
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	target, ok := h.muteTarget()
	if !ok {
		h.muted.Store(muted)
		return nil
	}
	if muted {
		h.muted.Store(true)
	}
	if err := AnnounceMutedLocked(ctx, h.host, h.callID, target, h.callCreator, h.generation, muted); err != nil {
		return err
	}
	h.muted.Store(muted)
	return nil
}

func (h *CallHandle) muteTarget() (types.JID, bool) {
	if h.registry.GroupStateIfCurrent(h.callID, h.generation) != nil {
		return callServiceJID(h.callID), true
	}
	session, ok := h.registry.SnapshotIfCurrent(h.callID, h.generation)
	if !ok {
		return types.JID{}, false
	}
	if session.Direction == signaling.CallDirectionIncoming {
		return session.PeerJID, true
	}
	if session.AnsweringDevice != nil {
		return *session.AnsweringDevice, true
	}
	return types.JID{}, false
}

func (h *CallHandle) IsMuted() bool {
	return h.muted.Load()
}

func (h *CallHandle) localVideoOrientation() uint8 {
	orientation, _ := h.registry.LocalVideoOrientation(h.callID, h.generation)
	return orientation
}

func (h *CallHandle) VideoStates() (signaling.VideoState, signaling.VideoState, bool) {
	return h.registry.VideoStates(h.callID, h.generation)
}

func (h *CallHandle) videoStateNode(to types.JID, state signaling.VideoState, dec string, withOrientation bool) *signaling.VideoStateParams {
	params := &signaling.VideoStateParams{
		CallID:      h.callID,
		To:          to,
		ID:          h.host.GenerateRequestID(),
		CallCreator: h.callCreator,
		State:       state,
	}
	if dec != "" {
		d := dec
		params.Dec = &d
	}
	if withOrientation {
		orientation := h.localVideoOrientation()
		params.DeviceOrientation = &orientation
	}
	return params
}

func (h *CallHandle) sendVideoState(ctx context.Context, state signaling.VideoState, dec string, withOrientation bool) error {
	node := signaling.BuildVideoState(h.videoStateNode(h.PeerJID(), state, dec, withOrientation))
	if err := h.host.SendNode(ctx, node); err != nil {
		return asCallError(err)
	}
	return nil
}

func (h *CallHandle) SetVideoOrientation(ctx context.Context, orientation uint8) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	if orientation > 3 {
		return MediaError("video orientation must be quarter turns in 0..=3")
	}
	unlock, err := h.lockVideoTransition(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	if !h.registry.SetLocalVideoOrientation(h.callID, h.generation, orientation) {
		return errCallNoLongerActive
	}
	self, _, ok := h.registry.VideoStates(h.callID, h.generation)
	phase, hasPhase := h.registry.PhaseIfCurrent(h.callID, h.generation)
	if !ok || self != signaling.VideoEnabled || !hasPhase || phase == signaling.CallPhaseRinging {
		return nil
	}
	if _, err := h.nativeClient(); err != nil {
		return err
	}
	return h.sendVideoState(ctx, signaling.VideoEnabled, VideoDecRequest, true)
}

func (h *CallHandle) StartVideo(ctx context.Context, source engine.VideoSource, sink engine.VideoSink) error {
	return h.beginVideo(ctx, source, sink, videoUpgradeRole{})
}

func (h *CallHandle) AcceptVideo(ctx context.Context, request engine.MediaVideoUpgradeToken, source engine.VideoSource, sink engine.VideoSink) error {
	return h.beginVideo(ctx, source, sink, videoUpgradeRole{accept: true, token: request})
}

func (h *CallHandle) RequestPeerKeyframe(urgency engine.MediaKeyframeUrgency) {
	h.video.sendControl(engine.RequestPeerKeyframeControl(urgency))
}

func (h *CallHandle) SetVideoFEC(config media.VideoFECConfig) {
	h.video.sendControl(engine.SetFECControl(config))
}

func (h *CallHandle) AnnounceVideoEnabled(ctx context.Context) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	unlock, err := h.lockVideoTransition(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	if _, err := h.nativeClient(); err != nil {
		return err
	}
	return h.sendVideoState(ctx, signaling.VideoEnabled, VideoDecRequest, true)
}

func (h *CallHandle) ensureGroupVideoAllowed() error {
	if group := h.registry.GroupStateIfCurrent(h.callID, h.generation); group != nil && !groupVideoUpgradeAllowed(group) {
		return MediaError("group media mode does not allow a video upgrade")
	}
	return nil
}

func (h *CallHandle) ReRequestVideoUpgrade(ctx context.Context) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	unlockGroup, err := h.lockGroupTransition(ctx)
	if err != nil {
		return err
	}
	defer unlockGroup()
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	if err := h.ensureGroupVideoAllowed(); err != nil {
		return err
	}
	unlock, err := h.lockVideoTransition(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	if _, err := h.nativeClient(); err != nil {
		return err
	}
	previous, epoch, ok := h.registry.ReRequestLocalVideo(h.callID, h.generation)
	if !ok {
		return h.unanswerableUpgradeRefusal("no outstanding video upgrade to re-request")
	}
	node := signaling.BuildVideoState(h.videoStateNode(h.PeerJID(), signaling.VideoUpgradeRequestV2, VideoDecRequest, true))
	h.spawnVideoUpgradeTimeout(epoch)
	if err := h.host.SendNode(ctx, node); err != nil {
		h.registry.RollbackReRequest(h.callID, h.generation, previous, epoch)
		return asCallError(err)
	}
	return nil
}

func (h *CallHandle) StopVideo(ctx context.Context) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	unlock, err := h.lockVideoTransition(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	h.stopLocalSource()
	h.registry.StopLocalVideo(h.callID, h.generation)
	if _, err := h.nativeClient(); err != nil {
		return err
	}
	return h.sendVideoState(ctx, signaling.VideoStopped, "", false)
}

func (h *CallHandle) ResumeVideo(ctx context.Context, source engine.VideoSource, sink engine.VideoSink) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	if source.RTPTimestampStride() == 0 {
		return MediaError("video RTP timestamp stride must be non-zero")
	}
	if _, err := h.nativeClient(); err != nil {
		return err
	}
	unlockGroup, err := h.lockGroupTransition(ctx)
	if err != nil {
		return err
	}
	defer unlockGroup()
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	if err := h.ensureGroupVideoAllowed(); err != nil {
		return err
	}
	unlock, err := h.lockVideoTransition(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	previous, ok := h.registry.ResumeLocalVideo(h.callID, h.generation)
	if !ok {
		return h.unresumableVideoRefusal()
	}
	h.video.attachEndpoints(source, sink, h.ended)
	if !h.registry.SetVideoTeardown(h.callID, h.generation, videoTeardownHook(h.video)) {
		h.video.detachEndpoints()
		h.registry.RestoreSelfVideoState(h.callID, h.generation, previous)
		return errCallNoLongerActive
	}
	h.video.sendControl(engine.SimpleVideoControl(engine.VideoControlEnable))
	if err := h.sendVideoState(ctx, signaling.VideoEnabled, VideoDecRequest, true); err != nil {
		h.releaseLocalVideo()
		h.registry.RestoreSelfVideoState(h.callID, h.generation, previous)
		return err
	}
	return nil
}

func (h *CallHandle) unresumableVideoRefusal() error {
	self, peer, ok := h.registry.VideoStates(h.callID, h.generation)
	switch {
	case !ok:
		return errCallNoLongerActive
	case self == signaling.VideoEnabled:
		return MediaError("own video direction is already sending")
	case self.IsUpgradeRequest():
		return MediaError("video upgrade already in progress")
	case peer.IsUpgradeRequest():
		return MediaError("answer the peer's upgrade request with accept_video() instead")
	default:
		return MediaError("call has no stopped video direction to resume; use start_video() to upgrade")
	}
}

func (h *CallHandle) stopLocalSource() {
	h.state.takePendingVideo(h.callID, h.generation)
	h.video.detachSource()
}

func (h *CallHandle) releaseLocalVideo() {
	releaseVideoEndpoints(h.registry, h.state, h.video, h.callID, h.generation)
}

func (h *CallHandle) beginVideo(ctx context.Context, source engine.VideoSource, sink engine.VideoSink, role videoUpgradeRole) error {
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	if source.RTPTimestampStride() == 0 {
		return MediaError("video RTP timestamp stride must be non-zero")
	}
	if _, err := h.nativeClient(); err != nil {
		return err
	}
	unlockGroup, err := h.lockGroupTransition(ctx)
	if err != nil {
		return err
	}
	defer unlockGroup()
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	unlockVideo, err := h.lockVideoTransition(ctx)
	if err != nil {
		return err
	}
	videoLocked := true
	defer func() {
		if videoLocked {
			unlockVideo()
		}
	}()
	if err := h.ensureCurrent(); err != nil {
		return err
	}
	if !role.accept {
		if err := h.ensureGroupVideoAllowed(); err != nil {
			return err
		}
	}
	var requestEpoch uint64
	hasEpoch := false
	if !role.accept {
		epoch, ok := h.registry.BeginLocalVideoRequest(h.callID, h.generation)
		if !ok {
			return h.unanswerableUpgradeRefusal("video transition already in progress")
		}
		requestEpoch, hasEpoch = epoch, true
	} else if role.token.Generation != h.generation || !h.registry.PeerVideoRequestIsCurrent(h.callID, role.token) {
		return ErrVideoUpgradeExpired
	}
	h.video.attachEndpoints(source, sink, h.ended)
	if !h.registry.SetVideoTeardown(h.callID, h.generation, videoTeardownHook(h.video)) {
		h.video.detachEndpoints()
		if hasEpoch {
			h.registry.EndLocalVideoRequest(h.callID, h.generation, requestEpoch)
		}
		return errCallNoLongerActive
	}
	if role.accept {
		h.video.sendControl(engine.SimpleVideoControl(engine.VideoControlEnable))
	} else {
		h.video.sendControl(engine.SimpleVideoControl(engine.VideoControlEnableAwaitingAccept))
	}
	peer := h.PeerJID()
	sendState := func(state signaling.VideoState, dec string) error {
		node := signaling.BuildVideoState(h.videoStateNode(peer, state, dec, true))
		if err := h.host.SendNode(ctx, node); err != nil {
			return asCallError(err)
		}
		return nil
	}
	var sendErr error
	if role.accept {
		sendErr = sendState(signaling.VideoUpgradeAccept, VideoDecAccept)
		if sendErr == nil {
			if sendErr = sendState(signaling.VideoEnabled, VideoDecRequest); sendErr != nil {
				vlog().Warn("voip: video upgrade handshake failed", "call_id", h.callID, "phase", "enabled_after_accept", "error", sendErr)
			}
		}
	} else {
		sendErr = sendState(signaling.VideoUpgradeRequestV2, VideoDecRequest)
	}
	if sendErr != nil {
		h.releaseLocalVideo()
		if hasEpoch {
			h.registry.EndLocalVideoRequest(h.callID, h.generation, requestEpoch)
		} else {
			h.registry.ResetVideo(h.callID, h.generation)
		}
		return sendErr
	}
	if !role.accept {
		videoLocked = false
		unlockVideo()
		h.spawnVideoUpgradeTimeout(requestEpoch)
		return nil
	}
	if !h.registry.CompletePeerVideoRequest(h.callID, role.token) {
		h.releaseLocalVideo()
		h.registry.ResetVideo(h.callID, h.generation)
		return ErrVideoUpgradeExpired
	}
	return nil
}

func (h *CallHandle) unanswerableUpgradeRefusal(otherwise string) error {
	_, peer, ok := h.registry.VideoStates(h.callID, h.generation)
	if ok && !peer.IsInactiveForCallMode() {
		return MediaError("call already has video; use resume_video() to re-add a stopped direction")
	}
	return MediaError(otherwise)
}

func (h *CallHandle) spawnVideoUpgradeTimeout(epoch uint64) {
	registry := h.registry
	state := h.state
	video := h.video
	host := h.host
	callID := h.callID
	generation := h.generation
	peer := h.PeerJID()
	callCreator := h.callCreator
	timeout := h.client.videoUpgradeTimeout
	announce := func(videoState signaling.VideoState) {
		node := signaling.BuildVideoState(&signaling.VideoStateParams{
			CallID:      callID,
			To:          peer,
			ID:          host.GenerateRequestID(),
			CallCreator: callCreator,
			State:       videoState,
		})
		if err := host.SendNode(context.Background(), node); err != nil {
			vlog().Warn("voip: failed to announce video upgrade state", "call_id", callID, "error", err)
		}
	}
	go func() {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		<-timer.C
		lock, ok := registry.VideoTransitionLock(callID, generation)
		if !ok {
			return
		}
		if !lock.Lock(nil) {
			return
		}
		defer lock.Unlock()
		if registry.AbortLocalVideoRequest(callID, generation, epoch) {
			releaseLocalVideoSource(state, video, callID, generation)
			announce(signaling.VideoStopped)
			return
		}
		if !registry.EndLocalVideoRequest(callID, generation, epoch) {
			return
		}
		releaseVideoEndpoints(registry, state, video, callID, generation)
		announce(signaling.VideoUpgradeCancelByTimeout)
	}()
}

func (h *CallHandle) HangupLocal() {
	removedRegistry := h.registry.RemoveIfCurrent(h.callID, h.generation)
	pending, removedPending := h.state.TakePendingOutgoingIfCurrent(h.callID, h.generation)
	if removedPending {
		pending.NotifyEnded()
	}
	if removedRegistry || removedPending {
		h.ended.notify()
	}
}

func (h *CallHandle) Terminate(ctx context.Context) CallTermination {
	if h.host == nil {
		h.HangupLocal()
		return CallTermination{Kind: CallTerminationLocalOnly, Err: MediaError("client dropped")}
	}
	defer TerminateLocalIfCurrent(h.host, h.callID, h.generation)
	unlock, err := LockAnswerTransition(ctx, h.host, h.callID)
	if err != nil {
		return CallTermination{Kind: CallTerminationLocalOnly, Err: err}
	}
	defer unlock()
	if current, ok := h.registry.GenerationOf(h.callID); !ok || current != h.generation {
		return CallTermination{Kind: CallTerminationAlreadyEnded}
	}
	targets := h.terminateTargets()
	delivery := TerminateForGeneration(ctx, h.host, h.callID, targets, h.callCreator, h.generation)
	switch {
	case delivery.Failure == nil:
		return CallTermination{Kind: CallTerminationPeerNotified}
	case delivery.Notified == 0:
		return CallTermination{Kind: CallTerminationLocalOnly, Err: delivery.Failure}
	default:
		return CallTermination{Kind: CallTerminationPartlyNotified, Notified: delivery.Notified, Unconfirmed: len(targets) - delivery.Notified}
	}
}

func (h *CallHandle) TakeEvents() *CallEvents {
	h.eventsMu.Lock()
	defer h.eventsMu.Unlock()
	if h.events == nil {
		return nil
	}
	events := &CallEvents{mailbox: h.events}
	h.events = nil
	return events
}

func (h *CallHandle) Ended() <-chan struct{} {
	return h.ended.done()
}

func (h *CallHandle) WaitEnded(ctx context.Context) error {
	return h.ended.wait(ctx)
}
