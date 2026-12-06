package relay

import (
	"encoding/json"
	"errors"
)

type LatencyKind uint8

const (
	LatencyNormal LatencyKind = iota
	LatencyXpop
)

var ErrUnknownLatencyKind = errors.New("relay: unknown latency kind")

func (k LatencyKind) String() string {
	switch k {
	case LatencyNormal:
		return "latency"
	case LatencyXpop:
		return "xlatency"
	default:
		return ""
	}
}

func ParseLatencyKind(s string) (LatencyKind, error) {
	switch s {
	case "latency":
		return LatencyNormal, nil
	case "xlatency":
		return LatencyXpop, nil
	default:
		return 0, ErrUnknownLatencyKind
	}
}

func (k LatencyKind) MarshalText() ([]byte, error) {
	s := k.String()
	if s == "" {
		return nil, ErrUnknownLatencyKind
	}
	return []byte(s), nil
}

func (k *LatencyKind) UnmarshalText(b []byte) error {
	v, err := ParseLatencyKind(string(b))
	if err != nil {
		return err
	}
	*k = v
	return nil
}

type PackedLatency uint32

func (p PackedLatency) Raw() uint32 {
	return uint32(p)
}

func (p PackedLatency) Round() uint8 {
	return uint8((uint32(p) >> 25) & 63)
}

func (p PackedLatency) RTTMs() (int32, bool) {
	v := int32(uint32(p)<<8) >> 8
	if v == 0x7fffff {
		return 0, false
	}
	return v, true
}

type LatencyEntry struct {
	Kind      LatencyKind
	Latency   PackedLatency
	RelayName *string
	Address   []byte
}

type latencyEntryJSON struct {
	Kind      LatencyKind   `json:"kind"`
	Latency   PackedLatency `json:"latency"`
	RelayName *string       `json:"relay_name,omitempty"`
	Address   []uint16      `json:"address"`
}

func (e LatencyEntry) MarshalJSON() ([]byte, error) {
	addr := make([]uint16, len(e.Address))
	for i, b := range e.Address {
		addr[i] = uint16(b)
	}
	return json.Marshal(latencyEntryJSON{Kind: e.Kind, Latency: e.Latency, RelayName: e.RelayName, Address: addr})
}

type LatencyReport struct {
	Entries []LatencyEntry
}

func (r LatencyReport) MarshalJSON() ([]byte, error) {
	entries := r.Entries
	if entries == nil {
		entries = []LatencyEntry{}
	}
	return json.Marshal(struct {
		Entries []LatencyEntry `json:"entries"`
	}{entries})
}
