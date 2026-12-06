package mlow

import (
	"bytes"
	"compress/zlib"
	"testing"
)

func TestEmbeddedSeedsMatchTestdata(t *testing.T) {
	for name, blob := range map[string][]byte{
		"lsf_seed.bin":   lsfSeedBlob,
		"pitch_seed.bin": pitchSeedBlob,
		"cc_seed.bin":    ccSeedBlob,
	} {
		if !bytes.Equal(blob, fixtureBytes(t, name)) {
			t.Fatalf("embedded %s differs from testdata", name)
		}
	}
}

func TestSeedBlobsDecode(t *testing.T) {
	lsf, err := loadBlob(lsfSeedBlob, decodeLsfSeed)
	if err != nil {
		t.Fatal(err)
	}
	if len(lsf.rot8) != 2*16*16*16 || len(lsf.rotCond8) != 2*2*16*16 || len(lsf.cb16) != 2*16*16 ||
		len(lsf.cinv16) != 2*136 || len(lsf.cmf) != 2*17 || len(lsf.cmfCond) != 2*18 ||
		len(lsf.lsfSel) != 9 || len(lsf.lsfExtra) != 3 || len(lsf.mean) != 32 ||
		len(lsf.minDist) != 34 || len(lsf.regCond) != 2 || len(lsf.qstep) != 4 ||
		len(lsf.st2MinQi) != 2*2*17*16 || len(lsf.st2MaxQi) != 2*2*17*16 {
		t.Fatal("lsf seed shapes")
	}
	pitch, err := loadBlob(pitchSeedBlob, decodePitchSeed)
	if err != nil {
		t.Fatal(err)
	}
	if len(pitch.blocksegsBitstream) != 676 || len(pitch.blocksegs2idx) != 217 || len(pitch.blocksegsIx) != 187*2 ||
		len(pitch.firstblockRange) != 9*2 || len(pitch.blocksegIdxDcmf) != 217 || len(pitch.deltaLagDcmfs) != 3*319 ||
		len(pitch.blockTransitionDcmf) != 81 {
		t.Fatal("pitch seed shapes")
	}
	cc, err := loadBlob(ccSeedBlob, decodeCcSeed)
	if err != nil {
		t.Fatal(err)
	}
	if len(cc.nrgresGain4Dcmf) != 84 || len(cc.nrgresShape4Dcmf) != 98 || len(cc.fcbgOffsetDcmf) != 3*4*176 ||
		len(cc.acbgainsHrDcmf) != 17*16 || len(cc.fcbgainsVDcmf) != 34 || len(cc.fcbgainsVDeltaDcmf) != 67 ||
		len(cc.acbgainsCbHrQ14) != 32 || cc.gainReconBase != 0xf35e0 || len(cc.nPulsesDcmfBgn) != 17 ||
		len(cc.nPulsesDcmfUv) != 33 || len(cc.nPulsesDcmfV) != 33 {
		t.Fatal("cc seed shapes")
	}
}

func zlibBytes(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zlib.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestProtobufDecoderHandlesWireForms(t *testing.T) {
	msg := []byte{
		0x08, 0x96, 0x01,
		0x12, 0x03, 0x01, 0x02, 0x03,
		0x1a, 0x01, 0x05,
		0xf8, 0x01, 0x07,
	}
	hw, err := decodeHeapWindow(append([]byte{0x0a, byte(len(msg))}, append(msg, 0x10, 0x2a, 0x28, 0x09)...))
	if err != nil {
		t.Fatal(err)
	}
	if len(hw.regions) != 1 || hw.gCc != 42 || hw.gClk != 9 {
		t.Fatalf("heap window %+v", hw)
	}
	if hw.regions[0].base != 150 || !bytes.Equal(hw.regions[0].data, []byte{1, 2, 3}) {
		t.Fatalf("region %+v", hw.regions[0])
	}
	cc, err := decodeCcSeed([]byte{0x38, 0x03, 0x3a, 0x02, 0x04, 0x05})
	if err != nil {
		t.Fatal(err)
	}
	if len(cc.acbgainsCbHrQ14) != 3 || cc.acbgainsCbHrQ14[0] != -2 || cc.acbgainsCbHrQ14[1] != 2 || cc.acbgainsCbHrQ14[2] != -3 {
		t.Fatalf("zigzag %v", cc.acbgainsCbHrQ14)
	}
	lsf, err := decodeLsfSeed([]byte{0x6d, 0x00, 0x00, 0x80, 0x3f, 0x6a, 0x04, 0x00, 0x00, 0x00, 0x40})
	if err != nil {
		t.Fatal(err)
	}
	if len(lsf.mean) != 2 || lsf.mean[0] != 1 || lsf.mean[1] != 2 {
		t.Fatalf("floats %v", lsf.mean)
	}
	if _, err := decodeCcSeed([]byte{0x08, 0x01}); err == nil {
		t.Fatal("wire type mismatch must fail")
	}
	if _, err := decodeCcSeed([]byte{0x0a, 0x05, 0x01}); err == nil {
		t.Fatal("truncated length must fail")
	}
	if _, err := loadBlob(zlibBytes(t, []byte{0x4a, 0x01, 0x07}), decodePitchSeed); err != nil {
		t.Fatalf("unknown fields must be skipped: %v", err)
	}
	if _, err := loadBlob([]byte{1, 2, 3}, decodePitchSeed); err == nil {
		t.Fatal("corrupt zlib must fail")
	}
}
