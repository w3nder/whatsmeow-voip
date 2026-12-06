package sframe

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"

	"github.com/w3nder/whatsmeow-voip/internal/kdf"
)

const KDFLabelE2ESframe = "e2e sframe key"

const (
	gcmTagLen      = 16
	aesKeyLen      = 16
	gcmNonceLen    = 16
	callKeyLen     = 32
	headerMax      = 2*10 + 1
	derivedKeySize = 32
)

type Outcome uint8

const (
	Plaintext Outcome = iota
	Decrypted
	AuthFailed
)

func (o Outcome) String() string {
	switch o {
	case Plaintext:
		return "Plaintext"
	case Decrypted:
		return "Decrypted"
	case AuthFailed:
		return "AuthFailed"
	default:
		return "Unknown"
	}
}

func splitCallKey(callKey []byte) (salt, ikm []byte, ok bool) {
	if len(callKey) != callKeyLen {
		return nil, nil, false
	}
	return callKey[0:16], callKey[16:32], true
}

func FormatParticipantID(jid string) string {
	return kdf.FormatParticipantID(jid)
}

func InfoLabel(participantID string) string {
	return KDFLabelE2ESframe + participantID
}

func DeriveE2EKeyForParticipant(callKey []byte, participantID string) ([]byte, bool) {
	salt, ikm, ok := splitCallKey(callKey)
	if !ok {
		return nil, false
	}
	key, err := kdf.HKDFSHA256(salt, ikm, []byte(InfoLabel(participantID)), derivedKeySize)
	if err != nil {
		return nil, false
	}
	return key, true
}

func decodeVarint(data []byte, offset int) (uint64, int, bool) {
	var value uint64
	var shift uint
	for i := offset; i < len(data); {
		b := data[i]
		i++
		value |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return value, i, true
		}
		shift += 7
		if shift > 63 {
			return 0, 0, false
		}
	}
	return 0, 0, false
}

func counterToIV(counter uint64) [gcmNonceLen]byte {
	var iv [gcmNonceLen]byte
	binary.LittleEndian.PutUint64(iv[8:16], counter)
	return iv
}

func encodeVarintInto(out []byte, value uint64) int {
	n := 0
	for value > 0x7f {
		out[n] = byte(value&0x7f | 0x80)
		value >>= 7
		n++
	}
	out[n] = byte(value)
	return n + 1
}

func buildHeader(counter, keyID uint64, buf *[headerMax]byte) []byte {
	n := encodeVarintInto(buf[:], counter)
	n += encodeVarintInto(buf[n:], keyID)
	buf[n] = byte(n + 1)
	return buf[:n+1]
}

func parseHeader(header []byte) (counter, keyID uint64, ok bool) {
	if len(header) < 2 {
		return 0, 0, false
	}
	if int(header[len(header)-1]) != len(header) {
		return 0, 0, false
	}
	body := header[:len(header)-1]
	counter, next, ok := decodeVarint(body, 0)
	if !ok {
		return 0, 0, false
	}
	keyID, _, ok = decodeVarint(body, next)
	if !ok {
		return 0, 0, false
	}
	return counter, keyID, true
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key[:aesKeyLen])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithNonceSize(block, gcmNonceLen)
}

type Session struct {
	encrypt           cipher.AEAD
	decrypt           cipher.AEAD
	txCounter         uint64
	SelfParticipantID string
	PeerParticipantID string
}

func NewSession(callKey []byte, selfJID, peerJID string) (*Session, bool) {
	selfID := FormatParticipantID(selfJID)
	peerID := FormatParticipantID(peerJID)
	sendKey, ok := DeriveE2EKeyForParticipant(callKey, peerID)
	if !ok {
		return nil, false
	}
	recvKey, ok := DeriveE2EKeyForParticipant(callKey, selfID)
	if !ok {
		return nil, false
	}
	enc, err := newGCM(sendKey)
	if err != nil {
		return nil, false
	}
	dec, err := newGCM(recvKey)
	if err != nil {
		return nil, false
	}
	return &Session{
		encrypt:           enc,
		decrypt:           dec,
		SelfParticipantID: selfID,
		PeerParticipantID: peerID,
	}, true
}

func (s *Session) Encrypt(plaintext []byte) []byte {
	counter := s.txCounter
	s.txCounter++
	var headerBuf [headerMax]byte
	header := buildHeader(counter, 0, &headerBuf)
	iv := counterToIV(counter)
	out := make([]byte, 0, len(plaintext)+gcmTagLen+len(header))
	out = s.encrypt.Seal(out, iv[:], plaintext, nil)
	return append(out, header...)
}

func (s *Session) Decrypt(frame []byte) ([]byte, Outcome) {
	if len(frame) < gcmTagLen+3 {
		return nil, Plaintext
	}
	headerLen := int(frame[len(frame)-1])
	if headerLen < 3 || headerLen > len(frame) {
		return nil, Plaintext
	}
	headerStart := len(frame) - headerLen
	header := frame[headerStart:]
	ciphertext := frame[:headerStart]
	if len(ciphertext) < gcmTagLen+1 {
		return nil, Plaintext
	}
	counter, _, ok := parseHeader(header)
	if !ok {
		return nil, Plaintext
	}
	iv := counterToIV(counter)
	plain, err := s.decrypt.Open(nil, iv[:], ciphertext, nil)
	if err != nil {
		return nil, AuthFailed
	}
	return plain, Decrypted
}
