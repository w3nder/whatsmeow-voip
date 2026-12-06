package engine

import (
	"bytes"
	"testing"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stun"
)

func TestGroupAllocationNeverEmitsDirectMediaConnected(t *testing.T) {
	eng := encGroupEngine(t)
	eng.Start(0, 0)
	drainAll(eng)
	success := allocationSuccess(t, eng)
	eng.HandleInput(1, RelayPacketInput{Packet: success})
	eng.PeerAnswered(2)
	if anyOutput(drainAll(eng), isMediaConnected) {
		t.Fatal("group allocation must not emit MediaConnected")
	}
	if !eng.IsAllocated() {
		t.Fatal("allocated")
	}
}

func TestInitialGroupRosterRequiresTheLocalDevice(t *testing.T) {
	engine, err := NewCallEngine(encodedConfig(), seqTx())
	if err != nil {
		t.Fatal(err)
	}
	update := encGroupUpdate()
	update.Participants = update.Participants[1:]
	err = engine.ConfigureGroup(GroupEngineConfig{CallCreator: update.CallCreator, SelfJID: lid("15550001111"), InitialUpdate: update})
	requireGroupMediaErr(t, err, ErrGroupMediaLocalParticipantRemoved)
	if engine.IsGroup() {
		t.Fatal("a roster that never admitted this device cannot publish group media")
	}
}

func TestInitialGroupRosterAcceptsTheLocalDeviceThroughItsPNAlias(t *testing.T) {
	relay := encGroupRelay()
	update := encGroupUpdate()
	localPN := pnJID("12025550111")
	update.Participants[0].PN = &localPN
	update.Participants[0].Devices[0].JID = localPN
	update.Relay = relay
	config, err := CallConfigForGroup(signaling.CallDirectionOutgoing, update.CallID, encSelfLID, encSelfLID, relay)
	if err != nil {
		t.Fatal(err)
	}
	config.Audio = EncodedAudioConfig(media.AudioFormatOpus16kHz60ms)
	engine, err := NewCallEngine(config, seqTx())
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.ConfigureGroup(GroupEngineConfig{CallCreator: update.CallCreator, SelfJID: lid("15550001111"), InitialUpdate: cloneGroupCallUpdate(&update)}); err != nil {
		t.Fatalf("the local PN device belongs to the local LID participant: %v", err)
	}
	if got := engine.group.registry.activePIDs(); !equalUint32s(got, []uint32{2}) {
		t.Fatalf("the local PN device must not create a media receiver: %v", got)
	}
	if got := remoteGroupPIDs(&update, lid("15550001111")); !equalUint32s(got, []uint32{2}) {
		t.Fatalf("the local PN device must not be subscribed through the relay: %v", got)
	}
	localParticipantID := stun.FormatE2ESRTPParticipantID(localPN.String())
	if engine.selfParticipantID != localParticipantID {
		t.Fatalf("participant id %q", engine.selfParticipantID)
	}
	localSSRC := stun.DeriveWasmParticipantSSRC(update.CallID, localParticipantID, 0)
	if engine.group.streamSSRCs[3] != stun.DeriveVideoParticipantSSRC(update.CallID, localParticipantID) {
		t.Fatal("video stream ssrc")
	}
	if engine.group.appDataSSRC != stun.DeriveWasmParticipantSSRC(update.CallID, localParticipantID, stun.AppDataSSRCSlotWord) {
		t.Fatal("app data ssrc")
	}
	if engine.media.selfLID != localPN.String() {
		t.Fatal("self lid")
	}
	if engine.media.pipe.SendSSRC() != localSSRC {
		t.Fatal("outbound media must use the admitted roster device identity")
	}
	epoch := bytesRepeat(0x42, 32)
	result, err := engine.ApplyGroupRawEpoch(update.TransactionID, epoch)
	if err != nil || result != GroupEpochInstalled {
		t.Fatalf("install group epoch: %v %v", result, err)
	}
	engine.HandleInput(1, EncodedAudioInput{Payload: []byte{0x08, 1, 2}})
	packets := transmits(drainAll(engine))
	if len(packets) == 0 {
		t.Fatal("authenticated outbound audio")
	}
	peer := update.Participants[1].Devices[0].JID
	receiver := mustPipeline(t, MediaPipelineParams{
		CallKey:          epoch,
		SelfLID:          peer.String(),
		PeerLID:          localPN.String(),
		SSRC:             1,
		SamplesPerPacket: media.AudioFormatOpus16kHz60ms.RTPTimestampStep,
		WarpMITagLen:     4,
	})
	header, payload, ok := receiver.UnprotectAudio(packets[0])
	if !ok {
		t.Fatal("the peer derives the local PN sender key")
	}
	if header.SSRC != localSSRC || !bytes.Equal(payload, []byte{0x08, 1, 2}) {
		t.Fatalf("header %v payload %v", header, payload)
	}
}

func TestConfigureGroupRejectsAStartedEngine(t *testing.T) {
	engine, err := NewCallEngine(encodedConfig(), seqTx())
	if err != nil {
		t.Fatal(err)
	}
	engine.Start(1, 1_700_000_000_000)
	update := encGroupUpdate()
	update.Relay = encGroupRelay()
	err = engine.ConfigureGroup(GroupEngineConfig{CallCreator: update.CallCreator, SelfJID: lid("15550001111"), InitialUpdate: update})
	requireGroupMediaErr(t, err, ErrGroupMediaPipeline)
}

func TestARotationInstalledBeforeItsRosterSurvivesThePrune(t *testing.T) {
	engine := encGroupEngine(t)
	peer := encGroupUpdate().Participants[1].JID
	departed := lid("15550003333")
	engine.SetParticipantVideoOrientation(peer, 3)
	engine.SetParticipantVideoOrientation(departed, 2)
	update := encGroupUpdate()
	update.Media = "video"
	update.Relay = encGroupRelay()
	update.TransactionID = 8
	if result, err := engine.ApplyGroupUpdate(1, &update); err != nil || result != GroupRosterApplied {
		t.Fatalf("%v %v", result, err)
	}
	orientations := engine.group.videoOrientations
	if v, ok := orientations[peer]; !ok || v != 3 {
		t.Fatal("a rotation keyed by the roster survives the roster landing after it")
	}
	if _, ok := orientations[departed]; ok {
		t.Fatal("a rotation the snapshot cannot name is still retired")
	}
}

func TestParticipantPIDChangeDiscardsQueuedAudioFromTheOldSession(t *testing.T) {
	engine := encGroupEngine(t)
	update := encGroupUpdate()
	if _, err := engine.ApplyGroupRawEpoch(7, bytesRepeat(0x42, 32)); err != nil {
		t.Fatal(err)
	}
	participantID := stun.FormatE2ESRTPParticipantID(update.Participants[1].Devices[0].JID.String())
	if !engine.group.mixer.Push(participantID, make([]int16, GroupMixPrefillSamples)) {
		t.Fatal("push")
	}
	update.TransactionID = 8
	update.Participants[1].Devices[0].PID = u32p(9)
	if result, err := engine.ApplyGroupUpdate(1, &update); err != nil || result != GroupRosterApplied {
		t.Fatalf("%v %v", result, err)
	}
	if _, ok := engine.group.mixer.MixChunk(); ok {
		t.Fatal("queued PCM from the retired PID must not play in the replacement session")
	}
}

func TestGroupMediaPrefersTheWebRelayPort(t *testing.T) {
	endpoint := func(relayID, tokenID uint32, port uint16) signaling.GroupCallRelayEndpoint {
		return signaling.GroupCallRelayEndpoint{
			RelayID:     relayID,
			TokenID:     tokenID,
			AuthTokenID: tokenID,
			RelayName:   "relay",
			IPv4:        strp("203.0.113.7"),
			Port:        u16p(port),
		}
	}
	relay := &signaling.GroupCallRelay{
		TransactionID:   u32p(1),
		SelfPID:         u32p(1),
		UUID:            "relay",
		ParticipantUUID: "participant",
		WarpMITagLen:    u32p(4),
		Key:             []byte("relay-key"),
		Tokens:          [][]byte{{0x47}, {0x48}},
		AuthTokens:      [][]byte{{0x57}, {0x58}},
		Endpoints:       []signaling.GroupCallRelayEndpoint{endpoint(1, 0, 3478), endpoint(2, 1, 3480)},
	}
	selected := groupMediaRelayEndpoint(relay)
	if selected == nil || *selected.Port != 3480 {
		t.Fatal("usable relay")
	}
	config, err := CallConfigForGroup(signaling.CallDirectionOutgoing, "GROUP-CALL", encSelfLID, encSelfLID, relay)
	if err != nil {
		t.Fatal(err)
	}
	if config.RelayPort != 3480 || !bytes.Equal(config.RelayToken, []byte{0x48}) {
		t.Fatalf("%d %v", config.RelayPort, config.RelayToken)
	}
	token, _, _, err := groupRelayAllocateMaterial(relay)
	if err != nil || !bytes.Equal(token, []byte{0x48}) {
		t.Fatal("allocate material")
	}
}

func TestGroupMediaDoesNotRequireLatencyProbeAuthTokens(t *testing.T) {
	relay := encGroupRelay()
	relay.AuthTokens = nil
	relay.Endpoints[0].AuthTokenID = 0
	if ep := groupMediaRelayEndpoint(relay); ep == nil || *ep.Port != 3480 {
		t.Fatal("endpoint")
	}
	if _, err := CallConfigForGroup(signaling.CallDirectionOutgoing, "GROUP-CALL", encSelfLID, encSelfLID, relay); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := groupRelayAllocateMaterial(relay); err != nil {
		t.Fatal(err)
	}
}

func TestDirectEnginePromotesWhenGroupRosterArrives(t *testing.T) {
	engine, err := NewCallEngine(encodedConfig(), seqTx())
	if err != nil {
		t.Fatal(err)
	}
	if engine.IsGroup() {
		t.Fatal("not group")
	}
	update := encGroupUpdate()
	if result, err := engine.ApplyGroupUpdate(0, &update); err != nil || result != GroupRosterApplied {
		t.Fatalf("promote to group: %v %v", result, err)
	}
	if !engine.IsGroup() {
		t.Fatal("group")
	}
	if result, err := engine.ApplyGroupRawEpoch(7, bytesRepeat(0x42, 32)); err != nil || result != GroupEpochInstalled {
		t.Fatalf("install group epoch: %v %v", result, err)
	}
}

func TestLiveDirectEngineRejectsGroupPromotionThatChangesSenderSSRC(t *testing.T) {
	engine, err := NewCallEngine(encodedConfig(), seqTx())
	if err != nil {
		t.Fatal(err)
	}
	originalID := engine.selfParticipantID
	originalSSRC := engine.media.pipe.SendSSRC()
	engine.Start(1, 1_700_000_000_000)
	drainAll(engine)
	update := encGroupUpdate()
	_, err = engine.ApplyGroupUpdate(2, &update)
	requireGroupMediaErr(t, err, ErrGroupMediaPipeline)
	if engine.IsGroup() || engine.selfParticipantID != originalID || engine.media.pipe.SendSSRC() != originalSSRC {
		t.Fatal("a rejected promotion must not change the sender")
	}
}

func TestLiveDirectEnginePromotesWhenSenderIdentityAndSSRCAreUnchanged(t *testing.T) {
	config := encodedConfig()
	participantID := stun.FormatE2ESRTPParticipantID(config.SelfLID)
	config.SSRC = stun.DeriveWasmParticipantSSRC(config.CallID, participantID, 0)
	originalSSRC := config.SSRC
	engine, err := NewCallEngine(config, seqTx())
	if err != nil {
		t.Fatal(err)
	}
	engine.Start(1, 1_700_000_000_000)
	drainAll(engine)
	update := encGroupUpdate()
	localPN := pnJID("12025550111")
	update.Participants[0].PN = &localPN
	update.Participants[0].Devices[0].JID = localPN
	if result, err := engine.ApplyGroupUpdate(2, &update); err != nil || result != GroupRosterApplied {
		t.Fatalf("PN-alias roster promotion preserving the live sender: %v %v", result, err)
	}
	if !engine.IsGroup() || engine.selfParticipantID != participantID || engine.media.pipe.SendSSRC() != originalSSRC {
		t.Fatal("sender identity must be preserved")
	}
}

func TestMatchingRosterInstallsABufferedEpochIntoTheSendPipeline(t *testing.T) {
	engine := encGroupEngine(t)
	if _, ok := engine.GroupEpochTransaction(); ok {
		t.Fatal("no epoch yet")
	}
	if result, err := engine.ApplyGroupRawEpoch(8, bytesRepeat(0x48, 32)); err != nil || result != GroupEpochBuffered {
		t.Fatalf("buffer future epoch: %v %v", result, err)
	}
	update := encGroupUpdate()
	update.TransactionID = 8
	update.Media = "video"
	if result, err := engine.ApplyGroupUpdate(1, &update); err != nil || result != GroupRosterApplied {
		t.Fatalf("%v %v", result, err)
	}
	if tx, ok := engine.GroupEpochTransaction(); !ok || tx != 8 {
		t.Fatal("the driver must be able to observe and purge on the send-key transition")
	}
}

func idrAU(extra ...byte) []byte {
	return append([]byte{0, 0, 0, 1, 0x65}, extra...)
}

func deltaAU(extra ...byte) []byte {
	return append([]byte{0, 0, 0, 1, 0x41}, extra...)
}

func TestAGroupCallSendsNoVideoFEC(t *testing.T) {
	engine := encGroupEngine(t)
	if result, err := engine.ApplyGroupRawEpoch(7, bytesRepeat(0x42, 32)); err != nil || result != GroupEpochInstalled {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	engine.HandleInput(1, VideoFrameInput{AccessUnit: idrAU(bytesRepeat(0x55, 20_000)...)})
	var payloadTypes []uint8
	for _, packet := range transmits(drainAll(engine)) {
		if header, ok := media.ParseRTPHeader(packet); ok {
			payloadTypes = append(payloadTypes, header.PayloadType)
		}
	}
	if !containsU8(payloadTypes, media.RTPPayloadTypeH264) || containsU8(payloadTypes, media.RTPPayloadTypeVideoFEC) {
		t.Fatalf("payload types %v", payloadTypes)
	}
	if _, ok := engine.VideoFECGroupSize(); ok {
		t.Fatal("no fec group")
	}
	if engine.MediaStats().VideoFECSent != 0 {
		t.Fatal("fec sent")
	}
}

func containsU8(values []uint8, v uint8) bool {
	for _, x := range values {
		if x == v {
			return true
		}
	}
	return false
}

func expandedGroupUpdate(rekey bool) signaling.GroupCallUpdate {
	expanded := encGroupUpdate()
	expanded.TransactionID = 8
	expanded.Media = "video"
	expanded.Relay = encGroupRelay()
	expanded.RekeyRequested = rekey
	expanded.Participants = append(expanded.Participants, connectedParticipant(lid("15550003333"), 3))
	return expanded
}

func TestGroupRosterAdditionsAndEpochChangesRequireAnIDR(t *testing.T) {
	engine := encGroupEngine(t)
	if _, err := engine.ApplyGroupRawEpoch(7, bytesRepeat(0x42, 32)); err != nil {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	idr := idrAU(1, 2, 3)
	delta := deltaAU(4, 5, 6)
	engine.HandleInput(1, VideoFrameInput{AccessUnit: idr})
	if !anyOutput(drainAll(engine), isH264Transmit) {
		t.Fatal("idr sent")
	}
	engine.HandleInput(2, VideoFrameInput{AccessUnit: delta})
	drainAll(engine)
	expanded := expandedGroupUpdate(false)
	if result, err := engine.ApplyGroupUpdate(3, &expanded); err != nil || result != GroupRosterApplied {
		t.Fatal(err)
	}
	drainAll(engine)
	engine.HandleInput(4, VideoFrameInput{AccessUnit: delta})
	if anyOutput(drainAll(engine), isH264Transmit) {
		t.Fatal("a newly admitted participant must not receive a dependent frame first")
	}
	engine.HandleInput(5, VideoFrameInput{AccessUnit: idr})
	drainAll(engine)
	if result, err := engine.ApplyGroupRawEpoch(8, bytesRepeat(0x48, 32)); err != nil || result != GroupEpochInstalled {
		t.Fatal(err)
	}
	engine.HandleInput(6, VideoFrameInput{AccessUnit: delta})
	if anyOutput(drainAll(engine), isH264Transmit) {
		t.Fatal("the first video frame under a new group epoch must be an IDR")
	}
}

func TestAGatedDeltaDoesNotReAskForAKeyframeAlreadyRequested(t *testing.T) {
	engine := encGroupEngine(t)
	if _, err := engine.ApplyGroupRawEpoch(7, bytesRepeat(0x42, 32)); err != nil {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	idr := idrAU(1, 2, 3)
	delta := deltaAU(4, 5, 6)
	engine.HandleInput(1, VideoFrameInput{AccessUnit: idr})
	drainAll(engine)
	expanded := expandedGroupUpdate(true)
	if result, err := engine.ApplyGroupUpdate(3, &expanded); err != nil || result != GroupRosterApplied {
		t.Fatal(err)
	}
	if n := keyframeRequestCount(drainAll(engine)); n != 1 {
		t.Fatalf("the rekey asks once for the IDR it needs: %d", n)
	}
	engine.HandleInput(4, VideoFrameInput{AccessUnit: delta})
	if n := keyframeRequestCount(drainAll(engine)); n != 0 {
		t.Fatal(n)
	}
	if result, err := engine.ApplyGroupRawEpoch(8, bytesRepeat(0x48, 32)); err != nil || result != GroupEpochInstalled {
		t.Fatal(err)
	}
	if n := keyframeRequestCount(drainAll(engine)); n != 0 {
		t.Fatal("the request already standing is not made a second time")
	}
	engine.HandleInput(5, VideoFrameInput{AccessUnit: delta})
	if anyOutput(drainAll(engine), isH264Transmit) {
		t.Fatal("still owed")
	}
	engine.HandleInput(6, VideoFrameInput{AccessUnit: idr})
	if !anyOutput(drainAll(engine), isH264Transmit) {
		t.Fatal("idr resumes")
	}
}

func TestInstallingAGatedEpochAsksAgainForTheKeyframeItSwallowed(t *testing.T) {
	engine := encGroupEngine(t)
	if _, err := engine.ApplyGroupRawEpoch(7, bytesRepeat(0x42, 32)); err != nil {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	idr := idrAU(1, 2, 3)
	engine.HandleInput(1, VideoFrameInput{AccessUnit: idr})
	drainAll(engine)
	expanded := expandedGroupUpdate(true)
	if result, err := engine.ApplyGroupUpdate(3, &expanded); err != nil || result != GroupRosterApplied {
		t.Fatal(err)
	}
	drainAll(engine)
	engine.HandleInput(4, VideoFrameInput{AccessUnit: idr})
	if anyOutput(drainAll(engine), isH264Transmit) {
		t.Fatal("media under a requested-but-uninstalled epoch stays off the wire")
	}
	if result, err := engine.ApplyGroupRawEpoch(8, bytesRepeat(0x48, 32)); err != nil || result != GroupEpochInstalled {
		t.Fatal(err)
	}
	if !anyOutput(drainAll(engine), isKeyframeNeeded) {
		t.Fatal("the request the gate swallowed has to be raised again on install")
	}
	engine.HandleInput(5, VideoFrameInput{AccessUnit: idr})
	if !anyOutput(drainAll(engine), isH264Transmit) {
		t.Fatal("and the IDR that answers it resumes video")
	}
}

func TestGroupDeviceReplacementReusesPIDButStillRequiresAnIDR(t *testing.T) {
	engine := encGroupEngine(t)
	if _, err := engine.ApplyGroupRawEpoch(7, bytesRepeat(0x42, 32)); err != nil {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	engine.HandleInput(1, VideoFrameInput{AccessUnit: idrAU(1, 2, 3)})
	drainAll(engine)
	replaced := encGroupUpdate()
	replaced.TransactionID = 8
	replaced.Media = "video"
	replaced.Relay = encGroupRelay()
	replacement := lid("15550004444")
	replaced.Participants[1].JID = replacement
	replaced.Participants[1].Devices[0].JID = replacement
	if result, err := engine.ApplyGroupUpdate(2, &replaced); err != nil || result != GroupRosterApplied {
		t.Fatal(err)
	}
	drainAll(engine)
	engine.HandleInput(3, VideoFrameInput{AccessUnit: deltaAU(4, 5, 6)})
	if anyOutput(drainAll(engine), isH264Transmit) {
		t.Fatal("a different device on the same relay PID must receive an IDR first")
	}
}

func TestAuthoritativeRosterRemovalTerminatesLocalGroupMedia(t *testing.T) {
	engine := encGroupEngine(t)
	if _, err := engine.ApplyGroupRawEpoch(7, bytesRepeat(0x42, 32)); err != nil {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	removed := encGroupUpdate()
	removed.TransactionID = 8
	removed.Participants = removed.Participants[1:]
	_, err := engine.ApplyGroupUpdate(1, &removed)
	requireGroupMediaErr(t, err, ErrGroupMediaLocalParticipantRemoved)
	if !engine.IsTerminated() {
		t.Fatal("an authoritative roster removal must make the local media engine inert")
	}
	engine.HandleInput(2, EncodedAudioInput{Payload: []byte{1, 2, 3}})
	if anyOutput(drainAll(engine), isTransmit) {
		t.Fatal("a removed participant must not emit any later media")
	}
}

func TestInvalidRelayUpdateDoesNotAdvanceTheRosterTransaction(t *testing.T) {
	engine := encGroupEngine(t)
	invalid := encGroupUpdate()
	invalid.TransactionID = 8
	invalid.Media = "video"
	relay := encGroupRelay()
	relay.Tokens = nil
	invalid.Relay = relay
	_, err := engine.ApplyGroupUpdate(1, &invalid)
	requireGroupMediaErr(t, err, ErrGroupMediaInvalidSnapshot)
	if tx, ok := engine.group.registry.RosterTransaction(); !ok || tx != 7 {
		t.Fatal("a rejected relay must leave the committed roster untouched")
	}
	invalid.Relay = encGroupRelay()
	if result, err := engine.ApplyGroupUpdate(2, &invalid); err != nil || result != GroupRosterApplied {
		t.Fatal("a corrected resend with the same transaction must still apply")
	}
	if tx, ok := engine.group.registry.RosterTransaction(); !ok || tx != 8 {
		t.Fatal(tx)
	}
}

func TestInvalidInitialRelayDoesNotCommitDirectPromotion(t *testing.T) {
	engine, err := NewCallEngine(encodedConfig(), seqTx())
	if err != nil {
		t.Fatal(err)
	}
	update := encGroupUpdate()
	relay := encGroupRelay()
	relay.Tokens = nil
	update.Relay = relay
	_, err = engine.ApplyGroupUpdate(1, &update)
	requireGroupMediaErr(t, err, ErrGroupMediaInvalidSnapshot)
	if engine.IsGroup() {
		t.Fatal("a rejected initial relay must not partially promote the direct call")
	}
	update.Relay = encGroupRelay()
	if result, err := engine.ApplyGroupUpdate(2, &update); err != nil || result != GroupRosterApplied {
		t.Fatal("a corrected resend with the same transaction must still promote")
	}
	if !engine.IsGroup() {
		t.Fatal("group")
	}
}

func TestAudioOnlyGroupUpdateDisablesAndPurgesOutboundVideo(t *testing.T) {
	engine := encGroupEngine(t)
	if _, err := engine.ApplyGroupRawEpoch(7, bytesRepeat(0x42, 32)); err != nil {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	engine.HandleInput(1, VideoFrameInput{AccessUnit: idrAU(1, 2, 3)})
	if !anyOutput(engine.outbox, isH264Transmit) {
		t.Fatal("the active video plane must have queued an encrypted packet")
	}
	audioOnly := encGroupUpdate()
	audioOnly.TransactionID = 8
	if result, err := engine.ApplyGroupUpdate(2, &audioOnly); err != nil || result != GroupRosterApplied {
		t.Fatal(err)
	}
	if engine.IsVideoEnabled() {
		t.Fatal("video disabled")
	}
	if anyOutput(drainAll(engine), isH264Transmit) {
		t.Fatal("video protected under the old roster mode must be purged")
	}
	engine.HandleInput(3, VideoFrameInput{AccessUnit: idrAU(4, 5, 6)})
	if anyOutput(drainAll(engine), isH264Transmit) {
		t.Fatal("future video must stay gated after the authoritative audio downgrade")
	}
}

func TestGroupMediaIsGatedUntilAnAuthenticatedEpochInstalls(t *testing.T) {
	engine := encGroupEngine(t)
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	engine.HandleInput(1, EncodedAudioInput{Payload: bytesRepeat(0x11, 20)})
	engine.HandleInput(2, VideoFrameInput{AccessUnit: idrAU(1, 2, 3)})
	if anyOutput(drainAll(engine), isTransmit) {
		t.Fatal("the zero bootstrap key must never reach the relay")
	}
	if result, err := engine.ApplyGroupRawEpoch(7, bytesRepeat(0x42, 32)); err != nil || result != GroupEpochInstalled {
		t.Fatal(err)
	}
	engine.HandleInput(3, VideoFrameInput{AccessUnit: idrAU(4, 5, 6)})
	if !anyOutput(drainAll(engine), isTransmit) {
		t.Fatal("media should resume once an authenticated epoch is installed")
	}
}

func TestRequestedGroupRekeyGatesMediaUntilTheMatchingEpochInstalls(t *testing.T) {
	engine := encGroupEngine(t)
	if _, err := engine.ApplyGroupRawEpoch(7, bytesRepeat(0x42, 32)); err != nil {
		t.Fatal(err)
	}
	engine.Start(0, 1_700_000_000_000)
	drainAll(engine)
	engine.HandleInput(1, EncodedAudioInput{Payload: bytesRepeat(0x11, 20)})
	if !anyOutput(drainAll(engine), isTransmit) {
		t.Fatal("the installed epoch must initially admit media")
	}
	rekey := encGroupUpdate()
	rekey.TransactionID = 8
	rekey.RekeyRequested = true
	if result, err := engine.ApplyGroupUpdate(2, &rekey); err != nil || result != GroupRosterApplied {
		t.Fatal(err)
	}
	drainAll(engine)
	engine.HandleInput(3, EncodedAudioInput{Payload: bytesRepeat(0x22, 20)})
	if anyOutput(drainAll(engine), isTransmit) {
		t.Fatal("media protected by the old key must stop once a newer epoch is requested")
	}
	if result, err := engine.ApplyGroupRawEpoch(8, bytesRepeat(0x48, 32)); err != nil || result != GroupEpochInstalled {
		t.Fatal(err)
	}
	engine.HandleInput(4, EncodedAudioInput{Payload: bytesRepeat(0x33, 20)})
	if !anyOutput(drainAll(engine), isTransmit) {
		t.Fatal("media must resume only after the requested epoch is installed")
	}
}
