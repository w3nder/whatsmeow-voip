package voip

import (
	"context"
	"strings"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type CallLinkJoinRegistration struct {
	Join       signaling.CallLinkJoin
	Generation uint64
}

type waitingRoomUserAction uint8

const (
	waitingRoomAdmit waitingRoomUserAction = iota
	waitingRoomDeny
)

func callServiceJID(callID string) types.JID {
	return types.JID{User: callID, Server: signaling.CallServer}
}

func (c *Client) Reject(ctx context.Context, incoming *signaling.IncomingCall) error {
	var ringing *uint64
	if generation, ok := incoming.RingingGeneration(); ok {
		ringing = &generation
	}
	return c.rejectCallInner(ctx, callID(incoming), incoming.From, callCreator(incoming), ringing, incoming.Group == nil)
}

func (c *Client) RejectCall(ctx context.Context, id string, peer, creator types.JID) error {
	return c.rejectCallInner(ctx, id, peer, creator, nil, false)
}

func (c *Client) rejectCallInner(ctx context.Context, id string, peer, creator types.JID, ringingGeneration *uint64, directOffer bool) error {
	if id == "" {
		return ErrEmptyCallID
	}
	if directOffer && ringingGeneration != nil {
		epoch := c.DirectState().Epoch()
		unlock, err := c.LockAnswerTransition(ctx, id)
		if err != nil {
			return err
		}
		defer unlock()
		if err := c.DirectState().EnsureEpoch(epoch); err != nil {
			return err
		}
	}
	requestID := c.host.GenerateRequestID()
	stanza := signaling.BuildReject(id, peer, creator, requestID)
	registry := c.CallRegistry()
	if ringingGeneration != nil {
		var removed bool
		if directOffer {
			removed = registry.TakeCurrentRingingOffer(id, *ringingGeneration)
		} else {
			removed = registry.RejectRingingIfCurrent(id, *ringingGeneration)
		}
		if !removed {
			return ErrCallEndedDuringSetup
		}
	} else {
		generation, ok := registry.RingingGroupGeneration(id, creator)
		registry.TakeRinging(id)
		if ok {
			registry.RemoveIfCurrent(id, generation)
		}
	}
	if err := c.host.SendNode(ctx, stanza); err != nil {
		return asCallError(err)
	}
	return nil
}

func (c *Client) checkRetainedGroupInvite(incoming *signaling.IncomingCall) (signaling.OfferAction, uint64, error) {
	offer, ok := incoming.Action.(signaling.OfferAction)
	if !ok {
		return offer, 0, ErrNotAnOffer
	}
	if incoming.Group == nil {
		return offer, 0, MediaError("offer is not an active group invitation")
	}
	retained, ok := incoming.RingingGeneration()
	if !ok {
		return offer, 0, ErrCallEndedDuringSetup
	}
	generation, ok := c.CallRegistry().RingingGroupGeneration(offer.CallID, offer.CallCreator)
	if !ok || generation != retained {
		return offer, 0, ErrCallEndedDuringSetup
	}
	return offer, generation, nil
}

func (c *Client) sendRetainedGroupInviteAnswer(ctx context.Context, incoming *signaling.IncomingCall, build func(callID string, creator types.JID, id string, video bool) (waBinary.Node, error)) error {
	offer, generation, err := c.checkRetainedGroupInvite(incoming)
	if err != nil {
		return err
	}
	node, err := build(offer.CallID, offer.CallCreator, c.host.GenerateRequestID(), offer.IsVideo)
	if err != nil {
		return ResponseError(err.Error())
	}
	if err := c.host.SendNode(ctx, node); err != nil {
		return asCallError(err)
	}
	if current, ok := c.CallRegistry().RingingGroupGeneration(offer.CallID, offer.CallCreator); !ok || current != generation {
		return ErrCallEndedDuringSetup
	}
	return nil
}

func (c *Client) PreacceptGroupInvite(ctx context.Context, incoming *signaling.IncomingCall) error {
	return c.sendRetainedGroupInviteAnswer(ctx, incoming, signaling.BuildActiveGroupPreaccept)
}

func (c *Client) AcceptGroupInvite(ctx context.Context, incoming *signaling.IncomingCall) error {
	return c.sendRetainedGroupInviteAnswer(ctx, incoming, signaling.BuildActiveGroupAccept)
}

func (c *Client) CreateCallLink(ctx context.Context, linkMedia signaling.CallLinkMedia) (signaling.CallLink, error) {
	requestID := c.host.GenerateRequestID()
	request, err := signaling.BuildCallLinkCreate(linkMedia, requestID)
	if err != nil {
		return signaling.CallLink{}, ResponseError(err.Error())
	}
	link, err := executeCallServiceRequest(ctx, c, requestID, request, signaling.ParseCallLinkCreateAck)
	if err != nil {
		return signaling.CallLink{}, err
	}
	if link.Media != linkMedia {
		return signaling.CallLink{}, ResponseError("call-link creation changed the requested media mode")
	}
	return link, nil
}

func (c *Client) PreviewCallLink(ctx context.Context, tokenOrURL string, linkMedia signaling.CallLinkMedia) (signaling.CallLinkPreview, error) {
	token, err := NormalizeCallLinkToken(tokenOrURL, linkMedia)
	if err != nil {
		return signaling.CallLinkPreview{}, err
	}
	requestID := c.host.GenerateRequestID()
	request, err := signaling.BuildCallLinkQuery(token, linkMedia, requestID)
	if err != nil {
		return signaling.CallLinkPreview{}, ResponseError(err.Error())
	}
	preview, err := executeCallServiceRequest(ctx, c, requestID, request, signaling.ParseCallLinkQueryAck)
	if err != nil {
		return signaling.CallLinkPreview{}, err
	}
	if preview.Token != token || preview.Media != linkMedia {
		return signaling.CallLinkPreview{}, ResponseError("call-link preview changed the requested link identity")
	}
	return preview, nil
}

func (c *Client) JoinCallLink(ctx context.Context, tokenOrURL string, linkMedia signaling.CallLinkMedia) (signaling.CallLinkJoin, error) {
	return c.JoinCallLinkWithAudio(ctx, tokenOrURL, linkMedia, media.AudioFormatMLOW16kHz60ms)
}

func (c *Client) JoinCallLinkWithAudio(ctx context.Context, tokenOrURL string, linkMedia signaling.CallLinkMedia, audio media.AudioFormat) (signaling.CallLinkJoin, error) {
	registration, err := c.JoinCallLinkRegistrationWithAudio(ctx, tokenOrURL, linkMedia, audio)
	if err != nil {
		return signaling.CallLinkJoin{}, err
	}
	return registration.Join, nil
}

func (c *Client) JoinCallLinkRegistrationWithAudio(ctx context.Context, tokenOrURL string, linkMedia signaling.CallLinkMedia, audio media.AudioFormat) (CallLinkJoinRegistration, error) {
	if !c.callLinkJoinLane.Lock(ctx.Done()) {
		return CallLinkJoinRegistration{}, ctx.Err()
	}
	laneHeld := true
	releaseLane := func() {
		if laneHeld {
			laneHeld = false
			c.callLinkJoinLane.Unlock()
		}
	}
	defer releaseLane()
	ownLID, ok := c.host.OwnLID()
	if !ok {
		return CallLinkJoinRegistration{}, MediaError("no own LID")
	}
	token, err := NormalizeCallLinkToken(tokenOrURL, linkMedia)
	if err != nil {
		return CallLinkJoinRegistration{}, err
	}
	capability := signaling.OfferCapability(linkMedia == signaling.CallLinkVideo, audio)
	pendingJoin := c.beginCallLinkJoin()
	defer pendingJoin.release()
	join, err := executeCallLinkJoinRequest(ctx, c, token, linkMedia, capability)
	if err != nil {
		return CallLinkJoinRegistration{}, err
	}
	if join.Media != linkMedia {
		return CallLinkJoinRegistration{}, ResponseError("call-link response changed the requested media mode")
	}
	if join.CallID == "" {
		return CallLinkJoinRegistration{}, ErrEmptyCallID
	}
	if c.preparePendingCallLinkJoinRetry(join.CallID) {
		refreshed, err := executeCallLinkJoinRequest(ctx, c, token, linkMedia, capability)
		if err != nil {
			return CallLinkJoinRegistration{}, err
		}
		if refreshed.Media != linkMedia || refreshed.CallID != join.CallID || refreshed.CallCreator != join.CallCreator {
			return CallLinkJoinRegistration{}, ResponseError("call-link identity changed while refreshing admission state")
		}
		join = refreshed
	}
	session := signaling.NewOutgoingCallSession(join.CallID, callServiceJID(join.CallID), join.CallCreator)
	format := audio
	session.AudioFormat = &format
	session.IsVideo = linkMedia == signaling.CallLinkVideo
	if join.Group != nil {
		session.Group = cloneGroupUpdate(join.Group)
	}
	session.TransitionTo(signaling.CallPhaseCalling)
	if join.InWaitingRoom {
		session.TransitionTo(signaling.CallPhaseWaitingRoom)
	} else {
		session.TransitionTo(signaling.CallPhaseConnecting)
	}
	registry := c.CallRegistry()
	generation, _, ok := c.registerCallLinkSession(ctx, session, join.WaitingRoom, linkMedia, token)
	if !ok {
		return CallLinkJoinRegistration{}, ResponseError("call-link admission snapshot was rejected")
	}
	pendingJoin.release()
	releaseLane()
	armed := true
	defer func() {
		if armed {
			c.cleanupCallLinkRegistration(join.CallID, join.CallCreator, generation)
		}
	}()
	if join.InWaitingRoom && join.WaitingRoom == nil {
		return CallLinkJoinRegistration{}, ResponseError("call-link join omitted its waiting-room state")
	}
	registry.SetGroupInviteSelfDevice(join.CallID, generation, signaling.NewGroupCallDevice(ownLID).WithCapability(1, capability))
	rekeyRequired := join.Group != nil && join.Group.RekeyRequested
	stillWaiting, err := c.synchronizeCallLinkAdmission(ctx, join, generation, rekeyRequired)
	if err != nil {
		return CallLinkJoinRegistration{}, err
	}
	if stillWaiting {
		heartbeatErr := c.WaitingRoomHeartbeat(ctx, join.CallID, join.CallCreator)
		stillWaiting, err = c.synchronizeCallLinkAdmission(ctx, join, generation, rekeyRequired)
		if err != nil {
			return CallLinkJoinRegistration{}, err
		}
		if stillWaiting && heartbeatErr != nil {
			return CallLinkJoinRegistration{}, heartbeatErr
		}
	}
	if stillWaiting {
		c.startWaitingRoomHeartbeat(join.CallID, join.CallCreator, generation)
	}
	armed = false
	return CallLinkJoinRegistration{Join: *join, Generation: generation}, nil
}

func (c *Client) cleanupCallLinkRegistration(id string, creator types.JID, generation uint64) {
	c.tasks.Add(1)
	go func() {
		defer c.tasks.Done()
		ctx := context.Background()
		unlock, err := c.LockAnswerTransition(ctx, id)
		if err != nil {
			return
		}
		defer unlock()
		phase, ok := c.CallRegistry().RemoveIfCurrentWithPhase(id, generation)
		if !ok || phase == signaling.CallPhaseWaitingRoom {
			return
		}
		SendAnswerTerminate(ctx, c.host, id, callServiceJID(id), creator)
	}()
}

func (c *Client) groupTransitionLock(id string, generation uint64) (*engine.TransitionLock, bool) {
	current, lock, ok := c.CallRegistry().CurrentGroupTransition(id)
	if !ok || current != generation {
		return nil, false
	}
	return lock, true
}

func (c *Client) synchronizeCallLinkAdmission(ctx context.Context, join *signaling.CallLinkJoin, generation uint64, rekeyRequired bool) (bool, error) {
	registry := c.CallRegistry()
	lock, ok := c.groupTransitionLock(join.CallID, generation)
	if !ok {
		return false, ErrCallEndedDuringSetup
	}
	if !lock.Lock(ctx.Done()) {
		return false, ctx.Err()
	}
	defer lock.Unlock()
	state := registry.GroupStateIfCurrent(join.CallID, generation)
	if state == nil {
		return false, ErrCallEndedDuringSetup
	}
	if room := state.WaitingRoom(); room != nil {
		join.WaitingRoomEnabled = room.Enabled
		join.IsAdmin = room.IsAdmin
		join.WaitingRoom = cloneWaitingRoom(room)
	}
	phase, ok := registry.PhaseIfCurrent(join.CallID, generation)
	if !ok {
		return false, ErrCallEndedDuringSetup
	}
	if phase == signaling.CallPhaseWaitingRoom {
		join.InWaitingRoom = true
		return true, nil
	}
	snapshot := state.Snapshot()
	if snapshot == nil {
		return false, MediaError("admitted call link has no authoritative group snapshot")
	}
	update := cloneGroupUpdate(snapshot)
	join.InWaitingRoom = false
	join.Group = update
	retained, hasRetained := registry.PendingGroupEpochTransactionIfCurrent(join.CallID, generation)
	if (rekeyRequired || update.RekeyRequested) && (!hasRetained || retained < update.TransactionID) {
		fanout, err := c.FanoutGroupEpoch(ctx, update)
		if err != nil {
			return false, err
		}
		err = fanout.Commit(func(epoch []byte) error {
			if !registry.SendGroupEpochIfCurrent(join.CallID, generation, update.TransactionID, append([]byte(nil), epoch...)) {
				return MediaError("call-link group epoch could not be retained")
			}
			return nil
		})
		if err != nil {
			return false, err
		}
	}
	return false, nil
}

func (c *Client) activeGeneration(id string) (uint64, error) {
	generation, ok := c.CallRegistry().GenerationOf(id)
	if !ok {
		return 0, MediaError("call is no longer active")
	}
	return generation, nil
}

func (c *Client) SetApprovalRequired(ctx context.Context, id string, creator types.JID, enabled bool) error {
	generation, err := c.activeGeneration(id)
	if err != nil {
		return err
	}
	return c.SetApprovalRequiredForGeneration(ctx, id, creator, generation, enabled)
}

func (c *Client) SetApprovalRequiredForGeneration(ctx context.Context, id string, creator types.JID, generation uint64, enabled bool) error {
	registry := c.CallRegistry()
	lock, ok := c.groupTransitionLock(id, generation)
	if !ok {
		return MediaError("call is no longer active")
	}
	if !lock.Lock(ctx.Done()) {
		return ctx.Err()
	}
	defer lock.Unlock()
	if err := c.ensureWaitingRoomAdminIfCurrent(id, generation); err != nil {
		return err
	}
	requestID := c.host.GenerateRequestID()
	request, err := signaling.BuildWaitingRoomToggle(id, creator, enabled, requestID)
	if err != nil {
		return ResponseError(err.Error())
	}
	if _, err := executeCallServiceRequest(ctx, c, requestID, request, func(node *waBinary.Node) (struct{}, error) {
		return struct{}{}, signaling.ParseWaitingRoomToggleAck(node)
	}); err != nil {
		return err
	}
	if registry.SetWaitingRoomEnabledIfCurrent(id, generation, enabled) {
		return nil
	}
	return MediaError("call was replaced while applying group control")
}

func (c *Client) WaitingRoomHeartbeat(ctx context.Context, id string, creator types.JID) error {
	node, err := signaling.BuildWaitingRoomHeartbeat(id, creator, c.host.GenerateRequestID())
	if err != nil {
		return ResponseError(err.Error())
	}
	return c.sendGroupControl(ctx, id, node)
}

func (c *Client) AdmitWaitingUser(ctx context.Context, id string, creator, user types.JID) error {
	generation, err := c.activeGeneration(id)
	if err != nil {
		return err
	}
	return c.AdmitWaitingUserForGeneration(ctx, id, creator, generation, user)
}

func (c *Client) AdmitWaitingUserForGeneration(ctx context.Context, id string, creator types.JID, generation uint64, user types.JID) error {
	return c.waitingRoomUserActionForGeneration(ctx, id, creator, generation, user, waitingRoomAdmit)
}

func (c *Client) DenyWaitingUser(ctx context.Context, id string, creator, user types.JID) error {
	generation, err := c.activeGeneration(id)
	if err != nil {
		return err
	}
	return c.DenyWaitingUserForGeneration(ctx, id, creator, generation, user)
}

func (c *Client) DenyWaitingUserForGeneration(ctx context.Context, id string, creator types.JID, generation uint64, user types.JID) error {
	return c.waitingRoomUserActionForGeneration(ctx, id, creator, generation, user, waitingRoomDeny)
}

func (c *Client) waitingRoomUserActionForGeneration(ctx context.Context, id string, creator types.JID, generation uint64, user types.JID, action waitingRoomUserAction) error {
	if err := c.ensureWaitingRoomAdminIfCurrent(id, generation); err != nil {
		return err
	}
	requestID := c.host.GenerateRequestID()
	var request waBinary.Node
	var buildErr error
	var parse func(*waBinary.Node) error
	switch action {
	case waitingRoomAdmit:
		request, buildErr = signaling.BuildWaitingRoomAdmit(id, creator, user, requestID)
		parse = signaling.ParseWaitingRoomAdmitAck
	default:
		request, buildErr = signaling.BuildWaitingRoomDeny(id, creator, user, requestID)
		parse = signaling.ParseWaitingRoomDenyAck
	}
	if buildErr != nil {
		return ResponseError(buildErr.Error())
	}
	if _, err := executeCallServiceRequest(ctx, c, requestID, request, func(node *waBinary.Node) (struct{}, error) {
		return struct{}{}, parse(node)
	}); err != nil {
		return err
	}
	if c.CallRegistry().IsCurrent(id, generation) {
		return nil
	}
	return MediaError("call was replaced while applying group control")
}

func (c *Client) AnnounceMuted(ctx context.Context, id string, peer, creator types.JID, muted bool) error {
	generation, err := c.activeGeneration(id)
	if err != nil {
		return err
	}
	unlock, err := c.LockAnswerTransition(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	return c.AnnounceMutedLocked(ctx, id, peer, creator, generation, muted)
}

func (c *Client) AnnounceMutedLocked(ctx context.Context, id string, peer, creator types.JID, generation uint64, muted bool) error {
	return AnnounceMutedLocked(ctx, c.host, id, peer, creator, generation, muted)
}

func (c *Client) SetHandRaised(ctx context.Context, id string, creator types.JID, raised bool) error {
	generation, err := c.activeGeneration(id)
	if err != nil {
		return err
	}
	return c.SetHandRaisedForGeneration(ctx, id, creator, generation, raised)
}

func (c *Client) SetHandRaisedForGeneration(ctx context.Context, id string, creator types.JID, generation uint64, raised bool) error {
	registry := c.CallRegistry()
	lock, ok := c.groupTransitionLock(id, generation)
	if !ok {
		return MediaError("call is no longer active")
	}
	if !lock.Lock(ctx.Done()) {
		return ctx.Err()
	}
	defer lock.Unlock()
	if !registry.GroupCreatorMatchesIfCurrent(id, generation, creator) {
		return MediaError("call creator does not match the active group call")
	}
	own, ok := c.host.OwnLID()
	if !ok {
		return MediaError("no own LID")
	}
	participant := own.ToNonAD()
	node, err := signaling.BuildRaiseHand(id, callServiceJID(id), creator, c.host.GenerateRequestID(), raised)
	if err != nil {
		return ResponseError(err.Error())
	}
	if err := c.sendGroupControl(ctx, id, node); err != nil {
		return err
	}
	if registry.SetRaisedHandIfCurrent(id, generation, participant, raised) {
		registry.SendCallEventIfCurrent(id, generation, engine.HandRaisedEvent{Participant: participant, Raised: raised})
		return nil
	}
	return MediaError("call was replaced while applying group control")
}

func (c *Client) SetScreenShare(ctx context.Context, id string, creator types.JID, state signaling.ScreenShareState, screenShareID *uint32) error {
	generation, err := c.activeGeneration(id)
	if err != nil {
		return err
	}
	return c.SetScreenShareForGeneration(ctx, id, creator, generation, state, screenShareID)
}

func (c *Client) SetScreenShareForGeneration(ctx context.Context, id string, creator types.JID, generation uint64, state signaling.ScreenShareState, screenShareID *uint32) error {
	registry := c.CallRegistry()
	lock, ok := c.groupTransitionLock(id, generation)
	if !ok {
		return MediaError("call is no longer active")
	}
	if !lock.Lock(ctx.Done()) {
		return ctx.Err()
	}
	defer lock.Unlock()
	if !registry.GroupCreatorMatchesIfCurrent(id, generation, creator) {
		return MediaError("call creator does not match the active group call")
	}
	group := registry.GroupStateIfCurrent(id, generation)
	if group == nil {
		return MediaError("call is not an active group call")
	}
	if state == signaling.ScreenShareStarted {
		snapshot := group.Snapshot()
		self, _, ok := c.DirectState().VideoStates(id, generation)
		if snapshot == nil || snapshot.Media != "video" || !ok || self != signaling.VideoEnabled {
			return MediaError("screen sharing requires an active local video plane")
		}
	}
	own, ok := c.host.OwnLID()
	if !ok {
		return MediaError("no own LID")
	}
	participant := own.ToNonAD()
	node, err := signaling.BuildScreenShare(id, callServiceJID(id), creator, c.host.GenerateRequestID(), state, screenShareID)
	if err != nil {
		return ResponseError(err.Error())
	}
	if err := c.sendGroupControl(ctx, id, node); err != nil {
		return err
	}
	share := signaling.NewScreenShare(state, screenShareID)
	if !registry.SetScreenShareIfCurrent(id, generation, participant, share) {
		return MediaError("call was replaced while applying group control")
	}
	registry.SendCallEventIfCurrent(id, generation, engine.ScreenShareChangedEvent{Participant: participant, ScreenShare: share})
	registry.SendVideoCtl(id, generation, engine.SimpleVideoControl(engine.VideoControlRequireKeyframe))
	return nil
}

func (c *Client) sendGroupControl(ctx context.Context, id string, node waBinary.Node) error {
	if id == "" {
		return ErrEmptyCallID
	}
	if err := c.host.SendNode(ctx, node); err != nil {
		return asCallError(err)
	}
	return nil
}

func (c *Client) ensureWaitingRoomAdminIfCurrent(id string, generation uint64) error {
	state := c.CallRegistry().GroupStateIfCurrent(id, generation)
	var room *signaling.WaitingRoom
	if state != nil {
		room = state.WaitingRoom()
	}
	if room == nil {
		return MediaError("call has no waiting-room state")
	}
	if !room.IsAdmin {
		return MediaError("waiting-room control requires an administrator")
	}
	return nil
}

func (c *Client) startWaitingRoomHeartbeat(id string, creator types.JID, generation uint64) {
	ctx, cancel := context.WithCancel(context.Background())
	interval := c.heartbeatInterval
	c.tasks.Add(1)
	go func() {
		defer c.tasks.Done()
		consecutiveFailures := 0
		timer := time.NewTimer(interval)
		defer timer.Stop()
		for {
			timer.Reset(interval)
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			registry := c.CallRegistry()
			if phase, ok := registry.PhaseIfCurrent(id, generation); !ok || phase != signaling.CallPhaseWaitingRoom {
				return
			}
			heartbeat, err := signaling.BuildWaitingRoomHeartbeat(id, creator, c.host.GenerateRequestID())
			if err != nil {
				vlog().Warn("voip: invalid waiting-room heartbeat", "call_id", id, "error", err)
				return
			}
			if err := c.host.SendNode(ctx, heartbeat); err != nil {
				consecutiveFailures++
				vlog().Warn("voip: waiting-room heartbeat failed", "call_id", id, "failures", consecutiveFailures, "max", WaitingRoomHeartbeatMaxConsecutiveFailures, "error", err)
				if consecutiveFailures >= WaitingRoomHeartbeatMaxConsecutiveFailures {
					registry.SendCallEventIfCurrent(id, generation, engine.WaitingRoomHeartbeatFailedEvent{})
					registry.RemoveIfCurrent(id, generation)
					return
				}
				continue
			}
			consecutiveFailures = 0
		}
	}()
	c.CallRegistry().SetWaitingRoomTask(id, generation, cancel)
}

func (c *Client) Terminate(ctx context.Context, id string, peer, creator types.JID) error {
	return Terminate(ctx, c.host, id, peer, creator)
}

func NormalizeCallLinkToken(tokenOrURL string, expected signaling.CallLinkMedia) (string, error) {
	value := strings.TrimSpace(tokenOrURL)
	if value == "" {
		return "", ResponseError("call-link token is required")
	}
	const prefix = "https://call.whatsapp.com/"
	if path, ok := strings.CutPrefix(value, prefix); ok {
		if i := strings.IndexAny(path, "?#"); i >= 0 {
			path = path[:i]
		}
		parts := strings.Split(path, "/")
		if len(parts) < 2 || parts[1] == "" {
			return "", ResponseError("invalid call-link URL or media mode")
		}
		if len(parts) > 2 || parts[0] != expected.String() {
			return "", ResponseError("invalid call-link URL or media mode")
		}
		return parts[1], nil
	}
	if strings.Contains(value, "://") || strings.Contains(value, "/") {
		return "", ResponseError("invalid call-link token")
	}
	return value, nil
}

func executeCallLinkJoinRequest(ctx context.Context, c *Client, token string, linkMedia signaling.CallLinkMedia, capability []byte) (*signaling.CallLinkJoin, error) {
	requestID := c.host.GenerateRequestID()
	request, err := signaling.BuildCallLinkJoinWithCapability(token, linkMedia, requestID, capability)
	if err != nil {
		return nil, ResponseError(err.Error())
	}
	return executeCallServiceRequest(ctx, c, requestID, request, func(node *waBinary.Node) (*signaling.CallLinkJoin, error) {
		c.BindPendingCallLinkJoinAck(node)
		return signaling.ParseCallLinkJoinAck(node, token)
	})
}

func executeCallServiceRequest[T any](ctx context.Context, c *Client, requestID string, request waBinary.Node, parse func(*waBinary.Node) (T, error)) (T, error) {
	var zero T
	ack, err := c.host.WatchAck(requestID)
	if err != nil {
		return zero, ResponseError("duplicate call-service request id")
	}
	defer ack.Release()
	if err := c.host.SendNode(ctx, request); err != nil {
		return zero, asCallError(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, c.serviceTimeout)
	defer cancel()
	response, err := ack.Wait(waitCtx)
	if err != nil {
		if waitCtx.Err() != nil && ctx.Err() == nil {
			return zero, ErrResponseTimeout
		}
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		return zero, ResponseError("response channel closed")
	}
	if response == nil {
		return zero, ResponseError("response channel closed")
	}
	value, err := parse(response)
	if err != nil {
		return zero, ResponseError(err.Error())
	}
	return value, nil
}
