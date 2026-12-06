package signaling

import (
	"errors"
	"math"
	"time"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/relay"
)

const (
	timestampMinMillis int64 = -8_334_601_228_800_000
	timestampMaxMillis int64 = 8_210_266_876_799_999
)

func timestampFromSecs(secs int64) (time.Time, bool) {
	if secs > math.MaxInt64/1000 || secs < math.MinInt64/1000 {
		return time.Time{}, false
	}
	ms := secs * 1000
	if ms < timestampMinMillis || ms > timestampMaxMillis {
		return time.Time{}, false
	}
	return time.UnixMilli(ms).UTC(), true
}

type MediaOffer struct {
	Encs                   []OfferRecipientEnc
	Relay                  *relay.Data
	PeerABTestBucket       *string
	PeerABTestBucketIDList *string
	PeerDevice             *GroupCallDevice
}

func (m *MediaOffer) EncFor(ownJID *types.JID) *OfferEnc {
	if ownJID != nil {
		for i := range m.Encs {
			if m.Encs[i].To != nil && jidEqual(*m.Encs[i].To, *ownJID) {
				return &m.Encs[i].Enc
			}
		}
	}
	if len(m.Encs) == 1 && m.Encs[0].To == nil {
		return &m.Encs[0].Enc
	}
	return nil
}

type OfferRecipientEnc struct {
	To  *types.JID
	Enc OfferEnc
}

type OfferEnc struct {
	EncType    string
	Version    uint8
	Ciphertext []byte
}

type CallAudioCodec struct {
	Enc  string `json:"enc"`
	Rate uint32 `json:"rate"`
}

type VideoState int32

const (
	VideoDisabled               VideoState = 0
	VideoEnabled                VideoState = 1
	VideoPaused                 VideoState = 2
	VideoUpgradeRequest         VideoState = 3
	VideoUpgradeAccept          VideoState = 4
	VideoUpgradeReject          VideoState = 5
	VideoStopped                VideoState = 6
	VideoUpgradeRejectByTimeout VideoState = 7
	VideoUpgradeCancel          VideoState = 8
	VideoUpgradeCancelByTimeout VideoState = 9
	VideoUnknownPeer            VideoState = 10
	VideoUpgradeRequestV2       VideoState = 11
	VideoError                  VideoState = 20
)

func VideoStateFromCode(code int32) VideoState {
	return VideoState(code)
}

func (v VideoState) Code() int32 {
	return int32(v)
}

func (v VideoState) IsKnown() bool {
	return (v >= VideoDisabled && v <= VideoUpgradeRequestV2) || v == VideoError
}

func (v VideoState) IsInactiveForCallMode() bool {
	switch v {
	case VideoDisabled, VideoUpgradeReject, VideoStopped, VideoUpgradeRejectByTimeout,
		VideoUpgradeCancel, VideoUpgradeCancelByTimeout, VideoError:
		return true
	default:
		return false
	}
}

func (v VideoState) IsUpgradeRequest() bool {
	return v == VideoUpgradeRequest || v == VideoUpgradeRequestV2
}

type CallActionTag uint8

const (
	ActionOffer CallActionTag = iota
	ActionOfferNotice
	ActionPreAccept
	ActionAccept
	ActionReject
	ActionTerminate
	ActionTransport
	ActionRelayLatency
	ActionVideoState
	ActionGroupUpdate
	ActionEncRekey
	ActionWaitingRoomUpdate
	ActionRaiseHand
	ActionScreenShare
)

var ErrUnknownCallActionTag = errors.New("signaling: unknown call action tag")

var callActionTagNames = [...]string{
	ActionOffer:             "offer",
	ActionOfferNotice:       "offer_notice",
	ActionPreAccept:         "preaccept",
	ActionAccept:            "accept",
	ActionReject:            "reject",
	ActionTerminate:         "terminate",
	ActionTransport:         "transport",
	ActionRelayLatency:      "relaylatency",
	ActionVideoState:        "video",
	ActionGroupUpdate:       "group_update",
	ActionEncRekey:          "enc_rekey",
	ActionWaitingRoomUpdate: "waiting_room_update",
	ActionRaiseHand:         "user_action",
	ActionScreenShare:       "screen_share",
}

func (t CallActionTag) String() string {
	if int(t) < len(callActionTagNames) {
		return callActionTagNames[t]
	}
	return ""
}

func (t CallActionTag) MarshalText() ([]byte, error) {
	s := t.String()
	if s == "" {
		return nil, ErrUnknownCallActionTag
	}
	return []byte(s), nil
}

func ParseCallActionTag(s string) (CallActionTag, error) {
	for i, name := range callActionTagNames {
		if name == s {
			return CallActionTag(i), nil
		}
	}
	return 0, ErrUnknownCallActionTag
}

type CallRef struct {
	CallID      string
	CallCreator types.JID
}

func (r CallRef) Identity() CallRef {
	return r
}

type CallAction interface {
	Tag() CallActionTag
	WireTag() string
	Identity() CallRef
	isCallAction()
}

type OfferAction struct {
	CallRef
	CallerPN          *types.JID
	CallerCountryCode *string
	DeviceClass       *string
	Joinable          bool
	IsVideo           bool
	Audio             []CallAudioCodec
	GroupJID          *types.JID
}

type OfferNoticeAction struct {
	CallRef
	IsVideo bool
	IsGroup bool
}

type PreAcceptAction struct {
	CallRef
	Audio []CallAudioCodec
}

type AcceptAction struct {
	CallRef
	Audio []CallAudioCodec
}

type RejectAction struct {
	CallRef
	Reason *string
}

type TerminateAction struct {
	CallRef
	Reason        *string
	Duration      *uint32
	AudioDuration *uint32
}

type TransportAction struct {
	CallRef
	P2PCandRound         *string
	TransportMessageType *string
}

type RelayLatencyAction struct {
	CallRef
}

type VideoStateAction struct {
	CallRef
	State       VideoState
	Orientation *uint8
	Dec         *string
}

type GroupUpdateAction struct {
	Update *GroupCallUpdate
}

type EncRekeyAction struct {
	Rekey *GroupCallEncRekey
}

type WaitingRoomUpdateAction struct {
	Room *WaitingRoom
}

type RaiseHandAction struct {
	CallRef
	Raised bool
}

type ScreenShareAction struct {
	CallRef
	ScreenShare ScreenShare
}

func (OfferAction) Tag() CallActionTag             { return ActionOffer }
func (OfferNoticeAction) Tag() CallActionTag       { return ActionOfferNotice }
func (PreAcceptAction) Tag() CallActionTag         { return ActionPreAccept }
func (AcceptAction) Tag() CallActionTag            { return ActionAccept }
func (RejectAction) Tag() CallActionTag            { return ActionReject }
func (TerminateAction) Tag() CallActionTag         { return ActionTerminate }
func (TransportAction) Tag() CallActionTag         { return ActionTransport }
func (RelayLatencyAction) Tag() CallActionTag      { return ActionRelayLatency }
func (VideoStateAction) Tag() CallActionTag        { return ActionVideoState }
func (GroupUpdateAction) Tag() CallActionTag       { return ActionGroupUpdate }
func (EncRekeyAction) Tag() CallActionTag          { return ActionEncRekey }
func (WaitingRoomUpdateAction) Tag() CallActionTag { return ActionWaitingRoomUpdate }
func (RaiseHandAction) Tag() CallActionTag         { return ActionRaiseHand }
func (ScreenShareAction) Tag() CallActionTag       { return ActionScreenShare }

func (a OfferAction) WireTag() string             { return a.Tag().String() }
func (a OfferNoticeAction) WireTag() string       { return a.Tag().String() }
func (a PreAcceptAction) WireTag() string         { return a.Tag().String() }
func (a AcceptAction) WireTag() string            { return a.Tag().String() }
func (a RejectAction) WireTag() string            { return a.Tag().String() }
func (a TerminateAction) WireTag() string         { return a.Tag().String() }
func (a TransportAction) WireTag() string         { return a.Tag().String() }
func (a RelayLatencyAction) WireTag() string      { return a.Tag().String() }
func (a VideoStateAction) WireTag() string        { return a.Tag().String() }
func (a GroupUpdateAction) WireTag() string       { return a.Tag().String() }
func (a EncRekeyAction) WireTag() string          { return a.Tag().String() }
func (a WaitingRoomUpdateAction) WireTag() string { return a.Tag().String() }
func (a RaiseHandAction) WireTag() string         { return a.Tag().String() }
func (a ScreenShareAction) WireTag() string       { return a.Tag().String() }

func (a GroupUpdateAction) Identity() CallRef {
	if a.Update == nil {
		return CallRef{}
	}
	return CallRef{CallID: a.Update.CallID, CallCreator: a.Update.CallCreator}
}

func (a EncRekeyAction) Identity() CallRef {
	if a.Rekey == nil {
		return CallRef{}
	}
	return CallRef{CallID: a.Rekey.CallID, CallCreator: a.Rekey.CallCreator}
}

func (a WaitingRoomUpdateAction) Identity() CallRef {
	if a.Room == nil {
		return CallRef{}
	}
	return CallRef{CallID: a.Room.CallID, CallCreator: a.Room.CallCreator}
}

func (OfferAction) isCallAction()             {}
func (OfferNoticeAction) isCallAction()       {}
func (PreAcceptAction) isCallAction()         {}
func (AcceptAction) isCallAction()            {}
func (RejectAction) isCallAction()            {}
func (TerminateAction) isCallAction()         {}
func (TransportAction) isCallAction()         {}
func (RelayLatencyAction) isCallAction()      {}
func (VideoStateAction) isCallAction()        {}
func (GroupUpdateAction) isCallAction()       {}
func (EncRekeyAction) isCallAction()          {}
func (WaitingRoomUpdateAction) isCallAction() {}
func (RaiseHandAction) isCallAction()         {}
func (ScreenShareAction) isCallAction()       {}

type IncomingCall struct {
	From              types.JID
	StanzaID          string
	Notify            *string
	Platform          *string
	Version           *string
	Participant       *types.JID
	Recipient         *types.JID
	Timestamp         *time.Time
	Offline           bool
	Action            CallAction
	RelayLatency      *relay.LatencyReport
	CallerUsername    *string
	VideoOrientation  *uint8
	Group             *GroupCallUpdate
	ringingGeneration *uint64
	media             *MediaOffer
}

func NewIncomingCallForTest(from types.JID, stanzaID string, timestamp time.Time, action CallAction) IncomingCall {
	ts := timestamp
	return IncomingCall{From: from, StanzaID: stanzaID, Timestamp: &ts, Action: action}
}

func (c *IncomingCall) SetRingingGeneration(generation uint64) {
	c.ringingGeneration = &generation
}

func (c *IncomingCall) RingingGeneration() (uint64, bool) {
	if c.ringingGeneration == nil {
		return 0, false
	}
	return *c.ringingGeneration, true
}

func (c *IncomingCall) Media() *MediaOffer {
	return c.media
}

func (c IncomingCall) withMedia(media *MediaOffer) IncomingCall {
	c.media = media
	return c
}

func (c IncomingCall) WithPeerDeviceForTest(peerDevice *GroupCallDevice) IncomingCall {
	return c.withMedia(&MediaOffer{PeerDevice: peerDevice})
}

type MissedReason uint8

const (
	MissedOffline MissedReason = iota
	MissedRemote
)

func (r MissedReason) String() string {
	switch r {
	case MissedOffline:
		return "offline"
	case MissedRemote:
		return "remote"
	default:
		return ""
	}
}

func (r MissedReason) MarshalText() ([]byte, error) {
	return []byte(r.String()), nil
}

type MissedCall struct {
	From      types.JID
	CallID    string
	Timestamp time.Time
	Reason    MissedReason
}

func NewMissedCall(from types.JID, callID string, timestamp time.Time, reason MissedReason) MissedCall {
	return MissedCall{From: from, CallID: callID, Timestamp: timestamp, Reason: reason}
}

type ElsewhereOutcome uint8

const (
	ElsewhereAccepted ElsewhereOutcome = iota
	ElsewhereRejected
)

func (o ElsewhereOutcome) String() string {
	switch o {
	case ElsewhereAccepted:
		return "accepted"
	case ElsewhereRejected:
		return "rejected"
	default:
		return ""
	}
}

func (o ElsewhereOutcome) MarshalText() ([]byte, error) {
	return []byte(o.String()), nil
}

type CallEndedElsewhere struct {
	From      types.JID
	CallID    string
	Timestamp time.Time
	Outcome   ElsewhereOutcome
}

func NewCallEndedElsewhere(from types.JID, callID string, timestamp time.Time, outcome ElsewhereOutcome) CallEndedElsewhere {
	return CallEndedElsewhere{From: from, CallID: callID, Timestamp: timestamp, Outcome: outcome}
}
