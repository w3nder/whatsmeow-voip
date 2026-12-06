package signaling

import (
	"fmt"
	"strconv"
	"strings"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

type AttrErrorKind uint8

const (
	AttrMissing AttrErrorKind = iota
	AttrInvalid
	AttrMultiple
)

type AttrError struct {
	Kind   AttrErrorKind
	Key    string
	Detail string
	Errors []*AttrError
}

func (e *AttrError) Error() string {
	switch e.Kind {
	case AttrMissing:
		return "Missing required attribute: " + e.Key
	case AttrInvalid:
		return "Attribute parsing failed: " + e.Detail
	default:
		parts := make([]string, len(e.Errors))
		for i, inner := range e.Errors {
			parts[i] = inner.Error()
		}
		return "Multiple attribute parsing errors: [" + strings.Join(parts, ", ") + "]"
	}
}

func missingAttr(key string) *AttrError {
	return &AttrError{Kind: AttrMissing, Key: key}
}

func parseRustUint(s string, bits int) (uint64, bool) {
	if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if s == "" || s[0] == '+' || s[0] == '-' {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, bits)
	return v, err == nil
}

func parseRustInt(s string, bits int) (int64, bool) {
	v, err := strconv.ParseInt(s, 10, bits)
	return v, err == nil
}

func attrValueString(v any) (string, bool) {
	switch t := v.(type) {
	case nil:
		return "", false
	case string:
		return t, true
	case types.JID:
		return jidString(t), true
	case *types.JID:
		if t == nil {
			return "", false
		}
		return jidString(*t), true
	case []byte:
		return string(t), true
	case fmt.Stringer:
		return t.String(), true
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, bool:
		return fmt.Sprint(t), true
	default:
		return "", false
	}
}

func attrValueJID(v any) (types.JID, bool) {
	switch t := v.(type) {
	case types.JID:
		return t, true
	case *types.JID:
		if t == nil {
			return types.JID{}, false
		}
		return *t, true
	}
	s, ok := attrValueString(v)
	if !ok {
		return types.JID{}, false
	}
	return parseJID(s)
}

func getAttr(n *waBinary.Node, key string) (any, bool) {
	if n == nil || n.Attrs == nil {
		return nil, false
	}
	v, ok := n.Attrs[key]
	if !ok || v == nil {
		return nil, false
	}
	return v, true
}

func getAttrString(n *waBinary.Node, key string) (string, bool) {
	v, ok := getAttr(n, key)
	if !ok {
		return "", false
	}
	return attrValueString(v)
}

type attrParser struct {
	node *waBinary.Node
	errs []*AttrError
}

func newAttrParser(n *waBinary.Node) *attrParser {
	return &attrParser{node: n}
}

func (p *attrParser) optionalString(key string) (string, bool) {
	return getAttrString(p.node, key)
}

func (p *attrParser) optionalStringPtr(key string) *string {
	s, ok := p.optionalString(key)
	if !ok {
		return nil
	}
	return &s
}

func (p *attrParser) requiredString(key string) (string, error) {
	s, ok := p.optionalString(key)
	if !ok {
		return "", missingAttr(key)
	}
	return s, nil
}

func (p *attrParser) optionalJID(key string) (types.JID, bool) {
	v, ok := getAttr(p.node, key)
	if !ok {
		return types.JID{}, false
	}
	switch t := v.(type) {
	case types.JID:
		return t, true
	case *types.JID:
		if t != nil {
			return *t, true
		}
		return types.JID{}, false
	}
	s, ok := attrValueString(v)
	if !ok {
		return types.JID{}, false
	}
	j, ok := parseJID(s)
	if !ok {
		p.errs = append(p.errs, &AttrError{Kind: AttrInvalid, Key: key, Detail: fmt.Sprintf("Invalid JID for key %s (%d bytes)", key, len(s))})
		return types.JID{}, false
	}
	return j, true
}

func (p *attrParser) optionalJIDPtr(key string) *types.JID {
	j, ok := p.optionalJID(key)
	if !ok {
		return nil
	}
	return &j
}

func (p *attrParser) optionalU64(key string) (uint64, bool) {
	s, ok := p.optionalString(key)
	if !ok {
		return 0, false
	}
	v, ok := parseRustUint(s, 64)
	if !ok {
		p.errs = append(p.errs, &AttrError{Kind: AttrInvalid, Key: key, Detail: fmt.Sprintf("Failed to parse u64 for key %s (%d bytes)", key, len(s))})
		return 0, false
	}
	return v, true
}

func (p *attrParser) optionalUnixTime(key string) (int64, bool) {
	s, ok := p.optionalString(key)
	if !ok {
		return 0, false
	}
	v, ok := parseRustInt(s, 64)
	if !ok {
		p.errs = append(p.errs, &AttrError{Kind: AttrInvalid, Key: key, Detail: fmt.Sprintf("Failed to parse i64 for key %s (%d bytes)", key, len(s))})
		return 0, false
	}
	return v, true
}

func (p *attrParser) finish() error {
	if len(p.errs) == 0 {
		return nil
	}
	return &AttrError{Kind: AttrMultiple, Errors: append([]*AttrError(nil), p.errs...)}
}

func nodeChildren(n *waBinary.Node) []waBinary.Node {
	if n == nil {
		return nil
	}
	c, _ := n.Content.([]waBinary.Node)
	return c
}

func childByTag(n *waBinary.Node, tag string) *waBinary.Node {
	children := nodeChildren(n)
	for i := range children {
		if children[i].Tag == tag {
			return &children[i]
		}
	}
	return nil
}

func contentBytes(n *waBinary.Node) ([]byte, bool) {
	if n == nil {
		return nil, false
	}
	b, ok := n.Content.([]byte)
	return b, ok
}

func cloneBytes(b []byte) []byte {
	return append([]byte{}, b...)
}

type nodeBuilder struct {
	n waBinary.Node
}

func newNode(tag string) *nodeBuilder {
	return &nodeBuilder{n: waBinary.Node{Tag: tag, Attrs: waBinary.Attrs{}}}
}

func (b *nodeBuilder) attr(key string, value any) *nodeBuilder {
	b.n.Attrs[key] = value
	return b
}

func (b *nodeBuilder) children(children ...waBinary.Node) *nodeBuilder {
	b.n.Content = append([]waBinary.Node{}, children...)
	return b
}

func (b *nodeBuilder) bytes(p []byte) *nodeBuilder {
	b.n.Content = cloneBytes(p)
	return b
}

func (b *nodeBuilder) build() waBinary.Node {
	return b.n
}
