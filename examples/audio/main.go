package main

import (
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	voip "github.com/w3nder/whatsmeow-voip"
	"github.com/w3nder/whatsmeow-voip/examples/internal/session"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

const usage = "uso: audio [-db whatsapp.db] [-in entrada.pcm] [-out recebido.pcm] listen | call <numero>"

type files struct {
	in  string
	out string
}

func main() {
	db := flag.String("db", "whatsapp.db", "arquivo da sessão do WhatsApp")
	in := flag.String("in", "", "PCM s16le 16 kHz mono enviado na chamada")
	out := flag.String("out", "recebido.pcm", "PCM s16le 16 kHz mono gravado da chamada")
	flag.Parse()
	voip.SetLogger(slog.Default())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, flag.Args(), *db, files{in: *in, out: *out}); err != nil {
		slog.Error("falhou", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, db string, f files) error {
	if len(args) == 0 || (args[0] == "call" && len(args) < 2) || (args[0] != "call" && args[0] != "listen") {
		return errors.New(usage)
	}
	s, err := session.Open(ctx, db)
	if err != nil {
		return err
	}
	defer s.Close()
	if args[0] == "listen" {
		return listen(ctx, s, f)
	}
	return call(ctx, s, args[1], f)
}

func listen(ctx context.Context, s *session.Session, f files) error {
	var calls sync.WaitGroup
	s.WA.AddEventHandler(func(evt any) {
		incoming, ok := evt.(*signaling.IncomingCall)
		if !ok {
			return
		}
		if _, ok := incoming.Action.(signaling.OfferAction); !ok {
			return
		}
		calls.Go(func() { answer(ctx, s.Calls, incoming, f) })
	})
	slog.Info("aguardando ligações, Ctrl+C para sair")
	<-ctx.Done()
	calls.Wait()
	return nil
}

func answer(ctx context.Context, client *voip.Client, incoming *signaling.IncomingCall, f files) {
	slog.Info("atendendo", "de", incoming.From.String())
	audio := voip.NewPCMAudio(8, 8)
	handle, err := client.Accept(ctx, incoming, voip.AcceptOptions{
		CallOptions: voip.CallOptions{AudioSource: audio, AudioSink: audio},
	})
	if err != nil {
		audio.Close()
		slog.Error("não foi possível atender", "error", err)
		_ = client.Reject(ctx, incoming)
		return
	}
	talk(ctx, handle, audio, f)
}

func call(ctx context.Context, s *session.Session, target string, f files) error {
	peer, err := voip.ParseTarget(target)
	if err != nil {
		return err
	}
	if err := s.WaitLoggedIn(ctx); err != nil {
		return err
	}
	audio := voip.NewPCMAudio(8, 8)
	handle, err := s.Calls.CallDirect(ctx, peer, voip.CallOptions{AudioSource: audio, AudioSink: audio})
	if err != nil {
		audio.Close()
		return err
	}
	slog.Info("chamando", "para", peer.String())
	talk(ctx, handle, audio, f)
	return nil
}

func talk(ctx context.Context, handle *voip.CallHandle, audio *voip.PCMAudio, f files) {
	defer audio.Close()
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if f.in != "" {
		go func() {
			if err := sendPCM(callCtx, f.in, audio); err != nil {
				slog.Warn("envio de áudio parou", "error", err)
			}
		}()
	}
	if f.out != "" {
		go func() {
			if err := recordPCM(callCtx, f.out, audio); err != nil {
				slog.Warn("gravação parou", "error", err)
			}
		}()
	}
	slog.Info("chamada em andamento", "id", handle.CallID())
	select {
	case <-handle.Ended():
		slog.Info("o outro lado desligou")
	case <-ctx.Done():
		hangup(handle)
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
