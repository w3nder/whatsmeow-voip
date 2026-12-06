package voip

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"go.mau.fi/libsignal/keys/prekey"
	"go.mau.fi/libsignal/protocol"
	"go.mau.fi/libsignal/session"
	"go.mau.fi/libsignal/signalerror"
	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/store"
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
	wa                   *whatsmeow.Client
	state                *DirectCallState
	ackMu                sync.Mutex
	ackWaits             map[string]struct{}
	abProps              *ABPropsCache
	abPropsFetchDisabled atomic.Bool
}

func NewWhatsmeowHost(wa *whatsmeow.Client, registry *engine.CallRegistry) *WhatsmeowHost {
	if registry == nil {
		registry = engine.NewCallRegistry()
	}
	return &WhatsmeowHost{wa: wa, state: NewDirectCallState(registry), ackWaits: make(map[string]struct{}), abProps: NewABPropsCache()}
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
	var alias types.JID
	var server string
	var err error
	switch peer.Server {
	case types.HiddenUserServer, types.HostedLIDServer:
		alias, err = h.wa.Store.LIDs.GetPNForLID(ctx, types.NewJID(peer.User, types.HiddenUserServer))
		server = types.DefaultUserServer
		if peer.Server == types.HostedLIDServer {
			server = types.HostedServer
		}
	case types.DefaultUserServer, types.HostedServer:
		alias, err = h.wa.Store.LIDs.GetLIDForPN(ctx, types.NewJID(peer.User, types.DefaultUserServer))
		server = types.HiddenUserServer
		if peer.Server == types.HostedServer {
			server = types.HostedLIDServer
		}
	default:
		return types.JID{}, false
	}
	if err != nil || alias.User == "" {
		return types.JID{}, false
	}
	return types.JID{User: alias.User, Server: server, Device: peer.Device, RawAgent: peer.RawAgent, Integrator: peer.Integrator}, true
}

func (h *WhatsmeowHost) LearnIdentity(ctx context.Context, lid, pn types.JID, offline, hasUsername bool) error {
	if hasUsername && h.usernamePrivacyHidesMapping() {
		return nil
	}
	if h.wa.Store == nil || h.wa.Store.LIDs == nil {
		return ErrCallEndedDuringSetup
	}
	lid = types.NewJID(lid.User, types.HiddenUserServer)
	pn = types.NewJID(pn.User, types.DefaultUserServer)
	known, err := h.wa.Store.LIDs.GetPNForLID(ctx, lid)
	if err != nil {
		if offline {
			return nil
		}
		return SetupError(err.Error())
	}
	if !known.IsEmpty() && known.User != pn.User {
		h.reconcileLIDMapping(pn)
		return nil
	}
	err = h.wa.Store.LIDs.PutLIDMapping(ctx, lid, pn)
	if offline {
		return nil
	}
	if err != nil {
		return SetupError(err.Error())
	}
	if err := h.wa.Store.Sessions.MigratePNToLID(ctx, pn, lid); err != nil {
		return SetupError(err.Error())
	}
	return nil
}

func (h *WhatsmeowHost) reconcileLIDMapping(pn types.JID) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), CallServiceRequestTimeout)
		defer cancel()
		users, err := h.wa.GetUserInfo(ctx, []types.JID{pn})
		if err != nil {
			vlog().Debug("voip: LID reconcile usync query failed", "error", err)
			return
		}
		for jid, user := range users {
			if user.LID.IsEmpty() {
				continue
			}
			if err := h.wa.Store.Sessions.MigratePNToLID(ctx, jid.ToNonAD(), user.LID.ToNonAD()); err != nil {
				vlog().Warn("voip: LID reconcile migration failed", "error", err)
			}
		}
	}()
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

func (h *WhatsmeowHost) WouldEmitPkmsg(ctx context.Context, device types.JID) (bool, error) {
	target := device
	if device.Server == types.DefaultUserServer {
		if lid, ok := h.currentLID(ctx, device); ok {
			target = lid
			target.Device = device.Device
		}
	}
	sess, err := h.wa.Store.LoadSession(ctx, target.SignalAddress())
	if err != nil {
		return false, err
	}
	if sess == nil || sess.IsFresh() {
		return true, nil
	}
	state := sess.SessionState()
	return state == nil || state.HasUnacknowledgedPreKeyMessage(), nil
}

func (h *WhatsmeowHost) HasAccount() bool {
	return h.wa.Store != nil && h.wa.Store.Account != nil
}

func (h *WhatsmeowHost) DispatchEvent(evt any) {
	h.wa.DangerousInternals().DispatchEvent(evt)
}

func (h *WhatsmeowHost) SendAck(ctx context.Context, node *waBinary.Node) error {
	h.wa.DangerousInternals().SendAck(ctx, node, 0)
	return nil
}

func (h *WhatsmeowHost) PrepareKeys(ctx context.Context, peer types.JID, plaintext []byte) (DirectCallKeys, error) {
	role := h.SendingIdentityRole()
	if role.Validate() != nil {
		return DirectCallKeys{}, ErrMissingDeviceIdentity
	}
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
	if !h.HasAccount() && role.RequiresAccount() {
		wouldPkmsg := make([]bool, 0, len(devices))
		for _, device := range devices {
			if err := h.state.EnsureEpoch(epoch); err != nil {
				return DirectCallKeys{}, err
			}
			pkmsg, err := h.WouldEmitPkmsg(ctx, device)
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
	encrypted, includeIdentity, err := h.encryptForDevices(ctx, devices, plaintext)
	if err != nil {
		return DirectCallKeys{}, SetupError(err.Error())
	}
	if err := h.state.EnsureEpoch(epoch); err != nil {
		return DirectCallKeys{}, err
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
		identity, ok := h.wa.DangerousInternals().MakeDeviceIdentityNode().Content.([]byte)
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

type signalTargets struct {
	identities map[types.JID]types.JID
	owners     map[string]types.JID
	addresses  []string
}

func (h *WhatsmeowHost) resolveSignalTargets(ctx context.Context, devices []types.JID) (signalTargets, error) {
	device := h.wa.Store
	internals := h.wa.DangerousInternals()
	ownPN, ownLID := device.GetJID(), device.GetLID()
	var pnDevices []types.JID
	for _, jid := range devices {
		if jid.Server == types.DefaultUserServer {
			pnDevices = append(pnDevices, jid)
		}
	}
	lidMappings, err := device.LIDs.GetManyLIDsForPNs(ctx, pnDevices)
	if err != nil {
		return signalTargets{}, fmt.Errorf("failed to fetch LID mappings: %w", err)
	}
	targets := signalTargets{
		identities: make(map[types.JID]types.JID, len(devices)),
		owners:     make(map[string]types.JID, len(devices)),
		addresses:  make([]string, 0, len(devices)),
	}
	for _, jid := range devices {
		if jid == ownPN || jid == ownLID {
			continue
		}
		identity := jid
		if jid.Server == types.DefaultUserServer {
			if lid, ok := lidMappings[jid]; ok && !lid.IsEmpty() {
				internals.MigrateSessionStore(ctx, jid, lid)
				identity = lid
			}
		}
		targets.identities[jid] = identity
		address := identity.SignalAddress().String()
		targets.addresses = append(targets.addresses, address)
		targets.owners[address] = jid
	}
	return targets, nil
}

func (h *WhatsmeowHost) AssertSessions(ctx context.Context, devices []types.JID) error {
	if err := h.validateSender(); err != nil {
		return err
	}
	if len(devices) == 0 {
		return nil
	}
	device := h.wa.Store
	targets, err := h.resolveSignalTargets(ctx, devices)
	if err != nil {
		return err
	}
	existing, ctx, err := device.WithCachedSessions(ctx, targets.addresses)
	if err != nil {
		return err
	}
	var missing []types.JID
	for _, address := range targets.addresses {
		if !existing[address] {
			missing = append(missing, targets.owners[address])
		}
	}
	if len(missing) == 0 {
		return nil
	}
	bundles := h.wa.DangerousInternals().FetchPreKeysNoError(ctx, missing)
	if bundles == nil {
		return fmt.Errorf("failed to fetch prekeys for %d device(s)", len(missing))
	}
	for _, jid := range missing {
		bundle, ok := bundles[jid]
		if !ok || bundle == nil {
			vlog().Warn("call: no prekey bundle for device", "device", jid.String())
			continue
		}
		identity := targets.identities[jid]
		builder := session.NewBuilderFromSignal(device, identity.SignalAddress(), store.SignalProtobufSerializer)
		if err := h.processBundle(ctx, builder, identity, bundle); err != nil {
			if ctx.Err() != nil {
				return err
			}
			vlog().Warn("call: failed to establish session", "device", jid.String(), "error", err)
		}
	}
	if err := device.PutCachedSessions(ctx); err != nil {
		return fmt.Errorf("failed to save cached sessions: %w", err)
	}
	return nil
}

func (h *WhatsmeowHost) processBundle(ctx context.Context, builder *session.Builder, to types.JID, bundle *prekey.Bundle) error {
	err := builder.ProcessBundle(ctx, bundle)
	if h.wa.AutoTrustIdentity && errors.Is(err, signalerror.ErrUntrustedIdentity) {
		if err = h.wa.DangerousInternals().ClearUntrustedIdentity(ctx, to); err != nil {
			return fmt.Errorf("failed to clear untrusted identity: %w", err)
		}
		err = builder.ProcessBundle(ctx, bundle)
	}
	if err != nil {
		return fmt.Errorf("failed to process prekey bundle: %w", err)
	}
	return nil
}

func (h *WhatsmeowHost) encryptForDevices(ctx context.Context, devices []types.JID, plaintext []byte) (map[types.JID]signaling.OfferDeviceKey, bool, error) {
	device := h.wa.Store
	targets, err := h.resolveSignalTargets(ctx, devices)
	if err != nil {
		return nil, false, err
	}
	existing, ctx, err := device.WithCachedSessions(ctx, targets.addresses)
	if err != nil {
		return nil, false, err
	}
	var missing []types.JID
	for address, exists := range existing {
		if !exists {
			missing = append(missing, targets.owners[address])
		}
	}
	bundles := h.wa.DangerousInternals().FetchPreKeysNoError(ctx, missing)
	encrypted := make(map[types.JID]signaling.OfferDeviceKey, len(targets.identities))
	includeIdentity := false
	for _, jid := range devices {
		identity, ok := targets.identities[jid]
		if !ok {
			continue
		}
		key, err := h.encryptForDevice(ctx, plaintext, identity, bundles[jid], existing)
		if err != nil {
			if ctx.Err() != nil {
				return nil, false, err
			}
			vlog().Warn("call: failed to encrypt call key", "device", jid.String(), "error", err)
			continue
		}
		key.DeviceJID = jid
		encrypted[jid] = key
		if key.EncType == EncTypePreKeyMessage.String() && h.wa.MessengerConfig == nil {
			includeIdentity = true
		}
	}
	if err := device.PutCachedSessions(ctx); err != nil {
		return nil, false, fmt.Errorf("failed to save cached sessions: %w", err)
	}
	return encrypted, includeIdentity, nil
}

func (h *WhatsmeowHost) encryptForDevice(ctx context.Context, plaintext []byte, to types.JID, bundle *prekey.Bundle, existing map[string]bool) (signaling.OfferDeviceKey, error) {
	address := to.SignalAddress()
	builder := session.NewBuilderFromSignal(h.wa.Store, address, store.SignalProtobufSerializer)
	if bundle != nil {
		if err := h.processBundle(ctx, builder, to, bundle); err != nil {
			return signaling.OfferDeviceKey{}, err
		}
	} else {
		exists, checked := existing[address.String()]
		if !checked {
			var err error
			if exists, err = h.wa.Store.ContainsSession(ctx, address); err != nil {
				return signaling.OfferDeviceKey{}, err
			}
		}
		if !exists {
			return signaling.OfferDeviceKey{}, fmt.Errorf("%w with %s", whatsmeow.ErrNoSession, address.String())
		}
	}
	ciphertext, err := session.NewCipher(builder, address).Encrypt(ctx, plaintext)
	if err != nil {
		return signaling.OfferDeviceKey{}, fmt.Errorf("cipher encryption failed: %w", err)
	}
	encType := EncTypeMessage
	if ciphertext.Type() == protocol.PREKEY_TYPE {
		encType = EncTypePreKeyMessage
	}
	return signaling.OfferDeviceKey{Ciphertext: ciphertext.Serialize(), EncType: encType.String()}, nil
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
	ch := h.wa.DangerousInternals().WaitResponse(id)
	wait := func(ctx context.Context) (*waBinary.Node, error) {
		select {
		case node, ok := <-ch:
			if !ok || node == nil {
				return nil, ResponseError("response channel closed")
			}
			return node, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	release := func() {
		h.ackMu.Lock()
		delete(h.ackWaits, id)
		h.ackMu.Unlock()
	}
	return NewCallAck(wait, release), nil
}

type WhatsmeowOptions struct {
	Registry            *engine.CallRegistry
	Now                 func() time.Time
	DisableABPropsFetch bool
}

func NewWhatsmeowClient(wa *whatsmeow.Client, opts WhatsmeowOptions) (*Client, error) {
	if wa == nil {
		return nil, ErrNilWhatsmeowClient
	}
	host := NewWhatsmeowHost(wa, opts.Registry)
	host.SetABPropsFetch(!opts.DisableABPropsFetch)
	internals := wa.DangerousInternals()
	client := NewClient(host, ClientOptions{Now: opts.Now})
	if err := InstallCallHook(wa, func(ctx context.Context, node *waBinary.Node) {
		if !client.HandleCallStanza(ctx, node) {
			internals.SendAck(ctx, node, 0)
		}
	}); err != nil {
		return nil, err
	}
	wa.AddEventHandler(host.handleConnectionEvent)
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
