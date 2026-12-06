package signaling

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/relay"
)

func TestCapturedBlobsReadTheWayWithoutMLowCapabilityWritesThem(t *testing.T) {
	one := u32Ptr(1)
	if got := ReadCapabilityBit(one, CapabilityOffer[:], CapabilityIndexMLowV1); got != CapabilitySet {
		t.Fatalf("a real offer announces MLow: %v", got)
	}
	if got := ReadCapabilityBit(one, CapabilityStandardOpusOffer[:], CapabilityIndexMLowV1); got != CapabilityClear {
		t.Fatalf("clearing the bit must be observable by the same reader: %v", got)
	}
	for _, blob := range [][7]byte{CapabilityPreaccept, CapabilityVideoOffer} {
		if got := ReadCapabilityBit(one, blob[:], CapabilityIndexMLowV1); got != CapabilitySet {
			t.Fatalf("blob %x: %v", blob, got)
		}
	}
	for _, blob := range [][7]byte{CapabilityStandardOpusPreaccept, CapabilityStandardOpusVideoOffer} {
		if got := ReadCapabilityBit(one, blob[:], CapabilityIndexMLowV1); got != CapabilityClear {
			t.Fatalf("blob %x: %v", blob, got)
		}
	}
}

func TestTheIndexAndTheHandWrittenMaskAgree(t *testing.T) {
	blob := CapabilityOffer
	blob[5] &= 0x7f
	if blob != CapabilityStandardOpusOffer {
		t.Fatalf("mask mismatch: %x vs %x", blob, CapabilityStandardOpusOffer)
	}
	if int(CapabilityIndexMLowV1/8)+capabilityHeaderLen != 5 {
		t.Fatal("byte index")
	}
	if uint8(1)<<(CapabilityIndexMLowV1%8) != 0x80 {
		t.Fatal("bit")
	}
}

func TestAnAbsentBlobIsUnknownAndAnUnreadableOneIsClear(t *testing.T) {
	if got := ReadCapabilityBit(u32Ptr(1), nil, CapabilityIndexMLowV1); got != CapabilityClear {
		t.Fatalf("an empty blob is an unreadable one, not an absent one: %v", got)
	}
	if got := ReadCapabilityBit(nil, CapabilityOffer[:], CapabilityIndexMLowV1); got != CapabilityClear {
		t.Fatalf("an unparseable ver falls back to a capability that answers false: %v", got)
	}
	if got := ReadCapabilityBit(u32Ptr(0), CapabilityOffer[:], CapabilityIndexMLowV1); got != CapabilityClear {
		t.Fatalf("a version below the index's own answers false: %v", got)
	}
}

func TestATruncatedOrShortMaskReadsClearRatherThanPanicking(t *testing.T) {
	one := u32Ptr(1)
	for _, blob := range [][]byte{{0x01, 0x05}, {0x01, 0x40, 0xff}, {0x01}, CapabilityOffer[:6]} {
		if got := ReadCapabilityBit(one, blob, CapabilityIndexMLowV1); got != CapabilityClear {
			t.Fatalf("blob %x: %v", blob, got)
		}
	}
}

func TestAnIndexPastTheReadableSpaceAliasesTheWayTheClientDoes(t *testing.T) {
	blob := []byte{0x01, 0x05, 0x01, 0x00, 0x00, 0x00, 0x00}
	if ReadCapabilityBit(u32Ptr(1), blob, 0) != CapabilitySet {
		t.Fatal("index 0")
	}
	if ReadCapabilityBit(u32Ptr(1), blob, 256) != CapabilitySet {
		t.Fatal("index 256 aliases onto 0")
	}
}

func TestTheMutualAndOnlyDropsMLowOnAnExplicitClear(t *testing.T) {
	if !MLowAfterPeerCapability(true, CapabilitySet) {
		t.Fatal("set")
	}
	if !MLowAfterPeerCapability(true, CapabilityUnknown) {
		t.Fatal("a peer that announced nothing does not reset anything")
	}
	if MLowAfterPeerCapability(true, CapabilityClear) {
		t.Fatal("clear")
	}
	if MLowAfterPeerCapability(false, CapabilitySet) {
		t.Fatal("the local setting is the other half of the AND")
	}
}

func TestAPeerOutsideTheMLowRolloutSelectsStandardOpus(t *testing.T) {
	peer := ReadCapabilityBit(u32Ptr(1), CapabilityStandardOpusOffer[:], CapabilityIndexMLowV1)
	if MLowAfterPeerCapability(true, peer) {
		t.Fatal("standard opus peer must disable MLow")
	}
}

func TestABlobWhoseEmbeddedVersionIsWrongReadsAsNothing(t *testing.T) {
	var mask [4]byte
	mask[CapabilityIndexMLowV1/8] = 1 << (CapabilityIndexMLowV1 % 8)
	good := append([]byte{1, 4}, mask[:]...)
	if ReadCapabilityBit(u32Ptr(1), good, CapabilityIndexMLowV1) != CapabilitySet {
		t.Fatal("the version the header declares is the one this package writes")
	}
	for _, wrong := range []byte{0, 2, 255} {
		blob := append([]byte{wrong, 4}, mask[:]...)
		if ReadCapabilityBit(u32Ptr(1), blob, CapabilityIndexMLowV1) != CapabilityClear {
			t.Fatalf("embedded version %d must reset", wrong)
		}
	}
}

func TestCallParseErrorsExposeConcreteCauses(t *testing.T) {
	err := error(&CallParseError{Kind: CallParseMissingAudioEncoding, Err: missingAttr("enc")})
	var attrErr *AttrError
	if !errors.As(err, &attrErr) {
		t.Fatal("source must be an attribute error")
	}
	group := error(&CallParseError{Kind: CallParseGroup, Err: groupParseErr(GroupParseMissingEnc)})
	var groupErr *GroupCallParseError
	if !errors.As(group, &groupErr) || groupErr.Kind != GroupParseMissingEnc {
		t.Fatal("source must be a group parse error")
	}
	if group.Error() != "enc_rekey is missing enc" {
		t.Fatalf("message = %q", group.Error())
	}
}

func fakeCallerLID() types.JID { return lid("111111111111111") }

func fakeCallerPN() types.JID { return pn("15555550100") }

func baseCallBuilder() *nodeBuilder {
	return newNode("call").
		attr("from", fakeCallerLID()).
		attr("id", "STANZA-ID-0001").
		attr("version", "2.25.37.76").
		attr("platform", "android").
		attr("notify", "Test Caller").
		attr("t", "1766847151").
		attr("e", "0")
}

func offerBuilderBase() *nodeBuilder {
	return newNode("offer").attr("call-creator", fakeCallerLID()).attr("call-id", "CALL-ID-0001")
}

func mustParse(t *testing.T, n waBinary.Node) *IncomingCall {
	t.Helper()
	call, err := ParseCallStanza(&n)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if call == nil {
		t.Fatal("expected a recognized call")
	}
	return call
}

func parsedPeerCapability(t *testing.T, version *string) *GroupCallDevice {
	t.Helper()
	capability := newNode("capability").bytes(CapabilityOffer[:])
	if version != nil {
		capability.attr("ver", *version)
	}
	node := baseCallBuilder().children(offerBuilderBase().children(
		newNode("audio").attr("enc", "opus").attr("rate", "16000").build(),
		newNode("enc").attr("v", "2").attr("type", "pkmsg").bytes([]byte{1, 2, 3, 4}).build(),
		capability.build(),
	).build()).build()
	media := mustParse(t, node).Media()
	if media == nil {
		t.Fatal("media offer")
	}
	return media.PeerDevice
}

func TestAPresentCapabilitySurvivesAnUnreadableVersion(t *testing.T) {
	d := parsedPeerCapability(t, strPtr("7"))
	if d == nil || d.CapabilityVersion == nil || *d.CapabilityVersion != 7 {
		t.Fatal("ver 7 must parse")
	}
	for _, unreadable := range []*string{nil, strPtr("invalid"), strPtr("4294967296")} {
		device := parsedPeerCapability(t, unreadable)
		if device == nil {
			t.Fatal("a present node keeps its device")
		}
		if device.CapabilityVersion != nil {
			t.Fatalf("ver %v is not readable", unreadable)
		}
		if ReadCapabilityBit(device.CapabilityVersion, device.Capability, CapabilityIndexMLowV1) != CapabilityClear {
			t.Fatal("an unreadable blob must reset")
		}
	}
}

func TestOfferCapturesEncAndRelayForMedia(t *testing.T) {
	relayNode := newNode("relay").children(
		newNode("warp_mi_tag_len").bytes([]byte("4")).build(),
		newNode("token").attr("id", "0").bytes([]byte{0xaa, 0xbb}).build(),
		newNode("te2").attr("relay_id", "1").attr("relay_name", "gru1c02").attr("token_id", "0").attr("auth_token_id", "1").
			bytes([]byte{157, 240, 226, 133, 0x0d, 0x96}).build(),
	).build()
	node := baseCallBuilder().children(
		offerBuilderBase().children(
			newNode("enc").attr("v", "2").attr("type", "pkmsg").bytes([]byte{1, 2, 3, 4}).build(),
			newNode("capability").attr("ver", "1").bytes(CapabilityOffer[:]).build(),
			newNode("metadata").attr("peer_abtest_bucket", "video_interop_holdout").attr("peer_abtest_bucket_id_list", "110001,110002").build(),
		).build(),
		relayNode,
	).build()
	call := mustParse(t, node)
	media := call.Media()
	if media == nil {
		t.Fatal("offer with <enc> must capture media")
	}
	enc := media.EncFor(nil)
	if enc == nil {
		t.Fatal("a bare <enc> is addressed to us")
	}
	if enc.EncType != "pkmsg" || enc.Version != 2 || !bytes.Equal(enc.Ciphertext, []byte{1, 2, 3, 4}) {
		t.Fatalf("enc = %+v", enc)
	}
	if media.PeerABTestBucket == nil || *media.PeerABTestBucket != "video_interop_holdout" {
		t.Fatal("bucket")
	}
	if media.PeerABTestBucketIDList == nil || *media.PeerABTestBucketIDList != "110001,110002" {
		t.Fatal("bucket ids")
	}
	pd := media.PeerDevice
	if pd == nil {
		t.Fatal("active peer capability")
	}
	assertJID(t, pd.JID, fakeCallerLID())
	if pd.CapabilityVersion == nil || *pd.CapabilityVersion != 1 || !bytes.Equal(pd.Capability, CapabilityOffer[:]) {
		t.Fatalf("peer device = %+v", pd)
	}
	rd := media.Relay
	if rd == nil {
		t.Fatal("the <relay> must be parsed")
	}
	if rd.WarpMITagLen == nil || *rd.WarpMITagLen != 4 {
		t.Fatal("warp mi tag len")
	}
	if !bytes.Equal(rd.RelayTokens[0], []byte{0xaa, 0xbb}) {
		t.Fatal("relay token")
	}
	if rd.Endpoints[0].RelayName != "gru1c02" {
		t.Fatal("relay name")
	}
}

func TestPeerCapabilityBindsToTheRoutedParticipant(t *testing.T) {
	participant := lidDevice("111111111111111", 3)
	node := baseCallBuilder().attr("participant", participant).children(offerBuilderBase().children(
		newNode("enc").attr("v", "2").attr("type", "pkmsg").bytes([]byte{1, 2, 3, 4}).build(),
		newNode("capability").attr("ver", "1").bytes(CapabilityOffer[:]).build(),
	).build()).build()
	media := mustParse(t, node).Media()
	if media == nil || media.PeerDevice == nil {
		t.Fatal("peer capability")
	}
	assertJID(t, media.PeerDevice.JID, participant)
}

func TestOfferWithoutEncHasNoMedia(t *testing.T) {
	node := baseCallBuilder().children(offerBuilderBase().children(
		newNode("audio").attr("enc", "opus").attr("rate", "16000").build(),
	).build()).build()
	if mustParse(t, node).Media() != nil {
		t.Fatal("no media expected")
	}
}

func TestOfferMultiDeviceSelectsEncForOurDevice(t *testing.T) {
	dev1 := mustJID(t, "111111111111111:3@lid")
	dev2 := mustJID(t, "111111111111111:7@lid")
	to1 := newNode("to").attr("jid", dev1).children(newNode("enc").attr("v", "2").attr("type", "pkmsg").bytes([]byte{0xA1}).build()).build()
	to2 := newNode("to").attr("jid", dev2).children(newNode("enc").attr("v", "2").attr("type", "msg").bytes([]byte{0xB2}).build()).build()
	node := baseCallBuilder().children(offerBuilderBase().children(newNode("destination").children(to1, to2).build()).build()).build()
	media := mustParse(t, node).Media()
	if media == nil {
		t.Fatal("multi-device offer captures media")
	}
	if e := media.EncFor(&dev2); e == nil || !bytes.Equal(e.Ciphertext, []byte{0xB2}) || e.EncType != "msg" {
		t.Fatal("dev2")
	}
	if e := media.EncFor(&dev1); e == nil || !bytes.Equal(e.Ciphertext, []byte{0xA1}) {
		t.Fatal("dev1")
	}
	other := mustJID(t, "222222222222222:1@lid")
	if media.EncFor(&other) != nil {
		t.Fatal("a device not listed gets nothing")
	}
}

func TestOfferToJIDMatchesOurOwnJIDFieldForField(t *testing.T) {
	wireTo := types.JID{User: "111111111111111", Server: types.HiddenUserServer, Device: 7}
	to := newNode("to").attr("jid", wireTo).children(newNode("enc").attr("v", "2").attr("type", "msg").bytes([]byte{0xB2}).build()).build()
	node := baseCallBuilder().children(offerBuilderBase().children(newNode("destination").children(to).build()).build()).build()
	data, err := waBinary.Marshal(node)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := waBinary.Unmarshal(data[1:])
	if err != nil {
		t.Fatal(err)
	}
	call, err := ParseCallStanza(decoded)
	if err != nil || call == nil {
		t.Fatalf("parse decoded: %v", err)
	}
	media := call.Media()
	if media == nil || media.Encs[0].To == nil {
		t.Fatal("<to jid> survives decode")
	}
	fromText := mustJID(t, "111111111111111:7@lid")
	assertJID(t, *media.Encs[0].To, fromText)
	if e := media.EncFor(&fromText); e == nil || !bytes.Equal(e.Ciphertext, []byte{0xB2}) {
		t.Fatal("callKey for our device")
	}
}

func rekeyCallNode(timestamp *string) waBinary.Node {
	call := newNode("call").attr("from", fakeCallerLID()).attr("id", "REKEY-STANZA")
	if timestamp != nil {
		call.attr("t", *timestamp)
	}
	return call.children(newNode("enc_rekey").attr("call-id", "CID").attr("call-creator", fakeCallerLID()).attr("transaction-id", "9").children(
		newNode("encopt").attr("keygen", "2").build(),
		newNode("enc").attr("type", "msg").attr("v", "2").bytes([]byte{1, 2, 3}).build(),
	).build()).build()
}

func TestEncRekeyWithoutTimestampReachesActionParser(t *testing.T) {
	call := mustParse(t, rekeyCallNode(nil))
	if call.Timestamp != nil {
		t.Fatal("timestamp must be absent")
	}
	raw, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["timestamp"]; ok {
		t.Fatal("timestamp must be omitted")
	}
	action, ok := call.Action.(EncRekeyAction)
	if !ok {
		t.Fatalf("expected enc_rekey, got %T", call.Action)
	}
	if action.Rekey.TransactionID != 9 || !bytes.Equal(action.Rekey.Ciphertext, []byte{1, 2, 3}) {
		t.Fatalf("rekey = %+v", action.Rekey)
	}
}

func TestRekeyTimestampPreservesValidValuesAndRejectsInvalidValues(t *testing.T) {
	for _, ts := range []string{"0", "-1", "1766847151"} {
		call := mustParse(t, rekeyCallNode(&ts))
		want, _ := strconv.ParseInt(ts, 10, 64)
		if call.Timestamp.Unix() != want {
			t.Fatalf("ts %s: %d", ts, call.Timestamp.Unix())
		}
		raw, _ := json.Marshal(call)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if m["timestamp"] != float64(want) {
			t.Fatalf("serialized timestamp %v", m["timestamp"])
		}
	}
	for _, ts := range []string{"", "garbage", "1.5", "123junk", "9223372036854775808", "9223372036854775807"} {
		n := rekeyCallNode(&ts)
		if _, err := ParseCallStanza(&n); err == nil {
			t.Fatalf("t=%q must fail", ts)
		}
	}
}

func TestOtherCallActionsStillRequireTimestamp(t *testing.T) {
	for _, tag := range []string{"offer", "offer_notice", "preaccept", "accept", "reject", "terminate", "transport",
		"relaylatency", "video", "group_update", "waiting_room_update", "user_action", "screen_share"} {
		node := newNode("call").attr("from", fakeCallerLID()).children(newNode(tag).build()).build()
		_, err := ParseCallStanza(&node)
		var pe *CallParseError
		if !errors.As(err, &pe) || pe.Kind != CallParseMissingTimestamp {
			t.Fatalf("%s: %v", tag, err)
		}
		if !strings.Contains(err.Error(), "missing 't'") {
			t.Fatalf("%s: %v", tag, err)
		}
	}
	unknown := newNode("call").children(newNode("future_action").build()).build()
	if call, err := ParseCallStanza(&unknown); err != nil || call != nil {
		t.Fatal("unknown action must be ignored")
	}
}

func TestOfferAudioOnly(t *testing.T) {
	node := baseCallBuilder().children(offerBuilderBase().
		attr("caller_pn", fakeCallerPN()).
		attr("device_class", "2016").
		attr("joinable", "1").
		attr("caller_country_code", "BR").
		children(
			newNode("audio").attr("enc", "opus").attr("rate", "16000").build(),
			newNode("audio").attr("enc", "opus").attr("rate", "8000").build(),
		).build()).build()
	call := mustParse(t, node)
	if call.StanzaID != "STANZA-ID-0001" {
		t.Fatal("stanza id")
	}
	assertJID(t, call.From, fakeCallerLID())
	if call.Timestamp.Unix() != 1766847151 || call.Offline {
		t.Fatal("timestamp/offline")
	}
	if call.Notify == nil || *call.Notify != "Test Caller" || call.Platform == nil || *call.Platform != "android" {
		t.Fatal("notify/platform")
	}
	offer, ok := call.Action.(OfferAction)
	if !ok {
		t.Fatalf("expected Offer, got %T", call.Action)
	}
	if offer.CallID != "CALL-ID-0001" || call.VideoOrientation != nil {
		t.Fatal("call id / orientation")
	}
	assertJID(t, offer.CallCreator, fakeCallerLID())
	if offer.CallerPN == nil || !jidEqual(*offer.CallerPN, fakeCallerPN()) {
		t.Fatal("caller pn")
	}
	if *offer.CallerCountryCode != "BR" || *offer.DeviceClass != "2016" || !offer.Joinable || offer.IsVideo {
		t.Fatal("offer attrs")
	}
	if len(offer.Audio) != 2 || offer.Audio[0].Enc != "opus" || offer.Audio[0].Rate != 16000 || offer.Audio[1].Rate != 8000 {
		t.Fatalf("audio = %+v", offer.Audio)
	}
	if offer.GroupJID != nil {
		t.Fatal("group jid")
	}
}

func TestOfferVideo(t *testing.T) {
	node := baseCallBuilder().children(offerBuilderBase().children(
		newNode("audio").attr("enc", "opus").attr("rate", "16000").build(),
		newNode("video").build(),
	).build()).build()
	offer := mustParse(t, node).Action.(OfferAction)
	if !offer.IsVideo || len(offer.Audio) != 1 {
		t.Fatal("video offer")
	}
}

func TestOfferMinimumAttrs(t *testing.T) {
	node := newNode("call").attr("from", fakeCallerLID()).attr("id", "STANZA-ID-0001").attr("t", "1766847151").
		children(offerBuilderBase().build()).build()
	call := mustParse(t, node)
	if call.Notify != nil || call.Platform != nil || call.Version != nil {
		t.Fatal("optional attrs must be absent")
	}
	offer := call.Action.(OfferAction)
	if offer.CallerPN != nil || offer.CallerCountryCode != nil || offer.DeviceClass != nil || offer.Joinable || offer.IsVideo || len(offer.Audio) != 0 {
		t.Fatalf("offer = %+v", offer)
	}
}

func TestOfferWithGroupJID(t *testing.T) {
	groupJID := types.JID{User: "123456789", Server: types.GroupServer}
	node := baseCallBuilder().children(offerBuilderBase().attr("group-jid", groupJID).children(
		newNode("audio").attr("enc", "opus").attr("rate", "16000").build(),
	).build()).build()
	offer := mustParse(t, node).Action.(OfferAction)
	if offer.GroupJID == nil || !jidEqual(*offer.GroupJID, groupJID) {
		t.Fatal("group jid")
	}
}

func TestOfferNoticeGroupAudioCall(t *testing.T) {
	node := newNode("call").attr("from", fakeCallerLID()).attr("id", "STANZA-ID-GROUP").attr("t", "1766847151").
		children(newNode("offer_notice").attr("call-creator", fakeCallerLID()).attr("call-id", "GROUP-CALL-ID").
			attr("media", "audio").attr("type", "group").build()).build()
	notice := mustParse(t, node).Action.(OfferNoticeAction)
	if notice.CallID != "GROUP-CALL-ID" || notice.IsVideo || !notice.IsGroup {
		t.Fatalf("notice = %+v", notice)
	}
	assertJID(t, notice.CallCreator, fakeCallerLID())
}

func TestOfferNoticeVideoFlag(t *testing.T) {
	node := newNode("call").attr("from", fakeCallerLID()).attr("id", "STANZA-ID-GROUP").attr("t", "1766847151").
		children(newNode("offer_notice").attr("call-creator", fakeCallerLID()).attr("call-id", "GROUP-CALL-ID").
			attr("media", "video").attr("type", "group").build()).build()
	notice := mustParse(t, node).Action.(OfferNoticeAction)
	if !notice.IsVideo || !notice.IsGroup {
		t.Fatal("flags")
	}
}

func TestPreacceptAcceptRejectVariants(t *testing.T) {
	for _, tag := range []string{"preaccept", "accept", "reject"} {
		node := baseCallBuilder().children(newNode(tag).attr("call-creator", fakeCallerLID()).attr("call-id", "CID").build()).build()
		call := mustParse(t, node)
		if call.Action.Identity().CallID != "CID" {
			t.Fatal("call id")
		}
		var name string
		switch call.Action.(type) {
		case PreAcceptAction:
			name = "preaccept"
		case AcceptAction:
			name = "accept"
		case RejectAction:
			name = "reject"
		}
		if name != tag {
			t.Fatalf("%s parsed as %T", tag, call.Action)
		}
	}
}

func TestPreacceptAndAcceptPreserveAudioSelection(t *testing.T) {
	for _, tag := range []string{"preaccept", "accept"} {
		node := baseCallBuilder().children(newNode(tag).attr("call-creator", fakeCallerLID()).attr("call-id", "CID").
			children(audioOpus("8000")).build()).build()
		var audio []CallAudioCodec
		switch a := mustParse(t, node).Action.(type) {
		case PreAcceptAction:
			audio = a.Audio
		case AcceptAction:
			audio = a.Audio
		default:
			t.Fatalf("unexpected %T", a)
		}
		if len(audio) != 1 || audio[0] != (CallAudioCodec{Enc: "opus", Rate: 8000}) {
			t.Fatalf("audio = %+v", audio)
		}
	}
}

func TestTerminateWithDuration(t *testing.T) {
	node := baseCallBuilder().children(newNode("terminate").attr("call-creator", fakeCallerLID()).attr("call-id", "CID").
		attr("reason", "timeout").attr("duration", "3670").attr("audio_duration", "3670").build()).build()
	term := mustParse(t, node).Action.(TerminateAction)
	if *term.Reason != "timeout" || *term.Duration != 3670 || *term.AudioDuration != 3670 {
		t.Fatalf("terminate = %+v", term)
	}
}

func TestRejectPreservesABusyReason(t *testing.T) {
	node := baseCallBuilder().children(newNode("reject").attr("call-creator", fakeCallerLID()).attr("call-id", "CID").
		attr("count", "0").attr("reason", RejectReasonBusy).build()).build()
	reject := mustParse(t, node).Action.(RejectAction)
	if reject.Reason == nil || *reject.Reason != RejectReasonBusy {
		t.Fatal("busy")
	}
}

func TestRejectPreservesAnEncReason(t *testing.T) {
	node := baseCallBuilder().children(newNode("reject").attr("call-creator", fakeCallerLID()).attr("call-id", "CID").
		attr("count", "0").attr("reason", "enc").children(newNode("registration").bytes([]byte{0x12, 0x34, 0x56, 0x78}).build()).build()).build()
	reject := mustParse(t, node).Action.(RejectAction)
	if reject.Reason == nil || *reject.Reason != RejectReasonEnc {
		t.Fatal("enc")
	}
}

func TestRejectWithoutAReasonParsesAsNone(t *testing.T) {
	node := baseCallBuilder().children(newNode("reject").attr("call-creator", fakeCallerLID()).attr("call-id", "CID").build()).build()
	if mustParse(t, node).Action.(RejectAction).Reason != nil {
		t.Fatal("reason must be absent")
	}
}

func TestTransportAndRelayLatencyAreParsedNotDropped(t *testing.T) {
	transport := baseCallBuilder().children(newNode("transport").attr("call-creator", fakeCallerLID()).attr("call-id", "CID").
		attr("p2p-cand-round", "1").attr("transport-message-type", "3").children(newNode("net").attr("medium", "2").build()).build()).build()
	tr := mustParse(t, transport).Action.(TransportAction)
	if tr.CallID != "CID" || *tr.P2PCandRound != "1" || *tr.TransportMessageType != "3" {
		t.Fatalf("transport = %+v", tr)
	}
	rl := baseCallBuilder().children(newNode("relaylatency").attr("call-creator", fakeCallerLID()).attr("call-id", "CID").build()).build()
	if _, ok := mustParse(t, rl).Action.(RelayLatencyAction); !ok {
		t.Fatal("relaylatency")
	}
}

func latencyEntriesEqual(a, b []relay.LatencyEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Kind != b[i].Kind || a[i].Latency != b[i].Latency || !bytes.Equal(a[i].Address, b[i].Address) {
			return false
		}
		if (a[i].RelayName == nil) != (b[i].RelayName == nil) || (a[i].RelayName != nil && *a[i].RelayName != *b[i].RelayName) {
			return false
		}
	}
	return true
}

func TestRelayLatencyReportSurvivesDispatchAndTypedSerialization(t *testing.T) {
	var entries []relay.LatencyEntry
	var children []waBinary.Node
	for _, c := range []struct {
		name string
		kind relay.LatencyKind
		raw  uint32
	}{
		{"normal-a", relay.LatencyNormal, 33_554_468},
		{"normal-b", relay.LatencyNormal, 33_554_485},
		{"peer-only", relay.LatencyXpop, 33_554_688},
	} {
		for _, address := range [][]byte{{192, 0, 2, 1, 13, 150}, make([]byte, 18)} {
			children = append(children, newNode("te").attr("relay_name", c.name).attr(c.kind.String(), strconv.FormatUint(uint64(c.raw), 10)).bytes(address).build())
			entries = append(entries, relay.LatencyEntry{Kind: c.kind, Latency: relay.PackedLatency(c.raw), RelayName: strPtr(c.name), Address: cloneBytes(address)})
		}
	}
	node := baseCallBuilder().children(newNode("relaylatency").attr("call-creator", fakeCallerLID()).attr("call-id", "CID").children(children...).build()).build()
	call := mustParse(t, node)
	if _, ok := call.Action.(RelayLatencyAction); !ok {
		t.Fatal("relaylatency")
	}
	if call.RelayLatency == nil || !latencyEntriesEqual(call.RelayLatency.Entries, entries) {
		t.Fatal("entries")
	}
	raw, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if m["relay_latency"].(map[string]any)["entries"].([]any)[4].(map[string]any)["kind"] != "xlatency" {
		t.Fatal("serialized kind")
	}
	peer := lid("2")
	creator := lid("1")
	report, err := BuildRelayLatencyReport(&RelayLatencyReportParams{CallID: "CID", To: peer, CallCreator: creator, Entries: entries})
	if err != nil {
		t.Fatal(err)
	}
	if got := ParseRelayLatencyEntries(mustChild(t, &report, "relaylatency")); !latencyEntriesEqual(got, entries) {
		t.Fatal("round trip")
	}
	invalid := entries[0]
	invalid.Address = make([]byte, 7)
	if _, err := BuildRelayLatencyReport(&RelayLatencyReportParams{CallID: "CID", To: peer, CallCreator: creator, Entries: []relay.LatencyEntry{invalid}}); !errors.Is(err, ErrInvalidRelayLatencyAddressLength) {
		t.Fatalf("invalid address: %v", err)
	}
	tooMany := make([]relay.LatencyEntry, 9)
	for i := range tooMany {
		tooMany[i] = entries[0]
	}
	if _, err := BuildRelayLatencyReport(&RelayLatencyReportParams{CallID: "CID", To: peer, CallCreator: creator, Entries: tooMany}); !errors.Is(err, ErrTooManyRelayLatencyEntries) {
		t.Fatalf("too many: %v", err)
	}
	signed := relay.LatencyEntry{Kind: relay.LatencyXpop, Latency: relay.PackedLatency(0xffffffff), RelayName: strPtr("synthetic"), Address: make([]byte, 6)}
	signedReport, err := BuildRelayLatencyReport(&RelayLatencyReportParams{CallID: "CID", To: peer, CallCreator: creator, Entries: []relay.LatencyEntry{signed}})
	if err != nil {
		t.Fatal(err)
	}
	te := mustChild(t, mustChild(t, &signedReport, "relaylatency"), "te")
	assertAttr(t, te, "xlatency", "-1")
	if got := ParseRelayLatencyEntries(mustChild(t, &signedReport, "relaylatency")); !latencyEntriesEqual(got, []relay.LatencyEntry{signed}) {
		t.Fatal("signed round trip")
	}
	empty := baseCallBuilder().children(newNode("relaylatency").attr("call-creator", fakeCallerLID()).attr("call-id", "CID").build()).build()
	emptyCall := mustParse(t, empty)
	if emptyCall.RelayLatency != nil {
		t.Fatal("empty report must be absent")
	}
	raw, _ = json.Marshal(emptyCall)
	m = nil
	_ = json.Unmarshal(raw, &m)
	if _, ok := m["relay_latency"]; ok {
		t.Fatal("relay_latency must be omitted")
	}
}

func TestIdlessCallStanzaParses(t *testing.T) {
	node := newNode("call").attr("from", fakeCallerLID()).attr("t", "1766847151").children(
		newNode("transport").attr("call-creator", fakeCallerLID()).attr("call-id", "CID").children(newNode("net").attr("medium", "2").build()).build(),
	).build()
	call := mustParse(t, node)
	if call.StanzaID != "" {
		t.Fatal("stanza id must default to empty")
	}
	if _, ok := call.Action.(TransportAction); !ok {
		t.Fatal("transport")
	}
}

func TestMalformedCallCreatorErrors(t *testing.T) {
	for _, tag := range []string{"transport", "relaylatency"} {
		node := baseCallBuilder().children(newNode(tag).attr("call-creator", "@@not-a-jid@@").attr("call-id", "CID").build()).build()
		if _, err := ParseCallStanza(&node); err == nil {
			t.Fatalf("%s must fail", tag)
		}
	}
}

func TestUnknownActionReturnsNone(t *testing.T) {
	node := baseCallBuilder().children(newNode("surprise").build()).build()
	if call, err := ParseCallStanza(&node); err != nil || call != nil {
		t.Fatal("unknown action")
	}
	short := newNode("call").attr("from", fakeCallerLID()).attr("id", "S").children(newNode("surprise").build()).build()
	if call, err := ParseCallStanza(&short); err != nil || call != nil {
		t.Fatal("unknown action short-circuits before attr validation")
	}
}

func TestMalformedAudioErrors(t *testing.T) {
	for _, audio := range []waBinary.Node{
		newNode("audio").attr("rate", "16000").build(),
		newNode("audio").attr("enc", "opus").build(),
		newNode("audio").attr("enc", "opus").attr("rate", "4294967296").build(),
	} {
		node := baseCallBuilder().children(offerBuilderBase().children(audio).build()).build()
		if _, err := ParseCallStanza(&node); err == nil {
			t.Fatalf("audio %v must fail", audio.Attrs)
		}
	}
	node := newNode("call").attr("from", fakeCallerLID()).attr("id", "STANZA-ID-0001").children(offerBuilderBase().build()).build()
	if _, err := ParseCallStanza(&node); err == nil {
		t.Fatal("missing t must fail")
	}
}

func TestOfflineDeliveryFlag(t *testing.T) {
	offline := newNode("call").attr("from", fakeCallerLID()).attr("id", "S").attr("t", "1766847151").attr("offline", "1").
		children(offerBuilderBase().build()).build()
	if !mustParse(t, offline).Offline {
		t.Fatal("offline")
	}
	online := newNode("call").attr("from", fakeCallerLID()).attr("id", "S").attr("t", "1766847151").attr("e", "1766847151").
		children(offerBuilderBase().build()).build()
	if mustParse(t, online).Offline {
		t.Fatal("e is not offline")
	}
}

func TestBuildOfferAckReceiptMatchesWAWebShape(t *testing.T) {
	call := mustParse(t, baseCallBuilder().children(offerBuilderBase().build()).build())
	own := lidDevice("222222222222222", 42)
	receipt := BuildOfferAckReceipt(call, &own)
	if receipt == nil || receipt.Tag != "receipt" {
		t.Fatal("receipt")
	}
	assertAttr(t, receipt, "to", jidString(fakeCallerLID()))
	assertAttr(t, receipt, "id", "STANZA-ID-0001")
	assertAttr(t, receipt, "from", jidString(own))
	offer := mustChild(t, receipt, "offer")
	assertAttr(t, offer, "call-id", "CALL-ID-0001")
	assertAttr(t, offer, "call-creator", jidString(fakeCallerLID()))
	if len(receipt.Attrs) != 3 || len(offer.Attrs) != 2 {
		t.Fatal("unexpected attributes")
	}
}

func TestBuildOfferAckReceiptReturnsNoneForNonOffer(t *testing.T) {
	call := mustParse(t, baseCallBuilder().children(newNode("reject").attr("call-creator", fakeCallerLID()).attr("call-id", "X").build()).build())
	if BuildOfferAckReceipt(call, nil) != nil {
		t.Fatal("non-offer")
	}
}

func TestBuildOfferAckReceiptOmitsFromWhenOwnADMissing(t *testing.T) {
	call := mustParse(t, baseCallBuilder().children(offerBuilderBase().build()).build())
	assertNoAttr(t, BuildOfferAckReceipt(call, nil), "from")
}

func TestAudioVoipSettingsSelectNativeOpus(t *testing.T) {
	for _, c := range []struct {
		enable bool
		want   string
	}{{false, "false"}, {true, "true"}} {
		var settings map[string]map[string]string
		if err := json.Unmarshal(StandardOpusVoipSettings(c.enable), &settings); err != nil {
			t.Fatal(err)
		}
		if settings["encode"]["use_mlow_codec_v1"] != "false" || settings["options"]["enable_48khz_rtp_clock"] != c.want {
			t.Fatalf("settings = %v", settings)
		}
	}
}

func peerJID() types.JID { return lid("111111111111111") }

func creatorJID() types.JID { return lidDevice("222222222222222", 19) }

func TestNativeOpusAcceptCarriesDirectionalSettings(t *testing.T) {
	settings := StandardOpusVoipSettings(false)
	accept := BuildAccept(&AcceptParams{
		CallID: "CID", To: peerJID(), ID: "ACCEPT-ID", CallCreator: creatorJID(), AudioRates: []string{"16000"},
		VoipSettings: settings, Capability: CapabilityStandardOpusOffer[:],
	})
	assertTags(t, actionTags(t, accept), "audio", "net", "encopt", "capability", "voip_settings")
	action := firstChild(t, &accept)
	assertContent(t, mustChild(t, action, "capability"), CapabilityStandardOpusOffer[:])
	vs := mustChild(t, action, "voip_settings")
	assertAttr(t, vs, "uncompressed", "1")
	assertContent(t, vs, settings)
}

func TestOfferChildOrderIsLoadBearing(t *testing.T) {
	dk := OfferDeviceKey{DeviceJID: peerJID(), Ciphertext: []byte{1, 2, 3}, EncType: "pkmsg"}
	call := BuildOffer(&OfferParams{
		CallID: "CID", To: peerJID(), CallCreator: creatorJID(), DeviceKeys: []OfferDeviceKey{dk},
		PrivacyToken: []byte{0xaa, 0xbb}, Capability: CapabilityOffer[:], DeviceIdentity: []byte{0xcc},
		ID: strPtr("OFFER-STANZA-ID"), AudioRates: DefaultAudioRates,
	})
	assertTags(t, actionTags(t, call), "privacy", "audio", "audio", "net", "capability", "enc", "encopt", "device-identity")
	if call.Tag != "call" {
		t.Fatal("tag")
	}
	assertAttr(t, &call, "id", "OFFER-STANZA-ID")
	assertJID(t, attrJID(t, &call, "to"), peerJID())
	offer := firstChild(t, &call)
	if offer.Tag != "offer" {
		t.Fatal("offer tag")
	}
	assertAttr(t, offer, "call-id", "CID")
	assertJID(t, attrJID(t, offer, "call-creator"), creatorJID())
	children := nodeChildren(offer)
	assertContent(t, &children[0], []byte{0xaa, 0xbb})
	assertAttr(t, &children[1], "rate", "8000")
	assertAttr(t, &children[1], "enc", "opus")
	assertAttr(t, &children[2], "rate", "16000")
	assertAttr(t, &children[3], "medium", "3")
	assertAttr(t, &children[4], "ver", "1")
	assertContent(t, &children[4], CapabilityOffer[:])
	enc := &children[5]
	assertAttr(t, enc, "v", "2")
	assertAttr(t, enc, "type", "pkmsg")
	assertAttr(t, enc, "count", "0")
	assertContent(t, enc, []byte{1, 2, 3})
	assertAttr(t, &children[6], "keygen", "2")
	assertContent(t, &children[7], []byte{0xcc})
}

func TestOfferMultiDeviceUsesDestination(t *testing.T) {
	keys := []OfferDeviceKey{
		{DeviceJID: peerJID(), Ciphertext: []byte{1}, EncType: "pkmsg"},
		{DeviceJID: creatorJID(), Ciphertext: []byte{2}, EncType: "msg"},
	}
	call := BuildOffer(&OfferParams{CallID: "CID", To: peerJID(), CallCreator: creatorJID(), DeviceKeys: keys, AudioRates: DefaultAudioRates})
	assertTags(t, actionTags(t, call), "audio", "audio", "net", "destination", "encopt")
	if _, ok := call.Attrs["id"]; ok {
		t.Fatal("no id expected")
	}
	dest := mustChild(t, firstChild(t, &call), "destination")
	tos := nodeChildren(dest)
	if len(tos) != 2 {
		t.Fatal("two recipients")
	}
	assertJID(t, attrJID(t, &tos[1], "jid"), creatorJID())
	assertAttr(t, mustChild(t, &tos[1], "enc"), "type", "msg")
}

func TestOfferAudioRatesAreConfigurable(t *testing.T) {
	dk := OfferDeviceKey{DeviceJID: peerJID(), Ciphertext: []byte{1}, EncType: "msg"}
	call := BuildOffer(&OfferParams{CallID: "CID", To: peerJID(), CallCreator: creatorJID(), DeviceKeys: []OfferDeviceKey{dk}, AudioRates: []string{"8000"}})
	var rates []string
	for _, c := range nodeChildren(firstChild(t, &call)) {
		if c.Tag == "audio" {
			r, _ := attrStr(&c, "rate")
			rates = append(rates, r)
		}
	}
	assertTags(t, rates, "8000")
}

func TestOfferMultiDeviceSingleSurvivorKeepsDestination(t *testing.T) {
	keys := []OfferDeviceKey{{DeviceJID: creatorJID(), Ciphertext: []byte{2}, EncType: "msg"}}
	call := BuildOffer(&OfferParams{CallID: "CID", To: peerJID(), CallCreator: creatorJID(), DeviceKeys: keys, MultiDevice: true, AudioRates: DefaultAudioRates})
	tags := actionTags(t, call)
	assertTags(t, tags, "audio", "audio", "net", "destination", "encopt")
}

func TestAcceptAndPreacceptShape(t *testing.T) {
	accept := BuildAccept(&AcceptParams{
		CallID: "CID", To: peerJID(), ID: "ACCEPT-STANZA-ID", CallCreator: creatorJID(), AudioRates: []string{"16000"},
		RelayTE: make([]byte, 6), Capability: CapabilityOffer[:],
	})
	assertTags(t, actionTags(t, accept), "audio", "te", "net", "encopt", "capability")
	assertAttr(t, &accept, "id", "ACCEPT-STANZA-ID")
	action := firstChild(t, &accept)
	assertAttr(t, mustChild(t, action, "te"), "priority", "2")
	assertAttr(t, mustChild(t, action, "net"), "medium", "2")

	pre := BuildPreaccept("CID", peerJID(), creatorJID(), "abcd1234", []string{"8000", "16000"}, false)
	assertTags(t, actionTags(t, pre), "audio", "audio", "encopt", "capability")
	assertAttr(t, &pre, "id", "abcd1234")

	standard := BuildPreacceptWithCapability("CID", peerJID(), creatorJID(), "abcd1234", []string{"8000"}, CapabilityStandardOpusPreaccept[:], false)
	assertContent(t, mustChild(t, firstChild(t, &standard), "capability"), CapabilityStandardOpusPreaccept[:])
	if CapabilityOffer[5]^CapabilityStandardOpusOffer[5] != 0x80 {
		t.Fatal("mlow bit")
	}
}

func TestVideoPreacceptAdvertisesVideoAndVideoCapability(t *testing.T) {
	pre := BuildPreaccept("CID", peerJID(), creatorJID(), "abcd1234", []string{"16000"}, true)
	assertTags(t, actionTags(t, pre), "audio", "video", "encopt", "capability")
	action := firstChild(t, &pre)
	video := mustChild(t, action, "video")
	assertAttr(t, video, "dec", "H264")
	assertAttr(t, video, "screen_width", "0")
	assertAttr(t, video, "screen_height", "0")
	assertAttr(t, video, "device_orientation", "0")
	if len(video.Attrs) != 4 {
		t.Fatal("video attrs")
	}
	assertContent(t, mustChild(t, action, "capability"), CapabilityOffer[:])
	audioPre := BuildPreaccept("CID", peerJID(), creatorJID(), "id", []string{"16000"}, false)
	assertContent(t, mustChild(t, firstChild(t, &audioPre), "capability"), CapabilityPreaccept[:])
}

func TestTransportNetProtocolRule(t *testing.T) {
	t1 := BuildTransport(&TransportParams{CallID: "CID", To: peerJID(), CallCreator: creatorJID(), P2PCandRound: strPtr("1"), TransportMessageType: strPtr("1"), RelayTE: bytes.Repeat([]byte{9}, 6)})
	action := firstChild(t, &t1)
	assertAttr(t, action, "transport-message-type", "1")
	assertAttr(t, action, "p2p-cand-round", "1")
	assertAttr(t, mustChild(t, action, "net"), "protocol", "0")
	assertAttr(t, mustChild(t, action, "te"), "priority", "1")
	if _, ok := t1.Attrs["id"]; ok {
		t.Fatal("transport has no wrapper id")
	}
	t9 := BuildTransport(&TransportParams{CallID: "CID", To: peerJID(), CallCreator: creatorJID(), TransportMessageType: strPtr("9")})
	assertNoAttr(t, mustChild(t, firstChild(t, &t9), "net"), "protocol")
	assertTags(t, actionTags(t, t9), "net")
}

func TestRelayLatencyEncodingAndHeartbeat(t *testing.T) {
	if EncodeLatency(45) != "33554477" {
		t.Fatal("encode latency")
	}
	rl := BuildRelayLatency(&RelayLatencyParams{CallID: "CID", To: peerJID(), CallCreator: creatorJID(), LatencyMs: 45, RelayName: "gru1c02",
		AddressBytes: []byte{1, 2, 3, 4, 5, 6}, Devices: []types.JID{peerJID()}})
	action := firstChild(t, &rl)
	te := mustChild(t, action, "te")
	assertAttr(t, te, "latency", "33554477")
	assertAttr(t, te, "relay_name", "gru1c02")
	assertContent(t, te, []byte{1, 2, 3, 4, 5, 6})
	mustChild(t, action, "destination")

	hb := BuildHeartbeat("CALLID", creatorJID(), "DEADBEEF")
	assertAttr(t, &hb, "to", "CALLID@call")
	assertAttr(t, &hb, "id", "DEADBEEF")
	assertAttr(t, firstChild(t, &hb), "call-id", "CALLID")
}

func TestTerminateIsPerDeviceWithIDAndNoDestination(t *testing.T) {
	dev := lidDevice("111111111111111", 3)
	term := BuildTerminate(&TerminateParams{CallID: "CID", To: dev, ID: strPtr("term-1"), CallCreator: creatorJID(), Reason: strPtr("accepted_elsewhere")})
	assertAttr(t, &term, "to", jidString(dev))
	assertAttr(t, &term, "id", "term-1")
	action := firstChild(t, &term)
	if action.Tag != "terminate" {
		t.Fatal("tag")
	}
	assertAttr(t, action, "reason", "accepted_elsewhere")
	if childByTag(action, "destination") != nil {
		t.Fatal("terminate must not use a <destination> block")
	}
}

func TestVideoStateWireEnumRoundTrips(t *testing.T) {
	for _, c := range []struct {
		code  int32
		state VideoState
	}{{0, VideoDisabled}, {1, VideoEnabled}, {3, VideoUpgradeRequest}, {4, VideoUpgradeAccept}, {5, VideoUpgradeReject},
		{6, VideoStopped}, {8, VideoUpgradeCancel}, {11, VideoUpgradeRequestV2}} {
		if VideoStateFromCode(c.code) != c.state || c.state.Code() != c.code || !c.state.IsKnown() {
			t.Fatalf("code %d", c.code)
		}
	}
	if VideoStateFromCode(99).IsKnown() || VideoStateFromCode(99).Code() != 99 {
		t.Fatal("unknown state preserves its wire value")
	}
}

func videoCallNode(attrs ...[2]string) waBinary.Node {
	video := newNode("video").attr("call-id", "CID").attr("call-creator", fakeCallerLID())
	for _, kv := range attrs {
		video.attr(kv[0], kv[1])
	}
	return baseCallBuilder().children(video.build()).build()
}

func TestParseVideoUpgradeRequest(t *testing.T) {
	v := mustParse(t, videoCallNode([2]string{"state", "11"}, [2]string{"dec", "H264"}, [2]string{"voip_settings", "video"})).Action.(VideoStateAction)
	if v.State != VideoUpgradeRequestV2 || v.Dec == nil || *v.Dec != "H264" || v.Orientation != nil {
		t.Fatalf("video = %+v", v)
	}
}

func TestGeneratedCallActionTagsDriveDispatchAndSerialization(t *testing.T) {
	if tag, err := ParseCallActionTag("group_update"); err != nil || tag != ActionGroupUpdate {
		t.Fatal("group_update")
	}
	if _, err := ParseCallActionTag("future_call_action"); err == nil {
		t.Fatal("unknown tag")
	}
	raw, _ := json.Marshal(CallAction(RelayLatencyAction{CallRef{CallID: "CID", CallCreator: fakeCallerLID()}}))
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if m["type"] != "relaylatency" {
		t.Fatalf("type = %v", m["type"])
	}
	raw, _ = json.Marshal(CallAction(RejectAction{CallRef: CallRef{CallID: "CID", CallCreator: fakeCallerLID()}}))
	m = nil
	_ = json.Unmarshal(raw, &m)
	if _, ok := m["reason"]; ok {
		t.Fatal("None must be omitted")
	}
}

func TestParseVideoAcceptDowngradeAndUnknownStates(t *testing.T) {
	if v := mustParse(t, videoCallNode([2]string{"state", "4"}, [2]string{"dec", "H264,AV1"})).Action.(VideoStateAction); v.State != VideoUpgradeAccept {
		t.Fatal("accept")
	}
	v := mustParse(t, videoCallNode([2]string{"state", "6"}, [2]string{"device_orientation", "2"})).Action.(VideoStateAction)
	if v.State != VideoStopped || v.Orientation == nil || *v.Orientation != 2 {
		t.Fatal("downgrade")
	}
	if v := mustParse(t, videoCallNode([2]string{"state", "1"}, [2]string{"device_orientation", "255"})).Action.(VideoStateAction); v.Orientation != nil {
		t.Fatal("out of range orientation")
	}
	if v := mustParse(t, videoCallNode([2]string{"state", "42"})).Action.(VideoStateAction); v.State != VideoState(42) || v.State.IsKnown() {
		t.Fatal("future state")
	}
}

func TestParseVideoMissingOrGarbageStateErrors(t *testing.T) {
	for _, n := range []waBinary.Node{videoCallNode([2]string{"dec", "H264"}), videoCallNode([2]string{"state", "not-a-number"})} {
		if _, err := ParseCallStanza(&n); err == nil {
			t.Fatal("must fail")
		}
	}
}

func TestBuildVideoStateUpgradeCarriesMarkerDowngradeDoesNot(t *testing.T) {
	upgrade := BuildVideoState(&VideoStateParams{CallID: "CID", To: peerJID(), ID: "VIDEO-WRAP-ID", CallCreator: creatorJID(), State: VideoUpgradeRequestV2, Dec: strPtr("H264")})
	assertAttr(t, &upgrade, "to", jidString(peerJID()))
	assertAttr(t, &upgrade, "id", "VIDEO-WRAP-ID")
	action := firstChild(t, &upgrade)
	if action.Tag != "video" {
		t.Fatal("tag")
	}
	assertAttr(t, action, "state", "11")
	assertAttr(t, action, "dec", "H264")
	assertAttr(t, action, "voip_settings", "video")

	downgrade := BuildVideoState(&VideoStateParams{CallID: "CID", To: peerJID(), ID: "VIDEO-WRAP-ID-2", CallCreator: creatorJID(), State: VideoStopped, DeviceOrientation: u8Ptr(0)})
	da := firstChild(t, &downgrade)
	assertAttr(t, da, "state", "6")
	assertNoAttr(t, da, "voip_settings")
	assertAttr(t, da, "device_orientation", "0")

	wrapped := baseCallBuilder().children(*action).build()
	if v := mustParse(t, wrapped).Action.(VideoStateAction); v.State != VideoUpgradeRequestV2 {
		t.Fatal("round trip")
	}
}

func TestOfferAndAcceptCarryThePeersDeviceOrientation(t *testing.T) {
	offer := newNode("call").attr("from", "5511999990000@lid").attr("id", "STANZA-1").attr("t", "1766847151").children(
		newNode("offer").attr("call-id", "CID").attr("call-creator", "5511999990000@lid").children(
			newNode("audio").attr("rate", "16000").attr("enc", "opus").build(),
			newNode("video").attr("screen_width", "1280").attr("dec", "H264,H265,AV1").attr("screen_height", "2772").
				attr("device_orientation", "1").attr("enc", "h.264").build(),
		).build()).build()
	parsed := mustParse(t, offer)
	if parsed.VideoOrientation == nil || *parsed.VideoOrientation != 1 || !parsed.Action.(OfferAction).IsVideo {
		t.Fatal("offer orientation")
	}
	accept := newNode("call").attr("from", "5511999990000:3@lid").attr("id", "STANZA-2").attr("t", "1766847151").children(
		newNode("accept").attr("call-id", "CID").attr("call-creator", "5511999990000@lid").children(
			newNode("video").attr("dec", "H264").attr("device_orientation", "3").build(),
		).build()).build()
	parsed = mustParse(t, accept)
	if parsed.VideoOrientation == nil || *parsed.VideoOrientation != 3 {
		t.Fatal("accept orientation")
	}
	if _, ok := parsed.Action.(AcceptAction); !ok {
		t.Fatal("accept")
	}
}

func TestAnOutOfRangeOfferOrientationIsDroppedNotFolded(t *testing.T) {
	offer := newNode("call").attr("from", "5511999990000@lid").attr("id", "STANZA-3").attr("t", "1766847151").children(
		newNode("offer").attr("call-id", "CID").attr("call-creator", "5511999990000@lid").children(
			newNode("video").attr("dec", "H264").attr("device_orientation", "4").build(),
		).build()).build()
	parsed := mustParse(t, offer)
	if parsed.VideoOrientation != nil || !parsed.Action.(OfferAction).IsVideo {
		t.Fatal("out of range orientation")
	}
}

func TestOfferAndAcceptVideoAdvertisement(t *testing.T) {
	dk := OfferDeviceKey{DeviceJID: peerJID(), Ciphertext: []byte{1, 2, 3}, EncType: "msg"}
	base := OfferParams{CallID: "CID", To: peerJID(), CallCreator: creatorJID(), DeviceKeys: []OfferDeviceKey{dk}, Video: true, AudioRates: DefaultAudioRates}
	offer := BuildOffer(&base)
	assertTags(t, actionTags(t, offer), "audio", "audio", "video", "net", "enc", "encopt")
	if call, _ := ParseCallStanza(&offer); call != nil {
		t.Fatal("an outbound offer has no from/t")
	}
	noVideo := base
	noVideo.Video = false
	assertTags(t, actionTags(t, BuildOffer(&noVideo)), "audio", "audio", "net", "enc", "encopt")

	accept := BuildAccept(&AcceptParams{CallID: "CID", To: peerJID(), ID: "ACCEPT-ID", CallCreator: creatorJID(), AudioRates: []string{"16000"}, Video: true})
	assertTags(t, actionTags(t, accept), "audio", "video", "net", "encopt")
	vr := mustChild(t, firstChild(t, &accept), "video")
	assertAttr(t, vr, "dec", "H264")
	assertAttr(t, vr, "device_orientation", "0")
	assertNoAttr(t, vr, "enc")
	assertNoAttr(t, vr, "screen_width")

	ovr := mustChild(t, firstChild(t, &offer), "video")
	assertAttr(t, ovr, "enc", "h.264")
	assertAttr(t, ovr, "dec", "H264")
	assertNoAttr(t, ovr, "orientation")
	assertAttr(t, ovr, "device_orientation", "0")
	assertAttr(t, ovr, "screen_width", "0")
	assertAttr(t, ovr, "screen_height", "0")

	accept = BuildAccept(&AcceptParams{CallID: "CID", To: peerJID(), ID: "ACCEPT-ID-METADATA", CallCreator: creatorJID(), AudioRates: []string{"16000"}, Video: true,
		PeerABTestBucket: strPtr("video_interop_holdout"), PeerABTestBucketIDList: strPtr("110001,110002")})
	assertTags(t, actionTags(t, accept), "audio", "video", "net", "encopt", "metadata")
	md := mustChild(t, firstChild(t, &accept), "metadata")
	assertAttr(t, md, "peer_abtest_bucket", "video_interop_holdout")
	assertAttr(t, md, "peer_abtest_bucket_id_list", "110001,110002")
}

func TestVideoAckIsTypedAndRequiresAStanzaID(t *testing.T) {
	node := videoCallNode([2]string{"state", "11"}, [2]string{"voip_settings", "video"})
	call := mustParse(t, node)
	ack := BuildCallVideoAck(call, &node)
	if ack == nil || ack.Tag != "ack" {
		t.Fatal("ack for an id-carrying stanza")
	}
	assertAttr(t, ack, "class", "call")
	assertAttr(t, ack, "type", "video")
	assertAttr(t, ack, "id", "STANZA-ID-0001")
	assertAttr(t, ack, "to", jidString(fakeCallerLID()))
	assertNoAttr(t, ack, "participant")

	participant := lidDevice("111111111111111", 3)
	recipient := fakeCallerPN()
	routed := baseCallBuilder().attr("participant", participant).attr("recipient", recipient).children(
		newNode("video").attr("call-id", "CID").attr("call-creator", fakeCallerLID()).attr("state", "11").build()).build()
	routedCall := mustParse(t, routed)
	routedAck := BuildCallVideoAck(routedCall, &routed)
	assertJID(t, attrJID(t, routedAck, "participant"), participant)
	assertJID(t, attrJID(t, routedAck, "recipient"), recipient)

	idless := *call
	idless.StanzaID = ""
	if BuildCallVideoAck(&idless, &node) != nil {
		t.Fatal("no stanza id -> no ack")
	}
}

func TestMuteAndRejectShapes(t *testing.T) {
	mute := BuildMuteV2("CID", peerJID(), creatorJID(), "W", true)
	assertAttr(t, &mute, "id", "W")
	action := firstChild(t, &mute)
	if action.Tag != "mute_v2" {
		t.Fatal("tag")
	}
	assertAttr(t, action, "mute-state", "1")
	unmute := BuildMuteV2("CID", peerJID(), creatorJID(), "W", false)
	assertAttr(t, firstChild(t, &unmute), "mute-state", "0")
	reject := BuildReject("CID", peerJID(), creatorJID(), "R")
	assertAttr(t, &reject, "id", "R")
	ra := firstChild(t, &reject)
	assertAttr(t, ra, "count", "0")
	assertAttr(t, ra, "call-id", "CID")
	if len(ra.Attrs) != 3 {
		t.Fatal("reject attrs")
	}
}

func TestJIDParsingMatchesRustSemantics(t *testing.T) {
	cases := []struct {
		in   string
		want types.JID
		ok   bool
	}{
		{"111111111111111@lid", lid("111111111111111"), true},
		{"111111111111111:7@lid", lidDevice("111111111111111", 7), true},
		{"5511999990000.3:2@s.whatsapp.net", types.JID{User: "5511999990000", Server: types.DefaultUserServer, RawAgent: 3, Device: 2}, true},
		{"123@c.us", pn("123"), true},
		{"CALLID@call", types.JID{User: "CALLID", Server: CallServer}, true},
		{"call", types.JID{Server: CallServer}, true},
		{"@@not-a-jid@@", types.JID{}, false},
		{"user@unknown.server", types.JID{}, false},
		{"1.300@g.us", types.JID{User: "1.300", Server: types.GroupServer}, true},
	}
	for _, c := range cases {
		got, ok := parseJID(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Fatalf("parseJID(%q) = %+v %t, want %+v %t", c.in, got, ok, c.want, c.ok)
		}
	}
	if jidString(types.JID{User: "1", Server: types.HiddenUserServer, RawAgent: 1, Device: 2}) != "1:2@lid" {
		t.Fatal("lid display suppresses the agent")
	}
	if !jidEqual(types.JID{User: "1", Server: types.HiddenUserServer, RawAgent: 1}, lid("1")) {
		t.Fatal("lid equality ignores the agent")
	}
}
