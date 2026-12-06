package voip

import "github.com/w3nder/whatsmeow-voip/engine"

const VoipSubsystemName = "voip"

type SubsystemCollection struct {
	Subsystem  string
	Collection string
}

var (
	CollectionPendingLinkUpdates = SubsystemCollection{Subsystem: VoipSubsystemName, Collection: "pending_link_updates"}
	CollectionActiveCalls        = SubsystemCollection{Subsystem: VoipSubsystemName, Collection: "active_calls"}
	CollectionPendingOutgoing    = SubsystemCollection{Subsystem: VoipSubsystemName, Collection: "pending_outgoing"}
)

type SubsystemMemory struct {
	Collection SubsystemCollection
	Stats      engine.CollectionStats
}

func (c *Client) MemoryReport() []SubsystemMemory {
	pendingLinkUpdates := c.PendingCallLinkMemoryStats()
	pendingOutgoing := uint64(c.host.CallState().PendingOutgoingLen())
	return []SubsystemMemory{
		{Collection: CollectionPendingLinkUpdates, Stats: pendingLinkUpdates},
		{Collection: CollectionActiveCalls, Stats: c.CallRegistry().MemoryStatsWithNow(c.now)},
		{Collection: CollectionPendingOutgoing, Stats: engine.CollectionStats{Entries: pendingOutgoing}},
	}
}

func (c *Client) SubsystemMemoryStats(collection SubsystemCollection) (engine.CollectionStats, bool) {
	for _, entry := range c.MemoryReport() {
		if entry.Collection == collection {
			return entry.Stats, true
		}
	}
	return engine.CollectionStats{}, false
}
