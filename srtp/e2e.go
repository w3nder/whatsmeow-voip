package srtp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/binary"

	"github.com/w3nder/whatsmeow-voip/internal/kdf"
)

const SRTCPAuthTagLen = 10

const rtcpHeaderLen = 8

const callKeyLen = 32

const masterLen = 46

type E2EKeys struct {
	CipherKey [16]byte
	Salt      [14]byte
	AuthKey   [20]byte
}

func (E2EKeys) String() string { return "E2eSrtpKeys([redacted])" }

func (k E2EKeys) GoString() string { return k.String() }

func ctrXOR(key, iv, data []byte) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return
	}
	cipher.NewCTR(block, iv).XORKeyStream(data, data)
}

func aesCMKDF(masterKey, masterSalt []byte, label byte, out []byte) {
	var iv [16]byte
	copy(iv[:14], masterSalt[:14])
	iv[7] ^= label
	clear(out)
	ctrXOR(masterKey, iv[:], out)
}

func deriveMaster(callKey []byte, participantLID string) ([]byte, bool) {
	if len(callKey) < callKeyLen {
		return nil, false
	}
	var zero [32]byte
	master, err := kdf.HKDFSHA256(zero[:], callKey[:callKeyLen], []byte(participantLID), masterLen)
	if err != nil {
		return nil, false
	}
	return master, true
}

func deriveWithLabels(master []byte, encLabel, authLabel, saltLabel byte) E2EKeys {
	masterKey := master[0:16]
	masterSalt := master[16:30]
	var keys E2EKeys
	aesCMKDF(masterKey, masterSalt, encLabel, keys.CipherKey[:])
	aesCMKDF(masterKey, masterSalt, authLabel, keys.AuthKey[:])
	aesCMKDF(masterKey, masterSalt, saltLabel, keys.Salt[:])
	return keys
}

func DeriveE2EKeys(callKey []byte, participantLID string) (E2EKeys, bool) {
	master, ok := deriveMaster(callKey, participantLID)
	if !ok {
		return E2EKeys{}, false
	}
	return deriveWithLabels(master, 0x00, 0x01, 0x02), true
}

func DeriveE2EKeysFromRaw(rawEpoch []byte, participantLID string) (E2EKeys, bool) {
	return DeriveE2EKeys(rawEpoch, participantLID)
}

func DeriveSRTCPKeys(callKey []byte, participantLID string) (E2EKeys, bool) {
	master, ok := deriveMaster(callKey, participantLID)
	if !ok {
		return E2EKeys{}, false
	}
	return deriveWithLabels(master, 0x03, 0x04, 0x05), true
}

func DeriveSRTCPKeysFromRaw(rawEpoch []byte, participantLID string) (E2EKeys, bool) {
	return DeriveSRTCPKeys(rawEpoch, participantLID)
}

func BuildE2ERTPIV(salt []byte, ssrc, roc uint32, seq uint16) [16]byte {
	var iv [16]byte
	n := min(len(salt), 14)
	off := 14 - n
	copy(iv[off:off+n], salt[:n])
	iv[4] ^= byte(ssrc >> 24)
	iv[5] ^= byte(ssrc >> 16)
	iv[6] ^= byte(ssrc >> 8)
	iv[7] ^= byte(ssrc)
	packetIndex := uint64(roc)*0x1_0000 + uint64(seq)
	hi16 := uint16((packetIndex >> 32) & 0xffff)
	lo32 := uint32(packetIndex & 0xffff_ffff)
	iv[8] ^= byte(hi16 >> 8)
	iv[9] ^= byte(hi16)
	iv[10] ^= byte(lo32 >> 24)
	iv[11] ^= byte(lo32 >> 16)
	iv[12] ^= byte(lo32 >> 8)
	iv[13] ^= byte(lo32)
	return iv
}

func CryptPayloadInPlace(keys *E2EKeys, ssrc uint32, seq uint16, roc uint32, buffer []byte) {
	iv := BuildE2ERTPIV(keys.Salt[:], ssrc, roc, seq)
	ctrXOR(keys.CipherKey[:], iv[:], buffer)
}

func CryptPayload(keys *E2EKeys, ssrc uint32, seq uint16, roc uint32, payload []byte) []byte {
	out := make([]byte, len(payload))
	copy(out, payload)
	CryptPayloadInPlace(keys, ssrc, seq, roc, out)
	return out
}

func hmacSHA1(key, data []byte) []byte {
	mac := hmac.New(sha1.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

func ProtectSRTCP(keys *E2EKeys, senderSSRC, index uint32, rtcp []byte) []byte {
	split := min(len(rtcp), rtcpHeaderLen)
	iv := BuildE2ERTPIV(keys.Salt[:], senderSSRC, index>>16, uint16(index&0xffff))
	out := make([]byte, len(rtcp), len(rtcp)+4+SRTCPAuthTagLen)
	copy(out, rtcp)
	ctrXOR(keys.CipherKey[:], iv[:], out[split:])
	out = binary.BigEndian.AppendUint32(out, 0x8000_0000|(index&0x7fff_ffff))
	tag := hmacSHA1(keys.AuthKey[:], out)
	return append(out, tag[:SRTCPAuthTagLen]...)
}

func UnprotectSRTCP(keys *E2EKeys, senderSSRC uint32, packet []byte) ([]byte, uint32, bool) {
	if len(packet) < rtcpHeaderLen+4+SRTCPAuthTagLen {
		return nil, 0, false
	}
	tagStart := len(packet) - SRTCPAuthTagLen
	expected := hmacSHA1(keys.AuthKey[:], packet[:tagStart])
	if subtle.ConstantTimeCompare(packet[tagStart:], expected[:SRTCPAuthTagLen]) != 1 {
		return nil, 0, false
	}
	idxStart := tagStart - 4
	index := binary.BigEndian.Uint32(packet[idxStart:tagStart]) & 0x7fff_ffff
	iv := BuildE2ERTPIV(keys.Salt[:], senderSSRC, index>>16, uint16(index&0xffff))
	out := make([]byte, idxStart)
	copy(out, packet[:idxStart])
	ctrXOR(keys.CipherKey[:], iv[:], out[rtcpHeaderLen:])
	return out, index, true
}

type ROCTracker struct {
	roc         uint32
	lastSeq     uint16
	initialized bool
}

func (t *ROCTracker) Advance(seq uint16) uint32 {
	if !t.initialized {
		t.lastSeq = seq
		t.initialized = true
		return t.roc
	}
	if int32(seq)-int32(t.lastSeq) < -32768 {
		t.roc++
	}
	t.lastSeq = seq
	return t.roc
}

func (t *ROCTracker) ROCOf(seq uint16) uint32 {
	if t.initialized && seq > t.lastSeq {
		return t.roc - 1
	}
	return t.roc
}

type RecvROCTracker struct {
	roc         uint32
	sL          uint16
	initialized bool
}

func (t *RecvROCTracker) EstimateROC(seq uint16) uint32 {
	if !t.initialized {
		return t.roc
	}
	if t.sL < 0x8000 {
		if int32(seq)-int32(t.sL) > 0x8000 {
			return t.roc - 1
		}
		return t.roc
	}
	if int32(t.sL)-int32(seq) > 0x8000 {
		return t.roc + 1
	}
	return t.roc
}

func (t *RecvROCTracker) CommitROC(v uint32, seq uint16) {
	if !t.initialized {
		t.sL = seq
		t.initialized = true
		return
	}
	if v == t.roc {
		if seq > t.sL {
			t.sL = seq
		}
	} else if v == t.roc+1 {
		t.roc = v
		t.sL = seq
	}
}
