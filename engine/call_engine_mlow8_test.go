package engine

import (
	"bytes"
	"testing"

	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/mlow"
	"github.com/w3nder/whatsmeow-voip/srtp"
	"github.com/w3nder/whatsmeow-voip/stun"
	"github.com/w3nder/whatsmeow-voip/warp"
)

func playoutFrames(outs []Output) []h264.VideoFrame {
	var out []h264.VideoFrame
	for _, v := range videoPlayouts(outs) {
		out = append(out, v.Frame)
	}
	return out
}

func TestInboundVideoWithoutFrameMetadataKeepsSignalingFallback(t *testing.T) {
	eng := mEngine(t, true)
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	eng.SetPeerVideoOrientation(3)
	peer := mPeerVideoPipe(t)
	key := mCallKey()
	for _, c := range []struct {
		hasFrameInfo bool
		expected     uint8
	}{{false, 1}, {true, 0}, {false, 0}} {
		packet := lastPkt(peer.ProtectVideo(videoAU(100)))
		if !c.hasFrameInfo {
			packet = withoutVideoFrameInfo(t, packet, key)
		}
		eng.HandleInput(1, RelayPacketInput{Packet: packet})
		frames := playoutFrames(mOutputs(eng))
		if len(frames) != 1 || frames[0].Orientation != c.expected {
			t.Fatalf("frame info: %t", c.hasFrameInfo)
		}
	}
}

func setSignaledOrientation(t *testing.T, eng *CallEngine, group bool, o uint8) {
	if group {
		eng.SetParticipantVideoOrientation(mustJID(t, mPeerLID), o)
	} else {
		eng.SetPeerVideoOrientation(o)
	}
}

func TestSignalingChangeReplacesHeldFrameRotation(t *testing.T) {
	for _, group := range []bool{true, false} {
		var eng *CallEngine
		var key []byte
		var peer *VideoPipeline
		if group {
			eng, key, peer = groupWithVideoSource(t)
		} else {
			eng = mEngine(t, true)
			if !eng.EnableVideo() {
				t.Fatal("enable")
			}
			peer = mPeerVideoPipe(t)
			eng.HandleInput(1, RelayPacketInput{Packet: lastPkt(peer.ProtectVideo(videoAU(100)))})
			mDrain(eng)
			key = mCallKey()
		}
		setSignaledOrientation(t, eng, group, 1)
		eng.HandleInput(2, RelayPacketInput{Packet: withoutVideoFrameInfo(t, lastPkt(peer.ProtectVideo(videoAU(100))), key)})
		frames := playoutFrames(mOutputs(eng))
		if len(frames) != 1 || frames[0].Orientation != 3 {
			t.Fatalf("group=%t", group)
		}
		eng.HandleInput(3, RelayPacketInput{Packet: lastPkt(peer.ProtectVideo(videoAU(100)))})
		mDrain(eng)
		setSignaledOrientation(t, eng, group, 1)
		eng.HandleInput(4, RelayPacketInput{Packet: withoutVideoFrameInfo(t, lastPkt(peer.ProtectVideo(videoAU(100))), key)})
		frames = playoutFrames(mOutputs(eng))
		if len(frames) != 1 || frames[0].Orientation != 0 {
			t.Fatalf("group=%t second", group)
		}
	}
}

func orientationEngine(t *testing.T, group bool) (*CallEngine, []byte, *VideoPipeline) {
	if group {
		eng, epoch := mGroupEngine(t, true)
		return eng, epoch, mGroupPeerVideo(t, epoch)
	}
	eng := mEngine(t, true)
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	return eng, mCallKey(), mPeerVideoPipe(t)
}

func TestSignalingChangeKeepsUnfinishedPictureRotation(t *testing.T) {
	for _, c := range [][2]bool{{false, false}, {false, true}, {true, false}, {true, true}} {
		group, explicit := c[0], c[1]
		eng, key, peer := orientationEngine(t, group)
		eng.HandleInput(0, RelayPacketInput{Packet: lastPkt(peer.ProtectVideo(videoAU(100)))})
		mDrain(eng)
		packets := peer.ProtectVideo(videoAU(3000))
		if len(packets) <= 1 {
			t.Fatal("fragmented")
		}
		first := packets[0]
		if !explicit {
			first = withoutVideoFrameInfo(t, packets[0], key)
		}
		eng.HandleInput(1, RelayPacketInput{Packet: first})
		if len(playoutFrames(mOutputs(eng))) != 0 {
			t.Fatal("unfinished")
		}
		setSignaledOrientation(t, eng, group, 1)
		var frames []h264.VideoFrame
		for _, p := range packets[1:] {
			eng.HandleInput(2, RelayPacketInput{Packet: withoutVideoFrameInfo(t, p, key)})
			frames = append(frames, playoutFrames(mOutputs(eng))...)
		}
		want := uint8(3)
		if explicit {
			want = 0
		}
		if len(frames) != 1 || frames[0].Orientation != want {
			t.Fatalf("group=%t explicit=%t", group, explicit)
		}
		eng.HandleInput(3, RelayPacketInput{Packet: withoutVideoFrameInfo(t, lastPkt(peer.ProtectVideo(videoAU(100))), key)})
		frames = playoutFrames(mOutputs(eng))
		if len(frames) != 1 || frames[0].Orientation != 3 {
			t.Fatalf("group=%t next", group)
		}
	}
}

func TestRotationReceivedAfterSignalingIsHeldForTheNextPicture(t *testing.T) {
	for _, group := range []bool{false, true} {
		eng, key, peer := orientationEngine(t, group)
		packets := peer.ProtectVideo(videoAU(3000))
		if len(packets) <= 2 {
			t.Fatal("fragmented")
		}
		eng.HandleInput(1, RelayPacketInput{Packet: withoutVideoFrameInfo(t, packets[0], key)})
		mDrain(eng)
		setSignaledOrientation(t, eng, group, 1)
		var frames []h264.VideoFrame
		for i := 1; i < len(packets); i++ {
			p := packets[i]
			if i != 1 {
				p = withoutVideoFrameInfo(t, p, key)
			}
			eng.HandleInput(2, RelayPacketInput{Packet: p})
			frames = append(frames, playoutFrames(mOutputs(eng))...)
		}
		if len(frames) != 1 || frames[0].Orientation != 0 {
			t.Fatalf("group=%t", group)
		}
		eng.HandleInput(3, RelayPacketInput{Packet: withoutVideoFrameInfo(t, lastPkt(peer.ProtectVideo(videoAU(100))), key)})
		frames = playoutFrames(mOutputs(eng))
		if len(frames) != 1 || frames[0].Orientation != 0 {
			t.Fatalf("group=%t next", group)
		}
	}
}

func TestInboundFrameInfoOnlyOverridesSignalingWithoutOtherExtensions(t *testing.T) {
	eng := mEngine(t, true)
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	eng.SetPeerVideoOrientation(1)
	peer := mPeerVideoPipe(t)
	keys, _ := srtp.DeriveE2EKeys(mCallKey(), stun.FormatE2ESRTPParticipantID(mPeerLID))
	au := videoAU(100)
	for _, info := range []*uint8{nil, u8p(3), u8p(0)} {
		packet := lastPkt(peer.ProtectVideo(au))
		header, _ := media.ParseRTPHeader(packet)
		start, _ := media.RTPHeaderByteLength(packet)
		header.HasVideoExtension = false
		header.VideoExtension = media.VideoRTPExtension{}
		header.HasExtensionWord = info != nil
		header.ExtensionWord = 0
		if info != nil {
			header.ExtensionWord = uint32(0x30)<<24 | uint32(*info)<<16
		}
		rewritten := media.EncodeRTPHeader(header)
		rewritten = append(rewritten, packet[start:len(packet)-warp.MITagLen]...)
		rewritten = warp.AppendMITag(keys.AuthKey[:], rewritten, 0, warp.MITagLen)
		eng.HandleInput(1, RelayPacketInput{Packet: rewritten})
		frames := playoutFrames(mOutputs(eng))
		want := uint8(3)
		if info != nil {
			want = *info
		}
		if len(frames) != 1 || !bytes.Equal(frames[0].Data, au) || frames[0].Orientation != want {
			t.Fatalf("info %v", info)
		}
	}
}

func u8p(v uint8) *uint8 { return &v }

func TestInboundVideoRejectsForgedWarpTag(t *testing.T) {
	eng := mEngine(t, true)
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	eng.Start(0, 0)
	mDrain(eng)
	peer := mPeerVideoPipe(t)
	packet := lastPkt(peer.ProtectVideo(videoAU(100)))
	forged := append([]byte(nil), packet...)
	forged[len(forged)-1] ^= 1
	eng.HandleInput(1, RelayPacketInput{Packet: forged})
	if len(playoutFrames(mOutputs(eng))) != 0 {
		t.Fatal("unauthenticated RTP must not reach playout")
	}
	eng.HandleInput(2, RelayPacketInput{Packet: packet})
	if len(playoutFrames(mOutputs(eng))) == 0 {
		t.Fatal("authenticated RTP must reach playout")
	}
}

func TestInboundVideoDroppedWhenVideoDisabledAndAudioUnaffected(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	peer := mPeerVideoPipe(t)
	for _, p := range peer.ProtectVideo(videoAU(500)) {
		eng.HandleInput(1, RelayPacketInput{Packet: p})
	}
	outs := mOutputs(eng)
	if len(playoutFrames(outs)) != 0 || len(events(outs)) != 0 {
		t.Fatal("PT-97 with video off must be silently dropped")
	}
	peerAudio := mPeerPipeline(t)
	enc := mlow.NewEncoder()
	tone := mTone(0, 0.07)
	for i := 0; i < 2; i++ {
		eng.HandleInput(2, RelayPacketInput{Packet: peerAudio.ProtectAudio(mEncode(t, enc, tone))})
	}
	mDrain(eng)
	if eng.jitterLen() == 0 {
		t.Fatal("audio path must keep decoding")
	}
}

func answererVideo(t *testing.T, answering string) *VideoPipeline {
	v, ok := NewVideoPipeline(VideoPipelineParams{
		CallKey:      mCallKey(),
		SelfLID:      answering,
		PeerLID:      mSelfLID,
		SSRC:         stun.DeriveVideoParticipantSSRC("CID", stun.FormatE2ESRTPParticipantID(answering)),
		TSStride:     media.VideoTSStride15FPS,
		WarpMITagLen: warp.MITagLen,
	})
	if !ok {
		t.Fatal("pipe")
	}
	return v
}

func hasFrameData(outs []Output, au []byte) bool {
	for _, f := range playoutFrames(outs) {
		if bytes.Equal(f.Data, au) {
			return true
		}
	}
	return false
}

func TestRekeyRecvAlsoRekeysTheVideoPlane(t *testing.T) {
	eng := mEngine(t, true)
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	eng.Start(0, 0)
	mDrain(eng)
	answering := "222222222222222:2@lid"
	answerer := answererVideo(t, answering)
	au := videoAU(120)
	for _, p := range answerer.ProtectVideo(au) {
		eng.HandleInput(1, RelayPacketInput{Packet: p})
	}
	if len(playoutFrames(mOutputs(eng))) != 0 {
		t.Fatal("pre-rekey: companion-keyed video must not decode")
	}
	if !eng.RekeyRecv(answering) {
		t.Fatal("rekey")
	}
	for _, p := range answerer.ProtectVideo(au) {
		eng.HandleInput(2, RelayPacketInput{Packet: p})
	}
	if !hasFrameData(mOutputs(eng), au) {
		t.Fatal("post-rekey: the answering device's video must decode")
	}
}

func TestVideoEnabledAfterRekeyKeysRecvFromAnsweringDevice(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	answering := "222222222222222:2@lid"
	if !eng.RekeyRecv(answering) || !eng.EnableVideo() {
		t.Fatal("upgrade after rekey")
	}
	answerer := answererVideo(t, answering)
	au := videoAU(80)
	for _, p := range answerer.ProtectVideo(au) {
		eng.HandleInput(1, RelayPacketInput{Packet: p})
	}
	if !hasFrameData(mOutputs(eng), au) {
		t.Fatal("a video plane built after rekey must decode the answering device")
	}
}

func TestAllocateErrorEmitsFailedEventWithCode(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	eng.HandleInput(1, RelayPacketInput{Packet: mAllocateErrorFor(t, eng, 486)})
	n := 0
	for _, ev := range events(mOutputs(eng)) {
		if f, ok := ev.(RelayAllocateFailedEvent); ok && f.Code == 486 {
			n++
		}
	}
	if n != 1 || eng.IsAllocated() {
		t.Fatal("one RelayAllocateFailed carrying the error code")
	}
}

func TestMalformedStunSuccessDoesNotCancelTheAllocateTimeout(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	var tx [12]byte
	for i := range tx {
		tx[i] = 3
	}
	garbage := stun.EncodeRequest(stun.MsgBindingSuccess, tx, nil, nil, false)
	garbage[4] ^= 0xff
	eng.HandleInput(1, RelayPacketInput{Packet: garbage})
	outs := mOutputs(eng)
	if eng.IsAllocated() || countEvents[RelayAllocatedEvent](outs) != 0 {
		t.Fatal("a malformed success must not mark allocated")
	}
	eng.HandleInput(allocateTimeoutMS+1, TimeoutInput{})
	if countEvents[RelayAllocateTimedOutEvent](mOutputs(eng)) == 0 {
		t.Fatal("the allocate timeout must still fire after a malformed success")
	}
}

func TestGarbageStunDoesNotTerminateTheCall(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	full := mAllocateErrorFor(t, eng, 486)
	eng.HandleInput(1, RelayPacketInput{Packet: full[:len(full)-8]})
	outs := mOutputs(eng)
	if eng.IsTerminated() || countEvents[RelayAllocateFailedEvent](outs) != 0 {
		t.Fatal("garbage STUN must not terminate the call")
	}
}

func TestAllocateErrorTerminatesAndStopsKeepalive(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	eng.HandleInput(1, RelayPacketInput{Packet: mAllocateErrorFor(t, eng, 486)})
	mDrain(eng)
	if !eng.IsTerminated() {
		t.Fatal("an allocate-error is terminal")
	}
	if _, ok := eng.PollTimeout(); ok {
		t.Fatal("no timer once terminated")
	}
	eng.HandleInput(100*keepaliveMS, TimeoutInput{})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("a terminated engine must emit no further transmits")
	}
}

func TestAllocateTimeoutTerminatesAndStopsKeepalive(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	eng.HandleInput(allocateTimeoutMS, TimeoutInput{})
	if countEvents[RelayAllocateTimedOutEvent](mOutputs(eng)) != 1 {
		t.Fatal("the terminal timeout event is delivered before going inert")
	}
	if !eng.IsTerminated() {
		t.Fatal("terminal")
	}
	if _, ok := eng.PollTimeout(); ok {
		t.Fatal("no timer once terminated")
	}
	eng.HandleInput(allocateTimeoutMS+100*keepaliveMS, TimeoutInput{})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("no further transmits")
	}
}

func TestAllocateTimeoutFiresExactlyOnce(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	eng.HandleInput(allocateTimeoutMS, TimeoutInput{})
	if countEvents[RelayAllocateTimedOutEvent](mOutputs(eng)) != 1 {
		t.Fatal("one terminal timeout at the deadline")
	}
	eng.HandleInput(allocateTimeoutMS+5*keepaliveMS, TimeoutInput{})
	if countEvents[RelayAllocateTimedOutEvent](mOutputs(eng)) != 0 {
		t.Fatal("the timeout must not re-fire")
	}
}

func TestAllocateSuccessCancelsTheTimeout(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	eng.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, eng)})
	if countEvents[RelayAllocatedEvent](mOutputs(eng)) != 1 || !eng.IsAllocated() {
		t.Fatal("allocated")
	}
	eng.HandleInput(allocateTimeoutMS+keepaliveMS, TimeoutInput{})
	if countEvents[RelayAllocateTimedOutEvent](mOutputs(eng)) != 0 {
		t.Fatal("a successful allocate must cancel the timeout")
	}
}
