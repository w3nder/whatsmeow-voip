package signaling

import (
	waBinary "go.mau.fi/whatsmeow/binary"

	"github.com/w3nder/whatsmeow-voip/relay"
)

const MaxRelayLatencyEntries = 8

func ParseRelayLatencyEntries(node *waBinary.Node) []relay.LatencyEntry {
	var entries []relay.LatencyEntry
	children := nodeChildren(node)
	for i := range children {
		if len(entries) >= MaxRelayLatencyEntries {
			break
		}
		child := &children[i]
		if child.Tag != "te" {
			continue
		}
		attrs := newAttrParser(child)
		found := false
		var kind relay.LatencyKind
		var value uint32
		for _, k := range [...]relay.LatencyKind{relay.LatencyNormal, relay.LatencyXpop} {
			s, ok := attrs.optionalString(k.String())
			if !ok {
				continue
			}
			v, ok := parseRustInt(s, 32)
			if !ok {
				continue
			}
			kind, value, found = k, uint32(int32(v)), true
			break
		}
		if !found {
			continue
		}
		b, ok := contentBytes(child)
		if !ok || (len(b) != 6 && len(b) != 18) {
			continue
		}
		entries = append(entries, relay.LatencyEntry{
			Kind:      kind,
			Latency:   relay.PackedLatency(value),
			RelayName: attrs.optionalStringPtr("relay_name"),
			Address:   cloneBytes(b),
		})
	}
	return entries
}
