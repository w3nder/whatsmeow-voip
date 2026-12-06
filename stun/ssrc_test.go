package stun

import (
	"testing"

	"github.com/w3nder/whatsmeow-voip/internal/kat"
)

func TestSSRCMatchesKAT(t *testing.T) {
	k := kat.Load(t)
	callID := katString(t, k, "inputs", "callId")
	lid := katString(t, k, "inputs", "peerLid")
	if uint64(DeriveWasmParticipantSSRC(callID, lid, 0)) != katUint(t, k, "voip_crypto", "ssrc_slot0") {
		t.Fatal("slot0")
	}
	if uint64(DeriveWasmParticipantSSRC(callID, lid, 1)) != katUint(t, k, "voip_crypto", "ssrc_slot1") {
		t.Fatal("slot1")
	}
}

func TestVideoSSRCDiffersFromAudioSSRC(t *testing.T) {
	audio := DeriveWasmParticipantSSRC("CALL-ID-0001", "12345:0@lid", 0)
	video := DeriveVideoParticipantSSRC("CALL-ID-0001", "12345:0@lid")
	if audio == video {
		t.Fatal("audio and video ssrc collide")
	}
	if video != 0xf8d70484 {
		t.Fatalf("video ssrc %08x", video)
	}
}

func TestRelayStreamBundleUsesTheProtocolSlotOrder(t *testing.T) {
	if WasmRelayStreamSlotWords != wasmStreamSlotWords() {
		t.Fatal("slot words drifted")
	}
	callID := "CALL-ID-0001"
	participant := "12345:0@lid"
	bundle := DeriveWasmRelayStreamSSRCs(callID, participant)
	for i, slot := range WasmRelayStreamSlotWords {
		if bundle[i] != DeriveWasmParticipantSSRC(callID, participant, slot) {
			t.Fatalf("bundle[%d]", i)
		}
	}
	if bundle[0] != DeriveWasmParticipantSSRC(callID, participant, 0) {
		t.Fatal("bundle[0]")
	}
	if bundle[3] != DeriveVideoParticipantSSRC(callID, participant) {
		t.Fatal("bundle[3]")
	}
}

func TestFormatParticipantIDRules(t *testing.T) {
	cases := map[string]string{
		"12345@lid":            "12345:0@lid",
		"12345:6@lid":          "12345:6@lid",
		"12345@s.whatsapp.net": "12345@s.whatsapp.net",
	}
	for in, want := range cases {
		if got := FormatE2ESRTPParticipantID(in); got != want {
			t.Fatalf("%q: got %q want %q", in, got, want)
		}
	}
}
