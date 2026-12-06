package engine

import (
	"math"
	"testing"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/mlow"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/stun"
	"github.com/w3nder/whatsmeow-voip/warp"
)

const (
	mSelfLID = "111111111111111:0@lid"
	mPeerLID = "222222222222222:0@lid"
	mSSRC    = uint32(0x5741_0001)
	mSamples = uint32(960)
)

func mCallKey() []byte {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	return key
}

func mConfig(enableMedia bool) CallConfig {
	return CallConfig{
		CallID:       "CID",
		Direction:    signaling.CallDirectionIncoming,
		SelfLID:      mSelfLID,
		PeerLID:      mPeerLID,
		CallKey:      mCallKey(),
		SSRC:         mSSRC,
		Audio:        AudioConfigMLOWPCM,
		RelayToken:   bytesRepeat(0xAB, 16),
		AuthToken:    bytesRepeat(0xCD, 8),
		RelayIP:      "203.0.113.7",
		RelayPort:    3478,
		IntegrityKey: []byte("relay-key"),
		WarpMITagLen: 4,
		EnableMedia:  enableMedia,
	}
}

func mEngine(t *testing.T, enableMedia bool) *CallEngine {
	t.Helper()
	return mEngineFrom(t, mConfig(enableMedia))
}

func mEngineFrom(t *testing.T, cfg CallConfig) *CallEngine {
	t.Helper()
	e, err := NewCallEngine(cfg, seqTx())
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func mustJID(t *testing.T, s string) types.JID {
	t.Helper()
	j, err := types.ParseJID(s)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func mGroupUpdate(t *testing.T, mediaKind string) signaling.GroupCallUpdate {
	selfUser := lid("111111111111111")
	peerUser := lid("222222222222222")
	return signaling.GroupCallUpdate{
		CallID:         "CID",
		CallCreator:    selfUser,
		TransactionID:  7,
		Media:          mediaKind,
		ConnectedLimit: 32,
		Joinable:       true,
		AVUpgradable:   true,
		Participants: []signaling.GroupCallParticipant{
			{JID: selfUser, State: strp("connected"), Devices: []signaling.GroupCallDevice{{JID: mustJID(t, mSelfLID), PID: u32p(1)}}},
			{JID: peerUser, State: strp("connected"), Devices: []signaling.GroupCallDevice{{JID: mustJID(t, mPeerLID), PID: u32p(2)}}},
		},
	}
}

func mGroupEngine(t *testing.T, video bool) (*CallEngine, []byte) {
	t.Helper()
	cfg := mConfig(true)
	cfg.EnableVideo = video
	e := mEngineFrom(t, cfg)
	kind := "audio"
	if video {
		kind = "video"
	}
	update := mGroupUpdate(t, kind)
	if err := e.ConfigureGroup(GroupEngineConfig{CallCreator: update.CallCreator, SelfJID: mustJID(t, mSelfLID), InitialUpdate: update}); err != nil {
		t.Fatalf("configure group: %v", err)
	}
	epoch := bytesRepeat(0x42, 32)
	if r, err := e.ApplyGroupRawEpoch(7, epoch); err != nil || r != GroupEpochInstalled {
		t.Fatalf("install epoch: %v %v", r, err)
	}
	return e, epoch
}

func mGroupPeerAudio(t *testing.T, epoch []byte) *MediaPipeline {
	t.Helper()
	peerID := stun.FormatE2ESRTPParticipantID(mPeerLID)
	return mustPipeline(t, MediaPipelineParams{
		CallKey:          epoch,
		SelfLID:          mPeerLID,
		PeerLID:          mSelfLID,
		SSRC:             stun.DeriveWasmParticipantSSRC("CID", peerID, 0),
		SamplesPerPacket: mSamples,
		WarpMITagLen:     warp.MITagLen,
	})
}

func mGroupPeerVideo(t *testing.T, epoch []byte) *VideoPipeline {
	t.Helper()
	peerID := stun.FormatE2ESRTPParticipantID(mPeerLID)
	v, ok := NewVideoPipeline(VideoPipelineParams{
		CallKey:      epoch,
		SelfLID:      mPeerLID,
		PeerLID:      mSelfLID,
		SSRC:         stun.DeriveVideoParticipantSSRC("CID", peerID),
		TSStride:     media.VideoTSStride15FPS,
		WarpMITagLen: warp.MITagLen,
	})
	if !ok {
		t.Fatal("peer video pipeline")
	}
	return v
}

func mDrain(e *CallEngine) ([]Output, stats.Millis) {
	var out []Output
	for {
		o := e.PollOutput()
		if t, ok := o.(TimeoutOutput); ok {
			return out, t.Deadline
		}
		out = append(out, o)
	}
}

func mOutputs(e *CallEngine) []Output {
	out, _ := mDrain(e)
	return out
}

func mAllocateErrorFor(t *testing.T, e *CallEngine, code uint16) []byte {
	t.Helper()
	if !e.hasAllocateTransactionID {
		t.Fatal("current allocation transaction")
	}
	return allocationError(e.allocateTransactionID, code)
}

func countTransmits(outs []Output) int {
	return countOutputs(outs, isTransmit)
}

func feedFrame(b *[]int16) {
	for i := 0; i < 960; i++ {
		*b = append(*b, int16(i%200)-99)
	}
}

func mPeerPipeline(t *testing.T) *MediaPipeline {
	t.Helper()
	return mustPipeline(t, MediaPipelineParams{
		CallKey:          mCallKey(),
		SelfLID:          mPeerLID,
		PeerLID:          mSelfLID,
		SSRC:             mSSRC,
		SamplesPerPacket: mSamples,
		WarpMITagLen:     warp.MITagLen,
	})
}

func mAllocate(t *testing.T, e *CallEngine) {
	t.Helper()
	e.HandleInput(0, RelayPacketInput{Packet: allocationSuccess(t, e)})
	mDrain(e)
}

func mAllocatedEngine(t *testing.T) *CallEngine {
	t.Helper()
	e := mEngine(t, true)
	e.Start(0, 0)
	mDrain(e)
	mAllocate(t, e)
	return e
}

func connectedCount(outs []Output) int {
	return countOutputs(outs, isMediaConnected)
}

func mTone(n uint32, step float64) []float32 {
	out := make([]float32, mSamples)
	for i := range out {
		out[i] = float32(0.3 * math.Sin((float64(i)+float64(n*mSamples))*step))
	}
	return out
}

func mEncode(t *testing.T, enc *mlow.Encoder, pcm []float32) []byte {
	t.Helper()
	frame, err := enc.Encode(pcm)
	if err != nil {
		t.Fatalf("mlow encode: %v", err)
	}
	return frame
}

func playoutPeak(outs []Output) int16 {
	var peak int16
	for _, o := range outs {
		if p, ok := o.(PlayoutOutput); ok {
			for _, s := range p.PCM {
				a := s
				if a < 0 {
					if a == math.MinInt16 {
						a = math.MaxInt16
					} else {
						a = -a
					}
				}
				if a > peak {
					peak = a
				}
			}
		}
	}
	return peak
}

func firstEvent[T CallEvent](outs []Output) (T, bool) {
	for _, ev := range events(outs) {
		if v, ok := ev.(T); ok {
			return v, true
		}
	}
	var zero T
	return zero, false
}

func countEvents[T CallEvent](outs []Output) int {
	n := 0
	for _, ev := range events(outs) {
		if _, ok := ev.(T); ok {
			n++
		}
	}
	return n
}
