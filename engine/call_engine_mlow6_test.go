package engine

import (
	"testing"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/srtp"
	"github.com/w3nder/whatsmeow-voip/stun"
)

func TestKeyframeFeedbackMustTargetTheLocalVideoSSRC(t *testing.T) {
	const videoSSRC, otherSSRC = 0x1122_3344, 0x5566_7788
	fb := func(pt, fmtv uint8, mediaSSRC uint32, fci []byte) []media.RTCPFeedback {
		return []media.RTCPFeedback{{PacketType: pt, Fmt: fmtv, SenderSSRC: 0x99aa_bbcc, MediaSSRC: mediaSSRC, FCI: fci}}
	}
	if !requestsKeyframe(fb(media.RTCPPTPSFB, 1, videoSSRC, nil), videoSSRC) {
		t.Fatal("pli")
	}
	if requestsKeyframe(fb(media.RTCPPTPSFB, 1, otherSSRC, nil), videoSSRC) {
		t.Fatal("other pli")
	}
	if requestsKeyframe(fb(205, 1, videoSSRC, nil), videoSSRC) {
		t.Fatal("rtpfb")
	}
	fir := append(be32(videoSSRC), 7, 0, 0, 0)
	if !requestsKeyframe(fb(media.RTCPPTPSFB, 4, 0, fir), videoSSRC) {
		t.Fatal("fir")
	}
	otherFIR := append(be32(otherSSRC), 8, 0, 0, 0)
	if requestsKeyframe(fb(media.RTCPPTPSFB, 4, 0, otherFIR), videoSSRC) {
		t.Fatal("other fir")
	}
}

func TestAuthenticatedMalformedRTCPIsDropped(t *testing.T) {
	cfg := mConfig(true)
	peerSSRC := peerAudioSSRC()
	malformed := []byte{0x81, media.RTCPPTSDES, 0, 2}
	malformed = append(malformed, be32(peerSSRC)...)
	malformed = append(malformed, 1, 18, 0, 0)
	peerKeys, _ := srtp.DeriveSRTCPKeys(cfg.CallKey, mPeerLID)
	protected := srtp.ProtectSRTCP(&peerKeys, peerSSRC, 3, malformed)
	eng := mEngineFrom(t, cfg)
	eng.Start(0, 0)
	mDrain(eng)
	eng.HandleInput(1, RelayPacketInput{Packet: protected})
	if countEvents[RTCPReceivedEvent](mOutputs(eng)) != 0 {
		t.Fatal("malformed RTCP must not surface as authenticated feedback")
	}
}

func TestAuthenticatedGroupPLIRequiresANewIDR(t *testing.T) {
	eng, epoch := mGroupEngine(t, true)
	eng.HandleInput(1, VideoFrameInput{AccessUnit: videoAU(100)})
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("the initial IDR opens group video transmission")
	}
	eng.HandleInput(2, VideoFrameInput{AccessUnit: videoDeltaAU(100)})
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("delta")
	}
	peerID := stun.FormatE2ESRTPParticipantID(mPeerLID)
	local := localVideoSSRC()
	peerASSRC := stun.DeriveWasmParticipantSSRC("CID", peerID, 0)
	pli := []byte{0x81, media.RTCPPTPSFB, 0, 2}
	pli = append(pli, be32(peerASSRC)...)
	pli = append(pli, be32(local)...)
	peerKeys, ok := srtp.DeriveSRTCPKeysFromRaw(epoch, peerID)
	if !ok {
		t.Fatal("keys")
	}
	eng.HandleInput(3, RelayPacketInput{Packet: srtp.ProtectSRTCP(&peerKeys, peerASSRC, 0, pli)})
	mDrain(eng)
	eng.HandleInput(4, VideoFrameInput{AccessUnit: videoDeltaAU(100)})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("PLI must suppress dependent group AUs")
	}
	eng.HandleInput(5, VideoFrameInput{AccessUnit: videoAU(100)})
	if countTransmits(mOutputs(eng)) != 1 {
		t.Fatal("the next IDR must recover group transmission")
	}
}

func TestSenderReportsUseTransportSRTCPForAudioAndVideo(t *testing.T) {
	cfg := mConfig(true)
	cfg.EnableVideo = true
	audioSSRC := cfg.SSRC
	videoSSRC := localVideoSSRC()
	eng := mEngineFrom(t, cfg)
	eng.Start(0, 1_700_000_000_000)
	mDrain(eng)
	mAllocate(t, eng)
	eng.HandleInput(1, VideoFrameInput{AccessUnit: videoAU(200)})
	mDrain(eng)
	eng.HandleInput(rtcpMS, TimeoutInput{})
	outs := mOutputs(eng)
	findSR := func(ssrc uint32) []byte {
		for _, p := range transmits(outs) {
			if s, ok := media.ParseRTCPSenderSSRC(p); ok && s == ssrc {
				return p
			}
		}
		t.Fatalf("SR for %x", ssrc)
		return nil
	}
	transport, _ := srtp.DeriveSRTCPKeys(cfg.CallKey, mSelfLID)
	if _, _, ok := srtp.UnprotectSRTCP(&transport, audioSSRC, findSR(audioSSRC)); !ok {
		t.Fatal("audio")
	}
	if _, _, ok := srtp.UnprotectSRTCP(&transport, videoSSRC, findSR(videoSSRC)); !ok {
		t.Fatal("video")
	}
}

func TestWrongLengthMicFrameIsDropped(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	short := make([]int16, 480)
	for i := range short {
		short[i] = int16(i%50) + 1
	}
	eng.HandleInput(1, MicFrameInput{PCM: short})
	if countTransmits(mOutputs(eng)) != 0 {
		t.Fatal("a non-960 mic frame must be dropped")
	}
}

func TestEarlyTimeoutIsANoop(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	if d, ok := eng.PollTimeout(); !ok || d != PlayoutMS {
		t.Fatal(d)
	}
	eng.HandleInput(5, TimeoutInput{})
	outs, deadline := mDrain(eng)
	if len(outs) != 0 || deadline != PlayoutMS {
		t.Fatal("early timeout must emit nothing")
	}
}

func TestPlayoutUnderHarshJitterStaysBoundedAndRecovers(t *testing.T) {
	var buf []int16
	priming := true
	var ticks uint32
	_, ceiling := playoutBounds(opusFrameSamps60ms)
	arrivals := map[int]bool{0: true, 6: true, 13: true, 20: true, 27: true}
	maxOccupancy := 0
	for tk := 0; tk < 32; tk++ {
		if arrivals[tk] {
			feedFrame(&buf)
		}
		drainPlayout(&buf, &priming, &ticks, opusFrameSamps60ms, ceiling)
		maxOccupancy = max(maxOccupancy, len(buf))
	}
	if maxOccupancy > playoutCap {
		t.Fatalf("latency must stay bounded by the cap; peaked at %d", maxOccupancy)
	}
	recovered := false
	for tk := 0; tk < 30; tk++ {
		if tk%3 == 0 {
			feedFrame(&buf)
		}
		if !allZero(drainPlayout(&buf, &priming, &ticks, opusFrameSamps60ms, ceiling)) {
			recovered = true
		}
	}
	if !recovered {
		t.Fatal("playout must recover to real audio once arrivals stabilize")
	}
}

func TestPrimingFlushesPartialBufferAfterBoundedWait(t *testing.T) {
	var buf []int16
	priming := true
	var ticks uint32
	_, ceiling := playoutBounds(opusFrameSamps60ms)
	feedFrame(&buf)
	for i := uint32(0); i < maxPrimeTicks; i++ {
		if !allZero(drainPlayout(&buf, &priming, &ticks, opusFrameSamps60ms, ceiling)) || len(buf) != 960 {
			t.Fatal("still priming -> silence, frame held")
		}
	}
	if allZero(drainPlayout(&buf, &priming, &ticks, opusFrameSamps60ms, ceiling)) {
		t.Fatal("the partial buffer must flush to real audio after the bounded wait")
	}
	if len(buf) >= 960 {
		t.Fatal("the held frame was drained, not stalled forever")
	}
}

func TestPrimingTimeoutDoesNotAgeOnAnEmptyBuffer(t *testing.T) {
	var buf []int16
	priming := true
	var ticks uint32
	_, ceiling := playoutBounds(opusFrameSamps60ms)
	for i := uint32(0); i < maxPrimeTicks*2; i++ {
		if !allZero(drainPlayout(&buf, &priming, &ticks, opusFrameSamps60ms, ceiling)) {
			t.Fatal("empty buffer -> silence")
		}
	}
	feedFrame(&buf)
	if !allZero(drainPlayout(&buf, &priming, &ticks, opusFrameSamps60ms, ceiling)) || len(buf) != 960 {
		t.Fatal("one frame is below the target -> still priming")
	}
	feedFrame(&buf)
	if allZero(drainPlayout(&buf, &priming, &ticks, opusFrameSamps60ms, ceiling)) {
		t.Fatal("at the target playout starts real audio")
	}
}
