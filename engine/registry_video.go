package engine

import (
	"github.com/w3nder/whatsmeow-voip/signaling"
)

type VideoUpgradeToken = MediaVideoUpgradeToken

type PeerVideoTransitionKind uint8

const (
	PeerVideoIgnored PeerVideoTransitionKind = iota
	PeerVideoUpgradeRequested
	PeerVideoApplied
)

func (k PeerVideoTransitionKind) String() string {
	switch k {
	case PeerVideoIgnored:
		return "Ignored"
	case PeerVideoUpgradeRequested:
		return "UpgradeRequested"
	case PeerVideoApplied:
		return "Applied"
	default:
		return "Unknown"
	}
}

type PeerVideoTransition struct {
	Kind          PeerVideoTransitionKind
	Token         VideoUpgradeToken
	EnablePlane   bool
	TeardownLocal bool
	AnswerUpgrade bool
}

func PeerVideoIgnoredTransition() PeerVideoTransition {
	return PeerVideoTransition{Kind: PeerVideoIgnored}
}

func PeerVideoUpgradeRequestedTransition(token VideoUpgradeToken) PeerVideoTransition {
	return PeerVideoTransition{Kind: PeerVideoUpgradeRequested, Token: token}
}

func PeerVideoAppliedTransition(enablePlane, teardownLocal, answerUpgrade bool) PeerVideoTransition {
	return PeerVideoTransition{Kind: PeerVideoApplied, EnablePlane: enablePlane, TeardownLocal: teardownLocal, AnswerUpgrade: answerUpgrade}
}

type videoNegotiation struct {
	selfState          signaling.VideoState
	peerState          signaling.VideoState
	peerRequestEpoch   uint64
	pendingPeerRequest *uint64
	selfRequestEpoch   uint64
	pendingSelfRequest *uint64
}

func newVideoNegotiation(isVideo bool) videoNegotiation {
	state := signaling.VideoDisabled
	if isVideo {
		state = signaling.VideoEnabled
	}
	return videoNegotiation{selfState: state, peerState: state}
}

func (v *videoNegotiation) isVideo() bool {
	return !v.selfState.IsInactiveForCallMode() || !v.peerState.IsInactiveForCallMode()
}

func nextRequestEpoch(epoch uint64) uint64 {
	return max(epoch+1, 1)
}

func (v *videoNegotiation) nextPeerRequest(generation uint64) VideoUpgradeToken {
	v.peerRequestEpoch = nextRequestEpoch(v.peerRequestEpoch)
	epoch := v.peerRequestEpoch
	v.pendingPeerRequest = &epoch
	return VideoUpgradeToken{Generation: generation, Epoch: epoch}
}

func (v *videoNegotiation) nextSelfRequest() uint64 {
	v.selfRequestEpoch = nextRequestEpoch(v.selfRequestEpoch)
	epoch := v.selfRequestEpoch
	v.pendingSelfRequest = &epoch
	return epoch
}

func epochIs(pending *uint64, epoch uint64) bool {
	return pending != nil && *pending == epoch
}

func (r *CallRegistry) withCurrentEntry(callID string, generation uint64, f func(*callEntry)) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil {
		return false
	}
	f(entry)
	return true
}

func (r *CallRegistry) ApplyPeerVideoState(callID string, generation uint64, state signaling.VideoState) PeerVideoTransition {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil {
		return PeerVideoIgnoredTransition()
	}
	video := &entry.video
	var outcome PeerVideoTransition
	switch state {
	case signaling.VideoUpgradeRequest, signaling.VideoUpgradeRequestV2:
		switch {
		case video.peerState.IsUpgradeRequest() && video.pendingPeerRequest != nil:
			outcome = PeerVideoUpgradeRequestedTransition(VideoUpgradeToken{Generation: generation, Epoch: *video.pendingPeerRequest})
		case video.selfState.IsUpgradeRequest() && video.pendingSelfRequest != nil:
			video.selfState = signaling.VideoEnabled
			video.peerState = signaling.VideoEnabled
			video.pendingSelfRequest = nil
			video.pendingPeerRequest = nil
			outcome = PeerVideoAppliedTransition(true, false, true)
		case !video.selfState.IsInactiveForCallMode():
			outcome = PeerVideoIgnoredTransition()
		default:
			video.peerState = state
			outcome = PeerVideoUpgradeRequestedTransition(video.nextPeerRequest(generation))
		}
	case signaling.VideoUpgradeAccept:
		if video.selfState.IsUpgradeRequest() && video.pendingSelfRequest != nil {
			video.selfState = signaling.VideoEnabled
			video.peerState = signaling.VideoEnabled
			video.pendingSelfRequest = nil
			outcome = PeerVideoAppliedTransition(true, false, false)
		} else {
			outcome = PeerVideoIgnoredTransition()
		}
	case signaling.VideoEnabled:
		if video.selfState.IsUpgradeRequest() {
			video.selfState = signaling.VideoEnabled
			video.pendingSelfRequest = nil
		}
		video.peerState = signaling.VideoEnabled
		video.pendingPeerRequest = nil
		outcome = PeerVideoAppliedTransition(true, false, false)
	case signaling.VideoUpgradeReject, signaling.VideoUpgradeRejectByTimeout:
		if video.selfState.IsUpgradeRequest() && video.pendingSelfRequest != nil {
			video.selfState = signaling.VideoDisabled
			video.peerState = state
			video.pendingSelfRequest = nil
			outcome = PeerVideoAppliedTransition(false, true, false)
		} else {
			outcome = PeerVideoIgnoredTransition()
		}
	case signaling.VideoDisabled, signaling.VideoUpgradeCancel, signaling.VideoUpgradeCancelByTimeout, signaling.VideoError:
		video.selfState = signaling.VideoDisabled
		video.peerState = state
		video.pendingSelfRequest = nil
		video.pendingPeerRequest = nil
		outcome = PeerVideoAppliedTransition(false, true, false)
	case signaling.VideoStopped:
		video.peerState = signaling.VideoStopped
		video.pendingPeerRequest = nil
		outcome = PeerVideoAppliedTransition(false, false, false)
	case signaling.VideoPaused, signaling.VideoUnknownPeer:
		video.peerState = state
		outcome = PeerVideoAppliedTransition(false, false, false)
	default:
		outcome = PeerVideoIgnoredTransition()
	}
	entry.session.IsVideo = video.isVideo()
	return outcome
}

func (r *CallRegistry) BeginLocalVideoRequest(callID string, generation uint64) (uint64, bool) {
	var epoch uint64
	ok := false
	r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		video := &entry.video
		if !video.selfState.IsInactiveForCallMode() || video.pendingPeerRequest != nil || !video.peerState.IsInactiveForCallMode() {
			return
		}
		video.selfState = signaling.VideoUpgradeRequestV2
		epoch = video.nextSelfRequest()
		entry.session.IsVideo = video.isVideo()
		ok = true
	})
	return epoch, ok
}

func (r *CallRegistry) ReRequestLocalVideo(callID string, generation uint64) (*uint64, uint64, bool) {
	var previous *uint64
	var current uint64
	ok := false
	r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		video := &entry.video
		if video.selfState.IsInactiveForCallMode() || video.pendingSelfRequest == nil || !video.peerState.IsInactiveForCallMode() {
			return
		}
		held := *video.pendingSelfRequest
		previous = &held
		current = video.nextSelfRequest()
		ok = true
	})
	return previous, current, ok
}

func (r *CallRegistry) RollbackReRequest(callID string, generation uint64, previous *uint64, current uint64) bool {
	restored := false
	r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		if !epochIs(entry.video.pendingSelfRequest, current) {
			return
		}
		if previous == nil {
			entry.video.pendingSelfRequest = nil
		} else {
			held := *previous
			entry.video.pendingSelfRequest = &held
		}
		restored = true
	})
	return restored
}

func (r *CallRegistry) CompletePeerVideoRequest(callID string, token VideoUpgradeToken) bool {
	completed := false
	r.withCurrentEntry(callID, token.Generation, func(entry *callEntry) {
		video := &entry.video
		if !epochIs(video.pendingPeerRequest, token.Epoch) || !video.peerState.IsUpgradeRequest() {
			return
		}
		video.selfState = signaling.VideoEnabled
		video.peerState = signaling.VideoEnabled
		video.pendingPeerRequest = nil
		entry.session.IsVideo = video.isVideo()
		completed = true
	})
	return completed
}

func (r *CallRegistry) PeerVideoRequestIsCurrent(callID string, token VideoUpgradeToken) bool {
	current := false
	r.withCurrentEntry(callID, token.Generation, func(entry *callEntry) {
		current = epochIs(entry.video.pendingPeerRequest, token.Epoch) && entry.video.peerState.IsUpgradeRequest()
	})
	return current
}

func (r *CallRegistry) EndLocalVideoRequest(callID string, generation uint64, epoch uint64) bool {
	ended := false
	r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		video := &entry.video
		if !epochIs(video.pendingSelfRequest, epoch) || !video.selfState.IsUpgradeRequest() {
			return
		}
		video.selfState = signaling.VideoDisabled
		video.peerState = signaling.VideoDisabled
		video.pendingSelfRequest = nil
		video.pendingPeerRequest = nil
		entry.session.IsVideo = video.isVideo()
		ended = true
	})
	return ended
}

func (r *CallRegistry) AbortLocalVideoRequest(callID string, generation uint64, epoch uint64) bool {
	aborted := false
	r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		video := &entry.video
		if !epochIs(video.pendingSelfRequest, epoch) || !video.selfState.IsUpgradeRequest() || video.peerState.IsInactiveForCallMode() {
			return
		}
		video.selfState = signaling.VideoStopped
		video.pendingSelfRequest = nil
		entry.session.IsVideo = video.isVideo()
		aborted = true
	})
	return aborted
}

func (r *CallRegistry) ResetVideo(callID string, generation uint64) bool {
	return r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		entry.video.selfState = signaling.VideoDisabled
		entry.video.peerState = signaling.VideoDisabled
		entry.video.pendingSelfRequest = nil
		entry.video.pendingPeerRequest = nil
		entry.session.IsVideo = false
	})
}

func (r *CallRegistry) StopLocalVideo(callID string, generation uint64) bool {
	return r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		entry.video.selfState = signaling.VideoStopped
		entry.video.pendingSelfRequest = nil
		entry.session.IsVideo = entry.video.isVideo()
	})
}

func (r *CallRegistry) ResumeLocalVideo(callID string, generation uint64) (signaling.VideoState, bool) {
	var previous signaling.VideoState
	ok := false
	r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		video := &entry.video
		if video.pendingSelfRequest != nil || video.pendingPeerRequest != nil {
			return
		}
		resumable := video.selfState == signaling.VideoStopped || (video.selfState.IsInactiveForCallMode() && !video.peerState.IsInactiveForCallMode())
		if !resumable {
			return
		}
		previous = video.selfState
		video.selfState = signaling.VideoEnabled
		entry.session.IsVideo = video.isVideo()
		ok = true
	})
	return previous, ok
}

func (r *CallRegistry) RestoreSelfVideoState(callID string, generation uint64, state signaling.VideoState) bool {
	return r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		entry.video.selfState = state
		entry.session.IsVideo = entry.video.isVideo()
	})
}

func (r *CallRegistry) VideoStates(callID string, generation uint64) (signaling.VideoState, signaling.VideoState, bool) {
	var self, peer signaling.VideoState
	ok := r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		self, peer = entry.video.selfState, entry.video.peerState
	})
	return self, peer, ok
}

func (r *CallRegistry) SetIsVideo(callID string, generation uint64, isVideo bool) bool {
	return r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		entry.session.IsVideo = isVideo
		entry.video = newVideoNegotiation(isVideo)
	})
}

func (r *CallRegistry) GroupTransitionLock(callID string, generation uint64) (*TransitionLock, bool) {
	var lock *TransitionLock
	ok := r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		lock = entry.groupTransitionLock
	})
	return lock, ok
}

func (r *CallRegistry) VideoTransitionLock(callID string, generation uint64) (*TransitionLock, bool) {
	var lock *TransitionLock
	ok := r.withCurrentEntry(callID, generation, func(entry *callEntry) {
		lock = entry.videoTransitionLock
	})
	return lock, ok
}

func (r *CallRegistry) SetVideoChannels(callID string, generation uint64, eventTx *Mailbox[MediaEvent], videoCtl *VideoControlSender, teardown VideoTeardownHook) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.current(callID, &generation)
	if entry == nil {
		return
	}
	resident, _ := entry.media.(*ResidentMediaSession)
	if resident != nil {
		resident.InstallEventSender(eventTx)
	}
	replayed := make([]VideoControl, 0, len(entry.peerVideoOrientations))
	for _, announced := range entry.peerVideoOrientations {
		replayed = append(replayed, entry.peerOrientationControl(announced.announcer, announced.orientation))
	}
	entry.videoTeardown = teardown
	if resident == nil {
		return
	}
	resident.InstallVideoSender(videoCtl)
	for _, control := range replayed {
		resident.Submit(videoControlToCommand(control))
	}
}
