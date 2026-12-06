package media

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"
)

func TestUnwrapsCapturePinnedGroupForwardingEnvelopes(t *testing.T) {
	vectors := []struct {
		packet, expected string
		headerLen        int
	}{
		{"0902336e0100018890e1001300120c96772e6aa9", "90e1001300120c96772e6aa9", 8},
		{"09047eb5410001000000001090e100010013fbf08f1df407", "90e100010013fbf08f1df407", 12},
		{"0907338f2900020a00c801e000000000000090780001000331808cd481d5", "90780001000331808cd481d5", 18},
	}
	for _, v := range vectors {
		packet, _ := hex.DecodeString(v.packet)
		expected, _ := hex.DecodeString(v.expected)
		unwrapped, err := UnwrapGroupForwardingPacket(packet)
		if err != nil || !bytes.Equal(unwrapped.Payload, expected) || !unwrapped.GroupForwarded || unwrapped.ForwardingHeaderLen != v.headerLen {
			t.Fatalf("%s: %+v %v", v.packet, unwrapped, err)
		}
		if ClassifyRelayPacket(unwrapped.Payload) != RelayPacketRTP {
			t.Fatal("classify")
		}
	}
}

func TestGroupForwardingPassesPlainPacketsAndRejectsMalformedEnvelopes(t *testing.T) {
	rtp := []byte{0x90, 0xe1, 0, 1, 0, 0, 0, 1, 0, 0, 0, 2}
	got, err := UnwrapGroupForwardingPacket(rtp)
	if err != nil || !bytes.Equal(got.Payload, rtp) || got.GroupForwarded || got.ForwardingHeaderLen != 0 {
		t.Fatal(got, err)
	}
	for _, packet := range [][]byte{
		{0x09},
		{0x09, 0xff},
		{0x09, 0x02, 0, 0, 0, 0, 0, 0},
		{0x09, 0x02, 0, 0, 0, 0, 0, 0, 0x10, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
	} {
		if _, err := UnwrapGroupForwardingPacket(packet); !errors.Is(err, ErrGroupForwarding) {
			t.Fatalf("%x: %v", packet, err)
		}
	}
}

func TestClassifyFirstByte(t *testing.T) {
	check := func(data []byte, want RelayPacketKind) {
		t.Helper()
		if got := ClassifyRelayPacket(data); got != want {
			t.Fatalf("%x: %v want %v", data, got, want)
		}
	}
	check([]byte{0x00, 0x01}, RelayPacketStun)
	check([]byte{0x00, 0x03}, RelayPacketStun)
	check([]byte{0x80, 0xc8, 0, 1, 0, 0, 0, 1}, RelayPacketRTCP)
	check([]byte{0x8f, 0xce, 0, 2, 0, 0, 0, 1, 0, 0, 0, 2}, RelayPacketRTCP)
	video := make([]byte, 12)
	video[0] = 0x80
	video[1] = 0x61
	check(video, RelayPacketRTP)
	video[1] = 0xe1
	check(video, RelayPacketRTP)
	audio := make([]byte, 16)
	audio[0] = 0x90
	audio[1] = 0x78
	check(audio, RelayPacketRTP)
	check([]byte{0xff, 0xff}, RelayPacketOther)
	check([]byte{0x00}, RelayPacketOther)
}
