package voip

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func (b *MediaBackend) sessionCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.sessions)
}

func backendTestSpec() engine.MediaSessionSpec {
	return engine.MediaSessionSpec{
		Key:          engine.MediaSessionKey{CallID: "SEAM-1", Generation: 1},
		Direction:    signaling.CallDirectionIncoming,
		SelfLID:      "1:0@lid",
		PeerLID:      "2:0@lid",
		CallKey:      make([]byte, 32),
		SSRC:         7,
		Audio:        engine.MediaAudioSpec{Format: media.AudioFormatMLOW16kHz60ms, IO: media.AudioIOPCM},
		RelayToken:   []byte{1, 2, 3},
		AuthToken:    []byte{},
		RelayIP:      "127.0.0.1",
		RelayPort:    3478,
		IntegrityKey: []byte("key"),
		WarpMITagLen: 4,
	}
}

func backendGroupUpdate() signaling.GroupCallUpdate {
	jid := types.NewJID("1", types.HiddenUserServer)
	state := "connected"
	local := signaling.NewGroupCallParticipant(jid, []signaling.GroupCallDevice{signaling.NewGroupCallDevice(jid)})
	local.State = &state
	tx, pid, tag := uint32(1), uint32(1), uint32(4)
	ip := "203.0.113.7"
	port := uint16(3480)
	return signaling.GroupCallUpdate{
		CallID:         "SEAM-1",
		CallCreator:    jid,
		TransactionID:  1,
		Media:          "audio",
		ConnectedLimit: 32,
		Participants:   []signaling.GroupCallParticipant{local},
		Relay: &signaling.GroupCallRelay{
			TransactionID:   &tx,
			SelfPID:         &pid,
			UUID:            "relay",
			ParticipantUUID: "participant",
			WarpMITagLen:    &tag,
			Key:             []byte("relay-key"),
			Tokens:          [][]byte{{0x47}},
			AuthTokens:      [][]byte{{0x57}},
			Endpoints: []signaling.GroupCallRelayEndpoint{{
				RelayID:   1,
				RelayName: "relay-1",
				IPv4:      &ip,
				Port:      &port,
			}},
		},
	}
}

func TestReserveTakesTheGenerationalKey(t *testing.T) {
	backend := NewMediaBackend(nil)
	session := backend.Reserve(engine.MediaSessionKey{CallID: "SEAM-1", Generation: 2}, signaling.CallDirectionOutgoing)
	if session.Stats() != (engine.MediaStats{}) {
		t.Fatal("a fresh session has empty stats")
	}
	if backend.residentSession(engine.MediaSessionKey{CallID: "SEAM-1", Generation: 2}) == nil {
		t.Fatal("the reserved session must be resident")
	}
	runtime.KeepAlive(session)
}

func TestADroppedSessionLeavesNoEntryBehind(t *testing.T) {
	backend := NewMediaBackend(nil)
	key := engine.MediaSessionKey{CallID: "SEAM-WEAK", Generation: 1}
	func() {
		session := backend.Reserve(key, signaling.CallDirectionOutgoing)
		if backend.residentSession(key) == nil {
			t.Fatal("the reserved session must be resident")
		}
		runtime.KeepAlive(session)
	}()
	for range 10 {
		runtime.GC()
	}
	if backend.residentSession(key) != nil {
		t.Fatal("a dropped session must not stay resident")
	}
	if backend.sessionCount() != 0 {
		t.Fatalf("session count = %d", backend.sessionCount())
	}
}

func TestReservePrunesSessionsDroppedBeforeOpen(t *testing.T) {
	backend := NewMediaBackend(nil)
	first := engine.MediaSessionKey{CallID: "SEAM-DEAD", Generation: 1}
	func() {
		_ = backend.Reserve(first, signaling.CallDirectionOutgoing)
	}()
	for range 10 {
		runtime.GC()
	}
	second := engine.MediaSessionKey{CallID: "SEAM-LIVE", Generation: 1}
	live := backend.Reserve(second, signaling.CallDirectionOutgoing)
	if backend.sessionCount() != 1 {
		t.Fatalf("session count = %d", backend.sessionCount())
	}
	if backend.residentSession(first) != nil || backend.residentSession(second) == nil {
		t.Fatal("only the live session stays resident")
	}
	runtime.KeepAlive(live)
}

func TestOpenWithoutAClientIsNoBackend(t *testing.T) {
	backend := NewMediaBackend(nil)
	err := backend.Open(context.Background(), backendTestSpec(), engine.MediaOpenContext{})
	var setup *engine.MediaSetupError
	if !errors.As(err, &setup) || setup.Kind != engine.MediaSetupNoBackend {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenWhileDisconnectedIsAConnectError(t *testing.T) {
	host := newFacadeHost()
	host.connected.Store(false)
	backend := NewMediaBackend(NewClient(host, ClientOptions{}))
	err := backend.Open(context.Background(), backendTestSpec(), engine.MediaOpenContext{})
	var setup *engine.MediaSetupError
	if !errors.As(err, &setup) || setup.Kind != engine.MediaSetupConnect {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenAdoptsTheCallerHeldVideoState(t *testing.T) {
	registry := engine.NewCallRegistryWithBackend(engine.NoMediaBackend{})
	generation := registry.Insert(signaling.NewOutgoingCallSession("SEAM-VIDEO", types.NewJID("2", types.HiddenUserServer), types.NewJID("1", types.HiddenUserServer)))
	key := engine.MediaSessionKey{CallID: "SEAM-VIDEO", Generation: generation}
	session := engine.NewResidentMediaSession()
	videoRx := session.InstallVideoChannel()
	tornDown := new(atomic.Bool)
	peer := types.NewJID("2", types.HiddenUserServer)
	adoptVideoState(registry, key, session, func() { tornDown.Store(true) }, []engine.PeerVideoOrientation{
		{Orientation: 1},
		{Participant: &peer, Orientation: 3},
	})
	sawSelf, sawPeer := false, false
	for {
		control, err := videoRx.TryRecv()
		if err != nil {
			break
		}
		switch {
		case control.Kind == engine.VideoControlSetOrientation && control.Orientation == 1:
			sawSelf = true
		case control.Kind == engine.VideoControlSetParticipantOrientation && control.Participant == peer && control.Orientation == 3:
			sawPeer = true
		default:
			t.Fatalf("unexpected video control: %+v", control)
		}
	}
	if !sawSelf || !sawPeer {
		t.Fatalf("self=%v peer=%v", sawSelf, sawPeer)
	}
	if !registry.RunVideoTeardown("SEAM-VIDEO", generation) || !tornDown.Load() {
		t.Fatal("the adopted teardown must run")
	}
}

func TestTheEngineBuildsFromTheNeutralSpec(t *testing.T) {
	callEngine, err := buildEngine(backendTestSpec(), engine.NewSequentialTxIDs())
	if err != nil {
		t.Fatal(err)
	}
	if callEngine.CallID() != "SEAM-1" {
		t.Fatalf("call id %q", callEngine.CallID())
	}
}

func TestTheSpecCarriesTheGenerationalIdentity(t *testing.T) {
	spec := backendTestSpec()
	parts, err := engine.IntoEngineParts(spec)
	if err != nil {
		t.Fatal(err)
	}
	if parts.Key != spec.Key || parts.Config.CallID != "SEAM-1" {
		t.Fatalf("parts = %+v", parts.Key)
	}
}

func TestAGroupSpecRidesTheSessionSpecAndConfiguresTheEngine(t *testing.T) {
	for _, io := range []media.AudioIO{media.AudioIOEncoded, media.AudioIOPCM} {
		spec := backendTestSpec()
		spec.EnableMedia = true
		spec.Audio.IO = io
		jid := types.NewJID("1", types.HiddenUserServer)
		spec.Group = &engine.MediaGroupSpec{CallCreator: jid, SelfJID: jid, InitialUpdate: backendGroupUpdate()}
		callEngine, err := buildEngine(spec, engine.NewSequentialTxIDs())
		if err != nil {
			t.Fatalf("io %v: %v", io, err)
		}
		if !callEngine.IsGroup() {
			t.Fatal("a group spec builds a group engine")
		}
	}
}

func TestAShortCallKeyIsRefusedWithoutBuilding(t *testing.T) {
	spec := backendTestSpec()
	spec.CallKey = make([]byte, 8)
	_, err := buildEngine(spec, engine.NewSequentialTxIDs())
	var setup *engine.MediaSetupError
	if !errors.As(err, &setup) || setup.Kind != engine.MediaSetupBadCallKey {
		t.Fatalf("err = %v", err)
	}
}

func TestAZeroTimingFormatIsRefused(t *testing.T) {
	spec := backendTestSpec()
	spec.Audio.Format.SampleRate = 0
	_, err := buildEngine(spec, engine.NewSequentialTxIDs())
	var setup *engine.MediaSetupError
	if !errors.As(err, &setup) || setup.Kind != engine.MediaSetupBadAudioFormat {
		t.Fatalf("err = %v", err)
	}
}

func TestEncodedPortsBypassTheMuteFeed(t *testing.T) {
	encoded := NewEncodedAudio(2, 2)
	channels := buildChannels(context.Background(), engine.MediaOpenContext{Audio: engine.EncodedAudioPorts(encoded, encoded)}, nil, nil, nil, nil)
	if channels.EncodedAudioIn != encoded.EncodedFrames() || channels.EncodedAudioOut != encoded.EncodedSink() {
		t.Fatal("encoded ports must be wired straight through")
	}
}
