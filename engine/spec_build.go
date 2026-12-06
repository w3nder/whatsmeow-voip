package engine

import (
	"fmt"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stun"
)

const defaultWarpMITagLen = 4

func relaySetupError(format string, args ...any) error {
	return NewMediaSetupError(MediaSetupRelay, fmt.Sprintf(format, args...))
}

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

func MediaSessionSpecForGroup(direction signaling.CallDirection, key MediaSessionKey, selfLID, callCreator string, r *signaling.GroupCallRelay) (MediaSessionSpec, error) {
	if r == nil {
		return MediaSessionSpec{}, relaySetupError("group relay has no endpoint")
	}
	endpoint := groupMediaRelayEndpoint(r)
	if endpoint == nil {
		return MediaSessionSpec{}, relaySetupError("group relay has no endpoint")
	}
	if endpoint.IPv4 == nil {
		return MediaSessionSpec{}, relaySetupError("group relay endpoint has no IPv4")
	}
	if endpoint.Port == nil {
		return MediaSessionSpec{}, relaySetupError("group relay endpoint has no port")
	}
	if uint64(endpoint.TokenID) >= uint64(len(r.Tokens)) || len(r.Tokens[endpoint.TokenID]) == 0 {
		return MediaSessionSpec{}, relaySetupError("group relay has no token #%d", endpoint.TokenID)
	}
	relayToken := cloneBytes(r.Tokens[endpoint.TokenID])
	if len(r.Key) == 0 {
		return MediaSessionSpec{}, relaySetupError("group relay has no <key> (STUN integrity key)")
	}
	warpMITagLen := uint64(defaultWarpMITagLen)
	if r.WarpMITagLen != nil {
		warpMITagLen = uint64(*r.WarpMITagLen)
	}
	if warpMITagLen < 1 || warpMITagLen > 20 {
		return MediaSessionSpec{}, relaySetupError("group relay advertised an unsupported WARP MI tag length: %d", warpMITagLen)
	}
	ssrc := stun.DeriveWasmParticipantSSRC(key.CallID, stun.FormatE2ESRTPParticipantID(selfLID), 0)
	return MediaSessionSpec{
		Key:          key,
		Direction:    direction,
		SelfLID:      selfLID,
		PeerLID:      callCreator,
		CallKey:      make([]byte, 32),
		SSRC:         ssrc,
		Audio:        MediaAudioSpec{Format: media.AudioFormatMLOW16kHz60ms, IO: media.AudioIOPCM},
		RelayToken:   relayToken,
		AuthToken:    relay.SelectAuthToken(r.AuthTokens, endpoint.AuthTokenID),
		RelayIP:      *endpoint.IPv4,
		RelayPort:    *endpoint.Port,
		IntegrityKey: cloneBytes(r.Key),
		WarpMITagLen: int(warpMITagLen),
		EnableMedia:  true,
	}, nil
}

func MediaSessionSpecFromRelay(direction signaling.CallDirection, key MediaSessionKey, selfLID, peerLID string, callKey []byte, data *relay.Data) (MediaSessionSpec, error) {
	if len(callKey) < 32 {
		return MediaSessionSpec{}, NewMediaSetupError(MediaSetupBadCallKey, "")
	}
	if data == nil {
		return MediaSessionSpec{}, relaySetupError("relay has no endpoints")
	}
	endpoint := relay.MediaEndpoint(data)
	if endpoint == nil {
		return MediaSessionSpec{}, relaySetupError("relay has no endpoints")
	}
	relayIP, relayPort, ok := relay.PrimaryIPv4Address(endpoint)
	if !ok {
		return MediaSessionSpec{}, relaySetupError("relay endpoint has no IPv4 address")
	}
	if uint64(endpoint.TokenID) >= uint64(len(data.RelayTokens)) || len(data.RelayTokens[endpoint.TokenID]) == 0 {
		return MediaSessionSpec{}, relaySetupError("relay has no token #%d", endpoint.TokenID)
	}
	relayToken := cloneBytes(data.RelayTokens[endpoint.TokenID])
	authToken := relay.SelectAuthToken(data.AuthTokens, endpoint.AuthTokenID)
	if data.RelayKeyASCII == nil {
		return MediaSessionSpec{}, relaySetupError("relay has no <key> (STUN integrity key)")
	}
	integrityKey := cloneBytes(data.RelayKeyASCII)
	ssrc := stun.DeriveWasmParticipantSSRC(key.CallID, stun.FormatE2ESRTPParticipantID(selfLID), 0)
	warpMITagLen := uint64(defaultWarpMITagLen)
	if data.WarpMITagLen != nil {
		warpMITagLen = uint64(*data.WarpMITagLen)
	}
	if warpMITagLen < 1 || warpMITagLen > 20 {
		return MediaSessionSpec{}, relaySetupError("relay advertised an unsupported WARP MI tag length: %d", warpMITagLen)
	}
	return MediaSessionSpec{
		Key:          key,
		Direction:    direction,
		SelfLID:      selfLID,
		PeerLID:      peerLID,
		CallKey:      callKey,
		SSRC:         ssrc,
		Audio:        MediaAudioSpec{Format: media.AudioFormatMLOW16kHz60ms, IO: media.AudioIOPCM},
		RelayToken:   relayToken,
		AuthToken:    authToken,
		RelayIP:      relayIP,
		RelayPort:    relayPort,
		IntegrityKey: integrityKey,
		WarpMITagLen: int(warpMITagLen),
		EnableMedia:  true,
		EnableSFrame: true,
	}, nil
}
