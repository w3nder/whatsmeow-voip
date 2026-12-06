package srtp

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/w3nder/whatsmeow-voip/internal/kat"
	"github.com/w3nder/whatsmeow-voip/internal/kdf"
	"github.com/w3nder/whatsmeow-voip/media"
)

func TestHBHSFUDerivationMatchesNativeKAT(t *testing.T) {
	k := kat.Load(t)
	hbh := kat.Hex(t, k, "inputs", "hbhKey")
	want := func(key string) string { return katString(k, "hbh_srtp", key) }
	check := func(name string, got []byte) {
		t.Helper()
		if h := hex.EncodeToString(got); h != want(name) {
			t.Fatalf("%s: got %s want %s", name, h, want(name))
		}
	}
	var nullSalt [32]byte
	uplinkSalt, err := kdf.HKDFSHA256(nullSalt[:], hbh[:hbhSaltSeedLen], []byte(hbhUplinkSaltLabel), 32)
	if err != nil {
		t.Fatal(err)
	}
	check("uplinkSalt32", uplinkSalt)
	derive := func(f func([]byte) ([]byte, bool)) []byte {
		t.Helper()
		out, ok := f(hbh)
		if !ok {
			t.Fatal("derive failed")
		}
		return out
	}
	check("uplinkKey30", derive(DeriveHBHSRTCPKeyUplink))
	check("sharedSrtpKey30", derive(DeriveHBHSRTPKeyShared))
	check("sharedSrtcpKey30", derive(DeriveHBHSRTCPKeyShared))
	check("downlinkKey30", derive(DeriveHBHSRTCPKeyDownlink))

	keying, ok := KeyingFromHBHSRTCPKeyUplink(hbh)
	if !ok {
		t.Fatal("keying")
	}
	check("masterKey", keying.MasterKey[:])
	check("masterSalt", keying.MasterSalt[:])

	session := ExpandLibsrtpSessionKeys(&keying)
	check("sessionKey", session.SessionKey[:])
	check("sessionSalt", session.SessionSalt[:])
	check("authKey", session.AuthKey[:])
	icm := aesICMKey30(session.SessionKey[:], session.SessionSalt[:])
	check("icmKey30", icm[:])

	srtcp := ExpandLibsrtcpSessionKeys(&keying)
	check("srtcpSessionKey", srtcp.SessionKey[:])
	check("srtcpSessionSalt", srtcp.SessionSalt[:])
	check("srtcpAuthKey", srtcp.AuthKey[:])
}

func TestHBHRejectsMalformedKey(t *testing.T) {
	for _, n := range []int{0, 29, 31} {
		key := make([]byte, n)
		if _, ok := DeriveHBHSRTCPKeyUplink(key); ok {
			t.Fatalf("accepted %d-byte key", n)
		}
		if _, ok := KeyingFromHBHSRTPKeyShared(key); ok {
			t.Fatalf("accepted %d-byte key", n)
		}
		for _, mode := range HBHSRTCPModes {
			if _, ok := DeriveHBHSRTCPKeysUplinkForMode(key, mode); ok {
				t.Fatalf("accepted %d-byte key", n)
			}
			if _, ok := DeriveHBHSRTCPKeysDownlinkForMode(key, mode); ok {
				t.Fatalf("accepted %d-byte key", n)
			}
		}
	}
}

func TestHBHSRTCPDirectionAndLabelsAreIsolated(t *testing.T) {
	k := kat.Load(t)
	hbh := kat.Hex(t, k, "inputs", "hbhKey")
	uplink, ok := DeriveHBHSRTCPKeysUplink(hbh)
	if !ok {
		t.Fatal("uplink")
	}
	downlink, ok := DeriveHBHSRTCPKeysDownlink(hbh)
	if !ok {
		t.Fatal("downlink")
	}
	keying, ok := KeyingFromHBHSRTCPKeyUplink(hbh)
	if !ok {
		t.Fatal("keying")
	}
	rtp := ExpandLibsrtpSessionKeys(&keying)
	if uplink.CipherKey == rtp.SessionKey {
		t.Fatal("uplink cipher equals rtp session key")
	}
	if uplink.AuthKey == rtp.AuthKey {
		t.Fatal("uplink auth equals rtp auth")
	}
	if uplink.CipherKey == downlink.CipherKey {
		t.Fatal("uplink equals downlink")
	}

	ssrc := uint32(0x1234_5678)
	sr := media.BuildSenderReport(ssrc, media.RTCPSenderStats{PacketsSent: 3, OctetsSent: 900, RTPTimestamp: 18_000}, 1_718_000_000_000)
	plain := sr[:]
	protected := ProtectSRTCP(&uplink, ssrc, 7, plain)
	unprotected, index, ok := UnprotectSRTCP(&uplink, ssrc, protected)
	if !ok || !bytes.Equal(unprotected, plain) || index != 7 {
		t.Fatalf("unprotect: ok=%v index=%d", ok, index)
	}
	if _, _, ok := UnprotectSRTCP(&downlink, ssrc, protected); ok {
		t.Fatal("downlink keys accepted uplink packet")
	}

	for _, mode := range HBHSRTCPModes {
		up, ok := DeriveHBHSRTCPKeysUplinkForMode(hbh, mode)
		if !ok {
			t.Fatal("uplink for mode")
		}
		down, ok := DeriveHBHSRTCPKeysDownlinkForMode(hbh, mode)
		if !ok {
			t.Fatal("downlink for mode")
		}
		if mode == HBHSRTCPDirectional && up.AuthKey == down.AuthKey {
			t.Fatal("directional auth keys must differ")
		}
		if mode == HBHSRTCPShared && up.AuthKey != down.AuthKey {
			t.Fatal("shared auth keys must match")
		}
	}
}

func TestHBHSRTCPPacketMatchesLibsrtp(t *testing.T) {
	k := kat.Load(t)
	hbh := kat.Hex(t, k, "inputs", "hbhKey")
	plain := kat.Hex(t, k, "rtcp", "senderReport")
	keys, ok := DeriveHBHSRTCPKeysUplink(hbh)
	if !ok {
		t.Fatal("derive")
	}
	protected := ProtectSRTCP(&keys, 0x1234_5678, 1, plain)
	if got := hex.EncodeToString(protected); got != katString(k, "hbh_srtp", "srtcpProtectedSrIndex1") {
		t.Fatalf("got %s", got)
	}
}

func TestHBHICMNonceAndCipherMatchKAT(t *testing.T) {
	k := kat.Load(t)
	hbh := kat.Hex(t, k, "inputs", "hbhKey")
	keying, ok := KeyingFromHBHSRTCPKeyUplink(hbh)
	if !ok {
		t.Fatal("keying")
	}
	session := ExpandLibsrtpSessionKeys(&keying)
	ssrc := uint32(katUint(k, "ssrc"))
	packetIndex := katUint(k, "roc")<<16 | katUint(k, "seq")

	nonce := BuildRTPICMNonce(ssrc, packetIndex)
	if got := hex.EncodeToString(nonce[:]); got != katString(k, "hbh_srtp", "rtpIcmNonce") {
		t.Fatalf("nonce %s", got)
	}
	payload := kat.Hex(t, k, "inputs", "payload")
	ct := CryptRTPPayload(&session, ssrc, packetIndex, payload)
	if got := hex.EncodeToString(ct); got != katString(k, "hbh_srtp", "cipher_out") {
		t.Fatalf("cipher %s", got)
	}
	if !bytes.Equal(CryptRTPPayload(&session, ssrc, packetIndex, ct), payload) {
		t.Fatal("round trip")
	}
}

func TestAESICMCarriesOnlyIntoByte14(t *testing.T) {
	var key30 [30]byte
	for i := range key30 {
		key30[i] = byte(i + 1)
	}
	var iv [16]byte
	iv[13] = 0x5A
	iv[14] = 0xFF
	iv[15] = 0xFE
	data := make([]byte, 64)
	aesICMCryptInPlace(key30[:], iv[:], data)
	var zeroIV [16]byte
	ref := make([]byte, 16)
	aesICMCryptInPlace(key30[:], zeroIV[:], ref)
	if bytes.Equal(data[:16], ref) {
		t.Fatal("iv not applied")
	}
	third := make([]byte, 16)
	var iv3 [16]byte
	iv3[13] = 0x5A
	aesICMCryptInPlace(key30[:], iv3[:], third)
	if !bytes.Equal(data[32:48], third) {
		t.Fatal("third block must wrap byte 15 and carry into byte 14 only")
	}
}

func TestHBHFormattingIsRedacted(t *testing.T) {
	km := KeyingMaterial{MasterKey: [16]byte{1}}
	sk := SessionKeys{SessionKey: [16]byte{1}}
	if fmt.Sprintf("%v %+v %#v", km, km, km) != "SrtpKeyingMaterial([redacted]) SrtpKeyingMaterial([redacted]) SrtpKeyingMaterial([redacted])" {
		t.Fatal("keying material leaked")
	}
	if fmt.Sprintf("%v %#v", sk, sk) != "LibsrtpSessionKeys([redacted]) LibsrtpSessionKeys([redacted])" {
		t.Fatal("session keys leaked")
	}
	if HBHSRTCPDirectional.String() != "Directional" || HBHSRTCPShared.String() != "Shared" {
		t.Fatal("mode names")
	}
}
