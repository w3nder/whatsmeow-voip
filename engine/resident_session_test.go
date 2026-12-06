package engine

import (
	"context"
	"errors"
	"testing"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func residentGroupUpdate(transaction uint32) *signaling.GroupCallUpdate {
	return &signaling.GroupCallUpdate{
		CallID:         "G",
		CallCreator:    types.NewJID("1", types.HiddenUserServer),
		TransactionID:  transaction,
		Media:          "audio",
		ConnectedLimit: 32,
		Joinable:       true,
		AVUpgradable:   true,
	}
}

func TestTheDefaultBackendRefusesToOpenWithATypedError(t *testing.T) {
	spec := bridgeSpec(1, make([]byte, 32))
	spec.Key.CallID = "NO-BACKEND"
	spec.Direction = signaling.CallDirectionOutgoing
	err := NoMediaBackend{}.Open(context.Background(), spec, MediaOpenContextForTest())
	var setup *MediaSetupError
	if !errors.As(err, &setup) || setup.Kind != MediaSetupNoBackend {
		t.Fatalf("got %v", err)
	}
}

func TestSubscribeDeliversEventsPublishedOnTheSameSession(t *testing.T) {
	session := NewResidentMediaSession()
	events := session.Subscribe()
	if err := session.EventSender().TrySend(RelayAllocatedEvent{}); err != nil {
		t.Fatal(err)
	}
	got, err := events.TryRecv()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.(RelayAllocatedEvent); !ok {
		t.Fatalf("got %#v", got)
	}
}

func TestAVideoCommandLandsOnTheDriveMailbox(t *testing.T) {
	session := NewResidentMediaSession()
	tx, rx := NewVideoControlChannel()
	session.setVideoSender(tx)
	if !session.Submit(RequireVideoKeyframeCommand{}) {
		t.Fatal("submit")
	}
	if got, err := rx.TryRecv(); err != nil || got.Kind != VideoControlRequireKeyframe {
		t.Fatalf("got %+v %v", got, err)
	}
	fec := media.DefaultVideoFECConfig()
	fec.LossyGroup = 3
	if !session.Submit(SetVideoFECCommand{Config: fec}) {
		t.Fatal("submit fec")
	}
	if got, err := rx.TryRecv(); err != nil || got.Kind != VideoControlSetFEC || got.FEC != fec {
		t.Fatalf("got %+v %v", got, err)
	}
	if videoControlToCommand(SetFECControl(fec)) != (SetVideoFECCommand{Config: fec}) {
		t.Fatal("round trip")
	}
}

func TestARekeyIsOneShot(t *testing.T) {
	session := NewResidentMediaSession()
	rx := session.TakeRekeyReceiver()
	if rx == nil {
		t.Fatal("the session owns a rekey receiver")
	}
	if !session.Submit(RekeyRecvCommand{AnsweringLID: "2:0@lid"}) {
		t.Fatal("submit")
	}
	if _, err := rx.TryRecv(); err != nil {
		t.Fatal(err)
	}
	if session.TakeRekeyReceiver() != nil {
		t.Fatal("second take")
	}
}

func TestAnEpochBeforeMediaIsRetainedForAttach(t *testing.T) {
	session := NewResidentMediaSession()
	if !session.DeliverGroupEpoch(3, NewMediaGroupEpoch(bytesRepeat(9, 32)), nil) {
		t.Fatal("deliver")
	}
	if tx, ok := session.PendingGroupEpoch(); !ok || tx != 3 {
		t.Fatal("pending epoch")
	}
	mailbox := NewBoundedMailbox[GroupControl](4)
	four := 4
	if !session.setGroupSender(mailbox, &four, residentGroupUpdate(3), nil) {
		t.Fatal("attach")
	}
	got, err := mailbox.TryRecv()
	if _, ok := got.(GroupTransitionControl); err != nil || !ok {
		t.Fatalf("got %#v %v", got, err)
	}
	if _, ok := session.PendingGroupEpoch(); ok {
		t.Fatal("epoch still retained")
	}
}

func TestCloseReleasesEveryMailboxAndEndsTheStream(t *testing.T) {
	session := NewResidentMediaSession()
	_ = session.InstallVideoChannel()
	if !session.Submit(RequireVideoKeyframeCommand{}) {
		t.Fatal("submit")
	}
	if !session.DeliverGroupEpoch(3, NewMediaGroupEpoch(bytesRepeat(9, 32)), nil) {
		t.Fatal("deliver")
	}
	if tx, ok := session.PendingGroupEpoch(); !ok || tx != 3 {
		t.Fatal("pending")
	}
	events := session.Subscribe()
	session.Close(LocalClose())
	if _, ok := session.PendingGroupEpoch(); ok {
		t.Fatal("pending after close")
	}
	if session.RetainedBytes() != 0 {
		t.Fatal("retained bytes after close")
	}
	if session.Submit(RequireVideoKeyframeCommand{}) {
		t.Fatal("video after close")
	}
	if session.Submit(RekeyRecvCommand{AnsweringLID: "2:0@lid"}) {
		t.Fatal("rekey after close")
	}
	if _, err := events.TryRecv(); !errors.Is(err, ErrMailboxClosed) {
		t.Fatalf("got %v", err)
	}
}

func TestANeutralGroupUpdateMapsToTheCoreGroupControl(t *testing.T) {
	control, ok := groupControlOf(ApplyGroupUpdateCommand{Update: residentGroupUpdate(7)})
	if !ok {
		t.Fatal("the command carries a roster")
	}
	if _, ok := control.(GroupUpdateControl); !ok {
		t.Fatalf("got %#v", control)
	}
}
