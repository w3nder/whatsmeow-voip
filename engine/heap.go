package engine

import (
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

const (
	compactStringInlineCap       = 24
	sizeOfVec                    = 24
	sizeOfGroupCallUpdate        = 352
	sizeOfGroupCallParticipant   = 144
	sizeOfGroupCallDevice        = 96
	sizeOfGroupCallRelayEndpoint = 128
	sizeOfWaitingRoom            = 120
	sizeOfWaitingRoomUser        = 88
	sizeOfRTCPReportBlock        = 56
	sizeOfRTCPFeedback           = 40
	sizeOfGroupControl           = 40
	sizeOfVideoControlMessage    = 40
	sizeOfJIDOrientation         = 40
)

func hashTableBytes(capacity, entrySize int) int {
	if capacity == 0 {
		return 0
	}
	var buckets int
	if capacity < 8 {
		if capacity < 4 {
			buckets = 4
		} else {
			buckets = 8
		}
	} else {
		buckets = nextPowerOfTwo(capacity * 8 / 7)
	}
	return buckets * (entrySize + 1)
}

func nextPowerOfTwo(n int) int {
	p := 1
	for p < n {
		p <<= 1
	}
	return p
}

func jidHeapBytes(j types.JID) int {
	if len(j.User) > compactStringInlineCap {
		return len(j.User)
	}
	return 0
}

func optJIDHeapBytes(j *types.JID) int {
	if j == nil {
		return 0
	}
	return jidHeapBytes(*j)
}

func optStringHeapBytes(s *string) int {
	if s == nil {
		return 0
	}
	return len(*s)
}

func groupCallDeviceHeapBytes(d *signaling.GroupCallDevice) int {
	return jidHeapBytes(d.JID) + optStringHeapBytes(d.Platform) + cap(d.Capability)
}

func groupCallParticipantHeapBytes(p *signaling.GroupCallParticipant) int {
	n := jidHeapBytes(p.JID) + optJIDHeapBytes(p.PN) + optStringHeapBytes(p.State) + optStringHeapBytes(p.ParticipantType)
	n += cap(p.Devices) * sizeOfGroupCallDevice
	for i := range p.Devices {
		n += groupCallDeviceHeapBytes(&p.Devices[i])
	}
	return n
}

func groupCallRelayEndpointHeapBytes(e *signaling.GroupCallRelayEndpoint) int {
	return len(e.RelayName) + optStringHeapBytes(e.DomainName) + cap(e.Address) + optStringHeapBytes(e.IPv4)
}

func nestedBytes(values [][]byte) int {
	n := cap(values) * sizeOfVec
	for _, v := range values {
		n += cap(v)
	}
	return n
}

func groupCallRelayHeapBytes(r *signaling.GroupCallRelay) int {
	n := len(r.UUID) + len(r.ParticipantUUID) + cap(r.Key) + cap(r.HBHKey) + nestedBytes(r.Tokens) + nestedBytes(r.AuthTokens)
	n += cap(r.Endpoints) * sizeOfGroupCallRelayEndpoint
	for i := range r.Endpoints {
		n += groupCallRelayEndpointHeapBytes(&r.Endpoints[i])
	}
	return n
}

func groupCallUpdateHeapBytes(u *signaling.GroupCallUpdate) int {
	if u == nil {
		return 0
	}
	n := len(u.CallID) + jidHeapBytes(u.CallCreator) + optJIDHeapBytes(u.GroupJID) + len(u.Media)
	n += cap(u.Participants) * sizeOfGroupCallParticipant
	for i := range u.Participants {
		n += groupCallParticipantHeapBytes(&u.Participants[i])
	}
	if u.Relay != nil {
		n += groupCallRelayHeapBytes(u.Relay)
	}
	return n
}

func waitingRoomHeapBytes(w *signaling.WaitingRoom) int {
	if w == nil {
		return 0
	}
	n := len(w.CallID) + jidHeapBytes(w.CallCreator) + len(w.LinkToken)
	n += cap(w.Users) * sizeOfWaitingRoomUser
	for i := range w.Users {
		u := &w.Users[i]
		n += jidHeapBytes(u.JID) + optJIDHeapBytes(u.PN) + len(u.State)
	}
	return n
}
