package engine

import (
	"bytes"
	"errors"
	"testing"

	"github.com/w3nder/whatsmeow-voip/media"
)

func TestASiblingHasToAgreeOnTheRateThePeerWasSignalled(t *testing.T) {
	sibling, ok := media.AudioFormatMLOW16kHz60ms.SiblingFor(media.AudioCodecOpus)
	if !ok || sibling != media.AudioFormatOpus16kHz60ms {
		t.Fatal("the one documented interchangeable pair still swaps")
	}
	resignalled := media.AudioFormatMLOW16kHz60ms
	resignalled.SignalingRate = 8_000
	if _, ok := resignalled.SiblingFor(media.AudioCodecOpus); ok {
		t.Fatal("but not into a format the peer was never told about")
	}
}

func TestNativeOpusCodecSelectionIsIndependentFromRTPClockProfile(t *testing.T) {
	native := media.AudioFormatOpus16kHz60ms
	if native.RTPProfile != media.AudioRTPProfileStandardOpus || native.RTPPayloadType != media.RTPPayloadTypeWhatsAppAudio || native.RTPClockRate != 16_000 || native.RTPTimestampStep != 960 {
		t.Fatal("native")
	}
	rfc := media.AudioFormatOpusRFC7587_16kHz60ms
	if rfc.RTPProfile != media.AudioRTPProfileStandardOpus || rfc.RTPPayloadType != media.RTPPayloadTypeOpus || rfc.RTPClockRate != 48_000 || rfc.RTPTimestampStep != 2_880 {
		t.Fatal("rfc7587")
	}
}

func TestMLOWProfileAcceptsPrimaryAndRedundancyPayloadTypes(t *testing.T) {
	f := media.AudioFormatOpusMLOW16kHz60ms
	if !f.AcceptsRTPPayloadType(media.RTPPayloadTypeMLOW) || !f.AcceptsRTPPayloadType(media.RTPPayloadTypeMLOWRed) || f.AcceptsRTPPayloadType(media.RTPPayloadTypeOpus) {
		t.Fatal("payload types")
	}
}

func TestTheMLOWProfileTakesMLOWOnItsSeparatePayloadType(t *testing.T) {
	if media.RTPPayloadTypeMLOWSeparate != 122 {
		t.Fatal("pt")
	}
	for _, f := range []media.AudioFormat{media.AudioFormatMLOW16kHz60ms, media.AudioFormatOpusMLOW16kHz60ms} {
		if !f.AcceptsRTPPayloadType(media.RTPPayloadTypeMLOWSeparate) {
			t.Fatal("accepts")
		}
		if InboundCodec(f, media.RTPPayloadTypeMLOWSeparate, []byte{0x50, 1, 2}) != media.AudioCodecMLOW {
			t.Fatal("mlow")
		}
		if InboundCodec(f, media.RTPPayloadTypeMLOWSeparate, []byte{0xF8, 1, 2}) != media.AudioCodecOpus {
			t.Fatal("escape")
		}
	}
	for _, f := range []media.AudioFormat{media.AudioFormatOpus16kHz60ms, media.AudioFormatOpusRFC7587_16kHz60ms} {
		if f.AcceptsRTPPayloadType(media.RTPPayloadTypeMLOWSeparate) {
			t.Fatal("standard opus")
		}
	}
}

func TestMLOWProfileClassifiesEmbeddedOpusOnlyOnPrimaryPT(t *testing.T) {
	f := media.AudioFormatOpusMLOW16kHz60ms
	if InboundCodec(f, media.RTPPayloadTypeMLOW, []byte{0xF8, 1, 2}) != media.AudioCodecOpus {
		t.Fatal("opus")
	}
	if InboundCodec(f, media.RTPPayloadTypeMLOW, []byte{0x50, 1, 2}) != media.AudioCodecMLOW {
		t.Fatal("mlow")
	}
	if InboundCodec(f, media.RTPPayloadTypeMLOWRed, []byte{0xC0, 1, 2}) != media.AudioCodecMLOW {
		t.Fatal("red")
	}
}

func TestOpusInMLOWRequiresTheEscapeTOC(t *testing.T) {
	f := media.AudioFormatOpusMLOW16kHz60ms
	if !AcceptsEncodedPayload(f, []byte{0xF8, 1, 2}) || !AcceptsEncodedPayload(f, []byte{0x90}) || AcceptsEncodedPayload(f, []byte{0x08, 1, 2}) || AcceptsEncodedPayload(f, nil) {
		t.Fatal("escape")
	}
}

func mustPacketize(t *testing.T, packet []byte) []byte {
	t.Helper()
	out, err := PacketizeOpusForMLOW(packet)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOpusCELTPacketRoundTripsThroughMLOWTOC(t *testing.T) {
	original := []byte{0xBB, 0x03, 1, 2, 3, 4, 5, 6}
	packet := mustPacketize(t, bytes.Clone(original))
	if packet[0] != 0xDD || !bytes.Equal(packet[1:], original[1:]) {
		t.Fatalf("%x", packet)
	}
	if err := DepacketizeOpusFromMLOW(packet); err != nil || !bytes.Equal(packet, original) {
		t.Fatalf("%x %v", packet, err)
	}
}

func TestTwoFrameOpusShorthandGetsAnExplicitDescriptor(t *testing.T) {
	cbr := mustPacketize(t, []byte{0xB9, 1, 2, 3, 4})
	if !bytes.Equal(cbr[:2], []byte{0xDD, 2}) {
		t.Fatalf("%x", cbr)
	}
	vbr := mustPacketize(t, []byte{0xBA, 2, 1, 2, 3})
	if !bytes.Equal(vbr[:3], []byte{0xDD, 0x82, 2}) {
		t.Fatalf("%x", vbr)
	}
}

func TestOpusDTXMapsToMLOWSID(t *testing.T) {
	if p := mustPacketize(t, []byte{0xB8}); !bytes.Equal(p, []byte{0x90}) {
		t.Fatalf("%x", p)
	}
	if p := mustPacketize(t, []byte{0xBB, 0x03}); !bytes.Equal(p, []byte{0x90}) {
		t.Fatalf("%x", p)
	}
}

func TestOpusCELTHangoverSilenceMapsToMLOWSID(t *testing.T) {
	if p := mustPacketize(t, []byte{0xBB, 0x03, 0xFF, 0xFE, 0xFF, 0xFE, 0xFF, 0xFE}); !bytes.Equal(p, []byte{0x90}) {
		t.Fatalf("%x", p)
	}
	if p := mustPacketize(t, []byte{0xBB, 0x83, 0x02, 0x00, 0xFF, 0xFE}); !bytes.Equal(p, []byte{0x90}) {
		t.Fatalf("%x", p)
	}
	if p := mustPacketize(t, []byte{0xBB, 0x03, 0xFF, 0xFD, 0xFF, 0xFE, 0xFF, 0xFE}); p[0] != 0xDD {
		t.Fatalf("%x", p)
	}
}

func TestSILKOpusCannotUseMLOWCELTEscape(t *testing.T) {
	_, err := PacketizeOpusForMLOW([]byte{0x08, 1, 2, 3})
	if !errors.Is(err, &OpusMLOWPacketError{Kind: OpusMLOWNotCelt, Config: 1}) {
		t.Fatal(err)
	}
}

func TestOpusEscapeRejectsMoreThan48Frames(t *testing.T) {
	_, err := PacketizeOpusForMLOW([]byte{0xBB, 49, 1, 2, 3})
	if !errors.Is(err, &OpusMLOWPacketError{Kind: OpusMLOWInvalidFramePacking}) {
		t.Fatal(err)
	}
	if err := DepacketizeOpusFromMLOW([]byte{0xDD, 49, 1, 2, 3}); !errors.Is(err, &OpusMLOWPacketError{Kind: OpusMLOWInvalidFramePacking}) {
		t.Fatal(err)
	}
}

func TestPacketizeRejectsEmpty(t *testing.T) {
	if _, err := PacketizeOpusForMLOW(nil); !errors.Is(err, &OpusMLOWPacketError{Kind: OpusMLOWEmpty}) {
		t.Fatal(err)
	}
	if err := DepacketizeOpusFromMLOW([]byte{0x10}); !errors.Is(err, &OpusMLOWPacketError{Kind: OpusMLOWNotMLOWEscape}) {
		t.Fatal(err)
	}
}
