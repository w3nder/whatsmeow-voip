package kdf

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHKDFSHA256RFC5869(t *testing.T) {
	cases := []struct {
		ikm, salt, info, okm string
		length               int
	}{
		{
			ikm:    "0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b",
			salt:   "000102030405060708090a0b0c",
			info:   "f0f1f2f3f4f5f6f7f8f9",
			length: 42,
			okm:    "3cb25f25faacd57a90434f64d0362f2a2d2d0a90cf1a5a4c5db02d56ecc4c5bf34007208d5b887185865",
		},
		{
			ikm:    "0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b",
			salt:   "",
			info:   "",
			length: 42,
			okm:    "8da4e775a563c18f715f802a063c5a31b8a11f5c5ee1879ec3454e5f3c738d2d9d201395faa4b61a96c8",
		},
	}
	for _, c := range cases {
		got, err := HKDFSHA256(mustHex(t, c.salt), mustHex(t, c.ikm), mustHex(t, c.info), c.length)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, mustHex(t, c.okm)) {
			t.Fatalf("okm mismatch: %x", got)
		}
	}
}

func TestHKDFSHA256NilSaltEqualsEmpty(t *testing.T) {
	ikm := []byte("input key material")
	a, err := HKDFSHA256(nil, ikm, []byte("info"), 32)
	if err != nil {
		t.Fatal(err)
	}
	b, err := HKDFSHA256([]byte{}, ikm, []byte("info"), 32)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("nil and empty salt differ")
	}
}

func TestHKDFSHA256Bounds(t *testing.T) {
	out, err := HKDFSHA256(nil, []byte("k"), nil, HKDFSHA256MaxOutputLength)
	if err != nil || len(out) != HKDFSHA256MaxOutputLength {
		t.Fatalf("max length failed: %v %d", err, len(out))
	}
	if _, err := HKDFSHA256(nil, []byte("k"), nil, HKDFSHA256MaxOutputLength+1); !errors.Is(err, ErrInvalidHKDFLength) {
		t.Fatalf("expected ErrInvalidHKDFLength, got %v", err)
	}
	if _, err := HKDFSHA256(nil, []byte("k"), nil, -1); !errors.Is(err, ErrInvalidHKDFLength) {
		t.Fatalf("expected ErrInvalidHKDFLength, got %v", err)
	}
	out, err = HKDFSHA256(nil, []byte("k"), nil, 0)
	if err != nil || len(out) != 0 {
		t.Fatalf("zero length failed: %v %d", err, len(out))
	}
}

func TestFormatParticipantIDRules(t *testing.T) {
	cases := map[string]string{
		"12345@lid":                  "12345:0@lid",
		"12345:6@lid":                "12345:6@lid",
		"12345@s.whatsapp.net":       "12345@s.whatsapp.net",
		"12345@lid/resource":         "12345:0@lid",
		" 12345@lid ":                "12345:0@lid",
		"12345:6@s.whatsapp.net/abc": "12345:6@s.whatsapp.net",
		"@lid":                       "@lid",
		"noat":                       "noat",
		"a@b@lid":                    "a@b:0@lid",
		"":                           "",
		"111111111111111:0@lid":      "111111111111111:0@lid",
		"12345@LID":                  "12345@LID",
	}
	for in, want := range cases {
		if got := FormatParticipantID(in); got != want {
			t.Fatalf("FormatParticipantID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAppendVarint(t *testing.T) {
	cases := []struct {
		v    uint64
		want []byte
	}{
		{0, []byte{0x00}},
		{1, []byte{0x01}},
		{127, []byte{0x7f}},
		{128, []byte{0x80, 0x01}},
		{300, []byte{0xac, 0x02}},
		{16383, []byte{0xff, 0x7f}},
		{16384, []byte{0x80, 0x80, 0x01}},
		{^uint64(0), []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01}},
	}
	for _, c := range cases {
		if got := AppendVarint(nil, c.v); !bytes.Equal(got, c.want) {
			t.Fatalf("AppendVarint(%d) = %x, want %x", c.v, got, c.want)
		}
	}
	prefix := []byte{0xaa}
	if got := AppendVarint(prefix, 300); !bytes.Equal(got, []byte{0xaa, 0xac, 0x02}) {
		t.Fatalf("append with prefix = %x", got)
	}
}
