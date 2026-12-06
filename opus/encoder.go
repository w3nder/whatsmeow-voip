package opus

/*
#cgo pkg-config: opus
#include <opus.h>
#include "ctl.h"
*/
import "C"

import "sync"

type Encoder struct {
	mu       sync.Mutex
	st       *C.OpusEncoder
	channels int
}

func NewEncoder(sampleRate int, channels Channels, application Application) (*Encoder, error) {
	var code C.int
	st := C.opus_encoder_create(C.opus_int32(sampleRate), C.int(channels), C.int(application), &code)
	if code != C.OPUS_OK || st == nil {
		if st != nil {
			C.opus_encoder_destroy(st)
		}
		if code == C.OPUS_OK {
			code = C.OPUS_ALLOC_FAIL
		}
		return nil, &Error{Function: "opus_encoder_create", Code: errorCode(code)}
	}
	return &Encoder{st: st, channels: int(channels)}, nil
}

func (e *Encoder) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.st == nil {
		return ErrClosed
	}
	C.opus_encoder_destroy(e.st)
	e.st = nil
	return nil
}

func (e *Encoder) Encode(pcm []int16, out []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.st == nil {
		return 0, ErrClosed
	}
	var in *C.opus_int16
	if len(pcm) > 0 {
		in = (*C.opus_int16)(&pcm[0])
	}
	return check("opus_encode", C.opus_encode(e.st, in, C.int(len(pcm)/e.channels), bytePtr(out), C.opus_int32(len(out))))
}

func (e *Encoder) EncodeFloat(pcm []float32, out []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.st == nil {
		return 0, ErrClosed
	}
	var in *C.float
	if len(pcm) > 0 {
		in = (*C.float)(&pcm[0])
	}
	return check("opus_encode_float", C.opus_encode_float(e.st, in, C.int(len(pcm)/e.channels), bytePtr(out), C.opus_int32(len(out))))
}

func (e *Encoder) set(function string, request C.int, value int32) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.st == nil {
		return ErrClosed
	}
	_, err := check(function, C.wavoip_opus_encoder_set(e.st, request, C.opus_int32(value)))
	return err
}

func (e *Encoder) get(function string, request C.int) (int32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.st == nil {
		return 0, ErrClosed
	}
	var value C.opus_int32
	if _, err := check(function, C.wavoip_opus_encoder_get(e.st, request, &value)); err != nil {
		return 0, err
	}
	return int32(value), nil
}

func (e *Encoder) SetBitrate(bitrate Bitrate) error {
	return e.set("opus_encoder_ctl(OPUS_SET_BITRATE_REQUEST)", C.OPUS_SET_BITRATE_REQUEST, int32(bitrate))
}

func (e *Encoder) Bitrate() (Bitrate, error) {
	v, err := e.get("opus_encoder_ctl(OPUS_GET_BITRATE_REQUEST)", C.OPUS_GET_BITRATE_REQUEST)
	return Bitrate(v), err
}

func (e *Encoder) SetComplexity(complexity int) error {
	return e.set("opus_encoder_ctl(OPUS_SET_COMPLEXITY_REQUEST)", C.OPUS_SET_COMPLEXITY_REQUEST, int32(complexity))
}

func (e *Encoder) Complexity() (int, error) {
	v, err := e.get("opus_encoder_ctl(OPUS_GET_COMPLEXITY_REQUEST)", C.OPUS_GET_COMPLEXITY_REQUEST)
	return int(v), err
}

func (e *Encoder) SetDTX(enabled bool) error {
	return e.set("opus_encoder_ctl(OPUS_SET_DTX_REQUEST)", C.OPUS_SET_DTX_REQUEST, flag(enabled))
}

func (e *Encoder) DTX() (bool, error) {
	v, err := e.get("opus_encoder_ctl(OPUS_GET_DTX_REQUEST)", C.OPUS_GET_DTX_REQUEST)
	return v != 0, err
}

func (e *Encoder) InDTX() (bool, error) {
	v, err := e.get("opus_encoder_ctl(OPUS_GET_IN_DTX_REQUEST)", C.OPUS_GET_IN_DTX_REQUEST)
	return v != 0, err
}

func (e *Encoder) SetMaxBandwidth(bandwidth Bandwidth) error {
	return e.set("opus_encoder_ctl(OPUS_SET_MAX_BANDWIDTH_REQUEST)", C.OPUS_SET_MAX_BANDWIDTH_REQUEST, int32(bandwidth))
}

func (e *Encoder) MaxBandwidth() (Bandwidth, error) {
	v, err := e.get("opus_encoder_ctl(OPUS_GET_MAX_BANDWIDTH_REQUEST)", C.OPUS_GET_MAX_BANDWIDTH_REQUEST)
	return Bandwidth(v), err
}

func (e *Encoder) SetBandwidth(bandwidth Bandwidth) error {
	return e.set("opus_encoder_ctl(OPUS_SET_BANDWIDTH_REQUEST)", C.OPUS_SET_BANDWIDTH_REQUEST, int32(bandwidth))
}

func (e *Encoder) Bandwidth() (Bandwidth, error) {
	v, err := e.get("opus_encoder_ctl(OPUS_GET_BANDWIDTH_REQUEST)", C.OPUS_GET_BANDWIDTH_REQUEST)
	return Bandwidth(v), err
}

func (e *Encoder) Application() (Application, error) {
	v, err := e.get("opus_encoder_ctl(OPUS_GET_APPLICATION_REQUEST)", C.OPUS_GET_APPLICATION_REQUEST)
	return Application(v), err
}

func (e *Encoder) SampleRate() (int, error) {
	v, err := e.get("opus_encoder_ctl(OPUS_GET_SAMPLE_RATE_REQUEST)", C.OPUS_GET_SAMPLE_RATE_REQUEST)
	return int(v), err
}
