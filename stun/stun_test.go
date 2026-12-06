package stun

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"slices"
	"testing"

	"github.com/w3nder/whatsmeow-voip/internal/kat"
)

func wasmStreamSlotWords() [9]uint32 {
	var out [9]uint32
	for i, s := range wasmStreamSlots {
		out[i] = s.slotWord
	}
	return out
}

func katString(t *testing.T, k map[string]any, keys ...string) string {
	t.Helper()
	var cur any = k
	for _, key := range keys {
		cur = cur.(map[string]any)[key]
	}
	s, ok := cur.(string)
	if !ok {
		t.Fatalf("kats path %v is not a string", keys)
	}
	return s
}

func katUint(t *testing.T, k map[string]any, keys ...string) uint64 {
	t.Helper()
	var cur any = k
	for _, key := range keys {
		cur = cur.(map[string]any)[key]
	}
	f, ok := cur.(float64)
	if !ok {
		t.Fatalf("kats path %v is not a number", keys)
	}
	return uint64(f)
}

func tx12(t *testing.T, k map[string]any) [12]byte {
	var tx [12]byte
	copy(tx[:], kat.Hex(t, k, "stun", "tx"))
	return tx
}

func TestCRC32IsIEEE(t *testing.T) {
	k := kat.Load(t)
	if uint64(crc32IEEE([]byte("abc"))) != katUint(t, k, "stun", "crc32_abc") {
		t.Fatal("crc32 kat mismatch")
	}
	if crc32IEEE([]byte("abc")) != 0x352441c2 {
		t.Fatal("crc32 mismatch")
	}
}

func TestAttrAndEndpointMatchKAT(t *testing.T) {
	k := kat.Load(t)
	token := kat.Hex(t, k, "stun", "relayToken")
	if got := hex.EncodeToString(stunAttr(attrRelayToken, token)); got != katString(t, k, "stun", "attr_token") {
		t.Fatalf("attr_token %s", got)
	}
	ep, ok := EncodeXORRelayEndpoint("157.240.226.133", 3478)
	if !ok {
		t.Fatal("endpoint rejected")
	}
	if got := hex.EncodeToString(ep[:]); got != katString(t, k, "stun", "xorEndpoint") {
		t.Fatalf("xorEndpoint %s", got)
	}
	ssrc := uint32(katUint(t, k, "inputs", "ssrc"))
	sub := CreateNativeSenderSubscription(ssrc)
	if got := hex.EncodeToString(sub[:]); got != katString(t, k, "stun", "nativeSenderSub") {
		t.Fatalf("nativeSenderSub %s", got)
	}
}

func TestEncodeXORRelayEndpointRejectsMalformed(t *testing.T) {
	for _, s := range []string{"", "1.2.3", "1.2.3.256", "a.b.c.d", "1.2.3.4.5", "-1.2.3.4"} {
		if _, ok := EncodeXORRelayEndpoint(s, 1); ok {
			t.Fatalf("accepted %q", s)
		}
	}
	a, ok := EncodeXORRelayEndpoint("+1.2.3.4", 1)
	b, _ := EncodeXORRelayEndpoint("1.2.3.4", 1)
	if !ok || a != b {
		t.Fatal("leading plus should parse like Rust u8::from_str")
	}
}

func TestEncodeRequestMIAndFingerprintMatchKAT(t *testing.T) {
	k := kat.Load(t)
	tx := tx12(t, k)
	token := kat.Hex(t, k, "stun", "relayToken")
	miKey := kat.Hex(t, k, "stun", "miKey")
	attrs := stunAttr(attrRelayToken, token)
	minimal := EncodeRequest(MsgAllocateRequest, tx, attrs, miKey, false)
	if got := hex.EncodeToString(minimal); got != katString(t, k, "stun", "minimalMi") {
		t.Fatalf("minimalMi %s", got)
	}
	withFP := EncodeRequest(MsgAllocateRequest, tx, attrs, miKey, true)
	if got := hex.EncodeToString(withFP); got != katString(t, k, "stun", "withFp") {
		t.Fatalf("withFp %s", got)
	}
}

func TestTruncatedSTUNDrivesNoAllocateDecision(t *testing.T) {
	var tx [12]byte
	ok := EncodeRequest(MsgAllocateSuccess, tx, nil, nil, false)
	if !IsAllocateOrBindingSuccess(ok) {
		t.Fatal("bare success rejected")
	}
	truncatedOK := slices.Clone(ok)
	truncatedOK[2] = 0x00
	truncatedOK[3] = 0x40
	if IsAllocateOrBindingSuccess(truncatedOK) {
		t.Fatal("truncated success accepted")
	}
	truncatedErr := EncodeRequest(MsgAllocateError, tx, nil, nil, false)
	truncatedErr[2] = 0x00
	truncatedErr[3] = 0x40
	if IsAllocateError(truncatedErr) {
		t.Fatal("truncated error accepted")
	}
}

func TestErrorCodeValueBeyondBodyIsNotParsed(t *testing.T) {
	pkt := []byte{0x01, 0x13, 0x00, 0x04}
	pkt = binary.BigEndian.AppendUint32(pkt, stunMagic)
	pkt = append(pkt, make([]byte, 12)...)
	pkt = append(pkt, 0x00, 0x09, 0x00, 0x04)
	pkt = append(pkt, 0x00, 0x00, 0x04, 0x01)
	if !IsAllocateError(pkt) {
		t.Fatal("expected allocate error")
	}
	if _, ok := ParseErrorCode(pkt); ok {
		t.Fatal("error code beyond body parsed")
	}
}

func TestParseErrorCode(t *testing.T) {
	var tx [12]byte
	attrs := stunAttr(attrErrorCode, []byte{0, 0, 4, 1})
	pkt := EncodeRequest(MsgAllocateError, tx, attrs, nil, false)
	code, ok := ParseErrorCode(pkt)
	if !ok || code != 401 {
		t.Fatalf("got %d %v", code, ok)
	}
	pkt = EncodeRequest(MsgAllocateSuccess, tx, attrs, nil, false)
	if _, ok := ParseErrorCode(pkt); ok {
		t.Fatal("success parsed as error")
	}
}

func TestUnalignedSTUNBodyLengthIsRejected(t *testing.T) {
	var tx [12]byte
	pkt := EncodeRequest(MsgAllocateSuccess, tx, nil, nil, false)
	pkt = append(pkt, 0xAA)
	pkt[2] = 0x00
	pkt[3] = 0x01
	if IsAllocateOrBindingSuccess(pkt) {
		t.Fatal("unaligned accepted")
	}
}

func decodeVarint(t *testing.T, b []byte, i *int) uint64 {
	t.Helper()
	var val uint64
	var shift uint
	for {
		if *i >= len(b) {
			t.Fatal("varint overrun")
		}
		c := b[*i]
		*i++
		val |= uint64(c&0x7f) << shift
		if c&0x80 == 0 {
			return val
		}
		shift += 7
	}
}

type descKey struct{ streamIndex, subType uint32 }

func decodeStreamDescriptors(t *testing.T, buf []byte) map[descKey]uint32 {
	out := map[descKey]uint32{}
	i := 0
	for i < len(buf) {
		if decodeVarint(t, buf, &i) != 1<<3|2 {
			t.Fatal("top-level repeated field 1")
		}
		n := int(decodeVarint(t, buf, &i))
		end := i + n
		var sidx, sub uint32
		var ssrc uint32
		have := false
		for i < end {
			switch field := decodeVarint(t, buf, &i) >> 3; field {
			case 1:
				sidx = uint32(decodeVarint(t, buf, &i))
			case 2:
				sub = uint32(decodeVarint(t, buf, &i))
			case 3:
				ssrc = uint32(decodeVarint(t, buf, &i))
				have = true
			default:
				t.Fatalf("unexpected descriptor field %d", field)
			}
		}
		if !have {
			t.Fatal("descriptor carries no ssrc")
		}
		out[descKey{sidx, sub}] = ssrc
	}
	return out
}

func findAttr(attrs []Attribute, typ uint16) (Attribute, bool) {
	for _, a := range attrs {
		if a.Type == typ {
			return a, true
		}
	}
	return Attribute{}, false
}

func attrTypes(attrs []Attribute) []uint16 {
	out := make([]uint16, len(attrs))
	for i, a := range attrs {
		out[i] = a.Type
	}
	return out
}

func TestWasmAllocateCarriesDynamicStreamDescriptors(t *testing.T) {
	k := kat.Load(t)
	tx := tx12(t, k)
	token := kat.Hex(t, k, "stun", "relayToken")
	miKey := kat.Hex(t, k, "stun", "miKey")
	ep, _ := EncodeXORRelayEndpoint("157.240.226.133", 3478)
	callID := "CALL-ID-0001"
	participant := FormatE2ESRTPParticipantID("12345:0@lid")
	alloc := BuildWasmAllocateRequest(tx, token, ep, miKey, callID, participant)
	attrs := ParseAttributes(alloc)
	if attrs[0].Type != attrRelayToken {
		t.Fatal("first attr not relay token")
	}
	sd, ok := findAttr(attrs, attrStreamDescriptors)
	if !ok {
		t.Fatal("stream descriptors missing")
	}
	if !bytes.Equal(sd.Value, CreateWasmStreamDescriptors(callID, participant)) {
		t.Fatal("stream descriptors mismatch")
	}
	if _, ok := findAttr(attrs, attrWasmRelayEndpoint); !ok {
		t.Fatal("relay endpoint missing")
	}
	mi, ok := findAttr(attrs, attrMessageIntegrity)
	if !ok || len(mi.Value) != 20 {
		t.Fatal("message integrity missing")
	}
	ping := BuildWhatsAppPing(tx)
	if got := hex.EncodeToString(ping[:]); got != katString(t, k, "stun", "ping") {
		t.Fatalf("ping %s", got)
	}
}

func TestGroupAllocateMatchesCapturedSubscriptionAndHBHFECShape(t *testing.T) {
	streamSSRCs := [9]uint32{
		0x3ea26c0c, 0x0bf99b28, 0xf42e4556, 0x14e8f126, 0xbb16134f,
		0x98b14f00, 0xe0e04163, 0x74ed8516, 0xdea8a613,
	}
	tx := [12]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	endpoint := [6]byte{0x2c, 0x84, 0xbc, 0xe2, 0xb5, 0xc7}
	req := WasmGroupAllocateRequest{
		TransactionID:   tx,
		RelayToken:      []byte{1, 2, 3},
		EndpointXOR:     endpoint,
		IntegrityKey:    []byte("0123456789abcdef"),
		StreamSSRCs:     streamSSRCs,
		AppDataSSRC:     0xb31ded3e,
		HBHFECSSRCs:     [2]uint32{0xc1a17938, 0x1bb20c84},
		ParticipantPIDs: []uint32{2, 1, 2},
	}
	attrs := ParseAttributes(BuildWasmGroupAllocateRequest(&req))
	want := []uint16{attrRelayToken, attrSenderSubscriptionsV2, attrReceiverSubscriptions, attrStreamDescriptors, attrParticipantCount, attrWasmRelayEndpoint, attrMessageIntegrity}
	if !slices.Equal(attrTypes(attrs), want) {
		t.Fatalf("attr order %x", attrTypes(attrs))
	}
	if got := hex.EncodeToString(attrs[1].Value); got != "0a1f0a1d0a0fa6e2a3a701cfa6d8d80b809ec5c5091204080110011204080210010a130a110a0fe38281870e968ab6a70793cca2f50d0a1a0a180a0e8cd889f503a8b6e65fd68ab9a10f12020801120208020a110a0f0a05bedaf7980b1202080112020802" {
		t.Fatalf("sender subs %s", got)
	}
	if got := hex.EncodeToString(attrs[2].Value); got != "1202080112020802" {
		t.Fatalf("receiver subs %s", got)
	}
	if got := hex.EncodeToString(attrs[3].Value); got != "0a06188cd889f5030a07100118a8b6e65f0a08100218d68ab9a10f0a08080118a6e2a3a7010a0a0801100118cfa6d8d80b0a0a0801100218809ec5c5090a08080218e38281870e0a0a0802100118968ab6a7070a0a080210021893cca2f50d0a0a0803100318b8f2858d0c0a0a08041003188499c8dd01" {
		t.Fatalf("descriptors %s", got)
	}
	if !bytes.Equal(attrs[4].Value, []byte{2}) {
		t.Fatal("participant count")
	}

	req.ParticipantPIDs = []uint32{1}
	oneAttrs := ParseAttributes(BuildWasmGroupAllocateRequest(&req))
	if !bytes.Equal(oneAttrs[3].Value, CreateWasmStreamDescriptorsFromSSRCs(streamSSRCs, [2]uint32{})) {
		t.Fatal("one pid descriptors")
	}

	req.ParticipantPIDs = nil
	noAttrs := ParseAttributes(BuildWasmGroupAllocateRequest(&req))
	if !slices.Equal(attrTypes(noAttrs), []uint16{attrRelayToken, attrStreamDescriptors, attrWasmRelayEndpoint, attrMessageIntegrity}) {
		t.Fatalf("no pid attr order %x", attrTypes(noAttrs))
	}
}

func TestStreamDescriptorsAnnounceTheLiveMediaSSRCs(t *testing.T) {
	callID := "CALL-ID-0001"
	participant := FormatE2ESRTPParticipantID("12345:0@lid")
	entries := decodeStreamDescriptors(t, CreateWasmStreamDescriptors(callID, participant))
	if v, ok := entries[descKey{1, 0}]; !ok || v != DeriveVideoParticipantSSRC(callID, participant) {
		t.Fatal("video0 media ssrc")
	}
	if v, ok := entries[descKey{0, 0}]; !ok || v != DeriveWasmParticipantSSRC(callID, participant, 0) {
		t.Fatal("audio media ssrc")
	}
	if len(entries) != 9 {
		t.Fatalf("entries %d", len(entries))
	}
}

func TestParseRoundTripsAttributes(t *testing.T) {
	k := kat.Load(t)
	minimal := kat.Hex(t, k, "stun", "minimalMi")
	if !IsPacket(minimal) {
		t.Fatal("not stun")
	}
	if mt, ok := MessageType(minimal); !ok || mt != MsgAllocateRequest {
		t.Fatal("message type")
	}
	attrs := ParseAttributes(minimal)
	if len(attrs) != 2 {
		t.Fatalf("attrs %d", len(attrs))
	}
	if attrs[0].Type != attrRelayToken || !bytes.Equal(attrs[0].Value, kat.Hex(t, k, "stun", "relayToken")) {
		t.Fatal("relay token attr")
	}
	if attrs[1].Type != attrMessageIntegrity || len(attrs[1].Value) != 20 {
		t.Fatal("mi attr")
	}
}

func TestParseAttributesTruncatedPaddingDoesNotPanic(t *testing.T) {
	p := make([]byte, 20)
	p = append(p, 0x40, 0x00, 0x00, 0x01, 0xAB)
	if len(p) != 25 {
		t.Fatal("len")
	}
	attrs := ParseAttributes(p)
	if len(attrs) != 1 || !bytes.Equal(attrs[0].Value, []byte{0xAB}) {
		t.Fatalf("attrs %v", attrs)
	}
}

func TestProtobufPayloadsMatchKAT(t *testing.T) {
	k := kat.Load(t)
	ssrc := uint32(katUint(t, k, "inputs", "ssrc"))
	pid := uint32(7)
	cases := []struct {
		name string
		got  []byte
	}{
		{"voip_sender_subscriptions", CreateVoipSenderSubscriptions(ssrc)},
		{"apk_sender_subscriptions_nopid", CreateAPKSenderSubscriptions(ssrc, nil)},
		{"apk_sender_subscriptions_pid", CreateAPKSenderSubscriptions(ssrc, &pid)},
		{"apk_stream_descriptors", CreateAPKStreamDescriptors(ssrc)},
	}
	for _, c := range cases {
		if got := hex.EncodeToString(c.got); got != katString(t, k, "stun_proto", c.name) {
			t.Fatalf("%s: %s", c.name, got)
		}
	}
}

func TestAndroidAllocateCarriesThreeAttrs(t *testing.T) {
	k := kat.Load(t)
	tx := tx12(t, k)
	token := kat.Hex(t, k, "stun", "relayToken")
	miKey := kat.Hex(t, k, "stun", "miKey")
	ssrc := uint32(katUint(t, k, "inputs", "ssrc"))
	attrs := ParseAttributes(BuildAndroidAllocateRequest(tx, token, ssrc, nil, miKey, false))
	if !slices.Equal(attrTypes(attrs), []uint16{attrRelayToken, attrSenderSubscriptionsV2, attrStreamDescriptors, attrMessageIntegrity}) {
		t.Fatalf("attr order %x", attrTypes(attrs))
	}
	if !bytes.Equal(attrs[2].Value, CreateAPKStreamDescriptors(ssrc)) {
		t.Fatal("stream descriptors")
	}
}

func TestPongMatching(t *testing.T) {
	k := kat.Load(t)
	tx := tx12(t, k)
	ping := BuildWhatsAppPing(tx)
	pong := slices.Clone(ping[:])
	binary.BigEndian.PutUint16(pong[0:2], MsgWhatsAppPong)
	if !IsWhatsAppPong(pong, tx[:]) {
		t.Fatal("pong with tx")
	}
	if !IsWhatsAppPong(pong, nil) {
		t.Fatal("pong without tx")
	}
	wrong := make([]byte, 12)
	if IsWhatsAppPong(pong, wrong) {
		t.Fatal("pong wrong tx")
	}
}

func garbageBuffers() [][]byte {
	seed := []byte{
		0x80, 0xc8, 0x00, 0x06, 0xde, 0xad, 0xbe, 0xef, 0x21, 0x12, 0xa4, 0x42, 0x01, 0x02,
		0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x00, 0x09, 0x00, 0x08, 0x00, 0x00, 0x04, 0x01,
	}
	var bufs [][]byte
	for i := 0; i <= len(seed); i++ {
		bufs = append(bufs, slices.Clone(seed[:i]))
	}
	for _, n := range []int{0, 1, 2, 3, 7, 8, 11, 12, 19, 20, 21, 64, 255} {
		bufs = append(bufs, bytes.Repeat([]byte{0xFF}, n))
	}
	bufs = append(bufs,
		[]byte{0x00, 0x01, 0xff, 0xff, 0x21, 0x12, 0xa4, 0x42, 1, 2, 3, 4, 5, 6, 7, 8},
		[]byte{0x00, 0x01, 0x00, 0x10, 0x21, 0x12, 0xa4, 0x42, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 0x40, 0x00, 0xff, 0xff, 0xaa},
		[]byte{0x90, 0x78, 0x12, 0x34, 0, 0, 0, 0, 0, 0, 0, 0, 0xde, 0xbe, 0xff, 0xff},
		[]byte{0x90, 0x78, 0x12, 0x34, 0, 0, 0, 0, 0, 0, 0, 0, 0x10},
	)
	return bufs
}

func TestParsersDontPanicOnGarbage(t *testing.T) {
	for _, b := range garbageBuffers() {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("parser panicked on garbage %x: %v", b, r)
				}
			}()
			IsPacket(b)
			MessageType(b)
			TransactionID(b)
			ParseAttributes(b)
			ParseErrorCode(b)
			IsAllocateOrBindingSuccess(b)
			IsAllocateError(b)
			IsWhatsAppPong(b, nil)
		}()
	}
}

func FuzzParsers(f *testing.F) {
	for _, b := range garbageBuffers() {
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		IsPacket(b)
		MessageType(b)
		TransactionID(b)
		ParseAttributes(b)
		ParseErrorCode(b)
		IsAllocateOrBindingSuccess(b)
		IsAllocateError(b)
		IsWhatsAppPong(b, nil)
		IsWhatsAppPong(b, b)
	})
}
