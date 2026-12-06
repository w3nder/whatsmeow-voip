package engine

import "math"

const (
	GroupMixChunkSamples   = 160
	GroupMixPrefillSamples = 1_920
	groupMixMaxPrimeChunks = 20
	GroupMixQueueCapacity  = 3_840
	GroupMixOutputSamples  = 960
)

type participantQueue struct {
	samples       []int16
	primed        bool
	primingChunks uint32
	packetSamples int
}

func newParticipantQueue() *participantQueue {
	return &participantQueue{samples: make([]int16, 0, GroupMixQueueCapacity)}
}

func (q *participantQueue) prefill() int {
	return max(q.packetSamples*2, GroupMixPrefillSamples)
}

func (q *participantQueue) capacity() int {
	return max(q.packetSamples*4, GroupMixQueueCapacity)
}

type ParticipantAudioMixer struct {
	allowed    map[string]struct{}
	hasAllowed bool
	queues     map[string]*participantQueue
}

func NewParticipantAudioMixer() *ParticipantAudioMixer {
	return &ParticipantAudioMixer{queues: make(map[string]*participantQueue)}
}

func (m *ParticipantAudioMixer) Retain(participants []string) {
	allowed := make(map[string]struct{}, len(participants))
	for _, p := range participants {
		allowed[p] = struct{}{}
	}
	for participant := range m.queues {
		if _, ok := allowed[participant]; !ok {
			delete(m.queues, participant)
		}
	}
	m.allowed = allowed
	m.hasAllowed = true
}

func (m *ParticipantAudioMixer) Reset(participant string) {
	delete(m.queues, participant)
}

func (m *ParticipantAudioMixer) Push(participant string, pcm []int16) bool {
	if len(pcm) == 0 {
		return false
	}
	if m.hasAllowed {
		if _, ok := m.allowed[participant]; !ok {
			return false
		}
	}
	if m.queues == nil {
		m.queues = make(map[string]*participantQueue)
	}
	queue, ok := m.queues[participant]
	if !ok {
		queue = newParticipantQueue()
		m.queues[participant] = queue
	}
	queue.packetSamples = max(queue.packetSamples, len(pcm))
	queue.samples = append(queue.samples, pcm...)
	if capacity := queue.capacity(); len(queue.samples) > capacity {
		excess := len(queue.samples) - capacity
		queue.samples = append(queue.samples[:0], queue.samples[excess:]...)
	}
	if len(queue.samples) >= queue.prefill() {
		queue.primed = true
		queue.primingChunks = 0
	}
	return true
}

func (m *ParticipantAudioMixer) MixChunk() ([]int16, bool) {
	for _, queue := range m.queues {
		if queue.primed {
			continue
		}
		if len(queue.samples) == 0 {
			queue.primingChunks = 0
			continue
		}
		if queue.primingChunks < math.MaxUint32 {
			queue.primingChunks++
		}
		if queue.primingChunks >= groupMixMaxPrimeChunks {
			queue.primed = true
			queue.primingChunks = 0
		}
	}
	ready := 0
	for _, queue := range m.queues {
		if queue.primed && len(queue.samples) > 0 {
			ready++
		}
	}
	if ready == 0 {
		return nil, false
	}
	var mixed [GroupMixChunkSamples]int32
	for _, queue := range m.queues {
		if !queue.primed || len(queue.samples) == 0 {
			continue
		}
		take := min(len(queue.samples), GroupMixChunkSamples)
		for i := 0; i < take; i++ {
			mixed[i] += int32(queue.samples[i])
		}
		queue.samples = append(queue.samples[:0], queue.samples[take:]...)
		if len(queue.samples) == 0 {
			queue.primed = false
			queue.primingChunks = 0
		}
	}
	out := make([]int16, GroupMixChunkSamples)
	for i, sample := range mixed {
		out[i] = int16(min(max(sample, math.MinInt16), math.MaxInt16))
	}
	return out, true
}

type ParticipantAudioFramer struct {
	samples []int16
}

func NewParticipantAudioFramer() *ParticipantAudioFramer {
	return &ParticipantAudioFramer{samples: make([]int16, 0, GroupMixOutputSamples)}
}

func (f *ParticipantAudioFramer) Push(chunk []int16) ([]int16, bool) {
	if len(chunk) != GroupMixChunkSamples {
		return nil, false
	}
	f.samples = append(f.samples, chunk...)
	if len(f.samples) < GroupMixOutputSamples {
		return nil, false
	}
	out := f.samples
	f.samples = make([]int16, 0, GroupMixOutputSamples)
	return out, true
}
