package relay

import (
	"encoding/json"
	"testing"
)

func TestRelayKindUsesTheSameWireAndJSONMapping(t *testing.T) {
	for _, c := range []struct {
		kind LatencyKind
		wire string
	}{{LatencyNormal, "latency"}, {LatencyXpop, "xlatency"}} {
		if c.kind.String() != c.wire {
			t.Fatal("wire")
		}
		if k, err := ParseLatencyKind(c.wire); err != nil || k != c.kind {
			t.Fatal("parse")
		}
		b, err := json.Marshal(c.kind)
		if err != nil || string(b) != `"`+c.wire+`"` {
			t.Fatalf("json %s", b)
		}
		var k LatencyKind
		if err := json.Unmarshal(b, &k); err != nil || k != c.kind {
			t.Fatal("json decode")
		}
	}
	if _, err := ParseLatencyKind("bogus"); err == nil {
		t.Fatal("bogus accepted")
	}
}

func TestRelayPayloadJSONPreservesAbsentEmptyAndPresentNames(t *testing.T) {
	for _, name := range []*string{nil, strp(""), strp("synthetic")} {
		report := LatencyReport{Entries: []LatencyEntry{{
			Kind:      LatencyXpop,
			Latency:   PackedLatency(33_554_688),
			RelayName: name,
			Address:   []byte{192, 0, 2, 1, 13, 150},
		}}}
		b, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		var v struct {
			Entries []map[string]any `json:"entries"`
		}
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		got, present := v.Entries[0]["relay_name"]
		if (name == nil) == present || (name != nil && got != *name) {
			t.Fatalf("relay_name %v in %s", got, b)
		}
		if v.Entries[0]["kind"] != "xlatency" || v.Entries[0]["latency"] != float64(33_554_688) {
			t.Fatalf("payload %s", b)
		}
		addr, _ := v.Entries[0]["address"].([]any)
		if len(addr) != 6 || addr[5] != float64(150) {
			t.Fatalf("address %s", b)
		}
	}
	b, _ := json.Marshal(LatencyReport{})
	if string(b) != `{"entries":[]}` {
		t.Fatal(string(b))
	}
}

func TestPackedLatencyRoundsFlagsAndBoundaries(t *testing.T) {
	cases := []struct {
		raw   uint32
		round uint8
		rtt   int32
		ok    bool
	}{
		{33_554_468, 1, 36, true},
		{33_554_485, 1, 53, true},
		{33_554_688, 1, 256, true},
		{0, 0, 0, true},
		{0xffffffff, 63, -1, true},
		{0x7fffff, 0, 0, false},
		{0x800000, 0, -8388608, true},
		{0x7ffffe | 1<<24 | 1<<31, 0, 0x7ffffe, true},
		{63<<25 | 0x7fffff | 1<<24, 63, 0, false},
	}
	for _, c := range cases {
		p := PackedLatency(c.raw)
		if p.Raw() != c.raw || p.Round() != c.round {
			t.Fatalf("raw=%#x round %d", c.raw, p.Round())
		}
		rtt, ok := p.RTTMs()
		if ok != c.ok || (ok && rtt != c.rtt) {
			t.Fatalf("raw=%#x rtt %d %v", c.raw, rtt, ok)
		}
	}
	for round := uint32(0); round < 64; round++ {
		for _, flags := range []uint32{0, 1 << 24, 1 << 31, 1<<31 | 1<<24} {
			for _, rtt := range []uint32{0, 1, 0x7ffffe, 0x7fffff, 0x800000, 0xffffff} {
				p := PackedLatency(round<<25 | flags | rtt)
				if uint32(p.Round()) != round {
					t.Fatal("round")
				}
				got, ok := p.RTTMs()
				want := int32(rtt<<8) >> 8
				if (rtt == 0x7fffff) == ok || (ok && got != want) {
					t.Fatalf("rtt %#x", rtt)
				}
			}
		}
	}
}
