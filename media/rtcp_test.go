package media

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"math"
	"reflect"
	"testing"

	"github.com/w3nder/whatsmeow-voip/internal/kat"
)

const (
	spanClock uint32 = 16_000
	spanSSRC  uint32 = 0x5741_0001
)

func observeSpan(stats *RTPReceptionStats, seq uint16, timestamp, ssrc uint32) {
	stats.Observe(ssrc, seq, timestamp, uint64(seq)*60, spanClock)
}

func assertSpan(t *testing.T, stats *RTPReceptionStats, want uint32, has bool) {
	t.Helper()
	got, ok := stats.FrameSpan()
	if ok != has || (has && got != want) {
		t.Fatalf("frame span = %d,%v want %d,%v", got, ok, want, has)
	}
}

func TestRecoveredAudioCannotGoBackBeforeTheLatestTimestamp(t *testing.T) {
	var stats RTPReceptionStats
	if stats.IsAtOrBeforeLatestTimestamp(spanSSRC, 0) {
		t.Fatal("empty")
	}
	observeSpan(&stats, 65535, math.MaxUint32-959, spanSSRC)
	if stats.IsAtOrBeforeLatestTimestamp(spanSSRC, 0) {
		t.Fatal("ahead")
	}
	observeSpan(&stats, 0, 0, spanSSRC)
	if !stats.IsAtOrBeforeLatestTimestamp(spanSSRC, math.MaxUint32-1919) ||
		!stats.IsAtOrBeforeLatestTimestamp(spanSSRC, 0) ||
		stats.IsAtOrBeforeLatestTimestamp(spanSSRC, 960) ||
		stats.IsAtOrBeforeLatestTimestamp(spanSSRC+1, math.MaxUint32-1919) {
		t.Fatal("after wrap")
	}
	observeSpan(&stats, 65534, math.MaxUint32-1919, spanSSRC)
	if !stats.IsAtOrBeforeLatestTimestamp(spanSSRC, math.MaxUint32-959) {
		t.Fatal("reordered")
	}
	observeSpan(&stats, 1, 100, spanSSRC+1)
	if !stats.IsAtOrBeforeLatestTimestamp(spanSSRC+1, 99) {
		t.Fatal("new ssrc")
	}
}

func TestTwoConsecutivePacketsYieldTheStepBetweenThem(t *testing.T) {
	var stats RTPReceptionStats
	observeSpan(&stats, 1, 1_000, spanSSRC)
	assertSpan(t, &stats, 0, false)
	observeSpan(&stats, 2, 1_960, spanSSRC)
	assertSpan(t, &stats, 960, true)
	observeSpan(&stats, 3, 2_920, spanSSRC)
	assertSpan(t, &stats, 960, true)
}

func TestABackwardsTimestampLeavesNoCadenceToBorrow(t *testing.T) {
	var stats RTPReceptionStats
	observeSpan(&stats, 1, 1_000, spanSSRC)
	observeSpan(&stats, 2, 1_960, spanSSRC)
	assertSpan(t, &stats, 960, true)
	observeSpan(&stats, 3, 1_000, spanSSRC)
	assertSpan(t, &stats, 0, false)
	observeSpan(&stats, 4, 1_960, spanSSRC)
	assertSpan(t, &stats, 960, true)
}

func TestThePacketAfterAReorderedOneStillMeasuresTheRealCadence(t *testing.T) {
	var stats RTPReceptionStats
	observeSpan(&stats, 1, 1_000, spanSSRC)
	observeSpan(&stats, 3, 2_920, spanSSRC)
	observeSpan(&stats, 2, 1_960, spanSSRC)
	observeSpan(&stats, 4, 3_880, spanSSRC)
	assertSpan(t, &stats, 960, true)
}

func TestAnAbsurdForwardJumpStatesNoCadence(t *testing.T) {
	var stats RTPReceptionStats
	observeSpan(&stats, 1, 1_000, spanSSRC)
	observeSpan(&stats, 2, 1_960, spanSSRC)
	observeSpan(&stats, 3, 1_960+spanClock+1, spanSSRC)
	assertSpan(t, &stats, 0, false)
}

func TestANewSSRCResetsTheSpan(t *testing.T) {
	var stats RTPReceptionStats
	observeSpan(&stats, 1, 1_000, spanSSRC)
	observeSpan(&stats, 2, 1_960, spanSSRC)
	assertSpan(t, &stats, 960, true)
	observeSpan(&stats, 3, 5_000, 0xDEAD_BEEF)
	assertSpan(t, &stats, 0, false)
}

func TestTheSpanSurvivesATimestampWrap(t *testing.T) {
	var stats RTPReceptionStats
	observeSpan(&stats, 1, math.MaxUint32-400, spanSSRC)
	observeSpan(&stats, 2, 559, spanSSRC)
	assertSpan(t, &stats, 960, true)
}

func TestARepeatedTimestampDoesNotProduceAZeroSpan(t *testing.T) {
	var stats RTPReceptionStats
	observeSpan(&stats, 1, 1_000, spanSSRC)
	observeSpan(&stats, 2, 1_000, spanSSRC)
	assertSpan(t, &stats, 0, false)
}

func TestFeedbackPaddingIsNotControlInformation(t *testing.T) {
	nack := []byte{0xa1, RTCPPTRTPFB, 0, 4}
	nack = binary.BigEndian.AppendUint32(nack, 1)
	nack = binary.BigEndian.AppendUint32(nack, 2)
	nack = append(nack, 0, 10, 0, 0, 0, 0, 0, 4)
	summary, ok := SummarizeRTCP(nack)
	if !ok || !bytes.Equal(summary.Feedback[0].FCI, []byte{0, 10, 0, 0}) {
		t.Fatal("padded nack")
	}
	unpadded := append([]byte{}, nack[:16]...)
	unpadded[0] &^= 0x20
	unpadded[3] = 3
	s2, ok := SummarizeRTCP(unpadded)
	if !ok || !reflect.DeepEqual(s2.Feedback, summary.Feedback) {
		t.Fatal("unpadded")
	}
	for _, count := range []byte{0, 1, 16, 255} {
		nack[len(nack)-1] = count
		if _, ok := SummarizeRTCP(nack); ok {
			t.Fatalf("invalid padding count %d", count)
		}
	}
	nack[len(nack)-1] = 4
	nack = append(nack, unpadded...)
	if _, ok := SummarizeRTCP(nack); ok {
		t.Fatal("only the final compound member may be padded")
	}
}

func TestCompactReportsMatchKAT(t *testing.T) {
	k := kat.Load(t)
	ssrc := uint32(katUint(t, k, "inputs", "ssrc"))
	remote := uint32(katUint(t, k, "rtcp", "remoteSsrc"))
	c208 := BuildCompactRTCP208(ssrc, remote)
	if hex.EncodeToString(c208[:]) != katString(t, k, "rtcp", "compact208") {
		t.Fatal("208")
	}
	c209 := BuildCompactRTCP209(ssrc)
	if hex.EncodeToString(c209[:]) != katString(t, k, "rtcp", "compact209") {
		t.Fatal("209")
	}
}

func TestSenderReportMatchesKAT(t *testing.T) {
	k := kat.Load(t)
	ssrc := uint32(katUint(t, k, "inputs", "ssrc"))
	stats := RTCPSenderStats{
		PacketsSent:  uint32(katUint(t, k, "rtcp", "stats", "packetsSent")),
		OctetsSent:   uint32(katUint(t, k, "rtcp", "stats", "octetsSent")),
		RTPTimestamp: uint32(katUint(t, k, "rtcp", "stats", "rtpTimestamp")),
	}
	sr := BuildSenderReport(ssrc, stats, katUint(t, k, "rtcp", "nowMs"))
	if hex.EncodeToString(sr[:]) != katString(t, k, "rtcp", "senderReport") {
		t.Fatalf("%x", sr)
	}
}

func TestNativeCNAMEAndSDESMatchWireLayout(t *testing.T) {
	cname := BuildWhatsAppRTCPCNAME([12]byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb})
	if string(cname[:]) != "66778@pj899aab.org" {
		t.Fatal(string(cname[:]))
	}
	sdes := BuildSourceDescription(0x1234_5678, cname)
	if hex.EncodeToString(sdes[:]) != "81ca0007123456780112363637373840706a3839396161622e6f726700000000" {
		t.Fatalf("%x", sdes)
	}
	summary, ok := SummarizeRTCP(sdes[:])
	if !ok || !reflect.DeepEqual(summary.PacketTypes, []uint8{RTCPPTSDES}) || !reflect.DeepEqual(summary.SDESCNAMELengths, []int{WhatsAppRTCPCNAMELen}) {
		t.Fatal(summary)
	}
}

func cnameOf(s string) [WhatsAppRTCPCNAMELen]byte {
	var c [WhatsAppRTCPCNAMELen]byte
	copy(c[:], s)
	return c
}

func TestEmptySDESIsOnePaddedChunk(t *testing.T) {
	sdes := BuildEmptySourceDescription(0x1234_5678)
	if hex.EncodeToString(sdes[:]) != "81ca00021234567800000000" {
		t.Fatalf("%x", sdes)
	}
	summary, ok := SummarizeRTCP(sdes[:])
	if !ok || len(summary.SDESCNAMELengths) != 0 {
		t.Fatal(summary)
	}
}

func TestSenderReportCompoundIncludesSDES(t *testing.T) {
	compound := BuildSenderReportWithSDES(0x1234_5678, RTCPSenderStats{PacketsSent: 5, OctetsSent: 600, RTPTimestamp: 1600}, 1_718_000_000_000, cnameOf("66778@pj899aab.org"))
	summary, ok := SummarizeRTCP(compound)
	if !ok || !reflect.DeepEqual(summary.PacketTypes, []uint8{RTCPPTSR, RTCPPTSDES}) || !reflect.DeepEqual(summary.SDESCNAMELengths, []int{WhatsAppRTCPCNAMELen}) {
		t.Fatal(summary)
	}
}

func TestStandardSenderReportEncodesTwoReportBlocks(t *testing.T) {
	reports := []RTCPReceptionReport{
		{SSRC: 0x1111_2222, FractionLost: 0x40, CumulativeLost: 2, ExtendedHighestSequence: 0x0001_0002, Jitter: 123, LastSenderReport: 0x3344_5566, DelaySinceLastSenderReport: 0x7788_99aa},
		{SSRC: 0x3333_4444, CumulativeLost: -1, ExtendedHighestSequence: 7, Jitter: 8},
	}
	compound := BuildSenderReportWithSDESAndReports(0x5555_6666, RTCPSenderStats{PacketsSent: 9, OctetsSent: 4_096, RTPTimestamp: 90_000}, 1_700_000_000_000, cnameOf("00000@pj000000.org"), reports)
	if len(compound) != 76+32 {
		t.Fatal(len(compound))
	}
	expect := func(from, to int, want []byte) {
		t.Helper()
		if !bytes.Equal(compound[from:to], want) {
			t.Fatalf("[%d:%d] = %x want %x", from, to, compound[from:to], want)
		}
	}
	expect(0, 4, []byte{0x82, RTCPPTSR, 0, 18})
	expect(28, 32, binary.BigEndian.AppendUint32(nil, reports[0].SSRC))
	expect(32, 36, []byte{0x40, 0, 0, 2})
	expect(52, 56, binary.BigEndian.AppendUint32(nil, reports[1].SSRC))
	expect(56, 60, []byte{0, 0xff, 0xff, 0xff})
	expect(76, 80, []byte{0x81, RTCPPTSDES, 0, 7})
	summary, ok := SummarizeRTCP(compound)
	if !ok || !reflect.DeepEqual(summary.PacketTypes, []uint8{RTCPPTSR, RTCPPTSDES}) || !reflect.DeepEqual(summary.ReferencedSSRCs, []uint32{reports[0].SSRC, reports[1].SSRC}) {
		t.Fatal(summary)
	}
}

func TestParsesNativeVideoProfileReportAndSDESLayouts(t *testing.T) {
	sender := uint32(0x1111_2222)
	target := uint32(0x3333_4444)
	sr := []byte{0x91, RTCPPTSR, 0, 18}
	sr = binary.BigEndian.AppendUint32(sr, sender)
	sr = append(sr, make([]byte, 20)...)
	sr = binary.BigEndian.AppendUint32(sr, target)
	sr = append(sr, 0x20, 0xff, 0xff, 0xfe)
	sr = binary.BigEndian.AppendUint32(sr, 0x0001_2345)
	sr = binary.BigEndian.AppendUint32(sr, 77)
	sr = binary.BigEndian.AppendUint32(sr, 0x5566_7788)
	sr = binary.BigEndian.AppendUint32(sr, 0x0000_8000)
	extension := make([]byte, whatsAppReceptionReportExtensionLen)
	for i := range extension {
		extension[i] = byte(i)
	}
	sr = append(sr, extension...)
	if len(sr) != 76 {
		t.Fatal(len(sr))
	}
	fullSDES := BuildSourceDescription(sender, cnameOf("00000@pj000000.org"))
	fullSDES[0] = 0x91
	full := append(append([]byte{}, sr...), fullSDES[:]...)
	if len(full) != 108 {
		t.Fatal(len(full))
	}
	summary, ok := SummarizeRTCP(full)
	if !ok {
		t.Fatal("native full-SDES compound")
	}
	if !reflect.DeepEqual(summary.PacketTypes, []uint8{RTCPPTSR, RTCPPTSDES}) ||
		!reflect.DeepEqual(summary.ReferencedSSRCs, []uint32{target}) ||
		!summary.UsesWhatsAppProfileExtension ||
		!reflect.DeepEqual(summary.SDESCNAMELengths, []int{WhatsAppRTCPCNAMELen}) {
		t.Fatal(summary)
	}
	wantBlock := []RTCPReportBlock{{
		SSRC: target, FractionLost: 0x20, CumulativeLost: -2, ExtendedHighestSequence: 0x0001_2345,
		Jitter: 77, LastSenderReport: 0x5566_7788, DelaySinceLastSenderReport: 0x0000_8000, ProfileExtension: extension,
	}}
	if !reflect.DeepEqual(summary.ReportBlocks, wantBlock) {
		t.Fatalf("%+v", summary.ReportBlocks)
	}
	emptySDES := BuildEmptySourceDescription(sender)
	emptySDES[0] = 0x91
	empty := append(sr, emptySDES[:]...)
	if len(empty) != 88 {
		t.Fatal(len(empty))
	}
	summary, ok = SummarizeRTCP(empty)
	if !ok || !reflect.DeepEqual(summary.PacketTypes, []uint8{RTCPPTSR, RTCPPTSDES}) || len(summary.SDESCNAMELengths) != 0 || !summary.UsesWhatsAppProfileExtension {
		t.Fatal(summary)
	}
}

func TestNativeVideoSenderReportMatchesProfileStructure(t *testing.T) {
	report := RTCPReceptionReport{SSRC: 0x3333_4444, FractionLost: 5, CumulativeLost: 2, ExtendedHighestSequence: 91, Jitter: 7, LastSenderReport: 8, DelaySinceLastSenderReport: 9, BytesReceived: 0x0008_1549, ReceiveRateBps: 758_055}
	compound := BuildWhatsAppSenderReportWithSDES(0x1111_2222, RTCPSenderStats{PacketsSent: 3, OctetsSent: 400, RTPTimestamp: 90_000}, 1_700_000_000_000, cnameOf("00000@pj000000.org"), &report, true)
	if len(compound) != 108 {
		t.Fatal(len(compound))
	}
	if !bytes.Equal(compound[:4], []byte{0x91, RTCPPTSR, 0, 18}) || !bytes.Equal(compound[28:32], binary.BigEndian.AppendUint32(nil, report.SSRC)) {
		t.Fatal("header")
	}
	extension := make([]byte, 24)
	binary.BigEndian.PutUint32(extension[0:], 0x0008_1549)
	binary.BigEndian.PutUint32(extension[20:], 758_055)
	if !bytes.Equal(compound[52:76], extension) || !bytes.Equal(compound[76:80], []byte{0x91, RTCPPTSDES, 0, 7}) {
		t.Fatal("extension")
	}
	summary, ok := SummarizeRTCP(compound)
	if !ok || !reflect.DeepEqual(summary.ReferencedSSRCs, []uint32{report.SSRC}) || !bytes.Equal(summary.ReportBlocks[0].ProfileExtension, extension) || !summary.UsesWhatsAppProfileExtension {
		t.Fatal(summary)
	}
}

func TestReceptionStatsReportTheBytesReceivedAndTheRateSinceTheLastReport(t *testing.T) {
	var reception RTPReceptionStats
	reception.Observe(0x1111, 1, 0, 1_000, 90_000)
	reception.CountPayload(0x1111, 800)
	first, ok := reception.Report(1_000)
	if !ok || first.BytesReceived != 800 || first.ReceiveRateBps != 0 {
		t.Fatal(first)
	}
	for sequence := uint16(2); sequence <= 101; sequence++ {
		reception.Observe(0x1111, sequence, 0, 1_000, 90_000)
		reception.CountPayload(0x1111, 1_000)
	}
	reception.CountPayload(0x2222, 50_000)
	second, ok := reception.Report(2_000)
	if !ok || second.BytesReceived != 100_800 || second.ReceiveRateBps != 800_000 {
		t.Fatal(second)
	}
}

func TestReceptionStatsTrackLossWrapLSRAndDLSR(t *testing.T) {
	var reception RTPReceptionStats
	reception.Observe(0x1234_5678, 65_534, 90_000, 1_000, 90_000)
	reception.Observe(0x1234_5678, 65_535, 95_400, 1_060, 90_000)
	reception.Observe(0x1234_5678, 1, 106_200, 1_180, 90_000)
	reception.ObserveSenderReport(0x1234_5678, 0x0102_0304, 0x5060_7080, 1_180)
	report, ok := reception.Report(1_680)
	if !ok {
		t.Fatal("observed RTP source")
	}
	want := RTCPReceptionReport{SSRC: 0x1234_5678, FractionLost: 64, CumulativeLost: 1, ExtendedHighestSequence: 0x0001_0001, LastSenderReport: 0x0304_5060, DelaySinceLastSenderReport: 32_768}
	if report != want {
		t.Fatalf("%+v", report)
	}
	next, _ := reception.Report(1_680)
	if next.FractionLost != 0 || next.CumulativeLost != 1 {
		t.Fatal(next)
	}
}

func TestParsesSenderReportNTPTimingFromCompound(t *testing.T) {
	report := BuildSenderReport(0x1234_5678, RTCPSenderStats{}, 1_700_000_000_250)
	ssrc, sec, frac, ok := ParseSenderReportTiming(report[:])
	if !ok || ssrc != 0x1234_5678 || sec != uint32(NTPUnixOffsetSecs+1_700_000_000) || frac != 1<<30 {
		t.Fatal(ssrc, sec, frac, ok)
	}
}

func TestRTCPClassification(t *testing.T) {
	k := kat.Load(t)
	sr := kat.Hex(t, k, "rtcp", "senderReport")
	if !IsRTCPPacket(sr) {
		t.Fatal("sr")
	}
	if pt, ok := RTCPPayloadType(sr); !ok || pt != 200 {
		t.Fatal(pt)
	}
	if IsRTCPPacket([]byte{0x80, 0xe1, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1}) {
		t.Fatal("video")
	}
	if IsRTCPPacket(kat.Hex(t, k, "rtp", "speechHeader16")) {
		t.Fatal("rtp")
	}
}

func TestSummarizesRRAndFeedbackTargets(t *testing.T) {
	sender, audio, video := uint32(0x1111_2222), uint32(0x3333_4444), uint32(0x5555_6666)
	compound := []byte{0x81, RTCPPTRR, 0, 7}
	compound = binary.BigEndian.AppendUint32(compound, sender)
	compound = binary.BigEndian.AppendUint32(compound, audio)
	compound = append(compound, make([]byte, 20)...)
	compound = append(compound, 0x81, RTCPPTPSFB, 0, 2)
	compound = binary.BigEndian.AppendUint32(compound, sender)
	compound = binary.BigEndian.AppendUint32(compound, video)
	summary, ok := SummarizeRTCP(compound)
	if !ok {
		t.Fatal("valid compound RTCP")
	}
	if !reflect.DeepEqual(summary.PacketTypes, []uint8{RTCPPTRR, RTCPPTPSFB}) || summary.SenderSSRC != sender || !reflect.DeepEqual(summary.ReferencedSSRCs, []uint32{audio, video}) {
		t.Fatal(summary)
	}
	want := []RTCPFeedback{{PacketType: RTCPPTPSFB, Fmt: 1, SenderSSRC: sender, MediaSSRC: video, FCI: []byte{}}}
	if !reflect.DeepEqual(summary.Feedback, want) || len(summary.SDESCNAMELengths) != 0 {
		t.Fatalf("%+v", summary.Feedback)
	}
}

func TestWhatsAppFeedbackProfileBitIsNotPartOfFmt(t *testing.T) {
	pli := []byte{0x91, RTCPPTPSFB, 0, 2}
	pli = binary.BigEndian.AppendUint32(pli, 0x1111_2222)
	pli = binary.BigEndian.AppendUint32(pli, 0x5555_6666)
	summary, ok := SummarizeRTCP(pli)
	if !ok || !summary.UsesWhatsAppProfileExtension || summary.Feedback[0].Fmt != 1 || !reflect.DeepEqual(summary.ReferencedSSRCs, []uint32{0x5555_6666}) {
		t.Fatal(summary)
	}
}

func TestPictureLossIndicationsMatchTheWireLayout(t *testing.T) {
	sender, video := uint32(0x1111_2222), uint32(0x5555_6666)
	plain := BuildPictureLossIndication(sender, video)
	if !bytes.Equal(plain[:4], []byte{0x81, RTCPPTPSFB, 0, 2}) ||
		binary.BigEndian.Uint32(plain[4:]) != sender ||
		binary.BigEndian.Uint32(plain[8:]) != video {
		t.Fatal(plain)
	}
	if BuildWhatsAppPictureLossIndication(sender, video, false) != plain {
		t.Fatal("off the profile, the WhatsApp spelling is the RFC one")
	}
	profile := BuildWhatsAppPictureLossIndication(sender, video, true)
	if profile[0] != 0x91 || !bytes.Equal(profile[1:], plain[1:]) {
		t.Fatal(profile)
	}
	for _, packet := range [][12]byte{plain, profile} {
		summary, ok := SummarizeRTCP(packet[:])
		if !ok || summary.Feedback[0].Fmt != 1 || summary.Feedback[0].MediaSSRC != video || len(summary.Feedback[0].FCI) != 0 || !reflect.DeepEqual(summary.ReferencedSSRCs, []uint32{video}) {
			t.Fatal(summary)
		}
	}
	if s, _ := SummarizeRTCP(profile[:]); !s.UsesWhatsAppProfileExtension {
		t.Fatal("profile bit")
	}
	if s, _ := SummarizeRTCP(plain[:]); s.UsesWhatsAppProfileExtension {
		t.Fatal("plain bit")
	}
}

func TestSummarizesFIRTargetFromFeedbackControlInformation(t *testing.T) {
	sender, video := uint32(0x1111_2222), uint32(0x5555_6666)
	fir := []byte{0x84, RTCPPTPSFB, 0, 4}
	fir = binary.BigEndian.AppendUint32(fir, sender)
	fir = binary.BigEndian.AppendUint32(fir, 0)
	fir = binary.BigEndian.AppendUint32(fir, video)
	fir = append(fir, 7, 0, 0, 0)
	summary, ok := SummarizeRTCP(fir)
	if !ok || !reflect.DeepEqual(summary.ReferencedSSRCs, []uint32{video}) {
		t.Fatal(summary)
	}
	want := []RTCPFeedback{{PacketType: RTCPPTPSFB, Fmt: 4, SenderSSRC: sender, MediaSSRC: 0, FCI: append(binary.BigEndian.AppendUint32(nil, video), 7, 0, 0, 0)}}
	if !reflect.DeepEqual(summary.Feedback, want) {
		t.Fatalf("%+v", summary.Feedback)
	}
}

func TestMalformedCompoundRTCPIsRejected(t *testing.T) {
	if _, ok := SummarizeRTCP([]byte{0x80, RTCPPTRR, 0, 7, 0, 0, 0, 1}); ok {
		t.Fatal("accepted")
	}
}

func TestMalformedSDESIsRejected(t *testing.T) {
	sdes := BuildSourceDescription(1, cnameOf("00000@pj000000.org"))
	sdes[len(sdes)-1] = 1
	if _, ok := SummarizeRTCP(sdes[:]); ok {
		t.Fatal("accepted")
	}
}
