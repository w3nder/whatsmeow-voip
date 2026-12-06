package mlow

import (
	"encoding/binary"
	"sync"
)

type smplMem = heapWindow

const (
	memGClk            uint32 = 0xb9f9a8
	memGPitch          uint32 = 0xb9d378
	memPcfg            uint32 = memGClk + 0x5704
	memHdrContourMap   uint32 = 0xe7c10
	memHdrLagCdf       uint32 = 0xbaa7b0
	memHdrFracBase     uint32 = 0xbaa9be
	memHdrDeltaCdf     uint32 = 0xbab13e
	memDeltaBoundsAddr uint32 = 0xe7ef0
	memNumContours            = 217
)

var memHdrUnused = [3]uint32{0xe7d20, 0xe7ef0, 0xe8096}

func appendLE32(b []byte, v uint32) []byte {
	return binary.LittleEndian.AppendUint32(b, v)
}

func u16LEBytes(v []uint32) []byte {
	out := make([]byte, 0, len(v)*2)
	for _, x := range v {
		out = binary.LittleEndian.AppendUint16(out, uint16(x))
	}
	return out
}

func buildSmplMem() *smplMem {
	seed := mustLoadBlob("pitch_seed.bin", pitchSeedBlob, decodePitchSeed)
	w := seed.buildContourWindow()

	regions := make([]region, 0, 6)

	r0 := make([]byte, 0, memNumContours*0x44+4+32)
	for _, rec := range w.records {
		sc := len(rec.lags)
		for i := range 8 {
			v := 0
			if i < len(rec.lags) {
				v = rec.lags[i]
			}
			r0 = appendLE32(r0, uint32(int32(v)))
		}
		for i := range 8 {
			v := 0
			if i < len(rec.seglens) {
				v = rec.seglens[i]
			}
			r0 = appendLE32(r0, uint32(int32(v)))
		}
		r0 = appendLE32(r0, uint32(int32(sc)))
	}
	r0 = appendLE32(r0, 187)
	for _, h := range []uint32{
		memNumContours,
		memHdrContourMap,
		memHdrLagCdf,
		memHdrFracBase,
		memHdrUnused[0],
		memHdrUnused[1],
		memHdrUnused[2],
		memHdrDeltaCdf,
	} {
		r0 = appendLE32(r0, h)
	}
	regions = append(regions, region{base: memPcfg + 0x1d38, data: r0})

	regions = append(regions, region{base: memHdrLagCdf, data: u16LEBytes(w.lagCdf)})
	var frac []uint32
	for _, row := range w.fracCmfs {
		frac = append(frac, row...)
	}
	regions = append(regions, region{base: memHdrFracBase, data: u16LEBytes(frac)})
	var delta []uint32
	for _, row := range w.deltaCmfs {
		delta = append(delta, row...)
	}
	regions = append(regions, region{base: memHdrDeltaCdf, data: u16LEBytes(delta)})

	regions = append(regions, region{base: memHdrContourMap, data: append([]byte(nil), w.contourMap...)})

	bounds := make([]byte, 0, len(w.firstblockRange)*2+2)
	for _, p := range w.firstblockRange {
		bounds = append(bounds, byte(p[0]), byte(p[1]))
	}
	bounds = append(bounds, 0, 0)
	regions = append(regions, region{base: memDeltaBoundsAddr, data: bounds})

	return &smplMem{
		regions: regions,
		gPitch:  memGPitch,
		gClk:    memGClk,
	}
}

var loadSmplMem = sync.OnceValue(buildSmplMem)

func (m *heapWindow) regionFor(addr uint32, n int) ([]byte, int, bool) {
	for _, r := range m.regions {
		if addr >= r.base && uint64(addr-r.base)+uint64(n) <= uint64(len(r.data)) {
			return r.data, int(addr - r.base), true
		}
	}
	return nil, 0, false
}

func (m *heapWindow) u8(addr uint32) uint8 {
	d, off, ok := m.regionFor(addr, 1)
	if !ok {
		return 0
	}
	return d[off]
}

func (m *heapWindow) u16(addr uint32) uint16 {
	d, off, ok := m.regionFor(addr, 2)
	if !ok {
		return 0
	}
	return binary.LittleEndian.Uint16(d[off:])
}

func (m *heapWindow) i16(addr uint32) int16 {
	return int16(m.u16(addr))
}

func (m *heapWindow) u32(addr uint32) uint32 {
	d, off, ok := m.regionFor(addr, 4)
	if !ok {
		return 0
	}
	return binary.LittleEndian.Uint32(d[off:])
}

func (m *heapWindow) i32(addr uint32) int32 {
	return int32(m.u32(addr))
}

func (m *heapWindow) cdfAt(addr uint32, n int) []uint16 {
	n = max(n, 0)
	out := make([]uint16, n)
	for i := range n {
		out[i] = m.u16(addr + uint32(i)*2)
	}
	return out
}

func (m *heapWindow) cdfBytes(addr uint32, n int) ([]byte, bool) {
	if n < 0 {
		return nil, false
	}
	d, off, ok := m.regionFor(addr, n*2)
	if !ok {
		return nil, false
	}
	return d[off : off+n*2], true
}
