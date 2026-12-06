package voip

import (
	"context"
	"time"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

type TerminateDelivery struct {
	Notified int
	Failure  error
}

func AnnounceMutedLocked(ctx context.Context, host DirectCallHost, callID string, peer, callCreator types.JID, generation uint64, muted bool) error {
	if current, ok := HostRegistry(host).GenerationOf(callID); !ok || current != generation {
		return MediaError("call is no longer active")
	}
	if callID == "" {
		return ErrEmptyCallID
	}
	return host.SendNode(ctx, signaling.BuildMuteV2(callID, peer, callCreator, host.GenerateRequestID(), muted))
}

func Terminate(ctx context.Context, host DirectCallHost, callID string, peer, callCreator types.JID) error {
	epoch := host.CallState().Epoch()
	pinned, hasPinned := HostRegistry(host).GenerationOf(callID)
	if hasPinned {
		defer TerminateLocalIfCurrent(host, callID, pinned)
	}
	unlock, err := LockAnswerTransition(ctx, host, callID)
	if err != nil {
		return err
	}
	defer unlock()
	if err := host.CallState().EnsureEpoch(epoch); err != nil {
		return err
	}
	current, hasCurrent := HostRegistry(host).GenerationOf(callID)
	if hasCurrent != hasPinned || current != pinned {
		return MediaError("call is no longer active")
	}
	var generation *uint64
	if hasPinned {
		generation = &pinned
	}
	_, err = terminateInner(ctx, host, callID, []types.JID{peer}, callCreator, generation)
	return err
}

func TerminateForGeneration(ctx context.Context, host DirectCallHost, callID string, peers []types.JID, callCreator types.JID, generation uint64) TerminateDelivery {
	notified, err := terminateInner(ctx, host, callID, peers, callCreator, &generation)
	return TerminateDelivery{Notified: notified, Failure: err}
}

func terminateInner(ctx context.Context, host DirectCallHost, callID string, peers []types.JID, callCreator types.JID, generation *uint64) (int, error) {
	epoch := host.CallState().Epoch()
	if generation != nil {
		defer TerminateLocalIfCurrent(host, callID, *generation)
	}
	if callID == "" {
		return 0, ErrEmptyCallID
	}
	notified := 0
	var failure error
	for _, peer := range peers {
		if err := host.CallState().EnsureEpoch(epoch); err != nil {
			if failure == nil {
				failure = err
			}
			break
		}
		id := host.GenerateRequestID()
		stanza := signaling.BuildTerminate(&signaling.TerminateParams{
			CallID:      callID,
			To:          peer,
			ID:          &id,
			CallCreator: callCreator,
		})
		if err := host.SendNode(ctx, stanza); err != nil {
			if failure == nil {
				failure = err
			}
			continue
		}
		notified++
	}
	return notified, failure
}

const CallerSignalAckWatch = 5 * time.Second

func SendCallerCallSignalHost(ctx context.Context, host DirectCallHost, node waBinary.Node, what, callID string) {
	id := host.GenerateRequestID()
	if node.Attrs == nil {
		node.Attrs = waBinary.Attrs{}
	}
	node.Attrs["id"] = id
	ack, ackErr := host.WatchAck(id)
	if err := host.SendNode(ctx, node); err != nil {
		if ackErr == nil {
			ack.Release()
		}
		vlog().Warn("voip: failed to send caller signal", "what", what, "call_id", callID, "error", err)
		return
	}
	if ackErr != nil {
		return
	}
	go func() {
		waitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), CallerSignalAckWatch)
		defer cancel()
		if _, err := ack.Wait(waitCtx); err == nil {
			vlog().Info("voip: server acked caller signal", "what", what, "call_id", callID)
		} else {
			vlog().Warn("voip: no server ack for caller signal", "what", what, "call_id", callID)
		}
	}()
}

func SendAnswerTerminate(ctx context.Context, host DirectCallHost, callID string, peer, callCreator types.JID) {
	id := host.GenerateRequestID()
	stanza := signaling.BuildTerminate(&signaling.TerminateParams{
		CallID:      callID,
		To:          peer,
		ID:          &id,
		CallCreator: callCreator,
	})
	if err := host.SendNode(ctx, stanza); err != nil {
		vlog().Warn("voip: failed to terminate peer after answer failed", "call_id", callID, "error", err)
	}
}
