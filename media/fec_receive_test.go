package media

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"testing"
)

const recvSSRC uint32 = 0x1234_5678

func recvPacket(sequence uint16, body []byte) []byte {
	packet := []byte{0x80, RTPPayloadTypeH264}
	packet = binary.BigEndian.AppendUint16(packet, sequence)
	packet = binary.BigEndian.AppendUint32(packet, 9000)
	packet = binary.BigEndian.AppendUint32(packet, recvSSRC)
	return append(packet, body...)
}

func releasedSequences(released []Released) []uint16 {
	out := []uint16{}
	for _, r := range released {
		out = append(out, binary.BigEndian.Uint16(r.Packet[2:]))
	}
	return out
}

func repairOf(t *testing.T, packets [][]byte) []byte {
	t.Helper()
	payload, ok := EncodeFECPayload(packets)
	if !ok {
		t.Fatal("encode")
	}
	return payload
}

func expectSeqs(t *testing.T, released []Released, want ...uint16) {
	t.Helper()
	if want == nil {
		want = []uint16{}
	}
	if got := releasedSequences(released); !reflect.DeepEqual(got, want) {
		t.Fatalf("released %v want %v", got, want)
	}
}

func TestInOrderPacketsPassStraightThrough(t *testing.T) {
	var fec InboundFEC
	for sequence := uint16(10); sequence < 15; sequence++ {
		expectSeqs(t, fec.Arrive(0, sequence, recvPacket(sequence, []byte{1, 2, 3})), sequence)
	}
}

func TestAGapHoldsUntilTheRepairRebuildsIt(t *testing.T) {
	var packets [][]byte
	for s := uint16(100); s < 104; s++ {
		packets = append(packets, recvPacket(s, []byte{byte(s), 7, 7, byte(s)}))
	}
	repair := repairOf(t, packets)
	var fec InboundFEC
	expectSeqs(t, fec.Arrive(0, 100, packets[0]), 100)
	expectSeqs(t, fec.Arrive(5, 102, packets[2]))
	expectSeqs(t, fec.Arrive(10, 103, packets[3]))
	ready := fec.Repair(20, recvSSRC, repair)
	expectSeqs(t, ready, 101, 102, 103)
	if !bytes.Equal(ready[0].Packet, packets[1]) || !ready[0].Rebuilt || ready[1].Rebuilt {
		t.Fatal("rebuilt")
	}
	if fec.TakeStats().PacketsRecovered != 1 {
		t.Fatal("recovered")
	}
}

func TestAnUnfilledGapIsSkippedAfterTheHold(t *testing.T) {
	var fec InboundFEC
	fec.Arrive(0, 1, recvPacket(1, []byte{1}))
	expectSeqs(t, fec.Arrive(10, 3, recvPacket(3, []byte{3})))
	expectSeqs(t, fec.Arrive(50, 4, recvPacket(4, []byte{4})))
	expectSeqs(t, fec.Arrive(10+HoldMS, 5, recvPacket(5, []byte{5})), 3, 4, 5)
	stats := fec.TakeStats()
	if stats.GapsSkipped != 1 || stats.PacketsSkipped != 1 {
		t.Fatal(stats)
	}
}

func TestACompleteGroupChecksParity(t *testing.T) {
	var packets [][]byte
	for s := uint16(7); s < 10; s++ {
		packets = append(packets, recvPacket(s, bytes.Repeat([]byte{byte(s)}, 5)))
	}
	repair := repairOf(t, packets)
	var fec InboundFEC
	for i, p := range packets {
		fec.Arrive(0, 7+uint16(i), p)
	}
	expectSeqs(t, fec.Repair(1, recvSSRC, repair))
	if fec.TakeStats().ParityMatched != 1 {
		t.Fatal("parity")
	}
}

func TestALatePacketFillsTheGapWithoutARepair(t *testing.T) {
	var fec InboundFEC
	fec.Arrive(0, 65534, recvPacket(65534, []byte{1}))
	expectSeqs(t, fec.Arrive(1, 0, recvPacket(0, []byte{3})))
	expectSeqs(t, fec.Arrive(2, 65535, recvPacket(65535, []byte{2})), 65535, 0)
}

func TestAnOriginalArrivingAfterItsRebuildIsDropped(t *testing.T) {
	var packets [][]byte
	for s := uint16(100); s < 103; s++ {
		packets = append(packets, recvPacket(s, bytes.Repeat([]byte{byte(s)}, 4)))
	}
	var fec InboundFEC
	fec.Arrive(0, 100, packets[0])
	fec.Arrive(1, 102, packets[2])
	expectSeqs(t, fec.Repair(2, recvSSRC, repairOf(t, packets)), 101, 102)
	expectSeqs(t, fec.Arrive(3, 101, packets[1]))
	expectSeqs(t, fec.Arrive(4, 100, packets[0]))
	if fec.TakeStats().PacketsLate != 2 {
		t.Fatal("late")
	}
}

func TestARestartedStreamCountsWhatItSkipped(t *testing.T) {
	var fec InboundFEC
	fec.Arrive(0, 1, recvPacket(1, []byte{1}))
	expectSeqs(t, fec.Arrive(1, 3, recvPacket(3, []byte{3})))
	jump := 3 + uint16(restartJump)
	expectSeqs(t, fec.Arrive(2, jump, recvPacket(jump, []byte{9})), 3, jump)
	stats := fec.TakeStats()
	if stats.GapsSkipped != 1 || stats.PacketsSkipped != uint32(jump)-2-1 {
		t.Fatal(stats)
	}
}

func TestAHeldPacketIsReleasedByTheTimer(t *testing.T) {
	var fec InboundFEC
	fec.Arrive(0, 1, recvPacket(1, []byte{1}))
	expectSeqs(t, fec.Arrive(10, 3, recvPacket(3, []byte{3})))
	if d, ok := fec.Deadline(); !ok || d != 10+HoldMS {
		t.Fatal(d)
	}
	expectSeqs(t, fec.Poll(9+HoldMS))
	expectSeqs(t, fec.Poll(10+HoldMS), 3)
	if _, ok := fec.Deadline(); ok {
		t.Fatal("deadline")
	}
	if fec.TakeStats().GapsSkipped != 1 {
		t.Fatal("gaps")
	}
}

func TestSeveralGapsDoNotAddTheirHoldsUp(t *testing.T) {
	var fec InboundFEC
	fec.Arrive(0, 1, recvPacket(1, []byte{1}))
	for _, s := range []uint16{3, 5, 7} {
		expectSeqs(t, fec.Arrive(10, s, recvPacket(s, []byte{1})))
	}
	expectSeqs(t, fec.Poll(10+HoldMS), 3, 5, 7)
	stats := fec.TakeStats()
	if stats.GapsSkipped != 3 || stats.PacketsSkipped != 3 {
		t.Fatal(stats)
	}
}

func TestARepairShortOfTwoPacketsWaitsForALateOne(t *testing.T) {
	var packets [][]byte
	for s := uint16(100); s < 104; s++ {
		packets = append(packets, recvPacket(s, []byte{byte(s), 3, byte(s)}))
	}
	var fec InboundFEC
	fec.Arrive(0, 100, packets[0])
	fec.Arrive(1, 103, packets[3])
	expectSeqs(t, fec.Repair(2, recvSSRC, repairOf(t, packets)))
	ready := fec.Arrive(3, 102, packets[2])
	expectSeqs(t, ready, 101, 102, 103)
	if !bytes.Equal(ready[0].Packet, packets[1]) {
		t.Fatal("rebuilt")
	}
	stats := fec.TakeStats()
	if stats.PacketsRecovered != 1 || stats.RepairsInsufficient != 0 {
		t.Fatal(stats)
	}
}

func TestARepairStillShortIsGivenUpWithItsGap(t *testing.T) {
	var packets [][]byte
	for s := uint16(100); s < 104; s++ {
		packets = append(packets, recvPacket(s, []byte{byte(s)}))
	}
	var fec InboundFEC
	fec.Arrive(0, 100, packets[0])
	fec.Arrive(1, 103, packets[3])
	expectSeqs(t, fec.Repair(2, recvSSRC, repairOf(t, packets)))
	expectSeqs(t, fec.Poll(2+HoldMS), 103)
	if fec.TakeStats().RepairsInsufficient != 1 {
		t.Fatal("insufficient")
	}
}

func TestTheHoldBoundReleasesBeforeTheDeadline(t *testing.T) {
	var fec InboundFEC
	fec.Arrive(0, 1, recvPacket(1, []byte{1}))
	for s := uint16(3); s < 3+holdMax; s++ {
		expectSeqs(t, fec.Arrive(1, s, recvPacket(s, []byte{1})))
	}
	if len(fec.held) != holdMax {
		t.Fatal(len(fec.held))
	}
	last := uint16(3 + holdMax)
	var want []uint16
	for s := uint16(3); s <= last; s++ {
		want = append(want, s)
	}
	expectSeqs(t, fec.Arrive(1, last, recvPacket(last, []byte{1})), want...)
	if len(fec.held) != 0 {
		t.Fatal(len(fec.held))
	}
	stats := fec.TakeStats()
	if stats.GapsSkipped != 1 || stats.PacketsSkipped != 1 {
		t.Fatal(stats)
	}
}

func TestThePendingBoundEvictsTheOldestShortRepair(t *testing.T) {
	var fec InboundFEC
	fec.Arrive(0, 100, recvPacket(100, []byte{1}))
	var repairs [][]byte
	for n := 0; n <= pendingMax; n++ {
		repairs = append(repairs, repairOf(t, [][]byte{recvPacket(101, []byte{byte(n)}), recvPacket(102, []byte{2})}))
	}
	for _, r := range repairs {
		expectSeqs(t, fec.Repair(1, recvSSRC, r))
	}
	if len(fec.pending) != pendingMax || !bytes.Equal(fec.pending[0].payload, repairs[1]) {
		t.Fatal(len(fec.pending))
	}
	if fec.TakeStats().RepairsInsufficient != 1 {
		t.Fatal("insufficient")
	}
}

func TestResetKeepsStats(t *testing.T) {
	var fec InboundFEC
	fec.Arrive(0, 1, recvPacket(1, []byte{1}))
	fec.Arrive(1, 1, recvPacket(1, []byte{1}))
	fec.Reset()
	expectSeqs(t, fec.Arrive(2, 500, recvPacket(500, []byte{1})), 500)
	if fec.TakeStats().PacketsLate != 1 {
		t.Fatal("stats lost")
	}
}
