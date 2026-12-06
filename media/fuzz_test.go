package media

import (
	"bytes"
	"testing"
)

func garbageBuffers() [][]byte {
	seed := []byte{
		0x80, 0xc8, 0x00, 0x06, 0xde, 0xad, 0xbe, 0xef, 0x21, 0x12, 0xa4, 0x42, 0x01, 0x02,
		0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x00, 0x09, 0x00, 0x08, 0x00, 0x00, 0x04, 0x01,
	}
	var bufs [][]byte
	for i := 0; i <= len(seed); i++ {
		bufs = append(bufs, append([]byte{}, seed[:i]...))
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

func exerciseParsers(b []byte) {
	_ = IsRTPVersion2(b)
	_, _ = RTPHeaderByteLength(b)
	_, _ = ParseRTPHeader(b)
	_, _ = ParseWhatsAppMediaFrameInfo(b)
	_, _ = ParseWhatsAppMediaTimeOffset(b)
	_, _ = ParseWhatsAppAudioPiggybackOffset(b)
	_, _ = ParseWhatsAppVideoExtension(b)
	_, _, _, _ = RTPExtensionProfileAndData(b)
	_, _ = PlainRTPPayload(b)
	_ = ReceivedPayloadLen(b, b)
	_, _, _ = SplitWhatsAppAudioPiggyback(b, append([]byte{}, b...))
	_, _, _ = VideoShortOffsetRange(b)
	_ = IsRTCPPacket(b)
	_, _ = RTCPPayloadType(b)
	_, _ = ParseRTCPSenderSSRC(b)
	_, _ = SummarizeRTCP(b)
	_, _, _, _ = ParseSenderReportTiming(b)
	_, _, _ = ParseFECHeader(b)
	_, _ = RecoverPacket(b, [][]byte{b})
	_, _ = UnwrapGroupForwardingPacket(b)
	_ = ClassifyRelayPacket(b)
}

func TestParsersDontPanicOnGarbage(t *testing.T) {
	for _, buf := range garbageBuffers() {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("parser panicked on garbage %x: %v", buf, r)
				}
			}()
			exerciseParsers(buf)
		}()
	}
}

func FuzzParsers(f *testing.F) {
	for _, buf := range garbageBuffers() {
		f.Add(buf)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		exerciseParsers(b)
		var fec InboundFEC
		fec.Arrive(0, 1, b)
		fec.Repair(1, 0, b)
		fec.Poll(1000)
	})
}
