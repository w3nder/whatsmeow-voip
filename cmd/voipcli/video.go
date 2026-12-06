package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
)

const (
	defaultVideoWidth          uint32 = 1280
	defaultVideoHeight         uint32 = 720
	defaultVideoFPS            uint32 = 20
	defaultVideoBitrateKbps    uint32 = 1980
	videoVBVWindowMS           uint32 = 250
	defaultSinkFPS             uint32 = 15
	gopSeconds                 uint32 = 3
	h264Level31MaxFrameMBs     uint32 = 3600
	h264Level31MaxMBsPerSecond uint32 = 108_000
	h264BaselineLevel31MaxKbps uint32 = 14_000
	sourceChannelCap                  = 4
	sinkChannelCap                    = 2
	readChunk                         = 32 * 1024
	sinkWriteTimeout                  = 75 * time.Millisecond
	cameraProbeTimeout                = 2 * time.Second
	sourceReadyTimeout                = 5 * time.Second
)

func auNALTypes(au []byte) []byte {
	var types []byte
	for nal := range h264.SplitAnnexB(au) {
		types = append(types, h264.NalUnitType(nal))
	}
	return types
}

func parameterSetSummary(au []byte) (string, bool) {
	var sps, pps []byte
	for nal := range h264.SplitAnnexB(au) {
		switch h264.NalUnitType(nal) {
		case 7:
			if sps == nil {
				sps = nal
			}
		case 8:
			if pps == nil {
				pps = nal
			}
		}
	}
	if sps == nil {
		return "", false
	}
	codec := ""
	if len(sps) >= 4 {
		codec = hex.EncodeToString(sps[1:4])
	}
	return fmt.Sprintf("codec=avc1.%s SPS=%s PPS=%s", codec, hex.EncodeToString(sps), hex.EncodeToString(pps)), true
}

type videoQuality struct {
	width       uint32
	height      uint32
	fps         uint32
	bitrateKbps uint32
}

func divCeil(a, b uint32) uint32 {
	return a/b + min(a%b, 1)
}

func saturatingMul(a, b uint32) uint32 {
	product := uint64(a) * uint64(b)
	if product > uint64(^uint32(0)) {
		return ^uint32(0)
	}
	return uint32(product)
}

func newVideoQuality(width, height, fps, bitrateKbps uint32) (videoQuality, error) {
	if width == 0 || height == 0 || width%2 != 0 || height%2 != 0 {
		return videoQuality{}, errors.New("WA_VIDEO_SIZE must contain positive even dimensions (for yuv420p)")
	}
	if fps == 0 || fps > 60 || media.VideoClockRate%fps != 0 {
		return videoQuality{}, errors.New("WA_VIDEO_FPS must be a divisor of 90000 in the range 1..=60")
	}
	if bitrateKbps < 25 || bitrateKbps > h264BaselineLevel31MaxKbps {
		return videoQuality{}, errors.New("WA_VIDEO_BITRATE_KBPS must be in the range 25..=14000")
	}
	frameMBs := saturatingMul(divCeil(width, 16), divCeil(height, 16))
	if frameMBs > h264Level31MaxFrameMBs || saturatingMul(frameMBs, fps) > h264Level31MaxMBsPerSecond {
		return videoQuality{}, errors.New("WA_VIDEO_SIZE/FPS exceeds H.264 Level 3.1 (up to 1280x720@30)")
	}
	return videoQuality{width: width, height: height, fps: fps, bitrateKbps: bitrateKbps}, nil
}

func whatsappHD() videoQuality {
	return videoQuality{width: defaultVideoWidth, height: defaultVideoHeight, fps: defaultVideoFPS, bitrateKbps: defaultVideoBitrateKbps}
}

func (q videoQuality) size() string {
	return fmt.Sprintf("%dx%d", q.width, q.height)
}

func (q videoQuality) timestampStride() uint32 {
	return media.VideoClockRate / q.fps
}

func (q videoQuality) vbvBufferKbits() uint32 {
	return divCeil(saturatingMul(q.bitrateKbps, videoVBVWindowMS), 1000)
}

type cameraMode struct {
	inputFormat string
	width       uint32
	height      uint32
	compressed  bool
}

func (m cameraMode) size() string {
	return fmt.Sprintf("%dx%d", m.width, m.height)
}

func parseU32(value string) (uint32, error) {
	digits := strings.TrimPrefix(value, "+")
	if digits == "" || strings.HasPrefix(digits, "+") || strings.HasPrefix(digits, "-") {
		return 0, fmt.Errorf("invalid digit found in string")
	}
	n, err := strconv.ParseUint(digits, 10, 32)
	if err != nil {
		return 0, err
	}
	return uint32(n), nil
}

func parseVideoSize(value string) (uint32, uint32, error) {
	width, height, ok := strings.Cut(value, "x")
	if !ok {
		width, height, ok = strings.Cut(value, "X")
	}
	if !ok {
		return 0, 0, errors.New("WA_VIDEO_SIZE must use WIDTHxHEIGHT, for example 1280x720")
	}
	w, err := parseU32(width)
	if err != nil {
		return 0, 0, fmt.Errorf("WA_VIDEO_SIZE width is not an integer: %w", err)
	}
	h, err := parseU32(height)
	if err != nil {
		return 0, 0, fmt.Errorf("WA_VIDEO_SIZE height is not an integer: %w", err)
	}
	return w, h, nil
}

func envU32(lookup func(string) (string, bool), name string, def uint32) (uint32, error) {
	value, ok := lookup(name)
	if !ok {
		return def, nil
	}
	n, err := parseU32(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer: %w", name, err)
	}
	return n, nil
}

type videoInputKind uint8

const (
	videoInputWebcam videoInputKind = iota
	videoInputMedia
	videoInputTestSrc
)

type videoInput struct {
	kind      videoInputKind
	device    string
	hasDevice bool
	path      string
}

type videoSinkMode uint8

const (
	videoSinkWindow videoSinkMode = iota
	videoSinkFile
	videoSinkNone
)

type videoOpts struct {
	input   videoInput
	sink    videoSinkMode
	quality videoQuality
	sinkFPS uint32
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func videoOptsFromEnv(lookup func(string) (string, bool), exists func(string) bool) (videoOpts, error) {
	var input videoInput
	if v, ok := lookup("WA_VIDEO_INPUT"); !ok {
		input = videoInput{kind: videoInputWebcam}
	} else {
		switch {
		case v == "testsrc":
			input = videoInput{kind: videoInputTestSrc}
		case strings.HasPrefix(v, "/dev/"):
			input = videoInput{kind: videoInputWebcam, device: v, hasDevice: true}
		case strings.Contains(v, "://"):
			input = videoInput{kind: videoInputMedia, path: v}
		case exists(v):
			input = videoInput{kind: videoInputMedia, path: v}
		default:
			input = videoInput{kind: videoInputWebcam, device: v, hasDevice: true}
		}
	}
	sink := videoSinkWindow
	switch v, _ := lookup("WA_VIDEO_SINK"); v {
	case "file":
		sink = videoSinkFile
	case "none":
		sink = videoSinkNone
	}
	defaults := whatsappHD()
	width, height := defaults.width, defaults.height
	if value, ok := lookup("WA_VIDEO_SIZE"); ok {
		var err error
		if width, height, err = parseVideoSize(value); err != nil {
			return videoOpts{}, err
		}
	}
	fps, err := envU32(lookup, "WA_VIDEO_FPS", defaults.fps)
	if err != nil {
		return videoOpts{}, err
	}
	bitrate, err := envU32(lookup, "WA_VIDEO_BITRATE_KBPS", defaults.bitrateKbps)
	if err != nil {
		return videoOpts{}, err
	}
	quality, err := newVideoQuality(width, height, fps, bitrate)
	if err != nil {
		return videoOpts{}, err
	}
	sinkFPS, err := envU32(lookup, "WA_VIDEO_SINK_FPS", defaultSinkFPS)
	if err != nil {
		return videoOpts{}, err
	}
	if sinkFPS == 0 || sinkFPS > 60 {
		return videoOpts{}, errors.New("WA_VIDEO_SINK_FPS must be in the range 1..=60")
	}
	return videoOpts{input: input, sink: sink, quality: quality, sinkFPS: sinkFPS}, nil
}

func videoOptsFromProcessEnv() (videoOpts, error) {
	return videoOptsFromEnv(os.LookupEnv, pathExists)
}

func ensureTool(ctx context.Context, tool string) error {
	cmd := exec.CommandContext(ctx, tool, "-version")
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil, errors.As(err, &exitErr):
		return nil
	case errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("`%s` not found on PATH — install ffmpeg (pacman -S ffmpeg | apt install ffmpeg | brew install ffmpeg | winget install Gyan.FFmpeg) or run without --video", tool)
	default:
		return fmt.Errorf("probing `%s`: %w", tool, err)
	}
}

func parseCameraModes(output string) []cameraMode {
	var modes []cameraMode
	for line := range strings.Lines(output) {
		line = strings.TrimRight(line, "\r\n")
		kind, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		compressed := strings.Contains(kind, "Compressed")
		if !compressed && !strings.Contains(kind, "Raw") {
			continue
		}
		inputFormat, rest, ok := strings.Cut(rest, ":")
		if !ok {
			continue
		}
		_, sizes, ok := strings.Cut(rest, ":")
		if !ok {
			continue
		}
		for _, size := range strings.Fields(sizes) {
			width, height, err := parseVideoSize(size)
			if err != nil {
				continue
			}
			modes = append(modes, cameraMode{inputFormat: strings.TrimSpace(inputFormat), width: width, height: height, compressed: compressed})
		}
	}
	return modes
}

type cameraScore [5]uint64

func absDiff(a, b uint64) uint64 {
	if a > b {
		return a - b
	}
	return b - a
}

func boolU64(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

func cameraModeScore(mode cameraMode, quality videoQuality) cameraScore {
	exact := boolU64(mode.width != quality.width || mode.height != quality.height)
	aspectError := absDiff(uint64(mode.width)*uint64(quality.height), uint64(quality.width)*uint64(mode.height))
	modeArea := uint64(mode.width) * uint64(mode.height)
	targetArea := uint64(quality.width) * uint64(quality.height)
	needsUpscale := boolU64(modeArea < targetArea)
	var formatRank uint64
	switch {
	case mode.inputFormat == "mjpeg":
		formatRank = 0
	case mode.inputFormat == "h264":
		formatRank = 1
	case mode.compressed:
		formatRank = 2
	default:
		formatRank = 3
	}
	return cameraScore{exact, aspectError, needsUpscale, absDiff(modeArea, targetArea), formatRank}
}

func (s cameraScore) less(o cameraScore) bool {
	for i := range s {
		if s[i] != o[i] {
			return s[i] < o[i]
		}
	}
	return false
}

func chooseCameraMode(modes []cameraMode, quality videoQuality) (cameraMode, bool) {
	if len(modes) == 0 {
		return cameraMode{}, false
	}
	best := modes[0]
	bestScore := cameraModeScore(best, quality)
	for _, mode := range modes[1:] {
		if score := cameraModeScore(mode, quality); score.less(bestScore) {
			best, bestScore = mode, score
		}
	}
	return best, true
}

func probeLinuxCameraMode(ctx context.Context, device string, quality videoQuality) *cameraMode {
	probeCtx, cancel := context.WithTimeout(ctx, cameraProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, "ffmpeg", "-hide_banner", "-loglevel", "info", "-f", "v4l2", "-list_formats", "all", "-i", device)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case probeCtx.Err() != nil:
		slog.Warn(fmt.Sprintf("camera probe timed out for %s; using driver negotiation", device))
		return nil
	case err != nil && !errors.As(err, &exitErr):
		slog.Warn(fmt.Sprintf("cannot inspect camera %s (%v); using driver negotiation", device, err))
		return nil
	}
	mode, ok := chooseCameraMode(parseCameraModes(strings.ToValidUTF8(stderr.String(), "�")), quality)
	if !ok {
		slog.Warn(fmt.Sprintf("camera %s reported no usable modes; ffmpeg will negotiate before normalization", device))
		return nil
	}
	slog.Info(fmt.Sprintf("camera capture: %s %s -> normalized to %s @ %d fps", mode.inputFormat, mode.size(), quality.size(), quality.fps))
	return &mode
}

func normalizationFilter(q videoQuality) string {
	return fmt.Sprintf("scale=%[1]d:%[2]d:force_original_aspect_ratio=decrease:force_divisible_by=2:out_range=tv,pad=%[1]d:%[2]d:(ow-iw)/2:(oh-ih)/2,setsar=1,fps=%[3]d,format=yuv420p,setparams=range=limited:color_primaries=unknown:color_trc=unknown:colorspace=unknown", q.width, q.height, q.fps)
}

func inputArgs(input videoInput, quality videoQuality, mode *cameraMode) ([]string, error) {
	fps := strconv.FormatUint(uint64(quality.fps), 10)
	size := quality.size()
	switch input.kind {
	case videoInputTestSrc:
		return []string{"-re", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=%s:rate=%s", size, fps)}, nil
	case videoInputMedia:
		return []string{"-re", "-stream_loop", "-1", "-i", input.path}, nil
	}
	switch runtime.GOOS {
	case "linux":
		dev := "/dev/video0"
		if input.hasDevice {
			dev = input.device
		}
		args := []string{"-f", "v4l2"}
		captureSize := size
		if mode != nil {
			args = append(args, "-input_format", mode.inputFormat)
			captureSize = mode.size()
		}
		return append(args, "-framerate", fps, "-video_size", captureSize, "-i", dev), nil
	case "darwin":
		dev := "0"
		if input.hasDevice {
			dev = input.device
		}
		return []string{"-f", "avfoundation", "-framerate", fps, "-video_size", size, "-i", dev}, nil
	case "windows":
		if !input.hasDevice {
			return nil, errors.New("no default webcam name on Windows — list devices with `ffmpeg -list_devices true -f dshow -i dummy` and set WA_VIDEO_INPUT=<name>")
		}
		return []string{"-f", "dshow", "-rtbufsize", "64M", "-framerate", fps, "-video_size", size, "-i", "video=" + input.device}, nil
	default:
		return nil, errors.New("no webcam input mapping for this OS — use WA_VIDEO_INPUT=testsrc or a file")
	}
}

func encoderArgs(q videoQuality) []string {
	gop := strconv.FormatUint(uint64(saturatingMul(q.fps, gopSeconds)), 10)
	fps := strconv.FormatUint(uint64(q.fps), 10)
	bitrate := fmt.Sprintf("%dk", q.bitrateKbps)
	vbvBuffer := fmt.Sprintf("%dk", q.vbvBufferKbits())
	return []string{
		"-vf", normalizationFilter(q),
		"-r", fps,
		"-fps_mode", "cfr",
		"-c:v", "libx264",
		"-profile:v", "baseline",
		"-level:v", "3.1",
		"-pix_fmt", "yuv420p",
		"-preset", "veryfast",
		"-tune", "zerolatency",
		"-g", gop,
		"-keyint_min", gop,
		"-sc_threshold", "0",
		"-b:v", bitrate,
		"-maxrate", bitrate,
		"-bufsize", vbvBuffer,
		"-x264-params", "repeat-headers=1:sliced-threads=0:threads=1",
		"-bsf:v", "h264_metadata=aud=insert",
		"-an",
		"-f", "h264",
		"pipe:1",
	}
}

func spawnFFmpegEncoder(ctx context.Context, input videoInput, quality videoQuality, mode *cameraMode) (*exec.Cmd, io.ReadCloser, error) {
	in, err := inputArgs(input, quality, mode)
	if err != nil {
		return nil, nil, err
	}
	args := append([]string{"-hide_banner", "-loglevel", "error"}, in...)
	args = append(args, encoderArgs(quality)...)
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("spawn ffmpeg: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("spawn ffmpeg: %w", err)
	}
	return cmd, stdout, nil
}

type firstIDRGate struct {
	open bool
}

func (g *firstIDRGate) admit(au []byte) bool {
	g.open = g.open || h264.AuHasIDR(au)
	return g.open
}

func (g *firstIDRGate) isOpen() bool {
	return g.open
}

type ffmpegVideoSource struct {
	frames          *engine.Mailbox[[]byte]
	timestampStride uint32
	cancel          context.CancelFunc
}

func (s *ffmpegVideoSource) VideoFrames() *engine.Mailbox[[]byte] {
	return s.frames
}

func (s *ffmpegVideoSource) TimedVideoFrames() *engine.Mailbox[engine.TimedVideoFrame] {
	return nil
}

func (s *ffmpegVideoSource) RTPTimestampStride() uint32 {
	return s.timestampStride
}

func (s *ffmpegVideoSource) Close() {
	s.cancel()
}

func spawnVideoSource(ctx context.Context, opts videoOpts) (*ffmpegVideoSource, error) {
	if err := ensureTool(ctx, "ffmpeg"); err != nil {
		return nil, err
	}
	var mode *cameraMode
	if runtime.GOOS == "linux" && opts.input.kind == videoInputWebcam {
		device := "/dev/video0"
		if opts.input.hasDevice {
			device = opts.input.device
		}
		mode = probeLinuxCameraMode(ctx, device, opts.quality)
	}
	slog.Info(fmt.Sprintf("encoder output: %dx%d @ %d fps, %d kbps capped, %d ms VBV, H.264 baseline level 3.1", opts.quality.width, opts.quality.height, opts.quality.fps, opts.quality.bitrateKbps, videoVBVWindowMS))
	srcCtx, cancel := context.WithCancel(ctx)
	cmd, stdout, err := spawnFFmpegEncoder(srcCtx, opts.input, opts.quality, mode)
	if err != nil {
		cancel()
		return nil, err
	}
	frames := engine.NewBoundedMailbox[[]byte](sourceChannelCap)
	ready := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer frames.Close()
		defer func() {
			cancel()
			_ = cmd.Wait()
		}()
		runVideoSourceReader(stdout, frames, ready)
	}()
	var readiness error
	timer := time.NewTimer(sourceReadyTimeout)
	defer timer.Stop()
	select {
	case result := <-ready:
		if result != nil {
			readiness = fmt.Errorf("video source failed before ready: %w", result)
		}
	case <-done:
		select {
		case result := <-ready:
			if result != nil {
				readiness = fmt.Errorf("video source failed before ready: %w", result)
			}
		default:
			readiness = errors.New("video source ended before its first IDR")
		}
	case <-timer.C:
		readiness = fmt.Errorf("video source produced no IDR within %ds", int(sourceReadyTimeout.Seconds()))
	}
	if readiness != nil {
		cancel()
		<-done
		return nil, readiness
	}
	return &ffmpegVideoSource{frames: frames, timestampStride: opts.quality.timestampStride(), cancel: cancel}, nil
}

func runVideoSourceReader(stdout io.Reader, frames *engine.Mailbox[[]byte], ready chan<- error) {
	var splitter h264.AnnexBAuSplitter
	buf := make([]byte, readChunk)
	var aus [][]byte
	var startup firstIDRGate
	readySent := false
	signalReady := func(err error) {
		if !readySent {
			readySent = true
			ready <- err
		}
	}
	dropping := false
	var made, dropped, sent uint64
	loggedParameterSets := false
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			aus = splitter.Push(buf[:n], aus[:0])
			for _, au := range aus {
				made++
				wasReady := startup.isOpen()
				if !startup.admit(au) {
					dropped++
					continue
				}
				firstIDR := !wasReady
				if !loggedParameterSets {
					if summary, ok := parameterSetSummary(au); ok {
						slog.Info(fmt.Sprintf("OUT H.264: %s NALs=%v", summary, auNALTypes(au)))
						loggedParameterSets = true
					}
				}
				if dropping {
					if !h264.AuHasIDR(au) {
						dropped++
						continue
					}
					dropping = false
				}
				if sent%30 == 0 {
					slog.Debug(fmt.Sprintf("OUT video: %d AUs queued (%d source-dropped) | %dB, NALs %v, keyframe=%t", sent, dropped, len(au), auNALTypes(au), h264.AuHasIDR(au)))
				}
				isIDR := h264.AuHasIDR(au)
				auBytes := len(au)
				switch err := frames.TrySend(au); {
				case err == nil:
					if isIDR {
						slog.Debug(fmt.Sprintf("OUT IDR queued: source AU #%d, wire AU #%d, %d bytes", made, sent, auBytes))
					}
					sent++
					if firstIDR {
						signalReady(nil)
					}
				case errors.Is(err, engine.ErrMailboxFull):
					dropped++
					dropping = true
				default:
					return
				}
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				slog.Warn(fmt.Sprintf("video source read failed: %v", err))
				signalReady(err)
			}
			break
		}
	}
	if last, ok := splitter.Finish(); ok {
		made++
		wasReady := startup.isOpen()
		if startup.admit(last) {
			firstIDR := !wasReady
			switch err := frames.TrySend(last); {
			case err == nil:
				if firstIDR {
					signalReady(nil)
				}
			case errors.Is(err, engine.ErrMailboxFull):
				dropped++
			default:
				return
			}
		} else {
			dropped++
		}
	}
	signalReady(errors.New("encoder ended before its first IDR"))
	slog.Warn(fmt.Sprintf("video source ended (%d AUs, %d dropped)", made, dropped))
}

func orientationFilter(orientation uint8) (string, bool) {
	switch orientation & 0x03 {
	case 1:
		return "transpose=cclock", true
	case 2:
		return "hflip,vflip", true
	case 3:
		return "transpose=clock", true
	default:
		return "", false
	}
}

func ffplayArgs(tag string, frameRate uint32, orientation uint8) []string {
	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-avioflags", "direct",
		"-fflags", "nobuffer",
		"-flags", "low_delay",
		"-probesize", "32",
		"-analyzeduration", "0",
		"-fpsprobesize", "0",
		"-max_delay", "0",
		"-framedrop",
		"-use_wallclock_as_timestamps", "1",
		"-window_title", "WA Video " + tag,
		"-f", "h264",
		"-framerate", strconv.FormatUint(uint64(frameRate), 10),
	}
	if filter, ok := orientationFilter(orientation); ok {
		args = append(args, "-vf", filter)
	}
	return append(args, "-i", "pipe:0")
}

type ffplayProcess struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	cancel   context.CancelFunc
	inflight chan error
}

func spawnFFplay(ctx context.Context, tag string, frameRate uint32, orientation uint8) (*ffplayProcess, error) {
	playCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(playCtx, "ffplay", ffplayArgs(tag, frameRate, orientation)...)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("spawn ffplay: %w", err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("spawn ffplay: %w", err)
	}
	return &ffplayProcess{cmd: cmd, stdin: stdin, cancel: cancel}, nil
}

func (p *ffplayProcess) kill() {
	p.cancel()
	_ = p.stdin.Close()
	go func() { _ = p.cmd.Wait() }()
}

func (p *ffplayProcess) write(data []byte) (bool, error) {
	timer := time.NewTimer(sinkWriteTimeout)
	defer timer.Stop()
	if p.inflight != nil {
		select {
		case err := <-p.inflight:
			p.inflight = nil
			if err != nil {
				return false, err
			}
		case <-timer.C:
			return true, nil
		}
	}
	result := make(chan error, 1)
	go func() {
		_, err := p.stdin.Write(data)
		result <- err
	}()
	select {
	case err := <-result:
		return false, err
	case <-timer.C:
		p.inflight = result
		return true, nil
	}
}

type sinkTargetKind uint8

const (
	sinkTargetWindow sinkTargetKind = iota + 1
	sinkTargetFile
	sinkTargetNone
)

type sinkTarget struct {
	kind   sinkTargetKind
	player *ffplayProcess
	file   *os.File
	path   string
}

func (t *sinkTarget) close() {
	if t == nil {
		return
	}
	if t.player != nil {
		t.player.kill()
	}
	if t.file != nil {
		_ = t.file.Close()
	}
}

type videoSink struct {
	frames *engine.Mailbox[h264.VideoFrame]
}

func (s *videoSink) VideoPlayout() *engine.Mailbox[h264.VideoFrame] {
	return s.frames
}

func spawnVideoSink(ctx context.Context, opts videoOpts, tag string, onLoss func()) (*videoSink, error) {
	wantWindow := opts.sink == videoSinkWindow
	wantFile := opts.sink == videoSinkFile
	useWindow := wantWindow && ensureTool(ctx, "ffplay") == nil
	if wantWindow && !useWindow {
		slog.Warn("ffplay not found — recording received video to a .h264 file instead")
	}
	frames := engine.NewBoundedMailbox[h264.VideoFrame](sinkChannelCap)
	sinkFPS := opts.sinkFPS
	go func() {
		var target *sinkTarget
		defer func() { target.close() }()
		dropping := false
		lastOrientation := uint8(0)
		var playerOrientation, pendingOrientation *uint8
		var recv uint64
		loggedParameterSets := false
		for {
			frame, err := frames.Recv(ctx)
			if err != nil {
				return
			}
			if !loggedParameterSets {
				if summary, ok := parameterSetSummary(frame.Data); ok {
					slog.Info(fmt.Sprintf("IN  H.264: %s nals=%v", summary, auNALTypes(frame.Data)))
					loggedParameterSets = true
				}
			}
			if recv%30 == 0 {
				slog.Debug(fmt.Sprintf("IN  video: %d AUs recv | %dB, NALs %v, keyframe=%t", recv, len(frame.Data), auNALTypes(frame.Data), h264.AuHasIDR(frame.Data)))
			}
			recv++
			orientation := frame.Orientation & 0x03
			if orientation != lastOrientation {
				lastOrientation = orientation
				slog.Info(fmt.Sprintf("peer camera orientation changed to %d° — correcting preview", uint32(orientation)*90))
				if target != nil && target.kind == sinkTargetWindow {
					pendingOrientation = nil
					if playerOrientation == nil || *playerOrientation != orientation {
						o := orientation
						pendingOrientation = &o
					}
				}
			}
			if target == nil {
				switch {
				case useWindow:
					player, err := spawnFFplay(ctx, tag, sinkFPS, orientation)
					if err != nil {
						slog.Warn(fmt.Sprintf("ffplay spawn failed (%v); discarding video", err))
						target = &sinkTarget{kind: sinkTargetNone}
					} else {
						o := orientation
						playerOrientation = &o
						target = &sinkTarget{kind: sinkTargetWindow, player: player}
					}
				case wantFile || wantWindow:
					path := "wa-video-" + tag + ".h264"
					f, err := os.Create(path)
					if err != nil {
						slog.Warn(fmt.Sprintf("cannot create %s (%v); discarding video", path, err))
						target = &sinkTarget{kind: sinkTargetNone}
					} else {
						slog.Info(fmt.Sprintf("recording received video to %s (replay: ffplay -f h264 %s)", path, path))
						target = &sinkTarget{kind: sinkTargetFile, file: f, path: path}
					}
				default:
					target = &sinkTarget{kind: sinkTargetNone}
				}
			}
			if pendingOrientation != nil && target.kind == sinkTargetWindow && h264.AuHasIDR(frame.Data) {
				next := *pendingOrientation
				player, err := spawnFFplay(ctx, tag, sinkFPS, next)
				if err != nil {
					slog.Warn(fmt.Sprintf("cannot rotate ffplay preview (%v); keeping current window", err))
					pendingOrientation = nil
				} else {
					target.close()
					target = &sinkTarget{kind: sinkTargetWindow, player: player}
					playerOrientation = &next
					pendingOrientation = nil
					dropping = false
				}
			}
			if dropping {
				if !h264.AuHasIDR(frame.Data) {
					continue
				}
				dropping = false
			}
			switch target.kind {
			case sinkTargetWindow:
				timedOut, err := target.player.write(frame.Data)
				switch {
				case timedOut:
					dropping = true
					if onLoss != nil {
						onLoss()
					}
				case err != nil:
					slog.Warn(fmt.Sprintf("ffplay pipe failed (%v); discarding further video", err))
					target.close()
					target = &sinkTarget{kind: sinkTargetNone}
					playerOrientation = nil
					pendingOrientation = nil
				}
			case sinkTargetFile:
				if _, err := target.file.Write(frame.Data); err != nil {
					slog.Warn(fmt.Sprintf("write to %s failed (%v); discarding further video", target.path, err))
					target.close()
					target = &sinkTarget{kind: sinkTargetNone}
				}
			}
		}
	}()
	return &videoSink{frames: frames}, nil
}

func runVideoLoopback(ctx context.Context, opts videoOpts) error {
	src, err := spawnVideoSource(ctx, opts)
	if err != nil {
		return err
	}
	defer src.Close()
	sinkCtx, cancelSink := context.WithCancel(ctx)
	defer cancelSink()
	sink, err := spawnVideoSink(sinkCtx, opts, "loopback", nil)
	if err != nil {
		return err
	}
	slog.Info("video loopback running — Ctrl+C to stop")
	var n uint64
	for {
		au, err := src.frames.Recv(ctx)
		if ctx.Err() != nil {
			slog.Info("stopping video loopback (Ctrl+C)")
			return nil
		}
		if err != nil {
			return errors.New("video source ended")
		}
		if err := sink.frames.Send(ctx, h264.NewVideoFrame(au)); err != nil {
			if ctx.Err() != nil {
				slog.Info("stopping video loopback (Ctrl+C)")
				return nil
			}
			return errors.New("video sink closed")
		}
		n++
		if n%uint64(opts.quality.fps*10) == 0 {
			slog.Info(fmt.Sprintf("%d AUs piped through the video plumbing (%ds)", n, n/uint64(opts.quality.fps)))
		}
	}
}

type deferredKeyframeSlot struct {
	mu     sync.Mutex
	handle keyframeRequester
}

type keyframeRequester interface {
	RequestPeerKeyframe(engine.MediaKeyframeUrgency)
}

func (s *deferredKeyframeSlot) set(handle keyframeRequester) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.handle == nil {
		s.handle = handle
	}
}

func (s *deferredKeyframeSlot) get() keyframeRequester {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.handle
}

func keyframeRecovery(handle keyframeRequester) func() {
	return func() { handle.RequestPeerKeyframe(engine.MediaKeyframeCoalesced) }
}

func deferredKeyframeRecovery() (func(), *deferredKeyframeSlot) {
	slot := &deferredKeyframeSlot{}
	hook := func() {
		if handle := slot.get(); handle != nil {
			handle.RequestPeerKeyframe(engine.MediaKeyframeCoalesced)
		}
	}
	return hook, slot
}
