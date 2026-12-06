package voip

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/transport"
)

func sampleRelay() *relay.Data {
	tag := uint32(4)
	ipv4 := "203.0.113.7"
	return &relay.Data{
		RelayKeyASCII: []byte("relay-key"),
		WarpMITagLen:  &tag,
		RelayTokens:   [][]byte{bytes.Repeat([]byte{0xAB}, 16)},
		Endpoints: []relay.Endpoint{{
			RelayID:     1,
			RelayName:   "gru1c02",
			TokenID:     0,
			AuthTokenID: 1,
			Addresses:   []relay.Address{{Protocol: 0, IPv4: &ipv4, Port: 3478}},
		}},
	}
}

func facadeSpec(t *testing.T, key engine.MediaSessionKey) engine.MediaSessionSpec {
	t.Helper()
	callKey := make([]byte, 32)
	for i := range callKey {
		callKey[i] = byte(i)
	}
	spec, err := engine.MediaSessionSpecFromRelay(signaling.CallDirectionIncoming, key, "111111111111111:0@lid", "222222222222222:0@lid", callKey, sampleRelay())
	if err != nil {
		t.Fatalf("sample spec: %v", err)
	}
	return spec
}

func encodedAudioEndpoints(t *testing.T, format media.AudioFormat) *audioEndpoints {
	t.Helper()
	audio := NewEncodedAudio(1, 1)
	endpoints, err := CallOptions{EncodedSource: audio, EncodedSink: audio, EncodedFormat: format}.endpoints()
	if err != nil {
		t.Fatal(err)
	}
	return endpoints.audio
}

type mockRelayTransport struct {
	relay.NoReconnect
	mu   sync.Mutex
	sent [][]byte
}

func (m *mockRelayTransport) Send(_ context.Context, data []byte) error {
	m.mu.Lock()
	m.sent = append(m.sent, append([]byte(nil), data...))
	m.mu.Unlock()
	return nil
}

func (m *mockRelayTransport) Disconnect(context.Context) {}

func (m *mockRelayTransport) sentCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sent)
}

type mockRelayFactory struct {
	transport *mockRelayTransport
	events    chan relay.TransportEvent
	connects  atomic.Int64
}

func newMockRelayFactory() *mockRelayFactory {
	return &mockRelayFactory{transport: &mockRelayTransport{}, events: make(chan relay.TransportEvent, 16)}
}

func (f *mockRelayFactory) Connect(context.Context) (relay.Transport, <-chan relay.TransportEvent, error) {
	if f.connects.Add(1) != 1 {
		return nil, nil, errors.New("connect once")
	}
	return f.transport, f.events, nil
}

type fixedRelayProvider struct {
	factory relay.TransportFactory
}

func (p fixedRelayProvider) Factory(context.Context, *relay.EndpointParams) (relay.TransportFactory, error) {
	return p.factory, nil
}

type askedRelay struct {
	addr      netip.AddrPort
	ufrag     string
	icePasswd string
}

type recordingRelayProvider struct {
	mu    sync.Mutex
	asked []askedRelay
}

func (p *recordingRelayProvider) Factory(_ context.Context, params *relay.EndpointParams) (relay.TransportFactory, error) {
	p.mu.Lock()
	p.asked = append(p.asked, askedRelay{params.Addr, params.ICEUfrag, params.ICEPwd})
	p.mu.Unlock()
	return newMockRelayFactory(), nil
}

func (p *recordingRelayProvider) askedRelays() []askedRelay {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]askedRelay(nil), p.asked...)
}

type neverAnsweringProvider struct{}

func (neverAnsweringProvider) Factory(ctx context.Context, _ *relay.EndpointParams) (relay.TransportFactory, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type gatedRelayProvider struct {
	release chan struct{}
}

func (p gatedRelayProvider) Factory(ctx context.Context, _ *relay.EndpointParams) (relay.TransportFactory, error) {
	select {
	case <-p.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return nil, relay.AdapterError(errors.New("released"))
}

type refusingRelayProvider struct{ reason string }

func (p refusingRelayProvider) Factory(context.Context, *relay.EndpointParams) (relay.TransportFactory, error) {
	return nil, relay.AdapterError(errors.New(p.reason))
}

type neverConnectingFactory struct{}

func (neverConnectingFactory) Connect(ctx context.Context) (relay.Transport, <-chan relay.TransportEvent, error) {
	<-ctx.Done()
	return nil, nil, ctx.Err()
}

type refusingRelayFactory struct{ reason string }

func (f refusingRelayFactory) Connect(context.Context) (relay.Transport, <-chan relay.TransportEvent, error) {
	return nil, nil, relay.AdapterError(errors.New(f.reason))
}

func backendClient() (*Client, *fakeHost) {
	host := newFakeHost()
	client := NewClient(host, ClientOptions{})
	client.CallRegistry().InstallBackend(NewMediaBackend(client))
	return client, host
}

func spawnCallViaBackend(t *testing.T, client *Client, session *signaling.CallSession, factory relay.TransportFactory) (*CallHandle, error) {
	t.Helper()
	client.SetRelayTransportProvider(fixedRelayProvider{factory: factory})
	registration, err := newRegisteredCall(context.Background(), client.host, session, false)
	if err != nil {
		t.Fatal(err)
	}
	defer registration.drop()
	spec := facadeSpec(t, engine.MediaSessionKey{CallID: registration.callID, Generation: registration.generation})
	handle, err := client.openRegisteredMedia(context.Background(), registration, spec, encodedAudioEndpoints(t, media.AudioFormatOpus16kHz60ms), nil, nil, nil)
	if err == nil {
		registration.disarm()
	}
	return handle, err
}

const dormantOutgoingCallID = "00abcdef0123456789abcdef0123beef"

func dormantPeer() types.JID {
	return types.NewJID("333333333333333", types.HiddenUserServer)
}

func placeDormantOutgoing(t *testing.T, client *Client) *CallHandle {
	t.Helper()
	host, _ := client.host.(*fakeHost)
	host.tokenless.Store(true)
	own, _ := client.host.OwnLID()
	device := dormantPeer()
	keys := DirectCallKeys{
		DeviceKeys:  []signaling.OfferDeviceKey{{DeviceJID: device, EncType: "msg", Ciphertext: []byte{1, 2, 3}}},
		RingDevices: []types.JID{device},
	}
	handle, err := placeCallPrepared(context.Background(), client.host, dormantOutgoingCallID, dormantPeer(), own, own, encodedAudioEndpoints(t, media.AudioFormatOpus16kHz60ms), nil, randomCallKey(), keys, client.host.CallState().Epoch())
	if err != nil {
		t.Fatalf("place call: %v", err)
	}
	handle.client = client
	return handle
}

func testEndpoint() *relay.EndpointParams {
	return &relay.EndpointParams{Addr: netip.MustParseAddrPort("203.0.113.7:3478")}
}

func TestAnInstalledRelayTransportProviderIsWhatDials(t *testing.T) {
	client, _ := backendClient()
	provider := &recordingRelayProvider{}
	client.SetRelayTransportProvider(provider)
	addr := netip.MustParseAddrPort("203.0.113.7:3478")
	if _, err := client.RelayTransportFactory(context.Background(), &relay.EndpointParams{Addr: addr, ICEUfrag: "UFRAG", ICEPwd: "PWD"}); err != nil {
		t.Fatalf("the installed provider answers: %v", err)
	}
	asked := provider.askedRelays()
	if len(asked) != 1 || asked[0] != (askedRelay{addr, "UFRAG", "PWD"}) {
		t.Fatalf("the provider is asked about the relay the call named, with its ICE credentials: %+v", asked)
	}
}

func TestARelayEndpointCarriesTheCallICECredentials(t *testing.T) {
	spec := facadeSpec(t, engine.MediaSessionKey{CallID: "CID-ICE", Generation: 1})
	spec.RelayIP = "198.51.100.9"
	spec.RelayPort = 3480
	spec.RelayToken = []byte{0x11, 0x22, 0x33}
	spec.AuthToken = []byte{0xaa, 0xbb, 0xcc}
	spec.IntegrityKey = []byte("EBESExQVFhcYGRobHB0eHw==")
	endpoint, ok := relay.NewEndpointParams(spec.RelayIP, spec.RelayPort, spec.AuthToken, spec.IntegrityKey)
	if !ok {
		t.Fatal("endpoint")
	}
	if endpoint.Addr.String() != "198.51.100.9:3480" {
		t.Fatalf("addr = %s", endpoint.Addr)
	}
	if endpoint.ICEUfrag != relay.TokenToICEUfrag([]byte{0xaa, 0xbb, 0xcc}) {
		t.Fatal("ice-ufrag is the endpoint's auth token, base64")
	}
	if endpoint.ICEUfrag == relay.TokenToICEUfrag([]byte{0x11, 0x22, 0x33}) {
		t.Fatal("and never the relay token")
	}
	if endpoint.ICEPwd != "EBESExQVFhcYGRobHB0eHw==" {
		t.Fatal("ice-pwd is the relay key in the ASCII form it arrived in")
	}
}

func TestARelayEndpointDoesNotPrintItsPassword(t *testing.T) {
	endpoint := relay.EndpointParams{Addr: netip.MustParseAddrPort("203.0.113.7:3480"), ICEUfrag: "UFRAG", ICEPwd: "SECRET-RELAY-KEY"}
	for _, printed := range []string{fmt.Sprintf("%v", endpoint), fmt.Sprintf("%+v", endpoint), fmt.Sprintf("%#v", endpoint), endpoint.String()} {
		if strings.Contains(printed, "SECRET-RELAY-KEY") || !strings.Contains(printed, "UFRAG") {
			t.Fatalf("got: %s", printed)
		}
	}
}

func TestAFactoryThatNeverConnectsFailsTheCall(t *testing.T) {
	client, _ := backendClient()
	client.dialCeiling = 50 * time.Millisecond
	_, err := spawnCallViaBackend(t, client, mkFacadeSession(), neverConnectingFactory{})
	if err == nil {
		t.Fatal("a factory that never connects must not succeed")
	}
	if !strings.Contains(err.Error(), "did not connect within") {
		t.Fatalf("the ceiling has to say what it gave up on, got: %v", err)
	}
	if client.CallRegistry().ActiveCount() != 0 {
		t.Fatal("and the generation it registered must not be left behind")
	}
}

func attachDormant(client *Client) <-chan error {
	out := make(chan error, 1)
	go func() {
		_, err := attachOutgoingRelayHost(context.Background(), client.host, dormantOutgoingCallID, sampleRelay())
		out <- err
	}()
	return out
}

func awaitAttach(t *testing.T, out <-chan error) error {
	t.Helper()
	select {
	case err := <-out:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("the hangup must end the attach, not leave it on the provider")
		return nil
	}
}

func isConnectError(err error) bool {
	var callErr *CallError
	return errors.As(err, &callErr) && callErr.Kind == CallErrorConnect
}

func TestAHangupDuringRelaySetupStopsWaitingForTheProvider(t *testing.T) {
	client, _ := backendClient()
	handle := placeDormantOutgoing(t, client)
	client.SetRelayTransportProvider(gatedRelayProvider{release: make(chan struct{})})
	attaching := attachDormant(client)
	time.Sleep(10 * time.Millisecond)
	handle.HangupLocal()
	if err := awaitAttach(t, attaching); !isConnectError(err) {
		t.Fatalf("a call that ended during setup is a Connect error, got %v", err)
	}
}

func TestAHangupDuringRelaySetupIsNotASetupFailure(t *testing.T) {
	client, _ := backendClient()
	handle := placeDormantOutgoing(t, client)
	client.SetRelayTransportProvider(neverAnsweringProvider{})
	attaching := attachDormant(client)
	time.Sleep(10 * time.Millisecond)
	handle.HangupLocal()
	if err := awaitAttach(t, attaching); !isConnectError(err) {
		t.Fatalf("a call that ended during setup is still a Connect error, got %v", err)
	}
	events := handle.TakeEvents()
	if events == nil {
		t.Fatal("first acquisition")
	}
	for {
		event, err := events.TryRecv()
		if err != nil {
			break
		}
		if _, failed := event.(engine.MediaSetupFailedEvent); failed {
			t.Fatalf("a hangup published a setup failure: %#v", event)
		}
	}
}

func TestAFailedDialReachesADormantHandle(t *testing.T) {
	client, _ := backendClient()
	handle := placeDormantOutgoing(t, client)
	client.SetRelayTransportProvider(fixedRelayProvider{factory: refusingRelayFactory{reason: "ICE gathering produced no candidates"}})
	_, err := attachOutgoingRelayHost(context.Background(), client.host, dormantOutgoingCallID, sampleRelay())
	if !isConnectError(err) {
		t.Fatalf("a dial that refuses must fail the attach, got %v", err)
	}
	events := handle.TakeEvents()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	event, err := events.Recv(ctx)
	if err != nil {
		t.Fatalf("the dial's reason must reach the handle, not only its caller: %v", err)
	}
	failed, ok := event.(engine.MediaSetupFailedEvent)
	if !ok {
		t.Fatalf("expected MediaSetupFailed, got %#v", event)
	}
	if !strings.Contains(failed.Reason, "ICE gathering produced no candidates") {
		t.Fatalf("the dial's own reason has to survive to the caller, got: %s", failed.Reason)
	}
	if err := handle.WaitEnded(ctx); err != nil {
		t.Fatal("and the call must still end rather than hang")
	}
}

func TestAPeerTerminateCancelsARegisteredCallSProviderAwait(t *testing.T) {
	client, host := backendClient()
	incoming := answerOffer(false)
	registration := registerAnswer(t, host, incoming)
	defer registration.drop()
	client.SetRelayTransportProvider(neverAnsweringProvider{})
	spec := facadeSpec(t, engine.MediaSessionKey{CallID: answerSignalingCallID, Generation: registration.generation})
	type opened struct {
		handle *CallHandle
		err    error
	}
	out := make(chan opened, 1)
	go func() {
		handle, err := client.openRegisteredMedia(context.Background(), registration, spec, encodedAudioEndpoints(t, media.AudioFormatOpus16kHz60ms), nil, nil, nil)
		out <- opened{handle, err}
	}()
	time.Sleep(10 * time.Millisecond)
	client.TerminateCall(answerSignalingCallID)
	select {
	case result := <-out:
		if result.err == nil {
			t.Fatal("a provider that never answers must not resolve")
		}
		if !strings.Contains(result.err.Error(), "call ended") {
			t.Fatalf("the reason has to name the ending rather than the ceiling, got: %v", result.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the peer's terminate must end the await, not leave it on the provider")
	}
}

func TestAProviderThatNeverAnswersDoesNotParkTheCall(t *testing.T) {
	client, _ := backendClient()
	client.providerTimeout = 50 * time.Millisecond
	client.SetRelayTransportProvider(neverAnsweringProvider{})
	_, err := client.RelayTransportFactory(context.Background(), testEndpoint())
	if err == nil {
		t.Fatal("a provider that never answers must not resolve")
	}
	if !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("the timeout has to say what it gave up on, got: %v", err)
	}
}

func TestARefusingProviderFailsTheCallWithItsReason(t *testing.T) {
	client, _ := backendClient()
	client.SetRelayTransportProvider(refusingRelayProvider{reason: "this browser has no WebRTC"})
	_, err := client.RelayTransportFactory(context.Background(), testEndpoint())
	if err == nil {
		t.Fatal("a refusing provider must not fall through to the native dialer")
	}
	if !strings.Contains(err.Error(), "this browser has no WebRTC") {
		t.Fatalf("the provider's own reason has to survive to the caller, got: %v", err)
	}
}

type refusingDialer struct {
	mu     sync.Mutex
	dialed []netip.AddrPort
}

func (d *refusingDialer) Dial(_ context.Context, addr netip.AddrPort) (transport.Datagram, error) {
	d.mu.Lock()
	d.dialed = append(d.dialed, addr)
	d.mu.Unlock()
	return nil, relay.AdapterError(fmt.Errorf("refused %s", addr))
}

func (d *refusingDialer) dialedAddrs() []netip.AddrPort {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]netip.AddrPort(nil), d.dialed...)
}

func TestAnInstalledDatagramDialerCarriesTheNativeRelayDial(t *testing.T) {
	client, _ := backendClient()
	dialer := &refusingDialer{}
	client.SetRelayDatagramDialer(dialer)
	factory, err := client.RelayTransportFactory(context.Background(), testEndpoint())
	if err != nil {
		t.Fatalf("a native build always has a factory: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err = factory.Connect(ctx)
	if err == nil {
		t.Fatal("a refusing dialer must not yield a channel")
	}
	if ctx.Err() != nil {
		t.Fatal("a refused dial fails at once")
	}
	want := []netip.AddrPort{netip.MustParseAddrPort("203.0.113.7:3478"), netip.MustParseAddrPort("203.0.113.7:3480")}
	got := dialer.dialedAddrs()
	slices.SortFunc(got, func(a, b netip.AddrPort) int { return a.Compare(b) })
	if !slices.Equal(got, want) {
		t.Fatalf("both raced ports are dialled through the installed dialer: %v", got)
	}
	if !strings.Contains(err.Error(), "refused 203.0.113.7:3478") {
		t.Fatalf("got: %v", err)
	}
}

func TestAnInstalledProviderWinsOverTheDatagramDialer(t *testing.T) {
	client, _ := backendClient()
	dialer := &refusingDialer{}
	client.SetRelayDatagramDialer(dialer)
	provider := &recordingRelayProvider{}
	client.SetRelayTransportProvider(provider)
	factory, err := client.RelayTransportFactory(context.Background(), testEndpoint())
	if err != nil {
		t.Fatalf("the installed provider answers: %v", err)
	}
	if _, _, err := factory.Connect(context.Background()); err != nil {
		t.Fatalf("the provider's factory connects: %v", err)
	}
	if len(provider.askedRelays()) != 1 {
		t.Fatal("the provider was asked")
	}
	if len(dialer.dialedAddrs()) != 0 {
		t.Fatal("the dialer must not be consulted while a provider is installed")
	}
}

func waitEndedWithin(t *testing.T, handle *CallHandle) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := handle.WaitEnded(ctx); err != nil {
		t.Fatal("wait_ended must resolve after the relay disconnects")
	}
}

func TestSpawnCallRegistersDrivesAndTearsDown(t *testing.T) {
	client, _ := backendClient()
	factory := newMockRelayFactory()
	handle, err := spawnCallViaBackend(t, client, mkFacadeSession(), factory)
	if err != nil {
		t.Fatalf("spawn_call: %v", err)
	}
	if factory.connects.Load() != 1 {
		t.Fatal("factory connected once")
	}
	if handle.CallID() != facadeCallID {
		t.Fatalf("call id = %s", handle.CallID())
	}
	if client.CallRegistry().ActiveCount() != 1 {
		t.Fatal("the call is registered while live")
	}
	deadline := time.Now().Add(2 * time.Second)
	for factory.transport.sentCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("start must emit the STUN allocate")
		}
		time.Sleep(5 * time.Millisecond)
	}
	factory.events <- relay.DisconnectedEvent(relay.DisconnectReason{Kind: relay.DisconnectClosed})
	waitEndedWithin(t, handle)
	if client.CallRegistry().ActiveCount() != 0 {
		t.Fatal("a locally-ended call deregisters itself")
	}
}

func TestMediaTaskEndDropsRingDevices(t *testing.T) {
	client, _ := backendClient()
	factory := newMockRelayFactory()
	ring1, ring2 := facadeCaller(), facadeCaller()
	ring1.Device, ring2.Device = 1, 2
	handle, err := spawnCallViaBackend(t, client, mkOutgoingFacadeSession(ring1, ring2), factory)
	if err != nil {
		t.Fatalf("spawn_call: %v", err)
	}
	if snapshot, ok := client.CallRegistry().Snapshot(facadeCallID); !ok || len(snapshot.RingDevices) == 0 {
		t.Fatal("the rung devices are tracked while the call is live")
	}
	factory.events <- relay.DisconnectedEvent(relay.DisconnectReason{Kind: relay.DisconnectClosed})
	waitEndedWithin(t, handle)
	if _, _, ok := client.CallRegistry().TakeDismissTargets(facadeCallID); ok {
		t.Fatal("media-task completion must drop the rung device set with the registry entry")
	}
}

func TestHangupTearsDownTheCall(t *testing.T) {
	client, _ := backendClient()
	handle, err := spawnCallViaBackend(t, client, mkFacadeSession(), newMockRelayFactory())
	if err != nil {
		t.Fatalf("spawn_call: %v", err)
	}
	if client.CallRegistry().ActiveCount() != 1 {
		t.Fatal("the call is registered")
	}
	handle.HangupLocal()
	if client.CallRegistry().ActiveCount() != 0 {
		t.Fatal("hangup deregisters the call")
	}
}
