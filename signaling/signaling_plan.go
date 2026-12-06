package signaling

import (
	"fmt"
	"strconv"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
)

type EncodedAudioCodecNotNegotiatedError struct {
	Configured media.AudioCodec
	Selected   media.AudioCodec
}

func (e *EncodedAudioCodecNotNegotiatedError) Error() string {
	return fmt.Sprintf("encoded audio codec %s cannot satisfy negotiated codec %s", e.Configured, e.Selected)
}

func OfferCapability(video bool, audio media.AudioFormat) []byte {
	standardOpus := audio.RTPProfile == media.AudioRTPProfileStandardOpus
	var capability [7]byte
	switch {
	case video && standardOpus:
		capability = CapabilityStandardOpusVideoOffer
	case standardOpus:
		capability = CapabilityStandardOpusOffer
	case video:
		capability = CapabilityVideoOffer
	default:
		capability = CapabilityOffer
	}
	return capability[:]
}

type NegotiatedAudioPlan struct {
	EngineFormat media.AudioFormat
	WireFormat   media.AudioFormat
	EngineSwitch *media.AudioCodec
}

func PlanNegotiatedAudio(configured media.AudioFormat, encodedEndpoint bool, selected *media.AudioCodec) (NegotiatedAudioPlan, error) {
	unchanged := NegotiatedAudioPlan{EngineFormat: configured, WireFormat: configured}
	if selected == nil {
		return unchanged, nil
	}
	codec := *selected
	format, ok := configured.SiblingFor(codec)
	if !ok {
		return unchanged, nil
	}
	if encodedEndpoint && configured.Codec != codec {
		return NegotiatedAudioPlan{}, &EncodedAudioCodecNotNegotiatedError{Configured: configured.Codec, Selected: codec}
	}
	plan := NegotiatedAudioPlan{EngineFormat: format, WireFormat: format}
	if encodedEndpoint {
		plan.EngineFormat = configured
		plan.EngineSwitch = &codec
	}
	return plan, nil
}

func PeerSelectedCodecFromOffer(incoming *IncomingCall, format media.AudioFormat) (media.AudioCodec, bool) {
	if incoming.Group != nil {
		return 0, false
	}
	if format != media.AudioFormatMLOW16kHz60ms &&
		format != media.AudioFormatOpus16kHz60ms &&
		format != media.AudioFormatOpusMLOW16kHz60ms {
		return 0, false
	}
	peer := CapabilityUnknown
	if offer := incoming.Media(); offer != nil && offer.PeerDevice != nil {
		peer = ReadCapabilityBit(offer.PeerDevice.CapabilityVersion, offer.PeerDevice.Capability, CapabilityIndexMLowV1)
	}
	localMLow := format.RTPProfile == media.AudioRTPProfileMLOW
	effectiveMLow := MLowAfterPeerCapability(localMLow, peer)
	if effectiveMLow == localMLow {
		return 0, false
	}
	if effectiveMLow {
		return media.AudioCodecMLOW, true
	}
	return media.AudioCodecOpus, true
}

func answerPreacceptCapability(video bool, audio media.AudioFormat) []byte {
	standardOpus := audio.RTPProfile == media.AudioRTPProfileStandardOpus
	var capability [7]byte
	switch {
	case video && standardOpus:
		capability = CapabilityStandardOpusOffer
	case standardOpus:
		capability = CapabilityStandardOpusPreaccept
	case video:
		capability = CapabilityOffer
	default:
		capability = CapabilityPreaccept
	}
	return capability[:]
}

func offerRef(action CallAction) (CallRef, bool) {
	switch a := action.(type) {
	case OfferAction:
		return a.CallRef, true
	case *OfferAction:
		if a == nil {
			return CallRef{}, false
		}
		return a.CallRef, true
	default:
		return CallRef{}, false
	}
}

func BuildAnswerSignaling(incoming *IncomingCall, audio media.AudioFormat, video, isGroup bool, preacceptID, acceptID string) (preaccept, accept waBinary.Node, ok bool) {
	ref, isOffer := offerRef(incoming.Action)
	if !isOffer {
		return waBinary.Node{}, waBinary.Node{}, false
	}
	audioRates := []string{strconv.FormatUint(uint64(audio.SignalingRate), 10)}
	standardOpus := audio.RTPProfile == media.AudioRTPProfileStandardOpus
	target := incoming.From
	if isGroup {
		target = types.JID{User: ref.CallID, Server: CallServer}
	}
	preaccept = BuildPreacceptWithCapability(ref.CallID, target, ref.CallCreator, preacceptID, audioRates, answerPreacceptCapability(video, audio), video)
	params := AcceptParams{
		CallID:      ref.CallID,
		To:          target,
		ID:          acceptID,
		CallCreator: ref.CallCreator,
		AudioRates:  audioRates,
		Video:       video,
	}
	if standardOpus {
		params.VoipSettings = StandardOpusVoipSettings(audio.RTPClockRate == 48_000)
	}
	if !video {
		capability := CapabilityOffer
		if standardOpus {
			capability = CapabilityStandardOpusOffer
		}
		params.Capability = capability[:]
	}
	if video {
		if metadata := incoming.Media(); metadata != nil {
			params.PeerABTestBucket = metadata.PeerABTestBucket
			params.PeerABTestBucketIDList = metadata.PeerABTestBucketIDList
		}
	}
	accept = BuildAccept(&params)
	return preaccept, accept, true
}
