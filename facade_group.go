package voip

import (
	"context"
	"fmt"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type GroupCallOptions struct {
	CallOptions
	GroupJID         *types.JID
	ExcludeLocalUser bool
}

type GroupRoutingResolver interface {
	GroupParticipants(ctx context.Context, group types.JID) ([]types.JID, error)
}

func (c *Client) nativeHost() (NativeCallHost, error) {
	native, ok := c.host.(NativeCallHost)
	if !ok {
		return nil, MediaError("operation requires native group/video call control")
	}
	return native, nil
}

func (c *Client) GroupCall(ctx context.Context, targets []types.JID, opts GroupCallOptions) (*CallHandle, error) {
	if opts.GroupJID != nil && (opts.GroupJID.Server != types.GroupServer || opts.GroupJID.User == "") {
		return nil, SetupError("group-bound call requires a valid group JID")
	}
	endpoints, err := opts.endpoints()
	if err != nil {
		return nil, err
	}
	audio := endpoints.audio
	video := endpoints.video
	if video != nil && !video.hasValidTiming() {
		return nil, MediaError("video RTP timestamp stride must be non-zero")
	}
	native, err := c.nativeHost()
	if err != nil {
		return nil, err
	}
	minRemote := signaling.GroupCallMinRemoteParticipants(opts.GroupJID != nil)
	rosterError := func() error {
		kind := "group"
		if opts.GroupJID != nil {
			kind = "group-bound"
		}
		return SetupError(fmt.Sprintf("%s call requires %d..=%d remote users", kind, minRemote, signaling.GroupCallMaxRemoteParticipants))
	}
	ownLID, ok := c.host.OwnLID()
	if !ok {
		return nil, MediaError("no own LID")
	}
	ownUser := ownLID.ToNonAD()
	var ownPN *types.JID
	if pn, ok := c.host.OwnPN(); ok {
		nonAD := pn.ToNonAD()
		ownPN = &nonAD
	}
	candidates := make([]types.JID, 0, len(targets))
	for _, target := range targets {
		target = target.ToNonAD()
		if target == ownUser || (ownPN != nil && *ownPN == target) {
			if opts.ExcludeLocalUser {
				continue
			}
			return nil, SetupError("group call target cannot be the local user")
		}
		candidates = append(candidates, target)
	}
	if len(candidates) > signaling.GroupCallMaxRemoteParticipants {
		return nil, rosterError()
	}
	resolved := make([]*types.JID, len(candidates))
	done := make(chan struct{}, len(candidates))
	for i, target := range candidates {
		go func(i int, target types.JID) {
			defer func() { done <- struct{}{} }()
			if target.Server == types.HiddenUserServer {
				resolved[i] = &target
				return
			}
			if lid, ok := native.ResolveRecipientToLID(ctx, target); ok {
				nonAD := lid.ToNonAD()
				resolved[i] = &nonAD
			}
		}(i, target)
	}
	for range candidates {
		<-done
	}
	seen := make(map[types.JID]struct{}, len(resolved))
	remote := make([]types.JID, 0, len(resolved))
	for _, jid := range resolved {
		if jid == nil {
			return nil, ErrNoDevices
		}
		if *jid == ownUser {
			if opts.ExcludeLocalUser {
				continue
			}
			return nil, SetupError("group call target cannot be the local user")
		}
		if _, dup := seen[*jid]; dup {
			return nil, SetupError("group call targets must be unique")
		}
		seen[*jid] = struct{}{}
		remote = append(remote, *jid)
		if len(remote) > signaling.GroupCallMaxRemoteParticipants {
			return nil, rosterError()
		}
	}
	if len(remote) < minRemote || len(remote) > signaling.GroupCallMaxRemoteParticipants {
		return nil, rosterError()
	}
	devices, err := native.GetUserDevices(ctx, remote)
	if err != nil {
		return nil, SetupError(err.Error())
	}
	devices = DropHostedDevices(devices)
	format := audio.config().Format
	participants := make([]signaling.GroupCallParticipant, 0, len(remote)+1)
	selfDevice := signaling.NewGroupCallDevice(ownLID).WithCapability(1, signaling.OfferCapability(video != nil, format))
	participants = append(participants, signaling.NewGroupCallParticipant(ownUser, []signaling.GroupCallDevice{selfDevice}))
	for _, target := range remote {
		var targetDevices []signaling.GroupCallDevice
		for _, device := range devices {
			if device.ToNonAD() == target {
				targetDevices = append(targetDevices, signaling.NewGroupCallDevice(device))
			}
		}
		if len(targetDevices) == 0 {
			return nil, ErrNoDevices
		}
		participants = append(participants, signaling.NewGroupCallParticipant(target, targetDevices))
	}
	callID := genCallID()
	requestID := c.host.GenerateRequestID()
	var groupJID *types.JID
	if opts.GroupJID != nil {
		nonAD := opts.GroupJID.ToNonAD()
		groupJID = &nonAD
	}
	offer, err := signaling.BuildInitialGroupOffer(&signaling.InitialGroupOfferParams{
		CallID:       callID,
		ID:           requestID,
		CallCreator:  ownLID,
		GroupJID:     groupJID,
		Participants: participants,
		AudioRate:    format.SignalingRate,
		Video:        video != nil,
	})
	if err != nil {
		return nil, ResponseError(err.Error())
	}
	ack, err := c.host.WatchAck(requestID)
	if err != nil {
		return nil, ResponseError("duplicate group-offer request id")
	}
	defer ack.Release()
	session := signaling.NewOutgoingCallSession(callID, callServiceJID(callID), ownLID)
	session.AudioFormat = &format
	session.IsVideo = video != nil
	session.TransitionTo(signaling.CallPhaseCalling)
	registration, err := newRegisteredCall(ctx, c.host, session, true)
	if err != nil {
		return nil, err
	}
	teardown := newGroupOfferTeardown(c.host, registration)
	defer teardown.drop()
	if err := c.host.SendNode(ctx, offer); err != nil {
		return nil, asCallError(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, OfferAckRelayTimeout)
	response, err := ack.Wait(waitCtx)
	timedOut := waitCtx.Err() != nil && ctx.Err() == nil
	cancel()
	if err != nil {
		if timedOut {
			return nil, ErrResponseTimeout
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ResponseError("group offer response channel closed")
	}
	ackUpdate, err := signaling.ParseInitialGroupCallAck(response)
	if err != nil {
		return nil, ResponseError(err.Error())
	}
	if ackUpdate == nil {
		return nil, ResponseError("group offer ack has no group snapshot")
	}
	if ackUpdate.CallID != callID || ackUpdate.CallCreator != ownLID {
		return nil, ResponseError("group offer ack identity mismatch")
	}
	if err := ensureGroupOfferMedia(ackUpdate, video != nil); err != nil {
		return nil, err
	}
	registry := c.CallRegistry()
	lock, ok := registry.GroupTransitionLock(callID, registration.generation)
	if !ok {
		return nil, ErrCallEndedDuringSetup
	}
	if !lock.Lock(ctx.Done()) {
		return nil, ctx.Err()
	}
	spec, groupEpoch, err := func() (engine.MediaSessionSpec, *engine.GroupEpochInit, error) {
		defer lock.Unlock()
		if err := registration.ensureCurrent(); err != nil {
			return engine.MediaSessionSpec{}, nil, err
		}
		applied := registry.ApplyInitialOfferAckIfCurrent(*cloneGroupUpdate(ackUpdate), registration.generation)
		if applied != signaling.GroupStateApplied && applied != signaling.GroupStateStale {
			return engine.MediaSessionSpec{}, nil, ResponseError("group offer ack snapshot was rejected")
		}
		update := groupSnapshotIfCurrent(registry, callID, registration.generation)
		if update == nil {
			return engine.MediaSessionSpec{}, nil, ErrCallEndedDuringSetup
		}
		if err := ensureGroupOfferMedia(update, video != nil); err != nil {
			return engine.MediaSessionSpec{}, nil, err
		}
		if !registry.TransitionIfCurrent(callID, registration.generation, signaling.CallPhaseConnecting) {
			return engine.MediaSessionSpec{}, nil, ErrCallEndedDuringSetup
		}
		relayInfo := update.Relay
		if relayInfo == nil {
			relayInfo = ackUpdate.Relay
		}
		if relayInfo == nil {
			return engine.MediaSessionSpec{}, nil, MediaError("group offer ack has no relay")
		}
		key := engine.MediaSessionKey{CallID: callID, Generation: registration.generation}
		spec, err := engine.MediaSessionSpecForGroup(signaling.CallDirectionOutgoing, key, ownLID.String(), ownLID.String(), relayInfo)
		if err != nil {
			return engine.MediaSessionSpec{}, nil, SetupError(err.Error())
		}
		spec.Group = &engine.MediaGroupSpec{CallCreator: ownLID, SelfJID: ownLID, InitialUpdate: *cloneGroupUpdate(update)}
		retained, hasRetained := registry.PendingGroupEpochTransactionIfCurrent(callID, registration.generation)
		rekeyUpdate := groupOfferEpochUpdate(ackUpdate, update, retained, hasRetained)
		if rekeyUpdate == nil {
			return spec, nil, nil
		}
		fanout, err := c.FanoutGroupEpoch(ctx, rekeyUpdate)
		if err != nil {
			return engine.MediaSessionSpec{}, nil, err
		}
		var init *engine.GroupEpochInit
		if err := fanout.Commit(func(epoch []byte) error {
			init = &engine.GroupEpochInit{TransactionID: rekeyUpdate.TransactionID, Epoch: engine.NewMediaGroupEpoch(epoch)}
			return nil
		}); err != nil {
			return engine.MediaSessionSpec{}, nil, err
		}
		return spec, init, nil
	}()
	if err != nil {
		return nil, err
	}
	if !c.host.IsConnected() {
		return nil, ConnectError(errDisconnectedDuringSetup)
	}
	handle, err := c.openRegisteredMedia(ctx, registration, spec, audio, video, groupEpoch, nil)
	if err != nil {
		return nil, err
	}
	registration.disarm()
	teardown.disarm()
	return handle, nil
}

func (c *Client) GroupBoundCall(ctx context.Context, group types.JID, resolver GroupRoutingResolver, opts CallOptions) (*CallHandle, error) {
	if _, err := opts.endpoints(); err != nil {
		return nil, err
	}
	if group.Server != types.GroupServer || group.User == "" {
		return nil, SetupError("group-bound call requires a valid group JID")
	}
	if resolver == nil {
		native, ok := c.host.(GroupRoutingResolver)
		if !ok {
			return nil, SetupError("group routing info is unavailable")
		}
		resolver = native
	}
	participants, err := resolver.GroupParticipants(ctx, group)
	if err != nil {
		return nil, SetupError(err.Error())
	}
	groupJID := group.ToNonAD()
	return c.GroupCall(ctx, participants, GroupCallOptions{CallOptions: opts, GroupJID: &groupJID, ExcludeLocalUser: true})
}

func (c *Client) JoinCallLinkCall(ctx context.Context, tokenOrURL string, linkMedia signaling.CallLinkMedia, opts CallOptions) (*CallHandle, error) {
	endpoints, err := opts.endpoints()
	if err != nil {
		return nil, err
	}
	audio := endpoints.audio
	video := endpoints.video
	if audio.signalingRate() != WASampleRate {
		return nil, AudioFormatNotOfferedError(audio.signalingRate())
	}
	if video != nil && !video.hasValidTiming() {
		return nil, MediaError("video RTP timestamp stride must be non-zero")
	}
	switch {
	case linkMedia == signaling.CallLinkVideo && video == nil:
		return nil, MediaError("video call link requires video source and sink")
	case linkMedia == signaling.CallLinkAudio && video != nil:
		return nil, MediaError("audio call link cannot attach video endpoints")
	}
	joined, err := c.JoinCallLinkRegistrationWithAudio(ctx, tokenOrURL, linkMedia, audio.config().Format)
	if err != nil {
		return nil, err
	}
	join := joined.Join
	generation := joined.Generation
	registry := c.CallRegistry()
	registration, err := registeredFromExisting(registry, join.CallID, generation)
	if err != nil {
		return nil, err
	}
	teardown := newCallLinkTeardown(c.host, registration)
	defer teardown.drop()
	var update *signaling.GroupCallUpdate
	for update == nil {
		listener, ok := registry.ListenGroupUpdate(join.CallID, generation)
		if !ok {
			return nil, MediaError("call-link ended before admission")
		}
		if snapshot := groupSnapshotIfCurrent(registry, join.CallID, generation); snapshot != nil {
			if err := ensureCallLinkAdmittedSnapshot(snapshot, join.CallCreator, linkMedia); err != nil {
				return nil, err
			}
			if snapshot.Relay != nil {
				update = snapshot
				break
			}
			if phase, ok := registry.PhaseIfCurrent(join.CallID, generation); ok && phase == signaling.CallPhaseConnecting {
				relayed, err := waitForGroupRelayWithTimeout(ctx, registry, join.CallID, generation)
				if err != nil {
					return nil, err
				}
				if err := ensureCallLinkAdmittedSnapshot(relayed, join.CallCreator, linkMedia); err != nil {
					return nil, err
				}
				update = relayed
				break
			}
		}
		select {
		case <-listener:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if update.Relay == nil {
		return nil, MediaError("call-link group snapshot has no relay")
	}
	ownLID, ok := c.host.OwnLID()
	if !ok {
		return nil, MediaError("no own LID")
	}
	key := engine.MediaSessionKey{CallID: join.CallID, Generation: generation}
	spec, err := engine.MediaSessionSpecForGroup(signaling.CallDirectionOutgoing, key, ownLID.String(), join.CallCreator.String(), update.Relay)
	if err != nil {
		return nil, SetupError(err.Error())
	}
	spec.Group = &engine.MediaGroupSpec{CallCreator: join.CallCreator, SelfJID: ownLID, InitialUpdate: *cloneGroupUpdate(update)}
	if !c.host.IsConnected() {
		return nil, ConnectError(errDisconnectedDuringSetup)
	}
	handle, err := c.openRegisteredMedia(ctx, registration, spec, audio, video, nil, nil)
	if err != nil {
		return nil, err
	}
	registration.disarm()
	teardown.disarm()
	return handle, nil
}
