package engine

import (
	"bytes"
	"encoding/binary"
	"math"
	"reflect"
	"slices"
	"testing"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/srtp"
	"github.com/w3nder/whatsmeow-voip/warp"
)

func seqKey() []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = byte(i)
	}
	return k
}

func audioParams(key []byte, self, peer string) MediaPipelineParams {
	return MediaPipelineParams{CallKey: key, SelfLID: self, PeerLID: peer, SSRC: 0x12345678, SamplesPerPacket: 960, WarpMITagLen: warp.MITagLen}
}

func mustAudio(t *testing.T, p MediaPipelineParams) *MediaPipeline {
	t.Helper()
	m, ok := NewMediaPipeline(p)
	if !ok {
		t.Fatal("media pipeline")
	}
	return m
}

func videoParams(key []byte, self, peer string) VideoPipelineParams {
	return VideoPipelineParams{CallKey: key, SelfLID: self, PeerLID: peer, SSRC: 0x0055_AA33, TSStride: media.VideoTSStride15FPS, WarpMITagLen: warp.MITagLen}
}

func mustVideo(t *testing.T, p VideoPipelineParams) *VideoPipeline {
	t.Helper()
	v, ok := NewVideoPipeline(p)
	if !ok {
		t.Fatal("video pipeline")
	}
	return v
}

func videoAU(n int) []byte {
	au := []byte{0, 0, 0, 1, 0x65}
	for i := 0; i < n; i++ {
		au = append(au, byte(i%251))
	}
	return au
}

func shortOffsets(t *testing.T, packets [][]byte) []int16 {
	t.Helper()
	out := make([]int16, len(packets))
	for i, p := range packets {
		h, ok := media.ParseRTPHeader(p)
		if !ok || !h.HasVideoExtension {
			t.Fatal("video extension")
		}
		out[i] = h.VideoExtension.ShortOffset
	}
	return out
}

func allEqual(values []int16, v int16) bool {
	for _, x := range values {
		if x != v {
			return false
		}
	}
	return true
}

func tau(ts uint32, data []byte, rotation int) TimestampedAccessUnit {
	if rotation < 0 {
		return TimestampedAccessUnit{Timestamp: ts, Data: data}
	}
	return TimestampedAccessUnit{Timestamp: ts, Data: data, Orientation: uint8(rotation), HasOrientation: true}
}

func sameAUs(a, b []TimestampedAccessUnit) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

func lastPacket(t *testing.T, packets [][]byte) []byte {
	t.Helper()
	if len(packets) == 0 {
		t.Fatal("no packets")
	}
	return packets[len(packets)-1]
}

func deliversAU(v *VideoPipeline, packet, au []byte) bool {
	out, ok := v.UnprotectVideo(packet)
	return ok && len(out) == 1 && bytes.Equal(out[0], au)
}

func TestInterleavedSSRCsDoNotRejectEachOther(t *testing.T) {
	var streams srtpRecvStreams
	for seq := uint64(0); seq < 64; seq++ {
		for _, ssrc := range []uint32{0xAAAA_0001, 0xBBBB_0002} {
			s := streams.commit(ssrc)
			if s == nil || !s.replay.accept(seq) {
				t.Fatalf("ssrc %x seq %d", ssrc, seq)
			}
		}
	}
}

func TestAReplayWithinOneStreamIsStillRejected(t *testing.T) {
	var streams srtpRecvStreams
	s := streams.commit(1)
	if !s.replay.accept(10) || s.replay.accept(10) || !s.replay.accept(11) {
		t.Fatal("replay")
	}
}

func TestTheStreamTableIsBoundedAndRefusesRatherThanEvicting(t *testing.T) {
	var streams srtpRecvStreams
	for ssrc := uint32(0); ssrc < srtpReplayStreamCap; ssrc++ {
		if streams.commit(ssrc) == nil {
			t.Fatal("within cap")
		}
	}
	if streams.commit(9999) != nil {
		t.Fatal("past the cap the packet is dropped")
	}
	if streams.commit(0) == nil {
		t.Fatal("an established stream keeps its state")
	}
}

func TestEachStreamKeepsItsOwnRolloverCounter(t *testing.T) {
	var streams srtpRecvStreams
	streams.commit(1).roc.CommitROC(0, 0xffff)
	if streams.commit(1).roc.EstimateROC(1) != 1 {
		t.Fatal("stream a wrapped")
	}
	if streams.commit(2).roc.EstimateROC(1) != 0 {
		t.Fatal("stream b must not inherit another stream's wrap")
	}
}

func testPeer() types.JID {
	return types.NewJID("222222222222222", types.HiddenUserServer)
}

func testCreator() types.JID {
	j := types.NewJID("111111111111111", types.HiddenUserServer)
	j.Device = 1
	return j
}

func TestOutgoingLifecycle(t *testing.T) {
	s := signaling.NewOutgoingCallSession("CID", testPeer(), testCreator())
	if s.Phase() != signaling.CallPhaseIdle {
		t.Fatal("idle")
	}
	for _, p := range []signaling.CallPhase{signaling.CallPhaseCalling, signaling.CallPhaseRinging, signaling.CallPhaseConnecting, signaling.CallPhaseActive} {
		if !s.TransitionTo(p) {
			t.Fatal(p)
		}
	}
	if !s.IsActive() || s.TransitionTo(signaling.CallPhaseCalling) || !s.TransitionTo(signaling.CallPhaseEnded) || !s.IsEnded() || s.TransitionTo(signaling.CallPhaseActive) {
		t.Fatal("lifecycle")
	}
}

func TestIncomingStartsRingingAndCannotCall(t *testing.T) {
	s := signaling.NewIncomingCallSession("CID", testPeer(), testCreator())
	if s.Phase() != signaling.CallPhaseRinging || s.TransitionTo(signaling.CallPhaseCalling) || !s.TransitionTo(signaling.CallPhaseConnecting) || !s.TransitionTo(signaling.CallPhaseActive) {
		t.Fatal("incoming")
	}
}

func TestCallLinkWaitingRoomAdvancesToConnectingButNotBack(t *testing.T) {
	s := signaling.NewOutgoingCallSession("LINK", testPeer(), testCreator())
	if !s.TransitionTo(signaling.CallPhaseCalling) || !s.TransitionTo(signaling.CallPhaseWaitingRoom) || !s.TransitionTo(signaling.CallPhaseConnecting) || s.TransitionTo(signaling.CallPhaseWaitingRoom) {
		t.Fatal("waiting room")
	}
}

func TestForwardProgressMaySkipPhasesButNotGoBackward(t *testing.T) {
	s := signaling.NewOutgoingCallSession("CID", testPeer(), testCreator())
	if !s.TransitionTo(signaling.CallPhaseCalling) || !s.TransitionTo(signaling.CallPhaseConnecting) || !s.TransitionTo(signaling.CallPhaseActive) {
		t.Fatal("skip ringing")
	}
	s2 := signaling.NewOutgoingCallSession("CID2", testPeer(), testCreator())
	if !s2.TransitionTo(signaling.CallPhaseCalling) || !s2.TransitionTo(signaling.CallPhaseActive) {
		t.Fatal("immediate accept")
	}
	s3 := signaling.NewOutgoingCallSession("CID3", testPeer(), testCreator())
	if s3.TransitionTo(signaling.CallPhaseConnecting) || !s3.TransitionTo(signaling.CallPhaseCalling) || !s3.TransitionTo(signaling.CallPhaseActive) || s3.TransitionTo(signaling.CallPhaseConnecting) || s3.TransitionTo(signaling.CallPhaseRinging) {
		t.Fatal("backward")
	}
}

func TestMediaPipelineRoundTripsComposition(t *testing.T) {
	key := seqKey()
	lid := "222222222222222:0@lid"
	tx := mustAudio(t, audioParams(key, lid, lid))
	rx := mustAudio(t, audioParams(key, lid, lid))
	opus := []byte{0x48, 0x11, 0x22, 0x33, 0x44, 0x55}
	header, payload, ok := rx.UnprotectAudio(tx.ProtectAudio(opus))
	if !ok || header.SequenceNumber != 1 || header.SSRC != 0x12345678 || header.PayloadType != 120 || !bytes.Equal(payload, opus) {
		t.Fatal(header, ok)
	}
}

func TestProtectUsesSelfLIDForSend(t *testing.T) {
	key := seqKey()
	self, peer := "111111111111111:0@lid", "222222222222222:0@lid"
	pipe := mustAudio(t, audioParams(key, self, peer))
	opus := []byte{0x10, 0x21, 0x32, 0x43}
	packet := pipe.ProtectAudio(opus)
	withoutTag := packet[:len(packet)-warp.MITagLen]
	headerLen, _ := media.RTPHeaderByteLength(withoutTag)
	body := withoutTag[headerLen:]
	selfKeys, _ := srtp.DeriveE2EKeys(key, self)
	peerKeys, _ := srtp.DeriveE2EKeys(key, peer)
	if !bytes.Equal(body, srtp.CryptPayload(&selfKeys, 0x12345678, 1, 0, opus)) {
		t.Fatal("send must encrypt under the self LID")
	}
	if bytes.Equal(body, srtp.CryptPayload(&peerKeys, 0x12345678, 1, 0, opus)) {
		t.Fatal("inverted")
	}
}

func TestRecvUsesPeerLIDForRecv(t *testing.T) {
	key := seqKey()
	self, peer := "111111111111111:0@lid", "222222222222222:0@lid"
	us := mustAudio(t, audioParams(key, self, peer))
	peerTx := mustAudio(t, audioParams(key, peer, self))
	opus := []byte{0x48, 1, 2, 3, 4, 5}
	if _, got, ok := us.UnprotectAudio(peerTx.ProtectAudio(opus)); !ok || !bytes.Equal(got, opus) {
		t.Fatal("recv must use the peer-LID keystream")
	}
	selfKeyed := mustAudio(t, audioParams(key, self, peer))
	us2 := mustAudio(t, audioParams(key, self, peer))
	if _, _, ok := us2.UnprotectAudio(selfKeyed.ProtectAudio(opus)); ok {
		t.Fatal("recv must reject a self-LID-keyed packet")
	}
}

func TestRecvKeysMustMatchTheAnsweringDeviceLID(t *testing.T) {
	key := seqKey()
	caller, base, answering := "111111111111111:0@lid", "222222222222222:0@lid", "222222222222222:2@lid"
	opus := []byte{0x50, 0x11, 0x22, 0x33, 0x44, 0x55}
	frame := mustAudio(t, audioParams(key, answering, caller)).ProtectAudio(opus)
	if _, _, ok := mustAudio(t, audioParams(key, caller, base)).UnprotectAudio(frame); ok {
		t.Fatal("base-LID recv keys must reject a companion-device-keyed frame")
	}
	if _, got, ok := mustAudio(t, audioParams(key, caller, answering)).UnprotectAudio(frame); !ok || !bytes.Equal(got, opus) {
		t.Fatal("answering device keys")
	}
}

func TestRekeyRecvRecoversCompanionKeyedFrame(t *testing.T) {
	key := seqKey()
	caller, base, answering := "111111111111111:0@lid", "222222222222222:0@lid", "222222222222222:2@lid"
	opus := []byte{0x50, 0x11, 0x22, 0x33, 0x44, 0x55}
	answerer := mustAudio(t, audioParams(key, answering, caller))
	callerPipe := mustAudio(t, audioParams(key, caller, base))
	if _, _, ok := callerPipe.UnprotectAudio(answerer.ProtectAudio(opus)); ok {
		t.Fatal("pre-rekey")
	}
	if !callerPipe.RekeyRecv(key, answering) {
		t.Fatal("rekey")
	}
	if _, got, ok := callerPipe.UnprotectAudio(answerer.ProtectAudio(opus)); !ok || !bytes.Equal(got, opus) {
		t.Fatal("post-rekey")
	}
	peerRx := mustAudio(t, audioParams(key, answering, caller))
	if _, got, ok := peerRx.UnprotectAudio(callerPipe.ProtectAudio(opus)); !ok || !bytes.Equal(got, opus) {
		t.Fatal("rekey_recv must not disturb send keys")
	}
}

func TestForgedPacketIsRejectedAndDoesNotDesyncROC(t *testing.T) {
	key := seqKey()
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	p := func(self, peer string) MediaPipelineParams {
		x := audioParams(key, self, peer)
		x.SSRC = 0x0BADF00D
		return x
	}
	tx := mustAudio(t, p(a, b))
	rx := mustAudio(t, p(b, a))
	opus := []byte{0x50, 1, 2, 3, 4, 5, 6, 7}
	f0 := tx.ProtectAudio(opus)
	if _, got, ok := rx.UnprotectAudio(f0); !ok || !bytes.Equal(got, opus) {
		t.Fatal("f0")
	}
	base := binary.BigEndian.Uint16(f0[2:4])
	forged := tx.ProtectAudio(opus)
	binary.BigEndian.PutUint16(forged[2:4], base+0x4000)
	if _, _, ok := rx.UnprotectAudio(forged); ok {
		t.Fatal("forged accepted")
	}
	if _, got, ok := rx.UnprotectAudio(tx.ProtectAudio(opus)); !ok || !bytes.Equal(got, opus) {
		t.Fatal("recv keystream survives an injected forged packet")
	}
}

func TestRejectsOutOfRangeWarpMITagLen(t *testing.T) {
	key := seqKey()
	lid := "222222222222222:0@lid"
	for _, c := range []struct {
		n  int
		ok bool
	}{{21, false}, {0, false}, {warp.MITagLen, true}, {20, true}} {
		p := audioParams(key, lid, lid)
		p.WarpMITagLen = c.n
		if _, ok := NewMediaPipeline(p); ok != c.ok {
			t.Fatal("audio", c.n)
		}
		v := videoParams(key, lid, lid)
		v.WarpMITagLen = c.n
		if _, ok := NewVideoPipeline(v); ok != c.ok {
			t.Fatal("video", c.n)
		}
	}
}

func TestAHeldReceiverRebuildsALostPacketFromThePeersRepair(t *testing.T) {
	key := seqKey()
	me, peer := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, me, peer))
	tx.configureFEC(0x0bad_f00d, media.DefaultVideoFECConfig())
	rxParams := audioParams(key, peer, me)
	rxParams.SSRC = 0x0102_0304
	rxMedia := mustAudio(t, rxParams)
	lossless := mustVideo(t, videoParams(key, peer, me))
	held := mustVideo(t, videoParams(key, peer, me))
	packets := append(tx.ProtectVideo(videoAU(20_000)), tx.ProtectVideo(videoAU(20_000))...)
	var expected, rebuilt []TimestampedAccessUnit
	videoSeen := 0
	for i, packet := range packets {
		now := uint64(i)
		if packet[1]&0x7f == media.RTPPayloadTypeVideoFEC {
			_, payload, err := rxMedia.unprotectAuxiliary(packet)
			if err != nil {
				t.Fatal(err)
			}
			rebuilt = append(rebuilt, held.repairVideo(payload, now)...)
			continue
		}
		split, err := lossless.unprotectVideoPacketSplit(packet)
		if err != nil {
			t.Fatal(err)
		}
		expected = append(expected, split.completed...)
		videoSeen++
		if videoSeen == 3 {
			continue
		}
		hs, err := held.unprotectVideoPacketHeld(packet, now)
		if err != nil {
			t.Fatal(err)
		}
		rebuilt = append(rebuilt, hs.completed...)
	}
	if len(expected) == 0 || !reflect.DeepEqual(rebuilt, expected) {
		t.Fatalf("rebuilt %d expected %d", len(rebuilt), len(expected))
	}
	stats := held.TakeReassemblyStats().FEC
	if stats.PacketsRecovered != 1 || stats.GapsSkipped != 0 {
		t.Fatalf("%+v", stats)
	}
}

func TestAHeldReceiverKeepsReorderedSlicesOfAMultislicePicture(t *testing.T) {
	key := seqKey()
	me, peer := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, me, peer))
	rx := mustVideo(t, videoParams(key, peer, me))
	slice := func(firstMB byte, n int) []byte {
		nal := []byte{0x41, firstMB}
		for i := 0; i < n; i++ {
			nal = append(nal, byte(i%251)|1)
		}
		return nal
	}
	annexB := func(nals ...[]byte) []byte {
		var out []byte
		for _, nal := range nals {
			out = append(out, 0, 0, 0, 1)
			out = append(out, nal...)
		}
		return out
	}
	picture := annexB(slice(0x80, 300), slice(0x40, 3_000), slice(0x60, 300))
	next := annexB(slice(0x80, 200))
	before := annexB(slice(0x80, 100))
	var completed [][]byte
	for _, packet := range tx.ProtectVideo(before) {
		s, err := rx.unprotectVideoPacketHeld(packet, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, au := range s.completed {
			completed = append(completed, au.Data)
		}
	}
	packets := tx.ProtectVideo(picture)
	if len(packets) < 5 {
		t.Fatal("the middle slice spans FU-A fragments")
	}
	last := len(packets) - 1
	packets = append(packets, tx.ProtectVideo(next)...)
	var order []int
	for i := last; i >= 0; i-- {
		order = append(order, i)
	}
	order = slices.Insert(order, last, last+1)
	for i, index := range order {
		s, err := rx.unprotectVideoPacketHeld(packets[index], uint64(i)*5)
		if err != nil {
			t.Fatal(err)
		}
		for _, au := range s.completed {
			completed = append(completed, au.Data)
		}
	}
	if !reflect.DeepEqual(completed, [][]byte{before, picture, next}) {
		t.Fatalf("completed %d", len(completed))
	}
	stats := rx.TakeReassemblyStats()
	if stats.Depacketizer.PacketsCompletedTimestamp != 0 || stats.Depacketizer.PacketsStaleTimestamp != 0 || stats.FEC.GapsSkipped != 0 {
		t.Fatalf("%+v", stats)
	}
}

func TestAudioOnARebuiltCarrierIsHandedOver(t *testing.T) {
	rx := mustVideo(t, videoParams(seqKey(), "222222222222222:0@lid", "111111111111111:0@lid"))
	mediaPart := []byte{0x41, 1, 2, 3}
	audio := []byte{0x80, 120, 0, 9, 0, 0, 0, 1, 0, 0, 0, 2, 0xf8, 0xff}
	carrier := []byte{0x90, media.RTPPayloadTypeH264, 0, 7, 0, 0, 0x23, 0x28, 0, 0, 0, 5}
	carrier = append(carrier, 0xde, 0xbe, 0, 1, 0x71, 0, byte(len(mediaPart)), 0)
	carrier = append(carrier, mediaPart...)
	carrier = append(carrier, audio...)
	rx.reassemble([]media.Released{{Packet: bytes.Clone(carrier), Rebuilt: false}})
	if len(rx.takeRecoveredAudio()) != 0 {
		t.Fatal("received carrier")
	}
	rx.reassemble([]media.Released{{Packet: carrier, Rebuilt: true}})
	if got := rx.takeRecoveredAudio(); len(got) != 1 || !bytes.Equal(got[0], audio) {
		t.Fatalf("%x", got)
	}
}

func TestVideoFECAuthenticatesOnItsOwnStreamAndRebuildsALostPacket(t *testing.T) {
	key := seqKey()
	me, peer := "111111111111111:0@lid", "222222222222222:0@lid"
	const fecSSRC = 0x0bad_f00d
	tx := mustVideo(t, videoParams(key, me, peer))
	tx.configureFEC(fecSSRC, media.DefaultVideoFECConfig())
	if s, ok := tx.FECSSRC(); !ok || s != fecSSRC {
		t.Fatal("fec ssrc")
	}
	rxParams := audioParams(key, peer, me)
	rxParams.SSRC = 0x0102_0304
	rxMedia := mustAudio(t, rxParams)
	rxVideo := mustVideo(t, videoParams(key, peer, me))
	var plaintexts, repairs [][]byte
	for _, packet := range tx.ProtectVideo(videoAU(20_000)) {
		if packet[1]&0x7f == media.RTPPayloadTypeVideoFEC {
			header, payload, err := rxMedia.unprotectAuxiliary(packet)
			if err != nil {
				t.Fatal("FEC authenticates under our send keys")
			}
			if header.SSRC != fecSSRC || !header.Marker {
				t.Fatal("fec header")
			}
			if len(plaintexts) == 0 {
				t.Fatal("repair before media")
			}
			prev, _ := media.ParseRTPHeader(plaintexts[len(plaintexts)-1])
			if header.Timestamp != prev.Timestamp {
				t.Fatal("the timestamp of the packet it follows")
			}
			if n, ok := media.RTPHeaderByteLength(packet); !ok || n != 28 {
				t.Fatal("the video's header extension, as WhatsApp's FEC carries it", n)
			}
			repairs = append(repairs, payload)
			continue
		}
		_, payload, err := rxVideo.unprotectWithoutPicture(packet)
		if err != nil {
			t.Fatal("video authenticates")
		}
		headerLen, _ := media.RTPHeaderByteLength(packet)
		plain := append(bytes.Clone(packet[:headerLen]), payload...)
		plaintexts = append(plaintexts, plain)
	}
	spans := len(plaintexts) / 16
	if spans < 1 || len(plaintexts)%16 == 0 || len(repairs) != 2*spans {
		t.Fatalf("spans %d plaintexts %d repairs %d", spans, len(plaintexts), len(repairs))
	}
	protected := map[uint16]bool{}
	for index, repair := range repairs {
		header, _, ok := media.ParseFECHeader(repair)
		if !ok || header.ProtectedSSRC != tx.SendSSRC() {
			t.Fatal("fec header parse")
		}
		members := header.Protected()
		for i := 1; i < len(members); i++ {
			if members[i]-members[i-1] != 2 {
				t.Fatal("an interleaved group's members are two apart")
			}
		}
		var group [][]byte
		for _, p := range plaintexts {
			h, _ := media.ParseRTPHeader(p)
			if slices.Contains(members, h.SequenceNumber) {
				group = append(group, p)
			}
		}
		if len(group) != len(members) {
			t.Fatal("group size")
		}
		for _, s := range members {
			if protected[s] {
				t.Fatalf("%d protected twice", s)
			}
			protected[s] = true
		}
		lost := index % len(group)
		var received [][]byte
		for i, p := range group {
			if i != lost {
				received = append(received, p)
			}
		}
		got, ok := media.RecoverPacket(repair, received)
		if !ok || !bytes.Equal(got, group[lost]) {
			t.Fatalf("group %d", index)
		}
	}
	if len(protected) != 16*spans {
		t.Fatal("every video packet of a closed span is protected once")
	}
}

func TestNonDefaultWarpMITagLenRoundTrips(t *testing.T) {
	key := seqKey()
	lid := "222222222222222:0@lid"
	opus := []byte{0x48, 0x11, 0x22, 0x33, 0x44, 0x55}
	for _, n := range []int{warp.MITagLen, 6} {
		p := audioParams(key, lid, lid)
		p.WarpMITagLen = n
		if _, got, ok := mustAudio(t, p).UnprotectAudio(mustAudio(t, p).ProtectAudio(opus)); !ok || !bytes.Equal(got, opus) {
			t.Fatalf("tag_len %d must round-trip", n)
		}
	}
	base := audioParams(key, lid, lid)
	base.WarpMITagLen = 6
	recv := base
	recv.WarpMITagLen = 4
	if _, got, ok := mustAudio(t, recv).UnprotectAudio(mustAudio(t, base).ProtectAudio(opus)); ok && bytes.Equal(got, opus) {
		t.Fatal("a recv/send tag-length mismatch must NOT recover the payload")
	}
}

func TestSRTCPRecvRekeysToTheAnsweringDevice(t *testing.T) {
	key := seqKey()
	caller, base, answering := "111111111111111:0@lid", "222222222222222:0@lid", "222222222222222:2@lid"
	p := audioParams(key, caller, base)
	p.SSRC = 0x0102_0304
	rx := mustAudio(t, p)
	const peerSSRC = 0x1122_3344
	plain := media.BuildCompactRTCP208(peerSSRC, p.SSRC)
	peerKeys, _ := srtp.DeriveSRTCPKeys(key, answering)
	protected := srtp.ProtectSRTCP(&peerKeys, peerSSRC, 0, plain[:])
	if _, ok := rx.UnprotectRTCP(protected); ok {
		t.Fatal("pre-rekey")
	}
	if !rx.RekeyRecv(key, answering) {
		t.Fatal("rekey")
	}
	if got, ok := rx.UnprotectRTCP(protected); !ok || !bytes.Equal(got, plain[:]) {
		t.Fatal("post-rekey")
	}
}

func srtcpIndex(packet []byte) uint32 {
	end := len(packet) - srtp.SRTCPAuthTagLen
	return binary.BigEndian.Uint32(packet[end-4:end]) & 0x7fff_ffff
}

func TestGroupEpochRotatesRTPAndSRTCPWithoutResettingStreamCounters(t *testing.T) {
	oldEpoch, newEpoch := fill(0x11, 32), fill(0x22, 32)
	alice, bob := "100001:1@lid", "200002:2@lid"
	p := func(key []byte, self, peer string) MediaPipelineParams {
		return audioParams(key, self, peer)
	}
	tx := mustAudio(t, p(oldEpoch, alice, bob))
	rx := mustAudio(t, p(oldEpoch, bob, alice))
	oldRx := mustAudio(t, p(oldEpoch, bob, alice))
	payload := []byte{0x50, 1, 2, 3, 4, 5, 6, 7}
	before := tx.ProtectAudio(payload)
	beforeHeader, _ := media.ParseRTPHeader(before)
	if _, got, ok := rx.UnprotectAudio(before); !ok || !bytes.Equal(got, payload) {
		t.Fatal("before")
	}
	if _, _, ok := rx.UnprotectAudio(before); ok {
		t.Fatal("an authenticated RTP packet must be delivered only once")
	}
	firstRTCP := tx.audioSenderReport(1_000, 1_000, 16_000, nil)
	if _, ok := rx.UnprotectRTCP(firstRTCP); !ok {
		t.Fatal("first rtcp")
	}
	firstIndex := srtcpIndex(firstRTCP)
	if !tx.RekeySendFromRaw(newEpoch, alice) || !rx.RekeyRecvFromRawPreservingROC(newEpoch, alice) {
		t.Fatal("rekey")
	}
	reset := mustAudio(t, p(newEpoch, alice, bob))
	if _, _, ok := rx.UnprotectAudio(reset.ProtectAudio(fill(0x51, 8))); ok {
		t.Fatal("an ordinary epoch rekey must preserve the authenticated RTP replay window")
	}
	after := tx.ProtectAudio(payload)
	afterHeader, _ := media.ParseRTPHeader(after)
	if afterHeader.SequenceNumber != beforeHeader.SequenceNumber+1 || afterHeader.Timestamp != beforeHeader.Timestamp+960 {
		t.Fatal("counters")
	}
	if _, got, ok := rx.UnprotectAudio(after); !ok || !bytes.Equal(got, payload) {
		t.Fatal("after")
	}
	if _, _, ok := oldRx.UnprotectAudio(after); ok {
		t.Fatal("old keys")
	}
	secondRTCP := tx.audioSenderReport(2_000, 2_000, 16_000, nil)
	if _, ok := rx.UnprotectRTCP(secondRTCP); !ok {
		t.Fatal("second rtcp")
	}
	if srtcpIndex(secondRTCP) != firstIndex+1 {
		t.Fatal("index")
	}
}

func TestSRTCPReplayWindowHandlesReorderAndIndexWrap(t *testing.T) {
	var w srtcpReplayWindow
	if !w.accept(100) || !w.accept(102) || !w.accept(101) || w.accept(101) || !w.accept(40) || w.accept(38) {
		t.Fatal("window")
	}
	var wrapping srtcpReplayWindow
	if !wrapping.accept(0x7fff_fffe) || !wrapping.accept(0x7fff_ffff) || !wrapping.accept(0) || !wrapping.accept(1) || wrapping.accept(0x7fff_ffff) {
		t.Fatal("wrap")
	}
}

func TestSRTCPReplayIsRejectedOnlyAfterAuthentication(t *testing.T) {
	key := seqKey()
	caller, peer := "111111111111111:0@lid", "222222222222222:0@lid"
	p := audioParams(key, caller, peer)
	p.SSRC = 0x0102_0304
	receiver := mustAudio(t, p)
	peerKeys, _ := srtp.DeriveSRTCPKeys(key, peer)
	const sender = 0x1122_3344
	plain := media.BuildCompactRTCP208(sender, p.SSRC)
	packet := func(index uint32) []byte {
		return srtp.ProtectSRTCP(&peerKeys, sender, index, plain[:])
	}
	accept := func(pkt []byte) bool {
		got, ok := receiver.UnprotectRTCP(pkt)
		if ok && !bytes.Equal(got, plain[:]) {
			t.Fatal("plain mismatch")
		}
		return ok
	}
	if !accept(packet(5)) || accept(packet(5)) {
		t.Fatal("5")
	}
	forged := packet(6)
	forged[len(forged)-1] ^= 1
	if accept(forged) || !accept(packet(6)) {
		t.Fatal("a forged packet must not consume the authenticated index")
	}
	if !accept(packet(8)) || !accept(packet(7)) || accept(packet(7)) || !accept(packet(80)) || accept(packet(10)) {
		t.Fatal("window")
	}
	const other = 0x5566_7788
	otherPlain := media.BuildCompactRTCP208(other, p.SSRC)
	if got, ok := receiver.UnprotectRTCP(srtp.ProtectSRTCP(&peerKeys, other, 5, otherPlain[:])); !ok || !bytes.Equal(got, otherPlain[:]) {
		t.Fatal("replay state is independent per sender SSRC")
	}
}

func TestCapturedVideoOffsetsMeasureToPacketizationThenDeparture(t *testing.T) {
	key := fill(42, 32)
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, a, b))
	rx := mustVideo(t, videoParams(key, b, a))
	packets := tx.ProtectVideoCaptured(videoAU(4000), 1_018, 1_000, true)
	if len(packets) <= 1 || !allEqual(shortOffsets(t, packets), 18) {
		t.Fatal("packetization offsets")
	}
	stamped := make([][]byte, len(packets))
	for i, p := range packets {
		s, ok := tx.StampDeparture(1_058, p)
		if !ok {
			t.Fatal("stamp")
		}
		stamped[i] = s
	}
	if !allEqual(shortOffsets(t, stamped), 58) {
		t.Fatal("departure offsets")
	}
	for i := range packets {
		if len(packets[i]) != len(stamped[i]) {
			t.Fatal("length")
		}
		header, _, ok := rx.unprotectVideoPacket(stamped[i])
		if !ok || header.VideoExtension.ShortOffset != 58 {
			t.Fatal("receiver reads the new value")
		}
	}
	again, ok := tx.StampDeparture(1_060, stamped[0])
	if !ok || shortOffsets(t, [][]byte{again})[0] != 60 {
		t.Fatal("again")
	}
	late, ok := tx.StampDeparture(1_000+40_000, packets[0])
	if !ok || shortOffsets(t, [][]byte{late})[0] != math.MaxInt16 {
		t.Fatal("clamp")
	}
}

func TestUncapturedOrForeignVideoIsNotRestamped(t *testing.T) {
	key := fill(42, 32)
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, a, b))
	other := mustVideo(t, videoParams(fill(7, 32), a, b))
	plain := tx.ProtectVideo(videoAU(100))
	if !slices.Equal(shortOffsets(t, plain), []int16{0}) {
		t.Fatal("plain offset")
	}
	if _, ok := tx.StampDeparture(5_000, plain[0]); ok {
		t.Fatal("uncaptured restamped")
	}
	ours := tx.ProtectVideoCaptured(videoAU(100), 10, 0, true)
	other.ProtectVideo(videoAU(100))
	foreign := other.ProtectVideo(videoAU(100))
	hf, _ := media.ParseRTPHeader(foreign[0])
	ho, _ := media.ParseRTPHeader(ours[0])
	if hf.SSRC != ho.SSRC || hf.Timestamp != ho.Timestamp {
		t.Fatal("fixture")
	}
	if _, ok := tx.StampDeparture(20, ours[0]); !ok {
		t.Fatal("ours")
	}
	if _, ok := tx.StampDeparture(20, foreign[0]); ok {
		t.Fatal("foreign")
	}
	if _, ok := tx.StampDeparture(20, make([]byte, 8)); ok {
		t.Fatal("garbage")
	}
}

func TestVideoUnderFECKeepsItsPacketizationOffset(t *testing.T) {
	key := fill(42, 32)
	tx := mustVideo(t, videoParams(key, "111111111111111:0@lid", "222222222222222:0@lid"))
	tx.configureFEC(0x0bad_f00d, media.DefaultVideoFECConfig())
	var mediaPackets [][]byte
	for _, p := range tx.ProtectVideoCaptured(videoAU(4000), 1_018, 1_000, true) {
		if h, ok := media.ParseRTPHeader(p); ok && h.SSRC == tx.SendSSRC() {
			mediaPackets = append(mediaPackets, p)
		}
	}
	if len(mediaPackets) <= 1 || !allEqual(shortOffsets(t, mediaPackets), 18) {
		t.Fatal("offsets")
	}
	for _, p := range mediaPackets {
		if _, ok := tx.StampDeparture(1_058, p); ok {
			t.Fatal("restamped under FEC")
		}
	}
}

func TestVideoReportTimestampRunsFromCapture(t *testing.T) {
	key := fill(42, 32)
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, a, b))
	if !tx.setVideoTimestamp(90_000) {
		t.Fatal("set")
	}
	tx.ProtectVideoCaptured(videoAU(100), 1_060, 1_000, true)
	if tx.reportTimestamp(1_100) != 90_000+9_000 {
		t.Fatal(tx.reportTimestamp(1_100))
	}
	if !tx.setVideoTimestamp(180_000) {
		t.Fatal("set")
	}
	tx.ProtectVideoCaptured(videoAU(100), 2_000, 0, false)
	if tx.reportTimestamp(2_010) != 180_000+900 {
		t.Fatal(tx.reportTimestamp(2_010))
	}
	wrapping := mustVideo(t, videoParams(key, a, b))
	if !wrapping.setVideoTimestamp(math.MaxUint32 - 99) {
		t.Fatal("set")
	}
	wrapping.ProtectVideoCaptured(videoAU(100), 3_000, 2_999, true)
	if wrapping.reportTimestamp(3_001) != 80 {
		t.Fatal(wrapping.reportTimestamp(3_001))
	}
}

func TestAudioReportTimestampRunsFromTheHandOver(t *testing.T) {
	lid := "222222222222222:0@lid"
	tx := mustAudio(t, audioParams(seqKey(), lid, lid))
	tx.noteAudioHandedOver(500)
	if tx.audioReportTimestamp(1_000, 16_000) != 0 {
		t.Fatal("nothing sent")
	}
	tx.ProtectAudio([]byte{0x48, 1, 2, 3})
	tx.noteAudioHandedOver(1_000)
	if tx.audioReportTimestamp(1_000, 16_000) != 960 || tx.audioReportTimestamp(1_030, 16_000) != 960+480 {
		t.Fatal("anchor")
	}
	tx.noteAudioHandedOver(1_020)
	if tx.audioReportTimestamp(1_030, 16_000) != 960+480 {
		t.Fatal("a hand-over that sent nothing moves no anchor")
	}
	tx.ProtectAudio([]byte{0x48, 1, 2, 3})
	tx.noteAudioHandedOver(1_060)
	if tx.audioReportTimestamp(1_060, 16_000) != 1_920 {
		t.Fatal(tx.audioReportTimestamp(1_060, 16_000))
	}
}

func protectRaw(tx *VideoPipeline, header media.RTPHeader, payload []byte) []byte {
	return protectSRTPPacket(&tx.sendKeys, header, 0, warp.MITagLen, payload)
}

func completedOf(t *testing.T, rx *VideoPipeline, packet []byte) []TimestampedAccessUnit {
	t.Helper()
	_, completed, ok := rx.unprotectVideoPacket(packet)
	if !ok {
		t.Fatal("unprotect")
	}
	return completed
}

func TestFrameOrientationSurvivesCameraChangesAndTimestampBoundaries(t *testing.T) {
	key := fill(42, 32)
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, a, b))
	rx := mustVideo(t, videoParams(key, b, a))
	au := []byte{0, 0, 0, 1, 0x65, 0x88}
	var previous *TimestampedAccessUnit
	for i := 0; i <= 255; i++ {
		info := uint8(i)
		header := tx.rtp.NextVideoPacket(true, info)
		header.Marker = info%2 != 0
		completed := completedOf(t, rx, protectRaw(tx, header, []byte{0x65, 0x88}))
		var expected []TimestampedAccessUnit
		if previous != nil {
			expected = append(expected, *previous)
			previous = nil
		}
		if header.Marker {
			expected = append(expected, tau(header.Timestamp, au, int(info&3)))
		} else {
			p := tau(header.Timestamp, au, int(info&3))
			previous = &p
		}
		if !sameAUs(completed, expected) {
			t.Fatalf("info=%#x got %+v want %+v", info, completed, expected)
		}
	}
	header := tx.rtp.NextVideoPacket(true, 3)
	header.HasVideoExtension = false
	header.VideoExtension = media.VideoRTPExtension{}
	completed := completedOf(t, rx, protectRaw(tx, header, []byte{0x65, 0x88}))
	if len(completed) == 0 || !completed[0].HasOrientation || completed[0].Orientation != 3 {
		t.Fatal("a picture without the extension keeps the rotation the last one carried")
	}
}

func TestPicturesWithoutTheExtensionHoldTheLastRotation(t *testing.T) {
	key := fill(42, 32)
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, a, b))
	rx := mustVideo(t, videoParams(key, b, a))
	send := func(info int) int {
		var i uint8
		if info >= 0 {
			i = uint8(info)
		}
		header := tx.rtp.NextVideoPacket(true, i)
		if info < 0 {
			header.HasVideoExtension = false
			header.VideoExtension = media.VideoRTPExtension{}
		}
		completed := completedOf(t, rx, protectRaw(tx, header, []byte{0x65, 0x88}))
		if len(completed) != 1 {
			t.Fatal("one au")
		}
		if !completed[0].HasOrientation {
			return -1
		}
		return int(completed[0].Orientation)
	}
	if send(-1) != -1 {
		t.Fatal("nothing to hold before the first extension")
	}
	for _, info := range []int{3, -1, 3, -1, -1, 3} {
		if send(info) != 3 {
			t.Fatal("hold")
		}
	}
	if send(0) != 0 || send(-1) != 0 {
		t.Fatal("a real turn still shows at once")
	}
}

func TestPictureOnASharedTimestampKeepsItsOwnTimestampAndRotation(t *testing.T) {
	key := fill(42, 32)
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, a, b))
	rx := mustVideo(t, videoParams(key, b, a))
	send := func(info uint8, offset int16, timestamp uint32) []TimestampedAccessUnit {
		header := tx.rtp.NextVideoPacket(true, info)
		header.Timestamp = timestamp
		if header.HasVideoExtension {
			header.VideoExtension.ShortOffset = offset
		}
		return completedOf(t, rx, protectRaw(tx, header, []byte{0x65, 0x88}))
	}
	au := []byte{0, 0, 0, 1, 0x65, 0x88}
	if got := send(1, 12, 9000); !sameAUs(got, []TimestampedAccessUnit{tau(9000, au, 1)}) {
		t.Fatalf("%+v", got)
	}
	if got := send(2, 79, 9000); !sameAUs(got, []TimestampedAccessUnit{tau(9000+67*90, au, 2)}) {
		t.Fatalf("the second picture is neither discarded nor given the first one's rotation: %+v", got)
	}
	if got := send(3, 12, 21_000); !sameAUs(got, []TimestampedAccessUnit{tau(21_000, au, 3)}) {
		t.Fatalf("%+v", got)
	}
}

func TestFrameOrientationPreservesPresenceAcrossFragmentsAndRejectsForgery(t *testing.T) {
	key := fill(42, 32)
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, a, b))
	rx := mustVideo(t, videoParams(key, b, a))
	cases := []struct{ first, last, expected int }{{0, -1, 0}, {-1, 3, 3}, {1, 1, 1}, {-1, -1, 1}}
	for index, c := range cases {
		timestamp := uint32(index) * 6000
		for _, step := range []struct {
			marker bool
			info   int
		}{{false, c.first}, {true, c.last}} {
			var info uint8
			if step.info >= 0 {
				info = uint8(step.info)
			}
			header := tx.rtp.NextVideoPacket(step.marker, info)
			header.Timestamp = timestamp
			if step.info < 0 {
				header.HasVideoExtension = false
				header.VideoExtension = media.VideoRTPExtension{}
			}
			payload := []byte{0x7c, 0x85, 0x88}
			if step.marker {
				payload = []byte{0x7c, 0x45, 0x99}
			}
			packet := protectRaw(tx, header, payload)
			held := rx.frameOrientation
			forged := bytes.Clone(packet)
			forged[len(forged)-1] ^= 1
			if _, _, ok := rx.unprotectVideoPacket(forged); ok {
				t.Fatal("forged accepted")
			}
			if rx.frameOrientation != held {
				t.Fatal("forgery cannot change orientation or fall back")
			}
			completed := completedOf(t, rx, packet)
			if step.marker {
				want := []TimestampedAccessUnit{tau(timestamp, []byte{0, 0, 0, 1, 0x65, 0x88, 0x99}, c.expected)}
				if !sameAUs(completed, want) {
					t.Fatalf("case %d: %+v", index, completed)
				}
			} else if len(completed) != 0 {
				t.Fatal("fragment completed")
			}
		}
	}
}

func TestFrameInfoOnlyPacketsPreserveAuthenticatedRotation(t *testing.T) {
	key := fill(42, 32)
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, a, b))
	rx := mustVideo(t, videoParams(key, b, a))
	for i := 0; i <= 255; i++ {
		info := uint8(i)
		for _, marker := range []bool{false, true} {
			header := tx.rtp.NextVideoPacket(marker, info)
			header.HasVideoExtension = false
			header.VideoExtension = media.VideoRTPExtension{}
			header.HasExtensionWord = true
			header.ExtensionWord = binary.BigEndian.Uint32([]byte{0x30, info, 0, 0})
			payload := []byte{0x7c, 0x85, 0x88}
			if marker {
				payload = []byte{0x7c, 0x45, 0x99}
			}
			packet := protectRaw(tx, header, payload)
			held := rx.frameOrientation
			forged := bytes.Clone(packet)
			forged[17] ^= 3
			if _, _, ok := rx.unprotectVideoPacket(forged); ok {
				t.Fatal("forged accepted")
			}
			if rx.frameOrientation != held {
				t.Fatal("held")
			}
			completed := completedOf(t, rx, packet)
			if marker {
				want := []TimestampedAccessUnit{tau(header.Timestamp, []byte{0, 0, 0, 1, 0x65, 0x88, 0x99}, int(info&3))}
				if !sameAUs(completed, want) {
					t.Fatalf("info %#x: %+v", info, completed)
				}
			} else if len(completed) != 0 {
				t.Fatal("fragment completed")
			}
		}
	}
}

func TestFrameOrientationFollowsWrapReorderAndStreamResets(t *testing.T) {
	key := fill(42, 32)
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, a, b))
	rx := mustVideo(t, videoParams(key, b, a))
	au := []byte{0, 0, 0, 1, 0x65, 0x88}
	steps := []struct {
		timestamp uint32
		marker    bool
		info      uint8
		expected  []TimestampedAccessUnit
	}{
		{math.MaxUint32 - 5, false, 1, nil},
		{2, false, 3, []TimestampedAccessUnit{tau(math.MaxUint32-5, au, 1)}},
		{math.MaxUint32 - 4, true, 2, nil},
		{3, true, 0, []TimestampedAccessUnit{tau(2, au, 3), tau(3, au, 0)}},
	}
	for _, s := range steps {
		header := tx.rtp.NextVideoPacket(s.marker, s.info)
		header.Timestamp = s.timestamp
		if got := completedOf(t, rx, protectRaw(tx, header, []byte{0x65, 0x88})); !sameAUs(got, s.expected) {
			t.Fatalf("ts %d: %+v", s.timestamp, got)
		}
	}
	for reset := 0; reset < 4; reset++ {
		header := tx.rtp.NextVideoPacket(false, 3)
		if got := completedOf(t, rx, protectRaw(tx, header, []byte{0x65, 0x88})); len(got) != 0 {
			t.Fatal("fragment")
		}
		switch reset {
		case 0:
			rx.resetReassembly()
		case 1:
			rx.resetDepacketizer()
		case 2:
			if !rx.RekeyRecv(key, a) {
				t.Fatal("rekey")
			}
		default:
			header.SSRC ^= 0x100
		}
		header.SequenceNumber++
		header.Marker = true
		header.HasVideoExtension = false
		header.VideoExtension = media.VideoRTPExtension{}
		got := completedOf(t, rx, protectRaw(tx, header, []byte{0x65, 0x88}))
		if !sameAUs(got, []TimestampedAccessUnit{tau(header.Timestamp, au, -1)}) {
			t.Fatalf("reset %d: %+v", reset, got)
		}
		tx.rtp.NextVideoPacket(true, 0)
	}
}

func TestVideoPipelineRoundTripsMultiPacketAU(t *testing.T) {
	key := seqKey()
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, a, b))
	rx := mustVideo(t, videoParams(key, b, a))
	au := videoAU(3000)
	packets := tx.ProtectVideo(au)
	if len(packets) < 4 {
		t.Fatal("3KB AU must fragment into FU-A packets")
	}
	for i, p := range packets {
		out, ok := rx.UnprotectVideo(p)
		if i < len(packets)-1 {
			if ok {
				t.Fatal("AU must only complete on the marker packet")
			}
		} else if !ok || len(out) != 1 || !bytes.Equal(out[0], au) {
			t.Fatal("AU must reassemble byte-identical")
		}
	}
	if _, ok := rx.UnprotectVideo(lastPacket(t, packets)); ok {
		t.Fatal("replaying the marker packet must not redeliver the completed access unit")
	}
	au2 := videoAU(100)
	packets2 := tx.ProtectVideo(au2)
	if len(packets2) != 1 || !deliversAU(rx, packets2[0], au2) {
		t.Fatal("second AU")
	}
}

func renumberedVideo(t *testing.T, key []byte, a, b string, mask uint32) *VideoPipeline {
	p := videoParams(key, a, b)
	p.SSRC ^= mask
	return mustVideo(t, p)
}

func TestVideoRenumberingPeerIsReassembledOnItsOwnTimeline(t *testing.T) {
	key := seqKey()
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, a, b))
	renumbered := renumberedVideo(t, key, a, b, 0x0F0F_0F0F)
	rx := mustVideo(t, videoParams(key, b, a))
	for i := 0; i < 3; i++ {
		au := videoAU(60)
		if !deliversAU(rx, lastPacket(t, tx.ProtectVideo(au)), au) {
			t.Fatal("original")
		}
	}
	au := videoAU(60)
	if !deliversAU(rx, lastPacket(t, renumbered.ProtectVideo(au)), au) {
		t.Fatal("a renumbered stream's first AU must not read as a reordered packet of the old one")
	}
}

func TestAStragglerFromTheRetiredStreamDoesNotDiscardTheNewOne(t *testing.T) {
	key := seqKey()
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	old := mustVideo(t, videoParams(key, a, b))
	newer := renumberedVideo(t, key, a, b, 0x0F0F_0F0F)
	rx := mustVideo(t, videoParams(key, b, a))
	established := videoAU(60)
	if !deliversAU(rx, lastPacket(t, old.ProtectVideo(established)), established) {
		t.Fatal("established")
	}
	straggler := lastPacket(t, old.ProtectVideo(videoAU(60)))
	au := videoAU(4_000)
	fragments := newer.ProtectVideo(au)
	if len(fragments) <= 2 {
		t.Fatal("fixture")
	}
	for _, f := range fragments[:len(fragments)-1] {
		if _, ok := rx.UnprotectVideo(f); ok {
			t.Fatal("still assembling")
		}
	}
	if _, ok := rx.UnprotectVideo(straggler); ok {
		t.Fatal("the straggler completes nothing")
	}
	if !deliversAU(rx, lastPacket(t, fragments), au) {
		t.Fatal("the new stream's access unit must survive the overlap intact")
	}
}

func TestReassemblyCountsStreamSwitchesAndIgnoredStragglers(t *testing.T) {
	key := seqKey()
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	old := mustVideo(t, videoParams(key, a, b))
	newer := renumberedVideo(t, key, a, b, 0x0F0F_0F0F)
	rx := mustVideo(t, videoParams(key, b, a))
	au := videoAU(60)
	if !deliversAU(rx, lastPacket(t, old.ProtectVideo(au)), au) {
		t.Fatal("first")
	}
	first := rx.TakeReassemblyStats()
	if first.SSRCSwitches != 0 || first.Depacketizer.AccessUnitsCompleted != 1 {
		t.Fatalf("%+v", first)
	}
	fragments := old.ProtectVideo(videoAU(4_000))
	if len(fragments) <= 2 {
		t.Fatal("fixture")
	}
	if _, ok := rx.UnprotectVideo(fragments[0]); ok {
		t.Fatal("partial")
	}
	au = videoAU(60)
	if !deliversAU(rx, lastPacket(t, newer.ProtectVideo(au)), au) {
		t.Fatal("new")
	}
	for _, f := range fragments[1:] {
		if _, ok := rx.UnprotectVideo(f); ok {
			t.Fatal("late")
		}
	}
	stats := rx.TakeReassemblyStats()
	if stats.SSRCSwitches != 1 || stats.SSRCSwitchPartialDropped != 1 || stats.RetiredSSRCIgnored != uint32(len(fragments)-1) || stats.Depacketizer.AccessUnitsCompleted != 1 {
		t.Fatalf("%+v", stats)
	}
	if rx.TakeReassemblyStats() != (VideoReassemblyStats{}) {
		t.Fatal("taking the counters starts them again from zero")
	}
	third := renumberedVideo(t, key, a, b, 0x00FF_00FF)
	au = videoAU(60)
	if !deliversAU(rx, lastPacket(t, third.ProtectVideo(au)), au) {
		t.Fatal("third")
	}
	stats = rx.TakeReassemblyStats()
	if stats.SSRCSwitches != 1 || stats.SSRCSwitchPartialDropped != 0 {
		t.Fatalf("%+v", stats)
	}
}

func TestAStreamThatResumesPastTheGraceReclaimsReassembly(t *testing.T) {
	key := seqKey()
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	original := mustVideo(t, videoParams(key, a, b))
	replacement := renumberedVideo(t, key, a, b, 0x0F0F_0F0F)
	rx := mustVideo(t, videoParams(key, b, a))
	au := videoAU(60)
	if !deliversAU(rx, lastPacket(t, original.ProtectVideo(au)), au) {
		t.Fatal("original")
	}
	if !deliversAU(rx, lastPacket(t, replacement.ProtectVideo(au)), au) {
		t.Fatal("replacement")
	}
	delivered := 0
	for i := uint32(0); i < retiredSSRCGracePackets+4; i++ {
		if deliversAU(rx, lastPacket(t, original.ProtectVideo(au)), au) {
			delivered++
		}
	}
	if delivered < 3 {
		t.Fatalf("the resumed stream must take reassembly back, got %d", delivered)
	}
}

func liveStreamKeeps(t *testing.T, rx, live *VideoPipeline) {
	t.Helper()
	au := videoAU(60)
	delivered := 0
	for i := 0; i < 8; i++ {
		if deliversAU(rx, lastPacket(t, live.ProtectVideo(au)), au) {
			delivered++
		}
	}
	if delivered != 8 {
		t.Fatalf("the live stream must keep reassembly, delivered %d", delivered)
	}
}

func TestALoneStragglerPastTheGraceDoesNotTakeReassemblyFromTheLiveStream(t *testing.T) {
	key := seqKey()
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	original := mustVideo(t, videoParams(key, a, b))
	replacement := renumberedVideo(t, key, a, b, 0x0F0F_0F0F)
	rx := mustVideo(t, videoParams(key, b, a))
	au := videoAU(60)
	if !deliversAU(rx, lastPacket(t, original.ProtectVideo(au)), au) {
		t.Fatal("original")
	}
	for i := uint32(0); i < retiredSSRCGracePackets+4; i++ {
		rx.UnprotectVideo(lastPacket(t, replacement.ProtectVideo(au)))
	}
	rx.UnprotectVideo(lastPacket(t, original.ProtectVideo(au)))
	liveStreamKeeps(t, rx, replacement)
}

func TestAResumedPlaneDoesNotCompleteAReclaimBegunBeforeIt(t *testing.T) {
	key := seqKey()
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	original := mustVideo(t, videoParams(key, a, b))
	replacement := renumberedVideo(t, key, a, b, 0x0F0F_0F0F)
	rx := mustVideo(t, videoParams(key, b, a))
	au := videoAU(60)
	if !deliversAU(rx, lastPacket(t, original.ProtectVideo(au)), au) {
		t.Fatal("original")
	}
	for i := uint32(0); i < retiredSSRCGracePackets+4; i++ {
		rx.UnprotectVideo(lastPacket(t, replacement.ProtectVideo(au)))
	}
	for i := uint32(0); i < retiredSSRCResumePackets-1; i++ {
		rx.UnprotectVideo(lastPacket(t, original.ProtectVideo(au)))
	}
	rx.resetReassembly()
	if _, ok := rx.UnprotectVideo(lastPacket(t, original.ProtectVideo(au))); ok {
		t.Fatal("a straggler must not take the resumed plane on a run built before the reset")
	}
	liveStreamKeeps(t, rx, replacement)
}

func TestAStragglerFromAnOlderStreamDoesNotTakeReassemblyEither(t *testing.T) {
	key := seqKey()
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	first := mustVideo(t, videoParams(key, a, b))
	second := renumberedVideo(t, key, a, b, 0x0F0F_0F0F)
	third := renumberedVideo(t, key, a, b, 0x00FF_00FF)
	rx := mustVideo(t, videoParams(key, b, a))
	au := videoAU(60)
	if !deliversAU(rx, lastPacket(t, first.ProtectVideo(au)), au) {
		t.Fatal("first")
	}
	for i := 0; i < 4; i++ {
		rx.UnprotectVideo(lastPacket(t, second.ProtectVideo(au)))
	}
	for i := uint32(0); i < retiredSSRCGracePackets+4; i++ {
		rx.UnprotectVideo(lastPacket(t, third.ProtectVideo(au)))
	}
	rx.UnprotectVideo(lastPacket(t, first.ProtectVideo(au)))
	liveStreamKeeps(t, rx, third)
}

func TestVideoPipelineRejectsOversizedAUBeforePacketization(t *testing.T) {
	pipe := mustVideo(t, videoParams(seqKey(), "111111111111111:0@lid", "222222222222222:0@lid"))
	if len(pipe.ProtectVideo(make([]byte, h264.MaxAuBytes+1))) != 0 {
		t.Fatal("oversized")
	}
	h, _ := media.ParseRTPHeader(lastPacket(t, pipe.ProtectVideo(videoAU(10))))
	if h.SequenceNumber != 0 {
		t.Fatal("sequence consumed")
	}
}

func TestVideoPipelineKeepsParameterSetsFirstOnTheWire(t *testing.T) {
	key := seqKey()
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, a, b))
	rx := mustVideo(t, videoParams(key, b, a))
	au := slices.Concat([]byte{0, 0, 0, 1, 0x69, 0xf0}, []byte{0, 0, 0, 1, 0x67, 0x42, 0x00, 0x1f}, []byte{0, 0, 0, 1, 0x68, 0xce, 0x06, 0xe2}, []byte{0, 0, 0, 1, 0x65, 1, 2, 3})
	var received [][]byte
	for _, p := range tx.ProtectVideo(au) {
		if frame, ok := rx.UnprotectVideo(p); ok {
			received = frame
		}
	}
	if len(received) != 1 {
		t.Fatal("marker packet completes the access unit")
	}
	var nalTypes []uint8
	for nal := range h264.SplitAnnexB(received[0]) {
		nalTypes = append(nalTypes, h264.NalUnitType(nal))
	}
	if !slices.Equal(nalTypes, []uint8{7, 8, 5}) {
		t.Fatal(nalTypes)
	}
}

func TestVideoProtectUsesSelfLIDAndVideoHeaders(t *testing.T) {
	key := seqKey()
	self, peer := "111111111111111:0@lid", "222222222222222:0@lid"
	pipe := mustVideo(t, videoParams(key, self, peer))
	au := videoAU(10)
	packets := pipe.ProtectVideo(au)
	if len(packets) != 1 {
		t.Fatal("one packet")
	}
	withoutTag := packets[0][:len(packets[0])-warp.MITagLen]
	header, _ := media.ParseRTPHeader(withoutTag)
	if header.PayloadType != media.RTPPayloadTypeH264 || !header.Marker || header.SequenceNumber != 0 || !header.HasVideoExtension || header.VideoExtension.MediaFrameInfo != media.VideoMediaFrameInfoIDR {
		t.Fatalf("%+v", header)
	}
	headerLen, _ := media.RTPHeaderByteLength(withoutTag)
	keys, _ := srtp.DeriveE2EKeys(key, self)
	if !bytes.Equal(withoutTag[headerLen:], srtp.CryptPayload(&keys, header.SSRC, 0, 0, au[4:])) {
		t.Fatal("video send must key on self LID")
	}
}

func TestProtectedIDROpensWithSTAPAParameterSets(t *testing.T) {
	key := seqKey()
	self, peer := "111111111111111:0@lid", "222222222222222:0@lid"
	pipe := mustVideo(t, videoParams(key, self, peer))
	sps := []byte{0x67, 0x42, 0xc0, 0x1f, 0x08, 0x80}
	pps := []byte{0x68, 0xce, 0x06, 0xe2}
	au := slices.Concat([]byte{0, 0, 0, 1}, sps, []byte{0, 0, 0, 1}, pps, []byte{0, 0, 0, 1, 0x65, 0x01, 0x02, 0x03})
	packets := pipe.ProtectVideo(au)
	if len(packets) != 2 {
		t.Fatal("STAP-A plus the IDR slice")
	}
	keys, _ := srtp.DeriveE2EKeys(key, self)
	first := packets[0][:len(packets[0])-warp.MITagLen]
	header, _ := media.ParseRTPHeader(first)
	if header.PayloadType != media.RTPPayloadTypeH264 || header.Marker || header.VideoExtension.MediaFrameInfo != media.VideoMediaFrameInfoIDR {
		t.Fatal("first header")
	}
	headerLen, _ := media.RTPHeaderByteLength(first)
	stap := []byte{0x78}
	stap = binary.BigEndian.AppendUint16(stap, uint16(len(sps)))
	stap = append(stap, sps...)
	stap = binary.BigEndian.AppendUint16(stap, uint16(len(pps)))
	stap = append(stap, pps...)
	if !bytes.Equal(first[headerLen:], srtp.CryptPayload(&keys, header.SSRC, 0, 0, stap)) {
		t.Fatal("stap")
	}
	last := packets[1][:len(packets[1])-warp.MITagLen]
	header, _ = media.ParseRTPHeader(last)
	if header.PayloadType != media.RTPPayloadTypeH264 || !header.Marker || header.VideoExtension.MediaFrameInfo != media.VideoMediaFrameInfoIDR {
		t.Fatal("last header")
	}
	headerLen, _ = media.RTPHeaderByteLength(last)
	if !bytes.Equal(last[headerLen:], srtp.CryptPayload(&keys, header.SSRC, 1, 0, []byte{0x65, 0x01, 0x02, 0x03})) {
		t.Fatal("slice")
	}
}

func TestUprightVideoFrameInfoIsConstantAcrossEveryAUFragment(t *testing.T) {
	pipe := mustVideo(t, videoParams(seqKey(), "111111111111111:0@lid", "222222222222222:0@lid"))
	check := func(packets [][]byte, info uint8) {
		t.Helper()
		if len(packets) <= 1 {
			t.Fatal("fragments")
		}
		for _, p := range packets {
			h, ok := media.ParseRTPHeader(p)
			if !ok || !h.HasVideoExtension || h.VideoExtension.MediaFrameInfo != info {
				t.Fatal("frame info")
			}
		}
	}
	check(pipe.ProtectVideo(videoAU(3_000)), 0x08)
	delta := []byte{0, 0, 0, 1, 0x41}
	for i := 0; i < 3_000; i++ {
		delta = append(delta, byte(i%251))
	}
	check(pipe.ProtectVideo(delta), 0x00)
}

func TestVideoForgedTagRejectedAndStreamSurvives(t *testing.T) {
	key := seqKey()
	a, b := "111111111111111:0@lid", "222222222222222:0@lid"
	tx := mustVideo(t, videoParams(key, a, b))
	rx := mustVideo(t, videoParams(key, b, a))
	au := videoAU(50)
	packets := tx.ProtectVideo(au)
	forged := bytes.Clone(packets[0])
	binary.BigEndian.PutUint16(forged[2:4], binary.BigEndian.Uint16(forged[2:4])+0x4000)
	if _, ok := rx.UnprotectVideo(forged); ok {
		t.Fatal("tampered video packet must fail authentication")
	}
	if !deliversAU(rx, packets[0], au) {
		t.Fatal("legit packet still decrypts after the forgery")
	}
	if _, ok := rx.UnprotectVideo(nil); ok {
		t.Fatal("empty")
	}
	if _, ok := rx.UnprotectVideo(fill(0xff, 9)); ok {
		t.Fatal("garbage")
	}
}

func TestVideoRekeyRecvSwitchesToAnsweringDevice(t *testing.T) {
	key := seqKey()
	caller, base, answering := "111111111111111:0@lid", "222222222222222:0@lid", "222222222222222:2@lid"
	answerer := mustVideo(t, videoParams(key, answering, caller))
	callerRx := mustVideo(t, videoParams(key, caller, base))
	au := videoAU(60)
	if _, ok := callerRx.UnprotectVideo(answerer.ProtectVideo(au)[0]); ok {
		t.Fatal("base-LID keys must reject the companion's video")
	}
	if !callerRx.RekeyRecv(key, answering) {
		t.Fatal("rekey")
	}
	if !deliversAU(callerRx, answerer.ProtectVideo(au)[0], au) {
		t.Fatal("rekeyed")
	}
	if callerRx.RekeyRecv(make([]byte, 4), answering) {
		t.Fatal("malformed key")
	}
}

func TestVideoPipelineRejectsBadSetup(t *testing.T) {
	key := seqKey()
	lid := "222222222222222:0@lid"
	for _, mutate := range []func(*VideoPipelineParams){
		func(p *VideoPipelineParams) { p.WarpMITagLen = 0 },
		func(p *VideoPipelineParams) { p.WarpMITagLen = 21 },
		func(p *VideoPipelineParams) { p.TSStride = 0 },
		func(p *VideoPipelineParams) { p.CallKey = make([]byte, 8) },
	} {
		p := videoParams(key, lid, lid)
		mutate(&p)
		if _, ok := NewVideoPipeline(p); ok {
			t.Fatal("bad setup accepted")
		}
	}
	if len(mustVideo(t, videoParams(key, lid, lid)).ProtectVideo(nil)) != 0 {
		t.Fatal("Empty AU produces no packets")
	}
}

func TestTimedVideoInputPreservesACaptureGapInRTP(t *testing.T) {
	const stride = 6_000
	lid := "222222222222222:0@lid"
	p := videoParams(seqKey(), lid, lid)
	p.SSRC = 0x1234_5678
	p.TSStride = stride
	pipe := mustVideo(t, p)
	au := []byte{0, 0, 0, 1, 0x65, 1, 2, 3}
	first, _ := media.ParseRTPHeader(lastPacket(t, pipe.ProtectVideo(au)))
	if first.Timestamp != 0 {
		t.Fatal("first")
	}
	pipe.setVideoTimestamp(stride * 3)
	after, _ := media.ParseRTPHeader(lastPacket(t, pipe.ProtectVideo(au)))
	if after.Timestamp != stride*3 {
		t.Fatal("gap")
	}
}

func TestControlPlaneSignalingAndCryptoWithoutMedia(t *testing.T) {
	peer := types.NewJID("222222222222222", types.HiddenUserServer)
	call := signaling.NewIncomingCallSession("CID", peer, peer)
	if call.Phase() != signaling.CallPhaseRinging || !call.TransitionTo(signaling.CallPhaseConnecting) || !call.TransitionTo(signaling.CallPhaseActive) || !call.TransitionTo(signaling.CallPhaseEnded) {
		t.Fatal("lifecycle")
	}
	if _, ok := NewMediaPipeline(MediaPipelineParams{CallKey: seqKey(), SelfLID: "111@lid", PeerLID: "222@lid", SSRC: 0x1234, SamplesPerPacket: 960, WarpMITagLen: warp.MITagLen}); !ok {
		t.Fatal("key derivation must succeed on the control plane")
	}
}
