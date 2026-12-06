package voip

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

const rekeyCallID = "00abcdef0123456789abcdef01234567"

func rekeyPeer() types.JID   { return lidJID("333333333333333", 0) }
func rekeySecond() types.JID { return lidJID("444444444444444", 0) }

func rekeyUpdate(own types.JID, recipients ...types.JID) *signaling.GroupCallUpdate {
	connected := func() *string { state := "connected"; return &state }
	pid := uint32(1)
	ownDevice := signaling.NewGroupCallDevice(own)
	ownDevice.PID = &pid
	participants := []signaling.GroupCallParticipant{signaling.NewGroupCallParticipant(own.ToNonAD(), []signaling.GroupCallDevice{ownDevice})}
	participants[0].State = connected()
	for index, recipient := range recipients {
		devicePID := uint32(index) + 2
		device := signaling.NewGroupCallDevice(recipient)
		device.PID = &devicePID
		participant := signaling.NewGroupCallParticipant(recipient.ToNonAD(), []signaling.GroupCallDevice{device})
		participant.State = connected()
		participants = append(participants, participant)
	}
	return &signaling.GroupCallUpdate{
		CallID:         rekeyCallID,
		CallCreator:    own,
		TransactionID:  7,
		Media:          "audio",
		ConnectedLimit: 32,
		Joinable:       true,
		AVUpgradable:   true,
		RekeyRequested: true,
		Participants:   participants,
	}
}

func registerGroupUpdate(host DirectCallHost, update *signaling.GroupCallUpdate) uint64 {
	session := signaling.NewIncomingCallSession(update.CallID, update.CallCreator, update.CallCreator)
	session.Group = cloneGroupUpdate(update)
	return HostRegistry(host).Insert(session)
}

type signalSendingHost struct {
	*fakeHost
	signal *signalPeer
	role   signaling.SenderIdentityRole
}

func newSignalSendingHost() *signalSendingHost {
	return &signalSendingHost{fakeHost: newFakeHost(), signal: newSignalPeer(ownTestJID(), 11), role: signaling.CompanionRole()}
}

func (h *signalSendingHost) seedPeerSession(t *testing.T, device types.JID) {
	t.Helper()
	h.signal.processBundle(t, newSignalPeer(device, uint32(100+device.Device)))
}

func (h *signalSendingHost) AssertSessions(ctx context.Context, devices []types.JID) error {
	return h.signal.host.AssertSessions(ctx, devices)
}

func (h *signalSendingHost) WouldEmitPkmsg(ctx context.Context, device types.JID) (bool, error) {
	return h.signal.host.WouldEmitPkmsg(ctx, device)
}

func (h *signalSendingHost) HasAccount() bool {
	return h.signal.host.HasAccount()
}

func (h *signalSendingHost) EncryptKnownCallKeys(ctx context.Context, devices, ringDevices []types.JID, plaintext []byte) (DirectCallKeys, error) {
	return h.signal.host.EncryptKnownCallKeys(ctx, devices, ringDevices, plaintext)
}

func (h *signalSendingHost) SendingIdentityRole() signaling.SenderIdentityRole {
	return h.role
}

type primaryRoleHost struct {
	*fakeHost
	role signaling.SenderIdentityRole
}

func (h *primaryRoleHost) SendingIdentityRole() signaling.SenderIdentityRole {
	return h.role
}

func (h *primaryRoleHost) EncryptKnownCallKeys(_ context.Context, devices, ringDevices []types.JID, _ []byte) (DirectCallKeys, error) {
	keys := DirectCallKeys{RingDevices: ringDevices}
	for _, device := range devices {
		keys.DeviceKeys = append(keys.DeviceKeys, signaling.OfferDeviceKey{DeviceJID: device, Ciphertext: []byte{0x33, 0x08}, EncType: "pkmsg"})
	}
	return keys, nil
}

func deviceListNotification(user types.JID, devices ...uint16) *waBinary.Node {
	children := make([]waBinary.Node, 0, len(devices))
	for _, device := range devices {
		children = append(children, waBinary.Node{Tag: "device", Attrs: waBinary.Attrs{"id": strconv.Itoa(int(device))}})
	}
	return &waBinary.Node{
		Tag:     "notification",
		Attrs:   waBinary.Attrs{"from": user, "type": "devices"},
		Content: []waBinary.Node{{Tag: "devices", Content: children}},
	}
}

func commitEpochLen(t *testing.T, fanout *groupEpochFanout) int {
	t.Helper()
	length := 0
	if err := fanout.Commit(func(epoch []byte) error {
		length = len(epoch)
		return nil
	}); err != nil {
		t.Fatalf("local epoch commit: %v", err)
	}
	return length
}

func TestEmptyGroupRekeyFanoutStillCommitsALocalEpoch(t *testing.T) {
	host := newFakeHost()
	client := NewClient(host, ClientOptions{})
	fanout, err := client.fanoutGroupEpoch(context.Background(), rekeyUpdate(ownTestJID()))
	if err != nil {
		t.Fatalf("empty fanout: %v", err)
	}
	if got := commitEpochLen(t, fanout); got != 32 {
		t.Fatalf("epoch len = %d", got)
	}
	if host.sendAttempts() != 0 {
		t.Fatal("an empty recipient set must initialize only the local epoch")
	}
}

func TestGroupRekeyFanoutExcludesTheLocalPNDeviceAlias(t *testing.T) {
	host := newSignalSendingHost()
	client := NewClient(host, ClientOptions{})
	ownPN, _ := host.OwnPN()
	update := rekeyUpdate(ownTestJID())
	update.Participants[0].Devices[0].JID = ownPN
	fanout, err := client.fanoutGroupEpoch(context.Background(), update)
	if err != nil {
		t.Fatalf("local PN alias must not require a Signal session: %v", err)
	}
	if got := commitEpochLen(t, fanout); got != 32 {
		t.Fatalf("epoch len = %d", got)
	}
	if host.sendAttempts() != 0 {
		t.Fatal("the local PN device alias must be excluded from remote epoch recipients")
	}
}

func TestGroupRekeyFanoutKeepsASiblingDeviceOfTheLocalAccount(t *testing.T) {
	host := newSignalSendingHost()
	client := NewClient(host, ClientOptions{})
	localDevice, _ := host.OwnPN()
	sibling := localDevice
	sibling.Device = 2
	host.seedPeerSession(t, sibling)
	update := rekeyUpdate(ownTestJID())
	pn := localDevice.ToNonAD()
	update.Participants[0].PN = &pn
	update.Participants[0].Devices[0].JID = localDevice
	siblingDevice := signaling.NewGroupCallDevice(sibling)
	pid := uint32(2)
	siblingDevice.PID = &pid
	update.Participants[0].Devices = append(update.Participants[0].Devices, siblingDevice)
	fanout, err := client.fanoutGroupEpoch(context.Background(), update)
	if err != nil {
		t.Fatalf("the local account's sibling remains a remote recipient: %v", err)
	}
	commitEpochLen(t, fanout)
	if host.sendAttempts() != 1 {
		t.Fatalf("only the exact local endpoint is excluded from epoch fanout, sent %d", host.sendAttempts())
	}
}

func TestPrepublicationGroupRekeyFailureTerminatesCommittedGeneration(t *testing.T) {
	host := newSignalSendingHost()
	client := NewClient(host, ClientOptions{})
	host.seedPeerSession(t, rekeyPeer())
	update := rekeyUpdate(ownTestJID(), rekeyPeer())
	registerGroupUpdate(host, update)
	host.signal.mem.setFailWrites(true)
	if _, err := client.fanoutGroupEpoch(context.Background(), update); err == nil {
		t.Fatal("the pre-wire durability failure must abort epoch publication")
	}
	if _, ok := host.registry().Snapshot(update.CallID); ok {
		t.Fatal("a committed rekey request that cannot be retried must terminate its generation")
	}
}

func TestDirectKeyPreparationAcceptsPrimaryProfilesWithoutADVAndRefusesCompanion(t *testing.T) {
	ctx := context.Background()
	own := newSignalPeer(ownTestJID(), 11)
	recipient := rekeyPeer()
	own.processBundle(t, newSignalPeer(recipient, 22))
	own.wa.Store.Account = nil
	own.wa.DangerousInternals().HandleFBDeviceNotification(ctx, deviceListNotification(recipient.ToNonAD(), 0))
	if _, err := own.host.PrepareKeys(ctx, recipient.ToNonAD(), make([]byte, 32)); !errors.Is(err, ErrMissingDeviceIdentity) {
		t.Fatalf("a companion without ADV must refuse a fresh pre-key call, got %v", err)
	}
	pkmsg, err := own.host.WouldEmitPkmsg(ctx, recipient)
	if err != nil || !pkmsg {
		t.Fatalf("companion preflight must preserve the fresh session: %v %v", pkmsg, err)
	}
}

func TestPrimaryGroupEpochWithoutADVPublishesPkmsgAndPreservesGeneration(t *testing.T) {
	for _, policy := range []signaling.PrimaryDeviceIdentityPolicy{signaling.PrimaryIdentityOmit, signaling.PrimaryIdentityAttachWhenAvailable} {
		host := &primaryRoleHost{fakeHost: newFakeHost(), role: signaling.MobilePrimaryRole(policy)}
		host.accountless = true
		host.pkmsgDevices = map[types.JID]bool{rekeyPeer(): true}
		update := rekeyUpdate(ownTestJID(), rekeyPeer())
		generation := registerGroupUpdate(host, update)
		fanout, err := fanoutGroupEpochForGeneration(context.Background(), host, update, generation, true)
		if err != nil {
			t.Fatalf("primary rekey must permit missing ADV: %v", err)
		}
		if got := commitEpochLen(t, fanout); got != 32 {
			t.Fatalf("epoch len = %d", got)
		}
		sent := host.sentNodes()
		if len(sent) != 1 || sent[0].Tag != "call" {
			t.Fatalf("sent = %v", sent)
		}
		rekey, ok := sent[0].GetOptionalChildByTag("enc_rekey")
		if !ok {
			t.Fatal("no enc_rekey")
		}
		enc, _ := rekey.GetOptionalChildByTag("enc")
		if enc.AttrGetter().String("type") != "pkmsg" {
			t.Fatalf("enc = %v", enc.Attrs)
		}
		if content, _ := enc.Content.([]byte); len(content) == 0 {
			t.Fatal("empty ciphertext")
		}
		if _, ok := rekey.GetOptionalChildByTag("device-identity"); ok {
			t.Fatal("primary rekey without ADV carries no device identity")
		}
		if current, ok := host.registry().GenerationOf(update.CallID); !ok || current != generation {
			t.Fatal("the generation must be preserved")
		}
	}
}

func TestUnknownGroupSenderRoleTerminatesTheCommittedGeneration(t *testing.T) {
	host := &primaryRoleHost{fakeHost: newFakeHost(), role: signaling.UnknownRole()}
	client := NewClient(host, ClientOptions{})
	update := rekeyUpdate(ownTestJID())
	registerGroupUpdate(host, update)
	if _, err := client.fanoutGroupEpoch(context.Background(), update); !errors.Is(err, ErrMissingDeviceIdentity) {
		t.Fatalf("err = %v", err)
	}
	if _, ok := host.registry().Snapshot(update.CallID); ok {
		t.Fatal("a failed role preflight must retire the already-committed rekey generation")
	}
}

func TestMissingGroupIdentityIsRejectedBeforeAdvancingFreshSessions(t *testing.T) {
	host := newSignalSendingHost()
	client := NewClient(host, ClientOptions{})
	host.signal.wa.Store.Account = nil
	recipient := rekeyPeer()
	host.seedPeerSession(t, recipient)
	if pkmsg, err := host.WouldEmitPkmsg(context.Background(), recipient); err != nil || !pkmsg {
		t.Fatal("the seeded recipient must require a pre-key message")
	}
	update := rekeyUpdate(ownTestJID(), recipient)
	registerGroupUpdate(host, update)
	if _, err := client.fanoutGroupEpoch(context.Background(), update); !errors.Is(err, ErrMissingDeviceIdentity) {
		t.Fatalf("err = %v", err)
	}
	if pkmsg, err := host.WouldEmitPkmsg(context.Background(), recipient); err != nil || !pkmsg {
		t.Fatal("identity preflight must reject before advancing the fresh Signal session")
	}
}

func TestPartialGroupRekeyEncryptionPublishesEverySuccessfulCiphertext(t *testing.T) {
	host := newFakeHost()
	recipients := []types.JID{rekeyPeer(), rekeySecond()}
	update := rekeyUpdate(ownTestJID(), recipients...)
	generation := registerGroupUpdate(host, update)
	encrypted := DirectCallKeys{DeviceKeys: []signaling.OfferDeviceKey{{DeviceJID: recipients[0], EncType: "msg", Ciphertext: make([]byte, 32)}}}
	err := publishGroupEpochCiphertexts(context.Background(), host, update, generation, true, recipients, encrypted, signaling.CompanionRole())
	if !isMediaError(err, "group epoch encryption did not cover every recipient") {
		t.Fatalf("err = %v", err)
	}
	if host.sendAttempts() != 1 {
		t.Fatal("the successfully encrypted recipient must be published before reporting partial coverage")
	}
	host.registry().RemoveIfCurrent(update.CallID, generation)
}

func TestPartialGroupRekeySendTerminatesInsteadOfSplittingTheEpoch(t *testing.T) {
	host := newFakeHost()
	host.failSendsFrom(1)
	client := NewClient(host, ClientOptions{})
	update := rekeyUpdate(ownTestJID(), rekeyPeer(), rekeySecond())
	registerGroupUpdate(host, update)
	if _, err := client.fanoutGroupEpoch(context.Background(), update); err == nil {
		t.Fatal("a partial fanout must fail")
	}
	if host.sendAttempts() < 2 {
		t.Fatalf("the second direct rekey send must exercise the partial-fanout path, attempts %d", host.sendAttempts())
	}
	if _, ok := host.registry().Snapshot(update.CallID); ok {
		t.Fatal("a partial fanout must tear down the local generation")
	}
	const rekeySendsAndTerminate = 3
	deadline := time.Now().Add(2 * time.Second)
	for host.sendAttempts() < rekeySendsAndTerminate && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := host.sendAttempts(); got != rekeySendsAndTerminate {
		t.Fatalf("two rekey sends and one background terminate, attempts %d", got)
	}
}

func TestStaleGroupRekeyGenerationSendsNothingAndSparesReplacement(t *testing.T) {
	host := newFakeHost()
	update := rekeyUpdate(ownTestJID(), rekeyPeer())
	stale := registerGroupUpdate(host, update)
	replacement := registerGroupUpdate(host, update)
	if _, err := fanoutGroupEpochForGeneration(context.Background(), host, update, stale, true); !errors.Is(err, ErrCallEndedDuringSetup) {
		t.Fatalf("err = %v", err)
	}
	if host.sendAttempts() != 0 {
		t.Fatal("a superseded generation must publish no stale rekey stanza")
	}
	if current, ok := host.registry().GenerationOf(update.CallID); !ok || current != replacement {
		t.Fatal("stale fanout validation must spare the replacement generation")
	}
}

func startGatedRekeyFanout(t *testing.T, host *fakeHost, update *signaling.GroupCallUpdate) (context.CancelFunc, <-chan error) {
	t.Helper()
	gate := newSendAttemptGate(1, false)
	host.attemptGate = gate
	client := NewClient(host, ClientOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := client.fanoutGroupEpoch(ctx, update)
		done <- err
	}()
	gate.awaitEntered(t)
	return cancel, done
}

func TestCancelledGroupRekeyFanoutTerminatesTheLocalGeneration(t *testing.T) {
	host := newFakeHost()
	update := rekeyUpdate(ownTestJID(), rekeyPeer(), rekeySecond())
	registerGroupUpdate(host, update)
	cancel, done := startGatedRekeyFanout(t, host, update)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if _, ok := host.registry().Snapshot(update.CallID); ok {
		t.Fatal("cancelling after one direct send must tear down the local generation")
	}
}

func TestGroupRekeyTeardownDoesNotHoldTheAnswerLaneDuringFanout(t *testing.T) {
	host := newFakeHost()
	update := rekeyUpdate(ownTestJID())
	generation := registerGroupUpdate(host, update)
	teardown := newGroupRekeyTeardown(host, update, generation, true)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	unlock, err := LockAnswerTransition(ctx, host, update.CallID)
	if err != nil {
		t.Fatalf("fanout preparation must leave the answer lane available: %v", err)
	}
	unlock()
	teardown.disarm()
	if !host.registry().RemoveIfCurrent(update.CallID, generation) {
		t.Fatal("a disarmed teardown leaves the generation")
	}
}

func TestGroupRekeyTeardownSerializesReplacementUntilTerminateIsSent(t *testing.T) {
	host := newFakeHost()
	gate := newSendAttemptGate(0, false)
	host.attemptGate = gate
	update := rekeyUpdate(ownTestJID())
	stale := registerGroupUpdate(host, update)
	newGroupRekeyTeardown(host, update, stale, true).drop()
	gate.awaitEntered(t)
	if _, ok := host.registry().GenerationOf(update.CallID); ok {
		t.Fatal("the failed generation is claimed before its terminal send")
	}
	session := signaling.NewIncomingCallSession(update.CallID, update.CallCreator, update.CallCreator)
	session.Group = cloneGroupUpdate(update)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	if _, err := newRegisteredCall(ctx, host, session, false); err == nil {
		cancel()
		t.Fatal("a same-call-id replacement must wait while rekey termination is in flight")
	}
	cancel()
	type registered struct {
		call *registeredCall
		err  error
	}
	out := make(chan registered, 1)
	go func() {
		call, err := newRegisteredCall(context.Background(), host, session, false)
		out <- registered{call, err}
	}()
	gate.release <- struct{}{}
	result := <-out
	if result.err != nil {
		t.Fatal(result.err)
	}
	if result.call.generation == stale {
		t.Fatal("the replacement must have a fresh generation")
	}
	if current, ok := host.registry().GenerationOf(update.CallID); !ok || current != result.call.generation {
		t.Fatal("the replacement must be current")
	}
}

func TestCancelledStaleGroupRekeyFanoutSparesAReplacementGeneration(t *testing.T) {
	host := newFakeHost()
	update := rekeyUpdate(ownTestJID(), rekeyPeer(), rekeySecond())
	registerGroupUpdate(host, update)
	cancel, done := startGatedRekeyFanout(t, host, update)
	replacement := registerGroupUpdate(host, update)
	cancel()
	if err := <-done; err == nil {
		t.Fatal("a cancelled fanout must fail")
	}
	if current, ok := host.registry().GenerationOf(update.CallID); !ok || current != replacement {
		t.Fatal("a stale rekey guard must not reap a same-call-id replacement")
	}
}
