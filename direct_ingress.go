package voip

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type AuthorizedAnswer struct {
	Generation uint64
	Creator    types.JID
	Sender     types.JID
}

type AnswerAuthorizationKind uint8

const (
	AnswerContinue AnswerAuthorizationKind = iota
	AnswerObserve
	AnswerIgnore
)

type AnswerAuthorization struct {
	Kind   AnswerAuthorizationKind
	Answer *AuthorizedAnswer
	Alias  *types.JID
}

var packageLogger atomic.Pointer[slog.Logger]

func SetLogger(logger *slog.Logger) {
	packageLogger.Store(logger)
}

func vlog() *slog.Logger {
	if logger := packageLogger.Load(); logger != nil {
		return logger
	}
	return discardLogger
}

var discardLogger = slog.New(slog.DiscardHandler)

func attrString(node *waBinary.Node, key string) (string, bool) {
	if node == nil || node.Attrs == nil {
		return "", false
	}
	value, ok := node.Attrs[key]
	if !ok {
		return "", false
	}
	switch v := value.(type) {
	case string:
		return v, true
	case types.JID:
		return v.String(), true
	case fmt.Stringer:
		return v.String(), true
	case int:
		return strconv.Itoa(v), true
	case int64:
		return strconv.FormatInt(v, 10), true
	case uint64:
		return strconv.FormatUint(v, 10), true
	case uint32:
		return strconv.FormatUint(uint64(v), 10), true
	case bool:
		return strconv.FormatBool(v), true
	default:
		return fmt.Sprint(v), true
	}
}

func parseRustU32(s string) (uint32, bool) {
	s = strings.TrimPrefix(s, "+")
	if s == "" {
		return 0, false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(v), true
}

func nodeChildren(node *waBinary.Node) []waBinary.Node {
	if node == nil {
		return nil
	}
	children, _ := node.Content.([]waBinary.Node)
	return children
}

func contentBytes(node *waBinary.Node) ([]byte, bool) {
	if node == nil {
		return nil, false
	}
	b, ok := node.Content.([]byte)
	return b, ok
}

func optionalChild(node *waBinary.Node, tag string) *waBinary.Node {
	children := nodeChildren(node)
	for i := range children {
		if children[i].Tag == tag {
			return &children[i]
		}
	}
	return nil
}

func actionChild(node *waBinary.Node) *waBinary.Node {
	children := nodeChildren(node)
	for i := range children {
		if _, err := signaling.ParseCallActionTag(children[i].Tag); err == nil {
			return &children[i]
		}
	}
	return nil
}

func actionCapability(node *waBinary.Node) *waBinary.Node {
	action := actionChild(node)
	if action == nil {
		return nil
	}
	return optionalChild(action, "capability")
}

func announcedMLowBit(capability *waBinary.Node) signaling.CapabilityBit {
	if capability == nil {
		return signaling.CapabilityUnknown
	}
	var version *uint32
	if raw, ok := attrString(capability, "ver"); ok {
		if v, ok := parseRustU32(raw); ok {
			version = &v
		}
	}
	bytes, _ := contentBytes(capability)
	return signaling.ReadCapabilityBit(version, bytes, signaling.CapabilityIndexMLowV1)
}

func callID(call *signaling.IncomingCall) string {
	return call.Action.Identity().CallID
}

func callCreator(call *signaling.IncomingCall) types.JID {
	return call.Action.Identity().CallCreator
}

func AuthorizeAnswer(ctx context.Context, host DirectCallHost, call *signaling.IncomingCall, node *waBinary.Node) AnswerAuthorization {
	var directAcceptAlias *types.JID
	_, accepting := call.Action.(signaling.AcceptAction)
	_, rejecting := call.Action.(signaling.RejectAction)
	_, terminating := call.Action.(signaling.TerminateAction)
	_, preaccepting := call.Action.(signaling.PreAcceptAction)
	var answer *AuthorizedAnswer
	if accepting || rejecting || terminating || preaccepting {
		registry := HostRegistry(host)
		id := callID(call)
		generation, known := registry.GenerationOf(id)
		switch {
		case known && registry.IsGroupCallIfCurrent(id, generation):
		case known:
			session, ok := registry.SnapshotIfCurrent(id, generation)
			if !ok {
				return AnswerAuthorization{Kind: AnswerIgnore}
			}
			if accepting && (session.Direction != signaling.CallDirectionOutgoing || session.AnsweringDevice != nil) {
				return AnswerAuthorization{Kind: AnswerIgnore}
			}
			if call.Participant != nil && !IsCallServiceSender(call.From, id) {
				return AnswerAuthorization{Kind: AnswerIgnore}
			}
			creator, ok := CanonicalCallIdentity(ctx, host, callCreator(call), session.CallCreator)
			if !ok {
				return AnswerAuthorization{Kind: AnswerIgnore}
			}
			observed := RoutedCallSender(call)
			serviceTermination := terminating && call.Participant == nil && IsCallServiceSender(call.From, id)
			var sender types.JID
			haveSender := false
			if serviceTermination {
				sender, haveSender = observed, true
			} else if peer, ok := CanonicalCallIdentity(ctx, host, observed, session.PeerJID); ok {
				sender, haveSender = peer, true
			} else if rejecting || terminating {
				if own, ok := host.OwnLID(); ok {
					sender, haveSender = CanonicalCallIdentity(ctx, host, observed, own)
				}
			}
			if !haveSender {
				if preaccepting && call.Participant == nil &&
					((observed.Server == types.DefaultUserServer && session.PeerJID.Server == types.HiddenUserServer) ||
						(observed.Server == types.HiddenUserServer && session.PeerJID.Server == types.DefaultUserServer)) {
					bit := announcedMLowBit(actionCapability(node))
					HostRegistry(host).NotePeerCapability(id, generation, observed, bit)
				}
				return AnswerAuthorization{Kind: AnswerIgnore}
			}
			if accepting {
				if alias, ok := host.NamespaceAlias(ctx, sender); ok {
					directAcceptAlias = &alias
				}
			}
			if !registry.IsCurrent(id, generation) {
				return AnswerAuthorization{Kind: AnswerIgnore}
			}
			if call.Participant != nil {
				participant := sender
				call.Participant = &participant
			} else {
				call.From = sender
			}
			answer = &AuthorizedAnswer{Generation: generation, Creator: creator, Sender: sender}
		case accepting:
			return AnswerAuthorization{Kind: AnswerObserve}
		}
	}
	return AnswerAuthorization{Kind: AnswerContinue, Answer: answer, Alias: directAcceptAlias}
}

func operationCurrent(host DirectCallHost, id string, epoch uint64, generation uint64, hasGeneration bool) bool {
	if host.CallState().EnsureEpoch(epoch) != nil {
		return false
	}
	current, ok := HostRegistry(host).GenerationOf(id)
	return ok == hasGeneration && current == generation
}

func actionAudio(action signaling.CallAction) ([]signaling.CallAudioCodec, bool) {
	switch a := action.(type) {
	case signaling.PreAcceptAction:
		return a.Audio, true
	case signaling.AcceptAction:
		return a.Audio, true
	default:
		return nil, false
	}
}

func ApplyAnswer(ctx context.Context, host DirectCallHost, call *signaling.IncomingCall, nr *waBinary.Node, directAccept *AuthorizedAnswer, directAcceptAlias *types.JID) bool {
	registry := HostRegistry(host)
	id := callID(call)
	epoch := host.CallState().Epoch()
	initialGeneration, hasInitial := registry.GenerationOf(id)
	current := func() bool {
		return operationCurrent(host, id, epoch, initialGeneration, hasInitial)
	}
	if directAccept != nil && (!hasInitial || initialGeneration != directAccept.Generation) {
		return false
	}
	if audio, ok := actionAudio(call.Action); ok && len(audio) > 0 {
		if session, ok := registry.Snapshot(id); ok && session.AudioFormat != nil {
			expected := *session.AudioFormat
			matched := false
			for _, codec := range audio {
				if strings.EqualFold(codec.Enc, "opus") && codec.Rate == expected.SignalingRate {
					matched = true
					break
				}
			}
			if !matched {
				receivedRates := make([]uint32, 0, len(audio))
				for _, codec := range audio {
					receivedRates = append(receivedRates, codec.Rate)
				}
				vlog().Warn("call: peer selected unexpected audio rates", "received", receivedRates, "expected", expected.SignalingRate)
				dismissOutgoingSiblings(ctx, host, call, epoch, initialGeneration, hasInitial)
				if !current() {
					return false
				}
				registry.SendCallEvent(id, engine.AudioFormatMismatchEvent{ExpectedRate: expected.SignalingRate, ReceivedRates: receivedRates})
				generation, known := registry.GenerationOf(id)
				isGroup := known && registry.IsGroupCallIfCurrent(id, generation)
				if isGroup {
					dismissIncompatibleGroupInvitee(ctx, host, call, epoch, initialGeneration, hasInitial)
				} else if known {
					unlock, err := LockAnswerTransition(ctx, host, id)
					if err != nil {
						return false
					}
					defer unlock()
					if !current() || !registry.IsCurrent(id, generation) {
						return false
					}
					delivery := TerminateForGeneration(ctx, host, id, []types.JID{RoutedCallSender(call)}, callCreator(call), generation)
					if delivery.Failure != nil {
						vlog().Warn("call: failed to terminate incompatible audio profile", "error", delivery.Failure)
					}
				}
				return false
			}
		}
	}
	peerMLowBit := signaling.CapabilityUnknown
	var acceptingDeviceCapability *signaling.GroupCallDevice
	var callerTransport *[2]types.JID
	_, isPreAccept := call.Action.(signaling.PreAcceptAction)
	_, isAccept := call.Action.(signaling.AcceptAction)
	answerGeneration := func() (uint64, bool) {
		if directAccept != nil {
			return directAccept.Generation, true
		}
		return registry.GenerationOf(id)
	}
	if isPreAccept || isAccept {
		if generation, ok := answerGeneration(); ok {
			capability := actionCapability(nr)
			peerMLowBit = announcedMLowBit(capability)
			capabilitySender := RoutedCallSender(call)
			if isPreAccept && !registry.IsGroupCallIfCurrent(id, generation) {
				if session, ok := registry.SnapshotIfCurrent(id, generation); ok {
					if canonical, ok := CanonicalCallIdentity(ctx, host, capabilitySender, session.PeerJID); ok {
						capabilitySender = canonical
					}
				}
			}
			if !current() {
				return false
			}
			registry.NotePeerCapability(id, generation, capabilitySender, peerMLowBit)
			var device *signaling.GroupCallDevice
			if capability != nil {
				if bytes, ok := contentBytes(capability); ok && len(bytes) > 0 {
					var version uint32
					versionOK := true
					if raw, has := attrString(capability, "ver"); !has {
						version = 1
					} else {
						version, versionOK = parseRustU32(raw)
					}
					if versionOK {
						d := signaling.NewGroupCallDevice(capabilitySender).WithCapability(version, append([]byte(nil), bytes...))
						device = &d
					} else {
						vlog().Warn("call: ignored invalid peer capability version", "call_id", id)
					}
				}
			}
			if isAccept {
				acceptingDeviceCapability = device
			} else if device != nil {
				registry.SetGroupInvitePeerDevice(id, generation, *device)
			}
		}
	}
	if isAccept {
		sender := RoutedCallSender(call)
		if directAccept == nil {
			registry.SetAnsweringDevice(id, sender)
		}
		resolvedBit := registry.ResolvePeerCapability(id, sender, peerMLowBit)
		if resolvedBit == signaling.CapabilityUnknown && directAcceptAlias != nil {
			resolvedBit = registry.ResolvePeerCapability(id, *directAcceptAlias, signaling.CapabilityUnknown)
		}
		answer := engine.PeerAnswer{AnsweringLID: sender.String()}
		if codec, ok := registry.PeerSelectedAudioCodec(id, resolvedBit); ok {
			answer.AudioCodec = &codec
		}
		if directAccept != nil {
			if !registry.AcceptDirectIfCurrent(ctx, id, directAccept.Generation, directAccept.Creator, directAccept.Sender, answer) {
				return false
			}
			if !current() {
				return false
			}
			callerTransport = &[2]types.JID{sender, directAccept.Creator}
		} else {
			registry.SendRekey(id, answer)
		}
		if generation, ok := answerGeneration(); ok {
			if acceptingDeviceCapability != nil {
				registry.SelectGroupInvitePeerDevice(id, generation, acceptingDeviceCapability)
			} else {
				registry.SelectGroupInvitePeerWithoutCapability(id, generation, sender)
			}
		}
		if call.VideoOrientation != nil {
			if generation, ok := answerGeneration(); ok {
				registry.SetPeerVideoOrientation(id, generation, sender, *call.VideoOrientation)
			}
		}
		if generation, ok := answerGeneration(); ok {
			announceOrientationOnAccept(ctx, host, id, generation, sender, epoch)
			if !current() {
				return false
			}
		}
	}
	dismissOutgoingSiblings(ctx, host, call, epoch, initialGeneration, hasInitial)
	if !current() {
		return false
	}
	if callerTransport != nil {
		round := "1"
		messageType := "1"
		transport := signaling.BuildTransport(&signaling.TransportParams{
			CallID:               id,
			To:                   callerTransport[0],
			CallCreator:          callerTransport[1],
			P2PCandRound:         &round,
			TransportMessageType: &messageType,
		})
		SendCallerCallSignalHost(ctx, host, transport, "transport", id)
	}
	return current()
}

func IsCallServiceSender(sender types.JID, callID string) bool {
	return sender.Server == signaling.CallServer &&
		sender.Device == 0 &&
		sender.RawAgent == 0 &&
		sender.Integrator == 0 &&
		sender.User == callID
}

func RoutedCallSender(call *signaling.IncomingCall) types.JID {
	if call.Participant != nil {
		return *call.Participant
	}
	return call.From
}

func CanonicalCallIdentity(ctx context.Context, host DirectCallHost, observed, expected types.JID) (types.JID, bool) {
	canonical := observed
	if observed.Server != expected.Server {
		alias, ok := host.NamespaceAlias(ctx, observed)
		if !ok {
			return types.JID{}, false
		}
		canonical = alias
	}
	if canonical.ToNonAD() != expected.ToNonAD() {
		return types.JID{}, false
	}
	return canonical, true
}

func RejectIsDeviceBusy(action signaling.CallAction) bool {
	reject, ok := action.(signaling.RejectAction)
	if !ok || reject.Reason == nil {
		return false
	}
	return *reject.Reason == signaling.RejectReasonBusy || *reject.Reason == signaling.RejectReasonEnc
}

func dismissOutgoingSiblings(ctx context.Context, host DirectCallHost, call *signaling.IncomingCall, epoch uint64, generation uint64, hasGeneration bool) {
	id := callID(call)
	if !operationCurrent(host, id, epoch, generation, hasGeneration) {
		return
	}
	var reason string
	switch call.Action.(type) {
	case signaling.AcceptAction:
		reason = signaling.TerminateReasonAcceptedElsewhere
	case signaling.RejectAction:
		if RejectIsDeviceBusy(call.Action) {
			return
		}
		reason = signaling.TerminateReasonRejectedElsewhere
	default:
		return
	}
	creator, devices, ok := HostRegistry(host).TakeDismissTargets(id)
	if !ok {
		vlog().Debug("call: no sibling-dismiss targets tracked", "reason", reason, "call_id", id)
		return
	}
	answerer := RoutedCallSender(call)
	others := make([]types.JID, 0, len(devices))
	for _, device := range devices {
		if !sameDeviceIdentity(device, answerer) {
			others = append(others, device)
		}
	}
	vlog().Debug("call: dismissing sibling devices", "reason", reason, "call_id", id, "count", len(others))
	for _, device := range others {
		if !operationCurrent(host, id, epoch, generation, hasGeneration) {
			return
		}
		requestID := host.GenerateRequestID()
		dismissReason := reason
		node := signaling.BuildTerminate(&signaling.TerminateParams{
			CallID:      id,
			To:          device,
			ID:          &requestID,
			CallCreator: creator,
			Reason:      &dismissReason,
		})
		if err := host.SendNode(ctx, node); err != nil {
			vlog().Warn("call: failed to dismiss sibling device", "device", device.String(), "error", err)
		} else {
			vlog().Debug("call: dismissed sibling device", "device", device.String(), "reason", reason, "call_id", id)
		}
	}
}

func dismissIncompatibleGroupInvitee(ctx context.Context, host DirectCallHost, call *signaling.IncomingCall, epoch uint64, generation uint64, hasGeneration bool) {
	id := callID(call)
	if !operationCurrent(host, id, epoch, generation, hasGeneration) {
		return
	}
	target := RoutedCallSender(call)
	if target.Server == signaling.CallServer {
		vlog().Warn("call: ignored codec mismatch without a routed group invitee", "call_id", id)
		return
	}
	requestID := host.GenerateRequestID()
	node := signaling.BuildTerminate(&signaling.TerminateParams{
		CallID:      id,
		To:          target,
		ID:          &requestID,
		CallCreator: callCreator(call),
	})
	if err := host.SendNode(ctx, node); err != nil {
		vlog().Warn("call: failed to dismiss codec-incompatible group invitee", "target", target.String(), "error", err)
	}
}

func announceOrientationOnAccept(ctx context.Context, host DirectCallHost, id string, generation uint64, to types.JID, epoch uint64) {
	if !operationCurrent(host, id, epoch, generation, true) {
		return
	}
	registry := HostRegistry(host)
	orientation, _ := registry.LocalVideoOrientation(id, generation)
	if orientation == 0 {
		return
	}
	self, _, ok := registry.VideoStates(id, generation)
	if !ok || self != signaling.VideoEnabled {
		return
	}
	session, ok := registry.SnapshotIfCurrent(id, generation)
	if !ok {
		return
	}
	dec := "H264"
	stanza := signaling.BuildVideoState(&signaling.VideoStateParams{
		CallID:            id,
		To:                to,
		ID:                host.GenerateRequestID(),
		CallCreator:       session.CallCreator,
		State:             signaling.VideoEnabled,
		Dec:               &dec,
		DeviceOrientation: &orientation,
	})
	if err := host.SendNode(ctx, stanza); err != nil {
		vlog().Warn("call: failed to announce video orientation after accept", "error", err)
	}
}

func SendOfferReceipt(ctx context.Context, host DirectCallHost, call *signaling.IncomingCall) error {
	var ownFrom *types.JID
	if call.From.Server == types.HiddenUserServer {
		if own, ok := host.OwnLID(); ok {
			ownFrom = &own
		}
	} else if own, ok := host.OwnPN(); ok {
		ownFrom = &own
	}
	if receipt := signaling.BuildOfferAckReceipt(call, ownFrom); receipt != nil {
		return host.SendNode(ctx, *receipt)
	}
	return nil
}

func isLIDFamily(server string) bool {
	return server == types.HiddenUserServer || server == types.HostedLIDServer
}

func isPNFamily(server string) bool {
	return server == types.DefaultUserServer || server == types.HostedServer
}

func LearnOfferIdentity(ctx context.Context, host DirectCallHost, call *signaling.IncomingCall) error {
	offer, ok := call.Action.(signaling.OfferAction)
	if !ok || offer.CallerPN == nil {
		return nil
	}
	pn := *offer.CallerPN
	peer := call.From
	if !isLIDFamily(peer.Server) || !isPNFamily(pn.Server) || peer.User == "" || pn.User == "" {
		return nil
	}
	hasUsername := call.CallerUsername != nil && *call.CallerUsername != ""
	return host.LearnIdentity(ctx, peer, pn, call.Offline, hasUsername)
}

type PendingDirectOffer struct {
	registry *engine.CallRegistry
	id       string
	token    uint64
	retained bool
	once     sync.Once
}

func NewPendingDirectOffer(registry *engine.CallRegistry, id string, token uint64) *PendingDirectOffer {
	return &PendingDirectOffer{registry: registry, id: id, token: token}
}

func (p *PendingDirectOffer) IsCurrent() bool {
	return p.registry.IsCurrentRingingOffer(p.id, p.token)
}

func (p *PendingDirectOffer) Retain() {
	p.retained = true
}

func (p *PendingDirectOffer) Close() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		if !p.retained {
			p.registry.TakeCurrentRingingOffer(p.id, p.token)
		}
	})
}

func IngestDirectCall(ctx context.Context, host DirectCallHost, node *waBinary.Node) (*signaling.IncomingCall, error) {
	if !host.IsConnected() {
		return nil, ConnectError("host is disconnected")
	}
	epoch := host.CallState().Epoch()
	call, err := signaling.ParseCallStanza(node)
	if err != nil {
		return nil, SetupError(err.Error())
	}
	if call == nil {
		return nil, nil
	}
	registry := HostRegistry(host)
	id := callID(call)
	supported := false
	switch action := call.Action.(type) {
	case signaling.OfferAction:
		supported = !action.IsVideo && action.GroupJID == nil
	case signaling.PreAcceptAction, signaling.AcceptAction, signaling.RejectAction,
		signaling.TerminateAction, signaling.TransportAction, signaling.RelayLatencyAction:
		supported = true
	}
	if call.Group != nil || registry.IsGroupCall(id) || !supported {
		return nil, MediaError("external call control currently supports 1:1 audio only")
	}
	terminalGeneration, hasTerminal := registry.GenerationOf(id)
	authorization := AuthorizeAnswer(ctx, host, call, node)
	switch authorization.Kind {
	case AnswerObserve:
		return call, nil
	case AnswerIgnore:
		return nil, nil
	}
	if host.CallState().EnsureEpoch(epoch) != nil {
		return nil, nil
	}
	var offer *PendingDirectOffer
	if _, isOffer := call.Action.(signaling.OfferAction); isOffer {
		if call.Offline {
			return nil, nil
		}
		token, ok := registry.AdmitIncomingOffer(id)
		if !ok {
			return nil, nil
		}
		call.SetRingingGeneration(token)
		offer = NewPendingDirectOffer(registry, id, token)
		defer offer.Close()
		if err := SendOfferReceipt(ctx, host, call); err != nil {
			vlog().Warn("call: failed to send offer ack receipt", "error", err)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if err := LearnOfferIdentity(ctx, host, call); err != nil {
		return nil, err
	}
	if !host.IsConnected() || host.CallState().EnsureEpoch(epoch) != nil {
		return nil, nil
	}
	if !ApplyAnswer(ctx, host, call, node, authorization.Answer, authorization.Alias) || host.CallState().EnsureEpoch(epoch) != nil {
		return nil, nil
	}
	_, isTerminate := call.Action.(signaling.TerminateAction)
	_, isReject := call.Action.(signaling.RejectAction)
	if isTerminate {
		registry.TakeRinging(id)
	}
	if (isTerminate || (isReject && !RejectIsDeviceBusy(call.Action))) && hasTerminal {
		TerminateLocalIfCurrent(host, id, terminalGeneration)
	}
	if offer != nil && !offer.IsCurrent() {
		return nil, nil
	}
	if offer != nil {
		offer.Retain()
	}
	return call, nil
}
