package media

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"math"
	"testing"

	"github.com/w3nder/whatsmeow-voip/internal/kat"
)

func katUint(t *testing.T, v map[string]any, keys ...string) uint64 {
	t.Helper()
	var cur any = v
	for _, k := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("kats path %v not an object", keys)
		}
		cur = m[k]
	}
	f, ok := cur.(float64)
	if !ok {
		t.Fatalf("kats path %v not a number", keys)
	}
	return uint64(f)
}

func katString(t *testing.T, v map[string]any, keys ...string) string {
	t.Helper()
	return hex.EncodeToString(kat.Hex(t, v, keys...))
}

func TestEncodeHeadersMatchKAT(t *testing.T) {
	k := kat.Load(t)
	ssrc := uint32(katUint(t, k, "inputs", "ssrc"))
	speech := RTPHeader{Marker: true, PayloadType: 120, SequenceNumber: 1, SSRC: ssrc}
	if got, want := hex.EncodeToString(EncodeRTPHeader(speech)), katString(t, k, "rtp", "speechHeader16"); got != want {
		t.Fatalf("speech %s != %s", got, want)
	}
	dtx := RTPHeader{PayloadType: 120, SequenceNumber: 2, Timestamp: 320, SSRC: ssrc, ExtensionWord: 0x3001_0000, HasExtensionWord: true}
	if got, want := hex.EncodeToString(EncodeRTPHeader(dtx)), katString(t, k, "rtp", "dtxHeader20"); got != want {
		t.Fatalf("dtx %s != %s", got, want)
	}
}

func TestParseRoundTripsFixedFields(t *testing.T) {
	h := RTPHeader{Marker: true, PayloadType: 120, SequenceNumber: 0x1234, Timestamp: 0xdead_beef, SSRC: 0x0102_0304}
	b := EncodeRTPHeader(h)
	if n, ok := RTPHeaderByteLength(b); !ok || n != 16 {
		t.Fatalf("len %d %v", n, ok)
	}
	if got, ok := ParseRTPHeader(b); !ok || got != h {
		t.Fatalf("parse %+v", got)
	}
}

func TestEstimateWireBytesMatchKAT(t *testing.T) {
	k := kat.Load(t)
	payload := kat.Hex(t, k, "inputs", "payload")
	if got := EstimateSRTPRTPWireBytes(payload); uint64(got) != katUint(t, k, "rtp", "estimateSpeech12") {
		t.Fatalf("speech %d", got)
	}
	if got := EstimateSRTPRTPWireBytes([]byte{0x10}); uint64(got) != katUint(t, k, "rtp", "estimateDtx1") {
		t.Fatalf("dtx %d", got)
	}
	if got := EstimateSRTPRTPWireBytes(OpusPrimingFrame2[:]); uint64(got) != katUint(t, k, "rtp", "estimatePriming2") {
		t.Fatalf("priming %d", got)
	}
}

func TestClassifiers(t *testing.T) {
	checks := []bool{
		IsOpusDTXPayload([]byte{0x10}),
		IsOpusDTXPayload([]byte{0x90}),
		IsOpusDTXPayload([]byte{0xBB, 0x03}),
		!IsOpusDTXPayload(nil),
		isMLOWDTXPayload([]byte{0x90}),
		!isMLOWDTXPayload([]byte{0x48, 0x00}),
		IsOpusPrimingPayload(OpusPrimingFrame1[:]),
		IsOpusPrimingPayload(OpusPrimingFrame2[:]),
		!IsOpusPrimingPayload([]byte{0x12, 0x36}),
		IsOpusMLOWSpeechPayload(bytes.Repeat([]byte{0x48}, 20)),
		!IsOpusMLOWSpeechPayload(bytes.Repeat([]byte{0x48}, 4)),
		IsWhatsAppOpusRTPPayload(111),
		IsWhatsAppOpusRTPPayload(120),
		IsWhatsAppOpusRTPPayload(121),
		IsWhatsAppOpusRTPPayload(122),
		!IsWhatsAppOpusRTPPayload(96),
	}
	for i, ok := range checks {
		if !ok {
			t.Fatalf("check %d failed", i)
		}
	}
}

func TestAudioStreamPayloadTypeIsConfigurableWithoutResettingTiming(t *testing.T) {
	stream := NewRTPStream(0x1122_3344, 2_880, false)
	first := stream.NextPacket(bytes.Repeat([]byte{0x48}, 20), false)
	if first.PayloadType != RTPPayloadTypeMLOW || first.Timestamp != 0 {
		t.Fatal(first)
	}
	if !stream.SetPayloadType(RTPPayloadTypeOpus) {
		t.Fatal("set")
	}
	second := stream.NextPacket(bytes.Repeat([]byte{0x48}, 20), false)
	if second.PayloadType != RTPPayloadTypeOpus || second.SequenceNumber != 2 || second.Timestamp != 2_880 {
		t.Fatal(second)
	}
	if stream.SetPayloadType(128) {
		t.Fatal("128 accepted")
	}
}

func TestVideoStreamMarkerAndTimestampAdvancePerAU(t *testing.T) {
	s, _ := NewVideoRTPStream(0x1122_3344, VideoTSStride15FPS)
	p0 := s.NextVideoPacket(false, VideoMediaFrameInfoIDR)
	p1 := s.NextVideoPacket(false, VideoMediaFrameInfoIDR)
	p2 := s.NextVideoPacket(true, VideoMediaFrameInfoIDR)
	ps := []RTPHeader{p0, p1, p2}
	for i, p := range ps {
		if p.SequenceNumber != uint16(i) || p.Timestamp != 0 || p.Marker != (i == 2) {
			t.Fatalf("packet %d %+v", i, p)
		}
		if p.VideoExtension.MediaFrameInfo != VideoMediaFrameInfoIDR || p.VideoExtension.TransportSequence != uint16(i) {
			t.Fatalf("ext %d", i)
		}
	}
	if s.RTPTimestamp() != 0 {
		t.Fatal("SR maps to the emitted AU timestamp")
	}
	p3 := s.NextVideoPacket(true, VideoMediaFrameInfoDelta)
	if p3.Timestamp != VideoTSStride15FPS || p3.SequenceNumber != 3 || s.RTPTimestamp() != VideoTSStride15FPS {
		t.Fatal(p3)
	}
	if p3.VideoExtension.MediaFrameInfo != VideoMediaFrameInfoDelta || p3.VideoExtension.TransportSequence != 3 {
		t.Fatal(p3)
	}
	for _, p := range []RTPHeader{p0, p1, p2, p3} {
		if p.PayloadType != RTPPayloadTypeH264 || p.HasExtensionWord || p.ByteSize() != WhatsAppVideoRTPHeaderSize {
			t.Fatal(p)
		}
	}
}

func TestVideoStreamChangesCadenceWithoutResettingTimestamp(t *testing.T) {
	stream, _ := NewVideoRTPStream(0x1122_3344, VideoTSStride15FPS)
	if first := stream.NextVideoPacket(true, VideoMediaFrameInfoDelta); first.Timestamp != 0 {
		t.Fatal(first)
	}
	if !stream.SetTimestampStride(VideoTSStride20FPS) {
		t.Fatal("stride")
	}
	second := stream.NextVideoPacket(true, VideoMediaFrameInfoDelta)
	third := stream.NextVideoPacket(true, VideoMediaFrameInfoDelta)
	if second.Timestamp != VideoTSStride15FPS || third.Timestamp != VideoTSStride15FPS+VideoTSStride20FPS {
		t.Fatal(second, third)
	}
	if stream.SetTimestampStride(0) {
		t.Fatal("zero stride")
	}
	if _, ok := NewVideoRTPStream(0x1122_3344, 0); ok {
		t.Fatal("zero stride stream")
	}
}

func TestVideoSourceTimestampAcceptsRepeatAndWrapButRejectsLate(t *testing.T) {
	stream, _ := NewVideoRTPStream(0x1122_3344, VideoTSStride15FPS)
	stream.NextVideoPacket(true, VideoMediaFrameInfoDelta)
	if !stream.SetTimestamp(0) || !stream.SetTimestamp(50) || stream.SetTimestamp(math.MaxUint32-50) {
		t.Fatal("timestamps")
	}
	wrapped, _ := NewVideoRTPStream(0x1122_3344, VideoTSStride15FPS)
	if !wrapped.SetTimestamp(math.MaxUint32 - 100) {
		t.Fatal("first")
	}
	wrapped.NextVideoPacket(true, VideoMediaFrameInfoDelta)
	if !wrapped.SetTimestamp(50) {
		t.Fatal("wrap")
	}
}

func TestVideoHeaderRoundTripsThroughParse(t *testing.T) {
	s, _ := NewVideoRTPStream(0xdead_beef, VideoTSStride15FPS)
	s.NextVideoPacket(true, VideoMediaFrameInfoIDR)
	h := s.NextVideoPacket(true, VideoMediaFrameInfoDelta)
	b := EncodeRTPHeader(h)
	if n, ok := RTPHeaderByteLength(b); !ok || n != 28 {
		t.Fatal(n)
	}
	if got, ok := ParseRTPHeader(b); !ok || got != h {
		t.Fatalf("%+v != %+v", got, h)
	}
}

func TestFrameInfoIsIndependentOfOptionalExtensions(t *testing.T) {
	for info := 0; info <= 255; info++ {
		for length := 1; length <= 16; length++ {
			extension := make([]byte, length+3)
			copy(extension, []byte{0, 0x0f, 0x30 | byte(length-1), byte(info)})
			for len(extension)%4 != 0 {
				extension = append(extension, 0)
			}
			packet := []byte{0x91, 97, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 2, 0xde, 0xbe, 0, byte(len(extension) / 4)}
			packet = append(packet, extension...)
			if got, ok := ParseWhatsAppMediaFrameInfo(packet); !ok || got != byte(info) {
				t.Fatalf("info %d len %d", info, length)
			}
			if _, ok := ParseWhatsAppVideoExtension(packet); ok {
				t.Fatal("video ext")
			}
			packet[16] = 0xbe
			packet[17] = 0xde
			if _, ok := ParseWhatsAppMediaFrameInfo(packet); ok {
				t.Fatal("other profile")
			}
		}
	}
}

func TestFrameInfoPaddingDuplicatesAndTruncationMatchWASM(t *testing.T) {
	type tc struct {
		ext  []byte
		want int
	}
	cases := []tc{
		{[]byte{0x30, 0, 0, 0}, 0},
		{[]byte{0, 0x0f, 0, 0}, -1},
		{[]byte{0xf0, 0xff, 0x30, 3}, 3},
		{[]byte{0x30, 1, 0x30, 3}, 3},
		{[]byte{0x30, 3, 0x30, 1}, 1},
		{[]byte{0x30, 1, 0x37, 3, 0, 0, 0, 0, 0, 0, 0, 0}, 1},
		{[]byte{0x37, 3, 0, 0, 0, 0, 0, 0, 0, 0x30, 1, 0}, 1},
		{[]byte{0x32, 1, 0, 0, 0x35, 3, 0, 0, 0, 0, 0, 0}, 1},
		{[]byte{0x30, 3, 0xff, 0}, 3},
		{[]byte{0xff, 0x30, 3, 0}, -1},
		{[]byte{0x30, 1, 0x3f, 3}, 1},
		{[]byte{0x3f, 3, 0, 0}, -1},
		{[]byte{0, 0, 0, 0x30}, -1},
	}
	for _, c := range cases {
		packet := []byte{0x90, 97, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 0xde, 0xbe, 0, byte(len(c.ext) / 4)}
		packet = append(packet, c.ext...)
		got, ok := ParseWhatsAppMediaFrameInfo(packet)
		if c.want < 0 {
			if ok {
				t.Fatalf("%x: got %d", c.ext, got)
			}
		} else if !ok || int(got) != c.want {
			t.Fatalf("%x: got %d %v", c.ext, got, ok)
		}
		packet[15]++
		if _, ok := ParseWhatsAppMediaFrameInfo(packet); ok {
			t.Fatalf("truncated block %x", c.ext)
		}
	}
	for _, packet := range [][]byte{{}, bytes.Repeat([]byte{0x80}, 11), bytes.Repeat([]byte{0x90}, 12), bytes.Repeat([]byte{0x80}, 12), bytes.Repeat([]byte{0x8f}, 12)} {
		if _, ok := ParseWhatsAppMediaFrameInfo(packet); ok {
			t.Fatalf("%x", packet)
		}
	}
}

func TestVideoHeaderUsesWASMExtensionLayout(t *testing.T) {
	stream, _ := NewVideoRTPStream(0x1122_3344, VideoTSStride15FPS)
	header := stream.NextVideoPacket(true, VideoMediaFrameInfoIDR)
	want := []byte{
		0x90, 0xe1,
		0x00, 0x00,
		0x00, 0x00, 0x00, 0x00,
		0x11, 0x22, 0x33, 0x44,
		0xde, 0xbe, 0x00, 0x03,
		0x30, 0x08,
		0x51, 0x00, 0x00,
		0x61, 0x00, 0x00,
		0x91, 0x00, 0x00,
		0x00,
	}
	encoded := EncodeRTPHeader(header)
	if !bytes.Equal(encoded, want) {
		t.Fatalf("%x", encoded)
	}
	profile, has, ext, ok := RTPExtensionProfileAndData(encoded)
	if !ok || !has || profile != WhatsAppRTPExtensionProfile || !bytes.Equal(ext, encoded[16:28]) {
		t.Fatal("extension view")
	}
}

func timeOffsetHeader(extension []byte) []byte {
	packet := []byte{0x90, RTPPayloadTypeH264, 0, 1, 0, 0, 0x2a, 0xf8, 0, 0, 0, 1}
	packet = binary.BigEndian.AppendUint16(packet, WhatsAppRTPExtensionProfile)
	packet = binary.BigEndian.AppendUint16(packet, uint16(len(extension)/4))
	return append(packet, extension...)
}

func TestMediaTimeOffsetReadsElementSixAlone(t *testing.T) {
	if v, ok := ParseWhatsAppMediaTimeOffset(timeOffsetHeader([]byte{0x00, 0x61, 0xff, 0x9c})); !ok || v != -100 {
		t.Fatal(v, ok)
	}
	if v, ok := ParseWhatsAppMediaTimeOffset(timeOffsetHeader([]byte{0x30, 0x08, 0x61, 0x00, 0x4f, 0, 0, 0})); !ok || v != 79 {
		t.Fatal(v, ok)
	}
	if _, ok := ParseWhatsAppMediaTimeOffset(timeOffsetHeader([]byte{0x30, 0x08, 0, 0})); ok {
		t.Fatal("none")
	}
	if _, ok := ParseWhatsAppMediaTimeOffset(timeOffsetHeader([]byte{0x00, 0x00, 0x61, 0x00})); ok {
		t.Fatal("truncated")
	}
	plain := timeOffsetHeader(nil)
	plain[0] = 0x80
	plain = plain[:RTPFixedHeaderLen]
	if _, ok := ParseWhatsAppMediaTimeOffset(plain); ok {
		t.Fatal("plain")
	}
}

func TestVideoShortOffsetIsWrittenInPlaceAndClamped(t *testing.T) {
	if VideoShortOffset(0) != 0 || VideoShortOffset(23) != 23 || VideoShortOffset(32_767) != math.MaxInt16 || VideoShortOffset(math.MaxUint64) != math.MaxInt16 {
		t.Fatal("clamp")
	}
	stream, _ := NewVideoRTPStream(0x1122_3344, VideoTSStride15FPS)
	header := stream.NextVideoPacketWithOffset(true, VideoMediaFrameInfoDelta, 0x0123)
	encoded := EncodeRTPHeader(header)
	start, end, ok := VideoShortOffsetRange(encoded)
	if !ok || !bytes.Equal(encoded[start:end], []byte{0x01, 0x23}) {
		t.Fatal("range")
	}
	parsed, _ := ParseRTPHeader(encoded)
	if parsed.VideoExtension.ShortOffset != 0x0123 {
		t.Fatal("parsed")
	}
	audio := EncodeRTPHeader(RTPHeader{PayloadType: RTPPayloadTypeWhatsAppAudio, SequenceNumber: 2, Timestamp: 320, SSRC: 1, ExtensionWord: WhatsAppRTPExtensionDTXWord, HasExtensionWord: true})
	if _, _, ok := VideoShortOffsetRange(audio); ok {
		t.Fatal("audio")
	}
}

func TestVideoHeaderMatchesAndroidCapture(t *testing.T) {
	k := kat.Load(t)
	captured := kat.Hex(t, k, "rtp", "androidVideoHeader28")
	if n, ok := RTPHeaderByteLength(captured); !ok || n != 28 {
		t.Fatal(n)
	}
	_, _, ext, _ := RTPExtensionProfileAndData(captured)
	if hex.EncodeToString(ext) != katString(t, k, "rtp", "androidVideoExtension12") {
		t.Fatal("ext")
	}
	want := RTPHeader{
		Marker: true, PayloadType: RTPPayloadTypeH264, SequenceNumber: 1, Timestamp: 114_120, SSRC: 0x49c5_fb8c,
		VideoExtension:    VideoRTPExtension{MediaFrameInfo: 0x09, ShortOffset: 29, TransportSequence: 0x0c3f},
		HasVideoExtension: true,
	}
	if got, ok := ParseRTPHeader(captured); !ok || got != want {
		t.Fatalf("%+v", got)
	}
	if v, ok := ParseWhatsAppMediaTimeOffset(captured); !ok || v != 29 {
		t.Fatal(v)
	}
}

func TestDeltaVideoHeaderMatchesAndroidCapture(t *testing.T) {
	k := kat.Load(t)
	captured := kat.Hex(t, k, "rtp", "androidVideoDeltaHeader28")
	if n, ok := RTPHeaderByteLength(captured); !ok || n != 28 {
		t.Fatal(n)
	}
	_, _, ext, _ := RTPExtensionProfileAndData(captured)
	if hex.EncodeToString(ext) != katString(t, k, "rtp", "androidVideoDeltaExtension12") {
		t.Fatal("ext")
	}
	want := RTPHeader{
		Marker: true, PayloadType: RTPPayloadTypeH264, SequenceNumber: 7, Timestamp: 143_010, SSRC: 0x9b19_59f0,
		VideoExtension:    VideoRTPExtension{MediaFrameInfo: 0x01, ShortOffset: 36, TransportSequence: 0x0a6a},
		HasVideoExtension: true,
	}
	if got, ok := ParseRTPHeader(captured); !ok || got != want {
		t.Fatalf("%+v", got)
	}
	if v, ok := ParseWhatsAppMediaTimeOffset(captured); !ok || v != 36 {
		t.Fatal(v)
	}
	if VideoMediaFrameInfoIDR != VideoMediaFrameInfoDelta|0x08 {
		t.Fatal("idr bit")
	}
}

func videoHeaderWithPiggyback(offset uint16, padded bool) []byte {
	first := byte(0x90)
	if padded {
		first = 0xb0
	}
	header := []byte{first, 0xe1, 0, 7, 0, 0x02, 0x2e, 0xa2, 0x9b, 0x19, 0x59, 0xf0, 0xde, 0xbe, 0, 4}
	return append(header, 0x30, 0x01, 0x51, 0, 0, 0x61, 0, 0x24, 0x71, byte(offset>>8), byte(offset), 0x91, 0x0a, 0x6a, 0, 0)
}

func TestTheAudioPiggybackOffsetIsReadAmongTheOtherVideoElements(t *testing.T) {
	header := videoHeaderWithPiggyback(321, false)
	if v, ok := ParseWhatsAppAudioPiggybackOffset(header); !ok || v != 321 {
		t.Fatal(v)
	}
	if _, ok := ParseWhatsAppVideoExtension(header); ok {
		t.Fatal("video ext")
	}
	if v, ok := ParseWhatsAppMediaFrameInfo(header); !ok || v != 0x01 {
		t.Fatal(v)
	}
	captured := kat.Hex(t, kat.Load(t), "rtp", "androidVideoDeltaHeader28")
	if _, ok := ParseWhatsAppAudioPiggybackOffset(captured); ok {
		t.Fatal("a video packet with no audio in it says so")
	}
}

func TestOnlyAWellFormedPiggybackElementIsBelieved(t *testing.T) {
	rfc := videoHeaderWithPiggyback(40, false)
	binary.BigEndian.PutUint16(rfc[12:], RFC8285OneByteExtensionProfile)
	if v, ok := ParseWhatsAppAudioPiggybackOffset(rfc); !ok || v != 40 {
		t.Fatal(v)
	}
	other := videoHeaderWithPiggyback(40, false)
	binary.BigEndian.PutUint16(other[12:], 0x1000)
	if _, ok := ParseWhatsAppAudioPiggybackOffset(other); ok {
		t.Fatal("other")
	}
	wrong := videoHeaderWithPiggyback(40, false)
	wrong[24] = 0x72
	if _, ok := ParseWhatsAppAudioPiggybackOffset(wrong); ok {
		t.Fatal("wrong length")
	}
	stopped := videoHeaderWithPiggyback(40, false)
	stopped[21] = 0xf0
	if _, ok := ParseWhatsAppAudioPiggybackOffset(stopped); ok {
		t.Fatal("stopped")
	}
	bare := []byte{0x80, 0xe1, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1}
	if _, ok := ParseWhatsAppAudioPiggybackOffset(bare); ok {
		t.Fatal("bare")
	}
}

func TestAPiggybackedAudioPacketIsSplitOffTheMediaItRodeWith(t *testing.T) {
	header := videoHeaderWithPiggyback(5, false)
	mediaPart := []byte{0x41, 1, 2, 3, 4}
	audio := []byte{0x80, 0xfa, 0, 9, 0, 0, 0x21, 0xc0, 0x12, 0x34, 0x56, 0x78, 0x50, 7, 7}
	payload := append(append([]byte{}, mediaPart...), audio...)
	media, got, ok := SplitWhatsAppAudioPiggyback(header, payload)
	if !ok || !bytes.Equal(got, audio) || !bytes.Equal(media, mediaPart) {
		t.Fatal("split")
	}
	for _, offset := range []uint16{0, 20, 21} {
		header := videoHeaderWithPiggyback(offset, false)
		payload := append(append([]byte{}, mediaPart...), audio...)
		media, _, ok := SplitWhatsAppAudioPiggyback(header, payload)
		if ok || len(media) != len(mediaPart)+len(audio) {
			t.Fatal(offset)
		}
	}
}

func TestReceivedPayloadCountExcludesPaddingBeforeEmbeddedAudio(t *testing.T) {
	header := videoHeaderWithPiggyback(7, true)
	payload := []byte{0x41, 1, 2, 3, 0, 0, 3}
	audio := []byte{0x80, 0xfa, 0, 9, 0, 0, 0x21, 0xc0, 0x12, 0x34, 0x56, 0x78, 0x50}
	payload = append(payload, audio...)
	if got := ReceivedPayloadLen(header, payload); got != 4+len(audio) {
		t.Fatal(got)
	}
	if ReceivedPayloadLen([]byte{0xa0}, []byte{1, 2, 0, 2}) != 2 ||
		ReceivedPayloadLen([]byte{0x80}, []byte{1, 2, 0, 2}) != 4 ||
		ReceivedPayloadLen([]byte{0xa0}, nil) != 0 ||
		ReceivedPayloadLen([]byte{0xa0}, []byte{9}) != 1 {
		t.Fatal("plain")
	}
}

func TestPaddingBelongsToTheMediaPartOfAPiggybackedPacket(t *testing.T) {
	header := videoHeaderWithPiggyback(7, true)
	payload := []byte{0x41, 1, 2, 3, 0, 0, 3}
	audio := []byte{0x80, 0xfa, 0, 9, 0, 0, 0x21, 0xc0, 0x12, 0x34, 0x56, 0x78, 0x50}
	payload = append(payload, audio...)
	media, got, ok := SplitWhatsAppAudioPiggyback(header, payload)
	if !ok || !bytes.Equal(got, audio) || !bytes.Equal(media, []byte{0x41, 1, 2, 3}) {
		t.Fatalf("%x %x", media, got)
	}
}

func TestAPlainRTPPayloadSkipsTheHeaderExtensionAndPadding(t *testing.T) {
	packet := EncodeRTPHeader(RTPHeader{PayloadType: RTPPayloadTypeMLOWSeparate, SequenceNumber: 9, Timestamp: 960, SSRC: 0x1234_5678})
	if len(packet) != WhatsAppRTPHeaderSize {
		t.Fatal(len(packet))
	}
	packet = append(packet, 0x50, 1, 2)
	if p, ok := PlainRTPPayload(packet); !ok || !bytes.Equal(p, []byte{0x50, 1, 2}) {
		t.Fatal(p)
	}
	packet[0] |= 0x20
	packet = append(packet, 0, 2)
	if p, ok := PlainRTPPayload(packet); !ok || !bytes.Equal(p, []byte{0x50, 1, 2}) {
		t.Fatal(p)
	}
	headerOnly := EncodeRTPHeader(RTPHeader{PayloadType: RTPPayloadTypeMLOW, SequenceNumber: 1, SSRC: 1})
	if _, ok := PlainRTPPayload(headerOnly); ok {
		t.Fatal("header only")
	}
}

func TestExtensionViewHandlesOneByteProfileAndMalformedLengths(t *testing.T) {
	packet := []byte{0x90, 97, 0, 1, 0, 0, 0, 2, 0, 0, 0, 3, 0xbe, 0xde, 0, 1, 0x31, 1, 2, 3, 0x65}
	profile, has, ext, ok := RTPExtensionProfileAndData(packet)
	if !ok || !has || profile != 0xbede || !bytes.Equal(ext, packet[16:20]) {
		t.Fatal("view")
	}
	if n, ok := RTPHeaderByteLength(packet); !ok || n != 20 {
		t.Fatal(n)
	}
	malformed := append([]byte{}, packet...)
	malformed[15] = 2
	if _, _, _, ok := RTPExtensionProfileAndData(malformed); ok {
		t.Fatal("malformed")
	}
}

func TestVideoStreamWrapsSeqAndTimestamp(t *testing.T) {
	s, _ := NewVideoRTPStream(1, math.MaxUint32)
	s.seq = math.MaxUint16
	s.timestamp = math.MaxUint32
	if p := s.NextVideoPacket(true, VideoMediaFrameInfoIDR); p.SequenceNumber != math.MaxUint16 {
		t.Fatal(p)
	}
	p := s.NextVideoPacket(false, VideoMediaFrameInfoDelta)
	if p.SequenceNumber != 0 || p.Timestamp != math.MaxUint32-1 {
		t.Fatal(p)
	}
}

func TestStreamSequenceAndMarker(t *testing.T) {
	s := NewRTPStream(0xabcd, 320, false)
	p0 := s.NextPacket(OpusPrimingFrame2[:], false)
	if p0.SequenceNumber != 1 || p0.Timestamp != 0 || p0.Marker {
		t.Fatal(p0)
	}
	d1 := s.NextPacket([]byte{0x90}, false)
	if d1.SequenceNumber != 2 || d1.Timestamp != 320 || d1.Marker {
		t.Fatal(d1)
	}
	if !d1.HasExtensionWord || d1.ExtensionWord != WhatsAppRTPExtensionDTXWord || s.RTPTimestamp() != 320 {
		t.Fatal(d1)
	}
	speech := bytes.Repeat([]byte{0x48}, 40)
	sp := s.NextPacket(speech, false)
	if sp.SequenceNumber != 3 || sp.Timestamp != 640 || !sp.Marker || s.RTPTimestamp() != 640 {
		t.Fatal(sp)
	}
	if s.NextPacket(speech, false).Marker {
		t.Fatal("second speech marker")
	}
	if s.NextPacket([]byte{0x90}, false).Marker {
		t.Fatal("dtx marker")
	}
	if !s.NextPacket(speech, false).Marker {
		t.Fatal("speech after DTX must re-arm the marker")
	}
}

func TestNativeOpusCanDisableMLOWSpeechMarkers(t *testing.T) {
	stream := NewRTPStream(0xabcd, 960, false)
	stream.SetMLOWProfile(false)
	speech := bytes.Repeat([]byte{0x58}, 80)
	if stream.NextPacket(speech, false).Marker {
		t.Fatal("marker")
	}
	stream.NextPacket([]byte{0x10}, false)
	if stream.NextPacket(speech, false).Marker {
		t.Fatal("marker after dtx")
	}
}

func TestShortMLOWSpeechIsNotClassifiedAsDTX(t *testing.T) {
	stream := NewRTPStream(0xabcd, 960, false)
	if !stream.NextPacket([]byte{0x48, 0x00}, false).Marker {
		t.Fatal("first marker")
	}
	next := stream.NextPacket([]byte{0x48, 0x00}, false)
	if next.Marker || next.HasExtensionWord {
		t.Fatal(next)
	}
}

func TestRTPTimestampAfter(t *testing.T) {
	if RTPTimestampAfter(100, 20, 48_000) != 100+960 {
		t.Fatal("simple")
	}
	if RTPTimestampAfter(math.MaxUint32, 1000, 90_000) != 90_000-1 {
		t.Fatal("wrap")
	}
}

func TestWarpPiggybackExtension(t *testing.T) {
	s := NewRTPStream(1, 960, true)
	speech := bytes.Repeat([]byte{0x48}, 40)
	for i := range 4 {
		h := s.NextPacket(speech, false)
		if h.HasExtensionWord != (i >= 2) {
			t.Fatalf("packet %d %+v", i, h)
		}
	}
}
