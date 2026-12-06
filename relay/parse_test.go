package relay

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"

	"github.com/w3nder/whatsmeow-voip/internal/kat"
)

func node(tag string, attrs waBinary.Attrs, content any) waBinary.Node {
	if attrs == nil {
		attrs = waBinary.Attrs{}
	}
	return waBinary.Node{Tag: tag, Attrs: attrs, Content: content}
}

func seq(from, to byte) []byte {
	var out []byte
	for b := from; b < to; b++ {
		out = append(out, b)
	}
	return out
}

func repeat(b byte, n int) []byte {
	return bytes.Repeat([]byte{b}, n)
}

func strp(s string) *string { return &s }

func sampleRelay() waBinary.Node {
	hbh30 := seq(0x40, 0x5e)
	key16 := seq(0x10, 0x20)
	return node("relay", waBinary.Attrs{"uuid": "relay-uuid", "self_pid": "11", "peer_pid": "22"}, []waBinary.Node{
		node("key", nil, []byte(base64.StdEncoding.EncodeToString(key16))),
		node("hbh_key", nil, []byte(base64.StdEncoding.EncodeToString(hbh30))),
		node("warp_mi_tag_len", nil, []byte("4")),
		node("token", waBinary.Attrs{"id": "0"}, []byte{0xaa, 0xbb, 0xcc}),
		node("auth_token", waBinary.Attrs{"id": "1"}, []byte{0x11, 0x22}),
		node("te2", waBinary.Attrs{"relay_id": "1", "relay_name": "gru1c02", "token_id": "0", "auth_token_id": "1", "c2r_rtt": "33"}, []byte{157, 240, 226, 133, 0x0d, 0x96}),
		node("te2", waBinary.Attrs{"relay_id": "2", "relay_name": "fldb1", "auth_token_id": "0", "is_fna": "1"}, []byte{10, 0, 0, 1, 0x0d, 0x96}),
	})
}

func mustParse(t *testing.T, n waBinary.Node) Data {
	t.Helper()
	d, ok := ParseData(&n)
	if !ok {
		t.Fatal("ParseData rejected the block")
	}
	return d
}

func TestParsesKeysTokensAndEndpoints(t *testing.T) {
	rd := mustParse(t, sampleRelay())
	if !bytes.Equal(rd.HBHKey, seq(0x40, 0x5e)) {
		t.Fatalf("hbh_key %x", rd.HBHKey)
	}
	if !bytes.Equal(rd.RelayKey, seq(0x10, 0x20)) {
		t.Fatalf("relay_key %x", rd.RelayKey)
	}
	if rd.WarpMITagLen == nil || *rd.WarpMITagLen != 4 {
		t.Fatal("warp_mi_tag_len")
	}
	if rd.UUID == nil || *rd.UUID != "relay-uuid" {
		t.Fatal("uuid")
	}
	if rd.SelfPID == nil || *rd.SelfPID != 11 || rd.PeerPID == nil || *rd.PeerPID != 22 {
		t.Fatal("pids")
	}
	if !bytes.Equal(rd.RelayTokens[0], []byte{0xaa, 0xbb, 0xcc}) || !bytes.Equal(rd.AuthTokens[1], []byte{0x11, 0x22}) {
		t.Fatal("tokens")
	}
	if len(rd.Endpoints) != 2 {
		t.Fatalf("endpoints %d", len(rd.Endpoints))
	}
	edge := rd.Endpoints[0]
	if edge.RelayName != "gru1c02" || edge.C2RRTTMs == nil || *edge.C2RRTTMs != 33 {
		t.Fatal("edge metadata")
	}
	if edge.IPv4TE2Bytes == nil || *edge.IPv4TE2Bytes != [6]byte{157, 240, 226, 133, 0x0d, 0x96} {
		t.Fatal("te2 bytes")
	}
	addr := edge.Addresses[0]
	if addr.IPv4 == nil || *addr.IPv4 != "157.240.226.133" || addr.Port != 3478 {
		t.Fatalf("addr %v", addr)
	}
}

func TestHBHKeyMatchesKAT(t *testing.T) {
	v := kat.Load(t)
	want := kat.Hex(t, v, "inputs", "hbhKey")
	rd := mustParse(t, sampleRelay())
	if !bytes.Equal(rd.HBHKey, want) {
		t.Fatalf("hbh_key %x want %x", rd.HBHKey, want)
	}
	double := base64.StdEncoding.EncodeToString([]byte(base64.StdEncoding.EncodeToString(want)))
	if !bytes.Equal(DecodeHBHKey([]byte(double)), want) {
		t.Fatal("double base64 hbh_key")
	}
	if !bytes.Equal(DecodeHBHKey(want), want) {
		t.Fatal("raw hbh_key")
	}
	if DecodeHBHKey(nil) != nil || DecodeHBHKey([]byte("abcd")) != nil {
		t.Fatal("invalid hbh_key accepted")
	}
}

func TestOutboundExcludesFNA(t *testing.T) {
	rd := mustParse(t, sampleRelay())
	out := OutboundEndpoints(&rd)
	if len(out) != 1 || out[0].RelayName != "gru1c02" {
		t.Fatalf("outbound %v", out)
	}
	if !IsOutboundCandidate(&rd.Endpoints[0]) || IsOutboundCandidate(&rd.Endpoints[1]) {
		t.Fatal("outbound candidate classification")
	}
}

func TestMediaRelayFallsBackWhenNoRelaylatencyCandidate(t *testing.T) {
	n := node("relay", nil, []waBinary.Node{
		node("auth_token", waBinary.Attrs{"id": "0"}, []byte{0x01}),
		node("te2", waBinary.Attrs{"relay_id": "0", "relay_name": "for2c01", "token_id": "1", "auth_token_id": "0"}, []byte{57, 144, 129, 57, 0x0d, 0x96}),
		node("te2", waBinary.Attrs{"relay_id": "1", "relay_name": "fra5c02", "token_id": "0", "auth_token_id": "0"}, []byte{157, 240, 253, 133, 0x0d, 0x96}),
	})
	rd := mustParse(t, n)
	if len(OutboundEndpoints(&rd)) != 0 {
		t.Fatal("expected no outbound")
	}
	media := MediaEndpoint(&rd)
	if media == nil || media.RelayName != "for2c01" || media.IsFNA {
		t.Fatalf("media %v", media)
	}
}

func testEndpoint(name string, tokenID uint32, ip string) Endpoint {
	return Endpoint{
		RelayName:   name,
		TokenID:     tokenID,
		AuthTokenID: 1,
		Addresses:   []Address{{Protocol: 0, IPv4: strp(ip), Port: 3478}},
	}
}

func TestMediaRelaySkipsUnusableEndpointForAUsableFallback(t *testing.T) {
	rd := Data{
		RelayTokens: [][]byte{{0xAA}},
		Endpoints:   []Endpoint{testEndpoint("unusable", 5, "1.2.3.4"), testEndpoint("usable", 0, "5.6.7.8")},
	}
	if e := MediaEndpoint(&rd); e == nil || e.RelayName != "usable" {
		t.Fatalf("selected %v", e)
	}
}

func TestMediaRelayTreatsPaddedEmptyTokenSlotAsMissing(t *testing.T) {
	rd := Data{
		RelayTokens: [][]byte{{}, {0xAA}},
		Endpoints:   []Endpoint{testEndpoint("padded", 0, "1.2.3.4"), testEndpoint("real", 1, "5.6.7.8")},
	}
	if e := MediaEndpoint(&rd); e == nil || e.RelayName != "real" {
		t.Fatalf("selected %v", e)
	}
}

func liveOutgoingRelay() Data {
	ep := func(name string, id uint32, fna bool, tokenID, auth uint32, ip string, port uint16) Endpoint {
		return Endpoint{
			RelayID:     id,
			RelayName:   name,
			TokenID:     tokenID,
			AuthTokenID: auth,
			IsFNA:       fna,
			Addresses: []Address{
				{Protocol: 0, IPv4: strp(ip), Port: port},
				{Protocol: 0, IPv6: strp("2804:3504:ffff:1:face:b00c:3333:4df0"), Port: port},
			},
		}
	}
	return Data{
		RelayTokens: [][]byte{{0xA0}, {0xA1}, {0xA2}},
		AuthTokens:  [][]byte{{0xB0}, {0xB1}},
		Endpoints: []Endpoint{
			ep("fimp3c01", 0, true, 0, 0, "170.78.54.98", WebClientRelayPort),
			ep("for2c01", 1, false, 1, 1, "57.144.129.57", 3478),
			ep("bsb1c01", 2, false, 2, 1, "57.144.137.57", 3478),
		},
	}
}

func TestMediaRelayPrefersTheWebClientPortEndpoint(t *testing.T) {
	rd := liveOutgoingRelay()
	e := MediaEndpoint(&rd)
	if e == nil || e.RelayName != "fimp3c01" {
		t.Fatalf("selected %v", e)
	}
	ip, port, ok := PrimaryIPv4Address(e)
	if !ok || ip != "170.78.54.98" || port != WebClientRelayPort {
		t.Fatalf("primary %s:%d", ip, port)
	}
}

func TestWebClientPortPreferenceYieldsToUsability(t *testing.T) {
	rd := liveOutgoingRelay()
	rd.Endpoints[0].TokenID = 9
	if e := MediaEndpoint(&rd); e == nil || e.RelayName != "for2c01" {
		t.Fatalf("selected %v", e)
	}
}

func TestFallsBackWhenNoEndpointUsesTheWebClientPort(t *testing.T) {
	rd := liveOutgoingRelay()
	rd.Endpoints = rd.Endpoints[1:]
	if e := MediaEndpoint(&rd); e == nil || e.RelayName != "for2c01" {
		t.Fatalf("selected %v", e)
	}
}

func TestWebClientPortIsJudgedByTheDialedIPv4Address(t *testing.T) {
	rd := liveOutgoingRelay()
	rd.Endpoints[0].Addresses[0].Port = 3478
	if e := MediaEndpoint(&rd); e == nil || e.RelayName != "for2c01" {
		t.Fatalf("selected %v", e)
	}
}

func TestIPv4BytesAndUfragAndPwd(t *testing.T) {
	rd := mustParse(t, sampleRelay())
	b, ok := IPv4AddressBytes(&rd.Endpoints[0])
	if !ok || b != [6]byte{157, 240, 226, 133, 0x0d, 0x96} {
		t.Fatalf("bytes %v", b)
	}
	ip, port, ok := PrimaryIPv4Address(&rd.Endpoints[0])
	if !ok || ip != "157.240.226.133" || port != 3478 {
		t.Fatal("primary")
	}
	if TokenToICEUfrag([]byte{0xaa, 0xbb, 0xcc}) != base64.StdEncoding.EncodeToString([]byte{0xaa, 0xbb, 0xcc}) {
		t.Fatal("ufrag")
	}
	if TokenToICEUfrag(nil) != "" {
		t.Fatal("empty ufrag")
	}
	if RelayKeyForSDP(&rd) != base64.StdEncoding.EncodeToString(seq(0x10, 0x20)) {
		t.Fatal("pwd")
	}
	if RelayKeyForSDP(&Data{}) != "" {
		t.Fatal("empty pwd")
	}
}

func TestIPv4BytesFromAddressString(t *testing.T) {
	e := Endpoint{Addresses: []Address{
		{Protocol: 1, IPv4: strp("9.9.9.9"), Port: 1},
		{Protocol: 0, IPv4: strp("1.2.300.4"), Port: 1},
		{Protocol: 0, IPv4: strp("10.0.0.2"), Port: 0x0d98},
	}}
	b, ok := IPv4AddressBytes(&e)
	if !ok || b != [6]byte{10, 0, 0, 2, 0x0d, 0x98} {
		t.Fatalf("bytes %v %v", b, ok)
	}
}

func TestTE2IPv6AndRawE2E(t *testing.T) {
	v6 := make([]byte, 18)
	v6[0], v6[1], v6[16], v6[17] = 0x20, 0x01, 0x0d, 0x96
	addr, ok := parseTE2Address(v6, 0)
	if !ok || addr.IPv6 == nil || *addr.IPv6 != "2001:0:0:0:0:0:0:0" || addr.Port != 3478 {
		t.Fatalf("ipv6 %v", addr)
	}
	if _, ok := parseTE2Address([]byte{1, 2, 3}, 0); ok {
		t.Fatal("short te2 accepted")
	}
	raw := seq(0, 40)
	if !bytes.Equal(DecodeRawE2EContent([]byte(base64.StdEncoding.EncodeToString(raw))), raw) {
		t.Fatal("raw_e2e")
	}
	if DecodeRawE2EContent([]byte(base64.StdEncoding.EncodeToString(make([]byte, 8)))) != nil {
		t.Fatal("short raw_e2e accepted")
	}
}

func TestCrossRegionRelayTakesItsXtokenID(t *testing.T) {
	te2 := func(relayID, name, tokenID, auth string, ip byte) waBinary.Node {
		return node("te2", waBinary.Attrs{"relay_id": relayID, "relay_name": name, "token_id": tokenID, "auth_token_id": auth}, []byte{57, 144, ip, 57, 0x0d, 0x96})
	}
	cross := node("te2", waBinary.Attrs{"relay_id": "2", "relay_name": "bom5c01", "xtoken_id": "2", "xrtt_ms": "52", "auth_token_id": "1"}, []byte{57, 144, 43, 57, 0x0d, 0x96})
	n := node("relay", nil, []waBinary.Node{
		node("token", waBinary.Attrs{"id": "0"}, repeat(0x00, 4)),
		node("token", waBinary.Attrs{"id": "1"}, repeat(0x01, 4)),
		node("token", waBinary.Attrs{"id": "2"}, repeat(0x02, 4)),
		node("auth_token", waBinary.Attrs{"id": "1"}, repeat(0x11, 4)),
		te2("0", "maa3c02", "1", "0", 209),
		te2("1", "bom2c03", "0", "0", 125),
		cross,
	})
	rd := mustParse(t, n)
	picked := MediaEndpoint(&rd)
	if picked == nil || picked.RelayName != "bom5c01" || picked.TokenID != 2 {
		t.Fatalf("picked %v", picked)
	}
	if !bytes.Equal(rd.RelayTokens[picked.TokenID], repeat(0x02, 4)) {
		t.Fatal("token")
	}
}

func TestTokenIDPrecedenceOverXtokenID(t *testing.T) {
	cases := []struct {
		tokenID, xtokenID *string
		want              uint32
	}{
		{strp("1"), strp("2"), 1},
		{nil, strp("2"), 2},
		{strp("abc"), strp("2"), 2},
		{strp("-1"), strp("2"), 2},
		{nil, strp("abc"), 0},
		{nil, nil, 0},
	}
	for _, c := range cases {
		attrs := waBinary.Attrs{"relay_id": "2", "relay_name": "bom5c01", "auth_token_id": "1"}
		if c.tokenID != nil {
			attrs["token_id"] = *c.tokenID
		}
		if c.xtokenID != nil {
			attrs["xtoken_id"] = *c.xtokenID
		}
		rd := mustParse(t, node("relay", nil, []waBinary.Node{node("te2", attrs, []byte{57, 144, 43, 57, 0x0d, 0x96})}))
		if rd.Endpoints[0].TokenID != c.want {
			t.Fatalf("token_id=%v xtoken_id=%v got %d", optStr(c.tokenID), optStr(c.xtokenID), rd.Endpoints[0].TokenID)
		}
	}
}

func dualRelay(normal, xpop string, tokens []waBinary.Node) waBinary.Node {
	children := append([]waBinary.Node{}, tokens...)
	children = append(children, node("te2", waBinary.Attrs{"relay_id": "2", "relay_name": "synthetic", "token_id": normal, "xtoken_id": xpop, "auth_token_id": "1"}, []byte{192, 0, 2, 1, 0x0d, 0x96}))
	return node("relay", nil, children)
}

func mustCandidates(t *testing.T, n waBinary.Node) []Candidate {
	t.Helper()
	c, ok := ParseCandidates(&n)
	if !ok {
		t.Fatal("ParseCandidates rejected the block")
	}
	return c
}

func TestBothTokenAttributesPreserveTwoCandidatesAndRTTDefaults(t *testing.T) {
	n := dualRelay("1", "2", nil)
	c := mustCandidates(t, n)
	if len(c) != 2 {
		t.Fatalf("candidates %d", len(c))
	}
	if c[0].Kind != CandidateNormal || c[0].Endpoint.TokenID != 1 || c[0].XRTTMs != nil {
		t.Fatal("normal candidate")
	}
	if c[1].Kind != CandidateXpop || c[1].Endpoint.TokenID != 2 || c[1].XRTTMs == nil || *c[1].XRTTMs != 100 {
		t.Fatal("xpop candidate")
	}
	d := mustParse(t, n)
	if len(d.Endpoints) != 2 || len(OutboundEndpoints(&d)) != 2 {
		t.Fatal("projection")
	}
}

func TestInvalidAttributesDoNotCreatePhantomNormalCandidates(t *testing.T) {
	cases := []struct {
		normal, xpop string
		kind         CandidateKind
		token        uint32
	}{
		{"abc", "2", CandidateXpop, 2},
		{"-1", "2", CandidateXpop, 2},
		{"4294967296", "2", CandidateXpop, 2},
		{"1", "abc", CandidateNormal, 1},
		{"1", "-1", CandidateNormal, 1},
		{"1", "4294967296", CandidateNormal, 1},
		{"abc", "abc", CandidateNormal, 0},
	}
	for _, tc := range cases {
		c := mustCandidates(t, dualRelay(tc.normal, tc.xpop, nil))
		if len(c) != 1 || c[0].Kind != tc.kind || c[0].Endpoint.TokenID != tc.token {
			t.Fatalf("normal=%s xpop=%s got %+v", tc.normal, tc.xpop, c)
		}
	}
}

func TestNormalAndXpopWithTheSameTokenAreStillDistinct(t *testing.T) {
	if len(mustCandidates(t, dualRelay("1", "1", nil))) != 2 {
		t.Fatal("expected 2 candidates")
	}
}

func TestMissingEmptyOrOutOfRangeNormalTokenCanUseXpop(t *testing.T) {
	for _, normal := range []string{"1", "63", "64", "4294967295"} {
		d := mustParse(t, dualRelay(normal, "2", []waBinary.Node{node("token", waBinary.Attrs{"id": "2"}, repeat(0x22, 4))}))
		sel := MediaEndpoint(&d)
		if sel == nil || sel.TokenID != 2 {
			t.Fatalf("normal=%s selected %v", normal, sel)
		}
		if !bytes.Equal(d.RelayTokens[sel.TokenID], repeat(0x22, 4)) {
			t.Fatal("token")
		}
		ip, port, ok := PrimaryIPv4Address(sel)
		if !ok || ip != "192.0.2.1" || port != 3478 {
			t.Fatal("primary")
		}
	}
}

func TestAnExplicitlyEmptyTokenDoesNotMaskTheOtherCandidate(t *testing.T) {
	for _, normalEmpty := range []bool{false, true} {
		t1, t2 := []byte{0x11}, []byte{}
		want := uint32(1)
		if normalEmpty {
			t1, t2, want = []byte{}, []byte{0x22}, 2
		}
		d := mustParse(t, dualRelay("1", "2", []waBinary.Node{
			node("token", waBinary.Attrs{"id": "1"}, t1),
			node("token", waBinary.Attrs{"id": "2"}, t2),
		}))
		if sel := MediaEndpoint(&d); sel == nil || sel.TokenID != want {
			t.Fatalf("normalEmpty=%v selected %v", normalEmpty, sel)
		}
	}
}

func TestUsableNormalTokenRetainsSelectionPreference(t *testing.T) {
	d := mustParse(t, dualRelay("1", "2", []waBinary.Node{
		node("token", waBinary.Attrs{"id": "1"}, []byte{0x11}),
		node("token", waBinary.Attrs{"id": "2"}, []byte{0x22}),
	}))
	if sel := MediaEndpoint(&d); sel == nil || sel.TokenID != 1 {
		t.Fatalf("selected %v", sel)
	}
}

func TestCandidateUpdatesReplaceAddressAndPreserveOtherFamily(t *testing.T) {
	te2 := func(ip []byte, name string) waBinary.Node {
		return node("te2", waBinary.Attrs{"relay_id": "2", "relay_name": name, "token_id": "1", "xtoken_id": "2", "xrtt_ms": "52", "max_peer_c2r_rtt": "31"}, ip)
	}
	c := mustCandidates(t, node("relay", nil, []waBinary.Node{
		te2([]byte{192, 0, 2, 1, 0x0d, 0x96}, "first"),
		te2(make([]byte, 18), "ipv6"),
		te2([]byte{192, 0, 2, 2, 0x0d, 0x98}, "latest"),
	}))
	if len(c) != 2 {
		t.Fatalf("candidates %d", len(c))
	}
	for _, cand := range c {
		if len(cand.Endpoint.Addresses) != 2 || cand.Endpoint.RelayName != "latest" {
			t.Fatalf("candidate %v", cand.Endpoint)
		}
		ip, port, ok := PrimaryIPv4Address(&cand.Endpoint)
		if !ok || ip != "192.0.2.2" || port != 3480 {
			t.Fatal("primary")
		}
		b, ok := IPv4AddressBytes(&cand.Endpoint)
		if !ok || b != [6]byte{192, 0, 2, 2, 0x0d, 0x98} {
			t.Fatal("bytes")
		}
		if cand.MaxPeerC2RRTTMs == nil || *cand.MaxPeerC2RRTTMs != 31 {
			t.Fatal("max_peer_c2r_rtt")
		}
	}
	if c[1].XRTTMs == nil || *c[1].XRTTMs != 52 {
		t.Fatal("xrtt")
	}
}

func TestTCPAndUnknownProtocolsAreNotDialedAsUDP(t *testing.T) {
	for _, protocol := range []string{"1", "2", "255", "256", "-1"} {
		d := mustParse(t, node("relay", nil, []waBinary.Node{
			node("token", nil, []byte{0x22}),
			node("te2", waBinary.Attrs{"relay_id": "2", "protocol": protocol}, []byte{192, 0, 2, 1, 0x0d, 0x98}),
		}))
		if protocol == "1" {
			if len(d.Endpoints) != 1 {
				t.Fatal("retain TCP metadata")
			}
			if _, _, ok := PrimaryIPv4Address(&d.Endpoints[0]); ok {
				t.Fatal("tcp primary")
			}
			if _, ok := IPv4AddressBytes(&d.Endpoints[0]); ok {
				t.Fatal("tcp bytes")
			}
		} else if len(d.Endpoints) != 0 {
			t.Fatalf("protocol %s kept", protocol)
		}
	}
}

func TestConflictingTokensForOneCandidateRejectTheBlock(t *testing.T) {
	n := node("relay", nil, []waBinary.Node{
		node("te2", waBinary.Attrs{"relay_id": "2", "token_id": "1"}, []byte{192, 0, 2, 1, 0x0d, 0x96}),
		node("te2", waBinary.Attrs{"relay_id": "2", "token_id": "2"}, []byte{192, 0, 2, 2, 0x0d, 0x96}),
	})
	if _, ok := ParseCandidates(&n); ok {
		t.Fatal("candidates accepted")
	}
	if _, ok := ParseData(&n); ok {
		t.Fatal("data accepted")
	}
}

func TestRejectsOutOfBoundTokenID(t *testing.T) {
	rd := mustParse(t, node("relay", nil, []waBinary.Node{
		node("token", waBinary.Attrs{"id": "4000000000"}, []byte{0xde, 0xad}),
		node("token", waBinary.Attrs{"id": "0"}, []byte{0xaa, 0xbb}),
	}))
	if len(rd.RelayTokens) > maxRelayTokens || !bytes.Equal(rd.RelayTokens[0], []byte{0xaa, 0xbb}) {
		t.Fatal("tokens")
	}
}

func TestMergePrefersPatch(t *testing.T) {
	base := mustParse(t, sampleRelay())
	merged := MergeData(base, Data{HBHKey: repeat(9, 30)})
	if !bytes.Equal(merged.HBHKey, repeat(9, 30)) {
		t.Fatal("hbh_key")
	}
	if !bytes.Equal(merged.RelayKey, base.RelayKey) || len(merged.Endpoints) != len(base.Endpoints) {
		t.Fatal("base fallback")
	}
}

func TestSelectAuthToken(t *testing.T) {
	tokens := [][]byte{{0x01}, {}, {0x03}}
	if !bytes.Equal(SelectAuthToken(tokens, 0), []byte{0x01}) || !bytes.Equal(SelectAuthToken(tokens, 2), []byte{0x03}) {
		t.Fatal("present")
	}
	if len(SelectAuthToken(tokens, 1)) != 0 || len(SelectAuthToken(tokens, 9)) != 0 {
		t.Fatal("absent")
	}
}

func TestFindRelayAndParseFromAck(t *testing.T) {
	relay := sampleRelay()
	call := node("call", nil, []waBinary.Node{node("offer", nil, []waBinary.Node{node("audio", nil, nil), relay})})
	found := FindRelay(&call)
	if found == nil || found.Tag != "relay" {
		t.Fatal("relay not found")
	}
	if FindRelay(&waBinary.Node{Tag: "call"}) != nil {
		t.Fatal("phantom relay")
	}
	ack := node("ack", nil, []waBinary.Node{relay})
	d, ok := ParseDataFromAck(&ack)
	if !ok || len(d.Endpoints) != 2 {
		t.Fatal("ack parse")
	}
	if _, ok := ParseDataFromAck(&call); ok {
		t.Fatal("relay is not a direct child of call")
	}
}

func TestDataStringRedactsSecrets(t *testing.T) {
	d := mustParse(t, sampleRelay())
	s := fmt.Sprintf("%v %+v %#v %s", d, d, d, d)
	key := base64.StdEncoding.EncodeToString(seq(0x10, 0x20))
	if strings.Contains(s, key) || strings.Contains(s, "aabbcc") || !strings.Contains(s, "[redacted]") {
		t.Fatalf("leak: %s", s)
	}
}

func TestBase64Fallbacks(t *testing.T) {
	if !bytes.Equal(DecodeRelayKeyContent([]byte("AQID")), []byte{1, 2, 3}) {
		t.Fatal("padded")
	}
	if !bytes.Equal(DecodeRelayKeyContent([]byte("AQIDBA")), []byte{1, 2, 3, 4}) {
		t.Fatal("unpadded")
	}
	if !bytes.Equal(DecodeRelayKeyContent([]byte("AQIDBA=")), []byte{1, 2, 3, 4}) {
		t.Fatal("short padding")
	}
	if !bytes.Equal(DecodeRelayKeyContent([]byte("a-b_")), []byte("a-b_")) {
		t.Fatal("non base64 passthrough")
	}
	if !bytes.Equal(DecodeRelayKeyContent([]byte("abc")), []byte("abc")) {
		t.Fatal("short passthrough")
	}
}
