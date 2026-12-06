package transport

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/w3nder/whatsmeow-voip/relay"
)

const (
	webClientPortGrace       = 1500 * time.Millisecond
	webClientPortGraceCutoff = 8 * time.Second
)

type RelayMediaChannelFactory struct {
	addr   netip.AddrPort
	dialer DatagramDialer
	logger *slog.Logger
}

var _ relay.TransportFactory = (*RelayMediaChannelFactory)(nil)

func NewRelayMediaChannelFactory(addr netip.AddrPort) *RelayMediaChannelFactory {
	return &RelayMediaChannelFactory{addr: addr}
}

func (f *RelayMediaChannelFactory) WithDialer(dialer DatagramDialer) *RelayMediaChannelFactory {
	f.dialer = dialer
	return f
}

func (f *RelayMediaChannelFactory) WithLogger(logger *slog.Logger) *RelayMediaChannelFactory {
	f.logger = logger
	return f
}

func dialCandidates(advertised netip.AddrPort) []netip.AddrPort {
	out := []netip.AddrPort{advertised}
	if advertised.Port() != relay.WebClientRelayPort {
		out = append(out, netip.AddrPortFrom(advertised.Addr(), relay.WebClientRelayPort))
	}
	return out
}

type PortChoice uint8

const (
	PortOnlyCandidate PortChoice = iota
	PortWebClientFirst
	PortBothAnsweredPreferredWebClient
	PortAdvertisedFailed
	PortWebClientFailed
	PortGraceExpired
	PortCutoffReached
)

func (p PortChoice) Reason() string {
	switch p {
	case PortOnlyCandidate:
		return "the only port dialled"
	case PortWebClientFirst:
		return "the web-client port answered first"
	case PortBothAnsweredPreferredWebClient:
		return "both ports answered; preferred the web-client port"
	case PortAdvertisedFailed:
		return "the advertised port failed"
	case PortWebClientFailed:
		return "the web-client port failed; kept the advertised port"
	case PortGraceExpired:
		return "the web-client port did not answer within the grace; kept the advertised port"
	case PortCutoffReached:
		return "the web-client port had not answered by the grace cutoff; kept the advertised port"
	}
	return "unknown"
}

func connectedMessage(kept, advertised netip.AddrPort, choice PortChoice) string {
	return "voip: relay media connected on " + kept.String() + " (advertised " + advertised.String() + "): " + choice.Reason()
}

type outcome[T any] struct {
	value T
	err   error
}

func preferWebClientPort[T any](ctx context.Context, advertised, webClient <-chan outcome[T], discard func(T)) (T, PortChoice, error) {
	var zero T
	started := time.Now()
	var a outcome[T]
	select {
	case a = <-advertised:
	default:
		select {
		case <-ctx.Done():
			return zero, 0, context.Cause(ctx)
		case a = <-advertised:
		case w := <-webClient:
			select {
			case a = <-advertised:
				return settleAdvertised(ctx, started, a, outcomeChan(w), discard)
			default:
			}
			if w.err == nil {
				return w.value, PortWebClientFirst, nil
			}
			select {
			case a := <-advertised:
				if a.err != nil {
					return zero, 0, &NativeRelayError{Kind: ErrBothFailed, Err: a.err, Other: w.err}
				}
				return a.value, PortWebClientFailed, nil
			case <-ctx.Done():
				return zero, 0, context.Cause(ctx)
			}
		}
	}
	return settleAdvertised(ctx, started, a, webClient, discard)
}

func outcomeChan[T any](o outcome[T]) <-chan outcome[T] {
	c := make(chan outcome[T], 1)
	c <- o
	return c
}

func settleAdvertised[T any](ctx context.Context, started time.Time, a outcome[T], webClient <-chan outcome[T], discard func(T)) (T, PortChoice, error) {
	var zero T
	if a.err != nil {
		select {
		case w := <-webClient:
			if w.err != nil {
				return zero, 0, &NativeRelayError{Kind: ErrBothFailed, Err: w.err, Other: a.err}
			}
			return w.value, PortAdvertisedFailed, nil
		case <-ctx.Done():
			return zero, 0, context.Cause(ctx)
		}
	}
	left := webClientPortGraceCutoff - time.Since(started)
	if left <= 0 {
		return a.value, PortCutoffReached, nil
	}
	timer := time.NewTimer(min(webClientPortGrace, left))
	defer timer.Stop()
	select {
	case w := <-webClient:
		if w.err != nil {
			return a.value, PortWebClientFailed, nil
		}
		discard(a.value)
		return w.value, PortBothAnsweredPreferredWebClient, nil
	case <-timer.C:
		if left < webClientPortGrace {
			return a.value, PortCutoffReached, nil
		}
		return a.value, PortGraceExpired, nil
	case <-ctx.Done():
		discard(a.value)
		return zero, 0, context.Cause(ctx)
	}
}

type dialedRelay struct {
	addr    netip.AddrPort
	channel *RelayMediaChannel
	events  <-chan relay.TransportEvent
}

var errConnectTimeout = errors.New("relay connect timeout")

func (f *RelayMediaChannelFactory) Connect(ctx context.Context) (relay.Transport, <-chan relay.TransportEvent, error) {
	won, err := f.connect(ctx)
	if err != nil {
		return nil, nil, relay.AdapterError(err)
	}
	return won.channel, won.events, nil
}

func (f *RelayMediaChannelFactory) connect(ctx context.Context) (dialedRelay, error) {
	dialed := dialCandidates(f.addr)
	tried := make([]string, len(dialed))
	for i, addr := range dialed {
		tried[i] = addr.String()
	}
	triedList := strings.Join(tried, ", ")

	raceCtx, cancel := context.WithTimeoutCause(ctx, relayConnectTimeout, errConnectTimeout)
	defer cancel()
	var wg sync.WaitGroup
	results := make([]chan outcome[dialedRelay], len(dialed))
	for i, addr := range dialed {
		results[i] = make(chan outcome[dialedRelay], 1)
		wg.Add(1)
		go func(addr netip.AddrPort, out chan<- outcome[dialedRelay]) {
			defer wg.Done()
			channel, events, err := connectRelayMediaVia(raceCtx, addr, f.dialer, f.logger)
			if err != nil {
				out <- outcome[dialedRelay]{err: &NativeRelayError{Kind: ErrCandidate, Addr: addr, Err: err}}
				return
			}
			out <- outcome[dialedRelay]{value: dialedRelay{addr: addr, channel: channel, events: events}}
		}(addr, results[i])
	}
	discard := func(d dialedRelay) {
		d.channel.abort()
	}

	var won dialedRelay
	var choice PortChoice
	var err error
	if len(results) == 2 {
		won, choice, err = preferWebClientPort(raceCtx, results[0], results[1], discard)
	} else {
		won, choice, err = onlyCandidate(raceCtx, results[0])
	}
	timedOut := err != nil && errors.Is(context.Cause(raceCtx), errConnectTimeout)
	cancel()
	wg.Wait()
	for _, r := range results {
		select {
		case o := <-r:
			if o.err == nil && o.value.channel != won.channel {
				discard(o.value)
			}
		default:
		}
	}
	if err != nil {
		if timedOut {
			return dialedRelay{}, &NativeRelayError{Kind: ErrTimeout, Tried: triedList}
		}
		if ctx.Err() != nil {
			return dialedRelay{}, err
		}
		return dialedRelay{}, &NativeRelayError{Kind: ErrAllCandidatesFailed, Err: err, Tried: triedList}
	}
	if f.logger != nil {
		f.logger.Debug(connectedMessage(won.addr, f.addr, choice))
	}
	return won, nil
}

func onlyCandidate[T any](ctx context.Context, result <-chan outcome[T]) (T, PortChoice, error) {
	var zero T
	select {
	case got := <-result:
		if got.err != nil {
			return zero, 0, got.err
		}
		return got.value, PortOnlyCandidate, nil
	case <-ctx.Done():
		return zero, 0, context.Cause(ctx)
	}
}
