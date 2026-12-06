package h264

import (
	"bytes"
	"testing"
)

func expectFinish(t *testing.T, s *AnnexBAuSplitter, want []byte) {
	t.Helper()
	got, ok := s.Finish()
	if want == nil {
		if ok {
			t.Fatalf("unexpected trailing AU %x", trunc(got))
		}
		return
	}
	if !ok || !bytes.Equal(got, want) {
		t.Fatalf("finish got %x want %x", trunc(got), trunc(want))
	}
}

func expectOut(t *testing.T, got [][]byte, want ...[]byte) {
	t.Helper()
	if !equalAUs(got, want) {
		t.Fatalf("got %d AUs want %d", len(got), len(want))
	}
}

func idrSlice(n int) []byte {
	out := []byte{0x65, 0x80}
	for i := 0; i < n-2; i++ {
		out = append(out, byte(i%251))
	}
	return out
}

func pic(firstMb []byte, n int) []byte {
	out := append([]byte{0x41}, firstMb...)
	for i := 0; i < n-1-len(firstMb); i++ {
		out = append(out, byte(i%251))
	}
	return out
}

func TestAuSplitterCutsOnSpsWithoutAud(t *testing.T) {
	group := func(id byte) []byte {
		au := auFromNals(nal(7, 4), nal(8, 4), nal(5, 60))
		au[6] = id
		return au
	}
	delta := auFromNals(nal(1, 40))
	stream := cat(group(1), delta, group(2))
	var s AnnexBAuSplitter
	out := s.Push(stream, nil)
	expectOut(t, out, cat(group(1), delta))
	expectFinish(t, &s, group(2))
}

func TestAuSplitterCutsOnIdrAfterACompleteGroup(t *testing.T) {
	group := auFromNals(nal(7, 4), nal(8, 4), idrSlice(60))
	delta := auFromNals(nal(1, 40))
	lone := auFromNals(idrSlice(60))
	var s AnnexBAuSplitter
	out := s.Push(cat(group, delta, lone), nil)
	expectOut(t, out, cat(group, delta))
	expectFinish(t, &s, lone)
}

func TestAuSplitterCutsOnAud(t *testing.T) {
	au1 := auFromNals(nal(9, 2), nal(7, 4), nal(5, 60))
	au2 := auFromNals(nal(9, 2), nal(1, 40))
	var s AnnexBAuSplitter
	out := s.Push(cat(au1, au2), nil)
	expectOut(t, out, au1)
	expectFinish(t, &s, au2)
	expectFinish(t, &s, nil)
}

func TestAuSplitterHandlesStartCodeSplitAcrossChunks(t *testing.T) {
	au1 := auFromNals(nal(9, 2), nal(1, 30))
	au2 := auFromNals(nal(9, 2), nal(1, 20))
	var s AnnexBAuSplitter
	var out [][]byte
	for _, b := range cat(au1, au2) {
		out = s.Push([]byte{b}, out)
	}
	expectOut(t, out, au1)
	expectFinish(t, &s, au2)
}

func TestAuSplitterWithoutAudDoesNotGrowUnbounded(t *testing.T) {
	var s AnnexBAuSplitter
	var out [][]byte
	chunk := auFromNals(nal(1, 64*1024))
	for range 80 {
		out = s.Push(chunk, out)
	}
	if len(out) != 0 || len(s.buf) > MaxAuBytes {
		t.Fatalf("out %d buf %d", len(out), len(s.buf))
	}
}

func TestAuSplitterPureGarbageNoStartCodeIsCapped(t *testing.T) {
	var s AnnexBAuSplitter
	var out [][]byte
	chunk := repeat(0xab, 64*1024)
	for range 80 {
		out = s.Push(chunk, out)
	}
	if len(out) != 0 || len(s.buf) > MaxAuBytes {
		t.Fatalf("no-start-code stream must be capped, got %d", len(s.buf))
	}
}

func TestAuSplitterCutsOnVclPictureStart(t *testing.T) {
	au1 := auFromNals(pic([]byte{0x80}, 30))
	au2 := auFromNals(pic([]byte{0x80}, 30))
	var s AnnexBAuSplitter
	out := s.Push(cat(au1, au2), nil)
	expectOut(t, out, au1)
	expectFinish(t, &s, au2)

	multi := auFromNals([]byte{0x41, 0x80, 0x01}, []byte{0x41, 0x08, 0x80, 0x02})
	s = AnnexBAuSplitter{}
	out = s.Push(multi, nil)
	if len(out) != 0 {
		t.Fatal("one picture stays one AU")
	}
	expectFinish(t, &s, multi)
}

func TestAuSplitterRechecksPartialSliceHeader(t *testing.T) {
	au1 := auFromNals(pic([]byte{0x80}, 30))
	au2 := auFromNals(pic([]byte{0x80}, 30))
	stream := cat(au1, au2)
	cut := len(au1) + 3 + 1
	var s AnnexBAuSplitter
	out := s.Push(stream[:cut], nil)
	if len(out) != 0 {
		t.Fatal("nothing decidable yet")
	}
	out = s.Push(stream[cut:], out)
	expectOut(t, out, au1)
	expectFinish(t, &s, au2)
}

func TestAuSplitterCorruptSliceHeaderIsCapped(t *testing.T) {
	corrupt := []byte{0x41, 0x00, 0x00, 0x00, 0x00, 0x40}
	if _, ok := firstMbInSlice(corrupt); ok {
		t.Fatal("corrupt header must not parse")
	}
	var s AnnexBAuSplitter
	out := s.Push(cat(startCode[:], corrupt), nil)
	if len(out) != 0 {
		t.Fatal("out")
	}
	chunk := repeat(0xab, 64*1024)
	for range 80 {
		out = s.Push(chunk, out)
	}
	if len(out) != 0 || len(s.buf) > MaxAuBytes {
		t.Fatalf("corrupt-header stream must be capped, got %d", len(s.buf))
	}
	group := auFromNals(nal(7, 4), nal(8, 4), nal(5, 60))
	out = s.Push(group, out)
	out = s.Push(group, out)
	if len(out) != 1 || !bytes.HasSuffix(out[0], group) {
		t.Fatal("emissions must resume after the cap drop")
	}
}

func TestAuSplitterLeadingSpsWithoutVclStaysTogether(t *testing.T) {
	first := cat(auFromNals(nal(7, 4)), auFromNals(nal(7, 4), nal(8, 4), nal(5, 60)))
	var s AnnexBAuSplitter
	out := s.Push(first, nil)
	if len(out) != 0 {
		t.Fatal("leading SPS must not split before any picture")
	}
	group := auFromNals(nal(7, 4), nal(8, 4), nal(5, 60))
	out = s.Push(group, out)
	expectOut(t, out, first)
	expectFinish(t, &s, group)
}

func TestAuSplitterDataPartitionsStayWithPartitionA(t *testing.T) {
	partA := []byte{0x42, 0x80}
	partB := []byte{0x43, 0x80}
	for i := range 28 {
		partA = append(partA, byte(i%251))
		partB = append(partB, byte(i%251))
	}
	stream := auFromNals(partA, partB)
	var s AnnexBAuSplitter
	if out := s.Push(stream, nil); len(out) != 0 {
		t.Fatal("partitions B/C ride with their partition A")
	}
	expectFinish(t, &s, stream)
}

func TestProductionMultisliceIdrGroupRoundTrips(t *testing.T) {
	sl := func(first ...byte) []byte {
		n := append([]byte{0x65}, first...)
		for i := range 60 {
			n = append(n, byte(i%251))
		}
		return n
	}
	stream := auFromNals(nal(7, 4), nal(8, 4), sl(0x80), sl(0x08, 0x80), sl(0x08, 0x80), sl(0x08, 0x80))
	var s AnnexBAuSplitter
	if out := s.Push(stream, nil); len(out) != 0 {
		t.Fatal("multi-slice IDR stays one AU")
	}
	au, ok := s.Finish()
	if !ok || !bytes.Equal(au, stream) {
		t.Fatal("trailing AU")
	}
	var p PacketizedAu
	PacketizeAu(au, &p)
	got := depacketizeAll(p.Payloads())
	if !bytes.Equal(got, au) || !AuIsKeyframe(got) {
		t.Fatal("round trip")
	}
}

func TestAuSplitterSeiRunSurvivesPrefixNals(t *testing.T) {
	first, second := vcl(0x80), vcl(0x80)
	sei, pps := []byte{0x06, 0x05, 0x11, 0x22}, nal(8, 4)
	var s AnnexBAuSplitter
	out := s.Push(auFromNals(first, sei, pps, second), nil)
	expectOut(t, out, auFromNals(first))
	expectFinish(t, &s, auFromNals(sei, pps, second))
}

func TestAuSplitterSeiRidesWithGroupOpener(t *testing.T) {
	idr := []byte{0x65, 0x80, 0x01, 0x02}
	first, sei, sps, pps := vcl(0x80), []byte{0x06, 0x05, 0x11, 0x22}, nal(7, 4), nal(8, 4)
	var s AnnexBAuSplitter
	out := s.Push(auFromNals(first, sei, sps, pps, idr), nil)
	expectOut(t, out, auFromNals(first))
	rest, ok := s.Finish()
	if !ok || !bytes.Equal(rest, auFromNals(sei, sps, pps, idr)) {
		t.Fatal("trailing AU")
	}
	var p PacketizedAu
	PacketizeAu(rest, &p)
	if !bytes.Equal(depacketizeAll(p.Payloads()), auFromNals(sps, pps, idr)) {
		t.Fatal("round trip")
	}
	if !AuIsKeyframe(rest) {
		t.Fatal("keyframe")
	}
}

func TestAuSplitterSeiRidesWithFollowingPicture(t *testing.T) {
	first, second := vcl(0x80), vcl(0x80)
	sei := []byte{0x06, 0x05, 0x11, 0x22}
	var s AnnexBAuSplitter
	out := s.Push(auFromNals(first, sei, second), nil)
	expectOut(t, out, auFromNals(first))
	rest, ok := s.Finish()
	if !ok || !bytes.Equal(rest, auFromNals(sei, second)) {
		t.Fatal("trailing AU")
	}
	var p PacketizedAu
	PacketizeAu(rest, &p)
	if !bytes.Equal(depacketizeAll(p.Payloads()), auFromNals(second)) {
		t.Fatal("round trip")
	}
}

func TestAuSplitterTrailingStartCodeIsCapped(t *testing.T) {
	var s AnnexBAuSplitter
	var out [][]byte
	chunk := cat(repeat(0xab, 64*1024), startCode[:])
	for range 80 {
		out = s.Push(chunk, out)
	}
	if len(out) != 0 || len(s.buf) > MaxAuBytes {
		t.Fatalf("trailing-start-code stream must be capped, got %d", len(s.buf))
	}
}

func TestAuSplitterHandoffKeepsStartCodeOverlap(t *testing.T) {
	a, b, c := vcl(0x80), vcl(0x80), vcl(0x80)
	sei := []byte{0x06, 0x05, 0x11, 0x22}
	part1 := cat(auFromNals(a, sei), startCode[:], b, []byte{0, 0})
	part2 := cat([]byte{0, 1}, c)
	var s AnnexBAuSplitter
	out := s.Push(part1, nil)
	firstAu, secondAu := auFromNals(a), auFromNals(sei, b)
	expectOut(t, out, firstAu)
	out = s.Push(part2, out)
	expectOut(t, out, firstAu, secondAu)
	expectFinish(t, &s, auFromNals(c))
}

func TestAuSplitterPictureAfterSeiHandoffStillCuts(t *testing.T) {
	a, b, c := vcl(0x80), vcl(0x80), vcl(0x80)
	sei := []byte{0x06, 0x05, 0x11, 0x22}
	var s AnnexBAuSplitter
	out := s.Push(auFromNals(a, sei, b, c), nil)
	expectOut(t, out, auFromNals(a), auFromNals(sei, b))
	expectFinish(t, &s, auFromNals(c))
}

func TestAuSplitterFinishResetsFramingState(t *testing.T) {
	var s AnnexBAuSplitter
	out := s.Push(auFromNals(nal(9, 2), nal(7, 4), nal(5, 60)), nil)
	if !s.seenAud || !s.bufHasVCL {
		t.Fatal("state")
	}
	s.Finish()
	if s.seenAud || s.bufHasVCL {
		t.Fatal("finish must reset state")
	}
	group := auFromNals(nal(7, 4), nal(8, 4), nal(5, 60))
	out = s.Push(group, out)
	out = s.Push(group, out)
	expectOut(t, out, group)
	expectFinish(t, &s, group)
}

func TestAuSplitterRunawayResetRestoresAudlessFraming(t *testing.T) {
	var s AnnexBAuSplitter
	out := s.Push(auFromNals(nal(9, 2), nal(7, 4), nal(5, 60)), nil)
	if !s.seenAud {
		t.Fatal("aud")
	}
	chunk := auFromNals(nal(1, 64*1024))
	for range 80 {
		out = s.Push(chunk, out)
	}
	group := auFromNals(nal(7, 4), nal(8, 4), nal(5, 60))
	out = s.Push(group, out)
	out = s.Push(group, out)
	if len(out) != 2 || !bytes.Equal(out[1], group) {
		t.Fatalf("AUD-less groups must frame after the reset, got %d", len(out))
	}
	expectFinish(t, &s, group)
}
