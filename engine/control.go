package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/media"
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type GroupControl interface {
	EpochTransactionID() (uint32, bool)
	HeapBytes() int
	isGroupControl()
}

type GroupUpdateControl struct {
	Update *signaling.GroupCallUpdate
}

type GroupTransitionControl struct {
	Update *signaling.GroupCallUpdate
	Epoch  *GroupRawEpoch
}

type GroupRawEpochControl struct {
	Epoch *GroupRawEpoch
}

type GroupReactionControl struct {
	Emoji string
}

func (GroupUpdateControl) isGroupControl()     {}
func (GroupTransitionControl) isGroupControl() {}
func (GroupRawEpochControl) isGroupControl()   {}
func (GroupReactionControl) isGroupControl()   {}

func (GroupUpdateControl) EpochTransactionID() (uint32, bool) { return 0, false }

func (c GroupTransitionControl) EpochTransactionID() (uint32, bool) {
	return c.Epoch.TransactionID, true
}

func (c GroupRawEpochControl) EpochTransactionID() (uint32, bool) {
	return c.Epoch.TransactionID, true
}

func (GroupReactionControl) EpochTransactionID() (uint32, bool) { return 0, false }

func (c GroupUpdateControl) HeapBytes() int {
	return sizeOfGroupCallUpdate + groupCallUpdateHeapBytes(c.Update)
}

func (c GroupTransitionControl) HeapBytes() int {
	return sizeOfGroupCallUpdate + groupCallUpdateHeapBytes(c.Update) + c.Epoch.heapBytes()
}

func (c GroupRawEpochControl) HeapBytes() int {
	return c.Epoch.heapBytes()
}

func (c GroupReactionControl) HeapBytes() int {
	return len(c.Emoji)
}

type NormalizedGroupControl interface {
	isNormalizedGroupControl()
}

type NormalizedGroupUpdate struct {
	Update      *signaling.GroupCallUpdate
	PairedEpoch *GroupRawEpoch
}

type NormalizedGroupRawEpoch struct {
	Epoch *GroupRawEpoch
}

type NormalizedGroupReaction struct {
	Emoji string
}

func (NormalizedGroupUpdate) isNormalizedGroupControl()   {}
func (NormalizedGroupRawEpoch) isNormalizedGroupControl() {}
func (NormalizedGroupReaction) isNormalizedGroupControl() {}

func NormalizeGroupControl(control GroupControl) NormalizedGroupControl {
	switch c := control.(type) {
	case GroupUpdateControl:
		return NormalizedGroupUpdate{Update: c.Update}
	case GroupTransitionControl:
		return NormalizedGroupUpdate{Update: c.Update, PairedEpoch: c.Epoch}
	case GroupRawEpochControl:
		return NormalizedGroupRawEpoch{Epoch: c.Epoch}
	case GroupReactionControl:
		return NormalizedGroupReaction{Emoji: c.Emoji}
	default:
		return nil
	}
}

type GroupRawEpoch struct {
	TransactionID uint32
	rawEpoch      []byte
}

func NewGroupRawEpoch(transactionID uint32, rawEpoch []byte) *GroupRawEpoch {
	return &GroupRawEpoch{TransactionID: transactionID, rawEpoch: bytes.Clone(rawEpoch)}
}

func (e *GroupRawEpoch) bytes() []byte {
	return e.rawEpoch
}

func (e *GroupRawEpoch) heapBytes() int {
	if e == nil {
		return 0
	}
	return cap(e.rawEpoch)
}

func (e *GroupRawEpoch) Scrub() {
	clear(e.rawEpoch)
	e.rawEpoch = nil
}

func (e GroupRawEpoch) String() string {
	return fmt.Sprintf("GroupRawEpoch { transaction_id: %d, raw_epoch: \"[redacted]\" }", e.TransactionID)
}

func (e GroupRawEpoch) GoString() string {
	return e.String()
}

type VideoControlKind uint8

const (
	VideoControlSetInputGeneration VideoControlKind = iota
	VideoControlSetTimestampStride
	VideoControlEnable
	VideoControlEnableAwaitingAccept
	VideoControlDisable
	VideoControlDisableOutbound
	VideoControlDisableKeepLegacy
	VideoControlRequireKeyframe
	VideoControlRequestPeerKeyframe
	VideoControlSetOrientation
	VideoControlSetFEC
	VideoControlSetParticipantOrientation
)

type VideoControl struct {
	Kind        VideoControlKind
	Generation  uint64
	Stride      uint32
	Urgency     MediaKeyframeUrgency
	Orientation uint8
	FEC         media.VideoFECConfig
	Participant types.JID
}

func SetInputGenerationControl(generation uint64) VideoControl {
	return VideoControl{Kind: VideoControlSetInputGeneration, Generation: generation}
}

func SetTimestampStrideControl(stride uint32) VideoControl {
	return VideoControl{Kind: VideoControlSetTimestampStride, Stride: stride}
}

func RequestPeerKeyframeControl(urgency MediaKeyframeUrgency) VideoControl {
	return VideoControl{Kind: VideoControlRequestPeerKeyframe, Urgency: urgency}
}

func SetOrientationControl(orientation uint8) VideoControl {
	return VideoControl{Kind: VideoControlSetOrientation, Orientation: orientation}
}

func SetFECControl(config media.VideoFECConfig) VideoControl {
	return VideoControl{Kind: VideoControlSetFEC, FEC: config}
}

func SetParticipantOrientationControl(participant types.JID, orientation uint8) VideoControl {
	return VideoControl{Kind: VideoControlSetParticipantOrientation, Participant: participant, Orientation: orientation}
}

func SimpleVideoControl(kind VideoControlKind) VideoControl {
	return VideoControl{Kind: kind}
}

type videoControlMessageKind uint8

const (
	videoControlMessageState videoControlMessageKind = iota
	videoControlMessageParticipantOrientationsReady
	videoControlMessagePeerKeyframeRequested
)

type videoControlMessage struct {
	kind  videoControlMessageKind
	state VideoControl
}

const (
	peerKeyframeNone      uint32 = 0
	peerKeyframeCoalesced uint32 = 1
	peerKeyframeImmediate uint32 = 2
)

func peerKeyframeSlot(urgency MediaKeyframeUrgency) uint32 {
	if urgency == MediaKeyframeImmediate {
		return peerKeyframeImmediate
	}
	return peerKeyframeCoalesced
}

func atomicFetchMax(a *atomic.Uint32, v uint32) uint32 {
	for {
		current := a.Load()
		if current >= v {
			return current
		}
		if a.CompareAndSwap(current, v) {
			return current
		}
	}
}

type pendingParticipantOrientations struct {
	mu           sync.Mutex
	values       map[types.JID]uint8
	length       atomic.Int64
	markerQueued atomic.Bool
}

type VideoControlSender struct {
	state                   *Mailbox[videoControlMessage]
	orientation             *Mailbox[uint8]
	participantOrientations *pendingParticipantOrientations
	peerKeyframe            *atomic.Uint32
}

type jidOrientation struct {
	participant types.JID
	orientation uint8
}

type VideoControlReceiver struct {
	state                         *Mailbox[videoControlMessage]
	orientation                   *Mailbox[uint8]
	participantOrientations       *pendingParticipantOrientations
	peerKeyframe                  *atomic.Uint32
	readyMu                       sync.Mutex
	readyParticipantOrientations  []jidOrientation
	readyParticipantOrientationsN atomic.Int64
}

func NewVideoControlChannel() (*VideoControlSender, *VideoControlReceiver) {
	state := NewUnboundedMailbox[videoControlMessage]()
	orientation := NewBoundedMailbox[uint8](1)
	pending := &pendingParticipantOrientations{values: make(map[types.JID]uint8)}
	peerKeyframe := new(atomic.Uint32)
	sender := &VideoControlSender{
		state:                   state,
		orientation:             orientation,
		participantOrientations: pending,
		peerKeyframe:            peerKeyframe,
	}
	receiver := &VideoControlReceiver{
		state:                   state,
		orientation:             orientation,
		participantOrientations: pending,
		peerKeyframe:            peerKeyframe,
	}
	return sender, receiver
}

func (s *VideoControlSender) Send(control VideoControl) bool {
	switch control.Kind {
	case VideoControlSetOrientation:
		_, _, err := s.orientation.ForceSend(control.Orientation)
		return err == nil
	case VideoControlSetParticipantOrientation:
		pending := s.participantOrientations
		pending.mu.Lock()
		if _, ok := pending.values[control.Participant]; !ok && len(pending.values) == signaling.GroupCallMaxParticipants {
			for evicted := range pending.values {
				delete(pending.values, evicted)
				break
			}
		}
		pending.values[control.Participant] = control.Orientation
		pending.length.Store(int64(len(pending.values)))
		needsMarker := !pending.markerQueued.Swap(true)
		pending.mu.Unlock()
		if !needsMarker {
			return true
		}
		if s.state.TrySend(videoControlMessage{kind: videoControlMessageParticipantOrientationsReady}) == nil {
			return true
		}
		pending.mu.Lock()
		clear(pending.values)
		pending.length.Store(0)
		pending.markerQueued.Store(false)
		pending.mu.Unlock()
		return false
	case VideoControlRequestPeerKeyframe:
		previous := atomicFetchMax(s.peerKeyframe, peerKeyframeSlot(control.Urgency))
		if previous != peerKeyframeNone && !s.state.IsClosed() {
			return true
		}
		if s.state.TrySend(videoControlMessage{kind: videoControlMessagePeerKeyframeRequested}) == nil {
			return true
		}
		s.peerKeyframe.Store(peerKeyframeNone)
		return false
	default:
		return s.state.TrySend(videoControlMessage{kind: videoControlMessageState, state: control}) == nil
	}
}

func (s *VideoControlSender) Close() {
	s.state.Close()
	s.orientation.Close()
}

func (s *VideoControlSender) retainedLen() int {
	s.participantOrientations.mu.Lock()
	pending := len(s.participantOrientations.values)
	s.participantOrientations.mu.Unlock()
	return s.state.Len() + s.orientation.Len() + pending
}

func (s *VideoControlSender) RetainedBytes() int {
	s.participantOrientations.mu.Lock()
	defer s.participantOrientations.mu.Unlock()
	n := s.state.Len()*sizeOfVideoControlMessage + s.orientation.Len()
	n += hashTableBytes(len(s.participantOrientations.values), sizeOfJIDOrientation)
	for participant := range s.participantOrientations.values {
		n += jidHeapBytes(participant)
	}
	return n
}

func (r *VideoControlReceiver) IsClosed() bool {
	return r.state.IsClosed() && r.orientation.IsClosed()
}

func (r *VideoControlReceiver) Close() {
	r.state.Close()
	r.orientation.Close()
}

func (r *VideoControlReceiver) takePeerKeyframeRequest() (VideoControl, bool) {
	switch r.peerKeyframe.Swap(peerKeyframeNone) {
	case peerKeyframeNone:
		return VideoControl{}, false
	case peerKeyframeImmediate:
		return RequestPeerKeyframeControl(MediaKeyframeImmediate), true
	default:
		return RequestPeerKeyframeControl(MediaKeyframeCoalesced), true
	}
}

func (r *VideoControlReceiver) takeParticipantOrientation() (VideoControl, bool) {
	if r.readyParticipantOrientationsN.Load() == 0 && r.participantOrientations.length.Load() == 0 {
		return VideoControl{}, false
	}
	r.readyMu.Lock()
	defer r.readyMu.Unlock()
	if len(r.readyParticipantOrientations) == 0 {
		pending := r.participantOrientations
		pending.mu.Lock()
		for participant, orientation := range pending.values {
			r.readyParticipantOrientations = append(r.readyParticipantOrientations, jidOrientation{participant: participant, orientation: orientation})
		}
		clear(pending.values)
		pending.length.Store(0)
		pending.markerQueued.Store(false)
		pending.mu.Unlock()
	}
	if len(r.readyParticipantOrientations) == 0 {
		r.readyParticipantOrientationsN.Store(0)
		return VideoControl{}, false
	}
	taken := r.readyParticipantOrientations[0]
	r.readyParticipantOrientations = r.readyParticipantOrientations[1:]
	if len(r.readyParticipantOrientations) == 0 {
		r.readyParticipantOrientations = nil
	}
	r.readyParticipantOrientationsN.Store(int64(len(r.readyParticipantOrientations)))
	return SetParticipantOrientationControl(taken.participant, taken.orientation), true
}

func (r *VideoControlReceiver) handleMessage(msg videoControlMessage) (VideoControl, bool) {
	switch msg.kind {
	case videoControlMessageState:
		return msg.state, true
	case videoControlMessageParticipantOrientationsReady:
		return r.takeParticipantOrientation()
	default:
		return r.takePeerKeyframeRequest()
	}
}

func (r *VideoControlReceiver) TryRecv() (VideoControl, error) {
	var stateErr error
	for {
		msg, err := r.state.TryRecv()
		if err != nil {
			stateErr = err
			break
		}
		if control, ok := r.handleMessage(msg); ok {
			return control, nil
		}
	}
	if control, ok := r.takeParticipantOrientation(); ok {
		return control, nil
	}
	orientation, err := r.orientation.TryRecv()
	if err == nil {
		return SetOrientationControl(orientation), nil
	}
	if errors.Is(err, ErrMailboxClosed) && errors.Is(stateErr, ErrMailboxClosed) {
		return VideoControl{}, ErrMailboxClosed
	}
	return VideoControl{}, ErrMailboxEmpty
}

func (r *VideoControlReceiver) recvState(ctx context.Context) (VideoControl, error) {
	for {
		msg, err := r.state.Recv(ctx)
		if err != nil {
			return VideoControl{}, err
		}
		if control, ok := r.handleMessage(msg); ok {
			return control, nil
		}
	}
}

func (r *VideoControlReceiver) Recv(ctx context.Context) (VideoControl, error) {
	for {
		stateChanged := r.state.Changed()
		orientationChanged := r.orientation.Changed()
		control, err := r.TryRecv()
		if err == nil {
			return control, nil
		}
		if errors.Is(err, ErrMailboxClosed) {
			return r.recvState(ctx)
		}
		select {
		case <-ctx.Done():
			return VideoControl{}, ctx.Err()
		case <-stateChanged:
		case <-orientationChanged:
		}
	}
}

func (r *VideoControlReceiver) Changed() (<-chan struct{}, <-chan struct{}) {
	return r.state.Changed(), r.orientation.Changed()
}

type PeerAnswer struct {
	AnsweringLID string
	AudioCodec   *media.AudioCodec
}

const (
	maxGroupControlQueueBytes     = 1024 * 1024
	defaultCallEventQueueCapacity = 64
)

type GroupControlQueue struct {
	tx              *Mailbox[GroupControl]
	maxPayloadBytes *atomic.Int64
}

func NewGroupControlQueue(tx *Mailbox[GroupControl]) GroupControlQueue {
	return GroupControlQueue{tx: tx, maxPayloadBytes: new(atomic.Int64)}
}

func atomicFetchMaxInt64(a *atomic.Int64, v int64) {
	for {
		current := a.Load()
		if current >= v || a.CompareAndSwap(current, v) {
			return
		}
	}
}

func (q GroupControlQueue) RetainedBytes() int {
	return q.tx.Len() * (sizeOfGroupControl + int(q.maxPayloadBytes.Load()))
}

func (q GroupControlQueue) Accepts(control GroupControl) bool {
	capacity, ok := q.tx.Capacity()
	if !ok {
		capacity = 1
	}
	return GroupControlAcceptsWithCapacity(control, capacity)
}

func GroupControlAcceptsWithCapacity(control GroupControl, queueCapacity int) bool {
	if queueCapacity < 1 {
		queueCapacity = 1
	}
	maxControlBytes := maxGroupControlQueueBytes / queueCapacity
	return sizeOfGroupControl+control.HeapBytes() <= maxControlBytes
}

func (q GroupControlQueue) TrySend(control GroupControl) bool {
	_, ok := q.TrySendRecover(control)
	return ok
}

func (q GroupControlQueue) TrySendRecover(control GroupControl) (GroupControl, bool) {
	if !q.Accepts(control) {
		return control, false
	}
	payloadBytes := control.HeapBytes()
	if q.tx.TrySend(control) != nil {
		return control, false
	}
	atomicFetchMaxInt64(q.maxPayloadBytes, int64(payloadBytes))
	return nil, true
}

func groupControlUpdateTransaction(control GroupControl) (uint32, bool) {
	switch c := control.(type) {
	case GroupUpdateControl:
		return c.Update.TransactionID, true
	case GroupTransitionControl:
		return c.Update.TransactionID, true
	default:
		return 0, false
	}
}

func (q GroupControlQueue) ForceSendPreservingEpoch(command GroupControl) bool {
	if !q.Accepts(command) {
		return false
	}
	latestTransaction, hasLatest := groupControlUpdateTransaction(command)
	for {
		queuedEpoch, hasQueuedEpoch := command.EpochTransactionID()
		atomicFetchMaxInt64(q.maxPayloadBytes, int64(command.HeapBytes()))
		evicted, hadEvicted, err := q.tx.ForceSend(command)
		if err != nil {
			return false
		}
		if !hadEvicted {
			return true
		}
		if hasLatest {
			if transaction, ok := groupControlUpdateTransaction(evicted); ok && transaction == latestTransaction {
				atomicFetchMaxInt64(q.maxPayloadBytes, int64(evicted.HeapBytes()))
				_, _, err := q.tx.ForceSend(evicted)
				return err == nil
			}
		}
		if evictedTransaction, ok := evicted.EpochTransactionID(); ok && (!hasQueuedEpoch || evictedTransaction > queuedEpoch) {
			command = evicted
			continue
		}
		return true
	}
}
