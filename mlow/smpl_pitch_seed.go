package mlow

import "sync"

const (
	numBlocksegs   = 217
	numBlocktracks = 187
	pitchNumBlocks = 9
	numSubframes   = 8
)

type blockSeg struct {
	nblocks int
	blocks  []int
	seglens []int
}

type blockTrack struct {
	track       [numSubframes]int
	meanblock   float32
	trackdeltas float32
}

type pitchTables struct {
	blocksegs          []blockSeg
	blocktracks        []blockTrack
	blocksegs2idx      []int
	blocksegIdxCmf     []uint32
	deltaLagCmfs       [][]uint32
	blocksegsIx        [][2]int
	firstblockRange    [][2]int
	blockTransitionCmf [][]uint32
}

func newPitchTables(
	blocksegs []blockSeg,
	blocktracks []blockTrack,
	blocksegs2idx []int,
	blocksegIdxCmf []uint32,
	deltaLagCmfs [][]uint32,
	blocksegsIx [][2]int,
	firstblockRange [][2]int,
	blockTransitionCmf [][]uint32,
) *pitchTables {
	return &pitchTables{
		blocksegs:          blocksegs,
		blocktracks:        blocktracks,
		blocksegs2idx:      blocksegs2idx,
		blocksegIdxCmf:     blocksegIdxCmf,
		deltaLagCmfs:       deltaLagCmfs,
		blocksegsIx:        blocksegsIx,
		firstblockRange:    firstblockRange,
		blockTransitionCmf: blockTransitionCmf,
	}
}

var loadPitchTables = sync.OnceValue(func() *pitchTables {
	seed := mustLoadBlob("pitch_seed.bin", pitchSeedBlob, decodePitchSeed)
	return seed.build()
})

func ecDecodeUniform(dec *RangeDecoder, n uint32) uint32 {
	cmfLow := dec.Decode(n)
	dec.Update(cmfLow, cmfLow+1, n)
	return cmfLow
}

func decodeBlocksegs(dec *RangeDecoder) blockSeg {
	const nLen, nBlock, nSeglen = 6, 9, 4
	n := int(ecDecodeUniform(dec, nLen) + 1)
	blocks := make([]int, 0, n)
	seglens := make([]int, 0, n)
	for range n {
		blocks = append(blocks, int(ecDecodeUniform(dec, nBlock)))
		seglens = append(seglens, int(ecDecodeUniform(dec, nSeglen)+1))
	}
	return blockSeg{nblocks: n, blocks: blocks, seglens: seglens}
}

func genBlocktrack(blocksegs []blockSeg, blocksegsIx [][2]int) []blockTrack {
	out := make([]blockTrack, 0, numBlocktracks)
	for trackIdx := 0; trackIdx < numBlocktracks && trackIdx < len(blocksegsIx); trackIdx++ {
		si := blocksegsIx[trackIdx][0]
		if si >= len(blocksegs) {
			out = append(out, blockTrack{})
			continue
		}
		seg := blocksegs[si]
		var track [numSubframes]int
		segIdx := 0
		var meanblock, trackdeltas float32
		for b := 0; b < seg.nblocks; b++ {
			for range seg.seglens[b] {
				if segIdx < numSubframes {
					track[segIdx] = seg.blocks[b]
				}
				segIdx++
			}
			meanblock += float32(seg.blocks[b] * seg.seglens[b])
			if b != 0 {
				d := seg.blocks[b-1] - seg.blocks[b]
				if d < 0 {
					d = -d
				}
				trackdeltas += float32(d)
			}
		}
		meanblock /= numSubframes
		out = append(out, blockTrack{track: track, meanblock: meanblock, trackdeltas: trackdeltas})
	}
	return out
}

func pitchDcmfToCmf(dcmf []byte) []uint32 {
	dcmfLen := len(dcmf)
	cmf := make([]uint32, dcmfLen+1)
	var sum int64
	for n := range dcmfLen {
		tmp := int32(dcmf[n]) + 1
		tmp *= tmp
		if tmp > 65535 {
			tmp = 65535
		}
		cmf[n+1] = uint32(tmp)
		sum += int64(tmp)
	}
	cmf[0] = 0
	for n := 1; n < dcmfLen+1; n++ {
		prev := int64(cmf[n-1])
		add := (int64(cmf[n])*(32767-int64(dcmfLen)))/sum + 1
		cmf[n] = uint32(prev + add)
	}
	return cmf
}

func bytePairs(b []byte) [][2]int {
	out := make([][2]int, 0, len(b)/2)
	for i := 0; i+2 <= len(b); i += 2 {
		out = append(out, [2]int{int(b[i]), int(b[i+1])})
	}
	return out
}

func dcmfRowsToCmfs(b []byte, size int) [][]uint32 {
	var out [][]uint32
	for _, c := range chunks(b, size) {
		out = append(out, pitchDcmfToCmf(c))
	}
	return out
}

func (s *pitchSeed) build() *pitchTables {
	dec := NewRangeDecoder(s.blocksegsBitstream)
	blocksegs := make([]blockSeg, 0, numBlocksegs)
	for range numBlocksegs {
		blocksegs = append(blocksegs, decodeBlocksegs(dec))
	}
	blocksegsIx := bytePairs(s.blocksegsIx)
	firstblockRange := bytePairs(s.firstblockRange)
	blocktracks := genBlocktrack(blocksegs, blocksegsIx)
	blocksegs2idx := make([]int, len(s.blocksegs2idx))
	for i, x := range s.blocksegs2idx {
		blocksegs2idx[i] = int(x)
	}
	return newPitchTables(
		blocksegs,
		blocktracks,
		blocksegs2idx,
		pitchDcmfToCmf(s.blocksegIdxDcmf),
		dcmfRowsToCmfs(s.deltaLagDcmfs, 319),
		blocksegsIx,
		firstblockRange,
		dcmfRowsToCmfs(s.blockTransitionDcmf, pitchNumBlocks),
	)
}

type contourWindowParts struct {
	records         []contourRecord
	contourMap      []byte
	firstblockRange [][2]int
	lagCdf          []uint32
	fracCmfs        [][]uint32
	deltaCmfs       [][]uint32
}

type contourRecord struct {
	lags    []int
	seglens []int
}

func (s *pitchSeed) buildContourWindow() contourWindowParts {
	dec := NewRangeDecoder(s.blocksegsBitstream)
	records := make([]contourRecord, 0, numBlocksegs)
	for range numBlocksegs {
		bs := decodeBlocksegs(dec)
		records = append(records, contourRecord{lags: bs.blocks, seglens: bs.seglens})
	}
	return contourWindowParts{
		records:         records,
		contourMap:      append([]byte(nil), s.blocksegs2idx...),
		firstblockRange: bytePairs(s.firstblockRange),
		lagCdf:          pitchDcmfToCmf(s.blocksegIdxDcmf),
		fracCmfs:        dcmfRowsToCmfs(s.deltaLagDcmfs, 319),
		deltaCmfs:       dcmfRowsToCmfs(s.blockTransitionDcmf, pitchNumBlocks),
	}
}
