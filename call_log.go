package voip

import (
	"errors"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waServerSync"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"

	"github.com/w3nder/whatsmeow-voip/signaling"
)

const CallLogIndexName = "call_log"

type CallLogSync struct {
	CallCreatorJID types.JID
	CallID         string
	FromMe         bool
	Timestamp      time.Time
	Record         *waSyncAction.CallLogRecord
	FromFullSync   bool
}

type CallLogOutcomeKind uint8

const (
	CallLogUnclaimed CallLogOutcomeKind = iota
	CallLogSkipped
	CallLogMalformed
	CallLogEvent
)

type CallLogOutcome struct {
	Kind   CallLogOutcomeKind
	Reason string
}

func DispatchCallLogMutation(mutation *appstate.Mutation, fullSync bool, isOwnJID func(types.JID) bool, dispatch func(*CallLogSync)) CallLogOutcome {
	return DispatchCallLogMutationWithClock(time.Now, mutation, fullSync, isOwnJID, dispatch)
}

func DispatchCallLogMutationWithClock(now func() time.Time, mutation *appstate.Mutation, fullSync bool, isOwnJID func(types.JID) bool, dispatch func(*CallLogSync)) CallLogOutcome {
	if mutation == nil || mutation.Operation != waServerSync.SyncdMutation_SET || len(mutation.Index) == 0 || mutation.Index[0] != CallLogIndexName {
		return CallLogOutcome{Kind: CallLogUnclaimed}
	}
	creator, ok := parseCallCreatorJID(mutation.Index)
	if !ok {
		return CallLogOutcome{Kind: CallLogSkipped, Reason: "bad-creator-jid"}
	}
	if len(mutation.Index) < 3 {
		vlog().Warn("Skipping call_log mutation: missing call id in index")
		return CallLogOutcome{Kind: CallLogSkipped, Reason: "missing-call-id"}
	}
	callID := mutation.Index[2]
	fromMe := isOwnJID(creator)
	timestamp, ok := timestampFromMillis(mutation.Action.GetTimestamp())
	if !ok {
		timestamp = now()
	}
	record := mutation.Action.GetCallLogAction().GetCallLogRecord()
	if record == nil {
		return CallLogOutcome{Kind: CallLogMalformed, Reason: "CallLogSync"}
	}
	mutation.Action.CallLogAction.CallLogRecord = nil
	dispatch(&CallLogSync{
		CallCreatorJID: creator,
		CallID:         callID,
		FromMe:         fromMe,
		Timestamp:      timestamp,
		Record:         record,
		FromFullSync:   fullSync,
	})
	return CallLogOutcome{Kind: CallLogEvent, Reason: "CallLogSync"}
}

const (
	timestampMinMillis int64 = -8_334_601_228_800_000
	timestampMaxMillis int64 = 8_210_266_876_799_999
)

func timestampFromMillis(ms int64) (time.Time, bool) {
	if ms < timestampMinMillis || ms > timestampMaxMillis {
		return time.Time{}, false
	}
	return time.UnixMilli(ms).UTC(), true
}

func parseCallCreatorJID(index []string) (types.JID, bool) {
	if len(index) < 2 {
		vlog().Warn("Skipping call_log mutation: missing call creator JID in index")
		return types.JID{}, false
	}
	jid, err := types.ParseJID(index[1])
	if err == nil {
		jid.Server, err = knownJIDServer(jid.Server)
	}
	if err != nil {
		vlog().Warn("Skipping call_log mutation: malformed call creator JID")
		return types.JID{}, false
	}
	return jid, true
}

var errUnknownJIDServer = errors.New("unknown server")

func knownJIDServer(server string) (string, error) {
	switch server {
	case types.DefaultUserServer, types.HiddenUserServer, types.GroupServer, types.BroadcastServer, types.NewsletterServer,
		types.HostedServer, types.HostedLIDServer, types.MessengerServer, types.InteropServer, types.BotServer, signaling.CallServer:
		return server, nil
	case types.LegacyUserServer:
		return types.DefaultUserServer, nil
	}
	return "", errUnknownJIDServer
}
