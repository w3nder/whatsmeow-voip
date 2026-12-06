package signaling

import (
	"reflect"
	"testing"
)

func cloneTestRelay(transactionID uint32) *GroupCallRelay {
	port := uint16(3478)
	return &GroupCallRelay{
		TransactionID: u32Ptr(transactionID),
		SelfPID:       u32Ptr(1),
		UUID:          "TEST-RELAY",
		WarpMITagLen:  u32Ptr(4),
		Key:           []byte{7, 7, 7},
		HBHKey:        []byte{8},
		Tokens:        [][]byte{{9, 9}},
		AuthTokens:    [][]byte{{10}},
		Endpoints: []GroupCallRelayEndpoint{{
			RelayID:   1,
			RelayName: "test-relay",
			Address:   []byte{203, 0, 113, 7},
			IPv4:      strPtr("203.0.113.7"),
			Port:      &port,
		}},
	}
}

func TestGroupCallStateCloneIsDeep(t *testing.T) {
	state := NewGroupCallState("CALL", gsCreator())
	update := gsUpdate(1, gsParticipant("100001", "connected", 1), gsParticipant("100002", "connected", 2))
	update.Relay = cloneTestRelay(1)
	if state.ApplyUpdate(update) != GroupStateApplied {
		t.Fatal("apply")
	}
	if state.ApplyWaitingRoom(WaitingRoom{CallID: "CALL", CallCreator: gsCreator(), LinkToken: "LINK", TransactionID: u32Ptr(1), Users: []WaitingRoomUser{{JID: lid("100003"), PN: jidPtr(pn("5511"))}}}) != GroupStateApplied {
		t.Fatal("waiting room")
	}
	state.SetRaisedHand(lid("100002"), true)
	state.SetScreenShare(lid("100002"), NewScreenShare(ScreenShareStarted, u32Ptr(5)))

	clone := state.Clone()
	if !reflect.DeepEqual(state, clone) {
		t.Fatal("a clone must equal its source")
	}

	snapshot := clone.Snapshot()
	snapshot.Participants[0].Devices[0].PID = u32Ptr(99)
	*snapshot.Participants[1].State = "left"
	snapshot.Relay.Key[0] = 0
	snapshot.Relay.Tokens[0][0] = 0
	*snapshot.Relay.TransactionID = 42
	snapshot.Relay.Endpoints[0].Address[0] = 0
	clone.WaitingRoom().Users[0].JID = lid("100004")
	clone.SetRaisedHand(lid("100002"), false)
	clone.SetScreenShare(lid("100002"), NewScreenShare(ScreenShareStopped, nil))
	if clone.ApplyUpdate(func() GroupCallUpdate {
		next := gsUpdate(2, gsParticipant("100001", "connected", 1))
		next.Relay = cloneTestRelay(2)
		return next
	}()) != GroupStateApplied {
		t.Fatal("apply to clone")
	}

	held := state.Snapshot()
	if held.TransactionID != 1 || *held.Participants[0].Devices[0].PID != 1 || *held.Participants[1].State != "connected" {
		t.Fatal("the clone's roster mutation reached the source")
	}
	if held.Relay.Key[0] != 7 || held.Relay.Tokens[0][0] != 9 || *held.Relay.TransactionID != 1 || held.Relay.Endpoints[0].Address[0] != 203 {
		t.Fatal("the clone's relay mutation reached the source")
	}
	if state.WaitingRoom().Users[0].JID != lid("100003") {
		t.Fatal("the clone's waiting room reached the source")
	}
	if !state.IsHandRaised(lid("100002")) {
		t.Fatal("the clone's raised hands reached the source")
	}
	if share, ok := state.ScreenShareOf(lid("100002")); !ok || share.State != ScreenShareStarted {
		t.Fatal("the clone's screen shares reached the source")
	}
}

func TestGroupCallStateCloneOfNilIsNil(t *testing.T) {
	var state *GroupCallState
	if state.Clone() != nil {
		t.Fatal("nil clone")
	}
	var update *GroupCallUpdate
	if update.Clone() != nil {
		t.Fatal("nil update clone")
	}
}

func TestGroupCallUpdateClonePreservesNilSlices(t *testing.T) {
	update := gsUpdate(1)
	update.Participants = nil
	clone := update.Clone()
	if clone.Participants != nil || clone.Relay != nil {
		t.Fatal("nil fields must stay nil")
	}
	if !reflect.DeepEqual(&update, clone) {
		t.Fatal("equal")
	}
}
