package mlow

import (
	"bytes"
	"errors"
	"testing"
)

func buildEnvelope(t *testing.T, frames [][]byte) []byte {
	t.Helper()
	out := []byte{0x82 | (frames[0][0] & 0x39), byte(len(frames))}
	for _, f := range frames[:len(frames)-1] {
		if len(f) >= 252 {
			t.Fatal("fixture keeps lengths single-byte")
		}
		out = append(out, byte(len(f)))
	}
	for _, f := range frames {
		out = append(out, f...)
	}
	return out
}

func seqBytes(from, to int) []byte {
	out := make([]byte, 0, to-from)
	for i := from; i < to; i++ {
		out = append(out, byte(i))
	}
	return out
}

func TestTwoFrameEnvelopeSplitsIntoTwoWholePackets(t *testing.T) {
	first := append([]byte{0x50}, seqBytes(0, 40)...)
	second := append([]byte{0x50}, seqBytes(40, 90)...)
	packet := buildEnvelope(t, [][]byte{first, second})
	if !IsMultiframe(packet) {
		t.Fatal("not detected as an envelope")
	}
	frames, err := SplitMultiframe(packet)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 || !bytes.Equal(frames[0], first) || !bytes.Equal(frames[1], second) {
		t.Fatalf("bad split %v", frames)
	}
}

func TestIndicatorIsNotReachableAsAnOrdinaryToc(t *testing.T) {
	envelopes := 0
	for b := 0; b <= 255; b++ {
		toc := ParseToc(byte(b))
		if !IsMultiframe([]byte{byte(b), 0x01, 0xaa}) {
			continue
		}
		envelopes++
		if !toc.Sid {
			t.Fatalf("envelope indicator %#02x would otherwise be a decodable frame", b)
		}
		if toc.StdOpus {
			t.Fatalf("the CELT escape must not be mistaken for an envelope (%#02x)", b)
		}
		if b&0x02 != 0x02 {
			t.Fatalf("indicator %#02x lacks bit 1", b)
		}
		if toc.Fec {
			t.Fatalf("a SID frame never reports FEC (%#02x)", b)
		}
	}
	if envelopes != 32 {
		t.Fatalf("indicator space is %d bytes, want 32", envelopes)
	}
}

func TestSingleBytePayloadIsNeverAnEnvelope(t *testing.T) {
	if IsMultiframe([]byte{0x92}) {
		t.Fatal("single byte detected as envelope")
	}
}

func TestFrameCountOutsideAcceptedRangeIsRefused(t *testing.T) {
	for _, count := range []byte{0, 19, 63} {
		packet := append([]byte{0x92, count}, seqBytes(0, 40)...)
		_, err := SplitMultiframe(packet)
		var bad MultiframeBadFrameCountError
		if !errors.As(err, &bad) || bad.Count != int(count) {
			t.Fatalf("count %d: got %v", count, err)
		}
	}
}

func TestLengthThatRunsPastTheEndIsRefused(t *testing.T) {
	packet := append([]byte{0x92, 0x02, 200}, seqBytes(0, 10)...)
	if _, err := SplitMultiframe(packet); !errors.Is(err, ErrMultiframeLengthOverrun) {
		t.Fatalf("got %v", err)
	}
}

func TestEnvelopeWithNothingLeftForTheLastFrameIsRefused(t *testing.T) {
	packet := append([]byte{0x92, 0x02, 10}, seqBytes(0, 10)...)
	if _, err := SplitMultiframe(packet); !errors.Is(err, ErrMultiframeEmptySubFrame) {
		t.Fatalf("got %v", err)
	}
}

func TestTwoByteLengthIsDecodedTheWayOpusEncodesIt(t *testing.T) {
	packet := []byte{0x92, 0x02, 252, 1}
	for i := 0; i < 300; i++ {
		packet = append(packet, byte(i))
	}
	frames, err := SplitMultiframe(packet)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames[0]) != 256 || len(frames[1]) != 300-256 {
		t.Fatalf("bad lengths %d %d", len(frames[0]), len(frames[1]))
	}
}

func TestDeclaredPaddingIsRemovedFromTheLastFrame(t *testing.T) {
	packet := append([]byte{0x92, 0x41, 4}, seqBytes(0, 20)...)
	frames, err := SplitMultiframe(packet)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || len(frames[0]) != 16 {
		t.Fatalf("bad split %v", frames)
	}
}

func TestPaddingThatOverrunsTheEnvelopeIsRefused(t *testing.T) {
	packet := append([]byte{0x92, 0x41, 200}, seqBytes(0, 10)...)
	if _, err := SplitMultiframe(packet); !errors.Is(err, ErrMultiframeLengthOverrun) {
		t.Fatalf("got %v", err)
	}
}

func TestTruncatedEnvelopeIsRefusedWithoutPanicking(t *testing.T) {
	if _, err := SplitMultiframe([]byte{0x92}); !errors.Is(err, ErrMultiframeTruncated) {
		t.Fatalf("got %v", err)
	}
	if _, err := SplitMultiframe([]byte{0x92, 0x02}); !errors.Is(err, ErrMultiframeTruncated) {
		t.Fatalf("got %v", err)
	}
	if _, err := SplitMultiframe([]byte{0x92, 0x02, 5}); !errors.Is(err, ErrMultiframeLengthOverrun) {
		t.Fatalf("got %v", err)
	}
}

func TestEveryShortInputEitherSplitsSanelyOrIsRefused(t *testing.T) {
	ok, refused := 0, 0
	for count := 0; count <= 255; count++ {
		for l := 0; l < 24; l++ {
			packet := []byte{0x92, byte(count)}
			for i := 0; i < l; i++ {
				packet = append(packet, byte(i%253))
			}
			frames, err := SplitMultiframe(packet)
			if err != nil {
				refused++
				continue
			}
			ok++
			if len(frames) < 1 || len(frames) > multiframeMaxFrames {
				t.Fatalf("bad frame count %d", len(frames))
			}
			total := 0
			for _, f := range frames {
				if len(f) == 0 {
					t.Fatal("empty sub-frame")
				}
				total += len(f)
			}
			if total > len(packet) {
				t.Fatal("sub-frames exceed the packet")
			}
		}
	}
	if ok == 0 || refused == 0 {
		t.Fatalf("ok=%d refused=%d", ok, refused)
	}
}
