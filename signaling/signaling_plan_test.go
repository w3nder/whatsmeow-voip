package signaling

import (
	"bytes"
	"errors"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"

	"github.com/w3nder/whatsmeow-voip/media"
)

func planCaller() GroupCallDevice {
	return NewGroupCallDevice(lid("222222222222222"))
}

func incomingOffer(video bool) IncomingCall {
	return NewIncomingCallForTest(
		lid("222222222222222"),
		"STANZA-ANSWER-SIGNALING",
		time.Unix(1_700_000_000, 0),
		OfferAction{
			CallRef: CallRef{CallID: "CALL-ANSWER-SIGNALING", CallCreator: lid("222222222222222")},
			IsVideo: video,
			Audio:   []CallAudioCodec{{Enc: "opus", Rate: 16_000}},
		},
	)
}

func offerWithCapability(version *uint32, capability []byte) IncomingCall {
	if version == nil {
		return incomingOffer(false).WithPeerDeviceForTest(nil)
	}
	device := planCaller().WithCapability(*version, capability)
	return incomingOffer(false).WithPeerDeviceForTest(&device)
}

func assertSelected(t *testing.T, incoming IncomingCall, format media.AudioFormat, want media.AudioCodec, wantOK bool) {
	t.Helper()
	got, ok := PeerSelectedCodecFromOffer(&incoming, format)
	if ok != wantOK || (ok && got != want) {
		t.Fatalf("selected = %v,%t want %v,%t", got, ok, want, wantOK)
	}
}

func TestACalleeStartsOnOpusWhenTheOfferClearsTheMLowBit(t *testing.T) {
	outside := offerWithCapability(u32Ptr(1), CapabilityStandardOpusOffer[:])
	assertSelected(t, outside, media.AudioFormatMLOW16kHz60ms, media.AudioCodecOpus, true)
	inside := offerWithCapability(u32Ptr(1), CapabilityOffer[:])
	assertSelected(t, inside, media.AudioFormatMLOW16kHz60ms, 0, false)
	assertSelected(t, offerWithCapability(nil, nil), media.AudioFormatMLOW16kHz60ms, 0, false)
}

func TestAGroupOfferNeverPicksTheRosterCodecFromTheInvitingDevice(t *testing.T) {
	incoming := offerWithCapability(u32Ptr(1), CapabilityStandardOpusOffer[:])
	assertSelected(t, incoming, media.AudioFormatMLOW16kHz60ms, media.AudioCodecOpus, true)
	incoming.Group = &GroupCallUpdate{
		CallID:         "CALL-ANSWER-SIGNALING",
		CallCreator:    lid("222222222222222"),
		TransactionID:  1,
		Media:          "audio",
		ConnectedLimit: 32,
		Joinable:       true,
		AVUpgradable:   true,
	}
	assertSelected(t, incoming, media.AudioFormatMLOW16kHz60ms, 0, false)
}

func TestAProfileWithItsOwnTimingIsLeftExactlyAsConfigured(t *testing.T) {
	outside := offerWithCapability(u32Ptr(1), CapabilityStandardOpusOffer[:])
	for _, format := range []media.AudioFormat{media.AudioFormatOpusRFC7587_16kHz60ms, media.AudioFormatOpusRFC7587_48kHz60ms} {
		assertSelected(t, outside, format, 0, false)
	}
}

func TestTheMLowEscapeIsDroppedForAPeerOutsideTheRollout(t *testing.T) {
	outside := offerWithCapability(u32Ptr(1), CapabilityStandardOpusOffer[:])
	assertSelected(t, outside, media.AudioFormatOpusMLOW16kHz60ms, media.AudioCodecOpus, true)
	sibling, ok := media.AudioFormatOpusMLOW16kHz60ms.SiblingFor(media.AudioCodecOpus)
	if !ok || sibling != media.AudioFormatOpus16kHz60ms {
		t.Fatalf("sibling = %+v,%t", sibling, ok)
	}
	inside := offerWithCapability(u32Ptr(1), CapabilityOffer[:])
	assertSelected(t, inside, media.AudioFormatOpusMLOW16kHz60ms, 0, false)
}

func codecPtr(c media.AudioCodec) *media.AudioCodec { return &c }

func TestAnEncodedEndpointKeepsItsOwnFormatWhileTheWireMoves(t *testing.T) {
	plan, err := PlanNegotiatedAudio(media.AudioFormatOpusMLOW16kHz60ms, true, codecPtr(media.AudioCodecOpus))
	if err != nil {
		t.Fatal(err)
	}
	if plan.EngineFormat != media.AudioFormatOpusMLOW16kHz60ms || plan.WireFormat != media.AudioFormatOpus16kHz60ms {
		t.Fatalf("plan = %+v", plan)
	}
	if plan.EngineSwitch == nil || *plan.EngineSwitch != media.AudioCodecOpus {
		t.Fatalf("switch = %v", plan.EngineSwitch)
	}

	plan, err = PlanNegotiatedAudio(media.AudioFormatMLOW16kHz60ms, false, codecPtr(media.AudioCodecOpus))
	if err != nil {
		t.Fatal(err)
	}
	if plan.EngineFormat != media.AudioFormatOpus16kHz60ms || plan.WireFormat != media.AudioFormatOpus16kHz60ms || plan.EngineSwitch != nil {
		t.Fatalf("plan = %+v", plan)
	}

	_, err = PlanNegotiatedAudio(media.AudioFormatOpus16kHz60ms, true, codecPtr(media.AudioCodecMLOW))
	var notNegotiated *EncodedAudioCodecNotNegotiatedError
	if !errors.As(err, &notNegotiated) || notNegotiated.Configured != media.AudioCodecOpus || notNegotiated.Selected != media.AudioCodecMLOW {
		t.Fatalf("err = %v", err)
	}
	if err.Error() != "encoded audio codec Opus cannot satisfy negotiated codec Mlow" {
		t.Fatalf("message = %q", err.Error())
	}

	for _, encoded := range []bool{true, false} {
		plan, err := PlanNegotiatedAudio(media.AudioFormatMLOW16kHz60ms, encoded, nil)
		if err != nil {
			t.Fatal(err)
		}
		if plan.EngineFormat != media.AudioFormatMLOW16kHz60ms || plan.WireFormat != media.AudioFormatMLOW16kHz60ms || plan.EngineSwitch != nil {
			t.Fatalf("plan = %+v", plan)
		}
	}
}

func TestAnUnreadableOfferCapabilityDowngradesButAnAbsentOneDoesNot(t *testing.T) {
	assertSelected(t, offerWithCapability(u32Ptr(1), []byte{}), media.AudioFormatMLOW16kHz60ms, media.AudioCodecOpus, true)
	stale := offerWithCapability(u32Ptr(0), []byte{0x00, 0x05, 0xf7, 0x09, 0xe0, 0xbb, 0x13})
	assertSelected(t, stale, media.AudioFormatMLOW16kHz60ms, media.AudioCodecOpus, true)
}

func TestAnswerSignalingBuildsSelectedAudioNodes(t *testing.T) {
	incoming := incomingOffer(false)
	preaccept, accept, ok := BuildAnswerSignaling(&incoming, media.AudioFormatMLOW16kHz60ms, false, false, "PREACCEPT-ID", "ACCEPT-ID")
	if !ok {
		t.Fatal("answer signaling")
	}
	assertAttr(t, &preaccept, "id", "PREACCEPT-ID")
	action := firstChild(t, &preaccept)
	if action.Tag != "preaccept" {
		t.Fatalf("tag = %s", action.Tag)
	}
	assertAttr(t, mustChild(t, action, "audio"), "rate", "16000")
	assertContent(t, mustChild(t, action, "capability"), CapabilityPreaccept[:])

	assertAttr(t, &accept, "id", "ACCEPT-ID")
	action = firstChild(t, &accept)
	if action.Tag != "accept" {
		t.Fatalf("tag = %s", action.Tag)
	}
	assertContent(t, mustChild(t, action, "capability"), CapabilityOffer[:])
}

func TestGroupAnswerSignalingTargetsTheCallScope(t *testing.T) {
	incoming := incomingOffer(false)
	incoming.Group = &GroupCallUpdate{
		CallID:         "CALL-ANSWER-SIGNALING",
		CallCreator:    lid("222222222222222"),
		TransactionID:  1,
		Media:          "audio",
		ConnectedLimit: 32,
		Joinable:       true,
		AVUpgradable:   true,
	}
	preaccept, accept, ok := BuildAnswerSignaling(&incoming, media.AudioFormatMLOW16kHz60ms, false, true, "PREACCEPT-GROUP-ID", "ACCEPT-GROUP-ID")
	if !ok {
		t.Fatal("group answer signaling")
	}
	want := mustJID(t, "CALL-ANSWER-SIGNALING@call")
	for _, node := range []*waBinary.Node{&preaccept, &accept} {
		assertJID(t, attrJID(t, node, "to"), want)
	}
}

func TestStandardOpusVideoAnswerKeepsSignalingProfileAligned(t *testing.T) {
	incoming := incomingOffer(true)
	preaccept, accept, ok := BuildAnswerSignaling(&incoming, media.AudioFormatOpusRFC7587_16kHz60ms, true, false, "PREACCEPT-VIDEO-ID", "ACCEPT-VIDEO-ID")
	if !ok {
		t.Fatal("video answer signaling")
	}
	action := firstChild(t, &preaccept)
	mustChild(t, action, "video")
	assertContent(t, mustChild(t, action, "capability"), CapabilityStandardOpusOffer[:])

	action = firstChild(t, &accept)
	mustChild(t, action, "video")
	if childByTag(action, "capability") != nil {
		t.Fatal("captured video accepts omit capability")
	}
	assertContent(t, mustChild(t, action, "voip_settings"), StandardOpusVoipSettings(true))
}

func TestAnswerSignalingRequiresAnOffer(t *testing.T) {
	incoming := NewIncomingCallForTest(lid("222222222222222"), "S", time.Unix(1_700_000_000, 0),
		TerminateAction{CallRef: CallRef{CallID: "C", CallCreator: lid("222222222222222")}})
	if _, _, ok := BuildAnswerSignaling(&incoming, media.AudioFormatMLOW16kHz60ms, false, false, "A", "B"); ok {
		t.Fatal("non-offer produced answer signaling")
	}
}

func TestOutgoingOfferCapabilityMatchesAudioProfile(t *testing.T) {
	cases := []struct {
		video  bool
		format media.AudioFormat
		want   [7]byte
	}{
		{false, media.AudioFormatMLOW16kHz60ms, CapabilityOffer},
		{true, media.AudioFormatMLOW16kHz60ms, CapabilityVideoOffer},
		{false, media.AudioFormatOpus16kHz60ms, CapabilityStandardOpusOffer},
		{true, media.AudioFormatOpus16kHz60ms, CapabilityStandardOpusVideoOffer},
	}
	for _, c := range cases {
		if got := OfferCapability(c.video, c.format); !bytes.Equal(got, c.want[:]) {
			t.Fatalf("capability(%t, %v) = %x want %x", c.video, c.format.RTPProfile, got, c.want)
		}
	}
}
