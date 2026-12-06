package voip

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type gatedRelayFactory struct {
	gate    chan struct{}
	factory *mockRelayFactory
}

func newGatedRelayFactory() *gatedRelayFactory {
	return &gatedRelayFactory{gate: make(chan struct{}), factory: newMockRelayFactory()}
}

func (f *gatedRelayFactory) Connect(ctx context.Context) (relay.Transport, <-chan relay.TransportEvent, error) {
	select {
	case <-f.gate:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	return f.factory.Connect(ctx)
}

type openedCall struct {
	handle *CallHandle
	err    error
}

func openViaBackend(client *Client, session *signaling.CallSession, factory relay.TransportFactory) (*CallHandle, error) {
	client.SetRelayTransportProvider(fixedRelayProvider{factory: factory})
	registration, err := newRegisteredCall(context.Background(), client.host, session, false)
	if err != nil {
		return nil, err
	}
	defer registration.drop()
	key := engine.MediaSessionKey{CallID: registration.callID, Generation: registration.generation}
	callKey := make([]byte, 32)
	for i := range callKey {
		callKey[i] = byte(i)
	}
	spec, err := engine.MediaSessionSpecFromRelay(signaling.CallDirectionIncoming, key, "111111111111111:0@lid", "222222222222222:0@lid", callKey, sampleRelay())
	if err != nil {
		return nil, err
	}
	audio, err := CallOptions{EncodedSource: NewEncodedAudio(1, 1), EncodedSink: NewEncodedAudio(1, 1), EncodedFormat: media.AudioFormatOpus16kHz60ms}.endpoints()
	if err != nil {
		return nil, err
	}
	handle, err := client.openRegisteredMedia(context.Background(), registration, spec, audio.audio, nil, nil, nil)
	if err == nil {
		registration.disarm()
	}
	return handle, err
}

func openViaBackendAsync(client *Client, factory relay.TransportFactory) <-chan openedCall {
	out := make(chan openedCall, 1)
	go func() {
		handle, err := openViaBackend(client, mkFacadeSession(), factory)
		out <- openedCall{handle, err}
	}()
	return out
}

func pollFacadeGeneration(t *testing.T, client *Client) uint64 {
	t.Helper()
	for range 400 {
		if generation, ok := client.CallRegistry().GenerationOf(facadeCallID); ok {
			return generation
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the drive must register before the relay connect")
	return 0
}

func awaitOpened(t *testing.T, out <-chan openedCall) openedCall {
	t.Helper()
	select {
	case result := <-out:
		return result
	case <-time.After(2 * time.Second):
		t.Fatal("the drive must return once the dial is aborted")
		return openedCall{}
	}
}

func awaitStreamClosed(t *testing.T, stream *engine.Mailbox[engine.MediaEvent]) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for {
		if _, err := stream.Recv(ctx); err != nil {
			if ctx.Err() != nil {
				t.Fatal("the session stream must end")
			}
			return
		}
	}
}

func subscribeFacadeSession(t *testing.T, client *Client, generation uint64) *engine.Mailbox[engine.MediaEvent] {
	t.Helper()
	session := client.CallRegistry().MediaSession(facadeCallID, generation)
	if session == nil {
		t.Fatal("registered session")
	}
	return session.Subscribe()
}

func TestDisconnectDrainsDormantOutgoingAndResolvesWaitEnded(t *testing.T) {
	client, host := backendClient()
	handle := placeDormantOutgoing(t, client)
	DrainDirectPending(host)
	if host.state.PendingOutgoingLen() != 0 {
		t.Fatal("disconnect must drain dormant outgoing calls")
	}
	waitEndedWithin(t, handle)
}

func TestCleanupDuringConnectGapAbortsTheSpawnedTask(t *testing.T) {
	client, _ := backendClient()
	drive := openViaBackendAsync(client, newGatedRelayFactory())
	generation := pollFacadeGeneration(t, client)
	if client.CallRegistry().ActiveCount() != 1 {
		t.Fatal("the call must be registered before the relay connect")
	}
	stream := subscribeFacadeSession(t, client, generation)
	if removed := client.CallRegistry().AbortAll(); removed != 1 {
		t.Fatalf("cleanup removes it, removed %d", removed)
	}
	result := awaitOpened(t, drive)
	if !isConnectError(result.err) && !errors.Is(result.err, ErrCallEndedDuringSetup) {
		t.Fatalf("cleanup during the connect gap must fail the setup, got %v", result.err)
	}
	if client.CallRegistry().ActiveCount() != 0 {
		t.Fatal("the drive must not resurrect a stale entry after cleanup")
	}
	awaitStreamClosed(t, stream)
}

func TestCleanupBeforeConnectSelfCleansViaPreconnectRecheck(t *testing.T) {
	client, host := backendClient()
	host.connected.Store(false)
	_, err := openViaBackend(client, mkFacadeSession(), newGatedRelayFactory())
	if !isConnectError(err) {
		t.Fatalf("the pre-connect re-check must surface a Connect error, got %v", err)
	}
	if client.CallRegistry().ActiveCount() != 0 {
		t.Fatal("the pre-connect re-check must reap the just-registered entry")
	}
}

func TestHangupDuringConnectWindowResolvesWaitEndedAndAbortsDial(t *testing.T) {
	client, _ := backendClient()
	drive := openViaBackendAsync(client, newGatedRelayFactory())
	generation := pollFacadeGeneration(t, client)
	handle := clientRegistryHandle(client, generation)
	time.Sleep(30 * time.Millisecond)
	handle.HangupLocal()
	waitEndedWithin(t, handle)
	if result := awaitOpened(t, drive); !isConnectError(result.err) {
		t.Fatalf("an aborted dial surfaces a Connect error, got %v", result.err)
	}
	if client.CallRegistry().ActiveCount() != 0 {
		t.Fatal("hangup must leave no stale registry entry")
	}
}

func TestDisconnectDuringConnectWindowResolvesWaitEndedAndAbortsDial(t *testing.T) {
	client, _ := backendClient()
	drive := openViaBackendAsync(client, newGatedRelayFactory())
	generation := pollFacadeGeneration(t, client)
	stream := subscribeFacadeSession(t, client, generation)
	time.Sleep(30 * time.Millisecond)
	client.CallRegistry().AbortAll()
	if result := awaitOpened(t, drive); !isConnectError(result.err) {
		t.Fatalf("an aborted dial surfaces a Connect error, got %v", result.err)
	}
	awaitStreamClosed(t, stream)
}

func TestPeerTerminateDuringConnectWindowResolvesWaitEndedAndAbortsDial(t *testing.T) {
	client, _ := backendClient()
	drive := openViaBackendAsync(client, newGatedRelayFactory())
	generation := pollFacadeGeneration(t, client)
	stream := subscribeFacadeSession(t, client, generation)
	time.Sleep(30 * time.Millisecond)
	client.TerminateCall(facadeCallID)
	if result := awaitOpened(t, drive); !isConnectError(result.err) {
		t.Fatalf("an aborted dial surfaces a Connect error, got %v", result.err)
	}
	if client.CallRegistry().ActiveCount() != 0 {
		t.Fatal("the terminate leaves no entry")
	}
	awaitStreamClosed(t, stream)
}

func TestConnectFailureReapsRegistryAndResolvesWaitEnded(t *testing.T) {
	client, _ := backendClient()
	_, err := openViaBackend(client, mkFacadeSession(), refusingRelayFactory{reason: "relay handshake timeout"})
	if !isConnectError(err) {
		t.Fatalf("a connect failure must surface as a Connect error, got %v", err)
	}
	if client.CallRegistry().ActiveCount() != 0 {
		t.Fatal("a connect failure must not leak the registry entry")
	}
}

func TestAnsweredCallConnectFailureTerminatesThePeer(t *testing.T) {
	client, host := backendClient()
	client.SetRelayTransportProvider(fixedRelayProvider{factory: refusingRelayFactory{reason: "relay handshake timeout"}})
	registration, err := newRegisteredCall(context.Background(), host, mkFacadeSession(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer registration.drop()
	teardown := newAnswerTeardown(host, registration)
	teardown.arm()
	spec := facadeSpec(t, engine.MediaSessionKey{CallID: registration.callID, Generation: registration.generation})
	handle, err := client.openRegisteredMedia(context.Background(), registration, spec, encodedAudioEndpoints(t, media.AudioFormatOpus16kHz60ms), nil, nil, nil)
	if err == nil {
		teardown.disarm()
		registration.disarm()
		handle.HangupLocal()
		t.Fatal("a refusing relay must fail the answer")
	}
	teardown.terminate(context.Background())
	if !isConnectError(err) {
		t.Fatalf("err = %v", err)
	}
	if host.sendAttempts() != 1 {
		t.Fatalf("a post-accept relay failure must send one terminate stanza, sent %d", host.sendAttempts())
	}
	if client.CallRegistry().ActiveCount() != 0 {
		t.Fatal("the failed answer must not leak its registered generation")
	}
}
