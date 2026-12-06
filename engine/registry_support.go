package engine

import (
	"sync"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

const (
	sizeOfCallEntry                  = 512
	sizeOfPendingInitialGroupControl = 360
	sizeOfPeerOrientation            = 56
	sizeOfPeerCapability             = 64
	sizeOfJID                        = 56
	sizeOfRingingEntry               = 32
	sizeOfStringHeader               = 24
	sizeOfAsyncMutex                 = 32
	sizeOfNotifier                   = 24
	sizeOfGroupCallEncRekey          = 104
	sizeOfGroupCallState             = 120
	sizeOfScreenShareEntry           = 72
)

type CollectionStats struct {
	Entries uint64
	Bytes   uint64
}

type Notifier struct {
	mu sync.Mutex
	ch chan struct{}
}

func NewNotifier() *Notifier {
	return &Notifier{ch: make(chan struct{})}
}

func (n *Notifier) Listen() <-chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ch
}

func (n *Notifier) NotifyAll() {
	n.mu.Lock()
	defer n.mu.Unlock()
	close(n.ch)
	n.ch = make(chan struct{})
}

type TransitionLock struct {
	ch chan struct{}
}

func NewTransitionLock() *TransitionLock {
	return &TransitionLock{ch: make(chan struct{}, 1)}
}

func (l *TransitionLock) Lock(done <-chan struct{}) bool {
	select {
	case l.ch <- struct{}{}:
		return true
	case <-done:
		return false
	}
}

func (l *TransitionLock) TryLock() bool {
	select {
	case l.ch <- struct{}{}:
		return true
	default:
		return false
	}
}

func (l *TransitionLock) Unlock() {
	select {
	case <-l.ch:
	default:
	}
}

func nonAD(j types.JID) types.JID {
	return types.JID{User: j.User, Server: j.Server, Integrator: j.Integrator}
}

func sameNonAD(a, b types.JID) bool {
	return nonAD(a) == nonAD(b)
}

func deviceEq(a, b types.JID) bool {
	return a.User == b.User && a.Server == b.Server && a.Device == b.Device
}

func jidEq(a, b types.JID) bool {
	return a == b
}

func callSessionHeapBytes(s *signaling.CallSession) int {
	n := len(s.CallID) + jidHeapBytes(s.PeerJID) + jidHeapBytes(s.CallCreator)
	n += cap(s.RingDevices) * sizeOfJID
	for _, device := range s.RingDevices {
		n += jidHeapBytes(device)
	}
	n += optJIDHeapBytes(s.AnsweringDevice)
	if s.Group != nil {
		n += sizeOfGroupCallUpdate + groupCallUpdateHeapBytes(s.Group)
	}
	if s.PeerVideoOrientation != nil {
		n += sizeOfJID + jidHeapBytes(s.PeerVideoOrientation.Announcer)
	}
	return n
}

func groupCallStateHeapBytes(g *signaling.GroupCallState) int {
	if g == nil {
		return 0
	}
	n := len(g.CallID()) + jidHeapBytes(g.CallCreator())
	if snapshot := g.Snapshot(); snapshot != nil {
		n += sizeOfGroupCallUpdate + groupCallUpdateHeapBytes(snapshot)
	}
	if room := g.WaitingRoom(); room != nil {
		n += sizeOfWaitingRoom + waitingRoomHeapBytes(room)
	}
	raised := g.RaisedHands()
	n += hashTableBytes(len(raised), sizeOfJID)
	for _, j := range raised {
		n += jidHeapBytes(j)
	}
	shares := g.ScreenShares()
	n += hashTableBytes(len(shares), sizeOfScreenShareEntry)
	for j := range shares {
		n += jidHeapBytes(j)
	}
	return n
}

func groupCallDeviceOptHeapBytes(d *signaling.GroupCallDevice) int {
	if d == nil {
		return 0
	}
	return groupCallDeviceHeapBytes(d)
}

func groupUpdateContainsConnectedDevice(update *signaling.GroupCallUpdate, device types.JID) bool {
	for i := range update.Participants {
		participant := &update.Participants[i]
		if !participant.IsConnected() {
			continue
		}
		for j := range participant.Devices {
			if signaling.GroupDeviceIsLocal(participant, &participant.Devices[j], device) {
				return true
			}
		}
	}
	return false
}

func warpMITagLenOf(r *signaling.GroupCallRelay) int {
	if r.WarpMITagLen != nil {
		return int(*r.WarpMITagLen)
	}
	return defaultWarpMITagLen
}
