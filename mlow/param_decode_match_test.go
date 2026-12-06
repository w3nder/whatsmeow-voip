package mlow

import (
	"slices"
	"testing"
)

type diagParam struct {
	packet, frame, sf int
	voiced            bool
	nrgresDbqQ14      int32
	fcbgIdx           int32
}

func diagDecodeParams(t *testing.T) []diagParam {
	frames := fixtureFrames(t, "inbound_capture_frames.json")
	tbl := loadSmplTables()
	mem := loadSmplMem()
	cc := loadCcTables()
	var lstate smplLsfState
	var out []diagParam
	for packet, frame := range frames {
		if len(frame) == 0 {
			continue
		}
		toc := ParseToc(frame[0])
		if toc.StdOpus || toc.Sid || !toc.Active {
			continue
		}
		config := int(frame[0]>>2) & 1
		dec := NewRangeDecoder(frame[1:])
		for f := 0; f < 3; f++ {
			lsf := decodeSmplLsf(dec, tbl, &lstate, config, f, true)
			pulses := decodeSmplPulses(dec, cc, smplIntfLen, 4, 1, int32(config), lsf.stage1)
			if lsf.stage1 == 1 {
				pr := decodeSmplPitch(dec, mem, cc, &lstate, smplIntfLen, 4, int32(config), pulses.subfr)
				for sf := 0; sf < 4; sf++ {
					out = append(out, diagParam{packet, f, sf, true, pr.gainIdx[sf], pr.filtIdx[sf]})
				}
			} else {
				g := decodeSmplGains(dec, cc, 4, pulses.subfr)
				for sf := 0; sf < 4; sf++ {
					out = append(out, diagParam{packet, f, sf, false, g.gainQ[sf], g.nrgRes[sf]})
				}
			}
		}
	}
	return out
}

func TestNrgresFcbgMatchCReference(t *testing.T) {
	carr := fxSlice(t, fixtureDecode(t, "gennoise_params_dump.cbor.zst"))
	cmap := make(map[excKey]map[string]any, len(carr))
	for _, cv := range carr {
		c := fxMap(t, cv)
		cmap[excKey{fxInt(t, c["packet"]), fxInt(t, c["frame"]), fxInt(t, c["sf"])}] = c
	}
	if len(cmap) != len(carr) {
		t.Fatal("duplicate (packet, frame, sf) keys in the C param dump would hide coverage")
	}
	uvNrgres, uvFcbg, vFcbg, voicedClass := 0, 0, 0, 0
	for _, r := range diagDecodeParams(t) {
		c, ok := cmap[excKey{int64(r.packet), int64(r.frame), int64(r.sf)}]
		if !ok {
			continue
		}
		cv := fxInt(t, c["voiced"]) == 1
		cnrg := int32(fxInt(t, c["nrgres_dbq_Q14"]))
		cfcbg := int32(fxInt(t, c["fcbg_idx"]))
		cnp := fxInt(t, c["sf_pulses"])
		if r.voiced != cv {
			t.Fatalf("voiced flag at %v", r)
		}
		voicedClass++
		if cv {
			if cnp > 0 {
				if r.fcbgIdx != cfcbg {
					t.Fatalf("voiced fcbg_idx at %v: %d vs %d", r, r.fcbgIdx, cfcbg)
				}
				vFcbg++
			}
			continue
		}
		if r.nrgresDbqQ14 != cnrg {
			t.Fatalf("unvoiced nrgres_dbq_Q14 at %v: %d vs %d", r, r.nrgresDbqQ14, cnrg)
		}
		uvNrgres++
		if cnp > 0 {
			if r.fcbgIdx != cfcbg {
				t.Fatalf("unvoiced fcbg_idx at %v: %d vs %d", r, r.fcbgIdx, cfcbg)
			}
			uvFcbg++
		}
	}
	if voicedClass == 0 || uvNrgres == 0 || uvFcbg == 0 || vFcbg == 0 {
		t.Fatalf("coverage too thin: class=%d uv_nrgres=%d uv_fcbg=%d v_fcbg=%d", voicedClass, uvNrgres, uvFcbg, vFcbg)
	}
}

func TestAllWireParametersMatchShippedWasm(t *testing.T) {
	frames := fixtureFrames(t, "wasm_derived_frames.json")
	records := fxSlice(t, fixtureDecode(t, "wasm_params.cbor.zst"))
	if len(records) != len(frames)*3 {
		t.Fatalf("records %d vs frames %d", len(records), len(frames))
	}
	tables := loadSmplTables()
	cc := loadCcTables()
	mem := loadSmplMem()
	var state smplLsfState
	voicedCount, unvoicedCount := 0, 0
	for packet, frame := range frames {
		toc := ParseToc(frame[0])
		activeVoice := int32(0)
		if toc.Active {
			activeVoice = 1
		}
		decoder := NewRangeDecoder(frame[1:])
		for internal := 0; internal < 3; internal++ {
			r := fxMap(t, records[packet*3+internal])
			if fxInt(t, r["len"]) != 320 || fxInt(t, r["subframes"]) != 4 || int(fxInt(t, r["frame"])) != internal {
				t.Fatalf("packet %d/%d: record geometry", packet, internal)
			}
			if (fxInt(t, r["cav"]) != 0) != toc.Active {
				t.Fatalf("packet %d/%d: coded-as-active flag", packet, internal)
			}
			lsf := decodeSmplLsf(decoder, tables, &state, 0, internal, toc.Active)
			if lsf.stage1 != int32(fxInt(t, r["voiced"])) {
				t.Fatalf("packet %d/%d: voiced", packet, internal)
			}
			indices := append([]int32{lsf.grid}, lsf.stage2[:]...)
			if want := fxI32s(t, r["lsf"]); !slices.Equal(indices, want) {
				t.Fatalf("packet %d/%d: LSF %v want %v", packet, internal, indices, want)
			}
			if lsf.extra != int32(fxInt(t, r["interp"])) {
				t.Fatalf("packet %d/%d: interpolation", packet, internal)
			}
			pulses := decodeSmplPulses(decoder, cc, 320, 4, activeVoice, 0, lsf.stage1)
			if want := fxI32s(t, r["pulses"]); !slices.Equal(pulses.pulses, want) {
				t.Fatalf("packet %d/%d: pulse positions/magnitudes", packet, internal)
			}
			if want := fxI32s(t, r["sf_pulses"]); !slices.Equal(pulses.subfr[:], want) {
				t.Fatalf("packet %d/%d: pulse counts", packet, internal)
			}
			var fcbg [4]int32
			if lsf.stage1 == 1 {
				voicedCount++
				pitch := decodeSmplPitch(decoder, mem, cc, &state, 320, 4, 0, pulses.subfr)
				if want := fxI32s(t, r["acbg"]); !slices.Equal(pitch.gainIdx[:], want) {
					t.Fatalf("packet %d/%d: ACB gain", packet, internal)
				}
				if want := fxI32s(t, r["lags"]); !slices.Equal(pitch.blockLags[:], want) {
					t.Fatalf("packet %d/%d: pitch lags %v want %v", packet, internal, pitch.blockLags, want)
				}
				if pitch.contour != int32(fxInt(t, r["contour"])) {
					t.Fatalf("packet %d/%d: contour", packet, internal)
				}
				fcbg = pitch.filtIdx
			} else {
				unvoicedCount++
				gains := decodeSmplGains(decoder, cc, 4, pulses.subfr)
				if want := fxI32s(t, r["energy_q14"]); !slices.Equal(gains.gainQ[:], want) {
					t.Fatalf("packet %d/%d: gain Q14", packet, internal)
				}
				fcbg = gains.nrgRes
			}
			for sf, expected := range fxI32s(t, r["fcbg"]) {
				if pulses.subfr[sf] > 0 && fcbg[sf] != expected {
					t.Fatalf("packet %d/%d/%d: FCB gain %d want %d", packet, internal, sf, fcbg[sf], expected)
				}
			}
			rng := fxSlice(t, r["range"])
			state11 := decoder.oracleState()
			if len(rng) != len(state11) {
				t.Fatalf("packet %d/%d: entropy context length", packet, internal)
			}
			for k, v := range rng {
				if uint32(fxInt(t, v)) != state11[k] {
					t.Fatalf("packet %d/%d: entropy context %v", packet, internal, state11)
				}
			}
		}
	}
	if voicedCount == 0 || unvoicedCount == 0 {
		t.Fatalf("voiced=%d unvoiced=%d", voicedCount, unvoicedCount)
	}
}
