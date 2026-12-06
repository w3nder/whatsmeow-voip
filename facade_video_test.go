package voip

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func sendingHandle(t *testing.T) (*Client, *fakeHost, *CallHandle) {
	t.Helper()
	client, host := backendClient()
	handle, err := spawnCallViaBackend(t, client, mkFacadeSession(), newMockRelayFactory())
	if err != nil {
		t.Fatalf("spawn_call: %v", err)
	}
	return client, host, handle
}

func channelVideoHandle(client *Client) *CallHandle {
	registry := client.CallRegistry()
	generation := registry.Insert(mkFacadeSession())
	handle := clientRegistryHandle(client, generation)
	registry.SetVideoChannels(facadeCallID, generation, handle.events, handle.video.ctlTx, videoTeardownHook(handle.video))
	return handle
}

func testVideoPipe() *VideoPipe {
	return NewVideoPipe(6000, false)
}

func lastAction(t *testing.T, host *fakeHost) waBinary.Node {
	t.Helper()
	sent := host.sentNodes()
	if len(sent) == 0 {
		t.Fatal("nothing was sent")
	}
	node := sent[len(sent)-1]
	if node.Tag != "call" {
		t.Fatalf("sent %s", node.Tag)
	}
	return node.GetChildren()[0]
}

func optionalAttr(node waBinary.Node, key string) (string, bool) {
	value, ok := node.Attrs[key]
	if !ok {
		return "", false
	}
	return value.(string), true
}

func expectAttr(t *testing.T, node waBinary.Node, key, want string) {
	t.Helper()
	if got, ok := optionalAttr(node, key); !ok || got != want {
		t.Fatalf("%s = %q (present %v), want %q", key, got, ok, want)
	}
}

func expectNoAttr(t *testing.T, node waBinary.Node, key string) {
	t.Helper()
	if got, ok := optionalAttr(node, key); ok {
		t.Fatalf("%s = %q must be absent", key, got)
	}
}

func lockVideo(t *testing.T, handle *CallHandle) func() {
	t.Helper()
	lock, ok := handle.registry.VideoTransitionLock(handle.callID, handle.generation)
	if !ok {
		t.Fatal("active call")
	}
	lock.Lock(nil)
	return lock.Unlock
}

func peerUpgradeRequest(t *testing.T, handle *CallHandle) engine.VideoUpgradeToken {
	t.Helper()
	unlock := lockVideo(t, handle)
	defer unlock()
	transition := handle.registry.ApplyPeerVideoState(handle.callID, handle.generation, signaling.VideoUpgradeRequestV2)
	if transition.Kind != engine.PeerVideoUpgradeRequested {
		t.Fatalf("unexpected transition: %v", transition.Kind)
	}
	return transition.Token
}

func applyPausedPeer(t *testing.T, handle *CallHandle) {
	t.Helper()
	unlock := lockVideo(t, handle)
	defer unlock()
	if transition := handle.registry.ApplyPeerVideoState(handle.callID, handle.generation, signaling.VideoPaused); transition.Kind != engine.PeerVideoApplied {
		t.Fatalf("unexpected transition: %v", transition.Kind)
	}
}

func applyUpgradeAccept(t *testing.T, handle *CallHandle) {
	t.Helper()
	unlock := lockVideo(t, handle)
	defer unlock()
	if transition := handle.registry.ApplyPeerVideoState(handle.callID, handle.generation, signaling.VideoUpgradeAccept); transition.Kind != engine.PeerVideoApplied || !transition.EnablePlane {
		t.Fatalf("unexpected transition: %+v", transition)
	}
}

func expectVideoStates(t *testing.T, handle *CallHandle, self, peer signaling.VideoState) {
	t.Helper()
	gotSelf, gotPeer, ok := handle.registry.VideoStates(handle.callID, handle.generation)
	if !ok || gotSelf != self || gotPeer != peer {
		t.Fatalf("video states = (%v, %v, %v), want (%v, %v)", gotSelf, gotPeer, ok, self, peer)
	}
}

func sessionIsVideo(t *testing.T, client *Client) bool {
	t.Helper()
	session, ok := client.CallRegistry().Snapshot(facadeCallID)
	if !ok {
		t.Fatal("session")
	}
	return session.IsVideo
}

func (v *videoShared) feedAttached() bool {
	v.feedMu.Lock()
	defer v.feedMu.Unlock()
	return v.feed != nil
}

func TestOrientationSetBeforeVideoRidesTheUpgradeRequest(t *testing.T) {
	_, host, handle := sendingHandle(t)
	defer handle.HangupLocal()
	if err := handle.SetVideoOrientation(context.Background(), 3); err != nil {
		t.Fatalf("no direction yet, so nothing to announce: %v", err)
	}
	pipe := testVideoPipe()
	if err := handle.StartVideo(context.Background(), pipe, pipe); err != nil {
		t.Fatal(err)
	}
	expectAttr(t, lastAction(t, host), "device_orientation", "3")
}

func TestRotatingMidCallAnnouncesTheNewOrientation(t *testing.T) {
	client, host, handle := sendingHandle(t)
	defer handle.HangupLocal()
	pipe := testVideoPipe()
	if err := handle.StartVideo(context.Background(), pipe, pipe); err != nil {
		t.Fatal(err)
	}
	client.CallRegistry().ApplyPeerVideoState(facadeCallID, handle.generation, signaling.VideoUpgradeAccept)
	if !client.CallRegistry().TransitionIfCurrent(facadeCallID, handle.generation, signaling.CallPhaseConnecting) {
		t.Fatal("answered")
	}
	before := host.sendAttempts()
	if err := handle.SetVideoOrientation(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if host.sendAttempts() != before+1 {
		t.Fatal("a rotation with video running must reach the peer")
	}
	action := lastAction(t, host)
	if action.Tag != "video" {
		t.Fatalf("action = %s", action.Tag)
	}
	expectAttr(t, action, "state", "1")
	expectAttr(t, action, "device_orientation", "1")
}

func TestAStaleHandleCannotRotateTheReplacement(t *testing.T) {
	client, _ := backendClient()
	stale, err := spawnCallViaBackend(t, client, mkFacadeSession(), newMockRelayFactory())
	if err != nil {
		t.Fatal(err)
	}
	live, err := spawnCallViaBackend(t, client, mkFacadeSession(), newMockRelayFactory())
	if err != nil {
		t.Fatal(err)
	}
	defer live.HangupLocal()
	if err := stale.SetVideoOrientation(context.Background(), 3); err == nil {
		t.Fatal("a superseded handle must not rotate the call")
	}
	if orientation, ok := client.CallRegistry().LocalVideoOrientation(facadeCallID, live.generation); !ok || orientation != 0 {
		t.Fatalf("the live call keeps the rotation it had: %d %v", orientation, ok)
	}
}

func TestARotationSurvivesAVideoNegotiationRebuild(t *testing.T) {
	client, host, handle := sendingHandle(t)
	defer handle.HangupLocal()
	ctx := context.Background()
	pipe := testVideoPipe()
	if err := handle.StartVideo(ctx, pipe, pipe); err != nil {
		t.Fatal(err)
	}
	if err := handle.SetVideoOrientation(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if err := handle.StopVideo(ctx); err != nil {
		t.Fatal(err)
	}
	if orientation, _ := client.CallRegistry().LocalVideoOrientation(facadeCallID, handle.generation); orientation != 3 {
		t.Fatalf("the device is still rotated, got %d", orientation)
	}
	restart := testVideoPipe()
	if err := handle.StartVideo(ctx, restart, restart); err != nil {
		t.Fatal(err)
	}
	expectAttr(t, lastAction(t, host), "device_orientation", "3")
}

func TestARingingCallStoresTheRotationWithoutAnnouncingIt(t *testing.T) {
	client, host, handle := sendingHandle(t)
	defer handle.HangupLocal()
	registry := client.CallRegistry()
	if !registry.SetIsVideo(facadeCallID, handle.generation, true) {
		t.Fatal("set video")
	}
	if self, _, _ := registry.VideoStates(facadeCallID, handle.generation); self != signaling.VideoEnabled {
		t.Fatalf("self = %v", self)
	}
	if phase, _ := registry.PhaseIfCurrent(facadeCallID, handle.generation); phase != signaling.CallPhaseRinging {
		t.Fatalf("phase = %v", phase)
	}
	before := host.sendAttempts()
	if err := handle.SetVideoOrientation(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	if host.sendAttempts() != before {
		t.Fatal("a ringing call has nobody to announce to")
	}
	if orientation, _ := registry.LocalVideoOrientation(facadeCallID, handle.generation); orientation != 2 {
		t.Fatal("and the rotation is kept for the answer")
	}
}

func TestAnOutOfRangeOrientationIsRefusedAndDoesNotReplaceTheStoredOne(t *testing.T) {
	client, _, handle := sendingHandle(t)
	defer handle.HangupLocal()
	if err := handle.SetVideoOrientation(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	for _, rejected := range []uint8{4, 255} {
		if err := handle.SetVideoOrientation(context.Background(), rejected); err == nil {
			t.Fatalf("%d must not be accepted", rejected)
		}
	}
	if orientation, _ := client.CallRegistry().LocalVideoOrientation(facadeCallID, handle.generation); orientation != 2 {
		t.Fatal("a rejected value must not have replaced the one in force")
	}
}

func TestStoppingVideoAnnouncesNoOrientation(t *testing.T) {
	_, host, handle := sendingHandle(t)
	defer handle.HangupLocal()
	pipe := testVideoPipe()
	if err := handle.StartVideo(context.Background(), pipe, pipe); err != nil {
		t.Fatal(err)
	}
	if err := handle.SetVideoOrientation(context.Background(), 3); err != nil {
		t.Fatal(err)
	}
	if err := handle.StopVideo(context.Background()); err != nil {
		t.Fatal(err)
	}
	action := lastAction(t, host)
	expectAttr(t, action, "state", "6")
	expectNoAttr(t, action, "device_orientation")
}

func expectUpgradeRequestShape(t *testing.T, host *fakeHost) {
	t.Helper()
	sent := host.sentNodes()
	if id, _ := sent[len(sent)-1].Attrs["id"].(string); id == "" {
		t.Fatal("the <call> wrapper needs an id so the peer's typed video ack correlates")
	}
	action := lastAction(t, host)
	if action.Tag != "video" {
		t.Fatalf("action = %s", action.Tag)
	}
	expectAttr(t, action, "state", "11")
	expectAttr(t, action, "dec", "H264")
	expectAttr(t, action, "device_orientation", "0")
	expectAttr(t, action, "voip_settings", "video")
}

func TestStartVideoSendsUpgradeRequestWithMarker(t *testing.T) {
	client, host, handle := sendingHandle(t)
	defer handle.HangupLocal()
	pipe := testVideoPipe()
	if err := handle.StartVideo(context.Background(), pipe, pipe); err != nil {
		t.Fatal(err)
	}
	expectUpgradeRequestShape(t, host)
	if !sessionIsVideo(t, client) {
		t.Fatal("start_video must mark the session as video")
	}
}

func TestReRequestVideoUpgradeResendsRequestShapeOnLiveVideo(t *testing.T) {
	_, host, handle := sendingHandle(t)
	defer handle.HangupLocal()
	pipe := testVideoPipe()
	if err := handle.StartVideo(context.Background(), pipe, pipe); err != nil {
		t.Fatal(err)
	}
	before := host.sendAttempts()
	if err := handle.ReRequestVideoUpgrade(context.Background()); err != nil {
		t.Fatalf("re-request on live video: %v", err)
	}
	if host.sendAttempts() != before+1 {
		t.Fatal("re-request must be sent")
	}
	expectUpgradeRequestShape(t, host)
}

func TestReRequestVideoUpgradeRefusesAudioOnlyCall(t *testing.T) {
	_, _, handle := sendingHandle(t)
	defer handle.HangupLocal()
	if err := handle.ReRequestVideoUpgrade(context.Background()); err == nil {
		t.Fatal("audio-only call must refuse the re-request")
	}
}

func TestStartVideoRejectsZeroTimestampStride(t *testing.T) {
	_, _, handle := sendingHandle(t)
	defer handle.HangupLocal()
	pipe := NewVideoPipe(0, false)
	if err := handle.StartVideo(context.Background(), pipe, pipe); !isMediaError(err, "video RTP timestamp stride must be non-zero") {
		t.Fatalf("err = %v", err)
	}
	if handle.video.currentSink() != nil {
		t.Fatal("invalid timing must not attach endpoints")
	}
}

func TestStartVideoRejectsAudioGroupBeforeAttaching(t *testing.T) {
	client, host, handle := sendingHandle(t)
	defer handle.HangupLocal()
	if applied := client.CallRegistry().ApplyGroupUpdate(groupSnapshot(facadeCallID, facadeCaller(), 1, "audio")); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	before := host.sendAttempts()
	pipe := testVideoPipe()
	if err := handle.StartVideo(context.Background(), pipe, pipe); !isMediaError(err, "group media mode does not allow a video upgrade") {
		t.Fatalf("err = %v", err)
	}
	if host.sendAttempts() != before {
		t.Fatal("an ineligible group call must not send video signaling")
	}
	if handle.video.currentSink() != nil {
		t.Fatal("an ineligible group call must not attach video endpoints")
	}
}

func TestGroupDowngradeSerializesWithVideoSetup(t *testing.T) {
	client, host, handle := sendingHandle(t)
	defer handle.HangupLocal()
	registry := client.CallRegistry()
	update := groupSnapshot(facadeCallID, facadeCaller(), 1, "video")
	if applied := registry.ApplyGroupUpdate(update); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	lock, ok := registry.GroupTransitionLock(facadeCallID, handle.generation)
	if !ok {
		t.Fatal("current group transition")
	}
	lock.Lock(nil)
	before := host.sendAttempts()
	done := make(chan error, 1)
	go func() {
		pipe := testVideoPipe()
		done <- handle.StartVideo(context.Background(), pipe, pipe)
	}()
	time.Sleep(10 * time.Millisecond)
	if handle.video.currentSink() != nil {
		t.Fatal("video setup must wait behind an authoritative group transition")
	}
	if host.sendAttempts() != before {
		t.Fatal("nothing is sent while the transition is held")
	}
	downgrade := update
	downgrade.TransactionID = 2
	downgrade.Media = "audio"
	if applied := registry.ApplyGroupUpdate(downgrade); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	lock.Unlock()
	if err := <-done; !isMediaError(err, "group media mode does not allow a video upgrade") {
		t.Fatalf("err = %v", err)
	}
	if host.sendAttempts() != before {
		t.Fatal("the overtaken upgrade must not send video signaling")
	}
	if handle.video.currentSink() != nil {
		t.Fatal("the overtaken upgrade must not attach video endpoints")
	}
}

func TestAudioCallLinksAreNotVideoUpgradable(t *testing.T) {
	group := signaling.NewGroupCallState("CALL-LINK", facadeCaller())
	tx := uint32(1)
	room := signaling.WaitingRoom{CallID: "CALL-LINK", CallCreator: facadeCaller(), LinkToken: "TEST-CALL-LINK", Media: signaling.CallLinkAudio, Enabled: true, TransactionID: &tx}
	if applied := group.ApplyWaitingRoom(room); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	if groupVideoUpgradeAllowed(group) {
		t.Fatal("an audio call link is not video upgradable")
	}
}

func TestStartVideoSendFailureRollsBackLocalSetup(t *testing.T) {
	client, host, _ := newTestClient()
	host.failSendsFrom(0)
	handle := channelVideoHandle(client)
	pipe := testVideoPipe()
	if err := handle.StartVideo(context.Background(), pipe, pipe); err == nil {
		t.Fatal("a failed upgrade send must surface an error")
	}
	if handle.video.currentSink() != nil {
		t.Fatal("the video endpoints must be detached after a failed upgrade")
	}
	if sessionIsVideo(t, client) {
		t.Fatal("a failed upgrade must clear the video flag")
	}
}

func TestAcceptVideoSendsAcceptThenEnabled(t *testing.T) {
	_, host, handle := sendingHandle(t)
	defer handle.HangupLocal()
	request := peerUpgradeRequest(t, handle)
	before := len(host.sentNodes())
	pipe := testVideoPipe()
	if err := handle.AcceptVideo(context.Background(), request, pipe, pipe); err != nil {
		t.Fatal(err)
	}
	sent := host.sentNodes()[before:]
	if len(sent) != 2 {
		t.Fatalf("accept_video sends UpgradeAccept then Enabled, sent %d", len(sent))
	}
	accept := sent[0].GetChildren()[0]
	expectAttr(t, accept, "state", "4")
	expectAttr(t, accept, "dec", "H264,AV1")
	expectAttr(t, accept, "device_orientation", "0")
	expectNoAttr(t, accept, "voip_settings")
	expectAttr(t, sent[1].GetChildren()[0], "state", "1")
}

func TestAcceptVideoEnabledFailureRollsBackLocalPlane(t *testing.T) {
	client, host, _ := newTestClient()
	host.failSendsFrom(1)
	handle := channelVideoHandle(client)
	request := peerUpgradeRequest(t, handle)
	pipe := testVideoPipe()
	if err := handle.AcceptVideo(context.Background(), request, pipe, pipe); err == nil {
		t.Fatal("a failed Enabled must fail the accept")
	}
	if host.sendAttempts() != 2 {
		t.Fatalf("attempts = %d", host.sendAttempts())
	}
	if handle.video.currentSink() != nil {
		t.Fatal("the plane is released")
	}
	if sessionIsVideo(t, client) {
		t.Fatal("the video flag is cleared")
	}
}

func TestStalePeerRequestCannotAcceptANewerRequest(t *testing.T) {
	_, _, handle := sendingHandle(t)
	defer handle.HangupLocal()
	first := peerUpgradeRequest(t, handle)
	unlock := lockVideo(t, handle)
	if transition := handle.registry.ApplyPeerVideoState(handle.callID, handle.generation, signaling.VideoUpgradeCancel); transition.Kind != engine.PeerVideoApplied {
		unlock()
		t.Fatalf("cancel = %v", transition.Kind)
	}
	transition := handle.registry.ApplyPeerVideoState(handle.callID, handle.generation, signaling.VideoUpgradeRequestV2)
	unlock()
	if transition.Kind != engine.PeerVideoUpgradeRequested {
		t.Fatalf("second request = %v", transition.Kind)
	}
	second := transition.Token
	if first == second {
		t.Fatal("tokens must differ")
	}
	pipe := testVideoPipe()
	if err := handle.AcceptVideo(context.Background(), first, pipe, pipe); !errors.Is(err, ErrVideoUpgradeExpired) {
		t.Fatalf("err = %v", err)
	}
	if handle.video.feedAttached() || handle.video.currentSink() != nil {
		t.Fatal("a stale accept attaches nothing")
	}
	if !handle.registry.PeerVideoRequestIsCurrent(handle.callID, second) {
		t.Fatal("the newer request stays pending")
	}
}

func startUnansweredUpgrade(t *testing.T) (*Client, *fakeHost, *CallHandle) {
	t.Helper()
	client, host, _ := newTestClient()
	client.videoUpgradeTimeout = 50 * time.Millisecond
	handle := channelVideoHandle(client)
	pipe := testVideoPipe()
	if err := handle.StartVideo(context.Background(), pipe, pipe); err != nil {
		t.Fatalf("request sent: %v", err)
	}
	if host.sendAttempts() != 1 {
		t.Fatalf("attempts = %d", host.sendAttempts())
	}
	return client, host, handle
}

func awaitTimeoutStanza(t *testing.T, host *fakeHost, handle *CallHandle) waBinary.Node {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for host.sendAttempts() < 2 || handle.video.feedAttached() {
		if time.Now().After(deadline) {
			t.Fatal("the upgrade timeout must release the source and announce")
		}
		time.Sleep(time.Millisecond)
	}
	if host.sendAttempts() != 2 {
		t.Fatalf("attempts = %d", host.sendAttempts())
	}
	return lastAction(t, host)
}

func TestUnansweredLocalUpgradeTimesOutAndReleasesSource(t *testing.T) {
	client, host, handle := startUnansweredUpgrade(t)
	defer handle.HangupLocal()
	expectAttr(t, awaitTimeoutStanza(t, host, handle), "state", "9")
	if sessionIsVideo(t, client) {
		t.Fatal("the call is no longer video")
	}
	expectVideoStates(t, handle, signaling.VideoDisabled, signaling.VideoDisabled)
}

func TestStartVideoRefusesWhenPeerVideoIsUp(t *testing.T) {
	_, host, handle := sendingHandle(t)
	defer handle.HangupLocal()
	applyPausedPeer(t, handle)
	pipe := testVideoPipe()
	err := handle.StartVideo(context.Background(), pipe, pipe)
	var callErr *CallError
	if !errors.As(err, &callErr) || callErr.Kind != CallErrorMedia || !strings.Contains(callErr.Detail, "resume_video") {
		t.Fatalf("the refusal must name the re-add, got: %v", err)
	}
	if host.sendAttempts() != 0 {
		t.Fatal("refusal sends nothing")
	}
	if handle.video.currentSink() != nil {
		t.Fatal("refusal attaches nothing")
	}
	expectVideoStates(t, handle, signaling.VideoDisabled, signaling.VideoPaused)
}

func TestReRequestRefusesWhenPeerWentVideoMidHandshake(t *testing.T) {
	_, _, handle := sendingHandle(t)
	defer handle.HangupLocal()
	pipe := testVideoPipe()
	if err := handle.StartVideo(context.Background(), pipe, pipe); err != nil {
		t.Fatal(err)
	}
	applyPausedPeer(t, handle)
	if err := handle.ReRequestVideoUpgrade(context.Background()); err == nil {
		t.Fatal("re-asking an active peer must be refused like asking")
	}
}

func TestUnansweredUpgradeAgainstAnActivePeerStandsDownLocally(t *testing.T) {
	client, host, handle := startUnansweredUpgrade(t)
	defer handle.HangupLocal()
	applyPausedPeer(t, handle)
	expectAttr(t, awaitTimeoutStanza(t, host, handle), "state", "6")
	if !sessionIsVideo(t, client) {
		t.Fatal("the peer's direction keeps the call video")
	}
	expectVideoStates(t, handle, signaling.VideoStopped, signaling.VideoPaused)
	if handle.video.currentSink() == nil {
		t.Fatal("a direction-local abort must not drop the peer's picture")
	}
}

func TestResumeVideoReAddsAStoppedDirectionUngated(t *testing.T) {
	client, host, handle := sendingHandle(t)
	defer handle.HangupLocal()
	ctx := context.Background()
	pipe := testVideoPipe()
	if err := handle.StartVideo(ctx, pipe, pipe); err != nil {
		t.Fatal(err)
	}
	applyUpgradeAccept(t, handle)
	if err := handle.StopVideo(ctx); err != nil {
		t.Fatal(err)
	}
	expectVideoStates(t, handle, signaling.VideoStopped, signaling.VideoEnabled)
	resumed := testVideoPipe()
	if err := handle.ResumeVideo(ctx, resumed, resumed); err != nil {
		t.Fatal(err)
	}
	if host.sendAttempts() != 3 {
		t.Fatalf("attempts = %d", host.sendAttempts())
	}
	action := lastAction(t, host)
	if action.Tag != "video" {
		t.Fatalf("action = %s", action.Tag)
	}
	expectAttr(t, action, "state", "1")
	expectAttr(t, action, "dec", "H264")
	expectAttr(t, action, "device_orientation", "0")
	expectNoAttr(t, action, "voip_settings")
	if handle.video.currentSink() == nil {
		t.Fatal("resume_video attaches the sink")
	}
	expectVideoStates(t, handle, signaling.VideoEnabled, signaling.VideoEnabled)
	if !sessionIsVideo(t, client) {
		t.Fatal("the call is video")
	}
}

func expectMediaRefusalNaming(t *testing.T, err error, name string) {
	t.Helper()
	var callErr *CallError
	if !errors.As(err, &callErr) || callErr.Kind != CallErrorMedia || !strings.Contains(callErr.Detail, name) {
		t.Fatalf("the refusal must point at %s, got: %v", name, err)
	}
}

func TestResumeVideoRefusesAnAudioCall(t *testing.T) {
	_, host, handle := sendingHandle(t)
	defer handle.HangupLocal()
	pipe := testVideoPipe()
	expectMediaRefusalNaming(t, handle.ResumeVideo(context.Background(), pipe, pipe), "start_video")
	if host.sendAttempts() != 0 {
		t.Fatal("refusal sends nothing")
	}
	if handle.video.currentSink() != nil {
		t.Fatal("refusal attaches nothing")
	}
}

func TestResumeVideoRefusesAPendingPeerRequest(t *testing.T) {
	_, _, handle := sendingHandle(t)
	defer handle.HangupLocal()
	peerUpgradeRequest(t, handle)
	pipe := testVideoPipe()
	expectMediaRefusalNaming(t, handle.ResumeVideo(context.Background(), pipe, pipe), "accept_video")
}

func TestResumeVideoReAddsAgainstAPausedPeer(t *testing.T) {
	_, host, handle := sendingHandle(t)
	defer handle.HangupLocal()
	applyPausedPeer(t, handle)
	pipe := testVideoPipe()
	if err := handle.ResumeVideo(context.Background(), pipe, pipe); err != nil {
		t.Fatalf("a paused peer still holds the call video: %v", err)
	}
	if host.sendAttempts() != 1 {
		t.Fatalf("attempts = %d", host.sendAttempts())
	}
	expectAttr(t, lastAction(t, host), "state", "1")
	expectVideoStates(t, handle, signaling.VideoEnabled, signaling.VideoPaused)
}

func TestResumeVideoSendFailureRestoresStoppedAndReleases(t *testing.T) {
	client, host, _ := newTestClient()
	host.failSendsFrom(0)
	handle := channelVideoHandle(client)
	registry := client.CallRegistry()
	if !registry.StopLocalVideo(facadeCallID, handle.generation) {
		t.Fatal("stop local video")
	}
	unlock := lockVideo(t, handle)
	transition := registry.ApplyPeerVideoState(facadeCallID, handle.generation, signaling.VideoEnabled)
	unlock()
	if transition.Kind != engine.PeerVideoApplied {
		t.Fatalf("peer enabled = %v", transition.Kind)
	}
	pipe := testVideoPipe()
	if err := handle.ResumeVideo(context.Background(), pipe, pipe); err == nil {
		t.Fatal("a failed re-add must fail")
	}
	if handle.video.currentSink() != nil {
		t.Fatal("the plane is released")
	}
	expectVideoStates(t, handle, signaling.VideoStopped, signaling.VideoEnabled)
	if !sessionIsVideo(t, client) {
		t.Fatal("the peer's direction keeps the call video")
	}
}

func TestStopVideoKeepsTheIncomingSinkAttached(t *testing.T) {
	_, _, handle := sendingHandle(t)
	defer handle.HangupLocal()
	pipe := testVideoPipe()
	if err := handle.StartVideo(context.Background(), pipe, pipe); err != nil {
		t.Fatal(err)
	}
	if err := handle.StopVideo(context.Background()); err != nil {
		t.Fatal(err)
	}
	if handle.video.currentSink() == nil {
		t.Fatal("the remote picture must keep flowing after our camera stops")
	}
}

func TestStopVideoSendsStoppedAndKeepsTheRemoteSink(t *testing.T) {
	client, host, handle := sendingHandle(t)
	ctx := context.Background()
	pipe := testVideoPipe()
	if err := handle.StartVideo(ctx, pipe, pipe); err != nil {
		t.Fatal(err)
	}
	if handle.video.currentSink() == nil {
		t.Fatal("start_video attaches the sink")
	}
	if err := handle.StopVideo(ctx); err != nil {
		t.Fatal(err)
	}
	action := lastAction(t, host)
	if action.Tag != "video" {
		t.Fatalf("action = %s", action.Tag)
	}
	expectAttr(t, action, "state", "6")
	expectNoAttr(t, action, "voip_settings")
	if handle.video.currentSink() == nil {
		t.Fatal("stopping our camera must not drop the peer's picture")
	}
	if handle.video.feedAttached() {
		t.Fatal("stopping our camera must stop the local capture feed")
	}
	if sessionIsVideo(t, client) {
		t.Fatal("stop_video must clear the session's video flag")
	}
	restart := testVideoPipe()
	if err := handle.StartVideo(ctx, restart, restart); err != nil {
		t.Fatal(err)
	}
	if handle.video.currentSink() == nil {
		t.Fatal("restart attaches the sink")
	}
	handle.HangupLocal()
	if handle.video.currentSink() != nil {
		t.Fatal("a restarted video plane must rearm terminal teardown")
	}
}

func TestDormantStopVideoClearsPendingEndpoints(t *testing.T) {
	client, host := backendClient()
	host.tokenless.Store(true)
	own, _ := host.OwnLID()
	device := dormantPeer()
	keys := DirectCallKeys{DeviceKeys: []signaling.OfferDeviceKey{{DeviceJID: device, EncType: "msg", Ciphertext: []byte{1, 2, 3}}}, RingDevices: []types.JID{device}}
	pipe := testVideoPipe()
	handle, err := placeCallPrepared(context.Background(), host, dormantOutgoingCallID, dormantPeer(), own, own, encodedAudioEndpoints(t, media.AudioFormatOpus16kHz60ms), newVideoEndpoints(pipe, pipe), randomCallKey(), keys, host.state.Epoch())
	if err != nil {
		t.Fatal(err)
	}
	handle.client = client
	defer handle.HangupLocal()
	pendingVideo := func() *videoEndpoints {
		pending, ok := host.state.pendingOutgoingIfCurrent(dormantOutgoingCallID, handle.generation)
		if !ok {
			t.Fatal("pending entry")
		}
		return pending.(*pendingOutgoing).currentVideo()
	}
	if pendingVideo() == nil {
		t.Fatal("the dormant call parks its video endpoints")
	}
	if err := handle.StopVideo(context.Background()); err != nil {
		t.Fatalf("dormant downgrade: %v", err)
	}
	if pendingVideo() != nil {
		t.Fatal("relay attach must not resurrect endpoints removed before its ack")
	}
	expectVideoStates(t, handle, signaling.VideoStopped, signaling.VideoEnabled)
	if session, ok := client.CallRegistry().Snapshot(dormantOutgoingCallID); !ok || !session.IsVideo {
		t.Fatal("the peer's direction keeps the call video")
	}
}

func recvControl(t *testing.T, receiver *engine.VideoControlReceiver) engine.VideoControl {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	control, err := receiver.Recv(ctx)
	if err != nil {
		t.Fatal("control expected")
	}
	return control
}

func TestVideoFeedForwardsAndStopsOnEnded(t *testing.T) {
	shared := newVideoShared()
	receivers := shared.takeReceivers()
	pipe := NewVideoPipe(4500, false)
	ended := newEndedFlag()
	shared.attachEndpoints(pipe, pipe, ended)
	if got := recvControl(t, receivers.control); got != engine.SetInputGenerationControl(1) {
		t.Fatalf("control = %+v", got)
	}
	if got := recvControl(t, receivers.control); got != engine.SetTimestampStrideControl(4500) {
		t.Fatalf("control = %+v", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := pipe.SendAccessUnit(ctx, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	got, err := receivers.videoIn.Recv(ctx)
	if err != nil || string(got) != string([]byte{1, 2, 3}) {
		t.Fatalf("AU must be forwarded: %v %v", got, err)
	}
	ended.notify()
	time.Sleep(10 * time.Millisecond)
	if err := pipe.SendAccessUnit(ctx, []byte{9, 9, 9}); err != nil {
		t.Fatal("source still open")
	}
	after, cancelAfter := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancelAfter()
	if _, err := receivers.videoIn.Recv(after); err == nil {
		t.Fatal("an AU sent after ended must not be forwarded")
	}
}

func TestTimedVideoFeedForwardsCaptureTimestamp(t *testing.T) {
	shared := newVideoShared()
	receivers := shared.takeReceivers()
	pipe := NewVideoPipe(6000, true)
	shared.attachEndpoints(pipe, pipe, newEndedFlag())
	if got := recvControl(t, receivers.control); got != engine.SetInputGenerationControl(1) {
		t.Fatalf("control = %+v", got)
	}
	if got := recvControl(t, receivers.control); got != engine.SetTimestampStrideControl(6000) {
		t.Fatalf("control = %+v", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	capturedAt := time.Now()
	if err := pipe.SendTimedAccessUnit(ctx, engine.TimedVideoFrame{Data: []byte{1, 2, 3}, Timestamp: 12_000, CapturedAt: capturedAt}); err != nil {
		t.Fatal(err)
	}
	forwarded, err := receivers.timedVideoIn.Recv(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(forwarded.Data) != string([]byte{1, 2, 3}) || forwarded.Timestamp != 12_000 || forwarded.Generation != 1 || !forwarded.CapturedAt.Equal(capturedAt) {
		t.Fatalf("forwarded = %+v", forwarded)
	}
}

func TestLegacyVideoReattachKeepsNewFirstAUBeforeDisableIsConsumed(t *testing.T) {
	shared := newVideoShared()
	receivers := shared.takeReceivers()
	old := NewVideoPipe(6000, false)
	replacement := NewVideoPipe(6000, false)
	ended := newEndedFlag()
	shared.attachEndpoints(old, old, ended)
	if got := recvControl(t, receivers.control); got != engine.SetInputGenerationControl(1) {
		t.Fatalf("control = %+v", got)
	}
	if got := recvControl(t, receivers.control); got != engine.SetTimestampStrideControl(6000) {
		t.Fatalf("control = %+v", got)
	}
	shared.attachEndpoints(replacement, replacement, ended)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := replacement.SendAccessUnit(ctx, []byte{7, 7, 7}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []engine.VideoControl{engine.SimpleVideoControl(engine.VideoControlDisableKeepLegacy), engine.SetInputGenerationControl(2), engine.SetTimestampStrideControl(6000)} {
		if got := recvControl(t, receivers.control); got != want {
			t.Fatalf("control = %+v, want %+v", got, want)
		}
	}
	got, err := receivers.videoIn.Recv(ctx)
	if err != nil || string(got) != string([]byte{7, 7, 7}) {
		t.Fatalf("new AU must not be drained: %v %v", got, err)
	}
}

func TestFeedSwapDoesNotAbortWhileHoldingTheFeedLock(t *testing.T) {
	shared := newVideoShared()
	shared.takeReceivers()
	pipe := testVideoPipe()
	ended := newEndedFlag()
	done := make(chan struct{})
	go func() {
		shared.attachEndpoints(pipe, pipe, ended)
		shared.attachEndpoints(pipe, pipe, ended)
		shared.detachEndpoints()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("attach/detach must not hold the feed lock while aborting the old feed")
	}
	if shared.feedAttached() {
		t.Fatal("detach releases the feed")
	}
}

func TestVideoSharedSecondTakeYieldsClosedChannels(t *testing.T) {
	shared := newVideoShared()
	shared.takeReceivers()
	second := shared.takeReceivers()
	if _, err := second.videoIn.TryRecv(); !errors.Is(err, engine.ErrMailboxClosed) {
		t.Fatalf("video in = %v", err)
	}
	if !second.control.IsClosed() {
		t.Fatal("control must be closed")
	}
}

func TestVideoControlQueuePreservesStateAndCoalescesOrientation(t *testing.T) {
	shared := newVideoShared()
	receivers := shared.takeReceivers()
	shared.sendControl(engine.SimpleVideoControl(engine.VideoControlDisable))
	for orientation := range 100 {
		shared.sendControl(engine.SetOrientationControl(uint8(orientation % 4)))
	}
	shared.sendControl(engine.SimpleVideoControl(engine.VideoControlEnable))
	for _, want := range []engine.VideoControl{engine.SimpleVideoControl(engine.VideoControlDisable), engine.SimpleVideoControl(engine.VideoControlEnable), engine.SetOrientationControl(3)} {
		got, err := receivers.control.TryRecv()
		if err != nil || got != want {
			t.Fatalf("control = %+v %v, want %+v", got, err, want)
		}
	}
	if _, err := receivers.control.TryRecv(); err == nil {
		t.Fatal("the queue is drained")
	}
}
