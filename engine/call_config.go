package engine

import (
	"errors"
	"fmt"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stun"
	"github.com/w3nder/whatsmeow-voip/warp"
)

type TxIDSource interface {
	NextTxID() [12]byte
}

type SequentialTxIDs struct {
	counter uint64
}

func NewSequentialTxIDs() *SequentialTxIDs {
	return &SequentialTxIDs{}
}

func (s *SequentialTxIDs) NextTxID() [12]byte {
	s.counter++
	var id [12]byte
	for i := 0; i < 8; i++ {
		id[i] = byte(s.counter >> (56 - 8*i))
	}
	return id
}

type CallConfig struct {
	CallID       string
	Direction    signaling.CallDirection
	SelfLID      string
	PeerLID      string
	CallKey      []byte
	SSRC         uint32
	Audio        AudioConfig
	RelayToken   []byte
	AuthToken    []byte
	RelayIP      string
	RelayPort    uint16
	IntegrityKey []byte
	WarpMITagLen int
	EnableMedia  bool
	EnableVideo  bool
	EnableSframe bool
}

func (c CallConfig) String() string {
	return fmt.Sprintf("CallConfig { call_id: %q, direction: %s, self_lid: %q, peer_lid: %q, call_key: \"[redacted]\", ssrc: %d, audio: %+v, relay_token: \"[redacted]\", auth_token: \"[redacted]\", relay_ip: %q, relay_port: %d, integrity_key: \"[redacted]\", warp_mi_tag_len: %d, enable_media: %t, enable_video: %t, enable_sframe: %t }",
		c.CallID, c.Direction, c.SelfLID, c.PeerLID, c.SSRC, c.Audio, c.RelayIP, c.RelayPort, c.WarpMITagLen, c.EnableMedia, c.EnableVideo, c.EnableSframe)
}

func (c CallConfig) GoString() string {
	return c.String()
}

func selectAuthToken(authTokens [][]byte, authTokenID uint32) []byte {
	return relay.SelectAuthToken(authTokens, authTokenID)
}

type GroupEngineConfig struct {
	CallCreator   types.JID
	SelfJID       types.JID
	InitialUpdate signaling.GroupCallUpdate
	DirectPeer    *DirectPeer
}

type DirectPeer struct {
	UserJID   types.JID
	DeviceJID types.JID
	CallKey   []byte
}

var (
	ErrBadCallKey          = errors.New("callKey too short for E2E keys (need 32 bytes)")
	ErrBadEndpoint         = errors.New("relay endpoint is not a valid IPv4 address")
	ErrBadAudioFormat      = errors.New("audio format contains a zero timing or channel value")
	ErrUnsupportedPCMAudio = errors.New("PCM audio is supported only for mono 16 kHz / 60 ms MLOW or standard Opus")
	ErrMLOWUnavailable     = errors.New("PCM MLOW audio requires the `voip-mlow` feature")
)

type EngineGroupMediaError struct {
	Err error
}

func (e *EngineGroupMediaError) Error() string {
	return "group media setup failed: " + e.Err.Error()
}

func (e *EngineGroupMediaError) Unwrap() error {
	return e.Err
}

func groupMediaEngineError(err error) error {
	if err == nil {
		return nil
	}
	var wrapped *EngineGroupMediaError
	if errors.As(err, &wrapped) {
		return err
	}
	return &EngineGroupMediaError{Err: err}
}

type SetupErrorKind uint8

const (
	SetupNoRelayEndpoint SetupErrorKind = iota
	SetupNoRelayIPv4
	SetupNoRelayToken
	SetupNoIntegrityKey
	SetupBadWarpMITagLen
)

type SetupError struct {
	Kind         SetupErrorKind
	TokenID      uint32
	WarpMITagLen int
}

func (e *SetupError) Error() string {
	switch e.Kind {
	case SetupNoRelayEndpoint:
		return "relay has no endpoints"
	case SetupNoRelayIPv4:
		return "relay endpoint has no IPv4 address"
	case SetupNoRelayToken:
		return fmt.Sprintf("relay has no token #%d", e.TokenID)
	case SetupNoIntegrityKey:
		return "relay has no <key> (STUN integrity key)"
	default:
		return fmt.Sprintf("relay advertised an unsupported WARP MI tag length: %d", e.WarpMITagLen)
	}
}

func (e *SetupError) Is(target error) bool {
	t, ok := target.(*SetupError)
	if !ok {
		return false
	}
	if t.Kind != e.Kind {
		return false
	}
	switch e.Kind {
	case SetupNoRelayToken:
		return t.TokenID == e.TokenID
	case SetupBadWarpMITagLen:
		return t.WarpMITagLen == e.WarpMITagLen
	default:
		return true
	}
}

func validTagLen(n int) bool {
	return n >= 1 && n <= 20
}

func callConfigFromRelay(direction signaling.CallDirection, callID, selfLID, peerLID string, callKey []byte, data *relay.Data) (CallConfig, error) {
	ep := relay.MediaEndpoint(data)
	if ep == nil {
		return CallConfig{}, &SetupError{Kind: SetupNoRelayEndpoint}
	}
	relayIP, relayPort, ok := relay.PrimaryIPv4Address(ep)
	if !ok {
		return CallConfig{}, &SetupError{Kind: SetupNoRelayIPv4}
	}
	if uint64(ep.TokenID) >= uint64(len(data.RelayTokens)) || len(data.RelayTokens[ep.TokenID]) == 0 {
		return CallConfig{}, &SetupError{Kind: SetupNoRelayToken, TokenID: ep.TokenID}
	}
	relayToken := append([]byte(nil), data.RelayTokens[ep.TokenID]...)
	authToken := selectAuthToken(data.AuthTokens, ep.AuthTokenID)
	if data.RelayKeyASCII == nil {
		return CallConfig{}, &SetupError{Kind: SetupNoIntegrityKey}
	}
	integrityKey := append([]byte{}, data.RelayKeyASCII...)
	ourSSRC := stun.DeriveWasmParticipantSSRC(callID, stun.FormatE2ESRTPParticipantID(selfLID), 0)
	warpMITagLen := warp.MITagLen
	if data.WarpMITagLen != nil {
		warpMITagLen = int(*data.WarpMITagLen)
	}
	if !validTagLen(warpMITagLen) {
		return CallConfig{}, &SetupError{Kind: SetupBadWarpMITagLen, WarpMITagLen: warpMITagLen}
	}
	return CallConfig{
		CallID:       callID,
		Direction:    direction,
		SelfLID:      selfLID,
		PeerLID:      peerLID,
		CallKey:      callKey,
		SSRC:         ourSSRC,
		Audio:        AudioConfigMLOWPCM,
		RelayToken:   relayToken,
		AuthToken:    authToken,
		RelayIP:      relayIP,
		RelayPort:    relayPort,
		IntegrityKey: integrityKey,
		WarpMITagLen: warpMITagLen,
		EnableMedia:  true,
		EnableVideo:  false,
		EnableSframe: true,
	}, nil
}

func CallConfigForIncoming(callID, selfLID, peerLID string, callKey []byte, data *relay.Data) (CallConfig, error) {
	return callConfigFromRelay(signaling.CallDirectionIncoming, callID, selfLID, peerLID, callKey, data)
}

func CallConfigForOutgoing(callID, selfLID, peerLID string, callKey []byte, data *relay.Data) (CallConfig, error) {
	return callConfigFromRelay(signaling.CallDirectionOutgoing, callID, selfLID, peerLID, callKey, data)
}

func CallConfigForGroup(direction signaling.CallDirection, callID, selfLID, callCreator string, groupRelay *signaling.GroupCallRelay) (CallConfig, error) {
	endpoint := groupMediaRelayEndpoint(groupRelay)
	if endpoint == nil {
		return CallConfig{}, &SetupError{Kind: SetupNoRelayEndpoint}
	}
	if endpoint.IPv4 == nil {
		return CallConfig{}, &SetupError{Kind: SetupNoRelayIPv4}
	}
	if endpoint.Port == nil {
		return CallConfig{}, &SetupError{Kind: SetupNoRelayEndpoint}
	}
	if uint64(endpoint.TokenID) >= uint64(len(groupRelay.Tokens)) || len(groupRelay.Tokens[endpoint.TokenID]) == 0 {
		return CallConfig{}, &SetupError{Kind: SetupNoRelayToken, TokenID: endpoint.TokenID}
	}
	relayToken := append([]byte(nil), groupRelay.Tokens[endpoint.TokenID]...)
	if len(groupRelay.Key) == 0 {
		return CallConfig{}, &SetupError{Kind: SetupNoIntegrityKey}
	}
	warpMITagLen := warp.MITagLen
	if groupRelay.WarpMITagLen != nil {
		warpMITagLen = int(*groupRelay.WarpMITagLen)
	}
	if !validTagLen(warpMITagLen) {
		return CallConfig{}, &SetupError{Kind: SetupBadWarpMITagLen, WarpMITagLen: warpMITagLen}
	}
	return CallConfig{
		CallID:       callID,
		Direction:    direction,
		SelfLID:      selfLID,
		PeerLID:      callCreator,
		CallKey:      make([]byte, 32),
		SSRC:         stun.DeriveWasmParticipantSSRC(callID, stun.FormatE2ESRTPParticipantID(selfLID), 0),
		Audio:        AudioConfigMLOWPCM,
		RelayToken:   relayToken,
		AuthToken:    selectAuthToken(groupRelay.AuthTokens, endpoint.AuthTokenID),
		RelayIP:      *endpoint.IPv4,
		RelayPort:    *endpoint.Port,
		IntegrityKey: append([]byte(nil), groupRelay.Key...),
		WarpMITagLen: warpMITagLen,
		EnableMedia:  true,
		EnableVideo:  false,
		EnableSframe: false,
	}, nil
}

var (
	ErrCodecSwitchNoMedia           = errors.New("the call has no media plane")
	ErrCodecSwitchNotASiblingFormat = errors.New("only the MLOW/Opus pair that shares one RTP timing can be swapped mid-call")
	ErrCodecSwitchLatched           = errors.New("the codec changed too many times; the decision is latched")
)
