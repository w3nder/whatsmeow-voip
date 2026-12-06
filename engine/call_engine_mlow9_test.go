package engine

import (
	"bytes"
	"encoding/binary"
	"math"
	"slices"
	"testing"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/mlow"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/srtp"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/stun"
	"github.com/w3nder/whatsmeow-voip/warp"
)

func mlowToneFrames(t *testing.T, count uint32) [][]byte {
	enc := mlow.NewEncoder()
	out := make([][]byte, 0, count)
	for n := uint32(0); n < count; n++ {
		out = append(out, mEncode(t, enc, mTone(n, 0.07)))
	}
	return out
}

func allocatedVideoEngine(t *testing.T, direction signaling.CallDirection) *CallEngine {
	t.Helper()
	cfg := mConfig(true)
	cfg.Direction = direction
	cfg.EnableVideo = true
	eng := mEngineFrom(t, cfg)
	eng.Start(0, 0)
	mDrain(eng)
	eng.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, eng)})
	mDrain(eng)
	return eng
}

func enginePlayoutPeak(eng *CallEngine, from stats.Millis, ticks stats.Millis) int16 {
	var peak int16
	for k := stats.Millis(1); k <= ticks; k++ {
		eng.HandleInput(from+k*PlayoutMS, TimeoutInput{})
		peak = max(peak, playoutPeak(mOutputs(eng)))
	}
	return peak
}

func peerE2EKeys(t *testing.T) srtp.E2EKeys {
	t.Helper()
	keys, ok := srtp.DeriveE2EKeys(mCallKey(), stun.FormatE2ESRTPParticipantID(mPeerLID))
	if !ok {
		t.Fatal("peer keys")
	}
	return keys
}

func TestMLOWOnItsSeparatePayloadTypeBecomesSound(t *testing.T) {
	eng := mAllocatedEngine(t)
	peerTx := mPeerPipeline(t)
	if !peerTx.SetAudioPayloadType(media.RTPPayloadTypeMLOWSeparate) {
		t.Fatal("pt")
	}
	for n, frame := range mlowToneFrames(t, 3) {
		eng.HandleInput(stats.Millis(n)+1, RelayPacketInput{Packet: peerTx.ProtectAudio(frame)})
		mDrain(eng)
	}
	s := eng.MediaStats()
	if s.RTPPayloadTypeUnexpected != 0 || s.RTPReceived != 3 || s.AudioFramesDecoded == 0 {
		t.Fatalf("%+v", s)
	}
	if enginePlayoutPeak(eng, 10, 10) <= 0 {
		t.Fatal("the peer is heard")
	}
}

func TestAVideoArrivalDecodesPendingRepairAudioInTimestampOrder(t *testing.T) {
	frames := mlowToneFrames(t, 3)
	var carriers [][]byte
	for n, frame := range frames {
		carriers = append(carriers, peerPacketCarryingAudio(t, media.RTPPayloadTypeH264, peerVideoSSRC(), 100+uint16(n), []byte{0x65, 1, 2, 3}, plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, 10+uint16(n), frame)))
	}
	keys := peerE2EKeys(t)
	var plaintexts [][]byte
	for _, p := range carriers {
		h, _ := media.ParseRTPHeader(p)
		start, _ := media.RTPHeaderByteLength(p)
		plain := append([]byte(nil), p[:len(p)-warp.MITagLen]...)
		srtp.CryptPayloadInPlace(&keys, h.SSRC, h.SequenceNumber, 0, plain[start:])
		plaintexts = append(plaintexts, plain)
	}
	repair, ok := media.EncodeFECPayload([][]byte{plaintexts[1], plaintexts[2]})
	if !ok {
		t.Fatal("fec")
	}
	repairPacket := peerPacketCarryingAudio(t, media.RTPPayloadTypeVideoFEC, 0x0bad_f00d, 1, repair, nil)
	lossless := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
	for n, frame := range frames {
		lossless.onPiggybackedAudio(10+stats.Millis(n), plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, 10+uint16(n), frame))
	}
	expected := lossless.media.pcm.jitter
	for _, arriving := range []int{1, 2} {
		eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
		eng.HandleInput(10, RelayPacketInput{Packet: carriers[0]})
		eng.HandleInput(11, RelayPacketInput{Packet: repairPacket})
		decoded := eng.MediaStats().AudioFramesDecoded
		if decoded == 0 || eng.MediaStats().VideoFECRecovered != 0 {
			t.Fatal("before")
		}
		eng.HandleInput(12, RelayPacketInput{Packet: carriers[arriving]})
		s := eng.MediaStats()
		if s.VideoFECRecovered != 1 || s.AudioFramesDecoded != decoded*3 || s.PiggybackedAudioReceived != 3 {
			t.Fatalf("%+v", s)
		}
		if !slices.Equal(eng.media.pcm.jitter, expected) {
			t.Fatalf("PCM must match lossless timestamp order for arriving carrier %d", arriving)
		}
	}
}

func TestRecoveredAudioDoesNotRewindTheDecoder(t *testing.T) {
	eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
	frames := mlowToneFrames(t, 3)
	audio := func(seq uint16, frame []byte) []byte {
		return plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, seq, frame)
	}
	eng.onPiggybackedAudio(10, audio(12, frames[1]))
	decoded := eng.MediaStats().AudioFramesDecoded
	queued := eng.jitterLen()
	if decoded == 0 {
		t.Fatal("decoded")
	}
	eng.onRecoveredAudio(20, audio(11, frames[0]))
	if eng.MediaStats().AudioFramesDecoded != decoded || eng.jitterLen() != queued || eng.MediaStats().RTPReceived != 1 {
		t.Fatal("no rewind")
	}
	eng.onRecoveredAudio(30, audio(13, frames[2]))
	if eng.MediaStats().AudioFramesDecoded <= decoded || eng.MediaStats().RTPReceived != 2 {
		t.Fatal("forward")
	}
}

func TestRecoveredAudioTimestampOrderWrapsAndResetsWithSSRC(t *testing.T) {
	eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
	frame := mlowToneFrames(t, 1)[0]
	audio := func(seq uint16, timestamp, ssrc uint32) []byte {
		p := plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, seq, frame)
		binary.BigEndian.PutUint32(p[4:8], timestamp)
		binary.BigEndian.PutUint32(p[8:12], ssrc)
		return p
	}
	eng.onPiggybackedAudio(10, audio(65535, math.MaxUint32-959, peerAudioSSRC()))
	eng.onRecoveredAudio(20, audio(0, 0, peerAudioSSRC()))
	if eng.MediaStats().RTPReceived != 2 {
		t.Fatal("wrap forward")
	}
	decoded := eng.MediaStats().AudioFramesDecoded
	eng.onRecoveredAudio(30, audio(65534, math.MaxUint32-1919, peerAudioSSRC()))
	eng.onRecoveredAudio(31, audio(1, 0, peerAudioSSRC()))
	if eng.MediaStats().RTPReceived != 2 || eng.MediaStats().AudioFramesDecoded != decoded {
		t.Fatal("stale")
	}
	eng.onRecoveredAudio(40, audio(1, math.MaxUint32-1919, peerAudioSSRC()+1))
	if eng.MediaStats().RTPReceived != 3 {
		t.Fatal("new ssrc")
	}
}

func TestAudioThePeerCarriesInsideItsVideoBecomesSound(t *testing.T) {
	eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
	nal := []byte{0x65, 0x88, 0x84, 0x00, 0x33, 0xff}
	want := append([]byte{0, 0, 0, 1}, nal...)
	for n, frame := range mlowToneFrames(t, 3) {
		seq := uint16(n) + 1
		packet := peerPacketCarryingAudio(t, media.RTPPayloadTypeH264, peerVideoSSRC(), seq, nal, plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, seq, frame))
		eng.HandleInput(stats.Millis(seq)+1, RelayPacketInput{Packet: packet})
		got := playoutFrames(mOutputs(eng))
		if len(got) != 1 || !bytes.Equal(got[0].Data, want) {
			t.Fatal("frame")
		}
	}
	s := eng.MediaStats()
	if s.VideoRTPReceived != 3 || s.PiggybackedAudioReceived != 3 || s.RTPReceived != 3 || s.RTPPayloadTypeUnexpected != 0 || s.AudioFramesDecoded == 0 {
		t.Fatalf("%+v", s)
	}
	if enginePlayoutPeak(eng, 10, 10) <= 0 {
		t.Fatal("the peer is heard")
	}
}

func TestAudioCarriedByThePeersFECStreamBecomesSound(t *testing.T) {
	eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
	fecSSRC := stun.DeriveWasmParticipantSSRC("CID", stun.FormatE2ESRTPParticipantID(mPeerLID), 3)
	for n, frame := range mlowToneFrames(t, 3) {
		seq := uint16(n) + 1
		packet := peerPacketCarryingAudio(t, 98, fecSSRC, seq, bytesRepeat(0xfe, 24), plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, seq, frame))
		eng.HandleInput(stats.Millis(seq)+1, RelayPacketInput{Packet: packet})
		mDrain(eng)
	}
	s := eng.MediaStats()
	if s.RTPPayloadTypeUnexpected != 3 || s.LastUnexpectedPayloadType != 98 || s.AuxiliaryRTPAuthenticated != 3 || s.PiggybackedAudioReceived != 3 || s.AudioFramesDecoded == 0 {
		t.Fatalf("%+v", s)
	}
	if enginePlayoutPeak(eng, 10, 10) <= 0 {
		t.Fatal("the peer is heard")
	}
}

func TestAudioInsideVideoIsHeardEvenWithoutAVideoPlane(t *testing.T) {
	eng := mAllocatedEngine(t)
	if eng.IsVideoEnabled() {
		t.Fatal("no video")
	}
	for n, frame := range mlowToneFrames(t, 3) {
		seq := uint16(n) + 1
		packet := peerPacketCarryingAudio(t, media.RTPPayloadTypeH264, peerVideoSSRC(), seq, []byte{0x41, 1, 2, 3}, plainPeerAudio(media.RTPPayloadTypeMLOW, seq, frame))
		eng.HandleInput(stats.Millis(seq)+1, RelayPacketInput{Packet: packet})
		if len(playoutFrames(mOutputs(eng))) != 0 {
			t.Fatal("no plane, no picture")
		}
	}
	if eng.MediaStats().PiggybackedAudioReceived != 3 || enginePlayoutPeak(eng, 10, 10) <= 0 {
		t.Fatal("the peer is heard")
	}
}

func TestAPiggybackedPacketOutsideTheProfileIsCountedAndNamed(t *testing.T) {
	eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
	packet := peerPacketCarryingAudio(t, media.RTPPayloadTypeH264, peerVideoSSRC(), 1, []byte{0x65, 1, 2}, plainPeerAudio(111, 1, []byte{0xfc, 1, 2, 3}))
	eng.HandleInput(2, RelayPacketInput{Packet: packet})
	mDrain(eng)
	s := eng.MediaStats()
	if s.PiggybackedAudioReceived != 0 || s.RTPPayloadTypeUnexpected != 1 || s.LastUnexpectedPayloadType != 111 {
		t.Fatalf("%+v", s)
	}
}

func TestVideoThatFailsItsTagIsCountedRatherThanDroppedUnseen(t *testing.T) {
	eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
	peer := mPeerVideoPipe(t)
	good := lastPkt(peer.ProtectVideo(videoAU(100)))
	forged := append([]byte(nil), good...)
	forged[len(forged)-1] ^= 0xff
	eng.HandleInput(2, RelayPacketInput{Packet: forged})
	eng.HandleInput(3, RelayPacketInput{Packet: good})
	mDrain(eng)
	s := eng.MediaStats()
	if s.VideoSRTPUnprotectFailed != 1 || s.VideoRTPReceived != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestAnAnsweredOutgoingVideoCallHearsTheAudioItsPeerCarriesInVideo(t *testing.T) {
	eng := allocatedVideoEngine(t, signaling.CallDirectionOutgoing)
	if !eng.RekeyRecv(mPeerLID) {
		t.Fatal("rekey")
	}
	eng.PeerAnswered(2)
	nal := []byte{0x65, 0x88, 0x84, 0x00, 0x33, 0xff}
	for n, frame := range mlowToneFrames(t, 4) {
		seq := uint16(n) + 1
		packet := peerPacketCarryingAudio(t, media.RTPPayloadTypeH264, peerVideoSSRC(), seq, nal, plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, seq, frame))
		eng.HandleInput(stats.Millis(seq)+2, RelayPacketInput{Packet: packet})
		mDrain(eng)
	}
	s := eng.MediaStats()
	if s.VideoRTPReceived != 4 || s.PiggybackedAudioReceived != 4 || s.AudioFramesDecoded == 0 {
		t.Fatalf("%+v", s)
	}
	if enginePlayoutPeak(eng, 10, 12) <= 0 {
		t.Fatal("the peer is heard")
	}
	var all []Output
	for k := stats.Millis(0); k < 60; k++ {
		eng.HandleInput(200+k*100, TimeoutInput{})
		all = append(all, mOutputs(eng)...)
		if k%10 == 0 {
			seq := 10 + uint16(k)
			packet := peerPacketCarryingAudio(t, media.RTPPayloadTypeH264, peerVideoSSRC(), seq, nal, plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, seq, mlowToneFrames(t, 1)[0]))
			eng.HandleInput(200+k*100, RelayPacketInput{Packet: packet})
			all = append(all, mOutputs(eng)...)
		}
	}
	if countEvents[AudioReceptionStalledEvent](all) != 0 {
		t.Fatal("audio inside video is audio arriving")
	}
}

func carrierAtROCOne(t *testing.T, packet []byte, seq uint16) []byte {
	keys := peerE2EKeys(t)
	packet = append([]byte(nil), packet[:len(packet)-warp.MITagLen]...)
	start, _ := media.RTPHeaderByteLength(packet)
	srtp.CryptPayloadInPlace(&keys, peerVideoSSRC(), seq, 0, packet[start:])
	srtp.CryptPayloadInPlace(&keys, peerVideoSSRC(), seq, 1, packet[start:])
	return warp.AppendMITag(keys.AuthKey[:], packet, 1, warp.MITagLen)
}

func peerAudioAtROC(t *testing.T, seq uint16, roc uint32, payload []byte) []byte {
	keys := peerE2EKeys(t)
	packet := plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, seq, payload)
	start, _ := media.RTPHeaderByteLength(packet)
	srtp.CryptPayloadInPlace(&keys, peerAudioSSRC(), seq, roc, packet[start:])
	return warp.AppendMITag(keys.AuthKey[:], packet, roc, warp.MITagLen)
}

func carriedAudioAcrossAWrapAnd(t *testing.T, eng *CallEngine, transition func(*CallEngine)) uint32 {
	tone := mlowToneFrames(t, 1)[0]
	carrier := func(outer uint16, roc uint32, inner uint16) []byte {
		packet := peerPacketCarryingAudio(t, media.RTPPayloadTypeH264, peerVideoSSRC(), outer, []byte{0x65, 1, 2, 3}, plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, inner, tone))
		if roc == 1 {
			return carrierAtROCOne(t, packet, outer)
		}
		return packet
	}
	for n, c := range []struct {
		outer uint16
		roc   uint32
	}{{65534, 0}, {65535, 0}, {0, 1}} {
		eng.HandleInput(stats.Millis(n)+2, RelayPacketInput{Packet: carrier(c.outer, c.roc, uint16(n)+1)})
		mDrain(eng)
	}
	if eng.MediaStats().PiggybackedAudioReceived != 3 {
		t.Fatal(eng.MediaStats().PiggybackedAudioReceived)
	}
	transition(eng)
	mDrain(eng)
	eng.HandleInput(10, RelayPacketInput{Packet: carrier(1, 1, 4)})
	mDrain(eng)
	return eng.MediaStats().PiggybackedAudioReceived
}

func TestCarriedAudioSurvivesADowngradeAfterTheVideoWraps(t *testing.T) {
	eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
	if carriedAudioAcrossAWrapAnd(t, eng, func(e *CallEngine) { e.DisableVideo() }) != 4 {
		t.Fatal("the inactive plane keeps the stream's ROC")
	}
}

func TestCarriedAudioSurvivesTheFirstUpgradeAfterTheVideoWraps(t *testing.T) {
	eng := mAllocatedEngine(t)
	if eng.IsVideoEnabled() {
		t.Fatal("no video")
	}
	received := carriedAudioAcrossAWrapAnd(t, eng, func(e *CallEngine) {
		if !e.EnableVideo() {
			t.Fatal("enable")
		}
	})
	if received != 4 {
		t.Fatal("the new plane adopts the stream's ROC")
	}
}

func TestACarrierReplayedAfterADowngradeIsNotHeardAgain(t *testing.T) {
	eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
	tone := mlowToneFrames(t, 1)[0]
	packet := peerPacketCarryingAudio(t, media.RTPPayloadTypeH264, peerVideoSSRC(), 1, []byte{0x65, 1, 2, 3}, plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, 1, tone))
	eng.HandleInput(2, RelayPacketInput{Packet: packet})
	mDrain(eng)
	if eng.MediaStats().PiggybackedAudioReceived != 1 {
		t.Fatal("first")
	}
	eng.DisableVideo()
	eng.HandleInput(3, RelayPacketInput{Packet: packet})
	mDrain(eng)
	if eng.MediaStats().PiggybackedAudioReceived != 1 {
		t.Fatal("replay")
	}
}

func TestVideoWithoutAnActivePlaneCountsInvalidTags(t *testing.T) {
	eng := mAllocatedEngine(t)
	peer := mPeerVideoPipe(t)
	packet := lastPkt(peer.ProtectVideo(videoAU(100)))
	packet[len(packet)-1] ^= 1
	eng.HandleInput(2, RelayPacketInput{Packet: packet})
	mDrain(eng)
	if eng.MediaStats().VideoSRTPUnprotectFailed != 1 {
		t.Fatal("counted")
	}
}

func TestAGroupCallNamesItsUnexpectedPayloadType(t *testing.T) {
	eng, epoch := mGroupEngine(t, false)
	peer := mGroupPeerAudio(t, epoch)
	if !peer.SetAudioPayloadType(98) {
		t.Fatal("pt")
	}
	eng.HandleInput(2, RelayPacketInput{Packet: peer.ProtectAudio([]byte{0x50, 1, 2})})
	mDrain(eng)
	if eng.MediaStats().RTPPayloadTypeUnexpected != 1 || eng.MediaStats().LastUnexpectedPayloadType != 98 {
		t.Fatalf("%+v", eng.MediaStats())
	}
}

func TestTheSameAudioInTwoCarriersIsDecodedOnce(t *testing.T) {
	eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
	tone := mlowToneFrames(t, 1)[0]
	audio := plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, 7, tone)
	samples := 0
	for _, seq := range []uint16{1, 2} {
		eng.HandleInput(stats.Millis(seq)+1, RelayPacketInput{Packet: peerPacketCarryingAudio(t, media.RTPPayloadTypeH264, peerVideoSSRC(), seq, []byte{0x65, 1, 2, 3}, audio)})
		mDrain(eng)
		if seq == 1 {
			samples = eng.jitterLen()
			if samples == 0 {
				t.Fatal("samples")
			}
		} else if eng.jitterLen() != samples {
			t.Fatal("decoded twice")
		}
	}
	if eng.MediaStats().PiggybackedAudioReceived != 1 {
		t.Fatal("once")
	}
}

func TestAudioHeardStandaloneIsNotHeardAgainInsideVideo(t *testing.T) {
	eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
	tone := mlowToneFrames(t, 1)[0]
	eng.HandleInput(2, RelayPacketInput{Packet: peerAudioAtROC(t, 7, 0, tone)})
	mDrain(eng)
	samples := eng.jitterLen()
	if samples == 0 {
		t.Fatal("samples")
	}
	packet := peerPacketCarryingAudio(t, media.RTPPayloadTypeH264, peerVideoSSRC(), 1, []byte{0x65, 1, 2, 3}, plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, 7, tone))
	eng.HandleInput(3, RelayPacketInput{Packet: packet})
	mDrain(eng)
	if eng.jitterLen() != samples || eng.MediaStats().PiggybackedAudioReceived != 0 {
		t.Fatal("not again")
	}
}

func TestStandaloneAudioAfterAWrapOnlyCarriedAudioSawStillAuthenticates(t *testing.T) {
	eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
	tone := mlowToneFrames(t, 1)[0]
	eng.HandleInput(2, RelayPacketInput{Packet: peerAudioAtROC(t, 0, 0, tone)})
	mDrain(eng)
	for n, inner := range []uint16{30000, 60000, 24464} {
		packet := peerPacketCarryingAudio(t, media.RTPPayloadTypeH264, peerVideoSSRC(), uint16(n)+1, []byte{0x65, 1, 2, 3}, plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, inner, tone))
		eng.HandleInput(stats.Millis(n)+3, RelayPacketInput{Packet: packet})
		mDrain(eng)
	}
	if eng.MediaStats().PiggybackedAudioReceived != 3 {
		t.Fatal("carried")
	}
	eng.HandleInput(10, RelayPacketInput{Packet: peerAudioAtROC(t, 30000, 1, tone)})
	mDrain(eng)
	s := eng.MediaStats()
	if s.SRTPUnprotectFailed != 0 || s.RTPReceived != 5 {
		t.Fatalf("%+v", s)
	}
}

func TestCarriedAudioBeforeTheLocalOriginDoesNotPoisonReplay(t *testing.T) {
	eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
	tone := mlowToneFrames(t, 1)[0]
	for n, inner := range []uint16{0, 65535, 1, 2} {
		packet := peerPacketCarryingAudio(t, media.RTPPayloadTypeH264, peerVideoSSRC(), uint16(n)+1, []byte{0x65, 1, 2, 3}, plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, inner, tone))
		eng.HandleInput(stats.Millis(n)+2, RelayPacketInput{Packet: packet})
		mDrain(eng)
	}
	if eng.MediaStats().PiggybackedAudioReceived != 3 {
		t.Fatal(eng.MediaStats().PiggybackedAudioReceived)
	}
	eng.HandleInput(10, RelayPacketInput{Packet: peerAudioAtROC(t, 3, 0, tone)})
	mDrain(eng)
	if eng.MediaStats().RTPReceived != 4 || eng.MediaStats().SRTPUnprotectFailed != 0 {
		t.Fatalf("%+v", eng.MediaStats())
	}
}

func engineInState(t *testing.T, state int) *CallEngine {
	if state == 2 {
		return mAllocatedEngine(t)
	}
	eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
	if state == 1 {
		eng.DisableVideo()
	}
	return eng
}

func TestReplayedVideoIsNotAnAuthenticationFailure(t *testing.T) {
	for state := 0; state < 3; state++ {
		eng := engineInState(t, state)
		peer := mPeerVideoPipe(t)
		packet := lastPkt(peer.ProtectVideo(videoAU(100)))
		for _, now := range []stats.Millis{2, 3} {
			eng.HandleInput(now, RelayPacketInput{Packet: packet})
			mDrain(eng)
		}
		if eng.MediaStats().VideoRTPReceived != 1 || eng.MediaStats().VideoSRTPUnprotectFailed != 0 {
			t.Fatalf("state %d: %+v", state, eng.MediaStats())
		}
	}
}

func TestFailedAudioCarriersReportAuthenticationFailure(t *testing.T) {
	for _, c := range []struct {
		pt    uint8
		state int
	}{{media.RTPPayloadTypeH264, 0}, {media.RTPPayloadTypeH264, 1}, {media.RTPPayloadTypeH264, 2}, {98, 0}} {
		eng := engineInState(t, c.state)
		var all []Output
		for n := uint16(0); n < 80; n++ {
			packet := peerPacketCarryingAudio(t, c.pt, peerVideoSSRC(), n, []byte{0x65, 1, 2, 3}, plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, n, []byte{0x50, 1, 2}))
			packet[len(packet)-1] ^= 1
			now := stats.Millis(n)*60 + 1
			eng.HandleInput(now, RelayPacketInput{Packet: packet})
			all = append(all, mOutputs(eng)...)
			eng.HandleInput(now+60, TimeoutInput{})
			all = append(all, mOutputs(eng)...)
		}
		if countEvents[AudioReceptionStalledEvent](all) != 0 {
			t.Fatalf("%+v stalled", c)
		}
		found := false
		for _, ev := range events(all) {
			if s, ok := ev.(AudioSilentEvent); ok && s.DominantReason == stats.AuthenticationFailing {
				found = true
			}
		}
		if !found {
			t.Fatalf("%+v authentication", c)
		}
	}
}

func TestPureVideoDoesNotHideAnAudioStall(t *testing.T) {
	for _, offset := range []*uint16{nil, u16p(0), u16p(4), u16p(5)} {
		eng := allocatedVideoEngine(t, signaling.CallDirectionIncoming)
		peer := mPeerVideoPipe(t)
		var all []Output
		for n := uint16(0); n < 80; n++ {
			var packet []byte
			if offset != nil {
				packet = peerPacketCarryingAudio(t, media.RTPPayloadTypeH264, peerVideoSSRC(), n, []byte{0x65, 1, 2, 3}, nil)
				binary.BigEndian.PutUint16(packet[19:21], *offset)
			} else {
				packet = lastPkt(peer.ProtectVideo(videoAU(100)))
			}
			packet[len(packet)-1] ^= 1
			now := stats.Millis(n)*60 + 1
			eng.HandleInput(now, RelayPacketInput{Packet: packet})
			all = append(all, mOutputs(eng)...)
			eng.HandleInput(now+60, TimeoutInput{})
			all = append(all, mOutputs(eng)...)
		}
		if countEvents[AudioReceptionStalledEvent](all) == 0 {
			t.Fatal("stall")
		}
		if eng.MediaStats().SRTPUnprotectFailed != 0 || eng.MediaStats().VideoSRTPUnprotectFailed != 80 {
			t.Fatalf("%+v", eng.MediaStats())
		}
	}
}

func TestReplayedAuxiliaryAudioIsNotAnAuthenticationFailure(t *testing.T) {
	eng := mAllocatedEngine(t)
	tone := mlowToneFrames(t, 1)[0]
	packet := peerPacketCarryingAudio(t, 98, peerVideoSSRC(), 1, []byte{0x65, 1, 2, 3}, plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, 7, tone))
	for _, now := range []stats.Millis{2, 3} {
		eng.HandleInput(now, RelayPacketInput{Packet: packet})
		mDrain(eng)
	}
	s := eng.MediaStats()
	if s.AuxiliaryRTPAuthenticated != 1 || s.PiggybackedAudioReceived != 1 || s.SRTPUnprotectFailed != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestCarriedAudioBeforeStandaloneIsNotAnAuthenticationFailure(t *testing.T) {
	for _, pt := range []uint8{media.RTPPayloadTypeH264, 98} {
		eng := mAllocatedEngine(t)
		tone := mlowToneFrames(t, 1)[0]
		carrier := peerPacketCarryingAudio(t, pt, peerVideoSSRC(), 1, []byte{0x65, 1, 2, 3}, plainPeerAudio(media.RTPPayloadTypeMLOWSeparate, 7, tone))
		eng.HandleInput(2, RelayPacketInput{Packet: carrier})
		mDrain(eng)
		samples := eng.jitterLen()
		if samples == 0 {
			t.Fatal("samples")
		}
		standalone := peerAudioAtROC(t, 7, 0, tone)
		for _, now := range []stats.Millis{3, 4} {
			eng.HandleInput(now, RelayPacketInput{Packet: standalone})
			mDrain(eng)
		}
		s := eng.MediaStats()
		if eng.jitterLen() != samples || s.PiggybackedAudioReceived != 1 || s.RTPReceived != 1 || s.SRTPUnprotectFailed != 0 {
			t.Fatalf("pt %d: %+v", pt, s)
		}
	}
}
