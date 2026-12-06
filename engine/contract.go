package engine

import (
	"bytes"
	"context"
	"crypto/subtle"
	"fmt"
	"strings"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stats"
)

type MediaGroupEpoch struct {
	raw []byte
}

func NewMediaGroupEpoch(rawEpoch []byte) MediaGroupEpoch {
	return MediaGroupEpoch{raw: bytes.Clone(rawEpoch)}
}

func (e MediaGroupEpoch) Bytes() []byte {
	return e.raw
}

func (e *MediaGroupEpoch) intoBytes() []byte {
	out := e.raw
	e.raw = nil
	return out
}

func (e MediaGroupEpoch) Equal(other MediaGroupEpoch) bool {
	return len(e.raw) == len(other.raw) && subtle.ConstantTimeCompare(e.raw, other.raw) == 1
}

func (e *MediaGroupEpoch) Scrub() {
	clear(e.raw)
	e.raw = nil
}

func (MediaGroupEpoch) String() string {
	return "MediaGroupEpoch([redacted])"
}

func (e MediaGroupEpoch) GoString() string {
	return e.String()
}

type MediaSessionKey struct {
	CallID     string
	Generation uint64
}

func (k MediaSessionKey) String() string {
	return fmt.Sprintf("MediaSessionKey { call_id: %q, generation: %d }", k.CallID, k.Generation)
}

type MediaAudioSpec struct {
	Format media.AudioFormat
	IO     media.AudioIO
}

type MediaKeyframeUrgency uint8

const (
	MediaKeyframeCoalesced MediaKeyframeUrgency = iota
	MediaKeyframeImmediate
)

func (u MediaKeyframeUrgency) String() string {
	if u == MediaKeyframeImmediate {
		return "Immediate"
	}
	return "Coalesced"
}

type MediaVideoUpgradeToken struct {
	Generation uint64
	Epoch      uint64
}

func MediaVideoUpgradeTokenFromParts(generation, epoch uint64) MediaVideoUpgradeToken {
	return MediaVideoUpgradeToken{Generation: generation, Epoch: epoch}
}

type MediaGroupTransition struct {
	Update        *signaling.GroupCallUpdate
	TransactionID uint32
	RawEpoch      MediaGroupEpoch
}

type MediaCodecDecisionSource uint8

const (
	MediaCodecDecisionNegotiated MediaCodecDecisionSource = iota
	MediaCodecDecisionContent
)

func (s MediaCodecDecisionSource) String() string {
	if s == MediaCodecDecisionContent {
		return "Content"
	}
	return "Negotiated"
}

type MediaEncodedFrame struct {
	Format         media.AudioFormat
	Codec          media.AudioCodec
	Data           []byte
	PayloadType    uint8
	SequenceNumber uint16
	Timestamp      uint32
	Marker         bool
	Sender         *types.JID
	Device         *types.JID
	PID            *uint32
}

type MediaSessionSpec struct {
	Key          MediaSessionKey
	Direction    signaling.CallDirection
	SelfLID      string
	PeerLID      string
	CallKey      []byte
	SSRC         uint32
	Audio        MediaAudioSpec
	RelayToken   []byte
	AuthToken    []byte
	RelayIP      string
	RelayPort    uint16
	IntegrityKey []byte
	WarpMITagLen int
	EnableMedia  bool
	EnableVideo  bool
	EnableSFrame bool
	Group        *MediaGroupSpec
}

func (s MediaSessionSpec) String() string {
	group := "None"
	if s.Group != nil {
		group = "Some(" + s.Group.String() + ")"
	}
	return fmt.Sprintf("MediaSessionSpec { key: %s, direction: %s, self_lid: %q, peer_lid: %q, call_key: \"[redacted]\", ssrc: %d, audio: MediaAudioSpec { format: %+v, io: %d }, relay_token: \"[redacted]\", auth_token: \"[redacted]\", relay_ip: %q, relay_port: %d, integrity_key: \"[redacted]\", warp_mi_tag_len: %d, enable_media: %t, enable_video: %t, enable_sframe: %t, group: %s }",
		s.Key, s.Direction, s.SelfLID, s.PeerLID, s.SSRC, s.Audio.Format, s.Audio.IO, s.RelayIP, s.RelayPort, s.WarpMITagLen, s.EnableMedia, s.EnableVideo, s.EnableSFrame, group)
}

func (s MediaSessionSpec) GoString() string {
	return s.String()
}

type MediaDirectPeer struct {
	UserJID   types.JID
	DeviceJID types.JID
	CallKey   []byte
}

func (p MediaDirectPeer) String() string {
	return fmt.Sprintf("MediaDirectPeer { user_jid: %s, device_jid: %s, call_key: \"[redacted]\" }", p.UserJID, p.DeviceJID)
}

func (p MediaDirectPeer) GoString() string {
	return p.String()
}

type MediaGroupSpec struct {
	CallCreator   types.JID
	SelfJID       types.JID
	InitialUpdate signaling.GroupCallUpdate
	DirectPeer    *MediaDirectPeer
}

func (g MediaGroupSpec) String() string {
	peer := "None"
	if g.DirectPeer != nil {
		peer = "Some(" + g.DirectPeer.String() + ")"
	}
	return fmt.Sprintf("MediaGroupSpec { call_creator: %s, self_jid: %s, initial_update: %s, direct_peer: %s }",
		g.CallCreator, g.SelfJID, formatGroupCallUpdate(&g.InitialUpdate), peer)
}

func (g MediaGroupSpec) GoString() string {
	return g.String()
}

func formatGroupCallUpdate(u *signaling.GroupCallUpdate) string {
	var b strings.Builder
	fmt.Fprintf(&b, "GroupCallUpdate { call_id: %q, call_creator: %s, transaction_id: %d, media: %q, connected_limit: %d, joinable: %t, av_upgradable: %t, rekey_requested: %t, participants: [",
		u.CallID, u.CallCreator, u.TransactionID, u.Media, u.ConnectedLimit, u.Joinable, u.AVUpgradable, u.RekeyRequested)
	for i := range u.Participants {
		if i > 0 {
			b.WriteString(", ")
		}
		p := &u.Participants[i]
		fmt.Fprintf(&b, "GroupCallParticipant { jid: %s, connected: %t, devices: [", p.JID, p.IsConnected())
		for j := range p.Devices {
			if j > 0 {
				b.WriteString(", ")
			}
			d := &p.Devices[j]
			pid := "None"
			if d.PID != nil {
				pid = fmt.Sprintf("Some(%d)", *d.PID)
			}
			fmt.Fprintf(&b, "GroupCallDevice { jid: %s, pid: %s }", d.JID, pid)
		}
		b.WriteString("] }")
	}
	b.WriteString("], relay: ")
	if u.Relay != nil {
		b.WriteString("Some(" + u.Relay.String() + ")")
	} else {
		b.WriteString("None")
	}
	b.WriteString(" }")
	return b.String()
}

type MediaCommand interface {
	isMediaCommand()
}

type EnableVideoCommand struct{ AwaitingAccept bool }
type DisableVideoCommand struct{ KeepLegacy bool }
type DisableVideoOutboundCommand struct{}
type RequireVideoKeyframeCommand struct{}
type RequestPeerKeyframeCommand struct{ Urgency MediaKeyframeUrgency }
type SetVideoOrientationCommand struct {
	Participant *types.JID
	Orientation uint8
}
type SetVideoInputGenerationCommand struct{ Generation uint64 }
type SetVideoTimestampStrideCommand struct{ Stride uint32 }
type SetVideoFECCommand struct{ Config media.VideoFECConfig }
type RekeyRecvCommand struct {
	AnsweringLID string
	AudioCodec   *media.AudioCodec
}
type ApplyGroupUpdateCommand struct{ Update *signaling.GroupCallUpdate }
type ApplyGroupTransitionCommand struct{ Transition MediaGroupTransition }
type ApplyGroupEpochCommand struct {
	TransactionID uint32
	RawEpoch      MediaGroupEpoch
}
type SendGroupReactionCommand struct{ Emoji string }

func (EnableVideoCommand) isMediaCommand()             {}
func (DisableVideoCommand) isMediaCommand()            {}
func (DisableVideoOutboundCommand) isMediaCommand()    {}
func (RequireVideoKeyframeCommand) isMediaCommand()    {}
func (RequestPeerKeyframeCommand) isMediaCommand()     {}
func (SetVideoOrientationCommand) isMediaCommand()     {}
func (SetVideoInputGenerationCommand) isMediaCommand() {}
func (SetVideoTimestampStrideCommand) isMediaCommand() {}
func (SetVideoFECCommand) isMediaCommand()             {}
func (RekeyRecvCommand) isMediaCommand()               {}
func (ApplyGroupUpdateCommand) isMediaCommand()        {}
func (ApplyGroupTransitionCommand) isMediaCommand()    {}
func (ApplyGroupEpochCommand) isMediaCommand()         {}
func (SendGroupReactionCommand) isMediaCommand()       {}

type MediaEvent = CallEvent

type MediaGroupControlKind uint8

const (
	MediaGroupControlUpdate MediaGroupControlKind = iota
	MediaGroupControlEpoch
	MediaGroupControlReaction
)

func (k MediaGroupControlKind) String() string {
	switch k {
	case MediaGroupControlEpoch:
		return "Epoch"
	case MediaGroupControlReaction:
		return "Reaction"
	default:
		return "Update"
	}
}

type MediaCloseKind uint8

const (
	MediaCloseLocal MediaCloseKind = iota
	MediaCloseRelayDisconnected
	MediaCloseSendFailed
	MediaCloseSetupFailed
)

type MediaCloseReason struct {
	Kind    MediaCloseKind
	Message string
}

func LocalClose() MediaCloseReason {
	return MediaCloseReason{Kind: MediaCloseLocal}
}

func RelayDisconnectedClose() MediaCloseReason {
	return MediaCloseReason{Kind: MediaCloseRelayDisconnected}
}

func SendFailedClose(message string) MediaCloseReason {
	return MediaCloseReason{Kind: MediaCloseSendFailed, Message: message}
}

func SetupFailedClose(message string) MediaCloseReason {
	return MediaCloseReason{Kind: MediaCloseSetupFailed, Message: message}
}

func (r MediaCloseReason) String() string {
	switch r.Kind {
	case MediaCloseRelayDisconnected:
		return "RelayDisconnected"
	case MediaCloseSendFailed:
		return fmt.Sprintf("SendFailed(%q)", r.Message)
	case MediaCloseSetupFailed:
		return fmt.Sprintf("SetupFailed(%q)", r.Message)
	default:
		return "Local"
	}
}

type MediaSetupErrorKind uint8

const (
	MediaSetupBadCallKey MediaSetupErrorKind = iota
	MediaSetupBadEndpoint
	MediaSetupBadAudioFormat
	MediaSetupUnsupportedPCMAudio
	MediaSetupMLOWUnavailable
	MediaSetupRelay
	MediaSetupConnect
	MediaSetupBackend
	MediaSetupNoBackend
)

type MediaSetupError struct {
	Kind   MediaSetupErrorKind
	Detail string
}

func NewMediaSetupError(kind MediaSetupErrorKind, detail string) *MediaSetupError {
	return &MediaSetupError{Kind: kind, Detail: detail}
}

func (e *MediaSetupError) Error() string {
	switch e.Kind {
	case MediaSetupBadCallKey:
		return "callKey too short for E2E keys (need 32 bytes)"
	case MediaSetupBadEndpoint:
		return "relay endpoint is not a valid IPv4 address"
	case MediaSetupBadAudioFormat:
		return "audio format contains a zero timing or channel value"
	case MediaSetupUnsupportedPCMAudio:
		return "PCM audio is supported only for mono 16 kHz / 60 ms MLOW or standard Opus"
	case MediaSetupMLOWUnavailable:
		return "PCM MLOW audio requires the built-in codec"
	case MediaSetupRelay:
		return "relay setup failed: " + e.Detail
	case MediaSetupConnect:
		return "relay transport connect failed: " + e.Detail
	case MediaSetupBackend:
		return "media session setup failed: " + e.Detail
	case MediaSetupNoBackend:
		return "no VoIP media backend is installed for this client"
	default:
		return "media setup error"
	}
}

func (e *MediaSetupError) Is(target error) bool {
	t, ok := target.(*MediaSetupError)
	return ok && t.Kind == e.Kind && (t.Detail == "" || t.Detail == e.Detail)
}

type MediaStats = stats.MediaStats

type VoipMediaBackend interface {
	Reserve(key MediaSessionKey, direction signaling.CallDirection) VoipMediaSession
	Open(ctx context.Context, spec MediaSessionSpec, octx MediaOpenContext) error
}

type VoipMediaSession interface {
	Submit(command MediaCommand) bool
	SubmitLossless(command MediaCommand) bool
	DeliverGroupUpdate(update *signaling.GroupCallUpdate) bool
	DeliverGroupEpoch(transactionID uint32, rawEpoch MediaGroupEpoch, committed *signaling.GroupCallUpdate) bool
	GroupUpdateFits(update *signaling.GroupCallUpdate, isCallLink bool) bool
	PendingGroupEpoch() (uint32, bool)
	RetainedBytes() int
	Publish(event MediaEvent) bool
	Stats() MediaStats
	Subscribe() *Mailbox[MediaEvent]
	Close(reason MediaCloseReason)
}

type SessionDefaults struct{}

func (SessionDefaults) PendingGroupEpoch() (uint32, bool) {
	return 0, false
}

func (SessionDefaults) RetainedBytes() int {
	return 0
}

func (SessionDefaults) Publish(MediaEvent) bool {
	return false
}

func DefaultDeliverGroupUpdate(s VoipMediaSession, update *signaling.GroupCallUpdate) bool {
	return s.SubmitLossless(ApplyGroupUpdateCommand{Update: update})
}

func DefaultDeliverGroupEpoch(s VoipMediaSession, transactionID uint32, rawEpoch MediaGroupEpoch, committed *signaling.GroupCallUpdate) bool {
	if committed != nil {
		return s.SubmitLossless(ApplyGroupTransitionCommand{Transition: MediaGroupTransition{
			Update:        committed,
			TransactionID: transactionID,
			RawEpoch:      rawEpoch,
		}})
	}
	return s.SubmitLossless(ApplyGroupEpochCommand{TransactionID: transactionID, RawEpoch: rawEpoch})
}
