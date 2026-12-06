package voip

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
)

func (h *signalSendingHost) ReadToken(ctx context.Context, peer types.JID) ([]byte, error) {
	return h.signal.host.ReadToken(ctx, peer)
}

func placeCallEncrypting(t *testing.T, host *signalSendingHost, callID string, peer types.JID, devices []types.JID, audio *audioEndpoints) (*CallHandle, error) {
	t.Helper()
	callKey := randomCallKey()
	plaintext := encodeCallKey(callKey)
	keys, err := host.EncryptKnownCallKeys(context.Background(), devices, devices, plaintext)
	if err != nil {
		return nil, err
	}
	own := ownTestJID().ToNonAD()
	return placeCallPrepared(context.Background(), host, callID, peer, own, own, audio, nil, callKey, keys, host.state.Epoch())
}

func offerChildren(t *testing.T, host *fakeHost) []string {
	t.Helper()
	sent := host.sentNodes()
	if len(sent) != 1 || sent[0].Tag != "call" {
		t.Fatalf("sent %d stanzas", len(sent))
	}
	var tags []string
	for _, child := range sent[0].GetChildren()[0].GetChildren() {
		tags = append(tags, child.Tag)
	}
	return tags
}

func TestEncodedOpusOfferAdvertisesOnlyItsSelectedProfile(t *testing.T) {
	host := newSignalSendingHost()
	device := rekeyPeer()
	host.seedPeerSession(t, device)
	handle, err := placeCallEncrypting(t, host, "00abcdef0123456789abcdef00c0dec0", device.ToNonAD(), []types.JID{device}, encodedAudioEndpoints(t, media.AudioFormatOpus16kHz60ms))
	if err != nil {
		t.Fatalf("place encoded call: %v", err)
	}
	defer handle.HangupLocal()
	offer := host.sentNodes()[0].GetChildren()[0]
	var rates []string
	for _, child := range offer.GetChildren() {
		if child.Tag == "audio" {
			rates = append(rates, child.AttrGetter().String("rate"))
		}
	}
	if !slices.Equal(rates, []string{"16000"}) {
		t.Fatalf("audio rates = %v", rates)
	}
	session, ok := host.registry().Snapshot(handle.CallID())
	if !ok || session.AudioFormat == nil || *session.AudioFormat != media.AudioFormatOpus16kHz60ms {
		t.Fatalf("audio format = %+v", session)
	}
}

func TestPlaceCallAttachesStoredTctokenAsPrivacyNode(t *testing.T) {
	host := newSignalSendingHost()
	device := rekeyPeer()
	host.seedPeerSession(t, device)
	if err := host.signal.mem.PutPrivacyTokens(context.Background(), store.PrivacyToken{User: device.ToNonAD(), Token: []byte{0xAB, 0xCD, 0xEF}, Timestamp: time.Now()}); err != nil {
		t.Fatal(err)
	}
	handle, err := placeCallEncrypting(t, host, "00abcdef0123456789abcdef01234567", device.ToNonAD(), []types.JID{device}, pcmAudioEndpoints(t))
	if err != nil {
		t.Fatalf("place_call: %v", err)
	}
	defer handle.HangupLocal()
	children := host.sentNodes()[0].GetChildren()[0].GetChildren()
	if children[0].Tag != "privacy" {
		t.Fatalf("the stored tctoken must ride as the leading <privacy> child, got %v", offerChildren(t, host.fakeHost))
	}
	if content, _ := children[0].Content.([]byte); !bytes.Equal(content, []byte{0xAB, 0xCD, 0xEF}) {
		t.Fatalf("privacy = %x", content)
	}
}

func TestPlaceCallSkipsUndecryptableDeviceAndOffersTheRest(t *testing.T) {
	host := newSignalSendingHost()
	good0, good1, bad := lidJID("333333333333333", 0), lidJID("333333333333333", 1), lidJID("333333333333333", 2)
	host.seedPeerSession(t, good0)
	host.seedPeerSession(t, good1)
	callID := "00abcdef0123456789abcdef0123c0de"
	handle, err := placeCallEncrypting(t, host, callID, good0.ToNonAD(), []types.JID{good0, good1, bad}, pcmAudioEndpoints(t))
	if err != nil {
		t.Fatalf("place_call must succeed with surviving devices: %v", err)
	}
	defer handle.HangupLocal()
	if handle.CallID() != callID || host.sendAttempts() < 1 {
		t.Fatal("the offer for the surviving devices must be sent")
	}
	offer := host.sentNodes()[0].GetChildren()[0]
	destination, ok := offer.GetOptionalChildByTag("destination")
	if !ok {
		t.Fatal("multi-device offer carries a <destination>")
	}
	var addressed []types.JID
	for _, to := range destination.GetChildren() {
		if to.Tag == "to" {
			jid, _ := to.Attrs["jid"].(types.JID)
			addressed = append(addressed, jid)
		}
	}
	if !slices.Equal(addressed, []types.JID{good0, good1}) {
		t.Fatalf("only the devices with a session are addressed, got %v", addressed)
	}
	session, ok := host.registry().Snapshot(callID)
	if !ok {
		t.Fatal("the outgoing call is registered")
	}
	ring := append([]types.JID(nil), session.RingDevices...)
	slices.SortFunc(ring, func(a, b types.JID) int { return int(a.Device) - int(b.Device) })
	if !slices.Equal(ring, []types.JID{good0, good1, bad}) {
		t.Fatalf("ring_devices must be the full rung set, got %v", ring)
	}
}

func TestPlaceCallAllDevicesFailReturnsNoDevices(t *testing.T) {
	host := newSignalSendingHost()
	_, err := placeCallEncrypting(t, host, "00abcdef0123456789abcdef0123ba1d", rekeyPeer().ToNonAD(), []types.JID{rekeyPeer()}, pcmAudioEndpoints(t))
	if !errors.Is(err, ErrNoDevices) {
		t.Fatalf("every device failing to encrypt must surface as NoDevices, got %v", err)
	}
	if host.sendAttempts() != 0 {
		t.Fatal("no offer is sent when no device could be encrypted for")
	}
	if host.registry().ActiveCount() != 0 || host.state.PendingOutgoingLen() != 0 {
		t.Fatal("an unsendable offer must not register the call or park a pending entry")
	}
}

func TestPlaceCallPkmsgWithoutAccountRefuses(t *testing.T) {
	host := newSignalSendingHost()
	host.signal.wa.Store.Account = nil
	host.seedPeerSession(t, rekeyPeer())
	_, err := placeCallEncrypting(t, host, "00abcdef0123456789abcdef0123feed", rekeyPeer().ToNonAD(), []types.JID{rekeyPeer()}, pcmAudioEndpoints(t))
	if !errors.Is(err, ErrMissingDeviceIdentity) {
		t.Fatalf("a pkmsg offer with no ADV account must refuse before send, got %v", err)
	}
	if host.registry().ActiveCount() != 0 || host.state.PendingOutgoingLen() != 0 {
		t.Fatal("a refused offer must not register the call or park a pending entry")
	}
	if host.sendAttempts() != 0 {
		t.Fatal("a refused offer sends nothing")
	}
}

func TestCallPNCalleeWithoutKnownLIDIsRejected(t *testing.T) {
	own := newSignalPeer(ownTestJID(), 11)
	client := NewClient(own.host, ClientOptions{})
	audio := NewPCMAudio(1, 1)
	_, err := client.CallDirect(context.Background(), types.NewJID("559900000000", types.DefaultUserServer), CallOptions{AudioSource: audio, AudioSink: audio})
	var callErr *CallError
	if !errors.As(err, &callErr) || (callErr.Kind != CallErrorMedia && callErr.Kind != CallErrorSetup) {
		t.Fatalf("a PN callee with no resolvable LID must be rejected, got %v", err)
	}
}
