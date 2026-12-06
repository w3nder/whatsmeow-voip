package signaling

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

func gjid(user string, device uint16) types.JID {
	return lidDevice(user, device)
}

func gparticipant(user string, device uint16, capability []byte) GroupCallParticipant {
	return GroupCallParticipant{
		JID: lid(user),
		Devices: []GroupCallDevice{{
			JID:               gjid(user, device),
			CapabilityVersion: u32Ptr(1),
			Capability:        cloneBytes(capability),
		}},
	}
}

func groupJID(user string) types.JID {
	return types.JID{User: user, Server: types.GroupServer}
}

func withGroupInfoAttrs(t *testing.T, offerAction *waBinary.Node, attrs map[string]any) waBinary.Node {
	t.Helper()
	clone := *offerAction
	clone.Attrs = waBinary.Attrs{}
	for k, v := range offerAction.Attrs {
		clone.Attrs[k] = v
	}
	children := append([]waBinary.Node{}, nodeChildren(offerAction)...)
	for i := range children {
		if children[i].Tag != "group_info" {
			continue
		}
		info := children[i]
		info.Attrs = waBinary.Attrs{}
		for k, v := range children[i].Attrs {
			info.Attrs[k] = v
		}
		for k, v := range attrs {
			info.Attrs[k] = v
		}
		children[i] = info
	}
	clone.Content = children
	return clone
}

func TestInitialGroupOfferHasExactRouteOrderAndVideoCapability(t *testing.T) {
	creator := gjid("100001", 1)
	participants := []GroupCallParticipant{
		gparticipant("100001", 1, CapabilityOffer[:]),
		gparticipant("200002", 2, CapabilityOffer[:]),
		gparticipant("300003", 3, CapabilityOffer[:]),
	}
	group := groupJID("1234567890-1111111111")
	node, err := BuildInitialGroupOffer(&InitialGroupOfferParams{
		CallID: "00aabbccddeeff001122334455667788", ID: "REQ-1", CallCreator: creator, GroupJID: &group,
		Participants: participants, AudioRate: 16000, Video: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	assertJID(t, attrJID(t, &node, "to"), callJID("00aabbccddeeff001122334455667788"))
	assertAttr(t, &node, "id", "REQ-1")
	action := firstChild(t, &node)
	assertTags(t, childTags(action), "audio", "video", "net", "group_info")
	children := nodeChildren(action)
	assertAttr(t, &children[0], "rate", "16000")
	video := &children[1]
	assertAttr(t, video, "enc", "h.264")
	assertAttr(t, video, "dec", "H264")
	assertAttr(t, video, "screen_width", "1920")
	assertAttr(t, video, "screen_height", "1080")
	assertAttr(t, video, "device_orientation", "0")
	assertNoAttr(t, video, "orientation")
	assertAttr(t, &children[2], "medium", "3")
	assertJID(t, attrJID(t, action, "group-jid"), group)

	parseable := withGroupInfoAttrs(t, action, map[string]any{"transaction-id": "1", "connected-limit": "32", "media": "video"})
	update, err := ParseGroupInviteSnapshot(&parseable)
	if err != nil || update == nil {
		t.Fatalf("offer parses: %v", err)
	}
	if update.GroupJID == nil || !jidEqual(*update.GroupJID, group) {
		t.Fatal("the parser must preserve the group identity emitted on the offer envelope")
	}
	users := nodeChildren(mustChild(t, action, "group_info"))
	assertNoAttr(t, &users[0], "state")
	creatorCap := mustChild(t, &nodeChildren(&users[0])[0], "capability")
	assertContent(t, creatorCap, CapabilityVideoOffer[:])
	assertAttr(t, creatorCap, "ver", "1")
	otherCap := mustChild(t, &nodeChildren(&users[1])[0], "capability")
	assertContent(t, otherCap, CapabilityOffer[:])
}

func TestInitialGroupOfferRejectsMismatchedGroupJID(t *testing.T) {
	creator := gjid("100001", 1)
	participants := []GroupCallParticipant{
		gparticipant("100001", 1, CapabilityOffer[:]),
		gparticipant("200002", 2, CapabilityOffer[:]),
		gparticipant("300003", 3, CapabilityOffer[:]),
	}
	group := groupJID("1234567890-1111111111")
	node, err := BuildInitialGroupOffer(&InitialGroupOfferParams{
		CallID: "00aabbccddeeff001122334455667788", ID: "REQ-1", CallCreator: creator, GroupJID: &group,
		Participants: participants, AudioRate: 16000,
	})
	if err != nil {
		t.Fatal(err)
	}
	parseable := withGroupInfoAttrs(t, firstChild(t, &node), map[string]any{
		"transaction-id": "1", "connected-limit": "32", "media": "audio", "group-jid": groupJID("9876543210-2222222222"),
	})
	_, err = ParseGroupInviteSnapshot(&parseable)
	if err == nil || !strings.Contains(err.Error(), "group_info group-jid does not match offer") {
		t.Fatalf("unexpected: %v", err)
	}
}

func TestInitialGroupVideoOfferPreservesStandardOpusCapabilityFamily(t *testing.T) {
	creator := gjid("100001", 0)
	participants := []GroupCallParticipant{
		gparticipant("100001", 1, CapabilityStandardOpusOffer[:]),
		gparticipant("200002", 2, CapabilityOffer[:]),
		gparticipant("300003", 3, CapabilityOffer[:]),
	}
	node, err := BuildInitialGroupOffer(&InitialGroupOfferParams{
		CallID: "00aabbccddeeff001122334455667788", ID: "REQ-1", CallCreator: creator,
		Participants: participants, AudioRate: 16000, Video: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	users := nodeChildren(mustChild(t, firstChild(t, &node), "group_info"))
	assertContent(t, mustChild(t, &nodeChildren(&users[0])[0], "capability"), CapabilityStandardOpusVideoOffer[:])
}

func TestInitialGroupOfferValidatesMembershipAndGroupJID(t *testing.T) {
	creator := gjid("100001", 1)
	tooSmall := []GroupCallParticipant{gparticipant("100001", 1, CapabilityOffer[:]), gparticipant("200002", 2, CapabilityOffer[:])}
	if _, err := BuildInitialGroupOffer(&InitialGroupOfferParams{CallID: "CID", ID: "REQ", CallCreator: creator, Participants: tooSmall, AudioRate: 16000}); err == nil {
		t.Fatal("too small")
	}
	enough := append(tooSmall, gparticipant("300003", 3, CapabilityOffer[:]))
	notGroup := lid("not-a-group")
	_, err := BuildInitialGroupOffer(&InitialGroupOfferParams{CallID: "CID", ID: "REQ", CallCreator: creator, GroupJID: &notGroup, Participants: enough, AudioRate: 16000})
	if !errors.Is(err, groupBuildErr(GroupBuildInvalidGroupJID)) {
		t.Fatalf("invalid group jid: %v", err)
	}
	if _, err := BuildInitialGroupOffer(&InitialGroupOfferParams{CallID: "CID", ID: "REQ", CallCreator: creator, Participants: enough}); !errors.Is(err, groupBuildErr(GroupBuildInvalidAudioRate)) {
		t.Fatalf("audio rate: %v", err)
	}
	many := make([]GroupCallParticipant, GroupCallMaxParticipants+1)
	for i := range many {
		many[i] = gparticipant(fmt.Sprintf("%06d", i+1), 1, CapabilityOffer[:])
	}
	_, err = BuildInitialGroupOffer(&InitialGroupOfferParams{CallID: "CID", ID: "REQ", CallCreator: creator, Participants: many, AudioRate: 16000})
	if err == nil || err.Error() != "group offer has 33 participants, maximum is 32" {
		t.Fatalf("too many: %v", err)
	}
	noDevices := append([]GroupCallParticipant{}, enough...)
	noDevices[1] = GroupCallParticipant{JID: lid("200002")}
	_, err = BuildInitialGroupOffer(&InitialGroupOfferParams{CallID: "CID", ID: "REQ", CallCreator: creator, Participants: noDevices, AudioRate: 16000})
	if err == nil || err.Error() != "participant 1 has no devices" {
		t.Fatalf("no devices: %v", err)
	}
}

func TestAGroupBoundOfferMayRingOneOtherMember(t *testing.T) {
	creator := gjid("100001", 1)
	pair := []GroupCallParticipant{gparticipant("100001", 1, CapabilityOffer[:]), gparticipant("200002", 2, CapabilityOffer[:])}
	group := groupJID("1234567890-1111111111")
	params := func(g *types.JID, participants []GroupCallParticipant) *InitialGroupOfferParams {
		return &InitialGroupOfferParams{CallID: "00aabbccddeeff001122334455667788", ID: "REQ-1", CallCreator: creator, GroupJID: g, Participants: participants, AudioRate: 16000}
	}
	node, err := BuildInitialGroupOffer(params(&group, pair))
	if err != nil {
		t.Fatalf("a two-person group's call is a group offer: %v", err)
	}
	offer := firstChild(t, &node)
	assertJID(t, attrJID(t, offer, "group-jid"), group)
	if len(nodeChildren(mustChild(t, offer, "group_info"))) != 2 {
		t.Fatal("self and the one other member")
	}
	_, err = BuildInitialGroupOffer(params(nil, pair))
	var be *GroupCallBuildError
	if !errors.As(err, &be) || be.Kind != GroupBuildOfferNeedsTwoRemotes || err.Error() != "group offer requires self and at least two remote participants" {
		t.Fatalf("ad-hoc: %v", err)
	}
	_, err = BuildInitialGroupOffer(params(&group, pair[:1]))
	if !errors.As(err, &be) || be.Kind != GroupBuildGroupOfferNeedsRemote || err.Error() != "group-bound offer requires self and at least one remote participant" {
		t.Fatalf("group-bound: %v", err)
	}
}

func TestParticipantInviteKeepsDestinationBeforeRoster(t *testing.T) {
	creator := gjid("100001", 1)
	target := lid("400004")
	targetDevices := []types.JID{gjid("400004", 4), gjid("400004", 5)}
	roster := []GroupCallParticipant{gparticipant("100001", 1, CapabilityOffer[:]), gparticipant("200002", 2, CapabilityOffer[:])}
	node, err := BuildGroupInviteOffer(&GroupInviteOfferParams{
		CallID: "CID", ID: "REQ", To: target, CallCreator: creator, TargetDevices: targetDevices, Participants: roster, Video: true, DeviceOrientation: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	action := firstChild(t, &node)
	assertTags(t, childTags(action), "audio", "video", "net", "destination", "group_info")
	assertAttr(t, mustChild(t, action, "video"), "device_orientation", "2")
	assertAttr(t, mustChild(t, action, "net"), "medium", "2")
	tos := nodeChildren(mustChild(t, action, "destination"))
	if len(tos) != len(targetDevices) {
		t.Fatal("addressed devices")
	}
	for i := range tos {
		assertJID(t, attrJID(t, &tos[i], "jid"), targetDevices[i])
	}
	users := nodeChildren(mustChild(t, action, "group_info"))
	assertContent(t, mustChild(t, &nodeChildren(&users[0])[0], "capability"), CapabilityOffer[:])
	_, err = BuildGroupInviteOffer(&GroupInviteOfferParams{
		CallID: "CID", ID: "REQ", To: target, CallCreator: creator, TargetDevices: targetDevices, Participants: roster, DeviceOrientation: 4,
	})
	if !errors.Is(err, groupBuildErr(GroupBuildInvalidOrientation)) {
		t.Fatalf("orientation: %v", err)
	}
}

func TestActiveGroupPreacceptAndAcceptUseCallScopedRouting(t *testing.T) {
	creator := gjid("111111111111111", 0)
	pre, err := BuildActiveGroupPreaccept("ACTIVE-CALL", creator, "PRE-ID", true)
	if err != nil {
		t.Fatal(err)
	}
	assertJID(t, attrJID(t, &pre, "to"), callJID("ACTIVE-CALL"))
	assertTags(t, actionTags(t, pre), "audio", "video", "encopt", "capability")
	accept, err := BuildActiveGroupAccept("ACTIVE-CALL", creator, "ACCEPT-ID", true)
	if err != nil {
		t.Fatal(err)
	}
	assertJID(t, attrJID(t, &accept, "to"), callJID("ACTIVE-CALL"))
	assertTags(t, actionTags(t, accept), "audio", "video", "net", "encopt")
	if _, err := BuildActiveGroupAccept("", creator, "ID", false); !errors.Is(err, groupBuildErr(GroupBuildMissingCallID)) {
		t.Fatal("missing call id")
	}
}

func TestGroupUpdatePreservesTransactionRosterRelayAndRekey(t *testing.T) {
	creator := gjid("100001", 1)
	device := gjid("200002", 2)
	node := newNode(ActionGroupUpdate.String()).attr("call-id", "CID").attr("call-creator", creator).children(
		newNode("group_info").attr("transaction-id", "7").attr("media", "video").attr("connected-limit", "8").
			attr("joinable", "1").attr("rekey", "1").children(
			newNode("user").attr("jid", lid("200002")).attr("state", "connected").children(
				newNode("device").attr("jid", device).attr("pid", "22").attr("platform", "web").build(),
			).build(),
		).build(),
		newNode("av_upgrade").attr("av-upgradable", "1").build(),
		newNode("relay").attr("transaction-id", "7").attr("self_pid", "11").attr("uuid", "relay-uuid").
			attr("participant_uuid", "participant-uuid").attr("warp_mi_tag_len", "8").children(
			newNode("key").bytes([]byte("relay-key")).build(),
			newNode("hbh_key").bytes([]byte("hbh-key")).build(),
			newNode("token").attr("id", "0").bytes([]byte("token")).build(),
			newNode("auth_token").attr("id", "0").bytes([]byte("auth")).build(),
			newNode("te2").attr("relay_id", "3").attr("token_id", "0").attr("auth_token_id", "0").attr("relay_name", "zrh1c01").
				attr("c2r_rtt", "24").attr("is_fna", "0").bytes([]byte{1, 2, 3, 4, 0x1f, 0x90}).build(),
		).build(),
	).build()
	update, err := ParseGroupUpdate(&node)
	if err != nil {
		t.Fatal(err)
	}
	if update.TransactionID != 7 || update.Media != "video" || !update.Joinable || !update.AVUpgradable || !update.RekeyRequested {
		t.Fatalf("update = %+v", update)
	}
	if update.ConnectedLimit != 8 || !update.Participants[0].IsConnected() {
		t.Fatal("limit/state")
	}
	if pid := update.Participants[0].Devices[0].PID; pid == nil || *pid != 22 {
		t.Fatal("pid")
	}
	r := update.Relay
	if r == nil || r.SelfPID == nil || *r.SelfPID != 11 || !bytes.Equal(r.Key, []byte("relay-key")) || !bytes.Equal(r.HBHKey, []byte("hbh-key")) {
		t.Fatalf("relay = %v", r)
	}
	if len(r.Tokens) != 1 || !bytes.Equal(r.Tokens[0], []byte("token")) || !bytes.Equal(r.AuthTokens[0], []byte("auth")) {
		t.Fatal("tokens")
	}
	ep := r.Endpoints[0]
	if ep.IPv4 == nil || *ep.IPv4 != "1.2.3.4" || ep.Port == nil || *ep.Port != 8080 || ep.RTTMs == nil || *ep.RTTMs != 24 || ep.IsFNA {
		t.Fatalf("endpoint = %+v", ep)
	}
	if strings.Contains(r.String(), "relay-key") || !strings.Contains(r.String(), "[redacted]") {
		t.Fatal("relay secrets must be redacted")
	}
}

func TestGroupOfferPreservesNestedJoinableWhenWrapperIsSilent(t *testing.T) {
	offer := newNode("offer").attr("call-id", "CID").attr("call-creator", gjid("100001", 1)).children(
		newNode("group_info").attr("transaction-id", "7").attr("media", "audio").attr("connected-limit", "8").attr("joinable", "1").build(),
	).build()
	update, err := ParseGroupInviteSnapshot(&offer)
	if err != nil || update == nil || !update.Joinable {
		t.Fatalf("joinable: %v", err)
	}
}

func TestGroupOfferAckWithoutUpdatePlaneIntegersParses(t *testing.T) {
	creator := gjid("100001", 1)
	ack := newNode("ack").attr("class", "call").attr("type", "offer").attr("id", "REQ-1").children(
		newNode("group_info").attr("call-id", "CID").attr("call-creator", creator).attr("media", "audio").children(
			newNode("user").attr("jid", creator).children(newNode("device").attr("jid", gjid("100001", 1)).build()).build(),
		).build(),
	).build()
	update, err := ParseInitialGroupCallAck(&ack)
	if err != nil || update == nil {
		t.Fatalf("a partial ack snapshot parses: %v", err)
	}
	if update.CallID != "CID" || !jidEqual(update.CallCreator, creator) || update.Media != "audio" || update.TransactionID != 0 || update.ConnectedLimit != 0 || len(update.Participants) != 1 {
		t.Fatalf("update = %+v", update)
	}
}

func TestGroupOfferAckKeepsUpdatePlaneIntegersWhenPresent(t *testing.T) {
	ack := newNode("ack").attr("class", "call").attr("type", "offer").children(
		newNode("group_info").attr("call-id", "CID").attr("call-creator", gjid("100001", 1)).attr("media", "audio").
			attr("transaction-id", "13").attr("connected-limit", "32").build(),
	).build()
	update, err := ParseInitialGroupCallAck(&ack)
	if err != nil || update.TransactionID != 13 || update.ConnectedLimit != 32 {
		t.Fatalf("update = %+v, %v", update, err)
	}
}

func TestGroupOfferAckNamingError427IsARefusal(t *testing.T) {
	ack := newNode("ack").attr("class", "call").attr("type", "offer").attr("error", "427").children(
		newNode("group_info").attr("call-id", "CID").attr("call-creator", gjid("100001", 1)).attr("media", "audio").build(),
	).build()
	_, err := ParseInitialGroupCallAck(&ack)
	var pe *GroupCallParseError
	if !errors.As(err, &pe) || pe.Kind != GroupParseOfferRejected || pe.Code != "427" || !strings.Contains(err.Error(), "rejected with error 427") {
		t.Fatalf("unexpected: %v", err)
	}
}

func TestGroupOfferAckTreatsAnEmptyErrorAsNoRefusal(t *testing.T) {
	ack := newNode("ack").attr("class", "call").attr("type", "offer").attr("error", "").children(
		newNode("group_info").attr("call-id", "CID").attr("call-creator", gjid("100001", 1)).attr("media", "audio").build(),
	).build()
	update, err := ParseInitialGroupCallAck(&ack)
	if err != nil || update == nil || update.TransactionID != 0 {
		t.Fatalf("empty error code is not a refusal: %v", err)
	}
}

func syntheticStatusAck(status, participantError *string) waBinary.Node {
	creator := gjid("100001", 1)
	user := newNode("user").attr("jid", creator).children(newNode("device").attr("jid", gjid("100001", 1)).build())
	if participantError != nil {
		user.attr("error", *participantError)
	}
	ack := newNode("ack").attr("class", "call").attr("type", "offer").attr("id", "REQ-1").children(
		newNode("group_info").attr("call-id", "SYNTHETIC").attr("call-creator", creator).attr("media", "audio").
			attr("transaction-id", "1").attr("connected-limit", "32").children(user.build()).build(),
	)
	if status != nil {
		ack.attr("error", *status)
	}
	return ack.build()
}

func TestOfferAckStatuses(t *testing.T) {
	for _, status := range []*string{nil, strPtr("0"), strPtr("207")} {
		ack := syntheticStatusAck(status, nil)
		update, err := ParseInitialGroupCallAck(&ack)
		if err != nil || update == nil {
			t.Fatalf("status %v: %v", status, err)
		}
		if update.CallID != "SYNTHETIC" || update.TransactionID != 1 || update.ConnectedLimit != 32 || update.Media != "audio" || len(update.Participants) != 1 {
			t.Fatalf("update = %+v", update)
		}
	}
	ack := syntheticStatusAck(strPtr("207"), strPtr("487"))
	update, err := ParseInitialGroupCallAck(&ack)
	if err != nil || update.CallID != "SYNTHETIC" || update.Participants[0].Error == nil || *update.Participants[0].Error != 487 {
		t.Fatalf("207 participant error: %v", err)
	}
	ack = syntheticStatusAck(strPtr("500"), nil)
	if _, err := ParseInitialGroupCallAck(&ack); err == nil || !strings.Contains(err.Error(), "rejected with error 500") {
		t.Fatalf("unknown status: %v", err)
	}
}

func TestASuccessStatusDoesNotWarrantABrokenSnapshot(t *testing.T) {
	creator := gjid("100001", 1)
	for _, status := range []string{"0", "207"} {
		noIdentity := newNode("ack").attr("class", "call").attr("type", "offer").attr("error", status).children(
			newNode("group_info").attr("call-creator", creator).attr("media", "audio").build()).build()
		if _, err := ParseInitialGroupCallAck(&noIdentity); err == nil {
			t.Fatalf("status %s without identity", status)
		}
		noMedia := newNode("ack").attr("class", "call").attr("type", "offer").attr("error", status).children(
			newNode("group_info").attr("call-id", "SYNTHETIC").attr("call-creator", creator).build()).build()
		if _, err := ParseInitialGroupCallAck(&noMedia); err == nil {
			t.Fatalf("status %s without media", status)
		}
		bare := newNode("ack").attr("class", "call").attr("type", "offer").attr("error", status).build()
		update, err := ParseInitialGroupCallAck(&bare)
		if err != nil || update != nil {
			t.Fatalf("status %s must not fabricate a snapshot", status)
		}
	}
}

func TestOnlyTheAckRelaxesTheUpdatePlaneIntegers(t *testing.T) {
	offer := newNode("offer").attr("call-id", "CID").attr("call-creator", gjid("100001", 1)).children(
		newNode("group_info").attr("media", "audio").build()).build()
	if _, err := ParseGroupInviteSnapshot(&offer); err == nil {
		t.Fatal("an offer snapshot without the update-plane integers is still malformed")
	}
}

func TestGroupOfferAckRejectsMalformedIntegersAndAWrongEnvelope(t *testing.T) {
	creator := gjid("100001", 1)
	malformed := newNode("ack").attr("class", "call").attr("type", "offer").children(
		newNode("group_info").attr("call-id", "CID").attr("call-creator", creator).attr("media", "audio").attr("transaction-id", "not-a-number").build()).build()
	if _, err := ParseInitialGroupCallAck(&malformed); err == nil {
		t.Fatal("malformed integer")
	}
	noMedia := newNode("ack").attr("class", "call").attr("type", "offer").children(
		newNode("group_info").attr("call-id", "CID").attr("call-creator", creator).build()).build()
	if _, err := ParseInitialGroupCallAck(&noMedia); err == nil {
		t.Fatal("no media")
	}
	update := newNode(ActionGroupUpdate.String()).attr("call-id", "CID").attr("call-creator", creator).children(
		newNode("group_info").attr("call-id", "CID").attr("call-creator", creator).attr("media", "audio").build()).build()
	if _, err := ParseInitialGroupCallAck(&update); err == nil {
		t.Fatal("a group_update is not an ack envelope")
	}
	if _, err := ParseGroupUpdate(&update); err == nil {
		t.Fatal("group_update without integers")
	}
}

func TestGroupParticipantStateIsOptionalAndEmptyIsAbsent(t *testing.T) {
	creator := gjid("100001", 1)
	for _, state := range []*string{nil, strPtr("")} {
		user := newNode("user").attr("jid", lid("200002")).children(newNode("device").attr("jid", gjid("200002", 2)).build())
		if state != nil {
			user.attr("state", *state)
		}
		node := newNode("group_update").attr("call-id", "CID").attr("call-creator", creator).children(
			newNode("group_info").attr("transaction-id", "7").attr("media", "audio").attr("connected-limit", "8").children(user.build()).build()).build()
		update, err := ParseGroupUpdate(&node)
		if err != nil || update.Participants[0].State != nil {
			t.Fatalf("state %v: %v", state, err)
		}
	}
}

func TestGroupUpdateRejectsMissingAndInvalidTransactionFields(t *testing.T) {
	creator := gjid("100001", 1)
	for _, tx := range []*string{nil, strPtr("not-a-number")} {
		info := newNode("group_info").attr("media", "audio").attr("connected-limit", "8")
		if tx != nil {
			info.attr("transaction-id", *tx)
		}
		node := newNode("group_update").attr("call-id", "CID").attr("call-creator", creator).children(info.build()).build()
		if _, err := ParseGroupUpdate(&node); err == nil {
			t.Fatalf("tx %v must fail", tx)
		}
	}
}

func TestGroupEpochRoundTripsAndRejectsWrongTarget(t *testing.T) {
	creator := gjid("100001", 1)
	target := gjid("200002", 2)
	key := OfferDeviceKey{DeviceJID: target, Ciphertext: []byte{1, 2, 3}, EncType: "msg"}
	node, err := BuildGroupEncRekey(&GroupEncRekeyParams{CallID: "CID", ID: "REQ", To: target, CallCreator: creator, TransactionID: 9, DeviceKey: &key})
	if err != nil {
		t.Fatal(err)
	}
	action := firstChild(t, &node)
	assertTags(t, childTags(action), "encopt", "enc")
	assertAttr(t, mustChild(t, action, "enc"), "count", "0")
	parsed, err := ParseGroupEncRekey(action)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.TransactionID != 9 || parsed.KeyGeneration != 2 || parsed.EncryptionType != "msg" || !bytes.Equal(parsed.Ciphertext, []byte{1, 2, 3}) {
		t.Fatalf("parsed = %v", parsed)
	}
	if strings.Contains(fmt.Sprint(*parsed), "1 2 3") || !strings.Contains(parsed.String(), "[redacted]") {
		t.Fatal("ciphertext must be redacted")
	}
	wrong := gjid("300003", 3)
	if _, err := BuildGroupEncRekey(&GroupEncRekeyParams{CallID: "CID", ID: "REQ", To: wrong, CallCreator: creator, TransactionID: 9, DeviceKey: &key}); !errors.Is(err, groupBuildErr(GroupBuildEpochTargetMismatch)) {
		t.Fatalf("wrong target: %v", err)
	}
}

func TestPrimaryGroupEpochIdentityProfilesAreExplicitAndUnknownFailsClosed(t *testing.T) {
	creator := gjid("100001", 0)
	target := gjid("200002", 2)
	identity := []byte{7, 8, 9}
	for _, encType := range []string{"pkmsg", "msg"} {
		key := OfferDeviceKey{DeviceJID: target, Ciphertext: []byte{4, 5, 6}, EncType: encType}
		for _, supplied := range [][]byte{nil, identity} {
			params := &GroupEncRekeyParams{CallID: "CID", ID: "REQ", To: target, CallCreator: creator, TransactionID: 10, DeviceKey: &key, DeviceIdentity: supplied}
			_, err := BuildGroupEncRekeyForRole(params, UnknownRole())
			if !errors.Is(err, ErrUnknownSenderRole) {
				t.Fatalf("unknown role must fail closed: %v", err)
			}
			for _, policy := range []PrimaryDeviceIdentityPolicy{PrimaryIdentityOmit, PrimaryIdentityAttachWhenAvailable} {
				node, err := BuildGroupEncRekeyForRole(params, MobilePrimaryRole(policy))
				if err != nil {
					t.Fatalf("explicit primary profile: %v", err)
				}
				rekey := firstChild(t, &node)
				assertAttr(t, mustChild(t, rekey, "enc"), "type", encType)
				di := childByTag(rekey, "device-identity")
				want := supplied
				if policy == PrimaryIdentityOmit {
					want = nil
				}
				if want == nil {
					if di != nil {
						t.Fatal("identity must be omitted")
					}
				} else {
					assertContent(t, di, want)
				}
			}
		}
	}
}

func TestPrekeyGroupEpochIncludesDeviceIdentity(t *testing.T) {
	creator := gjid("100001", 1)
	target := gjid("200002", 2)
	key := OfferDeviceKey{DeviceJID: target, Ciphertext: []byte{4, 5, 6}, EncType: "pkmsg"}
	if _, err := BuildGroupEncRekey(&GroupEncRekeyParams{CallID: "CID", ID: "REQ", To: target, CallCreator: creator, TransactionID: 10, DeviceKey: &key}); !errors.Is(err, groupBuildErr(GroupBuildMissingDeviceIdentity)) {
		t.Fatalf("a pre-key envelope is unusable without the sender's ADV identity: %v", err)
	}
	identity := []byte{7, 8, 9}
	node, err := BuildGroupEncRekey(&GroupEncRekeyParams{CallID: "CID", ID: "REQ", To: target, CallCreator: creator, TransactionID: 10, DeviceKey: &key, DeviceIdentity: identity})
	if err != nil {
		t.Fatal(err)
	}
	rekey := firstChild(t, &node)
	assertTags(t, childTags(rekey), "encopt", "enc", "device-identity")
	assertContent(t, mustChild(t, rekey, "device-identity"), identity)
	assertAttr(t, rekey, "transaction-id", "10")
}

func TestCallLinkBuildersMatchServiceAndCallScopedRoutes(t *testing.T) {
	create, err := BuildCallLinkCreate(CallLinkVideo, "REQ-1")
	if err != nil {
		t.Fatal(err)
	}
	assertJID(t, attrJID(t, &create, "to"), callJID(""))
	assertAttr(t, firstChild(t, &create), "media", "video")

	join, err := BuildCallLinkJoin("TOKEN", CallLinkVideo, "REQ-2")
	if err != nil {
		t.Fatal(err)
	}
	assertTags(t, actionTags(t, join), "audio", "video", "net", "capability")
	assertContent(t, mustChild(t, firstChild(t, &join), "capability"), CapabilityVideoOffer[:])
	query, err := BuildCallLinkQuery("TOKEN", CallLinkAudio, "REQ-QUERY")
	if err != nil {
		t.Fatal(err)
	}
	assertAttr(t, firstChild(t, &query), "token", "TOKEN")
	standardJoin, err := BuildCallLinkJoinWithCapability("TOKEN", CallLinkAudio, "REQ-2B", CapabilityStandardOpusOffer[:])
	if err != nil {
		t.Fatal(err)
	}
	assertTags(t, actionTags(t, standardJoin), "audio", "net", "capability")
	assertContent(t, mustChild(t, firstChild(t, &standardJoin), "capability"), CapabilityStandardOpusOffer[:])

	creator := gjid("100001", 1)
	user := lid("200002")
	toggle, err1 := BuildWaitingRoomToggle("CID", creator, true, "REQ-3")
	admit, err2 := BuildWaitingRoomAdmit("CID", creator, user, "REQ-4")
	deny, err3 := BuildWaitingRoomDeny("CID", creator, user, "REQ-5")
	for i, n := range []waBinary.Node{toggle, admit, deny} {
		if err := []error{err1, err2, err3}[i]; err != nil {
			t.Fatal(err)
		}
		assertJID(t, attrJID(t, &n, "to"), callJID("CID"))
	}
	assertAttr(t, firstChild(t, &toggle), "enabled", "1")
	if _, ok := firstChild(t, &toggle).Content.([]waBinary.Node); ok {
		t.Fatal("toggle carries no children")
	}
	assertJID(t, attrJID(t, mustChild(t, firstChild(t, &admit), "user"), "jid"), user)
	if _, err := BuildWaitingRoomHeartbeat("", creator, "REQ-6"); err == nil {
		t.Fatal("heartbeat without call id")
	}
	hb, err := BuildWaitingRoomHeartbeat("CID", creator, "REQ-6")
	if err != nil {
		t.Fatal(err)
	}
	assertAttr(t, firstChild(t, &hb), "type", "waiting_room")
	if _, err := BuildRaiseHand("CID", callJID(""), creator, "REQ-7", true); err == nil {
		t.Fatal("raise hand without target")
	}
	if _, err := BuildScreenShare("CID", callJID("CID"), creator, "", ScreenShareStarted, nil); err == nil {
		t.Fatal("screen share without request id")
	}
	if _, err := BuildCallLinkQuery("  ", CallLinkAudio, "R"); !errors.Is(err, groupBuildErr(GroupBuildMissingLinkToken)) {
		t.Fatal("blank token")
	}
	if _, err := BuildCallLinkCreate(CallLinkAudio, ""); !errors.Is(err, groupBuildErr(GroupBuildMissingRequestID)) {
		t.Fatal("missing request id")
	}
}

func TestCallLinkQueryAckAllowsMissingWaitingRoom(t *testing.T) {
	ack := newNode("ack").attr("class", "call").attr("type", "link_query").children(
		newNode("link_query").attr("token", "TOKEN").attr("media", "audio").attr("link_creator", gjid("100001", 1)).build()).build()
	preview, err := ParseCallLinkQueryAck(&ack)
	if err != nil || preview.WaitingRoomEnabled || preview.IsAdmin || preview.Media != CallLinkAudio {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	createAck := newNode("ack").attr("class", "call").attr("type", "link_create").children(
		newNode("link_create").attr("token", "TOKEN").attr("media", "video").build()).build()
	link, err := ParseCallLinkCreateAck(&createAck)
	if err != nil || link.URL() != "https://call.whatsapp.com/video/TOKEN" {
		t.Fatalf("link = %+v, %v", link, err)
	}
}

func TestRelayTokensPreserveOutOfOrderEntries(t *testing.T) {
	children := []waBinary.Node{
		newNode("token").attr("id", "2").bytes([]byte("two")).build(),
		newNode("token").attr("id", "0").bytes([]byte("zero")).build(),
	}
	got := parseIndexedTokens(children, "token")
	want := [][]byte{[]byte("zero"), {}, []byte("two")}
	if len(got) != len(want) {
		t.Fatalf("tokens = %q", got)
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("tokens = %q", got)
		}
	}
}

func TestRelayEndpointRejectsMissingCredentialBindings(t *testing.T) {
	for _, missing := range []string{"relay_id", "token_id", "auth_token_id"} {
		endpoint := newNode("te2").attr("relay_name", "gru1c02")
		for _, kv := range [][2]string{{"relay_id", "3"}, {"token_id", "0"}, {"auth_token_id", "0"}} {
			if kv[0] != missing {
				endpoint.attr(kv[0], kv[1])
			}
		}
		n := endpoint.bytes([]byte{1, 2, 3, 4, 0x1f, 0x90}).build()
		if _, err := parseGroupRelayEndpoint(&n); err == nil {
			t.Fatalf("a relay endpoint without %s must not acquire credential zero", missing)
		}
	}
}

func TestCallLinkJoinDistinguishesWaitingAndAdmitted(t *testing.T) {
	creator := gjid("100001", 1)
	waiting := newNode("ack").attr("class", "call").attr("type", "link_join").children(
		newNode("waiting_room").attr("call-id", "CID").attr("call-creator", creator).attr("link-token", "TOKEN").
			attr("media", "video").attr("enabled", "1").attr("is_admin", "0").attr("transaction-id", "4").build()).build()
	result, err := ParseCallLinkJoinAck(&waiting, "TOKEN")
	if err != nil || !result.InWaitingRoom || result.Group != nil || result.Token != "TOKEN" {
		t.Fatalf("waiting = %+v, %v", result, err)
	}
	if pending := result.PendingWaitingRoom(); pending == nil || pending == result.WaitingRoom || *pending.TransactionID != 4 {
		t.Fatal("pending waiting room")
	}
	if id, err := ParseCallLinkJoinCallID(&waiting); err != nil || id != "CID" {
		t.Fatalf("call id: %v", err)
	}

	admitted := newNode("ack").attr("class", "call").attr("type", "link_join").children(
		newNode("group_info").attr("call-id", "CID").attr("call-creator", creator).attr("transaction-id", "5").
			attr("media", "video").attr("connected-limit", "8").build()).build()
	result, err = ParseCallLinkJoinAck(&admitted, "TOKEN")
	if err != nil || result.InWaitingRoom || result.Token != "TOKEN" || result.Group.TransactionID != 5 {
		t.Fatalf("admitted = %+v, %v", result, err)
	}
	if result.PendingWaitingRoom() != nil {
		t.Fatal("no pending room once admitted")
	}

	conflicting := newNode("ack").attr("class", "call").attr("type", "link_join").children(
		newNode("waiting_room").attr("call-id", "CID").attr("call-creator", creator).attr("link-token", "TOKEN").
			attr("media", "audio").attr("enabled", "1").attr("is_admin", "0").attr("transaction-id", "4").build(),
		newNode("group_info").attr("call-id", "CID").attr("call-creator", creator).attr("transaction-id", "5").
			attr("media", "video").attr("connected-limit", "8").build(),
	).build()
	if _, err := ParseCallLinkJoinAck(&conflicting, "TOKEN"); !errors.Is(err, groupParseErr(GroupParseWaitingRoomMediaMismatch)) {
		t.Fatalf("one admitted ACK cannot describe two media modes: %v", err)
	}

	disabled := newNode("ack").attr("class", "call").attr("type", "link_join").children(
		newNode("waiting_room").attr("call-id", "CID").attr("call-creator", creator).attr("link-token", "TOKEN").
			attr("media", "video").attr("enabled", "0").attr("is_admin", "0").build()).build()
	if _, err := ParseCallLinkJoinAck(&disabled, "TOKEN"); err == nil {
		t.Fatal("disabled waiting-only")
	}
	if _, err := ParseCallLinkJoinAck(&waiting, "DIFFERENT-TOKEN"); err == nil {
		t.Fatal("token mismatch")
	}
	if _, err := ParseCallLinkJoinAck(&waiting, ""); !errors.Is(err, groupParseErr(GroupParseEmptyRequestedToken)) {
		t.Fatal("empty requested token")
	}
}

func TestWaitingRoomSnapshotsAreBoundedBeforeRetention(t *testing.T) {
	creator := gjid("100001", 1)
	user := func(index int, state string) waBinary.Node {
		return newNode("user").attr("jid", lid(fmt.Sprintf("200%03d", index))).attr("state", state).build()
	}
	room := func(users []waBinary.Node) waBinary.Node {
		return newNode(ActionWaitingRoomUpdate.String()).attr("call-id", "CID").attr("call-creator", creator).children(
			newNode("waiting_room").attr("call-id", "CID").attr("call-creator", creator).attr("link-token", "TOKEN").
				attr("media", "audio").children(users...).build()).build()
	}
	var users []waBinary.Node
	for i := 0; i <= maxWaitingRoomUsers; i++ {
		users = append(users, user(i, "pending"))
	}
	tooMany := room(users)
	if _, err := ParseWaitingRoomUpdate(&tooMany); !errors.Is(err, groupParseErr(GroupParseWaitingRoomUserLimit)) {
		t.Fatalf("too many: %v", err)
	}
	atLimit := room(users[:maxWaitingRoomUsers])
	if r, err := ParseWaitingRoomUpdate(&atLimit); err != nil || len(r.Users) != maxWaitingRoomUsers {
		t.Fatalf("at limit: %v", err)
	}
	oversized := room([]waBinary.Node{user(1, strings.Repeat("x", maxWaitingRoomRetainedBytes+1))})
	if _, err := ParseWaitingRoomUpdate(&oversized); !errors.Is(err, groupParseErr(GroupParseWaitingRoomByteLimit)) {
		t.Fatalf("oversized: %v", err)
	}
	mismatch := newNode(ActionWaitingRoomUpdate.String()).attr("call-id", "OTHER").attr("call-creator", creator).children(
		newNode("waiting_room").attr("call-id", "CID").attr("call-creator", creator).attr("link-token", "TOKEN").attr("media", "audio").build()).build()
	if _, err := ParseWaitingRoomUpdate(&mismatch); !errors.Is(err, groupParseErr(GroupParseWaitingRoomUpdateMismatch)) {
		t.Fatalf("mismatch: %v", err)
	}
}

func TestWaitingRoomControlAcksRejectWrongTypeAndServerErrors(t *testing.T) {
	ok := newNode("ack").attr("class", "call").attr("type", "waiting_room_toggle").build()
	if ParseWaitingRoomToggleAck(&ok) != nil {
		t.Fatal("toggle ack")
	}
	if ParseWaitingRoomAdmitAck(&ok) == nil {
		t.Fatal("wrong type")
	}
	rejected := newNode("ack").attr("class", "call").attr("type", "waiting_room_deny").attr("error", "403").build()
	err := ParseWaitingRoomDenyAck(&rejected)
	if err == nil || err.Error() != "waiting_room_deny rejected with error 403" {
		t.Fatalf("rejected: %v", err)
	}
}

func TestParticipantControlsRoundTripAndAckPreservesRouting(t *testing.T) {
	creator := gjid("100001", 1)
	target := callJID("CID")
	raised, err := BuildRaiseHand("CID", target, creator, "REQ-1", true)
	if err != nil {
		t.Fatal(err)
	}
	assertAttr(t, mustChild(t, firstChild(t, &raised), "raise_hand"), "raise-hand-state", "1")
	if up, err := ParseRaiseHand(firstChild(t, &raised)); err != nil || !up {
		t.Fatalf("raise hand: %v", err)
	}
	lowered, _ := BuildRaiseHand("CID", target, creator, "REQ-1", false)
	if up, err := ParseRaiseHand(firstChild(t, &lowered)); err != nil || up {
		t.Fatalf("lower hand: %v", err)
	}

	share, err := BuildScreenShare("CID", target, creator, "REQ-2", ScreenShareStarted, u32Ptr(7))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseScreenShare(firstChild(t, &share))
	if err != nil || parsed.State != ScreenShareStarted || parsed.Version != 2 || parsed.ScreenShareID == nil || *parsed.ScreenShareID != 7 {
		t.Fatalf("screen share = %+v, %v", parsed, err)
	}
	overflow := newNode(ActionScreenShare.String()).attr("call-id", "CID").attr("call-creator", creator).
		attr("screenshare_state", "4294967295").attr("version", "2").build()
	if _, err := ParseScreenShare(&overflow); err == nil {
		t.Fatal("overflow")
	}

	from := gjid("100001", 1)
	participant := gjid("100001", 2)
	recipient := gjid("200002", 3)
	original := newNode("call").attr("id", "REQ").attr("from", from).attr("participant", participant).attr("recipient", recipient).build()
	ack := BuildCallControlAck(&original, "screen_share")
	if ack == nil {
		t.Fatal("typed ack")
	}
	assertJID(t, attrJID(t, ack, "to"), from)
	assertJID(t, attrJID(t, ack, "participant"), participant)
	assertJID(t, attrJID(t, ack, "recipient"), recipient)
	assertAttr(t, ack, "type", "screen_share")
	if BuildCallControlAck(&original, "") != nil {
		t.Fatal("empty action type")
	}
}

func TestRaiseHandAndScreenShareThroughCallStanza(t *testing.T) {
	creator := gjid("100001", 1)
	raised, _ := BuildRaiseHand("CID", callJID("CID"), creator, "REQ-1", true)
	stanza := newNode("call").attr("from", creator).attr("id", "S").attr("t", "1").children(*firstChild(t, &raised)).build()
	call := mustParse(t, stanza)
	action, ok := call.Action.(RaiseHandAction)
	if !ok || !action.Raised || action.CallID != "CID" {
		t.Fatalf("raise hand action = %+v", call.Action)
	}
	if call.Action.WireTag() != "user_action" {
		t.Fatal("wire tag")
	}
	share, _ := BuildScreenShare("CID", callJID("CID"), creator, "REQ-2", ScreenShareStopped, nil)
	stanza = newNode("call").attr("from", creator).attr("id", "S").attr("t", "1").children(*firstChild(t, &share)).build()
	ss, ok := mustParse(t, stanza).Action.(ScreenShareAction)
	if !ok || ss.ScreenShare.State != ScreenShareStopped || ss.ScreenShare.ScreenShareID != nil {
		t.Fatal("screen share action")
	}
}
