package stats

import (
	"math"
	"testing"
)

func armed(now Millis) *AudioHealthWatch {
	w := NewAudioHealthWatch()
	w.MediaStarted(now)
	return w
}

func expectNone(t *testing.T, w *AudioHealthWatch, now Millis, s *MediaStats, msg string) {
	t.Helper()
	if a, ok := w.Poll(now, s); ok {
		t.Fatalf("%s: unexpected alarm %+v", msg, a)
	}
}

func expectAlarm(t *testing.T, w *AudioHealthWatch, now Millis, s *MediaStats, kind AudioHealthAlarmKind) AudioHealthAlarm {
	t.Helper()
	a, ok := w.Poll(now, s)
	if !ok {
		t.Fatalf("expected alarm at %d", now)
	}
	if a.Kind != kind {
		t.Fatalf("expected kind %d, got %+v", kind, a)
	}
	return a
}

func TestADisarmedWatchNeverAlarms(t *testing.T) {
	w := NewAudioHealthWatch()
	if w.Deadline() != Never {
		t.Fatal("deadline")
	}
	expectNone(t, w, 1_000_000, &MediaStats{}, "disarmed")
}

func TestNoRTPAtAllStallsOnce(t *testing.T) {
	w := armed(0)
	s := MediaStats{}
	expectNone(t, w, 1_000, &s, "under the stall deadline")
	a := expectAlarm(t, w, 3_500, &s, AlarmStalled)
	if a.SilentForMS != 3_500 {
		t.Fatalf("silent_for_ms %d", a.SilentForMS)
	}
	expectNone(t, w, 9_000, &s, "reported exactly once")
}

func TestReceptionThatStopsMidCallStallsToo(t *testing.T) {
	w := armed(0)
	s := MediaStats{}
	for range 40 {
		w.OnRTP(2_000)
		w.OnAudioProduced()
		s.RTPReceived++
		s.AudioFramesDecoded++
	}
	expectNone(t, w, 2_100, &s, "healthy")
	expectNone(t, w, 4_500, &s, "under the stall threshold")
	a := expectAlarm(t, w, 5_200, &s, AlarmStalled)
	if a.SilentForMS != 3_200 {
		t.Fatalf("measured from the last packet, got %d", a.SilentForMS)
	}
	expectNone(t, w, 6_000, &s, "reported once per stall")
	for range 40 {
		w.OnRTP(7_000)
		w.OnAudioProduced()
		s.RTPReceived++
		s.AudioFramesDecoded++
	}
	expectNone(t, w, 7_100, &s, "recovered")
	expectAlarm(t, w, 10_500, &s, AlarmStalled)
}

func TestPacketsArrivingWithNoAudioOutAlarmsAndRepeatsOnCadence(t *testing.T) {
	w := armed(0)
	s := MediaStats{}
	feed := func(n int, at Millis) {
		for range n {
			w.OnRTP(at)
			s.RTPReceived = SatAdd32(s.RTPReceived, 1)
		}
	}
	feed(40, 2_100)
	s.MLowOffPointDropped = 40
	a := expectAlarm(t, w, 2_100, &s, AlarmSilent)
	if a.RTPReceived != 40 || a.FramesProduced != 0 {
		t.Fatalf("got %+v", a)
	}
	if a.DominantReason != CodecRejectingFrames {
		t.Fatalf("reason %v", a.DominantReason)
	}
	feed(40, 4_500)
	expectNone(t, w, 4_500, &s, "inside the realarm window")
	feed(40, 13_000)
	r := expectAlarm(t, w, 13_000, &s, AlarmSilent)
	if r.SilentForMS < 10_000 {
		t.Fatalf("silent_for_ms is monotonic across repeats, got %d", r.SilentForMS)
	}
}

func TestOneDecodedFrameClearsTheRun(t *testing.T) {
	w := armed(0)
	s := MediaStats{}
	for range 40 {
		w.OnRTP(2_100)
		s.RTPReceived++
	}
	w.OnAudioProduced()
	s.AudioFramesDecoded = 1
	expectNone(t, w, 2_100, &s, "audio came out")
}

func TestTooFewPacketsInTheWindowIsJitterNotADiagnosis(t *testing.T) {
	w := armed(0)
	s := MediaStats{}
	for range SilentWindowMinPackets - 1 {
		w.OnRTP(2_100)
		s.RTPReceived++
	}
	expectNone(t, w, 2_100, &s, "jitter")
}

func TestA120msStreamStillReachesTheWindowMinimum(t *testing.T) {
	w := armed(0)
	s := MediaStats{}
	for range 16 {
		w.OnRTP(2_100)
		s.RTPReceived++
	}
	s.AudioFramesConcealed = 16
	a := expectAlarm(t, w, 2_100, &s, AlarmSilent)
	if a.DominantReason != CodecRejectingFrames {
		t.Fatalf("got %+v", a)
	}
}

func TestTheReasonFollowsTheWindowThatAlarmedNotTheWholeCall(t *testing.T) {
	w := armed(0)
	s := MediaStats{}
	for range 40 {
		w.OnRTP(2_100)
		s.RTPReceived++
	}
	s.AudioFramesConcealed = 40
	first := expectAlarm(t, w, 2_100, &s, AlarmSilent)
	if first.DominantReason != CodecRejectingFrames {
		t.Fatalf("got %+v", first)
	}
	for range 40 {
		w.OnRTP(4_200)
		w.OnAudioProduced()
		s.RTPReceived++
		s.AudioFramesDecoded++
	}
	expectNone(t, w, 4_200, &s, "audio came out")
	for range 40 {
		w.OnRTP(6_300)
		s.SRTPUnprotectFailed++
	}
	second := expectAlarm(t, w, 6_300, &s, AlarmSilent)
	if second.DominantReason != AuthenticationFailing {
		t.Fatalf("the reason must describe this window, got %v", second.DominantReason)
	}
}

func TestOneAuthenticatedPacketDoesNotMakeAWindowOfFailingTagsACodecFault(t *testing.T) {
	mostlyFailing := MediaStats{RTPReceived: 1, SRTPUnprotectFailed: 40, AudioFramesConcealed: 1}
	if got := dominantReason(&mostlyFailing); got != AuthenticationFailing {
		t.Fatalf("got %v", got)
	}
	mostlyFine := MediaStats{RTPReceived: 40, SRTPUnprotectFailed: 1, AudioFramesConcealed: 40}
	if got := dominantReason(&mostlyFine); got != CodecRejectingFrames {
		t.Fatalf("got %v", got)
	}
	mostlyWrongProfile := MediaStats{RTPReceived: 1, RTPPayloadTypeUnexpected: 40, AudioFramesConcealed: 1}
	if got := dominantReason(&mostlyWrongProfile); got != UnexpectedPayloadType {
		t.Fatalf("got %v", got)
	}
}

func TestAMissingDecoderOutranksEverythingItCauses(t *testing.T) {
	s := MediaStats{RTPReceived: 100, AudioFramesWithoutDecoder: 100, AudioFramesConcealed: 100, MLowOffPointDropped: 100}
	if got := dominantReason(&s); got != NoDecoderForNegotiatedCodec {
		t.Fatalf("got %v", got)
	}
}

func TestAnOutboundEncodeGapIsNotAnInboundSilenceReason(t *testing.T) {
	s := MediaStats{RTPReceived: 100, AudioFramesDecoded: 100, OutboundFramesWithoutEncoder: 100}
	if got := dominantReason(&s); got == NoDecoderForNegotiatedCodec {
		t.Fatalf("got %v", got)
	}
}

func TestFailingTagsOutrankACodecExplanation(t *testing.T) {
	s := MediaStats{SRTPUnprotectFailed: 120, MLowOffPointDropped: 5}
	if got := dominantReason(&s); got != AuthenticationFailing {
		t.Fatalf("got %v", got)
	}
}

func TestSFrameDecryptFailureIsAnAuthenticationFailure(t *testing.T) {
	s := MediaStats{RTPReceived: 40, SFrameDecryptFailed: 1, AudioFramesConcealed: 40}
	if got := dominantReason(&s); got != AuthenticationFailing {
		t.Fatalf("got %v", got)
	}
}

func TestAnUnexpectedPayloadTypeIsNamedWhenNothingAuthenticates(t *testing.T) {
	s := MediaStats{RTPPayloadTypeUnexpected: 200}
	if got := dominantReason(&s); got != UnexpectedPayloadType {
		t.Fatalf("got %v", got)
	}
}

func TestFlappingOutranksFrameRejection(t *testing.T) {
	s := MediaStats{RTPReceived: 50, CodecSwitches: CodecFlapLimit, AudioFramesConcealed: 50}
	if got := dominantReason(&s); got != CodecFlapping {
		t.Fatalf("got %v", got)
	}
}

func TestNothingMovedIsUnknown(t *testing.T) {
	s := MediaStats{RTPReceived: 50}
	if got := dominantReason(&s); got != SilenceUnknown {
		t.Fatalf("got %v", got)
	}
}

func TestAudioProducedCoversEveryWayAudioReachesAConsumer(t *testing.T) {
	if got := (MediaStats{AudioFramesDecoded: 7}).AudioProduced(); got != 7 {
		t.Fatal(got)
	}
	if got := (MediaStats{AudioFramesDelivered: 9}).AudioProduced(); got != 9 {
		t.Fatal(got)
	}
	if got := (MediaStats{ForeignFramesDecoded: 4}).AudioProduced(); got != 4 {
		t.Fatal(got)
	}
	if got := (MediaStats{AudioFramesDecoded: math.MaxUint32, ForeignFramesDecoded: 4}).AudioProduced(); got != math.MaxUint32 {
		t.Fatal(got)
	}
}

func TestASaturatedArrivalCountStillReportsTheCallAsSilent(t *testing.T) {
	w := armed(0)
	w.windowRTP = math.MaxUint32
	w.totalArrivals = math.MaxUint32
	w.OnRTP(2_100)
	if w.windowRTP != math.MaxUint32 {
		t.Fatal("pinned, not wrapped")
	}
	s := MediaStats{RTPReceived: math.MaxUint32, MLowOffPointDropped: 1}
	expectAlarm(t, w, 2_100, &s, AlarmSilent)
}

func TestWindowDeltaKeepsCallWideFields(t *testing.T) {
	now := MediaStats{RTPReceived: 10, CodecSwitches: 5, LastUnexpectedPayloadType: 99, VideoFECBytesSent: 100}
	then := MediaStats{RTPReceived: 20, CodecSwitches: 3, LastUnexpectedPayloadType: 7, VideoFECBytesSent: 40}
	d := windowDelta(&now, &then)
	if d.RTPReceived != 0 || d.CodecSwitches != 5 || d.LastUnexpectedPayloadType != 99 || d.VideoFECBytesSent != 60 {
		t.Fatalf("got %+v", d)
	}
}

func TestMediaStartedIsIdempotent(t *testing.T) {
	w := armed(100)
	w.MediaStarted(5_000)
	if w.Deadline() != 600 {
		t.Fatalf("deadline %d", w.Deadline())
	}
}
