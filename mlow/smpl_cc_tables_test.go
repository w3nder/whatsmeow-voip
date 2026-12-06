package mlow

import "testing"

func TestCcTablesByteIdenticalToHeap(t *testing.T) {
	cc := loadCcTables()
	mem := tryLoadFullHeap(t)
	if mem == nil {
		t.Skip("smpl_cc_blob.json absent; skipping byte-identical gate")
	}
	gNrg := mem.gNrg
	gPitch := mem.gPitch

	if !equalU16(cc.nrgresGain4Cdf(), mem.cdfAt(gNrg+0x1362, 85)) {
		t.Fatal("nrgres_gain4")
	}
	if !equalU16(cc.nrgresShape4Cdf(), mem.cdfAt(gNrg+0x1098, 99)) {
		t.Fatal("nrgres_shape4")
	}
	nrgBase := gNrg + 2*0x588
	for bucket := range 4 {
		cdfp := nrgBase + uint32(bucket)*0x162
		for minOff := 0; minOff <= 85; minOff++ {
			if !equalU16(cc.fcbgOffsetCdf(2, bucket, minOff), mem.cdfAt(cdfp+uint32(minOff)<<1, 92)) {
				t.Fatalf("fcbg_offset bucket=%d min_off=%d", bucket, minOff)
			}
		}
	}
	for prev := int32(-1); prev < 16; prev++ {
		row := gPitch + 0x302 + uint32(prev*0x22) + 0x22
		if !equalU16(cc.acbgainRow(prev), mem.cdfAt(row, 17)) {
			t.Fatalf("acbgain_row %d", prev)
		}
	}
	for gi := range int32(16) {
		w0 := int32(mem.i16(0xe85b0 + uint32(gi)*4))
		w2 := int32(mem.i16(0xe85b0 + uint32(gi)*4 + 2))
		if a, b := cc.acbgainWeights(gi); a != w0 || b != w2 {
			t.Fatalf("acbgain_weights %d", gi)
		}
	}
	if !equalU16(cc.fcbgainV(), mem.cdfAt(gPitch+0xdc4, 35)) {
		t.Fatal("fcbgain_v")
	}
	for prevFilt := range int32(34) {
		if !equalU16(cc.fcbgainVDelta(prevFilt), mem.cdfAt(gPitch+0xe4c-uint32(prevFilt)*2, 35)) {
			t.Fatalf("fcbgain_v_delta %d", prevFilt)
		}
	}
	for prev := int32(-1); prev < 16; prev++ {
		row := gPitch + 0xc0 + uint32(prev*0x22) + 0x22
		if !equalU16(cc.acbgainRowLr(prev), mem.cdfAt(row, 17)) {
			t.Fatalf("acbgain_row_lr %d", prev)
		}
	}
	for gi := range int32(16) {
		w0 := int32(mem.i16(0xe8460 + uint32(gi)*4))
		w2 := int32(mem.i16(0xe8460 + uint32(gi)*4 + 2))
		if a, b := cc.acbgainWeightsLr(gi); a != w0 || b != w2 {
			t.Fatalf("acbgain_weights_lr %d", gi)
		}
	}
	for cfg := range int32(3) {
		if cc.nrgStep(cfg) != int32(mem.i16(0xf35e0+uint32(cfg)*2)) {
			t.Fatalf("nrg_step %d", cfg)
		}
	}
	for _, p4 := range []bool{true, false} {
		base := uint32(0xf3970)
		if p4 {
			base = 0xf35f0
		}
		for idx := range int32(400) {
			if cc.gainReconValue(p4, idx) != int32(mem.i16(base+uint32(idx)*2)) {
				t.Fatalf("gain_recon p4=%v idx=%d", p4, idx)
			}
		}
	}
	gCc := mem.gCc
	for idx := range int32(3) {
		ent := gCc + uint32(idx)*8
		ptr := mem.u32(ent + 0x11d8)
		n := int(mem.u32(ent + 0x11dc))
		if !equalU16(cc.nPulseCount(idx), mem.cdfAt(ptr, n)) {
			t.Fatalf("n_pulse_count %d", idx)
		}
	}
	for total := int32(1); total <= splitNumTables; total++ {
		ptr := mem.u32(gCc + uint32(total)*8 + 0xcd0)
		minSplit := max(total-smplMaxPulsesPerSf*2, 0)
		maxSplit := total - minSplit
		rowLen := int(maxSplit - minSplit + 2)
		if !equalU16(cc.splitCmf(total), mem.cdfAt(ptr, rowLen)) {
			t.Fatalf("split_cmf %d", total)
		}
	}
	for oct := int32(1); oct <= numRunlenCmfs; oct++ {
		bucket := cc.runlenBucket(oct)
		cBaseOff := int32(mem.u32(gCc + uint32(oct)*0xa4))
		if bucket.maxSamplesValue() != cBaseOff {
			t.Fatalf("runlen max_samples oct=%d", oct)
		}
		rowLen := int(cBaseOff + 1)
		for c := int32(1); c <= smplMaxPulsesPerSf; c++ {
			ptr := mem.u32(gCc + uint32(oct)*0xa4 + uint32(c-1)*4 - 0xa0)
			if !equalU16(bucket.cmf(c), mem.cdfAt(ptr, rowLen)) {
				t.Fatalf("runlen cmf oct=%d c=%d", oct, c)
			}
		}
	}
}

func TestCcTablesShapes(t *testing.T) {
	cc := loadCcTables()
	if len(cc.nrgresGain4) != nrgresGain4N+1 || len(cc.nrgresShape4) != nrgresShape4N+1 {
		t.Fatal("nrgres table lengths")
	}
	if len(cc.nrgresGain2) != 72 || len(cc.nrgresShape2) != 23 {
		t.Fatal("two-subframe table lengths")
	}
	if len(cc.fcbgOffset) != 3*fcbgOffsetBuckets {
		t.Fatal("fcbg offset rows")
	}
	if len(cc.acbgainsHr) != acbgRows*(acbgN+1) || len(cc.acbgainsLr) != acbgRows*(acbgN+1) {
		t.Fatal("acb gain tables")
	}
	if len(cc.fcbgainsV) != fcbgVN+1 || len(cc.fcbgainsVDelta) != fcbgVDeltaN+1 {
		t.Fatal("fcb gain tables")
	}
	if len(cc.splitCmfs) != splitNumTables || len(cc.runlen) != numRunlenCmfs {
		t.Fatal("pulse tables")
	}
	for oct := int32(1); oct <= numRunlenCmfs; oct++ {
		b := cc.runlenBucket(oct)
		if b.maxSamplesValue() != oct*runlengthStep {
			t.Fatalf("runlen oct=%d max_samples", oct)
		}
		for c := int32(1); c <= smplMaxPulsesPerSf; c++ {
			if len(b.cmf(c)) != int(b.maxSamplesValue())+1 {
				t.Fatalf("runlen oct=%d c=%d row length", oct, c)
			}
		}
	}
	for total := int32(1); total <= splitNumTables; total++ {
		minSplit := max(total-smplMaxPulsesPerSf*2, 0)
		if len(cc.splitCmf(total)) != int(total-2*minSplit+2) {
			t.Fatalf("split row %d length", total)
		}
	}
	if cc.splitCmf(0) != nil || cc.splitCmf(splitNumTables+1) != nil || cc.runlenBucket(0).cmf(1) != nil {
		t.Fatal("out-of-range accessors must be empty")
	}
	if cc.fcbgOffsetCdf(2, 3, 85) == nil || cc.fcbgOffsetCdf(2, 4, 0) != nil || cc.fcbgOffsetCdf(2, 0, 86) != nil {
		t.Fatal("fcbg offset bounds")
	}
}
