package appdata

import (
	"bytes"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
)

func TestReactionMatchesCapturedWireAndRoundTrips(t *testing.T) {
	encoded, err := EncodeReaction(1, "👍")
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{0x0a, 0x0a, 0x0a, 0x08, 0x08, 0x01, 0x12, 0x04, 0xf0, 0x9f, 0x91, 0x8d}
	if !bytes.Equal(encoded, want) {
		t.Fatalf("encoded %x want %x", encoded, want)
	}
	got, err := DecodeReactions(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []CallReaction{{TransactionID: 1, Emoji: "👍"}}) {
		t.Fatalf("decoded %+v", got)
	}
}

func expectErr(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v want %v", err, want)
	}
}

func TestDecoderSkipsUnknownFieldsAndRejectsInvalidInputs(t *testing.T) {
	encoded, err := EncodeReaction(7, "")
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, 0x28, 0x01)
	got, err := DecodeReactions(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].TransactionID != 7 {
		t.Fatalf("transaction id %d", got[0].TransactionID)
	}

	_, err = DecodeReactions([]byte{0x0a, 0x02, 0x0a})
	expectErr(t, err, ErrMalformed)

	_, err = EncodeReaction(0, "x")
	expectErr(t, err, ErrMissingTransaction)

	_, err = EncodeReaction(1, strings.Repeat("x", MaxReactionBytes+1))
	expectErr(t, err, ErrTooLarge)

	_, err = DecodeReactions(make([]byte, MaxAppDataBytes+1))
	expectErr(t, err, ErrTooLarge)

	wrapReaction := func(emoji []byte) []byte {
		reaction := appendVarintField(nil, 1, 1)
		reaction = appendBytesField(reaction, 2, emoji)
		message := appendBytesField(nil, 1, reaction)
		return appendBytesField(nil, 1, message)
	}
	_, err = DecodeReactions(wrapReaction(bytes.Repeat([]byte{'x'}, MaxReactionBytes+1)))
	expectErr(t, err, ErrTooLarge)

	_, err = DecodeReactions(wrapReaction([]byte{0xff}))
	expectErr(t, err, ErrInvalidUTF8)

	oversized := appendVarint([]byte{0x0a}, math.MaxUint64)
	_, err = DecodeReactions(oversized)
	expectErr(t, err, ErrTooLarge)

	_, err = DecodeReactions(bytes.Repeat([]byte{0x80}, 10))
	expectErr(t, err, ErrMalformed)
}
