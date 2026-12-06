package engine

import (
	"context"
	"errors"
	"sync"
)

var (
	ErrMailboxFull   = errors.New("mailbox is full")
	ErrMailboxEmpty  = errors.New("mailbox is empty")
	ErrMailboxClosed = errors.New("mailbox is closed")
)

type Mailbox[T any] struct {
	mu       sync.Mutex
	items    []T
	capacity int
	closed   bool
	signal   chan struct{}
}

func NewBoundedMailbox[T any](capacity int) *Mailbox[T] {
	if capacity < 1 {
		capacity = 1
	}
	return &Mailbox[T]{capacity: capacity, signal: make(chan struct{})}
}

func NewUnboundedMailbox[T any]() *Mailbox[T] {
	return &Mailbox[T]{signal: make(chan struct{})}
}

func (m *Mailbox[T]) notifyLocked() {
	close(m.signal)
	m.signal = make(chan struct{})
}

func (m *Mailbox[T]) fullLocked() bool {
	return m.capacity > 0 && len(m.items) >= m.capacity
}

func (m *Mailbox[T]) popLocked() T {
	var zero T
	v := m.items[0]
	m.items[0] = zero
	m.items = m.items[1:]
	if len(m.items) == 0 {
		m.items = nil
	}
	return v
}

func (m *Mailbox[T]) Changed() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.signal
}

func (m *Mailbox[T]) TrySend(v T) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrMailboxClosed
	}
	if m.fullLocked() {
		return ErrMailboxFull
	}
	m.items = append(m.items, v)
	m.notifyLocked()
	return nil
}

func (m *Mailbox[T]) ForceSend(v T) (T, bool, error) {
	var evicted T
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return evicted, false, ErrMailboxClosed
	}
	had := false
	if m.fullLocked() {
		evicted = m.popLocked()
		had = true
	}
	m.items = append(m.items, v)
	m.notifyLocked()
	return evicted, had, nil
}

func (m *Mailbox[T]) Send(ctx context.Context, v T) error {
	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return ErrMailboxClosed
		}
		if !m.fullLocked() {
			m.items = append(m.items, v)
			m.notifyLocked()
			m.mu.Unlock()
			return nil
		}
		signal := m.signal
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-signal:
		}
	}
}

func (m *Mailbox[T]) TryRecv() (T, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.items) > 0 {
		v := m.popLocked()
		m.notifyLocked()
		return v, nil
	}
	var zero T
	if m.closed {
		return zero, ErrMailboxClosed
	}
	return zero, ErrMailboxEmpty
}

func (m *Mailbox[T]) Recv(ctx context.Context) (T, error) {
	for {
		m.mu.Lock()
		if len(m.items) > 0 {
			v := m.popLocked()
			m.notifyLocked()
			m.mu.Unlock()
			return v, nil
		}
		var zero T
		if m.closed {
			m.mu.Unlock()
			return zero, ErrMailboxClosed
		}
		signal := m.signal
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-signal:
		}
	}
}

func (m *Mailbox[T]) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}

func (m *Mailbox[T]) IsEmpty() bool {
	return m.Len() == 0
}

func (m *Mailbox[T]) Capacity() (int, bool) {
	if m.capacity > 0 {
		return m.capacity, true
	}
	return 0, false
}

func (m *Mailbox[T]) IsClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

func (m *Mailbox[T]) Close() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	m.closed = true
	m.notifyLocked()
	return true
}
