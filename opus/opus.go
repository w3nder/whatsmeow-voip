package opus

/*
#cgo pkg-config: opus
#include <opus.h>
*/
import "C"

import "errors"

type Application int

const (
	ApplicationVoIP     Application = C.OPUS_APPLICATION_VOIP
	ApplicationAudio    Application = C.OPUS_APPLICATION_AUDIO
	ApplicationLowDelay Application = C.OPUS_APPLICATION_RESTRICTED_LOWDELAY
)

type Channels int

const (
	Mono   Channels = 1
	Stereo Channels = 2
)

type Bandwidth int

const (
	BandwidthAuto          Bandwidth = C.OPUS_AUTO
	BandwidthNarrowband    Bandwidth = C.OPUS_BANDWIDTH_NARROWBAND
	BandwidthMediumband    Bandwidth = C.OPUS_BANDWIDTH_MEDIUMBAND
	BandwidthWideband      Bandwidth = C.OPUS_BANDWIDTH_WIDEBAND
	BandwidthSuperwideband Bandwidth = C.OPUS_BANDWIDTH_SUPERWIDEBAND
	BandwidthFullband      Bandwidth = C.OPUS_BANDWIDTH_FULLBAND
)

type Bitrate int32

const (
	BitrateAuto Bitrate = C.OPUS_AUTO
	BitrateMax  Bitrate = C.OPUS_BITRATE_MAX
)

type ErrorCode int

const (
	ErrBadArg         ErrorCode = C.OPUS_BAD_ARG
	ErrBufferTooSmall ErrorCode = C.OPUS_BUFFER_TOO_SMALL
	ErrInternal       ErrorCode = C.OPUS_INTERNAL_ERROR
	ErrInvalidPacket  ErrorCode = C.OPUS_INVALID_PACKET
	ErrUnimplemented  ErrorCode = C.OPUS_UNIMPLEMENTED
	ErrInvalidState   ErrorCode = C.OPUS_INVALID_STATE
	ErrAllocFail      ErrorCode = C.OPUS_ALLOC_FAIL
	ErrUnknown        ErrorCode = -8
)

func (c ErrorCode) Error() string {
	return C.GoString(C.opus_strerror(C.int(c)))
}

func errorCode(code C.int) ErrorCode {
	switch c := ErrorCode(code); c {
	case ErrBadArg, ErrBufferTooSmall, ErrInternal, ErrInvalidPacket, ErrUnimplemented, ErrInvalidState, ErrAllocFail:
		return c
	}
	return ErrUnknown
}

type Error struct {
	Function string
	Code     ErrorCode
}

func (e *Error) Error() string {
	return e.Function + ": " + e.Code.Error()
}

func (e *Error) Unwrap() error {
	return e.Code
}

var ErrClosed = errors.New("opus: codec is closed")

func check(function string, code C.int) (int, error) {
	if code < 0 {
		return 0, &Error{Function: function, Code: errorCode(code)}
	}
	return int(code), nil
}

func Version() string {
	return C.GoString(C.opus_get_version_string())
}

func bytePtr(b []byte) *C.uchar {
	if len(b) == 0 {
		return nil
	}
	return (*C.uchar)(&b[0])
}

func flag(b bool) int32 {
	if b {
		return 1
	}
	return 0
}
