package engine

import (
	"bytes"
	"fmt"
	"net/netip"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"

	"github.com/w3nder/whatsmeow-voip/appdata"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/srtp"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/stun"
)

func TestRequestedGroupRekeyGatesInboundMediaFromTheRetiredEpoch(t *testing.T) {
	oldEpoch := bytesRepeat(0x42, 32)
	newEpoch := bytesRepeat(0x48, 32)
	update := encGroupUpdate()
	callID := update.CallID
	selfJID := update.Participants[0].Devices[0].JID
	peerJID := update.Participants[1].Devices[0].JID
	oldSender := peerGroupSender(t, oldEpoch, callID, peerJID, selfJID)
	engine := encGroupEngine(t)
	if r, err := engine.ApplyGroupRawEpoch(7, oldEpoch); err != nil || r != GroupEpochInstalled {
		t.Fatal(err)
	}
	engine.HandleInput(1, RelayPacketInput{Packet: oldSender.ProtectAudio([]byte{0x08, 1, 2, 3})})
	if !anyOutput(drainAll(engine), isEncodedAudio) {
		t.Fatal("the installed epoch must initially admit inbound media")
	}
	rekey := update
	rekey.TransactionID = 8
	rekey.RekeyRequested = true
	if r, err := engine.ApplyGroupUpdate(2, &rekey); err != nil || r != GroupRosterApplied {
		t.Fatal(err)
	}
	engine.HandleInput(3, RelayPacketInput{Packet: oldSender.ProtectAudio([]byte{0x08, 4, 5, 6})})
	if anyOutput(drainAll(engine), isEncodedAudio) {
		t.Fatal("old-key inbound media must remain gated while the requested epoch is pending")
	}
	stanza := waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"from": peerJID, "id": "REKEY-NO-T"},
		Content: []waBinary.Node{{
			Tag:   "enc_rekey",
			Attrs: waBinary.Attrs{"call-id": callID, "call-creator": rekey.CallCreator, "transaction-id": "8"},
			Content: []waBinary.Node{
				{Tag: "encopt", Attrs: waBinary.Attrs{"keygen": "2"}},
				{Tag: "enc", Attrs: waBinary.Attrs{"type": "msg", "v": "2"}, Content: []byte{0xEE}},
			},
		}},
	}
	parsed, err := signaling.ParseCallStanza(&stanza)
	if err != nil || parsed == nil {
		t.Fatalf("rekey without t must reach the engine: %v", err)
	}
	action, ok := parsed.Action.(*signaling.EncRekeyAction)
	if !ok {
		valueAction, okValue := parsed.Action.(signaling.EncRekeyAction)
		if !okValue {
			t.Fatalf("expected rekey, got %T", parsed.Action)
		}
		action = &valueAction
	}
	if r, err := engine.ApplyGroupRawEpoch(action.Rekey.TransactionID, newEpoch); err != nil || r != GroupEpochInstalled {
		t.Fatal(err)
	}
	if !oldSender.RekeySendFromRaw(newEpoch, peerJID.String()) {
		t.Fatal("rekey sender")
	}
	engine.HandleInput(4, RelayPacketInput{Packet: oldSender.ProtectAudio([]byte{0x08, 7, 8, 9})})
	if !anyOutput(drainAll(engine), isEncodedAudio) {
		t.Fatal("inbound media must resume under the requested epoch")
	}
}

func isRTCPReceived(o Output) bool {
	ev, ok := o.(EventOutput)
	if !ok {
		return false
	}
	_, ok = ev.Event.(RTCPReceivedEvent)
	return ok
}

func TestRequestedGroupRekeyGatesInboundRTCPAndItsReplayIndex(t *testing.T) {
	oldEpoch := bytesRepeat(0x42, 32)
	newEpoch := bytesRepeat(0x48, 32)
	update := encGroupUpdate()
	peerJID := update.Participants[1].Devices[0].JID
	peerID := stun.FormatE2ESRTPParticipantID(peerJID.String())
	peerSSRC := stun.DeriveWasmParticipantSSRC(update.CallID, peerID, stun.WasmRelayStreamSlotWords[0])
	engine := encGroupEngine(t)
	if _, err := engine.ApplyGroupRawEpoch(7, oldEpoch); err != nil {
		t.Fatal(err)
	}
	localSSRC := engine.media.pipe.SendSSRC()
	protect := func(epoch []byte, index uint32) []byte {
		rr := []byte{0x81, media.RTCPPTRR, 0, 7}
		rr = append(rr, byte(peerSSRC>>24), byte(peerSSRC>>16), byte(peerSSRC>>8), byte(peerSSRC))
		rr = append(rr, byte(localSSRC>>24), byte(localSSRC>>16), byte(localSSRC>>8), byte(localSSRC))
		rr = append(rr, make([]byte, 20)...)
		keys, ok := srtp.DeriveSRTCPKeysFromRaw(epoch, peerID)
		if !ok {
			t.Fatal("peer group SRTCP keys")
		}
		return srtp.ProtectSRTCP(&keys, peerSSRC, index, rr)
	}
	engine.HandleInput(1, RelayPacketInput{Packet: protect(oldEpoch, 0)})
	if !anyOutput(drainAll(engine), isRTCPReceived) {
		t.Fatal("the installed epoch must initially admit authenticated RTCP")
	}
	rekey := update
	rekey.TransactionID = 8
	rekey.RekeyRequested = true
	if _, err := engine.ApplyGroupUpdate(2, &rekey); err != nil {
		t.Fatal(err)
	}
	engine.HandleInput(3, RelayPacketInput{Packet: protect(oldEpoch, 10_000)})
	if anyOutput(drainAll(engine), isRTCPReceived) {
		t.Fatal("old-key RTCP must not advance replay state while the requested epoch is pending")
	}
	if r, err := engine.ApplyGroupRawEpoch(8, newEpoch); err != nil || r != GroupEpochInstalled {
		t.Fatal(err)
	}
	engine.HandleInput(4, RelayPacketInput{Packet: protect(newEpoch, 1)})
	if !anyOutput(drainAll(engine), isRTCPReceived) {
		t.Fatal("the low legitimate index must remain admissible after the requested rekey")
	}
}

func TestRosterOnlyGroupUpdateRebuildsCachedRelaySubscriptions(t *testing.T) {
	engine, err := NewCallEngine(encodedConfig(), seqTx())
	if err != nil {
		t.Fatal(err)
	}
	initial := encGroupUpdate()
	if _, err := engine.ApplyGroupUpdate(0, &initial); err != nil {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	update := encGroupUpdate()
	update.TransactionID = 8
	update.Participants = append(update.Participants, connectedParticipant(lid("15550003333"), 3))
	if _, err := engine.ApplyGroupUpdate(1, &update); err != nil {
		t.Fatal(err)
	}
	packets := transmits(drainAll(engine))
	if len(packets) == 0 {
		t.Fatal("updated allocation")
	}
	subscriptions := stun.CreateWasmGroupReceiverSubscriptions([]uint32{2, 3})
	if !bytes.Contains(packets[0], subscriptions) {
		t.Fatal("the refreshed allocation must subscribe to the complete current PID roster")
	}
}

func TestAGroupCallNeverReportsADirectAudioStall(t *testing.T) {
	engine := encGroupEngine(t)
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	engine.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, engine)})
	drainAll(engine)
	for tick := stats.Millis(1); tick <= 40; tick++ {
		engine.HandleInput(tick*500, TimeoutInput{})
		for _, ev := range events(drainAll(engine)) {
			switch ev.(type) {
			case AudioReceptionStalledEvent, AudioSilentEvent:
				t.Fatalf("a group call must not raise the direct-audio alarms, got %#v", ev)
			}
		}
	}
}

func hasEvent[T CallEvent](outputs []Output) bool {
	for _, ev := range events(outputs) {
		if _, ok := ev.(T); ok {
			return true
		}
	}
	return false
}

func TestGroupRelayEndpointChangeRequestsReconnectBeforeAllocate(t *testing.T) {
	engine := encGroupEngine(t)
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	engine.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, engine)})
	if !hasEvent[RelayAllocatedEvent](drainAll(engine)) {
		t.Fatal("allocated")
	}
	update := encGroupUpdate()
	update.TransactionID = 8
	relay := encGroupRelay()
	relay.TransactionID = u32p(8)
	relay.Endpoints[0].IPv4 = strp("203.0.113.8")
	relay.Endpoints[0].Port = u16p(3481)
	update.Relay = relay
	if _, err := engine.ApplyGroupUpdate(2_000, &update); err != nil {
		t.Fatal(err)
	}
	outputs := drainAll(engine)
	expected := netip.MustParseAddrPort("203.0.113.8:3481")
	reconnectIndex, allocateIndex := -1, -1
	for i, o := range outputs {
		if r, ok := o.(ReconnectRelayOutput); ok && r.Addr == expected && reconnectIndex < 0 {
			reconnectIndex = i
		}
		if _, ok := o.(TransmitOutput); ok && allocateIndex < 0 {
			allocateIndex = i
		}
	}
	if reconnectIndex < 0 || allocateIndex < 0 || reconnectIndex >= allocateIndex {
		t.Fatal("the shell must redial before sending the replacement allocate")
	}
	if engine.allocateDeadline != stats.Never {
		t.Fatal("the reconnect handshake must not consume the allocation response budget")
	}
	engine.RelayReconnected(14_000)
	engine.HandleInput(23_999, TimeoutInput{})
	if hasEvent[RelayAllocateTimedOutEvent](drainAll(engine)) {
		t.Fatal("the replacement allocation retains its full response budget after reconnect")
	}
	engine.HandleInput(24_000, TimeoutInput{})
	if !hasEvent[RelayAllocateTimedOutEvent](drainAll(engine)) {
		t.Fatal("a replacement relay must retain the initial allocation timeout safety net")
	}
}

func TestCommittedRelayOnlyRefreshMigratesMediaWithoutReplayingTheRoster(t *testing.T) {
	engine := encGroupEngine(t)
	initial := encGroupUpdate()
	initial.Media = "video"
	initial.Relay = encGroupRelay()
	control := signaling.NewGroupCallState(initial.CallID, initial.CallCreator)
	if control.ApplyUpdate(cloneGroupCallUpdate(&initial)) != signaling.GroupStateApplied {
		t.Fatal("apply initial")
	}
	latest := cloneGroupCallUpdate(&initial)
	latest.TransactionID = 15
	latest.Participants[1].Devices[0].PID = u32p(0)
	added := latest.Participants[1]
	added.JID = lid("15550003333")
	added.Devices = []signaling.GroupCallDevice{{JID: added.JID, PID: u32p(3)}}
	latest.Participants = append(latest.Participants, added)
	if control.ApplyUpdate(cloneGroupCallUpdate(&latest)) != signaling.GroupStateApplied {
		t.Fatal("apply latest")
	}
	if r, err := engine.ApplyGroupUpdate(1, &latest); err != nil || r != GroupRosterApplied {
		t.Fatal(err)
	}
	if r, err := engine.ApplyGroupRawEpoch(7, bytesRepeat(9, 32)); err != nil || r != GroupEpochInstalled {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	engine.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, engine)})
	drainAll(engine)
	if !engine.IsAllocated() {
		t.Fatal("allocated")
	}
	older := cloneGroupCallUpdate(&initial)
	older.Media = "audio"
	older.RekeyRequested = true
	olderRelay := *initial.Relay
	olderRelay.TransactionID = u32p(8)
	olderRelay.Endpoints = append([]signaling.GroupCallRelayEndpoint(nil), initial.Relay.Endpoints...)
	olderRelay.Endpoints[0].IPv4 = strp("203.0.113.8")
	olderRelay.Endpoints[0].Port = u16p(3481)
	olderRelay.Tokens = [][]byte{{0x48}}
	older.Relay = &olderRelay
	if control.ApplyUpdate(older) != signaling.GroupStateApplied {
		t.Fatal("apply older")
	}
	committed := control.Snapshot()
	if committed.TransactionID != 15 {
		t.Fatal(committed.TransactionID)
	}
	if r, err := engine.ApplyGroupUpdate(2_000, committed); err != nil || r != GroupRosterStale {
		t.Fatalf("%v %v", r, err)
	}
	if engine.relayAddr != netip.MustParseAddrPort("203.0.113.8:3481") || engine.IsAllocated() {
		t.Fatal("relay migrated")
	}
	group := engine.group
	if tx, ok := group.registry.RosterTransaction(); !ok || tx != 15 {
		t.Fatal(tx)
	}
	if tx, ok := group.registry.InstalledEpochTransaction(); !ok || tx != 7 {
		t.Fatal(tx)
	}
	if !equalUint32s(group.registry.activePIDs(), []uint32{0, 3}) {
		t.Fatal(group.registry.activePIDs())
	}
	if group.hasRequiredEpoch || engine.media.video == nil {
		t.Fatal("no roster replay")
	}
	outputs := drainAll(engine)
	if len(outputs) == 0 {
		t.Fatal("outputs")
	}
	if _, ok := outputs[0].(ReconnectRelayOutput); !ok {
		t.Fatal("reconnect first")
	}
	packets := transmits(outputs)
	if len(packets) == 0 || !bytes.Contains(packets[0], stun.CreateWasmGroupReceiverSubscriptions([]uint32{0, 3})) {
		t.Fatal("new credentials retain the complete committed PID0/3 subscription")
	}
	if engine.allocateDeadline != stats.Never {
		t.Fatal("redial is not charged to allocation budget")
	}
	engine.RelayReconnected(3_000)
	engine.HandleInput(3_001, RelayPacketInput{Packet: allocationSuccess(t, engine)})
	drainAll(engine)
	if !engine.IsAllocated() {
		t.Fatal("allocated")
	}
	if _, err := engine.ApplyGroupUpdate(3_002, committed); err != nil {
		t.Fatal(err)
	}
	if len(drainAll(engine)) != 0 {
		t.Fatal("equal relay allocation cannot reallocate")
	}
	next := cloneGroupCallUpdate(committed)
	next.TransactionID = 16
	next.Relay = encGroupRelay()
	if r, err := engine.ApplyGroupUpdate(3_003, &next); err != nil || r != GroupRosterApplied {
		t.Fatal(err)
	}
	if engine.relayAddr != netip.MustParseAddrPort("203.0.113.8:3481") || !engine.IsAllocated() {
		t.Fatal("relay unchanged")
	}
	if len(drainAll(engine)) != 0 {
		t.Fatal("fresh roster cannot roll media allocation backwards")
	}
}

func rotatedRelayUpdate() signaling.GroupCallUpdate {
	update := encGroupUpdate()
	update.TransactionID = 8
	relay := encGroupRelay()
	relay.TransactionID = u32p(8)
	relay.Key = []byte("rotated-relay-key")
	relay.Tokens[0] = []byte{0x48}
	relay.AuthTokens[0] = []byte{0x58}
	update.Relay = relay
	return update
}

func TestGroupRelayCredentialRefreshRearmsAllocationOnTheSameEndpoint(t *testing.T) {
	engine := encGroupEngine(t)
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	engine.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, engine)})
	drainAll(engine)
	if !engine.IsAllocated() {
		t.Fatal("allocated")
	}
	update := rotatedRelayUpdate()
	if _, err := engine.ApplyGroupUpdate(2_000, &update); err != nil {
		t.Fatal(err)
	}
	if engine.IsAllocated() {
		t.Fatal("new credentials require a fresh allocation acknowledgement")
	}
	outputs := drainAll(engine)
	if !anyOutput(outputs, isTransmit) {
		t.Fatal("the credential refresh must emit a replacement allocation")
	}
	if anyOutput(outputs, func(o Output) bool { _, ok := o.(ReconnectRelayOutput); return ok }) {
		t.Fatal("unchanged relay coordinates must not reconnect the socket")
	}
	engine.HandleInput(2_000+allocateTimeoutMS, TimeoutInput{})
	if !hasEvent[RelayAllocateTimedOutEvent](drainAll(engine)) {
		t.Fatal("the replacement allocation must retain the timeout safety net")
	}
}

func TestGroupRelayTagLengthRefreshIsRejectedBeforeRosterCommit(t *testing.T) {
	engine := encGroupEngine(t)
	update := encGroupUpdate()
	update.TransactionID = 8
	relay := encGroupRelay()
	relay.TransactionID = u32p(8)
	relay.WarpMITagLen = u32p(6)
	update.Relay = relay
	_, err := engine.ApplyGroupUpdate(2_000, &update)
	requireGroupMediaErr(t, err, ErrGroupMediaPipeline)
	if tx, ok := engine.group.registry.RosterTransaction(); !ok || tx != 7 {
		t.Fatal("an unsupported tag-boundary transition cannot consume the roster transaction")
	}
}

func TestUnchangedRelayAndSubscriptionsKeepTheHealthyAllocation(t *testing.T) {
	engine := encGroupEngine(t)
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	engine.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, engine)})
	drainAll(engine)
	update := encGroupUpdate()
	update.TransactionID = 8
	relay := encGroupRelay()
	relay.TransactionID = u32p(8)
	update.Relay = relay
	if _, err := engine.ApplyGroupUpdate(2_000, &update); err != nil {
		t.Fatal(err)
	}
	if !engine.IsAllocated() || anyOutput(drainAll(engine), isTransmit) {
		t.Fatal("unchanged relay material and PID subscriptions require no replacement allocate")
	}
	engine.HandleInput(2_000+allocateTimeoutMS, TimeoutInput{})
	if hasEvent[RelayAllocateTimedOutEvent](drainAll(engine)) {
		t.Fatal("an idempotent roster refresh cannot arm a fatal allocation timeout")
	}
}

func TestRosterOnlyPIDChangeTracksSubscriptionRefreshAckAndTimeout(t *testing.T) {
	engine := encGroupEngine(t)
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	engine.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, engine)})
	drainAll(engine)
	update := encGroupUpdate()
	update.TransactionID = 8
	update.Participants = append(update.Participants, connectedParticipant(lid("15550003333"), 3))
	relay := encGroupRelay()
	relay.TransactionID = u32p(8)
	update.Relay = relay
	if _, err := engine.ApplyGroupUpdate(2_000, &update); err != nil {
		t.Fatal(err)
	}
	if !engine.IsAllocated() {
		t.Fatal("subscription refreshes must not gate an already healthy media allocation")
	}
	if !anyOutput(drainAll(engine), isTransmit) {
		t.Fatal("new remote PIDs still require an updated group Allocate")
	}
	engine.HandleInput(2_001, RelayPacketInput{Packet: allocationSuccess(t, engine)})
	if hasEvent[RelayAllocatedEvent](drainAll(engine)) {
		t.Fatal("a subscription-only ACK must not re-announce the already active allocation")
	}
	engine.HandleInput(2_000+allocateTimeoutMS, TimeoutInput{})
	if hasEvent[RelayAllocateTimedOutEvent](drainAll(engine)) {
		t.Fatal("the matching subscription refresh ACK clears its deadline")
	}
	unacked := cloneGroupCallUpdate(&update)
	unacked.TransactionID = 9
	unacked.Participants = append(unacked.Participants, connectedParticipant(lid("15550004444"), 4))
	unackedRelay := *update.Relay
	unackedRelay.TransactionID = u32p(9)
	unacked.Relay = &unackedRelay
	if _, err := engine.ApplyGroupUpdate(3_000, &unacked); err != nil {
		t.Fatal(err)
	}
	drainAll(engine)
	engine.HandleInput(3_000+allocateTimeoutMS, TimeoutInput{})
	if !hasEvent[RelayAllocateTimedOutEvent](drainAll(engine)) {
		t.Fatal("a lost subscription refresh must retain the allocation timeout safety net")
	}
}

func TestGroupRelayRefreshIgnoresStaleAllocationResponses(t *testing.T) {
	engine := encGroupEngine(t)
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	staleTransaction := engine.allocateTransactionID
	engine.HandleInput(1, RelayPacketInput{Packet: allocationSuccess(t, engine)})
	drainAll(engine)
	update := rotatedRelayUpdate()
	if _, err := engine.ApplyGroupUpdate(2_000, &update); err != nil {
		t.Fatal(err)
	}
	if staleTransaction == engine.allocateTransactionID {
		t.Fatal("transaction must rotate")
	}
	drainAll(engine)
	engine.HandleInput(2_001, RelayPacketInput{Packet: stun.EncodeRequest(stun.MsgAllocateSuccess, staleTransaction, nil, nil, false)})
	engine.HandleInput(2_002, RelayPacketInput{Packet: allocationError(staleTransaction, 486)})
	if engine.IsAllocated() || engine.IsTerminated() {
		t.Fatal("a previous allocation generation cannot complete or fail the refreshed one")
	}
	outputs := drainAll(engine)
	if hasEvent[RelayAllocatedEvent](outputs) || hasEvent[RelayAllocateFailedEvent](outputs) {
		t.Fatal("stale allocation responses must be silent")
	}
	engine.HandleInput(2_003, RelayPacketInput{Packet: allocationSuccess(t, engine)})
	if !engine.IsAllocated() || !hasEvent[RelayAllocatedEvent](drainAll(engine)) {
		t.Fatal("only the current allocation transaction may complete the refresh")
	}
}

func reactionEvents(outputs []Output) []ReactionEvent {
	var out []ReactionEvent
	for _, ev := range events(outputs) {
		if r, ok := ev.(ReactionEvent); ok {
			out = append(out, r)
		}
	}
	return out
}

func TestGroupReactionUsesPT119RetransmitsAndDeduplicatesPerSender(t *testing.T) {
	epoch := bytesRepeat(0x42, 32)
	update := encGroupUpdate()
	selfJID := update.Participants[0].Devices[0].JID
	peerJID := update.Participants[1].Devices[0].JID
	engine, err := NewCallEngine(encodedConfig(), seqTx())
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.ConfigureGroup(GroupEngineConfig{CallCreator: update.CallCreator, SelfJID: selfJID, InitialUpdate: update}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ApplyGroupRawEpoch(7, epoch); err != nil {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	if err := engine.SendGroupReaction(10, "👍"); err != nil {
		t.Fatal(err)
	}
	packets := transmits(drainAll(engine))
	if len(packets) == 0 {
		t.Fatal("initial reaction packet")
	}
	receiver := mustPipeline(t, MediaPipelineParams{CallKey: epoch, SelfLID: peerJID.String(), PeerLID: selfJID.String(), SSRC: 1, SamplesPerPacket: 50, WarpMITagLen: 4})
	header, payload, ok := receiver.UnprotectAudio(packets[0])
	if !ok || header.PayloadType != media.RTPPayloadTypeAppData {
		t.Fatal("app data")
	}
	reactions, err := appdata.DecodeReactions(payload)
	if err != nil || reactions[0].Emoji != "👍" {
		t.Fatal("reaction payload")
	}
	for retransmit := uint8(1); retransmit < appDataRetransmitCount; retransmit++ {
		engine.HandleInput(10+stats.Millis(retransmit)*appDataRetransmitMS, TimeoutInput{})
		if n := len(transmits(drainAll(engine))); n != 1 {
			t.Fatalf("retransmit %d: %d", retransmit, n)
		}
	}
	peerID := stun.FormatE2ESRTPParticipantID(peerJID.String())
	sender := mustPipeline(t, MediaPipelineParams{
		CallKey: epoch, SelfLID: peerJID.String(), PeerLID: selfJID.String(),
		SSRC:             stun.DeriveWasmParticipantSSRC("ENCODED-AUDIO-TEST", peerID, stun.AppDataSSRCSlotWord),
		SamplesPerPacket: 50, WarpMITagLen: 4,
	})
	if !sender.SetAudioPayloadType(media.RTPPayloadTypeAppData) {
		t.Fatal("pt")
	}
	sender.SetAudioMLOWProfile(false)
	encode := func(tx uint64, emoji string) []byte {
		p, err := appdata.EncodeReaction(tx, emoji)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	inbound := sender.ProtectAudio(encode(9, "👏"))
	engine.HandleInput(500, RelayPacketInput{Packet: inbound})
	found := false
	for _, r := range reactionEvents(drainAll(engine)) {
		if r.Participant == peerJID.ToNonAD() && r.Emoji != nil && *r.Emoji == "👏" && !r.Removed {
			found = true
		}
	}
	if !found {
		t.Fatal("reaction delivered")
	}
	engine.HandleInput(501, RelayPacketInput{Packet: inbound})
	if len(reactionEvents(drainAll(engine))) != 0 {
		t.Fatal("duplicate suppressed")
	}
	engine.HandleInput(502, RelayPacketInput{Packet: sender.ProtectAudio(encode(10, ""))})
	found = false
	for _, r := range reactionEvents(drainAll(engine)) {
		if r.Participant == peerJID.ToNonAD() && r.Emoji == nil && r.Removed {
			found = true
		}
	}
	if !found {
		t.Fatal("removal delivered")
	}
	migrated := encGroupUpdate()
	migrated.TransactionID = 8
	migrated.Participants[1].Devices[0].PID = u32p(9)
	if _, err := engine.ApplyGroupUpdate(1, &migrated); err != nil {
		t.Fatal(err)
	}
	engine.HandleInput(503, RelayPacketInput{Packet: sender.ProtectAudio(encode(1, "🔄"))})
	found = false
	for _, r := range reactionEvents(drainAll(engine)) {
		if r.Participant == peerJID.ToNonAD() && r.PID != nil && *r.PID == 9 && r.Emoji != nil && *r.Emoji == "🔄" && !r.Removed {
			found = true
		}
	}
	if !found {
		t.Fatal("restarted session reaction")
	}
	departed := encGroupUpdate()
	departed.TransactionID = 9
	departed.Participants = departed.Participants[:1]
	if _, err := engine.ApplyGroupUpdate(2, &departed); err != nil {
		t.Fatal(err)
	}
	rejoined := encGroupUpdate()
	rejoined.TransactionID = 10
	if _, err := engine.ApplyGroupUpdate(3, &rejoined); err != nil {
		t.Fatal(err)
	}
	engine.HandleInput(504, RelayPacketInput{Packet: sender.ProtectAudio(encode(1, "✅"))})
	found = false
	for _, r := range reactionEvents(drainAll(engine)) {
		if r.Participant == peerJID.ToNonAD() && r.Emoji != nil && *r.Emoji == "✅" && !r.Removed {
			found = true
		}
	}
	if !found {
		t.Fatal("rejoined reaction")
	}
}

func reactionEngine(t *testing.T) *CallEngine {
	t.Helper()
	update := encGroupUpdate()
	selfJID := update.Participants[0].Devices[0].JID
	engine, err := NewCallEngine(encodedConfig(), seqTx())
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.ConfigureGroup(GroupEngineConfig{CallCreator: update.CallCreator, SelfJID: selfJID, InitialUpdate: update}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ApplyGroupRawEpoch(7, bytesRepeat(0x42, 32)); err != nil {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	return engine
}

func TestPendingGroupReactionRetransmissionsAreBounded(t *testing.T) {
	engine := reactionEngine(t)
	for index := 0; index <= maxPendingReactions; index++ {
		if err := engine.SendGroupReaction(10, fmt.Sprintf("reaction-%d", index)); err != nil {
			t.Fatal(err)
		}
		drainAll(engine)
	}
	pending := engine.group.pendingReactions
	if len(pending) != maxPendingReactions {
		t.Fatal(len(pending))
	}
	reactions, err := appdata.DecodeReactions(pending[0].payload)
	if err != nil || reactions[0].TransactionID != 2 {
		t.Fatal("the newest bounded retry window must supersede the oldest pending reaction")
	}
}

func TestGroupRekeyDiscardsReactionRetriesProtectedWithTheOldEpoch(t *testing.T) {
	engine := reactionEngine(t)
	if err := engine.SendGroupReaction(10, "👍"); err != nil {
		t.Fatal(err)
	}
	drainAll(engine)
	rekey := encGroupUpdate()
	rekey.TransactionID = 8
	rekey.RekeyRequested = true
	if r, err := engine.ApplyGroupUpdate(20, &rekey); err != nil || r != GroupRosterApplied {
		t.Fatal(err)
	}
	if len(engine.group.pendingReactions) != 0 {
		t.Fatal("retries protected with the old app-data key must not cross the epoch boundary")
	}
	drainAll(engine)
	engine.HandleInput(10+appDataRetransmitMS, TimeoutInput{})
	if anyOutput(drainAll(engine), isTransmit) {
		t.Fatal("the due old-epoch retry must not be transmitted while rekey is pending")
	}
}

func encodedPeer(t *testing.T, cfg CallConfig, format media.AudioFormat) *MediaPipeline {
	t.Helper()
	peer := mustPipeline(t, MediaPipelineParams{
		CallKey:          cfg.CallKey,
		SelfLID:          encPeerLID,
		PeerLID:          encSelfLID,
		SSRC:             cfg.SSRC,
		SamplesPerPacket: format.RTPTimestampStep,
		WarpMITagLen:     cfg.WarpMITagLen,
	})
	if !peer.SetAudioPayloadType(format.RTPPayloadType) {
		t.Fatal("pt")
	}
	return peer
}

func encodedFrames(outputs []Output) []EncodedAudioFrame {
	var out []EncodedAudioFrame
	for _, o := range outputs {
		if f, ok := o.(EncodedAudioOutput); ok {
			out = append(out, f.Frame)
		}
	}
	return out
}

func TestEncodedOpusRoundTripsWithoutACoreCodec(t *testing.T) {
	cfg := encodedConfig()
	engine, err := NewCallEngine(cfg, seqTx())
	if err != nil {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	peer := encodedPeer(t, cfg, media.AudioFormatOpus16kHz60ms)
	outbound := []byte{0x08, 0x11, 0x22, 0x33}
	engine.HandleInput(1, EncodedAudioInput{Payload: outbound})
	packets := transmits(drainAll(engine))
	if len(packets) == 0 {
		t.Fatal("protected audio")
	}
	header, recovered, ok := peer.UnprotectAudio(packets[0])
	if !ok || header.PayloadType != 120 || header.Marker || !bytes.Equal(recovered, outbound) {
		t.Fatal("peer decrypts outbound audio")
	}
	inbound := []byte{0x08, 0x44, 0x55, 0x66}
	engine.HandleInput(2, RelayPacketInput{Packet: peer.ProtectAudio(inbound)})
	frames := encodedFrames(drainAll(engine))
	if len(frames) == 0 {
		t.Fatal("encoded output")
	}
	frame := frames[0]
	if !bytes.Equal(frame.Data, inbound) || frame.PayloadType != 120 || frame.Codec != media.AudioCodecOpus || frame.Format != media.AudioFormatOpus16kHz60ms {
		t.Fatalf("%+v", frame)
	}
}

func TestAnEncodedEscapeSourceIsTranslatedAfterADowngradeToNativeOpus(t *testing.T) {
	cfg := encodedConfig()
	cfg.Audio = EncodedAudioConfig(media.AudioFormatOpusMLOW16kHz60ms)
	engine, err := NewCallEngine(cfg, seqTx())
	if err != nil {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	peer := encodedPeer(t, cfg, media.AudioFormatOpus16kHz60ms)
	escaped := []byte{0xDD, 0x03, 0x11, 0x22, 0x33}
	rfc := append([]byte(nil), escaped...)
	if err := DepacketizeOpusFromMLOW(rfc); err != nil {
		t.Fatal("the escape is translatable")
	}
	if rfc[0] == escaped[0] {
		t.Fatal("toc differs")
	}
	if err := engine.SwitchAudioCodec(media.AudioCodecOpus, MediaCodecDecisionNegotiated); err != nil {
		t.Fatal(err)
	}
	if c, ok := engine.ActiveAudioCodec(); !ok || c != media.AudioCodecOpus {
		t.Fatal("active codec")
	}
	engine.HandleInput(2, EncodedAudioInput{Payload: escaped})
	packets := transmits(drainAll(engine))
	if len(packets) != 1 {
		t.Fatal("the frame still goes out")
	}
	_, payload, ok := peer.UnprotectAudio(packets[0])
	if !ok || !bytes.Equal(payload, rfc) {
		t.Fatal("and carries the RFC TOC the peer's decoder expects")
	}
	if engine.MediaStats().OutboundFramesWithoutEncoder != 0 {
		t.Fatal("no drop")
	}
	engine.HandleInput(3, EncodedAudioInput{Payload: []byte{0x90}})
	if anyOutput(drainAll(engine), isTransmit) {
		t.Fatal("SID dropped")
	}
	if engine.MediaStats().OutboundFramesWithoutEncoder != 1 {
		t.Fatal("counted")
	}
}

func TestOpusMLOWEscapeUsesPT120AndRejectsAmbiguousTOC(t *testing.T) {
	cfg := encodedConfig()
	cfg.Audio = EncodedAudioConfig(media.AudioFormatOpusMLOW16kHz60ms)
	engine, err := NewCallEngine(cfg, seqTx())
	if err != nil {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	engine.HandleInput(1, EncodedAudioInput{Payload: []byte{0x08, 1, 2}})
	if anyOutput(drainAll(engine), isTransmit) {
		t.Fatal("ambiguous toc dropped")
	}
	peer := encodedPeer(t, cfg, media.AudioFormatOpusMLOW16kHz60ms)
	outbound := []byte{0xDD, 0x03, 0x11, 0x22, 0x33}
	engine.HandleInput(2, EncodedAudioInput{Payload: outbound})
	packets := transmits(drainAll(engine))
	if len(packets) != 1 {
		t.Fatal(len(packets))
	}
	header, payload, ok := peer.UnprotectAudio(packets[0])
	if !ok || header.PayloadType != media.AudioFormatOpusMLOW16kHz60ms.RTPPayloadType || !bytes.Equal(payload, outbound) {
		t.Fatal("peer decrypts initial outbound audio")
	}
	if header.SequenceNumber != 1 || header.Timestamp != 0 || !header.Marker {
		t.Fatalf("%+v", header)
	}
	inboundMLOW := []byte{0x50, 0x44, 0x55, 0x66}
	engine.HandleInput(3, RelayPacketInput{Packet: peer.ProtectAudio(inboundMLOW)})
	frames := encodedFrames(drainAll(engine))
	if len(frames) == 0 || frames[0].Codec != media.AudioCodecMLOW || !bytes.Equal(frames[0].Data, inboundMLOW) {
		t.Fatal("encoded output")
	}
}
