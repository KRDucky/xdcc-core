// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"errors"
	"strconv"
)

// XDCC request builders.
//
// No specification exists. The commands are iroffer-dinoex behaviour, and other
// bot families are unverified (PROTOCOL_SPEC.md §5), so the form is a value a
// profile can change.

// ErrInvalidXDCCCommand reports an XDCCCommand that holds a value Rust's types
// rule out: an unknown kind, or pack number 0.
var ErrInvalidXDCCCommand = errors.New("invalid XDCC command")

// PackRefKind says how a pack is named.
type PackRefKind uint8

const (
	// PackNumber: a pack number, which is never 0.
	PackNumber PackRefKind = iota
	// PackCRC32: the CRC32 of the pack's file, written "[ABCD1234]".
	PackCRC32
)

// String returns the variant's name, as in the Rust implementation.
func (k PackRefKind) String() string {
	switch k {
	case PackNumber:
		return "Number"
	case PackCRC32:
		return "Crc32"
	default:
		return "Invalid"
	}
}

// PackRef names a pack, by number or by the CRC32 of its file.
type PackRef struct {
	// Kind says what Value is.
	Kind PackRefKind
	// Value is the pack number, which must not be 0, or the CRC32.
	Value uint32
}

// XDCCCommandKind says what a request asks.
type XDCCCommandKind uint8

const (
	// XDCCSend requests a pack.
	XDCCSend XDCCCommandKind = iota
	// XDCCInfo asks for a pack's metadata.
	XDCCInfo
	// XDCCList requests a listing.
	XDCCList
	// XDCCQueue shows this nick's queue position.
	XDCCQueue
	// XDCCCancel aborts this nick's transfer.
	XDCCCancel
	// XDCCRemove leaves the queue, or one queue entry.
	XDCCRemove
)

// String returns the variant's name, as in the Rust implementation.
func (k XDCCCommandKind) String() string {
	switch k {
	case XDCCSend:
		return "Send"
	case XDCCInfo:
		return "Info"
	case XDCCList:
		return "List"
	case XDCCQueue:
		return "Queue"
	case XDCCCancel:
		return "Cancel"
	case XDCCRemove:
		return "Remove"
	default:
		return "Invalid"
	}
}

// XDCCCommand is a request to a bot.
type XDCCCommand struct {
	// Kind says what is asked.
	Kind XDCCCommandKind
	// Pack is the pack, for XDCCSend and XDCCInfo.
	Pack PackRef
	// Entry is the queue entry for XDCCRemove, or 0 to leave the whole queue.
	Entry uint32
}

// XDCCCase is the case of the words in a request.
type XDCCCase uint8

const (
	// XDCCUpper: "XDCC SEND". The default.
	XDCCUpper XDCCCase = iota
	// XDCCLower: "xdcc send".
	XDCCLower
)

// String returns the variant's name, as in the Rust implementation.
func (c XDCCCase) String() string {
	switch c {
	case XDCCUpper:
		return "Upper"
	case XDCCLower:
		return "Lower"
	default:
		return "Invalid"
	}
}

// XDCCVerb is the word used to request a pack.
type XDCCVerb uint8

const (
	// XDCCVerbSend: "SEND". The default.
	XDCCVerbSend XDCCVerb = iota
	// XDCCVerbGet: "GET".
	XDCCVerbGet
)

// String returns the variant's name, as in the Rust implementation.
func (v XDCCVerb) String() string {
	switch v {
	case XDCCVerbSend:
		return "Send"
	case XDCCVerbGet:
		return "Get"
	default:
		return "Invalid"
	}
}

// XDCCPackForm is how a pack number is written.
type XDCCPackForm uint8

const (
	// XDCCPackHash: "#5". The default.
	XDCCPackHash XDCCPackForm = iota
	// XDCCPackBare: "5".
	XDCCPackBare
)

// String returns the variant's name, as in the Rust implementation.
func (f XDCCPackForm) String() string {
	switch f {
	case XDCCPackHash:
		return "Hash"
	case XDCCPackBare:
		return "Bare"
	default:
		return "Invalid"
	}
}

// XDCCStyle is the wire form of a request. The zero value is the default,
// "XDCC SEND #<n>".
type XDCCStyle struct {
	// Case is the word case.
	Case XDCCCase
	// Verb is the request verb.
	Verb XDCCVerb
	// PackForm is the pack number form.
	PackForm XDCCPackForm
}

// Encode encodes the message text, in a new slice. The only error is
// ErrInvalidXDCCCommand.
func (c XDCCCommand) Encode(style XDCCStyle) ([]byte, error) {
	text := make([]byte, 0, 32)
	text = append(text, "XDCC "...)
	var ok bool
	switch c.Kind {
	case XDCCSend:
		if style.Verb == XDCCVerbGet {
			text = append(text, "GET "...)
		} else {
			text = append(text, "SEND "...)
		}
		text, ok = pushPack(text, c.Pack, style)
	case XDCCInfo:
		text = append(text, "INFO "...)
		text, ok = pushPack(text, c.Pack, style)
	case XDCCList:
		text, ok = append(text, "LIST"...), true
	case XDCCQueue:
		text, ok = append(text, "QUEUE"...), true
	case XDCCCancel:
		text, ok = append(text, "CANCEL"...), true
	case XDCCRemove:
		text, ok = append(text, "REMOVE"...), true
		if c.Entry != 0 {
			text = append(text, ' ')
			text = strconv.AppendUint(text, uint64(c.Entry), 10)
		}
	}
	if !ok {
		return nil, ErrInvalidXDCCCommand
	}
	if style.Case == XDCCLower {
		lowerWords(text)
	}
	return text, nil
}

// ToLine builds the plain PRIVMSG for this request. Errors are
// ErrInvalidXDCCCommand or an OutboundError.
func (c XDCCCommand) ToLine(bot BotNick, style XDCCStyle, budget LineBudget) (OutboundLine, error) {
	text, err := c.Encode(style)
	if err != nil {
		return OutboundLine{}, err
	}
	return Privmsg(bot, text, budget)
}

func pushPack(text []byte, pack PackRef, style XDCCStyle) ([]byte, bool) {
	switch pack.Kind {
	case PackNumber:
		if pack.Value == 0 {
			return text, false
		}
		if style.PackForm != XDCCPackBare {
			text = append(text, '#')
		}
		return strconv.AppendUint(text, uint64(pack.Value), 10), true
	case PackCRC32:
		const hex = "0123456789ABCDEF"
		text = append(text, '[')
		for shift := 28; shift >= 0; shift -= 4 {
			text = append(text, hex[pack.Value>>uint(shift)&0xF])
		}
		return append(text, ']'), true
	default:
		return text, false
	}
}

// lowerWords lowers everything but a bracketed CRC, whose case is a value.
func lowerWords(text []byte) {
	for i, b := range text {
		if b == '[' {
			return
		}
		text[i] = CaseMappingASCII.Fold(b)
	}
}
