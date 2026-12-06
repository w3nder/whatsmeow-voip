package mlow

import (
	"bytes"
	"errors"
	"testing"
)

func TestDepackOneRedundantPlusMain(t *testing.T) {
	p := []byte{0x85, 0x03, 0x00, 0xAA, 0xBB, 0xCC, 0x50, 0x11, 0x22, 0x33}
	frames, err := DepackSplitRed(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 {
		t.Fatalf("got %d frames", len(frames))
	}
	if !bytes.Equal(frames[0].Data, []byte{0xAA, 0xBB, 0xCC}) || frames[0].TimeCode != 5 || frames[0].IsMain {
		t.Fatalf("bad redundant frame %+v", frames[0])
	}
	if !bytes.Equal(frames[1].Data, []byte{0x50, 0x11, 0x22, 0x33}) || frames[1].TimeCode != 0 || !frames[1].IsMain {
		t.Fatalf("bad main frame %+v", frames[1])
	}
}

func TestDepackNoRedundantJustMain(t *testing.T) {
	frames, err := DepackSplitRed([]byte{0x00, 0x50, 0x11, 0x22})
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || !frames[0].IsMain || !bytes.Equal(frames[0].Data, []byte{0x50, 0x11, 0x22}) {
		t.Fatalf("bad frames %+v", frames)
	}
}

func TestDepackEmptyPacketErrors(t *testing.T) {
	if _, err := DepackSplitRed(nil); !errors.Is(err, ErrRedPktSizeZero) {
		t.Fatalf("got %v", err)
	}
}

func TestDepackBareFrameIsRejected(t *testing.T) {
	if _, err := DepackSplitRed([]byte{0x90, 0x01, 0x02}); err == nil {
		t.Fatal("a bare DTX frame must not parse as SplitRed")
	}
}
