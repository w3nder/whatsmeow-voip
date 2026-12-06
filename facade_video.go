package voip

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/h264"
)

const (
	VideoInChannelCap   = 4
	VideoOutChannelCap  = 8
	VideoDecRequest     = "H264"
	VideoDecAccept      = "H264,AV1"
	VideoUpgradeTimeout = 5 * time.Second
)

type videoEndpoints struct {
	source engine.VideoSource
	sink   engine.VideoSink
}

func newVideoEndpoints(source engine.VideoSource, sink engine.VideoSink) *videoEndpoints {
	return &videoEndpoints{source: source, sink: sink}
}

func (v *videoEndpoints) hasValidTiming() bool {
	return v.source.RTPTimestampStride() != 0
}

type videoUpgradeRole struct {
	accept bool
	token  engine.MediaVideoUpgradeToken
}

type videoReceivers struct {
	videoIn      *engine.Mailbox[[]byte]
	timedVideoIn *engine.Mailbox[engine.VideoInput]
	control      *engine.VideoControlReceiver
}

type endedFlag struct {
	once sync.Once
	ch   chan struct{}
}

func newEndedFlag() *endedFlag {
	return &endedFlag{ch: make(chan struct{})}
}

func (f *endedFlag) notify() {
	f.once.Do(func() { close(f.ch) })
}

func (f *endedFlag) done() <-chan struct{} {
	return f.ch
}

func (f *endedFlag) isDone() bool {
	select {
	case <-f.ch:
		return true
	default:
		return false
	}
}

func (f *endedFlag) wait(ctx context.Context) error {
	select {
	case <-f.ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type videoShared struct {
	ctlTx      *engine.VideoControlSender
	inTx       *engine.Mailbox[[]byte]
	timedInTx  *engine.Mailbox[engine.VideoInput]
	sinkMu     sync.Mutex
	sink       *engine.Mailbox[h264.VideoFrame]
	feedMu     sync.Mutex
	feed       context.CancelFunc
	generation atomic.Uint64
	recvMu     sync.Mutex
	receivers  *videoReceivers
}

func newVideoShared() *videoShared {
	ctlTx, ctlRx := engine.NewVideoControlChannel()
	in := engine.NewBoundedMailbox[[]byte](VideoInChannelCap)
	timedIn := engine.NewBoundedMailbox[engine.VideoInput](VideoInChannelCap)
	return &videoShared{
		ctlTx:     ctlTx,
		inTx:      in,
		timedInTx: timedIn,
		receivers: &videoReceivers{videoIn: in, timedVideoIn: timedIn, control: ctlRx},
	}
}

func (v *videoShared) takeReceivers() videoReceivers {
	v.recvMu.Lock()
	taken := v.receivers
	v.receivers = nil
	v.recvMu.Unlock()
	if taken != nil {
		return *taken
	}
	_, ctlRx := engine.NewVideoControlChannel()
	ctlRx.Close()
	in := engine.NewBoundedMailbox[[]byte](1)
	in.Close()
	timedIn := engine.NewBoundedMailbox[engine.VideoInput](1)
	timedIn.Close()
	return videoReceivers{videoIn: in, timedVideoIn: timedIn, control: ctlRx}
}

func (v *videoShared) sendControl(control engine.VideoControl) {
	v.ctlTx.Send(control)
}

func (v *videoShared) currentSink() *engine.Mailbox[h264.VideoFrame] {
	v.sinkMu.Lock()
	defer v.sinkMu.Unlock()
	return v.sink
}

func (v *videoShared) attachEndpoints(source engine.VideoSource, sink engine.VideoSink, ended *endedFlag) {
	timedSource := source.TimedVideoFrames()
	v.feedMu.Lock()
	old := v.feed
	v.feed = nil
	v.feedMu.Unlock()
	if old != nil {
		old()
		if timedSource != nil {
			v.sendControl(engine.SimpleVideoControl(engine.VideoControlDisable))
		} else {
			v.sendControl(engine.SimpleVideoControl(engine.VideoControlDisableKeepLegacy))
		}
	}
	generation := v.generation.Add(1)
	v.sendControl(engine.SetInputGenerationControl(generation))
	v.sendControl(engine.SetTimestampStrideControl(source.RTPTimestampStride()))
	v.sinkMu.Lock()
	v.sink = sink.VideoPlayout()
	v.sinkMu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-ended.done():
			cancel()
		case <-ctx.Done():
		}
	}()
	if timedSource != nil {
		go runTimedVideoFeed(ctx, timedSource, v.timedInTx, generation)
	} else {
		go runVideoFeed(ctx, source.VideoFrames(), v.inTx)
	}
	v.feedMu.Lock()
	v.feed = cancel
	v.feedMu.Unlock()
}

func (v *videoShared) detachEndpoints() {
	v.detachSource()
	v.detachSink()
}

func (v *videoShared) detachSource() {
	v.feedMu.Lock()
	feed := v.feed
	v.feed = nil
	v.feedMu.Unlock()
	if feed != nil {
		feed()
	}
	v.sendControl(engine.SimpleVideoControl(engine.VideoControlDisableOutbound))
}

func (v *videoShared) detachSink() {
	v.sinkMu.Lock()
	v.sink = nil
	v.sinkMu.Unlock()
	v.sendControl(engine.SimpleVideoControl(engine.VideoControlDisable))
}

func (v *videoShared) spawnOutputDrain(out *engine.Mailbox[h264.VideoFrame], generation uint64, ended *endedFlag) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-ended.done():
			cancel()
		case <-ctx.Done():
		}
	}()
	go func() {
		defer cancel()
		for {
			frame, err := out.Recv(ctx)
			if err != nil {
				return
			}
			frame.Generation = generation
			if sink := v.currentSink(); sink != nil {
				_ = sink.TrySend(frame)
			}
		}
	}()
}

func videoTeardownHook(video *videoShared) engine.VideoTeardownHook {
	return func() { video.detachEndpoints() }
}

func runVideoFeed(ctx context.Context, src, out *engine.Mailbox[[]byte]) {
	if src == nil {
		return
	}
	for {
		au, err := src.Recv(ctx)
		if err != nil {
			return
		}
		if err := out.Send(ctx, au); err != nil {
			return
		}
	}
}

func runTimedVideoFeed(ctx context.Context, src *engine.Mailbox[engine.TimedVideoFrame], out *engine.Mailbox[engine.VideoInput], generation uint64) {
	for {
		frame, err := src.Recv(ctx)
		if err != nil {
			return
		}
		input := engine.VideoInput{
			Data:       frame.Data,
			Timestamp:  frame.Timestamp,
			Generation: generation,
			CapturedAt: frame.CapturedAt,
		}
		if err := out.Send(ctx, input); err != nil {
			return
		}
	}
}

func releaseLocalVideoSource(state *DirectCallState, video *videoShared, callID string, generation uint64) {
	state.takePendingVideo(callID, generation)
	video.detachSource()
}

func releaseVideoEndpoints(registry *engine.CallRegistry, state *DirectCallState, video *videoShared, callID string, generation uint64) {
	state.takePendingVideo(callID, generation)
	if !registry.RunVideoTeardown(callID, generation) {
		video.detachEndpoints()
	}
}

func runMuteFeed(ctx context.Context, src, out *engine.Mailbox[[]int16], muted *atomic.Bool) {
	for {
		frame, err := src.Recv(ctx)
		if err != nil {
			return
		}
		if muted != nil && muted.Load() && len(frame) == WAFrameSamples {
			clear(frame)
		}
		if err := out.Send(ctx, frame); err != nil {
			return
		}
	}
}
