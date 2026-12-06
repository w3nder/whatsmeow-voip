package media

import "testing"

func silkWB60ms(n int) []byte {
	out := []byte{0x58}
	for i := range n {
		out = append(out, byte(i%251))
	}
	return out
}

func probeObserve(p *InboundCodecProbe, payload []byte, active AudioCodec, span uint32, hasSpan bool) (AudioCodec, bool) {
	return p.Observe(payload, active, span, hasSpan, 16_000, 960)
}

func expectNone(t *testing.T, c AudioCodec, ok bool) {
	t.Helper()
	if ok {
		t.Fatalf("unexpected switch to %v", c)
	}
}

func expectOpus(t *testing.T, c AudioCodec, ok bool) {
	t.Helper()
	if !ok || c != AudioCodecOpus {
		t.Fatal("expected switch to Opus")
	}
}

func TestThreeAgreeingPacketsPromoteToOpus(t *testing.T) {
	var probe InboundCodecProbe
	packet := silkWB60ms(80)
	c, ok := probeObserve(&probe, packet, AudioCodecMLOW, 960, true)
	expectNone(t, c, ok)
	c, ok = probeObserve(&probe, packet, AudioCodecMLOW, 960, true)
	expectNone(t, c, ok)
	c, ok = probeObserve(&probe, packet, AudioCodecMLOW, 960, true)
	expectOpus(t, c, ok)
}

func TestAPacketWithNoCadenceOfItsOwnNeitherAgreesNorResets(t *testing.T) {
	var probe InboundCodecProbe
	packet := silkWB60ms(80)
	c, ok := probeObserve(&probe, packet, AudioCodecMLOW, 960, true)
	expectNone(t, c, ok)
	for range 3 {
		c, ok = probeObserve(&probe, packet, AudioCodecMLOW, 0, false)
		expectNone(t, c, ok)
	}
	c, ok = probeObserve(&probe, packet, AudioCodecMLOW, 960, true)
	expectNone(t, c, ok)
	c, ok = probeObserve(&probe, packet, AudioCodecMLOW, 960, true)
	expectOpus(t, c, ok)
}

func TestTheDecisionIsTakenOnce(t *testing.T) {
	var probe InboundCodecProbe
	packet := silkWB60ms(80)
	for range agreeingPacketsToSwitch {
		probeObserve(&probe, packet, AudioCodecMLOW, 960, true)
	}
	c, ok := probeObserve(&probe, packet, AudioCodecMLOW, 960, true)
	expectNone(t, c, ok)
}

func TestAValidOpusHeaderThatContradictsTheTimestampsPromotesNothing(t *testing.T) {
	var probe InboundCodecProbe
	packet := silkWB60ms(80)
	for range 10 {
		c, ok := probeObserve(&probe, packet, AudioCodecMLOW, 1_920, true)
		expectNone(t, c, ok)
	}
}

func TestASingleDisagreementResetsTheStreak(t *testing.T) {
	var probe InboundCodecProbe
	good := silkWB60ms(80)
	probeObserve(&probe, good, AudioCodecMLOW, 960, true)
	probeObserve(&probe, good, AudioCodecMLOW, 960, true)
	c, ok := probeObserve(&probe, nil, AudioCodecMLOW, 960, true)
	expectNone(t, c, ok)
	c, ok = probeObserve(&probe, good, AudioCodecMLOW, 960, true)
	expectNone(t, c, ok)
	c, ok = probeObserve(&probe, good, AudioCodecMLOW, 960, true)
	expectNone(t, c, ok)
	c, ok = probeObserve(&probe, good, AudioCodecMLOW, 960, true)
	expectOpus(t, c, ok)
}

func TestWithoutATimestampStepTheProbeAbstains(t *testing.T) {
	var probe InboundCodecProbe
	packet := silkWB60ms(80)
	for range 10 {
		c, ok := probeObserve(&probe, packet, AudioCodecMLOW, 0, false)
		expectNone(t, c, ok)
	}
}

func TestACallAlreadyOnOpusIsLeftAlone(t *testing.T) {
	var probe InboundCodecProbe
	packet := silkWB60ms(80)
	for range 10 {
		c, ok := probeObserve(&probe, packet, AudioCodecOpus, 960, true)
		expectNone(t, c, ok)
	}
}

func TestAStreamRestartClearsTheStreakButNotTheDecision(t *testing.T) {
	var probe InboundCodecProbe
	packet := silkWB60ms(80)
	probeObserve(&probe, packet, AudioCodecMLOW, 960, true)
	probeObserve(&probe, packet, AudioCodecMLOW, 960, true)
	probe.StreamRestarted()
	c, ok := probeObserve(&probe, packet, AudioCodecMLOW, 960, true)
	expectNone(t, c, ok)
	probeObserve(&probe, packet, AudioCodecMLOW, 960, true)
	c, ok = probeObserve(&probe, packet, AudioCodecMLOW, 960, true)
	expectOpus(t, c, ok)
	probe.StreamRestarted()
	c, ok = probeObserve(&probe, packet, AudioCodecMLOW, 960, true)
	expectNone(t, c, ok)
}

func tocPacket(toc byte, n int) []byte {
	out := []byte{toc}
	for i := range n {
		out = append(out, byte(i%251))
	}
	return out
}

func TestAGenuineMLOWStreamAtACollidingDurationIsNeverPromoted(t *testing.T) {
	for _, c := range []struct {
		toc  byte
		span uint32
	}{{0x00, 160}, {0x08, 320}, {0x40, 160}, {0x48, 320}} {
		var probe InboundCodecProbe
		for n := 1; n < 120; n++ {
			codec, ok := probeObserve(&probe, tocPacket(c.toc, n), AudioCodecMLOW, c.span, true)
			if ok {
				t.Fatalf("TOC %#02x at a %d-sample cadence is MLow, not Opus (%v)", c.toc, c.span, codec)
			}
		}
	}
}

func TestACadenceOtherThanTheNegotiatedStepPromotesNothing(t *testing.T) {
	var probe InboundCodecProbe
	packet := []byte{0x48}
	for i := range byte(40) {
		packet = append(packet, i)
	}
	for range 10 {
		c, ok := probeObserve(&probe, packet, AudioCodecMLOW, 320, true)
		expectNone(t, c, ok)
	}
}

func TestNoCurrentlyDecodableMLOWPacketCanPromoteASixtyMillisecondStream(t *testing.T) {
	for _, toc := range []byte{0x10, 0x11, 0x12, 0x13, 0x50, 0x51, 0x52, 0x53} {
		var probe InboundCodecProbe
		for n := 1; n < 200; n++ {
			if _, ok := probeObserve(&probe, tocPacket(toc, n), AudioCodecMLOW, 960, true); ok {
				t.Fatalf("TOC %#02x with a %d-byte body must never promote", toc, n)
			}
		}
	}
}
