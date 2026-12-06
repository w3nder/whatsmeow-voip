package transport

import (
	"context"
	"crypto/rand"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/relay"
)

type RandTxIDs struct{}

var _ engine.TxIDSource = RandTxIDs{}

func (RandTxIDs) NextTxID() [12]byte {
	var id [12]byte
	_, _ = rand.Read(id[:])
	return id
}

func RunCall(ctx context.Context, transport relay.Transport, relayEvents <-chan relay.TransportEvent, channels engine.CallChannels, eng *engine.CallEngine) engine.MediaCloseReason {
	return engine.RunCall(ctx, engine.GoRuntime{}, transport, relayEvents, channels, eng)
}
