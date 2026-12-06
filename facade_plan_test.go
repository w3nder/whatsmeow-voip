package voip

import (
	"bytes"
	"errors"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func TestDropHostedDevicesRemovesCloudAPICompanions(t *testing.T) {
	regular := types.NewJID("333333333333333", types.HiddenUserServer)
	hostedDevice := withDevice(regular, 99)
	hostedServer := types.NewJID("444444444444444", types.HostedServer)
	kept := DropHostedDevices([]types.JID{regular, hostedDevice, hostedServer})
	if len(kept) != 1 || kept[0] != regular {
		t.Fatalf("device 99 and @hosted companions must be dropped: %v", kept)
	}
}

func TestKeepNonPkmsgDevicesFiltersAndErrors(t *testing.T) {
	d0 := types.NewJID("333333333333333", types.HiddenUserServer)
	d1 := withDevice(d0, 1)
	kept, err := KeepNonPkmsgDevices([]types.JID{d0, d1}, []bool{false, true})
	if err != nil || len(kept) != 1 || kept[0] != d0 {
		t.Fatalf("kept %v err %v", kept, err)
	}
	if _, err := KeepNonPkmsgDevices([]types.JID{d0, d1}, []bool{true, true}); !errors.Is(err, ErrMissingDeviceIdentity) {
		t.Fatalf("err = %v", err)
	}
}

func TestOutgoingOfferCapabilityMatchesAudioProfile(t *testing.T) {
	for _, tc := range []struct {
		video  bool
		format media.AudioFormat
		want   [7]byte
	}{
		{false, media.AudioFormatMLOW16kHz60ms, signaling.CapabilityOffer},
		{true, media.AudioFormatMLOW16kHz60ms, signaling.CapabilityVideoOffer},
		{false, media.AudioFormatOpus16kHz60ms, signaling.CapabilityStandardOpusOffer},
		{true, media.AudioFormatOpus16kHz60ms, signaling.CapabilityStandardOpusVideoOffer},
	} {
		if got := signaling.OfferCapability(tc.video, tc.format); !bytes.Equal(got, tc.want[:]) {
			t.Fatalf("video=%v %v: %x", tc.video, tc.format, got)
		}
	}
}

func offerWithCapability(t *testing.T, version uint32, capability []byte, present bool) *signaling.IncomingCall {
	t.Helper()
	call := directIncoming(t)
	var device *signaling.GroupCallDevice
	if present {
		d := signaling.NewGroupCallDevice(facadeCaller()).WithCapability(version, capability)
		device = &d
	}
	withPeer := call.WithPeerDeviceForTest(device)
	return &withPeer
}

func TestACalleeStartsOnOpusWhenTheOfferClearsTheMLOWBit(t *testing.T) {
	outside := offerWithCapability(t, 1, signaling.CapabilityStandardOpusOffer[:], true)
	if codec, ok := signaling.PeerSelectedCodecFromOffer(outside, media.AudioFormatMLOW16kHz60ms); !ok || codec != media.AudioCodecOpus {
		t.Fatal("a peer that cannot decode MLOW must not be sent it")
	}
	inside := offerWithCapability(t, 1, signaling.CapabilityOffer[:], true)
	if _, ok := signaling.PeerSelectedCodecFromOffer(inside, media.AudioFormatMLOW16kHz60ms); ok {
		t.Fatal("both sides asked for MLOW, so nothing changes")
	}
	if _, ok := signaling.PeerSelectedCodecFromOffer(offerWithCapability(t, 0, nil, false), media.AudioFormatMLOW16kHz60ms); ok {
		t.Fatal("a peer that announced nothing resets nothing")
	}
}

func TestAGroupOfferNeverPicksTheRosterCodecFromTheInvitingDevice(t *testing.T) {
	incoming := offerWithCapability(t, 1, signaling.CapabilityStandardOpusOffer[:], true)
	if codec, ok := signaling.PeerSelectedCodecFromOffer(incoming, media.AudioFormatMLOW16kHz60ms); !ok || codec != media.AudioCodecOpus {
		t.Fatal("the same capability decides a 1:1 call")
	}
	incoming.Group = audioGroupUpdate("DIRECT-INCOMING", facadeCaller())
	if _, ok := signaling.PeerSelectedCodecFromOffer(incoming, media.AudioFormatMLOW16kHz60ms); ok {
		t.Fatal("one device cannot answer it for a roster")
	}
}

func TestAProfileWithItsOwnTimingIsLeftExactlyAsConfigured(t *testing.T) {
	outside := offerWithCapability(t, 1, signaling.CapabilityStandardOpusOffer[:], true)
	for _, format := range []media.AudioFormat{media.AudioFormatOpusRFC7587_16kHz60ms, media.AudioFormatOpusRFC7587_48kHz60ms} {
		if _, ok := signaling.PeerSelectedCodecFromOffer(outside, format); ok {
			t.Fatalf("%v has its own timing and must be preserved", format)
		}
	}
}

func TestTheMLOWEscapeIsDroppedForAPeerOutsideTheRollout(t *testing.T) {
	outside := offerWithCapability(t, 1, signaling.CapabilityStandardOpusOffer[:], true)
	if codec, ok := signaling.PeerSelectedCodecFromOffer(outside, media.AudioFormatOpusMLOW16kHz60ms); !ok || codec != media.AudioCodecOpus {
		t.Fatal("the escape has to give way to native Opus")
	}
	if sibling, ok := media.AudioFormatOpusMLOW16kHz60ms.SiblingFor(media.AudioCodecOpus); !ok || sibling != media.AudioFormatOpus16kHz60ms {
		t.Fatal("and the timing lets it")
	}
	inside := offerWithCapability(t, 1, signaling.CapabilityOffer[:], true)
	if _, ok := signaling.PeerSelectedCodecFromOffer(inside, media.AudioFormatOpusMLOW16kHz60ms); ok {
		t.Fatal("a peer inside the rollout keeps the escape")
	}
}

func TestAnEncodedEndpointKeepsItsOwnFormatWhileTheWireMoves(t *testing.T) {
	opus := media.AudioCodecOpus
	plan, err := negotiatedAudioPlan(media.AudioFormatOpusMLOW16kHz60ms, true, &opus)
	if err != nil {
		t.Fatal(err)
	}
	if plan.EngineFormat != media.AudioFormatOpusMLOW16kHz60ms || plan.WireFormat != media.AudioFormatOpus16kHz60ms || plan.EngineSwitch == nil || *plan.EngineSwitch != media.AudioCodecOpus {
		t.Fatalf("encoded plan %+v", plan)
	}
	plan, err = negotiatedAudioPlan(media.AudioFormatMLOW16kHz60ms, false, &opus)
	if err != nil {
		t.Fatal(err)
	}
	if plan.EngineFormat != media.AudioFormatOpus16kHz60ms || plan.WireFormat != media.AudioFormatOpus16kHz60ms || plan.EngineSwitch != nil {
		t.Fatalf("pcm plan %+v", plan)
	}
	mlow := media.AudioCodecMLOW
	if _, err := negotiatedAudioPlan(media.AudioFormatOpus16kHz60ms, true, &mlow); !errors.Is(err, ErrEncodedAudioCodecNotNegotiated) {
		t.Fatalf("err = %v", err)
	}
	for _, encoded := range []bool{true, false} {
		plan, err := negotiatedAudioPlan(media.AudioFormatMLOW16kHz60ms, encoded, nil)
		if err != nil || plan.EngineFormat != media.AudioFormatMLOW16kHz60ms || plan.WireFormat != media.AudioFormatMLOW16kHz60ms || plan.EngineSwitch != nil {
			t.Fatalf("encoded=%v plan %+v err %v", encoded, plan, err)
		}
	}
}

func TestAnUnreadableOfferCapabilityDowngradesButAnAbsentOneDoesNot(t *testing.T) {
	empty := offerWithCapability(t, 1, []byte{}, true)
	if codec, ok := signaling.PeerSelectedCodecFromOffer(empty, media.AudioFormatMLOW16kHz60ms); !ok || codec != media.AudioCodecOpus {
		t.Fatal("an empty bitmask downgrades")
	}
	stale := offerWithCapability(t, 0, []byte{0x00, 0x05, 0xf7, 0x09, 0xe0, 0xbb, 0x13}, true)
	if codec, ok := signaling.PeerSelectedCodecFromOffer(stale, media.AudioFormatMLOW16kHz60ms); !ok || codec != media.AudioCodecOpus {
		t.Fatal("a stale version downgrades")
	}
}

func childContent(t *testing.T, node waBinary.Node, tag string) ([]byte, bool) {
	t.Helper()
	child, ok := node.GetOptionalChildByTag(tag)
	if !ok {
		return nil, false
	}
	content, _ := child.Content.([]byte)
	return content, true
}

func TestAnswerSignalingBuildsSelectedAudioNodes(t *testing.T) {
	preaccept, accept, err := buildAnswerSignaling(directIncoming(t), media.AudioFormatMLOW16kHz60ms, false, false, "PREACCEPT-ID", "ACCEPT-ID")
	if err != nil {
		t.Fatal(err)
	}
	if preaccept.Attrs["id"] != "PREACCEPT-ID" {
		t.Fatalf("preaccept id %v", preaccept.Attrs["id"])
	}
	action := preaccept.GetChildren()[0]
	if action.Tag != "preaccept" {
		t.Fatalf("tag %s", action.Tag)
	}
	audio, _ := action.GetOptionalChildByTag("audio")
	if audio.Attrs["rate"] != "16000" {
		t.Fatalf("rate %v", audio.Attrs["rate"])
	}
	if content, _ := childContent(t, action, "capability"); !bytes.Equal(content, signaling.CapabilityPreaccept[:]) {
		t.Fatalf("preaccept capability %x", content)
	}
	if accept.Attrs["id"] != "ACCEPT-ID" {
		t.Fatalf("accept id %v", accept.Attrs["id"])
	}
	acceptAction := accept.GetChildren()[0]
	if acceptAction.Tag != "accept" {
		t.Fatalf("tag %s", acceptAction.Tag)
	}
	if content, _ := childContent(t, acceptAction, "capability"); !bytes.Equal(content, signaling.CapabilityOffer[:]) {
		t.Fatalf("accept capability %x", content)
	}
}

func TestGroupAnswerSignalingTargetsTheCallScope(t *testing.T) {
	incoming := directIncoming(t)
	incoming.Group = audioGroupUpdate("DIRECT-INCOMING", directPeer())
	preaccept, accept, err := buildAnswerSignaling(incoming, media.AudioFormatMLOW16kHz60ms, false, true, "P", "A")
	if err != nil {
		t.Fatal(err)
	}
	scope := callServiceJID("DIRECT-INCOMING")
	for _, node := range []waBinary.Node{preaccept, accept} {
		if to, _ := node.Attrs["to"].(types.JID); to != scope {
			t.Fatalf("group answer to %v", node.Attrs["to"])
		}
	}
}

func TestStandardOpusVideoAnswerKeepsSignalingProfileAligned(t *testing.T) {
	node := directIncomingNode()
	offer := node.GetChildren()[0]
	offer.Content = append(offer.GetChildren(), waBinary.Node{Tag: "video", Attrs: waBinary.Attrs{"enc": "h.264", "dec": "h.264"}})
	children := node.GetChildren()
	children[0] = offer
	node.Content = children
	incoming, err := signaling.ParseCallStanza(node)
	if err != nil || incoming == nil {
		t.Fatalf("video offer parses: %v", err)
	}
	preaccept, accept, err := buildAnswerSignaling(incoming, media.AudioFormatOpusRFC7587_16kHz60ms, true, false, "PREACCEPT-VIDEO-ID", "ACCEPT-VIDEO-ID")
	if err != nil {
		t.Fatal(err)
	}
	action := preaccept.GetChildren()[0]
	if _, ok := action.GetOptionalChildByTag("video"); !ok {
		t.Fatal("preaccept carries video")
	}
	if content, _ := childContent(t, action, "capability"); !bytes.Equal(content, signaling.CapabilityStandardOpusOffer[:]) {
		t.Fatalf("preaccept capability %x", content)
	}
	acceptAction := accept.GetChildren()[0]
	if _, ok := acceptAction.GetOptionalChildByTag("video"); !ok {
		t.Fatal("accept carries video")
	}
	if _, ok := acceptAction.GetOptionalChildByTag("capability"); ok {
		t.Fatal("captured video accepts omit capability")
	}
	if content, _ := childContent(t, acceptAction, "voip_settings"); !bytes.Equal(content, signaling.StandardOpusVoipSettings(true)) {
		t.Fatalf("voip settings %q", content)
	}
}
