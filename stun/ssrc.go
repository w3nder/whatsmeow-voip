package stun

import (
	"encoding/binary"

	"github.com/w3nder/whatsmeow-voip/internal/kdf"
)

const (
	VideoSSRCSlotWord    uint32 = 2
	VideoFECSSRCSlotWord uint32 = 3
	AppDataSSRCSlotWord  uint32 = 6
	HBHFECTxSSRCSlotWord uint32 = 7
	HBHFECRxSSRCSlotWord uint32 = 8
)

var WasmRelayStreamSlotWords = [9]uint32{0, 1, 4, 2, 3, 5, 7, 8, 6}

func DeriveWasmParticipantSSRC(callID, lid string, slotWord uint32) uint32 {
	var salt [4]byte
	binary.LittleEndian.PutUint32(salt[:], slotWord)
	okm, err := kdf.HKDFSHA256(salt[:], []byte(callID), []byte(lid), 4)
	if err != nil || len(okm) != 4 {
		return 0
	}
	return binary.LittleEndian.Uint32(okm)
}

func DeriveVideoParticipantSSRC(callID, lid string) uint32 {
	return DeriveWasmParticipantSSRC(callID, lid, VideoSSRCSlotWord)
}

func DeriveWasmRelayStreamSSRCs(callID, lid string) [9]uint32 {
	var out [9]uint32
	for i, slot := range WasmRelayStreamSlotWords {
		out[i] = DeriveWasmParticipantSSRC(callID, lid, slot)
	}
	return out
}

func FormatE2ESRTPParticipantID(jid string) string {
	return kdf.FormatParticipantID(jid)
}
