package kdf

import (
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"strings"
)

const HKDFSHA256MaxOutputLength = 255 * sha256.Size

var ErrInvalidHKDFLength = errors.New("kdf: invalid hkdf output length")

func HKDFSHA256(salt, ikm, info []byte, length int) ([]byte, error) {
	if length < 0 || length > HKDFSHA256MaxOutputLength {
		return nil, ErrInvalidHKDFLength
	}
	if length == 0 {
		return []byte{}, nil
	}
	if salt == nil {
		salt = []byte{}
	}
	out, err := hkdf.Key(sha256.New, ikm, salt, string(info), length)
	if err != nil {
		return nil, ErrInvalidHKDFLength
	}
	return out, nil
}

func FormatParticipantID(jid string) string {
	bare, _, _ := strings.Cut(jid, "/")
	bare = strings.TrimSpace(bare)
	at := strings.LastIndexByte(bare, '@')
	if at <= 0 {
		return bare
	}
	user := bare[:at]
	domain := bare[at+1:]
	if domain == "lid" && !strings.Contains(user, ":") {
		return user + ":0@" + domain
	}
	return bare
}

func AppendVarint(out []byte, value uint64) []byte {
	for value > 0x7f {
		out = append(out, byte(value&0x7f|0x80))
		value >>= 7
	}
	return append(out, byte(value))
}
