package mlow

import (
	"bytes"
	"compress/zlib"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"math"
)

//go:embed tables/lsf_seed.bin
var lsfSeedBlob []byte

//go:embed tables/pitch_seed.bin
var pitchSeedBlob []byte

//go:embed tables/cc_seed.bin
var ccSeedBlob []byte

const maxTableBytes = 4 * 1024 * 1024

var (
	errPbEOF       = errors.New("mlow tables: unexpected end of protobuf data")
	errPbVarint    = errors.New("mlow tables: malformed varint")
	errPbWireType  = errors.New("mlow tables: wire type mismatch")
	errPbBadWire   = errors.New("mlow tables: invalid wire type")
	errTableTooBig = errors.New("mlow tables: inflated blob exceeds size cap")
)

func inflateTable(compressed []byte) ([]byte, error) {
	zr, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out, err := io.ReadAll(io.LimitReader(zr, maxTableBytes+1))
	if err != nil {
		return nil, err
	}
	if len(out) > maxTableBytes {
		return nil, errTableTooBig
	}
	return out, nil
}

const (
	pbVarint  = 0
	pbFixed64 = 1
	pbBytes   = 2
	pbStartGr = 3
	pbEndGr   = 4
	pbFixed32 = 5
)

type pbReader struct {
	b []byte
	i int
}

func (r *pbReader) done() bool {
	return r.i >= len(r.b)
}

func (r *pbReader) varint() (uint64, error) {
	var v uint64
	for shift := uint(0); shift < 70; shift += 7 {
		if r.i >= len(r.b) {
			return 0, errPbEOF
		}
		c := r.b[r.i]
		r.i++
		if shift == 63 && c > 1 {
			return 0, errPbVarint
		}
		v |= uint64(c&0x7f) << shift
		if c < 0x80 {
			return v, nil
		}
	}
	return 0, errPbVarint
}

func (r *pbReader) tag() (int, int, error) {
	t, err := r.varint()
	if err != nil {
		return 0, 0, err
	}
	if t>>3 == 0 || t>>3 > math.MaxInt32 {
		return 0, 0, fmt.Errorf("mlow tables: invalid field number %d", t>>3)
	}
	wt := int(t & 7)
	if wt > pbFixed32 {
		return 0, 0, errPbBadWire
	}
	return int(t >> 3), wt, nil
}

func (r *pbReader) lenBytes() ([]byte, error) {
	n, err := r.varint()
	if err != nil {
		return nil, err
	}
	if n > uint64(len(r.b)-r.i) {
		return nil, errPbEOF
	}
	out := r.b[r.i : r.i+int(n)]
	r.i += int(n)
	return out, nil
}

func (r *pbReader) fixed32() (uint32, error) {
	if len(r.b)-r.i < 4 {
		return 0, errPbEOF
	}
	v := uint32(r.b[r.i]) | uint32(r.b[r.i+1])<<8 | uint32(r.b[r.i+2])<<16 | uint32(r.b[r.i+3])<<24
	r.i += 4
	return v, nil
}

func (r *pbReader) skip(field, wt int) error {
	switch wt {
	case pbVarint:
		_, err := r.varint()
		return err
	case pbFixed64:
		if len(r.b)-r.i < 8 {
			return errPbEOF
		}
		r.i += 8
		return nil
	case pbBytes:
		_, err := r.lenBytes()
		return err
	case pbFixed32:
		if len(r.b)-r.i < 4 {
			return errPbEOF
		}
		r.i += 4
		return nil
	case pbStartGr:
		for {
			f, w, err := r.tag()
			if err != nil {
				return err
			}
			if w == pbEndGr {
				if f != field {
					return errPbWireType
				}
				return nil
			}
			if err := r.skip(f, w); err != nil {
				return err
			}
		}
	default:
		return errPbBadWire
	}
}

func pbCopyBytes(r *pbReader, wt int) ([]byte, error) {
	if wt != pbBytes {
		return nil, errPbWireType
	}
	b, err := r.lenBytes()
	if err != nil {
		return nil, err
	}
	return append([]byte(nil), b...), nil
}

func pbUint32(r *pbReader, wt int) (uint32, error) {
	if wt != pbVarint {
		return 0, errPbWireType
	}
	v, err := r.varint()
	return uint32(v), err
}

func pbRepeatedUint32(r *pbReader, wt int, dst []uint32) ([]uint32, error) {
	switch wt {
	case pbBytes:
		b, err := r.lenBytes()
		if err != nil {
			return dst, err
		}
		pr := pbReader{b: b}
		for !pr.done() {
			v, err := pr.varint()
			if err != nil {
				return dst, err
			}
			dst = append(dst, uint32(v))
		}
		return dst, nil
	case pbVarint:
		v, err := r.varint()
		if err != nil {
			return dst, err
		}
		return append(dst, uint32(v)), nil
	default:
		return dst, errPbWireType
	}
}

func zigzag32(n uint32) int32 {
	return int32(n>>1) ^ -int32(n&1)
}

func pbRepeatedSint32(r *pbReader, wt int, dst []int32) ([]int32, error) {
	switch wt {
	case pbBytes:
		b, err := r.lenBytes()
		if err != nil {
			return dst, err
		}
		pr := pbReader{b: b}
		for !pr.done() {
			v, err := pr.varint()
			if err != nil {
				return dst, err
			}
			dst = append(dst, zigzag32(uint32(v)))
		}
		return dst, nil
	case pbVarint:
		v, err := r.varint()
		if err != nil {
			return dst, err
		}
		return append(dst, zigzag32(uint32(v))), nil
	default:
		return dst, errPbWireType
	}
}

func pbRepeatedFloat(r *pbReader, wt int, dst []float32) ([]float32, error) {
	switch wt {
	case pbBytes:
		b, err := r.lenBytes()
		if err != nil {
			return dst, err
		}
		pr := pbReader{b: b}
		for !pr.done() {
			v, err := pr.fixed32()
			if err != nil {
				return dst, err
			}
			dst = append(dst, math.Float32frombits(v))
		}
		return dst, nil
	case pbFixed32:
		v, err := r.fixed32()
		if err != nil {
			return dst, err
		}
		return append(dst, math.Float32frombits(v)), nil
	default:
		return dst, errPbWireType
	}
}

func pbDecode(b []byte, field func(r *pbReader, num, wt int) (bool, error)) error {
	r := &pbReader{b: b}
	for !r.done() {
		num, wt, err := r.tag()
		if err != nil {
			return err
		}
		if wt == pbEndGr {
			return errPbBadWire
		}
		known, err := field(r, num, wt)
		if err != nil {
			return err
		}
		if !known {
			if err := r.skip(num, wt); err != nil {
				return err
			}
		}
	}
	return nil
}

type region struct {
	base uint32
	data []byte
}

type heapWindow struct {
	regions []region
	gCc     uint32
	gNrg    uint32
	gPitch  uint32
	gClk    uint32
}

func decodeRegion(b []byte) (region, error) {
	var m region
	err := pbDecode(b, func(r *pbReader, num, wt int) (bool, error) {
		var err error
		switch num {
		case 1:
			m.base, err = pbUint32(r, wt)
		case 2:
			m.data, err = pbCopyBytes(r, wt)
		default:
			return false, nil
		}
		return true, err
	})
	return m, err
}

func decodeHeapWindow(b []byte) (heapWindow, error) {
	var m heapWindow
	err := pbDecode(b, func(r *pbReader, num, wt int) (bool, error) {
		var err error
		switch num {
		case 1:
			if wt != pbBytes {
				return true, errPbWireType
			}
			var sub []byte
			sub, err = r.lenBytes()
			if err != nil {
				return true, err
			}
			var reg region
			reg, err = decodeRegion(sub)
			if err == nil {
				m.regions = append(m.regions, reg)
			}
		case 2:
			m.gCc, err = pbUint32(r, wt)
		case 3:
			m.gNrg, err = pbUint32(r, wt)
		case 4:
			m.gPitch, err = pbUint32(r, wt)
		case 5:
			m.gClk, err = pbUint32(r, wt)
		default:
			return false, nil
		}
		return true, err
	})
	return m, err
}

type lsfSeed struct {
	rot8            []byte
	rotCond8        []byte
	st2AllQlvls8    []byte
	st2AllQlvlDcmfs []byte
	st2MinQi        []byte
	st2MaxQi        []byte
	cb16            []uint32
	cinv16          []uint32
	cmf             []uint32
	cmfCond         []uint32
	lsfSel          []uint32
	lsfExtra        []uint32
	mean            []float32
	minDist         []float32
	regCond         []float32
	qstep           []float32
}

func decodeLsfSeed(b []byte) (lsfSeed, error) {
	var m lsfSeed
	err := pbDecode(b, func(r *pbReader, num, wt int) (bool, error) {
		var err error
		switch num {
		case 1:
			m.rot8, err = pbCopyBytes(r, wt)
		case 2:
			m.rotCond8, err = pbCopyBytes(r, wt)
		case 3:
			m.st2AllQlvls8, err = pbCopyBytes(r, wt)
		case 4:
			m.st2AllQlvlDcmfs, err = pbCopyBytes(r, wt)
		case 5:
			m.st2MinQi, err = pbCopyBytes(r, wt)
		case 6:
			m.st2MaxQi, err = pbCopyBytes(r, wt)
		case 7:
			m.cb16, err = pbRepeatedUint32(r, wt, m.cb16)
		case 8:
			m.cinv16, err = pbRepeatedUint32(r, wt, m.cinv16)
		case 9:
			m.cmf, err = pbRepeatedUint32(r, wt, m.cmf)
		case 10:
			m.cmfCond, err = pbRepeatedUint32(r, wt, m.cmfCond)
		case 11:
			m.lsfSel, err = pbRepeatedUint32(r, wt, m.lsfSel)
		case 12:
			m.lsfExtra, err = pbRepeatedUint32(r, wt, m.lsfExtra)
		case 13:
			m.mean, err = pbRepeatedFloat(r, wt, m.mean)
		case 14:
			m.minDist, err = pbRepeatedFloat(r, wt, m.minDist)
		case 15:
			m.regCond, err = pbRepeatedFloat(r, wt, m.regCond)
		case 16:
			m.qstep, err = pbRepeatedFloat(r, wt, m.qstep)
		default:
			return false, nil
		}
		return true, err
	})
	return m, err
}

type pitchSeed struct {
	blocksegsBitstream  []byte
	blocksegs2idx       []byte
	blocksegsIx         []byte
	firstblockRange     []byte
	blocksegIdxDcmf     []byte
	deltaLagDcmfs       []byte
	blockTransitionDcmf []byte
}

func decodePitchSeed(b []byte) (pitchSeed, error) {
	var m pitchSeed
	err := pbDecode(b, func(r *pbReader, num, wt int) (bool, error) {
		var err error
		switch num {
		case 1:
			m.blocksegsBitstream, err = pbCopyBytes(r, wt)
		case 2:
			m.blocksegs2idx, err = pbCopyBytes(r, wt)
		case 3:
			m.blocksegsIx, err = pbCopyBytes(r, wt)
		case 4:
			m.firstblockRange, err = pbCopyBytes(r, wt)
		case 5:
			m.blocksegIdxDcmf, err = pbCopyBytes(r, wt)
		case 6:
			m.deltaLagDcmfs, err = pbCopyBytes(r, wt)
		case 7:
			m.blockTransitionDcmf, err = pbCopyBytes(r, wt)
		default:
			return false, nil
		}
		return true, err
	})
	return m, err
}

type ccSeed struct {
	nrgresGain4Dcmf    []byte
	nrgresShape4Dcmf   []byte
	fcbgOffsetDcmf     []byte
	acbgainsHrDcmf     []byte
	fcbgainsVDcmf      []byte
	fcbgainsVDeltaDcmf []byte
	acbgainsCbHrQ14    []int32
	gainReconBase      uint32
	gainRecon          []byte
	nPulsesDcmfBgn     []byte
	nPulsesDcmfUv      []byte
	nPulsesDcmfV       []byte
}

func decodeCcSeed(b []byte) (ccSeed, error) {
	var m ccSeed
	err := pbDecode(b, func(r *pbReader, num, wt int) (bool, error) {
		var err error
		switch num {
		case 1:
			m.nrgresGain4Dcmf, err = pbCopyBytes(r, wt)
		case 2:
			m.nrgresShape4Dcmf, err = pbCopyBytes(r, wt)
		case 3:
			m.fcbgOffsetDcmf, err = pbCopyBytes(r, wt)
		case 4:
			m.acbgainsHrDcmf, err = pbCopyBytes(r, wt)
		case 5:
			m.fcbgainsVDcmf, err = pbCopyBytes(r, wt)
		case 6:
			m.fcbgainsVDeltaDcmf, err = pbCopyBytes(r, wt)
		case 7:
			m.acbgainsCbHrQ14, err = pbRepeatedSint32(r, wt, m.acbgainsCbHrQ14)
		case 8:
			m.gainReconBase, err = pbUint32(r, wt)
		case 9:
			m.gainRecon, err = pbCopyBytes(r, wt)
		case 10:
			m.nPulsesDcmfBgn, err = pbCopyBytes(r, wt)
		case 11:
			m.nPulsesDcmfUv, err = pbCopyBytes(r, wt)
		case 12:
			m.nPulsesDcmfV, err = pbCopyBytes(r, wt)
		default:
			return false, nil
		}
		return true, err
	})
	return m, err
}

func loadBlob[T any](compressed []byte, decode func([]byte) (T, error)) (T, error) {
	var zero T
	raw, err := inflateTable(compressed)
	if err != nil {
		return zero, err
	}
	return decode(raw)
}

func mustLoadBlob[T any](name string, compressed []byte, decode func([]byte) (T, error)) T {
	v, err := loadBlob(compressed, decode)
	if err != nil {
		panic(fmt.Sprintf("mlow: embedded table %s is corrupt: %v", name, err))
	}
	return v
}
