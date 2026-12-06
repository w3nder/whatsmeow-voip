package transport

import (
	"context"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/w3nder/whatsmeow-voip/engine"
	"github.com/w3nder/whatsmeow-voip/h264"
	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/mlow"
	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stats"
	"github.com/w3nder/whatsmeow-voip/stun"
)

const (
	e2eSelfLID = "111111111111111:0@lid"
	e2ePeerLID = "222222222222222:0@lid"
	e2eSSRC    = 0x57410001
	e2eSamples = 960
)

func e2eCallKey() []byte {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	return key
}

func e2eConfig(relayAddr string, port uint16) engine.CallConfig {
	return engine.CallConfig{
		CallID:       "CID",
		Direction:    signaling.CallDirectionIncoming,
		SelfLID:      e2eSelfLID,
		PeerLID:      e2ePeerLID,
		CallKey:      e2eCallKey(),
		SSRC:         e2eSSRC,
		Audio:        engine.AudioConfigMLOWPCM,
		RelayToken:   []byte{0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB, 0xAB},
		AuthToken:    []byte{0xCD, 0xCD, 0xCD, 0xCD, 0xCD, 0xCD, 0xCD, 0xCD},
		RelayIP:      relayAddr,
		RelayPort:    port,
		IntegrityKey: []byte("relay-key"),
		WarpMITagLen: 4,
		EnableMedia:  true,
	}
}

func peerRTP(peer *engine.MediaPipeline, enc *mlow.Encoder, n int) ([]byte, error) {
	tone := make([]float32, e2eSamples)
	for i := range tone {
		tone[i] = float32(0.3 * math.Sin(float64(i+n*e2eSamples)*0.07))
	}
	frame, err := enc.Encode(tone)
	if err != nil {
		return nil, err
	}
	return peer.ProtectAudio(frame), nil
}

func closedMailbox[T any]() *engine.Mailbox[T] {
	m := engine.NewUnboundedMailbox[T]()
	m.Close()
	return m
}

func TestNativeTransportRelaysPacketsOverLoopbackUDP(t *testing.T) {
	relayAddr, relayCh := spawnRelay(t)
	var sawOutboundRTP atomic.Bool
	relayDone := make(chan struct{})
	go func() {
		defer close(relayDone)
		spawned := <-relayCh
		if spawned.err != nil {
			return
		}
		r := spawned.relay
		defer r.abort()
		peer, ok := engine.NewMediaPipeline(engine.MediaPipelineParams{
			CallKey:          e2eCallKey(),
			SelfLID:          e2ePeerLID,
			PeerLID:          e2eSelfLID,
			SSRC:             e2eSSRC,
			SamplesPerPacket: e2eSamples,
			WarpMITagLen:     4,
		})
		if !ok {
			return
		}
		enc := mlow.NewEncoder()
		sent := 0
		ctx := context.Background()
		for {
			packet := nextPacket(r)
			if packet == nil {
				return
			}
			switch media.ClassifyRelayPacket(packet) {
			case media.RelayPacketStun:
				kind, ok := stun.MessageType(packet)
				if !ok || kind != stun.MsgAllocateRequest {
					continue
				}
				raw, ok := stun.TransactionID(packet)
				if !ok || len(raw) != 12 {
					continue
				}
				var id [12]byte
				copy(id[:], raw)
				if r.outbound.Send(ctx, stun.EncodeRequest(stun.MsgAllocateSuccess, id, nil, nil, false)) != nil {
					return
				}
			case media.RelayPacketRTP:
				sawOutboundRTP.Store(true)
				for sent < 2 {
					pkt, err := peerRTP(peer, enc, sent)
					if err != nil {
						return
					}
					if r.outbound.Send(ctx, pkt) != nil {
						return
					}
					sent++
				}
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	transport, relayEvents, err := NewRelayMediaChannelFactory(relayAddr).Connect(ctx)
	if err != nil {
		t.Fatalf("native relay connect: %v", err)
	}
	mic := engine.NewUnboundedMailbox[[]int16]()
	tone := make([]int16, e2eSamples)
	for i := range tone {
		tone[i] = int16(8000 * math.Sin(float64(i)*0.1))
	}
	if err := mic.TrySend(tone); err != nil {
		t.Fatal(err)
	}
	speaker := engine.NewUnboundedMailbox[[]int16]()
	events := engine.NewUnboundedMailbox[engine.CallEvent]()
	_, videoCtl := engine.NewVideoControlChannel()
	eng, err := engine.NewCallEngine(e2eConfig(relayAddr.Addr().String(), relayAddr.Port()), engine.NewSequentialTxIDs())
	if err != nil {
		t.Fatal(err)
	}
	callCtx, stopCall := context.WithCancel(ctx)
	callDone := make(chan struct{})
	go func() {
		defer close(callDone)
		RunCall(callCtx, transport, relayEvents, engine.CallChannels{
			Mic:             mic,
			Speaker:         speaker,
			EncodedAudioIn:  closedMailbox[[]byte](),
			EncodedAudioOut: closedMailbox[engine.EncodedAudioFrame](),
			Events:          events,
			VideoIn:         closedMailbox[[]byte](),
			VideoOut:        closedMailbox[h264.VideoFrame](),
			VideoCtl:        videoCtl,
			MediaStats:      &stats.MediaStatsCell{},
		}, eng)
	}()

	allocated := false
	allocDeadline := time.Now().Add(10 * time.Second)
	for !allocated {
		waitCtx, done := context.WithDeadline(ctx, allocDeadline)
		ev, err := events.Recv(waitCtx)
		done()
		if err != nil {
			t.Fatal("the relay's allocate-success must surface RelayAllocated")
		}
		_, allocated = ev.(engine.RelayAllocatedEvent)
	}

	audible := false
	audioDeadline := time.Now().Add(10 * time.Second)
	for !audible {
		waitCtx, done := context.WithDeadline(ctx, audioDeadline)
		frame, err := speaker.Recv(waitCtx)
		done()
		if err != nil {
			t.Fatal("peer RTP must decode to audible playout over the real transport")
		}
		for _, s := range frame {
			if s != 0 {
				audible = true
				break
			}
		}
	}
	if !sawOutboundRTP.Load() {
		t.Fatal("the engine's mic frame must reach the relay as outbound RTP")
	}
	mic.Close()
	stopCall()
	<-callDone
	transport.Disconnect(context.Background())
	select {
	case <-relayDone:
	case <-time.After(5 * time.Second):
	}
}
