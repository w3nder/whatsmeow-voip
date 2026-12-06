package warp

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/w3nder/whatsmeow-voip/internal/kat"
)

func loadInputs(t *testing.T) (map[string]any, []byte, []byte, uint32) {
	k := kat.Load(t)
	authKey := kat.Hex(t, k, "e2e_srtp", "peer_authKey")
	packet := kat.Hex(t, k, "inputs", "samplePacket")
	roc := uint32(k["inputs"].(map[string]any)["roc"].(float64))
	return k, authKey, packet, roc
}

func TestMITagMatchesKAT(t *testing.T) {
	k, authKey, packet, roc := loadInputs(t)
	tag := ComputeMITag(authKey, packet, roc)
	want := k["e2e_srtp"].(map[string]any)["warp_mi_tag4"].(string)
	if got := hex.EncodeToString(tag[:MITagLen]); got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestVerifyRejectsForgedAndMisshapenTags(t *testing.T) {
	_, authKey, packet, roc := loadInputs(t)
	tag := ComputeMITag(authKey, packet, roc)
	good := tag[:MITagLen]
	if !VerifyMITag(authKey, packet, roc, MITagLen, good) {
		t.Fatal("valid tag rejected")
	}
	forged := bytes.Clone(good)
	forged[0] ^= 1
	if VerifyMITag(authKey, packet, roc, MITagLen, forged) {
		t.Fatal("forged tag accepted")
	}
	if VerifyMITag(authKey, packet, roc+1, MITagLen, good) {
		t.Fatal("tag accepted under different roc")
	}
	if VerifyMITag(authKey, packet, roc, MITagLen, good[:3]) {
		t.Fatal("short tag accepted")
	}
	if VerifyMITag(authKey, packet, roc, MITagMaxLen+1, tag[:]) {
		t.Fatal("oversized tag_len accepted")
	}
}

func TestAppendWritesExactlyTheTag(t *testing.T) {
	_, authKey, packet, roc := loadInputs(t)
	framed := AppendMITag(authKey, bytes.Clone(packet), roc, MITagLen)
	if len(framed) != len(packet)+MITagLen {
		t.Fatalf("len %d", len(framed))
	}
	if !bytes.Equal(framed[:len(packet)], packet) {
		t.Fatal("prefix changed")
	}
	if !VerifyMITag(authKey, packet, roc, MITagLen, framed[len(packet):]) {
		t.Fatal("appended tag does not verify")
	}
}

func TestAudioPiggybackExtensionFor(t *testing.T) {
	if _, ok := AudioPiggybackExtensionFor(5, false, PiggybackStartPacket); ok {
		t.Fatal("disabled should yield none")
	}
	if _, ok := AudioPiggybackExtensionFor(1, true, PiggybackStartPacket); ok {
		t.Fatal("early packet should yield none")
	}
	v, ok := AudioPiggybackExtensionFor(2, true, PiggybackStartPacket)
	if !ok || v != 0x30010000 {
		t.Fatalf("got %x %v", v, ok)
	}
}
