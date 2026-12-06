package signaling

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
)

func TestGroupCallRelayScrubClearsEverySecretField(t *testing.T) {
	r := GroupCallRelay{
		UUID:            "relay",
		ParticipantUUID: "participant",
		Key:             []byte{1, 2, 3},
		HBHKey:          []byte{4, 5, 6},
		Tokens:          [][]byte{{7, 8, 9}},
		AuthTokens:      [][]byte{{10, 11, 12}},
	}
	key, token := r.Key, r.Tokens[0]
	if len(r.Key) == 0 || len(r.HBHKey) == 0 || len(r.Tokens) == 0 || len(r.AuthTokens) == 0 {
		t.Fatal("precondition")
	}
	r.Scrub()
	if len(r.Key) != 0 || len(r.HBHKey) != 0 || len(r.Tokens) != 0 || len(r.AuthTokens) != 0 {
		t.Fatal("scrub must empty every secret")
	}
	if !bytes.Equal(key, []byte{0, 0, 0}) || !bytes.Equal(token, []byte{0, 0, 0}) {
		t.Fatal("scrub must zero the backing memory")
	}
}

func TestIncomingCallUsesThePublicForwardCompatibleBuilder(t *testing.T) {
	creator := lid("111111111111111")
	participant := creator
	participant.Device = 2
	ts := time.Unix(1_700_000_000, 0)
	call := IncomingCall{
		From:        types.JID{User: "CALL-ID-0001", Server: CallServer},
		StanzaID:    "STANZA-ID-0001",
		Participant: &participant,
		Timestamp:   &ts,
		Action:      RelayLatencyAction{CallRef{CallID: "CALL-ID-0001", CallCreator: creator}},
	}
	if call.Participant == nil || !jidEqual(*call.Participant, participant) {
		t.Fatal("participant")
	}
	if call.Action.Identity().CallID != "CALL-ID-0001" {
		t.Fatal("call id")
	}
	if _, ok := call.RingingGeneration(); ok {
		t.Fatal("no ringing generation yet")
	}
	call.SetRingingGeneration(5)
	if g, ok := call.RingingGeneration(); !ok || g != 5 {
		t.Fatal("ringing generation")
	}
	if call.Timestamp.Unix() != 1_700_000_000 {
		t.Fatal("timestamp")
	}
	raw, _ := json.Marshal(call)
	if strings.Contains(string(raw), "ringing") {
		t.Fatal("ringing generation is not serialized")
	}
	peer := NewGroupCallDevice(creator).WithCapability(1, CapabilityOffer[:])
	withPeer := NewIncomingCallForTest(call.From, call.StanzaID, ts, call.Action).WithPeerDeviceForTest(&peer)
	if withPeer.Media() == nil || withPeer.Media().PeerDevice == nil || withPeer.Media().EncFor(nil) != nil {
		t.Fatal("peer device for test")
	}
}

func TestPublicGroupCallPayloadsAreConstructible(t *testing.T) {
	creator := lid("111111111111111")
	device := NewGroupCallDevice(lidDevice("111111111111111", 1))
	if device.Platform != nil || device.PID != nil || device.CapabilityVersion != nil {
		t.Fatal("defaults")
	}
	participant := GroupCallParticipant{
		JID:     creator,
		PN:      &types.JID{User: "12025550123", Server: types.DefaultUserServer},
		State:   strPtr("connected"),
		Devices: []GroupCallDevice{device},
	}
	raw, err := json.Marshal(participant)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if _, ok := m["pn"]; ok {
		t.Fatal("phone-number aliases are internal routing data")
	}
	update := GroupCallUpdate{CallID: "GROUP-CALL", CallCreator: creator, TransactionID: 1, Media: "audio", ConnectedLimit: 32,
		Joinable: true, AVUpgradable: true, Participants: []GroupCallParticipant{participant}}
	if update.CallID != "GROUP-CALL" {
		t.Fatal("update")
	}
	endpoint := GroupCallRelayEndpoint{RelayID: 1, RelayName: "gru1c02"}
	relay := GroupCallRelay{UUID: "TEST-RELAY", ParticipantUUID: "TEST-PARTICIPANT", Endpoints: []GroupCallRelayEndpoint{endpoint}, Key: []byte("secret")}
	raw, _ = json.Marshal(relay)
	if strings.Contains(string(raw), "key") || len(relay.Endpoints) != 1 {
		t.Fatal("relay secrets must not serialize")
	}
	link := CallLink{Token: "TEST-CALL-LINK", Media: CallLinkAudio}
	if link.Token != "TEST-CALL-LINK" || link.URL() != "https://call.whatsapp.com/audio/TEST-CALL-LINK" {
		t.Fatal("link")
	}
	preview := CallLinkPreview{Token: "TEST-CALL-LINK", Media: CallLinkAudio, Creator: creator, WaitingRoomEnabled: true}
	if !preview.WaitingRoomEnabled {
		t.Fatal("preview")
	}
	room := WaitingRoom{CallID: "GROUP-CALL", CallCreator: creator, LinkToken: "TEST-CALL-LINK", Enabled: true,
		Users: []WaitingRoomUser{{JID: lid("222222222222222"), State: "pending"}}}
	if len(room.Users) != 1 {
		t.Fatal("room")
	}
	join := CallLinkJoin{Token: "TEST-CALL-LINK", CallID: "GROUP-CALL", CallCreator: creator}
	if join.InWaitingRoom || join.PendingWaitingRoom() != nil {
		t.Fatal("join")
	}
	rekey := GroupCallEncRekey{CallID: "GROUP-CALL", CallCreator: creator, TransactionID: 2, KeyGeneration: 3, EncryptionType: "msg", EncryptionVersion: 4, Ciphertext: []byte{1, 2, 3}}
	raw, _ = json.Marshal(rekey)
	if strings.Contains(string(raw), "ciphertext") {
		t.Fatal("ciphertext must not serialize")
	}
	share := NewScreenShare(ScreenShareStarted, nil)
	if share.Version != 2 || share.ScreenShareID != nil {
		t.Fatal("share")
	}
	if _, err := ScreenShareStateFromCode(3); !errors.Is(err, ErrUnknownScreenShareState) {
		t.Fatal("unknown screen share state")
	}
	if GroupCallMaxRemoteParticipants != 31 || GroupCallMinRemoteParticipants(true) != 1 || GroupCallMinRemoteParticipants(false) != 2 {
		t.Fatal("limits")
	}
}

func TestParsedActionExposesTheSameWireStringAndJSONShape(t *testing.T) {
	node := newNode("call").attr("from", "111111111111111@lid").attr("id", "STANZA-ID").attr("t", "1704067200").children(
		newNode("offer_notice").attr("call-id", "CALL-ID").attr("call-creator", "111111111111111@lid").
			attr("media", "video").attr("type", "group").build(),
	).build()
	call := mustParse(t, node)
	notice, ok := call.Action.(OfferNoticeAction)
	if !ok || !notice.IsVideo || !notice.IsGroup {
		t.Fatalf("action = %+v", call.Action)
	}
	if call.Action.WireTag() != "offer_notice" {
		t.Fatal("wire tag")
	}
	if tag, err := ParseCallActionTag(call.Action.WireTag()); err != nil || tag != ActionOfferNotice {
		t.Fatal("tag round trip")
	}
	if call.Action.Identity().CallID != "CALL-ID" || call.StanzaID != "STANZA-ID" {
		t.Fatal("ids")
	}
	raw, err := json.Marshal(call.Action)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"type":"offer_notice","call_id":"CALL-ID","call_creator":{"user":"111111111111111","server":"lid","agent":0,"device":0,"integrator":0},"is_video":true,"is_group":true}`
	if string(raw) != want {
		t.Fatalf("json = %s", raw)
	}
}

func TestUnknownActionIsIgnoredButMalformedKnownActionIsNot(t *testing.T) {
	unknown := newNode("call").children(newNode("future_call_action").build()).build()
	if call, err := ParseCallStanza(&unknown); err != nil || call != nil {
		t.Fatal("unknown")
	}
	for _, missing := range []string{"call-id", "call-creator"} {
		action := newNode("offer_notice")
		if missing != "call-id" {
			action.attr("call-id", "CALL-ID")
		}
		malformed := newNode("call").attr("from", "111111111111111@lid").attr("t", "1704067200").children(action.build()).build()
		_, err := ParseCallStanza(&malformed)
		if err == nil || !strings.Contains(err.Error(), "missing '"+missing+"'") {
			t.Fatalf("%s: %v", missing, err)
		}
	}
}

func TestEventPayloadJSON(t *testing.T) {
	ts := time.Unix(1_700_000_000, 0)
	from := lid("1")
	raw, _ := json.Marshal(NewMissedCall(from, "CID", ts, MissedRemote))
	if string(raw) != `{"from":{"user":"1","server":"lid","agent":0,"device":0,"integrator":0},"call_id":"CID","timestamp":1700000000,"reason":"remote"}` {
		t.Fatalf("missed = %s", raw)
	}
	raw, _ = json.Marshal(NewCallEndedElsewhere(from, "CID", ts, ElsewhereAccepted))
	if !strings.HasSuffix(string(raw), `"timestamp":1700000000,"outcome":"accepted"}`) {
		t.Fatalf("elsewhere = %s", raw)
	}
	raw, _ = json.Marshal(CallAction(VideoStateAction{CallRef: CallRef{CallID: "C", CallCreator: from}, State: VideoUpgradeAccept, Orientation: u8Ptr(1)}))
	if !strings.HasSuffix(string(raw), `"state":4,"orientation":1}`) {
		t.Fatalf("video = %s", raw)
	}
	raw, _ = json.Marshal(CallAction(ScreenShareAction{CallRef: CallRef{CallID: "C", CallCreator: from}, ScreenShare: NewScreenShare(ScreenShareStopped, u32Ptr(3))}))
	if !strings.HasSuffix(string(raw), `"screen_share":{"state":2,"version":2,"screen_share_id":3}}`) {
		t.Fatalf("share = %s", raw)
	}
}

func TestVideoStateCallModePredicates(t *testing.T) {
	for _, s := range []VideoState{VideoDisabled, VideoUpgradeReject, VideoStopped, VideoUpgradeRejectByTimeout, VideoUpgradeCancel, VideoUpgradeCancelByTimeout, VideoError} {
		if !s.IsInactiveForCallMode() {
			t.Fatalf("%d inactive", s)
		}
	}
	for _, s := range []VideoState{VideoEnabled, VideoPaused, VideoUpgradeRequest, VideoUpgradeAccept, VideoUnknownPeer, VideoUpgradeRequestV2, VideoState(99)} {
		if s.IsInactiveForCallMode() {
			t.Fatalf("%d active", s)
		}
	}
	if !VideoUpgradeRequest.IsUpgradeRequest() || !VideoUpgradeRequestV2.IsUpgradeRequest() || VideoEnabled.IsUpgradeRequest() {
		t.Fatal("upgrade request")
	}
}
