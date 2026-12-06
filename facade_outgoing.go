package voip

import (
	"context"
	"fmt"
	"strconv"
	"sync/atomic"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type CallOptions struct {
	AudioSource   engine.AudioSource
	AudioSink     engine.AudioSink
	StandardOpus  bool
	EncodedSource engine.EncodedAudioSource
	EncodedSink   engine.EncodedAudioSink
	EncodedFormat media.AudioFormat
	VideoSource   engine.VideoSource
	VideoSink     engine.VideoSink
}

func (o CallOptions) endpoints() (mediaEndpoints, error) {
	var endpoints mediaEndpoints
	switch {
	case o.EncodedSource != nil || o.EncodedSink != nil:
		if o.EncodedSource == nil || o.EncodedSink == nil {
			return endpoints, MediaError("encoded audio requires both a source and a sink")
		}
		endpoints.setEncodedAudio(o.EncodedFormat, o.EncodedSource, o.EncodedSink)
	case o.AudioSource != nil || o.AudioSink != nil:
		if o.AudioSource == nil || o.AudioSink == nil {
			return endpoints, MediaError("PCM audio requires both a source and a sink")
		}
		if o.StandardOpus {
			endpoints.setAudioOpus(o.AudioSource, o.AudioSink)
		} else {
			endpoints.setAudio(o.AudioSource, o.AudioSink)
		}
	default:
		return endpoints, ErrMissingAudio
	}
	if o.VideoSource != nil || o.VideoSink != nil {
		if o.VideoSource == nil || o.VideoSink == nil {
			return endpoints, MediaError("video calls require both a source and a sink")
		}
		endpoints.setVideo(o.VideoSource, o.VideoSink)
	}
	return endpoints, nil
}

func (c *Client) CallDirect(ctx context.Context, peer types.JID, opts CallOptions) (*CallHandle, error) {
	endpoints, err := opts.endpoints()
	if err != nil {
		return nil, err
	}
	handle, err := startDirectOutgoing(ctx, c.host, peer, endpoints.audio, endpoints.video)
	if err != nil {
		return nil, err
	}
	handle.client = c
	return handle, nil
}

func startDirectOutgoing(ctx context.Context, host DirectCallHost, peer types.JID, audio *audioEndpoints, video *videoEndpoints) (*CallHandle, error) {
	if (peer.Server != types.DefaultUserServer && peer.Server != types.HiddenUserServer) || peer.User == "" {
		return nil, MediaError("direct calls require a PN or LID user JID")
	}
	state := host.CallState()
	epoch := state.Epoch()
	if video != nil && !video.hasValidTiming() {
		return nil, MediaError("video RTP timestamp stride must be non-zero")
	}
	ownLID, ok := host.OwnLID()
	if !ok {
		return nil, MediaError("no own LID")
	}
	if ownLID.Server != types.HiddenUserServer || ownLID.User == "" {
		return nil, MediaError("direct calls require an own LID user JID")
	}
	resolved, err := host.ResolvePeer(ctx, peer)
	if err != nil {
		return nil, err
	}
	if err := state.EnsureEpoch(epoch); err != nil {
		return nil, err
	}
	if resolved.Server != types.HiddenUserServer || resolved.User == "" {
		return nil, MediaError("resolved call peer must be a LID user JID")
	}
	callKey := randomCallKey()
	plaintext := encodeCallKey(callKey)
	keys, err := host.PrepareKeys(ctx, resolved, plaintext)
	clear(plaintext)
	if err != nil {
		clear(callKey)
		return nil, err
	}
	if err := state.EnsureEpoch(epoch); err != nil {
		clear(callKey)
		return nil, err
	}
	return placeCallPrepared(ctx, host, genCallID(), resolved, ownLID, ownLID, audio, video, callKey, keys, epoch)
}

func placeCallPrepared(ctx context.Context, host DirectCallHost, callID string, peer, callCreator, ownLID types.JID, audio *audioEndpoints, video *videoEndpoints, callKey []byte, keys DirectCallKeys, epoch uint64) (*CallHandle, error) {
	if len(keys.DeviceKeys) == 0 {
		return nil, ErrNoDevices
	}
	state := host.CallState()
	multiDevice := len(keys.RingDevices) > 1
	privacyToken, err := host.ReadToken(ctx, peer)
	if err != nil {
		return nil, err
	}
	if err := state.EnsureEpoch(epoch); err != nil {
		return nil, err
	}
	if !host.IsConnected() {
		return nil, ConnectError(errDisconnectedDuringSetup)
	}
	offerID := host.GenerateRequestID()
	format := audio.config().Format
	offer := signaling.BuildOffer(&signaling.OfferParams{
		CallID:         callID,
		To:             peer,
		CallCreator:    callCreator,
		DeviceKeys:     keys.DeviceKeys,
		PrivacyToken:   privacyToken,
		Capability:     signaling.OfferCapability(video != nil, format),
		DeviceIdentity: keys.DeviceIdentity,
		ID:             &offerID,
		MultiDevice:    multiDevice,
		Video:          video != nil,
		AudioRates:     []string{strconv.FormatUint(uint64(audio.signalingRate()), 10)},
	})
	ack, err := host.WatchAck(offerID)
	if err != nil {
		return nil, asCallError(err)
	}
	ackOwned := true
	defer func() {
		if ackOwned {
			ack.Release()
		}
	}()
	registry := HostRegistry(host)
	session := signaling.NewOutgoingCallSession(callID, peer, callCreator)
	session.AudioFormat = &format
	session.IsVideo = video != nil
	session.RingDevices = keys.RingDevices
	session.TransitionTo(signaling.CallPhaseCalling)
	generation := registry.Insert(session)
	startupArmed := true
	defer func() {
		if startupArmed {
			cancelStartRegistration(registry, callID, generation)
			state.TakePendingOutgoingIfCurrent(callID, generation)
		}
	}()
	registry.SetGroupInviteSelfDevice(callID, generation, signaling.NewGroupCallDevice(ownLID).WithCapability(1, signaling.OfferCapability(video != nil, format)))
	muted := new(atomic.Bool)
	ended := newEndedFlag()
	registry.SetEndedNotify(callID, generation, ended.notify)
	media := registry.MediaSession(callID, generation)
	if media == nil {
		return nil, ErrCallEndedDuringSetup
	}
	events := media.Subscribe()
	shared := newVideoShared()
	pending := &pendingOutgoing{
		generation:    generation,
		selfLID:       ownLID.String(),
		peerLID:       peer.String(),
		callKey:       callKey,
		audio:         audio,
		video:         video,
		videoShared:   shared,
		videoTeardown: videoTeardownHook(shared),
		muted:         muted,
		ended:         ended,
		media:         media,
	}
	state.PutPendingOutgoing(callID, pending)
	if err := state.EnsureEpoch(epoch); err != nil {
		return nil, err
	}
	if !registry.IsCurrent(callID, generation) {
		return nil, ErrCallEndedDuringSetup
	}
	if err := host.SendNode(ctx, offer); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		startupArmed = false
		_, removed := state.TakePendingOutgoingIfCurrent(callID, generation)
		registry.RemoveIfCurrent(callID, generation)
		if removed {
			ended.notify()
		}
		return nil, asCallError(err)
	}
	if err := state.EnsureEpoch(epoch); err != nil {
		return nil, err
	}
	if !registry.IsCurrent(callID, generation) {
		return nil, ErrCallEndedDuringSetup
	}
	go host.IssueToken(context.Background(), peer)
	ackOwned = false
	spawnDirectRelayWaiter(host, callID, generation, ack, &callerIdentity{peer: peer, callCreator: callCreator})
	startupArmed = false
	return &CallHandle{
		host:        host,
		callID:      callID,
		generation:  generation,
		peerJID:     peer,
		callCreator: callCreator,
		registry:    registry,
		state:       state,
		muted:       muted,
		video:       shared,
		events:      events,
		ended:       ended,
		media:       media,
	}, nil
}

type callerIdentity struct {
	peer        types.JID
	callCreator types.JID
}

func spawnDirectRelayWaiter(host DirectCallHost, callID string, generation uint64, ack *CallAck, caller *callerIdentity) {
	pending, ok := host.CallState().pendingOutgoingIfCurrent(callID, generation)
	if !ok {
		ack.Release()
		return
	}
	outgoing, ok := pending.(*pendingOutgoing)
	if !ok {
		ack.Release()
		return
	}
	ended := outgoing.ended
	go func() {
		waitCtx, cancel := context.WithTimeout(context.Background(), OfferAckRelayTimeout)
		defer cancel()
		go func() {
			select {
			case <-ended.done():
				cancel()
			case <-waitCtx.Done():
			}
		}()
		node, err := ack.Wait(waitCtx)
		if ended.isDone() {
			return
		}
		var relayData *relay.Data
		var reason string
		switch {
		case err == nil:
			if !HostRegistry(host).IsCurrent(callID, generation) {
				return
			}
			relayData, reason = relayFromOfferAck(node)
			if relayData != nil && caller != nil {
				sendCallerRelayLatency(context.Background(), host, callID, caller.peer, caller.callCreator, relayData, offerAckDevices(node))
			}
		case waitCtx.Err() != nil:
			reason = "the server did not ack the offer in time"
		default:
			reason = err.Error()
		}
		if relayData != nil {
			if _, err := attachOutgoingRelayHost(context.Background(), host, callID, relayData); err != nil {
				vlog().Warn("voip: failed to attach outgoing relay", "call_id", callID, "error", err)
				detail := err.Error()
				FailPendingOutgoingHost(host, callID, generation, &detail)
			}
			return
		}
		vlog().Warn("voip: call failed", "call_id", callID, "reason", reason)
		FailPendingOutgoingHost(host, callID, generation, &reason)
	}()
}

func relayFromOfferAck(ack *waBinary.Node) (*relay.Data, string) {
	if ack == nil {
		return nil, "the server acked the offer but carried no relay"
	}
	if value, ok := ack.Attrs["error"]; ok {
		text := fmt.Sprint(value)
		if text != "" && text != "0" {
			return nil, "the server rejected the offer: " + text
		}
	}
	node := relay.FindRelay(ack)
	if node == nil {
		return nil, "the server acked the offer but carried no relay"
	}
	data, ok := relay.ParseData(node)
	if !ok {
		return nil, "the server acked the offer but carried no relay"
	}
	return &data, ""
}

func offerAckDevices(ack *waBinary.Node) []types.JID {
	var out []types.JID
	var walk func(node *waBinary.Node)
	walk = func(node *waBinary.Node) {
		children, ok := node.Content.([]waBinary.Node)
		if !ok {
			return
		}
		for i := range children {
			child := &children[i]
			switch child.Tag {
			case "relay":
			case "device":
				jid, ok := child.Attrs["jid"].(types.JID)
				if !ok {
					continue
				}
				duplicate := false
				for _, existing := range out {
					if existing == jid {
						duplicate = true
						break
					}
				}
				if !duplicate {
					out = append(out, jid)
				}
			default:
				walk(child)
			}
		}
	}
	if ack != nil {
		walk(ack)
	}
	return out
}

func sendCallerRelayLatency(ctx context.Context, host DirectCallHost, callID string, peer, callCreator types.JID, data *relay.Data, devices []types.JID) {
	endpoint := relay.MediaEndpoint(data)
	if endpoint == nil {
		return
	}
	if endpoint.IPv4TE2Bytes == nil {
		vlog().Warn("voip: caller relaylatency skipped: relay has no te2", "call_id", callID, "relay", endpoint.RelayName)
		return
	}
	latency := uint32(40)
	if endpoint.C2RRTTMs != nil {
		latency = *endpoint.C2RRTTMs
	}
	address := *endpoint.IPv4TE2Bytes
	node := signaling.BuildRelayLatency(&signaling.RelayLatencyParams{
		CallID:       callID,
		To:           peer,
		CallCreator:  callCreator,
		LatencyMs:    latency,
		RelayName:    endpoint.RelayName,
		AddressBytes: address[:],
		Devices:      devices,
	})
	vlog().Info("voip: caller relaylatency", "call_id", callID, "relay", endpoint.RelayName, "devices", len(devices))
	SendCallerCallSignalHost(ctx, host, node, "relaylatency", callID)
}

func attachOutgoingRelayHost(ctx context.Context, host DirectCallHost, callID string, data *relay.Data) (bool, error) {
	state := host.CallState()
	registry := HostRegistry(host)
	taken, ok := state.takePendingOutgoing(callID)
	if !ok {
		return false, nil
	}
	pending, ok := taken.(*pendingOutgoing)
	if !ok {
		taken.NotifyEnded()
		return true, nil
	}
	if current, ok := registry.GenerationOf(callID); !ok || current != pending.generation {
		pending.ended.notify()
		return true, nil
	}
	fail := func(err error, publish bool) (bool, error) {
		if publish {
			publishSetupFailure(pending.media, err.Error())
		}
		registry.RemoveIfCurrent(callID, pending.generation)
		pending.ended.notify()
		return false, err
	}
	key := engine.MediaSessionKey{CallID: callID, Generation: pending.generation}
	spec, err := engine.MediaSessionSpecFromRelay(signaling.CallDirectionOutgoing, key, pending.selfLID, pending.peerLID, append([]byte(nil), pending.callKey...), data)
	if err != nil {
		return fail(SetupError(err.Error()), true)
	}
	spec.Audio = pending.audio.config()
	video := pending.currentVideo()
	spec.EnableVideo = video != nil
	session := registry.MediaSession(callID, pending.generation)
	if session == nil {
		return fail(ConnectError(errCallEndedDuringConnect), false)
	}
	if video != nil {
		pending.videoShared.attachEndpoints(video.source, video.sink, pending.ended)
		pending.videoShared.sendControl(engine.SimpleVideoControl(engine.VideoControlEnable))
	}
	receivers := pending.videoShared.takeReceivers()
	videoOut := engine.NewBoundedMailbox[h264.VideoFrame](VideoOutChannelCap)
	pending.videoShared.spawnOutputDrain(videoOut, pending.generation, pending.ended)
	orientations, _ := registry.PeerVideoOrientations(callID, pending.generation)
	octx := engine.MediaOpenContext{
		Audio:            pending.audio.ports(),
		OnMediaConnected: registry.DirectMediaConnectedHook(spec.Key),
		VideoChannels: engine.MediaVideoChannels{
			Control:       receivers.control,
			ControlSender: pending.videoShared.ctlTx,
			VideoIn:       receivers.videoIn,
			TimedVideoIn:  receivers.timedVideoIn,
			VideoOut:      videoOut,
		},
		VideoTeardown:         pending.videoTeardown,
		PeerVideoOrientations: toOpenOrientations(orientations),
		Muted:                 pending.muted,
	}
	result, endedFirst, waitErr := raceOpen(ctx, registry.Backend(), spec, octx, pending.ended)
	if waitErr != nil {
		return fail(ConnectError(waitErr.Error()), false)
	}
	if endedFirst {
		registry.RemoveIfCurrent(callID, pending.generation)
		pending.ended.notify()
		return false, ConnectError(errCallEndedDuringConnect)
	}
	if result != nil {
		registry.SetCloseReason(callID, pending.generation, engine.SetupFailedClose(result.Error()))
		publishSetupFailure(pending.media, result.Error())
		registry.RemoveIfCurrent(callID, pending.generation)
		pending.ended.notify()
		return false, mapSetupError(result)
	}
	if !registry.IsCurrent(callID, pending.generation) {
		session.Close(engine.LocalClose())
		pending.ended.notify()
		return false, ErrCallEndedDuringSetup
	}
	return true, nil
}
