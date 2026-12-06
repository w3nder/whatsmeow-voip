package mlow

import (
	"math"
	"testing"
)

func (p *pitchTables) debugChecksum() uint64 {
	h := uint64(0xcbf29ce484222325)
	feed := func(x uint64) {
		h ^= x
		h *= 0x00000100000001b3
	}
	for _, s := range p.blocksegs {
		feed(uint64(s.nblocks))
		for _, b := range s.blocks {
			feed(uint64(b))
		}
		for _, l := range s.seglens {
			feed(uint64(l))
		}
	}
	for _, t := range p.blocktracks {
		for _, v := range t.track {
			feed(uint64(v))
		}
		feed(uint64(math.Float32bits(t.meanblock)))
		feed(uint64(math.Float32bits(t.trackdeltas)))
	}
	for _, v := range p.blocksegs2idx {
		feed(uint64(v))
	}
	for _, v := range p.blocksegIdxCmf {
		feed(uint64(v))
	}
	for _, row := range p.deltaLagCmfs {
		for _, v := range row {
			feed(uint64(v))
		}
	}
	for _, pr := range p.blocksegsIx {
		feed(uint64(pr[0]))
		feed(uint64(pr[1]))
	}
	for _, pr := range p.firstblockRange {
		feed(uint64(pr[0]))
		feed(uint64(pr[1]))
	}
	for _, row := range p.blockTransitionCmf {
		for _, v := range row {
			feed(uint64(v))
		}
	}
	return h
}

func TestPitchSeedBuildGoldenChecksum(t *testing.T) {
	built := loadPitchTables()
	if got := built.debugChecksum(); got != 0x21ce965d809c8048 {
		t.Fatalf("pitch seed-built struct checksum %#x", got)
	}
	if len(built.blockTransitionCmf) != pitchNumBlocks {
		t.Fatalf("block transition rows %d", len(built.blockTransitionCmf))
	}
}
