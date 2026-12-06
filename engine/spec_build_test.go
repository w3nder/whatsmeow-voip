package engine

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"

	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stun"
)

func specRelay() *relay.Data {
	return &relay.Data{
		RelayKeyASCII: []byte("relay-key"),
		WarpMITagLen:  u32p(4),
		RelayTokens:   [][]byte{bytesRepeat(0xAB, 16)},
		AuthTokens:    [][]byte{bytesRepeat(0xCD, 8)},
		Endpoints: []relay.Endpoint{{
			RelayID:   1,
			RelayName: "gru1c02",
			Addresses: []relay.Address{{Protocol: 0, IPv4: strp("203.0.113.7"), Port: 3478}},
		}},
	}
}

func specKey() MediaSessionKey {
	return MediaSessionKey{CallID: "CID", Generation: 42}
}

func relayNode(tag string, attrs waBinary.Attrs, content any) waBinary.Node {
	if attrs == nil {
		attrs = waBinary.Attrs{}
	}
	return waBinary.Node{Tag: tag, Attrs: attrs, Content: content}
}

func firstAllocateToken(t *testing.T, spec MediaSessionSpec) []byte {
	t.Helper()
	parts, err := IntoEngineParts(spec)
	if err != nil {
		t.Fatal(err)
	}
	parts.Config.EnableMedia = false
	e, err := NewCallEngine(parts.Config, NewSequentialTxIDs())
	if err != nil {
		t.Fatal(err)
	}
	e.Start(0, 0)
	transmit, ok := e.PollOutput().(TransmitOutput)
	if !ok {
		t.Fatal("missing Allocate")
	}
	for _, attr := range stun.ParseAttributes(transmit.Packet) {
		if attr.Type == 0x4000 {
			return attr.Value
		}
	}
	t.Fatal("allocate carries no token")
	return nil
}

func TestTheSpecProjectsTheRelayAndDerivesTheSSRC(t *testing.T) {
	spec, err := MediaSessionSpecFromRelay(signaling.CallDirectionIncoming, specKey(), "1:0@lid", "2:0@lid", seqKey(), specRelay())
	if err != nil {
		t.Fatal(err)
	}
	if spec.Key.CallID != "CID" || spec.Key.Generation != 42 || spec.Direction != signaling.CallDirectionIncoming {
		t.Fatalf("identity %+v", spec.Key)
	}
	if spec.RelayIP != "203.0.113.7" || spec.RelayPort != 3478 {
		t.Fatalf("endpoint %s:%d", spec.RelayIP, spec.RelayPort)
	}
	if !bytes.Equal(spec.RelayToken, bytesRepeat(0xAB, 16)) || !bytes.Equal(spec.AuthToken, bytesRepeat(0xCD, 8)) {
		t.Fatal("tokens")
	}
	if string(spec.IntegrityKey) != "relay-key" || spec.SSRC == 0 {
		t.Fatal("integrity key or ssrc")
	}
}

func TestXpopSelectionKeepsCredentialsBoundThroughMediaSetup(t *testing.T) {
	for _, normalAvailable := range []bool{false, true} {
		children := []waBinary.Node{
			relayNode("key", nil, []byte("synthetic-key")),
			relayNode("auth_token", waBinary.Attrs{"id": "0"}, bytesRepeat(0x33, 8)),
			relayNode("token", waBinary.Attrs{"id": "2"}, bytesRepeat(0x22, 16)),
			relayNode("te2", waBinary.Attrs{"relay_id": "2", "token_id": "1", "xtoken_id": "2", "auth_token_id": "0"}, []byte{192, 0, 2, 1, 0x0d, 0x96}),
		}
		if normalAvailable {
			children = append(children, relayNode("token", waBinary.Attrs{"id": "1"}, bytesRepeat(0x11, 16)))
		}
		node := relayNode("relay", nil, children)
		data, ok := relay.ParseData(&node)
		if !ok {
			t.Fatal("relay parses")
		}
		spec, err := MediaSessionSpecFromRelay(signaling.CallDirectionOutgoing, specKey(), "1:0@lid", "2:0@lid", make([]byte, 32), &data)
		if err != nil {
			t.Fatal(err)
		}
		fill := byte(0x22)
		if normalAvailable {
			fill = 0x11
		}
		expected := bytesRepeat(fill, 16)
		if !bytes.Equal(spec.RelayToken, expected) || !bytes.Equal(spec.AuthToken, bytesRepeat(0x33, 8)) {
			t.Fatalf("tokens %x %x", spec.RelayToken, spec.AuthToken)
		}
		if spec.RelayIP != "192.0.2.1" || spec.RelayPort != 3478 {
			t.Fatalf("endpoint %s:%d", spec.RelayIP, spec.RelayPort)
		}
		if got := firstAllocateToken(t, spec); !bytes.Equal(got, expected) {
			t.Fatalf("allocate token %x", got)
		}
	}
}

func TestCapturedXpopTokenPermutationsKeepCredentialsWithBothAddressFamilies(t *testing.T) {
	for xToken := uint32(0); xToken < 3; xToken++ {
		children := []waBinary.Node{relayNode("key", nil, []byte("synthetic-key"))}
		for token := uint32(0); token < 3; token++ {
			children = append(children, relayNode("token", waBinary.Attrs{"id": fmt.Sprint(token)}, bytesRepeat(0x10+byte(token), 12)))
		}
		for auth := uint32(0); auth < 2; auth++ {
			children = append(children, relayNode("auth_token", waBinary.Attrs{"id": fmt.Sprint(auth)}, bytesRepeat(0xa0+byte(auth), 8)))
		}
		for relayID := uint32(0); relayID < 3; relayID++ {
			attr, token, auth := "token_id", (xToken+relayID+1)%3, "0"
			if relayID == 2 {
				attr, token, auth = "xtoken_id", xToken, "1"
			}
			v6 := []byte{0x20, 0x01, 0x0d, 0xb8}
			v6 = append(v6, make([]byte, 11)...)
			v6 = append(v6, byte(relayID)+1, 13, 150)
			for _, address := range [][]byte{{192, 0, 2, byte(relayID) + 1, 13, 150}, v6} {
				children = append(children, relayNode("te2", waBinary.Attrs{
					"relay_id":      fmt.Sprint(relayID),
					"relay_name":    fmt.Sprintf("synthetic-%d", relayID),
					attr:            fmt.Sprint(token),
					"auth_token_id": auth,
					"xrtt_ms":       "52",
					"c2r_rtt":       "7",
				}, address))
			}
		}
		node := relayNode("relay", nil, children)
		data, ok := relay.ParseData(&node)
		if !ok {
			t.Fatal("relay parses")
		}
		candidates, ok := relay.ParseCandidates(&node)
		if !ok || len(candidates) != 3 {
			t.Fatalf("candidates %v", candidates)
		}
		if candidates[2].Kind != relay.CandidateXpop || candidates[2].XRTTMs == nil || *candidates[2].XRTTMs != 52 {
			t.Fatalf("xpop candidate %+v", candidates[2])
		}
		for _, endpoint := range data.Endpoints {
			if len(endpoint.Addresses) != 2 {
				t.Fatalf("endpoint addresses %v", endpoint.Addresses)
			}
		}
		spec, err := MediaSessionSpecFromRelay(signaling.CallDirectionOutgoing, specKey(), "1:0@lid", "2:0@lid", make([]byte, 32), &data)
		if err != nil {
			t.Fatal(err)
		}
		expected := bytesRepeat(0x10+byte(xToken), 12)
		if !bytes.Equal(spec.RelayToken, expected) || !bytes.Equal(spec.AuthToken, bytesRepeat(0xa1, 8)) {
			t.Fatalf("tokens %x %x", spec.RelayToken, spec.AuthToken)
		}
		if spec.RelayIP != "192.0.2.3" || spec.RelayPort != 3478 {
			t.Fatalf("endpoint %s:%d", spec.RelayIP, spec.RelayPort)
		}
		if got := firstAllocateToken(t, spec); !bytes.Equal(got, expected) {
			t.Fatalf("allocate token %x", got)
		}
	}
}

func TestSpecAShortCallKeyIsRefused(t *testing.T) {
	_, err := MediaSessionSpecFromRelay(signaling.CallDirectionOutgoing, specKey(), "1:0@lid", "2:0@lid", make([]byte, 8), specRelay())
	var setup *MediaSetupError
	if !errors.As(err, &setup) || setup.Kind != MediaSetupBadCallKey {
		t.Fatalf("got %v", err)
	}
}

func TestARelayWithoutAKeyIsRefused(t *testing.T) {
	data := specRelay()
	data.RelayKeyASCII = nil
	_, err := MediaSessionSpecFromRelay(signaling.CallDirectionIncoming, specKey(), "1:0@lid", "2:0@lid", make([]byte, 32), data)
	var setup *MediaSetupError
	if !errors.As(err, &setup) || setup.Kind != MediaSetupRelay {
		t.Fatalf("got %v", err)
	}
}

func TestAGroupRelayBuildsAZeroKeySpec(t *testing.T) {
	r := &signaling.GroupCallRelay{
		UUID:            "relay",
		ParticipantUUID: "participant",
		WarpMITagLen:    u32p(4),
		Key:             []byte("relay-key"),
		Tokens:          [][]byte{bytesRepeat(0xAB, 16)},
		AuthTokens:      [][]byte{bytesRepeat(0xCD, 8)},
		Endpoints: []signaling.GroupCallRelayEndpoint{{
			RelayID:   1,
			RelayName: "relay-1",
			IPv4:      strp("203.0.113.9"),
			Port:      u16p(3480),
		}},
	}
	spec, err := MediaSessionSpecForGroup(signaling.CallDirectionOutgoing, specKey(), "1:0@lid", "2:0@lid", r)
	if err != nil {
		t.Fatal(err)
	}
	if spec.RelayIP != "203.0.113.9" || spec.RelayPort != 3480 {
		t.Fatalf("endpoint %s:%d", spec.RelayIP, spec.RelayPort)
	}
	if !bytes.Equal(spec.RelayToken, bytesRepeat(0xAB, 16)) || !bytes.Equal(spec.AuthToken, bytesRepeat(0xCD, 8)) {
		t.Fatal("tokens")
	}
	if !bytes.Equal(spec.CallKey, make([]byte, 32)) || spec.EnableSFrame {
		t.Fatal("bootstrap key is zeroed and sframe is off")
	}
}
