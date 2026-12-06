package mlow

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"
)

func parseSmplMemJSON(t testing.TB, b []byte) *smplMem {
	t.Helper()
	var raw struct {
		Regions []struct {
			Base uint32 `json:"base"`
			B64  string `json:"b64"`
		} `json:"regions"`
		GCc    uint32 `json:"g_cc"`
		GNrg   uint32 `json:"g_nrg"`
		GPitch uint32 `json:"g_pitch"`
		Clk    uint32 `json:"clk"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatalf("smpl_cc_blob.json must parse: %v", err)
	}
	m := &smplMem{gCc: raw.GCc, gNrg: raw.GNrg, gPitch: raw.GPitch, gClk: raw.Clk}
	for _, r := range raw.Regions {
		data, err := base64.StdEncoding.DecodeString(r.B64)
		if err != nil {
			t.Fatalf("smpl_cc_blob region b64: %v", err)
		}
		m.regions = append(m.regions, region{base: r.Base, data: data})
	}
	return m
}

func tryLoadFullHeap(t testing.TB) *smplMem {
	t.Helper()
	b, err := os.ReadFile(fixturePath("smpl_cc_blob.json"))
	if err != nil {
		return nil
	}
	return parseSmplMemJSON(t, b)
}

func equalU16(a, b []uint16) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestPitchContourWindowCompleteVsHeap(t *testing.T) {
	full := tryLoadFullHeap(t)
	if full == nil {
		t.Skip("smpl_cc_blob.json absent; skipping completeness gate")
	}
	window := loadSmplMem()
	pcfg := full.gClk + 0x5704
	chkU8 := func(a uint32) {
		if window.u8(a) != full.u8(a) {
			t.Fatalf("u8 miss @ %#x", a)
		}
	}
	chkU32 := func(a uint32) {
		if window.u32(a) != full.u32(a) {
			t.Fatalf("u32 miss @ %#x", a)
		}
	}
	chkCdf := func(a uint32, n int) {
		if !equalU16(window.cdfAt(a, n), full.cdfAt(a, n)) {
			t.Fatalf("cdf miss @ %#x", a)
		}
	}
	for _, off := range []uint32{22240, 22244, 22248, 22252, 22268} {
		chkU32(pcfg + off)
	}
	numContours := int32(full.u32(pcfg + 22240))
	contourMap := full.u32(pcfg + 22244)
	lagCdf := full.u32(pcfg + 22248)
	fracBase := full.u32(pcfg + 22252)
	deltaCdf := full.u32(pcfg + 22268)

	chkCdf(lagCdf, int(max(numContours+1, 0)))
	for di := range uint32(10) {
		lo := int32(full.u8(0xe7ef0 + di*2))
		hi := int32(full.u8(0xe7ef0 + di*2 + 1))
		chkU8(0xe7ef0 + di*2)
		chkU8(0xe7ef0 + di*2 + 1)
		if rN := (hi - lo) + 2; rN >= 2 {
			chkCdf(lagCdf+uint32(lo)*2, int(rN))
		}
	}

	maxPrev := int32(0)
	for c := range numContours {
		ctrBase := pcfg + uint32(c)*0x44
		sc := max(full.i32(ctrBase+0x1d78), 1)
		for s := range sc {
			maxPrev = max(maxPrev, full.i32(ctrBase+0x1d38+uint32(s)*4))
		}
	}
	for prev := int32(0); prev <= maxPrev; prev++ {
		chkCdf(deltaCdf+uint32(prev)*20, 10)
	}

	for i := range uint32(217) {
		chkU8(contourMap + i)
	}

	for c := range numContours {
		ctrBase := pcfg + uint32(c)*0x44
		sc := full.i32(ctrBase + 0x1d78)
		chkU32(ctrBase + 0x1d78)
		chkU32(ctrBase + 0x1d38)
		chkU32(ctrBase + 0x1d58)
		for s := range max(sc, 0) {
			chkU32(ctrBase + 0x1d38 + uint32(s)*4)
			chkU32(ctrBase + 0x1d58 + uint32(s)*4)
		}
		for segSel := range uint32(3) {
			fracSegBase := fracBase + segSel*0x280
			for nl2 := range int32(0x40) {
				chkCdf(fracSegBase+uint32(nl2*2)+0xfe, 65)
			}
		}
	}
}

func TestSmplMemWindowLayout(t *testing.T) {
	m := loadSmplMem()
	if m.gClk != memGClk || m.gPitch != memGPitch {
		t.Fatal("window globals")
	}
	pcfg := m.gClk + 0x5704
	if m.u32(pcfg+22240) != memNumContours {
		t.Fatalf("num_contours %d", m.u32(pcfg+22240))
	}
	if m.u32(pcfg+22244) != memHdrContourMap || m.u32(pcfg+22248) != memHdrLagCdf ||
		m.u32(pcfg+22252) != memHdrFracBase || m.u32(pcfg+22268) != memHdrDeltaCdf {
		t.Fatal("pcfg header pointers")
	}
	lag := m.cdfAt(memHdrLagCdf, memNumContours+1)
	if lag[0] != 0 {
		t.Fatal("lag cdf must start at 0")
	}
	for i := 1; i < len(lag); i++ {
		if lag[i] <= lag[i-1] {
			t.Fatalf("lag cdf not increasing at %d", i)
		}
	}
	b, ok := m.cdfBytes(memHdrLagCdf, memNumContours+1)
	if !ok || len(b) != 2*(memNumContours+1) {
		t.Fatal("cdf bytes in place")
	}
	if _, ok := m.cdfBytes(0x10, 4); ok {
		t.Fatal("out-of-window bytes must be absent")
	}
	if m.u32(0x10) != 0 || m.u8(0x10) != 0 {
		t.Fatal("out-of-window reads must be zero")
	}
}
