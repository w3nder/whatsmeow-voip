package voip

import (
	"sync/atomic"
	"testing"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func clientRegistryHandle(client *Client, generation uint64) *CallHandle {
	return &CallHandle{
		client:      client,
		host:        client.host,
		callID:      facadeCallID,
		generation:  generation,
		peerJID:     facadeCaller(),
		callCreator: facadeCaller(),
		registry:    client.CallRegistry(),
		state:       client.host.CallState(),
		muted:       new(atomic.Bool),
		video:       newVideoShared(),
		events:      engine.NewUnboundedMailbox[engine.MediaEvent](),
		ended:       newEndedFlag(),
	}
}

func TestMediaReadinessIsRetainedWithoutConsumingEventsAndCannotCrossGenerations(t *testing.T) {
	client, host := backendClient()
	registry := client.CallRegistry()
	generation := registry.Insert(mkFacadeSession())
	handle := clientRegistryHandle(client, generation)
	cloned := handle
	media := registry.ResidentSession(facadeCallID, generation)
	if media == nil {
		t.Fatal("the resident backend reserved the session")
	}
	sender := media.EventSender()
	for sender.TrySend(engine.RelayAllocatedEvent{}) == nil {
	}
	queued := sender.Len()
	cell := media.InstallFreshStatsCell()
	cell.OnMediaConnected(registry.DirectMediaConnectedHook(engine.MediaSessionKey{CallID: facadeCallID, Generation: generation}))
	if handle.MediaConnected() {
		t.Fatal("not ready before the media connects")
	}
	cell.NotifyMediaConnected()
	if !handle.MediaConnected() || !cloned.MediaConnected() {
		t.Fatal("readiness is retained on every clone")
	}
	if phase, ok := handle.Phase(); !ok || phase != signaling.CallPhaseActive {
		t.Fatalf("phase = %v %v", phase, ok)
	}
	if sender.Len() != queued {
		t.Fatal("lifecycle never consumes the public queue")
	}
	if !registry.TransitionIfCurrent(facadeCallID, generation, signaling.CallPhaseEnded) {
		t.Fatal("transition to ended")
	}
	if handle.MediaConnected() {
		t.Fatal("a terminal generation is no longer ready before removal")
	}
	if registry.DirectMediaConnectedIfCurrent(facadeCallID, generation) {
		t.Fatal("the registry agrees")
	}
	if phase, _ := handle.Phase(); phase != signaling.CallPhaseEnded {
		t.Fatalf("phase = %v", phase)
	}
	replacementGeneration := registry.Insert(mkFacadeSession())
	replacement := clientRegistryHandle(client, replacementGeneration)
	cell.NotifyMediaConnected()
	if handle.MediaConnected() || replacement.MediaConnected() {
		t.Fatal("readiness cannot cross generations")
	}
	if phase, _ := replacement.Phase(); phase != signaling.CallPhaseRinging {
		t.Fatalf("replacement phase = %v", phase)
	}
	if host.sendAttempts() != 0 {
		t.Fatal("observation sends nothing")
	}
}

func TestMediaStatsSurviveTheEndOfTheCall(t *testing.T) {
	h := newDirectHost()
	registry := h.state.Registry()
	generation := registry.Insert(mkFacadeSession())
	handle := registryHandle(h, generation)
	handle.media = registry.MediaSession(facadeCallID, generation)
	session := h.backend.Session(engine.MediaSessionKey{CallID: facadeCallID, Generation: generation})
	if session == nil {
		t.Fatal("the fake backend reserved this call's session")
	}
	if handle.MediaStats() != (engine.MediaStats{}) {
		t.Fatal("a fresh call reports empty stats")
	}
	session.SetStats(engine.MediaStats{RTPReceived: 120, AudioFramesWithoutDecoder: 120})
	registry.RemoveIfCurrent(facadeCallID, generation)
	stats := handle.MediaStats()
	if stats.RTPReceived != 120 || stats.AudioFramesWithoutDecoder != 120 {
		t.Fatalf("the final counters must outlive the registry entry, got %+v", stats)
	}
}
