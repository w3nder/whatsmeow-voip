package appdata

import (
	"errors"
	"math"
	"unicode/utf8"
)

const (
	MaxAppDataBytes           = 4096
	MaxReactionBytes          = 256
	AppDataRTPTimestampStride = uint32(50)
)

var (
	ErrMalformed          = errors.New("RTC app-data payload is malformed")
	ErrTooLarge           = errors.New("RTC reaction payload is too large")
	ErrInvalidUTF8        = errors.New("RTC reaction text is not valid UTF-8")
	ErrMissingTransaction = errors.New("RTC reaction transaction id must be non-zero")
)

type CallReaction struct {
	TransactionID uint64
	Emoji         string
}

func EncodeReaction(transactionID uint64, emoji string) ([]byte, error) {
	if transactionID == 0 {
		return nil, ErrMissingTransaction
	}
	if len(emoji) > MaxReactionBytes {
		return nil, ErrTooLarge
	}
	reaction := make([]byte, 0, len(emoji)+8)
	reaction = appendVarintField(reaction, 1, transactionID)
	reaction = appendBytesField(reaction, 2, []byte(emoji))

	message := make([]byte, 0, len(reaction)+4)
	message = appendBytesField(message, 1, reaction)
	payload := make([]byte, 0, len(message)+4)
	payload = appendBytesField(payload, 1, message)
	return payload, nil
}

func DecodeReactions(payload []byte) ([]CallReaction, error) {
	if len(payload) > MaxAppDataBytes {
		return nil, ErrTooLarge
	}
	reactions := []CallReaction{}
	err := visitFields(payload, func(field uint64, wire uint8, value []byte) error {
		if field == 1 && wire == 2 {
			message, err := bytesValue(value)
			if err != nil {
				return err
			}
			reaction, ok, err := decodeMessage(message)
			if err != nil {
				return err
			}
			if ok {
				reactions = append(reactions, reaction)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return reactions, nil
}

func decodeMessage(message []byte) (CallReaction, bool, error) {
	var result CallReaction
	found := false
	err := visitFields(message, func(field uint64, wire uint8, value []byte) error {
		if !found && field == 1 && wire == 2 {
			inner, err := bytesValue(value)
			if err != nil {
				return err
			}
			reaction, err := decodeReaction(inner)
			if err != nil {
				return err
			}
			result = reaction
			found = true
		}
		return nil
	})
	if err != nil {
		return CallReaction{}, false, err
	}
	return result, found, nil
}

func decodeReaction(message []byte) (CallReaction, error) {
	var transactionID uint64
	emoji := ""
	err := visitFields(message, func(field uint64, wire uint8, value []byte) error {
		switch {
		case field == 1 && wire == 0:
			v, err := varintValue(value)
			if err != nil {
				return err
			}
			transactionID = v
		case field == 2 && wire == 2:
			b, err := bytesValue(value)
			if err != nil {
				return err
			}
			if len(b) > MaxReactionBytes {
				return ErrTooLarge
			}
			if !utf8.Valid(b) {
				return ErrInvalidUTF8
			}
			emoji = string(b)
		}
		return nil
	})
	if err != nil {
		return CallReaction{}, err
	}
	if transactionID == 0 {
		return CallReaction{}, ErrMissingTransaction
	}
	return CallReaction{TransactionID: transactionID, Emoji: emoji}, nil
}

func visitFields(data []byte, visit func(field uint64, wire uint8, value []byte) error) error {
	for len(data) > 0 {
		key, keyLen, err := consumeVarint(data)
		if err != nil {
			return err
		}
		data = data[keyLen:]
		field := key >> 3
		wire := uint8(key & 7)
		if field == 0 {
			return ErrMalformed
		}
		var valueLen uint64
		switch wire {
		case 0:
			_, n, err := consumeVarint(data)
			if err != nil {
				return err
			}
			valueLen = uint64(n)
		case 1:
			valueLen = 8
		case 2:
			length, prefix, err := consumeVarint(data)
			if err != nil {
				return err
			}
			if length > math.MaxUint {
				return ErrTooLarge
			}
			total, ok := checkedAdd(uint64(prefix), length)
			if !ok {
				return ErrTooLarge
			}
			valueLen = total
		case 5:
			valueLen = 4
		default:
			return ErrMalformed
		}
		if valueLen > uint64(len(data)) {
			return ErrMalformed
		}
		if err := visit(field, wire, data[:valueLen]); err != nil {
			return err
		}
		data = data[valueLen:]
	}
	return nil
}

func bytesValue(value []byte) ([]byte, error) {
	length, prefix, err := consumeVarint(value)
	if err != nil {
		return nil, err
	}
	if length > math.MaxUint {
		return nil, ErrTooLarge
	}
	end, ok := checkedAdd(uint64(prefix), length)
	if !ok {
		return nil, ErrTooLarge
	}
	if end > uint64(len(value)) {
		return nil, ErrMalformed
	}
	return value[prefix:end], nil
}

func varintValue(value []byte) (uint64, error) {
	v, _, err := consumeVarint(value)
	return v, err
}

func checkedAdd(a, b uint64) (uint64, bool) {
	sum := a + b
	return sum, sum >= a && sum <= math.MaxUint
}

func consumeVarint(data []byte) (uint64, int, error) {
	var value uint64
	for index, b := range data {
		if index >= 10 {
			break
		}
		if index == 9 && b > 1 {
			return 0, 0, ErrMalformed
		}
		value |= uint64(b&0x7f) << (uint(index) * 7)
		if b&0x80 == 0 {
			return value, index + 1, nil
		}
	}
	return 0, 0, ErrMalformed
}

func appendVarint(out []byte, value uint64) []byte {
	for value >= 0x80 {
		out = append(out, byte(value)&0x7f|0x80)
		value >>= 7
	}
	return append(out, byte(value))
}

func appendVarintField(out []byte, field, value uint64) []byte {
	out = appendVarint(out, field<<3)
	return appendVarint(out, value)
}

func appendBytesField(out []byte, field uint64, value []byte) []byte {
	out = appendVarint(out, field<<3|2)
	out = appendVarint(out, uint64(len(value)))
	return append(out, value...)
}
