package signaling

import (
	"errors"
	"fmt"
)

type CallParseErrorKind uint8

const (
	CallParseUnexpectedTag CallParseErrorKind = iota
	CallParseMissingFrom
	CallParseInvalidTimestamp
	CallParseTimestampOutOfRange
	CallParseMissingTimestamp
	CallParseAttributes
	CallParseMissingAudioEncoding
	CallParseInvalidAudioRate
	CallParseAudioRateOverflow
	CallParseMissingCallID
	CallParseMissingCallCreator
	CallParseInvalidVideoState
	CallParseGroup
)

type CallParseError struct {
	Kind      CallParseErrorKind
	Actual    string
	Node      string
	Encoding  string
	Rate      uint64
	Timestamp int64
	Err       error
}

func (e *CallParseError) Error() string {
	switch e.Kind {
	case CallParseUnexpectedTag:
		return fmt.Sprintf("expected <call>, got <%s>", e.Actual)
	case CallParseMissingFrom:
		return "<call> missing 'from' attribute"
	case CallParseInvalidTimestamp:
		return "<call> invalid 't' attribute"
	case CallParseTimestampOutOfRange:
		return fmt.Sprintf("<call> 't'=%d out of range", e.Timestamp)
	case CallParseMissingTimestamp:
		return "<call> missing 't' attribute"
	case CallParseAttributes:
		return fmt.Sprintf("<%s> attrs: %v", e.Node, e.Err)
	case CallParseMissingAudioEncoding:
		return fmt.Sprintf("<audio> missing 'enc': %v", e.Err)
	case CallParseInvalidAudioRate:
		return fmt.Sprintf("<audio enc=%s> missing or invalid 'rate'", e.Encoding)
	case CallParseAudioRateOverflow:
		return fmt.Sprintf("<audio enc=%s> 'rate'=%d overflows u32", e.Encoding, e.Rate)
	case CallParseMissingCallID:
		return fmt.Sprintf("<%s> missing 'call-id': %v", e.Node, e.Err)
	case CallParseMissingCallCreator:
		return fmt.Sprintf("<%s> missing 'call-creator'", e.Node)
	case CallParseInvalidVideoState:
		return "<video> missing or non-numeric 'state'"
	default:
		return fmt.Sprint(e.Err)
	}
}

func (e *CallParseError) Unwrap() error {
	return e.Err
}

func (e *CallParseError) Is(target error) bool {
	var t *CallParseError
	return errors.As(target, &t) && t.Kind == e.Kind
}

type GroupCallBuildErrorKind uint8

const (
	GroupBuildMissingCallID GroupCallBuildErrorKind = iota
	GroupBuildMissingStanzaID
	GroupBuildMissingCreator
	GroupBuildGroupOfferNeedsRemote
	GroupBuildOfferNeedsTwoRemotes
	GroupBuildTooManyParticipants
	GroupBuildInvalidAudioRate
	GroupBuildInvalidGroupJID
	GroupBuildMissingInviteTarget
	GroupBuildMissingInviteDevices
	GroupBuildMissingInviteRoster
	GroupBuildInvalidOrientation
	GroupBuildMissingParticipantJID
	GroupBuildMissingParticipantDevices
	GroupBuildMissingParticipantDeviceJID
	GroupBuildDeviceIdentity
	GroupBuildMissingTransactionID
	GroupBuildEpochTargetMismatch
	GroupBuildEmptyEpochCiphertext
	GroupBuildUnsupportedEpochEncryption
	GroupBuildMissingDeviceIdentity
	GroupBuildMissingLinkToken
	GroupBuildMissingLinkCapability
	GroupBuildMissingRequestID
	GroupBuildMissingWaitingRoomUser
	GroupBuildMissingRaiseHandTarget
	GroupBuildMissingScreenShareTarget
)

type GroupCallBuildError struct {
	Kind        GroupCallBuildErrorKind
	Actual      int
	Participant int
	Device      int
	Err         error
}

func groupBuildErr(kind GroupCallBuildErrorKind) *GroupCallBuildError {
	return &GroupCallBuildError{Kind: kind}
}

func (e *GroupCallBuildError) Error() string {
	switch e.Kind {
	case GroupBuildMissingCallID:
		return "call id is required"
	case GroupBuildMissingStanzaID:
		return "call stanza id is required"
	case GroupBuildMissingCreator:
		return "call creator is required"
	case GroupBuildGroupOfferNeedsRemote:
		return "group-bound offer requires self and at least one remote participant"
	case GroupBuildOfferNeedsTwoRemotes:
		return "group offer requires self and at least two remote participants"
	case GroupBuildTooManyParticipants:
		return fmt.Sprintf("group offer has %d participants, maximum is %d", e.Actual, GroupCallMaxParticipants)
	case GroupBuildInvalidAudioRate:
		return "group offer audio rate must be non-zero"
	case GroupBuildInvalidGroupJID:
		return "group offer group_jid must use @g.us"
	case GroupBuildMissingInviteTarget:
		return "group invite target is required"
	case GroupBuildMissingInviteDevices:
		return "group invite requires at least one target device"
	case GroupBuildMissingInviteRoster:
		return "group invite requires an active roster"
	case GroupBuildInvalidOrientation:
		return "group invite device orientation must be quarter turns in 0..=3"
	case GroupBuildMissingParticipantJID:
		return fmt.Sprintf("participant %d has no jid", e.Participant)
	case GroupBuildMissingParticipantDevices:
		return fmt.Sprintf("participant %d has no devices", e.Participant)
	case GroupBuildMissingParticipantDeviceJID:
		return fmt.Sprintf("participant %d device %d has no jid", e.Participant, e.Device)
	case GroupBuildDeviceIdentity:
		return fmt.Sprint(e.Err)
	case GroupBuildMissingTransactionID:
		return "group epoch transaction id must be non-zero"
	case GroupBuildEpochTargetMismatch:
		return "group epoch ciphertext target does not match stanza target"
	case GroupBuildEmptyEpochCiphertext:
		return "group epoch ciphertext is empty"
	case GroupBuildUnsupportedEpochEncryption:
		return "unsupported group epoch encryption type"
	case GroupBuildMissingDeviceIdentity:
		return "pre-key group epoch requires device identity"
	case GroupBuildMissingLinkToken:
		return "call-link token is required"
	case GroupBuildMissingLinkCapability:
		return "call-link capability is required"
	case GroupBuildMissingRequestID:
		return "call request id is required"
	case GroupBuildMissingWaitingRoomUser:
		return "waiting-room user is required"
	case GroupBuildMissingRaiseHandTarget:
		return "raise-hand target is required"
	default:
		return "screen-share target is required"
	}
}

func (e *GroupCallBuildError) Unwrap() error {
	return e.Err
}

func (e *GroupCallBuildError) Is(target error) bool {
	var t *GroupCallBuildError
	return errors.As(target, &t) && t.Kind == e.Kind
}

type GroupCallParseErrorKind uint8

const (
	GroupParseMissingGroupInfo GroupCallParseErrorKind = iota
	GroupParseInvalidSnapshotEnvelope
	GroupParseOfferRejected
	GroupParseGroupJIDMismatch
	GroupParseCallIDMismatch
	GroupParseCreatorMismatch
	GroupParseExpectedEncRekey
	GroupParseMissingEncopt
	GroupParseMissingEnc
	GroupParseUnsupportedEpochEncryption
	GroupParseMissingCiphertext
	GroupParseEmptyRequestedToken
	GroupParseMissingJoinResult
	GroupParseWaitingRoomTokenMismatch
	GroupParseWaitingRoomNotEnabled
	GroupParseWaitingRoomIdentityMismatch
	GroupParseWaitingRoomMediaMismatch
	GroupParseExpectedWaitingRoomUpdate
	GroupParseMissingWaitingRoom
	GroupParseWaitingRoomUpdateMismatch
	GroupParseExpectedWaitingRoom
	GroupParseWaitingRoomUserLimit
	GroupParseWaitingRoomByteLimit
	GroupParseExpectedUserAction
	GroupParseUnsupportedUserAction
	GroupParseMissingRaiseHand
	GroupParseInvalidRaiseHandState
	GroupParseExpectedScreenShare
	GroupParseUnsupportedScreenShareState
	GroupParseInvalidAckEnvelope
	GroupParseAckRejected
	GroupParseMissingAckPayload
	GroupParseUnsupportedLinkMedia
	GroupParseUnexpectedAttributes
	GroupParseMissingStringAttribute
	GroupParseMissingJIDAttribute
	GroupParseMissingIntegerAttribute
	GroupParseInvalidIntegerAttribute
)

type GroupCallParseError struct {
	Kind     GroupCallParseErrorKind
	Code     string
	Expected string
}

func groupParseErr(kind GroupCallParseErrorKind) *GroupCallParseError {
	return &GroupCallParseError{Kind: kind}
}

func (e *GroupCallParseError) Error() string {
	switch e.Kind {
	case GroupParseMissingGroupInfo:
		return "group_update is missing group_info"
	case GroupParseInvalidSnapshotEnvelope:
		return "unexpected group snapshot envelope"
	case GroupParseOfferRejected:
		return "group offer rejected with error " + e.Code
	case GroupParseGroupJIDMismatch:
		return "group_info group-jid does not match offer"
	case GroupParseCallIDMismatch:
		return "group_info call-id does not match offer"
	case GroupParseCreatorMismatch:
		return "group_info call-creator does not match offer"
	case GroupParseExpectedEncRekey:
		return "expected an enc_rekey stanza"
	case GroupParseMissingEncopt:
		return "enc_rekey is missing encopt"
	case GroupParseMissingEnc:
		return "enc_rekey is missing enc"
	case GroupParseUnsupportedEpochEncryption:
		return "unsupported group epoch encryption"
	case GroupParseMissingCiphertext:
		return "enc_rekey has no ciphertext"
	case GroupParseEmptyRequestedToken:
		return "requested call-link token is empty"
	case GroupParseMissingJoinResult:
		return "<link_join> ack has neither waiting_room nor group_info"
	case GroupParseWaitingRoomTokenMismatch:
		return "waiting-room token differs from the requested call link"
	case GroupParseWaitingRoomNotEnabled:
		return "<link_join> waiting-room-only ack is not enabled"
	case GroupParseWaitingRoomIdentityMismatch:
		return "waiting-room and admitted group identities differ"
	case GroupParseWaitingRoomMediaMismatch:
		return "waiting-room and admitted group media modes differ"
	case GroupParseExpectedWaitingRoomUpdate:
		return "expected a waiting_room_update stanza"
	case GroupParseMissingWaitingRoom:
		return "waiting_room_update is missing waiting_room"
	case GroupParseWaitingRoomUpdateMismatch:
		return "waiting-room update identity mismatch"
	case GroupParseExpectedWaitingRoom:
		return "expected a waiting_room stanza"
	case GroupParseWaitingRoomUserLimit:
		return "waiting-room snapshot exceeds the user limit"
	case GroupParseWaitingRoomByteLimit:
		return "waiting-room snapshot exceeds the retained-byte limit"
	case GroupParseExpectedUserAction:
		return "expected a user_action stanza"
	case GroupParseUnsupportedUserAction:
		return "unsupported group user action"
	case GroupParseMissingRaiseHand:
		return "user_action is missing raise_hand"
	case GroupParseInvalidRaiseHandState:
		return "invalid raise-hand-state"
	case GroupParseExpectedScreenShare:
		return "expected a screen_share stanza"
	case GroupParseUnsupportedScreenShareState:
		return "unsupported screen-share state"
	case GroupParseInvalidAckEnvelope:
		return fmt.Sprintf("unexpected %s ack envelope", e.Expected)
	case GroupParseAckRejected:
		return fmt.Sprintf("%s rejected with error %s", e.Expected, e.Code)
	case GroupParseMissingAckPayload:
		return fmt.Sprintf("<ack type=%s> missing payload", e.Expected)
	case GroupParseUnsupportedLinkMedia:
		return "unsupported call-link media"
	case GroupParseUnexpectedAttributes:
		return "unexpected group-call attributes"
	case GroupParseMissingStringAttribute:
		return "missing group-call string attribute"
	case GroupParseMissingJIDAttribute:
		return "missing or invalid group-call jid"
	case GroupParseMissingIntegerAttribute:
		return "missing group-call integer attribute"
	default:
		return "invalid group-call integer attribute"
	}
}

func (e *GroupCallParseError) Is(target error) bool {
	var t *GroupCallParseError
	return errors.As(target, &t) && t.Kind == e.Kind
}

var (
	ErrTooManyRelayLatencyEntries       = errors.New("too many relay latency entries")
	ErrInvalidRelayLatencyAddressLength = errors.New("invalid relay latency address length")
)
