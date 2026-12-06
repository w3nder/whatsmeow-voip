package mlow

import (
	"math"
	"reflect"
	"testing"
)

func TestLsfSeedBuildGoldenChecksums(t *testing.T) {
	built := lsfBuiltTables()
	st1v := built.cb.st1At(1)
	check := func(name string, got float32, want uint32) {
		t.Helper()
		if math.Float32bits(got) != want {
			t.Fatalf("%s: got %#x want %#x", name, math.Float32bits(got), want)
		}
	}
	check("cbhalf[1][0][0]", st1v.cbhalf[0][0], 0x3d93b440)
	check("we[1][0][0][0]", st1v.we[0][0][0], 0x3e0ff885)
	check("wie[1][0][0][0]", st1v.wie[0][0][0], 0x4062b10f)
	check("bits[1][0]", st1v.bits[0], 0x40883c1d)
	if got := built.cb.st2At(1, 0, 0).numQlvls[0]; got != 6 {
		t.Fatalf("numQlvls[1][0][0][0] = %d", got)
	}
	check("Qlvls[1][0][0][0][0]", built.cb.st2At(1, 0, 0).qlvls[0][0], 0xbf2c0e76)
	if got := built.tables.lsfStage2[1][0][0][0]; !reflect.DeepEqual(got, []uint16{0, 33, 140, 932, 6942, 28552, 32763}) {
		t.Fatalf("lsf_stage2[1][0][0][0] = %v", got)
	}
	if got := len(built.synth.valtables[1][0][0][0]); got != 6 {
		t.Fatalf("valtables width = %d", got)
	}
}

func TestLsfSeedGrid16Derivation(t *testing.T) {
	seed := mustLoadBlob("lsf_seed.bin", lsfSeedBlob, decodeLsfSeed)
	nested := seed.reshape()
	synth := seed.build().synth
	if !reflect.DeepEqual(synth.grid16Alpha, nested.regCond) {
		t.Fatal("grid16_alpha != reg_cond")
	}
	for v := range 2 {
		if !reflect.DeepEqual(synth.grid16W[v], nested.mean[1-v]) {
			t.Fatalf("grid16_w[%d] != mean[1-v]", v)
		}
		for lr := range 2 {
			m := unpack8x16(nested.rotCond8[v][lr], seedRotCondScale[v], seedRotCondMin[v])
			want := make([]float32, 0, 256)
			for i := range m {
				want = append(want, m[i][:]...)
			}
			if !reflect.DeepEqual(synth.grid16Matrices[v][lr], want) {
				t.Fatalf("grid16_matrices[%d][%d] != unpack8(rot_cond_8)", v, lr)
			}
		}
	}
}

func TestLsfSeedFlatWalkConsumesWholeRom(t *testing.T) {
	seed := mustLoadBlob("lsf_seed.bin", lsfSeedBlob, decodeLsfSeed)
	if len(seed.st2AllQlvls8) != seedSt2Len || len(seed.st2AllQlvlDcmfs) != seedSt2Len {
		t.Fatalf("st2 rom lengths %d %d", len(seed.st2AllQlvls8), len(seed.st2AllQlvlDcmfs))
	}
	nested := seed.reshape()
	total := 0
	for v := range 2 {
		for lr := range 2 {
			for c := 0; c < seedCentroids+1; c++ {
				for i := range seedOrder {
					total += int(nested.st2MaxQi[v][lr][c][i]) - int(nested.st2MinQi[v][lr][c][i]) + 1
				}
			}
		}
	}
	if total != seedSt2Len {
		t.Fatalf("flat walk consumes %d entries, want %d", total, seedSt2Len)
	}
}
