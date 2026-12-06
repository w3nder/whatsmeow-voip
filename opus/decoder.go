package opus

/*
#cgo pkg-config: opus
#include <opus.h>
*/
import "C"

import "sync"

type Decoder struct {
	mu       sync.Mutex
	st       *C.OpusDecoder
	channels int
}

func NewDecoder(sampleRate int, channels Channels) (*Decoder, error) {
	var code C.int
	st := C.opus_decoder_create(C.opus_int32(sampleRate), C.int(channels), &code)
	if code != C.OPUS_OK || st == nil {
		if st != nil {
			C.opus_decoder_destroy(st)
		}
		if code == C.OPUS_OK {
			code = C.OPUS_ALLOC_FAIL
		}
		return nil, &Error{Function: "opus_decoder_create", Code: errorCode(code)}
	}
	return &Decoder{st: st, channels: int(channels)}, nil
}

func (d *Decoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.st == nil {
		return ErrClosed
	}
	C.opus_decoder_destroy(d.st)
	d.st = nil
	return nil
}

func (d *Decoder) Decode(packet []byte, pcm []int16, fec bool) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.st == nil {
		return 0, ErrClosed
	}
	var out *C.opus_int16
	if len(pcm) > 0 {
		out = (*C.opus_int16)(&pcm[0])
	}
	return check("opus_decode", C.opus_decode(d.st, bytePtr(packet), C.opus_int32(len(packet)), out, C.int(len(pcm)/d.channels), C.int(flag(fec))))
}

func (d *Decoder) DecodeFloat(packet []byte, pcm []float32, fec bool) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.st == nil {
		return 0, ErrClosed
	}
	var out *C.float
	if len(pcm) > 0 {
		out = (*C.float)(&pcm[0])
	}
	return check("opus_decode_float", C.opus_decode_float(d.st, bytePtr(packet), C.opus_int32(len(packet)), out, C.int(len(pcm)/d.channels), C.int(flag(fec))))
}
