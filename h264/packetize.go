package h264

import "iter"

const (
	packetizedAuRetainedBytes    = 128 * 1024
	packetizedAuRetainedPayloads = packetizedAuRetainedBytes/SingleNalMax + 1
)

type PacketizedAu struct {
	data []byte
	ends []int
}

func (p *PacketizedAu) Len() int {
	return len(p.ends)
}

func (p *PacketizedAu) IsEmpty() bool {
	return len(p.ends) == 0
}

func (p *PacketizedAu) Get(index int) ([]byte, bool) {
	if index < 0 || index >= len(p.ends) {
		return nil, false
	}
	end := p.ends[index]
	start := 0
	if index > 0 {
		start = p.ends[index-1]
	}
	if start > end || end > len(p.data) {
		return nil, false
	}
	return p.data[start:end], true
}

func (p *PacketizedAu) At(index int) []byte {
	b, _ := p.Get(index)
	return b
}

func (p *PacketizedAu) All() iter.Seq2[int, []byte] {
	return func(yield func(int, []byte) bool) {
		for i := range p.ends {
			if !yield(i, p.At(i)) {
				return
			}
		}
	}
}

func (p *PacketizedAu) Payloads() [][]byte {
	out := make([][]byte, len(p.ends))
	for i := range p.ends {
		out[i] = p.At(i)
	}
	return out
}

func (p *PacketizedAu) clear() {
	p.data = p.data[:0]
	p.ends = p.ends[:0]
}

func (p *PacketizedAu) releaseOutlierCapacity() {
	if len(p.data) <= packetizedAuRetainedBytes && cap(p.data) > packetizedAuRetainedBytes {
		d := make([]byte, len(p.data), packetizedAuRetainedBytes)
		copy(d, p.data)
		p.data = d
	}
	if len(p.ends) <= packetizedAuRetainedPayloads && cap(p.ends) > packetizedAuRetainedPayloads {
		e := make([]int, len(p.ends), packetizedAuRetainedPayloads)
		copy(e, p.ends)
		p.ends = e
	}
}

func (p *PacketizedAu) finishPayload() {
	p.ends = append(p.ends, len(p.data))
}

func PacketizeAu(au []byte, out *PacketizedAu) {
	packetizeAu(au, out, false)
}

func PacketizeAuKeepSEI(au []byte, out *PacketizedAu) {
	packetizeAu(au, out, true)
}

type stapState struct {
	start int
	f     byte
	nri   byte
	open  bool
}

func (s *stapState) flush(out *PacketizedAu) {
	if !s.open {
		return
	}
	out.data[s.start] = s.f | s.nri | NalTypeStapA
	out.finishPayload()
	*s = stapState{}
}

func packetizeAu(au []byte, out *PacketizedAu, keepSEI bool) {
	out.clear()
	seenVCL := false
	var stap stapState
	for nal := range SplitAnnexB(au) {
		unitType := NalUnitType(nal)
		if unitType == NalTypeAUD {
			continue
		}
		if !keepSEI && !seenVCL && unitType == NalTypeSEI {
			continue
		}
		if unitType >= 1 && unitType <= 5 {
			stap.flush(out)
			seenVCL = true
			if len(nal) <= SingleNalMax {
				out.data = append(out.data, nal...)
				out.finishPayload()
				continue
			}
			fragmentNal(nal, out)
			continue
		}
		stapCost := 2 + len(nal)
		var fits bool
		if stap.open {
			fits = len(out.data)-stap.start+stapCost <= SingleNalMax
		} else {
			fits = stapCost < SingleNalMax
		}
		if !fits {
			stap.flush(out)
			if stapCost >= SingleNalMax {
				if len(nal) <= SingleNalMax {
					out.data = append(out.data, nal...)
					out.finishPayload()
				} else {
					fragmentNal(nal, out)
				}
				continue
			}
		}
		if stap.open {
			stap.f |= nal[0] & 0x80
			stap.nri = max(stap.nri, nal[0]&0x60)
		} else {
			stap = stapState{start: len(out.data), f: nal[0] & 0x80, nri: nal[0] & 0x60, open: true}
			out.data = append(out.data, 0)
		}
		out.data = append(out.data, byte(len(nal)>>8), byte(len(nal)))
		out.data = append(out.data, nal...)
	}
	stap.flush(out)
	out.releaseOutlierCapacity()
}

func fragmentNal(nal []byte, out *PacketizedAu) {
	indicator := (nal[0] & 0xe0) | NalTypeFuA
	origType := nal[0] & 0x1f
	body := nal[1:]
	nFrags := (len(body) + fuaFragMax - 1) / fuaFragMax
	base, longer := len(body)/nFrags, len(body)%nFrags
	for i := range nFrags {
		size := base
		if i < longer {
			size++
		}
		chunk := body[:size]
		body = body[size:]
		fuHeader := origType
		if i == 0 {
			fuHeader |= 0x80
		}
		if i == nFrags-1 {
			fuHeader |= 0x40
		}
		out.data = append(out.data, indicator, fuHeader)
		out.data = append(out.data, chunk...)
		out.finishPayload()
	}
}
