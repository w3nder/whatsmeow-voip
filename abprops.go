package voip

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"

	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const (
	abPropsNamespace       = "abt"
	abPropsProtocolVersion = "1"
)

type ABProp struct {
	Name    string
	Code    uint32
	Default bool
}

var (
	ABPropUsernameContactDisplay          = ABProp{Name: "username_contact_display", Code: 4746, Default: true}
	ABPropEnableCallingPhoneNumberPrivacy = ABProp{Name: "enable_calling_phone_number_privacy", Code: 17731, Default: false}
)

var watchedABProps = []ABProp{ABPropUsernameContactDisplay, ABPropEnableCallingPhoneNumberPrivacy}

var ErrABPropsMissingProps = errors.New("voip: ab props response has no props child")

type ABPropValue struct {
	Code  uint32
	Value string
}

type ABPropsResponse struct {
	Hash        string
	DeltaUpdate bool
	Props       []ABPropValue
}

type ABPropsSnapshot struct {
	props   map[uint32]string
	seeded  bool
	applied bool
}

func (s ABPropsSnapshot) IsSeeded() bool {
	return s.seeded
}

func (s ABPropsSnapshot) AppliedInGeneration() bool {
	return s.applied
}

func abPropTruthy(value string) bool {
	return value == "1" || strings.EqualFold(value, "true") || strings.EqualFold(value, "enabled")
}

func (s ABPropsSnapshot) IsEnabled(prop ABProp) bool {
	value, ok := s.props[prop.Code]
	if !ok {
		return prop.Default
	}
	return abPropTruthy(value)
}

type ABPropsCache struct {
	fetchMu    sync.Mutex
	mu         sync.RWMutex
	props      map[uint32]string
	seeded     bool
	hash       string
	generation uint64
	applied    bool
}

func NewABPropsCache() *ABPropsCache {
	return &ABPropsCache{props: make(map[uint32]string)}
}

func isWatchedABProp(code uint32) bool {
	for _, prop := range watchedABProps {
		if prop.Code == code {
			return true
		}
	}
	return false
}

func (c *ABPropsCache) BeginGeneration() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	c.applied = false
	return c.generation
}

func (c *ABPropsCache) Generation() uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.generation
}

func (c *ABPropsCache) Snapshot() ABPropsSnapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	props := make(map[uint32]string, len(c.props))
	for code, value := range c.props {
		props[code] = value
	}
	return ABPropsSnapshot{props: props, seeded: c.seeded, applied: c.applied}
}

func (c *ABPropsCache) deltaHash() (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.hash, c.seeded && c.hash != ""
}

func (c *ABPropsCache) ApplyForGeneration(generation uint64, response ABPropsResponse) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != generation {
		return false
	}
	if !response.DeltaUpdate {
		clear(c.props)
	}
	for _, prop := range response.Props {
		if isWatchedABProp(prop.Code) {
			c.props[prop.Code] = prop.Value
		}
	}
	if !response.DeltaUpdate {
		c.seeded = true
	}
	if response.Hash != "" {
		c.hash = response.Hash
	}
	c.applied = true
	return true
}

func BuildABPropsQuery(hash string) whatsmeow.DangerousInfoQuery {
	attrs := waBinary.Attrs{"protocol": abPropsProtocolVersion}
	if hash != "" {
		attrs["hash"] = hash
	}
	return whatsmeow.DangerousInfoQuery{
		Namespace: abPropsNamespace,
		Type:      "get",
		To:        types.ServerJID,
		Content:   []waBinary.Node{{Tag: "props", Attrs: attrs}},
	}
}

func ParseABPropsResponse(iq *waBinary.Node) (ABPropsResponse, error) {
	props, ok := iq.GetOptionalChildByTag("props")
	if !ok {
		return ABPropsResponse{}, ErrABPropsMissingProps
	}
	ag := props.AttrGetter()
	response := ABPropsResponse{
		Hash:        ag.OptionalString("hash"),
		DeltaUpdate: ag.OptionalString("delta_update") == "true",
	}
	for _, child := range props.GetChildrenByTag("prop") {
		cag := child.AttrGetter()
		rawCode, hasCode := cag.GetString("config_code", false)
		value, hasValue := cag.GetString("config_value", false)
		if !hasCode || !hasValue {
			continue
		}
		code, err := strconv.ParseUint(rawCode, 10, 32)
		if err != nil || code == 0 || !isWatchedABProp(uint32(code)) {
			continue
		}
		response.Props = append(response.Props, ABPropValue{Code: uint32(code), Value: value})
	}
	return response, nil
}

func (h *WhatsmeowHost) ABProps() *ABPropsCache {
	return h.abProps
}

func (h *WhatsmeowHost) SetABPropsFetch(enabled bool) {
	h.abPropsFetchDisabled.Store(!enabled)
}

func (h *WhatsmeowHost) ABPropsFetchEnabled() bool {
	return !h.abPropsFetchDisabled.Load()
}

func (h *WhatsmeowHost) FetchABProps(ctx context.Context) error {
	cache := h.abProps
	cache.fetchMu.Lock()
	defer cache.fetchMu.Unlock()
	generation := cache.Generation()
	hash, _ := cache.deltaHash()
	res, err := h.wa.DangerousInternals().SendIQ(ctx, BuildABPropsQuery(hash))
	if err != nil {
		return err
	}
	response, err := ParseABPropsResponse(res)
	if err != nil {
		return err
	}
	if !cache.ApplyForGeneration(generation, response) {
		vlog().Debug("voip: discarding stale ab props response", "generation", generation)
	}
	return nil
}

func (h *WhatsmeowHost) handleConnectionEvent(evt any) {
	switch evt.(type) {
	case *events.Connected:
		h.abProps.BeginGeneration()
		if !h.ABPropsFetchEnabled() {
			return
		}
		go func() {
			if err := h.FetchABProps(context.Background()); err != nil {
				vlog().Warn("voip: failed to fetch ab props", "error", err)
			}
		}()
	case *events.Disconnected, *events.LoggedOut, *events.StreamReplaced, *events.StreamError,
		*events.CATRefreshError, *events.ConnectFailure, *events.TemporaryBan, *events.ClientOutdated:
		h.abProps.BeginGeneration()
		Disconnect(h)
	}
}

func (h *WhatsmeowHost) usernamePrivacyHidesMapping() bool {
	privacy := h.abProps.Snapshot()
	return (h.ABPropsFetchEnabled() && !privacy.AppliedInGeneration()) ||
		(privacy.IsEnabled(ABPropUsernameContactDisplay) && privacy.IsEnabled(ABPropEnableCallingPhoneNumberPrivacy))
}
