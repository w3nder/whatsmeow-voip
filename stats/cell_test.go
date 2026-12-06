package stats

import "testing"

func TestCellSnapshotDefaultsToZero(t *testing.T) {
	var c MediaStatsCell
	if c.Snapshot() != (MediaStats{}) {
		t.Fatal("expected zero snapshot")
	}
	c.Publish(MediaStats{RTPReceived: 3})
	if c.Snapshot().RTPReceived != 3 {
		t.Fatal("publish lost")
	}
}

func TestCellNotifyWithoutHookPublishes(t *testing.T) {
	var c MediaStatsCell
	if !c.NotifyMediaConnected() {
		t.Fatal("standalone engine must publish")
	}
}

func TestCellHookIsConsumedOnce(t *testing.T) {
	var c MediaStatsCell
	calls := 0
	c.OnMediaConnected(func() bool {
		calls++
		return false
	})
	if c.NotifyMediaConnected() {
		t.Fatal("hook result must be returned")
	}
	if !c.NotifyMediaConnected() {
		t.Fatal("second notify has no hook")
	}
	if calls != 1 {
		t.Fatalf("calls %d", calls)
	}
}

func TestCellHookRunsOutsideLock(t *testing.T) {
	var c MediaStatsCell
	c.OnMediaConnected(func() bool {
		c.OnMediaConnected(func() bool { return true })
		_ = c.Snapshot()
		return true
	})
	if !c.NotifyMediaConnected() {
		t.Fatal("expected true")
	}
}
