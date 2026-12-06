package mlow

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"testing"

	"github.com/fxamacker/cbor/v2"
	"github.com/klauspost/compress/zstd"

	"github.com/w3nder/whatsmeow-voip/internal/kat"
)

func fixturePath(name string) string {
	return kat.Path("mlow", name)
}

func fixtureBytes(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(fixturePath(name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func fixtureInflate(packed []byte) ([]byte, error) {
	dec, err := zstd.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, err
	}
	defer dec.Close()
	return io.ReadAll(dec)
}

var fixtureCborMode = func() cbor.DecMode {
	m, err := cbor.DecOptions{
		DefaultMapType:   reflect.TypeOf(map[string]any(nil)),
		MaxArrayElements: 1 << 27,
		MaxMapPairs:      1 << 27,
		MaxNestedLevels:  256,
	}.DecMode()
	if err != nil {
		panic(err)
	}
	return m
}()

func fixtureDecodeBytes(packed []byte) (any, error) {
	raw, err := fixtureInflate(packed)
	if err != nil {
		return nil, err
	}
	dec := fixtureCborMode.NewDecoder(bytes.NewReader(raw))
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.NumBytesRead() != len(raw) {
		return nil, errors.New("trailing bytes after the fixture CBOR value")
	}
	return v, nil
}

func fixtureDecode(t testing.TB, name string) any {
	t.Helper()
	v, err := fixtureDecodeBytes(fixtureBytes(t, name))
	if err != nil {
		t.Fatalf("decode fixture %s: %v", name, err)
	}
	return v
}

func fixtureJSON(t testing.TB, name string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(fixtureBytes(t, name), &v); err != nil {
		t.Fatalf("parse fixture %s: %v", name, err)
	}
	return v
}

func fxMap(t testing.TB, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("fixture value %T is not a map", v)
	}
	return m
}

func fxSlice(t testing.TB, v any) []any {
	t.Helper()
	s, ok := v.([]any)
	if !ok {
		t.Fatalf("fixture value %T is not an array", v)
	}
	return s
}

func fxFloat(t testing.TB, v any) float64 {
	t.Helper()
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int64:
		return float64(x)
	case uint64:
		return float64(x)
	case int:
		return float64(x)
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			t.Fatalf("fixture number %q: %v", x, err)
		}
		return f
	default:
		t.Fatalf("fixture value %T is not a number", v)
		return 0
	}
}

func fxInt(t testing.TB, v any) int64 {
	t.Helper()
	switch x := v.(type) {
	case int64:
		return x
	case uint64:
		return int64(x)
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case float32:
		return int64(x)
	default:
		t.Fatalf("fixture value %T is not an integer", v)
		return 0
	}
}

func fxBool(t testing.TB, v any) bool {
	t.Helper()
	b, ok := v.(bool)
	if !ok {
		t.Fatalf("fixture value %T is not a bool", v)
	}
	return b
}

func fxStr(t testing.TB, v any) string {
	t.Helper()
	s, ok := v.(string)
	if !ok {
		t.Fatalf("fixture value %T is not a string", v)
	}
	return s
}

func fxHex(t testing.TB, v any) []byte {
	t.Helper()
	b, err := hex.DecodeString(fxStr(t, v))
	if err != nil {
		t.Fatalf("fixture hex: %v", err)
	}
	return b
}

func fxF32s(t testing.TB, v any) []float32 {
	t.Helper()
	s := fxSlice(t, v)
	out := make([]float32, len(s))
	for i, x := range s {
		out[i] = float32(fxFloat(t, x))
	}
	return out
}

func fxF64s(t testing.TB, v any) []float64 {
	t.Helper()
	s := fxSlice(t, v)
	out := make([]float64, len(s))
	for i, x := range s {
		out[i] = fxFloat(t, x)
	}
	return out
}

func fxI32s(t testing.TB, v any) []int32 {
	t.Helper()
	s := fxSlice(t, v)
	out := make([]int32, len(s))
	for i, x := range s {
		out[i] = int32(fxInt(t, x))
	}
	return out
}

func TestFixtureLoaders(t *testing.T) {
	v := fxSlice(t, fixtureDecode(t, "pulse_vectors.cbor.zst"))
	if len(v) == 0 {
		t.Fatal("pulse_vectors must not be empty")
	}
	if _, err := fixtureDecodeBytes([]byte{0x28, 0xb5, 0x2f, 0xfd}); err == nil {
		t.Fatal("truncated zstd frame must fail")
	}
}
