package engine

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

func TestVideoControlStateKeepsOrderAndOrientationKeepsTheLatest(t *testing.T) {
	tx, rx := NewVideoControlChannel()
	if !tx.Send(SimpleVideoControl(VideoControlEnable)) || !tx.Send(SetTimestampStrideControl(6000)) {
		t.Fatal("send")
	}
	tx.Send(SetOrientationControl(1))
	tx.Send(SetOrientationControl(3))
	first, _ := rx.TryRecv()
	second, _ := rx.TryRecv()
	third, _ := rx.TryRecv()
	if first.Kind != VideoControlEnable || second.Kind != VideoControlSetTimestampStride || second.Stride != 6000 {
		t.Fatal(first, second)
	}
	if third.Kind != VideoControlSetOrientation || third.Orientation != 3 {
		t.Fatal("orientation is latest-wins", third)
	}
	if _, err := rx.TryRecv(); !errors.Is(err, ErrMailboxEmpty) {
		t.Fatal(err)
	}
}

func TestPeerKeyframeRequestsCoalesceAndEscalate(t *testing.T) {
	tx, rx := NewVideoControlChannel()
	tx.Send(RequestPeerKeyframeControl(MediaKeyframeCoalesced))
	tx.Send(RequestPeerKeyframeControl(MediaKeyframeImmediate))
	tx.Send(RequestPeerKeyframeControl(MediaKeyframeCoalesced))
	got, err := rx.TryRecv()
	if err != nil || got.Kind != VideoControlRequestPeerKeyframe || got.Urgency != MediaKeyframeImmediate {
		t.Fatal(got, err)
	}
	if _, err := rx.TryRecv(); !errors.Is(err, ErrMailboxEmpty) {
		t.Fatal("requests coalesce into one")
	}
}

func TestParticipantOrientationsKeepTheLatestPerParticipant(t *testing.T) {
	tx, rx := NewVideoControlChannel()
	alice := types.NewJID("1", types.HiddenUserServer)
	bob := types.NewJID("2", types.HiddenUserServer)
	tx.Send(SetParticipantOrientationControl(alice, 1))
	tx.Send(SetParticipantOrientationControl(bob, 2))
	tx.Send(SetParticipantOrientationControl(alice, 3))
	seen := map[types.JID]uint8{}
	for {
		c, err := rx.TryRecv()
		if err != nil {
			break
		}
		if c.Kind != VideoControlSetParticipantOrientation {
			t.Fatal(c)
		}
		seen[c.Participant] = c.Orientation
	}
	if len(seen) != 2 || seen[alice] != 3 || seen[bob] != 2 {
		t.Fatal(seen)
	}
}

func TestParticipantOrientationsAreBounded(t *testing.T) {
	tx, _ := NewVideoControlChannel()
	for i := 0; i < signaling.GroupCallMaxParticipants+5; i++ {
		tx.Send(SetParticipantOrientationControl(types.NewJID(fmt.Sprint(i), types.HiddenUserServer), 1))
	}
	if n := tx.retainedLen(); n > signaling.GroupCallMaxParticipants+1 {
		t.Fatal(n)
	}
}

func TestClosedVideoControlChannelReportsClosed(t *testing.T) {
	tx, rx := NewVideoControlChannel()
	tx.Send(SimpleVideoControl(VideoControlDisable))
	tx.Close()
	if c, err := rx.TryRecv(); err != nil || c.Kind != VideoControlDisable {
		t.Fatal("drains before closing")
	}
	if _, err := rx.TryRecv(); !errors.Is(err, ErrMailboxClosed) {
		t.Fatal(err)
	}
	if tx.Send(SimpleVideoControl(VideoControlEnable)) || !rx.IsClosed() {
		t.Fatal("closed")
	}
}

func TestGroupRawEpochRedactsAndScrubs(t *testing.T) {
	epoch := NewGroupRawEpoch(9, fill(0x5A, 32))
	if s := fmt.Sprintf("%v %#v", epoch, epoch); bytes.Contains([]byte(s), []byte("90")) {
		t.Fatal(s)
	}
	if tx, ok := (GroupRawEpochControl{Epoch: epoch}).EpochTransactionID(); !ok || tx != 9 {
		t.Fatal("transaction")
	}
	epoch.Scrub()
	if len(epoch.bytes()) != 0 && !bytes.Equal(epoch.bytes(), make([]byte, 32)) {
		t.Fatal("scrub")
	}
}

func TestGroupControlQueueRejectsOversizedControls(t *testing.T) {
	q := NewGroupControlQueue(NewBoundedMailbox[GroupControl](64))
	if !q.TrySend(GroupReactionControl{Emoji: "x"}) {
		t.Fatal("small control")
	}
	huge := GroupReactionControl{Emoji: string(fill('x', maxGroupControlQueueBytes))}
	if q.Accepts(huge) || q.TrySend(huge) {
		t.Fatal("oversized accepted")
	}
	if back, ok := q.TrySendRecover(huge); ok || back == nil {
		t.Fatal("recover")
	}
	if q.RetainedBytes() <= 0 {
		t.Fatal("retained")
	}
}

func TestForceSendPreservingEpochKeepsTheNewerEpoch(t *testing.T) {
	q := NewGroupControlQueue(NewBoundedMailbox[GroupControl](1))
	q.TrySend(GroupRawEpochControl{Epoch: NewGroupRawEpoch(5, fill(1, 32))})
	if !q.ForceSendPreservingEpoch(GroupReactionControl{Emoji: "y"}) {
		t.Fatal("force")
	}
	got, _ := q.tx.TryRecv()
	if tx, ok := got.EpochTransactionID(); !ok || tx != 5 {
		t.Fatal("the epoch must survive eviction", got)
	}
}

func TestVideoControlChannelCoalescesPeerKeyframeRequests(t *testing.T) {
	tx, rx := NewVideoControlChannel()
	for range 64 {
		if !tx.Send(RequestPeerKeyframeControl(MediaKeyframeCoalesced)) {
			t.Fatal("send")
		}
	}
	got, err := rx.TryRecv()
	if err != nil || got.Kind != VideoControlRequestPeerKeyframe || got.Urgency != MediaKeyframeCoalesced {
		t.Fatal(got, err)
	}
	if _, err := rx.TryRecv(); !errors.Is(err, ErrMailboxEmpty) {
		t.Fatal(err)
	}
}

func TestAPendingPeerKeyframeRequestTakesTheHigherUrgency(t *testing.T) {
	tx, rx := NewVideoControlChannel()
	if !tx.Send(RequestPeerKeyframeControl(MediaKeyframeCoalesced)) || !tx.Send(RequestPeerKeyframeControl(MediaKeyframeImmediate)) {
		t.Fatal("send")
	}
	got, err := rx.TryRecv()
	if err != nil || got.Kind != VideoControlRequestPeerKeyframe || got.Urgency != MediaKeyframeImmediate {
		t.Fatal(got, err)
	}
	if _, err := rx.TryRecv(); !errors.Is(err, ErrMailboxEmpty) {
		t.Fatal(err)
	}
	if !tx.Send(RequestPeerKeyframeControl(MediaKeyframeImmediate)) || !tx.Send(RequestPeerKeyframeControl(MediaKeyframeCoalesced)) {
		t.Fatal("send")
	}
	got, err = rx.TryRecv()
	if err != nil || got.Kind != VideoControlRequestPeerKeyframe || got.Urgency != MediaKeyframeImmediate {
		t.Fatal(got, err)
	}
}

func TestVideoControlChannelPreservesStateAndCoalescesOrientation(t *testing.T) {
	tx, rx := NewVideoControlChannel()
	if !tx.Send(SimpleVideoControl(VideoControlDisable)) {
		t.Fatal("send")
	}
	for orientation := range uint8(100) {
		if !tx.Send(SetOrientationControl(orientation % 4)) {
			t.Fatal("send")
		}
	}
	if !tx.Send(SimpleVideoControl(VideoControlEnable)) || !tx.Send(SimpleVideoControl(VideoControlRequireKeyframe)) {
		t.Fatal("send")
	}
	for _, want := range []VideoControlKind{VideoControlDisable, VideoControlEnable, VideoControlRequireKeyframe} {
		got, err := rx.TryRecv()
		if err != nil || got.Kind != want {
			t.Fatal(want, got, err)
		}
	}
	got, err := rx.TryRecv()
	if err != nil || got.Kind != VideoControlSetOrientation || got.Orientation != 3 {
		t.Fatal(got, err)
	}
	if _, err := rx.TryRecv(); !errors.Is(err, ErrMailboxEmpty) {
		t.Fatal(err)
	}
}
