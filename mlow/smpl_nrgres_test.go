package mlow

import "testing"

func TestDbqReconstructionMatchesCDump(t *testing.T) {
	got := dbqFromIndices(0, 8)
	want := [4]int32{-1390064, -1392336, -1394000, -1394176}
	if got != want {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestQuantThenReconstructConsistent(t *testing.T) {
	nrgres := [4]float32{0.01, 0.02, 0.005, 0.03}
	q := quantNrgRes4(&nrgres)
	if q.dbqQ14 != dbqFromIndices(q.frameQi, int(q.shapeQi)) {
		t.Fatalf("dbq %v does not match reconstruction", q.dbqQ14)
	}
}
