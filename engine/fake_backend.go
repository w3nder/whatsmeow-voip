package engine

import (
	"context"
	"sync"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

type FakeCommandRecord struct {
	Command  MediaCommand
	Accepted bool
}

type FakeSessionRecord struct {
	Commands []FakeCommandRecord
	Closed   *MediaCloseReason
	Stats    MediaStats
}

type FakeMediaSession struct {
	SessionDefaults
	key    MediaSessionKey
	mu     sync.Mutex
	record FakeSessionRecord
	events *Mailbox[MediaEvent]
}

func NewFakeMediaSession(key MediaSessionKey) (*FakeMediaSession, *Mailbox[MediaEvent]) {
	events := NewBoundedMailbox[MediaEvent](16)
	return &FakeMediaSession{key: key, events: events}, events
}

func (s *FakeMediaSession) Key() MediaSessionKey {
	return s.key
}

func (s *FakeMediaSession) Record() FakeSessionRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := FakeSessionRecord{Stats: s.record.Stats}
	out.Commands = append([]FakeCommandRecord(nil), s.record.Commands...)
	if s.record.Closed != nil {
		closed := *s.record.Closed
		out.Closed = &closed
	}
	return out
}

func (s *FakeMediaSession) SetStats(stats MediaStats) {
	s.mu.Lock()
	s.record.Stats = stats
	s.mu.Unlock()
}

func (s *FakeMediaSession) Publish(event MediaEvent) bool {
	return s.events.TrySend(event) == nil
}

func (s *FakeMediaSession) Submit(command MediaCommand) bool {
	s.mu.Lock()
	s.record.Commands = append(s.record.Commands, FakeCommandRecord{Command: command, Accepted: true})
	s.mu.Unlock()
	return true
}

func (s *FakeMediaSession) SubmitLossless(command MediaCommand) bool {
	return s.Submit(command)
}

func (s *FakeMediaSession) DeliverGroupUpdate(update *signaling.GroupCallUpdate) bool {
	return DefaultDeliverGroupUpdate(s, update)
}

func (s *FakeMediaSession) DeliverGroupEpoch(transactionID uint32, rawEpoch MediaGroupEpoch, committed *signaling.GroupCallUpdate) bool {
	return DefaultDeliverGroupEpoch(s, transactionID, rawEpoch, committed)
}

func (s *FakeMediaSession) GroupUpdateFits(*signaling.GroupCallUpdate, bool) bool {
	return true
}

func (s *FakeMediaSession) Stats() MediaStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.record.Stats
}

func (s *FakeMediaSession) Subscribe() *Mailbox[MediaEvent] {
	return s.events
}

func (s *FakeMediaSession) Close(reason MediaCloseReason) {
	s.mu.Lock()
	s.record.Closed = &reason
	s.mu.Unlock()
	s.events.Close()
}

type FakeMediaBackend struct {
	mu         sync.Mutex
	sessions   []*FakeMediaSession
	refuseOpen bool
}

func NewFakeMediaBackend() *FakeMediaBackend {
	return &FakeMediaBackend{}
}

func NewRefusingFakeMediaBackend() *FakeMediaBackend {
	return &FakeMediaBackend{refuseOpen: true}
}

func (b *FakeMediaBackend) Sessions() []*FakeMediaSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]*FakeMediaSession(nil), b.sessions...)
}

func (b *FakeMediaBackend) Session(key MediaSessionKey) *FakeMediaSession {
	for _, session := range b.Sessions() {
		if session.Key() == key {
			return session
		}
	}
	return nil
}

func (b *FakeMediaBackend) Reserve(key MediaSessionKey, _ signaling.CallDirection) VoipMediaSession {
	session, _ := NewFakeMediaSession(key)
	b.mu.Lock()
	b.sessions = append(b.sessions, session)
	b.mu.Unlock()
	return session
}

func (b *FakeMediaBackend) Open(context.Context, MediaSessionSpec, MediaOpenContext) error {
	if b.refuseOpen {
		return NewMediaSetupError(MediaSetupBackend, "fake backend refused")
	}
	return nil
}

func FakeEpoch(transactionID uint32, raw []byte) (uint32, MediaGroupEpoch) {
	return transactionID, NewMediaGroupEpoch(raw)
}
