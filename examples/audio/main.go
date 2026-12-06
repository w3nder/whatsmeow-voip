package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"

	voip "github.com/w3nder/whatsmeow-voip"
	"github.com/w3nder/whatsmeow-voip/examples/internal/callio"
	"github.com/w3nder/whatsmeow-voip/examples/internal/session"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

const usage = "uso: audio [-db whatsapp.db] [-in entrada.pcm] [-out recebido.pcm] listen | call <numero>"

type options struct {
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
	if err := run(ctx, flag.Args(), *db, options{in: *in, out: *out}); err != nil {
		slog.Error("falhou", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, db string, opts options) error {
	if len(args) == 0 || (args[0] == "call" && len(args) < 2) || (args[0] != "call" && args[0] != "listen") {
		return errors.New(usage)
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
	s.Calls.OnIncomingOffer(s.WA, func(incoming *signaling.IncomingCall) {
		calls.Go(func() { answer(ctx, s.Calls, incoming, opts) })
	})
	slog.Info("aguardando ligações, Ctrl+C para sair")
	<-ctx.Done()
	calls.Wait()
	return nil
}

func answer(ctx context.Context, client *voip.Client, incoming *signaling.IncomingCall, opts options) {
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
	talk(ctx, handle, audio, opts)
}

func call(ctx context.Context, s *session.Session, target string, opts options) error {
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
	talk(ctx, handle, audio, opts)
	return nil
}

func talk(ctx context.Context, handle *voip.CallHandle, audio *voip.PCMAudio, opts options) {
	defer audio.Close()
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	callio.StartAudio(callCtx, opts.in, opts.out, audio)
	slog.Info("chamada em andamento", "id", handle.CallID())
	callio.WaitEnd(ctx, handle)
}
