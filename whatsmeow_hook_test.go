package voip

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

type hookLog struct {
	mu    sync.Mutex
	warns []string
}

func (l *hookLog) Warnf(msg string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.warns = append(l.warns, fmt.Sprintf(msg, args...))
}

func (l *hookLog) Errorf(string, ...any)   {}
func (l *hookLog) Infof(string, ...any)    {}
func (l *hookLog) Debugf(string, ...any)   {}
func (l *hookLog) Sub(string) waLog.Logger { return l }

func (l *hookLog) genericAcks() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	count := 0
	for _, warn := range l.warns {
		if strings.HasPrefix(warn, "Failed to send acknowledgement for call") {
			count++
		}
	}
	return count
}

type hookProbe struct {
	wa     *whatsmeow.Client
	log    *hookLog
	mu     sync.Mutex
	events []any
}

func newHookProbe() *hookProbe {
	probe := &hookProbe{log: &hookLog{}}
	probe.wa = whatsmeow.NewClient(&store.Device{}, probe.log)
	probe.wa.SynchronousAck = true
	probe.wa.AddEventHandler(func(evt any) {
		probe.mu.Lock()
		defer probe.mu.Unlock()
		probe.events = append(probe.events, evt)
	})
	return probe
}

func (p *hookProbe) dispatched() []any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.events)
}

func (p *hookProbe) serveCall(t *testing.T, node *waBinary.Node) {
	t.Helper()
	handlers, err := whatsmeowNodeHandlers(p.wa)
	if err != nil {
		t.Fatal(err)
	}
	handler := handlers.MapIndex(reflect.ValueOf("call"))
	handler.Convert(nodeHandlerType).Interface().(func(context.Context, *waBinary.Node))(context.Background(), node)
}

func (p *hookProbe) handlerKeys(t *testing.T) []string {
	t.Helper()
	handlers, err := whatsmeowNodeHandlers(p.wa)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, key := range handlers.MapKeys() {
		keys = append(keys, key.String())
	}
	slices.Sort(keys)
	return keys
}

func hookCorpus() map[string]*waBinary.Node {
	lid := types.NewJID("111111111111111", types.HiddenUserServer)
	pn := types.NewJID("12025550112", types.DefaultUserServer)
	device := types.NewADJID("111111111111111", 0, 3)
	device.Server = types.HiddenUserServer
	group := types.NewJID("120363000000000000", types.GroupServer)
	stanza := func(children ...waBinary.Node) *waBinary.Node {
		return &waBinary.Node{
			Tag:     "call",
			Attrs:   waBinary.Attrs{"from": device, "id": "HOOK-STANZA", "t": "1766847151", "platform": "android", "version": "2.25.1.1"},
			Content: children,
		}
	}
	action := func(tag string, extra waBinary.Attrs, children ...waBinary.Node) waBinary.Node {
		attrs := waBinary.Attrs{"call-id": "HOOK-CALL-" + tag, "call-creator": lid}
		for key, value := range extra {
			attrs[key] = value
		}
		return waBinary.Node{Tag: tag, Attrs: attrs, Content: children}
	}
	pnOffer := action("offer", waBinary.Attrs{"caller_lid": lid})
	pnOffer.Attrs["call-creator"] = pn
	noAttrs := stanza(action("accept", nil))
	delete(noAttrs.Attrs, "platform")
	delete(noAttrs.Attrs, "version")
	return map[string]*waBinary.Node{
		"offer":         stanza(action("offer", waBinary.Attrs{"caller_pn": pn, "group-jid": group}, waBinary.Node{Tag: "audio", Attrs: waBinary.Attrs{"enc": "opus", "rate": "16000"}})),
		"offer pn":      stanza(pnOffer),
		"offer_notice":  stanza(action("offer_notice", waBinary.Attrs{"media": "audio", "type": "group"})),
		"relaylatency":  stanza(action("relaylatency", nil, waBinary.Node{Tag: "te", Attrs: waBinary.Attrs{"latency": "33554440"}, Content: []byte{1, 2, 3, 4, 5, 6}})),
		"accept":        stanza(action("accept", nil)),
		"accept bare":   noAttrs,
		"preaccept":     stanza(action("preaccept", nil)),
		"transport":     stanza(action("transport", nil)),
		"reject":        stanza(action("reject", nil)),
		"terminate":     stanza(action("terminate", waBinary.Attrs{"reason": "timeout"})),
		"unknown":       stanza(action("future_call_action", nil)),
		"mute_v2":       stanza(action("mute_v2", waBinary.Attrs{"mute-state": "1"})),
		"video":         stanza(action("video", waBinary.Attrs{"state": "1"})),
		"group_update":  stanza(action("group_update", nil, waBinary.Node{Tag: "group_info"})),
		"enc_rekey":     stanza(action("enc_rekey", nil, waBinary.Node{Tag: "enc", Content: []byte{9, 9}})),
		"waiting_room":  stanza(action("waiting_room_update", nil)),
		"user_action":   stanza(action("user_action", nil, waBinary.Node{Tag: "raise_hand"})),
		"screen_share":  stanza(action("screen_share", waBinary.Attrs{"state": "on"})),
		"multi-child":   stanza(action("offer", nil), action("relaylatency", nil)),
		"no child":      stanza(),
		"no timestamp":  {Tag: "call", Attrs: waBinary.Attrs{"from": device, "id": "HOOK-STANZA"}, Content: []waBinary.Node{action("terminate", nil)}},
		"string attrs":  {Tag: "call", Attrs: waBinary.Attrs{"from": device.String(), "id": "HOOK-STANZA", "t": "x"}, Content: []waBinary.Node{action("reject", nil)}},
		"no call attrs": stanza(waBinary.Node{Tag: "terminate"}),
	}
}

func TestWhatsmeowCallEventMatchesWhatsmeowOnTheWholeCorpus(t *testing.T) {
	for name, node := range hookCorpus() {
		reference := newHookProbe()
		reference.wa.DangerousInternals().HandleCallEvent(context.Background(), node)
		want := reference.dispatched()
		if len(want) != 1 {
			t.Fatalf("%s: whatsmeow dispatched %d events", name, len(want))
		}
		if got := whatsmeowCallEvent(node); !reflect.DeepEqual(got, want[0]) {
			t.Fatalf("%s: built %#v, whatsmeow %#v", name, got, want[0])
		}
		if reference.log.genericAcks() != 1 {
			t.Fatalf("%s: whatsmeow acks every call node once", name)
		}
	}
}

func TestCallHookEmitsExactlyTheWhatsmeowEvents(t *testing.T) {
	for _, owned := range []bool{true, false} {
		for name, node := range hookCorpus() {
			reference := newHookProbe()
			reference.wa.DangerousInternals().HandleCallEvent(context.Background(), node)
			probe := newHookProbe()
			var handled []*waBinary.Node
			if err := InstallCallHook(probe.wa, func(_ context.Context, raw *waBinary.Node) bool {
				handled = append(handled, raw)
				return owned
			}); err != nil {
				t.Fatal(err)
			}
			probe.serveCall(t, node)
			if len(handled) != 1 || handled[0] != node {
				t.Fatalf("%s: the library must receive the raw node once", name)
			}
			if got, want := probe.dispatched(), reference.dispatched(); !reflect.DeepEqual(got, want) {
				t.Fatalf("%s owned=%v: got %#v, want %#v", name, owned, got, want)
			}
			wantAcks := 1
			if owned {
				wantAcks = 0
			}
			if got := probe.log.genericAcks(); got != wantAcks {
				t.Fatalf("%s owned=%v: generic acks = %d", name, owned, got)
			}
		}
	}
}

func TestLibraryOwnedCallNodesSkipTheGenericAck(t *testing.T) {
	probe := newHookProbe()
	if _, err := NewWhatsmeowClient(probe.wa, WhatsmeowOptions{DisableABPropsFetch: true}); err != nil {
		t.Fatal(err)
	}
	corpus := hookCorpus()
	for _, tc := range []struct {
		name string
		acks int
	}{
		{"screen_share", 0},
		{"user_action", 0},
		{"waiting_room", 0},
		{"mute_v2", 1},
		{"unknown", 1},
	} {
		before := probe.log.genericAcks()
		reference := newHookProbe()
		reference.wa.DangerousInternals().HandleCallEvent(context.Background(), corpus[tc.name])
		eventsBefore := len(probe.dispatched())
		probe.serveCall(t, corpus[tc.name])
		if got := probe.log.genericAcks() - before; got != tc.acks {
			t.Fatalf("%s: generic acks = %d, want %d", tc.name, got, tc.acks)
		}
		if got := probe.dispatched()[eventsBefore:]; !reflect.DeepEqual(got, reference.dispatched()) {
			t.Fatalf("%s: events %#v", tc.name, got)
		}
	}
}

func TestCallHookLeavesAckRoutingToTheResponseWaiters(t *testing.T) {
	probe := newHookProbe()
	keys := probe.handlerKeys(t)
	client, err := NewWhatsmeowClient(probe.wa, WhatsmeowOptions{DisableABPropsFetch: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := probe.handlerKeys(t); !slices.Equal(got, keys) || slices.Contains(got, "ack") {
		t.Fatalf("handlers = %v, want %v", got, keys)
	}
	host := client.host.(*WhatsmeowHost)
	waiting, err := host.WatchAck("HOOK-CALL-ACK")
	if err != nil {
		t.Fatal(err)
	}
	ack := &waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"id": "HOOK-CALL-ACK", "class": "call", "type": "offer"}}
	if !probe.wa.DangerousInternals().ReceiveResponse(context.Background(), ack) {
		t.Fatal("call acks reach their waiter on the read path")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if got, err := waiting.Wait(ctx); err != nil || got != ack {
		t.Fatalf("ack = %v, %v", got, err)
	}
	if probe.wa.DangerousInternals().ReceiveResponse(context.Background(), &waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"id": "HOOK-OTHER", "class": "message"}}) {
		t.Fatal("unrelated acks are left to whatsmeow")
	}
}

func TestInstallCallHookChainsAnEarlierHook(t *testing.T) {
	probe := newHookProbe()
	var order []string
	if err := InstallCallHook(probe.wa, func(context.Context, *waBinary.Node) bool {
		order = append(order, "first")
		return false
	}); err != nil {
		t.Fatal(err)
	}
	if err := InstallCallHook(probe.wa, func(context.Context, *waBinary.Node) bool {
		order = append(order, "second")
		return false
	}); err != nil {
		t.Fatal(err)
	}
	probe.serveCall(t, hookCorpus()["reject"])
	if !slices.Equal(order, []string{"second", "first"}) || len(probe.dispatched()) != 1 || probe.log.genericAcks() != 1 {
		t.Fatalf("order %v events %d acks %d", order, len(probe.dispatched()), probe.log.genericAcks())
	}
}
