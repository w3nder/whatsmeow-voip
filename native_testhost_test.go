package voip

import (
	"context"
	"sync"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

type nativeTestHost struct {
	nativeMu       sync.Mutex
	onEvent        func(evt any)
	acked          []waBinary.Node
	assertedGroups [][]types.JID
	assertErr      error
	accountless    bool
	pkmsgDevices   map[types.JID]bool
	participants   []types.JID
}

func (n *nativeTestHost) setDispatch(dispatch func(evt any)) {
	n.nativeMu.Lock()
	n.onEvent = dispatch
	n.nativeMu.Unlock()
}

func (n *nativeTestHost) DispatchEvent(evt any) {
	n.nativeMu.Lock()
	dispatch := n.onEvent
	n.nativeMu.Unlock()
	if dispatch != nil {
		dispatch(evt)
	}
}

func (n *nativeTestHost) SendAck(_ context.Context, node *waBinary.Node) error {
	n.nativeMu.Lock()
	n.acked = append(n.acked, *node)
	n.nativeMu.Unlock()
	return nil
}

func (n *nativeTestHost) AssertSessions(_ context.Context, devices []types.JID) error {
	n.nativeMu.Lock()
	defer n.nativeMu.Unlock()
	n.assertedGroups = append(n.assertedGroups, append([]types.JID(nil), devices...))
	return n.assertErr
}

func (n *nativeTestHost) WouldEmitPkmsg(_ context.Context, device types.JID) (bool, error) {
	n.nativeMu.Lock()
	defer n.nativeMu.Unlock()
	return n.pkmsgDevices[device], nil
}

func (n *nativeTestHost) HasAccount() bool {
	n.nativeMu.Lock()
	defer n.nativeMu.Unlock()
	return !n.accountless
}

func (n *nativeTestHost) ResolveRecipientToLID(_ context.Context, target types.JID) (types.JID, bool) {
	if target.Server == types.HiddenUserServer {
		return target, true
	}
	return types.JID{}, false
}

func (n *nativeTestHost) GetUserDevices(context.Context, []types.JID) ([]types.JID, error) {
	return nil, errUnexpectedHostCall
}

func (n *nativeTestHost) EncryptKnownCallKeys(_ context.Context, devices, ringDevices []types.JID, _ []byte) (DirectCallKeys, error) {
	keys := DirectCallKeys{RingDevices: ringDevices}
	for _, device := range devices {
		keys.DeviceKeys = append(keys.DeviceKeys, signaling.OfferDeviceKey{DeviceJID: device, Ciphertext: []byte{9}, EncType: "msg"})
	}
	return keys, nil
}

func (n *nativeTestHost) SendingIdentityRole() signaling.SenderIdentityRole {
	return signaling.CompanionRole()
}

func (n *nativeTestHost) GroupParticipants(context.Context, types.JID) ([]types.JID, error) {
	n.nativeMu.Lock()
	defer n.nativeMu.Unlock()
	if n.participants == nil {
		return nil, errUnexpectedHostCall
	}
	return append([]types.JID(nil), n.participants...), nil
}

func (n *nativeTestHost) ackedNodes() []waBinary.Node {
	n.nativeMu.Lock()
	defer n.nativeMu.Unlock()
	return append([]waBinary.Node(nil), n.acked...)
}

func (n *nativeTestHost) assertedSessions() [][]types.JID {
	n.nativeMu.Lock()
	defer n.nativeMu.Unlock()
	return append([][]types.JID(nil), n.assertedGroups...)
}

var _ NativeCallHost = (*fakeHost)(nil)
var _ NativeCallHost = (*directHost)(nil)
