package stun

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/binary"
	"slices"
	"strconv"
	"strings"

	"github.com/w3nder/whatsmeow-voip/internal/kdf"
)

const (
	stunMagic          uint32 = 0x2112a442
	stunFingerprintXOR uint32 = 0x5354554e
	stunXORPort        uint16 = 0x2112

	attrMessageIntegrity      uint16 = 0x0008
	attrFingerprint           uint16 = 0x8028
	attrErrorCode             uint16 = 0x0009
	attrRelayToken            uint16 = 0x4000
	attrStreamDescriptors     uint16 = 0x4024
	attrReceiverSubscriptions uint16 = 0x4021
	attrParticipantCount      uint16 = 0x805a
	attrWasmRelayEndpoint     uint16 = 0x0016
	attrSenderSubscriptionsV2 uint16 = 0x4025
)

var stunXORAddr = [4]byte{0x21, 0x12, 0xa4, 0x42}

const (
	MsgBindingRequest  uint16 = 0x0001
	MsgAllocateRequest uint16 = 0x0003
	MsgBindingSuccess  uint16 = 0x0101
	MsgBindingError    uint16 = 0x0111
	MsgAllocateSuccess uint16 = 0x0103
	MsgAllocateError   uint16 = 0x0113
	MsgWhatsAppPing    uint16 = 0x0801
	MsgWhatsAppPong    uint16 = 0x0802
)

type wasmStreamSlot struct {
	streamIndex uint32
	subType     uint32
	slotWord    uint32
}

var wasmStreamSlots = [9]wasmStreamSlot{
	{0, 0, 0},
	{0, 1, 1},
	{0, 2, 4},
	{1, 0, 2},
	{1, 1, 3},
	{1, 2, 5},
	{2, 0, 7},
	{2, 1, 8},
	{2, 2, 6},
}

type Attribute struct {
	Type  uint16
	Value []byte
}

type WasmGroupAllocateRequest struct {
	TransactionID   [12]byte
	RelayToken      []byte
	EndpointXOR     [6]byte
	IntegrityKey    []byte
	StreamSSRCs     [9]uint32
	AppDataSSRC     uint32
	HBHFECSSRCs     [2]uint32
	ParticipantPIDs []uint32
}

func pad4(n int) int {
	return (4 - n%4) % 4
}

func appendAttr(out []byte, attrType uint16, value []byte) []byte {
	out = binary.BigEndian.AppendUint16(out, attrType)
	out = binary.BigEndian.AppendUint16(out, uint16(len(value)))
	out = append(out, value...)
	for range pad4(len(value)) {
		out = append(out, 0)
	}
	return out
}

func stunAttr(attrType uint16, value []byte) []byte {
	return appendAttr(make([]byte, 0, 4+len(value)+pad4(len(value))), attrType, value)
}

func crc32IEEE(buf []byte) uint32 {
	crc := uint32(0xffffffff)
	for _, b := range buf {
		crc ^= uint32(b)
		for range 8 {
			crc = (crc >> 1) ^ (0xedb88320 & (0 - (crc & 1)))
		}
	}
	return ^crc
}

func pseudoHeader(msgType, msgLen uint16, transactionID *[12]byte) [20]byte {
	var h [20]byte
	binary.BigEndian.PutUint16(h[0:2], msgType)
	binary.BigEndian.PutUint16(h[2:4], msgLen)
	binary.BigEndian.PutUint32(h[4:8], stunMagic)
	copy(h[8:20], transactionID[:])
	return h
}

func EncodeRequest(msgType uint16, transactionID [12]byte, attrs []byte, integrityKey []byte, includeFingerprint bool) []byte {
	body := slices.Clone(attrs)
	if integrityKey != nil {
		header := pseudoHeader(msgType, uint16(len(body)+24), &transactionID)
		mac := hmac.New(sha1.New, integrityKey)
		mac.Write(header[:])
		mac.Write(body)
		body = appendAttr(body, attrMessageIntegrity, mac.Sum(nil))
	}
	if includeFingerprint {
		header := pseudoHeader(msgType, uint16(len(body)+8), &transactionID)
		crcInput := make([]byte, 0, 20+len(body))
		crcInput = append(crcInput, header[:]...)
		crcInput = append(crcInput, body...)
		var fp [4]byte
		binary.BigEndian.PutUint32(fp[:], crc32IEEE(crcInput)^stunFingerprintXOR)
		body = appendAttr(body, attrFingerprint, fp[:])
	}
	out := make([]byte, 0, 20+len(body))
	out = binary.BigEndian.AppendUint16(out, msgType)
	out = binary.BigEndian.AppendUint16(out, uint16(len(body)))
	out = binary.BigEndian.AppendUint32(out, stunMagic)
	out = append(out, transactionID[:]...)
	return append(out, body...)
}

func CreateNativeSenderSubscription(ssrc uint32) [5]byte {
	var buf [5]byte
	buf[0] = 1
	binary.BigEndian.PutUint32(buf[1:5], ssrc)
	return buf
}

func parseU8(s string) (byte, bool) {
	s = strings.TrimPrefix(s, "+")
	if s == "" || s[0] == '+' || s[0] == '-' {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 8)
	if err != nil {
		return 0, false
	}
	return byte(v), true
}

func EncodeXORRelayEndpoint(ipv4 string, port uint16) ([6]byte, bool) {
	var buf [6]byte
	octets := make([]byte, 0, 4)
	for part := range strings.SplitSeq(ipv4, ".") {
		if v, ok := parseU8(part); ok {
			octets = append(octets, v)
		}
	}
	if len(octets) != 4 {
		return buf, false
	}
	binary.BigEndian.PutUint16(buf[0:2], port^stunXORPort)
	for i := range 4 {
		buf[2+i] = octets[i] ^ stunXORAddr[i]
	}
	return buf, true
}

func createWasmRelayEndpointAttr(endpointXOR *[6]byte) []byte {
	buf := make([]byte, 8)
	binary.BigEndian.PutUint16(buf[0:2], 1)
	copy(buf[2:8], endpointXOR[:])
	return buf
}

func CreateWasmStreamDescriptors(callID, selfParticipantID string) []byte {
	var ssrcs [9]uint32
	for i, slot := range wasmStreamSlots {
		ssrcs[i] = DeriveWasmParticipantSSRC(callID, selfParticipantID, slot.slotWord)
	}
	return CreateWasmStreamDescriptorsFromSSRCs(ssrcs, [2]uint32{})
}

func CreateWasmStreamDescriptorsFromSSRCs(streamSSRCs [9]uint32, hbhFECSSRCs [2]uint32) []byte {
	var out []byte
	for i, slot := range wasmStreamSlots {
		ssrc := streamSSRCs[i]
		if ssrc == 0 {
			continue
		}
		var d []byte
		if slot.streamIndex != 0 {
			d = pbTag(d, 1, 0)
			d = kdf.AppendVarint(d, uint64(slot.streamIndex))
		}
		if slot.subType != 0 {
			d = pbTag(d, 2, 0)
			d = kdf.AppendVarint(d, uint64(slot.subType))
		}
		d = pbTag(d, 3, 0)
		d = kdf.AppendVarint(d, uint64(ssrc))
		out = pbLenDelim(out, 1, d)
	}
	for index, ssrc := range hbhFECSSRCs {
		if ssrc == 0 {
			continue
		}
		var d []byte
		d = pbTag(d, 1, 0)
		d = kdf.AppendVarint(d, uint64(index+3))
		d = pbTag(d, 2, 0)
		d = kdf.AppendVarint(d, 3)
		d = pbTag(d, 3, 0)
		d = kdf.AppendVarint(d, uint64(ssrc))
		out = pbLenDelim(out, 1, d)
	}
	return out
}

func CreateWasmGroupSenderSubscriptions(streamSSRCs [9]uint32, appDataSSRC uint32, participantPIDs []uint32) []byte {
	pids := normalizedPIDs(participantPIDs)
	var out []byte
	out = append(out, createWasmSenderSubscription(streamSSRCs[3:6], pids, true)...)
	out = append(out, createWasmSenderSubscription(streamSSRCs[6:9], nil, false)...)
	out = append(out, createWasmSenderSubscription(streamSSRCs[0:3], pids, false)...)
	out = append(out, createWasmSenderSubscription([]uint32{appDataSSRC}, pids, false)...)
	return out
}

func CreateWasmGroupReceiverSubscriptions(participantPIDs []uint32) []byte {
	var out []byte
	for _, pid := range normalizedPIDs(participantPIDs) {
		var participant []byte
		participant = pbTag(participant, 1, 0)
		participant = kdf.AppendVarint(participant, uint64(pid))
		out = pbLenDelim(out, 2, participant)
	}
	return out
}

func createWasmSenderSubscription(ssrcs []uint32, participantPIDs []uint32, video bool) []byte {
	var packed []byte
	for _, ssrc := range ssrcs {
		if ssrc != 0 {
			packed = kdf.AppendVarint(packed, uint64(ssrc))
		}
	}
	var subscription []byte
	subscription = pbLenDelim(subscription, 1, packed)
	for _, pid := range participantPIDs {
		var participant []byte
		participant = pbTag(participant, 1, 0)
		participant = kdf.AppendVarint(participant, uint64(pid))
		if video {
			participant = pbTag(participant, 2, 0)
			participant = kdf.AppendVarint(participant, 1)
		}
		subscription = pbLenDelim(subscription, 2, participant)
	}
	wrapper := pbLenDelim(nil, 1, subscription)
	return pbLenDelim(nil, 1, wrapper)
}

func normalizedPIDs(participantPIDs []uint32) []uint32 {
	pids := slices.Clone(participantPIDs)
	slices.Sort(pids)
	return slices.Compact(pids)
}

func BuildWasmGroupAllocateRequest(request *WasmGroupAllocateRequest) []byte {
	pids := normalizedPIDs(request.ParticipantPIDs)
	hbh := [2]uint32{}
	if len(pids) > 1 {
		hbh = request.HBHFECSSRCs
	}
	descriptors := CreateWasmStreamDescriptorsFromSSRCs(request.StreamSSRCs, hbh)
	attrs := stunAttr(attrRelayToken, request.RelayToken)
	if len(pids) > 0 {
		attrs = appendAttr(attrs, attrSenderSubscriptionsV2, CreateWasmGroupSenderSubscriptions(request.StreamSSRCs, request.AppDataSSRC, pids))
		attrs = appendAttr(attrs, attrReceiverSubscriptions, CreateWasmGroupReceiverSubscriptions(pids))
	}
	attrs = appendAttr(attrs, attrStreamDescriptors, descriptors)
	if len(pids) > 0 {
		attrs = appendAttr(attrs, attrParticipantCount, kdf.AppendVarint(nil, uint64(len(pids))))
	}
	attrs = appendAttr(attrs, attrWasmRelayEndpoint, createWasmRelayEndpointAttr(&request.EndpointXOR))
	key := request.IntegrityKey
	if key == nil {
		key = []byte{}
	}
	return EncodeRequest(MsgAllocateRequest, request.TransactionID, attrs, key, false)
}

func BuildWasmAllocateRequest(transactionID [12]byte, relayToken []byte, endpointXOR [6]byte, integrityKey []byte, callID, selfParticipantID string) []byte {
	attrs := stunAttr(attrRelayToken, relayToken)
	attrs = appendAttr(attrs, attrStreamDescriptors, CreateWasmStreamDescriptors(callID, selfParticipantID))
	attrs = appendAttr(attrs, attrWasmRelayEndpoint, createWasmRelayEndpointAttr(&endpointXOR))
	if integrityKey == nil {
		integrityKey = []byte{}
	}
	return EncodeRequest(MsgAllocateRequest, transactionID, attrs, integrityKey, false)
}

func BuildWhatsAppPing(transactionID [12]byte) [20]byte {
	var out [20]byte
	binary.BigEndian.PutUint16(out[0:2], MsgWhatsAppPing)
	binary.BigEndian.PutUint32(out[4:8], stunMagic)
	copy(out[8:20], transactionID[:])
	return out
}

func IsPacket(data []byte) bool {
	return len(data) >= 2 && data[0]&0xc0 == 0
}

func MessageType(data []byte) (uint16, bool) {
	if len(data) < 2 {
		return 0, false
	}
	return uint16(data[0]&0x3f)<<8 | uint16(data[1]), true
}

func TransactionID(data []byte) ([]byte, bool) {
	if len(data) < 20 {
		return nil, false
	}
	return data[8:20], true
}

func isCompleteSTUN(data []byte) bool {
	if !IsPacket(data) || len(data) < 20 || binary.BigEndian.Uint32(data[4:8]) != stunMagic {
		return false
	}
	bodyLen := int(data[2])<<8 | int(data[3])
	return bodyLen%4 == 0 && len(data) >= 20+bodyLen
}

func IsAllocateOrBindingSuccess(data []byte) bool {
	if !isCompleteSTUN(data) {
		return false
	}
	t, ok := MessageType(data)
	return ok && (t == MsgAllocateSuccess || t == MsgBindingSuccess)
}

func IsAllocateError(data []byte) bool {
	if !isCompleteSTUN(data) {
		return false
	}
	t, ok := MessageType(data)
	return ok && t == MsgAllocateError
}

func IsWhatsAppPong(data []byte, transactionID []byte) bool {
	if !IsPacket(data) {
		return false
	}
	if t, ok := MessageType(data); !ok || t != MsgWhatsAppPong {
		return false
	}
	if len(transactionID) == 0 {
		return true
	}
	got, ok := TransactionID(data)
	return ok && string(got) == string(transactionID)
}

func ParseAttributes(data []byte) []Attribute {
	if !IsPacket(data) || len(data) < 20 {
		return nil
	}
	var attrs []Attribute
	off := 20
	for off+4 <= len(data) {
		attrType := binary.BigEndian.Uint16(data[off : off+2])
		length := int(binary.BigEndian.Uint16(data[off+2 : off+4]))
		off += 4
		if off+length > len(data) {
			break
		}
		attrs = append(attrs, Attribute{Type: attrType, Value: data[off : off+length : off+length]})
		off += length + pad4(length)
	}
	return attrs
}

func ParseErrorCode(data []byte) (uint16, bool) {
	if !isCompleteSTUN(data) {
		return 0, false
	}
	t, ok := MessageType(data)
	if !ok || (t != MsgAllocateError && t != MsgBindingError) {
		return 0, false
	}
	bodyLen := int(data[2])<<8 | int(data[3])
	end := min(20+bodyLen, len(data))
	off := 20
	for off+4 <= end {
		attrType := uint16(data[off])<<8 | uint16(data[off+1])
		length := int(data[off+2])<<8 | int(data[off+3])
		if attrType == attrErrorCode && length >= 4 && off+8 <= end {
			class := uint16(data[off+6])
			number := uint16(data[off+7])
			return class*100 + number, true
		}
		off += 4 + length + pad4(length)
	}
	return 0, false
}

func pbTag(out []byte, field, wire uint32) []byte {
	return kdf.AppendVarint(out, uint64(field<<3|wire))
}

func pbZigzag(n int64) uint64 {
	return uint64((n << 1) ^ (n >> 63))
}

func pbLenDelim(out []byte, field uint32, b []byte) []byte {
	out = pbTag(out, field, 2)
	out = kdf.AppendVarint(out, uint64(len(b)))
	return append(out, b...)
}

func CreateVoipSenderSubscriptions(ssrc uint32) []byte {
	var sender []byte
	sender = pbTag(sender, 3, 0)
	sender = kdf.AppendVarint(sender, uint64(ssrc))
	sender = pbTag(sender, 5, 0)
	sender = kdf.AppendVarint(sender, 0)
	sender = pbTag(sender, 6, 0)
	sender = kdf.AppendVarint(sender, 0)
	return pbLenDelim(nil, 1, sender)
}

func CreateAPKSenderSubscriptions(ssrc uint32, pid *uint32) []byte {
	var ssrcLayers []byte
	ssrcLayers = pbTag(ssrcLayers, 1, 0)
	ssrcLayers = kdf.AppendVarint(ssrcLayers, pbZigzag(int64(ssrc)))
	if pid != nil {
		var p []byte
		p = pbTag(p, 1, 0)
		p = kdf.AppendVarint(p, pbZigzag(int64(*pid)))
		p = pbLenDelim(p, 2, []byte("audio"))
		ssrcLayers = pbLenDelim(ssrcLayers, 2, p)
	}
	ext := pbLenDelim(nil, 1, ssrcLayers)
	return pbLenDelim(nil, 1, ext)
}

func CreateAPKStreamDescriptors(ssrc uint32) []byte {
	var sd []byte
	sd = pbLenDelim(sd, 1, []byte("audio"))
	sd = pbLenDelim(sd, 2, []byte("OPUS"))
	sd = pbTag(sd, 3, 0)
	sd = kdf.AppendVarint(sd, pbZigzag(int64(ssrc)))
	sd = pbTag(sd, 4, 0)
	sd = kdf.AppendVarint(sd, 0)
	return pbLenDelim(nil, 1, sd)
}

func BuildAndroidAllocateRequest(transactionID [12]byte, relayToken []byte, ssrc uint32, pid *uint32, integrityKey []byte, includeFingerprint bool) []byte {
	attrs := stunAttr(attrRelayToken, relayToken)
	attrs = appendAttr(attrs, attrSenderSubscriptionsV2, CreateAPKSenderSubscriptions(ssrc, pid))
	attrs = appendAttr(attrs, attrStreamDescriptors, CreateAPKStreamDescriptors(ssrc))
	if integrityKey == nil {
		integrityKey = []byte{}
	}
	return EncodeRequest(MsgAllocateRequest, transactionID, attrs, integrityKey, includeFingerprint)
}
