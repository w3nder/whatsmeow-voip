package mlow

import "math"

const (
	smplLpcOrder             = 16
	lsfCbCentroids           = 16
	lsfQstepCondMult         = float32(0.9)
	lsfPi                    = float32(math.Pi)
	smplPi           float32 = 3.1415926535897
)

type lsfSt1 struct {
	cbhalf   [][]float32
	cInv     [][]float32
	bitsCond []float32
	rotcond  [][][]float32
	cbCinv   [][]float32
	we       [][][]float32
	bits     []float32
	wie      [][][]float32
}

type lsfSt2 struct {
	numQlvls []int32
	qlvls    [][]float32
	numBits  [][]float32
}

type lsfCb struct {
	st1       []lsfSt1
	st2       [][][]lsfSt2
	minQi     [][][][]int32
	maxQi     [][][][]int32
	qstep     [][]float32
	meanV     []float32
	meanUv    []float32
	regCond   []float32
	minDistV  []float32
	minDistUv []float32
}

func (c *lsfCb) st1At(voiced int) *lsfSt1 {
	return &c.st1[voiced]
}

func (c *lsfCb) st2At(voiced, lowRate, centroid int) *lsfSt2 {
	return &c.st2[voiced][lowRate][centroid]
}

func lsfSubVec(y, z, out []float32) {
	for i := range smplLpcOrder {
		out[i] = y[i] - z[i]
	}
}

func lsfDotProd(a, b []float32) float32 {
	var s float32
	for i := range smplLpcOrder {
		s += float32(a[i] * b[i])
	}
	return s
}

func lsfWerr(x, y, w []float32) float32 {
	var s float32
	for k := range smplLpcOrder {
		e := x[k] - y[k]
		s += float32(w[k] * e * e)
	}
	return s
}

func lsfMatrixMultTransp16(c [][]float32, x, y []float32, lenX int) {
	var yt [smplLpcOrder]float32
	xtmp := x[0]
	for i := range smplLpcOrder {
		yt[i] = c[0][i] * xtmp
	}
	for j := 1; j < lenX; j++ {
		xtmp := x[j]
		for i := range smplLpcOrder {
			yt[i] += float32(c[j][i] * xtmp)
		}
	}
	copy(y[:smplLpcOrder], yt[:])
}

func lsfGetMaxiK(x []float32, idx []int32, k int) {
	n := len(x)
	var usedBuf [lsfCbCentroids + 1]bool
	used := usedBuf[:min(n, len(usedBuf))]
	for s := 0; s < k && s < len(idx); s++ {
		bestI := -1
		bestV := float32(math.Inf(-1))
		for i, v := range x {
			if i < len(used) && used[i] {
				continue
			}
			if v > bestV {
				bestV = v
				bestI = i
			}
		}
		if bestI < 0 {
			idx[s] = 0
		} else {
			if bestI < len(used) {
				used[bestI] = true
			}
			idx[s] = int32(bestI)
		}
	}
}

func lsfWeightsSpectral(a, lsf []float32) [smplLpcOrder]float32 {
	var lsfw [smplLpcOrder]float32
	for i := range smplLpcOrder {
		eRe := cosf(lsf[i])
		eIm := sinf(lsf[i])
		accRe := float32(1.0)
		var accIm float32
		epRe := eRe
		epIm := eIm
		for j := 1; j < smplLpcOrder; j++ {
			accRe += float32(epRe * a[j])
			accIm -= float32(epIm * a[j])
			nr := float32(epRe*eRe) - float32(epIm*eIm)
			ni := float32(epRe*eIm) + float32(epIm*eRe)
			epRe = nr
			epIm = ni
		}
		accRe += float32(epRe * a[smplLpcOrder])
		accIm -= float32(epIm * a[smplLpcOrder])
		lsfw[i] = float32(accRe*accRe) + float32(accIm*accIm)
	}
	minLsfw := lsfw[0]
	for _, v := range lsfw[1:] {
		if v < minLsfw {
			minLsfw = v
		}
	}
	scale := 1.0 / minLsfw
	for i := range lsfw {
		lsfw[i] = 1.0 / sqrtf(lsfw[i]*scale)
	}
	return lsfw
}

func lsfWeightsLaroia(lsf []float32) [smplLpcOrder]float32 {
	const minDist float32 = 1e-3
	var invDelta [smplLpcOrder + 1]float32
	invDelta[0] = 1.0 / fmaxf(lsf[0], minDist)
	for i := 1; i < smplLpcOrder; i++ {
		invDelta[i] = 1.0 / fmaxf(lsf[i]-lsf[i-1], minDist)
	}
	invDelta[smplLpcOrder] = 1.0 / fmaxf(lsfPi-lsf[smplLpcOrder-1], minDist)
	var lsfw [smplLpcOrder]float32
	for i := range smplLpcOrder {
		lsfw[i] = invDelta[i] + invDelta[i+1]
	}
	return lsfw
}

func lsfFindMin(d *[smplLpcOrder + 1]float32) (float32, int) {
	m := d[0]
	mi := 0
	for i := 1; i <= smplLpcOrder; i++ {
		if d[i] < m {
			m = d[i]
			mi = i
		}
	}
	return m, mi
}

func lsfMinDist(lsfs []float32, minDist []float32) {
	const n = smplLpcOrder
	var dlsfs [n + 1]float32
	dlsfs[0] = lsfs[0] - minDist[0]
	for i := 1; i < n; i++ {
		dlsfs[i] = (lsfs[i] - lsfs[i-1]) - minDist[i]
	}
	dlsfs[n] = (lsfPi - lsfs[n-1]) - minDist[n]
	dm, minIx := lsfFindMin(&dlsfs)
	if dm > 0.0 {
		return
	}
	for k := range 1000 {
		delta := float32(float32(k)*1.0e-6) - dm
		dlsfs[minIx] += delta
		switch minIx {
		case 0:
			dlsfs[1] -= delta
		case n:
			dlsfs[n-1] -= delta
		default:
			delta *= 0.5
			dlsfs[minIx-1] -= delta
			dlsfs[minIx+1] -= delta
		}
		dm, minIx = lsfFindMin(&dlsfs)
		if dm >= 0.0 {
			lsfs[0] = dlsfs[0] + minDist[0]
			for i := 1; i < n; i++ {
				lsfs[i] = lsfs[i-1] + (dlsfs[i] + minDist[i])
			}
			return
		}
	}
}

type lsfCondParams struct {
	st1Cbhalf [smplLpcOrder]float32
	st1CbCinv [smplLpcOrder]float32
	st1We     [][]float32
	st1Wie    [][]float32
}

func lsfVqTemp(lsf []float32, cbhalf, cbCinv [][]float32, cond *lsfCondParams, surv int, idxs []int32) {
	var errs [lsfCbCentroids + 1]float32
	var tmp [smplLpcOrder]float32
	for s := range lsfCbCentroids {
		lsfSubVec(cbhalf[s], lsf, tmp[:])
		errs[s] = -lsfDotProd(tmp[:], cbCinv[s])
	}
	cbCentroids := lsfCbCentroids
	if cond != nil {
		lsfSubVec(cond.st1Cbhalf[:], lsf, tmp[:])
		errs[lsfCbCentroids] = -lsfDotProd(tmp[:], cond.st1CbCinv[:])
		cbCentroids++
	}
	lsfGetMaxiK(errs[:cbCentroids], idxs, surv)
}

func smplSign(a float32) int32 {
	switch {
	case a > 0.0:
		return 1
	case a == 0.0:
		return 0
	default:
		return -1
	}
}

type lsfQuantResult struct {
	qi   [smplLpcOrder + 1]int32
	qlsf [smplLpcOrder]float32
}

func lsfQuantCore(cb *lsfCb, a, nlsf []float32, voiced, lowRate int, cond *lsfCondParams, rdWAdj float32, surv int) lsfQuantResult {
	st1 := &cb.st1[voiced]
	st2v := cb.st2[voiced][lowRate]
	minQi := cb.minQi[voiced][lowRate]
	maxQi := cb.maxQi[voiced][lowRate]
	minDist := cb.minDistUv
	if voiced == 1 {
		minDist = cb.minDistV
	}

	var lsf [smplLpcOrder]float32
	copy(lsf[:], nlsf[:smplLpcOrder])
	wlsf := lsfWeightsSpectral(a, lsf[:])

	qstep := cb.qstep[voiced][lowRate]
	qstepCond := qstep * lsfQstepCondMult

	var qim1 [lsfCbCentroids + 1]int32
	surv = min(surv, len(qim1))
	lsfVqTemp(lsf[:], st1.cbhalf, st1.cbCinv, cond, surv, qim1[:])

	rdBest := float32(math.MaxFloat32)
	var res lsfQuantResult

	for s1 := range surv {
		qi1 := int(qim1[s1])
		isCond := qi1 == lsfCbCentroids
		if isCond && cond == nil {
			continue
		}

		var lsfq1 [smplLpcOrder]float32
		if isCond {
			for i := range smplLpcOrder {
				lsfq1[i] = cond.st1Cbhalf[i] * 2.0
			}
		} else {
			for i := range smplLpcOrder {
				lsfq1[i] = st1.cbhalf[qi1][i] * 2.0
			}
		}

		var qerrDiff [smplLpcOrder]float32
		lsfSubVec(lsf[:], lsfq1[:], qerrDiff[:])
		wiePtr := st1.wie[min(qi1, len(st1.wie)-1)]
		if isCond {
			wiePtr = cond.st1Wie
		}
		var qerr [smplLpcOrder]float32
		lsfMatrixMultTransp16(wiePtr, qerrDiff[:], qerr[:], smplLpcOrder)

		q := qstep
		if isCond {
			q = qstepCond
		}
		invQstep := 1.0 / q
		for i := range qerr {
			qerr[i] *= invQstep
		}

		var bits float32
		if cond == nil {
			bits = st1.bits[qi1]
		} else {
			bits = st1.bitsCond[qi1]
		}

		var alt [smplLpcOrder]int32
		var absQerr [smplLpcOrder]float32
		var qres [smplLpcOrder]float32
		var qi2 [smplLpcOrder]int32
		st2 := &st2v[qi1]
		for i := range smplLpcOrder {
			qi2v := roundF32ToI32(qerr[i])
			mn := minQi[qi1][i]
			mx := maxQi[qi1][i]
			qi2v = max(min(qi2v, mx), mn)
			qerr[i] -= float32(qi2v)
			alt[i] = smplSign(qerr[i])
			if (qi2v == mx && alt[i] > 0) || (qi2v == mn && alt[i] < 0) {
				absQerr[i] = -1.0
			} else {
				absQerr[i] = float32(math.Abs(float64(qerr[i])))
			}
			qi2v -= mn
			bits += st2.numBits[i][qi2v]
			qres[i] = st2.qlvls[i][qi2v]
			qi2[i] = qi2v
		}

		var iAlt [smplLpcOrder]int32
		lsfGetMaxiK(absQerr[:], iAlt[:], surv)

		wePtr := st1.we[min(qi1, len(st1.we)-1)]
		if isCond {
			wePtr = cond.st1We
		}
		var lsfq [smplLpcOrder]float32
		lsfMatrixMultTransp16(wePtr, qres[:], lsfq[:], smplLpcOrder)
		for i := range smplLpcOrder {
			lsfq[i] += lsfq1[i]
		}

		surv2 := surv - s1
		indChgd := int32(-1)
		bitsOrig := bits
		lsfqBase := lsfq
		curBits := bits
		for s2 := range surv2 {
			lsfMinDist(lsfq[:], minDist)
			w := lsfWerr(lsf[:], lsfq[:], wlsf[:])
			rd := float32(0.5*smplLpcOrder*log2f(w)*rdWAdj) + curBits
			if rd < rdBest {
				rdBest = rd
				res.qi[0] = int32(qi1)
				copy(res.qi[1:], qi2[:])
				res.qlsf = lsfq
			}
			if s2 == surv2-1 || s2 >= len(iAlt) || absQerr[iAlt[s2]] < 0.25 {
				break
			}
			if s2 > 0 {
				qi2[indChgd] -= alt[indChgd]
			}
			indChgd = iAlt[s2]
			ic := indChgd
			qi2Old := qi2[ic]
			qi2[ic] += alt[ic]
			qi2New := qi2[ic]
			qlvlsDiff := st2.qlvls[ic][qi2New] - st2.qlvls[ic][qi2Old]
			for i := range smplLpcOrder {
				lsfq[i] = lsfqBase[i] + float32(qlvlsDiff*wePtr[ic][i])
			}
			curBits = bitsOrig + st2.numBits[ic][qi2New] - st2.numBits[ic][qi2Old]
		}
	}

	return res
}

func lsfQuant(a, nlsf []float32, voiced, lowRate int, rdWAdj float32, surv int) lsfQuantResult {
	return lsfQuantCore(loadLsfCb(), a, nlsf, voiced, lowRate, nil, rdWAdj, surv)
}

func lsfQuantCond(a, nlsf, lsfqPrev []float32, voiced, lowRate int, rdWAdj float32, surv int) lsfQuantResult {
	cb := loadLsfCb()
	st1 := &cb.st1[voiced]
	mean := cb.meanUv
	if voiced == 1 {
		mean = cb.meanV
	}
	reg := cb.regCond[voiced]
	var prev [smplLpcOrder]float32
	var cond lsfCondParams
	for i := range smplLpcOrder {
		prev[i] = lsfqPrev[i] + float32(reg*(mean[i]-lsfqPrev[i]))
		cond.st1Cbhalf[i] = 0.5 * prev[i]
	}
	lsfMatrixMultTransp16(st1.cInv, prev[:], cond.st1CbCinv[:], smplLpcOrder)
	cond.st1We, cond.st1Wie = lsfRotApplyWght(st1.rotcond[lowRate], prev[:])
	return lsfQuantCore(cb, a, nlsf, voiced, lowRate, &cond, rdWAdj, surv)
}

func lsfRotApplyWght(rot [][]float32, lsf []float32) ([][]float32, [][]float32) {
	lsfw := lsfWeightsLaroia(lsf)
	for i := range lsfw {
		lsfw[i] = sqrtf(lsfw[i])
	}
	var lsfwInv [smplLpcOrder]float32
	for i := range smplLpcOrder {
		lsfwInv[i] = 1.0 / lsfw[i]
	}
	wrot1 := make([][]float32, smplLpcOrder)
	wrot2 := make([][]float32, smplLpcOrder)
	for i := range smplLpcOrder {
		wrot1[i] = make([]float32, smplLpcOrder)
		wrot2[i] = make([]float32, smplLpcOrder)
	}
	for i := range smplLpcOrder {
		for j := range smplLpcOrder {
			wrot1[i][j] = rot[i][j] * lsfwInv[j]
			wrot2[j][i] = rot[i][j] * lsfw[j]
		}
	}
	return wrot1, wrot2
}
