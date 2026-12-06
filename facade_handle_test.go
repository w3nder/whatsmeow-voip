package voip

import (
	"context"
	"errors"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func placeTestCall(t *testing.T) (*facadeHost, *Client, *CallHandle) {
	t.Helper()
	host := newFacadeHost()
	client := NewClient(host, ClientOptions{})
	handle, err := client.CallDirect(context.Background(), facadePeerLID(), facadeTestOptions())
	if err != nil {
		t.Fatalf("CallDirect: %v", err)
	}
	return host, client, handle
}

func TestOutgoingCallSendsOfferAndRegistersCalling(t *testing.T) {
	host, _, handle := placeTestCall(t)
	offers := host.sentWithChild("offer")
	if len(offers) != 1 {
		t.Fatalf("expected one offer, got %d", len(offers))
	}
	phase, ok := handle.Phase()
	if !ok || phase != signaling.CallPhaseCalling {
		t.Fatalf("phase = %v %v", phase, ok)
	}
	if handle.PeerJID() != facadePeerLID() {
		t.Fatalf("peer = %v", handle.PeerJID())
	}
	if handle.CallCreator() != facadeOwnLID() {
		t.Fatalf("creator = %v", handle.CallCreator())
	}
	if len(handle.CallID()) != 32 || handle.CallID()[:2] != "00" {
		t.Fatalf("call id %q", handle.CallID())
	}
	if handle.TakeEvents() == nil || handle.TakeEvents() != nil {
		t.Fatal("events must be taken exactly once")
	}
	if handle.MediaConnected() {
		t.Fatal("a dormant call is not media connected")
	}
}

func TestOutgoingCallRejectsNonUserTargets(t *testing.T) {
	host := newFacadeHost()
	client := NewClient(host, ClientOptions{})
	_, err := client.CallDirect(context.Background(), types.NewJID("123", types.GroupServer), facadeTestOptions())
	if err == nil || err.Error() != "media offer error: direct calls require a PN or LID user JID" {
		t.Fatalf("err = %v", err)
	}
	if _, err := client.CallDirect(context.Background(), facadePeerLID(), CallOptions{}); !errors.Is(err, ErrMissingAudio) {
		t.Fatalf("missing audio err = %v", err)
	}
	if len(host.sentNodes()) != 0 {
		t.Fatal("rejected calls must not send")
	}
}

func TestOutgoingCallRejectsZeroStrideVideo(t *testing.T) {
	host := newFacadeHost()
	client := NewClient(host, ClientOptions{})
	opts := facadeTestOptions()
	pipe := NewVideoPipe(0, false)
	opts.VideoSource, opts.VideoSink = pipe, pipe
	_, err := client.CallDirect(context.Background(), facadePeerLID(), opts)
	if err == nil || err.Error() != "media offer error: video RTP timestamp stride must be non-zero" {
		t.Fatalf("err = %v", err)
	}
}

func TestOfferSendFailureUnregistersTheCall(t *testing.T) {
	host := newFacadeHost()
	host.sendErr = errors.New("socket closed")
	client := NewClient(host, ClientOptions{})
	_, err := client.CallDirect(context.Background(), facadePeerLID(), facadeTestOptions())
	if err == nil {
		t.Fatal("expected send failure")
	}
	if host.state.Registry().ActiveCount() != 0 || host.state.PendingOutgoingLen() != 0 {
		t.Fatal("a failed offer must leave nothing registered")
	}
	if len(host.pendingAckIDs()) != 0 {
		t.Fatal("the offer ack waiter must be released")
	}
}

func TestHangupLocalEndsTheHandleWithoutSignaling(t *testing.T) {
	host, _, handle := placeTestCall(t)
	before := len(host.sentNodes())
	handle.HangupLocal()
	select {
	case <-handle.Ended():
	case <-time.After(time.Second):
		t.Fatal("hangup must end the handle")
	}
	if len(host.sentNodes()) != before {
		t.Fatal("local hangup must not signal")
	}
	if err := handle.SendReaction("x"); err == nil || err.Error() != "media offer error: call no longer active" {
		t.Fatalf("err = %v", err)
	}
	if term := handle.Terminate(context.Background()); term.Kind != CallTerminationAlreadyEnded {
		t.Fatalf("terminate after hangup = %+v", term)
	}
}

func TestTerminateNotifiesTheRingDevices(t *testing.T) {
	host, _, handle := placeTestCall(t)
	term := handle.Terminate(context.Background())
	if !term.PeerNotified() {
		t.Fatalf("termination = %+v", term)
	}
	terminates := host.sentWithChild("terminate")
	if len(terminates) != 1 {
		t.Fatalf("expected one terminate, got %d", len(terminates))
	}
	device := facadePeerLID()
	device.Device = 1
	if to, _ := terminates[0].Attrs["to"].(types.JID); to != device {
		t.Fatalf("terminate to %v", terminates[0].Attrs["to"])
	}
	if err := handle.WaitEnded(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := handle.Phase(); ok {
		t.Fatal("terminated call must be unregistered")
	}
}

func TestOfferAckWithoutRelayFailsThePendingCall(t *testing.T) {
	host, _, handle := placeTestCall(t)
	var id string
	for _, node := range host.sentWithChild("offer") {
		id, _ = node.Attrs["id"].(string)
	}
	deadline := time.Now().Add(time.Second)
	for !host.deliverAck(id, &waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"error": "404"}}) {
		if time.Now().After(deadline) {
			t.Fatal("offer ack was never watched")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-handle.Ended():
	case <-time.After(2 * time.Second):
		t.Fatal("a rejected offer must end the call")
	}
	if host.state.PendingOutgoingLen() != 0 {
		t.Fatal("pending outgoing must be drained")
	}
}

func TestGroupControlsRequireAGroupCall(t *testing.T) {
	_, _, handle := placeTestCall(t)
	if err := handle.SendReaction("👍"); err == nil || err.Error() != "media offer error: group app-data stream is unavailable" {
		t.Fatalf("err = %v", err)
	}
	if err := handle.RingParticipant(context.Background(), facadePeerLID()); err == nil || err.Error() != "media offer error: ring target does not belong to an authoritative group roster" {
		t.Fatalf("ring err = %v", err)
	}
}

func TestVideoOrientationIsBoundedAndStoredSilentlyWhileNotSending(t *testing.T) {
	host, _, handle := placeTestCall(t)
	if err := handle.SetVideoOrientation(context.Background(), 4); err == nil {
		t.Fatal("orientation 4 must be refused")
	}
	before := len(host.sentNodes())
	if err := handle.SetVideoOrientation(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	if handle.localVideoOrientation() != 2 {
		t.Fatal("orientation was not stored")
	}
	if len(host.sentNodes()) != before {
		t.Fatal("orientation must not be announced while video is off")
	}
}

func TestSetMutedWithoutAnsweringDeviceOnlyFlipsTheLocalFlag(t *testing.T) {
	host, _, handle := placeTestCall(t)
	before := len(host.sentNodes())
	if err := handle.SetMuted(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if !handle.IsMuted() || len(host.sentNodes()) != before {
		t.Fatal("muting before an answer is local only")
	}
}

func TestStartVideoNeedsANativeClient(t *testing.T) {
	host := newFacadeHost()
	handle, err := CallDirectHost(context.Background(), host, facadePeerLID(), facadeTestOptions())
	if err != nil {
		t.Fatal(err)
	}
	pipe := NewVideoPipe(3000, false)
	if err := handle.StartVideo(context.Background(), pipe, pipe); err == nil || err.Error() != "media offer error: operation requires native group/video call control" {
		t.Fatalf("err = %v", err)
	}
}

func TestStartVideoSendsAnUpgradeRequest(t *testing.T) {
	host, _, handle := placeTestCall(t)
	pipe := NewVideoPipe(3000, false)
	if err := handle.StartVideo(context.Background(), pipe, pipe); err != nil {
		t.Fatal(err)
	}
	videos := host.sentWithChild("video")
	if len(videos) != 1 {
		t.Fatalf("expected one video state, got %d", len(videos))
	}
	video, _ := videos[0].GetOptionalChildByTag("video")
	if video.Attrs["state"] != "11" || video.Attrs["dec"] != VideoDecRequest {
		t.Fatalf("video attrs %v", video.Attrs)
	}
	if err := handle.StartVideo(context.Background(), pipe, pipe); err == nil {
		t.Fatal("a second upgrade must be refused while one is outstanding")
	}
	if err := handle.StopVideo(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCancelledAnswerStartOnlyUnregistersLocally(t *testing.T) {
	host := newFacadeHost()
	registry := host.state.Registry()
	session := signaling.NewIncomingCallSession("CANCEL-1", facadePeerLID(), facadePeerLID())
	generation := registry.Insert(session)
	media := registry.MediaSession("CANCEL-1", generation)
	events := media.Subscribe()
	cancelStartRegistration(registry, "CANCEL-1", generation)
	if registry.IsCurrent("CANCEL-1", generation) {
		t.Fatal("registration must be removed")
	}
	event, err := events.TryRecv()
	if err != nil {
		t.Fatal(err)
	}
	failed, ok := event.(engine.MediaSetupFailedEvent)
	if !ok || failed.Reason != cancelledStartReason {
		t.Fatalf("event = %#v", event)
	}
	if len(host.sentNodes()) != 0 {
		t.Fatal("cancelling a start must not signal")
	}
}
