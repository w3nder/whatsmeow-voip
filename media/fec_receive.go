package media

import (
	"encoding/binary"
	"sort"
)

const (
	HoldMS      uint64 = 100
	holdMax            = 128
	recentMax          = 256
	pendingMax         = 32
	restartJump int16  = 1000
)

type InboundFECStats struct {
	RepairsReceived     uint32
	PacketsRecovered    uint32
	ParityMatched       uint32
	ParityMismatched    uint32
	RepairsInsufficient uint32
	RepairsLate         uint32
	RecoveredRejected   uint32
	GapsSkipped         uint32
	PacketsSkipped      uint32
	PacketsLate         uint32
}

type Released struct {
	Packet  []byte
	Rebuilt bool
}

type heldPacket struct {
	sequence uint16
	packet   []byte
	rebuilt  bool
	since    uint64
}

type recentPacket struct {
	sequence uint16
	packet   []byte
}

type pendingRepair struct {
	since   uint64
	payload []byte
}

type InboundFEC struct {
	expected    uint16
	hasExpected bool
	held        []heldPacket
	recent      []recentPacket
	pending     []pendingRepair
	stats       InboundFECStats
}

func seqDistance(from, to uint16) int16 {
	return int16(to - from)
}

type fecAttempt uint8

const (
	attemptDone fecAttempt = iota
	attemptShort
)

func (f *InboundFEC) Reset() {
	stats := f.stats
	*f = InboundFEC{}
	f.stats = stats
}

func (f *InboundFEC) TakeStats() InboundFECStats {
	stats := f.stats
	f.stats = InboundFECStats{}
	return stats
}

func (f *InboundFEC) Deadline() (uint64, bool) {
	if len(f.held) == 0 {
		return 0, false
	}
	since := f.held[0].since
	for _, h := range f.held[1:] {
		if h.since < since {
			since = h.since
		}
	}
	return saturatingAddU64(since, HoldMS), true
}

func (f *InboundFEC) Poll(now uint64) []Released {
	var ready []Released
	f.expire(now, &ready)
	return ready
}

func (f *InboundFEC) Arrive(now uint64, sequence uint16, packet []byte) []Released {
	var ready []Released
	f.place(now, sequence, packet, false, &ready)
	f.retryPending(now, &ready)
	f.expire(now, &ready)
	return ready
}

func (f *InboundFEC) Repair(now uint64, ssrc uint32, payload []byte) []Released {
	var ready []Released
	if header, _, ok := ParseFECHeader(payload); ok && header.ProtectedSSRC == ssrc {
		f.stats.RepairsReceived = saturatingAddU32(f.stats.RepairsReceived, 1)
		if f.attempt(now, payload, true, &ready) == attemptShort {
			if len(f.pending) == pendingMax {
				f.pending = f.pending[1:]
				f.stats.RepairsInsufficient = saturatingAddU32(f.stats.RepairsInsufficient, 1)
			}
			f.pending = append(f.pending, pendingRepair{since: now, payload: append([]byte(nil), payload...)})
		}
		f.retryPending(now, &ready)
	}
	f.expire(now, &ready)
	return ready
}

func (f *InboundFEC) place(now uint64, sequence uint16, packet []byte, rebuilt bool, ready *[]Released) {
	f.remember(sequence, packet)
	if !f.hasExpected {
		f.expected = sequence + 1
		f.hasExpected = true
		*ready = append(*ready, Released{Packet: packet, Rebuilt: rebuilt})
		return
	}
	expected := f.expected
	ahead := seqDistance(expected, sequence)
	switch {
	case ahead == 0:
		*ready = append(*ready, Released{Packet: packet, Rebuilt: rebuilt})
		f.expected = sequence + 1
		f.drain(ready)
	case ahead < 0:
		f.stats.PacketsLate = saturatingAddU32(f.stats.PacketsLate, 1)
	case ahead >= restartJump:
		f.stats.GapsSkipped = saturatingAddU32(f.stats.GapsSkipped, 1)
		skipped := uint32(ahead)
		heldCount := uint32(len(f.held))
		if heldCount >= skipped {
			skipped = 0
		} else {
			skipped -= heldCount
		}
		f.stats.PacketsSkipped = saturatingAddU32(f.stats.PacketsSkipped, skipped)
		for _, h := range f.held {
			*ready = append(*ready, Released{Packet: h.packet, Rebuilt: h.rebuilt})
		}
		f.held = f.held[:0]
		*ready = append(*ready, Released{Packet: packet, Rebuilt: rebuilt})
		f.expected = sequence + 1
	default:
		at := sort.Search(len(f.held), func(i int) bool {
			return seqDistance(expected, f.held[i].sequence) >= ahead
		})
		if at < len(f.held) && f.held[at].sequence == sequence {
			f.stats.PacketsLate = saturatingAddU32(f.stats.PacketsLate, 1)
			return
		}
		f.held = append(f.held, heldPacket{})
		copy(f.held[at+1:], f.held[at:])
		f.held[at] = heldPacket{sequence: sequence, packet: packet, rebuilt: rebuilt, since: now}
	}
}

func (f *InboundFEC) findRecent(sequence uint16) ([]byte, bool) {
	for _, r := range f.recent {
		if r.sequence == sequence {
			return r.packet, true
		}
	}
	return nil, false
}

func (f *InboundFEC) attempt(now uint64, payload []byte, first bool, ready *[]Released) fecAttempt {
	header, _, ok := ParseFECHeader(payload)
	if !ok {
		return attemptDone
	}
	var group [][]byte
	var missing []uint16
	for _, sequence := range header.Protected() {
		if packet, ok := f.findRecent(sequence); ok {
			group = append(group, packet)
		} else {
			missing = append(missing, sequence)
		}
	}
	expected, hasExpected := f.expected, f.hasExpected
	wanted := func(sequence uint16) bool {
		return hasExpected && seqDistance(expected, sequence) >= 0
	}
	switch len(missing) {
	case 0:
		if first {
			matched := false
			if len(group) > 0 {
				if rebuilt, ok := RecoverPacket(payload, group[1:]); ok && string(rebuilt) == string(group[0]) {
					matched = true
				}
			}
			if matched {
				f.stats.ParityMatched = saturatingAddU32(f.stats.ParityMatched, 1)
			} else {
				f.stats.ParityMismatched = saturatingAddU32(f.stats.ParityMismatched, 1)
			}
		}
		return attemptDone
	case 1:
		lost := missing[0]
		if !wanted(lost) {
			f.stats.RepairsLate = saturatingAddU32(f.stats.RepairsLate, 1)
			return attemptDone
		}
		rebuilt, ok := RecoverPacket(payload, group)
		if ok && plausibleRebuilt(rebuilt, lost, header.ProtectedSSRC) {
			f.stats.PacketsRecovered = saturatingAddU32(f.stats.PacketsRecovered, 1)
			f.place(now, lost, rebuilt, true, ready)
		} else {
			f.stats.RecoveredRejected = saturatingAddU32(f.stats.RecoveredRejected, 1)
		}
		return attemptDone
	default:
		for _, sequence := range missing {
			if wanted(sequence) {
				return attemptShort
			}
		}
		f.stats.RepairsLate = saturatingAddU32(f.stats.RepairsLate, 1)
		return attemptDone
	}
}

func (f *InboundFEC) retryPending(now uint64, ready *[]Released) {
	for {
		recovered := f.stats.PacketsRecovered
		index := 0
		for index < len(f.pending) {
			payload := f.pending[index].payload
			if f.attempt(now, payload, false, ready) == attemptShort {
				index++
			} else {
				f.pending = append(f.pending[:index], f.pending[index+1:]...)
			}
		}
		if f.stats.PacketsRecovered == recovered {
			break
		}
	}
}

func (f *InboundFEC) remember(sequence uint16, packet []byte) {
	if _, ok := f.findRecent(sequence); ok {
		return
	}
	if len(f.recent) == recentMax {
		f.recent = f.recent[1:]
	}
	f.recent = append(f.recent, recentPacket{sequence: sequence, packet: append([]byte(nil), packet...)})
}

func (f *InboundFEC) drain(ready *[]Released) {
	for f.hasExpected && len(f.held) > 0 && f.held[0].sequence == f.expected {
		h := f.held[0]
		f.held = f.held[1:]
		*ready = append(*ready, Released{Packet: h.packet, Rebuilt: h.rebuilt})
		f.expected++
	}
}

func (f *InboundFEC) expire(now uint64, ready *[]Released) {
	for {
		deadline, ok := f.Deadline()
		if !ok || !f.hasExpected || len(f.held) == 0 {
			break
		}
		first := f.held[0].sequence
		if now < deadline && len(f.held) <= holdMax {
			break
		}
		skipped := max(seqDistance(f.expected, first), 0)
		f.stats.GapsSkipped = saturatingAddU32(f.stats.GapsSkipped, 1)
		f.stats.PacketsSkipped = saturatingAddU32(f.stats.PacketsSkipped, uint32(skipped))
		f.expected = first
		f.drain(ready)
	}
	for len(f.pending) > 0 && saturatingSubU64(now, f.pending[0].since) >= HoldMS {
		f.pending = f.pending[1:]
		f.stats.RepairsInsufficient = saturatingAddU32(f.stats.RepairsInsufficient, 1)
	}
}

func plausibleRebuilt(packet []byte, sequence uint16, ssrc uint32) bool {
	if len(packet) <= 12 ||
		packet[0]>>6 != 2 ||
		packet[1]&0x7f != RTPPayloadTypeH264 ||
		binary.BigEndian.Uint16(packet[2:]) != sequence ||
		binary.BigEndian.Uint32(packet[8:]) != ssrc {
		return false
	}
	header, ok := RTPHeaderByteLength(packet)
	return ok && header < len(packet)
}
