package h264

import (
	"bytes"
	"encoding/hex"
	"slices"
	"testing"
)

func TestSplitAnnexBHandles3And4ByteStartCodes(t *testing.T) {
	data := []byte{0, 0, 1}
	data = append(data, nal(1, 4)...)
	data = append(data, startCode[:]...)
	data = append(data, nal(5, 6)...)
	nals := splitAll(data)
	if len(nals) != 2 || NalUnitType(nals[0]) != 1 || NalUnitType(nals[1]) != 5 {
		t.Fatalf("got %x", nals)
	}
}

func TestSplitAnnexBSkipsEmptyNalsAndGarbagePrefix(t *testing.T) {
	data := []byte{0xaa, 0xbb}
	data = append(data, startCode[:]...)
	data = append(data, startCode[:]...)
	data = append(data, nal(1, 3)...)
	if len(splitAll(data)) != 1 {
		t.Fatal("expected one NAL")
	}
	if len(splitAll(nil)) != 0 || len(splitAll([]byte{0, 0})) != 0 {
		t.Fatal("expected no NALs")
	}
}

func TestKeyframeDetection(t *testing.T) {
	if !AuIsKeyframe(auFromNals(nal(7, 4), nal(8, 4), nal(5, 100))) {
		t.Fatal("sps/pps/idr")
	}
	if !AuIsKeyframe(auFromNals(nal(9, 2), nal(5, 10))) {
		t.Fatal("aud/idr")
	}
	if AuIsKeyframe(auFromNals(nal(9, 2), nal(1, 100))) {
		t.Fatal("aud/slice")
	}
	if AuIsKeyframe(nil) {
		t.Fatal("empty")
	}
}

func TestAnOutlierAccessUnitDoesNotPinItsBufferForTheCall(t *testing.T) {
	var p PacketizedAu
	big := auFromNals(nal(5, 512*1024))
	PacketizeAu(big, &p)
	if cap(p.data) <= packetizedAuRetainedBytes {
		t.Fatal("the large AU should have grown the buffer past the retained cap")
	}
	small := auFromNals(nal(1, 50))
	PacketizeAu(small, &p)
	if cap(p.data) > packetizedAuRetainedBytes {
		t.Fatal("an outlier's capacity must not survive the next frame")
	}
	if !bytes.Equal(depacketizeAll(p.Payloads()), small) {
		t.Fatal("round trip")
	}
	steady := cap(p.data)
	for range 4 {
		PacketizeAu(auFromNals(nal(1, 400)), &p)
		if cap(p.data) != steady {
			t.Fatal("an ordinary frame must not reallocate")
		}
	}
	PacketizeAu(big, &p)
	large := cap(p.data)
	PacketizeAu(big, &p)
	if cap(p.data) != large {
		t.Fatal("consecutive large frames must not thrash the allocator")
	}
}

func TestSingleNalRoundTrips(t *testing.T) {
	au := auFromNals(nal(1, 100))
	var p PacketizedAu
	PacketizeAu(au, &p)
	if p.Len() != 1 {
		t.Fatal("len")
	}
	for _, b := range p.All() {
		if len(b) > SingleNalMax {
			t.Fatal("too large")
		}
	}
	if !bytes.Equal(depacketizeAll(p.Payloads()), au) {
		t.Fatal("round trip")
	}
}

func TestWhatsappPacketizationOmitsAudBeforeParameterSets(t *testing.T) {
	sps, pps, idr := nal(7, 20), nal(8, 8), nal(5, 100)
	au := auFromNals(nal(9, 2), sps, pps, idr)
	var p PacketizedAu
	PacketizeAu(au, &p)
	if !bytes.Equal(payloadTypes(&p), []byte{NalTypeStapA, NalTypeIDR}) {
		t.Fatalf("types %v", payloadTypes(&p))
	}
	if !bytes.Equal(depacketizeAll(p.Payloads()), auFromNals(sps, pps, idr)) {
		t.Fatal("round trip")
	}
}

func TestParameterSetsAggregateIntoStapA(t *testing.T) {
	sps, pps, idr := nal(7, 20), nal(8, 8), nal(5, 100)
	au := auFromNals(nal(9, 2), sps, pps, idr)
	var p PacketizedAu
	PacketizeAu(au, &p)
	if p.Len() != 2 {
		t.Fatal("STAP-A(SPS,PPS) plus the IDR slice")
	}
	stap := p.At(0)
	if NalUnitType(stap) != NalTypeStapA {
		t.Fatal("stap type")
	}
	rest := stap[1:]
	for _, want := range [][]byte{sps, pps} {
		n := int(rest[0])<<8 | int(rest[1])
		if !bytes.Equal(rest[2:2+n], want) {
			t.Fatal("member mismatch")
		}
		rest = rest[2+n:]
	}
	if len(rest) != 0 {
		t.Fatal("STAP-A holds exactly SPS then PPS")
	}
	if NalUnitType(p.At(1)) != NalTypeIDR {
		t.Fatal("idr")
	}
	if !bytes.Equal(depacketizeAll(p.Payloads()), auFromNals(sps, pps, idr)) {
		t.Fatal("round trip")
	}
}

func TestStapAOverflowOpensANewAggregate(t *testing.T) {
	au := auFromNals(nal(7, 600), nal(8, 600), nal(5, 60))
	var p PacketizedAu
	PacketizeAu(au, &p)
	if !bytes.Equal(payloadTypes(&p), []byte{NalTypeStapA, NalTypeStapA, NalTypeIDR}) {
		t.Fatalf("each parameter set aggregates, got %v", payloadTypes(&p))
	}
	got := depacketizeAll(p.Payloads())
	if !bytes.Equal(splitTypes(got), []byte{7, 8, 5}) {
		t.Fatal("types")
	}
}

func TestSmallSlicesAreNeverAggregated(t *testing.T) {
	au := auFromNals(nal(1, 40), nal(1, 50))
	var p PacketizedAu
	PacketizeAu(au, &p)
	if !bytes.Equal(payloadTypes(&p), []byte{1, 1}) {
		t.Fatal("types")
	}
	if !bytes.Equal(depacketizeAll(p.Payloads()), au) {
		t.Fatal("round trip")
	}
}

func TestProductionMultisliceIdrKeepsSlicePackets(t *testing.T) {
	au := auFromNals(nal(7, 18), nal(8, 4), nal(5, 900), nal(5, 1200), nal(5, 800), nal(5, 950))
	var p PacketizedAu
	PacketizeAu(au, &p)
	ty := payloadTypes(&p)
	if ty[0] != NalTypeStapA {
		t.Fatalf("params aggregate, got %v", ty)
	}
	for _, x := range ty[1:] {
		if x != NalTypeFuA && x != NalTypeIDR {
			t.Fatalf("slices never join the STAP-A, got %v", ty)
		}
	}
	if !bytes.Equal(splitTypes(depacketizeAll(p.Payloads())), []byte{7, 8, 5, 5, 5, 5}) {
		t.Fatal("order")
	}
}

func TestProductionParameterSetsRoundTripByteIdentical(t *testing.T) {
	sps, _ := hex.DecodeString("6742c01f8c6805005ba6a0202020f08846a0")
	pps, _ := hex.DecodeString("68ce3c80")
	if NalUnitType(sps) != NalTypeSPS || NalUnitType(pps) != NalTypePPS {
		t.Fatal("types")
	}
	au := auFromNals(sps, pps, nal(5, 60))
	var p PacketizedAu
	PacketizeAu(au, &p)
	if NalUnitType(p.At(0)) != NalTypeStapA {
		t.Fatal("stap")
	}
	nals := splitAll(depacketizeAll(p.Payloads()))
	if !bytes.Equal(nals[0], sps) || !bytes.Equal(nals[1], pps) {
		t.Fatal("parameter set bytes changed")
	}
}

func TestSmallPeerKeyframeRoundTrips(t *testing.T) {
	au := auFromNals(nal(7, 14), nal(8, 4), nal(5, 200))
	var p PacketizedAu
	PacketizeAu(au, &p)
	if !bytes.Equal(payloadTypes(&p), []byte{NalTypeStapA, NalTypeIDR}) {
		t.Fatal("types")
	}
	if !bytes.Equal(depacketizeAll(p.Payloads()), au) {
		t.Fatal("round trip")
	}
}

func TestAudOnlyAccessUnitProducesNoRtpPayload(t *testing.T) {
	var p PacketizedAu
	PacketizeAu(auFromNals(nal(1, 40)), &p)
	PacketizeAu(auFromNals(nal(9, 2)), &p)
	if !p.IsEmpty() {
		t.Fatal("expected empty")
	}
}

func TestBoundary960StaysSingleAnd961Fragments(t *testing.T) {
	var p PacketizedAu
	PacketizeAu(auFromNals(nal(1, SingleNalMax)), &p)
	if p.Len() != 1 {
		t.Fatal("960-byte NAL must not fragment")
	}
	au := auFromNals(nal(1, SingleNalMax+1))
	PacketizeAu(au, &p)
	if p.Len() != 2 {
		t.Fatal("961-byte NAL must fragment")
	}
	if !slices.Equal(sizes(&p), []int{482, 482}) {
		t.Fatalf("the two fragments share the body evenly: %v", sizes(&p))
	}
	if NalUnitType(p.At(0)) != NalTypeFuA || p.At(0)[1]&0x80 != 0x80 || p.At(1)[1]&0x40 != 0x40 {
		t.Fatal("fu-a headers")
	}
	if !bytes.Equal(depacketizeAll(p.Payloads()), au) {
		t.Fatal("round trip")
	}
}

func TestFuaFragmentsSplitTheNalEvenly(t *testing.T) {
	var p PacketizedAu
	cases := []struct {
		n     int
		sizes []int
	}{
		{3001, []int{752, 752, 752, 752}},
		{1917, []int{960, 960}},
		{1918, []int{641, 641, 641}},
		{1002, []int{503, 502}},
	}
	for _, c := range cases {
		au := auFromNals(nal(5, c.n))
		PacketizeAu(au, &p)
		if !slices.Equal(sizes(&p), c.sizes) {
			t.Fatalf("%d-byte NAL: %v", c.n, sizes(&p))
		}
		if !bytes.Equal(depacketizeAll(p.Payloads()), au) {
			t.Fatal("round trip")
		}
	}
}

func TestFuaFragmentCountsAndSizesHoldAcrossNalLengths(t *testing.T) {
	var p PacketizedAu
	for n := SingleNalMax + 1; n < 40000; n += 37 {
		au := auFromNals(nal(1, n))
		PacketizeAu(au, &p)
		sz := sizes(&p)
		if len(sz) != (n-1+fuaFragMax-1)/fuaFragMax {
			t.Fatalf("%d: count %d", n, len(sz))
		}
		mn, mx := slices.Min(sz), slices.Max(sz)
		if mx > SingleNalMax || mx-mn > 1 {
			t.Fatalf("%d: %v", n, sz)
		}
		for i := 1; i < len(sz); i++ {
			if sz[i-1] < sz[i] {
				t.Fatalf("%d: longer fragments lead %v", n, sz)
			}
		}
		if !bytes.Equal(depacketizeAll(p.Payloads()), au) {
			t.Fatalf("%d round trip", n)
		}
	}
}

func TestLargeIdrRoundTripsViaFua(t *testing.T) {
	au := auFromNals(nal(7, 20), nal(8, 8), nal(5, 3000))
	var p PacketizedAu
	PacketizeAu(au, &p)
	if p.Len() < 5 {
		t.Fatal("len")
	}
	got := depacketizeAll(p.Payloads())
	if !bytes.Equal(got, au) || !AuIsKeyframe(got) {
		t.Fatal("round trip")
	}
}

func TestEmptyAuYieldsNoPayloadsAndMarkerAloneYieldsNone(t *testing.T) {
	var p PacketizedAu
	PacketizeAu(auFromNals(nal(1, 40)), &p)
	PacketizeAu(nil, &p)
	if !p.IsEmpty() {
		t.Fatal("packetize must clear stale output")
	}
	var d Depacketizer
	expect(t, push(&d, 0, 0, nil, true), none)
}

func TestVideoFrameNewDetectsKeyframe(t *testing.T) {
	f := NewVideoFrame(auFromNals(nal(5, 30)))
	if !f.Keyframe || f.Orientation != 0 {
		t.Fatal("keyframe")
	}
	if NewVideoFrame(auFromNals(nal(1, 30))).Keyframe {
		t.Fatal("not keyframe")
	}
}

func TestOutboundIdrGroupsOpenSpsPpsIdrWithConstantSps(t *testing.T) {
	sps, pps := nal(7, 24), nal(8, 8)
	groups := [][]byte{
		auFromNals(sps, pps, nal(5, 2000)),
		auFromNals(nal(1, 60)),
		auFromNals(sps, pps, nal(5, 900)),
	}
	for _, au := range groups {
		var p PacketizedAu
		PacketizeAu(au, &p)
		got := depacketizeAll(p.Payloads())
		nals := splitAll(got)
		ty := splitTypes(got)
		if AuHasIDR(au) {
			if len(ty) < 3 || ty[0] != 7 || ty[1] != 8 || !slices.Contains(ty, 5) || slices.Contains(ty, 9) {
				t.Fatalf("bad IDR group %v", ty)
			}
			if !bytes.Equal(nals[0], sps) {
				t.Fatal("SPS bytes must stay constant")
			}
		} else if !bytes.Equal(ty, []byte{1}) {
			t.Fatalf("delta frames pass through untouched %v", ty)
		}
	}
}

func TestOutboundAudFirstInputStillOpensSps(t *testing.T) {
	au := auFromNals(nal(9, 2), nal(7, 24), nal(8, 8), nal(5, 100))
	var p PacketizedAu
	PacketizeAu(au, &p)
	if splitTypes(depacketizeAll(p.Payloads()))[0] != 7 {
		t.Fatal("AUD dropped, SPS opens")
	}
}

func TestOutboundSeiFirstInputGoesOutSpsFirst(t *testing.T) {
	sps := nal(7, 24)
	au := auFromNals(nal(6, 12), sps, nal(8, 8), nal(5, 100))
	var p PacketizedAu
	PacketizeAu(au, &p)
	got := depacketizeAll(p.Payloads())
	ty := splitTypes(got)
	if ty[0] != 7 || !bytes.Equal(splitAll(got)[0], sps) || slices.Contains(ty, 6) {
		t.Fatalf("got %v", ty)
	}
}

func TestKeepSeiVariantPreservesSei(t *testing.T) {
	au := auFromNals(nal(6, 12), nal(7, 24), nal(8, 8), nal(5, 100))
	var p PacketizedAu
	PacketizeAuKeepSEI(au, &p)
	if splitTypes(depacketizeAll(p.Payloads()))[0] != 6 {
		t.Fatal("keep variant preserves SEI")
	}
}

func TestOutboundTrailingSeiIsPreserved(t *testing.T) {
	au := auFromNals(nal(7, 24), nal(8, 8), nal(5, 100), nal(6, 12))
	var p PacketizedAu
	PacketizeAu(au, &p)
	if !bytes.Equal(splitTypes(depacketizeAll(p.Payloads())), []byte{7, 8, 5, 6}) {
		t.Fatal("trailing SEI kept")
	}
}

func TestFirstMbInSliceReadsExpGolomb(t *testing.T) {
	check := func(in []byte, want uint32, wantOK bool) {
		t.Helper()
		got, ok := firstMbInSlice(in)
		if ok != wantOK || got != want {
			t.Fatalf("%x: got %d,%v", in, got, ok)
		}
	}
	check([]byte{0x41, 0x80}, 0, true)
	check([]byte{0x41, 0x40}, 1, true)
	a, aok := firstMbInSlice([]byte{0x41, 0x00, 0x00, 0x80})
	b, bok := firstMbInSlice([]byte{0x41, 0x00, 0x00, 0x03, 0x80})
	if a != b || aok != bok {
		t.Fatal("emulation prevention")
	}
	check([]byte{0x41}, 0, false)
	check(nil, 0, false)
}
