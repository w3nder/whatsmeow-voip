package voip

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/w3nder/whatsmeow-voip/engine"
)

func waitEndedTwice(t *testing.T, handle *CallHandle) {
	t.Helper()
	for range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err := handle.WaitEnded(ctx)
		cancel()
		if err != nil {
			t.Fatalf("wait ended: %v", err)
		}
	}
}

func dormantEventsCall(t *testing.T) (*Client, *fakeHost, *CallHandle, weak.Pointer[Client]) {
	t.Helper()
	client, host := backendClient()
	return client, host, placeDormantOutgoing(t, client), weak.Make(client)
}

func TestLiveClonesShareAcquisitionAndReceiverDoesNotRetainClient(t *testing.T) {
	client, host, call, retained := dormantEventsCall(t)
	clone := call
	events := call.TakeEvents()
	if events == nil {
		t.Fatal("first owner")
	}
	if clone.TakeEvents() != nil {
		t.Fatal("clones share one acquisition")
	}
	if _, ok := client.CallRegistry().Snapshot(clone.CallID()); !ok {
		t.Fatal("acquiring events does not hang up")
	}
	clone.HangupLocal()
	waitEndedTwice(t, clone)
	Disconnect(host)
	if clone.TakeEvents() != nil {
		t.Fatal("ending does not restore ownership")
	}
	client, host, call, clone = nil, nil, nil, nil
	deadline := time.Now().Add(time.Second)
	for retained.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatal("the independently owned receiver keeps the client alive")
		}
		runtime.GC()
		time.Sleep(time.Millisecond)
	}
	runtime.KeepAlive(events)
}

func TestShutdownBeforeFirstAcquisitionPreservesStickyCompletion(t *testing.T) {
	_, host, call, _ := dormantEventsCall(t)
	Disconnect(host)
	events := call.TakeEvents()
	if events == nil {
		t.Fatal("ending does not consume acquisition")
	}
	waitEndedTwice(t, call)
	if call.TakeEvents() != nil {
		t.Fatal("acquisition is single")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for range events.All(ctx) {
	}
	if ctx.Err() != nil {
		t.Fatal("the stream ends once the call ended")
	}
	if _, err := events.Recv(context.Background()); !errors.Is(err, engine.ErrMailboxClosed) {
		t.Fatalf("recv after end = %v", err)
	}
}
