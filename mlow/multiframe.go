package mlow

import (
	"errors"
	"fmt"
)

const (
	multiframeMaxFrames   = 18
	multiframeCountMask   = 0x3f
	multiframePaddingFlag = 0x40
)

var (
	ErrMultiframeTruncated     = errors.New("the envelope ended before its header did")
	ErrMultiframeLengthOverrun = errors.New("a declared frame length runs past the end of the envelope")
	ErrMultiframeEmptySubFrame = errors.New("a sub-frame is empty")
)

type MultiframeBadFrameCountError struct {
	Count int
}

func (e MultiframeBadFrameCountError) Error() string {
	return fmt.Sprintf("frame count %d is outside 1..=%d", e.Count, multiframeMaxFrames)
}

func IsMultiframe(payload []byte) bool {
	return len(payload) >= 2 && payload[0]&0xC0 != 0xC0 && payload[0]&0x82 == 0x82
}

func SplitMultiframe(payload []byte) ([][]byte, error) {
	if len(payload) < 2 {
		return nil, ErrMultiframeTruncated
	}
	countByte := payload[1]
	frames := int(countByte & multiframeCountMask)
	if frames == 0 || frames > multiframeMaxFrames {
		return nil, MultiframeBadFrameCountError{Count: frames}
	}
	rest := payload[2:]

	padding := 0
	if countByte&multiframePaddingFlag != 0 {
		for {
			if len(rest) == 0 {
				return nil, ErrMultiframeTruncated
			}
			b := rest[0]
			rest = rest[1:]
			if b == 255 {
				padding += 254
			} else {
				padding += int(b)
				break
			}
		}
	}

	var lengths [multiframeMaxFrames]int
	declared := 0
	for i := 0; i < frames-1; i++ {
		if len(rest) == 0 {
			return nil, ErrMultiframeTruncated
		}
		first := rest[0]
		var length int
		if first < 252 {
			rest = rest[1:]
			length = int(first)
		} else {
			if len(rest) < 2 {
				return nil, ErrMultiframeTruncated
			}
			length = int(first) + int(rest[1])*4
			rest = rest[2:]
		}
		lengths[i] = length
		declared += length
	}

	bodies := len(rest) - padding
	if bodies < 0 {
		return nil, ErrMultiframeLengthOverrun
	}
	last := bodies - declared
	if last < 0 {
		return nil, ErrMultiframeLengthOverrun
	}
	if last == 0 {
		return nil, ErrMultiframeEmptySubFrame
	}
	lengths[frames-1] = last

	out := make([][]byte, 0, frames)
	cursor := rest
	for _, length := range lengths[:frames] {
		if length == 0 {
			return nil, ErrMultiframeEmptySubFrame
		}
		if length > len(cursor) {
			return nil, ErrMultiframeLengthOverrun
		}
		out = append(out, cursor[:length])
		cursor = cursor[length:]
	}
	return out, nil
}
