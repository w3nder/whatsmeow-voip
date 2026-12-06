package mlow

import (
	"encoding/binary"
	"math"
	"testing"
)

func synthMicSamples(t testing.TB) []int16 {
	t.Helper()
	raw := fixtureBytes(t, "synth_mic.raw")
	out := make([]int16, len(raw)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(raw[2*i:]))
	}
	return out
}

func TestVadSilenceGivesLowActivity(t *testing.T) {
	vad := newSmplVadState()
	r := vad.processPacket(make([]int16, 960), 320)
	for _, v := range r.vadResults {
		if v > 0.05 {
			t.Fatalf("silence activity %v", v)
		}
	}
}

func TestVadOnsetOfSpeechlikeSignalIsActive(t *testing.T) {
	vad := newSmplVadState()
	quiet := make([]int16, 960)
	for range 30 {
		vad.processPacket(quiet, 320)
	}
	seed := uint32(0x12345678)
	loud := make([]int16, 960)
	for i := range loud {
		tt := float32(i) / 16000.0
		tone := sinf(2.0*math.Pi*200.0*tt) + sinf(2.0*math.Pi*900.0*tt) + sinf(2.0*math.Pi*2500.0*tt)
		seed = seed*1664525 + 1013904223
		noise := float32(seed>>16)/65536.0 - 0.5
		loud[i] = int16(6000.0 * (tone/3.0 + 0.2*noise))
	}
	r := vad.processPacket(loud, 320)
	onset := max(r.vadResults[0], r.vadResults[1], r.vadResults[2])
	if onset <= 0.5 {
		t.Fatalf("speech-like onset activity %v", onset)
	}
}

func TestVadMatchesCGroundTruth(t *testing.T) {
	samples := synthMicSamples(t)
	gt := fxSlice(t, fixtureJSON(t, "vad_ground_truth.json"))
	vad := newSmplVadState()
	type res struct {
		spact float32
		cav   int64
	}
	var results []res
	for p := 0; p+960 <= len(samples); p += 960 {
		r := vad.processPacket(samples[p:p+960], 320)
		cav := int64(0)
		if r.codedAsActiveVoice {
			cav = 1
		}
		for f := 0; f < 3; f++ {
			results = append(results, res{r.vadResults[f], cav})
		}
	}
	for _, rv := range gt {
		rec := fxMap(t, rv)
		pkt := fxInt(t, rec["pkt"])
		frame := fxInt(t, rec["frame"])
		got := results[pkt*3+frame]
		want := float32(fxFloat(t, rec["spact"]))
		if absF32(got.spact-want) >= 1e-4 {
			t.Fatalf("pkt %d frame %d: spact %v != ref %v", pkt, frame, got.spact, want)
		}
		if got.cav != fxInt(t, rec["cav"]) {
			t.Fatalf("pkt %d frame %d: cav mismatch", pkt, frame)
		}
	}
}

func TestVadMatchesWasmRouting(t *testing.T) {
	samples := synthMicSamples(t)
	gt := fxSlice(t, fixtureJSON(t, "wasm_derived_vad.json"))
	vad := newSmplVadState()
	nActive := 0
	for pkt := 0; (pkt+1)*960 <= len(samples); pkt++ {
		r := vad.processPacket(samples[pkt*960:(pkt+1)*960], 320)
		want := fxInt(t, fxMap(t, gt[pkt])["cav"])
		got := int64(0)
		if r.codedAsActiveVoice {
			got = 1
		}
		if got != want {
			t.Fatalf("pkt %d: cav mismatch against shipped routing", pkt)
		}
		nActive += int(want)
	}
	if len(gt) != 110 {
		t.Fatalf("vector must cover the whole synth stream, got %d", len(gt))
	}
	if nActive != 99 {
		t.Fatalf("routing must retain 99 active packets, got %d", nActive)
	}
}

func TestVadSpeechActivityMatchesShippedWasm(t *testing.T) {
	records := fxSlice(t, fixtureDecode(t, "wasm_signal_mode.cbor.zst"))
	if len(records) != 330 {
		t.Fatalf("records %d", len(records))
	}
	samples := synthMicSamples(t)
	vad := newSmplVadState()
	for packet := 0; (packet+1)*960 <= len(samples); packet++ {
		r := vad.processPacket(samples[packet*960:(packet+1)*960], 320)
		for internal := 0; internal < 3; internal++ {
			want := float32(fxFloat(t, fxMap(t, records[packet*3+internal])["sp_act_prob"]))
			if r.vadResults[internal] != want {
				t.Fatalf("packet %d frame %d: speech activity %v vs %v", packet, internal, r.vadResults[internal], want)
			}
		}
	}
}
