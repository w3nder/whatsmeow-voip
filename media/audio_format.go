package media

type AudioCodec uint8

const (
	AudioCodecMLOW AudioCodec = iota
	AudioCodecOpus
)

func (c AudioCodec) String() string {
	switch c {
	case AudioCodecMLOW:
		return "Mlow"
	case AudioCodecOpus:
		return "Opus"
	default:
		return "Unknown"
	}
}

type AudioRTPProfile uint8

const (
	AudioRTPProfileMLOW AudioRTPProfile = iota
	AudioRTPProfileStandardOpus
)

func (p AudioRTPProfile) String() string {
	switch p {
	case AudioRTPProfileMLOW:
		return "Mlow"
	case AudioRTPProfileStandardOpus:
		return "StandardOpus"
	default:
		return "Unknown"
	}
}

type AudioIO uint8

const (
	AudioIOPCM AudioIO = iota
	AudioIOEncoded
)

const (
	RTPPayloadTypeOpus          uint8 = 111
	RTPPayloadTypeWhatsAppAudio uint8 = 120
	RTPPayloadTypeMLOW          uint8 = RTPPayloadTypeWhatsAppAudio
	RTPPayloadTypeMLOWRed       uint8 = 121
	RTPPayloadTypeMLOWSeparate  uint8 = 122
)

type AudioFormat struct {
	Codec            AudioCodec
	RTPProfile       AudioRTPProfile
	SignalingRate    uint32
	SampleRate       uint32
	Channels         uint8
	SamplesPerFrame  uint32
	RTPClockRate     uint32
	RTPTimestampStep uint32
	RTPPayloadType   uint8
}

var (
	AudioFormatMLOW16kHz60ms = AudioFormat{
		Codec:            AudioCodecMLOW,
		RTPProfile:       AudioRTPProfileMLOW,
		SignalingRate:    16_000,
		SampleRate:       16_000,
		Channels:         1,
		SamplesPerFrame:  960,
		RTPClockRate:     16_000,
		RTPTimestampStep: 960,
		RTPPayloadType:   RTPPayloadTypeMLOW,
	}
	AudioFormatOpusMLOW16kHz60ms = AudioFormat{
		Codec:            AudioCodecOpus,
		RTPProfile:       AudioRTPProfileMLOW,
		SignalingRate:    16_000,
		SampleRate:       16_000,
		Channels:         1,
		SamplesPerFrame:  960,
		RTPClockRate:     16_000,
		RTPTimestampStep: 960,
		RTPPayloadType:   RTPPayloadTypeMLOW,
	}
	AudioFormatOpus16kHz60ms = AudioFormat{
		Codec:            AudioCodecOpus,
		RTPProfile:       AudioRTPProfileStandardOpus,
		SignalingRate:    16_000,
		SampleRate:       16_000,
		Channels:         1,
		SamplesPerFrame:  960,
		RTPClockRate:     16_000,
		RTPTimestampStep: 960,
		RTPPayloadType:   RTPPayloadTypeWhatsAppAudio,
	}
	AudioFormatOpusRFC7587_16kHz60ms = AudioFormat{
		Codec:            AudioCodecOpus,
		RTPProfile:       AudioRTPProfileStandardOpus,
		SignalingRate:    16_000,
		SampleRate:       16_000,
		Channels:         1,
		SamplesPerFrame:  960,
		RTPClockRate:     48_000,
		RTPTimestampStep: 2_880,
		RTPPayloadType:   RTPPayloadTypeOpus,
	}
	AudioFormatOpusRFC7587_48kHz60ms = AudioFormat{
		Codec:            AudioCodecOpus,
		RTPProfile:       AudioRTPProfileStandardOpus,
		SignalingRate:    16_000,
		SampleRate:       48_000,
		Channels:         1,
		SamplesPerFrame:  2_880,
		RTPClockRate:     48_000,
		RTPTimestampStep: 2_880,
		RTPPayloadType:   RTPPayloadTypeOpus,
	}
)

func (f AudioFormat) AcceptsRTPPayloadType(payloadType uint8) bool {
	return payloadType == f.RTPPayloadType ||
		f.RTPProfile == AudioRTPProfileMLOW &&
			(payloadType == RTPPayloadTypeMLOWRed || payloadType == RTPPayloadTypeMLOWSeparate)
}

func (f AudioFormat) SiblingFor(codec AudioCodec) (AudioFormat, bool) {
	var candidate AudioFormat
	switch codec {
	case AudioCodecMLOW:
		candidate = AudioFormatMLOW16kHz60ms
	case AudioCodecOpus:
		candidate = AudioFormatOpus16kHz60ms
	default:
		return AudioFormat{}, false
	}
	sameTiming := candidate.RTPPayloadType == f.RTPPayloadType &&
		candidate.RTPClockRate == f.RTPClockRate &&
		candidate.RTPTimestampStep == f.RTPTimestampStep &&
		candidate.SamplesPerFrame == f.SamplesPerFrame &&
		candidate.SampleRate == f.SampleRate &&
		candidate.Channels == f.Channels &&
		candidate.SignalingRate == f.SignalingRate
	if !sameTiming {
		return AudioFormat{}, false
	}
	return candidate, true
}

func (f AudioFormat) IsValid() bool {
	return f.SignalingRate != 0 &&
		f.SampleRate != 0 &&
		f.Channels != 0 &&
		f.SamplesPerFrame != 0 &&
		f.RTPClockRate != 0 &&
		f.RTPTimestampStep != 0 &&
		f.RTPPayloadType <= 127
}

func IsMLOWEmbeddedOpus(payload []byte) bool {
	return len(payload) > 0 && payload[0]&0xC0 == 0xC0
}
