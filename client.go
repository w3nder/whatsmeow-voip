package voip

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/relay"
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

type ClientOptions struct {
	Now func() time.Time
}

type Client struct {
	host                NativeCallHost
	now                 func() time.Time
	pendingCallOffers   *PendingOffers
	callLinkMu          sync.Mutex
	callLinks           pendingCallLinkJoins
	callLinkJoinLane    *engine.TransitionLock
	relayMu             sync.Mutex
	relayProvider       relay.TransportProvider
	relayDialer         transport.DatagramDialer
	serviceTimeout      time.Duration
	heartbeatInterval   time.Duration
	providerTimeout     time.Duration
	dialCeiling         time.Duration
	relayAckTimeout     time.Duration
	videoUpgradeTimeout time.Duration
	tasks               sync.WaitGroup
}

func NewClient(host NativeCallHost, opts ClientOptions) *Client {
	c := &Client{
		host:                host,
		now:                 opts.Now,
		pendingCallOffers:   NewPendingOffers(),
		callLinkJoinLane:    engine.NewTransitionLock(),
		serviceTimeout:      CallServiceRequestTimeout,
		heartbeatInterval:   WaitingRoomHeartbeatInterval,
		providerTimeout:     RelayProviderTimeout,
		dialCeiling:         RelayDialCeiling,
		relayAckTimeout:     OfferAckRelayTimeout,
		videoUpgradeTimeout: VideoUpgradeTimeout,
	}
	if c.now == nil {
		c.now = time.Now
	}
	c.callLinks.reset()
	return c
}

func (c *Client) Host() NativeCallHost {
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

func (c *Client) dispatchEvent(evt any) {
	c.host.DispatchEvent(evt)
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
		timeoutCtx, cancel := context.WithTimeout(ctx, c.providerTimeout)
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
			return nil, SetupError(fmt.Sprintf("the installed relay transport provider did not answer for %s within %s", addr, c.providerTimeout))
		}
	}
	factory := transport.NewRelayMediaChannelFactory(addr)
	if dialer != nil {
		factory = factory.WithDialer(dialer)
	}
	return factory, nil
}
