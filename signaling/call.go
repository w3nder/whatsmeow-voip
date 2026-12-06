package signaling

import (
	"strconv"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/relay"
)

func findActionChild(node *waBinary.Node) (*waBinary.Node, CallActionTag, bool) {
	children := nodeChildren(node)
	for i := range children {
		if tag, err := ParseCallActionTag(children[i].Tag); err == nil {
			return &children[i], tag, true
		}
	}
	return nil, 0, false
}

func ParseCallStanza(node *waBinary.Node) (*IncomingCall, error) {
	if node.Tag != "call" {
		return nil, &CallParseError{Kind: CallParseUnexpectedTag, Actual: node.Tag}
	}
	child, actionTag, ok := findActionChild(node)
	if !ok {
		return nil, nil
	}

	attrs := newAttrParser(node)
	from, ok := attrs.optionalJID("from")
	if !ok {
		return nil, &CallParseError{Kind: CallParseMissingFrom}
	}
	stanzaID, _ := attrs.optionalString("id")
	var notify *string
	if s, ok := attrs.optionalString("notify"); ok && s != "" {
		notify = &s
	}
	platform := attrs.optionalStringPtr("platform")
	version := attrs.optionalStringPtr("version")
	participant := attrs.optionalJIDPtr("participant")
	recipient := attrs.optionalJIDPtr("recipient")
	var timestamp *time.Time
	if _, present := getAttr(node, "t"); present {
		ts, ok := attrs.optionalUnixTime("t")
		if !ok {
			return nil, &CallParseError{Kind: CallParseInvalidTimestamp}
		}
		t, ok := timestampFromSecs(ts)
		if !ok {
			return nil, &CallParseError{Kind: CallParseTimestampOutOfRange, Timestamp: ts}
		}
		timestamp = &t
	} else if actionTag != ActionEncRekey {
		return nil, &CallParseError{Kind: CallParseMissingTimestamp}
	}
	_, offline := attrs.optionalString("offline")
	if err := attrs.finish(); err != nil {
		return nil, &CallParseError{Kind: CallParseAttributes, Node: "call", Err: err}
	}

	isOffer := actionTag == ActionOffer
	var callerUsername *string
	if isOffer {
		callerUsername = newAttrParser(child).optionalStringPtr("username")
	}
	var videoOrientation *uint8
	if actionTag == ActionOffer || actionTag == ActionAccept {
		if video := childByTag(child, "video"); video != nil {
			videoOrientation = parseVideoOrientation(video)
		}
	}
	var relayLatency *relay.LatencyReport
	if actionTag == ActionRelayLatency {
		if entries := ParseRelayLatencyEntries(child); len(entries) > 0 {
			relayLatency = &relay.LatencyReport{Entries: entries}
		}
	}
	action, err := parseAction(child, actionTag)
	if err != nil {
		return nil, err
	}
	var group *GroupCallUpdate
	if isOffer {
		group, err = ParseGroupInviteSnapshot(child)
		if err != nil {
			return nil, &CallParseError{Kind: CallParseGroup, Err: err}
		}
	}
	var media *MediaOffer
	if isOffer {
		peer := from
		if participant != nil {
			peer = *participant
		}
		media = parseMediaOffer(node, child, peer)
	}

	call := IncomingCall{
		From:             from,
		StanzaID:         stanzaID,
		Notify:           notify,
		Platform:         platform,
		Version:          version,
		Participant:      participant,
		Recipient:        recipient,
		Timestamp:        timestamp,
		Offline:          offline,
		Action:           action,
		RelayLatency:     relayLatency,
		CallerUsername:   callerUsername,
		VideoOrientation: videoOrientation,
		Group:            group,
	}.withMedia(media)
	return &call, nil
}

func parseMediaOffer(call, offer *waBinary.Node, peer types.JID) *MediaOffer {
	var encs []OfferRecipientEnc
	if encNode := childByTag(offer, "enc"); encNode != nil {
		if enc, ok := parseOfferEnc(encNode); ok {
			encs = append(encs, OfferRecipientEnc{Enc: enc})
		}
	} else if dest := childByTag(offer, "destination"); dest != nil {
		children := nodeChildren(dest)
		for i := range children {
			to := &children[i]
			if to.Tag != "to" {
				continue
			}
			encNode := childByTag(to, "enc")
			if encNode == nil {
				continue
			}
			enc, ok := parseOfferEnc(encNode)
			if !ok {
				continue
			}
			v, ok := getAttr(to, "jid")
			if !ok {
				continue
			}
			toJID, ok := attrValueJID(v)
			if !ok {
				continue
			}
			encs = append(encs, OfferRecipientEnc{To: &toJID, Enc: enc})
		}
	}
	if len(encs) == 0 {
		return nil
	}

	var relayData *relay.Data
	if relayNode := relay.FindRelay(call); relayNode != nil {
		if d, ok := relay.ParseData(relayNode); ok {
			relayData = &d
		}
	}
	var bucket, bucketIDs *string
	if metadata := childByTag(offer, "metadata"); metadata != nil {
		ma := newAttrParser(metadata)
		bucket = ma.optionalStringPtr("peer_abtest_bucket")
		bucketIDs = ma.optionalStringPtr("peer_abtest_bucket_id_list")
	}
	var peerDevice *GroupCallDevice
	if capability := childByTag(offer, "capability"); capability != nil {
		device := NewGroupCallDevice(peer)
		if s, ok := getAttrString(capability, "ver"); ok {
			if v, ok := parseRustUint(s, 32); ok {
				ver := uint32(v)
				device.CapabilityVersion = &ver
			}
		}
		b, _ := contentBytes(capability)
		device.Capability = cloneBytes(b)
		peerDevice = &device
	}
	return &MediaOffer{
		Encs:                   encs,
		Relay:                  relayData,
		PeerABTestBucket:       bucket,
		PeerABTestBucketIDList: bucketIDs,
		PeerDevice:             peerDevice,
	}
}

func parseOfferEnc(encNode *waBinary.Node) (OfferEnc, bool) {
	b, ok := contentBytes(encNode)
	if !ok {
		return OfferEnc{}, false
	}
	encType := "pkmsg"
	if s, ok := getAttrString(encNode, "type"); ok {
		encType = s
	}
	version := uint8(2)
	if s, ok := getAttrString(encNode, "v"); ok {
		if v, ok := parseRustUint(s, 8); ok {
			version = uint8(v)
		}
	}
	return OfferEnc{EncType: encType, Version: version, Ciphertext: cloneBytes(b)}, true
}

func parseVideoOrientation(node *waBinary.Node) *uint8 {
	s, ok := getAttrString(node, "device_orientation")
	if !ok {
		return nil
	}
	v, ok := parseRustUint(s, 8)
	if !ok || v > 3 {
		return nil
	}
	o := uint8(v)
	return &o
}

func parseAudioCodec(node *waBinary.Node) (CallAudioCodec, error) {
	a := newAttrParser(node)
	enc, err := a.requiredString("enc")
	if err != nil {
		return CallAudioCodec{}, &CallParseError{Kind: CallParseMissingAudioEncoding, Err: err}
	}
	rateRaw, ok := a.optionalU64("rate")
	if !ok {
		return CallAudioCodec{}, &CallParseError{Kind: CallParseInvalidAudioRate, Encoding: enc}
	}
	if rateRaw > 0xffffffff {
		return CallAudioCodec{}, &CallParseError{Kind: CallParseAudioRateOverflow, Encoding: enc, Rate: rateRaw}
	}
	if err := a.finish(); err != nil {
		return CallAudioCodec{}, &CallParseError{Kind: CallParseAttributes, Node: "audio", Err: err}
	}
	return CallAudioCodec{Enc: enc, Rate: uint32(rateRaw)}, nil
}

func parseAudioChildren(node *waBinary.Node) ([]CallAudioCodec, error) {
	audio := []CallAudioCodec{}
	children := nodeChildren(node)
	for i := range children {
		if children[i].Tag != "audio" {
			continue
		}
		codec, err := parseAudioCodec(&children[i])
		if err != nil {
			return nil, err
		}
		audio = append(audio, codec)
	}
	return audio, nil
}

func finishCallAttrs(attrs *attrParser, node string) error {
	if err := attrs.finish(); err != nil {
		return &CallParseError{Kind: CallParseAttributes, Node: node, Err: err}
	}
	return nil
}

func groupErr(err error) error {
	return &CallParseError{Kind: CallParseGroup, Err: err}
}

func parseAction(node *waBinary.Node, actionTag CallActionTag) (CallAction, error) {
	attrs := newAttrParser(node)
	callID, err := attrs.requiredString("call-id")
	if err != nil {
		return nil, &CallParseError{Kind: CallParseMissingCallID, Node: node.Tag, Err: err}
	}
	callCreator, ok := attrs.optionalJID("call-creator")
	if !ok {
		return nil, &CallParseError{Kind: CallParseMissingCallCreator, Node: node.Tag}
	}
	ref := CallRef{CallID: callID, CallCreator: callCreator}

	switch actionTag {
	case ActionGroupUpdate:
		update, err := ParseGroupUpdate(node)
		if err != nil {
			return nil, groupErr(err)
		}
		return GroupUpdateAction{Update: update}, nil
	case ActionEncRekey:
		rekey, err := ParseGroupEncRekey(node)
		if err != nil {
			return nil, groupErr(err)
		}
		return EncRekeyAction{Rekey: rekey}, nil
	case ActionWaitingRoomUpdate:
		room, err := ParseWaitingRoomUpdate(node)
		if err != nil {
			return nil, groupErr(err)
		}
		return WaitingRoomUpdateAction{Room: room}, nil
	case ActionRaiseHand:
		raised, err := ParseRaiseHand(node)
		if err != nil {
			return nil, groupErr(err)
		}
		return RaiseHandAction{CallRef: ref, Raised: raised}, nil
	case ActionScreenShare:
		share, err := ParseScreenShare(node)
		if err != nil {
			return nil, groupErr(err)
		}
		return ScreenShareAction{CallRef: ref, ScreenShare: share}, nil
	case ActionOffer:
		callerPN := attrs.optionalJIDPtr("caller_pn")
		countryCode := attrs.optionalStringPtr("caller_country_code")
		deviceClass := attrs.optionalStringPtr("device_class")
		joinableRaw, _ := attrs.optionalString("joinable")
		groupJID := attrs.optionalJIDPtr("group-jid")
		if err := finishCallAttrs(attrs, "offer"); err != nil {
			return nil, err
		}
		isVideo := childByTag(node, "video") != nil
		audio, err := parseAudioChildren(node)
		if err != nil {
			return nil, err
		}
		return OfferAction{
			CallRef:           ref,
			CallerPN:          callerPN,
			CallerCountryCode: countryCode,
			DeviceClass:       deviceClass,
			Joinable:          joinableRaw == "1",
			IsVideo:           isVideo,
			Audio:             audio,
			GroupJID:          groupJID,
		}, nil
	case ActionOfferNotice:
		media, _ := attrs.optionalString("media")
		kind, _ := attrs.optionalString("type")
		if err := finishCallAttrs(attrs, "offer_notice"); err != nil {
			return nil, err
		}
		return OfferNoticeAction{CallRef: ref, IsVideo: media == "video", IsGroup: kind == "group"}, nil
	case ActionPreAccept:
		if err := finishCallAttrs(attrs, "preaccept"); err != nil {
			return nil, err
		}
		audio, err := parseAudioChildren(node)
		if err != nil {
			return nil, err
		}
		return PreAcceptAction{CallRef: ref, Audio: audio}, nil
	case ActionTransport:
		round := attrs.optionalStringPtr("p2p-cand-round")
		messageType := attrs.optionalStringPtr("transport-message-type")
		if err := finishCallAttrs(attrs, "transport"); err != nil {
			return nil, err
		}
		return TransportAction{CallRef: ref, P2PCandRound: round, TransportMessageType: messageType}, nil
	case ActionRelayLatency:
		if err := finishCallAttrs(attrs, "relaylatency"); err != nil {
			return nil, err
		}
		return RelayLatencyAction{CallRef: ref}, nil
	case ActionAccept:
		if err := finishCallAttrs(attrs, "accept"); err != nil {
			return nil, err
		}
		audio, err := parseAudioChildren(node)
		if err != nil {
			return nil, err
		}
		return AcceptAction{CallRef: ref, Audio: audio}, nil
	case ActionReject:
		reason := attrs.optionalStringPtr("reason")
		if err := finishCallAttrs(attrs, "reject"); err != nil {
			return nil, err
		}
		return RejectAction{CallRef: ref, Reason: reason}, nil
	case ActionVideoState:
		s, ok := attrs.optionalString("state")
		if !ok {
			return nil, &CallParseError{Kind: CallParseInvalidVideoState}
		}
		stateRaw, ok := parseRustInt(s, 32)
		if !ok {
			return nil, &CallParseError{Kind: CallParseInvalidVideoState}
		}
		orientation := parseVideoOrientation(node)
		dec := attrs.optionalStringPtr("dec")
		attrs.optionalString("voip_settings")
		if err := finishCallAttrs(attrs, "video"); err != nil {
			return nil, err
		}
		return VideoStateAction{CallRef: ref, State: VideoStateFromCode(int32(stateRaw)), Orientation: orientation, Dec: dec}, nil
	default:
		reason := attrs.optionalStringPtr("reason")
		var duration, audioDuration *uint32
		if v, ok := attrs.optionalU64("duration"); ok && v <= 0xffffffff {
			d := uint32(v)
			duration = &d
		}
		if v, ok := attrs.optionalU64("audio_duration"); ok && v <= 0xffffffff {
			d := uint32(v)
			audioDuration = &d
		}
		if err := finishCallAttrs(attrs, "terminate"); err != nil {
			return nil, err
		}
		return TerminateAction{CallRef: ref, Reason: reason, Duration: duration, AudioDuration: audioDuration}, nil
	}
}

func BuildOfferAckReceipt(call *IncomingCall, ownAD *types.JID) *waBinary.Node {
	offer, ok := call.Action.(OfferAction)
	if !ok {
		return nil
	}
	receipt := newNode("receipt").attr("to", call.From).attr("id", call.StanzaID)
	if ownAD != nil {
		receipt.attr("from", *ownAD)
	}
	offerNode := newNode("offer").attr("call-id", offer.CallID).attr("call-creator", offer.CallCreator).build()
	n := receipt.children(offerNode).build()
	return &n
}

var CapabilityOffer = [7]byte{0x01, 0x05, 0xf7, 0x09, 0xe0, 0xbb, 0x13}

var CapabilityPreaccept = [7]byte{0x01, 0x05, 0xf7, 0x09, 0xe0, 0xbb, 0x07}

var DefaultAudioRates = []string{"8000", "16000"}

var CapabilityVideoOffer = [7]byte{0x01, 0x05, 0xf7, 0x09, 0xe0, 0xbb, 0x53}

const CapabilityIndexMLowV1 uint32 = 31

const (
	capabilityVersion   uint32 = 1
	capabilityHeaderLen        = 2
)

func withoutMLowCapability(capability [7]byte) [7]byte {
	capability[5] &= 0x7f
	return capability
}

var (
	CapabilityStandardOpusOffer      = withoutMLowCapability(CapabilityOffer)
	CapabilityStandardOpusPreaccept  = withoutMLowCapability(CapabilityPreaccept)
	CapabilityStandardOpusVideoOffer = withoutMLowCapability(CapabilityVideoOffer)
)

type CapabilityBit uint8

const (
	CapabilitySet CapabilityBit = iota
	CapabilityClear
	CapabilityUnknown
)

func (b CapabilityBit) String() string {
	switch b {
	case CapabilitySet:
		return "Set"
	case CapabilityClear:
		return "Clear"
	default:
		return "Unknown"
	}
}

func ReadCapabilityBit(version *uint32, capability []byte, index uint32) CapabilityBit {
	if version == nil || *version < capabilityVersion {
		return CapabilityClear
	}
	if len(capability) < 1 || uint32(capability[0]) != capabilityVersion {
		return CapabilityClear
	}
	if len(capability) < 2 {
		return CapabilityClear
	}
	declaredLen := int(capability[1])
	mask := capability[capabilityHeaderLen:]
	if declaredLen > len(mask) {
		return CapabilityClear
	}
	b := int(index/8) & 31
	mask = mask[:declaredLen]
	if b >= len(mask) {
		return CapabilityClear
	}
	if mask[b]&(1<<(index%8)) != 0 {
		return CapabilitySet
	}
	return CapabilityClear
}

func MLowAfterPeerCapability(local bool, peer CapabilityBit) bool {
	return local && peer != CapabilityClear
}

const (
	TerminateReasonAcceptedElsewhere = "accepted_elsewhere"
	TerminateReasonRejectedElsewhere = "rejected_elsewhere"
	TerminateReasonTimeout           = "timeout"
	TerminateReasonGroupCallEnded    = "group_call_ended"
	RejectReasonBusy                 = "busy"
	RejectReasonEnc                  = "enc"
)

func EncodeLatency(rttMs uint32) string {
	return strconv.FormatUint(uint64(0x0200_0000+rttMs), 10)
}

type OfferDeviceKey struct {
	DeviceJID  types.JID
	Ciphertext []byte
	EncType    string
}

type OfferParams struct {
	CallID         string
	To             types.JID
	CallCreator    types.JID
	DeviceKeys     []OfferDeviceKey
	PrivacyToken   []byte
	Capability     []byte
	DeviceIdentity []byte
	ID             *string
	MultiDevice    bool
	Video          bool
	AudioRates     []string
}

func BuildOffer(p *OfferParams) waBinary.Node {
	var children []waBinary.Node
	if p.PrivacyToken != nil {
		children = append(children, newNode("privacy").bytes(p.PrivacyToken).build())
	}
	for _, rate := range p.AudioRates {
		children = append(children, audioOpus(rate))
	}
	if p.Video {
		children = append(children, videoOfferNode())
	}
	children = append(children, newNode("net").attr("medium", "3").build())
	if p.Capability != nil {
		children = append(children, capabilityNode(p.Capability))
	}
	if len(p.DeviceKeys) > 1 || p.MultiDevice {
		tos := make([]waBinary.Node, 0, len(p.DeviceKeys))
		for i := range p.DeviceKeys {
			tos = append(tos, newNode("to").attr("jid", p.DeviceKeys[i].DeviceJID).children(encNode(&p.DeviceKeys[i])).build())
		}
		children = append(children, newNode("destination").children(tos...).build())
	} else if len(p.DeviceKeys) == 1 {
		children = append(children, encNode(&p.DeviceKeys[0]))
	}
	children = append(children, encoptNode())
	if p.DeviceIdentity != nil {
		children = append(children, newNode("device-identity").bytes(p.DeviceIdentity).build())
	}
	return callWrap(p.To, p.ID, offerAction("offer", p.CallID, p.CallCreator, children))
}

func encNode(dk *OfferDeviceKey) waBinary.Node {
	return newNode("enc").attr("v", "2").attr("type", dk.EncType).attr("count", "0").bytes(dk.Ciphertext).build()
}

const (
	standardOpusPT120Settings = `{"encode":{"use_mlow_codec_v1":"false"},"options":{"enable_48khz_rtp_clock":"false"}}`
	standardOpusPT111Settings = `{"encode":{"use_mlow_codec_v1":"false"},"options":{"enable_48khz_rtp_clock":"true"}}`
)

func StandardOpusVoipSettings(enable48kHzRTPClock bool) []byte {
	if enable48kHzRTPClock {
		return []byte(standardOpusPT111Settings)
	}
	return []byte(standardOpusPT120Settings)
}

type AcceptParams struct {
	CallID                 string
	To                     types.JID
	ID                     string
	CallCreator            types.JID
	AudioRates             []string
	RelayTE                []byte
	RTE                    []byte
	VoipSettings           []byte
	Capability             []byte
	Video                  bool
	PeerABTestBucket       *string
	PeerABTestBucketIDList *string
}

func BuildAccept(p *AcceptParams) waBinary.Node {
	var children []waBinary.Node
	for _, rate := range p.AudioRates {
		children = append(children, audioOpus(rate))
	}
	if p.Video {
		children = append(children, videoAcceptNode())
	}
	if p.RelayTE != nil {
		children = append(children, newNode("te").attr("priority", "2").bytes(p.RelayTE).build())
	}
	children = append(children, newNode("net").attr("medium", "2").build(), encoptNode())
	if p.PeerABTestBucket != nil || p.PeerABTestBucketIDList != nil {
		metadata := newNode("metadata")
		if p.PeerABTestBucket != nil {
			metadata.attr("peer_abtest_bucket", *p.PeerABTestBucket)
		}
		if p.PeerABTestBucketIDList != nil {
			metadata.attr("peer_abtest_bucket_id_list", *p.PeerABTestBucketIDList)
		}
		children = append(children, metadata.build())
	}
	if p.Capability != nil {
		children = append(children, capabilityNode(p.Capability))
	}
	if p.RTE != nil {
		children = append(children, newNode("rte").bytes(p.RTE).build())
	}
	if p.VoipSettings != nil {
		children = append(children, newNode("voip_settings").attr("uncompressed", "1").bytes(p.VoipSettings).build())
	}
	id := p.ID
	return callWrap(p.To, &id, offerAction("accept", p.CallID, p.CallCreator, children))
}

const (
	initialDeviceOrientation = "0"
	videoEncH264             = "h.264"
	videoDecH264             = "H264"
)

func videoOfferNode() waBinary.Node {
	return newNode("video").
		attr("enc", videoEncH264).
		attr("dec", videoDecH264).
		attr("screen_width", "0").
		attr("screen_height", "0").
		attr("device_orientation", initialDeviceOrientation).
		build()
}

func videoAcceptNode() waBinary.Node {
	return newNode("video").attr("dec", videoDecH264).attr("device_orientation", initialDeviceOrientation).build()
}

func videoPreacceptNode() waBinary.Node {
	return newNode("video").
		attr("dec", videoDecH264).
		attr("device_orientation", initialDeviceOrientation).
		attr("screen_width", "0").
		attr("screen_height", "0").
		build()
}

func audioOpus(rate string) waBinary.Node {
	return newNode("audio").attr("enc", "opus").attr("rate", rate).build()
}

func encoptNode() waBinary.Node {
	return newNode("encopt").attr("keygen", "2").build()
}

func capabilityNode(blob []byte) waBinary.Node {
	return newNode("capability").attr("ver", "1").bytes(blob).build()
}

func BuildPreaccept(callID string, to, callCreator types.JID, wrapperID string, audioRates []string, video bool) waBinary.Node {
	capability := CapabilityPreaccept
	if video {
		capability = CapabilityOffer
	}
	return BuildPreacceptWithCapability(callID, to, callCreator, wrapperID, audioRates, capability[:], video)
}

func BuildPreacceptWithCapability(callID string, to, callCreator types.JID, wrapperID string, audioRates []string, capability []byte, video bool) waBinary.Node {
	var children []waBinary.Node
	for _, rate := range audioRates {
		children = append(children, audioOpus(rate))
	}
	if video {
		children = append(children, videoPreacceptNode())
	}
	children = append(children, encoptNode(), capabilityNode(capability))
	return callWrap(to, &wrapperID, offerAction("preaccept", callID, callCreator, children))
}

type TransportParams struct {
	CallID               string
	To                   types.JID
	CallCreator          types.JID
	P2PCandRound         *string
	TransportMessageType *string
	RelayTE              []byte
}

func BuildTransport(p *TransportParams) waBinary.Node {
	action := newNode("transport").attr("call-id", p.CallID).attr("call-creator", p.CallCreator)
	if p.P2PCandRound != nil {
		action.attr("p2p-cand-round", *p.P2PCandRound)
	}
	if p.TransportMessageType != nil {
		action.attr("transport-message-type", *p.TransportMessageType)
	}
	var children []waBinary.Node
	if p.RelayTE != nil {
		children = append(children, newNode("te").attr("priority", "1").bytes(p.RelayTE).build())
	}
	net := newNode("net").attr("medium", "2")
	if p.TransportMessageType == nil || *p.TransportMessageType != "9" {
		net.attr("protocol", "0")
	}
	children = append(children, net.build())
	return callWrap(p.To, nil, action.children(children...).build())
}

type RelayLatencyParams struct {
	CallID       string
	To           types.JID
	CallCreator  types.JID
	LatencyMs    uint32
	RelayName    string
	AddressBytes []byte
	Devices      []types.JID
}

func BuildRelayLatency(p *RelayLatencyParams) waBinary.Node {
	children := []waBinary.Node{
		newNode("te").attr("latency", EncodeLatency(p.LatencyMs)).attr("relay_name", p.RelayName).bytes(p.AddressBytes).build(),
	}
	if len(p.Devices) > 0 {
		children = append(children, destinationTo(p.Devices))
	}
	return callWrap(p.To, nil, offerAction("relaylatency", p.CallID, p.CallCreator, children))
}

type RelayLatencyReportParams struct {
	CallID      string
	To          types.JID
	CallCreator types.JID
	Entries     []relay.LatencyEntry
	Devices     []types.JID
}

func BuildRelayLatencyReport(p *RelayLatencyReportParams) (waBinary.Node, error) {
	if len(p.Entries) > MaxRelayLatencyEntries {
		return waBinary.Node{}, ErrTooManyRelayLatencyEntries
	}
	children := make([]waBinary.Node, 0, len(p.Entries)+1)
	for i := range p.Entries {
		entry := &p.Entries[i]
		if len(entry.Address) != 6 && len(entry.Address) != 18 {
			return waBinary.Node{}, ErrInvalidRelayLatencyAddressLength
		}
		te := newNode("te").
			attr(entry.Kind.String(), strconv.FormatInt(int64(int32(entry.Latency.Raw())), 10)).
			bytes(entry.Address)
		if entry.RelayName != nil {
			te.attr("relay_name", *entry.RelayName)
		}
		children = append(children, te.build())
	}
	if len(p.Devices) > 0 {
		children = append(children, destinationTo(p.Devices))
	}
	return callWrap(p.To, nil, offerAction("relaylatency", p.CallID, p.CallCreator, children)), nil
}

func BuildHeartbeat(callID string, callCreator types.JID, wrapperID string) waBinary.Node {
	action := newNode("heartbeat").attr("call-id", callID).attr("call-creator", callCreator).build()
	return newNode("call").attr("to", callID+"@call").attr("id", wrapperID).children(action).build()
}

type TerminateParams struct {
	CallID      string
	To          types.JID
	ID          *string
	CallCreator types.JID
	Reason      *string
}

func BuildTerminate(p *TerminateParams) waBinary.Node {
	action := newNode("terminate").attr("call-id", p.CallID).attr("call-creator", p.CallCreator)
	if p.Reason != nil {
		action.attr("reason", *p.Reason)
	}
	return callWrap(p.To, p.ID, action.build())
}

type VideoStateParams struct {
	CallID            string
	To                types.JID
	ID                string
	CallCreator       types.JID
	State             VideoState
	Dec               *string
	DeviceOrientation *uint8
}

func BuildVideoState(p *VideoStateParams) waBinary.Node {
	action := newNode("video").
		attr("call-id", p.CallID).
		attr("call-creator", p.CallCreator).
		attr("state", strconv.FormatInt(int64(p.State.Code()), 10))
	if p.Dec != nil {
		action.attr("dec", *p.Dec)
	}
	if p.State == VideoUpgradeRequestV2 {
		action.attr("voip_settings", "video")
	}
	if p.DeviceOrientation != nil {
		action.attr("device_orientation", strconv.FormatUint(uint64(*p.DeviceOrientation), 10))
	}
	id := p.ID
	return callWrap(p.To, &id, action.build())
}

func BuildCallVideoAck(call *IncomingCall, original *waBinary.Node) *waBinary.Node {
	if call.StanzaID == "" {
		return nil
	}
	return buildTypedCallAck(original, "video")
}

func buildTypedCallAck(original *waBinary.Node, actionType string) *waBinary.Node {
	if original.Tag != "call" || actionType == "" {
		return nil
	}
	id, ok := getAttr(original, "id")
	if !ok {
		return nil
	}
	from, ok := getAttr(original, "from")
	if !ok {
		return nil
	}
	ack := newNode("ack").attr("class", "call").attr("id", id).attr("to", from).attr("type", actionType)
	if participant, ok := getAttr(original, "participant"); ok {
		participantStr, _ := attrValueString(participant)
		fromStr, _ := attrValueString(from)
		if participantStr != fromStr {
			ack.attr("participant", participant)
		}
	}
	if recipient, ok := getAttr(original, "recipient"); ok {
		ack.attr("recipient", recipient)
	}
	n := ack.build()
	return &n
}

func BuildMuteV2(callID string, to, callCreator types.JID, wrapperID string, muted bool) waBinary.Node {
	state := "0"
	if muted {
		state = "1"
	}
	action := newNode("mute_v2").attr("call-id", callID).attr("call-creator", callCreator).attr("mute-state", state).build()
	return callWrap(to, &wrapperID, action)
}

func BuildReject(callID string, to, callCreator types.JID, wrapperID string) waBinary.Node {
	action := newNode("reject").attr("call-id", callID).attr("call-creator", callCreator).attr("count", "0").build()
	return callWrap(to, &wrapperID, action)
}

func offerAction(tag, callID string, callCreator types.JID, children []waBinary.Node) waBinary.Node {
	return newNode(tag).attr("call-id", callID).attr("call-creator", callCreator).children(children...).build()
}

func destinationTo(devices []types.JID) waBinary.Node {
	tos := make([]waBinary.Node, 0, len(devices))
	for _, jid := range devices {
		tos = append(tos, newNode("to").attr("jid", jid).build())
	}
	return newNode("destination").children(tos...).build()
}

func callWrap(to types.JID, id *string, action waBinary.Node) waBinary.Node {
	call := newNode("call").attr("to", to)
	if id != nil {
		call.attr("id", *id)
	}
	return call.children(action).build()
}
