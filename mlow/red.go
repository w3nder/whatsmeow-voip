package mlow

import "errors"

var (
	ErrRedPktSizeZero       = errors.New("mlow red: empty packet")
	ErrRedHeaderTooShort    = errors.New("mlow red: header too short")
	ErrRedRedundantTooShort = errors.New("mlow red: redundant block too short")
	ErrRedMainTooShort      = errors.New("mlow red: main frame too short")
)

type RedFrame struct {
	Data     []byte
	TimeCode uint8
	IsMain   bool
}

func DepackSplitRed(p []byte) ([]RedFrame, error) {
	n := len(p)
	if n == 0 {
		return nil, ErrRedPktSizeZero
	}
	type redBlock struct {
		code uint8
		size uint8
	}
	var red []redBlock
	cur := 0
	rem := n
	for {
		if rem == 0 {
			return nil, ErrRedHeaderTooShort
		}
		b0 := p[cur]
		if b0 < 0x80 {
			if rem <= 1 {
				return nil, ErrRedMainTooShort
			}
			break
		}
		if rem <= 2 {
			return nil, ErrRedRedundantTooShort
		}
		size := p[cur+1]
		if int(size)+2 >= rem {
			return nil, ErrRedRedundantTooShort
		}
		red = append(red, redBlock{code: b0 & 0x7f, size: size})
		cur += 2
		rem -= int(size) + 2
	}

	mainCode := p[cur] & 0x7f
	cur++

	frames := make([]RedFrame, 0, len(red)+1)
	for _, r := range red {
		frames = append(frames, RedFrame{Data: p[cur : cur+int(r.size)], TimeCode: r.code})
		cur += int(r.size)
	}
	mainSize := rem - 1
	frames = append(frames, RedFrame{Data: p[cur : cur+mainSize], TimeCode: mainCode, IsMain: true})
	return frames, nil
}
