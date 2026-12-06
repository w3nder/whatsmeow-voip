package voip_test

import (
	"context"
	"errors"
	"testing"

	voip "github.com/w3nder/whatsmeow-voip"
	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func acquireEvents(call *voip.CallHandle) *voip.CallEvents {
	return call.TakeEvents()
}

func receiveEvent(ctx context.Context, events *voip.CallEvents) (engine.MediaEvent, error) {
	return events.Recv(ctx)
}

func streamEvent(ctx context.Context, events *voip.CallEvents) (engine.MediaEvent, bool) {
	for event := range events.All(ctx) {
		return event, true
	}
	return nil, false
}

func consumeEvents(ctx context.Context, events *voip.CallEvents) {
	for range events.All(ctx) {
	}
}

func installTransport(client *voip.Client, provider relay.TransportProvider) {
	client.SetRelayTransportProvider(provider)
}

type externalSession struct {
	engine.SessionDefaults
	events *engine.Mailbox[engine.MediaEvent]
}

func (s *externalSession) Submit(engine.MediaCommand) bool         { return true }
func (s *externalSession) SubmitLossless(engine.MediaCommand) bool { return true }
func (s *externalSession) DeliverGroupUpdate(update *signaling.GroupCallUpdate) bool {
	return engine.DefaultDeliverGroupUpdate(s, update)
}
func (s *externalSession) DeliverGroupEpoch(transactionID uint32, rawEpoch engine.MediaGroupEpoch, committed *signaling.GroupCallUpdate) bool {
	return engine.DefaultDeliverGroupEpoch(s, transactionID, rawEpoch, committed)
}
func (s *externalSession) GroupUpdateFits(*signaling.GroupCallUpdate, bool) bool { return true }
func (s *externalSession) Publish(event engine.MediaEvent) bool {
	return s.events.TrySend(event) == nil
}
func (s *externalSession) Stats() engine.MediaStats                      { return engine.MediaStats{} }
func (s *externalSession) Subscribe() *engine.Mailbox[engine.MediaEvent] { return s.events }
func (s *externalSession) Close(engine.MediaCloseReason)                 { s.events.Close() }

type externalBackend struct{}

func (externalBackend) Reserve(engine.MediaSessionKey, signaling.CallDirection) engine.VoipMediaSession {
	return &externalSession{events: engine.NewBoundedMailbox[engine.MediaEvent](8)}
}

func (externalBackend) Open(context.Context, engine.MediaSessionSpec, engine.MediaOpenContext) error {
	return nil
}

func TestExternalBackendAndReceiverImportsRemainPublic(t *testing.T) {
	_ = acquireEvents
	_ = receiveEvent
	_ = streamEvent
	_ = consumeEvents
	_ = installTransport
	var backend engine.VoipMediaBackend = externalBackend{}
	session := backend.Reserve(engine.MediaSessionKey{CallID: "CALL-EVENT-CONSUMER", Generation: 1}, signaling.CallDirectionOutgoing)
	receiver := session.Subscribe()
	if !session.Publish(engine.RelayAllocatedEvent{}) {
		t.Fatal("publish")
	}
	if event, err := receiver.TryRecv(); err != nil || event != (engine.RelayAllocatedEvent{}) {
		t.Fatalf("event = %#v %v", event, err)
	}
	session.Close(engine.LocalClose())
	if _, err := receiver.TryRecv(); !errors.Is(err, engine.ErrMailboxClosed) {
		t.Fatalf("closed = %v", err)
	}
}
