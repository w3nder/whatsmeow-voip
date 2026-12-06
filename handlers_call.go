package voip

import (
	"context"
	"errors"
	"fmt"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func typedControlTag(node *waBinary.Node) string {
	for _, child := range nodeChildren(node) {
		tag, err := signaling.ParseCallActionTag(child.Tag)
		if err != nil {
			continue
		}
		switch tag {
		case signaling.ActionWaitingRoomUpdate, signaling.ActionRaiseHand, signaling.ActionScreenShare:
			return child.Tag
		}
	}
	return ""
}

func (c *Client) HandleCallStanza(ctx context.Context, nr *waBinary.Node) (cancelled bool) {
	if peerMuteChild(nr) != nil {
		c.observePeerMute(ctx, nr)
		return false
	}
	typedControlType := typedControlTag(nr)
	var typedControlAck *waBinary.Node
	if typedControlType != "" {
		typedControlAck = signaling.BuildCallControlAck(nr, typedControlType)
		cancelled = true
	}
	call, err := signaling.ParseCallStanza(nr)
	if err != nil {
		if typedControlAck != nil {
			if sendErr := c.host.SendNode(ctx, *typedControlAck); sendErr != nil {
				vlog().Warn("call: failed to acknowledge malformed typed control", "error", sendErr)
			}
		}
		vlog().Warn("call: failed to parse stanza", "error", err)
		return cancelled
	}
	if call == nil {
		if typedControlAck != nil {
			if sendErr := c.host.SendNode(ctx, *typedControlAck); sendErr != nil {
				vlog().Warn("call: failed to acknowledge unrecognized typed control", "error", sendErr)
			}
		}
		vlog().Debug("call: ignoring unrecognized action (forward-compat)")
		return cancelled
	}
	c.handleParsedCall(ctx, nr, call, typedControlType, typedControlAck, &cancelled)
	return cancelled
}

func (c *Client) handleParsedCall(ctx context.Context, nr *waBinary.Node, call *signaling.IncomingCall, typedControlType string, typedControlAck *waBinary.Node, cancelled *bool) {
	registry := c.CallRegistry()
	id := callID(call)
	authorization := AuthorizeAnswer(ctx, c.host, call, nr)
	switch authorization.Kind {
	case AnswerObserve:
		c.dispatchEvent(call)
		return
	case AnswerIgnore:
		return
	}
	if update, ok := call.Action.(signaling.GroupUpdateAction); ok && update.Update != nil && update.Update.RekeyRequested {
		*cancelled = true
		if err := c.host.SendAck(ctx, nr); err != nil {
			vlog().Warn("call: failed to acknowledge group update before epoch fanout", "error", err)
		}
	}
	_, isTerminate := call.Action.(signaling.TerminateAction)
	isGroupTransition := isTerminate
	switch call.Action.(type) {
	case signaling.GroupUpdateAction, signaling.EncRekeyAction, signaling.WaitingRoomUpdateAction, signaling.RaiseHandAction, signaling.ScreenShareAction:
		isGroupTransition = true
	}
	var groupGeneration uint64
	hasGroupTransition := false
	if isGroupTransition {
		if generation, lock, ok := registry.CurrentGroupTransition(id); ok {
			if !lock.Lock(ctx.Done()) {
				return
			}
			defer lock.Unlock()
			groupGeneration, hasGroupTransition = generation, true
		}
	}
	if typedControlType != "" {
		if typedControlAck == nil {
			vlog().Warn("call: typed control stanza has no routable id; leaving it uncommitted", "action", typedControlType)
			return
		}
		if err := c.host.SendNode(ctx, *typedControlAck); err != nil {
			vlog().Warn("call: failed to send typed control ack", "action", typedControlType, "error", err)
			return
		}
	}
	if hasGroupTransition && !registry.IsCurrent(id, groupGeneration) {
		vlog().Debug("call: discarded stale control after call generation changed", "action", call.Action.WireTag(), "call_id", id)
		return
	}
	isGroupTerminate := isTerminate && hasGroupTransition && registry.IsGroupCallIfCurrent(id, groupGeneration)
	if isGroupTerminate &&
		!registry.GroupCreatorAuthorizedIfCurrent(id, groupGeneration, callCreator(call), RoutedCallSender(call)) &&
		!IsCallServiceSender(RoutedCallSender(call), id) {
		vlog().Warn("call: rejected group terminate from non-creator sender", "call_id", id)
		return
	}
	vlog().Debug("call: received action", "action", call.Action.WireTag(), "call_id", id, "from", call.From.String())
	_, isOffer := call.Action.(signaling.OfferAction)
	_, isOfferNotice := call.Action.(signaling.OfferNoticeAction)
	if (isOffer || isOfferNotice) && call.Offline {
		c.learnOfferIdentity(ctx, call)
		if call.Timestamp != nil {
			missed := signaling.NewMissedCall(call.From, id, *call.Timestamp, signaling.MissedOffline)
			c.dispatchEvent(&missed)
		}
		return
	}
	var pendingOffer *PendingOffer
	if isOffer {
		pendingOffer = c.pendingCallOffers.Register(id)
		defer pendingOffer.Close()
	}
	if isTerminate {
		c.pendingCallOffers.Terminate(id)
	}
	var pendingDirectOffer *PendingDirectOffer
	duplicateActiveGroupOffer := false
	var bufferedInitialGroupControls []signaling.IncomingCall
	if isOffer {
		if call.Group != nil {
			offer := call.Action.(signaling.OfferAction)
			session := signaling.NewIncomingCallSession(id, call.From, callCreator(call))
			session.IsVideo = offer.IsVideo
			if call.VideoOrientation != nil {
				session.PeerVideoOrientation = &signaling.PeerVideoOrientation{Announcer: RoutedCallSender(call), Orientation: *call.VideoOrientation}
			}
			session.Group = cloneGroupUpdate(call.Group)
			generation, ok, applied := registry.InsertRingingGroupIfInactive(session)
			switch {
			case ok && applied == signaling.GroupStateApplied:
				call.SetRingingGeneration(generation)
				bufferedInitialGroupControls = registry.TakeInitialGroupControlsWithNow(id, callCreator(call), c.now)
			case !ok && applied == signaling.GroupStateApplied:
				duplicateActiveGroupOffer = true
			default:
				vlog().Warn("call: rejected invalid initial group snapshot", "call_id", id, "reason", applied.String())
				duplicateActiveGroupOffer = true
			}
		} else {
			token, ok := registry.AdmitIncomingOffer(id)
			if !ok {
				return
			}
			call.SetRingingGeneration(token)
			pendingDirectOffer = NewPendingDirectOffer(registry, id, token)
			defer pendingDirectOffer.Close()
		}
	}
	if isOffer {
		if err := SendOfferReceipt(ctx, c.host, call); err != nil {
			vlog().Warn("call: failed to send offer ack receipt", "error", err)
		}
		if ctx.Err() != nil {
			return
		}
	}
	c.learnOfferIdentity(ctx, call)
	if ctx.Err() != nil {
		return
	}
	if !ApplyAnswer(ctx, c.host, call, nr, authorization.Answer, authorization.Alias) {
		return
	}
	if terminate, ok := call.Action.(signaling.TerminateAction); ok && !hasGroupTransition {
		c.RetainOrApplyPendingCallLinkTerminate(ctx, terminate.CallID, terminate.CallCreator, RoutedCallSender(call))
	}
	if terminate, ok := call.Action.(signaling.TerminateAction); ok && registry.TakeRinging(id) && call.Timestamp != nil {
		ts := *call.Timestamp
		var outcome any
		switch {
		case terminate.Reason == nil,
			*terminate.Reason == signaling.TerminateReasonTimeout,
			*terminate.Reason == signaling.TerminateReasonGroupCallEnded:
			missed := signaling.NewMissedCall(call.From, id, ts, signaling.MissedRemote)
			outcome = &missed
		case *terminate.Reason == signaling.TerminateReasonAcceptedElsewhere:
			ended := signaling.NewCallEndedElsewhere(call.From, id, ts, signaling.ElsewhereAccepted)
			outcome = &ended
		case *terminate.Reason == signaling.TerminateReasonRejectedElsewhere:
			ended := signaling.NewCallEndedElsewhere(call.From, id, ts, signaling.ElsewhereRejected)
			outcome = &ended
		}
		if outcome != nil {
			c.dispatchEvent(outcome)
		}
	}
	_, isReject := call.Action.(signaling.RejectAction)
	if isTerminate && hasGroupTransition {
		c.TerminateCallIfCurrent(id, groupGeneration)
	} else if isReject && !RejectIsDeviceBusy(call.Action) && !registry.IsGroupCall(id) {
		c.TerminateCall(id)
	}
	dispatchCall := !duplicateActiveGroupOffer
	sender := RoutedCallSender(call)
	switch action := call.Action.(type) {
	case signaling.GroupUpdateAction:
		switch {
		case c.BufferPendingCallLinkUpdate(action.Update, sender).SuppressesDispatch():
			dispatchCall = false
		case !hasGroupTransition:
			if registry.BufferInitialGroupControlWithNow(*call, c.now) {
				dispatchCall = false
			} else {
				dispatchCall = c.applyCurrentGroupControl(ctx, call)
			}
		default:
			dispatchCall = c.applyGroupControl(ctx, call, groupGeneration)
		}
	case signaling.EncRekeyAction:
		rekey := action.Rekey
		switch {
		case !hasGroupTransition && c.PendingCallLinkControlCandidate(rekey.CallID, rekey.CallCreator, sender):
			rawEpoch, err := c.decryptGroupEpoch(ctx, rekey, sender)
			if err != nil {
				vlog().Warn("call: rejected encrypted group epoch", "call_id", rekey.CallID, "error", err)
			} else {
				if !c.BufferPendingCallLinkEpoch(rekey.CallID, rekey.CallCreator, sender, rekey.TransactionID, rawEpoch).SuppressesDispatch() {
					c.applyCurrentDecryptedGroupEpoch(ctx, rekey, sender, rawEpoch)
				}
				clear(rawEpoch)
			}
			dispatchCall = false
		case !hasGroupTransition:
			if registry.BufferInitialGroupControlWithNow(*call, c.now) {
				dispatchCall = false
			} else {
				dispatchCall = c.applyCurrentGroupControl(ctx, call)
			}
		default:
			dispatchCall = c.applyGroupControl(ctx, call, groupGeneration)
		}
	case signaling.WaitingRoomUpdateAction:
		switch {
		case c.BufferPendingCallLinkWaitingRoom(action.Room, sender).SuppressesDispatch():
			dispatchCall = false
		case !hasGroupTransition:
			dispatchCall = c.applyCurrentWaitingRoomUpdate(ctx, action.Room, call)
		default:
			dispatchCall = c.applyWaitingRoomUpdate(action.Room, call, groupGeneration)
		}
	case signaling.RaiseHandAction:
		participant, ok := types.JID{}, false
		if hasGroupTransition {
			participant, ok = registry.CanonicalGroupParticipantIfCurrent(action.CallID, groupGeneration, action.CallCreator, sender)
		}
		if ok {
			registry.SetRaisedHandIfCurrent(action.CallID, groupGeneration, participant, action.Raised)
			registry.SendCallEventIfCurrent(action.CallID, groupGeneration, engine.HandRaisedEvent{Participant: participant, Raised: action.Raised})
		} else {
			vlog().Warn("call: rejected hand state from unauthorized sender", "call_id", action.CallID)
			dispatchCall = false
		}
	case signaling.ScreenShareAction:
		participant, ok := types.JID{}, false
		if hasGroupTransition {
			participant, ok = registry.CanonicalGroupParticipantIfCurrent(action.CallID, groupGeneration, action.CallCreator, sender)
		}
		if ok {
			mediaAllowsShare := action.ScreenShare.State != signaling.ScreenShareStarted
			if !mediaAllowsShare {
				if state := registry.GroupStateIfCurrent(action.CallID, groupGeneration); state != nil {
					if snapshot := state.Snapshot(); snapshot != nil {
						mediaAllowsShare = snapshot.Media == "video"
					}
				}
			}
			switch {
			case !mediaAllowsShare:
				vlog().Warn("call: rejected screen-share start for audio-only group", "call_id", action.CallID)
				dispatchCall = false
			case registry.SetScreenShareIfCurrent(action.CallID, groupGeneration, participant, action.ScreenShare):
				registry.SendCallEventIfCurrent(action.CallID, groupGeneration, engine.ScreenShareChangedEvent{Participant: participant, ScreenShare: action.ScreenShare})
			default:
				dispatchCall = false
			}
		} else if generation, peer, ok := c.directScreenSharePeer(ctx, call, action.CallCreator, action.ScreenShare.State, groupGeneration, hasGroupTransition); ok {
			registry.SendCallEventIfCurrent(action.CallID, generation, engine.ScreenShareChangedEvent{Participant: peer.ToNonAD(), ScreenShare: action.ScreenShare})
		} else {
			vlog().Warn("call: rejected screen-share state from unauthorized sender", "call_id", action.CallID)
			dispatchCall = false
		}
	}
	if video, ok := call.Action.(signaling.VideoStateAction); ok {
		var proceed bool
		dispatchCall, proceed = c.handleVideoState(ctx, nr, call, video, cancelled, bufferedInitialGroupControls)
		if !proceed {
			return
		}
	}
	if isOffer && !registry.IsRinging(id) {
		dispatchCall = false
	}
	currentDirectOffer := pendingDirectOffer == nil || pendingDirectOffer.IsCurrent()
	if dispatchCall && currentDirectOffer && (pendingOffer == nil || pendingOffer.IsAlive()) {
		if pendingDirectOffer != nil {
			pendingDirectOffer.Retain()
		}
		c.dispatchEvent(call)
	}
	c.replayInitialGroupControls(ctx, bufferedInitialGroupControls)
}

func (c *Client) handleVideoState(ctx context.Context, nr *waBinary.Node, call *signaling.IncomingCall, video signaling.VideoStateAction, cancelled *bool, buffered []signaling.IncomingCall) (dispatch bool, proceed bool) {
	id := callID(call)
	registry := c.CallRegistry()
	generation, lock, ok := registry.CurrentVideoTransition(id)
	if !ok {
		vlog().Warn("call: video state has no active call; leaving the transition unacknowledged")
		return false, false
	}
	if !lock.Lock(ctx.Done()) {
		return false, false
	}
	locked := true
	unlock := func() {
		if locked {
			locked = false
			lock.Unlock()
		}
	}
	defer unlock()
	var groupSender *types.JID
	if registry.GroupStateIfCurrent(id, generation) != nil {
		sender := RoutedCallSender(call)
		if _, ok := registry.CanonicalGroupParticipantIfCurrent(id, generation, callCreator(call), sender); !ok {
			vlog().Warn("call: rejected video state from unauthorized group sender", "call_id", id)
			return false, false
		}
		groupSender = &sender
	}
	var permit *engine.CallEventPermit
	if groupSender == nil && registry.IsCurrent(id, generation) {
		if reserved, ok := registry.ReserveCallEvent(id); ok {
			if reserved.Generation() == generation {
				permit = reserved
			} else {
				reserved.Release()
			}
		}
	}
	defer permit.Release()
	if groupSender == nil && permit == nil {
		vlog().Warn("call: video state event queue is unavailable; leaving the transition unacknowledged")
	}
	acked := false
	if groupSender != nil || permit != nil {
		if ack := signaling.BuildCallVideoAck(call, nr); ack != nil {
			*cancelled = true
			if err := c.host.SendNode(ctx, *ack); err != nil {
				vlog().Warn("call: failed to send typed video ack", "error", err)
			} else {
				acked = true
			}
		} else {
			vlog().Warn("call: video stanza has no id; cannot send the typed ack")
		}
	}
	if groupSender != nil {
		sender := *groupSender
		participant, ok := types.JID{}, false
		if acked {
			participant, ok = registry.CanonicalGroupParticipantIfCurrent(id, generation, callCreator(call), sender)
		}
		dispatchCall := ok
		if ok && video.Orientation != nil {
			key := participant
			if sender.Device != 0 {
				if device, ok := registry.CanonicalGroupDeviceIfCurrent(id, generation, callCreator(call), sender); ok {
					key = device
				}
			}
			registry.SetPeerVideoOrientation(id, generation, key, *video.Orientation)
		}
		if dispatchCall {
			registry.SendCallEventIfCurrent(id, generation, engine.PeerVideoStateChangedEvent{
				Source:      sender,
				CallCreator: callCreator(call),
				State:       video.State,
				Orientation: video.Orientation,
			})
		}
		permit.Release()
		unlock()
		if dispatchCall {
			c.dispatchEvent(call)
		}
		c.replayInitialGroupControls(ctx, buffered)
		return false, false
	}
	transitionCurrent := acked && registry.IsCurrent(id, generation)
	transition := engine.PeerVideoIgnoredTransition()
	switch video.State {
	case signaling.VideoUpgradeReject, signaling.VideoUpgradeRejectByTimeout, signaling.VideoUpgradeCancel,
		signaling.VideoUpgradeCancelByTimeout, signaling.VideoDisabled, signaling.VideoError:
		transition = registry.ApplyPeerVideoState(id, generation, video.State)
	default:
		if transitionCurrent {
			transition = registry.ApplyPeerVideoState(id, generation, video.State)
		}
	}
	var upgradeToken *engine.MediaVideoUpgradeToken
	switch transition.Kind {
	case engine.PeerVideoIgnored:
		transitionCurrent = false
	case engine.PeerVideoUpgradeRequested:
		token := transition.Token
		upgradeToken = &token
	case engine.PeerVideoApplied:
		if transition.TeardownLocal && !registry.RunVideoTeardown(id, generation) {
			registry.SendVideoCtl(id, generation, engine.SimpleVideoControl(engine.VideoControlDisable))
		}
		if transitionCurrent && (transition.AnswerUpgrade || video.State == signaling.VideoUpgradeAccept) {
			orientation, _ := registry.LocalVideoOrientation(id, generation)
			if transition.AnswerUpgrade {
				dec := "H264,AV1"
				accept := signaling.BuildVideoState(&signaling.VideoStateParams{
					CallID:            id,
					To:                call.From,
					ID:                c.host.GenerateRequestID(),
					CallCreator:       callCreator(call),
					State:             signaling.VideoUpgradeAccept,
					Dec:               &dec,
					DeviceOrientation: &orientation,
				})
				if err := c.host.SendNode(ctx, accept); err != nil {
					vlog().Warn("call: failed to answer concurrent video upgrade", "error", err)
					transitionCurrent = false
				}
			}
			if transitionCurrent {
				dec := "H264"
				orientation, _ := registry.LocalVideoOrientation(id, generation)
				enabled := signaling.BuildVideoState(&signaling.VideoStateParams{
					CallID:            id,
					To:                call.From,
					ID:                c.host.GenerateRequestID(),
					CallCreator:       callCreator(call),
					State:             signaling.VideoEnabled,
					Dec:               &dec,
					DeviceOrientation: &orientation,
				})
				if err := c.host.SendNode(ctx, enabled); err != nil {
					vlog().Warn("call: failed to announce accepted video upgrade", "error", err)
					transitionCurrent = false
				}
			}
			if !transitionCurrent {
				if !registry.RunVideoTeardown(id, generation) {
					registry.SendVideoCtl(id, generation, engine.SimpleVideoControl(engine.VideoControlDisable))
				}
				registry.ResetVideo(id, generation)
			}
		}
		if transition.EnablePlane && transitionCurrent {
			registry.SendVideoCtl(id, generation, engine.SimpleVideoControl(engine.VideoControlEnable))
		}
	}
	transitionCurrent = transitionCurrent && registry.IsCurrent(id, generation)
	if transitionCurrent {
		if video.Orientation != nil {
			registry.SetPeerVideoOrientation(id, generation, RoutedCallSender(call), *video.Orientation)
		}
		delivered := permit != nil && permit.Send(engine.PeerVideoStateChangedEvent{
			Source:       RoutedCallSender(call),
			CallCreator:  callCreator(call),
			State:        video.State,
			Orientation:  video.Orientation,
			UpgradeToken: upgradeToken,
		})
		if !delivered {
			vlog().Warn("call: video state event receiver closed after typed ack")
		}
	}
	return transitionCurrent, true
}

func (c *Client) applyCurrentGroupControl(ctx context.Context, call *signaling.IncomingCall) bool {
	registry := c.CallRegistry()
	id := callID(call)
	generation, lock, ok := registry.CurrentGroupTransition(id)
	if !ok {
		vlog().Warn("call: rejected control without a matching group offer", "action", call.Action.WireTag(), "call_id", id)
		return false
	}
	if !lock.Lock(ctx.Done()) {
		return false
	}
	defer lock.Unlock()
	if !registry.IsCurrent(id, generation) {
		return false
	}
	return c.applyGroupControl(ctx, call, generation)
}

func (c *Client) applyCurrentDecryptedGroupEpoch(ctx context.Context, rekey *signaling.GroupCallEncRekey, sender types.JID, rawEpoch []byte) {
	registry := c.CallRegistry()
	generation, lock, ok := registry.CurrentGroupTransition(rekey.CallID)
	if !ok {
		vlog().Warn("call: rejected enc_rekey without a matching group offer", "call_id", rekey.CallID)
		return
	}
	if !lock.Lock(ctx.Done()) {
		return
	}
	defer lock.Unlock()
	if !registry.IsCurrent(rekey.CallID, generation) {
		return
	}
	if !registry.GroupSenderAuthorizedIfCurrent(rekey.CallID, generation, rekey.CallCreator, sender) {
		vlog().Warn("call: rejected group epoch from unauthorized sender", "call_id", rekey.CallID)
		return
	}
	c.commitDecryptedGroupEpoch(rekey, generation, rawEpoch)
}

func (c *Client) applyCurrentWaitingRoomUpdate(ctx context.Context, room *signaling.WaitingRoom, call *signaling.IncomingCall) bool {
	generation, lock, ok := c.CallRegistry().CurrentGroupTransition(room.CallID)
	if !ok {
		vlog().Warn("call: rejected waiting-room snapshot without a matching link join", "call_id", room.CallID)
		return false
	}
	if !lock.Lock(ctx.Done()) {
		return false
	}
	defer lock.Unlock()
	return c.applyWaitingRoomUpdate(room, call, generation)
}

func (c *Client) applyWaitingRoomUpdate(room *signaling.WaitingRoom, call *signaling.IncomingCall, generation uint64) bool {
	registry := c.CallRegistry()
	if !registry.GroupCreatorAuthorizedIfCurrent(room.CallID, generation, room.CallCreator, RoutedCallSender(call)) {
		vlog().Warn("call: rejected waiting-room snapshot from unauthorized sender", "call_id", room.CallID)
		return false
	}
	switch registry.ApplyWaitingRoomIfCurrent(*cloneWaitingRoom(room), generation) {
	case signaling.GroupStateApplied:
		registry.SendCallEventIfCurrent(room.CallID, generation, engine.WaitingRoomUpdatedEvent{Room: cloneWaitingRoom(room)})
		return true
	case signaling.GroupStateIdentityMismatch, signaling.GroupStateInvalidSnapshot:
		vlog().Warn("call: rejected invalid waiting-room snapshot", "call_id", room.CallID)
		return false
	default:
		return false
	}
}

func (c *Client) replayInitialGroupControls(ctx context.Context, controls []signaling.IncomingCall) {
	for i := range controls {
		call := controls[i]
		if c.applyCurrentGroupControl(ctx, &call) {
			c.dispatchEvent(&call)
		}
	}
}

func (c *Client) applyGroupControl(ctx context.Context, call *signaling.IncomingCall, generation uint64) bool {
	registry := c.CallRegistry()
	sender := RoutedCallSender(call)
	switch action := call.Action.(type) {
	case signaling.GroupUpdateAction:
		update := action.Update
		if !registry.GroupCreatorAuthorizedIfCurrent(update.CallID, generation, update.CallCreator, sender) && !IsCallServiceSender(sender, update.CallID) {
			vlog().Warn("call: rejected group snapshot from non-creator sender", "call_id", update.CallID)
			return false
		}
		applied, roster := registry.ApplyGroupUpdateIfCurrentWithRoster(*cloneGroupUpdate(update), generation)
		switch applied {
		case signaling.GroupStateApplied:
			committed := committedSnapshot(registry, update.CallID, generation)
			if committed == nil {
				vlog().Debug("committed group snapshot no longer available for call generation", "generation", generation)
				return false
			}
			if !registry.SendGroupUpdateIfCurrent(update.CallID, generation, *committed) {
				vlog().Warn("call: terminating call after its committed group snapshot could not reach media", "call_id", update.CallID)
				registry.RemoveIfCurrent(update.CallID, generation)
				return false
			}
			if roster != nil {
				owedRekey := registry.TakeGroupRekeyRequestIfCurrent(update.CallID, generation)
				if update.RekeyRequested || owedRekey {
					c.fanoutRequestedEpoch(ctx, update, roster, generation)
				}
			}
			if committed := committedSnapshot(registry, update.CallID, generation); committed != nil {
				registry.SendCallEventIfCurrent(update.CallID, generation, engine.GroupUpdatedEvent{Update: committed})
			}
			return true
		case signaling.GroupStateIdentityMismatch, signaling.GroupStateInvalidSnapshot:
			vlog().Warn("call: rejected invalid group snapshot", "call_id", update.CallID)
			return false
		default:
			return false
		}
	case signaling.EncRekeyAction:
		rekey := action.Rekey
		if !registry.GroupSenderAuthorizedIfCurrent(rekey.CallID, generation, rekey.CallCreator, sender) {
			vlog().Warn("call: rejected group epoch from unauthorized sender", "call_id", rekey.CallID)
			return false
		}
		rawEpoch, err := c.decryptGroupEpoch(ctx, rekey, sender)
		if err != nil {
			vlog().Warn("call: rejected encrypted group epoch", "call_id", rekey.CallID, "error", err)
			return false
		}
		c.commitDecryptedGroupEpoch(rekey, generation, rawEpoch)
		clear(rawEpoch)
		return false
	default:
		return false
	}
}

func committedSnapshot(registry *engine.CallRegistry, id string, generation uint64) *signaling.GroupCallUpdate {
	state := registry.GroupStateIfCurrent(id, generation)
	if state == nil {
		return nil
	}
	snapshot := state.Snapshot()
	if snapshot == nil {
		return nil
	}
	return cloneGroupUpdate(snapshot)
}

func (c *Client) fanoutRequestedEpoch(ctx context.Context, update, roster *signaling.GroupCallUpdate, generation uint64) {
	registry := c.CallRegistry()
	fanout, err := c.fanoutGroupEpoch(ctx, roster)
	if err != nil {
		vlog().Warn("call: failed to distribute requested group epoch", "call_id", update.CallID, "error", err)
		registry.SendCallEventIfCurrent(update.CallID, generation, engine.GroupRekeyFailedEvent{})
		return
	}
	fanoutGeneration, hasFanoutGeneration := fanout.Generation()
	err = fanout.Commit(func(epoch []byte) error {
		if hasFanoutGeneration && registry.SendGroupEpochIfCurrent(update.CallID, fanoutGeneration, update.TransactionID, append([]byte(nil), epoch...)) {
			return nil
		}
		return MediaError("local group epoch consumer closed")
	})
	if err != nil {
		vlog().Warn("call: failed to commit requested group epoch", "call_id", update.CallID, "error", err)
		registry.SendCallEventIfCurrent(update.CallID, generation, engine.GroupRekeyFailedEvent{})
	}
}

func (c *Client) commitDecryptedGroupEpoch(rekey *signaling.GroupCallEncRekey, generation uint64, rawEpoch []byte) {
	if !c.CallRegistry().SendGroupEpochIfCurrent(rekey.CallID, generation, rekey.TransactionID, append([]byte(nil), rawEpoch...)) {
		vlog().Debug("call: group epoch has no active media consumer", "call_id", rekey.CallID)
	}
}

type GroupEpochDecryptErrorKind uint8

const (
	GroupEpochUnsupportedEnvelopeType GroupEpochDecryptErrorKind = iota
	GroupEpochDecryptFailed
	GroupEpochUnsupportedPaddingVersion
	GroupEpochUnpad
	GroupEpochDecode
	GroupEpochMissingCallKey
	GroupEpochInvalidCallKeyLength
)

type GroupEpochDecryptError struct {
	Kind GroupEpochDecryptErrorKind
	Err  error
}

func (e *GroupEpochDecryptError) Error() string {
	switch e.Kind {
	case GroupEpochUnsupportedEnvelopeType:
		return "unsupported Signal envelope type"
	case GroupEpochDecryptFailed:
		return fmt.Sprintf("Signal decrypt failed: %v", e.Err)
	case GroupEpochUnsupportedPaddingVersion:
		return "unsupported padding version"
	case GroupEpochUnpad:
		return fmt.Sprintf("message unpad failed: %v", e.Err)
	case GroupEpochDecode:
		return fmt.Sprintf("message decode failed: %v", e.Err)
	case GroupEpochMissingCallKey:
		return "message has no call key"
	default:
		return "call key must contain exactly 32 bytes"
	}
}

func (e *GroupEpochDecryptError) Unwrap() error {
	return e.Err
}

func (c *Client) decryptGroupEpoch(ctx context.Context, rekey *signaling.GroupCallEncRekey, sender types.JID) ([]byte, error) {
	encType, ok := ParseEncType(rekey.EncryptionType)
	if !ok {
		return nil, &GroupEpochDecryptError{Kind: GroupEpochUnsupportedEnvelopeType}
	}
	plaintext, err := c.host.Decrypt(ctx, sender, encType, rekey.Ciphertext)
	if err != nil {
		return nil, &GroupEpochDecryptError{Kind: GroupEpochDecryptFailed, Err: err}
	}
	defer clear(plaintext)
	if rekey.EncryptionVersion > 0xff {
		return nil, &GroupEpochDecryptError{Kind: GroupEpochUnsupportedPaddingVersion}
	}
	unpadded, err := UnpadMessage(plaintext, uint8(rekey.EncryptionVersion))
	if err != nil {
		return nil, &GroupEpochDecryptError{Kind: GroupEpochUnpad, Err: err}
	}
	callKey, found, err := DecodeCallKeyMessage(unpadded)
	if err != nil {
		return nil, &GroupEpochDecryptError{Kind: GroupEpochDecode, Err: err}
	}
	if !found {
		return nil, &GroupEpochDecryptError{Kind: GroupEpochMissingCallKey}
	}
	if err := ValidateGroupEpochKey(callKey); err != nil {
		clear(callKey)
		return nil, err
	}
	return callKey, nil
}

func ValidateGroupEpochKey(rawEpoch []byte) error {
	if len(rawEpoch) != 32 {
		return &GroupEpochDecryptError{Kind: GroupEpochInvalidCallKeyLength}
	}
	return nil
}

func (c *Client) directScreenSharePeer(ctx context.Context, call *signaling.IncomingCall, creator types.JID, state signaling.ScreenShareState, transition uint64, hasTransition bool) (uint64, types.JID, bool) {
	generation, session, peer, ok := c.directControlPeer(ctx, callID(call), call.From, call.Participant, creator, transition, hasTransition)
	if !ok || (state == signaling.ScreenShareStarted && !session.IsVideo) {
		return 0, types.JID{}, false
	}
	return generation, peer, true
}

func (c *Client) directControlPeer(ctx context.Context, id string, from types.JID, participant *types.JID, creator types.JID, transition uint64, hasTransition bool) (uint64, signaling.CallSession, types.JID, bool) {
	registry := c.CallRegistry()
	generation := transition
	if !hasTransition {
		current, ok := registry.GenerationOf(id)
		if !ok {
			return 0, signaling.CallSession{}, types.JID{}, false
		}
		generation = current
	}
	if registry.IsGroupCallIfCurrent(id, generation) ||
		registry.GroupStateIfCurrent(id, generation) != nil ||
		IsCallServiceSender(from, id) ||
		participant != nil {
		return 0, signaling.CallSession{}, types.JID{}, false
	}
	session, ok := registry.SnapshotIfCurrent(id, generation)
	if !ok {
		return 0, signaling.CallSession{}, types.JID{}, false
	}
	if phase := session.Phase(); phase != signaling.CallPhaseConnecting && phase != signaling.CallPhaseActive {
		return 0, signaling.CallSession{}, types.JID{}, false
	}
	if _, ok := CanonicalCallIdentity(ctx, c.host, creator, session.CallCreator); !ok {
		return 0, signaling.CallSession{}, types.JID{}, false
	}
	peer, ok := CanonicalCallIdentity(ctx, c.host, from, session.PeerJID)
	if !ok {
		return 0, signaling.CallSession{}, types.JID{}, false
	}
	return generation, session, peer, true
}

func (c *Client) learnOfferIdentity(ctx context.Context, call *signaling.IncomingCall) {
	if err := LearnOfferIdentity(ctx, c.host, call); err != nil {
		vlog().Warn("call: failed to persist/migrate caller LID-PN mapping", "error", err)
	}
}

var (
	ErrPaddingEmpty         = errors.New("plaintext is empty, cannot unpad")
	ErrPaddingInvalidBytes  = errors.New("invalid padding bytes")
	ErrProtobufTruncated    = errors.New("protobuf: truncated message")
	ErrProtobufWireType     = errors.New("protobuf: invalid wire type")
	ErrProtobufVarintTooBig = errors.New("protobuf: varint overflow")
)

type PaddingLengthError struct {
	Length int
}

func (e *PaddingLengthError) Error() string {
	return fmt.Sprintf("invalid padding length: %d", e.Length)
}

func UnpaddedMessageLen(plaintext []byte, version uint8) (int, error) {
	if version == 3 {
		return len(plaintext), nil
	}
	if len(plaintext) == 0 {
		return 0, ErrPaddingEmpty
	}
	padLen := int(plaintext[len(plaintext)-1])
	if padLen == 0 || padLen > len(plaintext) {
		return 0, &PaddingLengthError{Length: padLen}
	}
	for _, b := range plaintext[len(plaintext)-padLen:] {
		if int(b) != padLen {
			return 0, ErrPaddingInvalidBytes
		}
	}
	return len(plaintext) - padLen, nil
}

func UnpadMessage(plaintext []byte, version uint8) ([]byte, error) {
	n, err := UnpaddedMessageLen(plaintext, version)
	if err != nil {
		return nil, err
	}
	return plaintext[:n], nil
}

func readVarint(data []byte) (uint64, int, error) {
	var value uint64
	for i := 0; i < len(data); i++ {
		if i == 10 {
			return 0, 0, ErrProtobufVarintTooBig
		}
		b := data[i]
		if i == 9 && b > 1 {
			return 0, 0, ErrProtobufVarintTooBig
		}
		value |= uint64(b&0x7f) << (7 * uint(i))
		if b < 0x80 {
			return value, i + 1, nil
		}
	}
	return 0, 0, ErrProtobufTruncated
}

func forEachField(data []byte, visit func(field uint64, wire uint64, payload []byte) error) error {
	for len(data) > 0 {
		key, n, err := readVarint(data)
		if err != nil {
			return err
		}
		data = data[n:]
		field, wire := key>>3, key&7
		if field == 0 {
			return ErrProtobufWireType
		}
		var payload []byte
		switch wire {
		case 0:
			_, n, err := readVarint(data)
			if err != nil {
				return err
			}
			payload = data[:n]
			data = data[n:]
		case 1:
			if len(data) < 8 {
				return ErrProtobufTruncated
			}
			payload = data[:8]
			data = data[8:]
		case 2:
			length, n, err := readVarint(data)
			if err != nil {
				return err
			}
			data = data[n:]
			if length > uint64(len(data)) {
				return ErrProtobufTruncated
			}
			payload = data[:length]
			data = data[length:]
		case 5:
			if len(data) < 4 {
				return ErrProtobufTruncated
			}
			payload = data[:4]
			data = data[4:]
		case 3:
			depth := 1
			for depth > 0 {
				if len(data) == 0 {
					return ErrProtobufTruncated
				}
				inner, n, err := readVarint(data)
				if err != nil {
					return err
				}
				data = data[n:]
				switch inner & 7 {
				case 0:
					_, n, err := readVarint(data)
					if err != nil {
						return err
					}
					data = data[n:]
				case 1:
					if len(data) < 8 {
						return ErrProtobufTruncated
					}
					data = data[8:]
				case 2:
					length, n, err := readVarint(data)
					if err != nil {
						return err
					}
					data = data[n:]
					if length > uint64(len(data)) {
						return ErrProtobufTruncated
					}
					data = data[length:]
				case 3:
					depth++
				case 4:
					depth--
				case 5:
					if len(data) < 4 {
						return ErrProtobufTruncated
					}
					data = data[4:]
				default:
					return ErrProtobufWireType
				}
			}
		default:
			return ErrProtobufWireType
		}
		if err := visit(field, wire, payload); err != nil {
			return err
		}
	}
	return nil
}

const (
	messageCallField = 10
	callKeyField     = 1
)

func DecodeCallKeyMessage(message []byte) ([]byte, bool, error) {
	var call []byte
	hasCall := false
	err := forEachField(message, func(field, wire uint64, payload []byte) error {
		if field == messageCallField {
			if wire != 2 {
				return ErrProtobufWireType
			}
			call = append(call, payload...)
			hasCall = true
		}
		return nil
	})
	if err != nil {
		clear(call)
		return nil, false, err
	}
	if !hasCall {
		return nil, false, nil
	}
	defer clear(call)
	var key []byte
	found := false
	err = forEachField(call, func(field, wire uint64, payload []byte) error {
		if field == callKeyField {
			if wire != 2 {
				return ErrProtobufWireType
			}
			clear(key)
			key = append([]byte(nil), payload...)
			found = true
		}
		return nil
	})
	if err != nil {
		clear(key)
		return nil, false, err
	}
	return key, found, nil
}

func appendVarint(out []byte, v uint64) []byte {
	for v >= 0x80 {
		out = append(out, byte(v)|0x80)
		v >>= 7
	}
	return append(out, byte(v))
}

func EncodeCallKeyMessage(callKey []byte) []byte {
	inner := appendVarint([]byte{callKeyField<<3 | 2}, uint64(len(callKey)))
	inner = append(inner, callKey...)
	out := appendVarint([]byte{messageCallField<<3 | 2}, uint64(len(inner)))
	out = append(out, inner...)
	clear(inner)
	return out
}
