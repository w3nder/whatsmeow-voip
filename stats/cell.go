package stats

import (
	"fmt"
	"sync"
)

type MediaConnectedHook func() bool

type MediaStatsCell struct {
	mu        sync.Mutex
	stats     MediaStats
	hookMu    sync.Mutex
	connected MediaConnectedHook
}

func (c *MediaStatsCell) Publish(s MediaStats) {
	c.mu.Lock()
	c.stats = s
	c.mu.Unlock()
}

func (c *MediaStatsCell) Snapshot() MediaStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

func (c *MediaStatsCell) OnMediaConnected(hook MediaConnectedHook) {
	c.hookMu.Lock()
	c.connected = hook
	c.hookMu.Unlock()
}

func (c *MediaStatsCell) NotifyMediaConnected() bool {
	c.hookMu.Lock()
	hook := c.connected
	c.connected = nil
	c.hookMu.Unlock()
	if hook == nil {
		return true
	}
	return hook()
}

func (c *MediaStatsCell) String() string {
	return fmt.Sprintf("MediaStatsCell{stats: %+v}", c.Snapshot())
}
