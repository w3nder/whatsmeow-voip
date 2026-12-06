package voip

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type stalledOpenBackend struct {
	inner   *engine.FakeMediaBackend
	entered chan struct{}
	release chan struct{}
}

func (b *stalledOpenBackend) Reserve(key engine.MediaSessionKey, direction signaling.CallDirection) engine.VoipMediaSession {
	return b.inner.Reserve(key, direction)
}

func (b *stalledOpenBackend) Open(ctx context.Context, spec engine.MediaSessionSpec, octx engine.MediaOpenContext) error {
	b.entered <- struct{}{}
	select {
	case <-b.release:
	case <-ctx.Done():
		return engine.NewMediaSetupError(engine.MediaSetupBackend, "open released")
	}
	return b.inner.Open(ctx, spec, octx)
}

func controlSession(id string) *signaling.CallSession {
	return signaling.NewOutgoingCallSession(id, lidJID("222222222222222", 0), lidJID("111111111111111", 0))
}

func fakeBackendHost() (*fakeHost, *engine.FakeMediaBackend) {
	backend := engine.NewFakeMediaBackend()
	host := newFakeHost()
	host.state = NewDirectCallState(engine.NewCallRegistryWithBackend(backend))
	return host, backend
}

func stalledBackendHost() (*fakeHost, *stalledOpenBackend) {
	stalled := &stalledOpenBackend{inner: engine.NewFakeMediaBackend(), entered: make(chan struct{}, 1), release: make(chan struct{}, 1)}
	host := newFakeHost()
	host.state = NewDirectCallState(engine.NewCallRegistryWithBackend(stalled))
	return host, stalled
}

func controlOpenSpec(key engine.MediaSessionKey) engine.MediaSessionSpec {
	return engine.MediaSessionSpec{
		Key:          key,
		Direction:    signaling.CallDirectionIncoming,
		SelfLID:      "111111111111111:0@lid",
		PeerLID:      "333333333333333:0@lid",
		CallKey:      make([]byte, 32),
		SSRC:         1,
		Audio:        engine.MediaAudioSpec{Format: media.AudioFormatMLOW16kHz60ms, IO: media.AudioIOPCM},
		RelayIP:      "127.0.0.1",
		RelayPort:    3478,
		WarpMITagLen: 4,
	}
}

func awaitEntered(t *testing.T, entered <-chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the backend parks inside open")
	}
}

func expectClosedLocal(t *testing.T, session *engine.FakeMediaSession) {
	t.Helper()
	if session == nil {
		t.Fatal("the session outlives the entry")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if closed := session.Record().Closed; closed != nil {
			if closed.Kind != engine.MediaCloseLocal {
				t.Fatalf("closed = %+v", *closed)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the mid-open session is closed, not leaked running")
		}
		time.Sleep(time.Millisecond)
	}
}

func isEndedDuringOpen(err error) bool {
	return errors.Is(err, ErrCallEndedDuringSetup) || isConnectError(err)
}

func TestAFakeBackendDrivesTheControlPlaneEndToEnd(t *testing.T) {
	host, backend := fakeBackendHost()
	registry := host.registry()
	if stats := registry.Backend().Reserve(engine.MediaSessionKey{CallID: "SEAM"}, signaling.CallDirectionOutgoing).Stats(); stats != (engine.MediaStats{}) {
		t.Fatal("the injected backend is the one the registry reserves from")
	}
	generation := registry.Insert(controlSession("SEAM-VERTICAL"))
	key := engine.MediaSessionKey{CallID: "SEAM-VERTICAL", Generation: generation}
	session := backend.Session(key)
	if session == nil {
		t.Fatal("the fake backend reserved a session")
	}
	events := session.Subscribe()
	if !registry.SendCallEvent("SEAM-VERTICAL", engine.RelayAllocatedEvent{}) {
		t.Fatal("publish")
	}
	if event, err := events.TryRecv(); err != nil || event != (engine.RelayAllocatedEvent{}) {
		t.Fatalf("event = %#v %v", event, err)
	}
	if !session.Submit(engine.RequireVideoKeyframeCommand{}) {
		t.Fatal("submit")
	}
	found := false
	for _, record := range session.Record().Commands {
		if _, ok := record.Command.(engine.RequireVideoKeyframeCommand); ok {
			found = true
		}
	}
	if !found {
		t.Fatal("a command the control plane submits reaches the session")
	}
	session.SetStats(engine.MediaStats{RTPReceived: 42})
	if held := registry.MediaSession("SEAM-VERTICAL", generation); held == nil || held.Stats().RTPReceived != 42 {
		t.Fatal("stats flow through the seam")
	}
	registry.SetCloseReason("SEAM-VERTICAL", generation, engine.LocalClose())
	if !registry.RemoveIfCurrent("SEAM-VERTICAL", generation) {
		t.Fatal("remove")
	}
	expectClosedLocal(t, session)
}

func TestStartingMediaWithoutABackendIsATypedRefusal(t *testing.T) {
	registry := engine.NewCallRegistry()
	generation := registry.Insert(controlSession("NO-BACKEND"))
	if registry.MediaSession("NO-BACKEND", generation) == nil {
		t.Fatal("the default registry still reserves a session")
	}
	spec := controlOpenSpec(engine.MediaSessionKey{CallID: "NO-BACKEND", Generation: generation})
	spec.Direction = signaling.CallDirectionOutgoing
	err := registry.Backend().Open(context.Background(), spec, engine.MediaOpenContext{})
	var setup *engine.MediaSetupError
	if !errors.As(err, &setup) || setup.Kind != engine.MediaSetupNoBackend {
		t.Fatalf("err = %v", err)
	}
}

func TestASupersededGenerationDoesNotCrossIntoTheLiveOne(t *testing.T) {
	host, backend := fakeBackendHost()
	registry := host.registry()
	old := registry.Insert(controlSession("ABA"))
	if backend.Session(engine.MediaSessionKey{CallID: "ABA", Generation: old}) == nil {
		t.Fatal("old reserved")
	}
	live := registry.Insert(controlSession("ABA"))
	if live == old {
		t.Fatal("a fresh generation")
	}
	liveMedia := backend.Session(engine.MediaSessionKey{CallID: "ABA", Generation: live})
	if liveMedia == nil {
		t.Fatal("live reserved")
	}
	registry.SetCloseReason("ABA", old, engine.SendFailedClose("stale"))
	if !registry.RemoveIfCurrent("ABA", live) {
		t.Fatal("remove live")
	}
	expectClosedLocal(t, liveMedia)
	if backend.Session(engine.MediaSessionKey{CallID: "ABA", Generation: old}) == nil {
		t.Fatal("the old session is not confused with the live one")
	}
}

func startStalledOpen(t *testing.T, callID string) (*Client, *fakeHost, *stalledOpenBackend, *registeredCall, <-chan openedCall) {
	t.Helper()
	host, stalled := stalledBackendHost()
	client := NewClient(host, ClientOptions{})
	peer := lidJID("333333333333333", 0)
	registration, err := newRegisteredCall(context.Background(), host, signaling.NewIncomingCallSession(callID, peer, peer), false)
	if err != nil {
		t.Fatal(err)
	}
	spec := controlOpenSpec(engine.MediaSessionKey{CallID: callID, Generation: registration.generation})
	audio := pcmAudioEndpoints(t)
	out := make(chan openedCall, 1)
	go func() {
		handle, err := client.openRegisteredMedia(context.Background(), registration, spec, audio, nil, nil, nil)
		out <- openedCall{handle, err}
	}()
	awaitEntered(t, stalled.entered)
	return client, host, stalled, registration, out
}

func TestTerminateDuringOpenEndsWithoutAHandle(t *testing.T) {
	client, _, stalled, registration, out := startStalledOpen(t, "RACE-CALL")
	key := engine.MediaSessionKey{CallID: "RACE-CALL", Generation: registration.generation}
	client.CallRegistry().RemoveIfCurrent("RACE-CALL", registration.generation)
	stalled.release <- struct{}{}
	result := awaitOpened(t, out)
	if result.handle != nil || !isEndedDuringOpen(result.err) {
		t.Fatalf("a call terminated mid-open ends in setup, got %v", result.err)
	}
	expectClosedLocal(t, stalled.inner.Session(key))
	if _, ok := client.CallRegistry().GenerationOf("RACE-CALL"); ok {
		t.Fatal("the terminated entry stays reaped")
	}
}

func TestReplacementDuringOpenRetiresOnlyTheStaleGeneration(t *testing.T) {
	client, host, stalled, registration, out := startStalledOpen(t, "RACE-CALL")
	key := engine.MediaSessionKey{CallID: "RACE-CALL", Generation: registration.generation}
	peer := lidJID("333333333333333", 0)
	replacement, err := newRegisteredCall(context.Background(), host, signaling.NewIncomingCallSession("RACE-CALL", peer, peer), false)
	if err != nil {
		t.Fatal(err)
	}
	if replacement.generation == registration.generation {
		t.Fatal("a fresh generation")
	}
	stalled.release <- struct{}{}
	result := awaitOpened(t, out)
	if result.handle != nil || !isEndedDuringOpen(result.err) {
		t.Fatalf("a superseded mid-open ends in setup, got %v", result.err)
	}
	expectClosedLocal(t, stalled.inner.Session(key))
	if current, ok := client.CallRegistry().GenerationOf("RACE-CALL"); !ok || current != replacement.generation {
		t.Fatal("the replacement generation stays current")
	}
}

func startStalledOutgoing(t *testing.T, callID string) (*fakeHost, *stalledOpenBackend, uint64, <-chan error) {
	t.Helper()
	host, stalled := stalledBackendHost()
	NewClient(host, ClientOptions{})
	peer := lidJID("333333333333333", 0)
	registry := host.registry()
	generation := registry.Insert(signaling.NewOutgoingCallSession(callID, peer, peer))
	session := registry.MediaSession(callID, generation)
	if session == nil {
		t.Fatal("insert reserves the session")
	}
	shared := newVideoShared()
	host.state.PutPendingOutgoing(callID, &pendingOutgoing{
		generation:    generation,
		selfLID:       "111111111111111:0@lid",
		peerLID:       "333333333333333:0@lid",
		callKey:       make([]byte, 32),
		audio:         pcmAudioEndpoints(t),
		videoShared:   shared,
		videoTeardown: videoTeardownHook(shared),
		muted:         new(atomic.Bool),
		ended:         newEndedFlag(),
		media:         session,
	})
	out := make(chan error, 1)
	go func() {
		_, err := attachOutgoingRelayHost(context.Background(), host, callID, sampleRelay())
		out <- err
	}()
	awaitEntered(t, stalled.entered)
	return host, stalled, generation, out
}

func awaitAttachResult(t *testing.T, out <-chan error) error {
	t.Helper()
	select {
	case err := <-out:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("attach task joins")
		return nil
	}
}

func TestOutgoingTerminateDuringOpenEndsInSetup(t *testing.T) {
	host, stalled, generation, out := startStalledOutgoing(t, "RACE-OUT")
	key := engine.MediaSessionKey{CallID: "RACE-OUT", Generation: generation}
	host.registry().RemoveIfCurrent("RACE-OUT", generation)
	stalled.release <- struct{}{}
	if err := awaitAttachResult(t, out); !errors.Is(err, ErrCallEndedDuringSetup) {
		t.Fatalf("an outgoing call terminated mid-open ends in setup, got %v", err)
	}
	expectClosedLocal(t, stalled.inner.Session(key))
	if _, ok := host.registry().GenerationOf("RACE-OUT"); ok {
		t.Fatal("the terminated entry stays reaped")
	}
}

func TestOutgoingReplacementDuringOpenRetiresOnlyTheStaleGeneration(t *testing.T) {
	host, stalled, generation, out := startStalledOutgoing(t, "RACE-OUT")
	key := engine.MediaSessionKey{CallID: "RACE-OUT", Generation: generation}
	peer := lidJID("333333333333333", 0)
	replacement, err := newRegisteredCall(context.Background(), host, signaling.NewIncomingCallSession("RACE-OUT", peer, peer), false)
	if err != nil {
		t.Fatal(err)
	}
	if replacement.generation == generation {
		t.Fatal("a fresh generation")
	}
	stalled.release <- struct{}{}
	if err := awaitAttachResult(t, out); !errors.Is(err, ErrCallEndedDuringSetup) {
		t.Fatalf("an outgoing call superseded mid-open ends in setup, got %v", err)
	}
	expectClosedLocal(t, stalled.inner.Session(key))
	if current, ok := host.registry().GenerationOf("RACE-OUT"); !ok || current != replacement.generation {
		t.Fatal("the replacement generation stays current")
	}
}
