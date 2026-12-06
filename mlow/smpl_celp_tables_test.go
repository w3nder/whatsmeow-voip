package mlow

import "testing"

func TestDcmfToCmfIsIntegerExact(t *testing.T) {
	var cmf [smplAcbgN + 1]uint16
	smplDcmfToCmf(smplAcbgainsDcmfLr[:smplAcbgN], smplAcbgN, cmf[:])
	if cmf[0] != 0 {
		t.Fatal("cmf must start at 0")
	}
	for i := 1; i < len(cmf); i++ {
		if cmf[i] <= cmf[i-1] {
			t.Fatalf("cmf not strictly increasing at %d", i)
		}
	}
}
