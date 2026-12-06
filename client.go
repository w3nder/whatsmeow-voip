package voip

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/relay"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/transport"
)

const (
	CallServiceRequestTimeout                  = 10 * time.Second
	RelayProviderTimeout                       = 15 * time.Second
	WaitingRoomHeartbeatInterval               = 10 * time.Second
	WaitingRoomHeartbeatMaxConsecutiveFailures = 3
	MaxPendingCallLinkTransitions              = 32
	MaxPendingCallLinkTransitionBytes          = 1024 * 1024
	MaxPendingCallLinkSaturationFingerprints   = 32
)

type GroupEpochFanout interface {
	Generation() (uint64, bool)
	Commit(apply func(epoch []byte) error) error
}

type GroupEpochFanouter interface {
	FanoutGroupEpoch(ctx context.Context, update *signaling.GroupCallUpdate) (GroupEpochFanout, error)
}

type ClientOptions struct {
	Dispatch func(evt any)
	SendAck  func(ctx context.Context, node *waBinary.Node) error
	Fanout   GroupEpochFanouter
	Now      func() time.Time
}

type Client struct {
	host              DirectCallHost
	dispatch          func(evt any)
	sendAck           func(ctx context.Context, node *waBinary.Node) error
	fanoutMu          sync.RWMutex
	fanout            GroupEpochFanouter
	now               func() time.Time
	pendingCallOffers *PendingOffers
	callLinkMu        sync.Mutex
	callLinks         pendingCallLinkJoins
	callLinkJoinLane  *engine.TransitionLock
	relayMu           sync.Mutex
	relayProvider     relay.TransportProvider
	relayDialer       transport.DatagramDialer
	serviceTimeout    time.Duration
	heartbeatInterval time.Duration
	tasks             sync.WaitGroup
}

func NewClient(host DirectCallHost, opts ClientOptions) *Client {
	c := &Client{
		host:              host,
		dispatch:          opts.Dispatch,
		sendAck:           opts.SendAck,
		fanout:            opts.Fanout,
		now:               opts.Now,
		pendingCallOffers: NewPendingOffers(),
		callLinkJoinLane:  engine.NewTransitionLock(),
		serviceTimeout:    CallServiceRequestTimeout,
		heartbeatInterval: WaitingRoomHeartbeatInterval,
	}
	if c.now == nil {
		c.now = time.Now
	}
	c.callLinks.reset()
	return c
}

func (c *Client) Host() DirectCallHost {
	return c.host
}

func (c *Client) CallRegistry() *engine.CallRegistry {
	return HostRegistry(c.host)
}

func (c *Client) DirectState() *DirectCallState {
	return c.host.CallState()
}

func (c *Client) PendingCallOffers() *PendingOffers {
	return c.pendingCallOffers
}

func (c *Client) SetFanout(fanout GroupEpochFanouter) {
	c.fanoutMu.Lock()
	c.fanout = fanout
	c.fanoutMu.Unlock()
}

func (c *Client) SetDispatch(dispatch func(evt any)) {
	c.dispatch = dispatch
}

func (c *Client) dispatchEvent(evt any) {
	if c.dispatch != nil {
		c.dispatch(evt)
	}
}

func (c *Client) sendAckFor(ctx context.Context, node *waBinary.Node) error {
	if c.sendAck == nil {
		return errors.New("voip: no generic ack sender installed")
	}
	return c.sendAck(ctx, node)
}

func (c *Client) FanoutGroupEpoch(ctx context.Context, update *signaling.GroupCallUpdate) (GroupEpochFanout, error) {
	c.fanoutMu.RLock()
	fanout := c.fanout
	c.fanoutMu.RUnlock()
	if fanout == nil {
		return nil, MediaError("group epoch fan-out is unavailable")
	}
	return fanout.FanoutGroupEpoch(ctx, update)
}

func (c *Client) AnswerTransitionLock(callID string) *engine.TransitionLock {
	return c.host.CallState().Transition(callID)
}

func (c *Client) LockAnswerTransition(ctx context.Context, callID string) (func(), error) {
	return LockAnswerTransition(ctx, c.host, callID)
}

func (c *Client) TerminateCall(callID string) {
	if generation, ok := c.CallRegistry().GenerationOf(callID); ok {
		FailPendingOutgoingHost(c.host, callID, generation, nil)
	}
}

func (c *Client) TerminateCallIfCurrent(callID string, generation uint64) {
	FailPendingOutgoingHost(c.host, callID, generation, nil)
}

func (c *Client) Wait() {
	c.tasks.Wait()
}

func (c *Client) SetRelayTransportProvider(provider relay.TransportProvider) {
	c.relayMu.Lock()
	c.relayProvider = provider
	c.relayMu.Unlock()
}

func (c *Client) SetRelayDatagramDialer(dialer transport.DatagramDialer) {
	c.relayMu.Lock()
	c.relayDialer = dialer
	c.relayMu.Unlock()
}

func (c *Client) RelayTransportFactory(ctx context.Context, params *relay.EndpointParams) (relay.TransportFactory, error) {
	addr := params.Addr
	c.relayMu.Lock()
	provider := c.relayProvider
	dialer := c.relayDialer
	c.relayMu.Unlock()
	if provider != nil {
		type built struct {
			factory relay.TransportFactory
			err     error
		}
		timeoutCtx, cancel := context.WithTimeout(ctx, RelayProviderTimeout)
		defer cancel()
		result := make(chan built, 1)
		go func() {
			factory, err := provider.Factory(timeoutCtx, params)
			result <- built{factory: factory, err: err}
		}()
		select {
		case r := <-result:
			if r.err != nil {
				return nil, SetupError(fmt.Sprintf("relay transport for %s: %v", addr, r.err))
			}
			return r.factory, nil
		case <-timeoutCtx.Done():
			return nil, SetupError(fmt.Sprintf("the installed relay transport provider did not answer for %s within %s", addr, RelayProviderTimeout))
		}
	}
	factory := transport.NewRelayMediaChannelFactory(addr)
	if dialer != nil {
		factory = factory.WithDialer(dialer)
	}
	return factory, nil
}
