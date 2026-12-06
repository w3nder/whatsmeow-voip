package engine

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/h264"
)

func TestTheContractNeverNamesTheEngine(t *testing.T) {
	forbidden := []string{"CallEngine", "RunCall", "runCall", "ResidentMediaSession", "relay.Transport", "MediaStatsCell", "MediaPipeline"}
	for _, name := range []string{"fake_backend.go", "contract.go"} {
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for number, line := range strings.Split(string(source), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			for _, needle := range forbidden {
				if strings.Contains(line, needle) {
					t.Errorf("the neutral contract reached into the engine: %s:%d %s", name, number+1, strings.TrimSpace(line))
				}
			}
		}
	}
}

func TestExternalBackendsConstructOwnedVideoFramesWithoutAnEngine(t *testing.T) {
	sender, err := types.ParseJID("100000000000001@lid")
	if err != nil {
		t.Fatal(err)
	}
	device, err := types.ParseJID("100000000000001:2@lid")
	if err != nil {
		t.Fatal(err)
	}
	pid := uint32(0)
	frame := h264.VideoFrame{Data: []byte{0, 0, 0, 1, 0x65, 0x80}, Keyframe: true, Orientation: 3, Sender: &sender, Device: &device, Pid: &pid, Timestamp: ^uint32(0), Generation: 42}
	sink := NewBoundedMailbox[h264.VideoFrame](1)
	if err := sink.TrySend(frame); err != nil {
		t.Fatal(err)
	}
	delivered, err := sink.TryRecv()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(delivered.Data, []byte{0, 0, 0, 1, 0x65, 0x80}) || !delivered.Keyframe || delivered.Orientation != 3 {
		t.Fatal("frame fields")
	}
	if delivered.Sender.String() != "100000000000001@lid" || delivered.Device.String() != "100000000000001:2@lid" {
		t.Fatalf("identities %s %s", delivered.Sender, delivered.Device)
	}
	if delivered.Pid == nil || *delivered.Pid != 0 || delivered.Timestamp != ^uint32(0) || delivered.Generation != 42 {
		t.Fatal("frame metadata")
	}
	direct := h264.VideoFrame{Data: []byte{}, Generation: 1}
	if direct.Sender != nil || direct.Device != nil || direct.Pid != nil || direct.Timestamp != 0 {
		t.Fatal("direct frame carries no group identity")
	}
}
