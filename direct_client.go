package voip

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"
	"unsafe"

	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

const tcTokenBucketSeconds = 604800

var (
	ErrDuplicateCallRequestID = errors.New("duplicate call request id")
	ErrHookAfterConnect       = errors.New("voip: install the call hook before connecting whatsmeow")
	ErrHookLayoutChanged      = errors.New("voip: upstream whatsmeow node handler layout changed")
	ErrHookUnavailable        = errors.New("voip: upstream whatsmeow node handlers are unavailable")
	ErrNilWhatsmeowClient     = errors.New("voip: whatsmeow client is nil")
)

type WhatsmeowHost struct {
	wa       *whatsmeow.Client
	state    *DirectCallState
	ackMu    sync.Mutex
	ackWaits map[string]struct{}
}

func NewWhatsmeowHost(wa *whatsmeow.Client, registry *engine.CallRegistry) *WhatsmeowHost {
	if registry == nil {
		registry = engine.NewCallRegistry()
	}
	return &WhatsmeowHost{wa: wa, state: NewDirectCallState(registry), ackWaits: make(map[string]struct{})}
}

func (h *WhatsmeowHost) Whatsmeow() *whatsmeow.Client {
	return h.wa
}

func (h *WhatsmeowHost) CallState() *DirectCallState {
	return h.state
}

func (h *WhatsmeowHost) OwnLID() (types.JID, bool) {
	if h.wa.Store == nil {
		return types.JID{}, false
	}
	lid := h.wa.Store.GetLID()
	return lid, !lid.IsEmpty()
}

func (h *WhatsmeowHost) OwnPN() (types.JID, bool) {
	if h.wa.Store == nil {
		return types.JID{}, false
	}
	pn := h.wa.Store.GetJID()
	return pn, !pn.IsEmpty()
}

func (h *WhatsmeowHost) NamespaceAlias(ctx context.Context, peer types.JID) (types.JID, bool) {
	if h.wa.Store == nil || h.wa.Store.LIDs == nil {
		return types.JID{}, false
	}
	alias, err := h.wa.Store.GetAltJID(ctx, peer.ToNonAD())
	if err != nil || alias.IsEmpty() {
		return types.JID{}, false
	}
	return alias, true
}

func (h *WhatsmeowHost) LearnIdentity(ctx context.Context, lid, pn types.JID, offline, hasUsername bool) error {
	if hasUsername {
		return nil
	}
	if h.wa.Store == nil || h.wa.Store.LIDs == nil {
		return ErrCallEndedDuringSetup
	}
	lid = types.NewJID(lid.User, types.HiddenUserServer)
	pn = types.NewJID(pn.User, types.DefaultUserServer)
	known, err := h.wa.Store.LIDs.GetPNForLID(ctx, lid)
	if err == nil && !known.IsEmpty() && known.User != pn.User {
		return nil
	}
	err = h.wa.Store.LIDs.PutLIDMapping(ctx, lid, pn)
	if err != nil && !offline {
		return SetupError(err.Error())
	}
	return nil
}

func (h *WhatsmeowHost) IsConnected() bool {
	return h.wa.IsConnected()
}

func (h *WhatsmeowHost) GenerateRequestID() string {
	return h.wa.DangerousInternals().GenerateRequestID()
}

func (h *WhatsmeowHost) currentLID(ctx context.Context, peer types.JID) (types.JID, bool) {
	if h.wa.Store == nil || h.wa.Store.LIDs == nil {
		return types.JID{}, false
	}
	lid, err := h.wa.Store.LIDs.GetLIDForPN(ctx, peer.ToNonAD())
	if err != nil || lid.IsEmpty() {
		return types.JID{}, false
	}
	return types.JID{User: lid.User, Server: types.HiddenUserServer}, true
}

func (h *WhatsmeowHost) ResolvePeer(ctx context.Context, peer types.JID) (types.JID, error) {
	if peer.Server == types.HiddenUserServer {
		return peer, nil
	}
	if lid, ok := h.currentLID(ctx, peer); ok {
		return lid, nil
	}
	if _, err := h.wa.GetUserDevices(ctx, []types.JID{peer}); err != nil {
		return types.JID{}, SetupError(err.Error())
	}
	if lid, ok := h.currentLID(ctx, peer); ok {
		return lid, nil
	}
	return types.JID{}, MediaError("no known LID for the PN callee; cannot derive media keys")
}

func (h *WhatsmeowHost) validateSender() error {
	if h.wa.Store == nil || h.wa.Store.ID == nil {
		return ErrMissingDeviceIdentity
	}
	return nil
}

func (h *WhatsmeowHost) wouldEmitPkmsg(ctx context.Context, device types.JID) (bool, error) {
	target := device
	if device.Server == types.DefaultUserServer {
		if lid, ok := h.currentLID(ctx, device); ok {
			target = lid
			target.Device = device.Device
		}
	}
	exists, err := h.wa.Store.ContainsSession(ctx, target.SignalAddress())
	if err != nil {
		return false, err
	}
	return !exists, nil
}

func (h *WhatsmeowHost) PrepareKeys(ctx context.Context, peer types.JID, plaintext []byte) (DirectCallKeys, error) {
	if err := h.validateSender(); err != nil {
		return DirectCallKeys{}, err
	}
	epoch := h.state.Epoch()
	resolved, err := h.wa.GetUserDevices(ctx, []types.JID{peer})
	if err != nil {
		return DirectCallKeys{}, SetupError(err.Error())
	}
	devices := DropHostedDevices(resolved)
	if err := h.state.EnsureEpoch(epoch); err != nil {
		return DirectCallKeys{}, err
	}
	if len(devices) == 0 {
		return DirectCallKeys{}, ErrNoDevices
	}
	ringDevices := append([]types.JID(nil), devices...)
	if h.wa.Store.Account == nil {
		wouldPkmsg := make([]bool, 0, len(devices))
		for _, device := range devices {
			if err := h.state.EnsureEpoch(epoch); err != nil {
				return DirectCallKeys{}, err
			}
			pkmsg, err := h.wouldEmitPkmsg(ctx, device)
			if err != nil {
				return DirectCallKeys{}, SetupError(err.Error())
			}
			wouldPkmsg = append(wouldPkmsg, pkmsg)
		}
		devices, err = KeepNonPkmsgDevices(devices, wouldPkmsg)
		if err != nil {
			return DirectCallKeys{}, err
		}
	}
	if err := h.state.EnsureEpoch(epoch); err != nil {
		return DirectCallKeys{}, err
	}
	return h.EncryptKnownCallKeys(ctx, devices, ringDevices, plaintext)
}

func (h *WhatsmeowHost) EncryptKnownCallKeys(ctx context.Context, devices, ringDevices []types.JID, plaintext []byte) (DirectCallKeys, error) {
	if err := h.validateSender(); err != nil {
		return DirectCallKeys{}, err
	}
	epoch := h.state.Epoch()
	unpadded, err := UnpadMessage(plaintext, 2)
	if err != nil {
		return DirectCallKeys{}, SetupError(err.Error())
	}
	internals := h.wa.DangerousInternals()
	participants, includeIdentity, err := internals.EncryptMessageForDevices(ctx, devices, internals.GenerateRequestID(), unpadded, nil, nil)
	if err != nil {
		return DirectCallKeys{}, SetupError(err.Error())
	}
	if err := h.state.EnsureEpoch(epoch); err != nil {
		return DirectCallKeys{}, err
	}
	encrypted := make(map[types.JID]signaling.OfferDeviceKey, len(participants))
	for i := range participants {
		participant := &participants[i]
		jid, ok := participant.Attrs["jid"].(types.JID)
		if participant.Tag != "to" || !ok {
			continue
		}
		enc, ok := participant.GetOptionalChildByTag("enc")
		if !ok {
			continue
		}
		ciphertext, ok := enc.Content.([]byte)
		if !ok {
			continue
		}
		encType, _ := enc.Attrs["type"].(string)
		encrypted[jid] = signaling.OfferDeviceKey{DeviceJID: jid, Ciphertext: ciphertext, EncType: encType}
	}
	deviceKeys := make([]signaling.OfferDeviceKey, 0, len(devices))
	for _, device := range devices {
		if key, ok := encrypted[device]; ok {
			deviceKeys = append(deviceKeys, key)
		}
	}
	if len(deviceKeys) == 0 {
		return DirectCallKeys{}, ErrNoDevices
	}
	var deviceIdentity []byte
	if includeIdentity {
		if h.wa.Store.Account == nil {
			return DirectCallKeys{}, ErrMissingDeviceIdentity
		}
		identity, ok := internals.MakeDeviceIdentityNode().Content.([]byte)
		if !ok {
			return DirectCallKeys{}, ErrMissingDeviceIdentity
		}
		deviceIdentity = identity
	}
	return DirectCallKeys{
		DeviceKeys:     deviceKeys,
		RingDevices:    append([]types.JID(nil), ringDevices...),
		DeviceIdentity: deviceIdentity,
	}, nil
}

func (h *WhatsmeowHost) Decrypt(ctx context.Context, peer types.JID, encType EncType, ciphertext []byte) ([]byte, error) {
	var isPreKey bool
	switch encType {
	case EncTypePreKeyMessage:
		isPreKey = true
	case EncTypeMessage:
	default:
		return nil, DecryptError(fmt.Sprintf("unsupported envelope type %s", encType))
	}
	child := &waBinary.Node{
		Tag:     "enc",
		Attrs:   waBinary.Attrs{"type": encType.String(), "v": "3"},
		Content: append([]byte(nil), ciphertext...),
	}
	plaintext, _, err := h.wa.DangerousInternals().DecryptDM(ctx, child, peer, isPreKey, time.Now())
	if err != nil {
		return nil, DecryptError(err.Error())
	}
	return plaintext, nil
}

func (h *WhatsmeowHost) ReadToken(ctx context.Context, peer types.JID) ([]byte, error) {
	token, err := h.wa.DangerousInternals().EnsureTCToken(ctx, peer)
	if err != nil {
		return nil, nil
	}
	return token, nil
}

func shouldIssueTCToken(jid types.JID, senderTimestamp time.Time, now time.Time) bool {
	jid = jid.ToNonAD()
	if jid.Server != types.DefaultUserServer && jid.Server != types.HiddenUserServer {
		return false
	}
	if jid.User == types.PSAJID.User || jid.IsBot() {
		return false
	}
	if senderTimestamp.IsZero() {
		return true
	}
	return now.Unix()/tcTokenBucketSeconds > senderTimestamp.Unix()/tcTokenBucketSeconds
}

func (h *WhatsmeowHost) IssueToken(ctx context.Context, peer types.JID) {
	internals := h.wa.DangerousInternals()
	storage := internals.ResolveTCTokenStorageLID(ctx, peer)
	if shouldIssueTCToken(storage, internals.GetTCTokenSenderTS(storage), time.Now()) {
		go internals.IssuePrivacyTokenAndSave(storage, time.Now())
	}
}

func (h *WhatsmeowHost) SendNode(ctx context.Context, node waBinary.Node) error {
	if err := h.wa.DangerousInternals().SendNode(ctx, node); err != nil {
		return SendError(err)
	}
	return nil
}

func (h *WhatsmeowHost) WatchAck(id string) (*CallAck, error) {
	h.ackMu.Lock()
	if _, exists := h.ackWaits[id]; exists {
		h.ackMu.Unlock()
		return nil, ResponseError(ErrDuplicateCallRequestID.Error())
	}
	h.ackWaits[id] = struct{}{}
	h.ackMu.Unlock()
	internals := h.wa.DangerousInternals()
	ch := internals.WaitResponse(id)
	var receivedMu sync.Mutex
	received := false
	wait := func(ctx context.Context) (*waBinary.Node, error) {
		select {
		case node, ok := <-ch:
			if !ok || node == nil {
				return nil, ResponseError("response channel closed")
			}
			receivedMu.Lock()
			received = true
			receivedMu.Unlock()
			return node, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	release := func() {
		receivedMu.Lock()
		done := received
		receivedMu.Unlock()
		if !done {
			select {
			case node, ok := <-ch:
				done = ok && node != nil
			default:
			}
		}
		if !done {
			internals.CancelResponse(id, ch)
		}
		h.ackMu.Lock()
		delete(h.ackWaits, id)
		h.ackMu.Unlock()
	}
	return NewCallAck(wait, release), nil
}

type WhatsmeowOptions struct {
	Registry *engine.CallRegistry
	Fanout   GroupEpochFanouter
	Now      func() time.Time
}

func NewWhatsmeowClient(wa *whatsmeow.Client, opts WhatsmeowOptions) (*Client, error) {
	if wa == nil {
		return nil, ErrNilWhatsmeowClient
	}
	host := NewWhatsmeowHost(wa, opts.Registry)
	internals := wa.DangerousInternals()
	client := NewClient(host, ClientOptions{
		Dispatch: func(evt any) { internals.DispatchEvent(evt) },
		SendAck: func(ctx context.Context, node *waBinary.Node) error {
			internals.SendAck(ctx, node, 0)
			return nil
		},
		Fanout: opts.Fanout,
		Now:    opts.Now,
	})
	if err := InstallCallHook(wa, func(ctx context.Context, node *waBinary.Node) {
		if !client.HandleCallStanza(ctx, node) {
			internals.SendAck(ctx, node, 0)
		}
	}); err != nil {
		return nil, err
	}
	return client, nil
}

func InstallCallHook(wa *whatsmeow.Client, handle func(ctx context.Context, node *waBinary.Node)) error {
	if wa == nil {
		return ErrNilWhatsmeowClient
	}
	if wa.IsConnected() {
		return ErrHookAfterConnect
	}
	clientValue := reflect.ValueOf(wa).Elem()
	if clientValue.Kind() != reflect.Struct {
		return ErrHookLayoutChanged
	}
	field := clientValue.FieldByName("nodeHandlers")
	contextType := reflect.TypeOf((*context.Context)(nil)).Elem()
	nodeType := reflect.TypeOf((*waBinary.Node)(nil))
	if !field.IsValid() ||
		!field.CanAddr() ||
		field.Kind() != reflect.Map ||
		field.Type().Key().Kind() != reflect.String ||
		field.Type().Elem().Kind() != reflect.Func ||
		field.Type().Elem().NumIn() != 2 ||
		field.Type().Elem().In(0) != contextType ||
		field.Type().Elem().In(1) != nodeType ||
		field.Type().Elem().NumOut() != 0 {
		return ErrHookLayoutChanged
	}
	handlers := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	if handlers.IsNil() {
		return ErrHookUnavailable
	}
	callHandler := reflect.MakeFunc(field.Type().Elem(), func(args []reflect.Value) []reflect.Value {
		ctx, _ := args[0].Interface().(context.Context)
		if ctx == nil {
			ctx = context.Background()
		}
		node, _ := args[1].Interface().(*waBinary.Node)
		if node != nil {
			handle(ctx, node)
		}
		return nil
	})
	handlers.SetMapIndex(reflect.ValueOf("call"), callHandler)
	return nil
}
