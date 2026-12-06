package mlow

import "math/bits"

const (
	ecSymBits   uint32 = 8
	ecCodeBits  uint32 = 32
	ecSymMax    uint32 = (1 << ecSymBits) - 1
	ecCodeTop   uint32 = 1 << (ecCodeBits - 1)
	ecCodeBot   uint32 = ecCodeTop >> ecSymBits
	ecCodeExtra uint32 = (ecCodeBits-2)%ecSymBits + 1
	ecWindowSz  uint32 = 32
	ecUintBits  int32  = 8
	ecCodeShift uint32 = ecCodeBits - ecSymBits - 1
)

func ecIlog(x uint32) int32 {
	return int32(ecCodeBits) - int32(bits.LeadingZeros32(x))
}

type RangeDecoder struct {
	buf        []byte
	storage    uint32
	endOffs    uint32
	endWindow  uint32
	nendBits   int32
	nbitsTotal int32
	offs       uint32
	rng        uint32
	val        uint32
	ext        uint32
	rem        int32
	err        int32
}

func NewRangeDecoder(buf []byte) *RangeDecoder {
	d := &RangeDecoder{
		buf:        buf,
		storage:    uint32(len(buf)),
		nbitsTotal: int32(ecCodeBits) + 1 - int32(((ecCodeBits-ecCodeExtra)/ecSymBits)*ecSymBits),
		rng:        1 << ecCodeExtra,
	}
	d.rem = int32(d.readByte())
	d.val = d.rng - 1 - uint32(d.rem>>(ecSymBits-ecCodeExtra))
	d.normalize()
	return d
}

func (d *RangeDecoder) oracleState() [11]uint32 {
	return [11]uint32{
		d.storage,
		d.endOffs,
		d.endWindow,
		uint32(d.nendBits),
		uint32(d.nbitsTotal),
		d.offs,
		d.rng,
		d.val,
		d.ext,
		uint32(d.rem),
		uint32(d.err),
	}
}

func (d *RangeDecoder) Err() int32 {
	return d.err
}

func (d *RangeDecoder) readByte() uint32 {
	if d.offs < d.storage {
		b := d.buf[d.offs]
		d.offs++
		return uint32(b)
	}
	return 0
}

func (d *RangeDecoder) readByteFromEnd() uint32 {
	if d.endOffs < d.storage {
		d.endOffs++
		return uint32(d.buf[d.storage-d.endOffs])
	}
	return 0
}

func (d *RangeDecoder) normalize() {
	for d.rng <= ecCodeBot {
		d.nbitsTotal += int32(ecSymBits)
		d.rng <<= ecSymBits
		sym0 := d.rem
		d.rem = int32(d.readByte())
		sym := (sym0<<ecSymBits | d.rem) >> (ecSymBits - ecCodeExtra)
		d.val = ((d.val << ecSymBits) + (ecSymMax & ^uint32(sym))) & (ecCodeTop - 1)
	}
}

func (d *RangeDecoder) Decode(ft uint32) uint32 {
	if ft == 0 {
		d.err = 1
		d.ext = 1
		return 0
	}
	d.ext = d.rng / ft
	if d.ext == 0 {
		d.err = 1
		d.ext = 1
		return 0
	}
	s := d.val / d.ext
	return ft - min(s+1, ft)
}

func (d *RangeDecoder) decodeBin(bitsN uint32) uint32 {
	d.ext = d.rng >> bitsN
	if d.ext == 0 {
		d.err = 1
		d.ext = 1
		return 0
	}
	s := d.val / d.ext
	ft := uint32(1) << bitsN
	return ft - min(s+1, ft)
}

func (d *RangeDecoder) DecodeRawSymbol(nbits uint32) uint32 {
	sym := d.decodeBin(nbits)
	d.Update(sym, sym+1, uint32(1)<<nbits)
	return sym
}

func (d *RangeDecoder) Update(fl, fh, ft uint32) {
	s := d.ext * (ft - fh)
	d.val -= s
	if fl > 0 {
		d.rng = d.ext * (fh - fl)
	} else {
		d.rng -= s
	}
	d.normalize()
}

func (d *RangeDecoder) BitLogp(logp uint32) int {
	r := d.rng
	dv := d.val
	s := r >> logp
	ret := 0
	if dv < s {
		ret = 1
	}
	if ret == 0 {
		d.val = dv - s
		d.rng = r - s
	} else {
		d.rng = s
	}
	d.normalize()
	return ret
}

func (d *RangeDecoder) DecodeIcdf(icdf []byte, ftb uint32) int {
	if len(icdf) == 0 {
		d.err = 1
		return 0
	}
	s0 := d.rng
	dv := d.val
	r := s0 >> ftb
	ret := -1
	var t uint32
	s := s0
	for {
		t = s
		ret++
		s = r * uint32(icdf[ret])
		if dv >= s || ret >= len(icdf)-1 {
			break
		}
	}
	d.val = dv - s
	d.rng = t - s
	d.normalize()
	return ret
}

func (d *RangeDecoder) DecodeCdf(cdf []uint16) int {
	n := len(cdf)
	if n < 2 {
		d.err = 1
		return 0
	}
	base := uint32(cdf[0])
	if uint32(cdf[n-1]) <= base {
		d.err = 1
		return 0
	}
	ft := uint32(cdf[n-1]) - base
	fs := d.Decode(ft)
	target := base + fs
	k := 0
	for k < n-1 {
		if uint32(cdf[k+1]) > target {
			break
		}
		k++
	}
	d.Update(uint32(cdf[k])-base, uint32(cdf[k+1])-base, ft)
	return k
}

func cdfWindowAt(base []uint16, start, i int) uint32 {
	j := start + i
	if j < 0 || j >= len(base) {
		return 0
	}
	return uint32(base[j])
}

func (d *RangeDecoder) DecodeCdfWindow(base []uint16, start, n int) int {
	if n < 2 {
		d.err = 1
		return 0
	}
	cbase := cdfWindowAt(base, start, 0)
	last := cdfWindowAt(base, start, n-1)
	if last <= cbase {
		d.err = 1
		return 0
	}
	ft := last - cbase
	fs := d.Decode(ft)
	target := cbase + fs
	k := 0
	for k < n-1 {
		if cdfWindowAt(base, start, k+1) > target {
			break
		}
		k++
	}
	d.Update(cdfWindowAt(base, start, k)-cbase, cdfWindowAt(base, start, k+1)-cbase, ft)
	return k
}

func (d *RangeDecoder) DecodeCdfLe16(b []byte) int {
	n := len(b) / 2
	at := func(i int) uint32 {
		return uint32(b[2*i]) | uint32(b[2*i+1])<<8
	}
	if n < 2 {
		d.err = 1
		return 0
	}
	base := at(0)
	if at(n-1) <= base {
		d.err = 1
		return 0
	}
	ft := at(n-1) - base
	fs := d.Decode(ft)
	target := base + fs
	k := 0
	for k < n-1 {
		if at(k+1) > target {
			break
		}
		k++
	}
	d.Update(at(k)-base, at(k+1)-base, ft)
	return k
}

func (d *RangeDecoder) BitsN(n uint32) uint32 {
	window := d.endWindow
	available := d.nendBits
	if uint32(available) < n {
		for {
			window |= d.readByteFromEnd() << uint32(available)
			available += int32(ecSymBits)
			if uint32(available) > ecWindowSz-ecSymBits {
				break
			}
		}
	}
	ret := window & ((uint32(1) << n) - 1)
	window >>= n
	available -= int32(n)
	d.endWindow = window
	d.nendBits = available
	d.nbitsTotal += int32(n)
	return ret
}

func (d *RangeDecoder) DecodeUint(ft0 uint32) uint32 {
	ft := ft0 - 1
	ftb := ecIlog(ft)
	if ftb > ecUintBits {
		ftb -= ecUintBits
		t := (ft >> uint32(ftb)) + 1
		s := d.Decode(t)
		d.Update(s, s+1, t)
		v := (s << uint32(ftb)) | d.BitsN(uint32(ftb))
		if v <= ft {
			return v
		}
		d.err = 1
		return ft
	}
	ft++
	s := d.Decode(ft)
	d.Update(s, s+1, ft)
	return s
}

func (d *RangeDecoder) Decode64FineSym() int {
	d.ext = d.rng >> 6
	if d.ext == 0 {
		d.err = 1
		d.ext = 1
		return 0
	}
	s := d.val / d.ext
	sym := min(max(63-int64(s), 0), 64)
	d.Update(uint32(sym), uint32(sym)+1, 64)
	return int(sym)
}

func (d *RangeDecoder) Tell() int32 {
	return d.nbitsTotal - ecIlog(d.rng)
}

func (d *RangeDecoder) Storage() uint32 {
	return d.storage
}

type RangeEncoder struct {
	buf        []byte
	storage    uint32
	endOffs    uint32
	endWindow  uint32
	nendBits   int32
	nbitsTotal int32
	offs       uint32
	rng        uint32
	val        uint32
	ext        uint32
	rem        int32
	err        int32
}

func NewRangeEncoder(size int) *RangeEncoder {
	return &RangeEncoder{
		buf:        make([]byte, size),
		storage:    uint32(size),
		nbitsTotal: int32(ecCodeBits) + 1,
		rng:        ecCodeTop,
		rem:        -1,
	}
}

func (e *RangeEncoder) Reset() {
	e.endOffs = 0
	e.endWindow = 0
	e.nendBits = 0
	e.nbitsTotal = int32(ecCodeBits) + 1
	e.offs = 0
	e.rng = ecCodeTop
	e.val = 0
	e.ext = 0
	e.rem = -1
	e.err = 0
}

func (e *RangeEncoder) Err() int32 {
	return e.err
}

func (e *RangeEncoder) writeByte(b uint32) {
	if e.offs+e.endOffs < e.storage {
		e.buf[e.offs] = byte(b)
		e.offs++
	} else {
		e.err = -1
	}
}

func (e *RangeEncoder) writeByteAtEnd(b uint32) {
	if e.offs+e.endOffs < e.storage {
		e.endOffs++
		e.buf[e.storage-e.endOffs] = byte(b)
	} else {
		e.err = -1
	}
}

func (e *RangeEncoder) carryOut(c int32) {
	if uint32(c) != ecSymMax {
		carry := c >> ecSymBits
		if e.rem >= 0 {
			e.writeByte(uint32(e.rem + carry))
		}
		if e.ext > 0 {
			sym := uint32((int32(ecSymMax) + carry) & int32(ecSymMax))
			for {
				e.writeByte(sym)
				e.ext--
				if e.ext == 0 {
					break
				}
			}
		}
		e.rem = c & int32(ecSymMax)
	} else {
		e.ext++
	}
}

func (e *RangeEncoder) normalize() {
	for e.rng <= ecCodeBot {
		e.carryOut(int32(e.val >> ecCodeShift))
		e.val = (e.val << ecSymBits) & (ecCodeTop - 1)
		e.rng <<= ecSymBits
		e.nbitsTotal += int32(ecSymBits)
	}
}

func (e *RangeEncoder) Encode(fl, fh, ft uint32) {
	if ft == 0 {
		e.err = -1
		return
	}
	r := e.rng / ft
	if fl > 0 {
		e.val += e.rng - r*(ft-fl)
		e.rng = r * (fh - fl)
	} else {
		e.rng -= r * (ft - fh)
	}
	e.normalize()
}

func (e *RangeEncoder) BitLogp(val int, logp uint32) {
	r := e.rng
	l := e.val
	s := r >> logp
	r2 := r - s
	if val != 0 {
		e.val = l + r2
		e.rng = s
	} else {
		e.rng = r2
	}
	e.normalize()
}

func (e *RangeEncoder) EncodeIcdf(s int, icdf []byte, ftb uint32) {
	r := e.rng >> ftb
	if s > 0 {
		e.val += e.rng - r*uint32(icdf[s-1])
		e.rng = r * uint32(icdf[s-1]-icdf[s])
	} else {
		e.rng -= r * uint32(icdf[s])
	}
	e.normalize()
}

func (e *RangeEncoder) EncodeCdf(s int, cdf []uint16) {
	n := len(cdf)
	if n < 2 || s < 0 || s+1 >= n {
		e.err = -1
		return
	}
	base := uint32(cdf[0])
	if uint32(cdf[n-1]) <= base {
		e.err = -1
		return
	}
	ft := uint32(cdf[n-1]) - base
	e.Encode(uint32(cdf[s])-base, uint32(cdf[s+1])-base, ft)
}

func (e *RangeEncoder) EncodeCdfWindow(s int, base []uint16, start, n int) {
	if n < 2 || s < 0 || s+1 >= n {
		e.err = -1
		return
	}
	cbase := cdfWindowAt(base, start, 0)
	last := cdfWindowAt(base, start, n-1)
	if last <= cbase {
		e.err = -1
		return
	}
	ft := last - cbase
	e.Encode(cdfWindowAt(base, start, s)-cbase, cdfWindowAt(base, start, s+1)-cbase, ft)
}

func (e *RangeEncoder) BitsN(fl, n uint32) {
	window := e.endWindow
	used := e.nendBits
	if used+int32(n) > int32(ecWindowSz) {
		for {
			e.writeByteAtEnd(window & ecSymMax)
			window >>= ecSymBits
			used -= int32(ecSymBits)
			if used < int32(ecSymBits) {
				break
			}
		}
	}
	window |= fl << (uint32(used) & 31)
	used += int32(n)
	e.endWindow = window
	e.nendBits = used
	e.nbitsTotal += int32(n)
}

func (e *RangeEncoder) EncodeUint(fl, ft0 uint32) {
	ft := ft0 - 1
	ftb := ecIlog(ft)
	if ftb > ecUintBits {
		sh := uint32(ftb - ecUintBits)
		t := (ft >> sh) + 1
		e.Encode(fl>>sh, (fl>>sh)+1, t)
		e.BitsN(fl&((uint32(1)<<sh)-1), sh)
	} else {
		e.Encode(fl, fl+1, ft+1)
	}
}

func (e *RangeEncoder) EncodeRawSymbol(sym, nbits uint32) {
	e.Encode(sym, sym+1, uint32(1)<<nbits)
}

func (e *RangeEncoder) Encode64FineSym(sym int) {
	e.Encode(uint32(sym), uint32(sym)+1, 64)
}

func (e *RangeEncoder) Done() {
	l := int32(ecCodeBits) - ecIlog(e.rng)
	msk := (ecCodeTop - 1) >> uint32(l)
	end := (e.val + msk) & ^msk
	if (end | msk) >= e.val+e.rng {
		l++
		msk >>= 1
		end = (e.val + msk) & ^msk
	}
	for l > 0 {
		e.carryOut(int32(end >> ecCodeShift))
		end = (end << ecSymBits) & (ecCodeTop - 1)
		l -= int32(ecSymBits)
	}
	if e.rem >= 0 || e.ext > 0 {
		e.carryOut(0)
	}
	window := e.endWindow
	used := e.nendBits
	for used >= int32(ecSymBits) {
		e.writeByteAtEnd(window & ecSymMax)
		window >>= ecSymBits
		used -= int32(ecSymBits)
	}
	if e.err == 0 {
		for i := e.offs; i < e.storage-e.endOffs; i++ {
			e.buf[i] = 0
		}
		if used > 0 {
			if e.endOffs >= e.storage-e.offs {
				e.err = -1
			} else {
				e.buf[e.storage-e.endOffs-1] |= byte(window)
			}
		}
	}
}

func (e *RangeEncoder) Bytes() []byte {
	return e.buf
}

func (e *RangeEncoder) ConsumedLen() int {
	return int(e.offs + e.endOffs)
}
