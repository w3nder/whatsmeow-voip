package mlow

import "testing"

func TestTocMatchesGoAll256(t *testing.T) {
	recs := fxSlice(t, fixtureJSON(t, "toc_vectors.json"))
	if len(recs) != 256 {
		t.Fatalf("want 256 records, got %d", len(recs))
	}
	for _, rv := range recs {
		rec := fxMap(t, rv)
		b := byte(fxInt(t, rec["b"]))
		tc := ParseToc(b)
		check := func(name string, got, want bool) {
			if got != want {
				t.Fatalf("%s b=0x%02x: got %v want %v", name, b, got, want)
			}
		}
		check("std", tc.StdOpus, fxBool(t, rec["std"]))
		check("sid", tc.Sid, fxBool(t, rec["sid"]))
		check("vad", tc.Vad, fxBool(t, rec["vad"]))
		if tc.SampleRate != int(fxInt(t, rec["sr"])) {
			t.Fatalf("sr b=0x%02x", b)
		}
		if !tc.StdOpus && tc.FrameMs != int(fxInt(t, rec["ms"])) {
			t.Fatalf("ms b=0x%02x", b)
		}
		check("voiced", tc.Fec, fxBool(t, rec["voiced"]))
		check("active", tc.Active, fxBool(t, rec["active"]))
		check("f2", tc.LowRate, fxBool(t, rec["f2"]))
		check("f0", tc.Stereo, fxBool(t, rec["f0"]))
	}
}

func TestEscapeDurationsAgreeWithTheEscapeWriter(t *testing.T) {
	celtMs := [4]int{3, 5, 10, 20}
	escape := func(toc byte) byte {
		config := toc >> 3
		mode := config - 16
		stereo := (toc >> 2) & 1
		return 0xC0 | mode<<2 | stereo<<1
	}
	checked := 0
	for config := byte(16); config < 32; config++ {
		for _, stereo := range []byte{0, 1} {
			b := escape(config<<3 | stereo<<2)
			tc := ParseToc(b)
			if !tc.StdOpus {
				t.Fatalf("config %d must escape into the CELT range", config)
			}
			if tc.FrameMs != celtMs[config&3] {
				t.Fatalf("config %d round-tripped to the wrong duration (byte %#04x)", config, b)
			}
			checked++
		}
	}
	if checked != 32 {
		t.Fatal("every CELT configuration must be covered")
	}
}
