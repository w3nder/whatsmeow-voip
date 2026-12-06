package voip

import (
	"context"
	"slices"
	"testing"

	"go.mau.fi/whatsmeow/types"
)

func placeOwnLID() types.JID {
	return types.JID{User: "111111111111111", Server: types.HiddenUserServer}
}

func pcmAudioEndpoints(t *testing.T) *audioEndpoints {
	t.Helper()
	audio := NewPCMAudio(1, 1)
	endpoints, err := CallOptions{AudioSource: audio, AudioSink: audio}.endpoints()
	if err != nil {
		t.Fatal(err)
	}
	return endpoints.audio
}

func placeCallWithKeys(t *testing.T, host *fakeHost, sender *signalPeer, callID string, peer types.JID, devices []types.JID) (*CallHandle, error) {
	t.Helper()
	host.tokenless.Store(true)
	callKey := randomCallKey()
	plaintext := encodeCallKey(callKey)
	keys, err := sender.host.EncryptKnownCallKeys(context.Background(), devices, devices, plaintext)
	if err != nil {
		t.Fatalf("call key fanout: %v", err)
	}
	own := sender.jid.ToNonAD()
	return placeCallPrepared(context.Background(), host, callID, peer, own, own, pcmAudioEndpoints(t), nil, callKey, keys, host.state.Epoch())
}

func TestPlaceCallBuildsAndSendsOffer(t *testing.T) {
	host := newFakeHost()
	own := newSignalPeer(placeOwnLID(), 11)
	device := types.JID{User: "333333333333333", Server: types.HiddenUserServer}
	peer := newSignalPeer(device, 22)
	own.processBundle(t, peer)
	callID := "00abcdef0123456789abcdef01234567"

	handle, err := placeCallWithKeys(t, host, own, callID, device.ToNonAD(), []types.JID{device})
	if err != nil {
		t.Fatalf("place_call: %v", err)
	}
	if handle.CallID() != callID {
		t.Fatalf("call id = %s", handle.CallID())
	}
	if host.sendAttempts() < 1 {
		t.Fatal("the offer must be sent")
	}
	if host.state.Registry().ActiveCount() != 1 {
		t.Fatal("the outgoing call is registered")
	}
	if host.state.PendingOutgoingLen() != 1 {
		t.Fatal("the relay-attach material must be parked pending the relay")
	}
	sent := host.sentNodes()
	if len(sent) != 1 || sent[0].Tag != "call" {
		t.Fatalf("sent %d stanzas", len(sent))
	}
	if id, _ := sent[0].Attrs["id"].(string); id == "" {
		t.Fatal("the offer <call> must carry a stanza id for ack correlation")
	}
	offer := sent[0].GetChildren()[0]
	if offer.Tag != "offer" || offer.AttrGetter().String("call-id") != callID {
		t.Fatalf("offer %s %v", offer.Tag, offer.Attrs)
	}
	if creator, _ := offer.Attrs["call-creator"].(types.JID); creator != placeOwnLID() {
		t.Fatalf("call-creator = %v", offer.Attrs["call-creator"])
	}
	var tags []string
	for _, child := range offer.GetChildren() {
		tags = append(tags, child.Tag)
	}
	if want := []string{"audio", "net", "capability", "enc", "encopt", "device-identity"}; !slices.Equal(tags, want) {
		t.Fatalf("children = %v", tags)
	}
	audio, _ := offer.GetOptionalChildByTag("audio")
	if audio.AttrGetter().String("rate") != "16000" {
		t.Fatalf("audio = %v", audio.Attrs)
	}
	enc, _ := offer.GetOptionalChildByTag("enc")
	if enc.AttrGetter().String("type") != "pkmsg" {
		t.Fatalf("enc = %v", enc.Attrs)
	}
	if content, _ := enc.Content.([]byte); len(content) == 0 {
		t.Fatal("the per-device <enc> must carry the encrypted callKey")
	}
	handle.HangupLocal()
}

func TestWarmCallKeyFanoutReusesDurableSessionLeases(t *testing.T) {
	host := newFakeHost()
	own := newSignalPeer(placeOwnLID(), 11)
	peerUser := types.JID{User: "333333333333333", Server: types.HiddenUserServer}
	devices := []types.JID{peerUser, {User: peerUser.User, Server: types.HiddenUserServer, Device: 1}}
	for i, device := range devices {
		own.processBundle(t, newSignalPeer(device, uint32(30+i)))
		if _, err := own.host.EncryptKnownCallKeys(context.Background(), []types.JID{device}, nil, []byte("warm lease")); err != nil {
			t.Fatalf("lease warmup: %v", err)
		}
	}
	singleBefore, batchesBefore := own.mem.sessionWrites()

	handle, err := placeCallWithKeys(t, host, own, "001234567890abcdef1234567890abcd", peerUser, devices)
	if err != nil {
		t.Fatalf("warm multi-device call: %v", err)
	}
	single, batches := own.mem.sessionWrites()
	if single != singleBefore {
		t.Fatalf("a warm call-key fanout must not write sessions one by one: %d -> %d", singleBefore, single)
	}
	if batches != batchesBefore+1 {
		t.Fatalf("the warm leases are committed in one batch, got %d batches", batches-batchesBefore)
	}
	sent := host.sentNodes()
	if len(sent) != 1 {
		t.Fatalf("sent %d stanzas", len(sent))
	}
	encs := 0
	for _, child := range sent[0].GetChildren()[0].GetChildren() {
		if child.Tag == "destination" {
			for _, to := range child.GetChildren() {
				if _, ok := to.GetOptionalChildByTag("enc"); ok {
					encs++
				}
			}
		}
	}
	if encs != len(devices) {
		t.Fatalf("every warm device receives its call key, got %d", encs)
	}
	handle.HangupLocal()
}
