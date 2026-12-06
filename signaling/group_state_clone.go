package signaling

import "go.mau.fi/whatsmeow/types"

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneOptBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

func cloneByteSlices(in [][]byte) [][]byte {
	if in == nil {
		return nil
	}
	out := make([][]byte, len(in))
	for i, b := range in {
		out[i] = cloneOptBytes(b)
	}
	return out
}

func (d GroupCallDevice) clone() GroupCallDevice {
	d.Platform = clonePtr(d.Platform)
	d.PID = clonePtr(d.PID)
	d.CapabilityVersion = clonePtr(d.CapabilityVersion)
	d.Capability = cloneOptBytes(d.Capability)
	return d
}

func (p GroupCallParticipant) clone() GroupCallParticipant {
	p.PN = clonePtr(p.PN)
	p.State = clonePtr(p.State)
	p.ParticipantType = clonePtr(p.ParticipantType)
	p.Error = clonePtr(p.Error)
	if p.Devices != nil {
		devices := make([]GroupCallDevice, len(p.Devices))
		for i, d := range p.Devices {
			devices[i] = d.clone()
		}
		p.Devices = devices
	}
	return p
}

func (e GroupCallRelayEndpoint) clone() GroupCallRelayEndpoint {
	e.DomainName = clonePtr(e.DomainName)
	e.RTTMs = clonePtr(e.RTTMs)
	e.Address = cloneOptBytes(e.Address)
	e.IPv4 = clonePtr(e.IPv4)
	e.Port = clonePtr(e.Port)
	return e
}

func (r *GroupCallRelay) Clone() *GroupCallRelay {
	if r == nil {
		return nil
	}
	c := *r
	c.TransactionID = clonePtr(r.TransactionID)
	c.SelfPID = clonePtr(r.SelfPID)
	c.WarpMITagLen = clonePtr(r.WarpMITagLen)
	c.Key = cloneOptBytes(r.Key)
	c.HBHKey = cloneOptBytes(r.HBHKey)
	c.Tokens = cloneByteSlices(r.Tokens)
	c.AuthTokens = cloneByteSlices(r.AuthTokens)
	if r.Endpoints != nil {
		c.Endpoints = make([]GroupCallRelayEndpoint, len(r.Endpoints))
		for i, e := range r.Endpoints {
			c.Endpoints[i] = e.clone()
		}
	}
	return &c
}

func (u *GroupCallUpdate) Clone() *GroupCallUpdate {
	if u == nil {
		return nil
	}
	c := *u
	c.GroupJID = clonePtr(u.GroupJID)
	if u.Participants != nil {
		c.Participants = make([]GroupCallParticipant, len(u.Participants))
		for i, p := range u.Participants {
			c.Participants[i] = p.clone()
		}
	}
	c.Relay = u.Relay.Clone()
	return &c
}

func (w *WaitingRoom) Clone() *WaitingRoom {
	if w == nil {
		return nil
	}
	c := *w
	c.TransactionID = clonePtr(w.TransactionID)
	if w.Users != nil {
		c.Users = make([]WaitingRoomUser, len(w.Users))
		for i, u := range w.Users {
			u.PN = clonePtr(u.PN)
			c.Users[i] = u
		}
	}
	return &c
}

func (s *GroupCallState) Clone() *GroupCallState {
	if s == nil {
		return nil
	}
	c := &GroupCallState{
		callID:                 s.callID,
		callCreator:            s.callCreator,
		snapshot:               s.snapshot.Clone(),
		waitingRoom:            s.waitingRoom.Clone(),
		waitingRoomTransaction: clonePtr(s.waitingRoomTransaction),
		raisedHands:            make(map[types.JID]struct{}, len(s.raisedHands)),
		screenShares:           make(map[types.JID]ScreenShare, len(s.screenShares)),
		owedRekey:              s.owedRekey,
	}
	for j := range s.raisedHands {
		c.raisedHands[j] = struct{}{}
	}
	for j, share := range s.screenShares {
		share.ScreenShareID = clonePtr(share.ScreenShareID)
		c.screenShares[j] = share
	}
	return c
}
