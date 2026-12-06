package warp

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/binary"
)

var AudioPiggybackExt = [4]byte{0x30, 0x01, 0x00, 0x00}

const (
	MITagLen             = 4
	PiggybackStartPacket = 2
	MITagMaxLen          = 20
)

func AudioPiggybackExtensionFor(packetIndex int, enabled bool, startPacket int) (uint32, bool) {
	if !enabled || packetIndex < startPacket {
		return 0, false
	}
	return binary.BigEndian.Uint32(AudioPiggybackExt[:]), true
}

func ComputeMITag(authKey, packetWithoutTag []byte, roc uint32) [MITagMaxLen]byte {
	mac := hmac.New(sha1.New, authKey)
	mac.Write(packetWithoutTag)
	var r [4]byte
	binary.BigEndian.PutUint32(r[:], roc)
	mac.Write(r[:])
	var tag [MITagMaxLen]byte
	copy(tag[:], mac.Sum(nil))
	return tag
}

func VerifyMITag(authKey, packetWithoutTag []byte, roc uint32, tagLen int, receivedTag []byte) bool {
	if tagLen < 0 || tagLen > MITagMaxLen || len(receivedTag) != tagLen {
		return false
	}
	expected := ComputeMITag(authKey, packetWithoutTag, roc)
	return subtle.ConstantTimeCompare(expected[:tagLen], receivedTag) == 1
}

func AppendMITag(authKey, packet []byte, roc uint32, tagLen int) []byte {
	tag := ComputeMITag(authKey, packet, roc)
	return append(packet, tag[:min(max(tagLen, 1), MITagMaxLen)]...)
}
