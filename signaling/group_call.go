package signaling

import (
	"bytes"
	"strconv"
	"strings"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

const (
	maxRelayTokens                = 64
	maxWaitingRoomUsers           = 128
	maxWaitingRoomRetainedBytes   = 1024 * 1024
	groupInviteAudioRate          = "16000"
	activeGroupAudioRate          = "16000"
	callLinkJoinAudioRate         = "16000"
	groupVideoOfferScreenWidth    = "1920"
	groupVideoOfferScreenHeight   = "1080"
	callLinkJoinDeviceOrientation = "0"
)

func callJID(callID string) types.JID {
	return types.JID{User: callID, Server: CallServer}
}

type InitialGroupOfferParams struct {
	CallID       string
	ID           string
	CallCreator  types.JID
	GroupJID     *types.JID
	Participants []GroupCallParticipant
	AudioRate    uint32
	Video        bool
}

type GroupInviteOfferParams struct {
	CallID            string
	ID                string
	To                types.JID
	CallCreator       types.JID
	TargetDevices     []types.JID
	Participants      []GroupCallParticipant
	Video             bool
	DeviceOrientation uint8
}

type GroupEncRekeyParams struct {
	CallID         string
	ID             string
	To             types.JID
	CallCreator    types.JID
	TransactionID  uint32
	DeviceKey      *OfferDeviceKey
	DeviceIdentity []byte
}

func BuildActiveGroupPreaccept(callID string, callCreator types.JID, requestID string, video bool) (waBinary.Node, error) {
	if err := validateCallIdentity(callID, requestID, callCreator); err != nil {
		return waBinary.Node{}, err
	}
	return BuildPreaccept(callID, callJID(callID), callCreator, requestID, []string{activeGroupAudioRate}, video), nil
}

func BuildActiveGroupAccept(callID string, callCreator types.JID, requestID string, video bool) (waBinary.Node, error) {
	if err := validateCallIdentity(callID, requestID, callCreator); err != nil {
		return waBinary.Node{}, err
	}
	return BuildAccept(&AcceptParams{
		CallID:      callID,
		To:          callJID(callID),
		ID:          requestID,
		CallCreator: callCreator,
		AudioRates:  []string{activeGroupAudioRate},
		Video:       video,
	}), nil
}

func BuildInitialGroupOffer(p *InitialGroupOfferParams) (waBinary.Node, error) {
	if err := validateCallIdentity(p.CallID, p.ID, p.CallCreator); err != nil {
		return waBinary.Node{}, err
	}
	minRemote := GroupCallMinRemoteParticipants(p.GroupJID != nil)
	if len(p.Participants) < 1+minRemote {
		if p.GroupJID != nil {
			return waBinary.Node{}, groupBuildErr(GroupBuildGroupOfferNeedsRemote)
		}
		return waBinary.Node{}, groupBuildErr(GroupBuildOfferNeedsTwoRemotes)
	}
	if len(p.Participants) > GroupCallMaxParticipants {
		return waBinary.Node{}, &GroupCallBuildError{Kind: GroupBuildTooManyParticipants, Actual: len(p.Participants)}
	}
	if p.AudioRate == 0 {
		return waBinary.Node{}, groupBuildErr(GroupBuildInvalidAudioRate)
	}
	creator := p.CallCreator
	users, err := buildGroupUsers(p.Participants, &creator, p.Video)
	if err != nil {
		return waBinary.Node{}, err
	}
	children := []waBinary.Node{audioOpus(strconv.FormatUint(uint64(p.AudioRate), 10))}
	if p.Video {
		children = append(children, groupVideoOfferNode(0))
	}
	children = append(children,
		newNode("net").attr("medium", "3").build(),
		newNode("group_info").children(users...).build(),
	)
	action := groupCallAction("offer", p.CallID, p.CallCreator, children)
	if p.GroupJID != nil {
		if p.GroupJID.Server != types.GroupServer {
			return waBinary.Node{}, groupBuildErr(GroupBuildInvalidGroupJID)
		}
		action.Attrs["group-jid"] = *p.GroupJID
	}
	return groupCallWrap(callJID(p.CallID), p.ID, action), nil
}

func BuildGroupInviteOffer(p *GroupInviteOfferParams) (waBinary.Node, error) {
	if err := validateCallIdentity(p.CallID, p.ID, p.CallCreator); err != nil {
		return waBinary.Node{}, err
	}
	if p.To.User == "" {
		return waBinary.Node{}, groupBuildErr(GroupBuildMissingInviteTarget)
	}
	if len(p.TargetDevices) == 0 {
		return waBinary.Node{}, groupBuildErr(GroupBuildMissingInviteDevices)
	}
	if len(p.Participants) == 0 {
		return waBinary.Node{}, groupBuildErr(GroupBuildMissingInviteRoster)
	}
	if p.DeviceOrientation > 3 {
		return waBinary.Node{}, groupBuildErr(GroupBuildInvalidOrientation)
	}
	children := []waBinary.Node{audioOpus(groupInviteAudioRate)}
	if p.Video {
		children = append(children, groupVideoOfferNode(p.DeviceOrientation))
	}
	children = append(children, newNode("net").attr("medium", "2").build(), destinationTo(p.TargetDevices))
	users, err := buildGroupUsers(p.Participants, nil, false)
	if err != nil {
		return waBinary.Node{}, err
	}
	children = append(children, newNode("group_info").children(users...).build())
	return groupCallWrap(p.To, p.ID, groupCallAction("offer", p.CallID, p.CallCreator, children)), nil
}

func validateCallIdentity(callID, id string, creator types.JID) error {
	if callID == "" {
		return groupBuildErr(GroupBuildMissingCallID)
	}
	if id == "" {
		return groupBuildErr(GroupBuildMissingStanzaID)
	}
	if creator.User == "" {
		return groupBuildErr(GroupBuildMissingCreator)
	}
	return nil
}

func buildGroupUsers(participants []GroupCallParticipant, videoCreator *types.JID, video bool) ([]waBinary.Node, error) {
	users := make([]waBinary.Node, 0, len(participants))
	for pi := range participants {
		participant := &participants[pi]
		if participant.JID.User == "" {
			return nil, &GroupCallBuildError{Kind: GroupBuildMissingParticipantJID, Participant: pi}
		}
		if len(participant.Devices) == 0 {
			return nil, &GroupCallBuildError{Kind: GroupBuildMissingParticipantDevices, Participant: pi}
		}
		devices := make([]waBinary.Node, 0, len(participant.Devices))
		for di := range participant.Devices {
			device := &participant.Devices[di]
			if device.JID.User == "" {
				return nil, &GroupCallBuildError{Kind: GroupBuildMissingParticipantDeviceJID, Participant: pi, Device: di}
			}
			builder := newNode("device").attr("jid", device.JID)
			if len(device.Capability) > 0 {
				capability := device.Capability
				if video && videoCreator != nil && jidEqual(toNonAD(*videoCreator), toNonAD(device.JID)) {
					switch {
					case bytes.Equal(device.Capability, CapabilityOffer[:]):
						capability = CapabilityVideoOffer[:]
					case bytes.Equal(device.Capability, CapabilityStandardOpusOffer[:]):
						capability = CapabilityStandardOpusVideoOffer[:]
					}
				}
				capNode := newNode("capability")
				if device.CapabilityVersion != nil {
					capNode.attr("ver", strconv.FormatUint(uint64(*device.CapabilityVersion), 10))
				}
				builder.children(capNode.bytes(capability).build())
			}
			devices = append(devices, builder.build())
		}
		builder := newNode("user").attr("jid", participant.JID)
		if participant.State != nil {
			builder.attr("state", *participant.State)
		}
		users = append(users, builder.children(devices...).build())
	}
	return users, nil
}

func ParseGroupInviteSnapshot(offer *waBinary.Node) (*GroupCallUpdate, error) {
	return parseGroupSnapshot(offer, envelopeOffer)
}

func ParseGroupUpdate(node *waBinary.Node) (*GroupCallUpdate, error) {
	update, err := parseGroupSnapshot(node, envelopeUpdate)
	if err != nil {
		return nil, err
	}
	if update == nil {
		return nil, groupParseErr(GroupParseMissingGroupInfo)
	}
	return update, nil
}

func ParseInitialGroupCallAck(node *waBinary.Node) (*GroupCallUpdate, error) {
	return parseGroupSnapshot(node, envelopeAck)
}

type groupSnapshotEnvelope uint8

const (
	envelopeOffer groupSnapshotEnvelope = iota
	envelopeUpdate
	envelopeAck
)

type offerAckStatusKind uint8

const (
	offerAckSuccess offerAckStatusKind = iota
	offerAckMultiStatus
	offerAckRefused
)

func offerAckStatus(node *waBinary.Node) (offerAckStatusKind, string) {
	status, ok := getAttrString(node, "error")
	if !ok || status == "" {
		return offerAckSuccess, ""
	}
	switch status {
	case "0":
		return offerAckSuccess, ""
	case "207":
		return offerAckMultiStatus, ""
	default:
		return offerAckRefused, status
	}
}

func parseGroupSnapshot(node *waBinary.Node, envelope groupSnapshotEnvelope) (*GroupCallUpdate, error) {
	var expectedTag string
	switch envelope {
	case envelopeOffer:
		expectedTag = ActionOffer.String()
	case envelopeUpdate:
		expectedTag = ActionGroupUpdate.String()
	default:
		expectedTag = "ack"
	}
	if node.Tag != expectedTag {
		return nil, groupParseErr(GroupParseInvalidSnapshotEnvelope)
	}
	if envelope == envelopeAck {
		if kind, code := offerAckStatus(node); kind == offerAckRefused {
			return nil, &GroupCallParseError{Kind: GroupParseOfferRejected, Code: code}
		}
	}
	groupInfo := childByTag(node, "group_info")
	if groupInfo == nil {
		if envelope == envelopeUpdate {
			return nil, groupParseErr(GroupParseMissingGroupInfo)
		}
		return nil, nil
	}
	identityNode := node
	if envelope == envelopeAck {
		identityNode = groupInfo
	}
	attrs := newAttrParser(identityNode)
	callID, err := groupRequiredString(attrs, "call-id")
	if err != nil {
		return nil, err
	}
	callCreator, err := groupRequiredJID(attrs, "call-creator")
	if err != nil {
		return nil, err
	}
	if envelope == envelopeUpdate {
		if err := groupFinishAttrs(attrs); err != nil {
			return nil, err
		}
	}
	update, err := parseGroupInfo(groupInfo, envelope, callID, callCreator)
	if err != nil {
		return nil, err
	}
	switch envelope {
	case envelopeOffer:
		if groupJID, ok := attrs.optionalJID("group-jid"); ok {
			if update.GroupJID != nil && !jidEqual(*update.GroupJID, groupJID) {
				return nil, groupParseErr(GroupParseGroupJIDMismatch)
			}
			update.GroupJID = &groupJID
		}
		groupAttrs := newAttrParser(groupInfo)
		if groupCallID, ok := groupAttrs.optionalString("call-id"); ok && groupCallID != update.CallID {
			return nil, groupParseErr(GroupParseCallIDMismatch)
		}
		if groupCreator, ok := groupAttrs.optionalJID("call-creator"); ok && !jidEqual(groupCreator, update.CallCreator) {
			return nil, groupParseErr(GroupParseCreatorMismatch)
		}
		if joinable, ok := attrs.optionalString("joinable"); ok {
			update.Joinable = joinable == "1"
		}
	case envelopeUpdate:
		if av := childByTag(node, "av_upgrade"); av != nil {
			s, ok := getAttrString(av, "av-upgradable")
			update.AVUpgradable = ok && s == "1"
		} else {
			update.AVUpgradable = false
		}
		relayNode := childByTag(node, "relay")
		if relayNode != nil {
			r, err := parseGroupRelay(relayNode)
			if err != nil {
				return nil, err
			}
			update.Relay = r
		} else {
			update.Relay = nil
		}
	case envelopeAck:
		relayNode := childByTag(node, "relay")
		if relayNode != nil {
			r, err := parseGroupRelay(relayNode)
			if err != nil {
				return nil, err
			}
			update.Relay = r
		} else {
			update.Relay = nil
		}
	}
	return update, nil
}

func parseGroupInfo(node *waBinary.Node, envelope groupSnapshotEnvelope, callID string, callCreator types.JID) (*GroupCallUpdate, error) {
	attrs := newAttrParser(node)
	groupJID := attrs.optionalJIDPtr("group-jid")
	media, err := groupRequiredString(attrs, "media")
	if err != nil {
		return nil, err
	}
	var transactionID, connectedLimit uint32
	if envelope == envelopeAck {
		tx, err := groupOptionalU32(attrs, "transaction-id")
		if err != nil {
			return nil, err
		}
		limit, err := groupOptionalU32(attrs, "connected-limit")
		if err != nil {
			return nil, err
		}
		if tx != nil {
			transactionID = *tx
		}
		if limit != nil {
			connectedLimit = *limit
		}
	} else {
		if transactionID, err = groupRequiredU32(attrs, "transaction-id"); err != nil {
			return nil, err
		}
		if connectedLimit, err = groupRequiredU32(attrs, "connected-limit"); err != nil {
			return nil, err
		}
	}
	joinable := groupBoolAttr(attrs, "joinable")
	rekey := groupBoolAttr(attrs, "rekey")
	participants := []GroupCallParticipant{}
	children := nodeChildren(node)
	for i := range children {
		if children[i].Tag != "user" {
			continue
		}
		participant, err := parseGroupParticipant(&children[i])
		if err != nil {
			return nil, err
		}
		participants = append(participants, participant)
	}
	return &GroupCallUpdate{
		CallID:         callID,
		CallCreator:    callCreator,
		GroupJID:       groupJID,
		TransactionID:  transactionID,
		Media:          media,
		ConnectedLimit: connectedLimit,
		Joinable:       joinable,
		RekeyRequested: rekey,
		Participants:   participants,
	}, nil
}

func parseGroupParticipant(node *waBinary.Node) (GroupCallParticipant, error) {
	attrs := newAttrParser(node)
	jid, err := groupRequiredJID(attrs, "jid")
	if err != nil {
		return GroupCallParticipant{}, err
	}
	pn := attrs.optionalJIDPtr("user_pn")
	var state *string
	if s, ok := attrs.optionalString("state"); ok && s != "" {
		state = &s
	}
	participantType := attrs.optionalStringPtr("type")
	errCode, err := groupOptionalU32(attrs, "error")
	if err != nil {
		return GroupCallParticipant{}, err
	}
	devices := []GroupCallDevice{}
	children := nodeChildren(node)
	for i := range children {
		if children[i].Tag != "device" {
			continue
		}
		device, err := parseGroupDevice(&children[i])
		if err != nil {
			return GroupCallParticipant{}, err
		}
		devices = append(devices, device)
	}
	return GroupCallParticipant{
		JID:             jid,
		PN:              pn,
		State:           state,
		ParticipantType: participantType,
		Error:           errCode,
		Devices:         devices,
	}, nil
}

func parseGroupDevice(node *waBinary.Node) (GroupCallDevice, error) {
	attrs := newAttrParser(node)
	jid, err := groupRequiredJID(attrs, "jid")
	if err != nil {
		return GroupCallDevice{}, err
	}
	platform := attrs.optionalStringPtr("platform")
	pid, err := groupOptionalU32(attrs, "pid")
	if err != nil {
		return GroupCallDevice{}, err
	}
	var capabilityVersion *uint32
	capability := []byte{}
	if capNode := childByTag(node, "capability"); capNode != nil {
		capabilityVersion, err = groupOptionalU32(newAttrParser(capNode), "ver")
		if err != nil {
			return GroupCallDevice{}, err
		}
		b, _ := contentBytes(capNode)
		capability = cloneBytes(b)
	}
	return GroupCallDevice{
		JID:               jid,
		Platform:          platform,
		PID:               pid,
		CapabilityVersion: capabilityVersion,
		Capability:        capability,
	}, nil
}

func parseGroupRelay(node *waBinary.Node) (*GroupCallRelay, error) {
	attrs := newAttrParser(node)
	transactionID, err := groupOptionalU32(attrs, "transaction-id")
	if err != nil {
		return nil, err
	}
	selfPID, err := groupOptionalU32(attrs, "self_pid")
	if err != nil {
		return nil, err
	}
	uuid, err := groupRequiredString(attrs, "uuid")
	if err != nil {
		return nil, err
	}
	participantUUID, err := groupRequiredString(attrs, "participant_uuid")
	if err != nil {
		return nil, err
	}
	attributePadding := groupBoolAttr(attrs, "attribute_padding")
	warpMITagLen, err := groupOptionalU32(attrs, "warp_mi_tag_len")
	if err != nil {
		return nil, err
	}
	children := nodeChildren(node)
	content := func(tag string) []byte {
		for i := range children {
			if children[i].Tag == tag {
				b, _ := contentBytes(&children[i])
				return cloneBytes(b)
			}
		}
		return []byte{}
	}
	endpoints := []GroupCallRelayEndpoint{}
	for i := range children {
		if children[i].Tag != "te2" {
			continue
		}
		endpoint, err := parseGroupRelayEndpoint(&children[i])
		if err != nil {
			return nil, err
		}
		endpoints = append(endpoints, endpoint)
	}
	return &GroupCallRelay{
		TransactionID:    transactionID,
		SelfPID:          selfPID,
		UUID:             uuid,
		ParticipantUUID:  participantUUID,
		AttributePadding: attributePadding,
		WarpMITagLen:     warpMITagLen,
		Key:              content("key"),
		HBHKey:           content("hbh_key"),
		Tokens:           parseIndexedTokens(children, "token"),
		AuthTokens:       parseIndexedTokens(children, "auth_token"),
		Endpoints:        endpoints,
	}, nil
}

func parseGroupRelayEndpoint(node *waBinary.Node) (GroupCallRelayEndpoint, error) {
	attrs := newAttrParser(node)
	relayID, err := groupRequiredU32(attrs, "relay_id")
	if err != nil {
		return GroupCallRelayEndpoint{}, err
	}
	tokenID, err := groupRequiredU32(attrs, "token_id")
	if err != nil {
		return GroupCallRelayEndpoint{}, err
	}
	authTokenID, err := groupRequiredU32(attrs, "auth_token_id")
	if err != nil {
		return GroupCallRelayEndpoint{}, err
	}
	relayName, err := groupRequiredString(attrs, "relay_name")
	if err != nil {
		return GroupCallRelayEndpoint{}, err
	}
	domainName := attrs.optionalStringPtr("domain_name")
	rttMs, err := groupOptionalU32(attrs, "c2r_rtt")
	if err != nil {
		return GroupCallRelayEndpoint{}, err
	}
	isFNA := groupBoolAttr(attrs, "is_fna")
	b, _ := contentBytes(node)
	address := cloneBytes(b)
	var ipv4 *string
	var port *uint16
	if len(address) == 6 {
		ip := strconv.Itoa(int(address[0])) + "." + strconv.Itoa(int(address[1])) + "." +
			strconv.Itoa(int(address[2])) + "." + strconv.Itoa(int(address[3]))
		p := uint16(address[4])<<8 | uint16(address[5])
		ipv4, port = &ip, &p
	}
	return GroupCallRelayEndpoint{
		RelayID:     relayID,
		TokenID:     tokenID,
		AuthTokenID: authTokenID,
		RelayName:   relayName,
		DomainName:  domainName,
		RTTMs:       rttMs,
		IsFNA:       isFNA,
		Address:     address,
		IPv4:        ipv4,
		Port:        port,
	}, nil
}

func parseIndexedTokens(children []waBinary.Node, tag string) [][]byte {
	values := [][]byte{}
	for i := range children {
		child := &children[i]
		if child.Tag != tag {
			continue
		}
		value, ok := contentBytes(child)
		if !ok {
			continue
		}
		index := uint64(len(values))
		if s, ok := getAttrString(child, "id"); ok {
			if v, ok := parseRustUint(s, 64); ok {
				index = v
			}
		}
		if index >= maxRelayTokens {
			continue
		}
		for uint64(len(values)) <= index {
			values = append(values, []byte{})
		}
		values[index] = cloneBytes(value)
	}
	return values
}

func BuildGroupEncRekey(p *GroupEncRekeyParams) (waBinary.Node, error) {
	return BuildGroupEncRekeyForRole(p, CompanionRole())
}

func BuildGroupEncRekeyForRole(p *GroupEncRekeyParams, role SenderIdentityRole) (waBinary.Node, error) {
	if err := role.Validate(); err != nil {
		return waBinary.Node{}, &GroupCallBuildError{Kind: GroupBuildDeviceIdentity, Err: err}
	}
	deviceIdentity := p.DeviceIdentity
	if role.omitsPrimaryIdentity() {
		deviceIdentity = nil
	}
	if err := validateCallIdentity(p.CallID, p.ID, p.CallCreator); err != nil {
		return waBinary.Node{}, err
	}
	if p.TransactionID == 0 {
		return waBinary.Node{}, groupBuildErr(GroupBuildMissingTransactionID)
	}
	if !jidEqual(p.DeviceKey.DeviceJID, p.To) {
		return waBinary.Node{}, groupBuildErr(GroupBuildEpochTargetMismatch)
	}
	if len(p.DeviceKey.Ciphertext) == 0 {
		return waBinary.Node{}, groupBuildErr(GroupBuildEmptyEpochCiphertext)
	}
	if p.DeviceKey.EncType != "msg" && p.DeviceKey.EncType != "pkmsg" {
		return waBinary.Node{}, groupBuildErr(GroupBuildUnsupportedEpochEncryption)
	}
	if p.DeviceKey.EncType == "pkmsg" && deviceIdentity == nil && role.Kind == SenderRoleCompanion {
		return waBinary.Node{}, groupBuildErr(GroupBuildMissingDeviceIdentity)
	}
	children := []waBinary.Node{
		newNode("encopt").attr("keygen", "2").build(),
		newNode("enc").attr("v", "2").attr("type", p.DeviceKey.EncType).attr("count", "0").bytes(p.DeviceKey.Ciphertext).build(),
	}
	if deviceIdentity != nil {
		children = append(children, newNode("device-identity").bytes(deviceIdentity).build())
	}
	action := newNode(ActionEncRekey.String()).
		attr("call-id", p.CallID).
		attr("call-creator", p.CallCreator).
		attr("transaction-id", strconv.FormatUint(uint64(p.TransactionID), 10)).
		children(children...).
		build()
	return groupCallWrap(p.To, p.ID, action), nil
}

func ParseGroupEncRekey(node *waBinary.Node) (*GroupCallEncRekey, error) {
	if node.Tag != ActionEncRekey.String() {
		return nil, groupParseErr(GroupParseExpectedEncRekey)
	}
	attrs := newAttrParser(node)
	callID, err := groupRequiredString(attrs, "call-id")
	if err != nil {
		return nil, err
	}
	callCreator, err := groupRequiredJID(attrs, "call-creator")
	if err != nil {
		return nil, err
	}
	transactionID, err := groupRequiredU32(attrs, "transaction-id")
	if err != nil {
		return nil, err
	}
	if err := groupFinishAttrs(attrs); err != nil {
		return nil, err
	}
	encopt := childByTag(node, "encopt")
	if encopt == nil {
		return nil, groupParseErr(GroupParseMissingEncopt)
	}
	enc := childByTag(node, "enc")
	if enc == nil {
		return nil, groupParseErr(GroupParseMissingEnc)
	}
	keyGeneration, err := groupRequiredU32(newAttrParser(encopt), "keygen")
	if err != nil {
		return nil, err
	}
	encAttrs := newAttrParser(enc)
	encryptionType, err := groupRequiredString(encAttrs, "type")
	if err != nil {
		return nil, err
	}
	encryptionVersion, err := groupRequiredU32(encAttrs, "v")
	if err != nil {
		return nil, err
	}
	if keyGeneration != 2 || encryptionVersion != 2 || (encryptionType != "msg" && encryptionType != "pkmsg") {
		return nil, groupParseErr(GroupParseUnsupportedEpochEncryption)
	}
	ciphertext, ok := contentBytes(enc)
	if !ok || len(ciphertext) == 0 {
		return nil, groupParseErr(GroupParseMissingCiphertext)
	}
	return &GroupCallEncRekey{
		CallID:            callID,
		CallCreator:       callCreator,
		TransactionID:     transactionID,
		KeyGeneration:     keyGeneration,
		EncryptionType:    encryptionType,
		EncryptionVersion: encryptionVersion,
		Ciphertext:        cloneBytes(ciphertext),
	}, nil
}

func BuildCallLinkCreate(media CallLinkMedia, requestID string) (waBinary.Node, error) {
	return buildCallServiceRequest(requestID, newNode("link_create").attr("media", media.String()).build())
}

func BuildCallLinkQuery(token string, media CallLinkMedia, requestID string) (waBinary.Node, error) {
	if strings.TrimSpace(token) == "" {
		return waBinary.Node{}, groupBuildErr(GroupBuildMissingLinkToken)
	}
	return buildCallServiceRequest(requestID, newNode("link_query").attr("token", token).attr("media", media.String()).build())
}

func BuildCallLinkJoin(token string, media CallLinkMedia, requestID string) (waBinary.Node, error) {
	capability := CapabilityOffer
	if media == CallLinkVideo {
		capability = CapabilityVideoOffer
	}
	return BuildCallLinkJoinWithCapability(token, media, requestID, capability[:])
}

func BuildCallLinkJoinWithCapability(token string, media CallLinkMedia, requestID string, capability []byte) (waBinary.Node, error) {
	if strings.TrimSpace(token) == "" {
		return waBinary.Node{}, groupBuildErr(GroupBuildMissingLinkToken)
	}
	if len(capability) == 0 {
		return waBinary.Node{}, groupBuildErr(GroupBuildMissingLinkCapability)
	}
	children := []waBinary.Node{audioOpus(callLinkJoinAudioRate)}
	if media == CallLinkVideo {
		children = append(children, newNode("video").attr("dec", "H264").attr("device_orientation", callLinkJoinDeviceOrientation).build())
	}
	children = append(children,
		newNode("net").attr("medium", "2").build(),
		newNode("capability").attr("ver", "1").bytes(capability).build(),
	)
	return buildCallServiceRequest(requestID, newNode("link_join").attr("token", token).attr("media", media.String()).children(children...).build())
}

func buildCallServiceRequest(requestID string, action waBinary.Node) (waBinary.Node, error) {
	if requestID == "" {
		return waBinary.Node{}, groupBuildErr(GroupBuildMissingRequestID)
	}
	return groupCallWrap(callJID(""), requestID, action), nil
}

func ParseCallLinkCreateAck(node *waBinary.Node) (CallLink, error) {
	child, err := validatedCallAckChild(node, "link_create")
	if err != nil {
		return CallLink{}, err
	}
	attrs := newAttrParser(child)
	token, err := groupRequiredString(attrs, "token")
	if err != nil {
		return CallLink{}, err
	}
	media, err := groupRequiredLinkMedia(attrs, "media")
	if err != nil {
		return CallLink{}, err
	}
	return CallLink{Token: token, Media: media}, nil
}

func ParseCallLinkQueryAck(node *waBinary.Node) (CallLinkPreview, error) {
	child, err := validatedCallAckChild(node, "link_query")
	if err != nil {
		return CallLinkPreview{}, err
	}
	attrs := newAttrParser(child)
	token, err := groupRequiredString(attrs, "token")
	if err != nil {
		return CallLinkPreview{}, err
	}
	media, err := groupRequiredLinkMedia(attrs, "media")
	if err != nil {
		return CallLinkPreview{}, err
	}
	creator, err := groupRequiredJID(attrs, "link_creator")
	if err != nil {
		return CallLinkPreview{}, err
	}
	creatorPN := attrs.optionalJIDPtr("link_creator_pn")
	var waitingRoomEnabled, isAdmin bool
	if waiting := childByTag(child, "waiting_room"); waiting != nil {
		wa := newAttrParser(waiting)
		waitingRoomEnabled = groupBoolAttr(wa, "enabled")
		isAdmin = groupBoolAttr(wa, "is_admin")
	}
	return CallLinkPreview{
		Token:              token,
		Media:              media,
		Creator:            creator,
		CreatorPN:          creatorPN,
		WaitingRoomEnabled: waitingRoomEnabled,
		IsAdmin:            isAdmin,
	}, nil
}

func ParseCallLinkJoinAck(node *waBinary.Node, requestedToken string) (*CallLinkJoin, error) {
	if requestedToken == "" {
		return nil, groupParseErr(GroupParseEmptyRequestedToken)
	}
	if err := validateCallAck(node, "link_join"); err != nil {
		return nil, err
	}
	var waiting *WaitingRoom
	if waitingNode := childByTag(node, "waiting_room"); waitingNode != nil {
		w, err := parseWaitingRoom(waitingNode)
		if err != nil {
			return nil, err
		}
		waiting = w
	}
	group, err := ParseInitialGroupCallAck(node)
	if err != nil {
		return nil, err
	}
	var media CallLinkMedia
	var callID string
	var callCreator types.JID
	var waitingRoomEnabled, isAdmin bool
	switch {
	case waiting != nil:
		media, callID, callCreator, waitingRoomEnabled, isAdmin = waiting.Media, waiting.CallID, waiting.CallCreator, waiting.Enabled, waiting.IsAdmin
	case group != nil:
		m, err := ParseCallLinkMedia(group.Media)
		if err != nil {
			return nil, groupParseErr(GroupParseUnsupportedLinkMedia)
		}
		media, callID, callCreator = m, group.CallID, group.CallCreator
	default:
		return nil, groupParseErr(GroupParseMissingJoinResult)
	}
	if waiting != nil && waiting.LinkToken != requestedToken {
		return nil, groupParseErr(GroupParseWaitingRoomTokenMismatch)
	}
	if group == nil && !waitingRoomEnabled {
		return nil, groupParseErr(GroupParseWaitingRoomNotEnabled)
	}
	if group != nil && (group.CallID != callID || !jidEqual(group.CallCreator, callCreator)) {
		return nil, groupParseErr(GroupParseWaitingRoomIdentityMismatch)
	}
	if group != nil && group.Media != media.String() {
		return nil, groupParseErr(GroupParseWaitingRoomMediaMismatch)
	}
	return &CallLinkJoin{
		Token:              requestedToken,
		Media:              media,
		CallID:             callID,
		CallCreator:        callCreator,
		WaitingRoomEnabled: waitingRoomEnabled,
		InWaitingRoom:      waiting != nil && waitingRoomEnabled && group == nil,
		IsAdmin:            isAdmin,
		WaitingRoom:        waiting,
		Group:              group,
	}, nil
}

func ParseCallLinkJoinCallID(node *waBinary.Node) (string, error) {
	if err := validateCallAck(node, "link_join"); err != nil {
		return "", err
	}
	var waitingCallID, groupCallID *string
	if waiting := childByTag(node, "waiting_room"); waiting != nil {
		id, err := groupRequiredString(newAttrParser(waiting), "call-id")
		if err != nil {
			return "", err
		}
		waitingCallID = &id
	}
	if group := childByTag(node, "group_info"); group != nil {
		id, err := groupRequiredString(newAttrParser(group), "call-id")
		if err != nil {
			return "", err
		}
		groupCallID = &id
	}
	switch {
	case waitingCallID != nil && groupCallID != nil:
		if *waitingCallID == *groupCallID {
			return *waitingCallID, nil
		}
		return "", groupParseErr(GroupParseWaitingRoomIdentityMismatch)
	case waitingCallID != nil:
		return *waitingCallID, nil
	case groupCallID != nil:
		return *groupCallID, nil
	default:
		return "", groupParseErr(GroupParseMissingJoinResult)
	}
}

func ParseWaitingRoomUpdate(node *waBinary.Node) (*WaitingRoom, error) {
	if node.Tag != ActionWaitingRoomUpdate.String() {
		return nil, groupParseErr(GroupParseExpectedWaitingRoomUpdate)
	}
	attrs := newAttrParser(node)
	callID, err := groupRequiredString(attrs, "call-id")
	if err != nil {
		return nil, err
	}
	creator, err := groupRequiredJID(attrs, "call-creator")
	if err != nil {
		return nil, err
	}
	if err := groupFinishAttrs(attrs); err != nil {
		return nil, err
	}
	waiting := childByTag(node, "waiting_room")
	if waiting == nil {
		return nil, groupParseErr(GroupParseMissingWaitingRoom)
	}
	room, err := parseWaitingRoom(waiting)
	if err != nil {
		return nil, err
	}
	if room.CallID != callID || !jidEqual(room.CallCreator, creator) {
		return nil, groupParseErr(GroupParseWaitingRoomUpdateMismatch)
	}
	return room, nil
}

func parseWaitingRoom(node *waBinary.Node) (*WaitingRoom, error) {
	if node.Tag != "waiting_room" {
		return nil, groupParseErr(GroupParseExpectedWaitingRoom)
	}
	attrs := newAttrParser(node)
	callID, err := groupRequiredString(attrs, "call-id")
	if err != nil {
		return nil, err
	}
	callCreator, err := groupRequiredJID(attrs, "call-creator")
	if err != nil {
		return nil, err
	}
	linkToken, err := groupRequiredString(attrs, "link-token")
	if err != nil {
		return nil, err
	}
	media, err := groupRequiredLinkMedia(attrs, "media")
	if err != nil {
		return nil, err
	}
	enabled := groupBoolAttr(attrs, "enabled")
	isAdmin := groupBoolAttr(attrs, "is_admin")
	transactionID, err := groupOptionalU32(attrs, "transaction-id")
	if err != nil {
		return nil, err
	}
	users := []WaitingRoomUser{}
	retainedBytes := 0
	children := nodeChildren(node)
	for i := range children {
		child := &children[i]
		if child.Tag != "user" {
			continue
		}
		if len(users) >= maxWaitingRoomUsers {
			return nil, groupParseErr(GroupParseWaitingRoomUserLimit)
		}
		ua := newAttrParser(child)
		jid, err := groupRequiredJID(ua, "jid")
		if err != nil {
			return nil, err
		}
		pn := ua.optionalJIDPtr("user_pn")
		state, err := groupRequiredString(ua, "state")
		if err != nil {
			return nil, err
		}
		user := WaitingRoomUser{JID: jid, PN: pn, State: state}
		retainedBytes += waitingRoomUserSize + user.heapBytes()
		if retainedBytes > maxWaitingRoomRetainedBytes {
			return nil, groupParseErr(GroupParseWaitingRoomByteLimit)
		}
		users = append(users, user)
	}
	return &WaitingRoom{
		CallID:        callID,
		CallCreator:   callCreator,
		LinkToken:     linkToken,
		Media:         media,
		Enabled:       enabled,
		IsAdmin:       isAdmin,
		TransactionID: transactionID,
		Users:         users,
	}, nil
}

func BuildWaitingRoomToggle(callID string, creator types.JID, enabled bool, requestID string) (waBinary.Node, error) {
	if err := validateCallIdentity(callID, requestID, creator); err != nil {
		return waBinary.Node{}, err
	}
	value := "0"
	if enabled {
		value = "1"
	}
	return buildWaitingRoomRequest("waiting_room_toggle", callID, creator, requestID, [][2]string{{"enabled", value}}, nil), nil
}

func BuildWaitingRoomHeartbeat(callID string, creator types.JID, requestID string) (waBinary.Node, error) {
	if err := validateCallIdentity(callID, requestID, creator); err != nil {
		return waBinary.Node{}, err
	}
	return buildWaitingRoomRequest("heartbeat", callID, creator, requestID, [][2]string{{"type", "waiting_room"}}, nil), nil
}

func BuildWaitingRoomAdmit(callID string, creator, user types.JID, requestID string) (waBinary.Node, error) {
	if err := validateCallIdentity(callID, requestID, creator); err != nil {
		return waBinary.Node{}, err
	}
	return buildWaitingRoomUserAction("waiting_room_admit", callID, creator, user, requestID)
}

func BuildWaitingRoomDeny(callID string, creator, user types.JID, requestID string) (waBinary.Node, error) {
	if err := validateCallIdentity(callID, requestID, creator); err != nil {
		return waBinary.Node{}, err
	}
	return buildWaitingRoomUserAction("waiting_room_deny", callID, creator, user, requestID)
}

func ParseWaitingRoomToggleAck(node *waBinary.Node) error {
	return validateCallAck(node, "waiting_room_toggle")
}

func ParseWaitingRoomAdmitAck(node *waBinary.Node) error {
	return validateCallAck(node, "waiting_room_admit")
}

func ParseWaitingRoomDenyAck(node *waBinary.Node) error {
	return validateCallAck(node, "waiting_room_deny")
}

func buildWaitingRoomUserAction(tag, callID string, creator, user types.JID, requestID string) (waBinary.Node, error) {
	if user.User == "" {
		return waBinary.Node{}, groupBuildErr(GroupBuildMissingWaitingRoomUser)
	}
	return buildWaitingRoomRequest(tag, callID, creator, requestID, nil, []waBinary.Node{newNode("user").attr("jid", user).build()}), nil
}

func buildWaitingRoomRequest(tag, callID string, creator types.JID, requestID string, extraAttrs [][2]string, children []waBinary.Node) waBinary.Node {
	action := newNode(tag).attr("call-id", callID).attr("call-creator", creator)
	for _, kv := range extraAttrs {
		action.attr(kv[0], kv[1])
	}
	if len(children) > 0 {
		action.children(children...)
	}
	return groupCallWrap(callJID(callID), requestID, action.build())
}

func BuildRaiseHand(callID string, to, creator types.JID, requestID string, raised bool) (waBinary.Node, error) {
	if err := validateCallIdentity(callID, requestID, creator); err != nil {
		return waBinary.Node{}, err
	}
	if to.User == "" {
		return waBinary.Node{}, groupBuildErr(GroupBuildMissingRaiseHandTarget)
	}
	state := "0"
	if raised {
		state = "1"
	}
	action := newNode(ActionRaiseHand.String()).
		attr("call-id", callID).
		attr("call-creator", creator).
		attr("action", "raise_hand").
		children(newNode("raise_hand").attr("raise-hand-state", state).build()).
		build()
	return groupCallWrap(to, requestID, action), nil
}

func ParseRaiseHand(node *waBinary.Node) (bool, error) {
	if node.Tag != ActionRaiseHand.String() {
		return false, groupParseErr(GroupParseExpectedUserAction)
	}
	attrs := newAttrParser(node)
	action, err := groupRequiredString(attrs, "action")
	if err != nil {
		return false, err
	}
	if _, err := groupRequiredString(attrs, "call-id"); err != nil {
		return false, err
	}
	if _, err := groupRequiredJID(attrs, "call-creator"); err != nil {
		return false, err
	}
	if err := groupFinishAttrs(attrs); err != nil {
		return false, err
	}
	if action != "raise_hand" {
		return false, groupParseErr(GroupParseUnsupportedUserAction)
	}
	raiseHand := childByTag(node, "raise_hand")
	if raiseHand == nil {
		return false, groupParseErr(GroupParseMissingRaiseHand)
	}
	state, ok := getAttrString(raiseHand, "raise-hand-state")
	switch {
	case ok && state == "1":
		return true, nil
	case ok && state == "0":
		return false, nil
	default:
		return false, groupParseErr(GroupParseInvalidRaiseHandState)
	}
}

func BuildScreenShare(callID string, to, creator types.JID, requestID string, state ScreenShareState, screenShareID *uint32) (waBinary.Node, error) {
	if err := validateCallIdentity(callID, requestID, creator); err != nil {
		return waBinary.Node{}, err
	}
	if to.User == "" {
		return waBinary.Node{}, groupBuildErr(GroupBuildMissingScreenShareTarget)
	}
	action := newNode(ActionScreenShare.String()).
		attr("call-id", callID).
		attr("call-creator", creator).
		attr("screenshare_state", strconv.FormatInt(int64(state.Code()), 10)).
		attr("version", "2")
	if screenShareID != nil {
		action.attr("screen_share_id", strconv.FormatUint(uint64(*screenShareID), 10))
	}
	return groupCallWrap(to, requestID, action.build()), nil
}

func ParseScreenShare(node *waBinary.Node) (ScreenShare, error) {
	if node.Tag != ActionScreenShare.String() {
		return ScreenShare{}, groupParseErr(GroupParseExpectedScreenShare)
	}
	attrs := newAttrParser(node)
	if _, err := groupRequiredString(attrs, "call-id"); err != nil {
		return ScreenShare{}, err
	}
	if _, err := groupRequiredJID(attrs, "call-creator"); err != nil {
		return ScreenShare{}, err
	}
	stateValue, err := groupRequiredU32(attrs, "screenshare_state")
	if err != nil {
		return ScreenShare{}, err
	}
	if stateValue > 0x7fffffff {
		return ScreenShare{}, groupParseErr(GroupParseUnsupportedScreenShareState)
	}
	state, err := ScreenShareStateFromCode(int32(stateValue))
	if err != nil {
		return ScreenShare{}, groupParseErr(GroupParseUnsupportedScreenShareState)
	}
	version, err := groupRequiredU32(attrs, "version")
	if err != nil {
		return ScreenShare{}, err
	}
	screenShareID, err := groupOptionalU32(attrs, "screen_share_id")
	if err != nil {
		return ScreenShare{}, err
	}
	if err := groupFinishAttrs(attrs); err != nil {
		return ScreenShare{}, err
	}
	return ScreenShare{State: state, Version: version, ScreenShareID: screenShareID}, nil
}

func BuildCallControlAck(original *waBinary.Node, actionType string) *waBinary.Node {
	return buildTypedCallAck(original, actionType)
}

func validateCallAck(node *waBinary.Node, expectedType string) error {
	class, classOK := getAttrString(node, "class")
	responseType, typeOK := getAttrString(node, "type")
	if node.Tag != "ack" || !classOK || class != "call" || !typeOK || responseType != expectedType {
		return &GroupCallParseError{Kind: GroupParseInvalidAckEnvelope, Expected: expectedType}
	}
	if code, ok := getAttrString(node, "error"); ok && code != "" {
		return &GroupCallParseError{Kind: GroupParseAckRejected, Expected: expectedType, Code: code}
	}
	return nil
}

func validatedCallAckChild(node *waBinary.Node, expectedType string) (*waBinary.Node, error) {
	if err := validateCallAck(node, expectedType); err != nil {
		return nil, err
	}
	child := childByTag(node, expectedType)
	if child == nil {
		return nil, &GroupCallParseError{Kind: GroupParseMissingAckPayload, Expected: expectedType}
	}
	return child, nil
}

func groupRequiredLinkMedia(attrs *attrParser, name string) (CallLinkMedia, error) {
	s, err := groupRequiredString(attrs, name)
	if err != nil {
		return 0, err
	}
	media, err := ParseCallLinkMedia(s)
	if err != nil {
		return 0, groupParseErr(GroupParseUnsupportedLinkMedia)
	}
	return media, nil
}

func groupBoolAttr(attrs *attrParser, name string) bool {
	s, ok := attrs.optionalString(name)
	return ok && s == "1"
}

func groupFinishAttrs(attrs *attrParser) error {
	if attrs.finish() != nil {
		return groupParseErr(GroupParseUnexpectedAttributes)
	}
	return nil
}

func groupRequiredString(attrs *attrParser, name string) (string, error) {
	s, ok := attrs.optionalString(name)
	if !ok || s == "" {
		return "", groupParseErr(GroupParseMissingStringAttribute)
	}
	return s, nil
}

func groupRequiredJID(attrs *attrParser, name string) (types.JID, error) {
	j, ok := attrs.optionalJID(name)
	if !ok {
		return types.JID{}, groupParseErr(GroupParseMissingJIDAttribute)
	}
	return j, nil
}

func groupRequiredU32(attrs *attrParser, name string) (uint32, error) {
	v, err := groupOptionalU32(attrs, name)
	if err != nil {
		return 0, err
	}
	if v == nil {
		return 0, groupParseErr(GroupParseMissingIntegerAttribute)
	}
	return *v, nil
}

func groupOptionalU32(attrs *attrParser, name string) (*uint32, error) {
	s, ok := attrs.optionalString(name)
	if !ok {
		return nil, nil
	}
	v, ok := parseRustUint(s, 32)
	if !ok {
		return nil, groupParseErr(GroupParseInvalidIntegerAttribute)
	}
	u := uint32(v)
	return &u, nil
}

func groupVideoOfferNode(deviceOrientation uint8) waBinary.Node {
	return newNode("video").
		attr("enc", "h.264").
		attr("dec", "H264").
		attr("screen_width", groupVideoOfferScreenWidth).
		attr("screen_height", groupVideoOfferScreenHeight).
		attr("device_orientation", strconv.FormatUint(uint64(deviceOrientation), 10)).
		build()
}

func groupCallAction(tag, callID string, creator types.JID, children []waBinary.Node) waBinary.Node {
	return newNode(tag).attr("call-id", callID).attr("call-creator", creator).children(children...).build()
}

func groupCallWrap(to types.JID, id string, action waBinary.Node) waBinary.Node {
	return newNode("call").attr("to", to).attr("id", id).children(action).build()
}
