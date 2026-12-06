package engine

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func TestAudioProducedCoversEveryIOMode(t *testing.T) {
	pcm := MediaStats{AudioFramesDecoded: 7}
	encoded := MediaStats{AudioFramesDelivered: 9}
	rescued := MediaStats{ForeignFramesDecoded: 4}
	if pcm.AudioProduced() != 7 || encoded.AudioProduced() != 9 || rescued.AudioProduced() != 4 {
		t.Fatal("audio produced mismatch")
	}
}

func TestSpecDebugRedactsCallSecrets(t *testing.T) {
	spec := MediaSessionSpec{
		Key:          MediaSessionKey{CallID: "cid", Generation: 3},
		Direction:    signaling.CallDirectionIncoming,
		SelfLID:      "1:0@lid",
		PeerLID:      "2:0@lid",
		CallKey:      bytes.Repeat([]byte{0xAB}, 32),
		SSRC:         1,
		Audio:        MediaAudioSpec{Format: media.AudioFormatMLOW16kHz60ms, IO: media.AudioIOPCM},
		RelayToken:   bytes.Repeat([]byte{0xCD}, 8),
		AuthToken:    bytes.Repeat([]byte{0xEF}, 8),
		RelayIP:      "127.0.0.1",
		RelayPort:    3478,
		IntegrityKey: bytes.Repeat([]byte{'k'}, 20),
		WarpMITagLen: 4,
		EnableMedia:  true,
		EnableSFrame: true,
	}
	for _, rendered := range []string{fmt.Sprintf("%v", spec), fmt.Sprintf("%#v", spec)} {
		if !strings.Contains(rendered, "[redacted]") || strings.Contains(rendered, "171") || strings.Contains(rendered, "205") {
			t.Fatalf("secret leaked: %s", rendered)
		}
	}
}

func TestTheSessionKeyIsPartOfTheIdentity(t *testing.T) {
	key := MediaSessionKey{CallID: "ABC", Generation: 12}
	if key.CallID != "ABC" || key.Generation != 12 {
		t.Fatal("fields")
	}
	if key == (MediaSessionKey{CallID: "ABC", Generation: 13}) {
		t.Fatal("generation must separate keys")
	}
}

func TestADirectPeerDebugRedactsItsCallKey(t *testing.T) {
	jid := types.NewJID("1", types.HiddenUserServer)
	peer := MediaDirectPeer{UserJID: jid, DeviceJID: jid, CallKey: bytes.Repeat([]byte{0x11}, 32)}
	rendered := fmt.Sprintf("%#v", peer)
	if !strings.Contains(rendered, "[redacted]") || strings.Contains(rendered, "17") {
		t.Fatalf("leaked: %s", rendered)
	}
}

func TestGroupRelayCredentialsNeverPrint(t *testing.T) {
	relay := &signaling.GroupCallRelay{
		UUID:            "uuid",
		ParticipantUUID: "participant",
		Key:             bytes.Repeat([]byte{0xAB}, 8),
		Tokens:          [][]byte{bytes.Repeat([]byte{0xCD}, 8)},
		AuthTokens:      [][]byte{bytes.Repeat([]byte{0xEF}, 8)},
		Endpoints:       []signaling.GroupCallRelayEndpoint{{RelayID: 1, RelayName: "relay"}},
	}
	jid := types.NewJID("1", types.HiddenUserServer)
	update := signaling.GroupCallUpdate{
		CallID:         "cid",
		CallCreator:    jid,
		TransactionID:  1,
		Media:          "audio",
		ConnectedLimit: 32,
		Joinable:       true,
		AVUpgradable:   true,
		Participants:   []signaling.GroupCallParticipant{signaling.NewGroupCallParticipant(jid, []signaling.GroupCallDevice{signaling.NewGroupCallDevice(jid)})},
		Relay:          relay,
	}
	group := MediaGroupSpec{CallCreator: jid, SelfJID: jid, InitialUpdate: update}
	rendered := fmt.Sprintf("%#v", group)
	if !strings.Contains(rendered, "[redacted]") {
		t.Fatalf("missing redaction: %s", rendered)
	}
	for _, secret := range []string{"171", "205", "239"} {
		if strings.Contains(rendered, secret) {
			t.Fatalf("relay credential leaked: %s", secret)
		}
	}
}

func TestTheNeutralEpochRedactsItsBytes(t *testing.T) {
	epoch := NewMediaGroupEpoch(bytes.Repeat([]byte{0x5A}, 32))
	rendered := fmt.Sprintf("%#v", epoch)
	if rendered != "MediaGroupEpoch([redacted])" || fmt.Sprintf("%v", epoch) != rendered {
		t.Fatalf("rendered %s", rendered)
	}
	if !bytes.Equal(epoch.Bytes(), bytes.Repeat([]byte{0x5A}, 32)) {
		t.Fatal("bytes")
	}
}

func TestMediaSetupErrorIsMatchesKind(t *testing.T) {
	var err error = NewMediaSetupError(MediaSetupRelay, "boom")
	if !errors.Is(err, &MediaSetupError{Kind: MediaSetupRelay}) || errors.Is(err, &MediaSetupError{Kind: MediaSetupConnect}) {
		t.Fatal("kind match")
	}
	if err.Error() != "relay setup failed: boom" {
		t.Fatal(err.Error())
	}
}
