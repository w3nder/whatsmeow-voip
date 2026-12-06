package engine

import (
	"bytes"
	"context"
	"net/netip"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/relay"
)

type recordingTransport struct {
	relay.NoReconnect
	mu   sync.Mutex
	sent [][]byte
}

func (r *recordingTransport) Send(_ context.Context, data []byte) error {
	r.mu.Lock()
	r.sent = append(r.sent, bytes.Clone(data))
	r.mu.Unlock()
	return nil
}

func (r *recordingTransport) Disconnect(context.Context) {}

type redialingTransport struct {
	mu      sync.Mutex
	sent    [][]byte
	inbound chan relay.TransportEvent
}

func (r *redialingTransport) Send(_ context.Context, data []byte) error {
	r.mu.Lock()
	r.sent = append(r.sent, bytes.Clone(data))
	r.mu.Unlock()
	return nil
}

func (r *redialingTransport) Disconnect(context.Context) {}

func (r *redialingTransport) Reconnect(context.Context, netip.AddrPort) (relay.Transport, <-chan relay.TransportEvent, error) {
	ch := make(chan relay.TransportEvent, 16)
	return &redialingTransport{inbound: ch}, ch, nil
}

func mediaEvent() relay.TransportEvent {
	return relay.PacketEvent([]byte{0x90, 0x78, 0x01, 0x02})
}

func feed(events ...relay.TransportEvent) chan relay.TransportEvent {
	ch := make(chan relay.TransportEvent, 64)
	for _, ev := range events {
		ch <- ev
	}
	return ch
}

func drain(out <-chan relay.TransportEvent) []relay.TransportEvent {
	var seen []relay.TransportEvent
	for ev := range out {
		seen = append(seen, ev)
	}
	return seen
}

func TestATappedCallSurvivesARelayMigrationAndStaysTapped(t *testing.T) {
	tap := &InMemoryTap{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tapped := NewTappedTransportWithRuntime(&redialingTransport{}, tap, ctx)
	endpoint := netip.MustParseAddrPort("203.0.113.7:3478")
	replacement, _, err := tapped.Reconnect(ctx, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if err := replacement.Send(ctx, []byte{1, 2}); err != nil {
		t.Fatal(err)
	}
	captured := tap.Captured()
	if len(captured) != 1 || captured[0].Dir != PacketOutbound || !bytes.Equal(captured[0].Data, []byte{1, 2}) {
		t.Fatalf("%v", captured)
	}
	if _, _, err := replacement.Reconnect(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
}

func TestARuntimelessTappedTransportRefusesToReconnect(t *testing.T) {
	tapped := NewTappedTransport(&redialingTransport{}, &InMemoryTap{})
	if _, _, err := tapped.Reconnect(context.Background(), netip.MustParseAddrPort("203.0.113.7:3478")); err == nil {
		t.Fatal("expected error")
	}
}

func TestTappedTransportRecordsOutboundThenDelegates(t *testing.T) {
	inner := &recordingTransport{}
	tap := &InMemoryTap{}
	tapped := NewTappedTransport(inner, tap)
	ctx := context.Background()
	if tapped.Send(ctx, []byte{1, 2}) != nil || tapped.Send(ctx, []byte{3}) != nil {
		t.Fatal("send")
	}
	want := []CapturedPacket{{PacketOutbound, []byte{1, 2}}, {PacketOutbound, []byte{3}}}
	got := tap.Captured()
	if len(got) != 2 || got[0].Dir != want[0].Dir || !bytes.Equal(got[0].Data, want[0].Data) || !bytes.Equal(got[1].Data, want[1].Data) {
		t.Fatalf("%v", got)
	}
	if len(inner.sent) != 2 {
		t.Fatal("delegation")
	}
}

func TestTapForwardRecordsInboundAndForwardsEveryEvent(t *testing.T) {
	in := feed(
		relay.PacketEvent([]byte{0xaa}),
		relay.ConnectedEvent(),
		relay.PacketEvent([]byte{0xbb, 0xcc}),
		relay.DisconnectedEvent(relay.DisconnectReason{Kind: relay.DisconnectClosed}),
	)
	close(in)
	out := make(chan relay.TransportEvent, 64)
	tap := &InMemoryTap{}
	tapForward(context.Background(), in, out, tap)
	captured := tap.Captured()
	if len(captured) != 2 || captured[0].Dir != PacketInbound || !bytes.Equal(captured[0].Data, []byte{0xaa}) || !bytes.Equal(captured[1].Data, []byte{0xbb, 0xcc}) {
		t.Fatalf("%v", captured)
	}
	forwarded := drain(out)
	if len(forwarded) != 4 || forwarded[1].Kind != relay.EventConnected || forwarded[3].Kind != relay.EventDisconnected {
		t.Fatalf("%v", forwarded)
	}
}

func TestTapForwardPreservesSTUNButDropsMediaUnderBackpressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := feed(
			relay.PacketEvent([]byte{0x90, 0x78, 0x01, 0x02}),
			relay.PacketEvent([]byte{0x90, 0x78, 0x03, 0x04}),
			relay.PacketEvent([]byte{0x00, 0x01, 0x05, 0x06}),
		)
		close(in)
		out := make(chan relay.TransportEvent, 1)
		tap := &InMemoryTap{}
		go tapForward(t.Context(), in, out, tap)
		synctest.Wait()
		a := <-out
		b := <-out
		if a.Kind != relay.EventPacketReceived || a.Packet[0] != 0x90 {
			t.Fatalf("first %v", a)
		}
		if b.Kind != relay.EventPacketReceived || media.ClassifyRelayPacket(b.Packet) != media.RelayPacketStun {
			t.Fatalf("second %v", b)
		}
		drain(out)
		if len(tap.Captured()) != 3 {
			t.Fatal("the tap records every packet")
		}
	})
}

func TestTapForwardReportsTheMediaItDroppedAsInboundDropped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := feed(mediaEvent(), mediaEvent(), mediaEvent(), mediaEvent())
		out := make(chan relay.TransportEvent, 2)
		go tapForward(t.Context(), in, out, &InMemoryTap{})
		synctest.Wait()
		seen := []relay.TransportEvent{<-out, <-out}
		in <- mediaEvent()
		close(in)
		seen = append(seen, drain(out)...)
		var reported uint32
		for _, ev := range seen {
			if ev.Kind == relay.EventInboundDropped {
				reported += ev.Dropped
			}
		}
		if reported != 2 {
			t.Fatalf("reported %d in %v", reported, seen)
		}
	})
}

func TestTapForwardNeverDropsTheDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := feed(mediaEvent(), mediaEvent(), relay.DisconnectedEvent(relay.DisconnectReason{Kind: relay.DisconnectClosed}))
		close(in)
		out := make(chan relay.TransportEvent, 1)
		go tapForward(t.Context(), in, out, &InMemoryTap{})
		synctest.Wait()
		seen := drain(out)
		report, disconnect := -1, -1
		for i, ev := range seen {
			if ev.Kind == relay.EventInboundDropped && report < 0 {
				report = i
			}
			if ev.Kind == relay.EventDisconnected {
				disconnect = i
			}
		}
		if disconnect != len(seen)-1 || disconnect < 0 {
			t.Fatalf("the disconnect must arrive last: %v", seen)
		}
		if report < 0 || report > disconnect {
			t.Fatalf("the drop report has to precede the disconnect: %v", seen)
		}
	})
}

func TestTapForwardFlushesItsLastDropsWhenTheRelayJustStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := feed(mediaEvent(), mediaEvent(), mediaEvent())
		close(in)
		out := make(chan relay.TransportEvent, 1)
		go tapForward(t.Context(), in, out, &InMemoryTap{})
		synctest.Wait()
		found := false
		for _, ev := range drain(out) {
			if ev.Kind == relay.EventInboundDropped && ev.Dropped > 0 {
				found = true
			}
		}
		if !found {
			t.Fatal("the media dropped before the relay stopped has to be reported")
		}
	})
}

func TestTapForwardFlushesItsDropReportUnderSustainedBackpressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := feed(mediaEvent(), mediaEvent())
		out := make(chan relay.TransportEvent, 1)
		go tapForward(t.Context(), in, out, &InMemoryTap{})
		synctest.Wait()
		seen := []relay.TransportEvent{<-out}
		in <- mediaEvent()
		close(in)
		seen = append(seen, drain(out)...)
		found := false
		for _, ev := range seen {
			if ev.Kind == relay.EventInboundDropped && ev.Dropped == 1 {
				found = true
			}
		}
		if !found {
			t.Fatalf("the drop report must reach the driver: %v", seen)
		}
	})
}

func TestTappedFactoryTapsBothDirections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tap := &InMemoryTap{}
		factory := NewTappedFactory(factoryFunc(func(context.Context) (relay.Transport, <-chan relay.TransportEvent, error) {
			in := feed(relay.PacketEvent([]byte{7}))
			close(in)
			return &recordingTransport{}, in, nil
		}), tap, t.Context())
		transport, rx, err := factory.Connect(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := transport.Send(t.Context(), []byte{9}); err != nil {
			t.Fatal(err)
		}
		if got := drain(rx); len(got) != 1 {
			t.Fatalf("%v", got)
		}
		if len(tap.Captured()) != 2 {
			t.Fatal("both directions")
		}
	})
}

type factoryFunc func(context.Context) (relay.Transport, <-chan relay.TransportEvent, error)

func (f factoryFunc) Connect(ctx context.Context) (relay.Transport, <-chan relay.TransportEvent, error) {
	return f(ctx)
}
