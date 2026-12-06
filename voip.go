package voip

import (
	"context"
	"errors"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type Options struct {
	Backend engine.VoipMediaBackend
	Fanout  GroupEpochFanouter
	Now     func() time.Time
}

var ErrInvalidTarget = errors.New("voip: call target must be a phone number or user JID")

func New(wa *whatsmeow.Client, opts Options) (*Client, error) {
	if wa == nil {
		return nil, ErrNilWhatsmeowClient
	}
	registry := engine.NewCallRegistry()
	client, err := NewWhatsmeowClient(wa, WhatsmeowOptions{Registry: registry, Fanout: opts.Fanout, Now: opts.Now})
	if err != nil {
		return nil, err
	}
	backend := opts.Backend
	if backend == nil {
		backend = NewMediaBackend(client)
	}
	registry.InstallBackend(backend)
	if opts.Fanout == nil {
		if native, ok := client.host.(NativeCallHost); ok {
			client.SetFanout(NewNativeGroupEpochFanout(native))
		}
	}
	host := client.host
	wa.AddEventHandler(func(evt any) {
		switch evt.(type) {
		case *events.Disconnected, *events.LoggedOut, *events.StreamReplaced:
			Disconnect(host)
		}
	})
	return client, nil
}

func ParseTarget(target string) (types.JID, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return types.JID{}, ErrInvalidTarget
	}
	if strings.Contains(target, "@") {
		jid, err := types.ParseJID(target)
		if err != nil {
			return types.JID{}, ErrInvalidTarget
		}
		if jid.Server != types.DefaultUserServer && jid.Server != types.HiddenUserServer && jid.Server != types.GroupServer {
			return types.JID{}, ErrInvalidTarget
		}
		return jid.ToNonAD(), nil
	}
	digits := strings.TrimPrefix(target, "+")
	if digits == "" {
		return types.JID{}, ErrInvalidTarget
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return types.JID{}, ErrInvalidTarget
		}
	}
	return types.NewJID(digits, types.DefaultUserServer), nil
}

func (c *Client) OnIncomingOffer(wa *whatsmeow.Client, handler func(*signaling.IncomingCall)) uint32 {
	return wa.AddEventHandler(func(evt any) {
		call, ok := evt.(*signaling.IncomingCall)
		if !ok {
			return
		}
		if _, isOffer := offerOf(call); !isOffer {
			return
		}
		handler(call)
	})
}

func (c *Client) RejectIncoming(ctx context.Context, incoming *signaling.IncomingCall) error {
	return c.Reject(ctx, incoming)
}
