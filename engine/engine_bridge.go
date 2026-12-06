package engine

import "net/netip"

type EngineParts struct {
	Key    MediaSessionKey
	Config CallConfig
	Group  *MediaGroupSpec
}

func IntoEngineParts(spec MediaSessionSpec) (EngineParts, error) {
	audio, ok := audioConfigFromNeutral(spec.Audio)
	if !ok {
		return EngineParts{}, NewMediaSetupError(MediaSetupBadAudioFormat, "")
	}
	if addr, err := netip.ParseAddr(spec.RelayIP); err != nil || !addr.Is4() || addr.Zone() != "" {
		return EngineParts{}, NewMediaSetupError(MediaSetupBadEndpoint, "")
	}
	if len(spec.CallKey) < 32 {
		return EngineParts{}, NewMediaSetupError(MediaSetupBadCallKey, "")
	}
	config := CallConfig{
		CallID:       spec.Key.CallID,
		Direction:    spec.Direction,
		SelfLID:      spec.SelfLID,
		PeerLID:      spec.PeerLID,
		CallKey:      spec.CallKey,
		SSRC:         spec.SSRC,
		Audio:        audio,
		RelayToken:   spec.RelayToken,
		AuthToken:    spec.AuthToken,
		RelayIP:      spec.RelayIP,
		RelayPort:    spec.RelayPort,
		IntegrityKey: spec.IntegrityKey,
		WarpMITagLen: spec.WarpMITagLen,
		EnableMedia:  spec.EnableMedia,
		EnableVideo:  spec.EnableVideo,
		EnableSframe: spec.EnableSFrame,
	}
	return EngineParts{Key: spec.Key, Config: config, Group: spec.Group}, nil
}
