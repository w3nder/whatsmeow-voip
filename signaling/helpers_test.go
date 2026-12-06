package signaling

import (
	"bytes"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

func lid(user string) types.JID {
	return types.JID{User: user, Server: types.HiddenUserServer}
}

func lidDevice(user string, device uint16) types.JID {
	return types.JID{User: user, Server: types.HiddenUserServer, Device: device}
}

func pn(user string) types.JID {
	return types.JID{User: user, Server: types.DefaultUserServer}
}

func mustJID(t *testing.T, s string) types.JID {
	t.Helper()
	j, ok := parseJID(s)
	if !ok {
		t.Fatalf("parse jid %q", s)
	}
	return j
}

func strPtr(s string) *string { return &s }

func u32Ptr(v uint32) *uint32 { return &v }

func u8Ptr(v uint8) *uint8 { return &v }

func childTags(n *waBinary.Node) []string {
	var tags []string
	for _, c := range nodeChildren(n) {
		tags = append(tags, c.Tag)
	}
	return tags
}

func firstChild(t *testing.T, n *waBinary.Node) *waBinary.Node {
	t.Helper()
	children := nodeChildren(n)
	if len(children) == 0 {
		t.Fatalf("<%s> has no children", n.Tag)
	}
	return &children[0]
}

func actionTags(t *testing.T, call waBinary.Node) []string {
	t.Helper()
	return childTags(firstChild(t, &call))
}

func attrStr(n *waBinary.Node, key string) (string, bool) {
	return getAttrString(n, key)
}

func equalTags(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func assertTags(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !equalTags(got, want) {
		t.Fatalf("tags = %v, want %v", got, want)
	}
}

func assertAttr(t *testing.T, n *waBinary.Node, key, want string) {
	t.Helper()
	got, ok := attrStr(n, key)
	if !ok || got != want {
		t.Fatalf("<%s %s> = %q (present %t), want %q", n.Tag, key, got, ok, want)
	}
}

func assertNoAttr(t *testing.T, n *waBinary.Node, key string) {
	t.Helper()
	if v, ok := attrStr(n, key); ok {
		t.Fatalf("<%s %s> unexpectedly present: %q", n.Tag, key, v)
	}
}

func assertContent(t *testing.T, n *waBinary.Node, want []byte) {
	t.Helper()
	got, ok := contentBytes(n)
	if !ok || !bytes.Equal(got, want) {
		t.Fatalf("<%s> content = %x (bytes %t), want %x", n.Tag, got, ok, want)
	}
}

func mustChild(t *testing.T, n *waBinary.Node, tag string) *waBinary.Node {
	t.Helper()
	c := childByTag(n, tag)
	if c == nil {
		t.Fatalf("<%s> has no <%s>", n.Tag, tag)
	}
	return c
}

func attrJID(t *testing.T, n *waBinary.Node, key string) types.JID {
	t.Helper()
	v, ok := getAttr(n, key)
	if !ok {
		t.Fatalf("<%s> missing %s", n.Tag, key)
	}
	j, ok := attrValueJID(v)
	if !ok {
		t.Fatalf("<%s %s> is not a jid", n.Tag, key)
	}
	return j
}

func assertJID(t *testing.T, got, want types.JID) {
	t.Helper()
	if !jidEqual(got, want) {
		t.Fatalf("jid = %+v, want %+v", got, want)
	}
}
