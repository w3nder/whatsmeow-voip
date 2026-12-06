package sframe

import (
	"bytes"
	"encoding/hex"
	"math"
	"testing"

	"github.com/w3nder/whatsmeow-voip/internal/kat"
)

func katString(t *testing.T, k map[string]any, keys ...string) string {
	t.Helper()
	var cur any = k
	for _, key := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("kats path %v not an object", keys)
		}
		cur = m[key]
	}
	s, ok := cur.(string)
	if !ok {
		t.Fatalf("kats path %v not a string", keys)
	}
	return s
}

func katUint(t *testing.T, k map[string]any, keys ...string) uint64 {
	t.Helper()
	var cur any = k
	for _, key := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("kats path %v not an object", keys)
		}
		cur = m[key]
	}
	f, ok := cur.(float64)
	if !ok {
		t.Fatalf("kats path %v not a number", keys)
	}
	return uint64(f)
}

func mustSession(t *testing.T, callKey []byte, self, peer string) *Session {
	t.Helper()
	s, ok := NewSession(callKey, self, peer)
	if !ok {
		t.Fatal("NewSession failed")
	}
	return s
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParticipantKeyAndLabelMatchKAT(t *testing.T) {
	k := kat.Load(t)
	callKey := kat.Hex(t, k, "inputs", "callKey")
	peerID := FormatParticipantID(katString(t, k, "inputs", "peerLid"))
	if want := katString(t, k, "sframe", "participantPeerId"); peerID != want {
		t.Fatalf("peer id %q, want %q", peerID, want)
	}
	if got, want := InfoLabel(peerID), katString(t, k, "sframe", "infoLabelPeer"); got != want {
		t.Fatalf("label %q, want %q", got, want)
	}
	key, ok := DeriveE2EKeyForParticipant(callKey, peerID)
	if !ok {
		t.Fatal("derive failed")
	}
	if got, want := hex.EncodeToString(key), katString(t, k, "sframe", "peerKey32"); got != want {
		t.Fatalf("peer key %s, want %s", got, want)
	}
	selfID := FormatParticipantID(katString(t, k, "inputs", "selfLid"))
	selfKey, ok := DeriveE2EKeyForParticipant(callKey, selfID)
	if !ok {
		t.Fatal("derive failed")
	}
	if got, want := hex.EncodeToString(selfKey), katString(t, k, "sframe", "selfKey32"); got != want {
		t.Fatalf("self key %s, want %s", got, want)
	}
}

func TestDeriveRejectsWrongCallKeyLength(t *testing.T) {
	for _, n := range []int{0, 16, 31, 33, 64} {
		if _, ok := DeriveE2EKeyForParticipant(make([]byte, n), "x"); ok {
			t.Fatalf("len %d accepted", n)
		}
		if _, ok := NewSession(make([]byte, n), "a@lid", "b@lid"); ok {
			t.Fatalf("session len %d accepted", n)
		}
	}
}

func TestCounterIVAndHeaderMatchKAT(t *testing.T) {
	k := kat.Load(t)
	iv := counterToIV(5)
	if got, want := hex.EncodeToString(iv[:]), katString(t, k, "sframe", "counterToIv_5"); got != want {
		t.Fatalf("iv %s, want %s", got, want)
	}
	var buf [headerMax]byte
	if got, want := hex.EncodeToString(buildHeader(5, 0, &buf)), katString(t, k, "sframe", "header_5_0"); got != want {
		t.Fatalf("header %s, want %s", got, want)
	}
	var buf2 [headerMax]byte
	c, id, ok := parseHeader(buildHeader(5, 0, &buf2))
	if !ok || c != 5 || id != 0 {
		t.Fatalf("round trip got %d %d %v", c, id, ok)
	}
}

func TestMaxVarintHeaderFitsStackBoundAndRoundTrips(t *testing.T) {
	var buf [headerMax]byte
	header := buildHeader(math.MaxUint64, math.MaxUint64, &buf)
	if len(header) != headerMax {
		t.Fatalf("header len %d, want %d", len(header), headerMax)
	}
	if int(header[len(header)-1]) != headerMax {
		t.Fatalf("trailing byte %d, want %d", header[len(header)-1], headerMax)
	}
	c, id, ok := parseHeader(header)
	if !ok || c != math.MaxUint64 || id != math.MaxUint64 {
		t.Fatalf("maximal header round trip got %d %d %v", c, id, ok)
	}
}

func TestEncryptMatchesKAT(t *testing.T) {
	k := kat.Load(t)
	callKey := kat.Hex(t, k, "inputs", "callKey")
	s := mustSession(t, callKey, katString(t, k, "inputs", "selfLid"), katString(t, k, "inputs", "peerLid"))
	s.txCounter = katUint(t, k, "inputs", "sframeCounter")
	out := s.Encrypt(kat.Hex(t, k, "inputs", "payload"))
	if got, want := hex.EncodeToString(out), katString(t, k, "sframe", "encrypt_out"); got != want {
		t.Fatalf("encrypt %s, want %s", got, want)
	}
	if s.txCounter != 6 {
		t.Fatalf("tx counter %d", s.txCounter)
	}
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	k := kat.Load(t)
	callKey := kat.Hex(t, k, "inputs", "callKey")
	selfLid := katString(t, k, "inputs", "selfLid")
	peerLid := katString(t, k, "inputs", "peerLid")
	sender := mustSession(t, callKey, selfLid, peerLid)
	receiver := mustSession(t, callKey, peerLid, selfLid)
	payload := []byte("hello sframe payload")
	plain, outcome := receiver.Decrypt(sender.Encrypt(payload))
	if outcome != Decrypted || !bytes.Equal(plain, payload) {
		t.Fatalf("got %v %x", outcome, plain)
	}
}

func TestWrongKeyDoesNotForgePlaintext(t *testing.T) {
	k := kat.Load(t)
	callKey := kat.Hex(t, k, "inputs", "callKey")
	selfLid := katString(t, k, "inputs", "selfLid")
	peerLid := katString(t, k, "inputs", "peerLid")
	sender := mustSession(t, callKey, selfLid, peerLid)
	frame := sender.Encrypt(bytes.Repeat([]byte{0xaa}, 24))
	other := append([]byte(nil), callKey...)
	other[0] ^= 0xff
	receiver := mustSession(t, other, peerLid, selfLid)
	plain, outcome := receiver.Decrypt(frame)
	if outcome != AuthFailed || plain != nil {
		t.Fatalf("wrong key must not recover the plaintext, got %v %x", outcome, plain)
	}
}

func TestPlainOpusPassesThroughUnchanged(t *testing.T) {
	k := kat.Load(t)
	callKey := kat.Hex(t, k, "inputs", "callKey")
	receiver := mustSession(t, callKey, katString(t, k, "inputs", "selfLid"), katString(t, k, "inputs", "peerLid"))
	frames := [][]byte{
		{0x00},
		mustHex(t, "90b81414c4"),
		mustHex(t, "12101a759d3399bbaefb874fd75a004af7c0"),
		mustHex(t, "9036ba6ffa40"),
		mustHex(t, "1236262b4ac920b1206166637b5af2"),
	}
	for _, f := range frames {
		if _, outcome := receiver.Decrypt(f); outcome != Plaintext {
			t.Fatalf("plain Opus frame %x classified as %v", f, outcome)
		}
	}
}

func TestDecodeVarintRejectsShiftOverflow(t *testing.T) {
	if _, _, ok := decodeVarint(bytes.Repeat([]byte{0xff}, 10), 0); ok {
		t.Fatal("expected failure")
	}
}

func TestRecvPathNeverPanicsOnTruncationOrGarbage(t *testing.T) {
	k := kat.Load(t)
	callKey := kat.Hex(t, k, "inputs", "callKey")
	selfLid := katString(t, k, "inputs", "selfLid")
	peerLid := katString(t, k, "inputs", "peerLid")
	sender := mustSession(t, callKey, selfLid, peerLid)
	receiver := mustSession(t, callKey, peerLid, selfLid)
	frame := sender.Encrypt([]byte("truncation fuzz payload"))
	for n := 0; n <= len(frame); n++ {
		receiver.Decrypt(frame[:n])
		parseHeader(frame[:n])
	}
	junk := [][]byte{
		{},
		{0},
		{0xff},
		bytes.Repeat([]byte{0xff}, 16),
		{0x02, 0xff},
		make([]byte, 64),
		bytes.Repeat([]byte{0xff}, 64),
	}
	for _, j := range junk {
		receiver.Decrypt(j)
		parseHeader(j)
	}
}
