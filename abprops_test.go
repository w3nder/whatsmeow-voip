package voip

import (
	"context"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

func propsResult(attrs waBinary.Attrs, props ...[2]string) *waBinary.Node {
	children := make([]waBinary.Node, 0, len(props)+1)
	children = append(children, waBinary.Node{Tag: "prop", Attrs: waBinary.Attrs{"event_code": "5138", "sampling_weight": "-1"}})
	for _, prop := range props {
		children = append(children, waBinary.Node{Tag: "prop", Attrs: waBinary.Attrs{"config_code": prop[0], "config_value": prop[1]}})
	}
	return &waBinary.Node{Tag: "iq", Attrs: waBinary.Attrs{"type": "result"}, Content: []waBinary.Node{{Tag: "props", Attrs: attrs, Content: children}}}
}

func TestABPropsQueryMatchesTheWebWireShape(t *testing.T) {
	full := BuildABPropsQuery("")
	if full.Namespace != "abt" || full.Type != "get" || full.To != types.ServerJID {
		t.Fatalf("query %+v", full)
	}
	props := full.Content.([]waBinary.Node)
	if len(props) != 1 || props[0].Tag != "props" || props[0].Attrs["protocol"] != "1" || len(props[0].Attrs) != 1 {
		t.Fatalf("full props %+v", props)
	}
	delta := BuildABPropsQuery("HASH").Content.([]waBinary.Node)[0]
	if delta.Attrs["hash"] != "HASH" || delta.Attrs["protocol"] != "1" {
		t.Fatalf("delta props %+v", delta.Attrs)
	}
}

func TestABPropsResponseKeepsOnlyWatchedExperimentProps(t *testing.T) {
	response, err := ParseABPropsResponse(propsResult(waBinary.Attrs{"protocol": "1", "hash": "H1", "delta_update": "false"},
		[2]string{"4746", "0"}, [2]string{"17731", "1"}, [2]string{"99999", "1"}, [2]string{"0", "1"}, [2]string{"bad", "1"}))
	if err != nil {
		t.Fatal(err)
	}
	if response.Hash != "H1" || response.DeltaUpdate || len(response.Props) != 2 {
		t.Fatalf("response %+v", response)
	}
	if _, err := ParseABPropsResponse(&waBinary.Node{Tag: "iq"}); err != ErrABPropsMissingProps {
		t.Fatalf("err = %v", err)
	}
}

func TestABPropsCacheGenerationsDeltasAndDefaults(t *testing.T) {
	cache := NewABPropsCache()
	snapshot := cache.Snapshot()
	if snapshot.IsSeeded() || snapshot.AppliedInGeneration() {
		t.Fatal("a fresh cache is neither seeded nor applied")
	}
	if !snapshot.IsEnabled(ABPropUsernameContactDisplay) || snapshot.IsEnabled(ABPropEnableCallingPhoneNumberPrivacy) {
		t.Fatal("absent props fall back to the registry defaults")
	}
	first := cache.BeginGeneration()
	if !cache.ApplyForGeneration(first, ABPropsResponse{Hash: "H1", Props: []ABPropValue{{Code: 4746, Value: "enabled"}, {Code: 17731, Value: "TRUE"}}}) {
		t.Fatal("current generation must apply")
	}
	snapshot = cache.Snapshot()
	if !snapshot.IsSeeded() || !snapshot.AppliedInGeneration() || !snapshot.IsEnabled(ABPropEnableCallingPhoneNumberPrivacy) {
		t.Fatal("full response seeds and applies")
	}
	if hash, ok := cache.deltaHash(); !ok || hash != "H1" {
		t.Fatalf("delta hash %q %v", hash, ok)
	}
	second := cache.BeginGeneration()
	snapshot = cache.Snapshot()
	if snapshot.AppliedInGeneration() || !snapshot.IsSeeded() || !snapshot.IsEnabled(ABPropEnableCallingPhoneNumberPrivacy) {
		t.Fatal("a new generation keeps values but is not applied")
	}
	if cache.ApplyForGeneration(first, ABPropsResponse{Props: []ABPropValue{{Code: 17731, Value: "0"}}}) {
		t.Fatal("a stale generation must be discarded")
	}
	if !cache.ApplyForGeneration(second, ABPropsResponse{DeltaUpdate: true, Props: []ABPropValue{{Code: 17731, Value: "0"}}}) {
		t.Fatal("delta applies")
	}
	snapshot = cache.Snapshot()
	if !snapshot.IsEnabled(ABPropUsernameContactDisplay) || snapshot.IsEnabled(ABPropEnableCallingPhoneNumberPrivacy) || !snapshot.AppliedInGeneration() {
		t.Fatal("delta merges without clearing")
	}
	if hash, _ := cache.deltaHash(); hash != "H1" {
		t.Fatalf("a response without hash keeps the previous one, got %q", hash)
	}
	third := cache.BeginGeneration()
	cache.ApplyForGeneration(third, ABPropsResponse{Props: []ABPropValue{{Code: 17731, Value: "1"}}})
	if !cache.Snapshot().IsEnabled(ABPropUsernameContactDisplay) {
		t.Fatal("a full response clears omitted values back to their defaults")
	}
}

func TestLearnIdentityAppliesTheUsernamePrivacyGate(t *testing.T) {
	ctx := context.Background()
	lid := types.JID{User: "100000000000001", Server: types.HiddenUserServer}
	pn := types.JID{User: "5511999999999", Server: types.DefaultUserServer}
	learned := func(peer *signalPeer) bool {
		got, _ := peer.mem.GetPNForLID(ctx, lid)
		return got == pn
	}
	cases := []struct {
		name     string
		fetch    bool
		apply    bool
		display  string
		privacy  string
		username bool
		want     bool
	}{
		{name: "no username always learns", fetch: true, username: false, want: true},
		{name: "fetch enabled but not applied hides", fetch: true, username: true, want: false},
		{name: "fetch disabled uses defaults", fetch: false, username: true, want: true},
		{name: "both gates enabled hides", fetch: true, apply: true, display: "1", privacy: "1", username: true, want: false},
		{name: "privacy gate off learns", fetch: true, apply: true, display: "1", privacy: "0", username: true, want: true},
		{name: "display gate off learns", fetch: true, apply: true, display: "0", privacy: "1", username: true, want: true},
		{name: "display default with privacy on hides", fetch: true, apply: true, privacy: "true", username: true, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			peer := newSignalPeer(types.JID{User: "900000000000009", Server: types.HiddenUserServer, Device: 1}, 9)
			peer.host.SetABPropsFetch(tc.fetch)
			generation := peer.host.ABProps().BeginGeneration()
			if tc.apply {
				var props []ABPropValue
				if tc.display != "" {
					props = append(props, ABPropValue{Code: ABPropUsernameContactDisplay.Code, Value: tc.display})
				}
				if tc.privacy != "" {
					props = append(props, ABPropValue{Code: ABPropEnableCallingPhoneNumberPrivacy.Code, Value: tc.privacy})
				}
				peer.host.ABProps().ApplyForGeneration(generation, ABPropsResponse{Props: props})
			}
			if err := peer.host.LearnIdentity(ctx, lid, pn, false, tc.username); err != nil {
				t.Fatal(err)
			}
			if learned(peer) != tc.want {
				t.Fatalf("learned = %v, want %v", !tc.want, tc.want)
			}
		})
	}
}

func TestConnectionEventsStartAnUnappliedGeneration(t *testing.T) {
	peer := newSignalPeer(types.JID{User: "900000000000009", Server: types.HiddenUserServer, Device: 1}, 9)
	peer.host.SetABPropsFetch(false)
	cache := peer.host.ABProps()
	generation := cache.BeginGeneration()
	cache.ApplyForGeneration(generation, ABPropsResponse{})
	peer.host.handleConnectionEvent(&events.Connected{})
	if cache.Snapshot().AppliedInGeneration() || cache.Generation() != generation+1 {
		t.Fatal("connected starts a new generation")
	}
	cache.ApplyForGeneration(cache.Generation(), ABPropsResponse{})
	peer.host.handleConnectionEvent(&events.Disconnected{})
	if cache.Snapshot().AppliedInGeneration() || cache.Generation() != generation+2 {
		t.Fatal("disconnected retires the generation")
	}
}

func TestConnectionTeardownEventsAbortEveryCall(t *testing.T) {
	for _, evt := range []any{
		&events.Disconnected{}, &events.LoggedOut{}, &events.StreamReplaced{}, &events.StreamError{},
		&events.CATRefreshError{}, &events.ConnectFailure{}, &events.TemporaryBan{}, &events.ClientOutdated{},
	} {
		_, host := newWhatsmeowTestHost()
		registry := host.CallState().Registry()
		generation := registry.Insert(signaling.NewOutgoingCallSession("TEARDOWN", lidJID("200000000000002", 0), lidJID("100000000000001", 0)))
		epoch := host.CallState().Epoch()
		host.handleConnectionEvent(evt)
		if registry.IsCurrent("TEARDOWN", generation) {
			t.Fatalf("%T must end every call", evt)
		}
		if host.CallState().Epoch() != epoch+1 {
			t.Fatalf("%T must advance the connection epoch", evt)
		}
	}
	_, host := newWhatsmeowTestHost()
	host.SetABPropsFetch(false)
	registry := host.CallState().Registry()
	generation := registry.Insert(signaling.NewOutgoingCallSession("KEEP", lidJID("200000000000002", 0), lidJID("100000000000001", 0)))
	host.handleConnectionEvent(&events.Connected{})
	if !registry.IsCurrent("KEEP", generation) {
		t.Fatal("a connect must not end calls admitted on the new connection")
	}
}
