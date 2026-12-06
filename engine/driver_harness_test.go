package engine

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/stun"
)

func closedTimeChan() <-chan time.Time {
	ch := make(chan time.Time)
	close(ch)
	return ch
}

type testRelay struct {
	mu     sync.Mutex
	ch     chan relay.TransportEvent
	closed bool
}

func newTestRelay() *testRelay {
	return &testRelay{ch: make(chan relay.TransportEvent, 8192)}
}

func (r *testRelay) send(ev relay.TransportEvent) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	select {
	case r.ch <- ev:
		return true
	default:
		return false
	}
}

func (r *testRelay) packet(data []byte) bool {
	return r.send(relay.PacketEvent(data))
}

func (r *testRelay) disconnected() bool {
	return r.send(relay.DisconnectedEvent(relay.DisconnectReason{Kind: relay.DisconnectClosed}))
}

func (r *testRelay) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed {
		r.closed = true
		close(r.ch)
	}
}

type pendingRuntime struct{}

func (pendingRuntime) Sleep(time.Duration) Timer { return Timer{} }
func (pendingRuntime) Go(f func())               { f() }

type reconnectTimeoutRuntime struct{}

func (reconnectTimeoutRuntime) Sleep(d time.Duration) Timer {
	if d == RelayReconnectTimeout {
		return Timer{C: closedTimeChan()}
	}
	return Timer{}
}

func (reconnectTimeoutRuntime) Go(f func()) { go f() }

type closeRelayOnSleepRuntime struct {
	sleeps     atomic.Int64
	relay      *testRelay
	closeAfter int64
}

func (r *closeRelayOnSleepRuntime) Sleep(time.Duration) Timer {
	shouldClose := r.sleeps.Add(1) >= r.closeAfter
	return Timer{C: closedTimeChan(), OnFire: func() {
		if shouldClose {
			r.relay.close()
		}
	}}
}

func (r *closeRelayOnSleepRuntime) Go(f func()) { f() }

type virtualTimeRuntime struct {
	clock *atomic.Uint64
}

func (r virtualTimeRuntime) Sleep(d time.Duration) Timer {
	r.clock.Add(uint64(d / time.Millisecond))
	return Timer{C: closedTimeChan()}
}

func (r virtualTimeRuntime) Go(f func()) { f() }

type drivingRuntime struct {
	clock   *atomic.Uint64
	relay   *testRelay
	closeAt uint64
}

func (r drivingRuntime) Sleep(d time.Duration) Timer {
	if r.clock.Add(uint64(d/time.Millisecond)) >= r.closeAt {
		r.relay.close()
	}
	return Timer{C: closedTimeChan()}
}

func (r drivingRuntime) Go(f func()) { go f() }

type arm struct {
	at       uint64
	duration uint64
}

type scheduleRuntime struct {
	clock     *atomic.Uint64
	mu        sync.Mutex
	arms      []arm
	relay     *testRelay
	horizonMs uint64
}

func fetchMax(a *atomic.Uint64, v uint64) {
	for {
		current := a.Load()
		if current >= v || a.CompareAndSwap(current, v) {
			return
		}
	}
}

func (r *scheduleRuntime) Sleep(d time.Duration) Timer {
	duration := uint64(d / time.Millisecond)
	armedAt := r.clock.Load()
	r.mu.Lock()
	r.arms = append(r.arms, arm{armedAt, duration})
	r.mu.Unlock()
	return Timer{C: closedTimeChan(), OnFire: func() {
		firedAt := satAddU64(armedAt, duration)
		fetchMax(r.clock, firedAt)
		if firedAt >= r.horizonMs {
			r.relay.close()
		}
	}}
}

func (r *scheduleRuntime) Go(f func()) { f() }

func (r *scheduleRuntime) armsSnapshot() []arm {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]arm(nil), r.arms...)
}

type manualRuntime struct {
	clock     atomic.Uint64
	mu        sync.Mutex
	nextID    int
	deadlines map[int]uint64
	channels  map[int]chan time.Time
}

func newManualRuntime() *manualRuntime {
	return &manualRuntime{deadlines: map[int]uint64{}, channels: map[int]chan time.Time{}}
}

func (r *manualRuntime) Sleep(d time.Duration) Timer {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := r.clock.Load() + uint64(d/time.Millisecond)
	id := r.nextID
	r.nextID++
	ch := make(chan time.Time)
	if at <= r.clock.Load() {
		close(ch)
		return Timer{C: ch}
	}
	r.deadlines[id] = at
	r.channels[id] = ch
	return Timer{C: ch, Stop: func() {
		r.mu.Lock()
		delete(r.deadlines, id)
		delete(r.channels, id)
		r.mu.Unlock()
	}}
}

func (r *manualRuntime) Go(f func()) { f() }

func (r *manualRuntime) minDeadline() (uint64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	best, ok := uint64(0), false
	for _, at := range r.deadlines {
		if !ok || at < best {
			best, ok = at, true
		}
	}
	return best, ok
}

func (r *manualRuntime) advance(to uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clock.Store(to)
	for id, at := range r.deadlines {
		if at <= to {
			close(r.channels[id])
			delete(r.deadlines, id)
			delete(r.channels, id)
		}
	}
}

func (r *manualRuntime) pending() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.deadlines)
}

type recordingRelayTransport struct {
	relay.NoReconnect
	mu      sync.Mutex
	sent    [][]byte
	answers *testRelay
}

func allocateSuccessFor(packet []byte) ([]byte, bool) {
	kind, ok := stun.MessageType(packet)
	if !ok || kind != stun.MsgAllocateRequest {
		return nil, false
	}
	raw, ok := stun.TransactionID(packet)
	if !ok || len(raw) != 12 {
		return nil, false
	}
	var transactionID [12]byte
	copy(transactionID[:], raw)
	return stun.EncodeRequest(stun.MsgAllocateSuccess, transactionID, nil, nil, false), true
}

func (t *recordingRelayTransport) Send(_ context.Context, data []byte) error {
	if t.answers != nil {
		if ok, isAllocate := allocateSuccessFor(data); isAllocate {
			t.answers.packet(ok)
		}
	}
	t.mu.Lock()
	t.sent = append(t.sent, data)
	t.mu.Unlock()
	return nil
}

func (t *recordingRelayTransport) Disconnect(context.Context) {}

func (t *recordingRelayTransport) snapshot() [][]byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([][]byte(nil), t.sent...)
}

func isStunType(packet []byte, want uint16) bool {
	kind, ok := stun.MessageType(packet)
	return ok && kind == want
}

func anyStun(packets [][]byte, want uint16) bool {
	for _, packet := range packets {
		if isStunType(packet, want) {
			return true
		}
	}
	return false
}

type replacementRelay struct {
	transport relay.Transport
	events    <-chan relay.TransportEvent
}

type reconnectTransport struct {
	mu          sync.Mutex
	sent        [][]byte
	reconnects  []netip.AddrPort
	replacement *replacementRelay
}

func (t *reconnectTransport) Send(_ context.Context, data []byte) error {
	t.mu.Lock()
	t.sent = append(t.sent, data)
	t.mu.Unlock()
	return nil
}

func (t *reconnectTransport) Disconnect(context.Context) {}

func (t *reconnectTransport) Reconnect(_ context.Context, endpoint netip.AddrPort) (relay.Transport, <-chan relay.TransportEvent, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reconnects = append(t.reconnects, endpoint)
	if t.replacement == nil {
		return nil, nil, errors.New("replacement already consumed")
	}
	r := t.replacement
	t.replacement = nil
	return r.transport, r.events, nil
}

type hangingReconnectTransport struct {
	reconnects  atomic.Int64
	disconnects atomic.Int64
}

func (t *hangingReconnectTransport) Send(context.Context, []byte) error { return nil }

func (t *hangingReconnectTransport) Disconnect(context.Context) {
	t.disconnects.Add(1)
}

func (t *hangingReconnectTransport) Reconnect(ctx context.Context, _ netip.AddrPort) (relay.Transport, <-chan relay.TransportEvent, error) {
	t.reconnects.Add(1)
	<-ctx.Done()
	return nil, nil, ctx.Err()
}

type hangingDisconnectTransport struct {
	relay.NoReconnect
	disconnects atomic.Int64
}

func (t *hangingDisconnectTransport) Send(context.Context, []byte) error { return nil }

func (t *hangingDisconnectTransport) Disconnect(ctx context.Context) {
	t.disconnects.Add(1)
	<-ctx.Done()
}

type failAfterTransport struct {
	relay.NoReconnect
	mu        sync.Mutex
	sent      [][]byte
	failAfter int
}

func (t *failAfterTransport) Send(_ context.Context, data []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sent = append(t.sent, data)
	if len(t.sent) > t.failAfter {
		return errors.New("send failure (test terminator)")
	}
	return nil
}

func (t *failAfterTransport) Disconnect(context.Context) {}

func (t *failAfterTransport) snapshot() [][]byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([][]byte(nil), t.sent...)
}

type wedgedTransport struct {
	relay.NoReconnect
}

func (wedgedTransport) Send(ctx context.Context, _ []byte) error {
	<-ctx.Done()
	return ctx.Err()
}

func (wedgedTransport) Disconnect(context.Context) {}

func closedMailbox[T any]() *Mailbox[T] {
	m := NewUnboundedMailbox[T]()
	m.Close()
	return m
}

func closedVideoControl() *VideoControlReceiver {
	tx, rx := NewVideoControlChannel()
	tx.Close()
	return rx
}

func testChannels(mic *Mailbox[[]int16], speaker *Mailbox[[]int16], events *Mailbox[CallEvent]) CallChannels {
	return CallChannels{
		Mic:             mic,
		Speaker:         speaker,
		EncodedAudioIn:  closedMailbox[[]byte](),
		EncodedAudioOut: closedMailbox[EncodedAudioFrame](),
		Events:          events,
		VideoIn:         closedMailbox[[]byte](),
		VideoOut:        closedMailbox[h264.VideoFrame](),
		VideoCtl:        closedVideoControl(),
		MediaStats:      &stats.MediaStatsCell{},
	}
}

func driverConfig() CallConfig {
	return mConfig(true)
}

func driverEngine(t *testing.T, cfg CallConfig) *CallEngine {
	t.Helper()
	e, err := NewCallEngine(cfg, NewSequentialTxIDs())
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func driverGroupRelay(transactionID uint32, ip string, port uint16) *signaling.GroupCallRelay {
	return &signaling.GroupCallRelay{
		TransactionID:   u32p(transactionID),
		SelfPID:         u32p(1),
		UUID:            "relay",
		ParticipantUUID: "participant",
		WarpMITagLen:    u32p(4),
		Key:             []byte("relay-key"),
		Tokens:          [][]byte{{0x47}},
		AuthTokens:      [][]byte{{0x57}},
		Endpoints: []signaling.GroupCallRelayEndpoint{{
			RelayID:   1,
			RelayName: "relay-1",
			IPv4:      strp(ip),
			Port:      u16p(port),
		}},
	}
}

func driverGroupUpdate(transactionID uint32, ip string, port uint16) *signaling.GroupCallUpdate {
	self := lid("111111111111111")
	device := signaling.NewGroupCallDevice(self)
	device.PID = u32p(1)
	participant := signaling.NewGroupCallParticipant(self.ToNonAD(), []signaling.GroupCallDevice{device})
	participant.State = strp("connected")
	return &signaling.GroupCallUpdate{
		CallID:         "00abcdef0123456789abcdef01234567",
		CallCreator:    self,
		TransactionID:  transactionID,
		Media:          "audio",
		ConnectedLimit: 32,
		Joinable:       true,
		AVUpgradable:   true,
		Participants:   []signaling.GroupCallParticipant{participant},
		Relay:          driverGroupRelay(transactionID, ip, port),
	}
}

func driverGroupEngine(t *testing.T) *CallEngine {
	t.Helper()
	update := driverGroupUpdate(7, "203.0.113.7", 3478)
	cfg, err := CallConfigForGroup(signaling.CallDirectionOutgoing, update.CallID, "111111111111111@lid", "111111111111111@lid", update.Relay)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Audio = AudioConfigMLOWPCM
	e := driverEngine(t, cfg)
	if err := e.ConfigureGroup(GroupEngineConfig{CallCreator: update.CallCreator, SelfJID: update.CallCreator, InitialUpdate: *update}); err != nil {
		t.Fatal(err)
	}
	return e
}

func runBounded(t *testing.T, timeout time.Duration, drive func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		drive()
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatal("the drive loop never ended")
	}
}

type observedDrive struct {
	idle   chan struct{}
	resume chan struct{}
	done   chan MediaCloseReason
}

func startObservedDrive(rt Runtime, transport relay.Transport, events <-chan relay.TransportEvent, channels CallChannels, eng *CallEngine, now func() stats.Millis) *observedDrive {
	d := &observedDrive{idle: make(chan struct{}), resume: make(chan struct{}), done: make(chan MediaCloseReason, 1)}
	go func() {
		d.done <- runCallObserved(context.Background(), rt, transport, events, channels, eng, now, driverTestWallclockMs, func() {
			d.idle <- struct{}{}
			<-d.resume
		})
	}()
	return d
}

func (d *observedDrive) waitIdle(t *testing.T) {
	t.Helper()
	select {
	case <-d.idle:
	case reason := <-d.done:
		t.Fatalf("the drive ended early: %v", reason)
	case <-time.After(30 * time.Second):
		t.Fatal("the drive never went idle")
	}
}

func (d *observedDrive) proceed() {
	d.resume <- struct{}{}
}

func (d *observedDrive) finish(t *testing.T) MediaCloseReason {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		select {
		case <-d.idle:
			d.resume <- struct{}{}
		case reason := <-d.done:
			return reason
		case <-deadline:
			t.Fatal("the drive never ended")
		}
	}
}

func isH264(packet []byte) bool {
	header, ok := media.ParseRTPHeader(packet)
	return ok && header.PayloadType == media.RTPPayloadTypeH264
}
