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

// ErrInvalidXdccCommand reports an XdccCommand that holds a value Rust's types
// rule out: an unknown kind, or pack number 0.
var ErrInvalidXdccCommand = errors.New("invalid XDCC command")

// PackRefKind says how a pack is named.
type PackRefKind uint8

const (
	// PackNumber: a pack number, which is never 0.
	PackNumber PackRefKind = iota
	// PackCrc32: the CRC32 of the pack's file, written "[ABCD1234]".
	PackCrc32
)

// String returns the variant's name, as in the Rust implementation.
func (k PackRefKind) String() string {
	switch k {
	case PackNumber:
		return "Number"
	case PackCrc32:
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

// XdccCommandKind says what a request asks.
type XdccCommandKind uint8

const (
	// XdccSend requests a pack.
	XdccSend XdccCommandKind = iota
	// XdccInfo asks for a pack's metadata.
	XdccInfo
	// XdccList requests a listing.
	XdccList
	// XdccQueue shows this nick's queue position.
	XdccQueue
	// XdccCancel aborts this nick's transfer.
	XdccCancel
	// XdccRemove leaves the queue, or one queue entry.
	XdccRemove
)

// String returns the variant's name, as in the Rust implementation.
func (k XdccCommandKind) String() string {
	switch k {
	case XdccSend:
		return "Send"
	case XdccInfo:
		return "Info"
	case XdccList:
		return "List"
	case XdccQueue:
		return "Queue"
	case XdccCancel:
		return "Cancel"
	case XdccRemove:
		return "Remove"
	default:
		return "Invalid"
	}
}

// XdccCommand is a request to a bot.
type XdccCommand struct {
	// Kind says what is asked.
	Kind XdccCommandKind
	// Pack is the pack, for XdccSend and XdccInfo.
	Pack PackRef
	// Entry is the queue entry for XdccRemove, or 0 to leave the whole queue.
	Entry uint32
}

// XdccCase is the case of the words in a request.
type XdccCase uint8

const (
	// XdccUpper: "XDCC SEND". The default.
	XdccUpper XdccCase = iota
	// XdccLower: "xdcc send".
	XdccLower
)

// String returns the variant's name, as in the Rust implementation.
func (c XdccCase) String() string {
	switch c {
	case XdccUpper:
		return "Upper"
	case XdccLower:
		return "Lower"
	default:
		return "Invalid"
	}
}

// XdccVerb is the word used to request a pack.
type XdccVerb uint8

const (
	// XdccVerbSend: "SEND". The default.
	XdccVerbSend XdccVerb = iota
	// XdccVerbGet: "GET".
	XdccVerbGet
)

// String returns the variant's name, as in the Rust implementation.
func (v XdccVerb) String() string {
	switch v {
	case XdccVerbSend:
		return "Send"
	case XdccVerbGet:
		return "Get"
	default:
		return "Invalid"
	}
}

// XdccPackForm is how a pack number is written.
type XdccPackForm uint8

const (
	// XdccPackHash: "#5". The default.
	XdccPackHash XdccPackForm = iota
	// XdccPackBare: "5".
	XdccPackBare
)

// String returns the variant's name, as in the Rust implementation.
func (f XdccPackForm) String() string {
	switch f {
	case XdccPackHash:
		return "Hash"
	case XdccPackBare:
		return "Bare"
	default:
		return "Invalid"
	}
}

// XdccStyle is the wire form of a request. The zero value is the default,
// "XDCC SEND #<n>".
type XdccStyle struct {
	// Case is the word case.
	Case XdccCase
	// Verb is the request verb.
	Verb XdccVerb
	// PackForm is the pack number form.
	PackForm XdccPackForm
}

// Encode encodes the message text, in a new slice. The only error is
// ErrInvalidXdccCommand.
func (c XdccCommand) Encode(style XdccStyle) ([]byte, error) {
	text := make([]byte, 0, 32)
	text = append(text, "XDCC "...)
	var ok bool
	switch c.Kind {
	case XdccSend:
		if style.Verb == XdccVerbGet {
			text = append(text, "GET "...)
		} else {
			text = append(text, "SEND "...)
		}
		text, ok = pushPack(text, c.Pack, style)
	case XdccInfo:
		text = append(text, "INFO "...)
		text, ok = pushPack(text, c.Pack, style)
	case XdccList:
		text, ok = append(text, "LIST"...), true
	case XdccQueue:
		text, ok = append(text, "QUEUE"...), true
	case XdccCancel:
		text, ok = append(text, "CANCEL"...), true
	case XdccRemove:
		text, ok = append(text, "REMOVE"...), true
		if c.Entry != 0 {
			text = append(text, ' ')
			text = strconv.AppendUint(text, uint64(c.Entry), 10)
		}
	}
	if !ok {
		return nil, ErrInvalidXdccCommand
	}
	if style.Case == XdccLower {
		lowerWords(text)
	}
	return text, nil
}

// ToLine builds the plain PRIVMSG for this request. Errors are
// ErrInvalidXdccCommand or *OutboundError.
func (c XdccCommand) ToLine(bot BotNick, style XdccStyle, budget LineBudget) (OutboundLine, error) {
	text, err := c.Encode(style)
	if err != nil {
		return OutboundLine{}, err
	}
	return Privmsg(bot, text, budget)
}

func pushPack(text []byte, pack PackRef, style XdccStyle) ([]byte, bool) {
	switch pack.Kind {
	case PackNumber:
		if pack.Value == 0 {
			return text, false
		}
		if style.PackForm != XdccPackBare {
			text = append(text, '#')
		}
		return strconv.AppendUint(text, uint64(pack.Value), 10), true
	case PackCrc32:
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
