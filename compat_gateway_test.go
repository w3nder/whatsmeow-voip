package voip_test

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"

	voip "github.com/w3nder/whatsmeow-voip"
	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type Phase int

const (
	PhaseIdle Phase = iota
	PhaseCalling
	PhaseRinging
	PhaseConnecting
	PhaseActive
	PhaseEnded
	PhaseWaitingRoom
)

type GroupOptions struct {
	GroupJID string
	Video    bool
}

type Link struct {
	Token string
	URL   string
	Video bool
}

type LinkPreview struct {
	Token            string
	Video            bool
	ApprovalRequired bool
	IsAdmin          bool
	Creator          string
	CreatorPN        string
}

type VideoState struct {
	Active      bool
	Upgrade     bool
	Orientation int
	Raw         int
}

type Reaction struct {
	Emoji         string
	ParticipantID string
	Sender        string
	Removed       bool
}

type GroupParticipant struct {
	JID        string
	PN         string
	State      string
	HandRaised bool
}

type GroupState struct {
	TransactionID uint32
	Participants  []GroupParticipant
}

type WaitingRoomUser struct {
	JID   string
	PN    string
	State string
}

type WaitingRoom struct {
	Enabled       bool
	IsAdmin       bool
	InWaitingRoom bool
	TransactionID uint32
	Users         []WaitingRoomUser
}

type HandState struct {
	Participant string
	Raised      bool
}

type ScreenShare struct {
	Participant string
	Active      bool
	Version     uint32
}

type Caller interface {
	Call(ctx context.Context, target string, video bool) (LiveCall, error)
	GroupCall(ctx context.Context, targets []string, opts GroupOptions) (LiveCall, error)
	GroupCallByID(ctx context.Context, groupID string, opts GroupOptions) (LiveCall, error)
	CreateCallLink(ctx context.Context, video bool) (Link, error)
	PreviewCallLink(ctx context.Context, tokenOrURL string, video bool) (LinkPreview, error)
	JoinCallLink(ctx context.Context, tokenOrURL string, video bool) (LiveCall, error)
	OnIncomingCall(fn func(LiveCall))
}

type LiveCall interface {
	ID() string
	Peer() string
	IsVideo() bool
	IsGroup() bool

	Answer() error
	Reject() error
	Hangup() error

	StartVideo() error
	AcceptVideo() error
	StopVideo() error
	SetVideoEnabled(enabled bool) error
	SetVideoOrientation(orientation int) error
	SendVideo(accessUnit []byte, duration time.Duration) error

	SendReaction(emoji string) error
	SetHandRaised(raised bool) error
	StartScreenShare(id *uint32) error
	StopScreenShare() error

	AddParticipant(ctx context.Context, target string) error
	RingParticipant(ctx context.Context, target string) error
	SetApprovalRequired(ctx context.Context, enabled bool) error
	AdmitParticipant(ctx context.Context, user string) error
	DenyParticipant(ctx context.Context, user string) error

	Play(src io.ReadCloser) error
	Receive(sink func(frame []float32))
	ReceiveVideo(sink func(accessUnit []byte))

	OnReady(fn func())
	OnEnd(fn func(reason string))
	OnStateChange(fn func(phase Phase))
	OnPeerAccept(fn func())
	OnMuteState(fn func(muted bool))
	OnVideoState(fn func(VideoState))
	OnReaction(fn func(Reaction))
	OnGroupState(fn func(GroupState))
	OnWaitingRoomState(fn func(WaitingRoom))
	OnHandRaise(fn func(HandState))
	OnScreenShare(fn func(ScreenShare))
	OnVideoKeyframeRequest(fn func())
}

var (
	_ Caller   = (*gatewayCaller)(nil)
	_ LiveCall = (*gatewayCall)(nil)
)

const (
	gatewayVideoStride   uint32 = 3000
	gatewayVideoClockHz         = 90_000
	gatewayAudioCapacity        = 8
)

var (
	errGatewayNoMedia      = errors.New("gateway: call has no media session yet")
	errGatewayNotIncoming  = errors.New("gateway: call is not an incoming offer")
	errGatewayNoUpgrade    = errors.New("gateway: no pending peer video request")
	errGatewayNoVideo      = errors.New("gateway: video is not active")
	errGatewayOrientation  = errors.New("gateway: video orientation must be 0..3")
	errGatewayCallFinished = errors.New("gateway: call already ended")
)

type gatewayCaller struct {
	client   *voip.Client
	mu       sync.Mutex
	calls    map[string]*gatewayCall
	incoming func(LiveCall)
}

func newGatewayCaller(wa *whatsmeow.Client) (*gatewayCaller, error) {
	client, err := voip.New(wa, voip.Options{})
	if err != nil {
		return nil, err
	}
	g := &gatewayCaller{client: client, calls: make(map[string]*gatewayCall)}
	wa.AddEventHandler(g.handleEvent)
	return g, nil
}

func (g *gatewayCaller) track(c *gatewayCall) {
	g.mu.Lock()
	g.calls[c.ID()] = c
	g.mu.Unlock()
}

func (g *gatewayCaller) untrack(c *gatewayCall) {
	g.mu.Lock()
	if g.calls[c.ID()] == c {
		delete(g.calls, c.ID())
	}
	g.mu.Unlock()
}

func (g *gatewayCaller) lookup(id string) *gatewayCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls[id]
}

func (g *gatewayCaller) handleEvent(evt any) {
	call, ok := evt.(*signaling.IncomingCall)
	if !ok || call.Action == nil {
		return
	}
	if offer, ok := call.Action.(signaling.OfferAction); ok {
		g.mu.Lock()
		fn := g.incoming
		_, known := g.calls[offer.CallID]
		g.mu.Unlock()
		if fn == nil || known {
			return
		}
		c := newGatewayCall(g, offer.IsVideo, offer.GroupJID != nil || call.Group != nil)
		c.id = offer.CallID
		c.peer = call.From.ToNonAD()
		c.incoming = call
		g.track(c)
		c.setPhase(PhaseRinging)
		fn(c)
		return
	}
	if c := g.lookup(call.Action.Identity().CallID); c != nil {
		c.handleSignal(call)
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

func (g *gatewayCaller) start(c *gatewayCall, handle *voip.CallHandle, err error) (LiveCall, error) {
	if err != nil {
		c.release()
		return nil, err
	}
	c.id = handle.CallID()
	g.track(c)
	c.attach(handle)
	return c, nil
}

func (g *gatewayCaller) Call(ctx context.Context, target string, video bool) (LiveCall, error) {
	peer, err := voip.ParseTarget(target)
	if err != nil {
		return nil, err
	}
	if peer.Server == types.GroupServer {
		return g.GroupCallByID(ctx, peer.String(), GroupOptions{Video: video})
	}
	c := newGatewayCall(g, video, false)
	c.peer = peer
	handle, err := g.client.CallDirect(ctx, peer, c.options())
	return g.start(c, handle, err)
}

func (g *gatewayCaller) GroupCall(ctx context.Context, targets []string, opts GroupOptions) (LiveCall, error) {
	jids, err := parseTargets(targets)
	if err != nil {
		return nil, err
	}
	groupOpts := voip.GroupCallOptions{}
	c := newGatewayCall(g, opts.Video, true)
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

func (g *gatewayCaller) GroupCallByID(ctx context.Context, groupID string, opts GroupOptions) (LiveCall, error) {
	group, err := parseGroupJID(groupID)
	if err != nil {
		return nil, err
	}
	c := newGatewayCall(g, opts.Video, true)
	c.peer = group
	handle, err := g.client.GroupBoundCall(ctx, group, nil, c.options())
	return g.start(c, handle, err)
}

func (g *gatewayCaller) CreateCallLink(ctx context.Context, video bool) (Link, error) {
	link, err := g.client.CreateCallLink(ctx, linkMedia(video))
	if err != nil {
		return Link{}, err
	}
	return Link{Token: link.Token, URL: link.URL(), Video: link.Media == signaling.CallLinkVideo}, nil
}

func (g *gatewayCaller) PreviewCallLink(ctx context.Context, tokenOrURL string, video bool) (LinkPreview, error) {
	preview, err := g.client.PreviewCallLink(ctx, tokenOrURL, linkMedia(video))
	if err != nil {
		return LinkPreview{}, err
	}
	return LinkPreview{
		Token:            preview.Token,
		Video:            preview.Media == signaling.CallLinkVideo,
		ApprovalRequired: preview.WaitingRoomEnabled,
		IsAdmin:          preview.IsAdmin,
		Creator:          jidString(preview.Creator),
		CreatorPN:        optJIDString(preview.CreatorPN),
	}, nil
}

func (g *gatewayCaller) JoinCallLink(ctx context.Context, tokenOrURL string, video bool) (LiveCall, error) {
	c := newGatewayCall(g, video, true)
	handle, err := g.client.JoinCallLinkCall(ctx, tokenOrURL, linkMedia(video), c.options())
	return g.start(c, handle, err)
}

func (g *gatewayCaller) OnIncomingCall(fn func(LiveCall)) {
	g.mu.Lock()
	g.incoming = fn
	g.mu.Unlock()
}

type gatewayCallbacks struct {
	ready       func()
	end         func(string)
	state       func(Phase)
	peerAccept  func()
	mute        func(bool)
	video       func(VideoState)
	reaction    func(Reaction)
	group       func(GroupState)
	waitingRoom func(WaitingRoom)
	hand        func(HandState)
	screen      func(ScreenShare)
	keyframe    func()
}

type gatewayCall struct {
	caller   *gatewayCaller
	id       string
	peer     types.JID
	video    bool
	group    bool
	incoming *signaling.IncomingCall
	audio    *voip.PCMAudio
	ctx      context.Context
	cancel   context.CancelFunc
	endOnce  sync.Once

	mu         sync.Mutex
	cb         gatewayCallbacks
	handle     *voip.CallHandle
	videoPipe  *voip.VideoPipe
	videoTS    uint32
	videoSink  func([]byte)
	pumped     map[*voip.VideoPipe]struct{}
	upgrade    *engine.MediaVideoUpgradeToken
	phase      Phase
	ended      bool
	endReason  string
	lastMuted  bool
	mutedKnown bool
}

func newGatewayCall(caller *gatewayCaller, video, group bool) *gatewayCall {
	ctx, cancel := context.WithCancel(context.Background())
	c := &gatewayCall{
		caller: caller,
		video:  video,
		group:  group,
		audio:  voip.NewPCMAudio(gatewayAudioCapacity, gatewayAudioCapacity),
		ctx:    ctx,
		cancel: cancel,
		pumped: make(map[*voip.VideoPipe]struct{}),
		phase:  PhaseIdle,
	}
	if video {
		c.videoPipe = voip.NewVideoPipe(gatewayVideoStride, true)
	}
	return c
}

func (c *gatewayCall) options() voip.CallOptions {
	opts := voip.CallOptions{AudioSource: c.audio, AudioSink: c.audio}
	c.mu.Lock()
	pipe := c.videoPipe
	c.mu.Unlock()
	if pipe != nil {
		opts.VideoSource, opts.VideoSink = pipe, pipe
	}
	return opts
}

func (c *gatewayCall) release() {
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

func (c *gatewayCall) attach(handle *voip.CallHandle) {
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

func (c *gatewayCall) currentHandle() (*voip.CallHandle, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return nil, errGatewayCallFinished
	}
	if c.handle == nil {
		return nil, errGatewayNoMedia
	}
	return c.handle, nil
}

func (c *gatewayCall) pumpEvents(handle *voip.CallHandle) {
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

func (c *gatewayCall) onMediaEvent(handle *voip.CallHandle, event engine.MediaEvent) {
	switch evt := event.(type) {
	case engine.MediaConnectedEvent:
		c.setPhase(PhaseActive)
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
			fn(HandState{Participant: jidString(evt.Participant), Raised: evt.Raised})
		}
	case engine.ScreenShareChangedEvent:
		if fn := c.callbacks().screen; fn != nil {
			fn(ScreenShare{
				Participant: jidString(evt.Participant),
				Active:      evt.ScreenShare.State == signaling.ScreenShareStarted,
				Version:     evt.ScreenShare.Version,
			})
		}
	case engine.ReactionEvent:
		if fn := c.callbacks().reaction; fn != nil {
			fn(reactionFrom(evt))
		}
	case engine.ClosedEvent:
		c.mu.Lock()
		if c.endReason == "" {
			c.endReason = evt.Reason.String()
		}
		c.mu.Unlock()
	}
	c.observeMute(handle)
}

func (c *gatewayCall) observeMute(handle *voip.CallHandle) {
	muted := handle.IsMuted()
	c.mu.Lock()
	changed := !c.mutedKnown || c.lastMuted != muted
	c.lastMuted, c.mutedKnown = muted, true
	fn := c.cb.mute
	c.mu.Unlock()
	if changed && fn != nil {
		fn(muted)
	}
}

func (c *gatewayCall) handleSignal(call *signaling.IncomingCall) {
	switch action := call.Action.(type) {
	case signaling.PreAcceptAction:
		c.setPhase(PhaseRinging)
	case signaling.AcceptAction:
		c.setPhase(PhaseConnecting)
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

func (c *gatewayCall) callbacks() gatewayCallbacks {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cb
}

func phaseFrom(p signaling.CallPhase) Phase {
	switch p {
	case signaling.CallPhaseCalling:
		return PhaseCalling
	case signaling.CallPhaseRinging:
		return PhaseRinging
	case signaling.CallPhaseWaitingRoom:
		return PhaseWaitingRoom
	case signaling.CallPhaseConnecting:
		return PhaseConnecting
	case signaling.CallPhaseActive:
		return PhaseActive
	case signaling.CallPhaseEnded:
		return PhaseEnded
	default:
		return PhaseIdle
	}
}

func (c *gatewayCall) refreshPhase() {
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

func (c *gatewayCall) setPhase(phase Phase) {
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

func (c *gatewayCall) finish(reason string) {
	c.endOnce.Do(func() {
		c.mu.Lock()
		c.ended = true
		c.phase = PhaseEnded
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
			cb.state(PhaseEnded)
		}
		if cb.end != nil {
			cb.end(final)
		}
	})
}

func (c *gatewayCall) ID() string {
	return c.id
}

func (c *gatewayCall) Peer() string {
	return jidString(c.peer)
}

func (c *gatewayCall) IsVideo() bool {
	if handle, err := c.currentHandle(); err == nil {
		return handle.IsVideo()
	}
	return c.video
}

func (c *gatewayCall) IsGroup() bool {
	if handle, err := c.currentHandle(); err == nil && handle.IsGroup() {
		return true
	}
	return c.group
}

func (c *gatewayCall) Answer() error {
	if c.incoming == nil {
		return errGatewayNotIncoming
	}
	c.mu.Lock()
	if c.ended {
		c.mu.Unlock()
		return errGatewayCallFinished
	}
	if c.handle != nil {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()
	c.setPhase(PhaseConnecting)
	handle, err := c.caller.client.Accept(c.ctx, c.incoming, voip.AcceptOptions{CallOptions: c.options(), LocalOnlyOnCancel: true})
	if err != nil {
		return err
	}
	c.attach(handle)
	return nil
}

func (c *gatewayCall) Reject() error {
	if c.incoming == nil {
		return errGatewayNotIncoming
	}
	err := c.caller.client.Reject(c.ctx, c.incoming)
	c.finish("rejected")
	return err
}

func (c *gatewayCall) Hangup() error {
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

func (c *gatewayCall) replaceVideoPipe(pipe *voip.VideoPipe) {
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

func (c *gatewayCall) beginVideo(start func(*voip.CallHandle, *voip.VideoPipe) error) error {
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	pipe := voip.NewVideoPipe(gatewayVideoStride, true)
	if err := start(handle, pipe); err != nil {
		pipe.Close()
		return err
	}
	c.replaceVideoPipe(pipe)
	return nil
}

func (c *gatewayCall) StartVideo() error {
	return c.beginVideo(func(handle *voip.CallHandle, pipe *voip.VideoPipe) error {
		return handle.StartVideo(c.ctx, pipe, pipe)
	})
}

func (c *gatewayCall) AcceptVideo() error {
	c.mu.Lock()
	token := c.upgrade
	c.mu.Unlock()
	if token == nil {
		return errGatewayNoUpgrade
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

func (c *gatewayCall) StopVideo() error {
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return handle.StopVideo(c.ctx)
}

func (c *gatewayCall) SetVideoEnabled(enabled bool) error {
	if !enabled {
		return c.StopVideo()
	}
	return c.beginVideo(func(handle *voip.CallHandle, pipe *voip.VideoPipe) error {
		return handle.ResumeVideo(c.ctx, pipe, pipe)
	})
}

func (c *gatewayCall) SetVideoOrientation(orientation int) error {
	if orientation < 0 || orientation > 3 {
		return errGatewayOrientation
	}
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return handle.SetVideoOrientation(c.ctx, uint8(orientation))
}

func rtpTicks(duration time.Duration) uint32 {
	if duration <= 0 {
		return gatewayVideoStride
	}
	return uint32((int64(duration)*gatewayVideoClockHz + int64(time.Second)/2) / int64(time.Second))
}

func (c *gatewayCall) SendVideo(accessUnit []byte, duration time.Duration) error {
	c.mu.Lock()
	pipe := c.videoPipe
	ts := c.videoTS
	c.videoTS += rtpTicks(duration)
	c.mu.Unlock()
	if pipe == nil {
		return errGatewayNoVideo
	}
	return pipe.SendTimedAccessUnit(c.ctx, engine.TimedVideoFrame{Data: accessUnit, Timestamp: ts, CapturedAt: time.Now()})
}

func (c *gatewayCall) SendReaction(emoji string) error {
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return handle.SendReaction(emoji)
}

func (c *gatewayCall) SetHandRaised(raised bool) error {
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return handle.SetHandRaised(c.ctx, raised)
}

func (c *gatewayCall) StartScreenShare(id *uint32) error {
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return handle.StartScreenShare(c.ctx, id)
}

func (c *gatewayCall) StopScreenShare() error {
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return handle.StopScreenShare(c.ctx)
}

func (c *gatewayCall) withTarget(target string, apply func(*voip.CallHandle, types.JID) error) error {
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

func (c *gatewayCall) AddParticipant(ctx context.Context, target string) error {
	return c.withTarget(target, func(handle *voip.CallHandle, jid types.JID) error {
		return handle.InviteParticipant(ctx, jid)
	})
}

func (c *gatewayCall) RingParticipant(ctx context.Context, target string) error {
	return c.withTarget(target, func(handle *voip.CallHandle, jid types.JID) error {
		return handle.RingParticipant(ctx, jid)
	})
}

func (c *gatewayCall) SetApprovalRequired(ctx context.Context, enabled bool) error {
	handle, err := c.currentHandle()
	if err != nil {
		return err
	}
	return handle.SetApprovalRequired(ctx, enabled)
}

func (c *gatewayCall) AdmitParticipant(ctx context.Context, user string) error {
	return c.withTarget(user, func(handle *voip.CallHandle, jid types.JID) error {
		return handle.AdmitWaitingUser(ctx, jid)
	})
}

func (c *gatewayCall) DenyParticipant(ctx context.Context, user string) error {
	return c.withTarget(user, func(handle *voip.CallHandle, jid types.JID) error {
		return handle.DenyWaitingUser(ctx, jid)
	})
}

func (c *gatewayCall) Play(src io.ReadCloser) error {
	c.mu.Lock()
	if c.ended {
		c.mu.Unlock()
		src.Close()
		return errGatewayCallFinished
	}
	c.mu.Unlock()
	go func() {
		defer src.Close()
		_ = voip.StreamPCM16(c.ctx, src, c.audio)
	}()
	return nil
}

func (c *gatewayCall) Receive(sink func(frame []float32)) {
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

func (c *gatewayCall) ReceiveVideo(sink func(accessUnit []byte)) {
	c.mu.Lock()
	c.videoSink = sink
	c.mu.Unlock()
	c.startVideoPump()
}

func (c *gatewayCall) startVideoPump() {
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

func (c *gatewayCall) setCallback(set func(*gatewayCallbacks)) {
	c.mu.Lock()
	set(&c.cb)
	c.mu.Unlock()
}

func (c *gatewayCall) OnReady(fn func()) {
	c.setCallback(func(cb *gatewayCallbacks) { cb.ready = fn })
}

func (c *gatewayCall) OnEnd(fn func(reason string)) {
	c.setCallback(func(cb *gatewayCallbacks) { cb.end = fn })
}

func (c *gatewayCall) OnStateChange(fn func(phase Phase)) {
	c.setCallback(func(cb *gatewayCallbacks) { cb.state = fn })
}

func (c *gatewayCall) OnPeerAccept(fn func()) {
	c.setCallback(func(cb *gatewayCallbacks) { cb.peerAccept = fn })
}

func (c *gatewayCall) OnMuteState(fn func(muted bool)) {
	c.setCallback(func(cb *gatewayCallbacks) { cb.mute = fn })
}

func (c *gatewayCall) OnVideoState(fn func(VideoState)) {
	c.setCallback(func(cb *gatewayCallbacks) { cb.video = fn })
}

func (c *gatewayCall) OnReaction(fn func(Reaction)) {
	c.setCallback(func(cb *gatewayCallbacks) { cb.reaction = fn })
}

func (c *gatewayCall) OnGroupState(fn func(GroupState)) {
	c.setCallback(func(cb *gatewayCallbacks) { cb.group = fn })
}

func (c *gatewayCall) OnWaitingRoomState(fn func(WaitingRoom)) {
	c.setCallback(func(cb *gatewayCallbacks) { cb.waitingRoom = fn })
}

func (c *gatewayCall) OnHandRaise(fn func(HandState)) {
	c.setCallback(func(cb *gatewayCallbacks) { cb.hand = fn })
}

func (c *gatewayCall) OnScreenShare(fn func(ScreenShare)) {
	c.setCallback(func(cb *gatewayCallbacks) { cb.screen = fn })
}

func (c *gatewayCall) OnVideoKeyframeRequest(fn func()) {
	c.setCallback(func(cb *gatewayCallbacks) { cb.keyframe = fn })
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

func videoStateFrom(evt engine.PeerVideoStateChangedEvent) VideoState {
	state := VideoState{
		Active:  evt.State == signaling.VideoEnabled,
		Upgrade: evt.State.IsUpgradeRequest(),
		Raw:     int(evt.State),
	}
	if evt.Orientation != nil {
		state.Orientation = int(*evt.Orientation)
	}
	return state
}

func reactionFrom(evt engine.ReactionEvent) Reaction {
	r := Reaction{Sender: jidString(evt.Participant), Removed: evt.Removed}
	if evt.Emoji != nil {
		r.Emoji = *evt.Emoji
	}
	if evt.PID != nil {
		r.ParticipantID = strconv.FormatUint(uint64(*evt.PID), 10)
	}
	return r
}

func groupStateFrom(update *signaling.GroupCallUpdate, state *signaling.GroupCallState) GroupState {
	participants := make([]GroupParticipant, 0, len(update.Participants))
	for _, p := range update.Participants {
		gp := GroupParticipant{JID: jidString(p.JID), PN: optJIDString(p.PN)}
		if p.State != nil {
			gp.State = *p.State
		}
		if state != nil {
			gp.HandRaised = state.IsHandRaised(p.JID)
		}
		participants = append(participants, gp)
	}
	return GroupState{TransactionID: update.TransactionID, Participants: participants}
}

func waitingRoomFrom(room *signaling.WaitingRoom, inWaitingRoom bool) WaitingRoom {
	users := make([]WaitingRoomUser, 0, len(room.Users))
	for _, u := range room.Users {
		users = append(users, WaitingRoomUser{JID: jidString(u.JID), PN: optJIDString(u.PN), State: u.State})
	}
	w := WaitingRoom{Enabled: room.Enabled, IsAdmin: room.IsAdmin, InWaitingRoom: inWaitingRoom, Users: users}
	if room.TransactionID != nil {
		w.TransactionID = *room.TransactionID
	}
	return w
}

func newTestGatewayCaller(t *testing.T) *gatewayCaller {
	t.Helper()
	wa := whatsmeow.NewClient(&store.Device{}, nil)
	g, err := newGatewayCaller(wa)
	if err != nil {
		t.Fatalf("gateway caller: %v", err)
	}
	return g
}

func TestGatewayPhaseMappingCoversEverySignalingPhase(t *testing.T) {
	cases := map[signaling.CallPhase]Phase{
		signaling.CallPhaseIdle:        PhaseIdle,
		signaling.CallPhaseCalling:     PhaseCalling,
		signaling.CallPhaseRinging:     PhaseRinging,
		signaling.CallPhaseWaitingRoom: PhaseWaitingRoom,
		signaling.CallPhaseConnecting:  PhaseConnecting,
		signaling.CallPhaseActive:      PhaseActive,
		signaling.CallPhaseEnded:       PhaseEnded,
	}
	for in, want := range cases {
		if got := phaseFrom(in); got != want {
			t.Fatalf("phase %v: got %d want %d", in, got, want)
		}
	}
}

func TestGatewayRejectsInvalidTargetsBeforeSignaling(t *testing.T) {
	g := newTestGatewayCaller(t)
	ctx := context.Background()
	if _, err := g.Call(ctx, "not a number", false); !errors.Is(err, voip.ErrInvalidTarget) {
		t.Fatalf("direct call: %v", err)
	}
	if _, err := g.GroupCall(ctx, []string{"+12", "bad!"}, GroupOptions{}); !errors.Is(err, voip.ErrInvalidTarget) {
		t.Fatalf("group call: %v", err)
	}
	if _, err := g.GroupCallByID(ctx, "123@s.whatsapp.net", GroupOptions{}); !errors.Is(err, voip.ErrInvalidTarget) {
		t.Fatalf("group by id: %v", err)
	}
	if jid, err := parseGroupJID("120363000000000000"); err != nil || jid.Server != types.GroupServer {
		t.Fatalf("bare group id: %v %v", jid, err)
	}
}

func TestGatewayIncomingOfferLifecycle(t *testing.T) {
	g := newTestGatewayCaller(t)
	creator := types.NewJID("5511999999999", types.DefaultUserServer)
	from := creator
	from.Device = 3
	var got LiveCall
	g.OnIncomingCall(func(call LiveCall) { got = call })
	g.handleEvent(&signaling.IncomingCall{
		From:   from,
		Action: signaling.OfferAction{CallRef: signaling.CallRef{CallID: "CALL1", CallCreator: creator}, IsVideo: true},
	})
	if got == nil {
		t.Fatal("incoming offer must reach the gateway")
	}
	if got.ID() != "CALL1" || got.Peer() != creator.String() || !got.IsVideo() || got.IsGroup() {
		t.Fatalf("unexpected call view: %s %s %v %v", got.ID(), got.Peer(), got.IsVideo(), got.IsGroup())
	}
	if err := got.StartVideo(); !errors.Is(err, errGatewayNoMedia) {
		t.Fatalf("control before answer: %v", err)
	}
	if err := got.AcceptVideo(); !errors.Is(err, errGatewayNoUpgrade) {
		t.Fatalf("accept video without request: %v", err)
	}
	if err := got.SetVideoOrientation(4); !errors.Is(err, errGatewayOrientation) {
		t.Fatalf("orientation bounds: %v", err)
	}
	var phases []Phase
	var reason string
	got.OnStateChange(func(p Phase) { phases = append(phases, p) })
	got.OnEnd(func(r string) { reason = r })
	reasonText := "timeout"
	g.handleEvent(&signaling.IncomingCall{
		From:   from,
		Action: signaling.TerminateAction{CallRef: signaling.CallRef{CallID: "CALL1", CallCreator: creator}, Reason: &reasonText},
	})
	if reason != "timeout" {
		t.Fatalf("end reason: %q", reason)
	}
	if len(phases) != 1 || phases[0] != PhaseEnded {
		t.Fatalf("phases: %v", phases)
	}
	if err := got.Answer(); !errors.Is(err, errGatewayCallFinished) {
		t.Fatalf("answer after end: %v", err)
	}
	if g.lookup("CALL1") != nil {
		t.Fatal("ended calls are untracked")
	}
}

func TestGatewayVideoTimestampsFollowDuration(t *testing.T) {
	if got := rtpTicks(time.Second / 30); got != 3000 {
		t.Fatalf("30fps ticks: %d", got)
	}
	if got := rtpTicks(0); got != gatewayVideoStride {
		t.Fatalf("default ticks: %d", got)
	}
}
