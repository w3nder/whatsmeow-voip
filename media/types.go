package media

type VideoFECConfig struct {
	Enabled         bool
	CleanGroup      uint8
	LossyGroup      uint8
	LossThreshold   uint8
	CleanInterleave uint8
	LossyInterleave uint8
}

func DefaultVideoFECConfig() VideoFECConfig {
	return VideoFECConfig{
		Enabled:         true,
		CleanGroup:      8,
		LossyGroup:      4,
		LossThreshold:   5,
		CleanInterleave: 2,
		LossyInterleave: 3,
	}
}

func DisabledVideoFECConfig() VideoFECConfig {
	c := DefaultVideoFECConfig()
	c.Enabled = false
	return c
}

type RTCPReportBlock struct {
	SSRC                       uint32
	FractionLost               uint8
	CumulativeLost             int32
	ExtendedHighestSequence    uint32
	Jitter                     uint32
	LastSenderReport           uint32
	DelaySinceLastSenderReport uint32
	ProfileExtension           []byte
}

type RTCPFeedback struct {
	PacketType uint8
	Fmt        uint8
	SenderSSRC uint32
	MediaSSRC  uint32
	FCI        []byte
}
