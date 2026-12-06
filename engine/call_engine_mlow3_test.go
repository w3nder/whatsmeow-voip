package engine

import (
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

func withoutVideoFrameInfo(t *testing.T, packet, callKey []byte) []byte {
	t.Helper()
	header, ok := media.ParseRTPHeader(packet)
	if !ok {
		t.Fatal("header")
	}
	payloadStart, _ := media.RTPHeaderByteLength(packet)
	header.HasVideoExtension = false
	header.VideoExtension = media.VideoRTPExtension{}
	result := media.AppendRTPHeader(nil, header)
	result = append(result, packet[payloadStart:len(packet)-warp.MITagLen]...)
	keys, ok := srtp.DeriveE2EKeys(callKey, stun.FormatE2ESRTPParticipantID(mPeerLID))
	if !ok {
		t.Fatal("keys")
	}
	return warp.AppendMITag(keys.AuthKey[:], result, 0, warp.MITagLen)
}

func TestGroupSenderReportsUpdateOnlyTheMatchingReceptionStream(t *testing.T) {
	eng, epoch := mGroupEngine(t, true)
	peerID := stun.FormatE2ESRTPParticipantID(mPeerLID)
	audio := mGroupPeerAudio(t, epoch)
	video := mGroupPeerVideo(t, epoch)
	eng.HandleInput(1, RelayPacketInput{Packet: audio.ProtectAudio([]byte{0xF8, 0xFF, 0xFE})})
	for _, p := range video.ProtectVideo(videoAU(100)) {
		eng.HandleInput(2, RelayPacketInput{Packet: p})
	}
	mDrain(eng)
	eng.HandleInput(100, RelayPacketInput{Packet: audio.audioSenderReport(1_700_000_000_000, 0, 16_000, nil)})
	mDrain(eng)
	ar, ok1 := eng.group.audioReception[peerID].Report(101)
	vr, ok2 := eng.group.videoReception[peerID].Report(101)
	if !ok1 || !ok2 || ar.LastSenderReport == 0 || vr.LastSenderReport != 0 {
		t.Fatal("an audio sender report must not overwrite video timing")
	}
	audioLSR := ar.LastSenderReport
	eng.HandleInput(200, RelayPacketInput{Packet: video.videoSenderReport(1_700_000_100_000, 0, nil)})
	mDrain(eng)
	ar, ok1 = eng.group.audioReception[peerID].Report(201)
	vr, ok2 = eng.group.videoReception[peerID].Report(201)
	if !ok1 || !ok2 || ar.LastSenderReport != audioLSR {
		t.Fatal("a video sender report must not overwrite audio timing")
	}
	if vr.LastSenderReport == 0 || vr.LastSenderReport == audioLSR {
		t.Fatal(vr.LastSenderReport)
	}
}

func TestInstallingFirstGroupEpochAdmitsRosterAudioToMixer(t *testing.T) {
	eng, epoch := mGroupEngine(t, false)
	eng.Start(0, 0)
	mDrain(eng)
	peer := mGroupPeerAudio(t, epoch)
	enc := mlow.NewEncoder()
	for frame := uint32(0); frame < 2; frame++ {
		eng.HandleInput(1, RelayPacketInput{Packet: peer.ProtectAudio(mEncode(t, enc, mTone(frame, 0.07)))})
		mDrain(eng)
	}
	eng.HandleInput(PlayoutMS, TimeoutInput{})
	if playoutPeak(mOutputs(eng)) == 0 {
		t.Fatal("mixer playout")
	}
}

func TestGroupAudioMovesTheSameCountersAsADirectCall(t *testing.T) {
	eng, epoch := mGroupEngine(t, false)
	eng.Start(0, 0)
	mDrain(eng)
	peer := mGroupPeerAudio(t, epoch)
	enc := mlow.NewEncoder()
	for frame := uint32(0); frame < 3; frame++ {
		eng.HandleInput(1, RelayPacketInput{Packet: peer.ProtectAudio(mEncode(t, enc, mTone(frame, 0.07)))})
		mDrain(eng)
	}
	s := eng.MediaStats()
	if s.RTPReceived != 3 || s.AudioFramesDecoded == 0 {
		t.Fatalf("%+v", s)
	}
	wrongPT := peer.ProtectAudio([]byte{0x08, 1, 2, 3})
	wrongPT[1] = (wrongPT[1] & 0x80) | 99
	eng.HandleInput(2, RelayPacketInput{Packet: wrongPT})
	mDrain(eng)
	if eng.MediaStats().RTPPayloadTypeUnexpected != 1 {
		t.Fatal("pt")
	}
	forged := peer.ProtectAudio([]byte{0x08, 4, 5, 6})
	forged[len(forged)-1] ^= 0xff
	eng.HandleInput(3, RelayPacketInput{Packet: forged})
	mDrain(eng)
	if eng.MediaStats().SRTPUnprotectFailed != 1 || eng.MediaStats().RTPReceived != 3 {
		t.Fatalf("%+v", eng.MediaStats())
	}
}

func videoPlayouts(outs []Output) []VideoPlayoutOutput {
	var out []VideoPlayoutOutput
	for _, o := range outs {
		if v, ok := o.(VideoPlayoutOutput); ok {
			out = append(out, v)
		}
	}
	return out
}

func TestGroupVideoFrameMetadataOverridesParticipantOrientation(t *testing.T) {
	for _, hasFrameInfo := range []bool{true, false} {
		eng, epoch := mGroupEngine(t, true)
		peerDevice := mustJID(t, mPeerLID)
		eng.SetParticipantVideoOrientation(peerDevice, 1)
		peer := mGroupPeerVideo(t, epoch)
		packets := peer.ProtectVideo(videoAU(100))
		packet := packets[len(packets)-1]
		if !hasFrameInfo {
			packet = withoutVideoFrameInfo(t, packet, epoch)
		}
		eng.HandleInput(1, RelayPacketInput{Packet: packet})
		peerUser := lid("222222222222222")
		want := uint8(3)
		if hasFrameInfo {
			want = 0
		}
		found := false
		for _, v := range videoPlayouts(mOutputs(eng)) {
			f := v.Frame
			if f.Sender != nil && *f.Sender == peerUser && f.Device != nil && *f.Device == peerDevice && f.Pid != nil && *f.Pid == 2 && f.Orientation == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("frame info %t", hasFrameInfo)
		}
	}
}

func groupWithVideoSource(t *testing.T) (*CallEngine, []byte, *VideoPipeline) {
	t.Helper()
	eng, epoch := mGroupEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	peer := mGroupPeerVideo(t, epoch)
	for _, p := range peer.ProtectVideo(videoAU(100)) {
		eng.HandleInput(100, RelayPacketInput{Packet: p})
	}
	mDrain(eng)
	return eng, epoch, peer
}

func groupPLIs(t *testing.T, eng *CallEngine, epoch []byte) [][]byte {
	t.Helper()
	local := eng.media.video.pipe.SendSSRC()
	key, ok := srtp.DeriveSRTCPKeysFromRaw(epoch, eng.selfParticipantID)
	if !ok {
		t.Fatal("keys")
	}
	var out [][]byte
	for _, packet := range transmits(mOutputs(eng)) {
		if media.ClassifyRelayPacket(packet) != media.RelayPacketRTCP {
			continue
		}
		if s, ok := media.ParseRTCPSenderSSRC(packet); !ok || s != local {
			continue
		}
		plain, _, ok := srtp.UnprotectSRTCP(&key, local, packet)
		if !ok {
			t.Fatal("local group epoch decrypts feedback")
		}
		if len(plain) < 12 || plain[1] != media.RTCPPTPSFB || plain[0]&0x0f != 1 {
			continue
		}
		if plain[0] != 0x91 {
			t.Fatal("WhatsApp video-profile PLI")
		}
		out = append(out, plain)
	}
	return out
}

func TestGroupCoalescedLossRetriesAtDeadline(t *testing.T) {
	eng, epoch, _ := groupWithVideoSource(t)
	if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) || len(groupPLIs(t, eng, epoch)) != 1 {
		t.Fatal("first")
	}
	if eng.RequestPeerKeyframe(400, MediaKeyframeCoalesced) {
		t.Fatal("coalesced")
	}
	eng.keepaliveDeadline = stats.Never
	eng.allocateDeadline = stats.Never
	eng.rtcpDeadline = stats.Never
	eng.media.playoutDeadline = stats.Never
	eng.health = stats.NewAudioHealthWatch()
	if d, ok := eng.PollTimeout(); !ok || d != 1200 {
		t.Fatal(d)
	}
	eng.HandleInput(1199, TimeoutInput{})
	if len(groupPLIs(t, eng, epoch)) != 0 {
		t.Fatal("early")
	}
	eng.HandleInput(1200, TimeoutInput{})
	plis := groupPLIs(t, eng, epoch)
	if len(plis) != 1 {
		t.Fatal(len(plis))
	}
	expected := stun.DeriveVideoParticipantSSRC("CID", stun.FormatE2ESRTPParticipantID(mPeerLID))
	if binary.BigEndian.Uint32(plis[0][8:12]) != expected {
		t.Fatal("target")
	}
	if eng.MediaStats().PeerKeyframeRequests != 2 {
		t.Fatal(eng.MediaStats().PeerKeyframeRequests)
	}
	eng.HandleInput(2200, TimeoutInput{})
	if len(groupPLIs(t, eng, epoch)) != 0 {
		t.Fatal("done")
	}
	if _, ok := eng.groupKeyframeDeadline(); ok {
		t.Fatal("deadline")
	}
	if d, ok := eng.PollTimeout(); !ok || d != stats.Never {
		t.Fatal(d)
	}
}

func TestGroupPendingRecoveryNeedsAPictureAndCancelsOnIDR(t *testing.T) {
	eng, epoch, peer := groupWithVideoSource(t)
	if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
		t.Fatal("request")
	}
	mDrain(eng)
	if eng.RequestPeerKeyframe(400, MediaKeyframeCoalesced) {
		t.Fatal("coalesced")
	}
	parameterSets := []byte{0, 0, 0, 1, 0x67, 0x42, 0, 0x1e}
	for _, au := range [][]byte{parameterSets, videoDeltaAU(100)} {
		for _, p := range peer.ProtectVideo(au) {
			eng.HandleInput(500, RelayPacketInput{Packet: p})
		}
		if d, ok := eng.groupKeyframeDeadline(); !ok || d != 1200 {
			t.Fatal(d)
		}
	}
	for _, p := range peer.ProtectVideo(videoAU(100)) {
		eng.HandleInput(600, RelayPacketInput{Packet: p})
	}
	if _, ok := eng.groupKeyframeDeadline(); ok {
		t.Fatal("cancelled")
	}
	mDrain(eng)
	eng.HandleInput(1200, TimeoutInput{})
	if len(groupPLIs(t, eng, epoch)) != 0 {
		t.Fatal("no retry")
	}
}

func TestGroupPendingRecoveryIsRemovedWithTheParticipantSession(t *testing.T) {
	for _, leave := range []bool{false, true} {
		eng, epoch, _ := groupWithVideoSource(t)
		if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
			t.Fatal("request")
		}
		mDrain(eng)
		if eng.RequestPeerKeyframe(400, MediaKeyframeCoalesced) {
			t.Fatal("coalesced")
		}
		update := mGroupUpdate(t, "video")
		update.TransactionID++
		if leave {
			update.Participants = update.Participants[:len(update.Participants)-1]
		} else {
			update.Participants[1].Devices[0].PID = u32p(3)
		}
		if _, err := eng.ApplyGroupUpdate(500, &update); err != nil {
			t.Fatal(err)
		}
		if len(eng.group.keyframeRequests) != 0 {
			t.Fatal("requests")
		}
		if _, ok := eng.groupKeyframeDeadline(); ok {
			t.Fatal("deadline")
		}
		mDrain(eng)
		eng.HandleInput(1200, TimeoutInput{})
		if len(groupPLIs(t, eng, epoch)) != 0 {
			t.Fatal("no retry")
		}
	}
}

func TestGroupPLIFanoutAndThrottleArePerAuthenticatedParticipant(t *testing.T) {
	const other = "333333333333333:1@lid"
	for _, requestBeforeJoin := range []bool{false, true} {
		eng, epoch, _ := groupWithVideoSource(t)
		if requestBeforeJoin {
			if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
				t.Fatal("request")
			}
			mDrain(eng)
		}
		update := mGroupUpdate(t, "video")
		update.TransactionID++
		o := update.Participants[1]
		o.JID = mustJID(t, "333333333333333@lid")
		o.Devices = []signaling.GroupCallDevice{{JID: mustJID(t, other), PID: u32p(3)}}
		update.Participants = append(update.Participants, o)
		if _, err := eng.ApplyGroupUpdate(300, &update); err != nil {
			t.Fatal(err)
		}
		otherSSRC := stun.DeriveVideoParticipantSSRC("CID", stun.FormatE2ESRTPParticipantID(other))
		otherPipe, ok := NewVideoPipeline(VideoPipelineParams{CallKey: epoch, SelfLID: other, PeerLID: mSelfLID, SSRC: otherSSRC, TSStride: media.VideoTSStride15FPS, WarpMITagLen: warp.MITagLen})
		if !ok {
			t.Fatal("pipe")
		}
		for _, p := range otherPipe.ProtectVideo(videoAU(100)) {
			eng.HandleInput(310, RelayPacketInput{Packet: p})
		}
		mDrain(eng)
		if !eng.RequestPeerKeyframe(400, MediaKeyframeCoalesced) {
			t.Fatal("request 400")
		}
		expectedSender := stun.DeriveVideoParticipantSSRC("CID", stun.FormatE2ESRTPParticipantID(mSelfLID))
		var targets []uint32
		for _, plain := range groupPLIs(t, eng, epoch) {
			if binary.BigEndian.Uint32(plain[4:8]) != expectedSender {
				t.Fatal("sender")
			}
			targets = append(targets, binary.BigEndian.Uint32(plain[8:12]))
		}
		slices.Sort(targets)
		expected := []uint32{otherSSRC}
		if !requestBeforeJoin {
			expected = append(expected, stun.DeriveVideoParticipantSSRC("CID", stun.FormatE2ESRTPParticipantID(mPeerLID)))
		}
		slices.Sort(expected)
		if !slices.Equal(targets, expected) {
			t.Fatal(targets, expected)
		}
		wantRequests := uint32(1)
		if requestBeforeJoin {
			wantRequests = 2
		}
		if eng.MediaStats().PeerKeyframeRequests != wantRequests {
			t.Fatal(eng.MediaStats().PeerKeyframeRequests)
		}
		if requestBeforeJoin {
			for _, p := range otherPipe.ProtectVideo(videoAU(100)) {
				eng.HandleInput(500, RelayPacketInput{Packet: p})
			}
			if d, ok := eng.groupKeyframeDeadline(); !ok || d != 1200 {
				t.Fatal("another participant's IDR cannot repair this source")
			}
			mDrain(eng)
			eng.HandleInput(1200, TimeoutInput{})
			retry := groupPLIs(t, eng, epoch)
			if len(retry) != 1 || binary.BigEndian.Uint32(retry[0][8:12]) == otherSSRC {
				t.Fatal("retry")
			}
		}
	}
}

func TestGroupDisablingVideoCancelsPendingRecovery(t *testing.T) {
	eng, epoch, _ := groupWithVideoSource(t)
	if !eng.RequestPeerKeyframe(200, MediaKeyframeCoalesced) {
		t.Fatal("request")
	}
	mDrain(eng)
	if eng.RequestPeerKeyframe(400, MediaKeyframeCoalesced) {
		t.Fatal("coalesced")
	}
	eng.DisableVideo()
	if _, ok := eng.groupKeyframeDeadline(); ok || len(eng.group.keyframeRequests) != 0 {
		t.Fatal("cancelled")
	}
	eng.HandleInput(1200, TimeoutInput{})
	if len(groupPLIs(t, eng, epoch)) != 0 {
		t.Fatal("no PLI")
	}
}

func TestGroupPLIRequiresAuthenticatedVideoAndAReadyEpoch(t *testing.T) {
	eng, epoch := mGroupEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	if eng.RequestPeerKeyframe(100, MediaKeyframeCoalesced) || len(eng.group.keyframeRequests) != 0 {
		t.Fatal("no source yet")
	}
	peer := mGroupPeerVideo(t, epoch)
	packets := peer.ProtectVideo(videoAU(100))
	corrupt := append([]byte(nil), packets[0]...)
	corrupt[len(corrupt)-1] ^= 1
	eng.HandleInput(101, RelayPacketInput{Packet: corrupt})
	if eng.RequestPeerKeyframe(102, MediaKeyframeCoalesced) {
		t.Fatal("unauthenticated")
	}
	for _, p := range packets {
		eng.HandleInput(103, RelayPacketInput{Packet: p})
	}
	if !eng.RequestPeerKeyframe(104, MediaKeyframeCoalesced) {
		t.Fatal("authenticated")
	}
	mDrain(eng)
	eng.group.requiredEpochTransaction = 8
	eng.group.hasRequiredEpoch = true
	if eng.RequestPeerKeyframe(1200, MediaKeyframeImmediate) || len(groupPLIs(t, eng, epoch)) != 0 {
		t.Fatal("epoch not ready")
	}
}

func TestAGroupCallAsksTheParticipantsItReceivesVideoFromForAKeyframe(t *testing.T) {
	eng, epoch := mGroupEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	peer := mGroupPeerVideo(t, epoch)
	packets := peer.ProtectVideo(videoAU(100))
	eng.HandleInput(2, RelayPacketInput{Packet: packets[len(packets)-1]})
	mDrain(eng)
	if !eng.RequestPeerKeyframe(3, MediaKeyframeImmediate) {
		t.Fatal("request")
	}
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("one PLI, for the one participant sending video")
	}
	if eng.RequestPeerKeyframe(4, MediaKeyframeImmediate) {
		t.Fatal("throttled")
	}
	if eng.MediaStats().PeerKeyframeRequests != 1 {
		t.Fatal("count")
	}
}

func TestGroupVideoOrientationKeepsSiblingDevicesDistinct(t *testing.T) {
	eng, _ := mGroupEngine(t, true)
	first := lid("222222222222222")
	first.Device = 2
	second := first.ToNonAD()
	second.Device = 3
	eng.SetParticipantVideoOrientation(first, 1)
	eng.SetParticipantVideoOrientation(second, 3)
	o := eng.group.videoOrientations
	if v, ok := o[first]; !ok || v != 1 {
		t.Fatal("first")
	}
	if v, ok := o[second]; !ok || v != 3 {
		t.Fatal("second")
	}
	if _, ok := o[first.ToNonAD()]; ok {
		t.Fatal("device controls must not overwrite a user-wide fallback")
	}
}

func TestGroupVideoDoesNotInheritTheDirectPeerOrientation(t *testing.T) {
	eng, epoch := mGroupEngine(t, true)
	eng.SetPeerVideoOrientation(3)
	peer := mGroupPeerVideo(t, epoch)
	packets := peer.ProtectVideo(videoAU(100))
	eng.HandleInput(1, RelayPacketInput{Packet: packets[len(packets)-1]})
	found := false
	for _, v := range videoPlayouts(mOutputs(eng)) {
		if v.Frame.Orientation == 0 {
			found = true
		}
	}
	if !found {
		t.Fatal("orientation 0")
	}
}

func TestMLOWREDPayloadTypeIsDepacketizedBeforeTOCDispatch(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	peerTx := mPeerPipeline(t)
	if !peerTx.SetAudioPayloadType(media.RTPPayloadTypeMLOWRed) {
		t.Fatal("pt")
	}
	tone := make([]float32, mSamples)
	for i := range tone {
		tone[i] = float32(0.3 * math.Sin(float64(float32(i)*0.05)))
	}
	main := mEncode(t, mlow.NewEncoder(), tone)
	red := append([]byte{0xC0, 1, 0, 0x90}, main...)
	eng.HandleInput(1, RelayPacketInput{Packet: peerTx.ProtectAudio(red)})
	if countEvents[ForeignAudioEvent](mOutputs(eng)) != 0 {
		t.Fatal("no foreign audio")
	}
	if eng.jitterLen() != int(mSamples) {
		t.Fatal(eng.jitterLen())
	}
}
