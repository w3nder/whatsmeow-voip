package h264

import "math"

const maxReadyAus = 4

const (
	samePictureOffsetMs = 8
	ticksPerMs          = 90
)

type DepacketizerStats struct {
	AccessUnitsCompleted       uint32
	AccessUnitsWithoutMarker   uint32
	AccessUnitsEmpty           uint32
	AccessUnitsEvicted         uint32
	PacketsStaleTimestamp      uint32
	PacketsCompletedTimestamp  uint32
	AccessUnitsSharedTimestamp uint32
	FuDroppedSequenceGap       uint32
	FuDroppedTimestampBoundary uint32
	FuDroppedUnterminated      uint32
	FuOrphanFragments          uint32
	NalOversizeDropped         uint32
	PayloadUnusable            uint32
}

func inc(c *uint32) {
	if *c != ^uint32(0) {
		*c++
	}
}

type optOffset struct {
	ms    int16
	valid bool
}

type pictureKey struct {
	timestamp  uint32
	offset     optOffset
	baseOffset optOffset
	minAdvance int32
	lastSeq    uint16
}

type pictureOrder uint8

const (
	orderSame pictureOrder = iota
	orderLater
	orderLaterShared
	orderEarlier
)

func startPicture(timestamp uint32, offset optOffset, seq uint16) pictureKey {
	return pictureKey{timestamp: timestamp, offset: offset, baseOffset: offset, lastSeq: seq}
}

func (k pictureKey) nextOnTimestamp(offset optOffset, seq uint16) pictureKey {
	n := k
	n.offset = offset
	adv := k.advance()
	if adv < math.MaxInt32 {
		adv++
	}
	n.minAdvance = adv
	n.lastSeq = seq
	return n
}

func (k pictureKey) advance() int32 {
	var byOffset int32
	if k.offset.valid && k.baseOffset.valid {
		byOffset = (int32(k.offset.ms) - int32(k.baseOffset.ms)) * ticksPerMs
	}
	return max(byOffset, k.minAdvance)
}

func (k pictureKey) outputTimestamp() uint32 {
	return k.timestamp + uint32(k.advance())
}

func (k pictureKey) order(timestamp uint32, offset optOffset) pictureOrder {
	if timestamp != k.timestamp {
		if int32(timestamp-k.timestamp) > 0 {
			return orderLater
		}
		return orderEarlier
	}
	if !k.offset.valid || !offset.valid {
		return orderSame
	}
	delta := int32(offset.ms) - int32(k.offset.ms)
	switch {
	case delta <= samePictureOffsetMs && delta >= -samePictureOffsetMs:
		return orderSame
	case delta > 0:
		return orderLaterShared
	default:
		return orderEarlier
	}
}

type fuDrop uint8

const (
	fuDropSequenceGap fuDrop = iota
	fuDropTimestampBoundary
	fuDropUnterminated
	fuDropOversize
)

type readyAu struct {
	timestamp uint32
	data      []byte
}

type Depacketizer struct {
	auBuf                []byte
	fuBuf                []byte
	fuActive             bool
	fuNextSeq            uint16
	auPicture            pictureKey
	hasAuPicture         bool
	lastCompleted        pictureKey
	hasLastCompleted     bool
	lastPacketPicture    uint32
	hasLastPacketPicture bool
	ready                []readyAu
	stats                DepacketizerStats
}

func (d *Depacketizer) Reset() {
	d.auBuf = d.auBuf[:0]
	d.fuBuf = d.fuBuf[:0]
	d.fuActive = false
	d.hasAuPicture = false
	d.hasLastCompleted = false
	d.hasLastPacketPicture = false
	clear(d.ready)
	d.ready = d.ready[:0]
}

func (d *Depacketizer) HoldsPartial() bool {
	return len(d.auBuf) > 0 || d.fuActive || len(d.ready) > 0
}

func (d *Depacketizer) TakeStats() DepacketizerStats {
	s := d.stats
	d.stats = DepacketizerStats{}
	return s
}

func (d *Depacketizer) queueReady(timestamp uint32, au []byte) {
	if len(d.ready) >= maxReadyAus {
		d.ready[0] = readyAu{}
		d.ready = d.ready[1:]
		inc(&d.stats.AccessUnitsEvicted)
	}
	d.ready = append(d.ready, readyAu{timestamp: timestamp, data: au})
}

func (d *Depacketizer) LastPacketTimestamp() (uint32, bool) {
	return d.lastPacketPicture, d.hasLastPacketPicture
}

func (d *Depacketizer) PopReady() (uint32, []byte, bool) {
	if len(d.ready) == 0 {
		return 0, nil, false
	}
	next := d.ready[0]
	d.ready[0] = readyAu{}
	d.ready = d.ready[1:]
	inc(&d.stats.AccessUnitsCompleted)
	return next.timestamp, next.data, true
}

func (d *Depacketizer) dropPartialFu(reason fuDrop) {
	if d.fuActive {
		switch reason {
		case fuDropSequenceGap:
			inc(&d.stats.FuDroppedSequenceGap)
		case fuDropTimestampBoundary:
			inc(&d.stats.FuDroppedTimestampBoundary)
		case fuDropUnterminated:
			inc(&d.stats.FuDroppedUnterminated)
		case fuDropOversize:
			inc(&d.stats.NalOversizeDropped)
		}
	}
	d.fuBuf = d.fuBuf[:0]
	d.fuActive = false
}

func (d *Depacketizer) appendNal(nal []byte) {
	if len(nal) == 0 {
		return
	}
	if len(d.auBuf)+len(startCode)+len(nal) > MaxAuBytes {
		inc(&d.stats.NalOversizeDropped)
		return
	}
	d.auBuf = append(d.auBuf, startCode[:]...)
	d.auBuf = append(d.auBuf, nal...)
}

func (d *Depacketizer) takeAuBuf() []byte {
	au := d.auBuf
	d.auBuf = nil
	return au
}

func (d *Depacketizer) Push(seq uint16, timestamp uint32, payload []byte, marker bool) (uint32, []byte, bool) {
	return d.push(seq, timestamp, optOffset{}, payload, marker)
}

func (d *Depacketizer) PushWithTimeOffset(seq uint16, timestamp uint32, offsetMs int16, hasOffset bool, payload []byte, marker bool) (uint32, []byte, bool) {
	return d.push(seq, timestamp, optOffset{ms: offsetMs, valid: hasOffset}, payload, marker)
}

func (d *Depacketizer) push(seq uint16, timestamp uint32, offset optOffset, payload []byte, marker bool) (uint32, []byte, bool) {
	d.hasLastPacketPicture = false
	payloadType := NalUnitType(payload)
	fuFragment := payloadType == NalTypeFuA && len(payload) > 1 && payload[1]&0x80 == 0
	continuesFu := fuFragment && d.fuActive && seq == d.fuNextSeq
	laterSlice := false
	switch {
	case isSliceType(payloadType):
		laterSlice = isLaterSlice(payload)
	case payloadType == NalTypeStapA:
		laterSlice = stapOnlyLaterSlices(payload)
	case payloadType == NalTypeFuA && len(payload) > 1 && payload[1]&0x80 != 0:
		laterSlice = isSliceType(payload[1]&0x1f) && isLaterSlice(payload[1:])
	}
	if d.hasAuPicture {
		cur := &d.auPicture
		if d.hasLastCompleted && d.lastCompleted.timestamp == cur.timestamp && timestamp == cur.timestamp && int16(seq-d.lastCompleted.lastSeq) <= 0 {
			inc(&d.stats.PacketsCompletedTimestamp)
			return d.PopReady()
		}
		order := cur.order(timestamp, offset)
		if timestamp == cur.timestamp && (continuesFu || (laterSlice && seq == cur.lastSeq+1)) {
			order = orderSame
		}
		switch {
		case order == orderSame:
			if int16(seq-cur.lastSeq) > 0 {
				cur.lastSeq = seq
			}
		case order == orderLater || (order == orderLaterShared && int16(seq-cur.lastSeq) > 0):
			prev := *cur
			var next pictureKey
			if order == orderLater {
				next = startPicture(timestamp, offset, seq)
			} else {
				inc(&d.stats.AccessUnitsSharedTimestamp)
				next = prev.nextOnTimestamp(offset, seq)
			}
			d.dropPartialFu(fuDropTimestampBoundary)
			if len(d.auBuf) == 0 {
				inc(&d.stats.AccessUnitsEmpty)
			} else {
				inc(&d.stats.AccessUnitsWithoutMarker)
				d.queueReady(prev.outputTimestamp(), d.takeAuBuf())
			}
			d.lastCompleted = prev
			d.hasLastCompleted = true
			d.auPicture = next
		default:
			inc(&d.stats.PacketsStaleTimestamp)
			return d.PopReady()
		}
	} else {
		var next pictureKey
		if !d.hasLastCompleted {
			next = startPicture(timestamp, offset, seq)
		} else {
			completed := d.lastCompleted
			order := completed.order(timestamp, offset)
			switch {
			case order == orderLater:
				next = startPicture(timestamp, offset, seq)
			case int16(seq-completed.lastSeq) > 0 && (order == orderLaterShared || (order == orderSame && timestamp == completed.timestamp && !laterSlice && !fuFragment)):
				inc(&d.stats.AccessUnitsSharedTimestamp)
				next = completed.nextOnTimestamp(offset, seq)
			default:
				if order == orderSame {
					inc(&d.stats.PacketsCompletedTimestamp)
				} else {
					inc(&d.stats.PacketsStaleTimestamp)
				}
				return d.PopReady()
			}
		}
		d.auPicture = next
		d.hasAuPicture = true
	}
	d.lastPacketPicture = d.auPicture.outputTimestamp()
	d.hasLastPacketPicture = true
	switch {
	case payloadType == NalTypeStapA:
		d.dropPartialFu(fuDropUnterminated)
		rest := payload[1:]
		appended := false
		malformed := false
		for len(rest) >= 2 {
			n := int(rest[0])<<8 | int(rest[1])
			rest = rest[2:]
			if n == 0 || n > len(rest) {
				malformed = true
				break
			}
			d.appendNal(rest[:n])
			appended = true
			rest = rest[n:]
		}
		if malformed || !appended || len(rest) > 0 {
			inc(&d.stats.PayloadUnusable)
		}
	case payloadType == NalTypeFuA && len(payload) >= 2:
		fuHeader := payload[1]
		start := fuHeader&0x80 != 0
		end := fuHeader&0x40 != 0
		if start {
			d.dropPartialFu(fuDropUnterminated)
			d.fuActive = true
			d.fuBuf = append(d.fuBuf, (payload[0]&0xe0)|(fuHeader&0x1f))
		} else if d.fuActive && seq != d.fuNextSeq {
			d.dropPartialFu(fuDropSequenceGap)
		}
		if d.fuActive {
			d.fuNextSeq = seq + 1
			if len(d.fuBuf)+len(payload) > MaxAuBytes {
				d.dropPartialFu(fuDropOversize)
			} else {
				d.fuBuf = append(d.fuBuf, payload[2:]...)
				if end {
					d.fuActive = false
					d.appendNal(d.fuBuf)
					d.fuBuf = d.fuBuf[:0]
				}
			}
		} else {
			inc(&d.stats.FuOrphanFragments)
		}
	case payloadType >= 1 && payloadType <= 23:
		d.dropPartialFu(fuDropUnterminated)
		d.appendNal(payload)
	default:
		inc(&d.stats.PayloadUnusable)
	}
	if marker && len(d.auBuf) > 0 {
		d.dropPartialFu(fuDropUnterminated)
		completed := startPicture(timestamp, offset, seq)
		if d.hasAuPicture {
			completed = d.auPicture
			d.hasAuPicture = false
		}
		d.lastCompleted = completed
		d.hasLastCompleted = true
		d.queueReady(completed.outputTimestamp(), d.takeAuBuf())
	}
	return d.PopReady()
}
