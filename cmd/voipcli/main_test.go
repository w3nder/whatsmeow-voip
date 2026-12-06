package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/types"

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
	if mode, err := audioModeFromEnv(env(nil)); err != nil || mode.format() != media.AudioFormatMLOW16kHz60ms {
		t.Fatalf("default = %v %v", mode, err)
	}
	if mode, err := audioModeFromEnv(env(map[string]string{"WA_AUDIO_CODEC": "OPUS"})); err != nil || mode.format() != media.AudioFormatOpus16kHz60ms {
		t.Fatalf("opus = %v %v", mode, err)
	}
	if _, err := audioModeFromEnv(env(map[string]string{"WA_AUDIO_CODEC": "opus", "WA_AUDIO_PROFILE": "rfc7587"})); err == nil {
		t.Fatal("unsupported profile must fail")
	}
	if _, err := audioModeFromEnv(env(map[string]string{"WA_AUDIO_CODEC": "aac"})); err == nil {
		t.Fatal("unknown codec must fail")
	}
}

func TestSplitAccessUnitsGroupsParameterSetsWithTheirSlice(t *testing.T) {
	stream := []byte{
		0, 0, 0, 1, 0x67, 1,
		0, 0, 0, 1, 0x68, 2,
		0, 0, 0, 1, 0x65, 3,
		0, 0, 0, 1, 0x41, 4,
	}
	units := splitAccessUnits(stream)
	if len(units) != 2 {
		t.Fatalf("units = %d", len(units))
	}
	if !bytes.Contains(units[0], []byte{0x67, 1}) || !bytes.Contains(units[0], []byte{0x65, 3}) {
		t.Fatalf("first unit = %x", units[0])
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
