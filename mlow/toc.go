package mlow

type Toc struct {
	StdOpus    bool
	Sid        bool
	Vad        bool
	SampleRate int
	FrameMs    int
	Fec        bool
	Active     bool
	LowRate    bool
	Stereo     bool
}

func celtEscapeFrameMs(b byte) int {
	return [4]int{3, 5, 10, 20}[(b>>2)&3]
}

func ParseToc(b byte) Toc {
	if b&0xC0 == 0xC0 {
		return Toc{
			StdOpus:    true,
			SampleRate: 16000,
			FrameMs:    celtEscapeFrameMs(b),
		}
	}
	bit1 := (b>>1)&1 != 0
	vad := (b>>6)&1 != 0
	sampleRate := 16000
	if b&0x20 != 0 {
		sampleRate = 32000
	}
	return Toc{
		Sid:        b>>7 != 0,
		Vad:        vad,
		SampleRate: sampleRate,
		FrameMs:    [4]int{10, 20, 60, 120}[(b>>3)&3],
		Fec:        vad && bit1,
		Active:     vad || bit1,
		LowRate:    (b>>2)&1 != 0,
		Stereo:     b&1 != 0,
	}
}
