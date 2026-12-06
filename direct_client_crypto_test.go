package voip

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"go.mau.fi/libsignal/ecc"
	"go.mau.fi/libsignal/keys/identity"
	"go.mau.fi/libsignal/keys/prekey"
	"go.mau.fi/libsignal/session"
	"go.mau.fi/libsignal/util/optional"
	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/util/keys"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

type memSignalStore struct {
	store.NoopStore
	mu         sync.Mutex
	identities map[string][32]byte
	sessions   map[string][]byte
	preKeys    map[uint32]*keys.PreKey
	lidToPN    map[types.JID]types.JID
	pnToLID    map[types.JID]types.JID
	migrations [][2]types.JID
	putSession int
	putBatches int
	failWrites bool
	tokens     map[types.JID]store.PrivacyToken
}

var errSessionWriteRefused = errors.New("injected session write failure")

func (m *memSignalStore) PutPrivacyTokens(_ context.Context, tokens ...store.PrivacyToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tokens == nil {
		m.tokens = make(map[types.JID]store.PrivacyToken)
	}
	for _, token := range tokens {
		m.tokens[token.User] = token
	}
	return nil
}

func (m *memSignalStore) GetPrivacyToken(_ context.Context, user types.JID) (*store.PrivacyToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	token, ok := m.tokens[user]
	if !ok {
		return nil, nil
	}
	return &token, nil
}

func (m *memSignalStore) setFailWrites(fail bool) {
	m.mu.Lock()
	m.failWrites = fail
	m.mu.Unlock()
}

func newMemSignalStore() *memSignalStore {
	return &memSignalStore{
		identities: make(map[string][32]byte),
		sessions:   make(map[string][]byte),
		preKeys:    make(map[uint32]*keys.PreKey),
		lidToPN:    make(map[types.JID]types.JID),
		pnToLID:    make(map[types.JID]types.JID),
	}
}

func (m *memSignalStore) PutIdentity(_ context.Context, address string, key [32]byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.identities[address] = key
	return nil
}

func (m *memSignalStore) IsTrustedIdentity(_ context.Context, address string, key [32]byte) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	known, ok := m.identities[address]
	return !ok || known == key, nil
}

func (m *memSignalStore) GetSession(_ context.Context, address string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[address], nil
}

func (m *memSignalStore) HasSession(_ context.Context, address string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.sessions[address]
	return ok, nil
}

func (m *memSignalStore) GetManySessions(_ context.Context, addresses []string) (map[string][]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string][]byte, len(addresses))
	for _, address := range addresses {
		out[address] = m.sessions[address]
	}
	return out, nil
}

func (m *memSignalStore) PutSession(_ context.Context, address string, session []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failWrites {
		return errSessionWriteRefused
	}
	m.putSession++
	m.sessions[address] = session
	return nil
}

func (m *memSignalStore) PutManySessions(_ context.Context, sessions map[string][]byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failWrites {
		return errSessionWriteRefused
	}
	m.putBatches++
	for address, session := range sessions {
		m.sessions[address] = session
	}
	return nil
}

func (m *memSignalStore) MigratePNToLID(_ context.Context, pn, lid types.JID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.migrations = append(m.migrations, [2]types.JID{pn, lid})
	pnPrefix := pn.SignalAddressUser() + ":"
	lidUser := lid.SignalAddressUser()
	for address, session := range m.sessions {
		if !strings.HasPrefix(address, pnPrefix) {
			continue
		}
		m.sessions[lidUser+":"+strings.TrimPrefix(address, pnPrefix)] = session
		delete(m.sessions, address)
	}
	return nil
}

func (m *memSignalStore) migrated() [][2]types.JID {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][2]types.JID(nil), m.migrations...)
}

func (m *memSignalStore) GetPreKey(_ context.Context, id uint32) (*keys.PreKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.preKeys[id], nil
}

func (m *memSignalStore) RemovePreKey(_ context.Context, id uint32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.preKeys, id)
	return nil
}

func (m *memSignalStore) PutLIDMapping(_ context.Context, lid, pn types.JID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lidToPN[lid] = pn
	m.pnToLID[pn] = lid
	return nil
}

func (m *memSignalStore) GetPNForLID(_ context.Context, lid types.JID) (types.JID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lidToPN[lid.ToNonAD()], nil
}

func (m *memSignalStore) GetLIDForPN(_ context.Context, pn types.JID) (types.JID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pnToLID[pn.ToNonAD()], nil
}

func (m *memSignalStore) GetManyLIDsForPNs(_ context.Context, pns []types.JID) (map[types.JID]types.JID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[types.JID]types.JID, len(pns))
	for _, pn := range pns {
		if lid, ok := m.pnToLID[pn.ToNonAD()]; ok {
			lid.Device = pn.Device
			out[pn] = lid
		}
	}
	return out, nil
}

type signalPeer struct {
	jid   types.JID
	mem   *memSignalStore
	wa    *whatsmeow.Client
	host  *WhatsmeowHost
	other *keys.PreKey
}

func newSignalPeer(jid types.JID, registrationID uint32) *signalPeer {
	mem := newMemSignalStore()
	identityKey := keys.NewKeyPair()
	preKey := keys.NewPreKey(7)
	mem.preKeys[preKey.KeyID] = preKey
	id := jid
	device := &store.Device{
		IdentityKey:    identityKey,
		SignedPreKey:   identityKey.CreateSignedPreKey(1),
		RegistrationID: registrationID,
		ID:             &id,
		LID:            jid,
		Account:        &waAdv.ADVSignedDeviceIdentity{Details: []byte{1, 2, 3}},
		Identities:     mem,
		Sessions:       mem,
		PreKeys:        mem,
		SenderKeys:     mem,
		AppStateKeys:   mem,
		AppState:       mem,
		Contacts:       mem,
		ChatSettings:   mem,
		MsgSecrets:     mem,
		PrivacyTokens:  mem,
		NCTSalt:        mem,
		EventBuffer:    mem,
		LIDs:           mem,
	}
	wa := whatsmeow.NewClient(device, nil)
	return &signalPeer{jid: jid, mem: mem, wa: wa, host: NewWhatsmeowHost(wa, nil), other: preKey}
}

func (p *signalPeer) bundle() *prekey.Bundle {
	device := p.wa.Store
	return prekey.NewBundle(device.RegistrationID, uint32(p.jid.Device),
		optional.NewOptionalUint32(p.other.KeyID), device.SignedPreKey.KeyID,
		ecc.NewDjbECPublicKey(*p.other.Pub), ecc.NewDjbECPublicKey(*device.SignedPreKey.Pub), *device.SignedPreKey.Signature,
		identity.NewKey(ecc.NewDjbECPublicKey(*device.IdentityKey.Pub)))
}

func (p *signalPeer) processBundle(t *testing.T, remote *signalPeer) {
	t.Helper()
	builder := session.NewBuilderFromSignal(p.wa.Store, remote.jid.SignalAddress(), store.SignalProtobufSerializer)
	if err := builder.ProcessBundle(context.Background(), remote.bundle()); err != nil {
		t.Fatalf("process bundle: %v", err)
	}
}

func offerEncChild(t *testing.T, key signaling.OfferDeviceKey, to, creator types.JID) waBinary.Node {
	t.Helper()
	offer := signaling.BuildOffer(&signaling.OfferParams{CallID: "CALLKEYLAYOUT", To: to, CallCreator: creator, DeviceKeys: []signaling.OfferDeviceKey{key}})
	for _, action := range offer.GetChildren() {
		if enc, ok := action.GetOptionalChildByTag("enc"); ok {
			return enc
		}
	}
	t.Fatal("offer carries no enc child")
	return waBinary.Node{}
}

func paddedCallKey(t *testing.T, pad byte) []byte {
	t.Helper()
	message := EncodeCallKeyMessage(bytes.Repeat([]byte{0x5a}, 32))
	return append(message, bytes.Repeat([]byte{pad}, int(pad))...)
}

func TestCallKeyEnvelopeKeepsTheCallersPaddingByteForByte(t *testing.T) {
	ctx := context.Background()
	alice := newSignalPeer(types.JID{User: "100000000000001", Server: types.HiddenUserServer, Device: 3}, 11)
	bob := newSignalPeer(types.JID{User: "200000000000002", Server: types.HiddenUserServer, Device: 5}, 22)
	alice.processBundle(t, bob)

	for pad := byte(1); pad <= 16; pad++ {
		plaintext := paddedCallKey(t, pad)
		keys, err := alice.host.EncryptKnownCallKeys(ctx, []types.JID{bob.jid}, []types.JID{bob.jid}, plaintext)
		if err != nil {
			t.Fatalf("pad %d: encrypt: %v", pad, err)
		}
		if len(keys.DeviceKeys) != 1 || keys.DeviceKeys[0].DeviceJID != bob.jid {
			t.Fatalf("pad %d: device keys %+v", pad, keys.DeviceKeys)
		}
		key := keys.DeviceKeys[0]
		if key.EncType != "pkmsg" {
			t.Fatalf("pad %d: an unacknowledged session must emit pkmsg, got %q", pad, key.EncType)
		}
		if keys.DeviceIdentity == nil {
			t.Fatalf("pad %d: pkmsg requires the device identity", pad)
		}
		enc := offerEncChild(t, key, bob.jid, alice.jid)
		if enc.Attrs["v"] != "2" || enc.Attrs["type"] != "pkmsg" || enc.Attrs["count"] != "0" {
			t.Fatalf("pad %d: enc attrs %+v", pad, enc.Attrs)
		}
		if !bytes.Equal(enc.Content.([]byte), key.Ciphertext) {
			t.Fatalf("pad %d: enc content is not the signal ciphertext", pad)
		}
		received, err := bob.host.Decrypt(ctx, alice.jid, EncTypePreKeyMessage, key.Ciphertext)
		if err != nil {
			t.Fatalf("pad %d: decrypt: %v", pad, err)
		}
		if !bytes.Equal(received, plaintext) {
			t.Fatalf("pad %d: signal plaintext differs from the padded call key\n got %x\nwant %x", pad, received, plaintext)
		}
		unpadded, err := UnpadMessage(received, 2)
		if err != nil {
			t.Fatalf("pad %d: unpad: %v", pad, err)
		}
		callKey, ok, err := DecodeCallKeyMessage(unpadded)
		if err != nil || !ok || !bytes.Equal(callKey, bytes.Repeat([]byte{0x5a}, 32)) {
			t.Fatalf("pad %d: decoded call key %x ok=%v err=%v", pad, callKey, ok, err)
		}
	}

	reply := paddedCallKey(t, 16)
	answer, err := bob.host.EncryptKnownCallKeys(ctx, []types.JID{alice.jid}, nil, reply)
	if err != nil {
		t.Fatalf("reply encrypt: %v", err)
	}
	if answer.DeviceKeys[0].EncType != "msg" || answer.DeviceIdentity != nil {
		t.Fatalf("a responder session emits msg without device identity, got %q identity=%v", answer.DeviceKeys[0].EncType, answer.DeviceIdentity != nil)
	}
	got, err := alice.host.Decrypt(ctx, bob.jid, EncTypeMessage, answer.DeviceKeys[0].Ciphertext)
	if err != nil || !bytes.Equal(got, reply) {
		t.Fatalf("reply decrypt: %x %v", got, err)
	}

	plaintext := paddedCallKey(t, 9)
	keys, err := alice.host.EncryptKnownCallKeys(ctx, []types.JID{bob.jid}, nil, plaintext)
	if err != nil {
		t.Fatalf("established encrypt: %v", err)
	}
	key := keys.DeviceKeys[0]
	if key.EncType != "msg" || keys.DeviceIdentity != nil {
		t.Fatalf("an acknowledged session emits msg without device identity, got %q", key.EncType)
	}
	enc := offerEncChild(t, key, bob.jid, alice.jid)
	if enc.Attrs["v"] != "2" || enc.Attrs["type"] != "msg" {
		t.Fatalf("enc attrs %+v", enc.Attrs)
	}
	received, err := bob.host.Decrypt(ctx, alice.jid, EncTypeMessage, key.Ciphertext)
	if err != nil || !bytes.Equal(received, plaintext) {
		t.Fatalf("established decrypt: %x %v", received, err)
	}
}

func TestCallKeyEncryptionSkipsDevicesWithoutSession(t *testing.T) {
	alice := newSignalPeer(types.JID{User: "100000000000001", Server: types.HiddenUserServer, Device: 3}, 11)
	stranger := types.JID{User: "300000000000003", Server: types.HiddenUserServer, Device: 1}
	if _, err := alice.host.EncryptKnownCallKeys(context.Background(), []types.JID{stranger, alice.jid}, nil, paddedCallKey(t, 4)); err != ErrNoDevices {
		t.Fatalf("err = %v", err)
	}
}

func TestWouldEmitPkmsgFollowsTheUnacknowledgedPreKeyState(t *testing.T) {
	ctx := context.Background()
	alice := newSignalPeer(types.JID{User: "100000000000001", Server: types.HiddenUserServer, Device: 3}, 11)
	bob := newSignalPeer(types.JID{User: "200000000000002", Server: types.HiddenUserServer, Device: 5}, 22)
	if pkmsg, err := alice.host.WouldEmitPkmsg(ctx, bob.jid); err != nil || !pkmsg {
		t.Fatalf("no session must emit pkmsg: %v %v", pkmsg, err)
	}
	alice.processBundle(t, bob)
	if pkmsg, err := alice.host.WouldEmitPkmsg(ctx, bob.jid); err != nil || !pkmsg {
		t.Fatalf("an unacknowledged session must still emit pkmsg: %v %v", pkmsg, err)
	}
	offer, err := alice.host.EncryptKnownCallKeys(ctx, []types.JID{bob.jid}, nil, paddedCallKey(t, 3))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bob.host.Decrypt(ctx, alice.jid, EncTypePreKeyMessage, offer.DeviceKeys[0].Ciphertext); err != nil {
		t.Fatal(err)
	}
	answer, err := bob.host.EncryptKnownCallKeys(ctx, []types.JID{alice.jid}, nil, paddedCallKey(t, 3))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.host.Decrypt(ctx, bob.jid, EncTypeMessage, answer.DeviceKeys[0].Ciphertext); err != nil {
		t.Fatal(err)
	}
	if pkmsg, err := alice.host.WouldEmitPkmsg(ctx, bob.jid); err != nil || pkmsg {
		t.Fatalf("an acknowledged session emits msg: %v %v", pkmsg, err)
	}
}

func TestAssertSessionsKeepsExistingSessionsAndFailsAnUnansweredFetch(t *testing.T) {
	ctx := context.Background()
	alice := newSignalPeer(types.JID{User: "100000000000001", Server: types.HiddenUserServer, Device: 3}, 11)
	bob := newSignalPeer(types.JID{User: "200000000000002", Server: types.HiddenUserServer, Device: 5}, 22)
	alice.processBundle(t, bob)
	if err := alice.host.AssertSessions(ctx, []types.JID{bob.jid, alice.jid}); err != nil {
		t.Fatalf("established sessions need no fetch: %v", err)
	}
	stranger := types.JID{User: "300000000000003", Server: types.HiddenUserServer, Device: 1}
	if err := alice.host.AssertSessions(ctx, []types.JID{bob.jid, stranger}); err == nil {
		t.Fatal("a prekey fetch that cannot be answered must fail the assertion")
	}
}

func (m *memSignalStore) sessionWrites() (single, batches int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.putSession, m.putBatches
}
