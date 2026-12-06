package h264

type AnnexBAuSplitter struct {
	buf             []byte
	scanPos         int
	seenAud         bool
	bufHasVCL       bool
	pendingSEIStart int
	hasPendingSEI   bool
}

func (s *AnnexBAuSplitter) dropRunaway() {
	s.buf = s.buf[:0]
	s.scanPos = 0
	s.seenAud = false
	s.bufHasVCL = false
	s.hasPendingSEI = false
}

func (s *AnnexBAuSplitter) Push(data []byte, out [][]byte) [][]byte {
	s.buf = append(s.buf, data...)
	for {
		scBegin, scEnd, ok := findStartCode(s.buf, s.scanPos)
		if !ok {
			if len(s.buf) > MaxAuBytes {
				s.dropRunaway()
			}
			s.scanPos = max(len(s.buf)-3, 0)
			break
		}
		if scEnd >= len(s.buf) {
			s.scanPos = scBegin
			if len(s.buf) > MaxAuBytes {
				s.dropRunaway()
			}
			break
		}
		unitType := s.buf[scEnd] & 0x1f
		if unitType == NalTypeAUD {
			s.seenAud = true
		}
		isVCL := unitType >= 1 && unitType <= 5
		nalEnd := len(s.buf)
		if next, _, ok := findStartCode(s.buf, scEnd); ok {
			nalEnd = next
		}
		picture, pictureOK := uint32(1), true
		if unitType == 1 || unitType == 2 || unitType == 5 {
			picture, pictureOK = firstMbInSlice(s.buf[scEnd:nalEnd])
		}
		if isVCL && !pictureOK && nalEnd == len(s.buf) {
			s.scanPos = scBegin
			if len(s.buf) > MaxAuBytes {
				s.dropRunaway()
			}
			break
		}
		newPicture := pictureOK && picture == 0
		audlessCut := !s.seenAud && ((unitType == NalTypeSPS && s.bufHasVCL) || (isVCL && s.bufHasVCL && newPicture))
		seiHandoff := s.hasPendingSEI && s.pendingSEIStart > 0 && audlessCut
		cutsHere := scBegin > 0 && (unitType == NalTypeAUD || audlessCut)
		if cutsHere {
			at := scBegin
			if seiHandoff {
				at = s.pendingSEIStart
			}
			rest := append([]byte(nil), s.buf[at:]...)
			au := s.buf[:at:at]
			s.buf = rest
			out = append(out, au)
			s.bufHasVCL = false
			s.hasPendingSEI = false
			if seiHandoff {
				s.scanPos = max(nalEnd-at-3, 0)
			} else {
				s.scanPos = 0
			}
		} else {
			s.scanPos = scEnd
		}
		if isVCL {
			s.bufHasVCL = true
			s.hasPendingSEI = false
		} else if unitType == NalTypeSEI && !s.hasPendingSEI {
			s.pendingSEIStart = scBegin
			s.hasPendingSEI = true
		}
		if len(s.buf) > MaxAuBytes {
			s.dropRunaway()
		}
	}
	return out
}

func (s *AnnexBAuSplitter) Finish() ([]byte, bool) {
	s.scanPos = 0
	s.seenAud = false
	s.bufHasVCL = false
	s.hasPendingSEI = false
	if len(s.buf) == 0 {
		return nil, false
	}
	au := s.buf
	s.buf = nil
	return au, true
}
