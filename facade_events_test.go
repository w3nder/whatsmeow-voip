package voip

import (
	"context"
	"errors"
	"iter"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/w3nder/whatsmeow-voip/engine"
)

func eventOwnershipHandle() (*CallHandle, *engine.Mailbox[engine.MediaEvent]) {
	mailbox := engine.NewBoundedMailbox[engine.MediaEvent](8)
	return &CallHandle{
		callID:      "CALL-EVENT-OWNERSHIP",
		generation:  1,
		peerJID:     lidJID("123456", 0),
		callCreator: lidJID("654321", 0),
		registry:    engine.NewCallRegistry(),
		muted:       &atomic.Bool{},
		video:       newVideoShared(),
		events:      mailbox,
		ended:       newEndedFlag(),
	}, mailbox
}

func isRelayAllocated(evt engine.MediaEvent) bool {
	_, ok := evt.(engine.RelayAllocatedEvent)
	return ok
}

func TestConcurrentHandleClonesAcquireOnlyOneReceiver(t *testing.T) {
	handle, sender := eventOwnershipHandle()
	if err := sender.TrySend(engine.RelayAllocatedEvent{}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	receivers := make(chan *CallEvents, 8)
	for range 8 {
		clone := handle
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if events := clone.TakeEvents(); events != nil {
				receivers <- events
			}
		}()
	}
	close(start)
	wg.Wait()
	close(receivers)
	var taken []*CallEvents
	for events := range receivers {
		taken = append(taken, events)
	}
	if len(taken) != 1 {
		t.Fatalf("receivers = %d", len(taken))
	}
	if evt, err := taken[0].TryRecv(); err != nil || !isRelayAllocated(evt) {
		t.Fatalf("event = %#v %v", evt, err)
	}
	if handle.TakeEvents() != nil {
		t.Fatal("second acquisition succeeded")
	}
}

func TestDropDoesNotRestoreAcquisitionOrRetainHiddenReceiver(t *testing.T) {
	handle, _ := eventOwnershipHandle()
	clone := handle
	if handle.TakeEvents() == nil {
		t.Fatal("first acquisition failed")
	}
	runtime.GC()
	if handle.TakeEvents() != nil || clone.TakeEvents() != nil {
		t.Fatal("acquisition restored")
	}
	handle.eventsMu.Lock()
	hidden := handle.events
	handle.eventsMu.Unlock()
	if hidden != nil {
		t.Fatal("handles retain no hidden receiver after take")
	}
	if handle.ended.isDone() {
		t.Fatal("receiver Drop is not hangup")
	}
}

func TestStreamAndRecvShareOrderAndDrainBeforeClosed(t *testing.T) {
	handle, sender := eventOwnershipHandle()
	events := handle.TakeEvents()
	if _, err := events.TryRecv(); !errors.Is(err, engine.ErrMailboxEmpty) {
		t.Fatalf("pending stream = %v", err)
	}
	next, stop := iter.Pull(events.All(context.Background()))
	defer stop()
	if err := sender.TrySend(engine.RelayAllocatedEvent{}); err != nil {
		t.Fatal(err)
	}
	if err := sender.TrySend(engine.MediaSetupFailedEvent{Reason: "synthetic"}); err != nil {
		t.Fatal(err)
	}
	sender.Close()
	if evt, ok := next(); !ok || !isRelayAllocated(evt) {
		t.Fatalf("stream = %#v %v", evt, ok)
	}
	if evt, err := events.Recv(context.Background()); err != nil {
		t.Fatalf("recv: %v", err)
	} else if failed, ok := evt.(engine.MediaSetupFailedEvent); !ok || failed.Reason != "synthetic" {
		t.Fatalf("recv = %#v", evt)
	}
	if _, ok := next(); ok {
		t.Fatal("stream continued after close")
	}
	if _, err := events.Recv(context.Background()); !errors.Is(err, engine.ErrMailboxClosed) {
		t.Fatalf("recv after close = %v", err)
	}
	if _, ok := next(); ok {
		t.Fatal("stream resumed after close")
	}
	if handle.TakeEvents() != nil {
		t.Fatal("acquisition restored")
	}
}

func TestCancelledRecvDoesNotRestoreAcquisition(t *testing.T) {
	handle, sender := eventOwnershipHandle()
	receiver := handle.TakeEvents()
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if _, err := receiver.Recv(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("recv = %v", err)
	}
	if handle.TakeEvents() != nil {
		t.Fatal("cancelled recv restored acquisition")
	}
	if err := sender.TrySend(engine.RelayAllocatedEvent{}); err != nil {
		t.Fatal(err)
	}
	if evt, err := receiver.Recv(context.Background()); err != nil || !isRelayAllocated(evt) {
		t.Fatalf("recv = %#v %v", evt, err)
	}
}

func TestLateAcquisitionAndWaitEndedAreIndependentAndSticky(t *testing.T) {
	handle, sender := eventOwnershipHandle()
	if err := sender.TrySend(engine.RelayAllocatedEvent{}); err != nil {
		t.Fatal(err)
	}
	sender.Close()
	handle.ended.notify()
	clone := handle
	receiver := clone.TakeEvents()
	if receiver == nil {
		t.Fatal("late acquisition failed")
	}
	for range 2 {
		for _, h := range []*CallHandle{handle, clone} {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			err := h.WaitEnded(ctx)
			cancel()
			if err != nil {
				t.Fatalf("wait ended: %v", err)
			}
		}
	}
	if evt, err := receiver.TryRecv(); err != nil || !isRelayAllocated(evt) {
		t.Fatalf("event = %#v %v", evt, err)
	}
	if _, err := receiver.TryRecv(); !errors.Is(err, engine.ErrMailboxClosed) {
		t.Fatalf("after drain = %v", err)
	}
	if handle.TakeEvents() != nil {
		t.Fatal("acquisition restored")
	}
}

func TestBoundedQueueOverflowPolicyIsUnchanged(t *testing.T) {
	handle, sender := eventOwnershipHandle()
	events := handle.TakeEvents()
	for range 8 {
		if err := sender.TrySend(engine.RelayAllocatedEvent{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := sender.TrySend(engine.RelayAllocatedEvent{}); !errors.Is(err, engine.ErrMailboxFull) {
		t.Fatalf("overflow = %v", err)
	}
	for range 8 {
		if evt, err := events.TryRecv(); err != nil || !isRelayAllocated(evt) {
			t.Fatalf("event = %#v %v", evt, err)
		}
	}
	if _, err := events.TryRecv(); !errors.Is(err, engine.ErrMailboxEmpty) {
		t.Fatalf("drained = %v", err)
	}
}

func TestProducerCloseWakesPendingStream(t *testing.T) {
	handle, sender := eventOwnershipHandle()
	events := handle.TakeEvents()
	done := make(chan bool, 1)
	go func() {
		next, stop := iter.Pull(events.All(context.Background()))
		defer stop()
		_, ok := next()
		done <- ok
	}()
	select {
	case <-done:
		t.Fatal("stream resolved before the producer closed")
	case <-time.After(20 * time.Millisecond):
	}
	sender.Close()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("closed stream yielded an event")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("producer close never woke the pending stream")
	}
}

type retainedCallState struct {
	ended    weak.Pointer[endedFlag]
	registry weak.Pointer[engine.CallRegistry]
	video    weak.Pointer[videoShared]
	muted    weak.Pointer[atomic.Bool]
}

func takeOnlyReceiver() (*CallEvents, retainedCallState) {
	handle, _ := eventOwnershipHandle()
	retained := retainedCallState{
		ended:    weak.Make(handle.ended),
		registry: weak.Make(handle.registry),
		video:    weak.Make(handle.video),
		muted:    weak.Make(handle.muted),
	}
	clone := handle
	receiver := clone.TakeEvents()
	return receiver, retained
}

func TestRetainedReceiverDoesNotRetainCallState(t *testing.T) {
	receiver, retained := takeOnlyReceiver()
	runtime.GC()
	runtime.GC()
	if retained.ended.Value() != nil || retained.registry.Value() != nil || retained.video.Value() != nil || retained.muted.Value() != nil {
		t.Fatal("the retained receiver keeps call state alive")
	}
	runtime.KeepAlive(receiver)
}
