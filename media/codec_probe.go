package media

import "github.com/w3nder/whatsmeow-voip/opuspkt"

const agreeingPacketsToSwitch uint8 = 3

type InboundCodecProbe struct {
	agreeing uint8
	decided  bool
}

func (p *InboundCodecProbe) Observe(payload []byte, active AudioCodec, frameSpan uint32, hasFrameSpan bool, clockRate, negotiatedStep uint32) (AudioCodec, bool) {
	if p.decided || active != AudioCodecMLOW {
		return 0, false
	}
	if !hasFrameSpan {
		return 0, false
	}
	if frameSpan != negotiatedStep {
		p.agreeing = 0
		return 0, false
	}
	agrees := false
	if shape, ok := opuspkt.ParseShape(payload); ok {
		if declared, ok := shape.TotalSamples(clockRate); ok && declared == frameSpan {
			agrees = true
		}
	}
	if !agrees {
		p.agreeing = 0
		return 0, false
	}
	if p.agreeing < 0xff {
		p.agreeing++
	}
	if p.agreeing < agreeingPacketsToSwitch {
		return 0, false
	}
	p.decided = true
	return AudioCodecOpus, true
}

func (p *InboundCodecProbe) StreamRestarted() {
	p.agreeing = 0
}
