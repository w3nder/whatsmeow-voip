# Trocando o meowcaller pelo whatsmeow-voip no whatsmeow-gateway

Este guia descreve as mudanças para o `whatsmeow-gateway` deixar de usar `github.com/purpshell/meowcaller` e passar a usar `github.com/w3nder/whatsmeow-voip`. A interface `call.Caller`/`call.LiveCall` do gateway (`internal/call/port.go`) não muda: só o adaptador em `internal/session` é trocado.

Arquivos afetados:

| Arquivo | Mudança |
| --- | --- |
| `go.mod` / `go.sum` | adiciona `whatsmeow-voip`, remove `meowcaller` |
| `internal/session/client.go` | cria o adaptador novo em `NewWAClient` |
| `internal/session/caller.go` | substituído por inteiro (abaixo) |
| `internal/session/caller_test.go` | substituído por inteiro (abaixo) |
| `internal/call/recorder.go` | constantes `SampleRate`/`FrameSamples` |
| `internal/call/outbound_test.go` | troca `meowcaller.PCMStream` por um leitor local |
| `internal/call/pcmsource_test.go` | arquivo novo (abaixo) |
| `cmd/gateway/main.go` | uma linha para o log da biblioteca |
| `Dockerfile` | build com cgo e libopus |

## 1. Dependência

```sh
go get github.com/w3nder/whatsmeow-voip@latest
```

Enquanto o repositório for privado, o Go precisa saber que ele não passa pelo proxy público:

```sh
go env -w GOPRIVATE=github.com/w3nder/*
```

No build Docker, o mesmo vale: defina `GOPRIVATE` e entregue um token do GitHub ao `git` por um build secret, ou espere o repositório ficar público.

Depois de aplicar todas as mudanças abaixo, rode `go mod tidy`. Como nenhum arquivo importa mais o `meowcaller`, ele sai do `go.mod`, junto com `pion/opus` e as outras dependências que vinham com ele.

A biblioteca usa cgo para a libopus (`#cgo pkg-config: opus`). Para compilar localmente é preciso ter a libopus e o `pkg-config`:

- macOS: `brew install opus pkg-config`
- Debian/Ubuntu: `apt-get install libopus-dev pkg-config`
- Alpine: `apk add opus-dev pkgconf`

## 2. `internal/session/client.go`

Remova os imports `github.com/purpshell/meowcaller` e `github.com/w3nder/whatsmeow-gateway/internal/logging`. Depois troque o final de `NewWAClient`.

Antes:

```go
	caller := newCallerAdapter(meowcaller.NewClient(client, meowcaller.WithLogger(logging.NewCallLogger(slogger, channelID))))

	return &waClient{client: client, caller: caller}
}
```

Depois:

```go
	w := &waClient{client: client}
	caller, err := newCallerAdapter(client)
	if err != nil {
		slogger.Error("session: voip hook unavailable, calls disabled", "channel_id", channelID, "error", err)
		return w
	}
	w.caller = caller
	return w
}
```

`voip.New` instala o handler de `<call>` no whatsmeow, por isso precisa rodar antes de `Connect()`. `NewWAClient` já é chamado antes da conexão. Se a instalação falhar (por exemplo, se uma versão nova do whatsmeow mudar o layout interno, `voip.ErrHookLayoutChanged`), `caller` fica como interface nula. O gateway já trata esse caso em `attachCalls` ("channel has no calling client, calls disabled"), então mensagens continuam funcionando e só as chamadas ficam desligadas.

Quando a stanza é da biblioteca, os eventos do whatsmeow (`events.CallOffer`, `events.CallTerminate` etc.) continuam sendo emitidos iguais aos de antes. Então handlers do gateway que observam esses eventos não mudam.

## 3. Log da biblioteca

O `meowcaller` recebia um `zerolog.Logger` por cliente. O `whatsmeow-voip` usa um `*slog.Logger` único para o pacote, configurado uma vez. Em `cmd/gateway/main.go`, logo depois de `slog.SetDefault(logger)`:

```go
	slog.SetDefault(logger)
	voip.SetLogger(logger)
```

com o import `voip "github.com/w3nder/whatsmeow-voip"`. Sem essa linha a biblioteca não loga nada. `logging.NewCallLogger` deixa de ser usado em produção, mas pode ficar no pacote com os testes dele.

## 4. `internal/session/caller.go` (substituição completa)

```go
package session

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"

	voip "github.com/w3nder/whatsmeow-voip"
	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"

	"github.com/w3nder/whatsmeow-gateway/internal/call"
)

var (
	_ call.Caller   = (*callerAdapter)(nil)
	_ call.LiveCall = (*liveCallAdapter)(nil)
)

const (
	callVideoStride   uint32 = 3000
	callVideoClockHz         = 90_000
	callAudioCapacity        = 8
)

var (
	errCallNoMedia     = errors.New("session: call has no media session yet")
	errCallNotIncoming = errors.New("session: call is not an incoming offer")
	errCallNoUpgrade   = errors.New("session: no pending peer video request")
	errCallNoVideo     = errors.New("session: video is not active")
	errCallOrientation = errors.New("session: video orientation must be 0..3")
	errCallFinished    = errors.New("session: call already ended")
)

type callerAdapter struct {
	client   *voip.Client
	mu       sync.Mutex
	calls    map[string]*liveCallAdapter
	incoming func(call.LiveCall)
}

func newCallerAdapter(wa *whatsmeow.Client) (*callerAdapter, error) {
	client, err := voip.New(wa, voip.Options{})
	if err != nil {
		return nil, err
	}
	g := &callerAdapter{client: client, calls: make(map[string]*liveCallAdapter)}
	wa.AddEventHandler(g.handleEvent)
	return g, nil
}

func (g *callerAdapter) track(c *liveCallAdapter) {
	g.mu.Lock()
	g.calls[c.ID()] = c
	g.mu.Unlock()
}

func (g *callerAdapter) untrack(c *liveCallAdapter) {
	g.mu.Lock()
	if g.calls[c.ID()] == c {
		delete(g.calls, c.ID())
	}
	g.mu.Unlock()
}

func (g *callerAdapter) lookup(id string) *liveCallAdapter {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls[id]
}

func (g *callerAdapter) handleEvent(evt any) {
	incoming, ok := evt.(*signaling.IncomingCall)
	if !ok || incoming.Action == nil {
		return
	}
	if offer, ok := incoming.Action.(signaling.OfferAction); ok {
		g.mu.Lock()
		fn := g.incoming
		_, known := g.calls[offer.CallID]
		g.mu.Unlock()
		if fn == nil || known {
			return
		}
		c := newLiveCallAdapter(g, offer.IsVideo, offer.GroupJID != nil || incoming.Group != nil)
		c.id = offer.CallID
		c.peer = incoming.From.ToNonAD()
		c.incoming = incoming
		g.track(c)
		c.setPhase(call.PhaseRinging)
		fn(c)
		return
	}
	if c := g.lookup(incoming.Action.Identity().CallID); c != nil {
		c.handleSignal(incoming)
	}
}

func linkMedia(video bool) signaling.CallLinkMedia {
	if video {
		return signaling.CallLinkVideo
	}
	return signaling.CallLinkAudio
}

func parseGroupJID(group string) (types.JID, error) {
	group = strings.TrimSpace(group)
	if group != "" && !strings.Contains(group, "@") {
		group += "@" + types.GroupServer
	}
	jid, err := types.ParseJID(group)
	if err != nil || jid.Server != types.GroupServer || jid.User == "" {
		return types.JID{}, voip.ErrInvalidTarget
	}
	return jid, nil
}

func parseTargets(targets []string) ([]types.JID, error) {
	jids := make([]types.JID, 0, len(targets))
	for _, target := range targets {
		jid, err := voip.ParseTarget(target)
		if err != nil {
			return nil, err
		}
		jids = append(jids, jid)
	}
	return jids, nil
}

func (g *callerAdapter) start(c *liveCallAdapter, handle *voip.CallHandle, err error) (call.LiveCall, error) {
	if err != nil {
		c.release()
		return nil, err
	}
	c.id = handle.CallID()
	g.track(c)
	c.attach(handle)
	return c, nil
}

func (g *callerAdapter) Call(ctx context.Context, target string, video bool) (call.LiveCall, error) {
	peer, err := voip.ParseTarget(target)
	if err != nil {
		return nil, err
	}
	if peer.Server == types.GroupServer {
		return g.GroupCallByID(ctx, peer.String(), call.GroupOptions{Video: video})
	}
	c := newLiveCallAdapter(g, video, false)
	c.peer = peer
	handle, err := g.client.CallDirect(ctx, peer, c.options())
	return g.start(c, handle, err)
}

func (g *callerAdapter) GroupCall(ctx context.Context, targets []string, opts call.GroupOptions) (call.LiveCall, error) {
	jids, err := parseTargets(targets)
	if err != nil {
		return nil, err
	}
	groupOpts := voip.GroupCallOptions{}
	c := newLiveCallAdapter(g, opts.Video, true)
	if opts.GroupJID != "" {
		group, err := parseGroupJID(opts.GroupJID)
		if err != nil {
			c.release()
			return nil, err
		}
		groupOpts.GroupJID = &group
		groupOpts.ExcludeLocalUser = true
		c.peer = group
	}
	groupOpts.CallOptions = c.options()
	handle, err := g.client.GroupCall(ctx, jids, groupOpts)
	return g.start(c, handle, err)
}

func (g *callerAdapter) GroupCallByID(ctx context.Context, groupID string, opts call.GroupOptions) (call.LiveCall, error) {
	group, err := parseGroupJID(groupID)
	if err != nil {
		return nil, err
	}
	c := newLiveCallAdapter(g, opts.Video, true)
	c.peer = group
	handle, err := g.client.GroupBoundCall(ctx, group, c.options())
	return g.start(c, handle, err)
}

func (g *callerAdapter) CreateCallLink(ctx context.Context, video bool) (call.Link, error) {
	link, err := g.client.CreateCallLink(ctx, linkMedia(video))
	if err != nil {
		return call.Link{}, err
	}
	return call.Link{Token: link.Token, URL: link.URL(), Video: link.Media == signaling.CallLinkVideo}, nil
}

func (g *callerAdapter) PreviewCallLink(ctx context.Context, tokenOrURL string, video bool) (call.LinkPreview, error) {
	preview, err := g.client.PreviewCallLink(ctx, tokenOrURL, linkMedia(video))
	if err != nil {
		return call.LinkPreview{}, err
	}
	return call.LinkPreview{
		Token:            preview.Token,
		Video:            preview.Media == signaling.CallLinkVideo,
		ApprovalRequired: preview.WaitingRoomEnabled,
		IsAdmin:          preview.IsAdmin,
		Creator:          jidString(preview.Creator),
		CreatorPN:        optJIDString(preview.CreatorPN),
	}, nil
}

func (g *callerAdapter) JoinCallLink(ctx context.Context, tokenOrURL string, video bool) (call.LiveCall, error) {
	c := newLiveCallAdapter(g, video, true)
	handle, err := g.client.JoinCallLinkCall(ctx, tokenOrURL, linkMedia(video), c.options())
	return g.start(c, handle, err)
}

func (g *callerAdapter) OnIncomingCall(fn func(call.LiveCall)) {
	g.mu.Lock()
	g.incoming = fn
	g.mu.Unlock()
}

type liveCallCallbacks struct {
	ready       func()
	end         func(string)
	state       func(call.Phase)
	peerAccept  func()
	mute        func(bool)
	video       func(call.VideoState)
	reaction    func(call.Reaction)
	group       func(call.GroupState)
	waitingRoom func(call.WaitingRoom)
	hand        func(call.HandState)
	screen      func(call.ScreenShare)
	keyframe    func()
}

type liveCallAdapter struct {
	caller   *callerAdapter
	id       string
	peer     types.JID
	video    bool
	group    bool
	incoming *signaling.IncomingCall
	audio    *voip.PCMAudio
	ctx      context.Context
	cancel   context.CancelFunc
	endOnce  sync.Once

	mu        sync.Mutex
	cb        liveCallCallbacks
	handle    *voip.CallHandle
	videoPipe *voip.VideoPipe
	videoTS   uint32
	videoSink func([]byte)
	pumped    map[*voip.VideoPipe]struct{}
	upgrade   *engine.MediaVideoUpgradeToken
	phase     call.Phase
	ended     bool
	endReason string
}

func newLiveCallAdapter(caller *callerAdapter, video, group bool) *liveCallAdapter {
	ctx, cancel := context.WithCancel(context.Background())
	c := &liveCallAdapter{
		caller: caller,
		video:  video,
		group:  group,
		audio:  voip.NewPCMAudio(callAudioCapacity, callAudioCapacity),
		ctx:    ctx,
		cancel: cancel,
		pumped: make(map[*voip.VideoPipe]struct{}),
		phase:  call.PhaseIdle,
	}
	if video {
		c.videoPipe = voip.NewVideoPipe(callVideoStride, true)
	}
	return c
}

func (c *liveCallAdapter) options() voip.CallOptions {
	opts := voip.CallOptions{AudioSource: c.audio, AudioSink: c.audio}
	c.mu.Lock()
	pipe := c.videoPipe
	c.mu.Unlock()
	if pipe != nil {
		opts.VideoSource, opts.VideoSink = pipe, pipe
	}
	return opts
}

func (c *liveCallAdapter) release() {
	c.cancel()
	c.audio.Close()
	c.mu.Lock()
	pipe := c.videoPipe
	c.videoPipe = nil
	c.mu.Unlock()
	if pipe != nil {
		pipe.Close()
	}
}

func (c *liveCallAdapter) attach(handle *voip.CallHandle) {
	c.mu.Lock()
	c.handle = handle
	c.mu.Unlock()
	c.refreshPhase()
	go c.pumpEvents(handle)
	go func() {
		select {
		case <-handle.Ended():
			c.finish("")
		case <-c.ctx.Done():
		}
	}()
	c.startVideoPump()
}

func (c *liveCallAdapter) currentHandle() (*voip.CallHandle, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return nil, errCallFinished
	}
	if c.handle == nil {
		return nil, errCallNoMedia
	}
	return c.handle, nil
}

func (c *liveCallAdapter) pumpEvents(handle *voip.CallHandle) {
	events := handle.TakeEvents()
	if events == nil {
		return
	}
	for {
		event, err := events.Recv(c.ctx)
		if err != nil {
			return
		}
		c.onMediaEvent(handle, event)
		c.refreshPhase()
	}
}

func (c *liveCallAdapter) onMediaEvent(handle *voip.CallHandle, event engine.MediaEvent) {
	switch evt := event.(type) {
	case engine.MediaConnectedEvent:
		c.setPhase(call.PhaseActive)
		if fn := c.callbacks().ready; fn != nil {
			fn()
		}
	case engine.PeerVideoStateChangedEvent:
		if evt.UpgradeToken != nil {
			token := *evt.UpgradeToken
			c.mu.Lock()
			c.upgrade = &token
			c.mu.Unlock()
		}
		if fn := c.callbacks().video; fn != nil {
			fn(videoStateFrom(evt))
		}
	case engine.VideoKeyframeNeededEvent:
		if fn := c.callbacks().keyframe; fn != nil {
			fn()
		}
	case engine.GroupUpdatedEvent:
		if fn := c.callbacks().group; fn != nil && evt.Update != nil {
			fn(groupStateFrom(evt.Update, handle.GroupState()))
		}
	case engine.WaitingRoomUpdatedEvent:
		if fn := c.callbacks().waitingRoom; fn != nil && evt.Room != nil {
			phase, ok := handle.Phase()
			fn(waitingRoomFrom(evt.Room, ok && phase == signaling.CallPhaseWaitingRoom))
		}
	case engine.HandRaisedEvent:
		if fn := c.callbacks().hand; fn != nil {
			fn(call.HandState{Participant: jidString(evt.Participant), Raised: evt.Raised})
		}
	case engine.ScreenShareChangedEvent:
		if fn := c.callbacks().screen; fn != nil {
			fn(call.ScreenShare{
				Participant: jidString(evt.Participant),
				Active:      evt.ScreenShare.State == signaling.ScreenShareStarted,
				Version:     evt.ScreenShare.Version,
			})
		}
	case engine.ReactionEvent:
		if fn := c.callbacks().reaction; fn != nil {
			fn(reactionFrom(evt))
		}
	case engine.PeerMuteChangedEvent:
		if fn := c.callbacks().mute; fn != nil {
			fn(evt.Muted)
		}
	case engine.ClosedEvent:
		c.mu.Lock()
		if c.endReason == "" {
			c.endReason = evt.Reason.String()
		}
		c.mu.Unlock()
	}
}

func (c *liveCallAdapter) handleSignal(incoming *signaling.IncomingCall) {
	switch action := incoming.Action.(type) {
	case signaling.PreAcceptAction:
		c.setPhase(call.PhaseRinging)
	case signaling.AcceptAction:
		c.setPhase(call.PhaseConnecting)
		if fn := c.callbacks().peerAccept; fn != nil {
			fn()
		}
	case signaling.RejectAction:
		reason := "rejected"
		if action.Reason != nil && *action.Reason != "" {
			reason = *action.Reason
		}
		c.finish(reason)
	case signaling.TerminateAction:
		reason := "terminated"
		if action.Reason != nil && *action.Reason != "" {
			reason = *action.Reason
		}
		c.mu.Lock()
		hasHandle := c.handle != nil
		if c.endReason == "" {
			c.endReason = reason
		}
		c.mu.Unlock()
		if !hasHandle {
			c.finish(reason)
		}
	}
	c.refreshPhase()
}

func (c *liveCallAdapter) callbacks() liveCallCallbacks {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cb
}

func phaseFrom(p signaling.CallPhase) call.Phase {
	switch p {
	case signaling.CallPhaseCalling:
		return call.PhaseCalling
	case signaling.CallPhaseRinging:
		return call.PhaseRinging
	case signaling.CallPhaseWaitingRoom:
		return call.PhaseWaitingRoom
	case signaling.CallPhaseConnecting:
		return call.PhaseConnecting
	case signaling.CallPhaseActive:
		return call.PhaseActive
	case signaling.CallPhaseEnded:
		return call.PhaseEnded
	default:
		return call.PhaseIdle
	}
}

func (c *liveCallAdapter) refreshPhase() {
	c.mu.Lock()
	handle := c.handle
	c.mu.Unlock()
	if handle == nil {
		return
	}
	if p, ok := handle.Phase(); ok {
		c.setPhase(phaseFrom(p))
	}
}

func (c *liveCallAdapter) setPhase(phase call.Phase) {
	c.mu.Lock()
	if c.ended || c.phase == phase {
		c.mu.Unlock()
		return
	}
	c.phase = phase
	fn := c.cb.state
	c.mu.Unlock()
	if fn != nil {
		fn(phase)
	}
}

func (c *liveCallAdapter) finish(reason string) {
	c.endOnce.Do(func() {
		c.mu.Lock()
		c.ended = true
		c.phase = call.PhaseEnded
		if c.endReason == "" {
			c.endReason = reason
		}
		if c.endReason == "" {
			c.endReason = "ended"
		}
		final := c.endReason
		cb := c.cb
		c.mu.Unlock()
		c.release()
		c.caller.untrack(c)
		if cb.state != nil {
			cb.state(call.PhaseEnded)
		}
		if cb.end != nil {
			cb.end(final)
		}
	})
}

func (c *liveCallAdapter) ID() string {
	return c.id
}

func (c *liveCallAdapter) Peer() string {
	return jidString(c.peer)
}

func (c *liveCallAdapter) IsVideo() bool {
	if handle, err := c.currentHandle(); err == nil {
		return handle.IsVideo()
	}
	return c.video
}

func (c *liveCallAdapter) IsGroup() bool {
	if handle, err := c.currentHandle(); err == nil && handle.IsGroup() {
		return true
	}
	return c.group
}

func (c *liveCallAdapter) Answer() error {
	if c.incoming == nil {
		return errCallNotIncoming
	}
	c.mu.Lock()
	if c.ended {
		c.mu.Unlock()
		return errCallFinished
	}
	if c.handle != nil {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()
	c.setPhase(call.PhaseConnecting)
	handle, err := c.caller.client.Accept(c.ctx, c.incoming, voip.AcceptOptions{CallOptions: c.options(), LocalOnlyOnCancel: true})
	if err != nil {
		return err
	}
	c.attach(handle)
	return nil
}

func (c *liveCallAdapter) Reject() error {
	if c.incoming == nil {
		return errCallNotIncoming
	}
	err := c.caller.client.Reject(c.ctx, c.incoming)
	c.finish("rejected")
	return err
}

func (c *liveCallAdapter) Hangup() error {
	c.mu.Lock()
	handle := c.handle
	ended := c.ended
	c.mu.Unlock()
	if ended {
		return nil
	}
	if handle == nil {
		if c.incoming != nil {
			return c.Reject()
		}
		c.finish("hangup")
		return nil
	}
	term := handle.Terminate(c.ctx)
	c.finish("hangup")
	if term.Kind == voip.CallTerminationLocalOnly {
		return term.Err
	}
	return nil
}

func (c *liveCallAdapter) replaceVideoPipe(pipe *voip.VideoPipe) {
	c.mu.Lock()
	old := c.videoPipe
	c.videoPipe = pipe
	c.videoTS = 0
	c.mu.Unlock()
	if old != nil && old != pipe {
		old.Close()
	}
	c.startVideoPump()
}

func (c *liveCallAdapter) beginVideo(start func(*voip.CallHandle, *voip.VideoPipe) error) error {
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	pipe := voip.NewVideoPipe(callVideoStride, true)
	if err := start(handle, pipe); err != nil {
		pipe.Close()
		return err
	}
	c.replaceVideoPipe(pipe)
	return nil
}

func (c *liveCallAdapter) StartVideo() error {
	return c.beginVideo(func(handle *voip.CallHandle, pipe *voip.VideoPipe) error {
		return handle.StartVideo(c.ctx, pipe, pipe)
	})
}

func (c *liveCallAdapter) AcceptVideo() error {
	c.mu.Lock()
	token := c.upgrade
	c.mu.Unlock()
	if token == nil {
		return errCallNoUpgrade
	}
	err := c.beginVideo(func(handle *voip.CallHandle, pipe *voip.VideoPipe) error {
		return handle.AcceptVideo(c.ctx, *token, pipe, pipe)
	})
	if err == nil {
		c.mu.Lock()
		c.upgrade = nil
		c.mu.Unlock()
	}
	return err
}

func (c *liveCallAdapter) StopVideo() error {
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return handle.StopVideo(c.ctx)
}

func (c *liveCallAdapter) SetVideoEnabled(enabled bool) error {
	if !enabled {
		return c.StopVideo()
	}
	return c.beginVideo(func(handle *voip.CallHandle, pipe *voip.VideoPipe) error {
		return handle.ResumeVideo(c.ctx, pipe, pipe)
	})
}

func (c *liveCallAdapter) SetVideoOrientation(orientation int) error {
	if orientation < 0 || orientation > 3 {
		return errCallOrientation
	}
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return handle.SetVideoOrientation(c.ctx, uint8(orientation))
}

func rtpTicks(duration time.Duration) uint32 {
	if duration <= 0 {
		return callVideoStride
	}
	return uint32((int64(duration)*callVideoClockHz + int64(time.Second)/2) / int64(time.Second))
}

func (c *liveCallAdapter) SendVideo(accessUnit []byte, duration time.Duration) error {
	c.mu.Lock()
	pipe := c.videoPipe
	ts := c.videoTS
	c.videoTS += rtpTicks(duration)
	c.mu.Unlock()
	if pipe == nil {
		return errCallNoVideo
	}
	return pipe.SendTimedAccessUnit(c.ctx, engine.TimedVideoFrame{Data: accessUnit, Timestamp: ts, CapturedAt: time.Now()})
}

func (c *liveCallAdapter) SendReaction(emoji string) error {
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return handle.SendReaction(emoji)
}

func (c *liveCallAdapter) SetHandRaised(raised bool) error {
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return handle.SetHandRaised(c.ctx, raised)
}

func (c *liveCallAdapter) StartScreenShare(id *uint32) error {
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return handle.StartScreenShare(c.ctx, id)
}

func (c *liveCallAdapter) StopScreenShare() error {
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return handle.StopScreenShare(c.ctx)
}

func (c *liveCallAdapter) withTarget(target string, apply func(*voip.CallHandle, types.JID) error) error {
	jid, err := voip.ParseTarget(target)
	if err != nil {
		return err
	}
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return apply(handle, jid)
}

func (c *liveCallAdapter) AddParticipant(ctx context.Context, target string) error {
	return c.withTarget(target, func(handle *voip.CallHandle, jid types.JID) error {
		return handle.InviteParticipant(ctx, jid)
	})
}

func (c *liveCallAdapter) RingParticipant(ctx context.Context, target string) error {
	return c.withTarget(target, func(handle *voip.CallHandle, jid types.JID) error {
		return handle.RingParticipant(ctx, jid)
	})
}

func (c *liveCallAdapter) SetApprovalRequired(ctx context.Context, enabled bool) error {
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return handle.SetApprovalRequired(ctx, enabled)
}

func (c *liveCallAdapter) AdmitParticipant(ctx context.Context, user string) error {
	return c.withTarget(user, func(handle *voip.CallHandle, jid types.JID) error {
		return handle.AdmitWaitingUser(ctx, jid)
	})
}

func (c *liveCallAdapter) DenyParticipant(ctx context.Context, user string) error {
	return c.withTarget(user, func(handle *voip.CallHandle, jid types.JID) error {
		return handle.DenyWaitingUser(ctx, jid)
	})
}

func (c *liveCallAdapter) Play(src io.ReadCloser) error {
	c.mu.Lock()
	if c.ended {
		c.mu.Unlock()
		src.Close()
		return errCallFinished
	}
	c.mu.Unlock()
	go func() {
		defer src.Close()
		_ = voip.StreamPCM16(c.ctx, src, c.audio)
	}()
	return nil
}

func (c *liveCallAdapter) Receive(sink func(frame []float32)) {
	go func() {
		for {
			frame, err := c.audio.ReadFloat32(c.ctx)
			if err != nil {
				return
			}
			sink(frame)
		}
	}()
}

func (c *liveCallAdapter) ReceiveVideo(sink func(accessUnit []byte)) {
	c.mu.Lock()
	c.videoSink = sink
	c.mu.Unlock()
	c.startVideoPump()
}

func (c *liveCallAdapter) startVideoPump() {
	c.mu.Lock()
	pipe := c.videoPipe
	if pipe == nil || c.videoSink == nil || c.handle == nil {
		c.mu.Unlock()
		return
	}
	if _, ok := c.pumped[pipe]; ok {
		c.mu.Unlock()
		return
	}
	c.pumped[pipe] = struct{}{}
	c.mu.Unlock()
	go func() {
		defer func() {
			c.mu.Lock()
			delete(c.pumped, pipe)
			c.mu.Unlock()
		}()
		for {
			frame, err := pipe.Receive(c.ctx)
			if err != nil {
				return
			}
			c.mu.Lock()
			sink := c.videoSink
			c.mu.Unlock()
			if sink != nil {
				sink(frame.Data)
			}
		}
	}()
}

func (c *liveCallAdapter) setCallback(set func(*liveCallCallbacks)) {
	c.mu.Lock()
	set(&c.cb)
	c.mu.Unlock()
}

func (c *liveCallAdapter) OnReady(fn func()) {
	c.setCallback(func(cb *liveCallCallbacks) { cb.ready = fn })
}

func (c *liveCallAdapter) OnEnd(fn func(reason string)) {
	c.setCallback(func(cb *liveCallCallbacks) { cb.end = fn })
}

func (c *liveCallAdapter) OnStateChange(fn func(phase call.Phase)) {
	c.setCallback(func(cb *liveCallCallbacks) { cb.state = fn })
}

func (c *liveCallAdapter) OnPeerAccept(fn func()) {
	c.setCallback(func(cb *liveCallCallbacks) { cb.peerAccept = fn })
}

func (c *liveCallAdapter) OnMuteState(fn func(muted bool)) {
	c.setCallback(func(cb *liveCallCallbacks) { cb.mute = fn })
}

func (c *liveCallAdapter) OnVideoState(fn func(call.VideoState)) {
	c.setCallback(func(cb *liveCallCallbacks) { cb.video = fn })
}

func (c *liveCallAdapter) OnReaction(fn func(call.Reaction)) {
	c.setCallback(func(cb *liveCallCallbacks) { cb.reaction = fn })
}

func (c *liveCallAdapter) OnGroupState(fn func(call.GroupState)) {
	c.setCallback(func(cb *liveCallCallbacks) { cb.group = fn })
}

func (c *liveCallAdapter) OnWaitingRoomState(fn func(call.WaitingRoom)) {
	c.setCallback(func(cb *liveCallCallbacks) { cb.waitingRoom = fn })
}

func (c *liveCallAdapter) OnHandRaise(fn func(call.HandState)) {
	c.setCallback(func(cb *liveCallCallbacks) { cb.hand = fn })
}

func (c *liveCallAdapter) OnScreenShare(fn func(call.ScreenShare)) {
	c.setCallback(func(cb *liveCallCallbacks) { cb.screen = fn })
}

func (c *liveCallAdapter) OnVideoKeyframeRequest(fn func()) {
	c.setCallback(func(cb *liveCallCallbacks) { cb.keyframe = fn })
}

func jidString(jid types.JID) string {
	if jid.IsEmpty() {
		return ""
	}
	return jid.String()
}

func optJIDString(jid *types.JID) string {
	if jid == nil {
		return ""
	}
	return jidString(*jid)
}

func videoStateFrom(evt engine.PeerVideoStateChangedEvent) call.VideoState {
	state := call.VideoState{
		Active:  evt.State == signaling.VideoEnabled,
		Upgrade: evt.State.IsUpgradeRequest(),
		Raw:     int(evt.State),
	}
	if evt.Orientation != nil {
		state.Orientation = int(*evt.Orientation)
	}
	return state
}

func reactionFrom(evt engine.ReactionEvent) call.Reaction {
	r := call.Reaction{Sender: jidString(evt.Participant), Removed: evt.Removed}
	if evt.Emoji != nil {
		r.Emoji = *evt.Emoji
	}
	if evt.PID != nil {
		r.ParticipantID = strconv.FormatUint(uint64(*evt.PID), 10)
	}
	return r
}

func groupStateFrom(update *signaling.GroupCallUpdate, state *signaling.GroupCallState) call.GroupState {
	participants := make([]call.GroupParticipant, 0, len(update.Participants))
	for _, p := range update.Participants {
		gp := call.GroupParticipant{JID: jidString(p.JID), PN: optJIDString(p.PN)}
		if p.State != nil {
			gp.State = *p.State
		}
		if state != nil {
			gp.HandRaised = state.IsHandRaised(p.JID)
		}
		participants = append(participants, gp)
	}
	return call.GroupState{TransactionID: update.TransactionID, Participants: participants}
}

func waitingRoomFrom(room *signaling.WaitingRoom, inWaitingRoom bool) call.WaitingRoom {
	users := make([]call.WaitingRoomUser, 0, len(room.Users))
	for _, u := range room.Users {
		users = append(users, call.WaitingRoomUser{JID: jidString(u.JID), PN: optJIDString(u.PN), State: u.State})
	}
	w := call.WaitingRoom{Enabled: room.Enabled, IsAdmin: room.IsAdmin, InWaitingRoom: inWaitingRoom, Users: users}
	if room.TransactionID != nil {
		w.TransactionID = *room.TransactionID
	}
	return w
}
```

Equivalências em relação ao adaptador antigo:

| meowcaller | whatsmeow-voip |
| --- | --- |
| `CallWithOptions` | `Client.CallDirect` (um JID de grupo cai em `GroupBoundCall`) |
| `GroupCallWithOptions` | `Client.GroupCall` com `GroupCallOptions.GroupJID` |
| `GroupCallByIDWithOptions` | `Client.GroupBoundCall` |
| `CreateCallLink` / `PreviewCallLink` / `JoinCallLink` | `CreateCallLink` / `PreviewCallLink` / `JoinCallLinkCall` |
| `OnIncomingCall` | evento `*signaling.IncomingCall` com `OfferAction` |
| `Answer` / `Reject` / `Hangup` | `Client.Accept` / `Client.Reject` / `CallHandle.Terminate` |
| `Play(PCMStream)` | `StreamPCM16` para um `PCMAudio` |
| `Receive(SinkFunc)` | `PCMAudio.ReadFloat32` |
| `SendVideoWithDuration` | `VideoPipe.SendTimedAccessUnit` (timestamp RTP de 90 kHz) |
| `ReceiveVideo` | `VideoPipe.Receive` |
| `OnMuteState` | `engine.PeerMuteChangedEvent` (mute do outro lado) |
| `OnVideoState` | `engine.PeerVideoStateChangedEvent` |
| `OnGroupState` | `engine.GroupUpdatedEvent` |
| `OnWaitingRoomState` | `engine.WaitingRoomUpdatedEvent` |
| `OnHandRaise` / `OnScreenShare` / `OnReaction` | `HandRaisedEvent` / `ScreenShareChangedEvent` / `ReactionEvent` |
| `OnVideoKeyframeRequest` | `engine.VideoKeyframeNeededEvent` |
| `OnReady` | `engine.MediaConnectedEvent` |

## 5. `internal/session/caller_test.go` (substituição completa)

O teste antigo montava structs do `meowcaller`. Este testa as mesmas conversões com os tipos da biblioteca nova, mais o ciclo de uma oferta recebida:

```go
package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"

	voip "github.com/w3nder/whatsmeow-voip"
	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"

	"github.com/w3nder/whatsmeow-gateway/internal/call"
)

func newTestCaller(t *testing.T) *callerAdapter {
	t.Helper()
	caller, err := newCallerAdapter(whatsmeow.NewClient(&store.Device{}, nil))
	if err != nil {
		t.Fatalf("newCallerAdapter: %v", err)
	}
	return caller
}

func TestPhaseFromLibrary(t *testing.T) {
	cases := map[signaling.CallPhase]call.Phase{
		signaling.CallPhaseIdle:        call.PhaseIdle,
		signaling.CallPhaseCalling:     call.PhaseCalling,
		signaling.CallPhaseRinging:     call.PhaseRinging,
		signaling.CallPhaseWaitingRoom: call.PhaseWaitingRoom,
		signaling.CallPhaseConnecting:  call.PhaseConnecting,
		signaling.CallPhaseActive:      call.PhaseActive,
		signaling.CallPhaseEnded:       call.PhaseEnded,
	}
	for lib, want := range cases {
		if got := phaseFrom(lib); got != want {
			t.Errorf("phaseFrom(%v) = %v, want %v", lib, got, want)
		}
	}
}

func TestVideoStateFromLibrary(t *testing.T) {
	orientation := uint8(2)
	got := videoStateFrom(engine.PeerVideoStateChangedEvent{State: signaling.VideoEnabled, Orientation: &orientation})
	if !got.Active || got.Upgrade || got.Orientation != 2 || got.Raw != int(signaling.VideoEnabled) {
		t.Errorf("videoStateFrom = %+v", got)
	}
}

func TestReactionFromLibraryFlattensJIDs(t *testing.T) {
	sender := types.NewJID("5511888888888", types.DefaultUserServer)
	emoji := "👍"
	pid := uint32(4)
	got := reactionFrom(engine.ReactionEvent{Participant: sender, Emoji: &emoji, PID: &pid, Removed: true})
	if got.Emoji != emoji || got.Sender != sender.String() || got.ParticipantID != "4" || !got.Removed {
		t.Errorf("reactionFrom = %+v, want the flattened reaction", got)
	}
}

func TestGroupStateFromLibraryFlattensParticipants(t *testing.T) {
	jid := types.NewJID("5511888888888", types.DefaultUserServer)
	pn := types.NewJID("5511777777777", types.DefaultUserServer)
	state := "connected"
	got := groupStateFrom(&signaling.GroupCallUpdate{
		TransactionID: 7,
		Participants:  []signaling.GroupCallParticipant{{JID: jid, PN: &pn, State: &state}},
	}, nil)
	if got.TransactionID != 7 || len(got.Participants) != 1 {
		t.Fatalf("groupStateFrom = %+v", got)
	}
	p := got.Participants[0]
	if p.JID != jid.String() || p.PN != pn.String() || p.State != "connected" || p.HandRaised {
		t.Errorf("participant = %+v, want the flattened participant", p)
	}
}

func TestWaitingRoomFromLibrary(t *testing.T) {
	jid := types.NewJID("5511888888888", types.DefaultUserServer)
	tx := uint32(3)
	got := waitingRoomFrom(&signaling.WaitingRoom{
		Enabled:       true,
		IsAdmin:       true,
		TransactionID: &tx,
		Users:         []signaling.WaitingRoomUser{{JID: jid, State: "pending"}},
	}, true)
	if !got.Enabled || !got.IsAdmin || !got.InWaitingRoom || got.TransactionID != 3 {
		t.Errorf("waitingRoomFrom = %+v, want the admin-enabled room", got)
	}
	if len(got.Users) != 1 || got.Users[0].JID != jid.String() || got.Users[0].State != "pending" {
		t.Errorf("users = %+v, want the pending user", got.Users)
	}
}

func TestJIDStringKeepsEmptyEmpty(t *testing.T) {
	if got := jidString(types.EmptyJID); got != "" {
		t.Errorf("jidString(empty) = %q, want an empty string", got)
	}
	jid := types.NewJID("5511888888888", types.DefaultUserServer)
	if got := jidString(jid); got != jid.String() {
		t.Errorf("jidString = %q, want %q", got, jid.String())
	}
	if got := optJIDString(nil); got != "" {
		t.Errorf("optJIDString(nil) = %q", got)
	}
}

func TestCallerRejectsInvalidTargetsBeforeSignaling(t *testing.T) {
	caller := newTestCaller(t)
	ctx := context.Background()
	if _, err := caller.Call(ctx, "not a number", false); !errors.Is(err, voip.ErrInvalidTarget) {
		t.Fatalf("direct call: %v", err)
	}
	if _, err := caller.GroupCall(ctx, []string{"+12", "bad!"}, call.GroupOptions{}); !errors.Is(err, voip.ErrInvalidTarget) {
		t.Fatalf("group call: %v", err)
	}
	if _, err := caller.GroupCallByID(ctx, "123@s.whatsapp.net", call.GroupOptions{}); !errors.Is(err, voip.ErrInvalidTarget) {
		t.Fatalf("group by id: %v", err)
	}
}

func TestIncomingOfferLifecycle(t *testing.T) {
	caller := newTestCaller(t)
	creator := types.NewJID("5511999999999", types.DefaultUserServer)
	from := creator
	from.Device = 3
	var got call.LiveCall
	caller.OnIncomingCall(func(lc call.LiveCall) { got = lc })
	caller.handleEvent(&signaling.IncomingCall{
		From:   from,
		Action: signaling.OfferAction{CallRef: signaling.CallRef{CallID: "CALL1", CallCreator: creator}, IsVideo: true},
	})
	if got == nil {
		t.Fatal("incoming offer must reach the gateway")
	}
	if got.ID() != "CALL1" || got.Peer() != creator.String() || !got.IsVideo() || got.IsGroup() {
		t.Fatalf("unexpected call view: %s %s %v %v", got.ID(), got.Peer(), got.IsVideo(), got.IsGroup())
	}
	if err := got.StartVideo(); !errors.Is(err, errCallNoMedia) {
		t.Fatalf("control before answer: %v", err)
	}
	var phases []call.Phase
	var reason string
	got.OnStateChange(func(p call.Phase) { phases = append(phases, p) })
	got.OnEnd(func(r string) { reason = r })
	reasonText := "timeout"
	caller.handleEvent(&signaling.IncomingCall{
		From:   from,
		Action: signaling.TerminateAction{CallRef: signaling.CallRef{CallID: "CALL1", CallCreator: creator}, Reason: &reasonText},
	})
	if reason != "timeout" || len(phases) != 1 || phases[0] != call.PhaseEnded {
		t.Fatalf("end: reason %q phases %v", reason, phases)
	}
	if err := got.Answer(); !errors.Is(err, errCallFinished) {
		t.Fatalf("answer after end: %v", err)
	}
	if caller.lookup("CALL1") != nil {
		t.Fatal("ended calls are untracked")
	}
}

func TestVideoTimestampsFollowDuration(t *testing.T) {
	if got := rtpTicks(time.Second / 30); got != 3000 {
		t.Fatalf("30fps ticks: %d", got)
	}
	if got := rtpTicks(0); got != callVideoStride {
		t.Fatalf("default ticks: %d", got)
	}
}
```

## 6. `internal/call/recorder.go`: `SampleRate` e `FrameSamples`

O áudio do whatsmeow-voip tem o mesmo formato do meowcaller: PCM mono a 16 kHz em quadros de 60 ms (960 amostras).

| meowcaller | whatsmeow-voip | Valor |
| --- | --- | --- |
| `meowcaller.SampleRate` (constante sem tipo) | `voip.WASampleRate` (`uint32`) | 16000 |
| `meowcaller.FrameSamples` (constante sem tipo) | `voip.WAFrameSamples` (constante sem tipo) | 960 |

Troque o import `github.com/purpshell/meowcaller` por `voip "github.com/w3nder/whatsmeow-voip"` e o bloco de constantes por:

```go
const (
	SampleRate   = 16_000
	FrameSamples = voip.WAFrameSamples
)
```

`SampleRate` fica como literal porque `voip.WASampleRate` tem tipo `uint32`. O `recorder.go` usa `SampleRate` como constante sem tipo em três lugares: em `time.Duration` (`frameInterval`), em `int` (`Duration`) e em `uint32` (o cabeçalho WAV). Se preferir derivar da biblioteca, use `SampleRate = int(voip.WASampleRate)` e ajuste esses três usos com conversões explícitas. O resto do arquivo não muda.

## 7. Testes de `internal/call`

`outbound_test.go` usava `meowcaller.PCMStream` para ler, quadro a quadro, o áudio que o gateway entrega à chamada. Crie `internal/call/pcmsource_test.go`, que faz a mesma leitura (s16le, quadros de 960 amostras, o último quadro parcial completado com zeros):

```go
package call_test

import (
	"encoding/binary"
	"errors"
	"io"

	voip "github.com/w3nder/whatsmeow-voip"

	"github.com/w3nder/whatsmeow-gateway/internal/call"
)

type pcmSource struct {
	r   io.ReadCloser
	buf []byte
	pcm []int16
}

func newPCMSource(r io.ReadCloser) *pcmSource {
	return &pcmSource{r: r, buf: make([]byte, call.FrameSamples*2), pcm: make([]int16, call.FrameSamples)}
}

func (s *pcmSource) ReadFrame() ([]float32, error) {
	n, err := io.ReadFull(s.r, s.buf)
	if n == 0 {
		return nil, err
	}
	clear(s.buf[n:])
	for i := range s.pcm {
		s.pcm[i] = int16(binary.LittleEndian.Uint16(s.buf[2*i:]))
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		err = nil
	}
	return voip.PCM16ToFloat32(s.pcm), err
}
```

Em `internal/call/outbound_test.go`, remova o import do `meowcaller` e troque:

| De | Para |
| --- | --- |
| `meowcaller.AudioSource` | `*pcmSource` |
| `meowcaller.PCMStream(` | `newPCMSource(` |
| `meowcaller.FrameSamples` | `call.FrameSamples` |

Por exemplo:

```sh
sed -i -e '/"github.com\/purpshell\/meowcaller"/d' \
  -e 's/meowcaller\.AudioSource/*pcmSource/g' \
  -e 's/meowcaller\.PCMStream(/newPCMSource(/g' \
  -e 's/meowcaller\.FrameSamples/call.FrameSamples/g' \
  internal/call/outbound_test.go
gofmt -w internal/call/outbound_test.go
```

## 8. Dockerfile

O build atual usa `CGO_ENABLED=0` e roda em `distroless/static`. Com a libopus, o build precisa de cgo. Há duas formas de fazer.

### 8.1 Binário estático (recomendado): Alpine/musl, runtime continua `distroless/static`

O Alpine não tem um pacote com a `libopus.a`: o `opus-dev` traz só a biblioteca dinâmica, e o link com `-static` falha com `cannot find -lopus`. Por isso este estágio compila a libopus 1.6.1 do código-fonte como biblioteca estática. O SHA-256 é o publicado em `downloads.xiph.org/releases/opus/SHA256SUMS.txt`.

```dockerfile
FROM golang:1.26-alpine AS build

ARG OPUS_VERSION=1.6.1
ARG OPUS_SHA256=6ffcb593207be92584df15b32466ed64bbec99109f007c82205f0194572411a1

RUN apk add --no-cache build-base pkgconf ca-certificates curl

RUN curl -fsSL -o /tmp/opus.tar.gz https://downloads.xiph.org/releases/opus/opus-${OPUS_VERSION}.tar.gz \
 && echo "${OPUS_SHA256}  /tmp/opus.tar.gz" | sha256sum -c - \
 && tar -xzf /tmp/opus.tar.gz -C /tmp \
 && cd /tmp/opus-${OPUS_VERSION} \
 && ./configure --prefix=/usr/local --enable-static --disable-shared --disable-doc --disable-extra-programs \
 && make -j"$(nproc)" install \
 && rm -rf /tmp/opus.tar.gz /tmp/opus-${OPUS_VERSION}

ENV PKG_CONFIG_PATH=/usr/local/lib/pkgconfig

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=1 GOOS=linux go build \
    -ldflags '-linkmode external -extldflags "-static"' \
    -o /out/gateway ./cmd/gateway

RUN cat /etc/ssl/certs/ca-certificates.crt tls/clickmassax-ca.crt > /out/ca-bundle.crt

FROM gcr.io/distroless/static-debian12

COPY --from=build /out/gateway /gateway
COPY --from=build /out/ca-bundle.crt /etc/clickmassax/ca-bundle.crt

ENV SSL_CERT_FILE=/etc/clickmassax/ca-bundle.crt

USER nonroot:nonroot

ENTRYPOINT ["/gateway"]
```

O binário final é estático (`file` mostra `statically linked`) e já contém a libopus 1.6.1. A imagem de runtime continua sendo `gcr.io/distroless/static-debian12`, sem nenhuma `.so`.

### 8.2 Alternativa: glibc com `libopus0` no runtime

Se preferir não compilar a libopus, faça o link dinâmico com a libopus da distribuição e use um runtime glibc da mesma versão do Debian usado no build. O `golang:1.26` é Debian 13 (trixie):

```dockerfile
FROM golang:1.26-trixie AS build

RUN apt-get update \
 && apt-get install -y --no-install-recommends libopus-dev pkg-config \
 && rm -rf /var/lib/apt/lists/*

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=1 GOOS=linux go build -o /out/gateway ./cmd/gateway

RUN cat /etc/ssl/certs/ca-certificates.crt tls/clickmassax-ca.crt > /out/ca-bundle.crt

FROM debian:trixie-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends libopus0 \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --system --uid 65532 --no-create-home nonroot

COPY --from=build /out/gateway /gateway
COPY --from=build /out/ca-bundle.crt /etc/clickmassax/ca-bundle.crt

ENV SSL_CERT_FILE=/etc/clickmassax/ca-bundle.crt

USER nonroot:nonroot

ENTRYPOINT ["/gateway"]
```

Aqui o runtime precisa da `libopus.so.0` (`ldd /gateway` mostra `libopus.so.0 => /lib/.../libopus.so.0`). O trixie traz a libopus 1.5.x, suficiente para a biblioteca. `distroless/static` não serve nesse caso. `distroless/base-debian12` também não, porque não traz a libopus.

## 9. Verificação feita

As mudanças deste guia foram aplicadas em uma cópia do gateway, com `replace github.com/w3nder/whatsmeow-voip => <caminho local>` no `go.mod`, seguido de `go mod tidy`. O repositório original do gateway não foi alterado. Resultado:

- `go mod tidy`: `meowcaller` e `pion/opus` saíram do `go.mod`.
- `go build ./...`: ok.
- `go vet ./...`: ok.
- `go test -race -count=1 ./internal/session/... ./internal/call/...`: ok.
- `go test -count=1 ./internal/...`: todos os pacotes ok.
- `docker build` com o Dockerfile da seção 8.1 (Alpine 3, arm64): ok. O binário saiu `statically linked`, contém `libopus 1.6.1` e, rodando em `distroless/static`, chega até a validação de configuração (`missing required env ...`).
- `docker build` com o Dockerfile da seção 8.2: ok. O binário faz link com `libopus.so.0` do trixie e também chega até a validação de configuração.

Nos dois builds Docker de teste, a biblioteca foi copiada para o contexto de build porque o `replace` apontava para um caminho local. Com a versão publicada (`go get github.com/w3nder/whatsmeow-voip@...`), não há `replace` nem cópia extra: os Dockerfiles acima funcionam como estão.
