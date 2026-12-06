package voip

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

func TestGenCallIDShape(t *testing.T) {
	seen := map[string]bool{}
	for range 64 {
		id := genCallID()
		if len(id) != 32 || id[:2] != "00" {
			t.Fatalf("id %q", id)
		}
		for _, r := range id {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
				t.Fatalf("id %q has %q", id, r)
			}
		}
		if seen[id] {
			t.Fatal("ids must be unique")
		}
		seen[id] = true
	}
}

func TestRandomPadLenIsUniformOneToSixteen(t *testing.T) {
	saw16 := false
	for range 5000 {
		p := randomPadLen()
		if p < 1 || p > 16 {
			t.Fatalf("pad len %d out of 1..=16", p)
		}
		saw16 = saw16 || p == 16
	}
	if !saw16 {
		t.Fatal("16 must be reachable")
	}
}

func TestEncodedCallKeyRoundTripsThroughUnpadAndDecode(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 32)
	padded := encodeCallKey(key)
	unpadded, err := UnpadMessage(padded, 2)
	if err != nil {
		t.Fatal(err)
	}
	decoded, ok, err := DecodeCallKeyMessage(unpadded)
	if err != nil || !ok || !bytes.Equal(decoded, key) {
		t.Fatalf("decoded %x ok=%v err=%v", decoded, ok, err)
	}
}

func connectedParticipant(jid types.JID) signaling.GroupCallParticipant {
	state := "connected"
	participant := signaling.NewGroupCallParticipant(jid, []signaling.GroupCallDevice{signaling.NewGroupCallDevice(jid)})
	participant.State = &state
	return participant
}

func TestGroupInviteTargetMatchesAnyIdentity(t *testing.T) {
	lid := types.NewJID("300", types.HiddenUserServer)
	pn := types.NewJID("5511", types.DefaultUserServer)
	participant := signaling.NewGroupCallParticipant(lid, nil)
	participant.PN = &pn
	if !groupInviteTargetMatches(participant, types.NewJID("9", types.HiddenUserServer), pn) {
		t.Fatal("PN must match")
	}
	device := lid
	device.Device = 3
	other := signaling.NewGroupCallParticipant(types.NewJID("400", types.HiddenUserServer), []signaling.GroupCallDevice{signaling.NewGroupCallDevice(device)})
	if !groupInviteTargetMatches(other, lid, lid) {
		t.Fatal("a device of the target must match")
	}
	if groupInviteTargetMatches(signaling.NewGroupCallParticipant(types.NewJID("500", types.HiddenUserServer), nil), lid, pn) {
		t.Fatal("unrelated participants must not match")
	}
}

func TestGroupVideoUpgradeNeedsAVideoRoster(t *testing.T) {
	state := signaling.NewGroupCallState("CID", facadeOwnLID())
	if groupVideoUpgradeAllowed(state) {
		t.Fatal("no snapshot means no upgrade")
	}
}

func TestOfferAckDevicesSkipsRelayAndDeduplicates(t *testing.T) {
	d1 := types.NewJID("1", types.HiddenUserServer)
	d2 := types.NewJID("2", types.HiddenUserServer)
	ack := &waBinary.Node{Tag: "ack", Content: []waBinary.Node{
		{Tag: "relay", Content: []waBinary.Node{{Tag: "device", Attrs: waBinary.Attrs{"jid": d2}}}},
		{Tag: "user", Content: []waBinary.Node{
			{Tag: "device", Attrs: waBinary.Attrs{"jid": d1}},
			{Tag: "device", Attrs: waBinary.Attrs{"jid": d1}},
		}},
	}}
	devices := offerAckDevices(ack)
	if len(devices) != 1 || devices[0] != d1 {
		t.Fatalf("devices = %v", devices)
	}
}

func TestRelayFromOfferAckReportsServerRefusals(t *testing.T) {
	if _, reason := relayFromOfferAck(&waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"error": "403"}}); reason != "the server rejected the offer: 403" {
		t.Fatalf("reason = %q", reason)
	}
	if _, reason := relayFromOfferAck(&waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"error": "0"}}); reason != "the server acked the offer but carried no relay" {
		t.Fatalf("reason = %q", reason)
	}
}

func TestMapSetupErrorKeepsConnectAndBackendDetails(t *testing.T) {
	if err := mapSetupError(engine.NewMediaSetupError(engine.MediaSetupConnect, "dial")); err.Error() != "relay connect failed: dial" {
		t.Fatalf("connect = %v", err)
	}
	if err := mapSetupError(engine.NewMediaSetupError(engine.MediaSetupBackend, "boom")); err.Error() != "call setup failed: boom" {
		t.Fatalf("backend = %v", err)
	}
	if err := mapSetupError(engine.NewMediaSetupError(engine.MediaSetupNoBackend, "")); err.Error() != "call setup failed: no VoIP media backend is installed for this client" {
		t.Fatalf("no backend = %v", err)
	}
}

func TestEndedFlagIsSticky(t *testing.T) {
	flag := newEndedFlag()
	if flag.isDone() {
		t.Fatal("fresh flag is not done")
	}
	flag.notify()
	flag.notify()
	if err := flag.wait(context.Background()); err != nil || !flag.isDone() {
		t.Fatal("notified flag stays done")
	}
}

func TestMuteFeedZeroesMutedFramesOnly(t *testing.T) {
	src := engine.NewBoundedMailbox[[]int16](4)
	out := engine.NewBoundedMailbox[[]int16](4)
	muted := new(atomic.Bool)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		runMuteFeed(ctx, src, out, muted)
		close(done)
	}()
	frame := func(n int) []int16 {
		f := make([]int16, n)
		for i := range f {
			f[i] = 7
		}
		return f
	}
	_ = src.Send(ctx, frame(WAFrameSamples))
	got, _ := out.Recv(ctx)
	if got[0] != 7 {
		t.Fatal("unmuted frames pass through")
	}
	muted.Store(true)
	_ = src.Send(ctx, frame(WAFrameSamples))
	got, _ = out.Recv(ctx)
	for _, s := range got {
		if s != 0 {
			t.Fatal("muted full frames are zeroed")
		}
	}
	_ = src.Send(ctx, frame(10))
	got, _ = out.Recv(ctx)
	if got[0] != 7 {
		t.Fatal("short frames are forwarded untouched")
	}
	src.Close()
	<-done
}

func TestPCMHelpersClampAndRoundTrip(t *testing.T) {
	pcm := Float32ToPCM16([]float32{2, -2, 0, 0.5, float32NaN()})
	if pcm[0] != 32767 || pcm[1] != -32767 || pcm[2] != 0 || pcm[3] != 16384 || pcm[4] != 0 {
		t.Fatalf("pcm = %v", pcm)
	}
	back := PCM16ToFloat32([]int16{-32768, 16384})
	if back[0] != -1 || back[1] != 0.5 {
		t.Fatalf("float = %v", back)
	}
	audio := NewPCMAudio(2, 2)
	if err := audio.WriteFrame(context.Background(), make([]int16, 10)); !errors.Is(err, ErrPCMFrameSize) {
		t.Fatalf("err = %v", err)
	}
}

func float32NaN() float32 {
	zero := float32(0)
	return zero / zero
}

func TestStreamAndDrainPCM16(t *testing.T) {
	audio := NewPCMAudio(4, 4)
	raw := make([]byte, WAFrameSamples*2*2+5)
	raw[0], raw[1] = 0x01, 0x02
	if err := StreamPCM16(context.Background(), bytes.NewReader(raw), audio); err != nil {
		t.Fatal(err)
	}
	if audio.Frames().Len() != 2 {
		t.Fatalf("frames = %d", audio.Frames().Len())
	}
	first, _ := audio.Frames().TryRecv()
	if first[0] != 0x0201 {
		t.Fatalf("sample = %#x", first[0])
	}
	_ = audio.Playout().TrySend([]int16{1, -1})
	audio.Playout().Close()
	var out bytes.Buffer
	if err := DrainPCM16(context.Background(), audio, &out); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), []byte{1, 0, 0xff, 0xff}) {
		t.Fatalf("out = %x", out.Bytes())
	}
}

func TestParseTarget(t *testing.T) {
	jid, err := ParseTarget("+55 11")
	if err == nil {
		t.Fatalf("spaces must be refused, got %v", jid)
	}
	jid, err = ParseTarget("+5511999990000")
	if err != nil || jid != types.NewJID("5511999990000", types.DefaultUserServer) {
		t.Fatalf("jid = %v err = %v", jid, err)
	}
	jid, err = ParseTarget("123@lid")
	if err != nil || jid.Server != types.HiddenUserServer {
		t.Fatalf("lid = %v err = %v", jid, err)
	}
	if _, err := ParseTarget("x@broadcast"); !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("err = %v", err)
	}
}

func TestCallTerminationReportsPeerNotification(t *testing.T) {
	if !(CallTermination{Kind: CallTerminationPeerNotified}).PeerNotified() {
		t.Fatal("peer notified")
	}
	if (CallTermination{Kind: CallTerminationPartlyNotified, Notified: 1, Unconfirmed: 1}).PeerNotified() {
		t.Fatal("partial is not full notification")
	}
}

func TestGroupEpochRecipientsSkipOwnDevicesAndDuplicates(t *testing.T) {
	own := facadeOwnLID()
	pn := types.NewJID("15550000001", types.DefaultUserServer)
	peer := facadePeerLID()
	pid := uint32(1)
	withPID := func(jid types.JID) signaling.GroupCallDevice {
		d := signaling.NewGroupCallDevice(jid)
		d.PID = &pid
		return d
	}
	state := "connected"
	update := &signaling.GroupCallUpdate{Participants: []signaling.GroupCallParticipant{
		{JID: own, State: &state, Devices: []signaling.GroupCallDevice{withPID(own), withPID(pn)}},
		{JID: peer, State: &state, Devices: []signaling.GroupCallDevice{withPID(peer), withPID(peer), signaling.NewGroupCallDevice(types.NewJID("9", types.HiddenUserServer))}},
		{JID: types.NewJID("7", types.HiddenUserServer), Devices: []signaling.GroupCallDevice{withPID(types.NewJID("7", types.HiddenUserServer))}},
	}}
	got := groupEpochRecipients(update, own, &pn)
	if len(got) != 1 || got[0] != peer {
		t.Fatalf("recipients = %v", got)
	}
}

func TestNativeFanoutWithoutRecipientsCommitsAnEpoch(t *testing.T) {
	host := newFacadeHost()
	client := NewClient(host, ClientOptions{})
	result, err := client.fanoutGroupEpoch(context.Background(), &signaling.GroupCallUpdate{CallID: "NOCALL", CallCreator: facadeOwnLID(), TransactionID: 3})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := result.Generation(); ok {
		t.Fatal("an unregistered call has no generation")
	}
	var epoch []byte
	if err := result.Commit(func(raw []byte) error {
		epoch = append([]byte(nil), raw...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(epoch) != 32 {
		t.Fatalf("epoch len %d", len(epoch))
	}
	if len(host.sentNodes()) != 0 {
		t.Fatal("no recipients means no rekey stanzas")
	}
	if len(host.assertedSessions()) != 0 {
		t.Fatal("no recipients means no session assertion")
	}
}

func fanoutTestUpdate(callID string) *signaling.GroupCallUpdate {
	pid := uint32(1)
	state := "connected"
	device := signaling.NewGroupCallDevice(facadePeerLID())
	device.PID = &pid
	return &signaling.GroupCallUpdate{
		CallID:        callID,
		CallCreator:   facadeOwnLID(),
		TransactionID: 9,
		Participants:  []signaling.GroupCallParticipant{{JID: facadePeerLID(), State: &state, Devices: []signaling.GroupCallDevice{device}}},
	}
}

func TestNativeFanoutSendsOneRekeyPerRecipient(t *testing.T) {
	host := newFacadeHost()
	update := fanoutTestUpdate("FANOUT")
	result, err := NewClient(host, ClientOptions{}).fanoutGroupEpoch(context.Background(), update)
	if err != nil {
		t.Fatal(err)
	}
	if err := result.Commit(func([]byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	sent := host.sentNodes()
	if len(sent) != 1 {
		t.Fatalf("sent %d nodes", len(sent))
	}
	if _, ok := sent[0].GetOptionalChildByTag("enc_rekey"); !ok {
		t.Fatalf("fan-out stanza = %v", sent[0])
	}
	asserted := host.assertedSessions()
	if len(asserted) != 1 || len(asserted[0]) != 1 || asserted[0][0] != facadePeerLID() {
		t.Fatalf("asserted sessions = %v", asserted)
	}
}

func TestNativeFanoutSessionFailureSendsNothingAndTearsDown(t *testing.T) {
	host := newFacadeHost()
	host.assertErr = errors.New("prekey fetch refused")
	update := fanoutTestUpdate("FANOUT-ASSERT")
	registry := host.state.Registry()
	generation := registry.Insert(signaling.NewOutgoingCallSession("FANOUT-ASSERT", facadePeerLID(), facadeOwnLID()))
	_, err := NewClient(host, ClientOptions{}).fanoutGroupEpoch(context.Background(), update)
	var callErr *CallError
	if !errors.As(err, &callErr) || callErr.Kind != CallErrorSetup {
		t.Fatalf("err = %v", err)
	}
	if registry.IsCurrent("FANOUT-ASSERT", generation) {
		t.Fatal("a failed session assertion must tear the generation down")
	}
	for _, node := range host.sentNodes() {
		if _, ok := node.GetOptionalChildByTag("enc_rekey"); ok {
			t.Fatal("no rekey may be sent when sessions cannot be asserted")
		}
	}
}

func TestNativeFanoutWithoutAccountRefusesPkmsg(t *testing.T) {
	host := newFacadeHost()
	host.accountless = true
	host.pkmsgDevices = map[types.JID]bool{facadePeerLID(): true}
	_, err := NewClient(host, ClientOptions{}).fanoutGroupEpoch(context.Background(), fanoutTestUpdate("FANOUT-PKMSG"))
	if !errors.Is(err, ErrMissingDeviceIdentity) {
		t.Fatalf("err = %v", err)
	}
	if len(host.sentNodes()) != 0 {
		t.Fatal("an accountless companion must not send a pkmsg rekey")
	}
	host.pkmsgDevices = nil
	result, err := NewClient(host, ClientOptions{}).fanoutGroupEpoch(context.Background(), fanoutTestUpdate("FANOUT-MSG"))
	if err != nil {
		t.Fatal(err)
	}
	if err := result.Commit(func([]byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
}
