package engine

import (
	"math"
	"slices"
	"testing"
)

func filled(v int16, n int) []int16 {
	out := make([]int16, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func expectChunk(t *testing.T, m *ParticipantAudioMixer, v int16) {
	t.Helper()
	chunk, ok := m.MixChunk()
	if !ok || !slices.Equal(chunk, filled(v, GroupMixChunkSamples)) {
		t.Fatalf("expected chunk of %d, got %v %v", v, ok, chunk)
	}
}

func TestPrefillAndSingleParticipantAreBitExact(t *testing.T) {
	m := NewParticipantAudioMixer()
	if !m.Push("alice", filled(1234, 960)) {
		t.Fatal("push")
	}
	if _, ok := m.MixChunk(); ok {
		t.Fatal("prefill")
	}
	m.Push("alice", filled(1234, 960))
	expectChunk(t, m, 1234)
}

func TestShortBurstFlushesAfterBoundedPriming(t *testing.T) {
	m := NewParticipantAudioMixer()
	m.Push("alice", filled(1234, GroupMixOutputSamples))
	for i := 1; i < groupMixMaxPrimeChunks; i++ {
		if _, ok := m.MixChunk(); ok {
			t.Fatal("partial speech stays buffered")
		}
	}
	expectChunk(t, m, 1234)
	for i := 1; i < GroupMixOutputSamples/GroupMixChunkSamples; i++ {
		expectChunk(t, m, 1234)
	}
	if _, ok := m.MixChunk(); ok {
		t.Fatal("drained")
	}
}

func TestAParticipantOnLongerPacketsStillGetsAPacketOfCushion(t *testing.T) {
	const long = 1_920
	m := NewParticipantAudioMixer()
	m.Push("alice", filled(50, long))
	if _, ok := m.MixChunk(); ok {
		t.Fatal("one packet is no cushion")
	}
	m.Push("alice", filled(50, long))
	expectChunk(t, m, 50)
	short := NewParticipantAudioMixer()
	short.Push("bob", filled(70, GroupMixOutputSamples))
	if _, ok := short.MixChunk(); ok {
		t.Fatal("short")
	}
	short.Push("bob", filled(70, GroupMixOutputSamples))
	expectChunk(t, short, 70)
}

func TestSimultaneousSpeakersSumAndSaturate(t *testing.T) {
	m := NewParticipantAudioMixer()
	n := NewParticipantAudioMixer()
	for i := 0; i < 2; i++ {
		m.Push("alice", filled(20_000, GroupMixOutputSamples))
		m.Push("bob", filled(20_000, GroupMixOutputSamples))
		n.Push("alice", filled(-20_000, GroupMixOutputSamples))
		n.Push("bob", filled(-20_000, GroupMixOutputSamples))
	}
	expectChunk(t, m, math.MaxInt16)
	expectChunk(t, n, math.MinInt16)
}

func TestAuthoritativeRosterRemovesAndBlocksDepartedParticipants(t *testing.T) {
	m := NewParticipantAudioMixer()
	for i := 0; i < 2; i++ {
		m.Push("alice", filled(100, GroupMixOutputSamples))
		m.Push("bob", filled(200, GroupMixOutputSamples))
	}
	m.Retain([]string{"alice"})
	if m.Push("bob", filled(200, GroupMixChunkSamples)) {
		t.Fatal("departed accepted")
	}
	expectChunk(t, m, 100)
}

func TestOverflowDiscardsOldestAudio(t *testing.T) {
	m := NewParticipantAudioMixer()
	for i := 0; i < GroupMixQueueCapacity/GroupMixOutputSamples; i++ {
		m.Push("alice", filled(1, GroupMixOutputSamples))
	}
	m.Push("alice", filled(2, GroupMixChunkSamples))
	expectChunk(t, m, 1)
	for i := 0; i < GroupMixQueueCapacity/GroupMixChunkSamples-2; i++ {
		m.MixChunk()
	}
	expectChunk(t, m, 2)
}

func TestFramerEmitsExactlyOnePublicFrame(t *testing.T) {
	f := NewParticipantAudioFramer()
	for i := int16(0); i < 5; i++ {
		if _, ok := f.Push(filled(i, GroupMixChunkSamples)); ok {
			t.Fatal("early frame")
		}
	}
	frame, ok := f.Push(filled(5, GroupMixChunkSamples))
	if !ok || len(frame) != GroupMixOutputSamples {
		t.Fatal("frame")
	}
	if !slices.Equal(frame[:GroupMixChunkSamples], filled(0, GroupMixChunkSamples)) || !slices.Equal(frame[5*GroupMixChunkSamples:], filled(5, GroupMixChunkSamples)) {
		t.Fatal("content")
	}
}

func TestFramerRejectsWrongSizedChunks(t *testing.T) {
	f := NewParticipantAudioFramer()
	if _, ok := f.Push(filled(0, GroupMixChunkSamples-1)); ok {
		t.Fatal("wrong size accepted")
	}
}
