package media

import "testing"

func TestAudioFormatPresetsAreValid(t *testing.T) {
	for _, f := range []AudioFormat{AudioFormatMLOW16kHz60ms, AudioFormatOpusMLOW16kHz60ms, AudioFormatOpus16kHz60ms, AudioFormatOpusRFC7587_16kHz60ms, AudioFormatOpusRFC7587_48kHz60ms} {
		if !f.IsValid() {
			t.Fatalf("%+v", f)
		}
	}
	bad := AudioFormatMLOW16kHz60ms
	bad.RTPTimestampStep = 0
	if bad.IsValid() {
		t.Fatal("zero step")
	}
	bad = AudioFormatMLOW16kHz60ms
	bad.RTPPayloadType = 128
	if bad.IsValid() {
		t.Fatal("pt 128")
	}
}

func TestAcceptsRTPPayloadType(t *testing.T) {
	mlow := AudioFormatMLOW16kHz60ms
	for _, pt := range []uint8{120, 121, 122} {
		if !mlow.AcceptsRTPPayloadType(pt) {
			t.Fatal(pt)
		}
	}
	if mlow.AcceptsRTPPayloadType(111) {
		t.Fatal("111")
	}
	opus := AudioFormatOpus16kHz60ms
	if !opus.AcceptsRTPPayloadType(120) || opus.AcceptsRTPPayloadType(121) || opus.AcceptsRTPPayloadType(122) {
		t.Fatal("opus")
	}
	rfc := AudioFormatOpusRFC7587_16kHz60ms
	if !rfc.AcceptsRTPPayloadType(111) || rfc.AcceptsRTPPayloadType(120) {
		t.Fatal("rfc")
	}
}

func TestSiblingFor(t *testing.T) {
	if f, ok := AudioFormatMLOW16kHz60ms.SiblingFor(AudioCodecOpus); !ok || f != AudioFormatOpus16kHz60ms {
		t.Fatal("mlow->opus")
	}
	if f, ok := AudioFormatOpus16kHz60ms.SiblingFor(AudioCodecMLOW); !ok || f != AudioFormatMLOW16kHz60ms {
		t.Fatal("opus->mlow")
	}
	if _, ok := AudioFormatOpusRFC7587_16kHz60ms.SiblingFor(AudioCodecMLOW); ok {
		t.Fatal("rfc has no sibling")
	}
}

func TestIsMLOWEmbeddedOpus(t *testing.T) {
	if !IsMLOWEmbeddedOpus([]byte{0xC1}) || IsMLOWEmbeddedOpus([]byte{0x81}) || IsMLOWEmbeddedOpus(nil) {
		t.Fatal("escape")
	}
}
