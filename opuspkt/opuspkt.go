package opuspkt

type Mode uint8

const (
	ModeSilk Mode = iota
	ModeHybrid
	ModeCelt
)

func (m Mode) String() string {
	switch m {
	case ModeSilk:
		return "Silk"
	case ModeHybrid:
		return "Hybrid"
	case ModeCelt:
		return "Celt"
	default:
		return "Unknown"
	}
}

type Bandwidth uint8

const (
	BandwidthNarrow Bandwidth = iota
	BandwidthMedium
	BandwidthWide
	BandwidthSuperWide
	BandwidthFull
)

func (b Bandwidth) String() string {
	switch b {
	case BandwidthNarrow:
		return "Narrow"
	case BandwidthMedium:
		return "Medium"
	case BandwidthWide:
		return "Wide"
	case BandwidthSuperWide:
		return "SuperWide"
	case BandwidthFull:
		return "Full"
	default:
		return "Unknown"
	}
}

type Shape struct {
	Mode            Mode
	Bandwidth       Bandwidth
	Stereo          bool
	Frames          uint8
	FrameDurationUs uint32
}

func (s Shape) TotalSamples(clockRate uint32) (uint32, bool) {
	totalUs := uint64(s.FrameDurationUs) * uint64(s.Frames)
	if totalUs > 0xffffffff {
		return 0, false
	}
	numerator := totalUs * uint64(clockRate)
	if numerator%1_000_000 != 0 {
		return 0, false
	}
	return uint32(numerator / 1_000_000), true
}

const (
	MaxFrames           uint8  = 48
	MaxPacketDurationUs uint32 = 120_000
)

func ParseShape(payload []byte) (Shape, bool) {
	if len(payload) == 0 {
		return Shape{}, false
	}
	toc := payload[0]
	rest := payload[1:]
	config := toc >> 3
	stereo := toc&0x04 != 0
	mode, bandwidth, frameDurationUs := decodeConfig(config)

	var frames uint8
	switch toc & 0x03 {
	case 0:
		frames = 1
	case 1:
		if len(rest)%2 != 0 {
			return Shape{}, false
		}
		frames = 2
	case 2:
		if len(rest) == 0 {
			return Shape{}, false
		}
		first := rest[0]
		length, headerLen := int(first), 1
		if first >= 252 {
			if len(rest) < 2 {
				return Shape{}, false
			}
			length, headerLen = int(first)+int(rest[1])*4, 2
		}
		if length > len(rest)-headerLen {
			return Shape{}, false
		}
		frames = 2
	default:
		n, ok := parseCode3(rest)
		if !ok {
			return Shape{}, false
		}
		frames = n
	}

	totalUs := uint64(frameDurationUs) * uint64(frames)
	if totalUs > uint64(MaxPacketDurationUs) {
		return Shape{}, false
	}
	return Shape{
		Mode:            mode,
		Bandwidth:       bandwidth,
		Stereo:          stereo,
		Frames:          frames,
		FrameDurationUs: frameDurationUs,
	}, true
}

func parseCode3(rest []byte) (uint8, bool) {
	if len(rest) == 0 {
		return 0, false
	}
	countByte := rest[0]
	frames := countByte & 0x3f
	if frames == 0 || frames > MaxFrames {
		return 0, false
	}
	remaining := rest[1:]
	padding := 0
	if countByte&0x40 != 0 {
		for {
			if len(remaining) == 0 {
				return 0, false
			}
			pad := remaining[0]
			remaining = remaining[1:]
			if pad == 255 {
				padding += 254
			} else {
				padding += int(pad)
				break
			}
		}
	}
	if padding > len(remaining) {
		return 0, false
	}
	bodies := len(remaining) - padding
	if countByte&0x80 == 0 {
		if bodies%int(frames) != 0 {
			return 0, false
		}
		return frames, true
	}
	lengths := remaining[:bodies]
	declared, header := 0, 0
	for i := uint8(1); i < frames; i++ {
		if len(lengths) == 0 {
			return 0, false
		}
		first := lengths[0]
		length, width := int(first), 1
		if first >= 252 {
			if len(lengths) < 2 {
				return 0, false
			}
			length, width = int(first)+int(lengths[1])*4, 2
		}
		lengths = lengths[width:]
		declared += length
		header += width
	}
	if header+declared > bodies {
		return 0, false
	}
	return frames, true
}

var (
	silkDurationsUs = [4]uint32{10_000, 20_000, 40_000, 60_000}
	celtDurationsUs = [4]uint32{2_500, 5_000, 10_000, 20_000}
)

func hybridDurationUs(config uint8) uint32 {
	if config&1 == 0 {
		return 10_000
	}
	return 20_000
}

func decodeConfig(config uint8) (Mode, Bandwidth, uint32) {
	low := config & 0x03
	switch {
	case config <= 3:
		return ModeSilk, BandwidthNarrow, silkDurationsUs[low]
	case config <= 7:
		return ModeSilk, BandwidthMedium, silkDurationsUs[low]
	case config <= 11:
		return ModeSilk, BandwidthWide, silkDurationsUs[low]
	case config <= 13:
		return ModeHybrid, BandwidthSuperWide, hybridDurationUs(config)
	case config <= 15:
		return ModeHybrid, BandwidthFull, hybridDurationUs(config)
	case config <= 19:
		return ModeCelt, BandwidthNarrow, celtDurationsUs[low]
	case config <= 23:
		return ModeCelt, BandwidthWide, celtDurationsUs[low]
	case config <= 27:
		return ModeCelt, BandwidthSuperWide, celtDurationsUs[low]
	default:
		return ModeCelt, BandwidthFull, celtDurationsUs[low]
	}
}
