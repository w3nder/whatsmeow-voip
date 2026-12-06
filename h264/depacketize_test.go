package h264

import (
	"fmt"
	"testing"
)

func TestStapAUnpacksBothNals(t *testing.T) {
	a, b := nal(7, 5), nal(8, 3)
	stap := []byte{0x60 | NalTypeStapA}
	for _, n := range [][]byte{a, b} {
		stap = append(stap, byte(len(n)>>8), byte(len(n)))
		stap = append(stap, n...)
	}
	expect(t, some(0, depacketizeAll([][]byte{stap})), some(0, auFromNals(a, b)))
}

func TestLostMiddleFragmentDropsTheTruncatedNal(t *testing.T) {
	var p PacketizedAu
	PacketizeAu(auFromNals(nal(5, 3000)), &p)
	if p.Len() < 3 {
		t.Fatal("len")
	}
	var d Depacketizer
	var seq uint16
	for i, b := range p.All() {
		if i == 1 {
			seq++
			continue
		}
		marker := i == p.Len()-1
		out := push(&d, seq, 7000, b, marker)
		if marker {
			expect(t, out, none, "a NAL with a lost interior fragment must be dropped")
		}
		seq++
	}
	au2 := auFromNals(nal(1, 50))
	var p2 PacketizedAu
	PacketizeAu(au2, &p2)
	expect(t, some(0, depacketizeAll(p2.Payloads())), some(0, au2))
}

func TestReorderedFuFragmentDropsThePartial(t *testing.T) {
	var p PacketizedAu
	PacketizeAu(auFromNals(nal(5, 2500)), &p)
	var d Depacketizer
	expect(t, push(&d, 0, 7000, p.At(0), false), none)
	expect(t, push(&d, 5, 7000, p.At(1), false), none)
}

func TestTimestampChangeClearsIncompleteFuBeforeMiddleFragment(t *testing.T) {
	var p PacketizedAu
	PacketizeAu(auFromNals(nal(5, 2500)), &p)
	if p.Len() < 3 {
		t.Fatal("len")
	}
	var d Depacketizer
	expect(t, push(&d, 0, 1000, p.At(0), false), none)
	expect(t, push(&d, 1, 2000, p.At(1), false), none)
	expect(t, push(&d, 2, 2000, p.At(2), true), none)
	next := nal(1, 40)
	expect(t, push(&d, 3, 3000, next, true), some(3000, auFromNals(next)))
}

func TestLostEndFragmentDiscardsPartialAndKeepsNextNal(t *testing.T) {
	var p PacketizedAu
	PacketizeAu(auFromNals(nal(5, 2000)), &p)
	var d Depacketizer
	for i := 0; i < p.Len()-1; i++ {
		expect(t, push(&d, uint16(i), 7000, p.At(i), false), none)
	}
	tail := nal(1, 40)
	expect(t, push(&d, 100, 13000, tail, true), some(13000, auFromNals(tail)))
}

func TestDepacketizerSurvivesGarbage(t *testing.T) {
	bufs := [][]byte{
		{},
		{0x7c},
		{0x7c, 0x00},
		{0x7c, 0xc0},
		{0x78, 0x00, 0xff, 0xaa},
		{0x78},
		{0x1f, 0x1f, 0x1f},
		make([]byte, 8),
		repeat(0xff, 900),
	}
	var d Depacketizer
	for i, b := range bufs {
		d.Push(uint16(i), uint32(i), b, false)
		d.Push(uint16(i), uint32(i), b, true)
	}
	au := auFromNals(nal(1, 10))
	var p PacketizedAu
	PacketizeAu(au, &p)
	expect(t, some(0, depacketizeAll(p.Payloads())), some(0, au))
}

func TestLostMarkerDoesNotMergeFramesAcrossATimestampChange(t *testing.T) {
	var d Depacketizer
	a1 := nal(1, 40)
	expect(t, push(&d, 0, 1000, a1, false), none)
	b1 := nal(1, 50)
	expect(t, push(&d, 2, 2000, b1, false), some(1000, auFromNals(a1)))
	b2 := nal(5, 30)
	expect(t, push(&d, 3, 2000, b2, true), some(2000, auFromNals(b1, b2)))
}

func TestReorderedOlderTimestampPacketIsDiscardedNotFlushed(t *testing.T) {
	var d Depacketizer
	a1 := nal(1, 20)
	expect(t, push(&d, 0, 1000, a1, true), some(1000, auFromNals(a1)))
	b1 := nal(1, 30)
	expect(t, push(&d, 1, 2000, b1, false), none)
	expect(t, push(&d, 2, 1000, nal(1, 10), false), none)
	b2 := nal(5, 25)
	expect(t, push(&d, 3, 2000, b2, true), some(2000, auFromNals(b1, b2)))
}

func TestLatePacketAfterMarkerCannotSeedAStaleAu(t *testing.T) {
	var d Depacketizer
	completed := nal(5, 20)
	expect(t, push(&d, 10, 1000, completed, true), some(1000, auFromNals(completed)))
	expect(t, push(&d, 9, 1000, nal(1, 15), false), none)
	next := nal(1, 25)
	expect(t, push(&d, 11, 2000, next, true), some(2000, auFromNals(next)))
}

func TestAPacedOutPictureStaysOneAccessUnit(t *testing.T) {
	var d Depacketizer
	start := cat([]byte{0x7c, 0x85}, repeat(1, 50))
	middle := cat([]byte{0x7c, 0x05}, repeat(2, 50))
	end := cat([]byte{0x7c, 0x45}, repeat(3, 50))
	expect(t, pwo(&d, 1, 9000, off(0), start, false), none)
	expect(t, pwo(&d, 2, 9000, off(10), middle, false), none)
	n := cat([]byte{0x65}, repeat(1, 50), repeat(2, 50), repeat(3, 50))
	expect(t, pwo(&d, 3, 9000, off(20), end, true), some(9000, auFromNals(n)))
	s := d.TakeStats()
	if s.FuOrphanFragments != 0 || s.AccessUnitsSharedTimestamp != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestPacedMultislicePictureWaitsForMarker(t *testing.T) {
	au := auFromNals(
		[]byte{0x67, 1},
		[]byte{0x68, 1},
		cat([]byte{0x65, 0x80}, repeat(1, 2000)),
		[]byte{0x65, 0x40, 2},
		cat([]byte{0x65, 0x60}, repeat(3, 2000)),
	)
	var p PacketizedAu
	PacketizeAu(au, &p)
	var d Depacketizer
	for i, b := range p.All() {
		last := i+1 == p.Len()
		want := none
		if last {
			want = some(9000, au)
		}
		expect(t, pwo(&d, uint16(i), 9000, off(int16(max(i-1, 0))*10), b, last), want, fmt.Sprintf("packet %d", i))
	}
	if d.TakeStats().AccessUnitsSharedTimestamp != 0 {
		t.Fatal("shared")
	}
}

func TestPacedFuAcceptsDecreasingOffsets(t *testing.T) {
	var d Depacketizer
	expect(t, pwo(&d, 1, 9000, off(20), []byte{0x7c, 0x85, 0x80}, false), none)
	expect(t, pwo(&d, 2, 9000, off(0), []byte{0x7c, 0x05, 2}, false), none)
	expect(t, pwo(&d, 3, 9000, off(-20), []byte{0x7c, 0x45, 3}, true), some(9000, auFromNals([]byte{0x65, 0x80, 2, 3})))
	if d.TakeStats().PacketsStaleTimestamp != 0 {
		t.Fatal("stale")
	}
}

func TestPacedPictureKeepsRealBoundariesAfterALostMarker(t *testing.T) {
	for _, next := range [][]byte{{0x41, 0x80, 4}, {0x7c, 0x81, 0x80, 4}, {0x67, 4}} {
		var d Depacketizer
		expect(t, pwo(&d, 1, 9000, off(0), []byte{0x7c, 0x85, 0x80}, false), none)
		expect(t, pwo(&d, 2, 9000, off(20), []byte{0x7c, 0x45, 3}, false), none)
		expect(t, pwo(&d, 3, 9000, off(67), next, false), some(9000, auFromNals([]byte{0x65, 0x80, 3})))
		if ts, ok := d.LastPacketTimestamp(); !ok || ts != 9000+67*ms {
			t.Fatal("last packet timestamp")
		}
		s := d.TakeStats()
		if s.AccessUnitsWithoutMarker != 1 || s.AccessUnitsSharedTimestamp != 1 {
			t.Fatalf("%+v", s)
		}
	}
}

func TestPacedFuStillDropsTimestampBoundariesAndSequenceGaps(t *testing.T) {
	for _, c := range []struct {
		seq uint16
		ts  uint32
	}{{3, 10000}, {4, 9000}} {
		var d Depacketizer
		pwo(&d, 1, 9000, off(20), []byte{0x7c, 0x85, 0x80}, false)
		pwo(&d, 2, 9000, off(0), []byte{0x7c, 0x05, 2}, false)
		expect(t, pwo(&d, c.seq, c.ts, off(20), []byte{0x7c, 0x45, 3}, true), none)
		s := d.TakeStats()
		wantBoundary, wantGap := uint32(0), uint32(0)
		if c.ts != 9000 {
			wantBoundary = 1
		}
		if c.seq != 3 {
			wantGap = 1
		}
		if s.FuDroppedTimestampBoundary != wantBoundary || s.FuDroppedSequenceGap != wantGap || s.FuOrphanFragments != 1 {
			t.Fatalf("%+v", s)
		}
	}
}

func TestALaterSliceStaysInItsPictureAfterAMarkerAndAReset(t *testing.T) {
	for _, reset := range []bool{false, true} {
		var d Depacketizer
		pwo(&d, 1, 9000, off(0), []byte{0x7c, 0x85, 0x80}, false)
		if !pwo(&d, 2, 9000, off(20), []byte{0x7c, 0x45, 3}, true).ok {
			t.Fatal("first picture")
		}
		if reset {
			d.Reset()
		}
		first := int16(67)
		if reset {
			first = 0
		}
		expect(t, pwo(&d, 3, 9000, off(first), []byte{0x41, 0x80}, false), none)
		output := 9000 + uint32(first)*ms
		expect(t, pwo(&d, 4, 9000, off(first+20), []byte{0x41, 0x40}, true), some(output, auFromNals([]byte{0x41, 0x80}, []byte{0x41, 0x40})))
		if d.TakeStats().AccessUnitsWithoutMarker != 0 {
			t.Fatal("without marker")
		}
	}
}

func TestAPacedMultislicePictureOfSingleNalSlicesStaysOneAccessUnit(t *testing.T) {
	slices := [][]byte{slice(0, 1), slice(1, 2), slice(2, 3)}
	var d Depacketizer
	var got []result
	for i, s := range slices {
		if res := pwo(&d, uint16(i), 9000, off(12+10*int16(i)), s, i == 2); res.ok {
			got = append(got, res)
		}
	}
	if len(got) != 1 {
		t.Fatalf("got %d", len(got))
	}
	expect(t, got[0], some(9000, auFromNals(slices...)))
	s := d.TakeStats()
	if s.AccessUnitsSharedTimestamp != 0 || s.AccessUnitsWithoutMarker != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestLossOfMarkerAndFirstSliceDoesNotMergePictures(t *testing.T) {
	var d Depacketizer
	a, b := slice(1, 1), slice(2, 2)
	expect(t, pwo(&d, 10, 9000, off(12), a, false), none)
	expect(t, pwo(&d, 13, 9000, off(79), b, true), some(9000, auFromNals(a)))
	expect(t, pop(&d), some(9000+67*ms, auFromNals(b)))
}

func TestGapInPacedPictureRespectsOffsetBoundary(t *testing.T) {
	var d Depacketizer
	first, last := slice(0, 1), slice(2, 3)
	expect(t, pwo(&d, 0, 9000, off(12), first, false), none)
	expect(t, pwo(&d, 2, 9000, off(32), last, true), some(9000, auFromNals(first)))
	expect(t, pop(&d), some(9000+20*ms, auFromNals(last)))
}

func TestPredecessorPacketsDoNotJoinOpenSuccessor(t *testing.T) {
	for _, markerSeq := range []uint16{10, 0xffff} {
		var d Depacketizer
		a, b, later, end := slice(0, 1), slice(0, 2), slice(1, 3), slice(2, 4)
		if !pwo(&d, markerSeq, 9000, off(12), a, true).ok {
			t.Fatal("a")
		}
		expect(t, pwo(&d, markerSeq+2, 9000, off(12), b, false), none)
		expect(t, pwo(&d, markerSeq-1, 9000, off(12), slice(1, 9), false), none)
		expect(t, pwo(&d, markerSeq+1, 9000, off(12), later, false), none)
		expect(t, pwo(&d, markerSeq+3, 9000, off(12), end, true), some(9001, auFromNals(b, later, end)))
	}
}

func TestMalformedStapLaterSlicePrefixCannotStartPicture(t *testing.T) {
	for _, suffix := range [][]byte{{0xff}, {0, 0}, {0, 5, 1}} {
		var d Depacketizer
		if !pwo(&d, 10, 9000, off(12), slice(0, 1), true).ok {
			t.Fatal("first")
		}
		stap := cat(stapOf(slice(1, 2)), suffix)
		expect(t, pwo(&d, 11, 9000, off(12), stap, true), none, suffix)
		d = Depacketizer{}
		if !pwo(&d, 10, 9000, off(12), slice(0, 1), true).ok {
			t.Fatal("first")
		}
		nals := [][]byte{{0x67, 0x10}, slice(0, 3)}
		stap = cat(stapOf(nals...), suffix)
		expect(t, pwo(&d, 11, 9000, off(12), stap, true), some(9001, auFromNals(nals...)), suffix)
		if d.TakeStats().PayloadUnusable != 1 {
			t.Fatal("unusable")
		}
	}
}

func TestLaterSliceOnlyStapCannotStartSharedTimestampPicture(t *testing.T) {
	var d Depacketizer
	if !pwo(&d, 10, 9000, off(12), slice(0, 1), true).ok {
		t.Fatal("first")
	}
	expect(t, pwo(&d, 12, 9000, off(12), stapOf(slice(1, 2)), true), none)
	if !pwo(&d, 13, 9000, off(12), stapOf([]byte{0x67, 0x10}, slice(0, 3)), true).ok {
		t.Fatal("starts")
	}
}

func TestPostMarkerPacketWithOlderOffsetIsDiscarded(t *testing.T) {
	var d Depacketizer
	if !pwo(&d, 10, 9000, off(12), slice(0, 1), true).ok {
		t.Fatal("first")
	}
	expect(t, pwo(&d, 11, 9000, off(-50), slice(0, 2), true), none)
	if d.TakeStats().PacketsStaleTimestamp != 1 {
		t.Fatal("stale")
	}
}

func TestAPictureAfterTheMarkerOnItsTimestampIsKept(t *testing.T) {
	cases := []struct {
		a, b    optOffset
		advance uint32
	}{
		{off(12), off(15), 3 * ms},
		{off(12), off(12), 1},
		{off(12), off(5), 1},
		{noOff, noOff, 1},
	}
	for _, c := range cases {
		var d Depacketizer
		a := slice(0, 1)
		expect(t, pwo(&d, 10, 9000, c.a, a, true), some(9000, auFromNals(a)))
		b := [][]byte{slice(0, 2), slice(1, 3)}
		expect(t, pwo(&d, 11, 9000, c.b, b[0], false), none)
		expect(t, pwo(&d, 12, 9000, c.b, b[1], true), some(9000+c.advance, auFromNals(b...)), c)
		cc := slice(0, 4)
		expect(t, pwo(&d, 13, 9000, c.b, cc, true), some(9000+c.advance+1, auFromNals(cc)))
		s := d.TakeStats()
		if s.PacketsCompletedTimestamp != 0 || s.PacketsStaleTimestamp != 0 || s.AccessUnitsSharedTimestamp != 2 {
			t.Fatalf("%v %+v", c, s)
		}
	}
}

func TestAfterTheMarkerTheInsideOfAPictureAndStragglersAreStillDiscarded(t *testing.T) {
	var d Depacketizer
	if !pwo(&d, 10, 9000, off(12), slice(0, 1), true).ok {
		t.Fatal("first")
	}
	expect(t, pwo(&d, 11, 9000, off(12), slice(1, 2), true), none)
	expect(t, pwo(&d, 12, 9000, off(12), []byte{0x7c, 0x41, 3}, true), none)
	expect(t, pwo(&d, 9, 9000, off(12), slice(0, 3), false), none)
	s := d.TakeStats()
	if s.PacketsCompletedTimestamp != 3 || s.AccessUnitsSharedTimestamp != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestPictureOnASharedTimestampBecomesItsOwnAccessUnit(t *testing.T) {
	var d Depacketizer
	a1, a2 := nal(1, 30), nal(1, 20)
	expect(t, pwo(&d, 10, 9000, off(12), a1, false), none)
	expect(t, pwo(&d, 11, 9000, off(12), a2, true), some(9000, auFromNals(a1, a2)))
	b1, b2 := nal(1, 25), nal(1, 15)
	expect(t, pwo(&d, 12, 9000, off(79), b1, false), none)
	if ts, ok := d.LastPacketTimestamp(); !ok || ts != 9000+67*ms {
		t.Fatal("last packet timestamp")
	}
	expect(t, pwo(&d, 13, 9000, off(79), b2, true), some(9000+67*ms, auFromNals(b1, b2)))
	c := nal(1, 20)
	expect(t, pwo(&d, 14, 21000, off(12), c, true), some(21000, auFromNals(c)))
	s := d.TakeStats()
	if s.AccessUnitsCompleted != 3 || s.AccessUnitsSharedTimestamp != 1 || s.PacketsCompletedTimestamp != 0 || s.PacketsStaleTimestamp != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestSeveralPicturesOnOneTimestampArePlacedFromTheFirst(t *testing.T) {
	var d Depacketizer
	pictures := []struct {
		offset int16
		want   uint32
	}{{12, 9000}, {79, 9000 + 67*ms}, {145, 9000 + 133*ms}}
	for seq, p := range pictures {
		n := nal(1, 20)
		expect(t, pwo(&d, uint16(seq), 9000, off(p.offset), n, true), some(p.want, auFromNals(n)))
	}
	if d.TakeStats().AccessUnitsSharedTimestamp != 2 {
		t.Fatal("shared")
	}
}

func TestStragglerOfACompletedPictureIsStillDiscarded(t *testing.T) {
	var d Depacketizer
	a := nal(1, 20)
	expect(t, pwo(&d, 10, 9000, off(12), a, false), none)
	if !pwo(&d, 12, 9000, off(13), a, true).ok {
		t.Fatal("complete")
	}
	expect(t, pwo(&d, 11, 9000, off(12), a, false), none)
	expect(t, pwo(&d, 11, 9000, off(13), a, false), none)
	if _, ok := d.LastPacketTimestamp(); ok {
		t.Fatal("discarded packet has no timestamp")
	}
	expect(t, pwo(&d, 9, 9000, off(79), a, true), none)
	expect(t, pwo(&d, 13, 9000, off(-50), a, true), none)
	s := d.TakeStats()
	if s.PacketsCompletedTimestamp != 2 || s.PacketsStaleTimestamp != 2 || s.AccessUnitsSharedTimestamp != 0 {
		t.Fatalf("%+v", s)
	}
	b := nal(1, 25)
	expect(t, pwo(&d, 13, 9000, off(79), b, true), some(9000+67*ms, auFromNals(b)))
}

func TestAMillisecondStepInsideAPictureDoesNotSplitIt(t *testing.T) {
	p := fragmentsOf(t, 3000)
	var d Depacketizer
	last := p.Len() - 1
	got := none
	offsets := []int16{12, 12, 13, 12}
	for i, b := range p.All() {
		if res := pwo(&d, uint16(i), 9000, off(offsets[min(i, 3)]), b, i == last); res.ok {
			got = res
		}
	}
	expect(t, got, some(9000, auFromNals(nal(5, 3000))))
	s := d.TakeStats()
	if s.AccessUnitsCompleted != 1 || s.AccessUnitsSharedTimestamp != 0 || s.FuDroppedTimestampBoundary != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestLostMarkerBeforeASharedTimestampPictureFlushesTheFirst(t *testing.T) {
	var d Depacketizer
	a := nal(1, 30)
	expect(t, pwo(&d, 10, 9000, off(12), a, false), none)
	b := slice(0, 2)
	expect(t, pwo(&d, 12, 9000, off(79), b, true), some(9000, auFromNals(a)))
	expect(t, pop(&d), some(9000+67*ms, auFromNals(b)))
	expect(t, pwo(&d, 14, 9000, off(145), a, false), none)
	expect(t, pwo(&d, 13, 9000, off(200), a, false), none)
	s := d.TakeStats()
	if s.AccessUnitsWithoutMarker != 1 || s.AccessUnitsSharedTimestamp != 2 || s.PacketsStaleTimestamp != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestWithoutAnOffsetASharedTimestampIsTheCompletedPicture(t *testing.T) {
	for _, c := range [][2]optOffset{{noOff, noOff}, {off(12), noOff}, {noOff, off(79)}} {
		var d Depacketizer
		a := nal(1, 20)
		if !pwo(&d, 10, 9000, c[0], a, true).ok {
			t.Fatal("first")
		}
		expect(t, pwo(&d, 11, 9000, c[1], a, true), none)
		s := d.TakeStats()
		if s.PacketsCompletedTimestamp != 1 || s.AccessUnitsSharedTimestamp != 0 {
			t.Fatalf("%v %+v", c, s)
		}
	}
}

func TestSharedTimestampPicturesWrapTimestampSequenceAndOffsetSign(t *testing.T) {
	var d Depacketizer
	start := ^uint32(0) - 100
	if !pwo(&d, 0xffff, start, off(-30), nal(1, 20), true).ok {
		t.Fatal("first")
	}
	b := nal(1, 25)
	expect(t, pwo(&d, 0, start, off(37), b, true), some(start+67*ms, auFromNals(b)))
	c := nal(1, 30)
	next := start + 12000
	expect(t, pwo(&d, 1, next, off(-30), c, true), some(next, auFromNals(c)))
	if d.TakeStats().AccessUnitsSharedTimestamp != 1 {
		t.Fatal("shared")
	}
}

func TestBoundaryAndMarkerInOnePushSurfaceBothAus(t *testing.T) {
	var d Depacketizer
	a1 := nal(1, 20)
	expect(t, push(&d, 0, 1000, a1, false), none)
	b1 := nal(5, 25)
	expect(t, push(&d, 1, 2000, b1, true), some(1000, auFromNals(a1)))
	expect(t, pop(&d), some(2000, auFromNals(b1)))
	expect(t, pop(&d), none)
}

func TestStatsCountCompletedAndMarkerlessAccessUnits(t *testing.T) {
	var d Depacketizer
	if !push(&d, 0, 1000, nal(1, 20), true).ok {
		t.Fatal("first")
	}
	expect(t, push(&d, 1, 2000, nal(1, 20), false), none)
	if !push(&d, 3, 3000, nal(1, 20), true).ok || !pop(&d).ok {
		t.Fatal("flush")
	}
	s := d.TakeStats()
	if s.AccessUnitsCompleted != 3 || s.AccessUnitsWithoutMarker != 1 || s.AccessUnitsEmpty != 0 {
		t.Fatalf("%+v", s)
	}
	if d.TakeStats() != (DepacketizerStats{}) {
		t.Fatal("not reset")
	}
}

func TestStatsSurviveAReset(t *testing.T) {
	var d Depacketizer
	if !push(&d, 0, 1000, nal(1, 20), true).ok {
		t.Fatal("first")
	}
	expect(t, push(&d, 1, 2000, nal(1, 20), false), none)
	if !d.HoldsPartial() {
		t.Fatal("partial")
	}
	d.Reset()
	if d.HoldsPartial() {
		t.Fatal("partial after reset")
	}
	if d.TakeStats().AccessUnitsCompleted != 1 {
		t.Fatal("completed")
	}
}

func TestStatsCountATimestampThatProducedNothing(t *testing.T) {
	p := fragmentsOf(t, 2000)
	var d Depacketizer
	expect(t, push(&d, 0, 1000, p.At(0), false), none)
	if !push(&d, 5, 2000, nal(1, 20), true).ok {
		t.Fatal("second")
	}
	s := d.TakeStats()
	if s.AccessUnitsEmpty != 1 || s.FuDroppedTimestampBoundary != 1 || s.AccessUnitsWithoutMarker != 0 || s.AccessUnitsCompleted != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestStatsCountStaleAndCompletedTimestampPackets(t *testing.T) {
	var d Depacketizer
	if !push(&d, 10, 2000, nal(1, 20), true).ok {
		t.Fatal("first")
	}
	expect(t, push(&d, 5, 1000, nal(1, 20), false), none)
	expect(t, push(&d, 9, 2000, nal(1, 20), false), none)
	expect(t, push(&d, 11, 3000, nal(1, 20), false), none)
	expect(t, push(&d, 8, 2000, nal(1, 20), false), none)
	s := d.TakeStats()
	if s.PacketsStaleTimestamp != 2 || s.PacketsCompletedTimestamp != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestStatsCountEachWayAPartialFuIsDropped(t *testing.T) {
	p := fragmentsOf(t, 3000)
	var d Depacketizer
	expect(t, push(&d, 0, 1000, p.At(0), false), none)
	expect(t, push(&d, 2, 1000, p.At(1), false), none)
	expect(t, push(&d, 3, 1000, p.At(2), false), none)
	s := d.TakeStats()
	if s.FuDroppedSequenceGap != 1 || s.FuOrphanFragments != 2 {
		t.Fatalf("%+v", s)
	}
	expect(t, push(&d, 10, 1000, p.At(0), false), none)
	expect(t, push(&d, 11, 1000, p.At(0), false), none)
	if !push(&d, 12, 1000, nal(1, 20), true).ok {
		t.Fatal("marker")
	}
	s = d.TakeStats()
	if s.FuDroppedUnterminated != 2 || s.FuDroppedSequenceGap != 0 {
		t.Fatalf("%+v", s)
	}
	expect(t, push(&d, 20, 2000, p.At(0), false), none)
	expect(t, push(&d, 21, 3000, nal(1, 20), false), none)
	if d.TakeStats().FuDroppedTimestampBoundary != 1 {
		t.Fatal("boundary")
	}
	for i, b := range p.All() {
		d.Push(30+uint16(i), 4000, b, i == p.Len()-1)
	}
	s = d.TakeStats()
	if s.FuDroppedSequenceGap != 0 || s.FuDroppedUnterminated != 0 || s.FuDroppedTimestampBoundary != 0 || s.FuOrphanFragments != 0 {
		t.Fatalf("%+v", s)
	}
	if s.AccessUnitsCompleted != 2 {
		t.Fatalf("%+v", s)
	}
}

func TestStatsCountOversizeNals(t *testing.T) {
	var d Depacketizer
	expect(t, push(&d, 0, 1000, nal(1, MaxAuBytes-64), false), none)
	expect(t, push(&d, 1, 1000, nal(1, 128), false), none)
	if d.TakeStats().NalOversizeDropped != 1 {
		t.Fatal("oversize")
	}
	d = Depacketizer{}
	middle := cat([]byte{0x7c, 0x05}, make([]byte, 1<<20))
	expect(t, push(&d, 0, 1000, []byte{0x7c, 0x85}, false), none)
	for seq := uint16(1); seq <= 4; seq++ {
		expect(t, push(&d, seq, 1000, middle, false), none)
	}
	s := d.TakeStats()
	if s.NalOversizeDropped != 1 || s.FuDroppedSequenceGap != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestStatsCountUnusablePayloads(t *testing.T) {
	var d Depacketizer
	unusable := [][]byte{
		{},
		{0x00, 0x01},
		{0x7c},
		{0x7d, 0x80, 0x01},
		{0x78, 0x00, 0xff, 0xaa},
		{0x78},
		{0x78, 0x00, 0x05},
		{0x78, 0x00, 0x00},
	}
	for seq, p := range unusable {
		d.Push(uint16(seq), 1000, p, false)
	}
	if d.TakeStats().PayloadUnusable != 8 {
		t.Fatal("unusable")
	}
	d.Push(10, 1000, stapOf(nal(7, 6), nal(8, 4)), false)
	if d.TakeStats().PayloadUnusable != 0 {
		t.Fatal("well formed")
	}
}

func TestStatsCountReadyQueueEvictions(t *testing.T) {
	var d Depacketizer
	for ts := range uint32(maxReadyAus + 2) {
		d.queueReady(ts, []byte{0})
	}
	if d.TakeStats().AccessUnitsEvicted != 2 {
		t.Fatal("evicted")
	}
	handed := 0
	for pop(&d).ok {
		handed++
	}
	if handed != maxReadyAus || d.TakeStats().AccessUnitsCompleted != maxReadyAus {
		t.Fatal("handed out")
	}
}
