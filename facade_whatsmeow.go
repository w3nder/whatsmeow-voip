package voip

import (
	"context"
	"crypto/rand"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

type NativeCallHost interface {
	DirectCallHost
	ResolveRecipientToLID(ctx context.Context, target types.JID) (types.JID, bool)
	GetUserDevices(ctx context.Context, jids []types.JID) ([]types.JID, error)
	AssertSessions(ctx context.Context, devices []types.JID) error
	WouldEmitPkmsg(ctx context.Context, device types.JID) (bool, error)
	HasAccount() bool
	EncryptKnownCallKeys(ctx context.Context, devices, ringDevices []types.JID, paddedPlaintext []byte) (DirectCallKeys, error)
	SendingIdentityRole() signaling.SenderIdentityRole
	GroupParticipants(ctx context.Context, group types.JID) ([]types.JID, error)
	DispatchEvent(evt any)
	SendAck(ctx context.Context, node *waBinary.Node) error
}

func (h *WhatsmeowHost) ResolveRecipientToLID(ctx context.Context, target types.JID) (types.JID, bool) {
	if target.Server == types.HiddenUserServer {
		return target, true
	}
	if target.Server != types.DefaultUserServer {
		return types.JID{}, false
	}
	lid, err := h.ResolvePeer(ctx, target.ToNonAD())
	if err != nil {
		return types.JID{}, false
	}
	return lid, true
}

func (h *WhatsmeowHost) GetUserDevices(ctx context.Context, jids []types.JID) ([]types.JID, error) {
	return h.wa.GetUserDevices(ctx, jids)
}

func (h *WhatsmeowHost) SendingIdentityRole() signaling.SenderIdentityRole {
	return signaling.CompanionRole()
}

type groupEpochFanout struct {
	rawEpoch []byte
	teardown *groupRekeyTeardown
}

func (f *groupEpochFanout) Generation() (uint64, bool) {
	return f.teardown.generation, f.teardown.hasGen
}

func (f *groupEpochFanout) Commit(apply func(epoch []byte) error) error {
	defer clear(f.rawEpoch)
	if err := apply(f.rawEpoch); err != nil {
		f.teardown.drop()
		return err
	}
	f.teardown.disarm()
	return nil
}

func (c *Client) fanoutGroupEpoch(ctx context.Context, update *signaling.GroupCallUpdate) (*groupEpochFanout, error) {
	generation, hasGeneration := c.CallRegistry().GenerationOf(update.CallID)
	return fanoutGroupEpochForGeneration(ctx, c.host, update, generation, hasGeneration)
}

func ensureGroupRekeyGeneration(host DirectCallHost, callID string, generation uint64, hasGeneration bool) error {
	if !hasGeneration {
		return nil
	}
	if current, ok := HostRegistry(host).GenerationOf(callID); !ok || current != generation {
		return ErrCallEndedDuringSetup
	}
	return nil
}

func sameDeviceIdentity(left, right types.JID) bool {
	return left.User == right.User && left.Server == right.Server && left.Device == right.Device
}

func groupEpochRecipients(update *signaling.GroupCallUpdate, ownLID types.JID, ownPN *types.JID) []types.JID {
	seen := make(map[types.JID]struct{})
	var recipients []types.JID
	for _, participant := range update.Participants {
		if !participantConnected(participant) {
			continue
		}
		for _, device := range participant.Devices {
			if device.PID == nil || sameDeviceIdentity(device.JID, ownLID) {
				continue
			}
			if ownPN != nil && sameDeviceIdentity(device.JID, *ownPN) {
				continue
			}
			if _, dup := seen[device.JID]; dup {
				continue
			}
			seen[device.JID] = struct{}{}
			recipients = append(recipients, device.JID)
		}
	}
	return recipients
}

func fanoutGroupEpochForGeneration(ctx context.Context, host NativeCallHost, update *signaling.GroupCallUpdate, generation uint64, hasGeneration bool) (*groupEpochFanout, error) {
	if err := ensureGroupRekeyGeneration(host, update.CallID, generation, hasGeneration); err != nil {
		return nil, err
	}
	teardown := newGroupRekeyTeardown(host, update, generation, hasGeneration)
	fail := func(err error) (*groupEpochFanout, error) {
		teardown.drop()
		return nil, err
	}
	role := host.SendingIdentityRole()
	if role.Validate() != nil {
		return fail(ErrMissingDeviceIdentity)
	}
	ownLID, ok := host.OwnLID()
	if !ok {
		return fail(MediaError("no own LID"))
	}
	var ownPN *types.JID
	if pn, ok := host.OwnPN(); ok {
		ownPN = &pn
	}
	recipients := groupEpochRecipients(update, ownLID, ownPN)
	if len(recipients) > 0 {
		if err := host.AssertSessions(ctx, recipients); err != nil {
			return fail(SetupError(err.Error()))
		}
	}
	if err := ensureGroupRekeyGeneration(host, update.CallID, generation, hasGeneration); err != nil {
		return fail(err)
	}
	rawEpoch := make([]byte, 32)
	_, _ = rand.Read(rawEpoch)
	fanout := &groupEpochFanout{rawEpoch: rawEpoch, teardown: teardown}
	if len(recipients) == 0 {
		return fanout, nil
	}
	if !host.HasAccount() && role.RequiresAccount() {
		for _, recipient := range recipients {
			pkmsg, err := host.WouldEmitPkmsg(ctx, recipient)
			if err != nil {
				clear(rawEpoch)
				return fail(SetupError(err.Error()))
			}
			if pkmsg {
				clear(rawEpoch)
				return fail(ErrMissingDeviceIdentity)
			}
		}
	}
	padded := encodeCallKey(rawEpoch)
	keys, err := host.EncryptKnownCallKeys(ctx, recipients, nil, padded)
	clear(padded)
	if err != nil && err != ErrNoDevices {
		clear(rawEpoch)
		return fail(err)
	}
	if err := ensureGroupRekeyGeneration(host, update.CallID, generation, hasGeneration); err != nil {
		clear(rawEpoch)
		return fail(err)
	}
	if err := publishGroupEpochCiphertexts(ctx, host, update, generation, hasGeneration, recipients, keys, role); err != nil {
		clear(rawEpoch)
		return fail(err)
	}
	return fanout, nil
}

func publishGroupEpochCiphertexts(ctx context.Context, host NativeCallHost, update *signaling.GroupCallUpdate, generation uint64, hasGeneration bool, recipients []types.JID, keys DirectCallKeys, role signaling.SenderIdentityRole) error {
	byDevice := make(map[types.JID]signaling.OfferDeviceKey, len(keys.DeviceKeys))
	for _, key := range keys.DeviceKeys {
		byDevice[key.DeviceJID] = key
	}
	complete := len(keys.DeviceKeys) == len(recipients)
	nodes := make([]signaling.GroupEncRekeyParams, 0, len(recipients))
	for _, recipient := range recipients {
		key, ok := byDevice[recipient]
		if !ok {
			complete = false
			continue
		}
		deviceKey := key
		nodes = append(nodes, signaling.GroupEncRekeyParams{
			CallID:         update.CallID,
			ID:             host.GenerateRequestID(),
			To:             recipient,
			CallCreator:    update.CallCreator,
			TransactionID:  update.TransactionID,
			DeviceKey:      &deviceKey,
			DeviceIdentity: keys.DeviceIdentity,
		})
	}
	built := make([]waBinary.Node, 0, len(nodes))
	for i := range nodes {
		node, err := signaling.BuildGroupEncRekeyForRole(&nodes[i], role)
		if err != nil {
			return ResponseError(err.Error())
		}
		built = append(built, node)
	}
	for _, node := range built {
		if err := ensureGroupRekeyGeneration(host, update.CallID, generation, hasGeneration); err != nil {
			return err
		}
		if err := host.SendNode(ctx, node); err != nil {
			return asCallError(err)
		}
		if err := ensureGroupRekeyGeneration(host, update.CallID, generation, hasGeneration); err != nil {
			return err
		}
	}
	if !complete {
		return MediaError("group epoch encryption did not cover every recipient")
	}
	return nil
}

func (h *WhatsmeowHost) GroupParticipants(ctx context.Context, group types.JID) ([]types.JID, error) {
	info, err := h.wa.GetGroupInfo(ctx, group)
	if err != nil {
		return nil, err
	}
	participants := make([]types.JID, 0, len(info.Participants))
	for _, participant := range info.Participants {
		if !participant.LID.IsEmpty() {
			participants = append(participants, participant.LID)
		} else {
			participants = append(participants, participant.JID)
		}
	}
	return participants, nil
}
