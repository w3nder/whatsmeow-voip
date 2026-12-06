package opuspkt

import "testing"

const desktopTOC byte = 0x58

func packetWith(prefix []byte, n int, gen func(i int) byte) []byte {
	out := append([]byte{}, prefix...)
	for i := 0; i < n; i++ {
		out = append(out, gen(i))
	}
	return out
}

func seq(i int) byte { return byte(i) }

func framesOf(t *testing.T, p []byte) (uint8, bool) {
	t.Helper()
	s, ok := ParseShape(p)
	return s.Frames, ok
}

func TestTheTOCBehindTheBugReadsAsSilkWidebandSixtyMilliseconds(t *testing.T) {
	packet := packetWith([]byte{desktopTOC}, 80, seq)
	shape, ok := ParseShape(packet)
	if !ok {
		t.Fatal("a valid code-0 packet")
	}
	if shape.Mode != ModeSilk || shape.Bandwidth != BandwidthWide || shape.Stereo || shape.Frames != 1 || shape.FrameDurationUs != 60_000 {
		t.Fatalf("unexpected shape %+v", shape)
	}
	if n, ok := shape.TotalSamples(16_000); !ok || n != 960 {
		t.Fatalf("got %d %v", n, ok)
	}
}

func TestNoPacketTheMLowDecoderAcceptsCanBeMistakenForA960SampleOpusPacket(t *testing.T) {
	for _, toc := range []byte{0x10, 0x11, 0x12, 0x13, 0x50, 0x51, 0x52, 0x53} {
		for l := 1; l < 400; l++ {
			packet := packetWith([]byte{toc}, l, func(i int) byte { return byte(i % 251) })
			if shape, ok := ParseShape(packet); ok {
				if n, ok := shape.TotalSamples(16_000); ok && n == 960 {
					t.Fatalf("TOC %#04x with a %d-byte body must never claim 960 samples", toc, l)
				}
			}
		}
	}
}

func TestCodeOneRequiresAnEvenBody(t *testing.T) {
	if _, ok := ParseShape(packetWith([]byte{0x59}, 7, seq)); ok {
		t.Fatal("odd body accepted")
	}
	shape, ok := ParseShape(packetWith([]byte{0x59}, 8, seq))
	if !ok || shape.Frames != 2 {
		t.Fatalf("an even body splits: %+v %v", shape, ok)
	}
	if n, ok := shape.TotalSamples(16_000); !ok || n != 1920 {
		t.Fatalf("got %d %v", n, ok)
	}
}

func TestAPacketLongerThanTheRFCCeilingIsRejected(t *testing.T) {
	if _, ok := ParseShape(packetWith([]byte{0x5b, 0x03}, 30, seq)); ok {
		t.Fatal("180 ms accepted")
	}
}

func TestACodeThreeFrameCountMustBeWithinRange(t *testing.T) {
	for _, count := range []byte{0, 49, 63} {
		if _, ok := ParseShape(packetWith([]byte{0x0b, count}, 30, seq)); ok {
			t.Fatalf("frame count %d is out of range", count)
		}
	}
	if f, ok := framesOf(t, packetWith([]byte{0x0b, 0x06}, 30, seq)); !ok || f != 6 {
		t.Fatalf("got %d %v", f, ok)
	}
}

func TestATruncatedCodeTwoLengthIsRejected(t *testing.T) {
	if _, ok := ParseShape([]byte{0x5a, 200, 1, 2}); ok {
		t.Fatal("truncated accepted")
	}
	if f, ok := framesOf(t, packetWith([]byte{0x5a, 3}, 8, seq)); !ok || f != 2 {
		t.Fatalf("got %d %v", f, ok)
	}
}

func TestATwoByteCodeTwoLengthNeedsBothBytes(t *testing.T) {
	if _, ok := ParseShape([]byte{0x5a, 252}); ok {
		t.Fatal("accepted")
	}
}

func TestPaddingThatOverrunsThePacketIsRejected(t *testing.T) {
	if _, ok := ParseShape([]byte{0x0b, 0x41, 200, 1, 2}); ok {
		t.Fatal("accepted")
	}
}

func TestAPaddingRunAccumulatesRatherThanBeingCheckedByteByByte(t *testing.T) {
	packet := packetWith([]byte{0x0b, 0x43, 255, 255, 255, 3}, 300, seq)
	if _, ok := ParseShape(packet); ok {
		t.Fatal("accepted")
	}
}

func TestAConstantBitratePacketWhoseBodyDoesNotDivideIsRejected(t *testing.T) {
	if _, ok := ParseShape(packetWith([]byte{0x0b, 0x03}, 10, seq)); ok {
		t.Fatal("accepted")
	}
	if f, ok := framesOf(t, packetWith([]byte{0x0b, 0x03}, 9, seq)); !ok || f != 3 {
		t.Fatalf("got %d %v", f, ok)
	}
	if f, ok := framesOf(t, packetWith([]byte{0x0b, 0x83}, 10, seq)); !ok || f != 3 {
		t.Fatalf("got %d %v", f, ok)
	}
}

func TestAVariableBitratePacketWhoseFramesAreNotThereIsRejected(t *testing.T) {
	if _, ok := ParseShape([]byte{0x4b, 0x83}); ok {
		t.Fatal("accepted")
	}
	if _, ok := ParseShape(packetWith([]byte{0x4b, 0x83, 200, 200}, 100, seq)); ok {
		t.Fatal("accepted")
	}
	if f, ok := framesOf(t, packetWith([]byte{0x4b, 0x83, 200, 200}, 450, seq)); !ok || f != 3 {
		t.Fatalf("got %d %v", f, ok)
	}
	if _, ok := ParseShape([]byte{0x4b, 0x82, 252}); ok {
		t.Fatal("accepted")
	}
}

func TestAnEmptyPayloadHasNoShape(t *testing.T) {
	if _, ok := ParseShape(nil); ok {
		t.Fatal("accepted")
	}
	if _, ok := ParseShape([]byte{}); ok {
		t.Fatal("accepted")
	}
}

func TestADurationTheClockCannotExpressYieldsNoSampleCount(t *testing.T) {
	shape := Shape{Mode: ModeCelt, Bandwidth: BandwidthFull, Frames: 1, FrameDurationUs: 2_500}
	if n, ok := shape.TotalSamples(8_000); !ok || n != 20 {
		t.Fatalf("got %d %v", n, ok)
	}
	if _, ok := shape.TotalSamples(300); ok {
		t.Fatal("expected none")
	}
}

func TestEveryTOCByteEitherParsesOrIsRefusedWithoutPanicking(t *testing.T) {
	for toc := 0; toc <= 255; toc++ {
		for l := 0; l < 12; l++ {
			packet := packetWith([]byte{byte(toc)}, l, seq)
			if shape, ok := ParseShape(packet); ok {
				if shape.Frames < 1 || shape.Frames > MaxFrames {
					t.Fatalf("frames %d", shape.Frames)
				}
				if shape.FrameDurationUs*uint32(shape.Frames) > MaxPacketDurationUs {
					t.Fatalf("duration over ceiling")
				}
			}
		}
	}
}

func TestDecodeConfigTable(t *testing.T) {
	cases := []struct {
		config uint8
		mode   Mode
		bw     Bandwidth
		us     uint32
	}{
		{0, ModeSilk, BandwidthNarrow, 10_000},
		{3, ModeSilk, BandwidthNarrow, 60_000},
		{5, ModeSilk, BandwidthMedium, 20_000},
		{10, ModeSilk, BandwidthWide, 40_000},
		{12, ModeHybrid, BandwidthSuperWide, 10_000},
		{13, ModeHybrid, BandwidthSuperWide, 20_000},
		{14, ModeHybrid, BandwidthFull, 10_000},
		{15, ModeHybrid, BandwidthFull, 20_000},
		{16, ModeCelt, BandwidthNarrow, 2_500},
		{21, ModeCelt, BandwidthWide, 5_000},
		{26, ModeCelt, BandwidthSuperWide, 10_000},
		{31, ModeCelt, BandwidthFull, 20_000},
	}
	for _, c := range cases {
		m, b, us := decodeConfig(c.config)
		if m != c.mode || b != c.bw || us != c.us {
			t.Fatalf("config %d: %v %v %d", c.config, m, b, us)
		}
	}
}
