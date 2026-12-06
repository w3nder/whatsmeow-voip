package engine

import (
	"errors"
	"strconv"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/opuspkt"
)

func InboundCodec(format media.AudioFormat, payloadType uint8, payload []byte) media.AudioCodec {
	switch format.RTPProfile {
	case media.AudioRTPProfileStandardOpus:
		return media.AudioCodecOpus
	default:
		if payloadType != media.RTPPayloadTypeMLOWRed && media.IsMLOWEmbeddedOpus(payload) {
			return media.AudioCodecOpus
		}
		return media.AudioCodecMLOW
	}
}

func PayloadIsMLOWEscape(format media.AudioFormat, payload []byte) bool {
	if format.RTPProfile != media.AudioRTPProfileMLOW || !media.IsMLOWEmbeddedOpus(payload) {
		return false
	}
	shape, ok := opuspkt.ParseShape(payload)
	if !ok {
		return true
	}
	total, ok := shape.TotalSamples(format.RTPClockRate)
	return !ok || total != format.RTPTimestampStep
}

func AcceptsEncodedPayload(format media.AudioFormat, payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	if format.Codec != media.AudioCodecOpus || format.RTPProfile != media.AudioRTPProfileMLOW {
		return true
	}
	return media.IsMLOWEmbeddedOpus(payload) || (len(payload) == 1 && payload[0] == 0x90)
}

func audioFormatFromNeutral(format media.AudioFormat) (media.AudioFormat, bool) {
	if !format.IsValid() {
		return media.AudioFormat{}, false
	}
	return format, true
}

type ForeignAudioCodec interface {
	Decode(payload []byte, out []int16) ([]int16, error)
	Conceal(samples int, out []int16) []int16
	Encode(pcm []int16, out []byte) ([]byte, error)
}

type ForeignAudioCodecFactory interface {
	Create() (ForeignAudioCodec, bool)
}

var (
	ErrForeignInvalidPayload = errors.New("the payload is not valid for this codec")
	ErrForeignBadFrameSize   = errors.New("the frame size is not one this codec accepts")
)

type OpusMLOWPacketErrorKind uint8

const (
	OpusMLOWEmpty OpusMLOWPacketErrorKind = iota
	OpusMLOWNotCelt
	OpusMLOWInvalidFramePacking
	OpusMLOWNotMLOWEscape
)

type OpusMLOWPacketError struct {
	Kind   OpusMLOWPacketErrorKind
	Config uint8
}

func (e *OpusMLOWPacketError) Error() string {
	switch e.Kind {
	case OpusMLOWEmpty:
		return "empty Opus packet"
	case OpusMLOWNotCelt:
		return "Opus config " + strconv.Itoa(int(e.Config)) + " is not CELT-only"
	case OpusMLOWInvalidFramePacking:
		return "invalid Opus frame packing"
	default:
		return "packet is not an MLOW CELT escape"
	}
}

func (e *OpusMLOWPacketError) Is(target error) bool {
	t, ok := target.(*OpusMLOWPacketError)
	return ok && t.Kind == e.Kind && (t.Kind != OpusMLOWNotCelt || t.Config == e.Config)
}

func opusMLOWError(kind OpusMLOWPacketErrorKind) *OpusMLOWPacketError {
	return &OpusMLOWPacketError{Kind: kind}
}

func PacketizeOpusForMLOW(packet []byte) ([]byte, error) {
	if len(packet) == 0 {
		return packet, opusMLOWError(OpusMLOWEmpty)
	}
	toc := packet[0]
	if len(packet) <= 2 {
		packet[0] = 0x90
		return packet[:1], nil
	}
	config := toc >> 3
	if config < 16 {
		return packet, &OpusMLOWPacketError{Kind: OpusMLOWNotCelt, Config: config}
	}
	if opusCeltPacketIsSilence(packet) {
		packet = packet[:0]
		return append(packet, 0x90), nil
	}
	packing := toc & 0x03
	switch packing {
	case 1:
		bodyLen := len(packet) - 1
		if bodyLen == 0 || bodyLen%2 != 0 {
			return packet, opusMLOWError(OpusMLOWInvalidFramePacking)
		}
		packet = insertByte(packet, 1, 2)
	case 2:
		if !validTwoFrameVBRBody(packet[1:]) {
			return packet, opusMLOWError(OpusMLOWInvalidFramePacking)
		}
		packet = insertByte(packet, 1, 0x82)
	case 3:
		if len(packet) < 2 {
			return packet, opusMLOWError(OpusMLOWInvalidFramePacking)
		}
		frameCount := packet[1] & 0x3F
		if frameCount == 0 || frameCount > 48 {
			return packet, opusMLOWError(OpusMLOWInvalidFramePacking)
		}
	}
	mode := config - 16
	stereo := (toc >> 2) & 1
	var multi byte
	if packing != 0 {
		multi = 1
	}
	packet[0] = 0xC0 | mode<<2 | stereo<<1 | multi
	return packet, nil
}

func insertByte(packet []byte, index int, value byte) []byte {
	packet = append(packet, 0)
	copy(packet[index+1:], packet[index:len(packet)-1])
	packet[index] = value
	return packet
}

func DepacketizeOpusFromMLOW(packet []byte) error {
	if len(packet) == 0 {
		return opusMLOWError(OpusMLOWEmpty)
	}
	toc := packet[0]
	if toc&0xC0 != 0xC0 {
		return opusMLOWError(OpusMLOWNotMLOWEscape)
	}
	multiple := toc&1 != 0
	if multiple {
		if len(packet) < 2 {
			return opusMLOWError(OpusMLOWInvalidFramePacking)
		}
		frameCount := packet[1] & 0x3F
		if frameCount == 0 || frameCount > 48 {
			return opusMLOWError(OpusMLOWInvalidFramePacking)
		}
	}
	config := 16 + ((toc >> 2) & 0x0F)
	stereo := (toc >> 1) & 1
	var packing byte
	if multiple {
		packing = 3
	}
	packet[0] = config<<3 | stereo<<2 | packing
	return nil
}

func validTwoFrameVBRBody(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	first := body[0]
	var size, fieldLen int
	if first < 252 {
		size, fieldLen = int(first), 1
	} else {
		if len(body) < 2 {
			return false
		}
		size, fieldLen = int(first)+4*int(body[1]), 2
	}
	return size > 0 && len(body)-(fieldLen+size) > 0
}

func opusFrameIsSilence(frame []byte) bool {
	return len(frame) == 0 || (len(frame) == 2 && frame[0] == 0xFF && frame[1] == 0xFE)
}

func opusParseSize(packet []byte, offset *int) (int, bool) {
	if *offset >= len(packet) {
		return 0, false
	}
	first := packet[*offset]
	*offset++
	if first < 252 {
		return int(first), true
	}
	if *offset >= len(packet) {
		return 0, false
	}
	second := packet[*offset]
	*offset++
	return int(first) + 4*int(second), true
}

func opusCeltPacketIsSilence(packet []byte) bool {
	if len(packet) == 0 {
		return false
	}
	toc := packet[0]
	switch toc & 0x03 {
	case 0:
		return opusFrameIsSilence(packet[1:])
	case 1:
		body := packet[1:]
		return len(body)%2 == 0 && opusFrameIsSilence(body[:len(body)/2]) && opusFrameIsSilence(body[len(body)/2:])
	case 2:
		offset := 1
		firstLen, ok := opusParseSize(packet, &offset)
		if !ok {
			return false
		}
		split := offset + firstLen
		return split <= len(packet) && opusFrameIsSilence(packet[offset:split]) && opusFrameIsSilence(packet[split:])
	default:
		if len(packet) < 2 {
			return false
		}
		descriptor := packet[1]
		frameCount := int(descriptor & 0x3F)
		if frameCount == 0 || frameCount > 48 {
			return false
		}
		offset := 2
		padding := 0
		if descriptor&0x40 != 0 {
			for {
				if offset >= len(packet) {
					return false
				}
				b := packet[offset]
				offset++
				if b == 255 {
					padding += 254
				} else {
					padding += int(b)
					break
				}
			}
		}
		payloadEnd := len(packet) - padding
		if payloadEnd < 0 || offset > payloadEnd {
			return false
		}
		if descriptor&0x80 == 0 {
			body := packet[offset:payloadEnd]
			if len(body)%frameCount != 0 {
				return false
			}
			frameLen := len(body) / frameCount
			if frameLen == 0 {
				return true
			}
			for start := 0; start < len(body); start += frameLen {
				if !opusFrameIsSilence(body[start : start+frameLen]) {
					return false
				}
			}
			return true
		}
		var lengths [48]int
		encodedLen := 0
		for i := 0; i < frameCount-1; i++ {
			parsed, ok := opusParseSize(packet, &offset)
			if !ok {
				return false
			}
			encodedLen += parsed
			lengths[i] = parsed
		}
		remaining := payloadEnd - offset
		if remaining < 0 || remaining-encodedLen < 0 {
			return false
		}
		lengths[frameCount-1] = remaining - encodedLen
		for i := 0; i < frameCount; i++ {
			end := offset + lengths[i]
			if end > payloadEnd || !opusFrameIsSilence(packet[offset:end]) {
				return false
			}
			offset = end
		}
		return offset == payloadEnd
	}
}

type AudioConfig struct {
	Format media.AudioFormat
	IO     media.AudioIO
}

var (
	AudioConfigMLOWPCM = AudioConfig{Format: media.AudioFormatMLOW16kHz60ms, IO: media.AudioIOPCM}
	AudioConfigOpusPCM = AudioConfig{Format: media.AudioFormatOpus16kHz60ms, IO: media.AudioIOPCM}
)

func EncodedAudioConfig(format media.AudioFormat) AudioConfig {
	return AudioConfig{Format: format, IO: media.AudioIOEncoded}
}

func DefaultAudioConfig() AudioConfig {
	return AudioConfigMLOWPCM
}

func audioConfigFromNeutral(spec MediaAudioSpec) (AudioConfig, bool) {
	format, ok := audioFormatFromNeutral(spec.Format)
	if !ok {
		return AudioConfig{}, false
	}
	return AudioConfig{Format: format, IO: spec.IO}, true
}

type EncodedAudioFrame = MediaEncodedFrame
