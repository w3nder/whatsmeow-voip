package voip

import (
	"context"
	"strings"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type AcceptOptions struct {
	CallOptions
	LocalOnlyOnCancel bool
}

func offerOf(incoming *signaling.IncomingCall) (signaling.OfferAction, bool) {
	switch action := incoming.Action.(type) {
	case signaling.OfferAction:
		return action, true
	case *signaling.OfferAction:
		if action == nil {
			return signaling.OfferAction{}, false
		}
		return *action, true
	default:
		return signaling.OfferAction{}, false
	}
}

func offerAdvertisesRate(offered []signaling.CallAudioCodec, rate uint32) bool {
	if len(offered) == 0 {
		return true
	}
	for _, codec := range offered {
		if strings.EqualFold(codec.Enc, "opus") && codec.Rate == rate {
			return true
		}
	}
	return false
}

func planIncomingAudio(incoming *signaling.IncomingCall, audio *audioEndpoints, offered []signaling.CallAudioCodec) (engine.MediaAudioSpec, signaling.NegotiatedAudioPlan, error) {
	config := audio.config()
	var selected *media.AudioCodec
	if codec, ok := signaling.PeerSelectedCodecFromOffer(incoming, config.Format); ok {
		selected = &codec
	}
	plan, err := negotiatedAudioPlan(config.Format, audio.isEncoded(), selected)
	if err != nil {
		return config, plan, err
	}
	config.Format = plan.EngineFormat
	if !offerAdvertisesRate(offered, plan.WireFormat.SignalingRate) {
		return config, plan, AudioFormatNotOfferedError(plan.WireFormat.SignalingRate)
	}
	return config, plan, nil
}

func buildDirectSpec(ctx context.Context, host DirectCallHost, incoming *signaling.IncomingCall, enableVideo bool, audio engine.MediaAudioSpec, generation uint64) (engine.MediaSessionSpec, error) {
	offer, ok := offerOf(incoming)
	if !ok {
		return engine.MediaSessionSpec{}, ErrNotAnOffer
	}
	ownLID, ok := host.OwnLID()
	if !ok {
		return engine.MediaSessionSpec{}, MediaError("no own LID")
	}
	key := engine.MediaSessionKey{CallID: offer.CallID, Generation: generation}
	offerMedia := incoming.Media()
	if offerMedia == nil {
		return engine.MediaSessionSpec{}, MediaError("offer carried no media block")
	}
	enc := offerMedia.EncFor(&ownLID)
	if enc == nil {
		return engine.MediaSessionSpec{}, MediaError("offer carried no callKey for this device")
	}
	encType, ok := ParseEncType(enc.EncType)
	if !ok {
		return engine.MediaSessionSpec{}, MediaError("unknown enc type")
	}
	plaintext, err := host.Decrypt(ctx, offer.CallCreator, encType, enc.Ciphertext)
	if err != nil {
		return engine.MediaSessionSpec{}, DecryptError(err.Error())
	}
	defer clear(plaintext)
	unpadded, err := UnpadMessage(plaintext, enc.Version)
	if err != nil {
		return engine.MediaSessionSpec{}, DecryptError(err.Error())
	}
	callKey, hasKey, err := DecodeCallKeyMessage(unpadded)
	if err != nil {
		return engine.MediaSessionSpec{}, DecryptError("decode call message: " + err.Error())
	}
	if !hasKey || len(callKey) == 0 {
		return engine.MediaSessionSpec{}, MediaError("offer carried no callKey")
	}
	if offerMedia.Relay == nil {
		clear(callKey)
		return engine.MediaSessionSpec{}, MediaError("offer carried no <relay>")
	}
	spec, err := engine.MediaSessionSpecFromRelay(signaling.CallDirectionIncoming, key, ownLID.String(), offer.CallCreator.String(), callKey, offerMedia.Relay)
	if err != nil {
		clear(callKey)
		return engine.MediaSessionSpec{}, SetupError(err.Error())
	}
	spec.Audio = audio
	spec.EnableVideo = enableVideo
	return spec, nil
}

func (c *Client) Accept(ctx context.Context, incoming *signaling.IncomingCall, opts AcceptOptions) (*CallHandle, error) {
	endpoints, err := opts.endpoints()
	if err != nil {
		return nil, err
	}
	if incoming.Group == nil {
		handle, err := startDirectAccept(ctx, c.host, incoming, endpoints.audio, endpoints.video, opts.LocalOnlyOnCancel)
		if err != nil {
			return nil, err
		}
		handle.client = c
		return handle, nil
	}
	return c.acceptGroup(ctx, incoming, endpoints.audio, endpoints.video, opts.LocalOnlyOnCancel)
}

func AcceptDirect(ctx context.Context, host DirectCallHost, incoming *signaling.IncomingCall, opts AcceptOptions) (*CallHandle, error) {
	if err := EnsureHostConnected(host); err != nil {
		return nil, err
	}
	endpoints, err := opts.endpoints()
	if err != nil {
		return nil, err
	}
	return startDirectAccept(ctx, host, incoming, endpoints.audio, endpoints.video, opts.LocalOnlyOnCancel)
}

func CallDirectHost(ctx context.Context, host DirectCallHost, peer types.JID, opts CallOptions) (*CallHandle, error) {
	if err := EnsureHostConnected(host); err != nil {
		return nil, err
	}
	endpoints, err := opts.endpoints()
	if err != nil {
		return nil, err
	}
	return startDirectOutgoing(ctx, host, peer, endpoints.audio, endpoints.video)
}

func startDirectAccept(ctx context.Context, host DirectCallHost, incoming *signaling.IncomingCall, audio *audioEndpoints, video *videoEndpoints, localOnlyOnCancel bool) (*CallHandle, error) {
	state := host.CallState()
	epoch := state.Epoch()
	offer, ok := offerOf(incoming)
	if !ok {
		return nil, ErrNotAnOffer
	}
	registry := HostRegistry(host)
	if incoming.Group == nil && registry.IsGroupCall(offer.CallID) {
		return nil, ErrCallEndedDuringSetup
	}
	if incoming.Group != nil {
		return nil, MediaError("direct call control does not accept group offers")
	}
	if offer.CallID == "" {
		return nil, ErrEmptyCallID
	}
	if video != nil && !video.hasValidTiming() {
		return nil, MediaError("video RTP timestamp stride must be non-zero")
	}
	if video != nil && !offer.IsVideo {
		return nil, ErrVideoNotOffered
	}
	audioConfig, plan, err := planIncomingAudio(incoming, audio, offer.Audio)
	if err != nil {
		return nil, err
	}
	if incoming.Media() == nil {
		return nil, MediaError("offer carried no media block")
	}
	session := signaling.NewIncomingCallSession(offer.CallID, incoming.From, offer.CallCreator)
	wire := plan.WireFormat
	session.AudioFormat = &wire
	session.IsVideo = video != nil
	if incoming.VideoOrientation != nil {
		session.PeerVideoOrientation = &signaling.PeerVideoOrientation{Announcer: incoming.From, Orientation: *incoming.VideoOrientation}
	}
	ringing, hasRinging := incoming.RingingGeneration()
	registration, err := newDirectRegisteredCall(ctx, host, session, ringing, hasRinging)
	if err != nil {
		return nil, err
	}
	defer registration.drop()
	if err := state.EnsureEpoch(epoch); err != nil {
		return nil, err
	}
	teardown := newAnswerTeardown(host, registration)
	teardown.localOnlyOnCancel = localOnlyOnCancel
	preaccept, accept, err := buildAnswerSignaling(incoming, plan.WireFormat, video != nil, false, host.GenerateRequestID(), host.GenerateRequestID())
	if err != nil {
		return nil, err
	}
	teardown.arm()
	registration.disarm()
	handle, err := func() (*CallHandle, error) {
		spec, err := sendPreacceptThenPrepare(ctx, host, registration, teardown, &preaccept, func() (engine.MediaSessionSpec, error) {
			return buildDirectSpec(ctx, host, incoming, video != nil, audioConfig, registration.generation)
		})
		if err != nil {
			return nil, err
		}
		if !host.IsConnected() {
			return nil, ConnectError(errDisconnectedDuringSetup)
		}
		if err := registration.ensureCurrent(); err != nil {
			return nil, err
		}
		if err := sendAnswerNode(ctx, host, registration, teardown, accept); err != nil {
			return nil, err
		}
		return openRegisteredMediaHost(ctx, host, registration, spec, audio, video, nil, plan.EngineSwitch)
	}()
	if err != nil {
		teardown.terminate(ctx)
		return nil, err
	}
	teardown.disarm()
	if ownLID, ok := host.OwnLID(); ok {
		registry.SetGroupInviteSelfDevice(handle.callID, handle.generation, signaling.NewGroupCallDevice(ownLID).WithCapability(1, signaling.OfferCapability(video != nil, plan.WireFormat)))
		if offerMedia := incoming.Media(); offerMedia != nil && offerMedia.PeerDevice != nil {
			registry.SetGroupInvitePeerDevice(handle.callID, handle.generation, *offerMedia.PeerDevice)
		}
	}
	return handle, nil
}

func (c *Client) acceptGroup(ctx context.Context, incoming *signaling.IncomingCall, audio *audioEndpoints, video *videoEndpoints, localOnlyOnCancel bool) (*CallHandle, error) {
	offer, ok := offerOf(incoming)
	if !ok {
		return nil, ErrNotAnOffer
	}
	audioConfig, plan, err := planIncomingAudio(incoming, audio, offer.Audio)
	if err != nil {
		return nil, err
	}
	if offer.CallID == "" {
		return nil, ErrEmptyCallID
	}
	hasVideo := video != nil
	if video != nil && !video.hasValidTiming() {
		return nil, MediaError("video RTP timestamp stride must be non-zero")
	}
	if hasVideo && !offer.IsVideo {
		return nil, ErrVideoNotOffered
	}
	registry := c.CallRegistry()
	generation, ok := incoming.RingingGeneration()
	if !ok {
		return nil, ErrCallEndedDuringSetup
	}
	if current, ok := registry.RingingGroupGeneration(offer.CallID, offer.CallCreator); !ok || current != generation {
		return nil, ErrCallEndedDuringSetup
	}
	group := groupSnapshotIfCurrent(registry, offer.CallID, generation)
	if group == nil {
		return nil, ErrCallEndedDuringSetup
	}
	mediaMismatch := func(group *signaling.GroupCallUpdate) bool {
		return group != nil && (group.Media == "video") != offer.IsVideo
	}
	if mediaMismatch(group) {
		return nil, ResponseError("group offer signaling and roster media modes differ")
	}
	needsGroupRelay := incoming.Media() == nil && group.Relay == nil
	session := signaling.NewIncomingCallSession(offer.CallID, callServiceJID(offer.CallID), offer.CallCreator)
	wire := plan.WireFormat
	session.AudioFormat = &wire
	session.IsVideo = hasVideo
	if incoming.VideoOrientation != nil {
		announcer := incoming.From
		if incoming.Participant != nil {
			announcer = *incoming.Participant
		}
		session.PeerVideoOrientation = &signaling.PeerVideoOrientation{Announcer: announcer, Orientation: *incoming.VideoOrientation}
	}
	session.Group = group
	session.TransitionTo(signaling.CallPhaseConnecting)
	registration, err := func() (*registeredCall, error) {
		unlock, err := LockAnswerTransition(ctx, c.host, offer.CallID)
		if err != nil {
			return nil, err
		}
		defer unlock()
		if current, ok := registry.RingingGroupGeneration(offer.CallID, offer.CallCreator); !ok || current != generation {
			return nil, ErrCallEndedDuringSetup
		}
		group = groupSnapshotIfCurrent(registry, offer.CallID, generation)
		if mediaMismatch(group) {
			return nil, ResponseError("group offer signaling and roster media modes differ")
		}
		needsGroupRelay = incoming.Media() == nil && (group == nil || group.Relay == nil)
		if !registry.PromoteRingingGroupIfCurrent(session, generation) {
			return nil, ErrCallEndedDuringSetup
		}
		return registeredFromExisting(registry, offer.CallID, generation)
	}()
	if err != nil {
		return nil, err
	}
	defer registration.drop()
	teardown := newAnswerTeardown(c.host, registration)
	teardown.localOnlyOnCancel = localOnlyOnCancel
	preaccept, accept, err := buildAnswerSignaling(incoming, plan.WireFormat, hasVideo, true, c.host.GenerateRequestID(), c.host.GenerateRequestID())
	if err != nil {
		return nil, err
	}
	teardown.arm()
	registration.disarm()
	handle, err := func() (*CallHandle, error) {
		var preacceptNode, acceptNode = &preaccept, &accept
		if needsGroupRelay {
			if err := sendAnswerNode(ctx, c.host, registration, teardown, preaccept); err != nil {
				return nil, err
			}
			if err := sendAnswerNode(ctx, c.host, registration, teardown, accept); err != nil {
				return nil, err
			}
			relayed, err := waitForGroupRelayWithTimeout(ctx, registry, offer.CallID, registration.generation, c.relayAckTimeout)
			if err != nil {
				return nil, err
			}
			group = relayed
			if mediaMismatch(group) {
				return nil, ResponseError("group offer signaling and roster media modes differ")
			}
			preacceptNode, acceptNode = nil, nil
		}
		spec, err := sendPreacceptThenPrepare(ctx, c.host, registration, teardown, preacceptNode, func() (engine.MediaSessionSpec, error) {
			return c.buildAcceptSpec(ctx, incoming, offer, hasVideo, audioConfig, group, registration.generation)
		})
		if err != nil {
			return nil, err
		}
		if !c.host.IsConnected() {
			return nil, ConnectError(errDisconnectedDuringSetup)
		}
		if err := registration.ensureCurrent(); err != nil {
			return nil, err
		}
		if acceptNode != nil {
			if err := sendAnswerNode(ctx, c.host, registration, teardown, *acceptNode); err != nil {
				return nil, err
			}
		}
		return c.openRegisteredMedia(ctx, registration, spec, audio, video, nil, plan.EngineSwitch)
	}()
	if err != nil {
		teardown.terminate(ctx)
		return nil, err
	}
	teardown.disarm()
	return handle, nil
}

func (c *Client) buildAcceptSpec(ctx context.Context, incoming *signaling.IncomingCall, offer signaling.OfferAction, enableVideo bool, audio engine.MediaAudioSpec, group *signaling.GroupCallUpdate, generation uint64) (engine.MediaSessionSpec, error) {
	if offer.CallID == "" {
		return engine.MediaSessionSpec{}, ErrEmptyCallID
	}
	ownLID, ok := c.host.OwnLID()
	if !ok {
		return engine.MediaSessionSpec{}, MediaError("no own LID")
	}
	key := engine.MediaSessionKey{CallID: offer.CallID, Generation: generation}
	if group != nil && group.Relay != nil {
		spec, err := engine.MediaSessionSpecForGroup(signaling.CallDirectionIncoming, key, ownLID.String(), offer.CallCreator.String(), group.Relay)
		if err != nil {
			return engine.MediaSessionSpec{}, SetupError(err.Error())
		}
		spec.Audio = audio
		spec.EnableVideo = enableVideo
		spec.Group = &engine.MediaGroupSpec{CallCreator: offer.CallCreator, SelfJID: ownLID, InitialUpdate: *cloneGroupUpdate(group)}
		return spec, nil
	}
	return buildDirectSpec(ctx, c.host, incoming, enableVideo, audio, generation)
}
