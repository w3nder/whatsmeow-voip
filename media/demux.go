package media

import "errors"

type RelayPacketKind uint8

const (
	RelayPacketStun RelayPacketKind = iota
	RelayPacketRTCP
	RelayPacketRTP
	RelayPacketOther
)

func (k RelayPacketKind) String() string {
	switch k {
	case RelayPacketStun:
		return "Stun"
	case RelayPacketRTCP:
		return "Rtcp"
	case RelayPacketRTP:
		return "Rtp"
	default:
		return "Other"
	}
}

type RelayPacket struct {
	Payload             []byte
	GroupForwarded      bool
	ForwardingHeaderLen int
}

var ErrGroupForwarding = errors.New("malformed group relay forwarding envelope")

func UnwrapGroupForwardingPacket(data []byte) (RelayPacket, error) {
	if len(data) == 0 || data[0] != 0x09 {
		return RelayPacket{Payload: data}, nil
	}
	if len(data) < 2 {
		return RelayPacket{}, ErrGroupForwarding
	}
	var headerLen int
	switch data[1] {
	case 2:
		headerLen = 8
	case 4:
		headerLen = 12
	case 7:
		headerLen = 18
	default:
		return RelayPacket{}, ErrGroupForwarding
	}
	if headerLen > len(data) {
		return RelayPacket{}, ErrGroupForwarding
	}
	payload := data[headerLen:]
	if len(payload) < 12 || payload[0]>>6 != 2 {
		return RelayPacket{}, ErrGroupForwarding
	}
	return RelayPacket{Payload: payload, GroupForwarded: true, ForwardingHeaderLen: headerLen}, nil
}

func ClassifyRelayPacket(data []byte) RelayPacketKind {
	if len(data) < 2 {
		return RelayPacketOther
	}
	if data[0]&0xc0 == 0 {
		return RelayPacketStun
	}
	if IsRTCPPacket(data) {
		return RelayPacketRTCP
	}
	if IsRTPVersion2(data) {
		return RelayPacketRTP
	}
	return RelayPacketOther
}
