package voip

import (
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func whatsmeowCallEvent(node *waBinary.Node) any {
	if len(node.GetChildren()) != 1 {
		return &events.UnknownCallEvent{Node: node}
	}
	ag := node.AttrGetter()
	child := node.GetChildren()[0]
	cag := child.AttrGetter()
	basicMeta := types.BasicCallMeta{
		From:        ag.JID("from"),
		Timestamp:   ag.UnixTime("t"),
		CallCreator: cag.JID("call-creator"),
		CallID:      cag.String("call-id"),
		GroupJID:    cag.OptionalJIDOrEmpty("group-jid"),
	}
	if basicMeta.CallCreator.Server == types.HiddenUserServer {
		basicMeta.CallCreatorAlt = cag.OptionalJIDOrEmpty("caller_pn")
	} else {
		basicMeta.CallCreatorAlt = cag.OptionalJIDOrEmpty("caller_lid")
	}
	remoteMeta := func() types.CallRemoteMeta {
		return types.CallRemoteMeta{
			RemotePlatform: ag.String("platform"),
			RemoteVersion:  ag.String("version"),
		}
	}
	switch child.Tag {
	case "offer":
		return &events.CallOffer{BasicCallMeta: basicMeta, CallRemoteMeta: remoteMeta(), Data: &child}
	case "offer_notice":
		return &events.CallOfferNotice{BasicCallMeta: basicMeta, Media: cag.String("media"), Type: cag.String("type"), Data: &child}
	case "relaylatency":
		return &events.CallRelayLatency{BasicCallMeta: basicMeta, Data: &child}
	case "accept":
		return &events.CallAccept{BasicCallMeta: basicMeta, CallRemoteMeta: remoteMeta(), Data: &child}
	case "preaccept":
		return &events.CallPreAccept{BasicCallMeta: basicMeta, CallRemoteMeta: remoteMeta(), Data: &child}
	case "transport":
		return &events.CallTransport{BasicCallMeta: basicMeta, CallRemoteMeta: remoteMeta(), Data: &child}
	case "terminate":
		return &events.CallTerminate{BasicCallMeta: basicMeta, Reason: cag.String("reason"), Data: &child}
	case "reject":
		return &events.CallReject{BasicCallMeta: basicMeta, Data: &child}
	default:
		return &events.UnknownCallEvent{Node: node}
	}
}
