package engine

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestBoundedMailboxRefusesWhenFullAndForceSendEvictsOldest(t *testing.T) {
	m := NewBoundedMailbox[int](2)
	if m.TrySend(1) != nil || m.TrySend(2) != nil {
		t.Fatal("send")
	}
	if !errors.Is(m.TrySend(3), ErrMailboxFull) {
		t.Fatal("full")
	}
	evicted, had, err := m.ForceSend(3)
	if err != nil || !had || evicted != 1 {
		t.Fatal(evicted, had, err)
	}
	if v, _ := m.TryRecv(); v != 2 {
		t.Fatal(v)
	}
	if v, _ := m.TryRecv(); v != 3 {
		t.Fatal(v)
	}
	if _, err := m.TryRecv(); !errors.Is(err, ErrMailboxEmpty) {
		t.Fatal(err)
	}
	if c, ok := m.Capacity(); !ok || c != 2 {
		t.Fatal("capacity")
	}
}

func TestClosedMailboxDrainsThenReportsClosed(t *testing.T) {
	m := NewUnboundedMailbox[int]()
	if _, ok := m.Capacity(); ok {
		t.Fatal("unbounded")
	}
	m.TrySend(7)
	if !m.Close() || m.Close() {
		t.Fatal("close")
	}
	if !errors.Is(m.TrySend(8), ErrMailboxClosed) {
		t.Fatal("send after close")
	}
	if v, err := m.TryRecv(); err != nil || v != 7 {
		t.Fatal("drain")
	}
	if _, err := m.Recv(context.Background()); !errors.Is(err, ErrMailboxClosed) {
		t.Fatal(err)
	}
}

func TestMailboxRecvWaitsForASendAndHonoursCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewBoundedMailbox[int](1)
		go func() {
			time.Sleep(time.Second)
			m.TrySend(42)
		}()
		if v, err := m.Recv(t.Context()); err != nil || v != 42 {
			t.Fatal(v, err)
		}
		m.TrySend(1)
		done := make(chan error)
		go func() { done <- m.Send(t.Context(), 2) }()
		synctest.Wait()
		m.TryRecv()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		m.TryRecv()
		if _, err := m.Recv(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	})
}
