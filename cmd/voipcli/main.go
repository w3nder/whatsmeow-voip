package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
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
	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/mlow"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

const (
	frameSamples = voip.WAFrameSamples
	loopbackSSRC = 0x5741_0001
	usageText    = "usage: voipcli <loopback | listen [accept] | call <jid>> [--video]"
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
	audioOpusNative
)

func audioModeFromEnv(lookup func(string) (string, bool)) (audioMode, error) {
	codec, ok := lookup("WA_AUDIO_CODEC")
	if !ok || strings.EqualFold(codec, "mlow") {
		return audioMLOW, nil
	}
	if strings.EqualFold(codec, "opus") {
		profile, _ := lookup("WA_AUDIO_PROFILE")
		switch strings.ToLower(profile) {
		case "", "native", "standard", "pt120":
			return audioOpusNative, nil
		default:
			return 0, fmt.Errorf("unknown WA_AUDIO_PROFILE=%q; this build supports only native", profile)
		}
	}
	return 0, fmt.Errorf("WA_AUDIO_CODEC=%q is unavailable in this build", codec)
}

func (m audioMode) name() string {
	if m == audioOpusNative {
		return "opus-native/pt120"
	}
	return "mlow"
}

func (m audioMode) format() media.AudioFormat {
	if m == audioOpusNative {
		return media.AudioFormatOpus16kHz60ms
	}
	return media.AudioFormatMLOW16kHz60ms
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
}

func newCallState() *callState {
	return &callState{
		handles:                 make(map[string]*voip.CallHandle),
		videoUI:                 make(map[string]videoUI),
		starting:                make(map[string]struct{}),
		terminatedDuringStartup: make(map[string]struct{}),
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
		slog.Info("discarded media startup for already-ended call", "call_id", callID)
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
		slog.Info("call media ended", "call_id", callID)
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

type mediaFiles struct {
	input       string
	output      string
	videoInput  string
	videoOutput string
}

func mediaFilesFromEnv() mediaFiles {
	return mediaFiles{
		input:       os.Getenv("WA_PCM_INPUT"),
		output:      os.Getenv("WA_PCM_OUTPUT"),
		videoInput:  os.Getenv("WA_VIDEO_INPUT"),
		videoOutput: os.Getenv("WA_VIDEO_OUTPUT"),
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

func splitAccessUnits(stream []byte) [][]byte {
	var units [][]byte
	var current []byte
	sawVCL := false
	flush := func() {
		if len(current) > 0 && sawVCL {
			units = append(units, current)
		}
		current = nil
		sawVCL = false
	}
	for nal := range h264.SplitAnnexB(stream) {
		if len(nal) == 0 {
			continue
		}
		kind := h264.NalUnitType(nal)
		isVCL := kind >= 1 && kind <= 5
		if kind == 9 || (sawVCL && (isVCL || kind == 6 || kind == 7 || kind == 8)) {
			flush()
		}
		current = append(current, 0, 0, 0, 1)
		current = append(current, nal...)
		sawVCL = sawVCL || isVCL
	}
	flush()
	return units
}

type callMedia struct {
	audio *voip.PCMAudio
	video *voip.VideoPipe
}

func (m audioMode) callOptions(cm callMedia) voip.CallOptions {
	opts := voip.CallOptions{AudioSource: cm.audio, AudioSink: cm.audio, StandardOpus: m == audioOpusNative}
	if cm.video != nil {
		opts.VideoSource, opts.VideoSink = cm.video, cm.video
	}
	return opts
}

func startCallMedia(video bool) (callMedia, error) {
	cm := callMedia{audio: voip.NewPCMAudio(8, 8)}
	if video {
		cm.video = voip.NewVideoPipe(3000, false)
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

func pumpCallMedia(ctx context.Context, files mediaFiles, callID string, cm callMedia) {
	if files.input != "" {
		pumpPCMInput(ctx, files.input, cm.audio)
	}
	out, err := openOutput(files.output, callID)
	if err != nil {
		slog.Warn("cannot open PCM output", "error", err)
	} else {
		go func() {
			defer out.Close()
			_ = voip.DrainPCM16(ctx, cm.audio, out)
		}()
	}
	if cm.video == nil {
		return
	}
	if files.videoInput != "" {
		go sendVideoFile(ctx, files.videoInput, cm.video)
	}
	if files.videoOutput != "" {
		go receiveVideo(ctx, files.videoOutput, callID, cm.video)
	}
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

func sendVideoFile(ctx context.Context, path string, pipe *voip.VideoPipe) {
	data, err := os.ReadFile(path)
	if err != nil {
		slog.Warn("cannot read video input", "error", err)
		return
	}
	units := splitAccessUnits(data)
	if len(units) == 0 {
		slog.Warn("video input holds no H.264 access units", "path", path)
		return
	}
	ticker := time.NewTicker(time.Second / 30)
	defer ticker.Stop()
	for i := 0; ; i = (i + 1) % len(units) {
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
		if err := pipe.SendAccessUnit(ctx, units[i]); err != nil {
			return
		}
	}
}

func receiveVideo(ctx context.Context, path, callID string, pipe *voip.VideoPipe) {
	out, err := openOutput(path, callID)
	if err != nil {
		slog.Warn("cannot open video output", "error", err)
		return
	}
	defer out.Close()
	for {
		frame, err := pipe.Receive(ctx)
		if err != nil {
			return
		}
		if _, err := out.Write(frame.Data); err != nil {
			return
		}
	}
}

func runLoopback(ctx context.Context, files mediaFiles) error {
	slog.Info("voip loopback: PCM -> MLOW -> E2E-SRTP protect/unprotect -> MLOW -> PCM")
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
	enc := mlow.NewEncoder()
	dec := mlow.NewDecoder()
	reader := bufio.NewReader(in)
	raw := make([]byte, frameSamples*2)
	frames := 0
	for ctx.Err() == nil {
		if _, err := io.ReadFull(reader, raw); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			return err
		}
		pcm := make([]int16, frameSamples)
		for i := range pcm {
			pcm[i] = int16(uint16(raw[2*i]) | uint16(raw[2*i+1])<<8)
		}
		payload, err := enc.EncodeInt16Into(nil, pcm)
		if err != nil {
			return err
		}
		packet := send.ProtectAudio(payload)
		if _, decoded, ok := recv.UnprotectAudio(packet); ok {
			pcmOut := voip.Float32ToPCM16(dec.Decode(decoded))
			buf := make([]byte, 2*len(pcmOut))
			for i, sample := range pcmOut {
				buf[2*i] = byte(sample)
				buf[2*i+1] = byte(uint16(sample) >> 8)
			}
			if _, err := out.Write(buf); err != nil {
				return err
			}
		}
		frames++
		if frames%100 == 0 {
			slog.Info("frames piped through the voip stack", "frames", frames, "seconds", frames*60/1000)
		}
	}
	return nil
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

func (b *bot) logEvents(callID string, handle *voip.CallHandle) {
	events := handle.TakeEvents()
	if events == nil {
		return
	}
	go func() {
		for {
			event, err := events.Recv(b.ctx)
			if err != nil {
				return
			}
			switch evt := event.(type) {
			case engine.PeerVideoStateChangedEvent:
				slog.Info("peer video state", "call_id", callID, "state", evt.State)
				if evt.UpgradeToken != nil {
					b.state.markVideo(callID, &videoUI{kind: videoUIPendingPeerRequest, request: *evt.UpgradeToken})
					slog.Info("peer requests video; press v + Enter to accept", "call_id", callID)
				}
			case engine.VideoKeyframeNeededEvent:
				handle.RequestPeerKeyframe(engine.MediaKeyframeCoalesced)
			default:
				slog.Info("call event", "call_id", callID, "event", fmt.Sprintf("%T", event))
			}
		}
	}()
}

func (b *bot) startMedia(callID string, start func(voip.CallOptions) (*voip.CallHandle, error)) (*voip.CallHandle, error) {
	cm, err := startCallMedia(b.video)
	if err != nil {
		return nil, err
	}
	handle, err := start(b.audio.callOptions(cm))
	if err != nil {
		cm.audio.Close()
		return nil, err
	}
	if callID == "" {
		callID = handle.CallID()
	}
	mediaCtx, cancel := context.WithCancel(b.ctx)
	go func() {
		<-handle.Ended()
		cancel()
	}()
	pumpCallMedia(mediaCtx, b.files, callID, cm)
	if b.video {
		b.state.markVideo(callID, &videoUI{kind: videoUIActive})
	}
	b.logEvents(callID, handle)
	return handle, nil
}

func (b *bot) respondToOffer(call *signaling.IncomingCall) {
	offer, ok := call.Action.(signaling.OfferAction)
	if !ok {
		return
	}
	action := "rejecting"
	if b.accept {
		action = "accepting"
	}
	slog.Info("incoming call", "call_id", offer.CallID, "from", call.From.String(), "action", action)
	if !b.accept {
		if err := b.client.Reject(b.ctx, call); err != nil {
			slog.Warn("send reject failed", "error", err)
		}
		return
	}
	rate := b.audio.format().SignalingRate
	if len(offer.Audio) > 0 {
		offered := false
		for _, codec := range offer.Audio {
			if strings.EqualFold(codec.Enc, "opus") && codec.Rate == rate {
				offered = true
			}
		}
		if !offered {
			_ = b.client.Reject(b.ctx, call)
			slog.Warn("peer did not offer the selected signaling rate", "audio", b.audio.name(), "rate", rate)
			return
		}
	}
	b.state.beginCallStartup(offer.CallID)
	go func() {
		handle, err := b.startMedia(offer.CallID, func(opts voip.CallOptions) (*voip.CallHandle, error) {
			if b.video && !offer.IsVideo {
				opts.VideoSource, opts.VideoSink = nil, nil
			}
			return b.client.Accept(b.ctx, call, voip.AcceptOptions{CallOptions: opts, LocalOnlyOnCancel: true})
		})
		if err != nil {
			peerEnded := b.state.completeCallStartup(offer.CallID)
			slog.Error("accept failed", "call_id", offer.CallID, "error", err)
			if shouldRejectFailedMediaStart(stageFacade, peerEnded) {
				_ = b.client.Reject(b.ctx, call)
			}
			return
		}
		b.state.registerHandle(offer.CallID, handle)
	}()
}

func (b *bot) handleEvent(evt any) {
	switch e := evt.(type) {
	case *signaling.IncomingCall:
		if _, ok := e.Action.(signaling.OfferAction); ok {
			b.respondToOffer(e)
			return
		}
		if term, ok := e.Action.(signaling.TerminateAction); ok {
			b.state.recordPeerTerminate(term.CallID)
			slog.Info("peer terminated", "call_id", term.CallID)
		}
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

func (b *bot) runStdinUI() {
	if !stdinUIEnabled(b.files, stdinIsTerminal()) {
		return
	}
	slog.Info("during a call: v + Enter toggles video, q + Enter hangs up")
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		callID, handle, ui := b.state.mostRecent()
		if handle == nil {
			slog.Info("no live call")
			continue
		}
		switch line {
		case "v":
			b.toggleVideo(callID, handle, ui)
		case "q":
			slog.Info("hanging up", "call_id", callID)
			term := handle.Terminate(b.ctx)
			switch term.Kind {
			case voip.CallTerminationLocalOnly:
				slog.Warn("terminate to the peer is unconfirmed; ended locally", "error", term.Err)
			case voip.CallTerminationPartlyNotified:
				slog.Warn("terminate partly delivered", "notified", term.Notified, "unconfirmed", term.Unconfirmed)
			}
		case "":
		default:
			slog.Info("unknown command; v toggles video, q hangs up", "input", line)
		}
	}
}

func (b *bot) toggleVideo(callID string, handle *voip.CallHandle, ui *videoUI) {
	switch {
	case ui != nil && ui.kind == videoUIActive:
		if err := handle.StopVideo(b.ctx); err != nil {
			slog.Warn("stop video failed", "error", err)
			return
		}
		b.state.markVideo(callID, nil)
	default:
		pipe := voip.NewVideoPipe(3000, false)
		mediaCtx, cancel := context.WithCancel(b.ctx)
		go func() {
			<-handle.Ended()
			cancel()
		}()
		var err error
		if ui != nil && ui.kind == videoUIPendingPeerRequest {
			err = handle.AcceptVideo(b.ctx, ui.request, pipe, pipe)
		} else {
			err = handle.StartVideo(b.ctx, pipe, pipe)
		}
		if err != nil {
			cancel()
			slog.Warn("video upgrade failed", "error", err)
			return
		}
		if b.files.videoInput != "" {
			go sendVideoFile(mediaCtx, b.files.videoInput, pipe)
		}
		if b.files.videoOutput != "" {
			go receiveVideo(mediaCtx, b.files.videoOutput, callID, pipe)
		}
		b.state.markVideo(callID, &videoUI{kind: videoUIActive})
	}
}

func runBot(ctx context.Context, command cliCommand) error {
	audio, err := audioModeFromEnv(os.LookupEnv)
	if err != nil {
		return err
	}
	slog.Info("selected audio", "codec", audio.name(), "signaling_rate", audio.format().SignalingRate)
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
		peer, err := voip.ParseTarget(command.jid)
		if err != nil {
			return fmt.Errorf("bad jid: %w", err)
		}
		go b.placeOutgoingCall(peer)
	} else {
		mode := "auto-reject"
		if command.accept {
			mode = "auto-accept"
		}
		slog.Warn("listening for calls; Ctrl+C to exit", "mode", mode, "audio", audio.name(), "video", command.video)
	}
	if command.accept || command.kind == cliCall {
		go b.runStdinUI()
	}
	<-ctx.Done()
	slog.Info("shutting down")
	return nil
}

func (b *bot) placeOutgoingCall(peer types.JID) {
	deadline := time.Now().Add(60 * time.Second)
	for !b.wa.IsLoggedIn() {
		if time.Now().After(deadline) || b.ctx.Err() != nil {
			slog.Warn("not connected within 60s, skipping outgoing call")
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	handle, err := b.startMedia("", func(opts voip.CallOptions) (*voip.CallHandle, error) {
		return b.client.CallDirect(b.ctx, peer, opts)
	})
	if err != nil {
		slog.Error("call failed", "error", err)
		return
	}
	callID := handle.CallID()
	slog.Info("calling", "call_id", callID, "peer", peer.String())
	b.state.registerHandle(callID, handle)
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
	command := parseCLI(argv)
	if videoSourceIsIgnored(command, os.Getenv("WA_VIDEO_INPUT") != "") {
		slog.Warn("WA_VIDEO_INPUT is set, but --video is missing; outbound video is disabled")
	}
	switch command.kind {
	case cliLoopback:
		if command.video {
			return errors.New("video loopback requires a camera pipeline; use listen or call with --video")
		}
		return runLoopback(ctx, mediaFilesFromEnv())
	case cliListen, cliCall:
		return runBot(ctx, command)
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
