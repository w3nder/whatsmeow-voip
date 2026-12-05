package kat

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func Root() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..")
}

func Path(parts ...string) string {
	return filepath.Join(append([]string{Root(), "testdata"}, parts...)...)
}

func Load(t testing.TB) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(Path("kats.json"))
	if err != nil {
		t.Fatalf("read kats.json: %v", err)
	}
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("parse kats.json: %v", err)
	}
	return v
}

func Hex(t testing.TB, v map[string]any, keys ...string) []byte {
	t.Helper()
	var cur any = v
	for _, k := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("kats path %v: %q is not an object", keys, k)
		}
		cur = m[k]
	}
	s, ok := cur.(string)
	if !ok {
		t.Fatalf("kats path %v is not a string", keys)
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("kats path %v: %v", keys, err)
	}
	return b
}
