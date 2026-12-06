package voip

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

const invitedCallID = "INVITED-CALL"

type invitedFixture struct {
	client     *Client
	host       *fakeHost
	incoming   *signaling.IncomingCall
	generation uint64
}

func invitedCreator() types.JID { return lidJID("200002", 1) }

func newInvitedFixture(t *testing.T, relay bool, mediaKind string) *invitedFixture {
	t.Helper()
	host, _ := fakeBackendHost()
	return newInvitedFixtureOn(t, host, host, relay, mediaKind)
}

func newInvitedFixtureOn(t *testing.T, host *fakeHost, clientHost NativeCallHost, relay bool, mediaKind string) *invitedFixture {
	t.Helper()
	client := NewClient(clientHost, ClientOptions{})
	creator := invitedCreator()
	ts := time.Unix(1_700_000_000, 0)
	group := groupSnapshot(invitedCallID, creator, 15, mediaKind)
	if relay {
		group.Relay = sampleGroupRelay(1)
	}
	incoming := &signaling.IncomingCall{
		From:      creator,
		StanzaID:  "INVITE-STANZA",
		Timestamp: &ts,
		Action:    signaling.OfferAction{CallRef: signaling.CallRef{CallID: invitedCallID, CallCreator: creator}, Joinable: true},
		Group:     cloneGroupUpdate(&group),
	}
	session := signaling.NewIncomingCallSession(invitedCallID, creator, creator)
	session.Group = cloneGroupUpdate(&group)
	generation, ok, applied := client.CallRegistry().InsertRingingGroupIfInactive(session)
	if !ok || applied != signaling.GroupStateApplied {
		t.Fatalf("ringing generation = %v %v", ok, applied)
	}
	incoming.SetRingingGeneration(generation)
	return &invitedFixture{client: client, host: host, incoming: incoming, generation: generation}
}

func (f *invitedFixture) start(ctx context.Context) (<-chan acceptResult, chan struct{}) {
	return acceptAsync(ctx, f.client, f.incoming, encodedAcceptOptions(media.AudioFormatMLOW16kHz60ms))
}

const invitedFrameDeadline = 2 * time.Second

func waitSentFrames(host *fakeHost, count int, within time.Duration) error {
	deadline := time.Now().Add(within)
	for len(host.sentNodes()) < count {
		if time.Now().After(deadline) {
			return fmt.Errorf("expected %d complete wire frames, have %d", count, len(host.sentNodes()))
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}

func (f *invitedFixture) waitFrames(t *testing.T, count int) {
	t.Helper()
	if err := waitSentFrames(f.host, count, invitedFrameDeadline); err != nil {
		t.Fatal(err)
	}
}

func (f *invitedFixture) actions(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, node := range f.host.sentNodes() {
		if node.Tag != "call" {
			t.Fatalf("sent %s", node.Tag)
		}
		if to, _ := node.Attrs["to"].(types.JID); to.String() != invitedCallID+"@call" {
			t.Fatalf("addressed to %v", node.Attrs["to"])
		}
		out = append(out, actionTag(node))
	}
	return out
}

func (f *invitedFixture) expectActions(t *testing.T, want ...string) {
	t.Helper()
	if got := f.actions(t); !slices.Equal(got, want) {
		t.Fatalf("actions = %v, want %v", got, want)
	}
}

func (f *invitedFixture) supplyRelay(t *testing.T, mediaKind string) {
	t.Helper()
	update := cloneGroupUpdate(f.incoming.Group)
	update.TransactionID = 13
	update.Media = mediaKind
	update.Relay = sampleGroupRelay(1)
	if applied := f.client.CallRegistry().ApplyGroupUpdateIfCurrent(*update, f.generation); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
}

func (f *invitedFixture) expectReaped(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, ok := f.client.CallRegistry().GenerationOf(invitedCallID); !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the owned generation must be reaped")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestMissingFramesFailWithoutAdvancingPausedProtocolTime(t *testing.T) {
	protocolStart := time.Unix(1_700_000_000, 0)
	host, _ := fakeBackendHost()
	client := NewClient(host, ClientOptions{Now: func() time.Time { return protocolStart }})
	if err := waitSentFrames(host, 1, 20*time.Millisecond); err == nil {
		t.Fatal("missing frames must fail their fixed deadline")
	}
	if len(host.sentNodes()) != 0 {
		t.Fatal("waiting for frames must not produce any")
	}
	if !client.now().Equal(protocolStart) {
		t.Fatal("waiting for frames must not advance protocol time")
	}
}

func TestInvitationSuccessSendsExactlyOneAnswerPairWithOrWithoutInitialRelay(t *testing.T) {
	for _, relay := range []bool{false, true} {
		f := newInvitedFixture(t, relay, "audio")
		out, done := f.start(context.Background())
		f.waitFrames(t, 2)
		if !relay {
			select {
			case <-done:
				t.Fatal("relay-less setup must still wait after accepting")
			default:
			}
			f.supplyRelay(t, "audio")
		}
		result := awaitAccept(t, out)
		if result.err != nil {
			t.Fatalf("successful fake media join: %v", result.err)
		}
		f.expectActions(t, "preaccept", "accept")
		if current, ok := f.client.CallRegistry().GenerationOf(invitedCallID); !ok || current != f.generation {
			t.Fatal("the ringing generation is the one that joined")
		}
		result.handle.HangupLocal()
	}
}

func TestInvitationRelayTimeoutTerminatesAndReapsTheOwnedGeneration(t *testing.T) {
	f := newInvitedFixture(t, false, "audio")
	f.client.relayAckTimeout = 100 * time.Millisecond
	out, done := f.start(context.Background())
	f.waitFrames(t, 2)
	select {
	case <-done:
		t.Fatal("setup waits for the relay")
	default:
	}
	if result := awaitAccept(t, out); !errors.Is(result.err, ErrResponseTimeout) {
		t.Fatalf("err = %v", result.err)
	}
	f.waitFrames(t, 3)
	f.expectActions(t, "preaccept", "accept", "terminate")
	f.expectReaped(t)
	if _, ok := f.client.CallRegistry().RingingGroupGeneration(invitedCallID, invitedCreator()); ok {
		t.Fatal("no ringing generation survives")
	}
}

func TestInvitationCancellationDuringRelayWaitTerminatesAndReaps(t *testing.T) {
	f := newInvitedFixture(t, false, "audio")
	ctx, cancel := context.WithCancel(context.Background())
	out, _ := f.start(ctx)
	f.waitFrames(t, 2)
	cancel()
	if result := awaitAccept(t, out); !errors.Is(result.err, context.Canceled) {
		t.Fatalf("err = %v", result.err)
	}
	f.waitFrames(t, 3)
	f.expectActions(t, "preaccept", "accept", "terminate")
	f.expectReaped(t)
}

func TestInvitationKnownMediaMismatchEmitsNoResponse(t *testing.T) {
	f := newInvitedFixture(t, false, "video")
	out, _ := f.start(context.Background())
	if result := awaitAccept(t, out); !isResponseError(result.err, "group offer signaling and roster media modes differ") {
		t.Fatalf("err = %v", result.err)
	}
	if len(f.host.sentNodes()) != 0 {
		t.Fatal("a known mismatch sends nothing")
	}
	if ringing, ok := f.client.CallRegistry().RingingGroupGeneration(invitedCallID, invitedCreator()); !ok || ringing != f.generation {
		t.Fatal("the ringing generation stays available")
	}
}

func TestInvitationConcurrentStartsClaimTheRingingGenerationOnce(t *testing.T) {
	f := newInvitedFixture(t, false, "audio")
	first, _ := f.start(context.Background())
	f.waitFrames(t, 2)
	second, _ := f.start(context.Background())
	select {
	case result := <-second:
		if !errors.Is(result.err, ErrCallEndedDuringSetup) {
			t.Fatalf("err = %v", result.err)
		}
	case <-time.After(time.Second):
		t.Fatal("second start refuses promptly")
	}
	f.expectActions(t, "preaccept", "accept")
	f.supplyRelay(t, "audio")
	result := awaitAccept(t, first)
	if result.err != nil {
		t.Fatalf("first start owns setup: %v", result.err)
	}
	f.expectActions(t, "preaccept", "accept")
	result.handle.HangupLocal()
}

func TestInvitationCleanupCannotTerminateASameIDReplacement(t *testing.T) {
	f := newInvitedFixture(t, false, "audio")
	out, _ := f.start(context.Background())
	f.waitFrames(t, 2)
	registry := f.client.CallRegistry()
	unlock, err := f.client.LockAnswerTransition(context.Background(), invitedCallID)
	if err != nil {
		t.Fatal(err)
	}
	if !registry.RemoveIfCurrent(invitedCallID, f.generation) {
		unlock()
		t.Fatal("remove")
	}
	session := signaling.NewIncomingCallSession(invitedCallID, f.incoming.From, invitedCreator())
	session.Group = cloneGroupUpdate(f.incoming.Group)
	replacement, ok, _ := registry.InsertRingingGroupIfInactive(session)
	unlock()
	if !ok || replacement == f.generation {
		t.Fatal("replacement")
	}
	if result := awaitAccept(t, out); !errors.Is(result.err, ErrCallEndedDuringSetup) {
		t.Fatalf("err = %v", result.err)
	}
	if current, ok := registry.GenerationOf(invitedCallID); !ok || current != replacement {
		t.Fatal("the replacement stays current")
	}
	f.expectActions(t, "preaccept", "accept")
}

func TestInvitationMediaChangeWhileWaitingIsRevalidatedAndTerminated(t *testing.T) {
	f := newInvitedFixture(t, false, "audio")
	out, _ := f.start(context.Background())
	f.waitFrames(t, 2)
	changed := cloneGroupUpdate(f.incoming.Group)
	changed.TransactionID = 16
	changed.Media = "video"
	if applied := f.client.CallRegistry().ApplyGroupUpdateIfCurrent(*changed, f.generation); applied != signaling.GroupStateApplied {
		t.Fatalf("apply = %v", applied)
	}
	f.supplyRelay(t, "audio")
	var callErr *CallError
	if result := awaitAccept(t, out); !errors.As(result.err, &callErr) || callErr.Kind != CallErrorResponse {
		t.Fatalf("err = %v", result.err)
	}
	f.waitFrames(t, 3)
	f.expectActions(t, "preaccept", "accept", "terminate")
	f.expectReaped(t)
}

type ownedWriteHost struct {
	*fakeHost
	gate    int64
	attempt atomic.Int64
	entered chan struct{}
	release chan struct{}
}

func (h *ownedWriteHost) SendNode(_ context.Context, node waBinary.Node) error {
	if h.attempt.Add(1)-1 == h.gate {
		h.entered <- struct{}{}
		<-h.release
	}
	return h.fakeHost.SendNode(context.Background(), node)
}

func TestInvitationCancellationDuringEachEarlyWriteKeepsCleanupOwnership(t *testing.T) {
	for _, gate := range []int64{0, 1} {
		host, _ := fakeBackendHost()
		owned := &ownedWriteHost{fakeHost: host, gate: gate, entered: make(chan struct{}, 1), release: make(chan struct{}, 1)}
		f := newInvitedFixtureOn(t, host, owned, false, "audio")
		ctx, cancel := context.WithCancel(context.Background())
		out, _ := f.start(ctx)
		select {
		case <-owned.entered:
		case <-time.After(time.Second):
			t.Fatal("early write entered before deadline")
		}
		cancel()
		owned.release <- struct{}{}
		if result := awaitAccept(t, out); result.err == nil {
			result.handle.HangupLocal()
			t.Fatal("a cancelled start must not hand out a handle")
		}
		f.waitFrames(t, int(gate)+2)
		want := []string{"preaccept", "terminate"}
		if gate == 1 {
			want = []string{"preaccept", "accept", "terminate"}
		}
		f.expectActions(t, want...)
		f.expectReaped(t)
	}
}

func TestInvitationRelayArrivingBeforeClaimDoesNotAcceptBeforeValidation(t *testing.T) {
	f := newInvitedFixture(t, false, "audio")
	unlock, err := f.client.LockAnswerTransition(context.Background(), invitedCallID)
	if err != nil {
		t.Fatal(err)
	}
	out, done := f.start(context.Background())
	time.Sleep(20 * time.Millisecond)
	select {
	case <-done:
		unlock()
		t.Fatal("setup blocked on held claim lane")
	default:
	}
	f.supplyRelay(t, "audio")
	f.host.noOwnLID.Store(true)
	unlock()
	if result := awaitAccept(t, out); !isMediaError(result.err, "no own LID") {
		t.Fatalf("known context failure must be validated before acceptance: %v", result.err)
	}
	f.expectActions(t, "preaccept", "terminate")
	f.expectReaped(t)
}

type failedAcceptWriteHost struct {
	*fakeHost
	attempt atomic.Int64
	broken  atomic.Bool
}

func (h *failedAcceptWriteHost) SendNode(ctx context.Context, node waBinary.Node) error {
	if h.attempt.Add(1)-1 == 1 {
		h.broken.Store(true)
	}
	if h.broken.Load() {
		return errors.New("injected accept write failure")
	}
	return h.fakeHost.SendNode(ctx, node)
}

func TestInvitationAcceptWriteFailureStillOwnsTerminalCleanup(t *testing.T) {
	host, _ := fakeBackendHost()
	failing := &failedAcceptWriteHost{fakeHost: host}
	f := newInvitedFixtureOn(t, host, failing, false, "audio")
	out, _ := f.start(context.Background())
	var callErr *CallError
	if result := awaitAccept(t, out); !errors.As(result.err, &callErr) || callErr.Kind != CallErrorSend {
		t.Fatalf("err = %v", result.err)
	}
	f.expectActions(t, "preaccept")
	f.expectReaped(t)
}
