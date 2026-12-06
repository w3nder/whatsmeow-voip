package callio

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"os"
	"time"

	voip "github.com/w3nder/whatsmeow-voip"
)

const frameInterval = 60 * time.Millisecond

func SendPCMFile(ctx context.Context, path string, audio *voip.PCMAudio) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	ticker := time.NewTicker(frameInterval)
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

func RecordPCMFile(ctx context.Context, path string, audio *voip.PCMAudio) error {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	return ignoreCancel(voip.DrainPCM16(ctx, audio, out))
}

func StartAudio(ctx context.Context, in, out string, audio *voip.PCMAudio) {
	if in != "" {
		go func() {
			if err := SendPCMFile(ctx, in, audio); err != nil {
				slog.Warn("envio de áudio parou", "error", err)
			}
		}()
	}
	if out != "" {
		go func() {
			if err := RecordPCMFile(ctx, out, audio); err != nil {
				slog.Warn("gravação de áudio parou", "error", err)
			}
		}()
	}
}

func WaitEnd(ctx context.Context, handle *voip.CallHandle) {
	select {
	case <-handle.Ended():
		slog.Info("o outro lado desligou")
	case <-ctx.Done():
		Hangup(handle)
	}
}

func Hangup(handle *voip.CallHandle) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if term := handle.Terminate(ctx); term.Kind == voip.CallTerminationLocalOnly {
		slog.Warn("desligado só localmente", "error", term.Err)
		return
	}
	slog.Info("chamada desligada")
}

func ignoreCancel(err error) error {
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}
