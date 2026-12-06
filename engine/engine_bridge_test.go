package engine

import (
	"errors"
	"testing"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func bridgeSpec(generation uint64, callKey []byte) MediaSessionSpec {
	return MediaSessionSpec{
		Key:          MediaSessionKey{CallID: "CID", Generation: generation},
		Direction:    signaling.CallDirectionIncoming,
		SelfLID:      "1:0@lid",
		PeerLID:      "2:0@lid",
		CallKey:      callKey,
		SSRC:         1,
		Audio:        MediaAudioSpec{Format: media.AudioFormatMLOW16kHz60ms, IO: media.AudioIOPCM},
		RelayToken:   []byte{},
		AuthToken:    []byte{},
		RelayIP:      "127.0.0.1",
		RelayPort:    3478,
		IntegrityKey: []byte{},
		WarpMITagLen: 4,
	}
}

func TestTheSplitPreservesTheKeyMaterialAndIdentity(t *testing.T) {
	callKey := seqKey()
	parts, err := IntoEngineParts(bridgeSpec(42, callKey))
	if err != nil {
		t.Fatal(err)
	}
	if parts.Key.CallID != "CID" || parts.Key.Generation != 42 || parts.Group != nil {
		t.Fatalf("key %+v group %v", parts.Key, parts.Group)
	}
	if parts.Config.CallID != "CID" || string(parts.Config.CallKey) != string(callKey) || parts.Config.Direction != signaling.CallDirectionIncoming {
		t.Fatalf("config %v", parts.Config)
	}
}

func TestAShortCallKeyIsRefusedOnTheWayIn(t *testing.T) {
	_, err := IntoEngineParts(bridgeSpec(1, make([]byte, 8)))
	var setup *MediaSetupError
	if !errors.As(err, &setup) || setup.Kind != MediaSetupBadCallKey {
		t.Fatalf("got %v", err)
	}
}

func TestAZeroTimingFormatIsRefusedOnTheWayIn(t *testing.T) {
	spec := bridgeSpec(1, seqKey())
	spec.Audio.Format.SampleRate = 0
	_, err := IntoEngineParts(spec)
	var setup *MediaSetupError
	if !errors.As(err, &setup) || setup.Kind != MediaSetupBadAudioFormat {
		t.Fatalf("got %v", err)
	}
}
