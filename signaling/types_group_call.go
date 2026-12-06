package signaling

import (
	"errors"
	"fmt"

	"go.mau.fi/whatsmeow/types"
)

const GroupCallMaxParticipants = 32

const GroupCallMaxRemoteParticipants = GroupCallMaxParticipants - 1

func GroupCallMinRemoteParticipants(groupBound bool) int {
	if groupBound {
		return 1
	}
	return 2
}

type CallLinkMedia uint8

const (
	CallLinkAudio CallLinkMedia = iota
	CallLinkVideo
)

var ErrUnknownCallLinkMedia = errors.New("signaling: unknown call link media")

func (m CallLinkMedia) String() string {
	switch m {
	case CallLinkAudio:
		return "audio"
	case CallLinkVideo:
		return "video"
	default:
		return ""
	}
}

func (m CallLinkMedia) MarshalText() ([]byte, error) {
	s := m.String()
	if s == "" {
		return nil, ErrUnknownCallLinkMedia
	}
	return []byte(s), nil
}

func ParseCallLinkMedia(s string) (CallLinkMedia, error) {
	switch s {
	case "audio":
		return CallLinkAudio, nil
	case "video":
		return CallLinkVideo, nil
	default:
		return 0, ErrUnknownCallLinkMedia
	}
}

type GroupCallDevice struct {
	JID               types.JID
	Platform          *string
	PID               *uint32
	CapabilityVersion *uint32
	Capability        []byte
}

func NewGroupCallDevice(jid types.JID) GroupCallDevice {
	return GroupCallDevice{JID: jid}
}

func (d GroupCallDevice) WithCapability(version uint32, capability []byte) GroupCallDevice {
	d.CapabilityVersion = &version
	d.Capability = cloneBytes(capability)
	return d
}

type GroupCallParticipant struct {
	JID             types.JID
	PN              *types.JID
	State           *string
	ParticipantType *string
	Error           *uint32
	Devices         []GroupCallDevice
}

func NewGroupCallParticipant(jid types.JID, devices []GroupCallDevice) GroupCallParticipant {
	return GroupCallParticipant{JID: jid, Devices: devices}
}

func (p *GroupCallParticipant) IsConnected() bool {
	return p.State != nil && *p.State == "connected"
}

type GroupCallRelayEndpoint struct {
	RelayID     uint32
	TokenID     uint32
	AuthTokenID uint32
	RelayName   string
	DomainName  *string
	RTTMs       *uint32
	IsFNA       bool
	Address     []byte
	IPv4        *string
	Port        *uint16
}

type GroupCallRelay struct {
	TransactionID    *uint32
	SelfPID          *uint32
	UUID             string
	ParticipantUUID  string
	AttributePadding bool
	WarpMITagLen     *uint32
	Key              []byte
	HBHKey           []byte
	Tokens           [][]byte
	AuthTokens       [][]byte
	Endpoints        []GroupCallRelayEndpoint
}

func optFmt[T any](v *T) string {
	if v == nil {
		return "None"
	}
	return fmt.Sprintf("Some(%v)", *v)
}

func (r GroupCallRelay) String() string {
	return fmt.Sprintf("GroupCallRelay { transaction_id: %s, self_pid: %s, uuid: %q, participant_uuid: %q, attribute_padding: %t, warp_mi_tag_len: %s, key: \"[redacted]\", hbh_key: \"[redacted]\", tokens: \"[redacted]\", auth_tokens: \"[redacted]\", endpoints: %+v }",
		optFmt(r.TransactionID), optFmt(r.SelfPID), r.UUID, r.ParticipantUUID, r.AttributePadding, optFmt(r.WarpMITagLen), r.Endpoints)
}

func (r GroupCallRelay) GoString() string {
	return r.String()
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func (r *GroupCallRelay) Scrub() {
	zeroBytes(r.Key)
	r.Key = r.Key[:0]
	zeroBytes(r.HBHKey)
	r.HBHKey = r.HBHKey[:0]
	for _, t := range r.Tokens {
		zeroBytes(t)
	}
	r.Tokens = r.Tokens[:0]
	for _, t := range r.AuthTokens {
		zeroBytes(t)
	}
	r.AuthTokens = r.AuthTokens[:0]
}

type GroupCallUpdate struct {
	CallID         string
	CallCreator    types.JID
	GroupJID       *types.JID
	TransactionID  uint32
	Media          string
	ConnectedLimit uint32
	Joinable       bool
	AVUpgradable   bool
	RekeyRequested bool
	Participants   []GroupCallParticipant
	Relay          *GroupCallRelay
}

type GroupCallEncRekey struct {
	CallID            string
	CallCreator       types.JID
	TransactionID     uint32
	KeyGeneration     uint32
	EncryptionType    string
	EncryptionVersion uint32
	Ciphertext        []byte
}

func (r GroupCallEncRekey) String() string {
	return fmt.Sprintf("GroupCallEncRekey { call_id: %q, call_creator: %s, transaction_id: %d, key_generation: %d, encryption_type: %q, encryption_version: %d, ciphertext: \"[redacted]\" }",
		r.CallID, jidString(r.CallCreator), r.TransactionID, r.KeyGeneration, r.EncryptionType, r.EncryptionVersion)
}

func (r GroupCallEncRekey) GoString() string {
	return r.String()
}

type CallLink struct {
	Token string
	Media CallLinkMedia
}

func (l CallLink) URL() string {
	return "https://call.whatsapp.com/" + l.Media.String() + "/" + l.Token
}

type CallLinkPreview struct {
	Token              string
	Media              CallLinkMedia
	Creator            types.JID
	CreatorPN          *types.JID
	WaitingRoomEnabled bool
	IsAdmin            bool
}

type WaitingRoomUser struct {
	JID   types.JID
	PN    *types.JID
	State string
}

const (
	waitingRoomUserSize    = 88
	compactStringInlineCap = 24
)

func compactStringHeapBytes(s string) int {
	if len(s) > compactStringInlineCap {
		return len(s)
	}
	return 0
}

func (u *WaitingRoomUser) heapBytes() int {
	n := compactStringHeapBytes(u.JID.User)
	if u.PN != nil {
		n += compactStringHeapBytes(u.PN.User)
	}
	return n + len(u.State)
}

type WaitingRoom struct {
	CallID        string
	CallCreator   types.JID
	LinkToken     string
	Media         CallLinkMedia
	Enabled       bool
	IsAdmin       bool
	TransactionID *uint32
	Users         []WaitingRoomUser
}

func (w *WaitingRoom) clone() *WaitingRoom {
	c := *w
	if w.TransactionID != nil {
		v := *w.TransactionID
		c.TransactionID = &v
	}
	c.Users = append([]WaitingRoomUser(nil), w.Users...)
	return &c
}

type CallLinkJoin struct {
	Token              string
	Media              CallLinkMedia
	CallID             string
	CallCreator        types.JID
	WaitingRoomEnabled bool
	InWaitingRoom      bool
	IsAdmin            bool
	WaitingRoom        *WaitingRoom
	Group              *GroupCallUpdate
}

func (j *CallLinkJoin) PendingWaitingRoom() *WaitingRoom {
	if j.InWaitingRoom && j.WaitingRoom != nil {
		return j.WaitingRoom.clone()
	}
	return nil
}

type ScreenShareState int32

const (
	ScreenShareStarted ScreenShareState = 1
	ScreenShareStopped ScreenShareState = 2
)

var ErrUnknownScreenShareState = errors.New("signaling: unknown screen share state")

func (s ScreenShareState) Code() int32 {
	return int32(s)
}

func ScreenShareStateFromCode(code int32) (ScreenShareState, error) {
	switch ScreenShareState(code) {
	case ScreenShareStarted, ScreenShareStopped:
		return ScreenShareState(code), nil
	default:
		return 0, ErrUnknownScreenShareState
	}
}

type ScreenShare struct {
	State         ScreenShareState
	Version       uint32
	ScreenShareID *uint32
}

func NewScreenShare(state ScreenShareState, screenShareID *uint32) ScreenShare {
	return ScreenShare{State: state, Version: 2, ScreenShareID: screenShareID}
}
