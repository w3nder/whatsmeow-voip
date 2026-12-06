package voip

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync/atomic"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

const (
	OfferAckRelayTimeout       = 10 * time.Second
	errDisconnectedDuringSetup = "connection dropped during call setup"
	cancelledStartReason       = "call_start_cancelled_remote_unconfirmed"
	errCallEndedDuringConnect  = "call ended during relay connect"
)

func genCallID() string {
	var raw [15]byte
	_, _ = rand.Read(raw[:])
	return "00" + hex.EncodeToString(raw[:])
}

func randomPadLen() byte {
	var b [1]byte
	_, _ = rand.Read(b[:])
	return (b[0] & 0x0f) + 1
}

func padMessageV2(plaintext []byte) []byte {
	pad := randomPadLen()
	out := make([]byte, len(plaintext), len(plaintext)+int(pad))
	copy(out, plaintext)
	for i := byte(0); i < pad; i++ {
		out = append(out, pad)
	}
	return out
}

func encodeCallKey(callKey []byte) []byte {
	message := EncodeCallKeyMessage(callKey)
	padded := padMessageV2(message)
	clear(message)
	return padded
}

func randomCallKey() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return key
}

func negotiatedAudioPlan(configured media.AudioFormat, encodedEndpoint bool, selected *media.AudioCodec) (signaling.NegotiatedAudioPlan, error) {
	plan, err := signaling.PlanNegotiatedAudio(configured, encodedEndpoint, selected)
	if err != nil {
		var mismatch *signaling.EncodedAudioCodecNotNegotiatedError
		if errors.As(err, &mismatch) {
			return plan, EncodedAudioCodecNotNegotiatedError(mismatch.Configured, mismatch.Selected)
		}
		return plan, MediaError("unsupported audio negotiation plan")
	}
	return plan, nil
}

func ensureGroupOfferMedia(update *signaling.GroupCallUpdate, requestedVideo bool) error {
	requested := "audio"
	if requestedVideo {
		requested = "video"
	}
	if update.Media == requested {
		return nil
	}
	return ResponseError("group offer ack changed the requested media mode")
}

func groupOfferEpochUpdate(ackUpdate, currentUpdate *signaling.GroupCallUpdate, retained uint32, hasRetained bool) *signaling.GroupCallUpdate {
	if !ackUpdate.RekeyRequested {
		return nil
	}
	if currentUpdate.TransactionID == 0 {
		return nil
	}
	requested := ackUpdate.TransactionID
	if requested == 0 {
		requested = currentUpdate.TransactionID
	}
	if !hasRetained || retained < requested {
		return currentUpdate
	}
	return nil
}

func ensureCallLinkAdmittedMedia(update *signaling.GroupCallUpdate, requested signaling.CallLinkMedia) error {
	if update.Media == requested.String() {
		return nil
	}
	return ResponseError("call-link admitted snapshot changed the requested media mode")
}

func ensureCallLinkAdmittedSnapshot(update *signaling.GroupCallUpdate, expectedCreator types.JID, requested signaling.CallLinkMedia) error {
	if update.CallCreator != expectedCreator {
		return ResponseError("call-link admitted snapshot changed call identity")
	}
	return ensureCallLinkAdmittedMedia(update, requested)
}

func buildAnswerSignaling(incoming *signaling.IncomingCall, audio media.AudioFormat, video, isGroup bool, preacceptID, acceptID string) (waBinary.Node, waBinary.Node, error) {
	preaccept, accept, ok := signaling.BuildAnswerSignaling(incoming, audio, video, isGroup, preacceptID, acceptID)
	if !ok {
		return waBinary.Node{}, waBinary.Node{}, ErrNotAnOffer
	}
	return preaccept, accept, nil
}

func mapSetupError(err error) error {
	var setup *engine.MediaSetupError
	if errors.As(err, &setup) {
		switch setup.Kind {
		case engine.MediaSetupConnect:
			return ConnectError(setup.Detail)
		case engine.MediaSetupBackend:
			return SetupError(setup.Detail)
		}
	}
	return SetupError(err.Error())
}

func cancelStartRegistration(registry *engine.CallRegistry, callID string, generation uint64) {
	registry.SendCallEventIfCurrent(callID, generation, engine.MediaSetupFailedEvent{Reason: cancelledStartReason})
	registry.SetCloseReason(callID, generation, engine.SetupFailedClose(cancelledStartReason))
	registry.RemoveIfCurrent(callID, generation)
}

func publishSetupFailure(session engine.VoipMediaSession, reason string) {
	if session != nil {
		session.Publish(engine.MediaSetupFailedEvent{Reason: reason})
	}
}

type registeredCall struct {
	registry    *engine.CallRegistry
	callID      string
	peerJID     types.JID
	callCreator types.JID
	generation  uint64
	ended       *endedFlag
	armed       bool
}

func newRegisteredCall(ctx context.Context, host DirectCallHost, session *signaling.CallSession, forceGroup bool) (*registeredCall, error) {
	registry := HostRegistry(host)
	unlock, err := LockAnswerTransition(ctx, host, session.CallID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	var generation uint64
	switch {
	case session.Group != nil:
		promoted := *session
		if g, ok := registry.PromoteRingingGroup(&promoted); ok {
			generation = g
		} else {
			generation = registry.InsertGroup(session)
		}
	case forceGroup:
		generation = registry.InsertGroup(session)
	default:
		generation = registry.Insert(session)
	}
	return registeredWithGeneration(registry, session.CallID, session.PeerJID, session.CallCreator, generation), nil
}

func newDirectRegisteredCall(ctx context.Context, host DirectCallHost, session *signaling.CallSession, offer uint64, hasOffer bool) (*registeredCall, error) {
	if !hasOffer {
		return newRegisteredCall(ctx, host, session, false)
	}
	registry := HostRegistry(host)
	unlock, err := LockAnswerTransition(ctx, host, session.CallID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	generation, ok := registry.InsertDirectForOffer(session, offer)
	if !ok {
		return nil, ErrCallEndedDuringSetup
	}
	return registeredWithGeneration(registry, session.CallID, session.PeerJID, session.CallCreator, generation), nil
}

func registeredWithGeneration(registry *engine.CallRegistry, callID string, peerJID, callCreator types.JID, generation uint64) *registeredCall {
	ended := newEndedFlag()
	registry.SetEndedNotify(callID, generation, ended.notify)
	return &registeredCall{
		registry:    registry,
		callID:      callID,
		peerJID:     peerJID,
		callCreator: callCreator,
		generation:  generation,
		ended:       ended,
		armed:       true,
	}
}

func registeredFromExisting(registry *engine.CallRegistry, callID string, generation uint64) (*registeredCall, error) {
	session, ok := registry.SnapshotIfCurrent(callID, generation)
	if !ok {
		return nil, ErrCallEndedDuringSetup
	}
	return registeredWithGeneration(registry, callID, session.PeerJID, session.CallCreator, generation), nil
}

func (r *registeredCall) ensureCurrent() error {
	if current, ok := r.registry.GenerationOf(r.callID); ok && current == r.generation {
		return nil
	}
	return ErrCallEndedDuringSetup
}

func (r *registeredCall) disarm() {
	r.armed = false
}

func (r *registeredCall) drop() {
	if r.armed {
		r.armed = false
		r.registry.RemoveIfCurrent(r.callID, r.generation)
	}
}

type answerTeardown struct {
	host              DirectCallHost
	epoch             uint64
	registry          *engine.CallRegistry
	callID            string
	peerJID           types.JID
	callCreator       types.JID
	generation        uint64
	armed             bool
	claimed           bool
	unlock            func()
	localOnlyOnCancel bool
	cleanupCompleted  chan<- struct{}
}

func newAnswerTeardown(host DirectCallHost, registration *registeredCall) *answerTeardown {
	return &answerTeardown{
		host:        host,
		epoch:       host.CallState().Epoch(),
		registry:    registration.registry,
		callID:      registration.callID,
		peerJID:     registration.peerJID,
		callCreator: registration.callCreator,
		generation:  registration.generation,
	}
}

func (t *answerTeardown) arm() {
	t.armed = true
}

func (t *answerTeardown) signalCompleted() {
	if t.cleanupCompleted != nil {
		select {
		case t.cleanupCompleted <- struct{}{}:
		default:
		}
		t.cleanupCompleted = nil
	}
}

func (t *answerTeardown) disarm() {
	t.armed = false
	t.claimed = false
	if t.unlock != nil {
		t.unlock()
		t.unlock = nil
	}
	t.signalCompleted()
}

func (t *answerTeardown) terminate(ctx context.Context) {
	if !t.armed {
		return
	}
	unlock, err := LockAnswerTransition(ctx, t.host, t.callID)
	if err != nil {
		t.drop()
		return
	}
	t.unlock = unlock
	if t.host.CallState().Epoch() != t.epoch {
		t.disarm()
		return
	}
	if t.registry.RemoveIfCurrent(t.callID, t.generation) {
		t.claimed = true
		if ctx.Err() != nil {
			t.drop()
			return
		}
		SendAnswerTerminate(ctx, t.host, t.callID, t.peerJID, t.callCreator)
	}
	t.disarm()
}

func (t *answerTeardown) drop() {
	if !t.armed {
		return
	}
	if t.localOnlyOnCancel {
		cancelStartRegistration(t.registry, t.callID, t.generation)
		t.disarm()
		return
	}
	if t.host.CallState().Epoch() != t.epoch {
		t.armed = false
		if t.unlock != nil {
			t.unlock()
			t.unlock = nil
		}
		return
	}
	host := t.host
	epoch := t.epoch
	callID := t.callID
	peerJID := t.peerJID
	callCreator := t.callCreator
	registry := t.registry
	generation := t.generation
	claimed := t.claimed
	unlock := t.unlock
	completed := t.cleanupCompleted
	t.unlock = nil
	t.cleanupCompleted = nil
	t.armed = false
	t.claimed = false
	go func() {
		ctx := context.Background()
		if unlock == nil {
			var err error
			unlock, err = LockAnswerTransition(ctx, host, callID)
			if err != nil {
				return
			}
		}
		defer unlock()
		if host.CallState().Epoch() != epoch {
			return
		}
		if claimed || registry.RemoveIfCurrent(callID, generation) {
			SendAnswerTerminate(ctx, host, callID, peerJID, callCreator)
		}
		if completed != nil {
			select {
			case completed <- struct{}{}:
			default:
			}
		}
	}()
}

type groupOfferTeardown struct {
	host                    DirectCallHost
	registry                *engine.CallRegistry
	callID                  string
	callCreator             types.JID
	generation              uint64
	terminateOnlyIfAdmitted bool
	armed                   bool
	completed               chan<- struct{}
}

func newGroupOfferTeardown(host DirectCallHost, registration *registeredCall) *groupOfferTeardown {
	teardown := &groupOfferTeardown{
		host:        host,
		registry:    registration.registry,
		callID:      registration.callID,
		callCreator: registration.callCreator,
		generation:  registration.generation,
		armed:       true,
	}
	registration.disarm()
	return teardown
}

func newCallLinkTeardown(host DirectCallHost, registration *registeredCall) *groupOfferTeardown {
	teardown := newGroupOfferTeardown(host, registration)
	teardown.terminateOnlyIfAdmitted = true
	return teardown
}

func (t *groupOfferTeardown) disarm() {
	t.armed = false
}

func (t *groupOfferTeardown) drop() {
	if !t.armed {
		return
	}
	t.armed = false
	host := t.host
	registry := t.registry
	callID := t.callID
	callCreator := t.callCreator
	generation := t.generation
	terminateOnlyIfAdmitted := t.terminateOnlyIfAdmitted
	completed := t.completed
	go func() {
		defer func() {
			if completed != nil {
				select {
				case completed <- struct{}{}:
				default:
				}
			}
		}()
		ctx := context.Background()
		unlock, err := LockAnswerTransition(ctx, host, callID)
		if err != nil {
			return
		}
		defer unlock()
		phase, ok := registry.RemoveIfCurrentWithPhase(callID, generation)
		if !ok {
			return
		}
		if terminateOnlyIfAdmitted && phase == signaling.CallPhaseWaitingRoom {
			return
		}
		SendAnswerTerminate(ctx, host, callID, callServiceJID(callID), callCreator)
	}()
}

type groupRekeyTeardown struct {
	host        DirectCallHost
	callID      string
	callCreator types.JID
	generation  uint64
	hasGen      bool
	armed       atomic.Bool
}

func newGroupRekeyTeardown(host DirectCallHost, update *signaling.GroupCallUpdate, generation uint64, hasGeneration bool) *groupRekeyTeardown {
	t := &groupRekeyTeardown{
		host:        host,
		callID:      update.CallID,
		callCreator: update.CallCreator,
		generation:  generation,
		hasGen:      hasGeneration,
	}
	t.armed.Store(true)
	return t
}

func (t *groupRekeyTeardown) disarm() {
	t.armed.Store(false)
}

func claimGroupRekeyGeneration(host DirectCallHost, callID string, generation uint64, hasGeneration bool) bool {
	if !hasGeneration {
		return true
	}
	pending, ok := host.CallState().TakePendingOutgoingIfCurrent(callID, generation)
	removed := HostRegistry(host).RemoveIfCurrent(callID, generation)
	if ok {
		pending.NotifyEnded()
	}
	return removed
}

func (t *groupRekeyTeardown) drop() {
	if !t.armed.Swap(false) {
		return
	}
	host := t.host
	callID := t.callID
	callCreator := t.callCreator
	generation := t.generation
	hasGen := t.hasGen
	lock := host.CallState().Transition(callID)
	if lock.TryLock() {
		if !claimGroupRekeyGeneration(host, callID, generation, hasGen) {
			lock.Unlock()
			return
		}
		go func() {
			defer lock.Unlock()
			SendAnswerTerminate(context.Background(), host, callID, callServiceJID(callID), callCreator)
		}()
		return
	}
	go func() {
		if !lock.Lock(nil) {
			return
		}
		defer lock.Unlock()
		if !claimGroupRekeyGeneration(host, callID, generation, hasGen) {
			return
		}
		SendAnswerTerminate(context.Background(), host, callID, callServiceJID(callID), callCreator)
	}()
}

func sendAnswerNode(ctx context.Context, host DirectCallHost, registration *registeredCall, teardown *answerTeardown, node waBinary.Node) error {
	if err := registration.ensureCurrent(); err != nil {
		return err
	}
	_, accepted := node.GetOptionalChildByTag(signaling.ActionAccept.String())
	teardown.arm()
	if err := host.SendNode(ctx, node); err != nil {
		teardown.terminate(ctx)
		return asCallError(err)
	}
	if err := registration.ensureCurrent(); err != nil {
		return err
	}
	if accepted && !registration.registry.IsGroupCallIfCurrent(registration.callID, registration.generation) {
		registration.registry.TransitionIfCurrent(registration.callID, registration.generation, signaling.CallPhaseConnecting)
	}
	return nil
}

func sendPreacceptThenPrepare[T any](ctx context.Context, host DirectCallHost, registration *registeredCall, teardown *answerTeardown, preaccept *waBinary.Node, prepare func() (T, error)) (T, error) {
	var zero T
	if preaccept != nil {
		if err := sendAnswerNode(ctx, host, registration, teardown, *preaccept); err != nil {
			return zero, err
		}
	}
	prepared, err := prepare()
	if err != nil {
		teardown.terminate(ctx)
		return zero, err
	}
	return prepared, nil
}

func waitForGroupRelay(ctx context.Context, registry *engine.CallRegistry, callID string, generation uint64) (*signaling.GroupCallUpdate, error) {
	for {
		listener, ok := registry.ListenGroupUpdate(callID, generation)
		if !ok {
			return nil, ErrCallEndedDuringSetup
		}
		if state := registry.GroupStateIfCurrent(callID, generation); state != nil {
			if snapshot := state.Snapshot(); snapshot != nil && snapshot.Relay != nil {
				return cloneGroupUpdate(snapshot), nil
			}
		}
		select {
		case <-listener:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func waitForGroupRelayWithTimeout(ctx context.Context, registry *engine.CallRegistry, callID string, generation uint64) (*signaling.GroupCallUpdate, error) {
	waitCtx, cancel := context.WithTimeout(ctx, OfferAckRelayTimeout)
	defer cancel()
	update, err := waitForGroupRelay(waitCtx, registry, callID, generation)
	if err != nil && ctx.Err() == nil && waitCtx.Err() != nil {
		return nil, ErrResponseTimeout
	}
	return update, err
}

func groupSnapshotIfCurrent(registry *engine.CallRegistry, callID string, generation uint64) *signaling.GroupCallUpdate {
	state := registry.GroupStateIfCurrent(callID, generation)
	if state == nil {
		return nil
	}
	snapshot := state.Snapshot()
	if snapshot == nil {
		return nil
	}
	return cloneGroupUpdate(snapshot)
}

func toOpenOrientations(entries []engine.PeerVideoOrientationEntry) []engine.PeerVideoOrientation {
	out := make([]engine.PeerVideoOrientation, 0, len(entries))
	for _, entry := range entries {
		out = append(out, engine.PeerVideoOrientation{Participant: entry.Participant, Orientation: entry.Orientation})
	}
	return out
}

func raceOpen(ctx context.Context, backend engine.VoipMediaBackend, spec engine.MediaSessionSpec, octx engine.MediaOpenContext, ended *endedFlag) (error, bool, error) {
	openCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- backend.Open(openCtx, spec, octx)
	}()
	select {
	case err := <-result:
		return err, false, nil
	case <-ended.done():
		cancel()
		return nil, true, nil
	case <-ctx.Done():
		cancel()
		return nil, false, ctx.Err()
	}
}

func (c *Client) openRegisteredMedia(ctx context.Context, registration *registeredCall, spec engine.MediaSessionSpec, audio *audioEndpoints, video *videoEndpoints, groupEpoch *engine.GroupEpochInit, initialCodec *media.AudioCodec) (*CallHandle, error) {
	handle, err := openRegisteredMediaHost(ctx, c.host, registration, spec, audio, video, groupEpoch, initialCodec)
	if err != nil {
		return nil, err
	}
	handle.client = c
	return handle, nil
}

func openRegisteredMediaHost(ctx context.Context, host DirectCallHost, registration *registeredCall, spec engine.MediaSessionSpec, audio *audioEndpoints, video *videoEndpoints, groupEpoch *engine.GroupEpochInit, initialCodec *media.AudioCodec) (*CallHandle, error) {
	if err := registration.ensureCurrent(); err != nil {
		return nil, err
	}
	registry := registration.registry
	muted := new(atomic.Bool)
	session := registry.MediaSession(registration.callID, registration.generation)
	if session == nil {
		return nil, ErrCallEndedDuringSetup
	}
	events := session.Subscribe()
	shared := newVideoShared()
	receivers := shared.takeReceivers()
	videoOut := engine.NewBoundedMailbox[h264.VideoFrame](VideoOutChannelCap)
	shared.spawnOutputDrain(videoOut, registration.generation, registration.ended)
	if video != nil {
		shared.attachEndpoints(video.source, video.sink, registration.ended)
		shared.sendControl(engine.SimpleVideoControl(engine.VideoControlEnable))
	}
	spec.Audio = audio.config()
	spec.EnableVideo = video != nil
	orientations, _ := registry.PeerVideoOrientations(registration.callID, registration.generation)
	octx := engine.MediaOpenContext{
		Audio:            audio.ports(),
		OnMediaConnected: registry.DirectMediaConnectedHook(spec.Key),
		VideoChannels: engine.MediaVideoChannels{
			Control:       receivers.control,
			ControlSender: shared.ctlTx,
			VideoIn:       receivers.videoIn,
			TimedVideoIn:  receivers.timedVideoIn,
			VideoOut:      videoOut,
		},
		PeerVideoOrientations: toOpenOrientations(orientations),
		Muted:                 muted,
		GroupEpoch:            groupEpoch,
		InitialCodec:          initialCodec,
	}
	if video != nil {
		octx.VideoTeardown = videoTeardownHook(shared)
	}
	result, endedFirst, err := raceOpen(ctx, registry.Backend(), spec, octx, registration.ended)
	if err != nil {
		return nil, err
	}
	if endedFirst {
		registry.RemoveIfCurrent(registration.callID, registration.generation)
		registration.ended.notify()
		return nil, ConnectError(errCallEndedDuringConnect)
	}
	if result != nil {
		registry.SetCloseReason(registration.callID, registration.generation, engine.SetupFailedClose(result.Error()))
		return nil, mapSetupError(result)
	}
	if !registry.IsCurrent(registration.callID, registration.generation) {
		session.Close(engine.LocalClose())
		return nil, ErrCallEndedDuringSetup
	}
	return &CallHandle{
		host:        host,
		callID:      registration.callID,
		generation:  registration.generation,
		peerJID:     registration.peerJID,
		callCreator: registration.callCreator,
		registry:    registry,
		state:       host.CallState(),
		muted:       muted,
		video:       shared,
		events:      events,
		ended:       registration.ended,
		media:       session,
	}, nil
}
