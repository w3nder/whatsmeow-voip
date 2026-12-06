package srtp

import (
	"crypto/aes"
	"encoding/binary"

	"github.com/w3nder/whatsmeow-voip/internal/kdf"
	"github.com/w3nder/whatsmeow-voip/relay"
)

const hbhSaltSeedLen = 14

const (
	hbhUplinkSaltLabel      = "uplink hbh srtcp salt"
	hbhUplinkKeyLabel       = "uplink hbh srtcp key"
	hbhDownlinkSaltLabel    = "downlink hbh srtcp salt"
	hbhDownlinkKeyLabel     = "downlink hbh srtcp key"
	hbhSharedSRTCPSaltLabel = "hbh srtcp salt"
	hbhSharedSRTCPKeyLabel  = "hbh srtcp key"
	hbhSharedSRTPSaltLabel  = "hbh srtp salt"
	hbhSharedSRTPKeyLabel   = "hbh srtp key"
)

const (
	labelRTPEncryption  byte = 0x00
	labelRTPAuth        byte = 0x01
	labelRTPSalt        byte = 0x02
	labelRTCPEncryption byte = 0x03
	labelRTCPAuth       byte = 0x04
	labelRTCPSalt       byte = 0x05
)

type HBHSRTCPMode uint8

const (
	HBHSRTCPDirectional HBHSRTCPMode = iota
	HBHSRTCPShared
)

func (m HBHSRTCPMode) String() string {
	switch m {
	case HBHSRTCPDirectional:
		return "Directional"
	case HBHSRTCPShared:
		return "Shared"
	default:
		return "Unknown"
	}
}

var HBHSRTCPModes = [2]HBHSRTCPMode{HBHSRTCPDirectional, HBHSRTCPShared}

type KeyingMaterial struct {
	MasterKey  [16]byte
	MasterSalt [14]byte
}

func (KeyingMaterial) String() string { return "SrtpKeyingMaterial([redacted])" }

func (k KeyingMaterial) GoString() string { return k.String() }

type SessionKeys struct {
	SessionKey  [16]byte
	SessionSalt [14]byte
	AuthKey     [20]byte
}

func (SessionKeys) String() string { return "LibsrtpSessionKeys([redacted])" }

func (k SessionKeys) GoString() string { return k.String() }

func keyingFromCryptoKey(cryptoKey []byte) KeyingMaterial {
	var m KeyingMaterial
	copy(m.MasterKey[:], cryptoKey[0:16])
	copy(m.MasterSalt[:], cryptoKey[16:relay.HBHKeyLen])
	return m
}

func deriveHBHKeyWithLabels(hbhKey []byte, saltLabel, keyLabel string) ([]byte, bool) {
	if len(hbhKey) != relay.HBHKeyLen {
		return nil, false
	}
	var nullSalt [32]byte
	derivedSalt, err := kdf.HKDFSHA256(nullSalt[:], hbhKey[:hbhSaltSeedLen], []byte(saltLabel), 32)
	if err != nil {
		return nil, false
	}
	out, err := kdf.HKDFSHA256(derivedSalt, hbhKey[hbhSaltSeedLen:], []byte(keyLabel), relay.HBHKeyLen)
	if err != nil {
		return nil, false
	}
	return out, true
}

func DeriveHBHSRTCPKeyUplink(hbhKey []byte) ([]byte, bool) {
	return deriveHBHKeyWithLabels(hbhKey, hbhUplinkSaltLabel, hbhUplinkKeyLabel)
}

func DeriveHBHSRTCPKeyDownlink(hbhKey []byte) ([]byte, bool) {
	return deriveHBHKeyWithLabels(hbhKey, hbhDownlinkSaltLabel, hbhDownlinkKeyLabel)
}

func DeriveHBHSRTPKeyShared(hbhKey []byte) ([]byte, bool) {
	return deriveHBHKeyWithLabels(hbhKey, hbhSharedSRTPSaltLabel, hbhSharedSRTPKeyLabel)
}

func DeriveHBHSRTCPKeyShared(hbhKey []byte) ([]byte, bool) {
	return deriveHBHKeyWithLabels(hbhKey, hbhSharedSRTCPSaltLabel, hbhSharedSRTCPKeyLabel)
}

func keyingFrom(derive func([]byte) ([]byte, bool), hbhKey []byte) (KeyingMaterial, bool) {
	key, ok := derive(hbhKey)
	if !ok {
		return KeyingMaterial{}, false
	}
	return keyingFromCryptoKey(key), true
}

func KeyingFromHBHSRTCPKeyUplink(hbhKey []byte) (KeyingMaterial, bool) {
	return keyingFrom(DeriveHBHSRTCPKeyUplink, hbhKey)
}

func KeyingFromHBHSRTCPKeyDownlink(hbhKey []byte) (KeyingMaterial, bool) {
	return keyingFrom(DeriveHBHSRTCPKeyDownlink, hbhKey)
}

func KeyingFromHBHSRTCPKeyShared(hbhKey []byte) (KeyingMaterial, bool) {
	return keyingFrom(DeriveHBHSRTCPKeyShared, hbhKey)
}

func KeyingFromHBHSRTPKeyShared(hbhKey []byte) (KeyingMaterial, bool) {
	return keyingFrom(DeriveHBHSRTPKeyShared, hbhKey)
}

func aesICMKey30(aesKey, salt []byte) [30]byte {
	var out [30]byte
	copy(out[:16], aesKey[:16])
	copy(out[16:30], salt[:14])
	return out
}

func aesICMCryptInPlace(key30 []byte, iv16 []byte, data []byte) {
	var counter [16]byte
	copy(counter[:14], key30[16:30])
	for i := 0; i < len(counter) && i < len(iv16); i++ {
		counter[i] ^= iv16[i]
	}
	block, err := aes.NewCipher(key30[:16])
	if err != nil {
		return
	}
	var ks [16]byte
	for start := 0; start < len(data); start += 16 {
		block.Encrypt(ks[:], counter[:])
		chunk := data[start:min(start+16, len(data))]
		for i := range chunk {
			chunk[i] ^= ks[i]
		}
		counter[15]++
		if counter[15] == 0 {
			counter[14]++
		}
	}
}

func deriveSessionBytes(masterKey, masterSalt []byte, label byte, out []byte) {
	kdfKey := aesICMKey30(masterKey, masterSalt)
	var iv [16]byte
	iv[7] = label
	clear(out)
	aesICMCryptInPlace(kdfKey[:], iv[:], out)
}

func ExpandLibsrtpSessionKeys(keying *KeyingMaterial) SessionKeys {
	var out SessionKeys
	deriveSessionBytes(keying.MasterKey[:], keying.MasterSalt[:], labelRTPEncryption, out.SessionKey[:])
	deriveSessionBytes(keying.MasterKey[:], keying.MasterSalt[:], labelRTPSalt, out.SessionSalt[:])
	deriveSessionBytes(keying.MasterKey[:], keying.MasterSalt[:], labelRTPAuth, out.AuthKey[:])
	return out
}

func ExpandLibsrtcpSessionKeys(keying *KeyingMaterial) SessionKeys {
	var out SessionKeys
	deriveSessionBytes(keying.MasterKey[:], keying.MasterSalt[:], labelRTCPEncryption, out.SessionKey[:])
	deriveSessionBytes(keying.MasterKey[:], keying.MasterSalt[:], labelRTCPSalt, out.SessionSalt[:])
	deriveSessionBytes(keying.MasterKey[:], keying.MasterSalt[:], labelRTCPAuth, out.AuthKey[:])
	return out
}

func asSRTCPKeys(session SessionKeys) E2EKeys {
	return E2EKeys{
		CipherKey: session.SessionKey,
		Salt:      session.SessionSalt,
		AuthKey:   session.AuthKey,
	}
}

func expandSRTCP(keying *KeyingMaterial) E2EKeys {
	return asSRTCPKeys(ExpandLibsrtcpSessionKeys(keying))
}

func DeriveHBHSRTCPKeysUplinkForMode(hbhKey []byte, mode HBHSRTCPMode) (E2EKeys, bool) {
	var keying KeyingMaterial
	var ok bool
	switch mode {
	case HBHSRTCPDirectional:
		keying, ok = KeyingFromHBHSRTCPKeyUplink(hbhKey)
	case HBHSRTCPShared:
		keying, ok = KeyingFromHBHSRTCPKeyShared(hbhKey)
	}
	if !ok {
		return E2EKeys{}, false
	}
	return expandSRTCP(&keying), true
}

func DeriveHBHSRTCPKeysDownlinkForMode(hbhKey []byte, mode HBHSRTCPMode) (E2EKeys, bool) {
	var keying KeyingMaterial
	var ok bool
	switch mode {
	case HBHSRTCPDirectional:
		keying, ok = KeyingFromHBHSRTCPKeyDownlink(hbhKey)
	case HBHSRTCPShared:
		keying, ok = KeyingFromHBHSRTCPKeyShared(hbhKey)
	}
	if !ok {
		return E2EKeys{}, false
	}
	return expandSRTCP(&keying), true
}

func DeriveHBHSRTCPKeysUplink(hbhKey []byte) (E2EKeys, bool) {
	return DeriveHBHSRTCPKeysUplinkForMode(hbhKey, HBHSRTCPDirectional)
}

func DeriveHBHSRTCPKeysDownlink(hbhKey []byte) (E2EKeys, bool) {
	return DeriveHBHSRTCPKeysDownlinkForMode(hbhKey, HBHSRTCPDirectional)
}

func BuildRTPICMNonce(ssrc uint32, packetIndex uint64) [16]byte {
	var iv [16]byte
	binary.BigEndian.PutUint32(iv[4:8], ssrc)
	binary.BigEndian.PutUint64(iv[8:16], packetIndex<<16)
	return iv
}

func CryptRTPPayload(session *SessionKeys, ssrc uint32, packetIndex uint64, payload []byte) []byte {
	out := make([]byte, len(payload))
	copy(out, payload)
	CryptRTPPayloadInPlace(session, ssrc, packetIndex, out)
	return out
}

func CryptRTPPayloadInPlace(session *SessionKeys, ssrc uint32, packetIndex uint64, payload []byte) {
	icmKey := aesICMKey30(session.SessionKey[:], session.SessionSalt[:])
	nonce := BuildRTPICMNonce(ssrc, packetIndex)
	aesICMCryptInPlace(icmKey[:], nonce[:], payload)
}
