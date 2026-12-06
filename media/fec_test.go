package media

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"reflect"
	"slices"
	"sort"
	"testing"
)

func fecVideoPacket(sequence uint16, timestamp uint32, marker bool, payload int) []byte {
	var m byte
	if marker {
		m = 0x80
	}
	packet := []byte{0x90, m | 97}
	packet = binary.BigEndian.AppendUint16(packet, sequence)
	packet = binary.BigEndian.AppendUint32(packet, timestamp)
	packet = binary.BigEndian.AppendUint32(packet, 0x2da0_4dd6)
	packet = append(packet, 0xde, 0xbe, 0, 3)
	packet = append(packet, 0x30, 0x03, 0x51, 0x2e, 0x2a, 0x61, 0, 0x2b, 0x91, 0x0f, 0xf5, 0)
	for i := range payload {
		packet = append(packet, byte(i)*31+byte(sequence))
	}
	return packet
}

type fecSpec struct {
	sequence  uint16
	timestamp uint32
	marker    bool
	payload   int
}

func buildPackets(specs []fecSpec) [][]byte {
	out := make([][]byte, len(specs))
	for i, s := range specs {
		out[i] = fecVideoPacket(s.sequence, s.timestamp, s.marker, s.payload)
	}
	return out
}

func mustParseFEC(t *testing.T, payload []byte) FECHeader {
	t.Helper()
	h, _, ok := ParseFECHeader(payload)
	if !ok {
		t.Fatalf("parse %x", payload[:min(len(payload), 32)])
	}
	return h
}

func seqRange(from, to uint16, step int) []uint16 {
	var out []uint16
	for s := int(from); s <= int(to); s += step {
		out = append(out, uint16(s))
	}
	return out
}

func TestRepairHeaderMatchesAnIPhonesPackets(t *testing.T) {
	first := buildPackets([]fecSpec{
		{1, 469_350, false, 861},
		{2, 469_350, true, 860},
		{3, 474_570, false, 543},
		{4, 474_570, true, 543},
		{5, 480_510, true, 979},
		{6, 486_900, false, 515},
		{7, 486_900, true, 514},
	})
	payload, ok := EncodeFECPayload(first)
	if !ok {
		t.Fatal("a group")
	}
	if hex.EncodeToString(payload[:4]) != "106103e3" || len(payload) != 1015 {
		t.Fatalf("%x %d", payload[:4], len(payload))
	}
	if !bytes.Equal(payload[8:12], []byte{1, 0, 0, 0}) ||
		binary.BigEndian.Uint32(payload[12:]) != 0x2da0_4dd6 ||
		binary.BigEndian.Uint16(payload[16:]) != 1 ||
		!bytes.Equal(payload[18:20], []byte{0xff, 0x00}) {
		t.Fatalf("%x", payload[:20])
	}
	second := buildPackets([]fecSpec{
		{8, 493_560, true, 939 + 12},
		{9, 499_320, false, 500},
		{10, 499_320, true, 499},
		{11, 505_530, true, 862},
		{12, 511_650, true, 958},
		{13, 517_230, true, 939},
		{14, 523_350, false, 568},
		{15, 523_350, true, 567},
	})
	payload, ok = EncodeFECPayload(second)
	if !ok || hex.EncodeToString(payload[:4]) != "000000d4" || len(payload) != 994 {
		t.Fatalf("%x %d", payload[:4], len(payload))
	}
}

func TestAnIPhoneMaskNamesItsBaseAsBitZero(t *testing.T) {
	header, _ := hex.DecodeString("00e100000007fc56")
	header = append(header, 1, 0, 0, 0)
	header = binary.BigEndian.AppendUint32(header, 0x0102_0304)
	header = binary.BigEndian.AppendUint16(header, 9)
	header = append(header, 0xff, 0x00)
	parsed, n, ok := ParseFECHeader(header)
	if !ok || n != 20 || parsed.SequenceBase != 9 || parsed.Timestamp != 523_350 {
		t.Fatal(parsed)
	}
	if !reflect.DeepEqual(parsed.Protected(), seqRange(9, 15, 1)) {
		t.Fatal(parsed.Protected())
	}
	out, ok := parsed.AppendTo(nil)
	if !ok || !bytes.Equal(out, header) {
		t.Fatalf("%x", out)
	}
}

func TestHeadersRoundTripThroughEveryMaskLength(t *testing.T) {
	mixed := FECMaskLowBits(0).With(1).With(2).With(5).With(7).With(40).With(100)
	cases := []struct {
		mask FECMask
		n    int
	}{
		{FECMaskBit(0), 20},
		{FECMaskLowBits(15), 20},
		{FECMaskBit(15), 24},
		{FECMaskLowBits(46), 24},
		{FECMaskBit(46), 32},
		{FECMaskLowBits(109), 32},
		{mixed, 32},
	}
	for _, c := range cases {
		header := FECHeader{Padding: true, CSRCCount: 3, Marker: true, PayloadType: 97, Length: 0x1234, Timestamp: 0xdead_beef, ProtectedSSRC: 0x0102_0304, SequenceBase: 65_530, Mask: c.mask}
		out, ok := header.AppendTo(nil)
		if !ok || len(out) != c.n {
			t.Fatalf("%+v len %d", c.mask, len(out))
		}
		if n, ok := header.ByteLen(); !ok || n != c.n {
			t.Fatal(n)
		}
		parsed, n, ok := ParseFECHeader(out)
		if !ok || n != c.n || parsed != header {
			t.Fatalf("%+v != %+v", parsed, header)
		}
	}
	tooWide := FECHeader{Mask: FECMaskBit(109)}
	if _, ok := tooWide.AppendTo(nil); ok {
		t.Fatal("too wide")
	}
}

func TestAFullGroupHasAnAllOnesMaskAndWrapsItsSequenceNumbers(t *testing.T) {
	var packets [][]byte
	for i := range 15 {
		packets = append(packets, fecVideoPacket(65_530+uint16(i), 9_000, i == 14, 100+i))
	}
	payload, ok := EncodeFECPayload(packets)
	if !ok || !bytes.Equal(payload[18:20], []byte{0xff, 0xff}) {
		t.Fatal("mask")
	}
	protected := mustParseFEC(t, payload).Protected()
	if len(protected) != 15 || protected[0] != 65_530 || protected[14] != 8 {
		t.Fatal(protected)
	}
}

func TestAGapOrAnotherStreamIsNotAGroup(t *testing.T) {
	a := fecVideoPacket(1, 0, false, 10)
	b := fecVideoPacket(3, 0, true, 10)
	if _, ok := EncodeFECPayload([][]byte{a, b}); ok {
		t.Fatal("gap")
	}
	other := fecVideoPacket(2, 0, true, 10)
	other[8] ^= 1
	if _, ok := EncodeFECPayload([][]byte{a, other}); ok {
		t.Fatal("other stream")
	}
	if _, ok := EncodeFECPayload(nil); ok {
		t.Fatal("empty")
	}
}

func TestAnyOneLostPacketIsRebuiltByteForByte(t *testing.T) {
	var packets [][]byte
	for i := range 9 {
		packets = append(packets, fecVideoPacket(700+uint16(i), 3_000*uint32(i/3), i%3 == 2, 40+97*i))
	}
	packets[4][0] |= 0x20
	packets[6][0] = packets[6][0]&0xf0 | 0x01
	payload, ok := EncodeFECPayload(packets)
	if !ok {
		t.Fatal("encode")
	}
	for lost, packet := range packets {
		var received [][]byte
		for i, p := range packets {
			if i != lost {
				received = append(received, p)
			}
		}
		got, ok := RecoverPacket(payload, received)
		if !ok || !bytes.Equal(got, packet) {
			t.Fatalf("packet %d", lost)
		}
	}
	if _, ok := RecoverPacket(payload, packets[2:]); ok {
		t.Fatal("two short")
	}
	if _, ok := RecoverPacket(payload, packets); ok {
		t.Fatal("nothing is missing")
	}
}

func consecutiveFECConfig() VideoFECConfig {
	c := DefaultVideoFECConfig()
	c.CleanInterleave = 1
	c.LossyInterleave = 1
	return c
}

func runFEC(t *testing.T, sender *VideoFECSender, frames []int, first uint16) ([][]uint16, uint16) {
	t.Helper()
	sequence := first
	var groups [][]uint16
	for frame, packets := range frames {
		sender.BeginAccessUnit(packets)
		for i := range packets {
			packet := fecVideoPacket(sequence, uint32(frame), i+1 == packets, 200)
			sequence++
			repairs := sender.Push(packet)
			var span []uint16
			for _, payload := range repairs {
				protected := mustParseFEC(t, payload).Protected()
				span = append(span, protected...)
				groups = append(groups, protected)
			}
			if len(repairs) > 0 {
				seq := sequence
				sort.SliceStable(span, func(a, b int) bool { return span[a]-seq < span[b]-seq })
				if span[len(span)-1] != sequence-1 {
					t.Fatal("repair packets follow the last packet of their span")
				}
				for j := 1; j < len(span); j++ {
					if span[j] != span[j-1]+1 {
						t.Fatal("a span is consecutive and each packet is in one group")
					}
				}
			}
		}
	}
	return groups, sequence
}

func groupLens(groups [][]uint16) []int {
	out := []int{}
	for _, g := range groups {
		out = append(out, len(g))
	}
	return out
}

func TestSmallFramesShareAGroupThatEndsWithAFrame(t *testing.T) {
	sender := NewVideoFECSender(consecutiveFECConfig())
	if sender.GroupSize() != 8 {
		t.Fatal(sender.GroupSize())
	}
	groups, _ := runFEC(t, sender, []int{2, 3, 2, 2, 3, 3, 1}, 1)
	if !reflect.DeepEqual(groups, [][]uint16{seqRange(1, 9, 1)}) {
		t.Fatal(groups)
	}
}

func TestALargeFrameIsCutIntoEvenGroupsOfAtMostFifteen(t *testing.T) {
	sender := NewVideoFECSender(consecutiveFECConfig())
	groups, _ := runFEC(t, sender, []int{30}, 1)
	if !reflect.DeepEqual(groupLens(groups), []int{10, 10, 10}) {
		t.Fatal(groupLens(groups))
	}
	groups, _ = runFEC(t, sender, []int{15}, 100)
	if !reflect.DeepEqual(groupLens(groups), []int{15}) {
		t.Fatal(groupLens(groups))
	}
	groups, _ = runFEC(t, sender, []int{5, 20}, 200)
	if !reflect.DeepEqual(groupLens(groups), []int{9, 8, 8}) {
		t.Fatal(groupLens(groups))
	}
	for _, g := range groups {
		if len(g) > FECMaxGroup {
			t.Fatal(len(g))
		}
	}
}

func TestChangingTheThresholdReclassifiesTheLatestReport(t *testing.T) {
	sender := NewVideoFECSender(consecutiveFECConfig())
	sender.ObserveLoss(13)
	if sender.GroupSize() != 4 {
		t.Fatal(sender.GroupSize())
	}
	c := consecutiveFECConfig()
	c.LossThreshold = 20
	sender.SetConfig(c)
	if sender.GroupSize() != 8 {
		t.Fatal(sender.GroupSize())
	}
	sender.SetConfig(consecutiveFECConfig())
	if sender.GroupSize() != 4 {
		t.Fatal(sender.GroupSize())
	}
}

func TestASmallerTargetRetiresALargerCarriedGroup(t *testing.T) {
	sender := NewVideoFECSender(consecutiveFECConfig())
	groups, next := runFEC(t, sender, []int{7}, 1)
	if len(groups) != 0 {
		t.Fatal(groups)
	}
	sender.ObserveLoss(13)
	groups, _ = runFEC(t, sender, []int{4}, next)
	if !reflect.DeepEqual(groups, [][]uint16{seqRange(next, next+3, 1)}) {
		t.Fatal(groups)
	}
}

func TestAMidFrameDiscontinuityDoesNotPoisonTheNextPlan(t *testing.T) {
	sender := NewVideoFECSender(consecutiveFECConfig())
	sender.BeginAccessUnit(40)
	for sequence := uint16(1); sequence <= 40; sequence++ {
		if sequence == 2 {
			continue
		}
		sender.Push(fecVideoPacket(sequence, 0, sequence == 40, 100))
	}
	groups, _ := runFEC(t, sender, []int{8}, 41)
	if len(groups) == 0 || sender.spanCount >= sender.SpanSize() {
		t.Fatal(groups, sender.spanCount)
	}
}

func TestReportedLossDoublesTheRatioAndTheRatioIsCappedAtHalf(t *testing.T) {
	sender := NewVideoFECSender(consecutiveFECConfig())
	sender.ObserveLoss(5)
	if sender.GroupSize() != 8 {
		t.Fatal("2% is still a clean path")
	}
	sender.ObserveLoss(13)
	if sender.GroupSize() != 4 {
		t.Fatal(sender.GroupSize())
	}
	groups, _ := runFEC(t, sender, []int{40}, 1)
	if len(groups) != 10 {
		t.Fatal(len(groups))
	}
	sender.ObserveLoss(0)
	if sender.GroupSize() != 8 {
		t.Fatal(sender.GroupSize())
	}
	c := DefaultVideoFECConfig()
	c.CleanGroup = 0
	c.LossyGroup = 200
	c.CleanInterleave = 1
	c.LossyInterleave = 1
	eager := NewVideoFECSender(c)
	if eager.GroupSize() != 2 {
		t.Fatal("never more repair than half the video")
	}
	frames := make([]int, 10)
	for i := range frames {
		frames[i] = 1
	}
	groups, _ = runFEC(t, eager, frames, 1)
	if len(groups) != 5 {
		t.Fatal(len(groups))
	}
	eager.ObserveLoss(255)
	if eager.GroupSize() != 8 {
		t.Fatal(eager.GroupSize())
	}
}

func TestRatioOverASteadyStream(t *testing.T) {
	sender := NewVideoFECSender(consecutiveFECConfig())
	frames := make([]int, 200)
	for i := range frames {
		frames[i] = 3
	}
	video := 600
	groups, _ := runFEC(t, sender, frames, 1)
	if len(groups) != video/9 {
		t.Fatal(len(groups))
	}
	for _, g := range groups {
		if len(g) != 9 {
			t.Fatal(len(g))
		}
	}
	sender = NewVideoFECSender(DefaultVideoFECConfig())
	groups, next := runFEC(t, sender, frames, 1)
	if len(groups) != 2*(video/16) {
		t.Fatal(len(groups))
	}
	for _, g := range groups {
		if len(g) != 8 {
			t.Fatal(len(g))
		}
	}
	sender.ObserveLoss(13)
	groups, _ = runFEC(t, sender, frames, next)
	if len(groups) != video/4 {
		t.Fatal(len(groups))
	}
	for _, g := range groups {
		if len(g) != 4 {
			t.Fatal(len(g))
		}
	}
}

func TestADisabledSenderSendsNothingAndAGapRestartsTheGroup(t *testing.T) {
	sender := NewVideoFECSender(DisabledVideoFECConfig())
	if groups, _ := runFEC(t, sender, []int{30}, 1); len(groups) != 0 {
		t.Fatal(groups)
	}
	sender = NewVideoFECSender(consecutiveFECConfig())
	groups, next := runFEC(t, sender, []int{5}, 1)
	if len(groups) != 0 {
		t.Fatal(groups)
	}
	groups, _ = runFEC(t, sender, []int{4, 4}, next+1)
	if !reflect.DeepEqual(groups, [][]uint16{seqRange(next+1, next+8, 1)}) {
		t.Fatal(groups)
	}
}

type goldenStep struct {
	size    int
	loss    uint8
	hasLoss bool
	gap     uint16
}

func goldenScript() []goldenStep {
	sizes := []int{2, 3, 2, 2, 3, 3, 1, 30, 15, 5, 20, 7, 4, 1, 1, 1, 40, 9, 8, 16, 17, 3}
	var script []goldenStep
	for round := range 6 {
		for i, size := range sizes {
			step := goldenStep{size: size}
			switch {
			case (round == 1 && i == 0) || (round == 3 && i == 5):
				step.loss, step.hasLoss = 13, true
			case (round == 2 && i == 0) || (round == 4 && i == 11):
				step.loss, step.hasLoss = 0, true
			}
			if round == 2 && i == 9 {
				step.gap = 1
			}
			script = append(script, step)
		}
	}
	return script
}

type wireItem struct {
	repair bool
	bytes  []byte
}

func goldenStream(sender *VideoFECSender) []wireItem {
	var stream []wireItem
	sequence := uint16(65_000)
	for frame, step := range goldenScript() {
		if step.hasLoss {
			sender.ObserveLoss(step.loss)
		}
		sequence += step.gap
		sender.BeginAccessUnit(step.size)
		for i := range step.size {
			payload := 50 + (int(sequence)*7)%900
			packet := fecVideoPacket(sequence, 90*uint32(frame), i+1 == step.size, payload)
			sequence++
			repairs := sender.Push(packet)
			stream = append(stream, wireItem{false, packet})
			for _, r := range repairs {
				stream = append(stream, wireItem{true, r})
			}
		}
	}
	return stream
}

func TestADepthOfOneSendsWhatConsecutiveGroupsSentByteForByte(t *testing.T) {
	sender := NewVideoFECSender(consecutiveFECConfig())
	hash := uint64(0xcbf2_9ce4_8422_2325)
	count := 0
	for _, item := range goldenStream(sender) {
		if item.repair {
			count++
			for _, b := range item.bytes {
				hash ^= uint64(b)
				hash *= 0x0100_0000_01b3
			}
		}
	}
	if count != 181 || hash != 0x29fb_6b1f_fdbe_ac98 {
		t.Fatalf("count %d hash %#x", count, hash)
	}
}

func everyMask(step, count int) FECMask {
	var m FECMask
	for i := range count {
		m = m.With(i * step)
	}
	return m
}

func TestInterleavedMasksNamePacketsDepthApartAndRoundTrip(t *testing.T) {
	header := func(mask FECMask) FECHeader {
		return FECHeader{Extension: true, Marker: true, PayloadType: 97, Length: 0x0abc, Timestamp: 90_000, ProtectedSSRC: 0x2da0_4dd6, SequenceBase: 65_534, Mask: mask}
	}
	pairs := header(everyMask(2, 8))
	out, ok := pairs.AppendTo(nil)
	if !ok || !bytes.Equal(out[18:], []byte{0xd5, 0x55}) {
		t.Fatalf("%x", out)
	}
	if !reflect.DeepEqual(pairs.Protected(), []uint16{65_534, 0, 2, 4, 6, 8, 10, 12}) {
		t.Fatal(pairs.Protected())
	}
	for _, c := range []struct {
		mask FECMask
		n    int
	}{
		{everyMask(2, 8), 20},
		{everyMask(3, 5), 20},
		{everyMask(3, 6), 24},
		{everyMask(4, 12), 24},
		{everyMask(5, 10), 24},
		{everyMask(5, 11), 32},
		{everyMask(9, 13), 32},
	} {
		h := header(c.mask)
		out, ok := h.AppendTo(nil)
		if !ok || len(out) != c.n {
			t.Fatalf("%+v %d", c.mask, len(out))
		}
		parsed, n, ok := ParseFECHeader(out)
		if !ok || n != c.n || parsed != h {
			t.Fatal(parsed)
		}
	}
}

func TestDefaultSpansInterleaveTwoGroupsCleanAndThreeLossy(t *testing.T) {
	sender := NewVideoFECSender(DefaultVideoFECConfig())
	if sender.Depth() != 2 || sender.GroupSize() != 8 || sender.SpanSize() != 16 {
		t.Fatal(sender.Depth(), sender.GroupSize(), sender.SpanSize())
	}
	groups, next := runFEC(t, sender, []int{4, 6, 6}, 1)
	if !reflect.DeepEqual(groups, [][]uint16{seqRange(1, 16, 2), seqRange(2, 16, 2)}) {
		t.Fatal(groups)
	}
	sender.ObserveLoss(13)
	if sender.Depth() != 3 || sender.GroupSize() != 4 || sender.SpanSize() != 12 {
		t.Fatal(sender.Depth(), sender.GroupSize(), sender.SpanSize())
	}
	groups, _ = runFEC(t, sender, []int{12}, next)
	var want [][]uint16
	for g := range uint16(3) {
		want = append(want, seqRange(next+g, next+11, 3))
	}
	if !reflect.DeepEqual(groups, want) {
		t.Fatal(groups)
	}
}

func TestSpansStayWithinTwoByteMasks(t *testing.T) {
	var spans []int
	for d := 1; d <= 8; d++ {
		spans = append(spans, fecMaxSpan(d))
	}
	if !reflect.DeepEqual(spans, []int{15, 16, 15, 16, 15, 18, 21, 16}) {
		t.Fatal(spans)
	}
	for depth := uint8(1); depth <= 8; depth++ {
		for group := uint8(2); group <= 8; group++ {
			c := DefaultVideoFECConfig()
			c.CleanGroup = group
			c.CleanInterleave = depth
			sender := NewVideoFECSender(c)
			sequence := uint16(1)
			for _, packets := range []int{1, 30, 15, 2, 17, 61, 3, 3, 3, 3, 3, 3, 9} {
				sender.BeginAccessUnit(packets)
				for i := range packets {
					packet := fecVideoPacket(sequence, 0, i+1 == packets, 300)
					sequence++
					for _, repair := range sender.Push(packet) {
						header, n, ok := ParseFECHeader(repair)
						if !ok || n != FECHeaderLen {
							t.Fatalf("depth %d group %d len %d", depth, group, n)
						}
						members := header.Protected()
						for j := 1; j < len(members); j++ {
							if members[j]-members[j-1] != uint16(depth) {
								t.Fatalf("depth %d group %d: %v", depth, group, members)
							}
						}
					}
				}
			}
		}
	}
}

func TestLargeFramesAreCutIntoWholeSpansAndTheRestCarriesOver(t *testing.T) {
	sender := NewVideoFECSender(DefaultVideoFECConfig())
	groups, next := runFEC(t, sender, []int{30}, 1)
	if !reflect.DeepEqual(groupLens(groups), []int{8, 8}) || sender.spanCount != 14 {
		t.Fatal(groupLens(groups), sender.spanCount)
	}
	groups, next = runFEC(t, sender, []int{3}, next)
	if !reflect.DeepEqual(groups, [][]uint16{seqRange(17, 31, 2), seqRange(18, 32, 2)}) || sender.spanCount != 1 {
		t.Fatal(groups, sender.spanCount)
	}
	sender.ObserveLoss(13)
	groups, _ = runFEC(t, sender, []int{25}, next)
	if !reflect.DeepEqual(groupLens(groups), []int{4, 4, 5, 4, 4, 4}) || sender.spanCount != 0 {
		t.Fatal(groupLens(groups), sender.spanCount)
	}
}

func TestANewDepthRetiresTheCarriedSpan(t *testing.T) {
	sender := NewVideoFECSender(DefaultVideoFECConfig())
	groups, next := runFEC(t, sender, []int{5}, 1)
	if len(groups) != 0 {
		t.Fatal(groups)
	}
	sender.ObserveLoss(13)
	groups, _ = runFEC(t, sender, []int{12}, next)
	var want [][]uint16
	for g := range uint16(3) {
		want = append(want, seqRange(next+g, next+11, 3))
	}
	if !reflect.DeepEqual(groups, want) {
		t.Fatal(groups)
	}
}

func TestPartialSpansSurviveBurstsAcrossMediaAndRepairs(t *testing.T) {
	for depth := uint8(2); depth <= 8; depth++ {
		for group := uint8(2); group <= 8; group++ {
			c := DefaultVideoFECConfig()
			c.CleanGroup = group
			c.CleanInterleave = depth
			sender := NewVideoFECSender(c)
			span := sender.SpanSize()
			for count := span; count <= min(fecMaxSpan(int(depth)), 2*span-1); count++ {
				sender.Reset()
				sender.BeginAccessUnit(count)
				var video [][]byte
				for i := range count {
					video = append(video, fecVideoPacket(65_530+uint16(i), 90_000, i+1 == count, 30+i))
				}
				var wire []wireItem
				for _, packet := range video {
					wire = append(wire, wireItem{false, packet})
					for _, p := range sender.Push(packet) {
						wire = append(wire, wireItem{true, p})
					}
				}
				if len(wire) != count+int(depth) {
					t.Fatalf("wire %d", len(wire))
				}
				for length := 1; length <= int(depth); length++ {
					for start := 0; start <= len(wire)-length; start++ {
						var received []wireItem
						for i, item := range wire {
							if i < start || i >= start+length {
								received = append(received, item)
							}
						}
						for _, lost := range wire[start : start+length] {
							if lost.repair {
								continue
							}
							sequence := binary.BigEndian.Uint16(lost.bytes[2:])
							var repair []byte
							for _, item := range received {
								if item.repair && slices.Contains(mustParseFEC(t, item.bytes).Protected(), sequence) {
									repair = item.bytes
									break
								}
							}
							if repair == nil {
								t.Fatalf("lost repair with media: depth %d, count %d, burst %d..%d", depth, count, start, start+length)
							}
							header := mustParseFEC(t, repair)
							protected := header.Protected()
							var members [][]byte
							for _, item := range received {
								if !item.repair && slices.Contains(protected, binary.BigEndian.Uint16(item.bytes[2:])) {
									members = append(members, item.bytes)
								}
							}
							got, ok := RecoverPacket(repair, members)
							if !ok || !bytes.Equal(got, lost.bytes) {
								t.Fatalf("depth %d count %d sequence %d", depth, count, sequence)
							}
						}
					}
				}
			}
		}
	}
}

func TestAnyBurstOfDepthLossesIsRebuiltByteForByte(t *testing.T) {
	c := DefaultVideoFECConfig()
	c.CleanGroup = 4
	c.CleanInterleave = 4
	for _, config := range []VideoFECConfig{DefaultVideoFECConfig(), c} {
		sender := NewVideoFECSender(config)
		stream := goldenStream(sender)
		var video [][]byte
		type repairEntry struct {
			header  FECHeader
			payload []byte
		}
		var repairs []repairEntry
		for _, item := range stream {
			if item.repair {
				repairs = append(repairs, repairEntry{mustParseFEC(t, item.bytes), item.bytes})
			} else {
				video = append(video, item.bytes)
			}
		}
		sequenceOf := func(packet []byte) uint16 { return binary.BigEndian.Uint16(packet[2:]) }
		ownerOf := map[uint16]int{}
		for owner, r := range repairs {
			for _, s := range r.header.Protected() {
				ownerOf[s] = owner
			}
		}
		protectedBy := func(packet []byte) (int, bool) {
			o, ok := ownerOf[sequenceOf(packet)]
			return o, ok
		}
		const maxInt = int(^uint(0) >> 1)
		stride := func(owner int) int {
			members := repairs[owner].header.Protected()
			if len(members) < 2 {
				return maxInt
			}
			return int(members[1] - members[0])
		}
		depthSet := map[int]bool{}
		for i := range repairs {
			if d := stride(i); d != maxInt {
				depthSet[d] = true
			}
		}
		var depths []int
		for d := range depthSet {
			depths = append(depths, d)
		}
		slices.Sort(depths)
		if !(len(depths) >= 2 || config.CleanInterleave == config.LossyInterleave) {
			t.Fatal(depths)
		}
		rebuilt := 0
		for burstLen := 1; burstLen <= depths[len(depths)-1]; burstLen++ {
			for start := 0; start <= len(video)-burstLen; start++ {
				burst := video[start : start+burstLen]
				owners := make([]int, 0, burstLen)
				covered := true
				for _, packet := range burst {
					o, ok := protectedBy(packet)
					if !ok {
						covered = false
						break
					}
					owners = append(owners, o)
				}
				if !covered {
					continue
				}
				skip := false
				for _, o := range owners {
					if stride(o) < burstLen {
						skip = true
					}
				}
				if skip {
					continue
				}
				distinct := slices.Clone(owners)
				slices.Sort(distinct)
				distinct = slices.Compact(distinct)
				if len(distinct) != len(owners) {
					t.Fatal("one loss per group")
				}
				for bi, lost := range burst {
					owner := owners[bi]
					var received [][]byte
					for i, packet := range video {
						if i >= start && i < start+burstLen {
							continue
						}
						if o, ok := protectedBy(packet); ok && o == owner {
							received = append(received, packet)
						}
					}
					got, ok := RecoverPacket(repairs[owner].payload, received)
					if !ok || !bytes.Equal(got, lost) {
						t.Fatalf("sequence %d", sequenceOf(lost))
					}
					rebuilt++
				}
			}
		}
		if rebuilt <= len(video) {
			t.Fatalf("%d of %d", rebuilt, len(video))
		}
	}
}
