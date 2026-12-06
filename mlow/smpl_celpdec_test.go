package mlow

import "testing"

type excKey struct {
	packet, frame, sf int64
}

func checkExcitation(t *testing.T, recs []any, frames [][]byte, includeInactive bool) {
	cmap := make(map[excKey]map[string]any, len(recs))
	for _, cv := range recs {
		c := fxMap(t, cv)
		cmap[excKey{fxInt(t, c["packet"]), fxInt(t, c["frame"]), fxInt(t, c["sf"])}] = c
	}

	tbl := loadSmplTables()
	synthT := loadSmplSynthTables()
	mem := loadSmplMem()
	cc := loadCcTables()
	var lstate smplLsfState
	celp := newCelpDecState()
	var trace []float32
	celp.excTrace = &trace
	var prevNlsf []float32

	uvOk, uvBad, vOk, vBad := 0, 0, 0, 0
	var worst float32
	for packet, frame := range frames {
		if len(frame) == 0 {
			continue
		}
		toc := ParseToc(frame[0])
		if toc.StdOpus || toc.Sid || (!includeInactive && !toc.Active) {
			continue
		}
		config := int(frame[0]>>2) & 1
		lowRate := (frame[0]>>2)&1 != 0
		activeVoice := int32(0)
		if toc.Active {
			activeVoice = 1
		}
		dec := NewRangeDecoder(frame[1:])
		for f := 0; f < 3; f++ {
			lsf := decodeSmplLsf(dec, tbl, &lstate, config, f, toc.Active)
			pulses := decodeSmplPulses(dec, cc, 320, 4, activeVoice, int32(config), lsf.stage1)
			voiced := lsf.stage1 == 1
			params := celpDecParams{voiced: voiced, sfPulses: pulses.subfr}
			for _, c := range pulses.subfr {
				params.totalPulses += c
			}
			if voiced {
				pr := decodeSmplPitch(dec, mem, cc, &lstate, 320, 4, int32(config), pulses.subfr)
				for b := 0; b < 8; b++ {
					params.blockLags[b] = float32(min(float64(float64(pr.blockLags[b])*0.5)+32.0, 320.0))
				}
				for sf := 0; sf < 4; sf++ {
					params.acbgIdx[sf] = pr.gainIdx[sf]
					params.fcbgIdx[sf] = max(pr.filtIdx[sf], 0)
				}
			} else {
				g := decodeSmplGains(dec, cc, 4, pulses.subfr)
				params.nrgresDbqQ14 = g.gainQ
				params.fcbgIdx = g.nrgRes
			}
			nlsf := smplReconstructNlsf(synthT, int(lsf.stage1), config, int(lsf.grid), &lsf.stage2, prevNlsf)
			trace = trace[:0]
			var sig [cdFrameLen]float32
			celp.synthFrame(nlsf, int(lsf.extra), pulses.pulses, &params, lowRate, 320, 4, sig[:])
			prevNlsf = nlsf
			for sf := 0; sf < 4; sf++ {
				c, ok := cmap[excKey{int64(packet), int64(f), int64(sf)}]
				if !ok {
					continue
				}
				if voiced {
					clags := fxF32s(t, c["lags"])
					if params.blockLags[2*sf] != clags[0] || params.blockLags[2*sf+1] != clags[1] {
						t.Fatalf("per-block lags diverge at pkt=%d f=%d sf=%d: %v,%v vs %v", packet, f, sf, params.blockLags[2*sf], params.blockLags[2*sf+1], clags[:2])
					}
				}
				var cexc [cdSubfrLen]float32
				for _, pv := range fxSlice(t, c["nz"]) {
					p := fxSlice(t, pv)
					cexc[fxInt(t, p[0])] = float32(fxFloat(t, p[1]))
				}
				base := sf * cdSubfrLen
				bad := false
				for i := 0; i < cdSubfrLen; i++ {
					d := absf(trace[base+i] - cexc[i])
					worst = fmaxf(worst, d)
					if d > 2e-5 {
						bad = true
					}
				}
				switch {
				case voiced && bad:
					vBad++
				case voiced:
					vOk++
				case bad:
					uvBad++
				default:
					uvOk++
				}
			}
		}
	}
	t.Logf("exc_pre vs reference: unvoiced ok=%d bad=%d; voiced ok=%d bad=%d; worst abs diff=%.2e", uvOk, uvBad, vOk, vBad, worst)
	if uvBad != 0 {
		t.Fatalf("unvoiced exc_pre diverges from reference (%d subframes)", uvBad)
	}
	if vBad != 0 {
		t.Fatalf("voiced exc_pre diverges from reference (%d subframes)", vBad)
	}
	if uvOk+vOk == 0 {
		t.Fatal("no subframes compared")
	}
}

func TestExcPreMatchesC(t *testing.T) {
	recs := fxSlice(t, fixtureDecode(t, "exc_pre_lags.cbor.zst"))
	checkExcitation(t, recs, fixtureFrames(t, "inbound_capture_frames.json"), false)
}

func TestExcitationMatchesShippedWasm(t *testing.T) {
	recs := fxSlice(t, fixtureDecode(t, "wasm_gennoise.cbor.zst"))
	if len(recs) != 1320 {
		t.Fatalf("wasm excitation has %d records", len(recs))
	}
	checkExcitation(t, recs, fixtureFrames(t, "wasm_derived_frames.json"), true)
}
