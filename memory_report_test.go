package voip

import (
	"testing"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func TestMemoryReportAttributesEveryVoipCollection(t *testing.T) {
	host := newFakeHost()
	client := NewClient(host, ClientOptions{})
	report := client.MemoryReport()
	want := []SubsystemCollection{CollectionPendingLinkUpdates, CollectionActiveCalls, CollectionPendingOutgoing}
	if len(report) != len(want) {
		t.Fatalf("report = %+v", report)
	}
	for i, collection := range want {
		if report[i].Collection != collection || collection.Subsystem != VoipSubsystemName {
			t.Fatalf("entry %d = %+v", i, report[i].Collection)
		}
		if report[i].Stats != (engine.CollectionStats{}) {
			t.Fatalf("an idle client retains %+v in %s", report[i].Stats, collection.Collection)
		}
	}
	peer := lidJID("333333333333333", 0)
	generation := host.registry().Insert(signaling.NewOutgoingCallSession("MEM-CALL", peer, peer))
	host.state.PutPendingOutgoing("MEM-CALL", &pendingOutgoing{generation: generation})
	active, ok := client.SubsystemMemoryStats(CollectionActiveCalls)
	if !ok || active.Entries == 0 || active.Bytes == 0 {
		t.Fatalf("active calls = %+v %v", active, ok)
	}
	pending, ok := client.SubsystemMemoryStats(CollectionPendingOutgoing)
	if !ok || pending != (engine.CollectionStats{Entries: 1}) {
		t.Fatalf("pending outgoing = %+v %v", pending, ok)
	}
	if _, ok := client.SubsystemMemoryStats(SubsystemCollection{Subsystem: VoipSubsystemName, Collection: "unknown"}); ok {
		t.Fatal("an unknown collection is not reported")
	}
}
