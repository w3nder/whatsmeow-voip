package voip

import (
	"context"
	"crypto/rand"
	"fmt"
	"sync"
	"time"
	"weak"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/transport"
)

const (
	MicChannelCapacity = 3
	RelayDialCeiling   = 20 * time.Second
)

type randTxIDs struct{}

func (randTxIDs) NextTxID() [12]byte {
	var id [12]byte
	_, _ = rand.Read(id[:])
	return id
}

func buildEngine(spec engine.MediaSessionSpec, txIDs engine.TxIDSource) (*engine.CallEngine, error) {
	parts, err := engine.IntoEngineParts(spec)
	if err != nil {
		return nil, err
	}
	callEngine, err := engine.NewCallEngine(parts.Config, txIDs)
	if err != nil {
		return nil, engine.NewMediaSetupError(engine.MediaSetupBackend, err.Error())
	}
	callEngine = withPlatformAudioCodec(callEngine)
	if parts.Group == nil {
		return callEngine, nil
	}
	config := engine.GroupEngineConfig{
		CallCreator:   parts.Group.CallCreator,
		SelfJID:       parts.Group.SelfJID,
		InitialUpdate: parts.Group.InitialUpdate,
	}
	if peer := parts.Group.DirectPeer; peer != nil {
		config.DirectPeer = &engine.DirectPeer{UserJID: peer.UserJID, DeviceJID: peer.DeviceJID, CallKey: peer.CallKey}
	}
	if err := callEngine.ConfigureGroup(config); err != nil {
		return nil, engine.NewMediaSetupError(engine.MediaSetupBackend, err.Error())
	}
	return callEngine, nil
}

type MediaBackend struct {
	client   *Client
	mu       sync.Mutex
	sessions map[engine.MediaSessionKey]weak.Pointer[engine.ResidentMediaSession]
}

func NewMediaBackend(client *Client) *MediaBackend {
	return &MediaBackend{client: client, sessions: make(map[engine.MediaSessionKey]weak.Pointer[engine.ResidentMediaSession])}
}

func (b *MediaBackend) pruneLocked() {
	for key, ptr := range b.sessions {
		if ptr.Value() == nil {
			delete(b.sessions, key)
		}
	}
}

func (b *MediaBackend) residentSession(key engine.MediaSessionKey) *engine.ResidentMediaSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked()
	ptr, ok := b.sessions[key]
	if !ok {
		return nil
	}
	return ptr.Value()
}

func (b *MediaBackend) Reserve(key engine.MediaSessionKey, _ signaling.CallDirection) engine.VoipMediaSession {
	session := engine.NewResidentMediaSession()
	b.mu.Lock()
	b.pruneLocked()
	b.sessions[key] = weak.Make(session)
	b.mu.Unlock()
	return session
}

func (b *MediaBackend) Open(ctx context.Context, spec engine.MediaSessionSpec, octx engine.MediaOpenContext) error {
	client := b.client
	if client == nil {
		return engine.NewMediaSetupError(engine.MediaSetupNoBackend, "")
	}
	if !client.host.IsConnected() {
		return engine.NewMediaSetupError(engine.MediaSetupConnect, errDisconnectedDuringSetup)
	}
	resident := b.residentSession(spec.Key)
	if resident == nil {
		return engine.NewMediaSetupError(engine.MediaSetupNoBackend, "")
	}
	key := spec.Key
	registry := client.CallRegistry()
	endpoint, ok := relay.NewEndpointParams(spec.RelayIP, spec.RelayPort, spec.AuthToken, spec.IntegrityKey)
	if !ok {
		return engine.NewMediaSetupError(engine.MediaSetupBadEndpoint, "")
	}
	callEngine, err := buildEngine(spec, randTxIDs{})
	if err != nil {
		return err
	}
	if octx.GroupEpoch != nil {
		if _, err := callEngine.ApplyGroupRawEpoch(octx.GroupEpoch.TransactionID, octx.GroupEpoch.Epoch.Bytes()); err != nil {
			return engine.NewMediaSetupError(engine.MediaSetupBackend, err.Error())
		}
	}
	if octx.InitialCodec != nil {
		if err := callEngine.SwitchAudioCodec(*octx.InitialCodec, engine.MediaCodecDecisionNegotiated); err != nil {
			return engine.NewMediaSetupError(engine.MediaSetupBackend, err.Error())
		}
	}
	var warpMITagLen *int
	if tag, ok := callEngine.MediaWarpMITagLen(); ok {
		warpMITagLen = &tag
	}
	factory, err := client.RelayTransportFactory(ctx, &endpoint)
	if err != nil {
		if callErr := asCallError(err); callErr != nil {
			switch callErr.Kind {
			case CallErrorConnect:
				return engine.NewMediaSetupError(engine.MediaSetupConnect, callErr.Detail)
			case CallErrorSetup:
				return engine.NewMediaSetupError(engine.MediaSetupBackend, callErr.Detail)
			}
		}
		return engine.NewMediaSetupError(engine.MediaSetupBackend, err.Error())
	}
	dialCtx, cancel := context.WithTimeout(ctx, client.dialCeiling)
	relayTransport, relayEvents, err := factory.Connect(dialCtx)
	timedOut := dialCtx.Err() != nil && ctx.Err() == nil
	cancel()
	if err != nil {
		if timedOut {
			return engine.NewMediaSetupError(engine.MediaSetupConnect, fmt.Sprintf("the relay transport did not connect within %s", client.dialCeiling))
		}
		return engine.NewMediaSetupError(engine.MediaSetupConnect, err.Error())
	}
	if err := ctx.Err(); err != nil {
		relayTransport.Disconnect(context.Background())
		return engine.NewMediaSetupError(engine.MediaSetupConnect, err.Error())
	}
	cell := resident.InstallFreshStatsCell()
	if octx.OnMediaConnected != nil {
		cell.OnMediaConnected(octx.OnMediaConnected)
	}
	resident.InstallVideoSender(octx.VideoChannels.ControlSender)
	adoptVideoState(registry, key, resident, octx.VideoTeardown, octx.PeerVideoOrientations)
	committed, established, _ := registry.GroupAttachReplay(key.CallID, key.Generation)
	groupCtl := resident.InstallGroupChannel(warpMITagLen, committed, established)
	if groupCtl == nil {
		relayTransport.Disconnect(context.Background())
		return engine.NewMediaSetupError(engine.MediaSetupBackend, "group relay WARP tag length changed during media attachment")
	}
	rekey := resident.TakeRekeyReceiver()
	events := resident.EventSender()
	driveCtx, driveCancel := context.WithCancel(context.Background())
	channels := buildChannels(driveCtx, octx, cell, groupCtl, rekey, events)
	go func() {
		reason := transport.RunCall(driveCtx, relayTransport, relayEvents, channels, callEngine)
		registry.SetCloseReason(key.CallID, key.Generation, reason)
		registry.RemoveIfCurrent(key.CallID, key.Generation)
	}()
	resident.InstallDriveTask(driveCancel)
	return nil
}

func adoptVideoState(registry *engine.CallRegistry, key engine.MediaSessionKey, session *engine.ResidentMediaSession, teardown engine.VideoTeardownHook, orientations []engine.PeerVideoOrientation) {
	for _, entry := range orientations {
		session.Submit(engine.SetVideoOrientationCommand{Participant: entry.Participant, Orientation: entry.Orientation})
	}
	if teardown != nil {
		registry.SetVideoTeardown(key.CallID, key.Generation, teardown)
	}
}

func buildChannels(ctx context.Context, octx engine.MediaOpenContext, mediaStats *stats.MediaStatsCell, groupCtl *engine.Mailbox[engine.GroupControl], rekey *engine.Mailbox[engine.PeerAnswer], events *engine.Mailbox[engine.MediaEvent]) engine.CallChannels {
	channels := engine.CallChannels{
		Events:       events,
		Rekey:        rekey,
		VideoIn:      octx.VideoChannels.VideoIn,
		TimedVideoIn: octx.VideoChannels.TimedVideoIn,
		VideoOut:     octx.VideoChannels.VideoOut,
		VideoCtl:     octx.VideoChannels.Control,
		GroupCtl:     groupCtl,
		MediaStats:   mediaStats,
	}
	if octx.Audio.IO == media.AudioIOEncoded {
		mic := engine.NewBoundedMailbox[[]int16](1)
		speaker := engine.NewBoundedMailbox[[]int16](1)
		channels.Mic = mic
		channels.Speaker = speaker
		channels.EncodedAudioIn = octx.Audio.EncodedSource.EncodedFrames()
		channels.EncodedAudioOut = octx.Audio.EncodedSink.EncodedSink()
		return channels
	}
	mic := engine.NewBoundedMailbox[[]int16](MicChannelCapacity)
	go func() {
		defer mic.Close()
		runMuteFeed(ctx, octx.Audio.Source.Frames(), mic, octx.Muted)
	}()
	channels.Mic = mic
	channels.Speaker = octx.Audio.Sink.Playout()
	channels.EncodedAudioIn = engine.NewBoundedMailbox[[]byte](1)
	channels.EncodedAudioOut = engine.NewBoundedMailbox[engine.EncodedAudioFrame](1)
	return channels
}
