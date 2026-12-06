package signaling

import "testing"

func TestOutgoingLifecycle(t *testing.T) {
	s := NewOutgoingCallSession("CID", lid("222222222222222"), lidDevice("111111111111111", 1))
	if s.Phase() != CallPhaseIdle {
		t.Fatalf("phase = %v", s.Phase())
	}
	for _, next := range []CallPhase{CallPhaseCalling, CallPhaseRinging, CallPhaseConnecting, CallPhaseActive} {
		if !s.TransitionTo(next) {
			t.Fatalf("transition to %v refused", next)
		}
	}
	if !s.IsActive() {
		t.Fatal("not active")
	}
	if s.TransitionTo(CallPhaseCalling) {
		t.Fatal("illegal jump accepted")
	}
	if !s.TransitionTo(CallPhaseEnded) || !s.IsEnded() {
		t.Fatal("end refused")
	}
	if s.TransitionTo(CallPhaseActive) {
		t.Fatal("advanced after end")
	}
	if s.TransitionTo(CallPhaseEnded) {
		t.Fatal("ended to ended must be false")
	}
}

func TestIncomingStartsRingingAndCannotCall(t *testing.T) {
	s := NewIncomingCallSession("CID", lid("222222222222222"), lidDevice("111111111111111", 1))
	if s.Phase() != CallPhaseRinging {
		t.Fatalf("phase = %v", s.Phase())
	}
	if s.TransitionTo(CallPhaseCalling) {
		t.Fatal("incoming went to calling")
	}
	if !s.TransitionTo(CallPhaseConnecting) || !s.TransitionTo(CallPhaseActive) {
		t.Fatal("forward progress refused")
	}
}

func TestCallLinkWaitingRoomAdvancesToConnectingButNotBack(t *testing.T) {
	s := NewOutgoingCallSession("LINK", lid("222222222222222"), lidDevice("111111111111111", 1))
	if !s.TransitionTo(CallPhaseCalling) || !s.TransitionTo(CallPhaseWaitingRoom) || !s.TransitionTo(CallPhaseConnecting) {
		t.Fatal("forward progress refused")
	}
	if s.TransitionTo(CallPhaseWaitingRoom) {
		t.Fatal("backward move accepted")
	}
}

func TestForwardProgressMaySkipPhasesButNotGoBackward(t *testing.T) {
	s := NewOutgoingCallSession("CID", lid("222222222222222"), lidDevice("111111111111111", 1))
	if !s.TransitionTo(CallPhaseCalling) || !s.TransitionTo(CallPhaseConnecting) || !s.TransitionTo(CallPhaseActive) {
		t.Fatal("Calling->Connecting->Active must be allowed")
	}
	s2 := NewOutgoingCallSession("CID2", lid("222222222222222"), lidDevice("111111111111111", 1))
	if !s2.TransitionTo(CallPhaseCalling) || !s2.TransitionTo(CallPhaseActive) {
		t.Fatal("Calling->Active must be allowed")
	}
	s3 := NewOutgoingCallSession("CID3", lid("222222222222222"), lidDevice("111111111111111", 1))
	if s3.TransitionTo(CallPhaseConnecting) {
		t.Fatal("Idle cannot skip straight to Connecting")
	}
	if !s3.TransitionTo(CallPhaseCalling) || !s3.TransitionTo(CallPhaseActive) {
		t.Fatal("forward progress refused")
	}
	if s3.TransitionTo(CallPhaseConnecting) || s3.TransitionTo(CallPhaseRinging) {
		t.Fatal("backward move accepted")
	}
	if !s3.TransitionTo(CallPhaseActive) {
		t.Fatal("self transition must be idempotent")
	}
}
