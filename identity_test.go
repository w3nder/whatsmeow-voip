package voip

import (
	"context"
	"sync"
	"testing"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

const (
	identityLID      = "100000000000001"
	identityOtherLID = "100000000000002"
	identityPN       = "15550000001"
)

func identityOffer(from, creator types.JID, pn *types.JID, username *string, offline bool) *waBinary.Node {
	attrs := waBinary.Attrs{"call-id": "CALL-IDENTITY-TEST", "call-creator": creator}
	if pn != nil {
		attrs["caller_pn"] = *pn
	}
	if username != nil {
		attrs["username"] = *username
	}
	stanza := waBinary.Attrs{"from": from, "id": "STANZA-IDENTITY-TEST", "t": "1766847151"}
	if offline {
		stanza["offline"] = "1"
	}
	return &waBinary.Node{Tag: "call", Attrs: stanza, Content: []waBinary.Node{{Tag: "offer", Attrs: attrs}}}
}

func identityTerminate(id string, extra waBinary.Attrs) *waBinary.Node {
	attrs := waBinary.Attrs{"call-id": "CALL-IDENTITY-TEST", "call-creator": lidJID(identityLID, 0), "reason": "timeout"}
	for key, value := range extra {
		attrs[key] = value
	}
	return &waBinary.Node{
		Tag:     "call",
		Attrs:   waBinary.Attrs{"from": lidJID(identityLID, 0), "id": id, "t": "1766847152"},
		Content: []waBinary.Node{{Tag: "terminate", Attrs: attrs}},
	}
}

type identityClient struct {
	client *Client
	host   *fakeHost
	mu     sync.Mutex
	events []any
	check  func(evt any)
}

func newIdentityClient() *identityClient {
	ic := &identityClient{host: newFakeHost()}
	ic.client = NewClient(ic.host, ClientOptions{
		Dispatch: func(evt any) {
			ic.mu.Lock()
			check := ic.check
			ic.events = append(ic.events, evt)
			ic.mu.Unlock()
			if check != nil {
				check(evt)
			}
		},
		SendAck: func(context.Context, *waBinary.Node) error { return nil },
	})
	return ic
}

func (ic *identityClient) deliver(t *testing.T, node *waBinary.Node) []any {
	t.Helper()
	ic.mu.Lock()
	start := len(ic.events)
	ic.mu.Unlock()
	if ic.client.HandleCallStanza(context.Background(), node) {
		t.Fatal("identity learning must not suppress the router ACK")
	}
	ic.mu.Lock()
	defer ic.mu.Unlock()
	return append([]any(nil), ic.events[start:]...)
}

func (ic *identityClient) eventCount() int {
	ic.mu.Lock()
	defer ic.mu.Unlock()
	return len(ic.events)
}

func assertLearnedOnce(t *testing.T, h *fakeHost, lid, pn string, offline bool) {
	t.Helper()
	learned := h.learnedIdentities()
	if len(learned) == 0 {
		t.Fatal("caller_pn must seed the incoming peer's LID")
	}
	got := learned[len(learned)-1]
	if got.lid.User != lid || got.pn.User != pn || got.offline != offline {
		t.Fatalf("learned %+v", got)
	}
}

func identityPNJID(device uint16) *types.JID {
	jid := pnJID(identityPN, device)
	return &jid
}

func TestOfferLearnsDeviceJIDsWithoutPriorMessage(t *testing.T) {
	ic := newIdentityClient()
	events := ic.deliver(t, identityOffer(lidJID(identityLID, 2), lidJID(identityLID, 0), identityPNJID(3), nil, false))
	if len(events) != 1 {
		t.Fatalf("events = %d", len(events))
	}
	if _, ok := events[0].(*signaling.IncomingCall); !ok {
		t.Fatalf("event = %T", events[0])
	}
	assertLearnedOnce(t, ic.host, identityLID, identityPN, false)
	if got := ic.host.learnedIdentities()[0]; got.hasUsrname {
		t.Fatal("no username was offered")
	}
}

func TestOfferMapsFromInsteadOfADifferentCallCreator(t *testing.T) {
	ic := newIdentityClient()
	ic.deliver(t, identityOffer(lidJID(identityLID, 0), lidJID(identityOtherLID, 0), identityPNJID(0), nil, true))
	assertLearnedOnce(t, ic.host, identityLID, identityPN, true)
	for _, learned := range ic.host.learnedIdentities() {
		if learned.lid.User == identityOtherLID {
			t.Fatal("the call creator must not be mapped")
		}
	}
}

func TestOfflineOfferLearnsWithoutRingingAndLiveReplayPersists(t *testing.T) {
	ic := newIdentityClient()
	events := ic.deliver(t, identityOffer(lidJID(identityLID, 0), lidJID(identityLID, 0), identityPNJID(0), nil, true))
	if len(events) != 1 {
		t.Fatalf("events = %d", len(events))
	}
	if _, ok := events[0].(*signaling.MissedCall); !ok {
		t.Fatalf("event = %T", events[0])
	}
	assertLearnedOnce(t, ic.host, identityLID, identityPN, true)
	ic.deliver(t, identityOffer(lidJID(identityLID, 0), lidJID(identityLID, 0), identityPNJID(0), nil, false))
	assertLearnedOnce(t, ic.host, identityLID, identityPN, false)
}

func TestOfferAcceptsHostedIdentityFamilies(t *testing.T) {
	ic := newIdentityClient()
	from := types.NewJID(identityLID, types.HostedLIDServer)
	from.Device = 99
	pn := types.NewJID(identityPN, types.HostedServer)
	pn.Device = 99
	ic.deliver(t, identityOffer(from, lidJID(identityLID, 0), &pn, nil, true))
	assertLearnedOnce(t, ic.host, identityLID, identityPN, true)
}

func TestOfferIgnoresMissingOrNonPhoneIdentityAndNonLIDSender(t *testing.T) {
	otherLID := lidJID(identityOtherLID, 0)
	group := types.NewJID("100-200", types.GroupServer)
	pn := pnJID(identityPN, 0)
	for _, tc := range []struct {
		from types.JID
		pn   *types.JID
	}{
		{lidJID(identityLID, 0), nil},
		{lidJID(identityLID, 0), &otherLID},
		{lidJID(identityLID, 0), &group},
		{pn, &pn},
		{types.NewJID("GROUP-CALL", signaling.CallServer), &pn},
	} {
		ic := newIdentityClient()
		events := ic.deliver(t, identityOffer(tc.from, lidJID(identityLID, 0), tc.pn, nil, true))
		if len(events) != 1 {
			t.Fatalf("%v/%v: events = %d", tc.from, tc.pn, len(events))
		}
		if learned := ic.host.learnedIdentities(); len(learned) != 0 {
			t.Fatalf("%v/%v: learned %+v", tc.from, tc.pn, learned)
		}
	}
}

func TestOfferReportsUsernamePresenceForThePrivacyGate(t *testing.T) {
	sample := "sample_user"
	empty := ""
	for _, tc := range []struct {
		username *string
		want     bool
	}{
		{&sample, true},
		{&empty, false},
		{nil, false},
	} {
		ic := newIdentityClient()
		events := ic.deliver(t, identityOffer(lidJID(identityLID, 0), lidJID(identityLID, 0), identityPNJID(0), tc.username, true))
		if len(events) != 1 {
			t.Fatal("privacy gating must not drop the call event")
		}
		learned := ic.host.learnedIdentities()
		if len(learned) != 1 || learned[0].hasUsrname != tc.want {
			t.Fatalf("username %v: learned %+v", tc.username, learned)
		}
	}
}

func TestTerminateCancelsAnOfferWaitingOnIdentity(t *testing.T) {
	ic := newIdentityClient()
	gate := newTestGate()
	ic.host.learnGate = gate
	done := make(chan bool, 1)
	go func() {
		done <- ic.client.HandleCallStanza(context.Background(), identityOffer(lidJID(identityLID, 0), lidJID(identityLID, 0), identityPNJID(0), nil, false))
	}()
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("identity learning never started")
	}
	if n := ic.client.PendingCallOffers().Len(); n != 1 {
		t.Fatalf("pending offers = %d", n)
	}
	before := ic.eventCount()
	ic.deliver(t, identityTerminate("STANZA-IDENTITY-TERMINATE", nil))
	if ic.eventCount() == before {
		t.Fatal("terminate must reach subscribers")
	}
	after := ic.eventCount()
	gate.release <- struct{}{}
	if cancelled := <-done; cancelled {
		t.Fatal("offer cancelled the generic ack")
	}
	if ic.eventCount() != after {
		t.Fatal("terminated offer must not ring after identity learning resumes")
	}
	if n := ic.client.PendingCallOffers().Len(); n != 0 {
		t.Fatalf("pending offers = %d", n)
	}
}

func TestNonOfferDoesNotLearnAnUnmodeledCallerPN(t *testing.T) {
	ic := newIdentityClient()
	node := identityTerminate("STANZA-NON-OFFER", waBinary.Attrs{"call-id": "CALL-NON-OFFER", "caller_pn": pnJID(identityPN, 0)})
	ic.deliver(t, node)
	if learned := ic.host.learnedIdentities(); len(learned) != 0 {
		t.Fatalf("learned %+v", learned)
	}
}

func TestIdentityIsAvailableInsideTheCallEventCallback(t *testing.T) {
	for _, offline := range []bool{true, false} {
		ic := newIdentityClient()
		checked := false
		ic.check = func(evt any) {
			switch evt.(type) {
			case *signaling.MissedCall, *signaling.IncomingCall:
				checked = true
				learned := ic.host.learnedIdentities()
				if len(learned) != 1 || learned[0].pn.User != identityPN {
					t.Errorf("call identity must be visible before event dispatch: %+v", learned)
				}
			}
		}
		events := ic.deliver(t, identityOffer(lidJID(identityLID, 0), lidJID(identityLID, 0), identityPNJID(0), nil, offline))
		if len(events) != 1 || !checked {
			t.Fatalf("offline=%v: events %v", offline, events)
		}
	}
}
