package engine

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/srtp"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/stun"
)

func localVideoSSRC() uint32 {
	return stun.DeriveVideoParticipantSSRC("CID", stun.FormatE2ESRTPParticipantID(mSelfLID))
}

func lastPeerKeyframeRequest(t *testing.T, eng *CallEngine, callKey []byte, localSSRC uint32) []byte {
	t.Helper()
	for _, p := range transmits(mOutputs(eng)) {
		if s, ok := media.ParseRTCPSenderSSRC(p); ok && s == localSSRC && media.ClassifyRelayPacket(p) == media.RelayPacketRTCP {
			transport, _ := srtp.DeriveSRTCPKeys(callKey, mSelfLID)
			plain, _, ok := srtp.UnprotectSRTCP(&transport, localSSRC, p)
			if !ok {
				t.Fatal("unprotect")
			}
			return plain
		}
	}
	t.Fatal("a PLI on the video stream")
	return nil
}

func peerKeyframeRequests(t *testing.T, eng *CallEngine, callKey []byte, localSSRC uint32) [][]byte {
	t.Helper()
	transport, _ := srtp.DeriveSRTCPKeys(callKey, mSelfLID)
	var out [][]byte
	for _, p := range transmits(mOutputs(eng)) {
		if s, ok := media.ParseRTCPSenderSSRC(p); !ok || s != localSSRC || media.ClassifyRelayPacket(p) != media.RelayPacketRTCP {
			continue
		}
		plain, _, ok := srtp.UnprotectSRTCP(&transport, localSSRC, p)
		if !ok {
			continue
		}
		if len(plain) >= 12 && plain[1] == media.RTCPPTPSFB && plain[0]&0x0f == 1 {
			out = append(out, plain)
		}
	}
	return out
}

func TestRequestPeerKeyframeSendsAPLIForTheStreamBeingReassembled(t *testing.T) {
	cfg := mConfig(true)
	cfg.EnableVideo = true
	callKey := cfg.CallKey
	local := localVideoSSRC()
	peer := peerVideoSSRC()
	eng := mEngineFrom(t, cfg)
	eng.Start(0, 1_700_000_000_000)
	mDrain(eng)
	eng.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, eng)})
	mDrain(eng)
	if eng.RequestPeerKeyframe(100, MediaKeyframeCoalesced) {
		t.Fatal("no stream yet")
	}
	pv := mPeerVideoPipe(t)
	eng.HandleInput(101, RelayPacketInput{Packet: lastPkt(pv.ProtectVideo(videoAU(100)))})
	mDrain(eng)
	if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
		t.Fatal("request")
	}
	plain := lastPeerKeyframeRequest(t, eng, callKey, local)
	if !bytes.Equal(plain[:4], []byte{0x91, media.RTCPPTPSFB, 0, 2}) || !bytes.Equal(plain[4:8], be32(local)) || !bytes.Equal(plain[8:12], be32(peer)) || len(plain) != 12 {
		t.Fatalf("%x", plain)
	}
	summary, _ := media.SummarizeRTCP(plain)
	if !summary.UsesWhatsAppProfileExtension || !requestsKeyframe(summary.Feedback, peer) {
		t.Fatal("summary")
	}
}

func TestACallPromotedToAGroupStopsAskingAboutItsDirectStream(t *testing.T) {
	eng, _ := videoEngineWithInboundStream(t)
	if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
		t.Fatal("the direct plane has a stream to ask about")
	}
	update := mGroupUpdate(t, "video")
	if _, err := eng.ApplyGroupUpdate(2_000, &update); err != nil {
		t.Fatal(err)
	}
	mDrain(eng)
	if !eng.IsGroup() {
		t.Fatal("group")
	}
	if _, ok := eng.media.video.pipe.inboundSSRC(); !ok {
		t.Fatal("inbound ssrc kept")
	}
	if len(eng.group.registry.videoStreams()) != 0 {
		t.Fatal("no group streams")
	}
	if eng.RequestPeerKeyframe(1_000_000, MediaKeyframeCoalesced) || eng.MediaStats().PeerKeyframeRequests != 1 {
		t.Fatal("stops asking")
	}
}

func TestAResumedVideoPlaneHasNoStreamToAskAbout(t *testing.T) {
	eng, _ := videoEngineWithInboundStream(t)
	if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
		t.Fatal("request")
	}
	eng.DisableVideo()
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	if 1_500-200 <= minPeerKeyframeIntervalMS {
		t.Fatal("premise")
	}
	if eng.RequestPeerKeyframe(1_500, MediaKeyframeCoalesced) {
		t.Fatal("a plane with no authenticated inbound stream has nothing to ask about")
	}
}

func TestANewInboundStreamDoesNotInheritThePreviousThrottle(t *testing.T) {
	eng, pv := videoEngineWithInboundStream(t)
	if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
		t.Fatal("request")
	}
	eng.DisableVideo()
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	eng.HandleInput(400, RelayPacketInput{Packet: lastPkt(pv.ProtectVideo(videoAU(200)))})
	mDrain(eng)
	if !eng.RequestPeerKeyframe(400, MediaKeyframeCoalesced) {
		t.Fatal("fresh stream")
	}
}

func TestAPeerThatRenumbersMidCallIsNotThrottledByTheDepartedStream(t *testing.T) {
	eng, pv := videoEngineWithInboundStream(t)
	if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
		t.Fatal("request")
	}
	renumbered := mPeerVideoPipeWithSSRC(t, pv.SendSSRC()^0x5A5A_5A5A)
	eng.HandleInput(300, RelayPacketInput{Packet: lastPkt(renumbered.ProtectVideo(videoAU(200)))})
	mDrain(eng)
	if !eng.RequestPeerKeyframe(400, MediaKeyframeCoalesced) {
		t.Fatal("the throttle belongs to the stream that ended, not to this one")
	}
}

func TestAGapInThePeersVideoAsksForAKeyframeAndIsCounted(t *testing.T) {
	callKey := mCallKey()
	local := localVideoSSRC()
	eng, pv := videoEngineWithInboundStream(t)
	packets := func(count int) [][]byte {
		var out [][]byte
		for i := 0; i < count; i++ {
			out = append(out, pv.ProtectVideo(videoDeltaAU(100))...)
		}
		return out
	}
	for i, p := range packets(3) {
		eng.HandleInput(stats.Millis(200+i), RelayPacketInput{Packet: p})
	}
	if len(peerKeyframeRequests(t, eng, callKey, local)) != 0 || eng.MediaStats().VideoRTPLost != 0 {
		t.Fatal("clean")
	}
	next := packets(4)
	late := next[1]
	next = append(next[:1], next[3:]...)
	for i, p := range next {
		eng.HandleInput(stats.Millis(300+i), RelayPacketInput{Packet: p})
	}
	if len(peerKeyframeRequests(t, eng, callKey, local)) != 0 {
		t.Fatal("held")
	}
	eng.HandleInput(301+stats.Millis(media.HoldMS), TimeoutInput{})
	if len(peerKeyframeRequests(t, eng, callKey, local)) != 1 || eng.MediaStats().VideoRTPLost != 2 {
		t.Fatal("gap")
	}
	eng.HandleInput(450, RelayPacketInput{Packet: late})
	after := packets(2)
	eng.HandleInput(500, RelayPacketInput{Packet: after[1]})
	if len(peerKeyframeRequests(t, eng, callKey, local)) != 0 || eng.MediaStats().VideoRTPLost != 3 {
		t.Fatal(eng.MediaStats().VideoRTPLost)
	}
}

func receiveAfterVideoGap(eng *CallEngine, peer *VideoPipeline, gap int, now stats.Millis) {
	for i := 0; i < gap; i++ {
		peer.ProtectVideo(videoDeltaAU(100))
	}
	for _, p := range peer.ProtectVideo(videoDeltaAU(100)) {
		eng.HandleInput(now, RelayPacketInput{Packet: p})
	}
	if gap > 0 {
		eng.HandleInput(now+stats.Millis(media.HoldMS), TimeoutInput{})
	}
}

func TestVideoReassemblyCountersReachMediaStats(t *testing.T) {
	eng, peer := videoEngineWithInboundStream(t)
	if eng.MediaStats().VideoAccessUnitsCompleted != 1 {
		t.Fatal("first")
	}
	for _, p := range peer.ProtectVideo(videoDeltaAU(100)) {
		eng.HandleInput(200, RelayPacketInput{Packet: p})
	}
	fragments := peer.ProtectVideo(videoDeltaAU(3_000))
	if len(fragments) <= 3 {
		t.Fatal("fragmented")
	}
	fragments = append(fragments[:1], fragments[2:]...)
	for _, p := range fragments {
		eng.HandleInput(300, RelayPacketInput{Packet: p})
	}
	for _, p := range peer.ProtectVideo(videoDeltaAU(100)) {
		eng.HandleInput(400, RelayPacketInput{Packet: p})
	}
	s := eng.MediaStats()
	if s.VideoRTPLost != 1 || s.VideoAccessUnitsCompleted != 3 || s.VideoFUDroppedSequenceGap != 1 || s.VideoFUOrphanFragments != uint32(len(fragments)-1) || s.VideoAccessUnitsEmpty != 1 || s.VideoAccessUnitsWithoutMarker != 0 || s.VideoSSRCSwitches != 0 {
		t.Fatalf("%+v", s)
	}
	if !strings.Contains(fmt.Sprintf("%+v", s), "VideoFUDroppedSequenceGap:1") {
		t.Fatal("report")
	}
}

func TestHeldVideoIsReleasedOnTheTimer(t *testing.T) {
	eng, peer := videoEngineWithInboundStream(t)
	mDrain(eng)
	peer.ProtectVideo(videoDeltaAU(100))
	for _, p := range peer.ProtectVideo(videoDeltaAU(100)) {
		eng.HandleInput(300, RelayPacketInput{Packet: p})
	}
	if len(videoPlayouts(mOutputs(eng))) != 0 {
		t.Fatal("held")
	}
	if d, ok := eng.PollTimeout(); !ok || d > 300+stats.Millis(media.HoldMS) {
		t.Fatal(d)
	}
	eng.HandleInput(300+stats.Millis(media.HoldMS), TimeoutInput{})
	if len(videoPlayouts(mOutputs(eng))) == 0 {
		t.Fatal("released")
	}
	s := eng.MediaStats()
	if s.VideoGapsSkipped != 1 || s.PeerKeyframeRequests != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestALargeVideoGapStillCountsAndRequestsRecovery(t *testing.T) {
	eng, peer := videoEngineWithInboundStream(t)
	receiveAfterVideoGap(eng, peer, 3001, 200)
	if eng.MediaStats().VideoRTPLost != 3001 || eng.MediaStats().PeerKeyframeRequests != 1 {
		t.Fatalf("%+v", eng.MediaStats())
	}
	receiveAfterVideoGap(eng, peer, 0, 300)
	if eng.MediaStats().VideoRTPLost != 3001 {
		t.Fatal("stable")
	}
}

func TestSuppressedVideoLossRequestsRecoveryOnTheTimer(t *testing.T) {
	eng, peer := videoEngineWithInboundStream(t)
	if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
		t.Fatal("request")
	}
	for _, p := range peer.ProtectVideo(videoAU(100)) {
		eng.HandleInput(300, RelayPacketInput{Packet: p})
	}
	receiveAfterVideoGap(eng, peer, 1, 400)
	if eng.MediaStats().PeerKeyframeRequests != 1 {
		t.Fatal("suppressed")
	}
	v := eng.media.video
	if !v.hasPeerKeyframePending || v.peerKeyframePending.deadline != 1200 {
		t.Fatal("pending")
	}
	eng.keepaliveDeadline = stats.Never
	eng.rtcpDeadline = stats.Never
	eng.media.playoutDeadline = stats.Never
	eng.health = stats.NewAudioHealthWatch()
	if d, ok := eng.PollTimeout(); !ok || d != 1200 {
		t.Fatal(d)
	}
	eng.HandleInput(1199, TimeoutInput{})
	if eng.MediaStats().PeerKeyframeRequests != 1 {
		t.Fatal("early")
	}
	eng.HandleInput(1200, TimeoutInput{})
	if eng.MediaStats().PeerKeyframeRequests != 2 {
		t.Fatal("retry")
	}
	eng.HandleInput(2200, TimeoutInput{})
	if eng.MediaStats().PeerKeyframeRequests != 2 {
		t.Fatal("one pending loss causes one retry")
	}
}

func TestParameterSetsDoNotCancelPendingVideoRecovery(t *testing.T) {
	eng, peer := videoEngineWithInboundStream(t)
	if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
		t.Fatal("request")
	}
	receiveAfterVideoGap(eng, peer, 1, 300)
	parameters := []byte{0, 0, 0, 1, 0x67, 0x42, 0, 0x1e, 0, 0, 0, 1, 0x68, 0xce}
	if !h264.AuIsKeyframe(parameters) || h264.AuHasIDR(parameters) {
		t.Fatal("premise")
	}
	packets := peer.ProtectVideo(parameters)
	if len(packets) == 0 {
		t.Fatal("packets")
	}
	for _, p := range packets {
		eng.HandleInput(400, RelayPacketInput{Packet: p})
	}
	found := false
	for _, v := range videoPlayouts(mOutputs(eng)) {
		if v.Frame.Keyframe && !h264.AuHasIDR(v.Frame.Data) {
			found = true
		}
	}
	if !found {
		t.Fatal("parameter sets reached the application's video sink")
	}
	eng.HandleInput(1200, TimeoutInput{})
	if eng.MediaStats().PeerKeyframeRequests != 2 {
		t.Fatal("parameter sets cannot repair the missing reference picture")
	}
}

func TestALaterKeyframeCancelsPendingVideoRecovery(t *testing.T) {
	eng, peer := videoEngineWithInboundStream(t)
	if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
		t.Fatal("request")
	}
	receiveAfterVideoGap(eng, peer, 1, 300)
	for _, p := range peer.ProtectVideo(videoAU(100)) {
		eng.HandleInput(400, RelayPacketInput{Packet: p})
	}
	if eng.media.video.hasPeerKeyframePending {
		t.Fatal("cancelled")
	}
	eng.HandleInput(1200, TimeoutInput{})
	if eng.MediaStats().PeerKeyframeRequests != 1 {
		t.Fatal("no retry")
	}
}

func TestVideoGapTrackingHandlesWrapAndDoesNotMoveBackForLatePackets(t *testing.T) {
	eng, _ := videoEngineWithInboundStream(t)
	video := eng.media.video
	stream, ok := video.pipe.inboundSSRC()
	if !ok {
		t.Fatal("stream")
	}
	video.inboundExpected = ssrcSequence{ssrc: stream, sequence: 0xFFFF}
	video.hasInboundExpected = true
	if video.missingBefore(stream, 0) != 1 || video.missingBefore(stream, 0xFFFF) != 0 || video.missingBefore(stream, 1) != 0 || video.missingBefore(stream, 3003) != 3001 {
		t.Fatal("missing")
	}
}

func TestDowngradingVideoCancelsASuppressedRecoveryRequest(t *testing.T) {
	eng, peer := videoEngineWithInboundStream(t)
	if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
		t.Fatal("request")
	}
	receiveAfterVideoGap(eng, peer, 1, 300)
	eng.DisableVideo()
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	eng.HandleInput(1200, TimeoutInput{})
	if eng.MediaStats().PeerKeyframeRequests != 1 {
		t.Fatal("cancelled")
	}
	receiveAfterVideoGap(eng, peer, 0, 1300)
	if eng.MediaStats().VideoRTPLost != 1 {
		t.Fatal(eng.MediaStats().VideoRTPLost)
	}
}

func TestARekeyForgetsSequenceExpectationAndPendingRecovery(t *testing.T) {
	eng, peer := videoEngineWithInboundStream(t)
	receiveAfterVideoGap(eng, peer, 100, 200)
	receiveAfterVideoGap(eng, peer, 1, 300)
	before := eng.MediaStats().VideoRTPLost
	if !eng.RekeyRecv(mPeerLID) {
		t.Fatal("rekey")
	}
	if eng.media.video.hasInboundExpected || eng.media.video.hasPeerKeyframePending {
		t.Fatal("forgotten")
	}
	restarted := mPeerVideoPipe(t)
	receiveAfterVideoGap(eng, restarted, 0, 400)
	receiveAfterVideoGap(eng, restarted, 1, 500)
	if eng.MediaStats().VideoRTPLost != before+1 || eng.MediaStats().PeerKeyframeRequests != 2 {
		t.Fatalf("%+v", eng.MediaStats())
	}
}

func TestPeerKeyframeRequestsAreThrottled(t *testing.T) {
	eng, _ := videoEngineWithInboundStream(t)
	if !eng.RequestPeerKeyframe(1_000, MediaKeyframeCoalesced) || eng.RequestPeerKeyframe(1_000, MediaKeyframeCoalesced) {
		t.Fatal("first")
	}
	if eng.RequestPeerKeyframe(1_000+minPeerKeyframeIntervalMS-1, MediaKeyframeCoalesced) {
		t.Fatal("throttled")
	}
	if !eng.RequestPeerKeyframe(1_000+minPeerKeyframeIntervalMS, MediaKeyframeCoalesced) {
		t.Fatal("after interval")
	}
}

func TestAnImmediatePeerKeyframeRequestSkipsTheCoalescingInterval(t *testing.T) {
	eng, _ := videoEngineWithInboundStream(t)
	pastTheFloor := 1_000 + minImmediatePeerKeyframeIntervalMS
	if !eng.RequestPeerKeyframe(1_000, MediaKeyframeCoalesced) {
		t.Fatal("first")
	}
	if eng.RequestPeerKeyframe(pastTheFloor, MediaKeyframeCoalesced) {
		t.Fatal("coalesced throttled")
	}
	if !eng.RequestPeerKeyframe(pastTheFloor, MediaKeyframeImmediate) {
		t.Fatal("immediate")
	}
	if eng.RequestPeerKeyframe(pastTheFloor+1, MediaKeyframeCoalesced) {
		t.Fatal("after immediate")
	}
}

func TestImmediatePeerKeyframeRequestsAreStillBounded(t *testing.T) {
	eng, _ := videoEngineWithInboundStream(t)
	for i := 0; i < 64; i++ {
		eng.RequestPeerKeyframe(1_000, MediaKeyframeImmediate)
	}
	if len(peerKeyframeRequests(t, eng, mCallKey(), localVideoSSRC())) != 1 {
		t.Fatal("a burst at one instant is one request, whatever the urgency")
	}
	if eng.RequestPeerKeyframe(1_000+minImmediatePeerKeyframeIntervalMS-1, MediaKeyframeImmediate) {
		t.Fatal("floor")
	}
	if !eng.RequestPeerKeyframe(1_000+minImmediatePeerKeyframeIntervalMS, MediaKeyframeImmediate) {
		t.Fatal("past floor")
	}
}

func TestARekeyedPlaneDoesNotInheritThePreviousStreamsThrottle(t *testing.T) {
	eng, _ := videoEngineWithInboundStream(t)
	if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
		t.Fatal("request")
	}
	if !eng.RekeyRecv(mPeerLID) {
		t.Fatal("rekey")
	}
	answering := mPeerVideoPipe(t)
	eng.HandleInput(300, RelayPacketInput{Packet: lastPkt(answering.ProtectVideo(videoAU(200)))})
	mDrain(eng)
	if !eng.RequestPeerKeyframe(400, MediaKeyframeCoalesced) {
		t.Fatal("the stamp belongs to the device that left")
	}
}

func TestAResumedPlaneStillIgnoresAStragglerFromADepartedStream(t *testing.T) {
	eng, departed := videoEngineWithInboundStream(t)
	live := mPeerVideoPipeWithSSRC(t, departed.SendSSRC()^0x5A5A_5A5A)
	eng.HandleInput(300, RelayPacketInput{Packet: lastPkt(live.ProtectVideo(videoAU(100)))})
	mDrain(eng)
	eng.DisableVideo()
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	eng.HandleInput(400, RelayPacketInput{Packet: lastPkt(departed.ProtectVideo(videoAU(100)))})
	mDrain(eng)
	if eng.RequestPeerKeyframe(500, MediaKeyframeImmediate) {
		t.Fatal("a departed stream is not something to ask about")
	}
	eng.HandleInput(600, RelayPacketInput{Packet: lastPkt(live.ProtectVideo(videoAU(100)))})
	mDrain(eng)
	if !eng.RequestPeerKeyframe(700, MediaKeyframeCoalesced) {
		t.Fatal("live")
	}
	requests := peerKeyframeRequests(t, eng, mCallKey(), localVideoSSRC())
	if len(requests) != 1 || binary.BigEndian.Uint32(requests[0][8:12]) != live.SendSSRC() {
		t.Fatal("the request names the stream the peer is sending")
	}
}

func TestADisabledVideoPlaneNeverAsksThePeerForAKeyframe(t *testing.T) {
	eng, _ := videoEngineWithInboundStream(t)
	if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
		t.Fatal("request")
	}
	eng.DisableVideo()
	if eng.RequestPeerKeyframe(1_000_000, MediaKeyframeImmediate) {
		t.Fatal("disabled")
	}
	audioOnly := mEngine(t, true)
	audioOnly.Start(0, 1_700_000_000_000)
	mDrain(audioOnly)
	if audioOnly.RequestPeerKeyframe(1_000_000, MediaKeyframeImmediate) {
		t.Fatal("audio only")
	}
}

func TestSenderReportUsesUnixWallclockNotMonotonicTime(t *testing.T) {
	const unixStartMS = 1_700_000_000_250
	eng := mEngine(t, true)
	eng.Start(100, unixStartMS)
	mDrain(eng)
	eng.HandleInput(100, RelayPacketInput{Packet: allocationSuccess(t, eng)})
	mDrain(eng)
	eng.HandleInput(100+rtcpMS, TimeoutInput{})
	rtcp := rtcpTransmits(mOutputs(eng))
	if len(rtcp) == 0 {
		t.Fatal("RTCP tick emits an audio Sender Report")
	}
	senderSSRC, _ := media.ParseRTCPSenderSSRC(rtcp[0])
	keys, _ := srtp.DeriveSRTCPKeys(mCallKey(), mSelfLID)
	plain, _, ok := srtp.UnprotectSRTCP(&keys, senderSSRC, rtcp[0])
	if !ok {
		t.Fatal("unprotect")
	}
	if binary.BigEndian.Uint32(plain[8:12]) != uint32(2_208_988_800+(unixStartMS+uint64(rtcpMS))/1000) {
		t.Fatal("ntp")
	}
}

func TestAuthenticatedReceiverReportIdentifiesLocalVideoSSRC(t *testing.T) {
	cfg := mConfig(true)
	cfg.EnableVideo = true
	audioSSRC := cfg.SSRC
	videoSSRC := localVideoSSRC()
	peerSSRC := peerAudioSSRC()
	rr := []byte{0x82, media.RTCPPTRR, 0, 13}
	rr = append(rr, be32(peerSSRC)...)
	for _, reported := range []uint32{audioSSRC, videoSSRC} {
		rr = append(rr, be32(reported)...)
		rr = append(rr, make([]byte, 20)...)
	}
	rr = append(rr, 0x81, media.RTCPPTPSFB, 0, 2)
	rr = append(rr, be32(peerSSRC)...)
	rr = append(rr, be32(videoSSRC)...)
	peerKeys, _ := srtp.DeriveSRTCPKeys(cfg.CallKey, mPeerLID)
	protected := srtp.ProtectSRTCP(&peerKeys, peerSSRC, 0, rr)
	eng := mEngineFrom(t, cfg)
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	eng.HandleInput(1, RelayPacketInput{Packet: protected})
	ev, ok := firstEvent[RTCPReceivedEvent](mOutputs(eng))
	if !ok || !slices.Equal(ev.PacketTypes, []uint8{media.RTCPPTRR, media.RTCPPTPSFB}) || ev.SenderSSRC != peerSSRC || !ev.ReportsAudio || !ev.ReportsVideo || !slices.Contains(ev.ReferencedSSRCs, audioSSRC) || !slices.Contains(ev.ReferencedSSRCs, videoSSRC) {
		t.Fatalf("%+v", ev)
	}
	if !slices.ContainsFunc(ev.Feedback, func(f media.RTCPFeedback) bool {
		return f.PacketType == media.RTCPPTPSFB && f.Fmt == 1 && f.MediaSSRC == videoSSRC && len(f.FCI) == 0
	}) {
		t.Fatal("feedback")
	}
	eng.HandleInput(2, VideoFrameInput{AccessUnit: videoDeltaAU(200)})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("PLI must suppress dependent AUs until recovery")
	}
	eng.HandleInput(3, VideoFrameInput{AccessUnit: videoAU(200)})
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("the next IDR must recover transmission")
	}
	forged := append([]byte(nil), protected...)
	forged[len(forged)-1] ^= 1
	eng.HandleInput(4, RelayPacketInput{Packet: forged})
	if countEvents[RTCPReceivedEvent](mOutputs(eng)) != 0 {
		t.Fatal("forged SRTCP must be dropped")
	}
	eng.HandleInput(5, VideoFrameInput{AccessUnit: videoDeltaAU(200)})
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("forged feedback must not re-arm keyframe recovery")
	}
}

func h264Packets(outs []Output) [][]byte {
	var out [][]byte
	for _, o := range outs {
		var p []byte
		switch v := o.(type) {
		case TransmitOutput:
			p = v.Packet
		case RetransmitVideoOutput:
			p = v.Packet
		default:
			continue
		}
		if h, ok := media.ParseRTPHeader(p); ok && h.PayloadType == media.RTPPayloadTypeH264 {
			out = append(out, p)
		}
	}
	return out
}

func rtpSeq(p []byte) uint16 {
	h, _ := media.ParseRTPHeader(p)
	return h.SequenceNumber
}

func TestANackForOurVideoSendsTheSamePacketsAgain(t *testing.T) {
	cfg := mConfig(true)
	cfg.EnableVideo = true
	videoSSRC := localVideoSSRC()
	peerSSRC := peerAudioSSRC()
	peerKeys, _ := srtp.DeriveSRTCPKeys(cfg.CallKey, mPeerLID)
	srtcpIndex := uint32(0)
	type row struct{ first, following uint16 }
	nack := func(byte0 byte, rows []row) []byte {
		packet := []byte{byte0, media.RTCPPTRTPFB, 0, byte(2 + len(rows))}
		packet = append(packet, be32(peerSSRC)...)
		packet = append(packet, be32(videoSSRC)...)
		for _, r := range rows {
			packet = binary.BigEndian.AppendUint16(packet, r.first)
			packet = binary.BigEndian.AppendUint16(packet, r.following)
		}
		if byte0&0x20 != 0 {
			packet[3]++
			packet = append(packet, 0, 0, 0, 4)
		}
		srtcpIndex++
		return srtp.ProtectSRTCP(&peerKeys, peerSSRC, srtcpIndex, packet)
	}
	eng := mEngineFrom(t, cfg)
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	eng.HandleInput(1, VideoFrameInput{AccessUnit: videoAU(4000)})
	sent := h264Packets(mOutputs(eng))
	if len(sent) < 4 {
		t.Fatal("the keyframe spans several packets")
	}
	neverSent := rtpSeq(sent[0]) - 100
	eng.HandleInput(2, RelayPacketInput{Packet: nack(0x91, []row{{rtpSeq(sent[1]), 1}, {neverSent, 0}})})
	resent := h264Packets(mOutputs(eng))
	if len(resent) != 2 || !bytes.Equal(resent[0], sent[1]) || !bytes.Equal(resent[1], sent[2]) {
		t.Fatal("the very packets that were lost, byte for byte")
	}
	if s := eng.MediaStats(); s.VideoNACKRequested != 3 || s.VideoRetransmitted != 2 {
		t.Fatalf("%+v", s)
	}
	for at := stats.Millis(3); at < 6; at++ {
		eng.HandleInput(at, RelayPacketInput{Packet: nack(0x81, []row{{rtpSeq(sent[1]), 0}})})
	}
	if r := h264Packets(mOutputs(eng)); len(r) != 1 || !bytes.Equal(r[0], sent[1]) {
		t.Fatal("bounded resends")
	}
	if eng.MediaStats().VideoRetransmitted != 3 {
		t.Fatal("retransmitted")
	}
	eng.HandleInput(6, RelayPacketInput{Packet: nack(0xb1, []row{{rtpSeq(sent[2]), 0}})})
	if r := h264Packets(mOutputs(eng)); len(r) != 1 || !bytes.Equal(r[0], sent[2]) {
		t.Fatal("padded nack")
	}
	if eng.MediaStats().VideoNACKRequested != 7 {
		t.Fatal("padding is not another request")
	}
	eng.GateVideoOutbound()
	eng.HandleInput(7, RelayPacketInput{Packet: nack(0x91, []row{{rtpSeq(sent[3]), 0}})})
	if len(h264Packets(mOutputs(eng))) != 0 {
		t.Fatal("gated")
	}
	eng.DisableVideo()
	eng.HandleInput(8, RelayPacketInput{Packet: nack(0x91, []row{{rtpSeq(sent[3]), 0}})})
	if len(h264Packets(mOutputs(eng))) != 0 {
		t.Fatal("disabled")
	}
	if s := eng.MediaStats(); s.VideoNACKRequested != 9 || s.VideoRetransmitted != 4 {
		t.Fatalf("%+v", s)
	}
}

func TestAOneToOneCallSendsVideoFECOnItsOwnStreamAndAdaptsItToLoss(t *testing.T) {
	cfg := mConfig(true)
	cfg.EnableVideo = true
	selfID := stun.FormatE2ESRTPParticipantID(cfg.SelfLID)
	videoSSRC := stun.DeriveVideoParticipantSSRC(cfg.CallID, selfID)
	fecSSRC := stun.DeriveWasmParticipantSSRC(cfg.CallID, selfID, stun.VideoFECSSRCSlotWord)
	peerSSRC := peerAudioSSRC()
	split := func(outs []Output) (video, fec [][]byte) {
		for _, p := range transmits(outs) {
			h, ok := media.ParseRTPHeader(p)
			if !ok {
				continue
			}
			switch h.PayloadType {
			case media.RTPPayloadTypeH264:
				video = append(video, p)
			case media.RTPPayloadTypeVideoFEC:
				fec = append(fec, p)
			}
		}
		return
	}
	eng := mEngineFrom(t, cfg)
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	eng.HandleInput(1, VideoFrameInput{AccessUnit: videoAU(20_000)})
	video, fec := split(mOutputs(eng))
	if len(video) < 16 || len(fec) != len(video)/8 {
		t.Fatal(len(video), len(fec))
	}
	if g, ok := eng.VideoFECGroupSize(); !ok || g != 8 {
		t.Fatal(g)
	}
	for i, p := range fec {
		h, _ := media.ParseRTPHeader(p)
		if h.SSRC != fecSSRC || h.SequenceNumber != uint16(i+1) || !h.Marker {
			t.Fatalf("%+v", h)
		}
	}
	if eng.MediaStats().VideoFECSent != 0 || eng.MediaStats().VideoFECBytesSent != 0 {
		t.Fatal("generation is not a transport write")
	}
	peerKeys, _ := srtp.DeriveSRTCPKeys(cfg.CallKey, mPeerLID)
	report := func(fractionLost uint8, index uint32) []byte {
		rr := []byte{0x81, media.RTCPPTRR, 0, 7}
		rr = append(rr, be32(peerSSRC)...)
		rr = append(rr, be32(videoSSRC)...)
		rr = append(rr, fractionLost, 0, 0, 3)
		rr = append(rr, make([]byte, 16)...)
		return srtp.ProtectSRTCP(&peerKeys, peerSSRC, index, rr)
	}
	eng.HandleInput(2, RelayPacketInput{Packet: report(26, 1)})
	mDrain(eng)
	if g, _ := eng.VideoFECGroupSize(); g != 4 {
		t.Fatal(g)
	}
	eng.HandleInput(3, VideoFrameInput{AccessUnit: videoDeltaAU(20_000)})
	video, fec = split(mOutputs(eng))
	if len(fec) != 3*(len(video)/12) {
		t.Fatal(len(video), len(fec))
	}
	eng.HandleInput(4, RelayPacketInput{Packet: report(0, 2)})
	mDrain(eng)
	if g, _ := eng.VideoFECGroupSize(); g != 8 {
		t.Fatal(g)
	}
	held := eng.media.video.sent.packets
	if len(held) == 0 {
		t.Fatal("held")
	}
	for _, p := range held {
		if p.packet[1]&0x7f != media.RTPPayloadTypeH264 {
			t.Fatal("history holds only video")
		}
	}
	eng.SetVideoFEC(media.DisabledVideoFECConfig())
	eng.HandleInput(5, VideoFrameInput{AccessUnit: videoDeltaAU(20_000)})
	video, fec = split(mOutputs(eng))
	if len(video) == 0 || len(fec) != 0 {
		t.Fatal("disabled")
	}
	if _, ok := eng.VideoFECGroupSize(); ok {
		t.Fatal("no group")
	}
	eng.SetVideoFEC(media.DefaultVideoFECConfig())
	eng.HandleInput(6, VideoFrameInput{AccessUnit: videoDeltaAU(20_000)})
	_, fec = split(mOutputs(eng))
	if len(fec) == 0 || rtpSeq(fec[0]) <= 1 {
		t.Fatal("sequence numbers continue under the same keys")
	}
}

func TestNacksNameThePacketsTheirBitmaskFollowsOnOurStreamOnly(t *testing.T) {
	const videoSSRC = 0x1122_3344
	nack := func(mediaSSRC uint32, fci []byte) media.RTCPFeedback {
		return media.RTCPFeedback{PacketType: media.RTCPPTRTPFB, Fmt: 1, SenderSSRC: 0x99aa_bbcc, MediaSSRC: mediaSSRC, FCI: fci}
	}
	if got := nackedVideoSequences([]media.RTCPFeedback{nack(videoSSRC, []byte{0xff, 0xff, 0x80, 0x01})}, videoSSRC); !slices.Equal(got, []uint16{65535, 0, 15}) {
		t.Fatal(got)
	}
	if len(nackedVideoSequences([]media.RTCPFeedback{nack(0x5566_7788, []byte{0, 1, 0, 0})}, videoSSRC)) != 0 {
		t.Fatal("a NACK about another stream is not ours to answer")
	}
	pli := nack(videoSSRC, []byte{0, 1, 0, 0})
	pli.PacketType = media.RTCPPTPSFB
	if len(nackedVideoSequences([]media.RTCPFeedback{pli}, videoSSRC)) != 0 {
		t.Fatal("pli")
	}
}

func lastPkt(p [][]byte) []byte {
	return p[len(p)-1]
}
