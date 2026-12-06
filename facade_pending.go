package voip

import (
	"sync"
	"sync/atomic"

	"github.com/w3nder/whatsmeow-voip/engine"
)

type pendingOutgoing struct {
	generation    uint64
	selfLID       string
	peerLID       string
	callKey       []byte
	audio         *audioEndpoints
	videoMu       sync.Mutex
	video         *videoEndpoints
	videoShared   *videoShared
	videoTeardown engine.VideoTeardownHook
	muted         *atomic.Bool
	ended         *endedFlag
	media         engine.VoipMediaSession
}

func (p *pendingOutgoing) PendingGeneration() uint64 {
	return p.generation
}

func (p *pendingOutgoing) PendingMedia() engine.VoipMediaSession {
	return p.media
}

func (p *pendingOutgoing) NotifyEnded() {
	p.ended.notify()
}

func (p *pendingOutgoing) takeVideo() *videoEndpoints {
	p.videoMu.Lock()
	defer p.videoMu.Unlock()
	video := p.video
	p.video = nil
	return video
}

func (p *pendingOutgoing) currentVideo() *videoEndpoints {
	p.videoMu.Lock()
	defer p.videoMu.Unlock()
	return p.video
}

func (s *DirectCallState) takePendingOutgoing(callID string) (PendingOutgoing, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	pending, ok := s.pendingOutgoing[callID]
	if ok {
		delete(s.pendingOutgoing, callID)
	}
	return pending, ok
}

func (s *DirectCallState) pendingOutgoingIfCurrent(callID string, generation uint64) (PendingOutgoing, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	pending, ok := s.pendingOutgoing[callID]
	if !ok || pending.PendingGeneration() != generation {
		return nil, false
	}
	return pending, true
}

func (s *DirectCallState) takePendingVideo(callID string, generation uint64) {
	pending, ok := s.pendingOutgoingIfCurrent(callID, generation)
	if !ok {
		return
	}
	if outgoing, ok := pending.(*pendingOutgoing); ok {
		outgoing.takeVideo()
	}
}
