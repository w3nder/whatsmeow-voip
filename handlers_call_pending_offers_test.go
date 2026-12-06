package voip

import "testing"

func TestReplacingAnOfferDoesNotLetTheOldGuardRemoveTheNewOne(t *testing.T) {
	pending := NewPendingOffers()
	old := pending.Register("CALL-TEST")
	current := pending.Register("CALL-TEST")
	if old.IsAlive() {
		t.Fatal("old offer still alive")
	}
	old.Close()
	if pending.Len() != 1 {
		t.Fatalf("len = %d", pending.Len())
	}
	if !current.IsAlive() {
		t.Fatal("current offer not alive")
	}
	pending.Terminate("CALL-TEST")
	if current.IsAlive() {
		t.Fatal("terminated offer still alive")
	}
	current.Close()
	if pending.Len() != 0 {
		t.Fatalf("len = %d", pending.Len())
	}
}
