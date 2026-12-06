package main

import (
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"

	voip "github.com/w3nder/whatsmeow-voip"
	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/examples/internal/session"
	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

const (
	usage   = "uso: video [-db whatsapp.db] [-in entrada.pcm] [-out recebido.pcm] [-video arquivo.mp4] [-video-out recebido.h264] listen | call <numero>"
	fps     = 20
	bitrate = "1980k"
)

type options struct {
	audioIn  string
	audioOut string
	videoIn  string
	videoOut string
}

func main() {
	db := flag.String("db", "whatsapp.db", "arquivo da sessão do WhatsApp")
	audioIn := flag.String("in", "", "PCM s16le 16 kHz mono enviado na chamada")
	audioOut := flag.String("out", "recebido.pcm", "PCM s16le 16 kHz mono gravado da chamada")
	videoIn := flag.String("video", "", "vídeo enviado na chamada; vazio usa uma imagem de teste")
	videoOut := flag.String("video-out", "recebido.h264", "vídeo H.264 gravado da chamada")
	flag.Parse()
	voip.SetLogger(slog.Default())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	opts := options{audioIn: *audioIn, audioOut: *audioOut, videoIn: *videoIn, videoOut: *videoOut}
	if err := run(ctx, flag.Args(), *db, opts); err != nil {
		slog.Error("falhou", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, db string, opts options) error {
	if len(args) == 0 || (args[0] == "call" && len(args) < 2) || (args[0] != "call" && args[0] != "listen") {
		return errors.New(usage)
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return errors.New("ffmpeg não encontrado no PATH")
	}
	s, err := session.Open(ctx, db)
	if err != nil {
		return err
	}
	defer s.Close()
	if args[0] == "listen" {
		return listen(ctx, s, opts)
	}
	return call(ctx, s, args[1], opts)
}

func listen(ctx context.Context, s *session.Session, opts options) error {
	var calls sync.WaitGroup
	s.WA.AddEventHandler(func(evt any) {
		incoming, ok := evt.(*signaling.IncomingCall)
		if !ok {
			return
		}
		offer, ok := incoming.Action.(signaling.OfferAction)
		if !ok {
			return
		}
		calls.Go(func() { answer(ctx, s.Calls, incoming, offer.IsVideo, opts) })
	})
	slog.Info("aguardando ligações, Ctrl+C para sair")
	<-ctx.Done()
	calls.Wait()
	return nil
}

func answer(ctx context.Context, client *voip.Client, incoming *signaling.IncomingCall, isVideo bool, opts options) {
	slog.Info("atendendo", "de", incoming.From.String(), "video", isVideo)
	c := newCall(ctx, opts)
	callOpts := voip.CallOptions{AudioSource: c.audio, AudioSink: c.audio}
	if isVideo {
		pipe, err := c.startVideo()
		if err != nil {
			c.close()
			slog.Error("vídeo local falhou", "error", err)
			_ = client.Reject(ctx, incoming)
			return
		}
		callOpts.VideoSource, callOpts.VideoSink = pipe, pipe
	}
	handle, err := client.Accept(ctx, incoming, voip.AcceptOptions{CallOptions: callOpts})
	if err != nil {
		c.close()
		slog.Error("não foi possível atender", "error", err)
		_ = client.Reject(ctx, incoming)
		return
	}
	c.run(handle)
}

func call(ctx context.Context, s *session.Session, target string, opts options) error {
	peer, err := voip.ParseTarget(target)
	if err != nil {
		return err
	}
	if err := s.WaitLoggedIn(ctx); err != nil {
		return err
	}
	c := newCall(ctx, opts)
	pipe, err := c.startVideo()
	if err != nil {
		c.close()
		return err
	}
	handle, err := s.Calls.CallDirect(ctx, peer, voip.CallOptions{
		AudioSource: c.audio,
		AudioSink:   c.audio,
		VideoSource: pipe,
		VideoSink:   pipe,
	})
	if err != nil {
		c.close()
		return err
	}
	slog.Info("chamada de vídeo", "para", peer.String())
	c.run(handle)
	return nil
}

type activeCall struct {
	parent context.Context
	ctx    context.Context
	cancel context.CancelFunc
	opts   options
	audio  *voip.PCMAudio
	mu     sync.Mutex
	pipe   *voip.VideoPipe
}

func newCall(parent context.Context, opts options) *activeCall {
	ctx, cancel := context.WithCancel(parent)
	return &activeCall{parent: parent, ctx: ctx, cancel: cancel, opts: opts, audio: voip.NewPCMAudio(8, 8)}
}

func (c *activeCall) close() {
	c.cancel()
	c.audio.Close()
	if pipe := c.videoPipe(); pipe != nil {
		pipe.Close()
	}
}

func (c *activeCall) videoPipe() *voip.VideoPipe {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pipe
}

func (c *activeCall) startVideo() (*voip.VideoPipe, error) {
	pipe := voip.NewVideoPipe(media.VideoClockRate/fps, false)
	if err := encodeVideo(c.ctx, c.opts.videoIn, pipe); err != nil {
		pipe.Close()
		return nil, err
	}
	c.mu.Lock()
	c.pipe = pipe
	c.mu.Unlock()
	go func() {
		if err := saveVideo(c.ctx, c.opts.videoOut, pipe); err != nil {
			slog.Warn("gravação de vídeo parou", "error", err)
		}
	}()
	return pipe, nil
}

func (c *activeCall) run(handle *voip.CallHandle) {
	defer c.close()
	if c.opts.audioIn != "" {
		go func() {
			if err := sendPCM(c.ctx, c.opts.audioIn, c.audio); err != nil {
				slog.Warn("envio de áudio parou", "error", err)
			}
		}()
	}
	if c.opts.audioOut != "" {
		go func() {
			if err := recordPCM(c.ctx, c.opts.audioOut, c.audio); err != nil {
				slog.Warn("gravação de áudio parou", "error", err)
			}
		}()
	}
	if c.videoPipe() != nil {
		handle.RequestPeerKeyframe(engine.MediaKeyframeImmediate)
	}
	go c.watchEvents(handle)
	slog.Info("chamada em andamento", "id", handle.CallID())
	select {
	case <-handle.Ended():
		slog.Info("o outro lado desligou")
	case <-c.parent.Done():
		hangup(handle)
	}
}

func (c *activeCall) watchEvents(handle *voip.CallHandle) {
	events := handle.TakeEvents()
	if events == nil {
		return
	}
	for event := range events.All(c.ctx) {
		ev, ok := event.(engine.PeerVideoStateChangedEvent)
		if !ok {
			continue
		}
		switch ev.State {
		case signaling.VideoUpgradeRequest, signaling.VideoUpgradeRequestV2:
			if ev.UpgradeToken == nil || c.videoPipe() != nil {
				continue
			}
			slog.Info("o outro lado ligou o vídeo, aceitando")
			pipe, err := c.startVideo()
			if err != nil {
				slog.Error("vídeo local falhou", "error", err)
				continue
			}
			if err := handle.AcceptVideo(c.ctx, *ev.UpgradeToken, pipe, pipe); err != nil {
				slog.Error("aceitar vídeo falhou", "error", err)
				continue
			}
			handle.RequestPeerKeyframe(engine.MediaKeyframeImmediate)
		case signaling.VideoStopped:
			slog.Info("o outro lado desligou o vídeo")
		}
	}
}

func hangup(handle *voip.CallHandle) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if term := handle.Terminate(ctx); term.Kind == voip.CallTerminationLocalOnly {
		slog.Warn("desligado só localmente", "error", term.Err)
		return
	}
	slog.Info("chamada desligada")
}

func ffmpegArgs(input string) []string {
	args := []string{"-hide_banner", "-loglevel", "error"}
	if input == "" {
		args = append(args, "-re", "-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=20")
	} else {
		args = append(args, "-re", "-stream_loop", "-1", "-i", input)
	}
	return append(args,
		"-vf", "scale=1280:720:force_original_aspect_ratio=decrease:force_divisible_by=2,pad=1280:720:(ow-iw)/2:(oh-ih)/2,setsar=1,fps=20,format=yuv420p",
		"-r", "20",
		"-c:v", "libx264",
		"-profile:v", "baseline",
		"-level:v", "3.1",
		"-pix_fmt", "yuv420p",
		"-preset", "veryfast",
		"-tune", "zerolatency",
		"-g", "60",
		"-keyint_min", "60",
		"-sc_threshold", "0",
		"-b:v", bitrate,
		"-maxrate", bitrate,
		"-bufsize", "495k",
		"-x264-params", "repeat-headers=1:sliced-threads=0:threads=1",
		"-bsf:v", "h264_metadata=aud=insert",
		"-an",
		"-f", "h264",
		"pipe:1",
	)
}

func encodeVideo(ctx context.Context, input string, pipe *voip.VideoPipe) error {
	cmd := exec.CommandContext(ctx, "ffmpeg", ffmpegArgs(input)...)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		defer func() { _ = cmd.Wait() }()
		feedAccessUnits(stdout, pipe.VideoFrames())
	}()
	return nil
}

func feedAccessUnits(r io.Reader, frames *engine.Mailbox[[]byte]) {
	var splitter h264.AnnexBAuSplitter
	var aus [][]byte
	buf := make([]byte, 64*1024)
	waitIDR := true
	for {
		n, err := r.Read(buf)
		aus = splitter.Push(buf[:n], aus[:0])
		for _, au := range aus {
			if waitIDR && !h264.AuHasIDR(au) {
				continue
			}
			waitIDR = false
			if sendErr := frames.TrySend(au); sendErr != nil {
				if !errors.Is(sendErr, engine.ErrMailboxFull) {
					return
				}
				waitIDR = true
			}
		}
		if err != nil {
			return
		}
	}
}

func saveVideo(ctx context.Context, path string, pipe *voip.VideoPipe) error {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	for {
		frame, err := pipe.Receive(ctx)
		if err != nil {
			if errors.Is(err, engine.ErrMailboxClosed) {
				return nil
			}
			return ignoreCancel(err)
		}
		if _, err := out.Write(frame.Data); err != nil {
			return err
		}
	}
}

func sendPCM(ctx context.Context, path string, audio *voip.PCMAudio) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	ticker := time.NewTicker(60 * time.Millisecond)
	defer ticker.Stop()
	buf := make([]byte, voip.WAFrameSamples*2)
	frame := make([]int16, voip.WAFrameSamples)
	for {
		if _, err := io.ReadFull(in, buf); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil
			}
			return err
		}
		for i := range frame {
			frame[i] = int16(binary.LittleEndian.Uint16(buf[2*i:]))
		}
		if err := audio.WriteFrame(ctx, frame); err != nil {
			return ignoreCancel(err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func recordPCM(ctx context.Context, path string, audio *voip.PCMAudio) error {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	return ignoreCancel(voip.DrainPCM16(ctx, audio, out))
}

func ignoreCancel(err error) error {
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}
