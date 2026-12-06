package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"

	voip "github.com/w3nder/whatsmeow-voip"
	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/h264"
)

const (
	fps     = 20
	bitrate = "1980k"
)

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

func ignoreCancel(err error) error {
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}
