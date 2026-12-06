package voip

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

const facadeCallID = "CID-FACADE"

func facadeCaller() types.JID {
	return types.NewJID("111111111111111", types.HiddenUserServer)
}

func mkFacadeSession() *signaling.CallSession {
	return signaling.NewIncomingCallSession(facadeCallID, facadeCaller(), facadeCaller())
}

func mkOutgoingFacadeSession(ringDevices ...types.JID) *signaling.CallSession {
	session := signaling.NewOutgoingCallSession(facadeCallID, facadeCaller(), facadeCaller())
	session.RingDevices = ringDevices
	return session
}

func registryHandle(h *directHost, generation uint64) *CallHandle {
	return &CallHandle{
		host:        h,
		callID:      facadeCallID,
		generation:  generation,
		peerJID:     facadeCaller(),
		callCreator: facadeCaller(),
		registry:    h.state.Registry(),
		state:       h.state,
		muted:       new(atomic.Bool),
		video:       newVideoShared(),
		events:      engine.NewUnboundedMailbox[engine.MediaEvent](),
		ended:       newEndedFlag(),
	}
}

func applyFacadeGroupState(t *testing.T, h *directHost) {
	t.Helper()
	update := signaling.GroupCallUpdate{
		CallID:         facadeCallID,
		CallCreator:    facadeCaller(),
		TransactionID:  1,
		Media:          "audio",
		ConnectedLimit: 32,
		Joinable:       true,
		AVUpgradable:   true,
	}
	if got := h.state.Registry().ApplyGroupUpdate(update); got != signaling.GroupStateApplied {
		t.Fatalf("apply group update = %v", got)
	}
}

func onlySent(t *testing.T, h *directHost) waBinary.Node {
	t.Helper()
	sent := h.sentNodes()
	if len(sent) != 1 {
		t.Fatalf("sent %d stanzas", len(sent))
	}
	return sent[0]
}

func holdAnswerLane(t *testing.T, h *directHost) func() {
	t.Helper()
	unlock, err := LockAnswerTransition(context.Background(), h, facadeCallID)
	if err != nil {
		t.Fatal(err)
	}
	return unlock
}

func TestHandlePhaseTracksOwnedSignalingWithoutRequiringMedia(t *testing.T) {
	h := newDirectHost()
	registry := h.state.Registry()
	generation := registry.Insert(mkFacadeSession())
	handle := registryHandle(h, generation)
	if phase, ok := handle.Phase(); !ok || phase != signaling.CallPhaseRinging {
		t.Fatalf("phase %v %v", phase, ok)
	}
	if !registry.TransitionIfCurrent(facadeCallID, generation, signaling.CallPhaseConnecting) {
		t.Fatal("transition")
	}
	if phase, _ := handle.Phase(); phase != signaling.CallPhaseConnecting {
		t.Fatalf("phase %v", phase)
	}
	if handle.media != nil || len(h.sentNodes()) != 0 {
		t.Fatal("signaling does not imply media readiness and observation sends nothing")
	}
	registry.RemoveIfCurrent(facadeCallID, generation)
	if _, ok := handle.Phase(); ok {
		t.Fatal("a removed call has no phase")
	}
}

func TestHandlePhaseNeverObservesASameIDReplacement(t *testing.T) {
	h := newDirectHost()
	registry := h.state.Registry()
	old := registryHandle(h, registry.Insert(mkFacadeSession()))
	replacementGeneration := registry.Insert(mkFacadeSession())
	replacement := registryHandle(h, replacementGeneration)
	if old.generation == replacementGeneration {
		t.Fatal("generations must differ")
	}
	if _, ok := old.Phase(); ok {
		t.Fatal("the old handle must not observe the replacement")
	}
	if phase, _ := replacement.Phase(); phase != signaling.CallPhaseRinging {
		t.Fatalf("phase %v", phase)
	}
	registry.TransitionIfCurrent(facadeCallID, replacementGeneration, signaling.CallPhaseConnecting)
	if _, ok := old.Phase(); ok {
		t.Fatal("the old handle must not observe the replacement")
	}
	if phase, _ := replacement.Phase(); phase != signaling.CallPhaseConnecting {
		t.Fatalf("phase %v", phase)
	}
}

func TestTerminateSignalsTheAnsweringDevice(t *testing.T) {
	h := newDirectHost()
	registry := h.state.Registry()
	generation := registry.Insert(mkFacadeSession())
	device := withDevice(facadeCaller(), 3)
	registry.SetAnsweringDevice(facadeCallID, device)
	handle := registryHandle(h, generation)
	if outcome := handle.Terminate(context.Background()); !outcome.PeerNotified() {
		t.Fatalf("a reachable peer must be told: %+v", outcome)
	}
	node := onlySent(t, h)
	if to, _ := node.Attrs["to"].(types.JID); to != device {
		t.Fatalf("terminate to %v", node.Attrs["to"])
	}
	action := node.GetChildren()[0]
	if action.Tag != "terminate" || action.Attrs["call-id"] != facadeCallID {
		t.Fatalf("action %+v", action)
	}
	if creator, _ := action.Attrs["call-creator"].(types.JID); creator != facadeCaller() {
		t.Fatalf("creator %v", action.Attrs["call-creator"])
	}
	if registry.ActiveCount() != 0 {
		t.Fatal("signaling the peer must still end our own call")
	}
}

func TestMutingAGroupCallAnnouncesTheNewState(t *testing.T) {
	for _, muted := range []bool{true, false} {
		h := newDirectHost()
		generation := h.state.Registry().Insert(mkFacadeSession())
		applyFacadeGroupState(t, h)
		handle := registryHandle(h, generation)
		if err := handle.SetMuted(context.Background(), muted); err != nil {
			t.Fatal(err)
		}
		node := onlySent(t, h)
		if to, _ := node.Attrs["to"].(types.JID); to != callServiceJID(facadeCallID) {
			t.Fatalf("mute to %v", node.Attrs["to"])
		}
		action := node.GetChildren()[0]
		want := "0"
		if muted {
			want = "1"
		}
		if action.Tag != "mute_v2" || action.Attrs["mute-state"] != want {
			t.Fatalf("action %+v", action)
		}
		if handle.IsMuted() != muted {
			t.Fatal("local state")
		}
	}
}

func TestMutingADirectCallAnnouncesToTheAnsweringDevice(t *testing.T) {
	h := newDirectHost()
	registry := h.state.Registry()
	generation := registry.Insert(mkOutgoingFacadeSession())
	device := withDevice(facadeCaller(), 3)
	registry.SetAnsweringDevice(facadeCallID, device)
	handle := registryHandle(h, generation)
	if err := handle.SetMuted(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	node := onlySent(t, h)
	if to, _ := node.Attrs["to"].(types.JID); to != device {
		t.Fatalf("mute to %v", node.Attrs["to"])
	}
	action := node.GetChildren()[0]
	if action.Tag != "mute_v2" || action.Attrs["mute-state"] != "1" || !handle.IsMuted() {
		t.Fatalf("action %+v muted=%v", action, handle.IsMuted())
	}
}

func TestCancellingAnUnmuteMidSendKeepsTheMicrophoneMuted(t *testing.T) {
	h := newDirectHost()
	registry := h.state.Registry()
	generation := registry.Insert(mkOutgoingFacadeSession())
	registry.SetAnsweringDevice(facadeCallID, withDevice(facadeCaller(), 3))
	handle := registryHandle(h, generation)
	handle.muted.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.failSend.Store(true)
	_ = handle.SetMuted(ctx, false)
	if !handle.IsMuted() {
		t.Fatal("an unmute nobody was told about must leave the microphone muted")
	}
}

func TestAnAnnouncedUnmuteOpensTheMicrophone(t *testing.T) {
	h := newDirectHost()
	registry := h.state.Registry()
	generation := registry.Insert(mkOutgoingFacadeSession())
	registry.SetAnsweringDevice(facadeCallID, withDevice(facadeCaller(), 3))
	handle := registryHandle(h, generation)
	handle.muted.Store(true)
	if err := handle.SetMuted(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	node := onlySent(t, h)
	if action := node.GetChildren()[0]; action.Attrs["mute-state"] != "0" {
		t.Fatalf("action %+v", action)
	}
	if handle.IsMuted() {
		t.Fatal("an announced unmute opens the microphone")
	}
}

func TestCancellingAMuteAtTheLaneLeavesBothSidesOnTheOldState(t *testing.T) {
	h := newDirectHost()
	registry := h.state.Registry()
	generation := registry.Insert(mkOutgoingFacadeSession())
	registry.SetAnsweringDevice(facadeCallID, withDevice(facadeCaller(), 3))
	handle := registryHandle(h, generation)
	unlock := holdAnswerLane(t, h)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := handle.SetMuted(ctx, true); err == nil {
		t.Fatal("a mute cancelled at the lane must report it")
	}
	unlock()
	if handle.IsMuted() {
		t.Fatal("a mute nobody was told about must not apply locally")
	}
	if len(h.sentNodes()) != 0 {
		t.Fatal("the send never started")
	}
}

func TestStaleHandleMuteAnnouncesNothing(t *testing.T) {
	h := newDirectHost()
	registry := h.state.Registry()
	stale := registryHandle(h, registry.Insert(mkFacadeSession()))
	registry.Insert(mkFacadeSession())
	if err := stale.SetMuted(context.Background(), true); err == nil {
		t.Fatal("a superseded handle has no call to mute")
	}
	if len(h.sentNodes()) != 0 {
		t.Fatal("nothing may be sent")
	}
}

func TestMutingARingingDirectCallStaysLocal(t *testing.T) {
	for _, ringDevices := range [][]types.JID{nil, {withDevice(facadeCaller(), 1), withDevice(facadeCaller(), 2)}} {
		h := newDirectHost()
		generation := h.state.Registry().Insert(mkOutgoingFacadeSession(ringDevices...))
		handle := registryHandle(h, generation)
		if err := handle.SetMuted(context.Background(), true); err != nil {
			t.Fatalf("a ringing mute is local: %v", err)
		}
		if !handle.IsMuted() || len(h.sentNodes()) != 0 {
			t.Fatal("the local half applies and nobody is told")
		}
	}
}

func TestMutingAnAnsweredIncomingCallAnnouncesToTheCallerDevice(t *testing.T) {
	h := newDirectHost()
	device := withDevice(facadeCaller(), 5)
	generation := h.state.Registry().Insert(signaling.NewIncomingCallSession(facadeCallID, device, facadeCaller()))
	handle := registryHandle(h, generation)
	if err := handle.SetMuted(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	node := onlySent(t, h)
	if to, _ := node.Attrs["to"].(types.JID); to != device {
		t.Fatalf("mute to %v", node.Attrs["to"])
	}
	if node.GetChildren()[0].Tag != "mute_v2" {
		t.Fatal("mute_v2 expected")
	}
}

func TestPartlyDeliveredTerminateReportsWhatReachedTheWire(t *testing.T) {
	h := newDirectHost()
	h.failAfter.Store(1)
	generation := h.state.Registry().Insert(mkOutgoingFacadeSession(withDevice(facadeCaller(), 1), withDevice(facadeCaller(), 2)))
	handle := registryHandle(h, generation)
	outcome := handle.Terminate(context.Background())
	if outcome.Kind != CallTerminationPartlyNotified || outcome.Notified != 1 || outcome.Unconfirmed != 1 {
		t.Fatalf("a partial fan-out must be reported as such: %+v", outcome)
	}
	if outcome.PeerNotified() {
		t.Fatal("not every device was confirmed")
	}
	if n := h.sendCount.Load(); n != 2 {
		t.Fatalf("both sends were attempted: %d", n)
	}
	if h.state.Registry().ActiveCount() != 0 {
		t.Fatal("the local call ends either way")
	}
}

func TestMuteAnnounceFailureStillMutesLocally(t *testing.T) {
	h := newDirectHost()
	h.failSend.Store(true)
	generation := h.state.Registry().Insert(mkFacadeSession())
	applyFacadeGroupState(t, h)
	handle := registryHandle(h, generation)
	if err := handle.SetMuted(context.Background(), true); err == nil {
		t.Fatal("a failed announcement must be reported")
	}
	if !handle.IsMuted() {
		t.Fatal("the local mute must hold regardless")
	}
}

func TestTerminateOfAGroupCallAddressesTheCallScope(t *testing.T) {
	h := newDirectHost()
	generation := h.state.Registry().Insert(mkFacadeSession())
	handle := registryHandle(h, generation)
	applyFacadeGroupState(t, h)
	if !handle.Terminate(context.Background()).PeerNotified() {
		t.Fatal("terminate must be sent")
	}
	if to, _ := onlySent(t, h).Attrs["to"].(types.JID); to != callServiceJID(facadeCallID) {
		t.Fatalf("a promoted call must be ended at its call scope: %v", to)
	}
}

func TestPublicTerminateRefusesAReplacedCall(t *testing.T) {
	h := newDirectHost()
	client := NewClient(h, ClientOptions{})
	registry := h.state.Registry()
	registry.Insert(mkFacadeSession())
	live := registry.Insert(mkFacadeSession())
	unlock := holdAnswerLane(t, h)
	done := make(chan error, 1)
	go func() {
		done <- client.Terminate(context.Background(), facadeCallID, facadeCaller(), facadeCaller())
	}()
	time.Sleep(50 * time.Millisecond)
	newest := registry.Insert(mkFacadeSession())
	unlock()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a call replaced under the lane must not be terminated")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("terminate must finish")
	}
	if len(h.sentNodes()) != 0 {
		t.Fatal("no stanza for a dead call")
	}
	if live == newest {
		t.Fatal("generations must differ")
	}
	if current, _ := registry.GenerationOf(facadeCallID); current != newest {
		t.Fatal("the replacement must survive")
	}
}

func TestCancellingTerminateWhileWaitingForTheLaneStillEndsTheCall(t *testing.T) {
	h := newDirectHost()
	generation := h.state.Registry().Insert(mkFacadeSession())
	handle := registryHandle(h, generation)
	unlock := holdAnswerLane(t, h)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	handle.Terminate(ctx)
	unlock()
	if len(h.sentNodes()) != 0 {
		t.Fatal("the send never started")
	}
	if h.state.Registry().ActiveCount() != 0 {
		t.Fatal("a terminate cancelled at the lane must still tear the local call down")
	}
}

func TestTerminateOfAnUnregisteredCallSparesACallRegisteredWhileItWaits(t *testing.T) {
	h := newDirectHost()
	client := NewClient(h, ClientOptions{})
	unlock := holdAnswerLane(t, h)
	done := make(chan error, 1)
	go func() {
		done <- client.Terminate(context.Background(), facadeCallID, facadeCaller(), facadeCaller())
	}()
	time.Sleep(50 * time.Millisecond)
	generation := h.state.Registry().Insert(mkFacadeSession())
	unlock()
	if err := <-done; err == nil {
		t.Fatal("the call-id now belongs to a call this terminate never started on")
	}
	if len(h.sentNodes()) != 0 {
		t.Fatal("nothing to tell the peer")
	}
	if current, ok := h.state.Registry().GenerationOf(facadeCallID); !ok || current != generation {
		t.Fatal("the call registered meanwhile must survive")
	}
}

func TestTerminateWhileRingingReachesEveryRungDevice(t *testing.T) {
	h := newDirectHost()
	first, second := withDevice(facadeCaller(), 1), withDevice(facadeCaller(), 2)
	generation := h.state.Registry().Insert(mkOutgoingFacadeSession(first, second))
	handle := registryHandle(h, generation)
	if !handle.Terminate(context.Background()).PeerNotified() {
		t.Fatal("every rung device must be told")
	}
	sent := h.sentNodes()
	if len(sent) != 2 {
		t.Fatalf("one stanza per rung device: %d", len(sent))
	}
	for i, device := range []types.JID{first, second} {
		if to, _ := sent[i].Attrs["to"].(types.JID); to != device || sent[i].GetChildren()[0].Tag != "terminate" {
			t.Fatalf("stanza %d to %v", i, sent[i].Attrs["to"])
		}
	}
}

func TestTerminateWhileRingingReachesALoneDevice(t *testing.T) {
	h := newDirectHost()
	handle, err := CallDirectHost(context.Background(), h, directPeer(), directPorts())
	if err != nil {
		t.Fatal(err)
	}
	offers := len(h.sentNodes())
	if !handle.Terminate(context.Background()).PeerNotified() {
		t.Fatal("the rung devices must be told")
	}
	sent := h.sentNodes()[offers:]
	if len(sent) != 2 {
		t.Fatalf("terminates %d", len(sent))
	}
	for _, node := range sent {
		if node.GetChildren()[0].Tag != "terminate" {
			t.Fatal("terminate expected")
		}
	}
}

func TestCancellingTerminateMidSendStillEndsTheCall(t *testing.T) {
	h := newDirectHost()
	generation := h.state.Registry().Insert(mkFacadeSession())
	handle := registryHandle(h, generation)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	handle.Terminate(ctx)
	if h.state.Registry().ActiveCount() != 0 {
		t.Fatal("a cancelled terminate must still tear the local call down")
	}
}

func TestTerminateSendFailureStillEndsTheCallLocally(t *testing.T) {
	h := newDirectHost()
	h.failSend.Store(true)
	generation := h.state.Registry().Insert(mkFacadeSession())
	handle := registryHandle(h, generation)
	if outcome := handle.Terminate(context.Background()); outcome.Kind != CallTerminationLocalOnly {
		t.Fatalf("a failed send must be reported as a local-only hangup: %+v", outcome)
	}
	if h.state.Registry().ActiveCount() != 0 {
		t.Fatal("a failed terminate send must not leave the call registered")
	}
}

func TestHangupLocalTellsThePeerNothing(t *testing.T) {
	h := newDirectHost()
	handle := registryHandle(h, h.state.Registry().Insert(mkFacadeSession()))
	handle.HangupLocal()
	if len(h.sentNodes()) != 0 || h.state.Registry().ActiveCount() != 0 {
		t.Fatal("hangup_local must stay off the wire and end the call")
	}
}

func TestStaleHandleTerminateSparesTheReplacement(t *testing.T) {
	h := newDirectHost()
	registry := h.state.Registry()
	stale := registryHandle(h, registry.Insert(mkFacadeSession()))
	live := registry.Insert(mkFacadeSession())
	if outcome := stale.Terminate(context.Background()); outcome.Kind != CallTerminationAlreadyEnded {
		t.Fatalf("a superseded handle has nothing to end: %+v", outcome)
	}
	if len(h.sentNodes()) != 0 {
		t.Fatal("no stanza for a dead call")
	}
	if current, _ := registry.GenerationOf(facadeCallID); current != live {
		t.Fatal("the live replacement must survive")
	}
}

func TestStaleHandleHangupSparesTheReplacement(t *testing.T) {
	h := newDirectHost()
	registry := h.state.Registry()
	stale := registryHandle(h, registry.Insert(mkFacadeSession()))
	live := registryHandle(h, registry.Insert(mkFacadeSession()))
	if registry.ActiveCount() != 1 {
		t.Fatal("same call-id replaced, not duplicated")
	}
	stale.HangupLocal()
	if registry.ActiveCount() != 1 {
		t.Fatal("stale hangup must leave the live replacement registered")
	}
	live.HangupLocal()
	if registry.ActiveCount() != 0 {
		t.Fatal("the live handle still tears it down")
	}
}

func TestStalePeerTerminateSparesTheReplacementGeneration(t *testing.T) {
	h := newDirectHost()
	client := NewClient(h, ClientOptions{})
	stale := h.state.Registry().Insert(mkFacadeSession())
	current := h.state.Registry().Insert(mkFacadeSession())
	client.TerminateCallIfCurrent(facadeCallID, stale)
	if generation, _ := h.state.Registry().GenerationOf(facadeCallID); generation != current {
		t.Fatal("a terminal stanza authorized for an old generation must spare its replacement")
	}
	client.TerminateCallIfCurrent(facadeCallID, current)
}

func TestStaleHandleWaitEndedResolvesViaStickyFlag(t *testing.T) {
	h := newDirectHost()
	registry := h.state.Registry()
	generation := registry.Insert(mkFacadeSession())
	stale := registryHandle(h, generation)
	registry.SetEndedNotify(facadeCallID, generation, stale.ended.notify)
	registry.Insert(mkFacadeSession())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := stale.WaitEnded(ctx); err != nil {
		t.Fatal("stale handle wait_ended must resolve, not hang")
	}
}

func TestWaitEndedWakesWhenHangupAbortsTheTask(t *testing.T) {
	h := newDirectHost()
	handle := registryHandle(h, h.state.Registry().Insert(mkFacadeSession()))
	done := make(chan error, 1)
	go func() { done <- handle.WaitEnded(context.Background()) }()
	time.Sleep(20 * time.Millisecond)
	handle.HangupLocal()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("wait_ended must resolve after hangup")
	}
}

func TestDormantOutgoingHangupDropsPendingAndResolvesWaitEnded(t *testing.T) {
	h := newDirectHost()
	handle, err := CallDirectHost(context.Background(), h, directPeer(), directPorts())
	if err != nil {
		t.Fatal(err)
	}
	if h.state.PendingOutgoingLen() != 1 {
		t.Fatal("the dormant call parks its relay material")
	}
	handle.HangupLocal()
	waitHandleEnded(t, handle)
	h.awaitReleased(t)
	h.assertEmpty(t)
}

func TestDormantOutgoingTerminateSignalsAndSurvivesALateRelayAck(t *testing.T) {
	h := newDirectHost()
	handle, err := CallDirectHost(context.Background(), h, directPeer(), directPorts())
	if err != nil {
		t.Fatal(err)
	}
	h.ackMu.Lock()
	var ack chan *waBinary.Node
	var id string
	for key, entry := range h.ack {
		id, ack = key, entry.ch
	}
	h.ackMu.Unlock()
	if !handle.Terminate(context.Background()).PeerNotified() {
		t.Fatal("the rung devices must be told")
	}
	waitHandleEnded(t, handle)
	select {
	case ack <- &waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"id": id}, Content: []waBinary.Node{directRelay()}}:
	default:
	}
	h.awaitReleased(t)
	if len(h.backend.openedSpecs()) != 0 {
		t.Fatal("a late relay must not resurrect the call")
	}
	h.assertEmpty(t)
}

func TestAttachOutgoingRelayIgnoresUnknownCallID(t *testing.T) {
	h := newDirectHost()
	data, _ := relayFromOfferAck(&waBinary.Node{Tag: "ack", Content: []waBinary.Node{directRelay()}})
	if data == nil {
		t.Fatal("synthetic relay parses")
	}
	attached, err := attachOutgoingRelayHost(context.Background(), h, "UNKNOWN", data)
	if attached || err != nil {
		t.Fatalf("attached=%v err=%v", attached, err)
	}
}

func TestAttachOutgoingRelaySupersededResolvesWaitEnded(t *testing.T) {
	h := newDirectHost()
	handle, err := CallDirectHost(context.Background(), h, directPeer(), directPorts())
	if err != nil {
		t.Fatal(err)
	}
	h.state.Registry().Insert(signaling.NewOutgoingCallSession(handle.CallID(), directPeer(), directOwn()))
	data, _ := relayFromOfferAck(&waBinary.Node{Tag: "ack", Content: []waBinary.Node{directRelay()}})
	attached, err := attachOutgoingRelayHost(context.Background(), h, handle.CallID(), data)
	if !attached || err != nil {
		t.Fatalf("attached=%v err=%v", attached, err)
	}
	waitHandleEnded(t, handle)
	if len(h.backend.openedSpecs()) != 0 {
		t.Fatal("a superseded call must not open media")
	}
}

func TestAttachOutgoingRelaySetupErrorReapsAndResolvesWaitEnded(t *testing.T) {
	h := newDirectHost()
	h.backend.failOpen.Store(true)
	handle, err := CallDirectHost(context.Background(), h, directPeer(), directPorts())
	if err != nil {
		t.Fatal(err)
	}
	events := handle.TakeEvents()
	data, _ := relayFromOfferAck(&waBinary.Node{Tag: "ack", Content: []waBinary.Node{directRelay()}})
	if _, err := attachOutgoingRelayHost(context.Background(), h, handle.CallID(), data); err == nil {
		t.Fatal("a refused open must fail the attach")
	}
	waitHandleEnded(t, handle)
	if h.state.Registry().ActiveCount() != 0 {
		t.Fatal("the failed call must be reaped")
	}
	event, err := events.TryRecv()
	if _, ok := event.(engine.MediaSetupFailedEvent); err != nil || !ok {
		t.Fatalf("event %#v %v", event, err)
	}
}

func TestARealOutgoingCallRunsOnTheFakeBackendEndToEnd(t *testing.T) {
	h := newDirectHost()
	handle, err := CallDirectHost(context.Background(), h, directPeer(), directPorts())
	if err != nil {
		t.Fatal(err)
	}
	id, ch := h.takeOnlyAck(t)
	ch <- &waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"id": id, "class": "call", "type": "offer"}, Content: []waBinary.Node{directRelay()}}
	select {
	case <-h.backend.signal:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay ack must open media")
	}
	opened := h.backend.openedSpecs()
	if len(opened) != 1 || opened[0].Direction != signaling.CallDirectionOutgoing || len(opened[0].CallKey) != 32 {
		t.Fatalf("opened %+v", opened)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !handle.MediaConnected() {
		if time.Now().After(deadline) {
			t.Fatal("media never connected")
		}
		time.Sleep(time.Millisecond)
	}
	if h.state.PendingOutgoingLen() != 0 {
		t.Fatal("the attach consumes the pending entry")
	}
	if !handle.Terminate(context.Background()).PeerNotified() {
		t.Fatal("terminate")
	}
	waitHandleEnded(t, handle)
	if h.state.Registry().MemoryStats().Entries != 0 || h.state.PendingOutgoingLen() != 0 {
		t.Fatal("the ended call must leave nothing registered")
	}
	relayLatency := 0
	for _, node := range h.sentNodes() {
		if children := node.GetChildren(); len(children) > 0 && children[0].Tag == "relaylatency" {
			relayLatency++
			if _, ok := node.Attrs["id"]; !ok {
				t.Fatal("the caller relaylatency needs a stanza id")
			}
		}
	}
	if relayLatency != 1 {
		t.Fatalf("relaylatency stanzas = %d", relayLatency)
	}
}
