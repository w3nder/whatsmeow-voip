package signaling

import (
	"encoding/json"
	"time"

	"go.mau.fi/whatsmeow/types"
)

type jidJSON struct {
	User       string `json:"user"`
	Server     string `json:"server"`
	Agent      uint8  `json:"agent"`
	Device     uint16 `json:"device"`
	Integrator uint16 `json:"integrator"`
}

func jidValue(j types.JID) jidJSON {
	return jidJSON{User: j.User, Server: j.Server, Agent: j.RawAgent, Device: j.Device, Integrator: j.Integrator}
}

type jsonObject struct {
	buf []byte
	n   int
	err error
}

func newJSONObject() *jsonObject {
	return &jsonObject{buf: []byte{'{'}}
}

func (o *jsonObject) put(key string, value any) *jsonObject {
	if o.err != nil {
		return o
	}
	k, err := json.Marshal(key)
	if err != nil {
		o.err = err
		return o
	}
	v, err := json.Marshal(value)
	if err != nil {
		o.err = err
		return o
	}
	if o.n > 0 {
		o.buf = append(o.buf, ',')
	}
	o.buf = append(o.buf, k...)
	o.buf = append(o.buf, ':')
	o.buf = append(o.buf, v...)
	o.n++
	return o
}

func (o *jsonObject) jid(key string, j types.JID) *jsonObject {
	return o.put(key, jidValue(j))
}

func (o *jsonObject) optJID(key string, j *types.JID) *jsonObject {
	if j == nil {
		return o
	}
	return o.jid(key, *j)
}

func optPut[T any](o *jsonObject, key string, v *T) *jsonObject {
	if v == nil {
		return o
	}
	return o.put(key, *v)
}

func (o *jsonObject) done() ([]byte, error) {
	if o.err != nil {
		return nil, o.err
	}
	return append(o.buf, '}'), nil
}

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func actionHeader(tag CallActionTag, ref CallRef) *jsonObject {
	return newJSONObject().put("type", tag.String()).put("call_id", ref.CallID).jid("call_creator", ref.CallCreator)
}

func (a OfferAction) MarshalJSON() ([]byte, error) {
	o := actionHeader(a.Tag(), a.CallRef).optJID("caller_pn", a.CallerPN)
	optPut(o, "caller_country_code", a.CallerCountryCode)
	optPut(o, "device_class", a.DeviceClass)
	o.put("joinable", a.Joinable).put("is_video", a.IsVideo).put("audio", orEmpty(a.Audio)).optJID("group_jid", a.GroupJID)
	return o.done()
}

func (a OfferNoticeAction) MarshalJSON() ([]byte, error) {
	return actionHeader(a.Tag(), a.CallRef).put("is_video", a.IsVideo).put("is_group", a.IsGroup).done()
}

func (a PreAcceptAction) MarshalJSON() ([]byte, error) {
	return actionHeader(a.Tag(), a.CallRef).put("audio", orEmpty(a.Audio)).done()
}

func (a AcceptAction) MarshalJSON() ([]byte, error) {
	return actionHeader(a.Tag(), a.CallRef).put("audio", orEmpty(a.Audio)).done()
}

func (a RejectAction) MarshalJSON() ([]byte, error) {
	return optPut(actionHeader(a.Tag(), a.CallRef), "reason", a.Reason).done()
}

func (a TerminateAction) MarshalJSON() ([]byte, error) {
	o := actionHeader(a.Tag(), a.CallRef)
	optPut(o, "reason", a.Reason)
	optPut(o, "duration", a.Duration)
	optPut(o, "audio_duration", a.AudioDuration)
	return o.done()
}

func (a TransportAction) MarshalJSON() ([]byte, error) {
	o := actionHeader(a.Tag(), a.CallRef)
	optPut(o, "p2p_cand_round", a.P2PCandRound)
	optPut(o, "transport_message_type", a.TransportMessageType)
	return o.done()
}

func (a RelayLatencyAction) MarshalJSON() ([]byte, error) {
	return actionHeader(a.Tag(), a.CallRef).done()
}

func (a VideoStateAction) MarshalJSON() ([]byte, error) {
	o := actionHeader(a.Tag(), a.CallRef).put("state", a.State.Code())
	optPut(o, "orientation", a.Orientation)
	optPut(o, "dec", a.Dec)
	return o.done()
}

func (a GroupUpdateAction) MarshalJSON() ([]byte, error) {
	return newJSONObject().put("type", a.Tag().String()).put("update", a.Update).done()
}

func (a EncRekeyAction) MarshalJSON() ([]byte, error) {
	return newJSONObject().put("type", a.Tag().String()).put("rekey", a.Rekey).done()
}

func (a WaitingRoomUpdateAction) MarshalJSON() ([]byte, error) {
	return newJSONObject().put("type", a.Tag().String()).put("room", a.Room).done()
}

func (a RaiseHandAction) MarshalJSON() ([]byte, error) {
	return actionHeader(a.Tag(), a.CallRef).put("raised", a.Raised).done()
}

func (a ScreenShareAction) MarshalJSON() ([]byte, error) {
	return actionHeader(a.Tag(), a.CallRef).put("screen_share", a.ScreenShare).done()
}

func unixSeconds(t time.Time) int64 {
	return t.Unix()
}

func (c IncomingCall) MarshalJSON() ([]byte, error) {
	o := newJSONObject().jid("from", c.From).put("stanza_id", c.StanzaID)
	optPut(o, "notify", c.Notify)
	optPut(o, "platform", c.Platform)
	optPut(o, "version", c.Version)
	o.optJID("participant", c.Participant).optJID("recipient", c.Recipient)
	if c.Timestamp != nil {
		o.put("timestamp", unixSeconds(*c.Timestamp))
	}
	o.put("offline", c.Offline).put("action", c.Action)
	if c.RelayLatency != nil {
		o.put("relay_latency", c.RelayLatency)
	}
	optPut(o, "caller_username", c.CallerUsername)
	optPut(o, "video_orientation", c.VideoOrientation)
	if c.Group != nil {
		o.put("group", c.Group)
	}
	return o.done()
}

func (m MissedCall) MarshalJSON() ([]byte, error) {
	return newJSONObject().jid("from", m.From).put("call_id", m.CallID).put("timestamp", unixSeconds(m.Timestamp)).put("reason", m.Reason).done()
}

func (e CallEndedElsewhere) MarshalJSON() ([]byte, error) {
	return newJSONObject().jid("from", e.From).put("call_id", e.CallID).put("timestamp", unixSeconds(e.Timestamp)).put("outcome", e.Outcome).done()
}

func (d GroupCallDevice) MarshalJSON() ([]byte, error) {
	o := newJSONObject().jid("jid", d.JID)
	optPut(o, "platform", d.Platform)
	optPut(o, "pid", d.PID)
	optPut(o, "capability_version", d.CapabilityVersion)
	return o.done()
}

func (p GroupCallParticipant) MarshalJSON() ([]byte, error) {
	o := newJSONObject().jid("jid", p.JID)
	optPut(o, "state", p.State)
	optPut(o, "participant_type", p.ParticipantType)
	optPut(o, "error", p.Error)
	return o.put("devices", orEmpty(p.Devices)).done()
}

func (e GroupCallRelayEndpoint) MarshalJSON() ([]byte, error) {
	o := newJSONObject().put("relay_id", e.RelayID).put("token_id", e.TokenID).put("auth_token_id", e.AuthTokenID).put("relay_name", e.RelayName)
	optPut(o, "domain_name", e.DomainName)
	optPut(o, "rtt_ms", e.RTTMs)
	o.put("is_fna", e.IsFNA)
	optPut(o, "ipv4", e.IPv4)
	optPut(o, "port", e.Port)
	return o.done()
}

func (r GroupCallRelay) MarshalJSON() ([]byte, error) {
	o := newJSONObject()
	optPut(o, "transaction_id", r.TransactionID)
	optPut(o, "self_pid", r.SelfPID)
	o.put("uuid", r.UUID).put("participant_uuid", r.ParticipantUUID).put("attribute_padding", r.AttributePadding)
	optPut(o, "warp_mi_tag_len", r.WarpMITagLen)
	return o.put("endpoints", orEmpty(r.Endpoints)).done()
}

func (u GroupCallUpdate) MarshalJSON() ([]byte, error) {
	o := newJSONObject().put("call_id", u.CallID).jid("call_creator", u.CallCreator).optJID("group_jid", u.GroupJID)
	o.put("transaction_id", u.TransactionID).put("media", u.Media).put("connected_limit", u.ConnectedLimit)
	o.put("joinable", u.Joinable).put("av_upgradable", u.AVUpgradable).put("rekey_requested", u.RekeyRequested)
	o.put("participants", orEmpty(u.Participants))
	if u.Relay != nil {
		o.put("relay", u.Relay)
	}
	return o.done()
}

func (r GroupCallEncRekey) MarshalJSON() ([]byte, error) {
	return newJSONObject().put("call_id", r.CallID).jid("call_creator", r.CallCreator).put("transaction_id", r.TransactionID).
		put("key_generation", r.KeyGeneration).put("encryption_type", r.EncryptionType).put("encryption_version", r.EncryptionVersion).done()
}

func (l CallLink) MarshalJSON() ([]byte, error) {
	return newJSONObject().put("token", l.Token).put("media", l.Media).done()
}

func (p CallLinkPreview) MarshalJSON() ([]byte, error) {
	return newJSONObject().put("token", p.Token).put("media", p.Media).jid("creator", p.Creator).optJID("creator_pn", p.CreatorPN).
		put("waiting_room_enabled", p.WaitingRoomEnabled).put("is_admin", p.IsAdmin).done()
}

func (u WaitingRoomUser) MarshalJSON() ([]byte, error) {
	return newJSONObject().jid("jid", u.JID).optJID("pn", u.PN).put("state", u.State).done()
}

func (w WaitingRoom) MarshalJSON() ([]byte, error) {
	o := newJSONObject().put("call_id", w.CallID).jid("call_creator", w.CallCreator).put("link_token", w.LinkToken).
		put("media", w.Media).put("enabled", w.Enabled).put("is_admin", w.IsAdmin)
	optPut(o, "transaction_id", w.TransactionID)
	return o.put("users", orEmpty(w.Users)).done()
}

func (j CallLinkJoin) MarshalJSON() ([]byte, error) {
	o := newJSONObject().put("token", j.Token).put("media", j.Media).put("call_id", j.CallID).jid("call_creator", j.CallCreator).
		put("waiting_room_enabled", j.WaitingRoomEnabled).put("in_waiting_room", j.InWaitingRoom).put("is_admin", j.IsAdmin)
	if j.WaitingRoom != nil {
		o.put("waiting_room", j.WaitingRoom)
	}
	if j.Group != nil {
		o.put("group", j.Group)
	}
	return o.done()
}

func (s ScreenShare) MarshalJSON() ([]byte, error) {
	o := newJSONObject().put("state", s.State.Code()).put("version", s.Version)
	optPut(o, "screen_share_id", s.ScreenShareID)
	return o.done()
}
