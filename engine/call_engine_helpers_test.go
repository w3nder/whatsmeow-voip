package engine

import (
	"errors"
	"slices"
	"testing"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stun"
)

const (
	encSelfLID = "15550001111:0@lid"
	encPeerLID = "15550002222:0@lid"
)

func lid(user string) types.JID {
	return types.NewJID(user, types.HiddenUserServer)
}

func pnJID(user string) types.JID {
	return types.NewJID(user, types.DefaultUserServer)
}

func u32p(v uint32) *uint32 { return &v }

func u16p(v uint16) *uint16 { return &v }

func strp(v string) *string { return &v }

func seqTx() TxIDSource { return NewSequentialTxIDs() }

func encodedConfig() CallConfig {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	return CallConfig{
		CallID:       "ENCODED-AUDIO-TEST",
		Direction:    signaling.CallDirectionIncoming,
		SelfLID:      encSelfLID,
		PeerLID:      encPeerLID,
		CallKey:      key,
		SSRC:         0x5741_0001,
		Audio:        EncodedAudioConfig(media.AudioFormatOpus16kHz60ms),
		RelayToken:   bytesRepeat(0xAB, 16),
		AuthToken:    bytesRepeat(0xCD, 8),
		RelayIP:      "203.0.113.7",
		RelayPort:    3478,
		IntegrityKey: []byte("relay-key"),
		WarpMITagLen: 4,
		EnableMedia:  true,
	}
}

func bytesRepeat(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}

func drainAll(e *CallEngine) []Output {
	var outputs []Output
	for {
		output := e.PollOutput()
		if _, ok := output.(TimeoutOutput); ok {
			return outputs
		}
		outputs = append(outputs, output)
	}
}

func allocationSuccess(t *testing.T, e *CallEngine) []byte {
	t.Helper()
	if !e.hasAllocateTransactionID {
		t.Fatal("current allocation transaction")
	}
	return stun.EncodeRequest(stun.MsgAllocateSuccess, e.allocateTransactionID, nil, nil, false)
}

func allocationError(transactionID [12]byte, code uint16) []byte {
	class := byte(code / 100)
	number := byte(code % 100)
	errAttr := []byte{0x00, 0x09, 0x00, 0x04, 0x00, 0x00, class, number}
	return stun.EncodeRequest(stun.MsgAllocateError, transactionID, errAttr, nil, false)
}

func remoteGroupPIDs(update *signaling.GroupCallUpdate, localDevice types.JID) []uint32 {
	var pids []uint32
	for i := range update.Participants {
		participant := &update.Participants[i]
		if !participant.IsConnected() {
			continue
		}
		for j := range participant.Devices {
			device := &participant.Devices[j]
			if signaling.GroupDeviceIsLocal(participant, device, localDevice) {
				continue
			}
			if device.PID != nil {
				pids = append(pids, *device.PID)
			}
		}
	}
	slices.Sort(pids)
	return slices.Compact(pids)
}

func connectedParticipant(jid types.JID, pid uint32) signaling.GroupCallParticipant {
	return signaling.GroupCallParticipant{
		JID:   jid,
		State: strp("connected"),
		Devices: []signaling.GroupCallDevice{{
			JID: jid,
			PID: u32p(pid),
		}},
	}
}

func encGroupUpdate() signaling.GroupCallUpdate {
	creator := lid("15550001111")
	peer := lid("15550002222")
	return signaling.GroupCallUpdate{
		CallID:         "ENCODED-AUDIO-TEST",
		CallCreator:    creator,
		TransactionID:  7,
		Media:          "audio",
		ConnectedLimit: 32,
		Joinable:       true,
		AVUpgradable:   true,
		Participants: []signaling.GroupCallParticipant{
			connectedParticipant(creator, 1),
			connectedParticipant(peer, 2),
		},
	}
}

func encGroupRelay() *signaling.GroupCallRelay {
	return &signaling.GroupCallRelay{
		TransactionID:   u32p(7),
		SelfPID:         u32p(1),
		UUID:            "relay",
		ParticipantUUID: "participant",
		WarpMITagLen:    u32p(4),
		Key:             []byte("relay-key"),
		Tokens:          [][]byte{{0x47}},
		AuthTokens:      [][]byte{{0x57}},
		Endpoints: []signaling.GroupCallRelayEndpoint{{
			RelayID:   1,
			TokenID:   0,
			RelayName: "relay-1",
			IPv4:      strp("203.0.113.7"),
			Port:      u16p(3480),
		}},
	}
}

func encGroupEngine(t *testing.T) *CallEngine {
	t.Helper()
	relay := encGroupRelay()
	update := encGroupUpdate()
	update.Media = "video"
	update.Relay = relay
	config, err := CallConfigForGroup(signaling.CallDirectionOutgoing, update.CallID, encSelfLID, encSelfLID, relay)
	if err != nil {
		t.Fatalf("group config: %v", err)
	}
	config.Audio = EncodedAudioConfig(media.AudioFormatOpus16kHz60ms)
	config.EnableVideo = true
	engine, err := NewCallEngine(config, seqTx())
	if err != nil {
		t.Fatalf("group engine: %v", err)
	}
	if err := engine.ConfigureGroup(GroupEngineConfig{
		CallCreator:   update.CallCreator,
		SelfJID:       lid("15550001111"),
		InitialUpdate: update,
	}); err != nil {
		t.Fatalf("configure group: %v", err)
	}
	return engine
}

func isH264Transmit(output Output) bool {
	transmit, ok := output.(TransmitOutput)
	if !ok {
		return false
	}
	header, ok := media.ParseRTPHeader(transmit.Packet)
	return ok && header.PayloadType == media.RTPPayloadTypeH264
}

func anyOutput(outputs []Output, f func(Output) bool) bool {
	return slices.ContainsFunc(outputs, f)
}

func countOutputs(outputs []Output, f func(Output) bool) int {
	n := 0
	for _, o := range outputs {
		if f(o) {
			n++
		}
	}
	return n
}

func isTransmit(o Output) bool {
	_, ok := o.(TransmitOutput)
	return ok
}

func isKeyframeNeeded(o Output) bool {
	ev, ok := o.(EventOutput)
	if !ok {
		return false
	}
	_, ok = ev.Event.(VideoKeyframeNeededEvent)
	return ok
}

func isMediaConnected(o Output) bool {
	ev, ok := o.(EventOutput)
	if !ok {
		return false
	}
	_, ok = ev.Event.(MediaConnectedEvent)
	return ok
}

func isEncodedAudio(o Output) bool {
	_, ok := o.(EncodedAudioOutput)
	return ok
}

func keyframeRequestCount(outputs []Output) int {
	return countOutputs(outputs, isKeyframeNeeded)
}

func transmits(outputs []Output) [][]byte {
	var out [][]byte
	for _, o := range outputs {
		if t, ok := o.(TransmitOutput); ok {
			out = append(out, t.Packet)
		}
	}
	return out
}

func events(outputs []Output) []CallEvent {
	var out []CallEvent
	for _, o := range outputs {
		if ev, ok := o.(EventOutput); ok {
			out = append(out, ev.Event)
		}
	}
	return out
}

func requireGroupMediaErr(t *testing.T, err, target error) {
	t.Helper()
	var wrapped *EngineGroupMediaError
	if !errors.As(err, &wrapped) || !errors.Is(err, target) {
		t.Fatalf("expected group media error %v, got %v", target, err)
	}
}

func mustPipeline(t *testing.T, p MediaPipelineParams) *MediaPipeline {
	t.Helper()
	pipe, ok := NewMediaPipeline(p)
	if !ok {
		t.Fatal("media pipeline")
	}
	return pipe
}

func peerGroupSender(t *testing.T, epoch []byte, callID string, peer, self types.JID) *MediaPipeline {
	t.Helper()
	peerID := stun.FormatE2ESRTPParticipantID(peer.String())
	pipe := mustPipeline(t, MediaPipelineParams{
		CallKey:          epoch,
		SelfLID:          peer.String(),
		PeerLID:          self.String(),
		SSRC:             stun.DeriveWasmParticipantSSRC(callID, peerID, stun.WasmRelayStreamSlotWords[0]),
		SamplesPerPacket: media.AudioFormatOpus16kHz60ms.RTPTimestampStep,
		WarpMITagLen:     4,
	})
	if !pipe.SetAudioPayloadType(media.AudioFormatOpus16kHz60ms.RTPPayloadType) {
		t.Fatal("payload type")
	}
	return pipe
}
