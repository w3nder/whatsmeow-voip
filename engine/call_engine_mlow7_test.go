package engine

import (
	"bytes"
	"slices"
	"testing"

	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
)

func mVideoEngine(t *testing.T) *CallEngine {
	t.Helper()
	cfg := mConfig(true)
	cfg.EnableVideo = true
	return mEngineFrom(t, cfg)
}

func keyframeNeeded(outs []Output) int {
	return countEvents[VideoKeyframeNeededEvent](outs)
}

func TestVideoFrameDroppedWhenVideoDisabled(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	if eng.IsVideoEnabled() {
		t.Fatal("disabled")
	}
	eng.HandleInput(1, VideoFrameInput{AccessUnit: videoAU(100)})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("an AU with video off must not transmit")
	}
}

func TestVideoQueuedBeforeTheRelayAllocatesIsDroppedForAFreshKeyframe(t *testing.T) {
	eng := mVideoEngine(t)
	eng.Start(0, 0)
	mDrain(eng)
	eng.HandleInput(1, VideoFrameInput{AccessUnit: videoAU(3000)})
	eng.HandleInput(1, VideoFrameInput{AccessUnit: videoDeltaAU(300)})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("nothing before the allocation")
	}
	eng.HandleInput(2, RelayPacketInput{Packet: allocationSuccess(t, eng)})
	if keyframeNeeded(mOutputs(eng)) == 0 {
		t.Fatal("the dropped keyframe is asked for again")
	}
	eng.HandleInput(3, VideoFrameInput{AccessUnit: videoDeltaAU(300)})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("a delta cannot start the picture")
	}
	eng.HandleInput(4, VideoFrameInput{AccessUnit: videoAU(3000)})
	if countTransmits(mOutputs(eng)) == 0 {
		t.Fatal("idr")
	}
}

func TestAllocationRearmsTheKeyframeRequestWithoutPriorVideo(t *testing.T) {
	eng := mVideoEngine(t)
	eng.Start(0, 0)
	mDrain(eng)
	success := allocationSuccess(t, eng)
	eng.HandleInput(2, RelayPacketInput{Packet: success})
	if keyframeNeeded(mOutputs(eng)) != 1 {
		t.Fatal("one")
	}
	eng.HandleInput(3, RelayPacketInput{Packet: success})
	if keyframeNeeded(mOutputs(eng)) != 0 {
		t.Fatal("none")
	}
}

func TestVideoFromStartTransmitsPT97Packets(t *testing.T) {
	eng := mVideoEngine(t)
	if !eng.IsVideoEnabled() {
		t.Fatal("enabled")
	}
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	eng.HandleInput(1, VideoFrameInput{AccessUnit: videoDeltaAU(300)})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("from-start video must wait for a decoder-safe IDR")
	}
	eng.HandleInput(1, VideoFrameInput{AccessUnit: videoAU(3000)})
	packets := transmits(mOutputs(eng))
	if len(packets) < 4 {
		t.Fatal("a 3KB AU must fan out into FU-A packets")
	}
	for _, p := range packets {
		h, ok := media.ParseRTPHeader(p)
		if !ok || h.PayloadType != media.RTPPayloadTypeH264 {
			t.Fatal("pt")
		}
	}
}

func TestSourceRoleChangeRearmsTheOutboundKeyframeGate(t *testing.T) {
	eng := mVideoEngine(t)
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	eng.HandleInput(1, VideoFrameInput{AccessUnit: videoAU(100)})
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("idr")
	}
	eng.HandleInput(2, VideoFrameInput{AccessUnit: videoDeltaAU(100)})
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("delta")
	}
	eng.RequireVideoKeyframe()
	eng.HandleInput(3, VideoFrameInput{AccessUnit: videoDeltaAU(100)})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("a replacement source must not start on a dependent frame")
	}
	eng.HandleInput(4, VideoFrameInput{AccessUnit: videoAU(100)})
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("an IDR must release the replacement source")
	}
}

func TestEnableVideoMidCallThenDisable(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	au := videoAU(200)
	eng.HandleInput(1, VideoFrameInput{AccessUnit: au})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("off")
	}
	if !eng.EnableVideo() || !eng.EnableVideo() {
		t.Fatal("enable_video must be idempotent")
	}
	eng.HandleInput(2, VideoFrameInput{AccessUnit: videoDeltaAU(200)})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("delta")
	}
	eng.HandleInput(2, VideoFrameInput{AccessUnit: au})
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("idr")
	}
	eng.DisableVideo()
	if eng.IsVideoEnabled() {
		t.Fatal("disabled")
	}
	eng.HandleInput(3, VideoFrameInput{AccessUnit: au})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("off")
	}
	eng.HandleInput(4, MicFrameInput{PCM: make([]int16, mSamples)})
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("audio DTX must survive a video downgrade")
	}
}

func h264Seqs(outs []Output) []uint16 {
	var out []uint16
	for _, p := range transmits(outs) {
		if h, ok := media.ParseRTPHeader(p); ok && h.PayloadType == media.RTPPayloadTypeH264 {
			out = append(out, h.SequenceNumber)
		}
	}
	return out
}

func TestReEnablingVideoDoesNotResetTheSRTPPacketIndex(t *testing.T) {
	eng := mEngine(t, true)
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	eng.HandleInput(1, VideoFrameInput{AccessUnit: videoAU(100)})
	if !slices.Equal(h264Seqs(mOutputs(eng)), []uint16{0}) {
		t.Fatal("first")
	}
	eng.DisableVideo()
	eng.HandleInput(2, VideoFrameInput{AccessUnit: videoAU(100)})
	if len(h264Seqs(mOutputs(eng))) != 0 {
		t.Fatal("dropped while inactive")
	}
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	eng.HandleInput(3, VideoFrameInput{AccessUnit: videoDeltaAU(100)})
	if len(h264Seqs(mOutputs(eng))) != 0 {
		t.Fatal("delta")
	}
	eng.HandleInput(3, VideoFrameInput{AccessUnit: videoAU(100)})
	if !slices.Equal(h264Seqs(mOutputs(eng)), []uint16{1}) {
		t.Fatal("re-enabled video must continue the sequence")
	}
}

func TestRejectedIDRPacketizationKeepsTheRecoveryGateArmed(t *testing.T) {
	eng := mEngine(t, true)
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	eng.HandleInput(1, VideoFrameInput{AccessUnit: videoAU(h264.MaxAuBytes)})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("oversized")
	}
	eng.HandleInput(2, VideoFrameInput{AccessUnit: videoDeltaAU(100)})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("a rejected IDR must not admit dependent frames")
	}
	eng.HandleInput(3, VideoFrameInput{AccessUnit: videoAU(100)})
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("idr")
	}
}

func TestSendGatedVideoPlaneHoldsOutboundUntilUngated(t *testing.T) {
	eng := mEngine(t, true)
	if !eng.EnableVideoGated() || !eng.IsVideoEnabled() {
		t.Fatal("a gated plane is still 'enabled'")
	}
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	eng.HandleInput(1, VideoFrameInput{AccessUnit: videoAU(200)})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("a send-gated plane must not transmit our video")
	}
	peer := mPeerVideoPipe(t)
	for _, p := range peer.ProtectVideo(videoAU(120)) {
		eng.HandleInput(1, RelayPacketInput{Packet: p})
	}
	if len(videoPlayouts(mOutputs(eng))) == 0 {
		t.Fatal("a gated plane must still decode inbound video")
	}
	if !eng.EnableVideo() {
		t.Fatal("ungate")
	}
	eng.HandleInput(2, VideoFrameInput{AccessUnit: videoDeltaAU(200)})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("ungating must not start with a delta")
	}
	eng.HandleInput(3, VideoFrameInput{AccessUnit: videoAU(200)})
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("the next IDR resumes outbound video")
	}
}

func TestGatingOutboundKeepsInboundDecoding(t *testing.T) {
	eng := mEngine(t, true)
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	eng.Start(0, 0)
	mDrain(eng)
	eng.GateVideoOutbound()
	eng.HandleInput(1, VideoFrameInput{AccessUnit: videoAU(200)})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("a gated camera must not transmit our video")
	}
	peer := mPeerVideoPipe(t)
	for _, p := range peer.ProtectVideo(videoAU(120)) {
		eng.HandleInput(1, RelayPacketInput{Packet: p})
	}
	if len(videoPlayouts(mOutputs(eng))) == 0 {
		t.Fatal("gating our camera must not lose the peer's picture")
	}
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	for _, p := range peer.ProtectVideo(videoAU(120)) {
		eng.HandleInput(2, RelayPacketInput{Packet: p})
	}
	if len(videoPlayouts(mOutputs(eng))) == 0 {
		t.Fatal("re-enabling after a local mute must play the peer at once")
	}
}

func TestUngatingAnUpgradeAsksTheApplicationForAKeyframe(t *testing.T) {
	eng := mEngine(t, true)
	if !eng.EnableVideoGated() {
		t.Fatal("gated")
	}
	eng.Start(0, 0)
	mDrain(eng)
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	if keyframeNeeded(mOutputs(eng)) == 0 {
		t.Fatal("ungating must ask for the IDR")
	}
	eng.HandleInput(2, VideoFrameInput{AccessUnit: videoDeltaAU(200)})
	if keyframeNeeded(mOutputs(eng)) != 0 {
		t.Fatal("a dropped delta must not re-raise the request")
	}
	eng.HandleInput(3, VideoFrameInput{AccessUnit: videoAU(200)})
	mDrain(eng)
	eng.RequireVideoKeyframe()
	if keyframeNeeded(mOutputs(eng)) == 0 {
		t.Fatal("a fresh requirement is a fresh request")
	}
}

func TestAVideoPlaneThatStartsUngatedAsksForItsFirstKeyframe(t *testing.T) {
	eng := mVideoEngine(t)
	if keyframeNeeded(mOutputs(eng)) == 0 {
		t.Fatal("a plane born requiring an IDR must say so")
	}
	if !eng.EnableVideo() || keyframeNeeded(mOutputs(eng)) != 0 {
		t.Fatal("one request per requirement")
	}
	gated := mEngine(t, true)
	if !gated.EnableVideoGated() || keyframeNeeded(mOutputs(gated)) != 0 {
		t.Fatal("an upgrade initiator cannot send video yet")
	}
	if !gated.EnableVideo() || keyframeNeeded(mOutputs(gated)) == 0 {
		t.Fatal("ungated asks")
	}
}

func TestAPlaneThatCannotSendReportsNoKeyframeRequirement(t *testing.T) {
	eng := mEngine(t, true)
	if !eng.EnableVideo() || !eng.VideoKeyframeRequired() {
		t.Fatal("a fresh plane is waiting")
	}
	eng.DisableVideo()
	if eng.VideoKeyframeRequired() {
		t.Fatal("a downgraded plane sends nothing")
	}
	if !eng.EnableVideoGated() || eng.VideoKeyframeRequired() {
		t.Fatal("gated sends nothing")
	}
	if !eng.EnableVideo() || !eng.VideoKeyframeRequired() {
		t.Fatal("the ungate is a fresh requirement")
	}
}

func TestEnableVideoFailsWithoutMediaPlane(t *testing.T) {
	eng := mEngine(t, false)
	if eng.EnableVideo() || eng.IsVideoEnabled() {
		t.Fatal("no media plane -> no video plane")
	}
}

func TestInboundVideoReassemblesIntoVideoPlayout(t *testing.T) {
	eng := mEngine(t, true)
	if !eng.EnableVideo() {
		t.Fatal("enable")
	}
	eng.Start(0, 0)
	mDrain(eng)
	eng.SetPeerVideoOrientation(2)
	peer := mPeerVideoPipe(t)
	au := videoAU(3000)
	packets := peer.ProtectVideo(au)
	if len(packets) < 4 {
		t.Fatal("fragmented")
	}
	var frames []h264.VideoFrame
	for _, p := range packets {
		eng.HandleInput(1, RelayPacketInput{Packet: p})
		for _, v := range videoPlayouts(mOutputs(eng)) {
			frames = append(frames, v.Frame)
		}
	}
	if len(frames) != 1 || !bytes.Equal(frames[0].Data, au) || !frames[0].Keyframe || frames[0].Orientation != 0 {
		t.Fatal("N packets must reassemble into 1 AU")
	}
	if eng.jitterLen() != 0 {
		t.Fatal("video must not leak into the audio jitter buffer")
	}
}
