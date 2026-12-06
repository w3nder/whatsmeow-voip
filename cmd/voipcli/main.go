package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"

	"github.com/mdp/qrterminal/v3"
	"modernc.org/sqlite"

	voip "github.com/w3nder/whatsmeow-voip"
	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/mlow"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

const (
	frameSamples = voip.WAFrameSamples
	loopbackSSRC = 0x5741_0001
	usageText    = "usage: voip <loopback | listen [accept] | call <jid>> [--video]"
)

type cliKind uint8

const (
	cliUsage cliKind = iota
	cliLoopback
	cliListen
	cliCall
)

type cliCommand struct {
	kind   cliKind
	accept bool
	video  bool
	jid    string
}

func parseCLI(argv []string) cliCommand {
	video := false
	var pos []string
	for i, arg := range argv {
		if arg == "--video" {
			video = true
			continue
		}
		if i > 0 {
			pos = append(pos, arg)
		}
	}
	if len(pos) == 0 {
		return cliCommand{kind: cliUsage}
	}
	switch pos[0] {
	case "loopback":
		return cliCommand{kind: cliLoopback, video: video}
	case "listen":
		return cliCommand{kind: cliListen, accept: (len(pos) > 1 && pos[1] == "accept") || video, video: video}
	case "call":
		if len(pos) < 2 {
			return cliCommand{kind: cliUsage}
		}
		return cliCommand{kind: cliCall, jid: pos[1], video: video}
	default:
		return cliCommand{kind: cliUsage}
	}
}

func videoSourceIsIgnored(command cliCommand, videoInputIsSet bool) bool {
	if !videoInputIsSet {
		return false
	}
	switch command.kind {
	case cliLoopback:
		return !command.video
	case cliListen:
		return !command.accept && !command.video
	default:
		return false
	}
}

type audioMode uint8

const (
	audioMLOW audioMode = iota
	audioOpusMLOW
	audioOpusNative
	audioOpusRFC7587
)

func audioModeFromEnv(lookup func(string) (string, bool)) (audioMode, error) {
	codec, ok := lookup("WA_AUDIO_CODEC")
	if !ok {
		return audioMLOW, nil
	}
	switch codec = asciiLower(codec); codec {
	case "mlow":
		return audioMLOW, nil
	case "opus":
		return opusModeFromEnv(lookup)
	case "opus-pt111":
		return audioOpusRFC7587, nil
	default:
		return 0, fmt.Errorf("WA_AUDIO_CODEC=%q is unavailable in this build; compile the matching voip-mlow/voip-opus feature", codec)
	}
}

func opusModeFromEnv(lookup func(string) (string, bool)) (audioMode, error) {
	profile, ok := lookup("WA_AUDIO_PROFILE")
	if !ok {
		return audioOpusNative, nil
	}
	switch profile = asciiLower(profile); profile {
	case "native", "standard", "pt120":
		return audioOpusNative, nil
	case "rfc7587", "pt111":
		return audioOpusRFC7587, nil
	case "mlow", "mlow-escape":
		return audioOpusMLOW, nil
	default:
		return 0, fmt.Errorf("unknown WA_AUDIO_PROFILE=%q; expected native (default), rfc7587, or mlow", profile)
	}
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func (m audioMode) name() string {
	switch m {
	case audioOpusMLOW:
		return "opus/mlow-escape"
	case audioOpusNative:
		return "opus-native/pt120"
	case audioOpusRFC7587:
		return "opus-rfc7587/pt111"
	default:
		return "mlow"
	}
}

func (m audioMode) format() media.AudioFormat {
	switch m {
	case audioOpusMLOW:
		return media.AudioFormatOpusMLOW16kHz60ms
	case audioOpusNative:
		return media.AudioFormatOpus16kHz60ms
	case audioOpusRFC7587:
		return media.AudioFormatOpusRFC7587_16kHz60ms
	default:
		return media.AudioFormatMLOW16kHz60ms
	}
}

func (m audioMode) signalingRate() uint32 {
	return m.format().SignalingRate
}

func (m audioMode) isOpus() bool {
	return m == audioOpusMLOW || m == audioOpusNative || m == audioOpusRFC7587
}

func spawnOpusBridge(ctx context.Context, pcm *voip.PCMAudio, mode audioMode) (*voip.EncodedAudio, error) {
	mlowEscape := mode == audioOpusMLOW
	var encoder *voip.WAOpusEncoder
	var err error
	if mlowEscape {
		encoder, err = voip.NewWAOpusEncoderMLOWEscape()
	} else {
		encoder, err = voip.NewWAOpusEncoder()
	}
	if err != nil {
		return nil, err
	}
	decoder, err := voip.NewWAOpusDecoder()
	if err != nil {
		return nil, err
	}
	encoded := voip.NewEncodedAudio(3, 3)
	go func() {
		for {
			frame, err := pcm.Frames().Recv(ctx)
			if err != nil {
				return
			}
			payload, err := encoder.Encode(frame)
			if err != nil {
				slog.Warn("Opus encode failed", "error", err)
				continue
			}
			if encoded.EncodedFrames().Send(ctx, payload) != nil {
				return
			}
		}
	}()
	go func() {
		mlowDecoder := mlow.NewDecoder()
		for {
			frame, err := encoded.EncodedSink().Recv(ctx)
			if err != nil {
				return
			}
			switch frame.Codec {
			case media.AudioCodecOpus:
				var out []int16
				if mlowEscape {
					out, err = decoder.DecodeMLOWEscape(frame.Data)
				} else {
					out, err = decoder.Decode(frame.Data)
				}
				if err != nil {
					slog.Warn("Opus decode failed", "error", err)
					continue
				}
				_ = pcm.Playout().TrySend(append([]int16(nil), out...))
			case media.AudioCodecMLOW:
				redundancy := int32(0)
				if frame.PayloadType == media.RTPPayloadTypeMLOWRed {
					redundancy = 1
				}
				mlowDecoder.SetRedundancy(redundancy)
				_ = pcm.Playout().TrySend(mlowSamplesToPCM16(mlowDecoder.Decode(frame.Data)))
			}
		}
	}()
	return encoded, nil
}

func mlowSamplesToPCM16(samples []float32) []int16 {
	out := make([]int16, len(samples))
	for i, sample := range samples {
		v := sample * 32767
		switch {
		case v != v:
			v = 0
		case v < -32768:
			v = -32768
		case v > 32767:
			v = 32767
		}
		out[i] = int16(v)
	}
	return out
}

func spawnFallbackOpusDecoder(ctx context.Context, speaker *voip.PCMAudio) *engine.Mailbox[[]byte] {
	decoder, err := voip.NewWAOpusDecoder()
	if err != nil {
		slog.Error("failed to initialize fallback Opus decoder", "error", err)
		return nil
	}
	payloads := engine.NewBoundedMailbox[[]byte](3)
	go func() {
		for {
			payload, err := payloads.Recv(ctx)
			if err != nil {
				return
			}
			pcm, err := decoder.DecodeMLOWEscape(payload)
			if err != nil {
				slog.Debug("failed to decode MLOW escape payload", "error", err)
				continue
			}
			_ = speaker.Playout().TrySend(append([]int16(nil), pcm...))
		}
	}()
	return payloads
}

type inboundFailureStage uint8

const (
	stageLocalPreparation inboundFailureStage = iota
	stageFacade
)

func shouldRejectFailedMediaStart(stage inboundFailureStage, peerAlreadyEnded bool) bool {
	return stage == stageLocalPreparation && !peerAlreadyEnded
}

type videoUIKind uint8

const (
	videoUIPendingPeerRequest videoUIKind = iota + 1
	videoUIActive
)

type videoUI struct {
	kind    videoUIKind
	request engine.MediaVideoUpgradeToken
}

type callState struct {
	mu                      sync.Mutex
	handles                 map[string]*voip.CallHandle
	callOrder               []string
	videoUI                 map[string]videoUI
	starting                map[string]struct{}
	terminatedDuringStartup map[string]struct{}
	videoEndpoints          map[string]context.CancelFunc
}

func newCallState() *callState {
	return &callState{
		handles:                 make(map[string]*voip.CallHandle),
		videoUI:                 make(map[string]videoUI),
		starting:                make(map[string]struct{}),
		terminatedDuringStartup: make(map[string]struct{}),
		videoEndpoints:          make(map[string]context.CancelFunc),
	}
}

func (s *callState) beginCallStartup(callID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.starting[callID] = struct{}{}
	delete(s.terminatedDuringStartup, callID)
}

func (s *callState) completeCallStartup(callID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.starting, callID)
	_, terminated := s.terminatedDuringStartup[callID]
	delete(s.terminatedDuringStartup, callID)
	return terminated
}

func (s *callState) recordPeerTerminate(callID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.starting[callID]; ok {
		s.terminatedDuringStartup[callID] = struct{}{}
	}
	delete(s.handles, callID)
	delete(s.videoUI, callID)
	s.callOrder = removeCall(s.callOrder, callID)
}

func (s *callState) peerTerminatedDuringStartup(callID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.terminatedDuringStartup[callID]
	return ok
}

func removeCall(order []string, callID string) []string {
	out := order[:0]
	for _, id := range order {
		if id != callID {
			out = append(out, id)
		}
	}
	return out
}

func markCallMostRecent(order []string, callID string) []string {
	return append(removeCall(order, callID), callID)
}

func (s *callState) registerHandle(callID string, handle *voip.CallHandle) {
	if s.completeCallStartup(callID) {
		handle.HangupLocal()
		slog.Info(fmt.Sprintf("discarded media startup for already-ended call %s", callID))
		return
	}
	s.mu.Lock()
	s.handles[callID] = handle
	s.callOrder = markCallMostRecent(s.callOrder, callID)
	s.mu.Unlock()
	go func() {
		<-handle.Ended()
		s.mu.Lock()
		if s.handles[callID] == handle {
			delete(s.handles, callID)
			delete(s.videoUI, callID)
			s.callOrder = removeCall(s.callOrder, callID)
		}
		s.mu.Unlock()
		slog.Info(fmt.Sprintf("call %s media ended", callID))
	}()
}

func (s *callState) markVideo(callID string, ui *videoUI) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ui == nil {
		delete(s.videoUI, callID)
		return
	}
	s.videoUI[callID] = *ui
}

func (s *callState) clearPendingPeerVideo(callID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ui, ok := s.videoUI[callID]; ok && ui.kind == videoUIPendingPeerRequest {
		delete(s.videoUI, callID)
	}
}

func (s *callState) activatePeerVideoRequest(callID string, request engine.MediaVideoUpgradeToken) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ui, ok := s.videoUI[callID]; ok && ui == (videoUI{kind: videoUIPendingPeerRequest, request: request}) {
		s.videoUI[callID] = videoUI{kind: videoUIActive}
	}
}

func (s *callState) mostRecent() (string, *voip.CallHandle, *videoUI) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.callOrder) - 1; i >= 0; i-- {
		id := s.callOrder[i]
		if handle, ok := s.handles[id]; ok {
			if ui, ok := s.videoUI[id]; ok {
				return id, handle, &ui
			}
			return id, handle, nil
		}
	}
	return "", nil, nil
}

func (s *callState) replaceVideoEndpoints(callID string, stop context.CancelFunc) {
	s.mu.Lock()
	old := s.videoEndpoints[callID]
	if stop == nil {
		delete(s.videoEndpoints, callID)
	} else {
		s.videoEndpoints[callID] = stop
	}
	s.mu.Unlock()
	if old != nil {
		old()
	}
}

type mediaFiles struct {
	input  string
	output string
}

func mediaFilesFromEnv() mediaFiles {
	return mediaFiles{
		input:  os.Getenv("WA_PCM_INPUT"),
		output: os.Getenv("WA_PCM_OUTPUT"),
	}
}

func openInput(path string) (io.ReadCloser, error) {
	if path == "" || path == "-" {
		return io.NopCloser(os.Stdin), nil
	}
	return os.Open(path)
}

func openOutput(path, callID string) (io.WriteCloser, error) {
	if path == "" {
		return nopWriteCloser{io.Discard}, nil
	}
	if path == "-" {
		return nopWriteCloser{os.Stdout}, nil
	}
	if callID != "" {
		path = strings.ReplaceAll(path, "{call}", callID)
	}
	return os.Create(path)
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

type callMedia struct {
	audio   *voip.PCMAudio
	encoded *voip.EncodedAudio
	source  engine.VideoSource
	sink    engine.VideoSink
}

func (m audioMode) callOptions(cm callMedia) voip.CallOptions {
	var opts voip.CallOptions
	if cm.encoded != nil {
		opts = voip.CallOptions{EncodedSource: cm.encoded, EncodedSink: cm.encoded, EncodedFormat: m.format()}
	} else {
		opts = voip.CallOptions{AudioSource: cm.audio, AudioSink: cm.audio}
	}
	if cm.source != nil && cm.sink != nil {
		opts.VideoSource, opts.VideoSink = cm.source, cm.sink
	}
	return opts
}

func startCallAudio(ctx context.Context, mode audioMode) (callMedia, error) {
	cm := callMedia{audio: voip.NewPCMAudio(8, 8)}
	if mode.isOpus() {
		encoded, err := spawnOpusBridge(ctx, cm.audio, mode)
		if err != nil {
			cm.audio.Close()
			return callMedia{}, err
		}
		cm.encoded = encoded
	}
	return cm, nil
}

func pumpPCMInput(ctx context.Context, path string, audio *voip.PCMAudio) {
	in, err := openInput(path)
	if err != nil {
		slog.Warn("cannot open PCM input", "error", err)
		return
	}
	go func() {
		defer in.Close()
		ticker := time.NewTicker(60 * time.Millisecond)
		defer ticker.Stop()
		paced := &pacedReader{r: in, tick: ticker.C, ctx: ctx}
		if err := voip.StreamPCM16(ctx, paced, audio); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("PCM input stopped", "error", err)
		}
	}()
}

func pumpCallAudio(ctx context.Context, files mediaFiles, callID string, audio *voip.PCMAudio) {
	if files.input != "" {
		pumpPCMInput(ctx, files.input, audio)
	}
	out, err := openOutput(files.output, callID)
	if err != nil {
		slog.Warn("cannot open PCM output", "error", err)
		return
	}
	go func() {
		defer out.Close()
		_ = voip.DrainPCM16(ctx, audio, out)
	}()
}

type pacedReader struct {
	r    io.Reader
	tick <-chan time.Time
	ctx  context.Context
	left int
}

func (p *pacedReader) Read(buf []byte) (int, error) {
	if p.left <= 0 {
		select {
		case <-p.tick:
		case <-p.ctx.Done():
			return 0, p.ctx.Err()
		}
		p.left = frameSamples * 2
	}
	if len(buf) > p.left {
		buf = buf[:p.left]
	}
	n, err := p.r.Read(buf)
	p.left -= n
	return n, err
}

func readPCMFrame(reader io.Reader, raw []byte) ([]int16, error) {
	if _, err := io.ReadFull(reader, raw); err != nil {
		return nil, err
	}
	pcm := make([]int16, len(raw)/2)
	for i := range pcm {
		pcm[i] = int16(uint16(raw[2*i]) | uint16(raw[2*i+1])<<8)
	}
	return pcm, nil
}

func writePCMFrame(w io.Writer, pcm []int16) error {
	buf := make([]byte, 2*len(pcm))
	for i, sample := range pcm {
		buf[2*i] = byte(sample)
		buf[2*i+1] = byte(uint16(sample) >> 8)
	}
	_, err := w.Write(buf)
	return err
}

func runLoopback(ctx context.Context, files mediaFiles) error {
	slog.Info("voip loopback: mic → Opus → E2E-SRTP protect/unprotect → Opus → speaker. Ctrl+C to stop.")
	in, err := openInput(files.input)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := openOutput(files.output, "loopback")
	if err != nil {
		return err
	}
	defer out.Close()
	enc, err := voip.NewWAOpusEncoder()
	if err != nil {
		return err
	}
	dec, err := voip.NewWAOpusDecoder()
	if err != nil {
		return err
	}
	callKey := make([]byte, 32)
	_, _ = rand.Read(callKey)
	lid := "10000000000000:0@lid"
	params := engine.MediaPipelineParams{CallKey: callKey, SelfLID: lid, PeerLID: lid, SSRC: loopbackSSRC, SamplesPerPacket: frameSamples, WarpMITagLen: 4}
	send, ok := engine.NewMediaPipeline(params)
	if !ok {
		return errors.New("callKey too short for E2E keys")
	}
	recv, ok := engine.NewMediaPipeline(params)
	if !ok {
		return errors.New("callKey too short for E2E keys")
	}
	reader := bufio.NewReader(in)
	raw := make([]byte, frameSamples*2)
	var frames uint64
	for ctx.Err() == nil {
		pcm, err := readPCMFrame(reader, raw)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			return err
		}
		opus, err := enc.Encode(pcm)
		if err != nil {
			return err
		}
		packet := send.ProtectAudio(opus)
		if _, opusOut, ok := recv.UnprotectAudio(packet); ok {
			decoded, err := dec.Decode(opusOut)
			if err != nil {
				return err
			}
			_ = writePCMFrame(out, decoded)
		}
		frames++
		if frames%100 == 0 {
			slog.Info(fmt.Sprintf("%d frames piped through the voip stack (%ds)", frames, frames*60/1000))
		}
	}
	return nil
}

func videoStateName(state signaling.VideoState) string {
	switch state {
	case signaling.VideoDisabled:
		return "Disabled"
	case signaling.VideoEnabled:
		return "Enabled"
	case signaling.VideoPaused:
		return "Paused"
	case signaling.VideoUpgradeRequest:
		return "UpgradeRequest"
	case signaling.VideoUpgradeAccept:
		return "UpgradeAccept"
	case signaling.VideoUpgradeReject:
		return "UpgradeReject"
	case signaling.VideoStopped:
		return "Stopped"
	case signaling.VideoUpgradeRejectByTimeout:
		return "UpgradeRejectByTimeout"
	case signaling.VideoUpgradeCancel:
		return "UpgradeCancel"
	case signaling.VideoUpgradeCancelByTimeout:
		return "UpgradeCancelByTimeout"
	case signaling.VideoUnknownPeer:
		return "UnknownPeer"
	case signaling.VideoUpgradeRequestV2:
		return "UpgradeRequestV2"
	case signaling.VideoError:
		return "Error"
	default:
		return fmt.Sprintf("Unknown(%d)", state.Code())
	}
}

func formatReportBlocks(blocks []media.RTCPReportBlock) string {
	parts := make([]string, 0, len(blocks))
	for _, report := range blocks {
		parts = append(parts, fmt.Sprintf("0x%08x:loss=%d/%d highest=%d jitter=%d lsr=0x%08x dlsr=%d ext=%dB",
			report.SSRC, report.FractionLost, report.CumulativeLost, report.ExtendedHighestSequence,
			report.Jitter, report.LastSenderReport, report.DelaySinceLastSenderReport, len(report.ProfileExtension)))
	}
	return strings.Join(parts, ",")
}

func feedbackKind(packetType, format uint8) string {
	switch {
	case packetType == 205 && format == 1:
		return "NACK"
	case packetType == 206 && format == 1:
		return "PLI"
	case packetType == 206 && format == 4:
		return "FIR"
	case packetType == 206 && format == 15:
		return "AFB"
	default:
		return "unknown"
	}
}

func formatFeedback(feedback []media.RTCPFeedback) string {
	parts := make([]string, 0, len(feedback))
	for _, item := range feedback {
		parts = append(parts, fmt.Sprintf("%s:sender=0x%08x/media=0x%08x/fci=%dB:%s",
			feedbackKind(item.PacketType, item.Fmt), item.SenderSSRC, item.MediaSSRC, len(item.FCI), hex.EncodeToString(item.FCI)))
	}
	return strings.Join(parts, ",")
}

func requestsKeyframe(feedback []media.RTCPFeedback) bool {
	for _, item := range feedback {
		if item.PacketType == 206 && (item.Fmt == 1 || item.Fmt == 4) {
			return true
		}
	}
	return false
}

func hexList(values []uint32) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = strconv.FormatUint(uint64(v), 16)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

type bot struct {
	wa     *whatsmeow.Client
	client *voip.Client
	audio  audioMode
	accept bool
	video  bool
	files  mediaFiles
	state  *callState
	ctx    context.Context
}

func callScopedContext(parent context.Context, handle *voip.CallHandle) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	go func() {
		select {
		case <-handle.Ended():
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func (b *bot) acceptPeerVideo(handle *voip.CallHandle, request engine.MediaVideoUpgradeToken) error {
	return b.startMidCallVideo(handle, func(source engine.VideoSource, sink engine.VideoSink) error {
		if err := handle.AcceptVideo(b.ctx, request, source, sink); err != nil {
			return fmt.Errorf("accept_video: %w", err)
		}
		return nil
	})
}

func (b *bot) startMidCallVideo(handle *voip.CallHandle, attach func(engine.VideoSource, engine.VideoSink) error) error {
	opts, err := videoOptsFromProcessEnv()
	if err != nil {
		return err
	}
	ctx, cancel := callScopedContext(b.ctx, handle)
	src, err := spawnVideoSource(ctx, opts)
	if err != nil {
		cancel()
		return err
	}
	sink, err := spawnVideoSink(ctx, opts, handle.CallID(), keyframeRecovery(handle))
	if err != nil {
		cancel()
		return err
	}
	if err := attach(src, sink); err != nil {
		cancel()
		return err
	}
	b.state.replaceVideoEndpoints(handle.CallID(), cancel)
	return nil
}

func (b *bot) spawnCallEventListener(ctx context.Context, handle *voip.CallHandle, speaker *voip.PCMAudio, autoVideo bool) {
	events := handle.TakeEvents()
	if events == nil {
		slog.Warn("call event receiver already owned by another consumer")
		return
	}
	fallbackOpus := spawnFallbackOpusDecoder(ctx, speaker)
	callID := handle.CallID()
	go func() {
		peerVideoReceiverConfirmed := false
		peerKeyframeRequestLogged := false
		for {
			event, err := events.Recv(ctx)
			if err != nil {
				return
			}
			switch ev := event.(type) {
			case engine.RelayAllocatedEvent:
				slog.Info("relay allocate acknowledged — media path live")
			case engine.RelayAllocateFailedEvent:
				slog.Warn(fmt.Sprintf("relay rejected the allocate (STUN error %d) — media never came up", ev.Code))
			case engine.RelayAllocateTimedOutEvent:
				slog.Warn("relay never acked the allocate (wedged relay) — media never came up")
			case engine.ForeignAudioEvent:
				if fallbackOpus != nil {
					_ = fallbackOpus.TrySend(ev.Data)
				}
			case engine.AudioFormatMismatchEvent:
				slog.Error(fmt.Sprintf("peer selected incompatible audio rates %v; expected %d", ev.ReceivedRates, ev.ExpectedRate))
			case engine.RTCPReceivedEvent:
				blocks := formatReportBlocks(ev.ReportBlocks)
				feedback := formatFeedback(ev.Feedback)
				if ev.ReportsVideo && !peerVideoReceiverConfirmed {
					slog.Info(fmt.Sprintf("peer RTCP confirms receipt of our outbound video stream: blocks=[%s] feedback=[%s]", blocks, feedback))
					peerVideoReceiverConfirmed = true
				}
				if requestsKeyframe(ev.Feedback) && !peerKeyframeRequestLogged {
					slog.Info(fmt.Sprintf("peer requests an outbound keyframe: [%s]", feedback))
					peerKeyframeRequestLogged = true
				}
				slog.Debug(fmt.Sprintf("peer RTCP PT=%v sender=0x%08x refs=%s reports_audio=%t reports_video=%t blocks=[%s] feedback=[%s]",
					ev.PacketTypes, ev.SenderSSRC, hexList(ev.ReferencedSSRCs), ev.ReportsAudio, ev.ReportsVideo, blocks, feedback))
			case engine.OutboundMediaDroppedEvent:
				slog.Warn(fmt.Sprintf("relay-send backpressure: dropped %d complete video AUs / %d packets", ev.VideoAccessUnits, ev.Packets))
			case engine.PeerVideoStateChangedEvent:
				b.handlePeerVideoState(handle, callID, ev, autoVideo)
			case engine.VideoKeyframeNeededEvent:
				slog.Info(fmt.Sprintf("engine wants a keyframe; this encoder makes one every %ds and cannot be asked", gopSeconds))
			}
		}
	}()
}

func (b *bot) handlePeerVideoState(handle *voip.CallHandle, callID string, ev engine.PeerVideoStateChangedEvent, autoVideo bool) {
	if _, _, ok := handle.VideoStates(); !ok {
		slog.Debug("ignoring queued video state for an ended or replaced call")
		return
	}
	if handle.GroupState() != nil {
		slog.Info(fmt.Sprintf("participant %s video %s", ev.Source.String(), videoStateName(ev.State)))
		return
	}
	switch ev.State {
	case signaling.VideoUpgradeRequest, signaling.VideoUpgradeRequestV2:
		if ev.UpgradeToken == nil {
			slog.Info("concurrent video upgrade resolved automatically")
			return
		}
		request := *ev.UpgradeToken
		b.state.markVideo(callID, &videoUI{kind: videoUIPendingPeerRequest, request: request})
		if autoVideo {
			slog.Info("peer asked for video — auto-accepting (--video)")
			go func() {
				if err := b.acceptPeerVideo(handle, request); err != nil {
					slog.Warn(fmt.Sprintf("accepting peer video failed: %v", err))
				} else {
					b.state.activatePeerVideoRequest(callID, request)
				}
			}()
		} else {
			slog.Info("peer asked for video — press `v` + Enter to accept")
		}
	case signaling.VideoUpgradeAccept, signaling.VideoEnabled:
		slog.Info(fmt.Sprintf("peer video %s — inbound video should start flowing", videoStateName(ev.State)))
	case signaling.VideoStopped:
		slog.Info("peer stopped its video")
		b.state.clearPendingPeerVideo(callID)
	case signaling.VideoDisabled, signaling.VideoUpgradeReject, signaling.VideoUpgradeRejectByTimeout,
		signaling.VideoUpgradeCancel, signaling.VideoUpgradeCancelByTimeout, signaling.VideoError:
		slog.Info(fmt.Sprintf("video upgrade ended (%s)", videoStateName(ev.State)))
		b.state.markVideo(callID, nil)
	default:
		slog.Info(fmt.Sprintf("peer video state: %s", videoStateName(ev.State)))
	}
}

type mediaStartError struct {
	stage inboundFailureStage
	err   error
}

func (e *mediaStartError) Error() string { return e.err.Error() }

func (e *mediaStartError) Unwrap() error { return e.err }

func (b *bot) prepareVideo(ctx context.Context, tag string) (engine.VideoSource, engine.VideoSink, *deferredKeyframeSlot, error) {
	opts, err := videoOptsFromProcessEnv()
	if err != nil {
		return nil, nil, nil, err
	}
	onLoss, slot := deferredKeyframeRecovery()
	src, err := spawnVideoSource(ctx, opts)
	if err != nil {
		return nil, nil, nil, err
	}
	sink, err := spawnVideoSink(ctx, opts, tag, onLoss)
	if err != nil {
		src.Close()
		return nil, nil, nil, err
	}
	return src, sink, slot, nil
}

func (b *bot) startMedia(call *signaling.IncomingCall, callID string, initialVideo, autoVideo bool) (*voip.CallHandle, error) {
	mediaCtx, cancel := context.WithCancel(b.ctx)
	cm, slot, err := func() (callMedia, *deferredKeyframeSlot, error) {
		cm, err := startCallAudio(mediaCtx, b.audio)
		if err != nil {
			return callMedia{}, nil, err
		}
		slog.Info("connecting media via client.Accept(..)…")
		var slot *deferredKeyframeSlot
		if initialVideo {
			cm.source, cm.sink, slot, err = b.prepareVideo(mediaCtx, callID)
			if err != nil {
				cm.audio.Close()
				return callMedia{}, nil, err
			}
		}
		if b.state.peerTerminatedDuringStartup(callID) {
			cm.audio.Close()
			return callMedia{}, nil, errors.New("peer ended the call during media preparation")
		}
		return cm, slot, nil
	}()
	if err != nil {
		cancel()
		return nil, &mediaStartError{stage: stageLocalPreparation, err: err}
	}
	handle, err := b.client.Accept(b.ctx, call, voip.AcceptOptions{CallOptions: b.audio.callOptions(cm)})
	if err != nil {
		cancel()
		cm.audio.Close()
		return nil, &mediaStartError{stage: stageFacade, err: fmt.Errorf("accept media: %w", err)}
	}
	b.finishMediaStart(mediaCtx, cancel, handle, cm, slot, initialVideo, autoVideo, callID)
	suffix := ""
	if initialVideo {
		suffix = " video on."
	}
	slog.Info(fmt.Sprintf("%s media flow live for call %s — speak into the mic.%s", b.audio.name(), handle.CallID(), suffix))
	return handle, nil
}

func (b *bot) finishMediaStart(mediaCtx context.Context, cancel context.CancelFunc, handle *voip.CallHandle, cm callMedia, slot *deferredKeyframeSlot, video, autoVideo bool, callID string) {
	if slot != nil {
		slot.set(handle)
	}
	go func() {
		select {
		case <-handle.Ended():
		case <-mediaCtx.Done():
		}
		cancel()
	}()
	pumpCallAudio(mediaCtx, b.files, callID, cm.audio)
	if video {
		b.state.markVideo(handle.CallID(), &videoUI{kind: videoUIActive})
	}
	b.spawnCallEventListener(mediaCtx, handle, cm.audio, autoVideo)
}

func (b *bot) placeOutgoingCall(peer types.JID, video bool) (*voip.CallHandle, error) {
	mediaCtx, cancel := context.WithCancel(b.ctx)
	cm, err := startCallAudio(mediaCtx, b.audio)
	if err != nil {
		cancel()
		return nil, err
	}
	slog.Info(fmt.Sprintf("placing call to %s via client.CallDirect(..)…", peer.String()))
	var slot *deferredKeyframeSlot
	if video {
		cm.source, cm.sink, slot, err = b.prepareVideo(mediaCtx, "outgoing")
		if err != nil {
			cancel()
			cm.audio.Close()
			return nil, err
		}
	}
	handle, err := b.client.CallDirect(b.ctx, peer, b.audio.callOptions(cm))
	if err != nil {
		cancel()
		cm.audio.Close()
		return nil, fmt.Errorf("place call: %w", err)
	}
	b.finishMediaStart(mediaCtx, cancel, handle, cm, slot, video, video, handle.CallID())
	suffix := ""
	if video {
		suffix = " video call."
	}
	slog.Info(fmt.Sprintf("%s offer sent for call %s — waiting for the peer's relay to connect media.%s", b.audio.name(), handle.CallID(), suffix))
	return handle, nil
}

func (b *bot) respondToOffer(call *signaling.IncomingCall, offer signaling.OfferAction) error {
	action := "rejecting"
	if b.accept {
		action = "accepting"
	}
	slog.Info(fmt.Sprintf("incoming call %s from %s (%s)", offer.CallID, call.From.String(), action))
	if !b.accept {
		if err := b.client.Reject(b.ctx, call); err != nil {
			return fmt.Errorf("send reject: %w", err)
		}
		return nil
	}
	if !offerCarriesRate(offer.Audio, b.audio.signalingRate()) {
		if err := b.client.Reject(b.ctx, call); err != nil {
			return fmt.Errorf("reject incompatible audio offer: %w", err)
		}
		return fmt.Errorf("peer did not offer %s signaling rate %d", b.audio.name(), b.audio.signalingRate())
	}
	return nil
}

func offerCarriesRate(offered []signaling.CallAudioCodec, rate uint32) bool {
	if len(offered) == 0 {
		return true
	}
	for _, codec := range offered {
		if strings.EqualFold(codec.Enc, "opus") && codec.Rate == rate {
			return true
		}
	}
	return false
}

func (b *bot) onOffer(call *signaling.IncomingCall, offer signaling.OfferAction) {
	initialVideo := b.video && offer.IsVideo
	autoVideo := b.video
	callID := offer.CallID
	b.state.beginCallStartup(callID)
	go func() {
		if err := b.respondToOffer(call, offer); err != nil {
			slog.Error(fmt.Sprintf("call signaling failed: %v", err))
			b.state.completeCallStartup(callID)
			return
		}
		if !b.accept {
			b.state.completeCallStartup(callID)
			return
		}
		handle, err := b.startMedia(call, callID, initialVideo, autoVideo)
		if err != nil {
			stage := stageFacade
			var startErr *mediaStartError
			if errors.As(err, &startErr) {
				stage = startErr.stage
			}
			peerAlreadyEnded := b.state.completeCallStartup(callID)
			if shouldRejectFailedMediaStart(stage, peerAlreadyEnded) {
				if rejectErr := b.client.Reject(b.ctx, call); rejectErr != nil {
					slog.Warn(fmt.Sprintf("failed to reject call after local media setup failed: %v", rejectErr))
				}
			}
			slog.Warn(fmt.Sprintf("inbound media failed: %v", err))
			return
		}
		b.state.registerHandle(callID, handle)
	}()
}

func (b *bot) handleEvent(evt any) {
	switch e := evt.(type) {
	case *signaling.IncomingCall:
		switch action := e.Action.(type) {
		case signaling.OfferAction:
			b.onOffer(e, action)
		case signaling.TerminateAction:
			slog.Info(fmt.Sprintf("peer ended call %s", action.CallID))
			b.state.recordPeerTerminate(action.CallID)
		}
	case *signaling.MissedCall:
		slog.Info(fmt.Sprintf("missed call %s from %s (offline-delivered)", e.CallID, e.From.String()))
	case *events.Connected:
		slog.Info("connected")
	}
}

func stdinIsTerminal() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func stdinUIEnabled(files mediaFiles, terminal bool) bool {
	return terminal && files.input != "-"
}

func (b *bot) spawnStdinUI() {
	if !stdinUIEnabled(b.files, stdinIsTerminal()) {
		return
	}
	slog.Info("during a call: `v` + Enter toggles video, `q` + Enter hangs up")
	lines := make(chan string)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-b.ctx.Done():
				return
			}
		}
	}()
	go func() {
		for {
			var line string
			var ok bool
			select {
			case line, ok = <-lines:
				if !ok {
					return
				}
			case <-b.ctx.Done():
				return
			}
			b.handleStdinLine(line)
		}
	}()
}

func (b *bot) handleStdinLine(line string) {
	callID, handle, ui := b.state.mostRecent()
	if handle == nil {
		slog.Info("no live call")
		return
	}
	switch command := strings.TrimSpace(line); command {
	case "v":
		b.toggleVideo(callID, handle, ui)
	case "q":
		slog.Info(fmt.Sprintf("hanging up %s", callID))
		term := handle.Terminate(b.ctx)
		switch term.Kind {
		case voip.CallTerminationLocalOnly:
			slog.Warn(fmt.Sprintf("terminate to the peer is unconfirmed (%v); ended locally", term.Err))
		case voip.CallTerminationPartlyNotified:
			slog.Warn(fmt.Sprintf("terminate reached %d device(s), %d unconfirmed", term.Notified, term.Unconfirmed))
		}
	case "":
	default:
		slog.Info(fmt.Sprintf("unknown command %q — `v` toggles video, `q` hangs up", command))
	}
}

func (b *bot) toggleVideo(callID string, handle *voip.CallHandle, ui *videoUI) {
	switch {
	case ui != nil && ui.kind == videoUIActive:
		slog.Info("stopping video (downgrade to audio)")
		if err := handle.StopVideo(b.ctx); err != nil {
			slog.Warn(fmt.Sprintf("stop_video failed: %v", err))
			return
		}
		b.state.replaceVideoEndpoints(callID, nil)
		b.state.markVideo(callID, nil)
	case ui != nil && ui.kind == videoUIPendingPeerRequest:
		slog.Info("accepting the peer's video request")
		if err := b.acceptPeerVideo(handle, ui.request); err != nil {
			slog.Warn(fmt.Sprintf("accept_video failed: %v", err))
			return
		}
		b.state.activatePeerVideoRequest(callID, ui.request)
	default:
		slog.Info("requesting video upgrade")
		err := b.startMidCallVideo(handle, func(source engine.VideoSource, sink engine.VideoSink) error {
			if err := handle.StartVideo(b.ctx, source, sink); err != nil {
				return fmt.Errorf("start_video: %w", err)
			}
			return nil
		})
		if err != nil {
			slog.Warn(fmt.Sprintf("video upgrade failed: %v", err))
			return
		}
		b.state.markVideo(callID, &videoUI{kind: videoUIActive})
	}
}

func runBot(ctx context.Context, command cliCommand, peer types.JID) error {
	audio, err := audioModeFromEnv(os.LookupEnv)
	if err != nil {
		return err
	}
	slog.Info(fmt.Sprintf("selected %s audio (signaling rate %d)", audio.name(), audio.signalingRate()))
	container, device, err := openDevice(ctx, sessionDBPath)
	if err != nil {
		return err
	}
	defer container.Close()
	wa := whatsmeow.NewClient(device, waLog.Noop)
	client, err := voip.New(wa, voip.Options{})
	if err != nil {
		return err
	}
	b := &bot{wa: wa, client: client, audio: audio, accept: command.accept, video: command.video, files: mediaFilesFromEnv(), state: newCallState(), ctx: ctx}
	wa.AddEventHandler(b.handleEvent)
	if wa.Store.ID == nil {
		qr, err := wa.GetQRChannel(ctx)
		if err != nil {
			return err
		}
		go watchPairing(qr)
	} else {
		slog.Info("reusing the stored session", "jid", wa.Store.ID.String())
	}
	if err := wa.Connect(); err != nil {
		return err
	}
	defer wa.Disconnect()
	if command.kind == cliCall {
		go b.dialWhenReady(peer, command.video)
	} else {
		mode := "auto-reject"
		if command.accept {
			mode = "auto-accept"
		}
		videoSuffix := ""
		if command.video {
			videoSuffix = ", video"
		}
		slog.Warn(fmt.Sprintf("listening for calls (%s, %s%s). Ctrl+C to exit.", mode, audio.name(), videoSuffix))
	}
	if command.accept || command.kind == cliCall {
		b.spawnStdinUI()
	}
	<-ctx.Done()
	slog.Info("shutting down")
	return nil
}

func (b *bot) dialWhenReady(peer types.JID, video bool) {
	deadline := time.Now().Add(60 * time.Second)
	for !b.wa.IsLoggedIn() {
		if time.Now().After(deadline) || b.ctx.Err() != nil {
			slog.Warn("not connected within 60s, skipping outgoing call")
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	handle, err := b.placeOutgoingCall(peer, video)
	if err != nil {
		slog.Error(fmt.Sprintf("call failed: %v", err))
		return
	}
	b.state.registerHandle(handle.CallID(), handle)
}

const (
	sessionDBPath  = "whatsapp.db"
	sqlstoreDriver = "sqlite3"
)

func init() {
	sql.Register(sqlstoreDriver, &sqlite.Driver{})
}

func sessionDSN(path string) string {
	return "file:" + path + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
}

func openDevice(ctx context.Context, path string) (*sqlstore.Container, *store.Device, error) {
	container, err := sqlstore.New(ctx, sqlstoreDriver, sessionDSN(path), waLog.Noop)
	if err != nil {
		return nil, nil, fmt.Errorf("sqlite: %w", err)
	}
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		_ = container.Close()
		return nil, nil, fmt.Errorf("sqlite: %w", err)
	}
	return container, device, nil
}

func printQR(w io.Writer, code string, timeout time.Duration) {
	slog.Info("scan this QR with WhatsApp", "valid", timeout.String())
	qrterminal.GenerateWithConfig(code, qrterminal.Config{
		Level:          qrterminal.L,
		Writer:         w,
		HalfBlocks:     true,
		BlackChar:      qrterminal.BLACK_BLACK,
		WhiteBlackChar: qrterminal.WHITE_BLACK,
		WhiteChar:      qrterminal.WHITE_WHITE,
		BlackWhiteChar: qrterminal.BLACK_WHITE,
		QuietZone:      1,
	})
	fmt.Fprintln(w, code)
}

func watchPairing(qr <-chan whatsmeow.QRChannelItem) {
	for item := range qr {
		switch item.Event {
		case whatsmeow.QRChannelEventCode:
			printQR(os.Stderr, item.Code, item.Timeout)
		case whatsmeow.QRChannelEventError:
			slog.Error("pairing failed", "error", item.Error)
		default:
			slog.Info("pairing", "event", item.Event)
		}
	}
}

func run(ctx context.Context, argv []string) error {
	slog.Info(fmt.Sprintf("voip run pid=%d", os.Getpid()))
	command := parseCLI(argv)
	_, videoInputIsSet := os.LookupEnv("WA_VIDEO_INPUT")
	if videoSourceIsIgnored(command, videoInputIsSet) {
		slog.Warn("WA_VIDEO_INPUT is set, but --video is missing; outbound video is disabled. Keep --video on the same shell command line.")
	}
	switch command.kind {
	case cliLoopback:
		if command.video {
			opts, err := videoOptsFromProcessEnv()
			if err != nil {
				return err
			}
			return runVideoLoopback(ctx, opts)
		}
		return runLoopback(ctx, mediaFilesFromEnv())
	case cliListen:
		return runBot(ctx, command, types.JID{})
	case cliCall:
		peer, err := voip.ParseTarget(command.jid)
		if err != nil {
			return fmt.Errorf("bad jid: %w", err)
		}
		return runBot(ctx, command, peer)
	default:
		fmt.Fprintln(os.Stderr, usageText)
		return nil
	}
}

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	voip.SetLogger(slog.Default())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args); err != nil {
		slog.Error("voipcli failed", "error", err)
		os.Exit(1)
	}
}
