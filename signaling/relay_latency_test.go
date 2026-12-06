package signaling

import (
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"

	"github.com/w3nder/whatsmeow-voip/relay"
)

func TestCaptureShapeKeepsNormalAndUnknownXpopReportsInBothFamilies(t *testing.T) {
	var children []waBinary.Node
	for _, c := range [][3]string{
		{"normal-a", "latency", "33554468"},
		{"normal-b", "latency", "33554485"},
		{"peer-only", "xlatency", "33554688"},
	} {
		for _, address := range [][]byte{{192, 0, 2, 1, 0x0d, 0x96}, make([]byte, 18)} {
			children = append(children, newNode("te").attr("relay_name", c[0]).attr(c[1], c[2]).bytes(address).build())
		}
	}
	node := newNode("relaylatency").children(children...).build()
	entries := ParseRelayLatencyEntries(&node)
	if len(entries) != 6 {
		t.Fatalf("len = %d", len(entries))
	}
	want := []int32{36, 36, 53, 53, 256, 256}
	for i, e := range entries {
		rtt, ok := e.Latency.RTTMs()
		if !ok || rtt != want[i] {
			t.Fatalf("entry %d rtt = %d %t", i, rtt, ok)
		}
		if e.Latency.Round() != 1 {
			t.Fatalf("entry %d round", i)
		}
	}
	if entries[4].Kind != relay.LatencyXpop || entries[4].RelayName == nil || *entries[4].RelayName != "peer-only" || entries[4].Latency.Raw() != 33_554_688 {
		t.Fatalf("entry 4 = %+v", entries[4])
	}
}

func TestPrecedenceMalformedValuesAndAddressBounds(t *testing.T) {
	for _, c := range []struct {
		normal, xpop string
		expected     *relay.LatencyKind
	}{
		{"33554468", "33554688", kindPtr(relay.LatencyNormal)},
		{"bad", "33554688", kindPtr(relay.LatencyXpop)},
		{"-1", "33554688", kindPtr(relay.LatencyNormal)},
		{"2147483648", "33554688", kindPtr(relay.LatencyXpop)},
		{"-2147483649", "33554688", kindPtr(relay.LatencyXpop)},
		{"4294967296", "33554688", kindPtr(relay.LatencyXpop)},
		{"bad", "bad", nil},
	} {
		for _, n := range []int{0, 5, 6, 7, 18, 19, 1024} {
			node := newNode("relaylatency").children(
				newNode("te").attr("latency", c.normal).attr("xlatency", c.xpop).bytes(make([]byte, n)).build(),
			).build()
			entries := ParseRelayLatencyEntries(&node)
			valid := n == 6 || n == 18
			if !valid || c.expected == nil {
				if len(entries) != 0 {
					t.Fatalf("%v len %d: unexpected entries", c, n)
				}
				continue
			}
			if len(entries) != 1 || entries[0].Kind != *c.expected {
				t.Fatalf("%v len %d: entries = %+v", c, n, entries)
			}
		}
	}
}

func kindPtr(k relay.LatencyKind) *relay.LatencyKind { return &k }

func TestReportLimitAndInvalidSiblings(t *testing.T) {
	var children []waBinary.Node
	for i := 0; i < 20; i++ {
		value := "33554468"
		if i%2 == 0 {
			value = "bad"
		}
		children = append(children, newNode("te").attr("latency", value).bytes(make([]byte, 6)).build())
	}
	node := newNode("relaylatency").children(children...).build()
	if got := len(ParseRelayLatencyEntries(&node)); got != MaxRelayLatencyEntries {
		t.Fatalf("len = %d", got)
	}
}

func TestPackedValuesPreserveFlagsRoundsSignedValuesAndSentinel(t *testing.T) {
	for _, c := range []struct {
		raw   uint32
		round uint8
		rtt   int32
		ok    bool
	}{
		{0, 0, 0, true},
		{0x0200_0024, 1, 36, true},
		{0x0300_0024, 1, 36, true},
		{0x7e00_0100, 63, 256, true},
		{0x02ff_ffff, 1, -1, true},
		{0x0280_0000, 1, -8_388_608, true},
		{0x027f_ffff, 1, 0, false},
		{0xffffffff, 63, -1, true},
	} {
		v := relay.PackedLatency(c.raw)
		rtt, ok := v.RTTMs()
		if v.Raw() != c.raw || v.Round() != c.round || ok != c.ok || (ok && rtt != c.rtt) {
			t.Fatalf("raw %#x: round %d rtt %d %t", c.raw, v.Round(), rtt, ok)
		}
	}
}
