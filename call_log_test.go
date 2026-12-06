package voip

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waServerSync"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
)

const (
	callLogOwnPN  = "5511888880000@s.whatsapp.net"
	callLogOwnLID = "111122223333444@lid"
	callLogPeer   = "5511999990000@s.whatsapp.net"
)

func callLogIsOwn(jid types.JID) bool {
	return jid.User == "5511888880000" || jid.User == "111122223333444"
}

func callLogMutation(index []string, record *waSyncAction.CallLogRecord) *appstate.Mutation {
	return &appstate.Mutation{
		Operation: waServerSync.SyncdMutation_SET,
		Index:     index,
		Action: &waSyncAction.SyncActionValue{
			Timestamp:     ptrOf[int64](1_700_000_000_000),
			CallLogAction: &waSyncAction.CallLogAction{CallLogRecord: record},
		},
	}
}

func dispatchCallLog(mutation *appstate.Mutation, fullSync bool) (CallLogOutcome, []*CallLogSync) {
	var events []*CallLogSync
	outcome := DispatchCallLogMutation(mutation, fullSync, callLogIsOwn, func(evt *CallLogSync) {
		events = append(events, evt)
	})
	return outcome, events
}

func callLogFullIndex() []string {
	return []string{"call_log", callLogOwnPN, "call-42", "0"}
}

func TestDispatchesCallLogRecord(t *testing.T) {
	record := &waSyncAction.CallLogRecord{CallID: ptrOf[string]("call-42"), Duration: ptrOf[int64](91), IsIncoming: ptrOf[bool](false), IsVideo: ptrOf[bool](true)}
	outcome, events := dispatchCallLog(callLogMutation(callLogFullIndex(), record), true)
	if outcome.Kind == CallLogUnclaimed || len(events) != 1 {
		t.Fatalf("outcome %+v events %d", outcome, len(events))
	}
	update := events[0]
	if update.Record.GetCallID() != "call-42" || update.Record.GetDuration() != 91 || !update.Record.GetIsVideo() || !update.FromFullSync {
		t.Fatalf("update = %+v", update)
	}
}

func TestCarriesTheIdentityTheIndexHolds(t *testing.T) {
	outcome, events := dispatchCallLog(callLogMutation(callLogFullIndex(), &waSyncAction.CallLogRecord{}), false)
	if outcome.Kind == CallLogUnclaimed || len(events) != 1 {
		t.Fatalf("outcome %+v", outcome)
	}
	update := events[0]
	if update.CallCreatorJID.String() != callLogOwnPN || update.CallID != "call-42" || update.Timestamp.UnixMilli() != 1_700_000_000_000 {
		t.Fatalf("update = %+v", update)
	}
}

func TestACallThisAccountPlacedIsFromMe(t *testing.T) {
	for _, creator := range []string{callLogOwnPN, callLogOwnLID} {
		_, events := dispatchCallLog(callLogMutation([]string{"call_log", creator, "call-7", "0"}, &waSyncAction.CallLogRecord{IsIncoming: ptrOf[bool](false)}), false)
		if len(events) != 1 || !events[0].FromMe {
			t.Fatalf("%s is this account, so it placed the call", creator)
		}
	}
}

func TestACallThePeerPlacedIsNotFromMe(t *testing.T) {
	cases := []struct {
		part     string
		incoming bool
	}{{"0", false}, {"1", true}}
	for _, c := range cases {
		_, events := dispatchCallLog(callLogMutation([]string{"call_log", callLogPeer, "call-7", c.part}, &waSyncAction.CallLogRecord{IsIncoming: ptrOf[bool](c.incoming)}), false)
		if len(events) != 1 || events[0].FromMe {
			t.Fatalf("the creator is the peer, whatever index[3]=%s claims", c.part)
		}
	}
}

func TestAnUnreadableDirectionPartNoLongerDropsTheCall(t *testing.T) {
	for _, index := range [][]string{{"call_log", callLogOwnPN, "call-42", "yes"}, {"call_log", callLogOwnPN, "call-42", ""}} {
		outcome, events := dispatchCallLog(callLogMutation(index, &waSyncAction.CallLogRecord{}), false)
		if outcome.Kind == CallLogUnclaimed || len(events) != 1 || !events[0].FromMe {
			t.Fatalf("%v is still a usable call log", index)
		}
	}
}

func TestMissingRecordIsClaimedWithoutEvent(t *testing.T) {
	outcome, events := dispatchCallLog(callLogMutation(callLogFullIndex(), nil), false)
	if outcome.Kind != CallLogMalformed || len(events) != 0 {
		t.Fatalf("outcome %+v events %d", outcome, len(events))
	}
}

func TestAnUnreadableIndexIsClaimedWithoutEvent(t *testing.T) {
	for _, index := range [][]string{{"call_log"}, {"call_log", callLogPeer}, {"call_log", "not a jid", "call-42", "1"}} {
		outcome, events := dispatchCallLog(callLogMutation(index, &waSyncAction.CallLogRecord{}), false)
		if outcome.Kind == CallLogUnclaimed {
			t.Fatalf("%v is a call_log mutation", index)
		}
		if len(events) != 0 {
			t.Fatalf("%v must not become an event", index)
		}
	}
}

func TestUnrelatedMutationIsNotClaimed(t *testing.T) {
	mutation := &appstate.Mutation{Operation: waServerSync.SyncdMutation_SET, Index: []string{"setting_pushName"}, Action: &waSyncAction.SyncActionValue{}}
	outcome, events := dispatchCallLog(mutation, false)
	if outcome.Kind != CallLogUnclaimed || len(events) != 0 {
		t.Fatalf("outcome %+v", outcome)
	}
}

func TestMissingTimestampIsTheUnixEpoch(t *testing.T) {
	mutation := callLogMutation(callLogFullIndex(), &waSyncAction.CallLogRecord{})
	mutation.Action.Timestamp = nil
	var got *CallLogSync
	DispatchCallLogMutationWithClock(func() time.Time { return time.UnixMilli(42) }, mutation, false, callLogIsOwn, func(evt *CallLogSync) { got = evt })
	if got == nil || !got.Timestamp.Equal(time.UnixMilli(0)) {
		t.Fatalf("got %+v", got)
	}
}

func TestOutOfRangeTimestampUsesTheClock(t *testing.T) {
	fixed := time.UnixMilli(42)
	for _, ms := range []int64{timestampMaxMillis + 1, timestampMinMillis - 1} {
		mutation := callLogMutation(callLogFullIndex(), &waSyncAction.CallLogRecord{})
		mutation.Action.Timestamp = ptrOf(ms)
		var got *CallLogSync
		DispatchCallLogMutationWithClock(func() time.Time { return fixed }, mutation, false, callLogIsOwn, func(evt *CallLogSync) { got = evt })
		if got == nil || !got.Timestamp.Equal(fixed) {
			t.Fatalf("ms %d: got %+v", ms, got)
		}
	}
}

func ptrOf[T any](v T) *T {
	return &v
}

func TestCallCreatorJIDParsingFollowsTheKnownServers(t *testing.T) {
	if _, ok := parseCallCreatorJID([]string{"call_log", "15550001111@example.com"}); ok {
		t.Fatal("an unknown server is not a call creator")
	}
	jid, ok := parseCallCreatorJID([]string{"call_log", "15550001111@c.us"})
	if !ok || jid.Server != types.DefaultUserServer || jid.User != "15550001111" {
		t.Fatalf("c.us collapses into the phone namespace: %v %v", jid, ok)
	}
	jid, ok = parseCallCreatorJID([]string{"call_log", "100000000000001:3@lid"})
	if !ok || jid.Server != types.HiddenUserServer || jid.Device != 3 {
		t.Fatalf("lid device = %v %v", jid, ok)
	}
}
