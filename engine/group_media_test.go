package engine

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stun"
	"github.com/w3nder/whatsmeow-voip/warp"
)

func lidDevice(user string, device uint16) types.JID {
	jid := types.NewJID(user, types.HiddenUserServer)
	jid.Device = device
	return jid
}

func u32(v uint32) *uint32 {
	return &v
}

func groupDevice(user string, device uint16, pid uint32) signaling.GroupCallParticipant {
	state := "connected"
	return signaling.GroupCallParticipant{
		JID:   types.NewJID(user, types.HiddenUserServer),
		State: &state,
		Devices: []signaling.GroupCallDevice{{
			JID: lidDevice(user, device),
			PID: u32(pid),
		}},
	}
}

func cloneParticipants(in []signaling.GroupCallParticipant) []signaling.GroupCallParticipant {
	out := make([]signaling.GroupCallParticipant, len(in))
	for i, p := range in {
		out[i] = p
		out[i].Devices = make([]signaling.GroupCallDevice, len(p.Devices))
		for j, d := range p.Devices {
			out[i].Devices[j] = d
			if d.PID != nil {
				out[i].Devices[j].PID = u32(*d.PID)
			}
		}
	}
	return out
}

func groupUpdate(transaction uint32, participants []signaling.GroupCallParticipant) *signaling.GroupCallUpdate {
	return &signaling.GroupCallUpdate{
		CallID:         "CALL",
		CallCreator:    lidDevice("100001", 1),
		TransactionID:  transaction,
		Media:          "video",
		ConnectedLimit: 32,
		Joinable:       true,
		AVUpgradable:   true,
		Participants:   cloneParticipants(participants),
	}
}

func testRegistry(t *testing.T) *GroupMediaRegistry {
	t.Helper()
	r, err := NewGroupMediaRegistry("CALL", lidDevice("100001", 1), lidDevice("100001", 1), 960, warp.MITagLen, media.VideoTSStride15FPS)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func peerSender(t *testing.T, key []byte, peer types.JID) *MediaPipeline {
	t.Helper()
	participant := stun.FormatE2ESRTPParticipantID(peer.String())
	p, ok := NewMediaPipeline(MediaPipelineParams{
		CallKey:          key,
		SelfLID:          participant,
		PeerLID:          "100001:1@lid",
		SSRC:             stun.DeriveWasmParticipantSSRC("CALL", participant, 0),
		SamplesPerPacket: 960,
		WarpMITagLen:     warp.MITagLen,
	})
	if !ok {
		t.Fatal("peer sender")
	}
	return p
}

func peerVideoSender(t *testing.T, key []byte, peer types.JID) *VideoPipeline {
	t.Helper()
	participant := stun.FormatE2ESRTPParticipantID(peer.String())
	p, ok := NewVideoPipeline(VideoPipelineParams{
		CallKey:      key,
		SelfLID:      peer.String(),
		PeerLID:      "100001:1@lid",
		SSRC:         stun.DeriveVideoParticipantSSRC("CALL", participant),
		TSStride:     media.VideoTSStride15FPS,
		WarpMITagLen: warp.MITagLen,
	})
	if !ok {
		t.Fatal("peer video sender")
	}
	return p
}

func fill(b byte, n int) []byte {
	return bytes.Repeat([]byte{b}, n)
}

func TestCreatorReceiverPIDZeroSurvivesAPidlessRosterAndDecryptsMedia(t *testing.T) {
	epoch := fill(0x42, 32)
	local := lidDevice("100001", 1)
	creator := lidDevice("200002", 2)
	first := groupUpdate(7, []signaling.GroupCallParticipant{groupDevice("100001", 1, 1), groupDevice("200002", 2, 0)})
	first.CallCreator = creator
	state := signaling.NewGroupCallState("CALL", creator)
	if state.ApplyUpdate(*first) != signaling.GroupStateApplied {
		t.Fatal("state apply")
	}
	reg, err := NewGroupMediaRegistry("CALL", creator, local, 960, warp.MITagLen, media.VideoTSStride15FPS)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := reg.ApplyRawEpoch(7, epoch); err != nil || r != GroupEpochBuffered {
		t.Fatal(r, err)
	}
	if r, err := reg.ApplyGroupUpdate(state.Snapshot()); err != nil || r != GroupRosterApplied {
		t.Fatal(r, err)
	}
	if !slices.Equal(reg.activePIDs(), []uint32{0}) {
		t.Fatal("the creator is a genuine remote receiver")
	}
	payload := []byte{0x50, 1, 2, 3, 4, 5, 6, 7}
	sender := peerSender(t, epoch, creator)
	got, err := reg.UnprotectAudio(sender.ProtectAudio(payload))
	if err != nil || !bytes.Equal(got.Payload, payload) {
		t.Fatal(err)
	}
	next := groupUpdate(8, first.Participants)
	next.CallCreator = creator
	for i := range next.Participants {
		for j := range next.Participants[i].Devices {
			next.Participants[i].Devices[j].PID = nil
		}
	}
	if state.ApplyUpdate(*next) != signaling.GroupStateApplied {
		t.Fatal("state apply next")
	}
	if r, err := reg.ApplyGroupUpdate(state.Snapshot()); err != nil || r != GroupRosterApplied {
		t.Fatal(r, err)
	}
	if !slices.Equal(reg.activePIDs(), []uint32{0}) {
		t.Fatal("pids")
	}
	if tx, ok := reg.InstalledEpochTransaction(); !ok || tx != 7 {
		t.Fatal("installed")
	}
	got, err = reg.UnprotectAudio(sender.ProtectAudio(payload))
	if err != nil || got.DeviceJID != creator || !bytes.Equal(got.Payload, payload) {
		t.Fatal("crypto keeps the authoritative LID device namespace", err)
	}
}

func TestFutureEpochActivatesWhenRosterArrivesAndRoutesBySSRC(t *testing.T) {
	epoch := fill(0x42, 32)
	alice := lidDevice("200002", 2)
	bob := lidDevice("300003", 3)
	reg := testRegistry(t)
	if r, _ := reg.ApplyRawEpoch(7, epoch); r != GroupEpochBuffered {
		t.Fatal("buffered")
	}
	if r, err := reg.ApplyGroupUpdate(groupUpdate(7, []signaling.GroupCallParticipant{groupDevice("100001", 1, 1), groupDevice("200002", 2, 2), groupDevice("300003", 3, 3)})); err != nil || r != GroupRosterApplied {
		t.Fatal(err)
	}
	if tx, ok := reg.InstalledEpochTransaction(); !ok || tx != 7 {
		t.Fatal("installed")
	}
	payload := []byte{0x50, 1, 2, 3, 4, 5, 6, 7}
	for _, peer := range []types.JID{alice, bob} {
		decoded, err := reg.UnprotectAudio(peerSender(t, epoch, peer).ProtectAudio(payload))
		if err != nil || decoded.DeviceJID != peer || !bytes.Equal(decoded.Payload, payload) {
			t.Fatal(peer, err)
		}
	}
	if _, err := reg.UnprotectAudio(peerSender(t, epoch, lidDevice("400004", 4)).ProtectAudio(payload)); err == nil {
		t.Fatal("unknown routed")
	}
}

func TestFirstEmptyGroupRosterRemovesTheSeededDirectPeer(t *testing.T) {
	epoch := fill(0x42, 32)
	peer := lidDevice("200002", 2)
	sender := peerSender(t, epoch, peer)
	reg := testRegistry(t)
	if err := reg.SeedDirectPeer(epoch, peer.ToNonAD(), peer, true); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.UnprotectAudio(sender.ProtectAudio(fill(0x50, 20))); err != nil {
		t.Fatal("the direct fallback is active before the first roster")
	}
	if _, err := reg.ApplyGroupUpdate(groupUpdate(1, []signaling.GroupCallParticipant{groupDevice("100001", 1, 1)})); err != nil {
		t.Fatal(err)
	}
	if len(reg.ActiveParticipantIDs()) != 0 {
		t.Fatal("ids")
	}
	if _, err := reg.UnprotectAudio(sender.ProtectAudio(fill(0x51, 20))); err == nil {
		t.Fatal("the first authoritative roster must revoke a departed direct peer")
	}
}

func TestSeededDirectPeerKeepsKeysWhenAdoptingItsFirstPID(t *testing.T) {
	epoch := fill(0x43, 32)
	peer := lidDevice("200002", 2)
	sender := peerSender(t, epoch, peer)
	reg := testRegistry(t)
	if err := reg.SeedDirectPeer(epoch, peer.ToNonAD(), peer, true); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.UnprotectAudio(sender.ProtectAudio(fill(0x50, 20))); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ApplyGroupUpdate(groupUpdate(1, []signaling.GroupCallParticipant{groupDevice("100001", 1, 1), groupDevice("200002", 2, 2)})); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.UnprotectAudio(sender.ProtectAudio(fill(0x51, 20))); err != nil {
		t.Fatal("None-to-Some PID adoption must retain the authenticated direct receiver")
	}
}

func TestCollidingRoutesDoNotAdvanceOrReplaceTheRoster(t *testing.T) {
	reg := testRegistry(t)
	if _, err := reg.ApplyGroupUpdate(groupUpdate(1, []signaling.GroupCallParticipant{groupDevice("100001", 1, 1), groupDevice("200002", 2, 2)})); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ApplyRawEpoch(1, fill(0x42, 32)); err != nil {
		t.Fatal(err)
	}
	previous := reg.ActiveParticipantIDs()
	collisions := []struct {
		route         string
		slot          uint32
		first, second string
	}{
		{"audio", 0, "37774", "53838"},
		{"video", stun.VideoSSRCSlotWord, "52371", "59782"},
		{"app-data", stun.AppDataSSRCSlotWord, "19671", "43135"},
		{"RTCP", 1, "25851", "41568"},
	}
	for _, c := range collisions {
		firstID := stun.FormatE2ESRTPParticipantID(lidDevice(c.first, 1).String())
		secondID := stun.FormatE2ESRTPParticipantID(lidDevice(c.second, 1).String())
		if stun.DeriveWasmParticipantSSRC("CALL", firstID, c.slot) != stun.DeriveWasmParticipantSSRC("CALL", secondID, c.slot) {
			t.Fatalf("%s collision fixture no longer exercises the intended route", c.route)
		}
		colliding := groupUpdate(2, []signaling.GroupCallParticipant{groupDevice("100001", 1, 1), groupDevice(c.first, 1, 2), groupDevice(c.second, 1, 3)})
		if _, err := reg.ApplyGroupUpdate(colliding); !errors.Is(err, ErrGroupMediaInvalidSnapshot) {
			t.Fatalf("%s route collision must reject the snapshot: %v", c.route, err)
		}
		if tx, ok := reg.RosterTransaction(); !ok || tx != 1 {
			t.Fatal("roster advanced")
		}
		if !slices.Equal(reg.ActiveParticipantIDs(), previous) {
			t.Fatalf("%s route collision must preserve the active roster", c.route)
		}
	}
}

func TestATransactionZeroRosterIsAdmittedOnlyAsTheFirst(t *testing.T) {
	reg := testRegistry(t)
	partial := groupUpdate(0, []signaling.GroupCallParticipant{groupDevice("100001", 1, 1)})
	expect := func(u *signaling.GroupCallUpdate, want GroupRosterApply, tx uint32) {
		t.Helper()
		got, err := reg.ApplyGroupUpdate(u)
		if err != nil || got != want {
			t.Fatal(got, err)
		}
		if cur, ok := reg.RosterTransaction(); !ok || cur != tx {
			t.Fatal("roster transaction", cur)
		}
	}
	expect(partial, GroupRosterApplied, 0)
	expect(partial, GroupRosterStale, 0)
	expect(groupUpdate(1, []signaling.GroupCallParticipant{groupDevice("100001", 1, 1)}), GroupRosterApplied, 1)
	expect(partial, GroupRosterStale, 1)
}

func TestSameDeviceReceiverSurvivesRosterUpdateAndDepartureRemovesRoute(t *testing.T) {
	epoch := fill(0x24, 32)
	alice := lidDevice("200002", 2)
	sender := peerSender(t, epoch, alice)
	reg := testRegistry(t)
	if _, err := reg.ApplyGroupUpdate(groupUpdate(2, []signaling.GroupCallParticipant{groupDevice("100001", 1, 1), groupDevice("200002", 2, 2)})); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ApplyRawEpoch(2, epoch); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.UnprotectAudio(sender.ProtectAudio(fill(0x50, 20))); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ApplyGroupUpdate(groupUpdate(3, []signaling.GroupCallParticipant{groupDevice("100001", 1, 1), groupDevice("200002", 2, 2), groupDevice("300003", 3, 3)})); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.UnprotectAudio(sender.ProtectAudio(fill(0x51, 20))); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ApplyGroupUpdate(groupUpdate(4, []signaling.GroupCallParticipant{groupDevice("100001", 1, 1)})); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.UnprotectAudio(sender.ProtectAudio(fill(0x52, 20))); err == nil {
		t.Fatal("departed still routed")
	}
}

func TestDevicePIDChangeRebuildsItsReceiveSession(t *testing.T) {
	epoch := fill(0x25, 32)
	alice := lidDevice("200002", 2)
	participants := []signaling.GroupCallParticipant{groupDevice("100001", 1, 1), groupDevice("200002", 2, 2)}
	reg := testRegistry(t)
	if _, err := reg.ApplyGroupUpdate(groupUpdate(1, participants)); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ApplyRawEpoch(1, epoch); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.UnprotectAudio(peerSender(t, epoch, alice).ProtectAudio(fill(0x50, 20))); err != nil {
		t.Fatal(err)
	}
	migrated := cloneParticipants(participants)
	migrated[1].Devices[0].PID = u32(9)
	if _, err := reg.ApplyGroupUpdate(groupUpdate(2, migrated)); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.UnprotectAudio(peerSender(t, epoch, alice).ProtectAudio(fill(0x51, 20))); err != nil {
		t.Fatal("a new PID must start with fresh ROC, replay, and depacketization state")
	}
}

func anyVideo(reg *GroupMediaRegistry, packets [][]byte, pred func(ParticipantVideo) bool) bool {
	for _, p := range packets {
		if v, ok := reg.UnprotectVideo(p); ok && pred(v) {
			return true
		}
	}
	return false
}

func TestAudioOnlyRosterUpdateDisablesRetainedVideoReceiver(t *testing.T) {
	epoch := fill(0x35, 32)
	alice := lidDevice("200002", 2)
	participants := []signaling.GroupCallParticipant{groupDevice("100001", 1, 1), groupDevice("200002", 2, 2)}
	reg := testRegistry(t)
	if _, err := reg.ApplyGroupUpdate(groupUpdate(1, participants)); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ApplyRawEpoch(1, epoch); err != nil {
		t.Fatal(err)
	}
	sender := peerVideoSender(t, epoch, alice)
	au := []byte{0, 0, 0, 1, 0x65, 0x88, 0x84, 0x21}
	all := func(ParticipantVideo) bool { return true }
	if !anyVideo(reg, sender.ProtectVideo(au), all) {
		t.Fatal("initial")
	}
	audioOnly := groupUpdate(2, participants)
	audioOnly.Media = "audio"
	if _, err := reg.ApplyGroupUpdate(audioOnly); err != nil {
		t.Fatal(err)
	}
	if anyVideo(reg, sender.ProtectVideo(au), all) {
		t.Fatal("PT-97 must be dropped while the authoritative media mode is audio")
	}
	if _, err := reg.ApplyGroupUpdate(groupUpdate(3, participants)); err != nil {
		t.Fatal(err)
	}
	if !anyVideo(reg, sender.ProtectVideo(au), all) {
		t.Fatal("a later video roster may reactivate the retained receiver")
	}
}

func TestAudioDowngradeDiscardsPartialVideoAccessUnits(t *testing.T) {
	epoch := fill(0x35, 32)
	alice := lidDevice("200002", 2)
	participants := []signaling.GroupCallParticipant{groupDevice("100001", 1, 1), groupDevice("200002", 2, 2)}
	reg := testRegistry(t)
	if _, err := reg.ApplyGroupUpdate(groupUpdate(1, participants)); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ApplyRawEpoch(1, epoch); err != nil {
		t.Fatal(err)
	}
	sender := peerVideoSender(t, epoch, alice)
	fragmented := append([]byte{0, 0, 0, 1, 0x65}, fill(0x88, 3_000)...)
	packets := sender.ProtectVideo(fragmented)
	if len(packets) <= 1 {
		t.Fatal("fixture must create a fragmented AU")
	}
	for _, p := range packets[:len(packets)-1] {
		v, ok := reg.UnprotectVideo(p)
		if !ok || len(v.AccessUnits) != 0 {
			t.Fatal("partial")
		}
	}
	audioOnly := groupUpdate(2, participants)
	audioOnly.Media = "audio"
	if _, err := reg.ApplyGroupUpdate(audioOnly); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ApplyGroupUpdate(groupUpdate(3, participants)); err != nil {
		t.Fatal(err)
	}
	if v, ok := reg.UnprotectVideo(packets[len(packets)-1]); !ok || len(v.AccessUnits) != 0 {
		t.Fatal("reactivation must not complete an access unit retained before the downgrade")
	}
	fresh := []byte{0, 0, 0, 1, 0x65, 0x88, 0x84, 0x21}
	if !anyVideo(reg, sender.ProtectVideo(fresh), func(v ParticipantVideo) bool { return len(v.AccessUnits) > 0 }) {
		t.Fatal("resetting the depacketizer must preserve the receiver's SRTP state")
	}
}

func TestDuplicateAndConflictingEpochsAreDistinguished(t *testing.T) {
	reg := testRegistry(t)
	if _, err := reg.ApplyGroupUpdate(groupUpdate(5, []signaling.GroupCallParticipant{groupDevice("200002", 2, 2)})); err != nil {
		t.Fatal(err)
	}
	if r, err := reg.ApplyRawEpoch(5, fill(0x11, 32)); err != nil || r != GroupEpochInstalled {
		t.Fatal(r, err)
	}
	if r, err := reg.ApplyRawEpoch(5, fill(0x11, 32)); err != nil || r != GroupEpochDuplicate {
		t.Fatal(r, err)
	}
	if _, err := reg.ApplyRawEpoch(5, fill(0x22, 32)); !errors.Is(err, ErrGroupMediaConflictingEpoch) {
		t.Fatal(err)
	}
	if r, err := reg.ApplyRawEpoch(4, fill(0x33, 32)); err != nil || r != GroupEpochStale {
		t.Fatal(r, err)
	}
}

func TestFutureEpochBufferPreservesTheNearestUsableTransaction(t *testing.T) {
	reg := testRegistry(t)
	for tx := uint32(100); tx < 100+maxBufferedEpochs; tx++ {
		if r, err := reg.ApplyRawEpoch(tx, fill(byte(tx), 32)); err != nil || r != GroupEpochBuffered {
			t.Fatal(r, err)
		}
	}
	if r, err := reg.ApplyRawEpoch(1, fill(0x42, 32)); err != nil || r != GroupEpochBuffered {
		t.Fatal(r, err)
	}
	if len(reg.pendingEpochs) != maxBufferedEpochs {
		t.Fatal("len")
	}
	if _, ok := reg.pendingEpochs[1]; !ok {
		t.Fatal("a legitimate next epoch must displace the farthest speculative key")
	}
	if _, ok := reg.pendingEpochs[100+maxBufferedEpochs-1]; ok {
		t.Fatal("farthest kept")
	}
	if _, err := reg.ApplyGroupUpdate(groupUpdate(1, []signaling.GroupCallParticipant{groupDevice("200002", 2, 2)})); err != nil {
		t.Fatal(err)
	}
	if tx, ok := reg.InstalledEpochTransaction(); !ok || tx != 1 {
		t.Fatal("far-future epochs must not suppress the next authoritative key")
	}
}

func TestVideoRoutesAreParticipantSpecificForMultipleDevices(t *testing.T) {
	epoch := fill(0x57, 32)
	alice := lidDevice("200002", 2)
	bob := lidDevice("300003", 3)
	reg := testRegistry(t)
	if _, err := reg.ApplyGroupUpdate(groupUpdate(1, []signaling.GroupCallParticipant{groupDevice("100001", 1, 1), groupDevice("200002", 2, 2), groupDevice("300003", 3, 3)})); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ApplyRawEpoch(1, epoch); err != nil {
		t.Fatal(err)
	}
	au := []byte{0, 0, 0, 1, 0x65, 0x88, 0x84, 0x21}
	for _, peer := range []types.JID{alice, bob} {
		var decoded ParticipantVideo
		found := false
		for _, p := range peerVideoSender(t, epoch, peer).ProtectVideo(au) {
			if v, ok := reg.UnprotectVideo(p); ok {
				decoded, found = v, true
				break
			}
		}
		if !found || decoded.DeviceJID != peer || len(decoded.AccessUnits) != 1 {
			t.Fatal("participant video packet")
		}
		if decoded.AccessUnits[0].Timestamp != decoded.Header.Timestamp || !bytes.Equal(decoded.AccessUnits[0].Data, au) {
			t.Fatal("au")
		}
	}
}

func TestPIDMigrationRuleIsSharedByReceiverAndMixerUpdates(t *testing.T) {
	if pidMigrated(nil, nil) || pidMigrated(nil, u32(7)) || pidMigrated(u32(7), u32(7)) || !pidMigrated(u32(7), u32(8)) || !pidMigrated(u32(7), nil) {
		t.Fatal("pid migration")
	}
}
