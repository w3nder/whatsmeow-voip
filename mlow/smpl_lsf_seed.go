package mlow

import (
	"math"
	"sync"
)

const (
	seedOrder     = smplLpcOrder
	seedCentroids = lsfCbCentroids
	seedCinvLen   = seedOrder * (seedOrder + 1) / 2
	seedSt2Len    = 9593
)

var (
	seedCbMin        = [2]float32{-0.5873778, -0.24721986}
	seedCbScale      = [2]float32{1.3145164e-5, 7.226229e-6}
	seedCinvMin      = [2]float32{-3.5960955e-5, -2.778548e-5}
	seedCinvScale    = [2]float32{1.8589316e-9, 1.2180106e-9}
	seedRotMin       = [2]float32{-0.9124832, -0.8455929}
	seedRotScale     = [2]float32{0.006554049, 0.0069253775}
	seedRotCondMin   = [2]float32{-0.67291605, -0.8248211}
	seedRotCondScale = [2]float32{0.0052386564, 0.0064186584}
)

const (
	seedSt2QlvlsMin   float32 = -0.45
	seedSt2QlvlsScale float32 = 0.0034478905
	seedQstepCondMult float32 = 0.9
)

type mat16 = [seedOrder][seedOrder]float32

type lsfGrid struct {
	match1    []uint16
	match1Alt []uint16
	match0    []uint16
	match0Alt []uint16
}

type smplTables struct {
	lsfSel    [][]uint16
	lsfGrid   lsfGrid
	lsfStage2 [][][][][]uint16
	lsfExtra  []uint16
}

type smplSynthTables struct {
	valtables      [][][][][]float32
	centroids      [][][]float32
	matrices       [][][][]float32
	minSpacing     [][]float32
	grid16W        [][]float32
	grid16Alpha    []float32
	grid16Matrices [][][]float32
}

type lsfBuilt struct {
	synth  *smplSynthTables
	tables *smplTables
	cb     *lsfCb
}

type lsfSeedNested struct {
	cb16            [][][]uint16
	cinv16          [][]uint16
	rot8            [][][][]byte
	rotCond8        [][][][]byte
	mean            [][]float32
	cmf             [][]uint16
	cmfCond         [][]uint16
	minDist         [][]float32
	regCond         []float32
	st2MinQi        [][][][]int8
	st2MaxQi        [][][][]int8
	qstep           [][]float32
	st2AllQlvls8    []byte
	st2AllQlvlDcmfs []byte
	lsfSel          [][]uint16
	lsfExtra        []uint16
}

func u32ToU16(v []uint32) []uint16 {
	out := make([]uint16, len(v))
	for i, x := range v {
		out[i] = uint16(x)
	}
	return out
}

func seedRows[T any](flat []T, outer, inner int) [][]T {
	out := make([][]T, 0, outer)
	for i := 0; i+inner <= len(flat) && len(out) < outer; i += inner {
		out = append(out, append([]T(nil), flat[i:i+inner]...))
	}
	return out
}

func seedQi4d(flat []byte) [][][][]int8 {
	p := 0
	out := make([][][][]int8, 0, 2)
	for range 2 {
		a := make([][][]int8, 0, 2)
		for range 2 {
			b := make([][]int8, 0, 17)
			for range 17 {
				row := make([]int8, seedOrder)
				for i := range seedOrder {
					if p+i < len(flat) {
						row[i] = int8(flat[p+i])
					}
				}
				p += seedOrder
				b = append(b, row)
			}
			a = append(a, b)
		}
		out = append(out, a)
	}
	return out
}

func seedMat4d(flat []byte, d0, d1 int) [][][][]byte {
	p := 0
	out := make([][][][]byte, 0, d0)
	for range d0 {
		a := make([][][]byte, 0, d1)
		for range d1 {
			mat := make([][]byte, 0, seedOrder)
			for range seedOrder {
				row := make([]byte, seedOrder)
				if p+seedOrder <= len(flat) {
					copy(row, flat[p:p+seedOrder])
				}
				p += seedOrder
				mat = append(mat, row)
			}
			a = append(a, mat)
		}
		out = append(out, a)
	}
	return out
}

func (s *lsfSeed) reshape() *lsfSeedNested {
	cb16u := u32ToU16(s.cb16)
	cb16 := make([][][]uint16, 0, 2)
	p := 0
	for range 2 {
		centroids := make([][]uint16, 0, seedCentroids)
		for range seedCentroids {
			row := make([]uint16, seedOrder)
			if p+seedOrder <= len(cb16u) {
				copy(row, cb16u[p:p+seedOrder])
			}
			p += seedOrder
			centroids = append(centroids, row)
		}
		cb16 = append(cb16, centroids)
	}
	return &lsfSeedNested{
		cb16:            cb16,
		cinv16:          seedRows(u32ToU16(s.cinv16), 2, seedCinvLen),
		rot8:            seedMat4d(s.rot8, 2, seedCentroids),
		rotCond8:        seedMat4d(s.rotCond8, 2, 2),
		mean:            seedRows(s.mean, 2, seedOrder),
		cmf:             seedRows(u32ToU16(s.cmf), 2, 17),
		cmfCond:         seedRows(u32ToU16(s.cmfCond), 2, 18),
		minDist:         seedRows(s.minDist, 2, 17),
		regCond:         append([]float32(nil), s.regCond...),
		st2MinQi:        seedQi4d(s.st2MinQi),
		st2MaxQi:        seedQi4d(s.st2MaxQi),
		qstep:           seedRows(s.qstep, 2, 2),
		st2AllQlvls8:    append([]byte(nil), s.st2AllQlvls8...),
		st2AllQlvlDcmfs: append([]byte(nil), s.st2AllQlvlDcmfs...),
		lsfSel:          seedRows(u32ToU16(s.lsfSel), 3, 3),
		lsfExtra:        u32ToU16(s.lsfExtra),
	}
}

func (s *lsfSeed) build() *lsfBuilt {
	return s.reshape().build()
}

func seedMatrixMultTransp16(c *mat16, x *[seedOrder]float32) [seedOrder]float32 {
	var y [seedOrder]float32
	x0 := x[0]
	for i := range seedOrder {
		y[i] = c[0][i] * x0
	}
	for j := 1; j < seedOrder; j++ {
		xj := x[j]
		for i := range seedOrder {
			y[i] += float32(c[j][i] * xj)
		}
	}
	return y
}

func seedLaroia(lsf *[seedOrder]float32) [seedOrder]float32 {
	const pi = float32(math.Pi)
	const minDist float32 = 1e-3
	var inv [seedOrder + 1]float32
	inv[0] = 1.0 / fmaxf(lsf[0], minDist)
	for i := 1; i < seedOrder; i++ {
		inv[i] = 1.0 / fmaxf(lsf[i]-lsf[i-1], minDist)
	}
	inv[seedOrder] = 1.0 / fmaxf(pi-lsf[seedOrder-1], minDist)
	var w [seedOrder]float32
	for i := range seedOrder {
		w[i] = inv[i] + inv[i+1]
	}
	return w
}

func seedRotApplyWght(rot *mat16, lsf *[seedOrder]float32) (mat16, mat16) {
	lsfw := seedLaroia(lsf)
	for i := range lsfw {
		lsfw[i] = sqrtf(lsfw[i])
	}
	var lsfwInv [seedOrder]float32
	for i := range seedOrder {
		lsfwInv[i] = 1.0 / lsfw[i]
	}
	var we, wie mat16
	for i := range seedOrder {
		for j := range seedOrder {
			we[i][j] = rot[i][j] * lsfwInv[j]
			wie[j][i] = rot[i][j] * lsfw[j]
		}
	}
	return we, wie
}

func cmfToBits(cmf []uint16) []float32 {
	n := len(cmf)
	if n == 0 {
		return nil
	}
	den := float32(cmf[n-1])
	bits := make([]float32, 0, n-1)
	for i := 0; i < n-1; i++ {
		num := float32(int32(cmf[i+1]) - int32(cmf[i]))
		bits = append(bits, -log2f(num/den))
	}
	return bits
}

func lsfDcmfToCmf(dcmf []byte) []uint16 {
	dcmfLen := len(dcmf)
	cmf := make([]uint16, dcmfLen+1)
	var sum int64
	for n := range dcmfLen {
		tmp := int32(dcmf[n]) + 1
		tmp *= tmp
		if tmp > 65535 {
			tmp = 65535
		}
		cmf[n+1] = uint16(tmp)
		sum += int64(tmp)
	}
	cmf[0] = 0
	for n := 1; n < dcmfLen+1; n++ {
		prev := int64(cmf[n-1])
		add := (int64(cmf[n])*(32767-int64(dcmfLen)))/sum + 1
		cmf[n] = uint16(prev + add)
	}
	return cmf
}

func unpack8x16(packed [][]byte, scale, minv float32) mat16 {
	var out mat16
	for i := range seedOrder {
		for j := range seedOrder {
			out[i][j] = minv + float32(float32(packed[i][j])*scale)
		}
	}
	return out
}

func matToRows(m *mat16) [][]float32 {
	out := make([][]float32, seedOrder)
	for i := range seedOrder {
		out[i] = append([]float32(nil), m[i][:]...)
	}
	return out
}

func (n *lsfSeedNested) build() *lsfBuilt {
	st1 := make([]lsfSt1, 0, 2)
	synthCentroids := make([][][]float32, 2)
	synthMatrices := make([][][][]float32, 2)
	synthGrid16Matrices := make([][][]float32, 2)

	for voiced := range 2 {
		var cInv mat16
		p := 0
		for i := range seedOrder {
			for j := 0; j <= i; j++ {
				v := seedCinvMin[voiced] + float32(seedCinvScale[voiced]*float32(n.cinv16[voiced][p]))
				cInv[i][j] = v
				cInv[j][i] = v
				p++
			}
		}

		var cbhalf, cbCinv mat16
		var we, wie [seedCentroids]mat16
		for c := range seedCentroids {
			var lsfCbv [seedOrder]float32
			for i := range seedOrder {
				lsfCbv[i] = seedCbMin[voiced] + float32(float32(n.cb16[voiced][c][i])*seedCbScale[voiced]) + n.mean[voiced][i]
				cbhalf[c][i] = lsfCbv[i] * 0.5
			}
			cbCinv[c] = seedMatrixMultTransp16(&cInv, &lsfCbv)
			rot := unpack8x16(n.rot8[voiced][c], seedRotScale[voiced], seedRotMin[voiced])
			we[c], wie[c] = seedRotApplyWght(&rot, &lsfCbv)
		}

		var rotcond [2]mat16
		for lr := range 2 {
			rotcond[lr] = unpack8x16(n.rotCond8[voiced][lr], seedRotCondScale[voiced], seedRotCondMin[voiced])
		}

		bits := cmfToBits(n.cmf[voiced])
		bitsCond := cmfToBits(n.cmfCond[voiced])

		weRows := make([][][]float32, seedCentroids)
		wieRows := make([][][]float32, seedCentroids)
		for c := range seedCentroids {
			weRows[c] = matToRows(&we[c])
			wieRows[c] = matToRows(&wie[c])
		}
		st1 = append(st1, lsfSt1{
			cbhalf:   matToRows(&cbhalf),
			cInv:     matToRows(&cInv),
			bitsCond: append([]float32(nil), bitsCond...),
			rotcond:  [][][]float32{matToRows(&rotcond[0]), matToRows(&rotcond[1])},
			cbCinv:   matToRows(&cbCinv),
			we:       weRows,
			bits:     append([]float32(nil), bits...),
			wie:      wieRows,
		})

		synthCentroids[voiced] = matToRows(&cbhalf)
		sm := make([][][]float32, seedCentroids)
		for g := range seedCentroids {
			sm[g] = matToRows(&we[g])
		}
		synthMatrices[voiced] = sm
		g16 := make([][]float32, 2)
		for lr := range 2 {
			flat := make([]float32, 0, seedOrder*seedOrder)
			for i := range seedOrder {
				flat = append(flat, rotcond[lr][i][:]...)
			}
			g16[lr] = flat
		}
		synthGrid16Matrices[voiced] = g16
	}

	qlvlsFlat := make([]float32, seedSt2Len)
	numqlvls := make([][][][seedOrder]int32, 0, 2)
	qoff := make([][][][seedOrder]int, 0, 2)
	cmfSlices := make([][][][][]uint16, 0, 2)
	numbitsSlices := make([][][][][]float32, 0, 2)

	qPtr, q8Ptr, dcmfPtr := 0, 0, 0
	for voiced := range 2 {
		nqV := make([][][seedOrder]int32, 0, 2)
		qoffV := make([][][seedOrder]int, 0, 2)
		cmfV := make([][][][]uint16, 0, 2)
		nbV := make([][][][]float32, 0, 2)
		for lr := range 2 {
			nqLr := make([][seedOrder]int32, 0, seedCentroids+1)
			qoffLr := make([][seedOrder]int, 0, seedCentroids+1)
			cmfLr := make([][][]uint16, 0, seedCentroids+1)
			nbLr := make([][][]float32, 0, seedCentroids+1)
			for c := 0; c < seedCentroids+1; c++ {
				qstep := n.qstep[voiced][lr]
				if c == seedCentroids {
					qstep *= seedQstepCondMult
				}
				var nqC [seedOrder]int32
				var qoffC [seedOrder]int
				cmfC := make([][]uint16, 0, seedOrder)
				nbC := make([][]float32, 0, seedOrder)
				for i := range seedOrder {
					minQi := int32(n.st2MinQi[voiced][lr][c][i])
					maxQi := int32(n.st2MaxQi[voiced][lr][c][i])
					numQlvls := int(maxQi - minQi + 1)
					if numQlvls < 0 {
						numQlvls = 0
					}
					nqC[i] = int32(numQlvls)
					qoffC[i] = qPtr
					for lvl := range numQlvls {
						var q8 float32
						if q8Ptr < len(n.st2AllQlvls8) {
							q8 = float32(n.st2AllQlvls8[q8Ptr])
						}
						if qPtr < len(qlvlsFlat) {
							qlvlsFlat[qPtr] = (seedSt2QlvlsMin + float32(seedSt2QlvlsScale*q8) + float32(lvl) + float32(minQi)) * qstep
						}
						qPtr++
						q8Ptr++
					}
					end := min(dcmfPtr+numQlvls, len(n.st2AllQlvlDcmfs))
					start := min(dcmfPtr, end)
					cmf := lsfDcmfToCmf(n.st2AllQlvlDcmfs[start:end])
					nb := cmfToBits(cmf)
					dcmfPtr += numQlvls
					cmfC = append(cmfC, cmf)
					nbC = append(nbC, nb)
				}
				nqLr = append(nqLr, nqC)
				qoffLr = append(qoffLr, qoffC)
				cmfLr = append(cmfLr, cmfC)
				nbLr = append(nbLr, nbC)
			}
			nqV = append(nqV, nqLr)
			qoffV = append(qoffV, qoffLr)
			cmfV = append(cmfV, cmfLr)
			nbV = append(nbV, nbLr)
		}
		numqlvls = append(numqlvls, nqV)
		qoff = append(qoff, qoffV)
		cmfSlices = append(cmfSlices, cmfV)
		numbitsSlices = append(numbitsSlices, nbV)
	}

	sliceQlvls := func(off, cnt int) []float32 {
		end := min(off+cnt, len(qlvlsFlat))
		start := min(off, end)
		return append([]float32(nil), qlvlsFlat[start:end]...)
	}

	st2 := make([][][]lsfSt2, 0, 2)
	for voiced := range 2 {
		st2V := make([][]lsfSt2, 0, 2)
		for lr := range 2 {
			st2Lr := make([]lsfSt2, 0, seedCentroids+1)
			for c := 0; c < seedCentroids+1; c++ {
				nq := numqlvls[voiced][lr][c]
				qo := qoff[voiced][lr][c]
				qlvls := make([][]float32, seedOrder)
				for i := range seedOrder {
					qlvls[i] = sliceQlvls(qo[i], int(nq[i]))
				}
				nbCopy := make([][]float32, len(numbitsSlices[voiced][lr][c]))
				for i, row := range numbitsSlices[voiced][lr][c] {
					nbCopy[i] = append([]float32(nil), row...)
				}
				st2Lr = append(st2Lr, lsfSt2{
					numQlvls: append([]int32(nil), nq[:]...),
					qlvls:    qlvls,
					numBits:  nbCopy,
				})
			}
			st2V = append(st2V, st2Lr)
		}
		st2 = append(st2, st2V)
	}

	valtables := make([][][][][]float32, 0, 2)
	lsfStage2 := make([][][][][]uint16, 0, 2)
	for voiced := range 2 {
		vtV := make([][][][]float32, 0, 2)
		s2V := make([][][][]uint16, 0, 2)
		for lr := range 2 {
			vtLr := make([][][]float32, 0, seedCentroids+1)
			s2Lr := make([][][]uint16, 0, seedCentroids+1)
			for c := 0; c < seedCentroids+1; c++ {
				nq := numqlvls[voiced][lr][c]
				qo := qoff[voiced][lr][c]
				vtC := make([][]float32, seedOrder)
				for i := range seedOrder {
					vtC[i] = sliceQlvls(qo[i], int(nq[i]))
				}
				vtLr = append(vtLr, vtC)
				cm := make([][]uint16, len(cmfSlices[voiced][lr][c]))
				for i, row := range cmfSlices[voiced][lr][c] {
					cm[i] = append([]uint16(nil), row...)
				}
				s2Lr = append(s2Lr, cm)
			}
			vtV = append(vtV, vtLr)
			s2V = append(s2V, s2Lr)
		}
		valtables = append(valtables, vtV)
		lsfStage2 = append(lsfStage2, s2V)
	}

	cb := &lsfCb{
		st1:       st1,
		st2:       st2,
		minQi:     cloneQi(n.st2MinQi),
		maxQi:     cloneQi(n.st2MaxQi),
		qstep:     cloneRows(n.qstep),
		meanV:     append([]float32(nil), n.mean[1]...),
		meanUv:    append([]float32(nil), n.mean[0]...),
		regCond:   append([]float32(nil), n.regCond...),
		minDistV:  append([]float32(nil), n.minDist[1]...),
		minDistUv: append([]float32(nil), n.minDist[0]...),
	}

	tables := &smplTables{
		lsfSel: cloneRows(n.lsfSel),
		lsfGrid: lsfGrid{
			match1:    append([]uint16(nil), n.cmfCond[1]...),
			match1Alt: append([]uint16(nil), n.cmfCond[0]...),
			match0:    append([]uint16(nil), n.cmf[0]...),
			match0Alt: append([]uint16(nil), n.cmf[1]...),
		},
		lsfStage2: lsfStage2,
		lsfExtra:  append([]uint16(nil), n.lsfExtra...),
	}

	synth := &smplSynthTables{
		valtables:      valtables,
		centroids:      synthCentroids,
		matrices:       synthMatrices,
		minSpacing:     [][]float32{append([]float32(nil), n.minDist[1]...), append([]float32(nil), n.minDist[0]...)},
		grid16W:        [][]float32{append([]float32(nil), n.mean[1]...), append([]float32(nil), n.mean[0]...)},
		grid16Alpha:    append([]float32(nil), n.regCond...),
		grid16Matrices: synthGrid16Matrices,
	}

	return &lsfBuilt{synth: synth, tables: tables, cb: cb}
}

func cloneRows[T any](rows [][]T) [][]T {
	out := make([][]T, len(rows))
	for i, r := range rows {
		out[i] = append([]T(nil), r...)
	}
	return out
}

func cloneQi(qi [][][][]int8) [][][][]int32 {
	out := make([][][][]int32, len(qi))
	for a := range qi {
		out[a] = make([][][]int32, len(qi[a]))
		for b := range qi[a] {
			out[a][b] = make([][]int32, len(qi[a][b]))
			for c := range qi[a][b] {
				row := make([]int32, len(qi[a][b][c]))
				for i, x := range qi[a][b][c] {
					row[i] = int32(x)
				}
				out[a][b][c] = row
			}
		}
	}
	return out
}

var lsfBuiltTables = sync.OnceValue(func() *lsfBuilt {
	seed := mustLoadBlob("lsf_seed.bin", lsfSeedBlob, decodeLsfSeed)
	return seed.build()
})

func loadSmplTables() *smplTables {
	return lsfBuiltTables().tables
}

func loadSmplSynthTables() *smplSynthTables {
	return lsfBuiltTables().synth
}

func loadLsfCb() *lsfCb {
	return lsfBuiltTables().cb
}
