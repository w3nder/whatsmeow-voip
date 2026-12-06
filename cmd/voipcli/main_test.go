package main

import (
	"bytes"
	"context"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/types"

	voip "github.com/w3nder/whatsmeow-voip"
	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
)

func argv(parts ...string) []string {
	return append([]string{"voipcli"}, parts...)
}

func TestListenVideoImpliesAccept(t *testing.T) {
	if got := parseCLI(argv("listen", "--video")); got != (cliCommand{kind: cliListen, accept: true, video: true}) {
		t.Fatalf("got %+v", got)
	}
}

func TestListenModes(t *testing.T) {
	cases := []struct {
		args []string
		want cliCommand
	}{
		{argv("listen"), cliCommand{kind: cliListen}},
		{argv("listen", "accept"), cliCommand{kind: cliListen, accept: true}},
		{argv("listen", "accept", "--video"), cliCommand{kind: cliListen, accept: true, video: true}},
		{argv("--video", "listen", "accept"), cliCommand{kind: cliListen, accept: true, video: true}},
	}
	for _, c := range cases {
		if got := parseCLI(c.args); got != c.want {
			t.Fatalf("%v: got %+v want %+v", c.args, got, c.want)
		}
	}
}

func TestLoopbackAndCallAndUsage(t *testing.T) {
	cases := []struct {
		args []string
		want cliCommand
	}{
		{argv("loopback"), cliCommand{kind: cliLoopback}},
		{argv("loopback", "--video"), cliCommand{kind: cliLoopback, video: true}},
		{argv("call", "123@lid", "--video"), cliCommand{kind: cliCall, jid: "123@lid", video: true}},
		{argv("call"), cliCommand{kind: cliUsage}},
		{argv("bogus"), cliCommand{kind: cliUsage}},
		{argv(), cliCommand{kind: cliUsage}},
	}
	for _, c := range cases {
		if got := parseCLI(c.args); got != c.want {
			t.Fatalf("%v: got %+v want %+v", c.args, got, c.want)
		}
	}
}

func TestWarnsWhenVideoInputCannotBeUsed(t *testing.T) {
	loopback := parseCLI(argv("loopback"))
	rejecting := parseCLI(argv("listen"))
	accepting := parseCLI(argv("listen", "accept"))
	calling := parseCLI(argv("call", "15550001111@lid"))
	video := parseCLI(argv("listen", "accept", "--video"))
	if !videoSourceIsIgnored(loopback, true) || !videoSourceIsIgnored(rejecting, true) {
		t.Fatal("loopback and rejecting listeners ignore video input")
	}
	if videoSourceIsIgnored(accepting, true) || videoSourceIsIgnored(calling, true) || videoSourceIsIgnored(loopback, false) || videoSourceIsIgnored(video, true) || videoSourceIsIgnored(cliCommand{kind: cliUsage}, true) {
		t.Fatal("unexpected warning")
	}
}

func TestPeerTerminateTombstonesInProgressMediaStartup(t *testing.T) {
	state := newCallState()
	state.beginCallStartup("CALL-ID-STARTING")
	state.recordPeerTerminate("CALL-ID-STARTING")
	if !state.peerTerminatedDuringStartup("CALL-ID-STARTING") {
		t.Fatal("tombstone expected")
	}
	if !state.completeCallStartup("CALL-ID-STARTING") {
		t.Fatal("completion reports the tombstone")
	}
	if len(state.starting) != 0 || len(state.terminatedDuringStartup) != 0 {
		t.Fatal("startup bookkeeping must be cleared")
	}
}

func TestOnlyLocalPreFacadeFailuresNeedRejectCleanup(t *testing.T) {
	if !shouldRejectFailedMediaStart(stageLocalPreparation, false) {
		t.Fatal("local failure before the peer ended rejects")
	}
	if shouldRejectFailedMediaStart(stageLocalPreparation, true) || shouldRejectFailedMediaStart(stageFacade, false) {
		t.Fatal("no reject otherwise")
	}
}

func TestStdinUIOrderTracksTheMostRecentCall(t *testing.T) {
	var order []string
	order = markCallMostRecent(order, "CALL-A")
	order = markCallMostRecent(order, "CALL-B")
	order = markCallMostRecent(order, "CALL-A")
	if !reflect.DeepEqual(order, []string{"CALL-B", "CALL-A"}) {
		t.Fatalf("order = %v", order)
	}
}

func TestAudioModeFromEnv(t *testing.T) {
	env := func(values map[string]string) func(string) (string, bool) {
		return func(key string) (string, bool) {
			v, ok := values[key]
			return v, ok
		}
	}
	cases := []struct {
		values map[string]string
		want   audioMode
	}{
		{nil, audioMLOW},
		{map[string]string{"WA_AUDIO_CODEC": "MLOW"}, audioMLOW},
		{map[string]string{"WA_AUDIO_CODEC": "OPUS"}, audioOpusNative},
		{map[string]string{"WA_AUDIO_CODEC": "opus", "WA_AUDIO_PROFILE": "native"}, audioOpusNative},
		{map[string]string{"WA_AUDIO_CODEC": "opus", "WA_AUDIO_PROFILE": "Standard"}, audioOpusNative},
		{map[string]string{"WA_AUDIO_CODEC": "opus", "WA_AUDIO_PROFILE": "pt120"}, audioOpusNative},
		{map[string]string{"WA_AUDIO_CODEC": "opus", "WA_AUDIO_PROFILE": "RFC7587"}, audioOpusRFC7587},
		{map[string]string{"WA_AUDIO_CODEC": "opus", "WA_AUDIO_PROFILE": "pt111"}, audioOpusRFC7587},
		{map[string]string{"WA_AUDIO_CODEC": "opus", "WA_AUDIO_PROFILE": "mlow"}, audioOpusMLOW},
		{map[string]string{"WA_AUDIO_CODEC": "opus", "WA_AUDIO_PROFILE": "MLOW-Escape"}, audioOpusMLOW},
		{map[string]string{"WA_AUDIO_CODEC": "Opus-PT111", "WA_AUDIO_PROFILE": "bogus"}, audioOpusRFC7587},
		{map[string]string{"WA_AUDIO_PROFILE": "rfc7587"}, audioMLOW},
	}
	for _, c := range cases {
		if mode, err := audioModeFromEnv(env(c.values)); err != nil || mode != c.want {
			t.Fatalf("%v: got %v %v want %v", c.values, mode, err, c.want)
		}
	}
	_, err := audioModeFromEnv(env(map[string]string{"WA_AUDIO_CODEC": "opus", "WA_AUDIO_PROFILE": "Bogus"}))
	if err == nil || err.Error() != `unknown WA_AUDIO_PROFILE="bogus"; expected native (default), rfc7587, or mlow` {
		t.Fatalf("profile error = %v", err)
	}
	if _, err := audioModeFromEnv(env(map[string]string{"WA_AUDIO_CODEC": "opus", "WA_AUDIO_PROFILE": ""})); err == nil {
		t.Fatal("an empty profile is not the default")
	}
	_, err = audioModeFromEnv(env(map[string]string{"WA_AUDIO_CODEC": "AAC"}))
	if err == nil || err.Error() != `WA_AUDIO_CODEC="aac" is unavailable in this build; compile the matching voip-mlow/voip-opus feature` {
		t.Fatalf("codec error = %v", err)
	}
	if _, err := audioModeFromEnv(env(map[string]string{"WA_AUDIO_CODEC": ""})); err == nil {
		t.Fatal("an empty codec is not the default")
	}
}

func TestAudioModeNamesAndFormats(t *testing.T) {
	cases := []struct {
		mode   audioMode
		name   string
		format media.AudioFormat
	}{
		{audioMLOW, "mlow", media.AudioFormatMLOW16kHz60ms},
		{audioOpusMLOW, "opus/mlow-escape", media.AudioFormatOpusMLOW16kHz60ms},
		{audioOpusNative, "opus-native/pt120", media.AudioFormatOpus16kHz60ms},
		{audioOpusRFC7587, "opus-rfc7587/pt111", media.AudioFormatOpusRFC7587_16kHz60ms},
	}
	for _, c := range cases {
		if c.mode.name() != c.name || c.mode.format() != c.format || c.mode.signalingRate() != 16_000 {
			t.Fatalf("%v: %s %+v", c.mode, c.mode.name(), c.mode.format())
		}
	}
}

func TestNativeOpusModeKeepsCodecAndClockNegotiationAligned(t *testing.T) {
	native := audioOpusNative
	if native.format().RTPPayloadType != media.RTPPayloadTypeWhatsAppAudio || native.format().RTPClockRate != 16_000 {
		t.Fatalf("native = %+v", native.format())
	}
	rfc7587 := audioOpusRFC7587
	if rfc7587.format().RTPPayloadType != media.RTPPayloadTypeOpus || rfc7587.format().RTPClockRate != 48_000 {
		t.Fatalf("rfc7587 = %+v", rfc7587.format())
	}
}

func TestOpusBridgeRecoversAfterBadInputFrame(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pcm := voip.NewPCMAudio(2, 2)
	encoded, err := spawnOpusBridge(ctx, pcm, audioOpusNative)
	if err != nil {
		t.Fatal(err)
	}
	if err := pcm.Frames().Send(ctx, make([]int16, frameSamples-1)); err != nil {
		t.Fatal(err)
	}
	if err := pcm.Frames().Send(ctx, make([]int16, frameSamples)); err != nil {
		t.Fatal(err)
	}
	recvCtx, recvCancel := context.WithTimeout(ctx, 2*time.Second)
	defer recvCancel()
	payload, err := encoded.EncodedFrames().Recv(recvCtx)
	if err != nil {
		t.Fatalf("encoder worker must continue: %v", err)
	}
	if len(payload) == 0 {
		t.Fatal("empty payload")
	}
}

func TestFallbackOpusDecoderDeliversPCM(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	encoder, err := voip.NewWAOpusEncoderMLOWEscape()
	if err != nil {
		t.Fatal(err)
	}
	voice := make([]int16, frameSamples)
	for i := range voice {
		tt := float64(i) / 16_000
		voice[i] = int16(16_000 * math.Sin(2*math.Pi*440*tt))
	}
	payload, err := encoder.Encode(voice)
	if err != nil {
		t.Fatal(err)
	}
	speaker := voip.NewPCMAudio(2, 2)
	fallback := spawnFallbackOpusDecoder(ctx, speaker)
	if fallback == nil {
		t.Fatal("fallback decoder must initialize")
	}
	if err := fallback.Send(ctx, payload); err != nil {
		t.Fatal(err)
	}
	recvCtx, recvCancel := context.WithTimeout(ctx, 2*time.Second)
	defer recvCancel()
	pcm, err := speaker.ReadFrame(recvCtx)
	if err != nil {
		t.Fatalf("decoder worker must respond: %v", err)
	}
	if len(pcm) != frameSamples {
		t.Fatalf("pcm = %d samples", len(pcm))
	}
}

func TestOpusBridgeRoundTripsEveryOpusProfile(t *testing.T) {
	voice := make([]int16, frameSamples)
	for i := range voice {
		voice[i] = int16(16_000 * math.Sin(2*math.Pi*440*float64(i)/16_000))
	}
	for _, mode := range []audioMode{audioOpusNative, audioOpusRFC7587, audioOpusMLOW} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		pcm := voip.NewPCMAudio(2, 2)
		encoded, err := spawnOpusBridge(ctx, pcm, mode)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if err := pcm.WriteFrame(ctx, voice); err != nil {
			cancel()
			t.Fatal(err)
		}
		payload, err := encoded.EncodedFrames().Recv(ctx)
		if err != nil {
			cancel()
			t.Fatalf("%s: %v", mode.name(), err)
		}
		if mode == audioOpusMLOW && !media.IsMLOWEmbeddedOpus(payload) {
			cancel()
			t.Fatalf("%s: payload %x is not an MLOW escape", mode.name(), payload)
		}
		frame := engine.MediaEncodedFrame{Format: mode.format(), Codec: media.AudioCodecOpus, Data: payload, PayloadType: mode.format().RTPPayloadType}
		if err := encoded.EncodedSink().Send(ctx, frame); err != nil {
			cancel()
			t.Fatal(err)
		}
		out, err := pcm.ReadFrame(ctx)
		cancel()
		if err != nil || len(out) != frameSamples {
			t.Fatalf("%s: decoded %d samples, %v", mode.name(), len(out), err)
		}
	}
}

func TestMLOWSamplesToPCM16TruncatesAndClamps(t *testing.T) {
	got := mlowSamplesToPCM16([]float32{0, 0.5, -0.5, 2, -2, float32(math.NaN())})
	want := []int16{0, 16383, -16383, 32767, -32768, 0}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestLoopbackRoundTripsPCMThroughTheVoipStack(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.pcm")
	out := filepath.Join(dir, "out.pcm")
	raw := make([]byte, frameSamples*2*5)
	for i := 0; i < len(raw); i += 2 {
		raw[i] = byte(i)
	}
	if err := os.WriteFile(in, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runLoopback(context.Background(), mediaFiles{input: in, output: out}); err != nil {
		t.Fatal(err)
	}
	decoded, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded) == 0 || len(decoded)%2 != 0 {
		t.Fatalf("decoded %d bytes", len(decoded))
	}
}

func TestSessionStoreIsReusedAcrossRuns(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "whatsapp.db")
	container, device, err := openDevice(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if device.ID != nil {
		t.Fatalf("a fresh store must ask for pairing, got %v", device.ID)
	}
	jid := types.NewJID("15550001111", types.DefaultUserServer)
	jid.Device = 7
	device.ID = &jid
	device.Account = &waAdv.ADVSignedDeviceIdentity{Details: []byte{1}, AccountSignature: make([]byte, 64), AccountSignatureKey: make([]byte, 32), DeviceSignature: make([]byte, 64)}
	if err := device.Save(ctx); err != nil {
		t.Fatal(err)
	}
	if err := container.Close(); err != nil {
		t.Fatal(err)
	}
	container, device, err = openDevice(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer container.Close()
	if device.ID == nil || *device.ID != jid {
		t.Fatalf("stored session not reused: %v", device.ID)
	}
}

func TestPrintQRRendersTheCodeAsText(t *testing.T) {
	var out bytes.Buffer
	printQR(&out, "2@pairing-ref,noise,identity,adv", time.Minute)
	text := out.String()
	if !strings.Contains(text, "2@pairing-ref,noise,identity,adv") {
		t.Fatal("the raw pairing code must be printed")
	}
	if strings.Count(text, "\n") < 10 {
		t.Fatalf("expected a rendered QR, got %q", text)
	}
}

func TestStdinUIYieldsStdinToPCMInput(t *testing.T) {
	if !stdinUIEnabled(mediaFiles{}, true) || !stdinUIEnabled(mediaFiles{input: "mic.pcm"}, true) {
		t.Fatal("a terminal stdin drives the single-key UI")
	}
	if stdinUIEnabled(mediaFiles{input: "-"}, true) || stdinUIEnabled(mediaFiles{}, false) {
		t.Fatal("stdin carrying PCM, or a non-terminal stdin, has no UI")
	}
}
