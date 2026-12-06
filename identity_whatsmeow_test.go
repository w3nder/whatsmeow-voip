package voip

import (
	"context"
	"sync"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

type whatsmeowIdentityClient struct {
	peer   *signalPeer
	client *Client
	mu     sync.Mutex
	events []any
	check  func(evt any)
}

func newWhatsmeowIdentityClient(fetch bool) *whatsmeowIdentityClient {
	wic := &whatsmeowIdentityClient{peer: newSignalPeer(lidJID("100000000000009", 1), 9)}
	wic.peer.host.SetABPropsFetch(fetch)
	wic.peer.wa.AddEventHandler(func(evt any) {
		wic.mu.Lock()
		check := wic.check
		wic.events = append(wic.events, evt)
		wic.mu.Unlock()
		if check != nil {
			check(evt)
		}
	})
	wic.client = NewClient(wic.peer.host, ClientOptions{})
	return wic
}

func (wic *whatsmeowIdentityClient) deliver(t *testing.T, node *waBinary.Node) []any {
	t.Helper()
	wic.mu.Lock()
	start := len(wic.events)
	wic.mu.Unlock()
	if wic.client.HandleCallStanza(context.Background(), node) {
		t.Fatal("identity learning must not suppress the router ACK")
	}
	wic.mu.Lock()
	defer wic.mu.Unlock()
	return append([]any(nil), wic.events[start:]...)
}

func (wic *whatsmeowIdentityClient) applyPrivacy(display, privacy bool) {
	value := func(enabled bool) string {
		if enabled {
			return "1"
		}
		return "0"
	}
	cache := wic.peer.host.ABProps()
	cache.ApplyForGeneration(cache.Generation(), ABPropsResponse{Props: []ABPropValue{
		{Code: ABPropUsernameContactDisplay.Code, Value: value(display)},
		{Code: ABPropEnableCallingPhoneNumberPrivacy.Code, Value: value(privacy)},
	}})
}

func (wic *whatsmeowIdentityClient) pnForLID(t *testing.T, lid string) types.JID {
	t.Helper()
	pn, err := wic.peer.wa.Store.LIDs.GetPNForLID(context.Background(), types.NewJID(lid, types.HiddenUserServer))
	if err != nil {
		t.Fatal(err)
	}
	return pn
}

func (wic *whatsmeowIdentityClient) lidForPN(t *testing.T, pn string) types.JID {
	t.Helper()
	lid, err := wic.peer.wa.Store.LIDs.GetLIDForPN(context.Background(), types.NewJID(pn, types.DefaultUserServer))
	if err != nil {
		t.Fatal(err)
	}
	return lid
}

func assertStoreLearned(t *testing.T, wic *whatsmeowIdentityClient, lid, pn string) {
	t.Helper()
	if got := wic.pnForLID(t, lid); got.User != pn {
		t.Fatalf("caller_pn must seed the incoming peer's LID: %v", got)
	}
	if got := wic.lidForPN(t, pn); got.User != lid {
		t.Fatalf("the phone number must resolve to the learned LID: %v", got)
	}
}

func assertStorePersisted(t *testing.T, wic *whatsmeowIdentityClient, lid, pn string) {
	t.Helper()
	for _, migration := range wic.peer.mem.migrated() {
		if migration[0] == types.NewJID(pn, types.DefaultUserServer) && migration[1] == types.NewJID(lid, types.HiddenUserServer) {
			return
		}
	}
	t.Fatalf("online call mapping must persist and migrate the PN-keyed Signal state: %v", wic.peer.mem.migrated())
}

func TestOfferLearnsDeviceJidsAndPersistsWithoutPriorMessage(t *testing.T) {
	wic := newWhatsmeowIdentityClient(true)
	events := wic.deliver(t, identityOffer(lidJID(identityLID, 2), lidJID(identityLID, 0), identityPNJID(3), nil, false))
	if len(events) != 1 {
		t.Fatalf("events = %d", len(events))
	}
	if _, ok := events[0].(*signaling.IncomingCall); !ok {
		t.Fatalf("event = %T", events[0])
	}
	assertStoreLearned(t, wic, identityLID, identityPN)
	assertStorePersisted(t, wic, identityLID, identityPN)

	ic := newIdentityClient()
	ic.deliver(t, identityOffer(lidJID(identityLID, 2), lidJID(identityLID, 0), identityPNJID(3), nil, false))
	assertLearnedOnce(t, ic.host, identityLID, identityPN, false)
	if got := ic.host.learnedIdentities()[0]; got.hasUsrname {
		t.Fatal("no username was offered")
	}
}

func TestOfflineOfferKeepsCacheOnlySemanticsUntilLiveReplay(t *testing.T) {
	wic := newWhatsmeowIdentityClient(true)
	events := wic.deliver(t, identityOffer(lidJID(identityLID, 0), lidJID(identityLID, 0), identityPNJID(0), nil, true))
	if len(events) != 1 {
		t.Fatalf("events = %d", len(events))
	}
	if _, ok := events[0].(*signaling.MissedCall); !ok {
		t.Fatalf("event = %T", events[0])
	}
	assertStoreLearned(t, wic, identityLID, identityPN)
	if migrated := wic.peer.mem.migrated(); len(migrated) != 0 {
		t.Fatalf("offline replay must not run the durable migration: %v", migrated)
	}
	wic.deliver(t, identityOffer(lidJID(identityLID, 0), lidJID(identityLID, 0), identityPNJID(0), nil, false))
	assertStorePersisted(t, wic, identityLID, identityPN)
}

func TestOfferPreservesAKnownConflictingMapping(t *testing.T) {
	wic := newWhatsmeowIdentityClient(true)
	const knownPN = "15550000002"
	if err := wic.peer.wa.Store.LIDs.PutLIDMapping(context.Background(), types.NewJID(identityLID, types.HiddenUserServer), types.NewJID(knownPN, types.DefaultUserServer)); err != nil {
		t.Fatal(err)
	}
	wic.deliver(t, identityOffer(lidJID(identityLID, 0), lidJID(identityLID, 0), identityPNJID(0), nil, true))
	if got := wic.pnForLID(t, identityLID); got.User != knownPN {
		t.Fatalf("known mapping replaced by %v", got)
	}
	if got := wic.lidForPN(t, identityPN); !got.IsEmpty() {
		t.Fatalf("the conflicting phone number must not be mapped: %v", got)
	}
	if got := wic.lidForPN(t, knownPN); got.User != identityLID {
		t.Fatalf("the known reverse mapping must stay: %v", got)
	}
}

func TestOfferRespectsUsernamePrivacyFlagsFromServerProps(t *testing.T) {
	sample := "sample_user"
	empty := ""
	for _, tc := range []struct {
		display, privacy bool
		username         *string
		shouldLearn      bool
	}{
		{true, true, &sample, false},
		{false, false, &sample, true},
		{true, true, &empty, true},
		{true, true, nil, true},
		{false, true, &sample, true},
		{true, false, &sample, true},
	} {
		wic := newWhatsmeowIdentityClient(true)
		wic.applyPrivacy(tc.display, tc.privacy)
		events := wic.deliver(t, identityOffer(lidJID(identityLID, 0), lidJID(identityLID, 0), identityPNJID(0), tc.username, true))
		if len(events) != 1 {
			t.Fatal("privacy gating must not drop the call event")
		}
		if learned := !wic.pnForLID(t, identityLID).IsEmpty(); learned != tc.shouldLearn {
			t.Fatalf("display=%v privacy=%v username=%v: learned=%v", tc.display, tc.privacy, tc.username, learned)
		}
	}

	wic := newWhatsmeowIdentityClient(true)
	wic.deliver(t, identityOffer(lidJID(identityLID, 0), lidJID(identityLID, 0), identityPNJID(0), &sample, true))
	if wic.peer.host.ABProps().Snapshot().IsSeeded() {
		t.Fatal("this case models queued offers arriving before the initial props fetch")
	}
	if !wic.pnForLID(t, identityLID).IsEmpty() {
		t.Fatal("an unknown privacy gate must not expose the offered phone number")
	}

	wic = newWhatsmeowIdentityClient(false)
	wic.deliver(t, identityOffer(lidJID(identityLID, 0), lidJID(identityLID, 0), identityPNJID(0), &sample, true))
	if wic.peer.host.ABProps().Snapshot().IsSeeded() {
		t.Fatal("a disabled fetch never seeds the cache")
	}
	assertStoreLearned(t, wic, identityLID, identityPN)
}

func TestReconnectAndDisabledFetchRespectCachedPrivacy(t *testing.T) {
	user := "user"
	offer := func() *waBinary.Node {
		return identityOffer(lidJID(identityLID, 0), lidJID(identityLID, 0), identityPNJID(0), &user, true)
	}
	wic := newWhatsmeowIdentityClient(true)
	wic.applyPrivacy(true, true)
	wic.peer.host.SetABPropsFetch(false)
	wic.deliver(t, offer())
	if !wic.pnForLID(t, identityLID).IsEmpty() {
		t.Fatal("a disabled fetch keeps the cached privacy values")
	}

	wic.peer.host.SetABPropsFetch(true)
	wic.applyPrivacy(false, false)
	cache := wic.peer.host.ABProps()
	generation := cache.BeginGeneration()
	privacy := cache.Snapshot()
	if !privacy.IsSeeded() || privacy.AppliedInGeneration() || privacy.IsEnabled(ABPropEnableCallingPhoneNumberPrivacy) {
		t.Fatalf("reconnected snapshot seeded=%v applied=%v", privacy.IsSeeded(), privacy.AppliedInGeneration())
	}
	wic.deliver(t, offer())
	if !wic.pnForLID(t, identityLID).IsEmpty() {
		t.Fatal("a new connection fails closed until its props apply")
	}
	if !cache.ApplyForGeneration(generation, ABPropsResponse{DeltaUpdate: true}) {
		t.Fatal("the current generation must accept its delta")
	}
	wic.deliver(t, offer())
	assertStoreLearned(t, wic, identityLID, identityPN)
}

func TestSessionMigrationFinishesBeforeOfferEventDispatch(t *testing.T) {
	wic := newWhatsmeowIdentityClient(true)
	pnAddress := pnJID(identityPN, 0).SignalAddress().String()
	lidAddress := lidJID(identityLID, 0).SignalAddress().String()
	if err := wic.peer.mem.PutSession(context.Background(), pnAddress, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	checked := false
	wic.check = func(evt any) {
		if _, ok := evt.(*signaling.IncomingCall); !ok {
			return
		}
		checked = true
		if has, _ := wic.peer.mem.HasSession(context.Background(), pnAddress); has {
			t.Error("PN session must be migrated before dispatch")
		}
		if has, _ := wic.peer.mem.HasSession(context.Background(), lidAddress); !has {
			t.Error("LID session must be ready before dispatch")
		}
	}
	events := wic.deliver(t, identityOffer(lidJID(identityLID, 0), lidJID(identityLID, 0), identityPNJID(0), nil, false))
	if len(events) == 0 || !checked {
		t.Fatalf("events %v", events)
	}
	if _, ok := events[0].(*signaling.IncomingCall); !ok {
		t.Fatalf("event = %T", events[0])
	}
}
