package voip

import (
	"fmt"

	"github.com/w3nder/whatsmeow-voip/media"
)

type CallErrorKind uint8

const (
	CallErrorSend CallErrorKind = iota
	CallErrorEmptyCallID
	CallErrorNotAnOffer
	CallErrorMissingAudio
	CallErrorAudioFormatNotOffered
	CallErrorEncodedAudioCodecNotNegotiated
	CallErrorVideoNotOffered
	CallErrorCallEndedDuringSetup
	CallErrorDecrypt
	CallErrorSetup
	CallErrorConnect
	CallErrorMedia
	CallErrorVideoUpgradeExpired
	CallErrorNoDevices
	CallErrorMissingDeviceIdentity
	CallErrorResponse
	CallErrorResponseTimeout
)

type CallError struct {
	Kind       CallErrorKind
	Detail     string
	Rate       uint32
	Configured media.AudioCodec
	Selected   media.AudioCodec
	Err        error
}

var (
	ErrCallSend                       = &CallError{Kind: CallErrorSend}
	ErrEmptyCallID                    = &CallError{Kind: CallErrorEmptyCallID}
	ErrNotAnOffer                     = &CallError{Kind: CallErrorNotAnOffer}
	ErrMissingAudio                   = &CallError{Kind: CallErrorMissingAudio}
	ErrAudioFormatNotOffered          = &CallError{Kind: CallErrorAudioFormatNotOffered}
	ErrEncodedAudioCodecNotNegotiated = &CallError{Kind: CallErrorEncodedAudioCodecNotNegotiated}
	ErrVideoNotOffered                = &CallError{Kind: CallErrorVideoNotOffered}
	ErrCallEndedDuringSetup           = &CallError{Kind: CallErrorCallEndedDuringSetup}
	ErrCallDecrypt                    = &CallError{Kind: CallErrorDecrypt}
	ErrCallSetup                      = &CallError{Kind: CallErrorSetup}
	ErrCallConnect                    = &CallError{Kind: CallErrorConnect}
	ErrCallMedia                      = &CallError{Kind: CallErrorMedia}
	ErrVideoUpgradeExpired            = &CallError{Kind: CallErrorVideoUpgradeExpired}
	ErrNoDevices                      = &CallError{Kind: CallErrorNoDevices}
	ErrMissingDeviceIdentity          = &CallError{Kind: CallErrorMissingDeviceIdentity}
	ErrCallResponse                   = &CallError{Kind: CallErrorResponse}
	ErrResponseTimeout                = &CallError{Kind: CallErrorResponseTimeout}
)

func SendError(err error) *CallError {
	return &CallError{Kind: CallErrorSend, Err: err}
}

func DecryptError(detail string) *CallError {
	return &CallError{Kind: CallErrorDecrypt, Detail: detail}
}

func SetupError(detail string) *CallError {
	return &CallError{Kind: CallErrorSetup, Detail: detail}
}

func ConnectError(detail string) *CallError {
	return &CallError{Kind: CallErrorConnect, Detail: detail}
}

func MediaError(detail string) *CallError {
	return &CallError{Kind: CallErrorMedia, Detail: detail}
}

func ResponseError(detail string) *CallError {
	return &CallError{Kind: CallErrorResponse, Detail: detail}
}

func AudioFormatNotOfferedError(rate uint32) *CallError {
	return &CallError{Kind: CallErrorAudioFormatNotOffered, Rate: rate}
}

func EncodedAudioCodecNotNegotiatedError(configured, selected media.AudioCodec) *CallError {
	return &CallError{Kind: CallErrorEncodedAudioCodecNotNegotiated, Configured: configured, Selected: selected}
}

func (e *CallError) Error() string {
	switch e.Kind {
	case CallErrorSend:
		if e.Err != nil {
			return e.Err.Error()
		}
		return e.Detail
	case CallErrorEmptyCallID:
		return "call_id cannot be empty"
	case CallErrorNotAnOffer:
		return "not an incoming call offer"
	case CallErrorMissingAudio:
		return "accept() requires audio(...) or encoded_audio(...) before start()"
	case CallErrorAudioFormatNotOffered:
		return fmt.Sprintf("incoming offer does not advertise the selected audio rate %d", e.Rate)
	case CallErrorEncodedAudioCodecNotNegotiated:
		return fmt.Sprintf("encoded audio is fixed at %s but the peer's capability selects %s", e.Configured, e.Selected)
	case CallErrorVideoNotOffered:
		return "incoming offer did not advertise video; use start_video() after answering"
	case CallErrorCallEndedDuringSetup:
		return "call ended during answer setup"
	case CallErrorDecrypt:
		return "callKey decrypt failed: " + e.Detail
	case CallErrorSetup:
		return "call setup failed: " + e.Detail
	case CallErrorConnect:
		return "relay connect failed: " + e.Detail
	case CallErrorMedia:
		return "media offer error: " + e.Detail
	case CallErrorVideoUpgradeExpired:
		return "video upgrade request is no longer current"
	case CallErrorNoDevices:
		return "peer has no resolvable devices"
	case CallErrorMissingDeviceIdentity:
		return "offer pkmsg requires <device-identity> (account is None)"
	case CallErrorResponse:
		return "call service response failed: " + e.Detail
	case CallErrorResponseTimeout:
		return "call service request timed out"
	default:
		return "unknown call error"
	}
}

func (e *CallError) Unwrap() error {
	return e.Err
}

func (e *CallError) Is(target error) bool {
	t, ok := target.(*CallError)
	return ok && t.Kind == e.Kind
}

func asCallError(err error) *CallError {
	if err == nil {
		return nil
	}
	if ce, ok := err.(*CallError); ok {
		return ce
	}
	return SendError(err)
}
