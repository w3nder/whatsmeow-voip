package voip

import (
	"context"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/store"
)

func newWhatsmeowTestHost() (*whatsmeow.Client, *WhatsmeowHost) {
	wa := whatsmeow.NewClient(&store.Device{}, nil)
	return wa, NewWhatsmeowHost(wa, nil)
}

func TestAckRegistrationIsImmediateAndCancelledFutureReleasesIt(t *testing.T) {
	_, host := newWhatsmeowTestHost()
	first, err := host.WatchAck("DIRECT-WAITER")
	if err != nil {
		t.Fatalf("reserve waiter: %v", err)
	}
	if _, err := host.WatchAck("DIRECT-WAITER"); err == nil {
		t.Fatal("a reserved id cannot be registered twice")
	}
	first.Release()
	second, err := host.WatchAck("DIRECT-WAITER")
	if err != nil {
		t.Fatalf("release on cancellation: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := second.Wait(ctx); err == nil {
		t.Fatal("a cancelled wait reports cancellation")
	}
	third, err := host.WatchAck("DIRECT-WAITER")
	if err != nil {
		t.Fatalf("a cancelled wait releases its id: %v", err)
	}
	third.Release()
}

func TestAckErrorMetadataSurvivesHostCorrelationWithoutQueryCoercion(t *testing.T) {
	wa, host := newWhatsmeowTestHost()
	ack := &waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"id": "DIRECT-ERROR", "class": "call", "type": "offer", "error": "synthetic-error", "code": "503"}}
	waiting, err := host.WatchAck("DIRECT-ERROR")
	if err != nil {
		t.Fatalf("reserve before receipt: %v", err)
	}
	if !wa.DangerousInternals().ReceiveResponse(context.Background(), ack) {
		t.Fatal("the host must correlate the ack")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	received, err := waiting.Wait(ctx)
	if err != nil {
		t.Fatalf("raw ack remains a successful host result: %v", err)
	}
	if received.Tag != "ack" || received.Attrs["error"] != "synthetic-error" || received.Attrs["code"] != "503" {
		t.Fatalf("received %+v", received)
	}
	again, err := host.WatchAck("DIRECT-ERROR")
	if err != nil {
		t.Fatalf("a delivered ack releases its id: %v", err)
	}
	again.Release()
}

func TestNativeAndHostPathsShareTheSameRegistryAndTransitionLane(t *testing.T) {
	wa, _ := newWhatsmeowTestHost()
	client, err := NewWhatsmeowClient(wa, WhatsmeowOptions{})
	if err != nil {
		t.Fatal(err)
	}
	host := client.host
	if host.CallState().Registry() != client.CallRegistry() {
		t.Fatal("native and host paths must share one registry")
	}
	if host.CallState().Transition("DIRECT-LANE") != client.AnswerTransitionLock("DIRECT-LANE") {
		t.Fatal("native and host paths must share one transition lane")
	}
}

func TestInstallCallHookRefusesANilClient(t *testing.T) {
	if err := InstallCallHook(nil, func(context.Context, *waBinary.Node) bool { return false }); err != ErrNilWhatsmeowClient {
		t.Fatalf("err = %v", err)
	}
	wa, _ := newWhatsmeowTestHost()
	if err := InstallCallHook(wa, func(context.Context, *waBinary.Node) bool { return false }); err != nil {
		t.Fatalf("install before connect: %v", err)
	}
}

func TestAckReleaseRacingDeliveryNeverPanicsOrLeaksTheID(t *testing.T) {
	wa, host := newWhatsmeowTestHost()
	internals := wa.DangerousInternals()
	for i := 0; i < 500; i++ {
		id := "DIRECT-RACE"
		waiting, err := host.WatchAck(id)
		if err != nil {
			t.Fatalf("iteration %d: %v", i, err)
		}
		done := make(chan struct{})
		go func() {
			internals.ReceiveResponse(context.Background(), &waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"id": id, "class": "call"}})
			close(done)
		}()
		waiting.Release()
		<-done
	}
	waiting, err := host.WatchAck("DIRECT-LATE")
	if err != nil {
		t.Fatal(err)
	}
	waiting.Release()
	if !internals.ReceiveResponse(context.Background(), &waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"id": "DIRECT-LATE"}}) {
		t.Fatal("a late ack for a released waiter is absorbed by its abandoned buffered channel")
	}
	again, err := host.WatchAck("DIRECT-LATE")
	if err != nil {
		t.Fatal(err)
	}
	if !internals.ReceiveResponse(context.Background(), &waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"id": "DIRECT-LATE"}}) {
		t.Fatal("re-registration must correlate")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if node, err := again.Wait(ctx); err != nil || node.Attrs["id"] != "DIRECT-LATE" {
		t.Fatalf("node %v err %v", node, err)
	}
}
