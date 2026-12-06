package signaling

import (
	"strconv"
	"strings"

	"go.mau.fi/whatsmeow/types"
)

const CallServer = "call"

func parseKnownServer(s string) (string, bool) {
	switch s {
	case types.DefaultUserServer, types.LegacyUserServer:
		return types.DefaultUserServer, true
	case types.HiddenUserServer, types.GroupServer, types.BroadcastServer, types.NewsletterServer,
		types.HostedServer, types.HostedLIDServer, types.MessengerServer, types.InteropServer,
		types.BotServer, CallServer:
		return s, true
	default:
		return "", false
	}
}

func rendersAgent(server string) bool {
	switch server {
	case types.DefaultUserServer, types.HiddenUserServer, types.HostedServer, types.HostedLIDServer:
		return false
	default:
		return true
	}
}

func identityAgent(j types.JID) uint8 {
	if rendersAgent(j.Server) {
		return j.RawAgent
	}
	return 0
}

func jidEqual(a, b types.JID) bool {
	return a.User == b.User &&
		a.Server == b.Server &&
		a.Device == b.Device &&
		a.Integrator == b.Integrator &&
		(a.RawAgent == b.RawAgent || identityAgent(a) == identityAgent(b))
}

func jidPtrEqual(a, b *types.JID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return jidEqual(*a, *b)
}

func toNonAD(j types.JID) types.JID {
	return types.JID{User: j.User, Server: j.Server, Integrator: j.Integrator}
}

func jidString(j types.JID) string {
	if j.User == "" {
		return j.Server
	}
	var b strings.Builder
	b.WriteString(j.User)
	if j.RawAgent > 0 && rendersAgent(j.Server) {
		b.WriteByte('.')
		b.WriteString(strconv.FormatUint(uint64(j.RawAgent), 10))
	}
	if j.Device > 0 {
		b.WriteByte(':')
		b.WriteString(strconv.FormatUint(uint64(j.Device), 10))
	}
	b.WriteByte('@')
	b.WriteString(j.Server)
	return b.String()
}

func parseU16Decimal(s string) (uint16, bool) {
	if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if s == "" {
		return 0, false
	}
	var v uint32
	for i := 0; i < len(s); i++ {
		d := s[i] - '0'
		if d > 9 {
			return 0, false
		}
		v = v*10 + uint32(d)
		if v > 0xffff {
			return 0, false
		}
	}
	return uint16(v), true
}

func parseJID(s string) (types.JID, bool) {
	if j, ok := parseJIDFast(s); ok {
		return j, true
	}
	return parseJIDFallback(s)
}

func parseJIDFast(s string) (types.JID, bool) {
	at, colon, lastDot := -1, -1, -1
scan:
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '@':
			at = i
			break scan
		case ':':
			colon = i
		case '.':
			lastDot = i
		}
	}
	if at <= 0 {
		return types.JID{}, false
	}
	userPart := s[:at]
	server, known := parseKnownServer(s[at+1:])
	if !known {
		return types.JID{}, false
	}
	if server == types.HiddenUserServer {
		user := userPart
		var device uint16
		if colon >= 0 {
			user = s[:colon]
			device, _ = parseU16Decimal(s[colon+1 : at])
		}
		return types.JID{User: user, Server: server, Device: device}, true
	}
	userBeforeColon := userPart
	var device uint16
	if colon >= 0 {
		userBeforeColon = s[:colon]
		device, _ = parseU16Decimal(s[colon+1 : at])
	}
	agentDot := -1
	if lastDot >= 0 {
		if lastDot < len(userBeforeColon) {
			agentDot = lastDot
		} else {
			agentDot = strings.LastIndexByte(userBeforeColon, '.')
		}
	}
	user := userBeforeColon
	var agent uint8
	if agentDot >= 0 {
		if v, ok := parseU16Decimal(userBeforeColon[agentDot+1:]); ok && v <= 0xff {
			user = userBeforeColon[:agentDot]
			agent = uint8(v)
		}
	}
	return types.JID{User: user, Server: server, RawAgent: agent, Device: device}, true
}

func parseJIDFallback(s string) (types.JID, bool) {
	userPart, serverStr := "", s
	if i := strings.IndexByte(s, '@'); i >= 0 {
		userPart, serverStr = s[:i], s[i+1:]
	}
	server, known := parseKnownServer(serverStr)
	if userPart == "" && !known {
		return types.JID{}, false
	}
	if serverStr == types.HiddenUserServer {
		user := userPart
		var device uint16
		if i := strings.LastIndexByte(userPart, ':'); i >= 0 {
			d, ok := parseRustUint(userPart[i+1:], 16)
			if !ok {
				return types.JID{}, false
			}
			user, device = userPart[:i], uint16(d)
		}
		return types.JID{User: user, Server: server, Device: device}, true
	}
	user := userPart
	var device uint16
	var agent uint8
	if i := strings.LastIndexByte(userPart, ':'); i >= 0 {
		d, ok := parseRustUint(userPart[i+1:], 16)
		if !ok {
			return types.JID{}, false
		}
		user, device = userPart[:i], uint16(d)
	}
	if i := strings.LastIndexByte(user, '.'); i >= 0 {
		if v, ok := parseRustUint(user[i+1:], 16); ok {
			if v > 0xff {
				return types.JID{}, false
			}
			user, agent = user[:i], uint8(v)
		}
	}
	if !known {
		return types.JID{}, false
	}
	return types.JID{User: user, Server: server, RawAgent: agent, Device: device}, true
}
