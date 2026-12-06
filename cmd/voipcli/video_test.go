package main

import (
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func valueAfter(t *testing.T, args []string, option string) string {
	t.Helper()
	index := slices.Index(args, option)
	if index < 0 || index+1 >= len(args) {
		t.Fatalf("option %s missing from %v", option, args)
	}
	return args[index+1]
}

func TestNALDiagnosticsReportParameterSets(t *testing.T) {
	au := slices.Concat(
		[]byte{0, 0, 0, 1, 0x69, 0xf0},
		[]byte{0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x1f},
		[]byte{0, 0, 0, 1, 0x68, 0xce, 0x06, 0xe2},
		[]byte{0, 0, 0, 1, 0x65, 1, 2, 3},
	)
	if got := auNALTypes(au); !slices.Equal(got, []byte{9, 7, 8, 5}) {
		t.Fatalf("nal types = %v", got)
	}
	summary, ok := parameterSetSummary(au)
	if !ok || summary != "codec=avc1.42c01f SPS=6742c01f PPS=68ce06e2" {
		t.Fatalf("summary = %q %v", summary, ok)
	}
}

func TestVideoSourceOpensOnlyOnADecodableIDR(t *testing.T) {
	delta := []byte{0, 0, 0, 1, 0x41, 1, 2, 3}
	idr := []byte{0, 0, 0, 1, 0x65, 1, 2, 3}
	var gate firstIDRGate
	if gate.admit(delta) || gate.isOpen() {
		t.Fatal("a delta frame must not open the gate")
	}
	if !gate.admit(idr) || !gate.isOpen() {
		t.Fatal("an IDR opens the gate")
	}
	if !gate.admit(delta) {
		t.Fatal("an open gate admits deltas")
	}
}

func TestWhatsAppHDQualityMatchesReferenceCapture(t *testing.T) {
	quality := whatsappHD()
	if quality != (videoQuality{width: 1280, height: 720, fps: 20, bitrateKbps: 1980}) {
		t.Fatalf("quality = %+v", quality)
	}
	if quality.timestampStride() != 4500 {
		t.Fatalf("stride = %d", quality.timestampStride())
	}
	if _, err := newVideoQuality(1280, 720, 30, 2000); err != nil {
		t.Fatal(err)
	}
	for _, q := range [][4]uint32{{1920, 1080, 20, 2000}, {1280, 720, 29, 2000}, {1279, 720, 20, 2000}} {
		if _, err := newVideoQuality(q[0], q[1], q[2], q[3]); err == nil {
			t.Fatalf("%v must be rejected", q)
		}
	}
}

func TestEncoderBoundsCameraBurstsWithWhatsAppHDCadence(t *testing.T) {
	args := encoderArgs(whatsappHD())
	filter := valueAfter(t, args, "-vf")
	for _, part := range []string{"scale=1280:720", "pad=1280:720", "setsar=1", "fps=20", "format=yuv420p", "out_range=tv", "setparams=range=limited", "color_primaries=unknown"} {
		if !strings.Contains(filter, part) {
			t.Fatalf("filter %q lacks %q", filter, part)
		}
	}
	want := map[string]string{
		"-profile:v":   "baseline",
		"-level:v":     "3.1",
		"-preset":      "veryfast",
		"-tune":        "zerolatency",
		"-r":           "20",
		"-g":           "60",
		"-b:v":         "1980k",
		"-maxrate":     "1980k",
		"-bufsize":     "495k",
		"-x264-params": "repeat-headers=1:sliced-threads=0:threads=1",
	}
	for option, value := range want {
		if got := valueAfter(t, args, option); got != value {
			t.Fatalf("%s = %q want %q", option, got, value)
		}
	}
}

func TestInputGeometryFollowsQuality(t *testing.T) {
	quality, err := newVideoQuality(640, 360, 20, 750)
	if err != nil {
		t.Fatal(err)
	}
	testsrc, err := inputArgs(videoInput{kind: videoInputTestSrc}, quality, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := valueAfter(t, testsrc, "-i"); got != "testsrc2=size=640x360:rate=20" {
		t.Fatalf("testsrc = %q", got)
	}
	mediaArgs, err := inputArgs(videoInput{kind: videoInputMedia, path: "clip.mp4"}, quality, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := valueAfter(t, mediaArgs, "-i"); got != "clip.mp4" {
		t.Fatalf("media = %q", got)
	}
	if slices.Contains(mediaArgs, "-vf") {
		t.Fatal("input args carry no filter")
	}
}

func TestParsesAndSelectsExactCompressedCameraMode(t *testing.T) {
	output := "[in#0] Compressed:       mjpeg :          Motion-JPEG : 1920x1080 1280x720 640x480\n" +
		"[in#0] Raw       :     yuyv422 :           YUYV 4:2:2 : 640x480 640x360\n"
	modes := parseCameraModes(output)
	if len(modes) != 5 {
		t.Fatalf("modes = %v", modes)
	}
	quality := whatsappHD()
	mode, ok := chooseCameraMode(modes, quality)
	if !ok || mode != (cameraMode{inputFormat: "mjpeg", width: 1280, height: 720, compressed: true}) {
		t.Fatalf("mode = %+v", mode)
	}
	args, err := inputArgs(videoInput{kind: videoInputWebcam, device: "/dev/video9", hasDevice: true}, quality, &mode)
	if runtime.GOOS == "linux" {
		if err != nil {
			t.Fatal(err)
		}
		if valueAfter(t, args, "-input_format") != "mjpeg" || valueAfter(t, args, "-video_size") != "1280x720" || valueAfter(t, args, "-i") != "/dev/video9" {
			t.Fatalf("args = %v", args)
		}
	}
}

func TestCameraModeSelectionPrefersSameAspectBeforeUpscaling(t *testing.T) {
	modes := []cameraMode{
		{inputFormat: "mjpeg", width: 1920, height: 1080, compressed: true},
		{inputFormat: "yuyv422", width: 640, height: 480},
	}
	mode, ok := chooseCameraMode(modes, whatsappHD())
	if !ok || mode.width != 1920 || mode.height != 1080 {
		t.Fatalf("mode = %+v", mode)
	}
}

func TestFFplayUsesArrivalTimestampsAndBoundedLowLatencyFlags(t *testing.T) {
	args := ffplayArgs("test", 15, 0)
	want := map[string]string{
		"-framerate":                   "15",
		"-use_wallclock_as_timestamps": "1",
		"-fflags":                      "nobuffer",
		"-flags":                       "low_delay",
		"-avioflags":                   "direct",
		"-max_delay":                   "0",
		"-fpsprobesize":                "0",
	}
	for option, value := range want {
		if got := valueAfter(t, args, option); got != value {
			t.Fatalf("%s = %q want %q", option, got, value)
		}
	}
	if !slices.Contains(args, "-framedrop") || slices.Contains(args, "-infbuf") || slices.Contains(args, "-vf") {
		t.Fatalf("args = %v", args)
	}
	if slices.Index(args, "-framerate") >= slices.Index(args, "-i") {
		t.Fatal("-framerate must precede -i")
	}
}

func TestFFplayUndoesWhatsAppDeviceOrientation(t *testing.T) {
	cases := map[uint8]string{0: "", 1: "transpose=cclock", 2: "hflip,vflip", 3: "transpose=clock", 5: "transpose=cclock"}
	for orientation, want := range cases {
		got, ok := orientationFilter(orientation)
		if got != want || ok != (want != "") {
			t.Fatalf("%d: %q %v", orientation, got, ok)
		}
	}
	args := ffplayArgs("test", 15, 1)
	if valueAfter(t, args, "-vf") != "transpose=cclock" || slices.Index(args, "-vf") >= slices.Index(args, "-i") {
		t.Fatalf("args = %v", args)
	}
}

func TestParsesCaseInsensitiveVideoSize(t *testing.T) {
	if w, h, err := parseVideoSize("1280x720"); err != nil || w != 1280 || h != 720 {
		t.Fatalf("%d %d %v", w, h, err)
	}
	if w, h, err := parseVideoSize("640X480"); err != nil || w != 640 || h != 480 {
		t.Fatalf("%d %d %v", w, h, err)
	}
	if _, _, err := parseVideoSize("1280:720"); err == nil {
		t.Fatal("a colon separator must fail")
	}
}

func TestVideoOptsFromEnv(t *testing.T) {
	env := func(values map[string]string) func(string) (string, bool) {
		return func(key string) (string, bool) {
			v, ok := values[key]
			return v, ok
		}
	}
	exists := func(path string) bool { return path == "clip.mp4" }
	opts, err := videoOptsFromEnv(env(nil), exists)
	if err != nil || opts.input != (videoInput{kind: videoInputWebcam}) || opts.sink != videoSinkWindow || opts.quality != whatsappHD() || opts.sinkFPS != 15 {
		t.Fatalf("defaults = %+v %v", opts, err)
	}
	inputs := map[string]videoInput{
		"testsrc":          {kind: videoInputTestSrc},
		"/dev/video2":      {kind: videoInputWebcam, device: "/dev/video2", hasDevice: true},
		"rtsp://cam/feed":  {kind: videoInputMedia, path: "rtsp://cam/feed"},
		"clip.mp4":         {kind: videoInputMedia, path: "clip.mp4"},
		"FaceTime HD Cam":  {kind: videoInputWebcam, device: "FaceTime HD Cam", hasDevice: true},
		"TESTSRC":          {kind: videoInputWebcam, device: "TESTSRC", hasDevice: true},
		"":                 {kind: videoInputWebcam, device: "", hasDevice: true},
		"/dev/missing.mp4": {kind: videoInputWebcam, device: "/dev/missing.mp4", hasDevice: true},
	}
	for value, want := range inputs {
		opts, err := videoOptsFromEnv(env(map[string]string{"WA_VIDEO_INPUT": value}), exists)
		if err != nil || opts.input != want {
			t.Fatalf("%q: %+v %v", value, opts.input, err)
		}
	}
	sinks := map[string]videoSinkMode{"file": videoSinkFile, "none": videoSinkNone, "window": videoSinkWindow, "FILE": videoSinkWindow}
	for value, want := range sinks {
		opts, err := videoOptsFromEnv(env(map[string]string{"WA_VIDEO_SINK": value}), exists)
		if err != nil || opts.sink != want {
			t.Fatalf("%q: %v %v", value, opts.sink, err)
		}
	}
	opts, err = videoOptsFromEnv(env(map[string]string{"WA_VIDEO_SIZE": "640x360", "WA_VIDEO_FPS": "15", "WA_VIDEO_BITRATE_KBPS": "+750", "WA_VIDEO_SINK_FPS": "30"}), exists)
	if err != nil || opts.quality != (videoQuality{width: 640, height: 360, fps: 15, bitrateKbps: 750}) || opts.sinkFPS != 30 {
		t.Fatalf("overrides = %+v %v", opts, err)
	}
	failures := map[string]string{
		"WA_VIDEO_SIZE":         "WA_VIDEO_SIZE must use WIDTHxHEIGHT, for example 1280x720",
		"WA_VIDEO_FPS":          "WA_VIDEO_FPS must be an integer",
		"WA_VIDEO_BITRATE_KBPS": "WA_VIDEO_BITRATE_KBPS must be an integer",
		"WA_VIDEO_SINK_FPS":     "WA_VIDEO_SINK_FPS must be an integer",
	}
	for key, prefix := range failures {
		_, err := videoOptsFromEnv(env(map[string]string{key: "bogus"}), exists)
		if err == nil || !strings.HasPrefix(err.Error(), prefix) {
			t.Fatalf("%s: %v", key, err)
		}
	}
	if _, err := videoOptsFromEnv(env(map[string]string{"WA_VIDEO_SINK_FPS": "0"}), exists); err == nil || err.Error() != "WA_VIDEO_SINK_FPS must be in the range 1..=60" {
		t.Fatalf("sink fps = %v", err)
	}
	if _, err := videoOptsFromEnv(env(map[string]string{"WA_VIDEO_FPS": "-5"}), exists); err == nil {
		t.Fatal("a negative fps is not an integer")
	}
}

func TestVBVBufferRoundsUp(t *testing.T) {
	if got := (videoQuality{bitrateKbps: 1001}).vbvBufferKbits(); got != 251 {
		t.Fatalf("vbv = %d", got)
	}
}

type countingRequester struct{ calls int }

func (c *countingRequester) RequestPeerKeyframe(engine.MediaKeyframeUrgency) { c.calls++ }

func TestDeferredKeyframeRecoveryIsANoOpUntilTheHandleExists(t *testing.T) {
	hook, slot := deferredKeyframeRecovery()
	hook()
	first := &countingRequester{}
	slot.set(first)
	slot.set(&countingRequester{})
	hook()
	if first.calls != 1 {
		t.Fatalf("calls = %d", first.calls)
	}
	direct := &countingRequester{}
	keyframeRecovery(direct)()
	if direct.calls != 1 {
		t.Fatal("keyframe recovery asks the handle")
	}
}

func TestRTCPDiagnosticsFormatLikeTheReference(t *testing.T) {
	blocks := formatReportBlocks([]media.RTCPReportBlock{{SSRC: 0x1234, FractionLost: 2, CumulativeLost: 3, ExtendedHighestSequence: 4, Jitter: 5, LastSenderReport: 0xabcd, DelaySinceLastSenderReport: 6, ProfileExtension: []byte{1, 2}}})
	if blocks != "0x00001234:loss=2/3 highest=4 jitter=5 lsr=0x0000abcd dlsr=6 ext=2B" {
		t.Fatalf("blocks = %q", blocks)
	}
	feedback := []media.RTCPFeedback{{PacketType: 206, Fmt: 1, SenderSSRC: 1, MediaSSRC: 2, FCI: []byte{0xab}}, {PacketType: 205, Fmt: 1}, {PacketType: 206, Fmt: 9}}
	if got := formatFeedback(feedback); got != "PLI:sender=0x00000001/media=0x00000002/fci=1B:ab,NACK:sender=0x00000000/media=0x00000000/fci=0B:,unknown:sender=0x00000000/media=0x00000000/fci=0B:" {
		t.Fatalf("feedback = %q", got)
	}
	if !requestsKeyframe(feedback) || requestsKeyframe(feedback[1:]) {
		t.Fatal("PLI/FIR request a keyframe")
	}
	if hexList([]uint32{0x10, 0xff}) != "[10, ff]" {
		t.Fatal(hexList([]uint32{0x10, 0xff}))
	}
}

func TestOfferMustCarryTheSelectedSignalingRate(t *testing.T) {
	if !offerCarriesRate(nil, 16_000) {
		t.Fatal("an offer without audio codecs is accepted")
	}
	if !offerCarriesRate([]signaling.CallAudioCodec{{Enc: "OPUS", Rate: 16_000}}, 16_000) {
		t.Fatal("matching opus rate")
	}
	if offerCarriesRate([]signaling.CallAudioCodec{{Enc: "opus", Rate: 8_000}}, 16_000) {
		t.Fatal("mismatched rate")
	}
}

func TestPeerVideoRequestBookkeeping(t *testing.T) {
	state := newCallState()
	request := engine.MediaVideoUpgradeToken{Generation: 1, Epoch: 2}
	state.markVideo("CALL", &videoUI{kind: videoUIPendingPeerRequest, request: request})
	state.activatePeerVideoRequest("CALL", engine.MediaVideoUpgradeToken{Generation: 1, Epoch: 3})
	if state.videoUI["CALL"].kind != videoUIPendingPeerRequest {
		t.Fatal("a stale request must not activate video")
	}
	state.activatePeerVideoRequest("CALL", request)
	if state.videoUI["CALL"].kind != videoUIActive {
		t.Fatal("the matching request activates video")
	}
	state.clearPendingPeerVideo("CALL")
	if _, ok := state.videoUI["CALL"]; !ok {
		t.Fatal("active video is not a pending request")
	}
	state.markVideo("CALL", &videoUI{kind: videoUIPendingPeerRequest, request: request})
	state.clearPendingPeerVideo("CALL")
	if _, ok := state.videoUI["CALL"]; ok {
		t.Fatal("a pending request is cleared")
	}
}

func TestVideoEndpointsAreReplacedAndStopped(t *testing.T) {
	state := newCallState()
	stopped := 0
	state.replaceVideoEndpoints("CALL", func() { stopped++ })
	state.replaceVideoEndpoints("CALL", func() { stopped += 10 })
	if stopped != 1 {
		t.Fatalf("stopped = %d", stopped)
	}
	state.replaceVideoEndpoints("CALL", nil)
	if stopped != 11 || len(state.videoEndpoints) != 0 {
		t.Fatalf("stopped = %d", stopped)
	}
}

func TestVideoSourceReaderSignalsReadinessOnTheFirstIDR(t *testing.T) {
	stream := slices.Concat(
		[]byte{0, 0, 0, 1, 0x09, 0xf0},
		[]byte{0, 0, 0, 1, 0x41, 0x80, 1},
		[]byte{0, 0, 0, 1, 0x09, 0xf0},
		[]byte{0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x1f},
		[]byte{0, 0, 0, 1, 0x68, 0xce, 0x06, 0xe2},
		[]byte{0, 0, 0, 1, 0x65, 0x88, 1},
		[]byte{0, 0, 0, 1, 0x09, 0xf0},
		[]byte{0, 0, 0, 1, 0x41, 0x80, 2},
	)
	frames := engine.NewBoundedMailbox[[]byte](sourceChannelCap)
	ready := make(chan error, 1)
	runVideoSourceReader(strings.NewReader(string(stream)), frames, ready)
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("no readiness")
	}
	first, err := frames.TryRecv()
	if err != nil || !slices.Contains(auNALTypes(first), 5) {
		t.Fatalf("first queued AU = %v %v", auNALTypes(first), err)
	}
	if frames.Len() != 1 {
		t.Fatalf("queued = %d", frames.Len()+1)
	}
}

func TestVideoSourceReaderReportsAnEncoderWithoutIDR(t *testing.T) {
	frames := engine.NewBoundedMailbox[[]byte](sourceChannelCap)
	ready := make(chan error, 1)
	runVideoSourceReader(strings.NewReader(string([]byte{0, 0, 0, 1, 0x41, 0x80, 1})), frames, ready)
	err := <-ready
	if err == nil || err.Error() != "encoder ended before its first IDR" {
		t.Fatalf("err = %v", err)
	}
	if !errors.Is(func() error { _, err := frames.TryRecv(); return err }(), engine.ErrMailboxEmpty) {
		t.Fatal("nothing is queued before the first IDR")
	}
}
