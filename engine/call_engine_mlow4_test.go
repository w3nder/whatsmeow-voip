package engine

import (
	"bytes"
	"encoding/binary"
	"slices"
	"testing"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/mlow"
	"github.com/w3nder/whatsmeow-voip/sframe"
	"github.com/w3nder/whatsmeow-voip/srtp"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/stun"
	"github.com/w3nder/whatsmeow-voip/warp"
)

func peerAudioSSRC() uint32 {
	return stun.DeriveWasmParticipantSSRC("CID", stun.FormatE2ESRTPParticipantID(mPeerLID), 0)
}

func peerVideoSSRC() uint32 {
	return stun.DeriveVideoParticipantSSRC("CID", stun.FormatE2ESRTPParticipantID(mPeerLID))
}

func plainPeerAudio(payloadType uint8, seq uint16, payload []byte) []byte {
	packet := media.EncodeRTPHeader(media.RTPHeader{
		PayloadType:    payloadType,
		SequenceNumber: seq,
		Timestamp:      uint32(seq) * mSamples,
		SSRC:           peerAudioSSRC(),
	})
	return append(packet, payload...)
}

func peerPacketCarryingAudio(t *testing.T, payloadType uint8, ssrc uint32, seq uint16, mediaBytes, audio []byte) []byte {
	return peerPacketCarryingAudioWithPadding(t, payloadType, ssrc, seq, mediaBytes, audio, false)
}

func peerPacketCarryingAudioWithPadding(t *testing.T, payloadType uint8, ssrc uint32, seq uint16, mediaBytes, audio []byte, padded bool) []byte {
	t.Helper()
	keys, ok := srtp.DeriveE2EKeys(mCallKey(), stun.FormatE2ESRTPParticipantID(mPeerLID))
	if !ok {
		t.Fatal("peer keys")
	}
	first := byte(0x90)
	if padded {
		first = 0xb0
	}
	packet := []byte{first, 0x80 | payloadType}
	packet = binary.BigEndian.AppendUint16(packet, seq)
	packet = binary.BigEndian.AppendUint32(packet, uint32(seq)*media.VideoTSStride15FPS)
	packet = binary.BigEndian.AppendUint32(packet, ssrc)
	packet = append(packet, 0xde, 0xbe, 0, 2, 0x30, media.VideoMediaFrameInfoIDR, 0x71, byte(len(mediaBytes)>>8), byte(len(mediaBytes)), 0, 0, 0)
	start := len(packet)
	packet = append(packet, mediaBytes...)
	packet = append(packet, audio...)
	srtp.CryptPayloadInPlace(&keys, ssrc, seq, 0, packet[start:])
	return warp.AppendMITag(keys.AuthKey[:], packet, 0, warp.MITagLen)
}

func mSframeSession(t *testing.T) *sframe.Session {
	t.Helper()
	s, ok := sframe.NewSession(mCallKey(), mPeerLID, mSelfLID)
	if !ok {
		t.Fatal("sframe")
	}
	return s
}

func TestSframeWrappedInboundDecryptsAndPlays(t *testing.T) {
	cfg := mConfig(true)
	cfg.EnableSframe = true
	eng := mEngineFrom(t, cfg)
	eng.Start(0, 0)
	mDrain(eng)
	peerTx := mPeerPipeline(t)
	peerSframe := mSframeSession(t)
	enc := mlow.NewEncoder()
	for n := uint32(0); n < 2; n++ {
		eng.HandleInput(1, RelayPacketInput{Packet: peerTx.ProtectAudio(peerSframe.Encrypt(mEncode(t, enc, mTone(n, 0.07))))})
	}
	var peak int16
	for k := stats.Millis(1); k <= 8; k++ {
		eng.HandleInput(k*PlayoutMS, TimeoutInput{})
		peak = max(peak, playoutPeak(mOutputs(eng)))
	}
	if peak <= 0 {
		t.Fatal("SFrame-wrapped peer audio must decrypt, MLow-decode, and reach playout")
	}
}

func TestFailedSframeCiphertextIsDeliveredButIsNotProducedAudio(t *testing.T) {
	cfg := mConfig(true)
	cfg.EnableSframe = true
	cfg.Audio = EncodedAudioConfig(media.AudioFormatMLOW16kHz60ms)
	eng := mEngineFrom(t, cfg)
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	peerTx := mPeerPipeline(t)
	peerSframe := mSframeSession(t)
	eng.HandleInput(1, RelayPacketInput{Packet: peerTx.ProtectAudio(peerSframe.Encrypt([]byte{0x50, 1, 2, 3}))})
	mDrain(eng)
	delivered := 0
	var reasons []stats.MediaSilenceReason
	for n := stats.Millis(0); n < 160; n++ {
		wrapped := peerSframe.Encrypt([]byte{0x50, 4, 5, 6})
		wrapped[0] ^= 0xFF
		now := 100 + n*60
		eng.HandleInput(now, RelayPacketInput{Packet: peerTx.ProtectAudio(wrapped)})
		eng.HandleInput(now, TimeoutInput{})
		outs := mOutputs(eng)
		delivered += countOutputs(outs, isEncodedAudio)
		for _, ev := range events(outs) {
			if s, ok := ev.(AudioSilentEvent); ok {
				reasons = append(reasons, s.DominantReason)
			}
		}
	}
	if delivered != 160 {
		t.Fatal(delivered)
	}
	if eng.MediaStats().SFrameDecryptFailed < 160 {
		t.Fatal("counted")
	}
	if !slices.Contains(reasons, stats.AuthenticationFailing) {
		t.Fatalf("the alarm has to name authentication, got %v", reasons)
	}
	if eng.MediaStats().AudioProduced() != 1 {
		t.Fatal(eng.MediaStats().AudioProduced())
	}
}

func TestFailedSframeCiphertextDoesNotCreditThePCMPathWithAudio(t *testing.T) {
	cfg := mConfig(true)
	cfg.EnableSframe = true
	eng := mEngineFrom(t, cfg).WithForeignAudioCodec(&stubForeignCodec{samples: 960})
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	peerTx := mPeerPipeline(t)
	peerSframe := mSframeSession(t)
	eng.HandleInput(1, RelayPacketInput{Packet: peerTx.ProtectAudio(peerSframe.Encrypt(bytesRepeat(0x90, 20)))})
	mDrain(eng)
	produced := eng.MediaStats().AudioProduced()
	var reasons []stats.MediaSilenceReason
	for n := stats.Millis(0); n < 160; n++ {
		wrapped := peerSframe.Encrypt(bytesRepeat(0x90, 20))
		wrapped[len(wrapped)/2] ^= 0xFF
		now := 100 + n*60
		eng.HandleInput(now, RelayPacketInput{Packet: peerTx.ProtectAudio(wrapped)})
		eng.HandleInput(now, TimeoutInput{})
		for _, ev := range events(mOutputs(eng)) {
			if s, ok := ev.(AudioSilentEvent); ok {
				reasons = append(reasons, s.DominantReason)
			}
		}
	}
	if eng.MediaStats().SFrameDecryptFailed < 160 {
		t.Fatal("counted")
	}
	if !slices.Contains(reasons, stats.AuthenticationFailing) {
		t.Fatalf("reasons %v", reasons)
	}
	if eng.MediaStats().AudioProduced() != produced {
		t.Fatal("not one of the 160 unauthenticated frames may count as produced audio")
	}
}

func TestAFailedTagCountsOnlyOnceThePeerIsKnownToWrap(t *testing.T) {
	cfg := mConfig(true)
	cfg.EnableSframe = true
	eng := mEngineFrom(t, cfg)
	eng.Start(0, 0)
	mDrain(eng)
	mAllocate(t, eng)
	peerTx := mPeerPipeline(t)
	looksWrapped := append(bytesRepeat(0x50, 24), 0, 0, 3)
	eng.HandleInput(1, RelayPacketInput{Packet: peerTx.ProtectAudio(looksWrapped)})
	mDrain(eng)
	if eng.MediaStats().SFrameDecryptFailed != 0 {
		t.Fatal("nothing has authenticated yet")
	}
	peerSframe := mSframeSession(t)
	frame := mEncode(t, mlow.NewEncoder(), mTone(0, 0.07))
	eng.HandleInput(2, RelayPacketInput{Packet: peerTx.ProtectAudio(peerSframe.Encrypt(frame))})
	mDrain(eng)
	if eng.MediaStats().SFrameDecryptFailed != 0 {
		t.Fatal("it authenticated")
	}
	eng.HandleInput(3, RelayPacketInput{Packet: peerTx.ProtectAudio(looksWrapped)})
	mDrain(eng)
	if eng.MediaStats().SFrameDecryptFailed != 1 {
		t.Fatal("a tag that fails after the peer has proven it wraps is a real failure")
	}
}

func TestCoincidentKeepaliveAndPlayoutBothFire(t *testing.T) {
	eng := mEngine(t, true)
	eng.Start(0, 0)
	mDrain(eng)
	eng.HandleInput(keepaliveMS, TimeoutInput{})
	outs := mOutputs(eng)
	if countTransmits(outs) != 2 {
		t.Fatal("keepalive allocate + ping")
	}
	if countOutputs(outs, func(o Output) bool { _, ok := o.(PlayoutOutput); return ok }) != 1 {
		t.Fatal("exactly one playout frame on the coincident tick")
	}
}

func rtcpTransmits(outs []Output) [][]byte {
	var out [][]byte
	for _, p := range transmits(outs) {
		if media.ClassifyRelayPacket(p) == media.RelayPacketRTCP {
			out = append(out, p)
		}
	}
	return out
}

func TestRTCPSenderReportsEmittedForAudioAndVideo(t *testing.T) {
	cfg := mConfig(true)
	cfg.EnableVideo = true
	callKey := cfg.CallKey
	audioSSRC := cfg.SSRC
	videoSSRC := stun.DeriveVideoParticipantSSRC(cfg.CallID, stun.FormatE2ESRTPParticipantID(cfg.SelfLID))
	eng := mEngineFrom(t, cfg)
	eng.Start(0, 0)
	mDrain(eng)
	eng.HandleInput(rtcpMS, TimeoutInput{})
	if len(rtcpTransmits(mOutputs(eng))) != 0 {
		t.Fatal("no RTCP before allocation")
	}
	allocatedAt := rtcpMS + 1
	eng.HandleInput(allocatedAt, RelayPacketInput{Packet: allocationSuccess(t, eng)})
	rtcp := rtcpTransmits(mOutputs(eng))
	if len(rtcp) != 1 {
		t.Fatal("only audio sends an initial SDES")
	}
	if s, ok := media.ParseRTCPSenderSSRC(rtcp[0]); !ok || s != audioSSRC {
		t.Fatal("ssrc")
	}
	if len(rtcp[0]) != 32+4+srtp.SRTCPAuthTagLen {
		t.Fatal(len(rtcp[0]))
	}
	transport, _ := srtp.DeriveSRTCPKeys(callKey, mSelfLID)
	plain, _, ok := srtp.UnprotectSRTCP(&transport, audioSSRC, rtcp[0])
	if !ok {
		t.Fatal("unprotect")
	}
	summary, _ := media.SummarizeRTCP(plain)
	if !slices.Equal(summary.PacketTypes, []uint8{media.RTCPPTSDES}) || !slices.Equal(summary.SDESCNAMELengths, []int{media.WhatsAppRTCPCNAMELen}) {
		t.Fatalf("%+v", summary)
	}
	eng.HandleInput(allocatedAt+rtcpMS, TimeoutInput{})
	rtcp = rtcpTransmits(mOutputs(eng))
	if len(rtcp) != 2 {
		t.Fatal("one periodic compound per active stream")
	}
	for _, c := range []struct {
		ssrc  uint32
		index uint32
	}{{audioSSRC, 2}, {videoSSRC, 1}} {
		var packet []byte
		for _, p := range rtcp {
			if s, ok := media.ParseRTCPSenderSSRC(p); ok && s == c.ssrc {
				packet = p
			}
		}
		if packet == nil || len(packet) != 60+4+srtp.SRTCPAuthTagLen {
			t.Fatal("stream RTCP packet")
		}
		at := len(packet) - srtp.SRTCPAuthTagLen - 4
		if binary.BigEndian.Uint32(packet[at:])&0x7fff_ffff != c.index {
			t.Fatal("index")
		}
		plain, _, ok := srtp.UnprotectSRTCP(&transport, c.ssrc, packet)
		if !ok {
			t.Fatal("unprotect")
		}
		summary, _ := media.SummarizeRTCP(plain)
		if !slices.Equal(summary.PacketTypes, []uint8{media.RTCPPTSR, media.RTCPPTSDES}) || !slices.Equal(summary.SDESCNAMELengths, []int{media.WhatsAppRTCPCNAMELen}) {
			t.Fatalf("%+v", summary)
		}
	}
}

func be32(v uint32) []byte {
	return binary.BigEndian.AppendUint32(nil, v)
}

func TestVideoSenderReportCarriesNativeVideoReceptionBlock(t *testing.T) {
	cfg := mConfig(true)
	cfg.EnableVideo = true
	callKey := cfg.CallKey
	localVideoSSRC := stun.DeriveVideoParticipantSSRC(cfg.CallID, stun.FormatE2ESRTPParticipantID(cfg.SelfLID))
	peerASSRC := stun.DeriveWasmParticipantSSRC(cfg.CallID, stun.FormatE2ESRTPParticipantID(cfg.PeerLID), 0)
	peerVSSRC := stun.DeriveVideoParticipantSSRC(cfg.CallID, stun.FormatE2ESRTPParticipantID(cfg.PeerLID))
	eng := mEngineFrom(t, cfg)
	eng.Start(0, 1_700_000_000_000)
	mDrain(eng)
	eng.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, eng)})
	mDrain(eng)
	peerAudio := mustPipeline(t, MediaPipelineParams{CallKey: callKey, SelfLID: mPeerLID, PeerLID: mSelfLID, SSRC: peerASSRC, SamplesPerPacket: mSamples, WarpMITagLen: warp.MITagLen})
	audio := peerAudio.ProtectAudio([]byte{0xf8, 0xff, 0xfe})
	eng.HandleInput(100, RelayPacketInput{Packet: audio})
	mDrain(eng)
	peerVideo := mPeerVideoPipe(t)
	vp := peerVideo.ProtectVideo(videoAU(100))
	video := vp[len(vp)-1]
	eng.HandleInput(101, RelayPacketInput{Packet: video})
	mDrain(eng)
	eng.HandleInput(1+rtcpMS, TimeoutInput{})
	outs := mOutputs(eng)
	var protected []byte
	for _, p := range transmits(outs) {
		if s, ok := media.ParseRTCPSenderSSRC(p); ok && s == localVideoSSRC {
			protected = p
			break
		}
	}
	if protected == nil || len(protected) != 76+32+4+srtp.SRTCPAuthTagLen {
		t.Fatal("video Sender Report")
	}
	transport, _ := srtp.DeriveSRTCPKeys(callKey, mSelfLID)
	plain, _, ok := srtp.UnprotectSRTCP(&transport, localVideoSSRC, protected)
	if !ok {
		t.Fatal("unprotect")
	}
	if !bytes.Equal(plain[:4], []byte{0x91, media.RTCPPTSR, 0, 18}) || !bytes.Equal(plain[28:32], be32(peerVSSRC)) || !bytes.Equal(plain[52:56], be32(101)) || !bytes.Equal(plain[56:76], make([]byte, 20)) || !bytes.Equal(plain[76:80], []byte{0x91, media.RTCPPTSDES, 0, 7}) {
		t.Fatalf("%x", plain)
	}
	summary, _ := media.SummarizeRTCP(plain)
	if !slices.Equal(summary.PacketTypes, []uint8{media.RTCPPTSR, media.RTCPPTSDES}) || !slices.Equal(summary.ReferencedSSRCs, []uint32{peerVSSRC}) || len(summary.ReportBlocks) != 1 {
		t.Fatalf("%+v", summary)
	}
	expected := make([]byte, 24)
	copy(expected, be32(101))
	if !bytes.Equal(summary.ReportBlocks[0].ProfileExtension, expected) || !summary.UsesWhatsAppProfileExtension {
		t.Fatal("profile extension")
	}
	checkReport := func(outputs []Output, localSSRC, nbytes, rate uint32) {
		t.Helper()
		var packet []byte
		for _, p := range transmits(outputs) {
			if s, ok := media.ParseRTCPSenderSSRC(p); ok && s == localSSRC && len(p) > 1 && p[1] == media.RTCPPTSR {
				packet = p
				break
			}
		}
		if packet == nil {
			t.Fatal("stream Sender Report")
		}
		plain, _, ok := srtp.UnprotectSRTCP(&transport, localSSRC, packet)
		if !ok {
			t.Fatal("unprotect")
		}
		if !bytes.Equal(plain[52:56], be32(nbytes)) || !bytes.Equal(plain[56:72], make([]byte, 16)) || !bytes.Equal(plain[72:76], be32(rate)) {
			t.Fatalf("bytes %d rate %d: %x", nbytes, rate, plain[52:76])
		}
	}
	localAudioSSRC := eng.media.pipe.SendSSRC()
	checkReport(outs, localAudioSSRC, 3, 0)
	fp := peerVideo.ProtectVideo(videoAU(70))
	forged := fp[len(fp)-1]
	forged[len(forged)-1] ^= 1
	eng.HandleInput(rtcpMS+10, RelayPacketInput{Packet: forged})
	eng.HandleInput(rtcpMS+11, RelayPacketInput{Packet: video})
	eng.HandleInput(rtcpMS+12, RelayPacketInput{Packet: audio})
	audioHeader, _ := media.ParseRTPHeader(audio)
	carriedAudio := plainPeerAudio(audioHeader.PayloadType, 10, []byte{0xf8, 0xff, 0xfe})
	carrier := peerPacketCarryingAudioWithPadding(t, media.RTPPayloadTypeH264, peerVSSRC, 20, []byte{0x41, 1, 2, 3, 0, 0, 3}, carriedAudio, true)
	eng.HandleInput(rtcpMS+20, RelayPacketInput{Packet: carrier})
	padded := peerPacketCarryingAudioWithPadding(t, audioHeader.PayloadType, peerASSRC, 30, []byte{0xf8, 0xff, 0xfe, 0, 2}, nil, true)
	eng.HandleInput(rtcpMS+21, RelayPacketInput{Packet: padded})
	mDrain(eng)
	eng.HandleInput(1+2*rtcpMS, TimeoutInput{})
	outs = mOutputs(eng)
	addedVideo := uint32(4 + len(carriedAudio))
	checkReport(outs, localVideoSSRC, 101+addedVideo, addedVideo*8000/uint32(rtcpMS))
	checkReport(outs, localAudioSSRC, 9, 6*8000/uint32(rtcpMS))
}
