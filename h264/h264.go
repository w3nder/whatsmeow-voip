package h264

import (
	"iter"

	"go.mau.fi/whatsmeow/types"
)

const (
	SingleNalMax = 960
	MaxAuBytes   = 4 * 1024 * 1024
)

const fuaFragMax = SingleNalMax - 2

const (
	NalTypeIDR   byte = 5
	NalTypeSEI   byte = 6
	NalTypeSPS   byte = 7
	NalTypePPS   byte = 8
	NalTypeAUD   byte = 9
	NalTypeStapA byte = 24
	NalTypeFuA   byte = 28
)

var startCode = [4]byte{0, 0, 0, 1}

type VideoFrame struct {
	Data        []byte
	Keyframe    bool
	Orientation uint8
	Sender      *types.JID
	Device      *types.JID
	Pid         *uint32
	Timestamp   uint32
	Generation  uint64
}

func NewVideoFrame(data []byte) VideoFrame {
	return VideoFrame{Data: data, Keyframe: AuIsKeyframe(data)}
}

func NalUnitType(nal []byte) byte {
	if len(nal) == 0 {
		return 0
	}
	return nal[0] & 0x1f
}

func firstMbInSlice(nal []byte) (uint32, bool) {
	const maxBytes = 8
	var raw [maxBytes]byte
	n := 0
	zeros := 0
	for i := 1; i < len(nal); i++ {
		b := nal[i]
		if zeros >= 2 && b == 0x03 {
			zeros = 0
			continue
		}
		if b == 0x00 {
			zeros++
		} else {
			zeros = 0
		}
		if n == maxBytes {
			break
		}
		raw[n] = b
		n++
	}
	totalBits := n * 8
	consumed := 0
	bitAt := func(pos int) uint32 {
		return uint32(raw[pos/8]>>(7-pos%8)) & 1
	}
	leading := 0
	for {
		if consumed >= totalBits {
			return 0, false
		}
		if bitAt(consumed) != 0 {
			break
		}
		consumed++
		leading++
		if leading > 31 {
			return 0, false
		}
	}
	consumed++
	if consumed+leading > totalBits {
		return 0, false
	}
	var value uint32
	for range leading {
		value = value<<1 | bitAt(consumed)
		consumed++
	}
	return (uint32(1) << leading) - 1 + value, true
}

func isLaterSlice(nal []byte) bool {
	mb, ok := firstMbInSlice(nal)
	return ok && mb > 0
}

func isSliceType(t byte) bool {
	return t == 1 || t == 2 || t == NalTypeIDR
}

func stapOnlyLaterSlices(payload []byte) bool {
	rest := payload[1:]
	found := false
	for len(rest) > 0 {
		if len(rest) < 2 {
			break
		}
		n := int(rest[0])<<8 | int(rest[1])
		rest = rest[2:]
		if n == 0 || n > len(rest) {
			break
		}
		nal := rest[:n]
		if !isSliceType(NalUnitType(nal)) || !isLaterSlice(nal) {
			return false
		}
		found = true
		rest = rest[n:]
	}
	return found
}

func SplitAnnexB(data []byte) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		pos := 0
		for {
			_, end, ok := findStartCode(data, pos)
			if !ok {
				return
			}
			nalEnd := len(data)
			if nb, _, ok := findStartCode(data, end); ok {
				nalEnd = nb
			}
			pos = nalEnd
			nal := data[end:nalEnd]
			if len(nal) > 0 && !yield(nal) {
				return
			}
		}
	}
}

func findStartCode(data []byte, from int) (begin, end int, ok bool) {
	if from > len(data) {
		return 0, 0, false
	}
	hay := data[from:]
	i := 0
	for i+3 <= len(hay) {
		if hay[i] == 0 && hay[i+1] == 0 {
			if hay[i+2] == 1 {
				b := i
				if i > 0 && hay[i-1] == 0 {
					b = i - 1
				}
				return from + b, from + i + 3, true
			}
			if hay[i+2] == 0 {
				i++
				continue
			}
		}
		i++
	}
	return 0, 0, false
}

func AuIsKeyframe(au []byte) bool {
	for nal := range SplitAnnexB(au) {
		switch NalUnitType(nal) {
		case NalTypeIDR, NalTypeSPS, NalTypePPS:
			return true
		}
	}
	return false
}

func AuHasIDR(au []byte) bool {
	for nal := range SplitAnnexB(au) {
		if NalUnitType(nal) == NalTypeIDR {
			return true
		}
	}
	return false
}
