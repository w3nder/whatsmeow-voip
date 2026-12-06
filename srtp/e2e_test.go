package srtp

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/w3nder/whatsmeow-voip/internal/kat"
	"github.com/w3nder/whatsmeow-voip/internal/kdf"
)

func (t *RecvROCTracker) guessROC(seq uint16) uint32 {
	v := t.EstimateROC(seq)
	t.CommitROC(v, seq)
	return v
}

func katInputs(k map[string]any) map[string]any {
	return k["inputs"].(map[string]any)
}

func katString(k map[string]any, section, key string) string {
	return k[section].(map[string]any)[key].(string)
}

func katUint(k map[string]any, key string) uint64 {
	return uint64(katInputs(k)[key].(float64))
}

func keysFrom(t *testing.T, k map[string]any, who string) E2EKeys {
	var keys E2EKeys
	copy(keys.CipherKey[:], kat.Hex(t, k, "e2e_srtp", who+"_cipherKey"))
	copy(keys.Salt[:], kat.Hex(t, k, "e2e_srtp", who+"_salt"))
	copy(keys.AuthKey[:], kat.Hex(t, k, "e2e_srtp", who+"_authKey"))
	return keys
}

func TestSRTCPRoundTripsAndAuthenticates(t *testing.T) {
	callKey := make([]byte, 40)
	for i := range callKey {
		callKey[i] = byte(i)
	}
	lid := "12345:0@lid"
	srtp, ok := DeriveE2EKeys(callKey, lid)
	if !ok {
		t.Fatal("derive srtp")
	}
	srtcp, ok := DeriveSRTCPKeys(callKey, lid)
	if !ok {
		t.Fatal("derive srtcp")
	}
	if srtp.CipherKey == srtcp.CipherKey {
		t.Fatal("SRTCP must use its own key")
	}
	if srtp.Salt == srtcp.Salt {
		t.Fatal("SRTCP must use its own salt")
	}

	ssrc := uint32(0x0a0b_0c0d)
	sr := []byte{0x80, 200, 0x00, 0x06, 0x0a, 0x0b, 0x0c, 0x0d}
	sr = append(sr, bytes.Repeat([]byte{0x11}, 20)...)

	protected := ProtectSRTCP(&srtcp, ssrc, 0, sr)
	if len(protected) != len(sr)+4+SRTCPAuthTagLen {
		t.Fatalf("len %d", len(protected))
	}
	if !bytes.Equal(protected[:8], sr[:8]) {
		t.Fatal("header/SSRC left in the clear")
	}
	if bytes.Equal(protected[8:28], sr[8:28]) {
		t.Fatal("body must be encrypted")
	}
	if protected[len(protected)-SRTCPAuthTagLen-4]&0x80 != 0x80 {
		t.Fatal("E-flag not set")
	}

	plain, index, ok := UnprotectSRTCP(&srtcp, ssrc, protected)
	if !ok || !bytes.Equal(plain, sr) || index != 0 {
		t.Fatalf("unprotect: ok=%v index=%d", ok, index)
	}
	forged := bytes.Clone(protected)
	forged[len(forged)-1] ^= 1
	if _, _, ok := UnprotectSRTCP(&srtcp, ssrc, forged); ok {
		t.Fatal("forged tag accepted")
	}
	p1 := ProtectSRTCP(&srtcp, ssrc, 1, sr)
	if bytes.Equal(protected[8:28], p1[8:28]) {
		t.Fatal("a new index must change the ciphertext")
	}
	plain, index, ok = UnprotectSRTCP(&srtcp, ssrc, p1)
	if !ok || !bytes.Equal(plain, sr) || index != 1 {
		t.Fatalf("unprotect p1: ok=%v index=%d", ok, index)
	}
}

func TestUnprotectSRTCPRejectsShortPackets(t *testing.T) {
	var keys E2EKeys
	for n := 0; n < rtcpHeaderLen+4+SRTCPAuthTagLen; n++ {
		if _, _, ok := UnprotectSRTCP(&keys, 1, make([]byte, n)); ok {
			t.Fatalf("accepted %d-byte packet", n)
		}
	}
}

func TestDeriveRejectsShortCallKey(t *testing.T) {
	if _, ok := DeriveE2EKeys(make([]byte, 31), "1:0@lid"); ok {
		t.Fatal("short call key accepted")
	}
	if _, ok := DeriveSRTCPKeys(make([]byte, 31), "1:0@lid"); ok {
		t.Fatal("short call key accepted")
	}
	if _, ok := DeriveE2EKeysFromRaw(nil, "1:0@lid"); ok {
		t.Fatal("empty epoch accepted")
	}
	if _, ok := DeriveSRTCPKeysFromRaw(nil, "1:0@lid"); ok {
		t.Fatal("empty epoch accepted")
	}
}

func TestDeriveE2EKeysMatchesKAT(t *testing.T) {
	k := kat.Load(t)
	callKey := kat.Hex(t, k, "inputs", "callKey")
	peer, ok := DeriveE2EKeys(callKey, katInputs(k)["peerLid"].(string))
	if !ok {
		t.Fatal("derive peer")
	}
	expect := keysFrom(t, k, "peer")
	if peer.CipherKey != expect.CipherKey {
		t.Fatal("peer cipher_key")
	}
	if peer.Salt != expect.Salt {
		t.Fatal("peer salt")
	}
	if peer.AuthKey != expect.AuthKey {
		t.Fatal("peer auth_key")
	}

	self, ok := DeriveE2EKeys(callKey, katInputs(k)["selfLid"].(string))
	if !ok {
		t.Fatal("derive self")
	}
	expectSelf := keysFrom(t, k, "self")
	if self.CipherKey != expectSelf.CipherKey {
		t.Fatal("self cipher_key")
	}
	if self.AuthKey != expectSelf.AuthKey {
		t.Fatal("self auth_key")
	}
	if self.Salt != expectSelf.Salt {
		t.Fatal("self salt")
	}
}

func TestWAHKDFMatchesKAT(t *testing.T) {
	k := kat.Load(t)
	callKey := kat.Hex(t, k, "inputs", "callKey")
	want := kat.Hex(t, k, "wahkdf", "okm46")
	var zero [32]byte
	for _, lidKey := range []string{"peerLid", "selfLid"} {
		okm, err := kdf.HKDFSHA256(zero[:], callKey[:32], []byte(katInputs(k)[lidKey].(string)), masterLen)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(okm, want) {
			if !bytes.Equal(okm[0:16], kat.Hex(t, k, "wahkdf", "masterKey")) {
				t.Fatal("masterKey")
			}
			if !bytes.Equal(okm[16:30], kat.Hex(t, k, "wahkdf", "masterSalt")) {
				t.Fatal("masterSalt")
			}
			return
		}
	}
	t.Fatal("wahkdf okm46 not reproduced")
}

func TestRTPIVMatchesKAT(t *testing.T) {
	k := kat.Load(t)
	peer := keysFrom(t, k, "peer")
	iv := BuildE2ERTPIV(peer.Salt[:], uint32(katUint(k, "ssrc")), uint32(katUint(k, "roc")), uint16(katUint(k, "seq")))
	if got := hex.EncodeToString(iv[:]); got != katString(k, "e2e_srtp", "rtpIv") {
		t.Fatalf("got %s", got)
	}
}

func TestROCOfNamesTheRolloverASentPacketUsed(t *testing.T) {
	var tx ROCTracker
	checks := []struct {
		got, want uint32
	}{
		{tx.ROCOf(7), 0},
		{tx.Advance(0xFFFE), 0},
		{tx.Advance(0xFFFF), 0},
		{tx.Advance(0x0000), 1},
		{tx.Advance(0x0001), 1},
		{tx.ROCOf(0x0001), 1},
		{tx.ROCOf(0x0000), 1},
		{tx.ROCOf(0xFFFF), 0},
		{tx.ROCOf(0xFFFE), 0},
	}
	for i, c := range checks {
		if c.got != c.want {
			t.Fatalf("step %d: got %d want %d", i, c.got, c.want)
		}
	}
}

func TestROCTrackerWraps(t *testing.T) {
	var tx ROCTracker
	expect := func(step string, got, want uint32) {
		t.Helper()
		if got != want {
			t.Fatalf("%s: got %d want %d", step, got, want)
		}
	}
	expect("seed", tx.Advance(0xFFFE), 0)
	expect("0xFFFF", tx.Advance(0xFFFF), 0)
	expect("wrap", tx.Advance(0x0000), 1)
	expect("0x0001", tx.Advance(0x0001), 1)
	expect("dip", tx.Advance(0x0000), 1)
	expect("0x0001 again", tx.Advance(0x0001), 1)
	for _, s := range []uint16{0x7000, 0xE000, 0xFFFF} {
		tx.Advance(s)
	}
	expect("second wrap", tx.Advance(0x0000), 2)

	var rx RecvROCTracker
	expect("rx seed", rx.guessROC(0xFFFE), 0)
	expect("rx 0xFFFF", rx.guessROC(0xFFFF), 0)
	expect("rx wrap", rx.guessROC(0x0000), 1)
	expect("rx 0x0001", rx.guessROC(0x0001), 1)
	expect("rx dip", rx.guessROC(0x0000), 1)
	expect("rx intact", rx.guessROC(0x0002), 1)
	for _, s := range []uint16{0x7000, 0xE000, 0xFFFF} {
		expect(fmt.Sprintf("rx %#04x", s), rx.guessROC(s), 1)
	}
	expect("rx second wrap", rx.guessROC(0x0000), 2)
	expect("rx late", rx.guessROC(0xFFF0), 1)
	expect("rx not corrupted", rx.guessROC(0x0001), 2)
}

func TestUnauthenticatedStaircaseCannotAdvanceROCWithoutCommit(t *testing.T) {
	var rx RecvROCTracker
	rx.guessROC(0x7FFE)
	if rx.roc != 0 {
		t.Fatal("seed roc")
	}
	_ = rx.EstimateROC(0xFFFE)
	_ = rx.EstimateROC(0x7FFD)
	if rx.roc != 0 {
		t.Fatal("estimate alone must not advance the ROC")
	}
	if rx.EstimateROC(0x7FFF) != 0 {
		t.Fatal("a legit in-window seq still maps to roc=0")
	}
	rx.CommitROC(rx.EstimateROC(0xFFFE), 0xFFFE)
	rx.CommitROC(rx.EstimateROC(0x7FFD), 0x7FFD)
	if rx.roc != 1 {
		t.Fatalf("committing the staircase advances the ROC, got %d", rx.roc)
	}
}

func TestCryptPayloadMatchesKAT(t *testing.T) {
	k := kat.Load(t)
	peer := keysFrom(t, k, "peer")
	ssrc := uint32(katUint(k, "ssrc"))
	seq := uint16(katUint(k, "seq"))
	roc := uint32(katUint(k, "roc"))
	payload := kat.Hex(t, k, "inputs", "payload")
	ct := CryptPayload(&peer, ssrc, seq, roc, payload)
	if got := hex.EncodeToString(ct); got != katString(k, "e2e_srtp", "cipher_out") {
		t.Fatalf("got %s", got)
	}
	if pt := CryptPayload(&peer, ssrc, seq, roc, ct); !bytes.Equal(pt, payload) {
		t.Fatal("round trip")
	}
	buf := bytes.Clone(payload)
	CryptPayloadInPlace(&peer, ssrc, seq, roc, buf)
	if !bytes.Equal(buf, ct) {
		t.Fatal("in place differs")
	}
}

func TestBuildIVToleratesOversizedSalt(t *testing.T) {
	_ = BuildE2ERTPIV(make([]byte, 16), 0x0102_0304, 0, 0)
	_ = BuildE2ERTPIV(bytes.Repeat([]byte{0xAB}, 32), 0xdead_beef, 7, 0xFFFF)
	iv := BuildE2ERTPIV(bytes.Repeat([]byte{0x11}, 14), 0, 0, 0)
	if !bytes.Equal(iv[0:14], bytes.Repeat([]byte{0x11}, 14)) {
		t.Fatal("salt bytes")
	}
	if iv[14] != 0 || iv[15] != 0 {
		t.Fatal("tail bytes")
	}
}

func TestCryptPayloadRoundtripsAcrossSeqWrap(t *testing.T) {
	keys := E2EKeys{}
	for i := range keys.CipherKey {
		keys.CipherKey[i] = 7
	}
	for i := range keys.Salt {
		keys.Salt[i] = 9
	}
	ssrc := uint32(0x5741_0001)
	seqs := []uint16{0xFFFE, 0xFFFF, 0x0000, 0x0001}
	plaintexts := make([][]byte, 4)
	for i := range plaintexts {
		plaintexts[i] = bytes.Repeat([]byte{byte(i) * 37}, 40)
	}
	var sendROC ROCTracker
	sent := make([][]byte, 4)
	for i, seq := range seqs {
		roc := sendROC.Advance(seq)
		sent[i] = CryptPayload(&keys, ssrc, seq, roc, plaintexts[i])
	}
	var recvROC RecvROCTracker
	for _, i := range []int{0, 1, 3, 2} {
		roc := recvROC.guessROC(seqs[i])
		if got := CryptPayload(&keys, ssrc, seqs[i], roc, sent[i]); !bytes.Equal(got, plaintexts[i]) {
			t.Fatalf("seq %#06x must decrypt across the wrap", seqs[i])
		}
	}
}

func TestKeysFormattingIsRedacted(t *testing.T) {
	keys := E2EKeys{CipherKey: [16]byte{0xAA}}
	for _, s := range []string{fmt.Sprint(keys), fmt.Sprintf("%+v", keys), fmt.Sprintf("%#v", keys)} {
		if s != "E2eSrtpKeys([redacted])" {
			t.Fatalf("leaked %q", s)
		}
	}
}
