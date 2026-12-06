package voip

import (
	"sync"
	"sync/atomic"
)

type PendingOffers struct {
	mu      sync.Mutex
	entries map[string]*atomic.Bool
}

type PendingOffer struct {
	tracker *PendingOffers
	callID  string
	alive   *atomic.Bool
	once    sync.Once
}

func NewPendingOffers() *PendingOffers {
	return &PendingOffers{entries: make(map[string]*atomic.Bool)}
}

func (p *PendingOffers) Register(callID string) *PendingOffer {
	alive := new(atomic.Bool)
	alive.Store(true)
	p.mu.Lock()
	if p.entries == nil {
		p.entries = make(map[string]*atomic.Bool)
	}
	if previous, ok := p.entries[callID]; ok {
		previous.Store(false)
	}
	p.entries[callID] = alive
	p.mu.Unlock()
	return &PendingOffer{tracker: p, callID: callID, alive: alive}
}

func (p *PendingOffers) Terminate(callID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if alive, ok := p.entries[callID]; ok {
		delete(p.entries, callID)
		alive.Store(false)
	}
}

func (p *PendingOffers) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

func (o *PendingOffer) IsAlive() bool {
	return o.alive.Load()
}

func (o *PendingOffer) Close() {
	if o == nil {
		return
	}
	o.once.Do(func() {
		o.tracker.mu.Lock()
		defer o.tracker.mu.Unlock()
		if current, ok := o.tracker.entries[o.callID]; ok && current == o.alive {
			delete(o.tracker.entries, o.callID)
		}
	})
}
