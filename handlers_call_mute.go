package voip

import (
	"context"
	"errors"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
)

const peerMuteTag = "mute_v2"

var (
	ErrPeerMuteMissing     = errors.New("voip: call stanza carries no mute_v2 control")
	ErrPeerMuteFrom        = errors.New("voip: mute_v2 stanza has no valid from")
	ErrPeerMuteParticipant = errors.New("voip: mute_v2 stanza has an invalid participant")
	ErrPeerMuteCallID      = errors.New("voip: mute_v2 has no call-id")
	ErrPeerMuteCallCreator = errors.New("voip: mute_v2 has no valid call-creator")
	ErrPeerMuteState       = errors.New("voip: mute_v2 has no valid mute-state")
)

type PeerMute struct {
	CallID      string
	CallCreator types.JID
	From        types.JID
	Participant *types.JID
	Muted       bool
}

func (m PeerMute) Sender() types.JID {
	if m.Participant != nil {
		return *m.Participant
	}
	return m.From
}

func peerMuteChild(node *waBinary.Node) *waBinary.Node {
	if node == nil || node.Tag != "call" || actionChild(node) != nil {
		return nil
	}
	return optionalChild(node, peerMuteTag)
}

func attrJID(node *waBinary.Node, key string) (types.JID, bool, bool) {
	value, present := node.Attrs[key]
	if !present {
		return types.JID{}, false, true
	}
	switch v := value.(type) {
	case types.JID:
		return v, true, true
	case string:
		jid, err := types.ParseJID(v)
		return jid, err == nil, err == nil
	default:
		return types.JID{}, false, false
	}
}

func ParsePeerMute(node *waBinary.Node) (PeerMute, error) {
	child := peerMuteChild(node)
	if child == nil {
		return PeerMute{}, ErrPeerMuteMissing
	}
	from, ok, _ := attrJID(node, "from")
	if !ok {
		return PeerMute{}, ErrPeerMuteFrom
	}
	var participant *types.JID
	if jid, present, valid := attrJID(node, "participant"); !valid {
		return PeerMute{}, ErrPeerMuteParticipant
	} else if present {
		participant = &jid
	}
	id, ok := attrString(child, "call-id")
	if !ok || id == "" {
		return PeerMute{}, ErrPeerMuteCallID
	}
	creator, ok, _ := attrJID(child, "call-creator")
	if !ok {
		return PeerMute{}, ErrPeerMuteCallCreator
	}
	state, _ := attrString(child, "mute-state")
	var muted bool
	switch state {
	case "1":
		muted = true
	case "0":
	default:
		return PeerMute{}, ErrPeerMuteState
	}
	return PeerMute{CallID: id, CallCreator: creator, From: from, Participant: participant, Muted: muted}, nil
}

func (c *Client) observePeerMute(ctx context.Context, nr *waBinary.Node) {
	mute, err := ParsePeerMute(nr)
	if err != nil {
		vlog().Debug("call: ignoring malformed mute state", "error", err)
		return
	}
	registry := c.CallRegistry()
	generation, lock, hasTransition := registry.CurrentGroupTransition(mute.CallID)
	if hasTransition {
		if !lock.Lock(ctx.Done()) {
			return
		}
		defer lock.Unlock()
		if !registry.IsCurrent(mute.CallID, generation) {
			return
		}
	}
	participant, ok := types.JID{}, false
	if hasTransition {
		participant, ok = registry.CanonicalGroupParticipantIfCurrent(mute.CallID, generation, mute.CallCreator, mute.Sender())
	}
	if ok {
		registry.SendCallEventIfCurrent(mute.CallID, generation, engine.PeerMuteChangedEvent{Participant: participant, Muted: mute.Muted})
		return
	}
	if current, _, peer, ok := c.directControlPeer(ctx, mute.CallID, mute.From, mute.Participant, mute.CallCreator, generation, hasTransition); ok {
		registry.SendCallEventIfCurrent(mute.CallID, current, engine.PeerMuteChangedEvent{Participant: peer.ToNonAD(), Muted: mute.Muted})
		return
	}
	vlog().Debug("call: ignoring mute state from unauthorized sender", "call_id", mute.CallID)
}
