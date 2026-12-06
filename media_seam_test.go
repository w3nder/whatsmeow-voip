package voip

import (
	"context"
	"sync"
	"testing"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type stubSeamSession struct {
	mu       sync.Mutex
	events   *engine.Mailbox[engine.MediaEvent]
	taken    bool
	closures []string
}

func newStubSeamSession() *stubSeamSession {
	return &stubSeamSession{events: engine.NewBoundedMailbox[engine.MediaEvent](8)}
}

func (s *stubSeamSession) Submit(engine.MediaCommand) bool         { return true }
func (s *stubSeamSession) SubmitLossless(engine.MediaCommand) bool { return true }
func (s *stubSeamSession) DeliverGroupUpdate(*signaling.GroupCallUpdate) bool {
	return true
}
func (s *stubSeamSession) DeliverGroupEpoch(uint32, engine.MediaGroupEpoch, *signaling.GroupCallUpdate) bool {
	return true
}
func (s *stubSeamSession) GroupUpdateFits(*signaling.GroupCallUpdate, bool) bool { return true }
func (s *stubSeamSession) PendingGroupEpoch() (uint32, bool)                     { return 0, false }
func (s *stubSeamSession) RetainedBytes() int                                    { return 0 }
func (s *stubSeamSession) Publish(event engine.MediaEvent) bool {
	return s.events.TrySend(event) == nil
}
func (s *stubSeamSession) Stats() engine.MediaStats { return engine.MediaStats{} }
func (s *stubSeamSession) Subscribe() *engine.Mailbox[engine.MediaEvent] {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.taken {
		closed := engine.NewBoundedMailbox[engine.MediaEvent](1)
		closed.Close()
		return closed
	}
	s.taken = true
	return s.events
}
func (s *stubSeamSession) Close(reason engine.MediaCloseReason) {
	s.mu.Lock()
	s.closures = append(s.closures, reason.String())
	s.mu.Unlock()
}

type stubSeamBackend struct {
	mu       sync.Mutex
	sessions map[engine.MediaSessionKey]*stubSeamSession
}

func (b *stubSeamBackend) Reserve(key engine.MediaSessionKey, _ signaling.CallDirection) engine.VoipMediaSession {
	session := newStubSeamSession()
	b.mu.Lock()
	b.sessions[key] = session
	b.mu.Unlock()
	return session
}

func (b *stubSeamBackend) Open(_ context.Context, spec engine.MediaSessionSpec, _ engine.MediaOpenContext) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.sessions[spec.Key]; ok {
		return nil
	}
	return engine.NewMediaSetupError(engine.MediaSetupNoBackend, "")
}

func TestForeignBackendDrivesTheFullLifecycle(t *testing.T) {
	backend := &stubSeamBackend{sessions: make(map[engine.MediaSessionKey]*stubSeamSession)}
	key := engine.MediaSessionKey{CallID: "seam-guard", Generation: 1}
	session := backend.Reserve(key, signaling.CallDirectionOutgoing)
	if !session.Submit(engine.RequireVideoKeyframeCommand{}) {
		t.Fatal("submit")
	}
	if session.Stats() != (engine.MediaStats{}) {
		t.Fatal("stats")
	}
	stream := session.Subscribe()
	if !session.Publish(engine.RelayAllocatedEvent{}) {
		t.Fatal("publish")
	}
	if event, err := stream.TryRecv(); err != nil {
		t.Fatal(err)
	} else if _, ok := event.(engine.RelayAllocatedEvent); !ok {
		t.Fatalf("event = %#v", event)
	}
	spec := engine.MediaSessionSpec{
		Key:          key,
		Direction:    signaling.CallDirectionOutgoing,
		SelfLID:      "1@lid",
		PeerLID:      "2@lid",
		CallKey:      make([]byte, 32),
		SSRC:         1,
		Audio:        engine.MediaAudioSpec{Format: media.AudioFormatOpus16kHz60ms, IO: media.AudioIOPCM},
		RelayIP:      "127.0.0.1",
		RelayPort:    3478,
		WarpMITagLen: 10,
		EnableMedia:  true,
	}
	if err := backend.Open(context.Background(), spec, engine.MediaOpenContext{}); err != nil {
		t.Fatal(err)
	}
	session.Close(engine.LocalClose())
	if closures := backend.sessions[key].closures; len(closures) != 1 || closures[0] != "Local" {
		t.Fatalf("closures = %v", closures)
	}
}

func TestAForeignBackendCarriesARegisteredCallThroughTheFacade(t *testing.T) {
	host := newFacadeHost()
	backend := &stubSeamBackend{sessions: make(map[engine.MediaSessionKey]*stubSeamSession)}
	host.state = NewDirectCallState(engine.NewCallRegistryWithBackend(backend))
	client := NewClient(host, ClientOptions{})
	handle, err := client.CallDirect(context.Background(), facadePeerLID(), facadeTestOptions())
	if err != nil {
		t.Fatal(err)
	}
	if backend.sessions[engine.MediaSessionKey{CallID: handle.CallID(), Generation: handle.Generation()}] == nil {
		t.Fatal("registration must reserve through the installed backend")
	}
	handle.HangupLocal()
}
