package engine

import (
	"context"
	"sync"

	"github.com/w3nder/whatsmeow-voip/signaling"
	"github.com/w3nder/whatsmeow-voip/stats"
)

const sizeOfPeerAnswer = 48

func groupControlOf(command MediaCommand) (GroupControl, bool) {
	switch c := command.(type) {
	case ApplyGroupUpdateCommand:
		return GroupUpdateControl{Update: c.Update}, true
	case ApplyGroupTransitionCommand:
		return GroupTransitionControl{
			Update: c.Transition.Update,
			Epoch:  NewGroupRawEpoch(c.Transition.TransactionID, c.Transition.RawEpoch.Bytes()),
		}, true
	case ApplyGroupEpochCommand:
		return GroupRawEpochControl{Epoch: NewGroupRawEpoch(c.TransactionID, c.RawEpoch.Bytes())}, true
	case SendGroupReactionCommand:
		return GroupReactionControl{Emoji: c.Emoji}, true
	default:
		return nil, false
	}
}

func retainedEpoch(control GroupControl) *GroupRawEpoch {
	switch c := control.(type) {
	case GroupTransitionControl:
		return c.Epoch
	case GroupRawEpochControl:
		return c.Epoch
	default:
		return nil
	}
}

func videoControlToCommand(control VideoControl) MediaCommand {
	switch control.Kind {
	case VideoControlSetInputGeneration:
		return SetVideoInputGenerationCommand{Generation: control.Generation}
	case VideoControlSetTimestampStride:
		return SetVideoTimestampStrideCommand{Stride: control.Stride}
	case VideoControlSetFEC:
		return SetVideoFECCommand{Config: control.FEC}
	case VideoControlEnable:
		return EnableVideoCommand{}
	case VideoControlEnableAwaitingAccept:
		return EnableVideoCommand{AwaitingAccept: true}
	case VideoControlDisable:
		return DisableVideoCommand{}
	case VideoControlDisableKeepLegacy:
		return DisableVideoCommand{KeepLegacy: true}
	case VideoControlDisableOutbound:
		return DisableVideoOutboundCommand{}
	case VideoControlRequireKeyframe:
		return RequireVideoKeyframeCommand{}
	case VideoControlRequestPeerKeyframe:
		return RequestPeerKeyframeCommand{Urgency: control.Urgency}
	case VideoControlSetOrientation:
		return SetVideoOrientationCommand{Orientation: control.Orientation}
	case VideoControlSetParticipantOrientation:
		participant := control.Participant
		return SetVideoOrientationCommand{Participant: &participant, Orientation: control.Orientation}
	default:
		return RequireVideoKeyframeCommand{}
	}
}

type residentMailboxes struct {
	video             *VideoControlSender
	group             *GroupControlQueue
	mediaTask         func()
	pendingGroupEpoch *GroupRawEpoch
}

type ResidentMediaSession struct {
	mu        sync.Mutex
	mailboxes residentMailboxes
	statsMu   sync.Mutex
	stats     *stats.MediaStatsCell
	eventsMu  sync.Mutex
	events    *Mailbox[MediaEvent]
	rekeyMu   sync.Mutex
	rekeyTx   *Mailbox[PeerAnswer]
	rekeyRx   *Mailbox[PeerAnswer]
}

func NewResidentMediaSession() *ResidentMediaSession {
	return newResidentMediaSessionWithStats(&stats.MediaStatsCell{})
}

func newResidentMediaSessionWithStats(cell *stats.MediaStatsCell) *ResidentMediaSession {
	rekey := NewBoundedMailbox[PeerAnswer](1)
	return &ResidentMediaSession{
		stats:   cell,
		events:  NewBoundedMailbox[MediaEvent](defaultCallEventQueueCapacity),
		rekeyTx: rekey,
		rekeyRx: rekey,
	}
}

func (s *ResidentMediaSession) EventSender() *Mailbox[MediaEvent] {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	return s.events
}

func (s *ResidentMediaSession) InstallVideoChannel() *VideoControlReceiver {
	tx, rx := NewVideoControlChannel()
	s.setVideoSender(tx)
	return rx
}

func (s *ResidentMediaSession) InstallGroupChannel(warpMITagLen *int, committed *signaling.GroupCallUpdate, establishedWarpMITagLen *int) *Mailbox[GroupControl] {
	tx := NewBoundedMailbox[GroupControl](defaultCallEventQueueCapacity)
	if !s.setGroupSender(tx, warpMITagLen, committed, establishedWarpMITagLen) {
		return nil
	}
	return tx
}

func (s *ResidentMediaSession) InstallFreshStatsCell() *stats.MediaStatsCell {
	cell := &stats.MediaStatsCell{}
	s.setStatsCell(cell)
	return cell
}

func (s *ResidentMediaSession) InstallDriveTask(cancel func()) {
	s.mu.Lock()
	replaced := s.mailboxes.mediaTask
	s.mailboxes.mediaTask = cancel
	s.mu.Unlock()
	if replaced != nil {
		replaced()
	}
}

func (s *ResidentMediaSession) InstallEventSender(tx *Mailbox[MediaEvent]) {
	s.eventsMu.Lock()
	s.events = tx
	s.eventsMu.Unlock()
}

func (s *ResidentMediaSession) TakeRekeyReceiver() *Mailbox[PeerAnswer] {
	s.rekeyMu.Lock()
	defer s.rekeyMu.Unlock()
	rx := s.rekeyRx
	s.rekeyRx = nil
	return rx
}

func (s *ResidentMediaSession) InstallVideoSender(tx *VideoControlSender) {
	s.setVideoSender(tx)
}

func (s *ResidentMediaSession) InstallStatsCell(cell *stats.MediaStatsCell) {
	s.setStatsCell(cell)
}

func (s *ResidentMediaSession) InstallGroupSender(tx *Mailbox[GroupControl], warpMITagLen *int, committed *signaling.GroupCallUpdate, establishedWarpMITagLen *int) bool {
	return s.setGroupSender(tx, warpMITagLen, committed, establishedWarpMITagLen)
}

func (s *ResidentMediaSession) InstallMediaTask(cancel func()) {
	s.InstallDriveTask(cancel)
}

func (s *ResidentMediaSession) statsCell() *stats.MediaStatsCell {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	return s.stats
}

func (s *ResidentMediaSession) setVideoSender(tx *VideoControlSender) {
	s.mu.Lock()
	s.mailboxes.video = tx
	s.mu.Unlock()
}

func (s *ResidentMediaSession) setGroupSender(mailbox *Mailbox[GroupControl], warpMITagLen *int, committed *signaling.GroupCallUpdate, establishedWarpMITagLen *int) bool {
	if warpMITagLen != nil && establishedWarpMITagLen != nil && *establishedWarpMITagLen != *warpMITagLen {
		return false
	}
	tx := NewGroupControlQueue(mailbox)
	s.mu.Lock()
	defer s.mu.Unlock()
	pendingEpoch := s.mailboxes.pendingGroupEpoch
	s.mailboxes.pendingGroupEpoch = nil
	var unqueuedEpoch *GroupRawEpoch
	queued := true
	switch {
	case committed != nil && pendingEpoch != nil:
		transition := GroupTransitionControl{Update: committed, Epoch: pendingEpoch}
		if tx.Accepts(transition) {
			if control, ok := tx.TrySendRecover(transition); !ok {
				unqueuedEpoch = retainedEpoch(control)
				queued = false
			}
		} else if !tx.TrySend(GroupUpdateControl{Update: committed}) {
			unqueuedEpoch = pendingEpoch
			queued = false
		} else if control, ok := tx.TrySendRecover(GroupRawEpochControl{Epoch: pendingEpoch}); !ok {
			unqueuedEpoch = retainedEpoch(control)
			queued = false
		}
	case committed != nil:
		queued = tx.TrySend(GroupUpdateControl{Update: committed})
	case pendingEpoch != nil:
		if control, ok := tx.TrySendRecover(GroupRawEpochControl{Epoch: pendingEpoch}); !ok {
			unqueuedEpoch = retainedEpoch(control)
			queued = false
		}
	}
	if !queued {
		s.mailboxes.pendingGroupEpoch = unqueuedEpoch
		return false
	}
	s.mailboxes.group = &tx
	return true
}

func (s *ResidentMediaSession) setStatsCell(cell *stats.MediaStatsCell) {
	s.statsMu.Lock()
	s.stats = cell
	s.statsMu.Unlock()
}

func (s *ResidentMediaSession) sendVideo(control VideoControl) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mailboxes.video != nil && s.mailboxes.video.Send(control)
}

func (s *ResidentMediaSession) Submit(command MediaCommand) bool {
	if control, ok := groupControlOf(command); ok {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.mailboxes.group != nil && s.mailboxes.group.TrySend(control)
	}
	switch c := command.(type) {
	case EnableVideoCommand:
		if c.AwaitingAccept {
			return s.sendVideo(SimpleVideoControl(VideoControlEnableAwaitingAccept))
		}
		return s.sendVideo(SimpleVideoControl(VideoControlEnable))
	case DisableVideoCommand:
		if c.KeepLegacy {
			return s.sendVideo(SimpleVideoControl(VideoControlDisableKeepLegacy))
		}
		return s.sendVideo(SimpleVideoControl(VideoControlDisable))
	case DisableVideoOutboundCommand:
		return s.sendVideo(SimpleVideoControl(VideoControlDisableOutbound))
	case RequireVideoKeyframeCommand:
		return s.sendVideo(SimpleVideoControl(VideoControlRequireKeyframe))
	case RequestPeerKeyframeCommand:
		return s.sendVideo(RequestPeerKeyframeControl(c.Urgency))
	case SetVideoOrientationCommand:
		if c.Participant != nil {
			return s.sendVideo(SetParticipantOrientationControl(*c.Participant, c.Orientation))
		}
		return s.sendVideo(SetOrientationControl(c.Orientation))
	case SetVideoInputGenerationCommand:
		return s.sendVideo(SetInputGenerationControl(c.Generation))
	case SetVideoTimestampStrideCommand:
		return s.sendVideo(SetTimestampStrideControl(c.Stride))
	case SetVideoFECCommand:
		return s.sendVideo(SetFECControl(c.Config))
	case RekeyRecvCommand:
		return s.rekeyTx.TrySend(PeerAnswer{AnsweringLID: c.AnsweringLID, AudioCodec: c.AudioCodec}) == nil
	default:
		return false
	}
}

func (s *ResidentMediaSession) SubmitLossless(command MediaCommand) bool {
	control, ok := groupControlOf(command)
	if !ok {
		return s.Submit(command)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mailboxes.group == nil {
		return false
	}
	return s.mailboxes.group.ForceSendPreservingEpoch(control)
}

func (s *ResidentMediaSession) DeliverGroupUpdate(update *signaling.GroupCallUpdate) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mailboxes.group == nil {
		return true
	}
	return s.mailboxes.group.ForceSendPreservingEpoch(GroupUpdateControl{Update: update})
}

func (s *ResidentMediaSession) DeliverGroupEpoch(transactionID uint32, rawEpoch MediaGroupEpoch, committed *signaling.GroupCallUpdate) bool {
	epoch := &GroupRawEpoch{TransactionID: transactionID, rawEpoch: rawEpoch.intoBytes()}
	s.mu.Lock()
	group := s.mailboxes.group
	if group == nil {
		if s.mailboxes.pendingGroupEpoch == nil || epoch.TransactionID > s.mailboxes.pendingGroupEpoch.TransactionID {
			if s.mailboxes.pendingGroupEpoch != nil {
				s.mailboxes.pendingGroupEpoch.Scrub()
			}
			s.mailboxes.pendingGroupEpoch = epoch
		} else {
			epoch.Scrub()
		}
		s.mu.Unlock()
		return true
	}
	s.mu.Unlock()
	if committed != nil {
		return group.ForceSendPreservingEpoch(GroupTransitionControl{Update: committed, Epoch: epoch})
	}
	return group.ForceSendPreservingEpoch(GroupRawEpochControl{Epoch: epoch})
}

func (s *ResidentMediaSession) GroupUpdateFits(update *signaling.GroupCallUpdate, isCallLink bool) bool {
	control := GroupUpdateControl{Update: update}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mailboxes.group != nil {
		return s.mailboxes.group.Accepts(control)
	}
	return !isCallLink || GroupControlAcceptsWithCapacity(control, defaultCallEventQueueCapacity)
}

func (s *ResidentMediaSession) PendingGroupEpoch() (uint32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mailboxes.pendingGroupEpoch == nil {
		return 0, false
	}
	return s.mailboxes.pendingGroupEpoch.TransactionID, true
}

func (s *ResidentMediaSession) RetainedBytes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := s.rekeyTx.Len() * sizeOfPeerAnswer
	if s.mailboxes.video != nil {
		total += s.mailboxes.video.RetainedBytes()
	}
	if s.mailboxes.group != nil {
		total += s.mailboxes.group.RetainedBytes()
	}
	total += s.mailboxes.pendingGroupEpoch.heapBytes()
	return total
}

func (s *ResidentMediaSession) Stats() MediaStats {
	return s.statsCell().Snapshot()
}

func (s *ResidentMediaSession) Subscribe() *Mailbox[MediaEvent] {
	return s.EventSender()
}

func (s *ResidentMediaSession) Publish(event MediaEvent) bool {
	return PublishCallEvent(s.EventSender(), event)
}

func (s *ResidentMediaSession) Close(MediaCloseReason) {
	s.mu.Lock()
	task := s.mailboxes.mediaTask
	s.mailboxes.mediaTask = nil
	s.mu.Unlock()
	if task != nil {
		task()
	}
	s.mu.Lock()
	video := s.mailboxes.video
	group := s.mailboxes.group
	s.mailboxes.video = nil
	s.mailboxes.group = nil
	if s.mailboxes.pendingGroupEpoch != nil {
		s.mailboxes.pendingGroupEpoch.Scrub()
		s.mailboxes.pendingGroupEpoch = nil
	}
	s.mu.Unlock()
	if video != nil {
		video.Close()
	}
	if group != nil {
		group.tx.Close()
	}
	s.rekeyMu.Lock()
	s.rekeyRx = nil
	s.rekeyMu.Unlock()
	s.rekeyTx.Close()
	s.EventSender().Close()
}

type NoMediaBackend struct{}

func (NoMediaBackend) Reserve(MediaSessionKey, signaling.CallDirection) VoipMediaSession {
	return NewResidentMediaSession()
}

func (NoMediaBackend) Open(context.Context, MediaSessionSpec, MediaOpenContext) error {
	return NewMediaSetupError(MediaSetupNoBackend, "")
}
