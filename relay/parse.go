package relay

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

const HBHKeyLen = 30

const WhatsAppRelayPort uint16 = 3478

const WebClientRelayPort uint16 = 3480

const maxRelayTokens = 64

type Address struct {
	Protocol uint8
	IPv4     *string
	IPv6     *string
	Port     uint16
}

type Endpoint struct {
	RelayID      uint32
	RelayName    string
	TokenID      uint32
	AuthTokenID  uint32
	IsFNA        bool
	IPv4TE2Bytes *[6]byte
	Addresses    []Address
	C2RRTTMs     *uint32
}

type CandidateKind uint8

const (
	CandidateNormal CandidateKind = iota
	CandidateXpop
)

func (k CandidateKind) String() string {
	switch k {
	case CandidateNormal:
		return "Normal"
	case CandidateXpop:
		return "Xpop"
	default:
		return "CandidateKind(" + strconv.Itoa(int(k)) + ")"
	}
}

type Candidate struct {
	Kind            CandidateKind
	Endpoint        Endpoint
	XRTTMs          *uint32
	MaxPeerC2RRTTMs *uint32
}

type Data struct {
	HBHKey        []byte
	HBHKeyASCII   []byte
	RelayKey      []byte
	RelayKeyASCII []byte
	WarpMITagLen  *uint32
	UUID          *string
	SelfPID       *uint32
	PeerPID       *uint32
	RelayTokens   [][]byte
	AuthTokens    [][]byte
	Endpoints     []Endpoint
}

func (d Data) String() string {
	redact := func(b []byte) string {
		if b == nil {
			return "None"
		}
		return "Some(\"[redacted]\")"
	}
	return fmt.Sprintf(
		"RelayData { hbh_key: %s, hbh_key_ascii: %s, relay_key: %s, relay_key_ascii: %s, warp_mi_tag_len: %s, uuid: %s, self_pid: %s, peer_pid: %s, relay_tokens: [%d redacted], auth_tokens: [%d redacted], endpoints: %v }",
		redact(d.HBHKey), redact(d.HBHKeyASCII), redact(d.RelayKey), redact(d.RelayKeyASCII),
		optU32(d.WarpMITagLen), optStr(d.UUID), optU32(d.SelfPID), optU32(d.PeerPID),
		len(d.RelayTokens), len(d.AuthTokens), d.Endpoints,
	)
}

func (d Data) GoString() string {
	return d.String()
}

func optU32(v *uint32) string {
	if v == nil {
		return "None"
	}
	return "Some(" + strconv.FormatUint(uint64(*v), 10) + ")"
}

func optStr(v *string) string {
	if v == nil {
		return "None"
	}
	return "Some(" + strconv.Quote(*v) + ")"
}

func parseUint(s string, bits int) (uint64, bool) {
	if len(s) > 1 && s[0] == '+' {
		s = s[1:]
	}
	if s == "" || s[0] == '+' || s[0] == '-' {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, bits)
	return v, err == nil
}

func parseU32(s string) (uint32, bool) {
	v, ok := parseUint(s, 32)
	return uint32(v), ok
}

func parseI32(s string) (int32, bool) {
	v, err := strconv.ParseInt(s, 10, 32)
	return int32(v), err == nil
}

func attrString(n *waBinary.Node, key string) (string, bool) {
	if n.Attrs == nil {
		return "", false
	}
	v, ok := n.Attrs[key]
	if !ok || v == nil {
		return "", false
	}
	switch t := v.(type) {
	case string:
		return t, true
	case types.JID:
		return t.String(), true
	case *types.JID:
		if t == nil {
			return "", false
		}
		return t.String(), true
	case []byte:
		return string(t), true
	case fmt.Stringer:
		return t.String(), true
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, bool:
		return fmt.Sprint(t), true
	default:
		return "", false
	}
}

func attrU32(n *waBinary.Node, key string) (uint32, bool) {
	s, ok := attrString(n, key)
	if !ok {
		return 0, false
	}
	return parseU32(s)
}

func attrU32Ptr(n *waBinary.Node, key string) *uint32 {
	v, ok := attrU32(n, key)
	if !ok {
		return nil
	}
	return &v
}

func looksLikeBase64(txt []byte) bool {
	if len(txt) < 4 {
		return false
	}
	for _, c := range txt {
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlnum && c != '+' && c != '/' && c != '=' {
			return false
		}
	}
	return true
}

func tryDecodeBase64(b []byte) ([]byte, bool) {
	if !utf8.Valid(b) || !looksLikeBase64(b) {
		return nil, false
	}
	txt := string(b)
	if out, err := base64.StdEncoding.Strict().DecodeString(txt); err == nil {
		return nonNil(out), true
	}
	if out, err := base64.RawStdEncoding.Strict().DecodeString(strings.TrimRight(txt, "=")); err == nil {
		return nonNil(out), true
	}
	return nil, false
}

func nonNil(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}

func cloneBytes(b []byte) []byte {
	return append([]byte{}, b...)
}

func nodeContentBytes(n *waBinary.Node) ([]byte, bool) {
	switch c := n.Content.(type) {
	case []byte:
		return cloneBytes(c), true
	case string:
		return []byte(c), true
	default:
		return nil, false
	}
}

func DecodeHBHKey(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	decoded, ok := tryDecodeBase64(b)
	if !ok {
		decoded = cloneBytes(b)
	}
	if len(decoded) != HBHKeyLen {
		if inner, ok := tryDecodeBase64(decoded); ok && len(inner) == HBHKeyLen {
			decoded = inner
		}
	}
	if len(decoded) != HBHKeyLen {
		return nil
	}
	return decoded
}

func DecodeRelayKeyContent(b []byte) []byte {
	if decoded, ok := tryDecodeBase64(b); ok {
		return decoded
	}
	return cloneBytes(b)
}

func DecodeRawE2EContent(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	decoded, ok := tryDecodeBase64(b)
	if !ok {
		decoded = cloneBytes(b)
	}
	if len(decoded) < 32 {
		return nil
	}
	return decoded
}

func parseIndexedTokens(children []waBinary.Node, tag string) [][]byte {
	var tokens [][]byte
	for i := range children {
		node := &children[i]
		if node.Tag != tag {
			continue
		}
		b, ok := nodeContentBytes(node)
		if !ok {
			continue
		}
		id := uint64(len(tokens))
		if s, ok := attrString(node, "id"); ok {
			if v, ok := parseUint(s, strconv.IntSize); ok {
				id = v
			}
		}
		if id >= maxRelayTokens {
			continue
		}
		for uint64(len(tokens)) <= id {
			tokens = append(tokens, []byte{})
		}
		tokens[id] = b
	}
	return tokens
}

func parseTE2Address(b []byte, protocol uint8) (Address, bool) {
	switch len(b) {
	case 6:
		ip := fmt.Sprintf("%d.%d.%d.%d", b[0], b[1], b[2], b[3])
		return Address{
			Protocol: protocol,
			IPv4:     &ip,
			Port:     uint16(b[4])<<8 | uint16(b[5]),
		}, true
	case 18:
		parts := make([]string, 0, 8)
		for i := 0; i < 16; i += 2 {
			parts = append(parts, strconv.FormatUint(uint64(uint16(b[i])<<8|uint16(b[i+1])), 16))
		}
		ip := strings.Join(parts, ":")
		return Address{
			Protocol: protocol,
			IPv6:     &ip,
			Port:     uint16(b[16])<<8 | uint16(b[17]),
		}, true
	default:
		return Address{}, false
	}
}

func ParseData(relayNode *waBinary.Node) (Data, bool) {
	children := relayNode.GetChildren()
	findBytes := func(tag string) ([]byte, bool) {
		for i := range children {
			if children[i].Tag == tag {
				return nodeContentBytes(&children[i])
			}
		}
		return nil, false
	}

	keyBytes, hasKey := findBytes("key")
	hbhKeyBytes, hasHBH := findBytes("hbh_key")
	var warpMITagLen *uint32
	if b, ok := findBytes("warp_mi_tag_len"); ok && utf8.Valid(b) {
		if n, ok := parseU32(strings.TrimSpace(string(b))); ok && n > 0 {
			warpMITagLen = &n
		}
	}

	relayTokens := parseIndexedTokens(children, "token")
	authTokens := parseIndexedTokens(children, "auth_token")

	candidates, ok := ParseCandidates(relayNode)
	if !ok {
		return Data{}, false
	}
	var endpoints []Endpoint
	for _, c := range candidates {
		endpoints = append(endpoints, c.Endpoint)
	}

	d := Data{
		WarpMITagLen: warpMITagLen,
		RelayTokens:  relayTokens,
		AuthTokens:   authTokens,
		Endpoints:    endpoints,
	}
	if hasHBH {
		d.HBHKey = DecodeHBHKey(hbhKeyBytes)
		d.HBHKeyASCII = hbhKeyBytes
	}
	if hasKey {
		d.RelayKey = DecodeRelayKeyContent(keyBytes)
		d.RelayKeyASCII = keyBytes
	}
	if s, ok := attrString(relayNode, "uuid"); ok {
		d.UUID = &s
	}
	d.SelfPID = attrU32Ptr(relayNode, "self_pid")
	d.PeerPID = attrU32Ptr(relayNode, "peer_pid")
	return d, true
}

type candidateKey struct {
	relayID uint32
	kind    CandidateKind
}

func ParseCandidates(relayNode *waBinary.Node) ([]Candidate, bool) {
	var candidates []Candidate
	indexByKey := make(map[candidateKey]int)
	children := relayNode.GetChildren()
	for i := range children {
		te2 := &children[i]
		if te2.Tag != "te2" {
			continue
		}
		b, ok := nodeContentBytes(te2)
		if !ok {
			continue
		}
		relayID, _ := attrU32(te2, "relay_id")
		relayName, _ := attrString(te2, "relay_name")
		normalID, hasNormal := attrU32(te2, "token_id")
		xpopID, hasXpop := attrU32(te2, "xtoken_id")
		authTokenID, _ := attrU32(te2, "auth_token_id")
		var protocol32 int32
		if s, ok := attrString(te2, "protocol"); ok {
			if v, ok := parseI32(s); ok {
				protocol32 = v
			}
		}
		if protocol32 < 0 || protocol32 > 1 {
			continue
		}
		protocol := uint8(protocol32)
		fna, _ := attrString(te2, "is_fna")
		isFNA := fna == "1"
		c2rRTTMs := attrU32Ptr(te2, "c2r_rtt")
		maxPeerC2RRTTMs := attrU32Ptr(te2, "max_peer_c2r_rtt")
		xrttMs, ok := attrU32(te2, "xrtt_ms")
		if !ok {
			xrttMs = 100
		}
		address, ok := parseTE2Address(b, protocol)
		if !ok {
			continue
		}
		if !hasNormal && !hasXpop {
			normalID, hasNormal = 0, true
		}
		ipv4 := address.IPv4 != nil
		entries := [2]struct {
			kind    CandidateKind
			tokenID uint32
			present bool
		}{
			{CandidateNormal, normalID, hasNormal},
			{CandidateXpop, xpopID, hasXpop},
		}
		for _, e := range entries {
			if !e.present {
				continue
			}
			key := candidateKey{relayID, e.kind}
			idx, found := indexByKey[key]
			if !found {
				candidates = append(candidates, Candidate{
					Kind: e.kind,
					Endpoint: Endpoint{
						RelayID:     relayID,
						RelayName:   relayName,
						TokenID:     e.tokenID,
						AuthTokenID: authTokenID,
						IsFNA:       isFNA,
						C2RRTTMs:    copyU32(c2rRTTMs),
					},
					XRTTMs:          xrttFor(e.kind, xrttMs),
					MaxPeerC2RRTTMs: copyU32(maxPeerC2RRTTMs),
				})
				idx = len(candidates) - 1
				indexByKey[key] = idx
			}
			candidate := &candidates[idx]
			endpoint := &candidate.Endpoint
			if endpoint.TokenID != e.tokenID {
				return nil, false
			}
			endpoint.RelayName = relayName
			endpoint.AuthTokenID = authTokenID
			endpoint.IsFNA = isFNA
			endpoint.C2RRTTMs = copyU32(c2rRTTMs)
			candidate.MaxPeerC2RRTTMs = copyU32(maxPeerC2RRTTMs)
			candidate.XRTTMs = xrttFor(e.kind, xrttMs)
			endpoint.Addresses = slices.DeleteFunc(endpoint.Addresses, func(old Address) bool {
				return old.Protocol == protocol && (old.IPv4 != nil) == ipv4
			})
			endpoint.Addresses = append(endpoint.Addresses, copyAddress(address))
			if len(b) == 6 && protocol == 0 {
				var six [6]byte
				copy(six[:], b)
				endpoint.IPv4TE2Bytes = &six
			}
		}
	}
	return candidates, true
}

func xrttFor(kind CandidateKind, xrtt uint32) *uint32 {
	if kind != CandidateXpop {
		return nil
	}
	return &xrtt
}

func copyU32(v *uint32) *uint32 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func copyAddress(a Address) Address {
	if a.IPv4 != nil {
		s := *a.IPv4
		a.IPv4 = &s
	}
	if a.IPv6 != nil {
		s := *a.IPv6
		a.IPv6 = &s
	}
	return a
}

func ParseDataFromAck(ackNode *waBinary.Node) (Data, bool) {
	content, ok := ackNode.Content.([]waBinary.Node)
	if !ok {
		return Data{}, false
	}
	for i := range content {
		if content[i].Tag == "relay" {
			return ParseData(&content[i])
		}
	}
	return Data{}, false
}

func MergeData(base, patch Data) Data {
	out := Data{
		HBHKey:        orBytes(patch.HBHKey, base.HBHKey),
		HBHKeyASCII:   orBytes(patch.HBHKeyASCII, base.HBHKeyASCII),
		RelayKey:      orBytes(patch.RelayKey, base.RelayKey),
		RelayKeyASCII: orBytes(patch.RelayKeyASCII, base.RelayKeyASCII),
		WarpMITagLen:  orPtr(patch.WarpMITagLen, base.WarpMITagLen),
		UUID:          orPtr(patch.UUID, base.UUID),
		SelfPID:       orPtr(patch.SelfPID, base.SelfPID),
		PeerPID:       orPtr(patch.PeerPID, base.PeerPID),
		RelayTokens:   patch.RelayTokens,
		AuthTokens:    patch.AuthTokens,
		Endpoints:     patch.Endpoints,
	}
	if len(patch.RelayTokens) == 0 {
		out.RelayTokens = base.RelayTokens
	}
	if len(patch.AuthTokens) == 0 {
		out.AuthTokens = base.AuthTokens
	}
	if len(patch.Endpoints) == 0 {
		out.Endpoints = base.Endpoints
	}
	return out
}

func orBytes(a, b []byte) []byte {
	if a != nil {
		return a
	}
	return b
}

func orPtr[T any](a, b *T) *T {
	if a != nil {
		return a
	}
	return b
}

func IsOutboundCandidate(e *Endpoint) bool {
	return !e.IsFNA && e.AuthTokenID != 0
}

func OutboundEndpoints(d *Data) []Endpoint {
	var out []Endpoint
	for i := range d.Endpoints {
		if IsOutboundCandidate(&d.Endpoints[i]) {
			out = append(out, d.Endpoints[i])
		}
	}
	slices.SortStableFunc(out, func(a, b Endpoint) int {
		switch {
		case a.RelayID < b.RelayID:
			return -1
		case a.RelayID > b.RelayID:
			return 1
		default:
			return 0
		}
	})
	return out
}

func MediaEndpoint(d *Data) *Endpoint {
	usable := func(e *Endpoint) bool {
		if _, _, ok := PrimaryIPv4Address(e); !ok {
			return false
		}
		if uint64(e.TokenID) >= uint64(len(d.RelayTokens)) {
			return false
		}
		return len(d.RelayTokens[e.TokenID]) > 0
	}
	onWebClientPort := func(e *Endpoint) bool {
		_, port, ok := PrimaryIPv4Address(e)
		return ok && port == WebClientRelayPort
	}
	find := func(pred func(*Endpoint) bool) *Endpoint {
		for i := range d.Endpoints {
			if pred(&d.Endpoints[i]) {
				return &d.Endpoints[i]
			}
		}
		return nil
	}
	pick := func(usableOnly bool) *Endpoint {
		gate := func(e *Endpoint) bool { return !usableOnly || usable(e) }
		if e := find(func(e *Endpoint) bool { return onWebClientPort(e) && gate(e) }); e != nil {
			return e
		}
		if e := find(func(e *Endpoint) bool { return IsOutboundCandidate(e) && gate(e) }); e != nil {
			return e
		}
		if e := find(func(e *Endpoint) bool { return !e.IsFNA && gate(e) }); e != nil {
			return e
		}
		return find(gate)
	}
	if e := pick(true); e != nil {
		return e
	}
	return pick(false)
}

func IPv4AddressBytes(e *Endpoint) ([6]byte, bool) {
	if e.IPv4TE2Bytes != nil {
		return *e.IPv4TE2Bytes, true
	}
	for _, addr := range e.Addresses {
		if addr.Protocol != 0 || addr.IPv4 == nil {
			continue
		}
		var octets []byte
		for _, part := range strings.Split(*addr.IPv4, ".") {
			if v, ok := parseUint(part, 8); ok {
				octets = append(octets, byte(v))
			}
		}
		if len(octets) != 4 {
			continue
		}
		var buf [6]byte
		copy(buf[:4], octets)
		buf[4] = byte(addr.Port >> 8)
		buf[5] = byte(addr.Port)
		return buf, true
	}
	return [6]byte{}, false
}

func PrimaryIPv4Address(e *Endpoint) (string, uint16, bool) {
	for _, a := range e.Addresses {
		if a.Protocol == 0 && a.IPv4 != nil {
			return *a.IPv4, a.Port, true
		}
	}
	return "", 0, false
}

func SelectAuthToken(authTokens [][]byte, authTokenID uint32) []byte {
	if uint64(authTokenID) >= uint64(len(authTokens)) {
		return []byte{}
	}
	token := authTokens[authTokenID]
	if len(token) == 0 {
		return []byte{}
	}
	return cloneBytes(token)
}

func TokenToICEUfrag(token []byte) string {
	if len(token) == 0 {
		return ""
	}
	return base64.StdEncoding.EncodeToString(token)
}

func RelayKeyForSDP(d *Data) string {
	if len(d.RelayKey) == 0 {
		return ""
	}
	return base64.StdEncoding.EncodeToString(d.RelayKey)
}

func FindRelay(n *waBinary.Node) *waBinary.Node {
	if n.Tag == "relay" {
		return n
	}
	children, ok := n.Content.([]waBinary.Node)
	if !ok {
		return nil
	}
	for i := range children {
		if found := FindRelay(&children[i]); found != nil {
			return found
		}
	}
	return nil
}

func (a Address) String() string {
	return fmt.Sprintf("RelayAddress { protocol: %d, ipv4: %s, ipv6: %s, port: %d }", a.Protocol, optStr(a.IPv4), optStr(a.IPv6), a.Port)
}

func (e Endpoint) String() string {
	te2 := "None"
	if e.IPv4TE2Bytes != nil {
		b := e.IPv4TE2Bytes
		te2 = fmt.Sprintf("Some([%d, %d, %d, %d, %d, %d])", b[0], b[1], b[2], b[3], b[4], b[5])
	}
	return fmt.Sprintf(
		"RelayEndpoint { relay_id: %d, relay_name: %q, token_id: %d, auth_token_id: %d, is_fna: %t, ipv4_te2_bytes: %s, addresses: %v, c2r_rtt_ms: %s }",
		e.RelayID, e.RelayName, e.TokenID, e.AuthTokenID, e.IsFNA, te2, e.Addresses, optU32(e.C2RRTTMs),
	)
}
