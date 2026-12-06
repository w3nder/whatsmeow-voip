package transport

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/transport/internal/sctp"
)

type proxyError struct {
	err error
}

func (e proxyError) Error() string { return "proxy connection failed" }

func (e proxyError) Unwrap() error { return e.err }

func TestDialerFailurePreservesNestedDiagnosticsAndSource(t *testing.T) {
	err := dialerFailure(relay.AdapterError(proxyError{err: errors.New("route refused")}))
	if got := err.Error(); got != "datagram dialer: proxy connection failed: route refused" {
		t.Fatalf("got %q", got)
	}
	if errors.Unwrap(err) == nil {
		t.Fatal("the source must be kept")
	}
}

func TestDialCandidatesAddsTheWebClientPort(t *testing.T) {
	advertised := netip.MustParseAddrPort("57.144.43.57:3478")
	want := []netip.AddrPort{advertised, netip.MustParseAddrPort("57.144.43.57:3480")}
	if got := dialCandidates(advertised); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestDialCandidatesDoesNotDuplicateTheWebClientPort(t *testing.T) {
	advertised := netip.MustParseAddrPort("170.78.54.98:3480")
	if got := dialCandidates(advertised); !reflect.DeepEqual(got, []netip.AddrPort{advertised}) {
		t.Fatalf("got %v", got)
	}
}

func dialAfter(ms int, value string, err error) <-chan outcome[string] {
	out := make(chan outcome[string], 1)
	go func() {
		time.Sleep(time.Duration(ms) * time.Millisecond)
		out <- outcome[string]{value: value, err: err}
	}()
	return out
}

func race(advertised, webClient <-chan outcome[string]) (string, PortChoice, error) {
	return preferWebClientPort(context.Background(), advertised, webClient, func(string) {})
}

func expectKept(t *testing.T, value string, choice PortChoice, err error, wantValue string, wantChoice PortChoice) {
	t.Helper()
	if err != nil {
		t.Fatalf("a relay: %v", err)
	}
	if value != wantValue || choice != wantChoice {
		t.Fatalf("got (%q, %v), want (%q, %v)", value, choice, wantValue, wantChoice)
	}
}

func TestARelayServingBothPortsIsKeptOnTheWebClientPort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v, c, err := race(dialAfter(80, "advertised", nil), dialAfter(140, "web client", nil))
		expectKept(t, v, c, err, "web client", PortBothAnsweredPreferredWebClient)
	})
}

func TestTheLogSaysBothPortsAnsweredWhenTheWebClientPortWasPreferred(t *testing.T) {
	advertised := netip.MustParseAddrPort("57.144.43.57:3478")
	kept := netip.MustParseAddrPort("57.144.43.57:3480")
	line := connectedMessage(kept, advertised, PortBothAnsweredPreferredWebClient)
	if line != "voip: relay media connected on 57.144.43.57:3480 (advertised 57.144.43.57:3478): both ports answered; preferred the web-client port" {
		t.Fatalf("got %q", line)
	}
	if strings.Contains(line, "NOT serve") {
		t.Fatal(line)
	}
	line = connectedMessage(kept, advertised, PortAdvertisedFailed)
	if !strings.HasSuffix(line, "the advertised port failed") {
		t.Fatal(line)
	}
}

func TestTheAdvertisedPortIsKeptWhenTheWebClientPortDoesNotAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v, c, err := race(dialAfter(80, "advertised", nil), dialAfter(60_000, "web client", nil))
		expectKept(t, v, c, err, "advertised", PortGraceExpired)
		v, c, err = race(dialAfter(80, "advertised", nil), dialAfter(200, "", handshakeError("refused")))
		expectKept(t, v, c, err, "advertised", PortWebClientFailed)
		time.Sleep(time.Minute)
	})
}

func TestEitherPortAloneIsEnoughAndBothFailingNamesBoth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v, c, err := race(dialAfter(10, "", handshakeError("advertised: timed out")), dialAfter(300, "web client", nil))
		expectKept(t, v, c, err, "web client", PortAdvertisedFailed)
		v, c, err = race(dialAfter(90, "advertised", nil), dialAfter(10, "web client", nil))
		expectKept(t, v, c, err, "web client", PortWebClientFirst)
		_, _, err = race(dialAfter(10, "", handshakeError("advertised: refused")), dialAfter(20, "", handshakeError("web client: refused")))
		if err == nil {
			t.Fatal("no relay")
		}
		if msg := err.Error(); !strings.Contains(msg, "advertised") || !strings.Contains(msg, "web client") {
			t.Fatal(msg)
		}
		time.Sleep(time.Second)
	})
}

func TestTheInboundTallyCountsEachKindBeforeDecryption(t *testing.T) {
	tally := newInboundTally(netip.AddrPort{})
	rtp := make([]byte, 12)
	rtp[0], rtp[1] = 0x80, 0x78
	rtcp := make([]byte, 8)
	rtcp[0], rtcp[1] = 0x81, 0xc9
	tally.count([]byte{0x00, 0x01, 0x00, 0x00})
	tally.count(rtp)
	tally.count(rtp)
	tally.count(rtcp)
	tally.count([]byte{0x80})
	if got := [4]uint64{tally.stun, tally.rtp, tally.rtcp, tally.other}; got != [4]uint64{1, 2, 1, 1} {
		t.Fatalf("got %v", got)
	}
}

func TestTheInboundTallyUnwrapsGroupMediaBeforeClassifying(t *testing.T) {
	tally := newInboundTally(netip.AddrPort{})
	for _, f := range []struct {
		format    byte
		headerLen int
	}{{2, 8}, {4, 12}, {7, 18}} {
		for _, pt := range []byte{120, 201} {
			packet := make([]byte, f.headerLen+12)
			packet[0] = 0x09
			packet[1] = f.format
			packet[f.headerLen] = 0x80
			packet[f.headerLen+1] = pt
			tally.count(packet)
		}
	}
	if got := [4]uint64{tally.stun, tally.rtp, tally.rtcp, tally.other}; got != [4]uint64{0, 3, 3, 0} {
		t.Fatalf("got %v", got)
	}
}

func TestTheInboundTallyCountsMalformedGroupEnvelopesAsOther(t *testing.T) {
	tally := newInboundTally(netip.AddrPort{})
	for _, packet := range [][]byte{
		{0x09},
		{0x09, 3},
		{0x09, 2, 0, 0, 0, 0, 0, 0},
		{0x09, 4, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x80, 120},
		{0x09, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
	} {
		tally.count(packet)
	}
	if got := [4]uint64{tally.stun, tally.rtp, tally.rtcp, tally.other}; got != [4]uint64{0, 0, 0, 5} {
		t.Fatalf("got %v", got)
	}
}

func TestTheInboundTallyLogLine(t *testing.T) {
	tally := newInboundTally(netip.MustParseAddrPort("1.2.3.4:3480"))
	tally.count([]byte{0x00, 0x01, 0x00, 0x00})
	want := "voip: relay channel on 1.2.3.4:3480 received 0 RTP, 0 RTCP, 1 STUN and 0 other packets before decryption"
	if got := tally.message(); got != want {
		t.Fatalf("got %q", got)
	}
}

func withTimeout[T any](d time.Duration, f func() T) (T, bool) {
	done := make(chan T, 1)
	go func() { done <- f() }()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case v := <-done:
		return v, true
	case <-timer.C:
		var zero T
		return zero, false
	}
}

type raced struct {
	value  string
	choice PortChoice
	err    error
}

func TestALateAnswerIsReturnedInsideTheReconnectDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		r, ok := withTimeout(10*time.Second, func() raced {
			ctx, cancel := context.WithTimeout(context.Background(), relayConnectTimeout)
			defer cancel()
			v, c, err := preferWebClientPort(ctx, dialAfter(9_000, "advertised", nil), dialAfter(60_000, "web client", nil), func(string) {})
			return raced{v, c, err}
		})
		if !ok {
			t.Fatal("inside the reconnect deadline")
		}
		expectKept(t, r.value, r.choice, r.err, "advertised", PortCutoffReached)
		if el := time.Since(started); el != 9*time.Second {
			t.Fatalf("kept at once, took %v", el)
		}
		time.Sleep(time.Minute)
	})
}

func TestALateAnswerIsReturnedInsideTheConnectDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), relayConnectTimeout)
		defer cancel()
		v, c, err := preferWebClientPort(ctx, dialAfter(11_000, "advertised", nil), dialAfter(60_000, "web client", nil), func(string) {})
		expectKept(t, v, c, err, "advertised", PortCutoffReached)
		time.Sleep(time.Minute)
	})
}

func TestTheGraceIsCutShortAtTheCutoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		v, c, err := race(dialAfter(7_500, "advertised", nil), dialAfter(60_000, "web client", nil))
		expectKept(t, v, c, err, "advertised", PortCutoffReached)
		if el := time.Since(started); el != webClientPortGraceCutoff {
			t.Fatalf("took %v", el)
		}
		v, c, err = race(dialAfter(7_500, "advertised", nil), dialAfter(7_900, "web client", nil))
		expectKept(t, v, c, err, "web client", PortBothAnsweredPreferredWebClient)
		time.Sleep(time.Minute)
	})
}

func TestMediaChannelTypeMeansUnorderedAndNeverRetransmit(t *testing.T) {
	unordered, reliability := reliabilityParams(mediaChannelType)
	if !unordered {
		t.Fatal("real-time RTP must not ride an ordered stream")
	}
	if reliability != sctp.ReliabilityRexmit {
		t.Fatalf("got %v", reliability)
	}
	if mediaMaxRetransmits != 0 {
		t.Fatal("a retransmitted media packet arrives too late to play and blocks the ones behind it")
	}
}

func TestDeliverMapsPacketsToEvents(t *testing.T) {
	events := make(chan relay.TransportEvent, 16)
	var dropped uint32
	if !deliver(context.Background(), events, []byte{1, 2, 3}, &dropped) {
		t.Fatal("deliver")
	}
	if !deliver(context.Background(), events, []byte{4, 5}, &dropped) {
		t.Fatal("deliver")
	}
	first := <-events
	if first.Kind != relay.EventPacketReceived || !reflect.DeepEqual(first.Packet, []byte{1, 2, 3}) {
		t.Fatalf("expected first packet, got %+v", first)
	}
	second := <-events
	if second.Kind != relay.EventPacketReceived || !reflect.DeepEqual(second.Packet, []byte{4, 5}) {
		t.Fatalf("expected second packet, got %+v", second)
	}
}

func TestTheLastDropBurstSurvivesTheDisconnect(t *testing.T) {
	events := make(chan relay.TransportEvent, 16)
	open := make(chan error, 1)
	finish(context.Background(), events, open, true, 7, relay.DisconnectReason{Kind: relay.DisconnectClosed})
	close(events)
	var got []relay.TransportEvent
	for e := range events {
		got = append(got, e)
	}
	if len(got) == 0 || got[0].Kind != relay.EventInboundDropped || got[0].Dropped != 7 {
		t.Fatalf("the pending count goes out ahead of the disconnect, got %+v", got)
	}
	if got[len(got)-1].Kind != relay.EventDisconnected {
		t.Fatalf("and the disconnect is still the last thing said, got %+v", got)
	}
}

func TestAnUnannouncedFailureReachesTheConnectCaller(t *testing.T) {
	events := make(chan relay.TransportEvent, 16)
	open := make(chan error, 1)
	finish(context.Background(), events, open, false, 3, relay.DisconnectReason{Kind: relay.DisconnectReadError, Message: "dtls handshake: boom"})
	if len(events) != 0 {
		t.Fatal("no event before the channel was announced")
	}
	if err := <-open; err == nil || err.Error() != "read error: dtls handshake: boom" {
		t.Fatalf("got %v", err)
	}
}

func TestAPendingDropReportReachesTheCallUnderSustainedBackpressure(t *testing.T) {
	events := make(chan relay.TransportEvent, 1)
	var dropped uint32
	ctx := context.Background()
	if !deliver(ctx, events, []byte{0x90, 0x78, 1, 2}, &dropped) {
		t.Fatal("deliver")
	}
	if !deliver(ctx, events, []byte{0x90, 0x78, 3, 4}, &dropped) {
		t.Fatal("deliver")
	}
	if dropped != 1 {
		t.Fatalf("the discarded media is pending a report, got %d", dropped)
	}
	<-events
	if !deliver(ctx, events, []byte{0x90, 0x78, 5, 6}, &dropped) {
		t.Fatal("deliver")
	}
	ev := <-events
	if ev.Kind != relay.EventInboundDropped || ev.Dropped != 1 {
		t.Fatalf("expected the drop report, got %+v", ev)
	}
	if dropped != 1 {
		t.Fatalf("the media displaced by the report is itself counted, got %d", dropped)
	}
}

func TestDeliverReportsAClosedReceiver(t *testing.T) {
	events := make(chan relay.TransportEvent, 16)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var dropped uint32
	if deliver(ctx, events, []byte{1}, &dropped) {
		t.Fatal("a closed event receiver must stop the driver")
	}
}

func TestDeliverBoundsHowLongStunCanHoldTheDriver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		events := make(chan relay.TransportEvent, 1)
		var dropped uint32
		if !deliver(context.Background(), events, []byte{0x90, 0x78, 1, 2}, &dropped) {
			t.Fatal("deliver")
		}
		held := time.Now()
		kept, ok := withTimeout(relayStunHold*50, func() bool {
			var d uint32
			return deliver(context.Background(), events, []byte{0x00, 0x01, 5, 6}, &d)
		})
		if !ok {
			t.Fatal("the STUN hold must give up, or the driver's timers never run again")
		}
		if !kept {
			t.Fatal("a STUN packet that cannot be delivered is dropped, not a reason to stop the driver")
		}
		if time.Since(held) < relayStunHold {
			t.Fatal("the STUN must be held for the bound before being given up on")
		}
	})
}

func TestDeliverPreservesStunButDropsMediaUnderBackpressure(t *testing.T) {
	events := make(chan relay.TransportEvent, 1)
	done := make(chan bool, 1)
	go func() {
		var dropped uint32
		ok := deliver(context.Background(), events, []byte{0x90, 0x78, 1, 2}, &dropped)
		ok = deliver(context.Background(), events, []byte{0x90, 0x78, 3, 4}, &dropped) && ok
		ok = deliver(context.Background(), events, []byte{0x00, 0x01, 5, 6}, &dropped) && ok
		done <- ok
	}()
	for len(events) == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(10 * time.Millisecond)
	first := <-events
	if first.Kind != relay.EventPacketReceived || first.Packet[0] != 0x90 {
		t.Fatalf("first delivered event is the media that filled the channel, got %+v", first)
	}
	second := <-events
	if second.Kind != relay.EventPacketReceived || media.ClassifyRelayPacket(second.Packet) != media.RelayPacketStun {
		t.Fatalf("the STUN must be preserved while the media behind the first was dropped, got %+v", second)
	}
	if !<-done {
		t.Fatal("deliver failed")
	}
}

func TestADroppedMediaPacketIsCountedAndReportedOnTheNextDelivery(t *testing.T) {
	events := make(chan relay.TransportEvent, 4)
	var dropped uint32
	ctx := context.Background()
	for n := byte(0); n < 4; n++ {
		if !deliver(ctx, events, []byte{0x90, 0x78, n}, &dropped) {
			t.Fatal("deliver")
		}
	}
	if dropped != 0 {
		t.Fatal("nothing was dropped while there was room")
	}
	for n := byte(0); n < 2; n++ {
		if !deliver(ctx, events, []byte{0x90, 0x78, 100 + n}, &dropped) {
			t.Fatal("deliver")
		}
	}
	if dropped != 2 {
		t.Fatalf("both media packets were discarded and counted, got %d", dropped)
	}
	<-events
	<-events
	if !deliver(ctx, events, []byte{0x90, 0x78, 9}, &dropped) {
		t.Fatal("deliver")
	}
	if dropped != 0 {
		t.Fatal("the count was handed over, not kept")
	}
	reported := uint32(0)
	for len(events) > 0 {
		if e := <-events; e.Kind == relay.EventInboundDropped {
			reported = e.Dropped
			break
		}
	}
	if reported != 2 {
		t.Fatalf("the drop must reach the call, got %d", reported)
	}
}
