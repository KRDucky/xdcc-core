// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"bytes"
	"math"
	"strconv"
	"strings"

	"github.com/KRDucky/xdcc-core/internal/rawline"
)

func init() { rawline.Register(newOutboundLine) }

// Validated outbound lines, with an explicit length budget.

const (
	privmsgHead      = "PRIVMSG "
	privmsgSeparator = " :"
)

// lineBudgetDefaultReserved is reserved when the relayed source is unknown.
//
// This allows ':' plus a 30-byte nick, '!', a 12-byte user, '@', a 63-byte
// host, and a space. These are common limits, not guarantees.
const lineBudgetDefaultReserved = 109

// LineBudget says how many bytes of an outbound line a client may use.
//
// A server relays a line with ":nick!user@host " in front, and the 512-byte
// limit applies to the relayed form. So the sender's own budget is smaller than
// 510, by an amount it may not know exactly.
//
// The zero value is the default budget, which reserves 109 bytes: ':' plus a
// 30-byte nick, '!', a 12-byte user, '@', a 63-byte host, and a space. These
// are common limits, not guarantees. Budgets compare with ==.
type LineBudget struct {
	// delta is the reservation minus lineBudgetDefaultReserved, so that the
	// zero value is the default.
	delta int
}

// lineBudgetReserving reserves a fixed number of bytes. A negative number
// counts as 0.
func lineBudgetReserving(reserved int) LineBudget {
	return LineBudget{delta: max(reserved, 0) - lineBudgetDefaultReserved}
}

// lineBudgetForSource reserves exactly what a known source needs, such as
// "nick!user@host".
func lineBudgetForSource(source []byte) LineBudget {
	n := len(source)
	if n > math.MaxInt-2 {
		return lineBudgetReserving(math.MaxInt)
	}
	return lineBudgetReserving(n + 2)
}

// DefaultLineBudget returns the default budget, which is the zero value.
func DefaultLineBudget() LineBudget { return LineBudget{} }

// Reserved returns the number of bytes reserved.
func (b LineBudget) Reserved() int { return b.delta + lineBudgetDefaultReserved }

// Limit returns the longest line, without CRLF, that fits this budget.
func (b LineBudget) Limit() int { return max(MaxMessageLen-b.Reserved(), 0) }

// OutboundErrorKind says why an outbound value was refused.
type OutboundErrorKind uint8

const (
	// OutboundEmpty: the line or nick is empty.
	OutboundEmpty OutboundErrorKind = iota
	// OutboundForbiddenByte: a value contains a byte it must not carry, such
	// as CR, LF, or NUL.
	OutboundForbiddenByte
	// OutboundTagged: a line starts with '@'. This package sends no tags.
	OutboundTagged
	// OutboundBadNick: the nick is not usable as a single target.
	OutboundBadNick
	// OutboundTooLong: the line is longer than the budget allows. Len and
	// Limit are set.
	OutboundTooLong
)

// String returns the kind's name, as in the Rust implementation.
func (k OutboundErrorKind) String() string {
	switch k {
	case OutboundEmpty:
		return "Empty"
	case OutboundForbiddenByte:
		return "ForbiddenByte"
	case OutboundTagged:
		return "Tagged"
	case OutboundBadNick:
		return "BadNick"
	case OutboundTooLong:
		return "TooLong"
	default:
		return "Invalid"
	}
}

// OutboundError reports why an outbound value was refused. Nothing is ever
// truncated to fit. It is returned as a value: match a kind with
// errors.Is(err, OutboundError{Kind: k}), or read it, with Len and Limit, with
// errors.As and an OutboundError target. Only an OutboundTooLong refusal
// allocates, to box its Len and Limit.
type OutboundError struct {
	Kind OutboundErrorKind // why the value was refused
	// Len is the line's length, for OutboundTooLong.
	Len int
	// Limit is the budget's limit, for OutboundTooLong.
	Limit int
}

// Error returns the message text, identical to the Rust Display text.
func (e OutboundError) Error() string {
	switch e.Kind {
	case OutboundEmpty:
		return "empty outbound value"
	case OutboundForbiddenByte:
		return "outbound value contains a forbidden byte"
	case OutboundTagged:
		return "outbound tags are not supported"
	case OutboundBadNick:
		return "invalid nick"
	case OutboundTooLong:
		return "outbound line of " + strconv.Itoa(e.Len) + " bytes exceeds the limit of " + strconv.Itoa(e.Limit)
	default:
		return "invalid outbound value"
	}
}

// Is reports whether target is an OutboundError of the same Kind, so that
// errors.Is(err, OutboundError{Kind: k}) matches by kind. Len and Limit are
// not compared: they describe one refusal, and a caller asking whether a line
// was too long does not know them. Use errors.As to read them.
func (e OutboundError) Is(target error) bool {
	t, ok := target.(OutboundError)
	return ok && t.Kind == e.Kind
}

// outboundError returns a refusal without Len and Limit. Each value is a
// constant literal, which Go boxes into read-only data, so a refused value
// allocates nothing; a 24-byte value built from a variable would be boxed on
// the heap.
func outboundError(k OutboundErrorKind) error {
	switch k {
	case OutboundEmpty:
		return OutboundError{Kind: OutboundEmpty}
	case OutboundForbiddenByte:
		return OutboundError{Kind: OutboundForbiddenByte}
	case OutboundTagged:
		return OutboundError{Kind: OutboundTagged}
	case OutboundBadNick:
		return OutboundError{Kind: OutboundBadNick}
	default:
		return OutboundError{Kind: k}
	}
}

// tooLong is the only refusal that allocates: its error value.
func tooLong(n, limit int) error {
	return OutboundError{Kind: OutboundTooLong, Len: n, Limit: limit}
}

// OutboundLine is a line safe to send, without its terminator.
//
// Only the builders (Privmsg, CTCPPrivmsg, XDCCCommand.ToLine) make a valid
// line. The zero value is invalid and IsZero reports it. A line is immutable:
// it keeps its bytes in a string, and every accessor returns a copy, so no
// caller can change what a validated line sends.
type OutboundLine struct {
	line string
}

// newOutboundLine validates a line, refusing CR, LF, NUL, tags, and anything
// over budget. It copies line. Errors are OutboundError values. It is not
// exported: a host sends through the client, which builds its lines with
// Privmsg, CTCPPrivmsg and XDCCCommand.ToLine. This module's tests and tools
// reach it through internal/rawline.
func newOutboundLine(line []byte, budget LineBudget) (OutboundLine, error) {
	if err := checkLine(line, budget); err != nil {
		return OutboundLine{}, err
	}
	return OutboundLine{line: string(line)}, nil
}

// IsZero reports whether l is the invalid zero value.
func (l OutboundLine) IsZero() bool { return len(l.line) == 0 }

// Bytes returns a copy of the line without its terminator, or nil for the zero
// value. Changing the copy does not change the line.
func (l OutboundLine) Bytes() []byte {
	if l.line == "" {
		return nil
	}
	return []byte(l.line)
}

// ToWire returns the bytes to write, in a new slice. Lines are always sent
// with CRLF.
func (l OutboundLine) ToWire() []byte {
	wire := make([]byte, 0, len(l.line)+2)
	wire = append(wire, l.line...)
	return append(wire, '\r', '\n')
}

// Equal reports whether two lines have identical bytes.
func (l OutboundLine) Equal(o OutboundLine) bool { return l.line == o.line }

// String renders the line with non-printable bytes escaped, for logs.
func (l OutboundLine) String() string { return "OutboundLine(" + escapeASCII(l.line) + ")" }

func hasLineBreakOrNul(b []byte) bool {
	for _, c := range b {
		if c == '\r' || c == '\n' || c == 0 {
			return true
		}
	}
	return false
}

func checkLine(line []byte, budget LineBudget) error {
	if len(line) == 0 {
		return outboundError(OutboundEmpty)
	}
	if hasLineBreakOrNul(line) {
		return outboundError(OutboundForbiddenByte)
	}
	if line[0] == '@' {
		return outboundError(OutboundTagged)
	}
	if len(line) > budget.Limit() {
		return tooLong(len(line), budget.Limit())
	}
	return nil
}

// botNickMaxLen is the longest nick ParseBotNick accepts.
const botNickMaxLen = 64

// BotNick is a nick that is safe to use as a message target.
//
// Only ParseBotNick makes a valid BotNick. The zero value is invalid: IsZero
// reports it, and the builders refuse it as OutboundEmpty. A nick is
// immutable: Bytes returns a copy.
type BotNick struct {
	nick string
}

// ParseBotNick accepts one nick of 1 to 64 bytes. It copies nick. A longer
// nick is refused as OutboundBadNick.
//
// ASCII control bytes, including DEL, are refused as OutboundForbiddenByte.
// Otherwise the nick must follow the RFC 2812 nickname grammar, without its
// length limit: a letter or one of [ ] \ ` _ ^ { | } first, then letters,
// digits, those, and '-'. So nothing that would address something else is
// accepted: no list, mask, channel or STATUSMSG prefix (#, &, +, !, %, ~, @),
// user%host or user@host form, server name, or ':'. Bytes above 0x7F are
// allowed anywhere, since some networks allow non-ASCII nicks and a nick need
// not be UTF-8. Errors are OutboundError values.
func ParseBotNick(nick []byte) (BotNick, error) {
	if len(nick) == 0 {
		return BotNick{}, outboundError(OutboundEmpty)
	}
	if len(nick) > botNickMaxLen {
		return BotNick{}, outboundError(OutboundBadNick)
	}
	for _, b := range nick {
		if b < 0x20 || b == 0x7F {
			return BotNick{}, outboundError(OutboundForbiddenByte)
		}
	}
	if !isNickStart(nick[0]) {
		return BotNick{}, outboundError(OutboundBadNick)
	}
	for _, b := range nick[1:] {
		if !isNickStart(b) && (b < '0' || b > '9') && b != '-' {
			return BotNick{}, outboundError(OutboundBadNick)
		}
	}
	return BotNick{nick: string(nick)}, nil
}

// isNickStart reports a byte that may start a nick: an ASCII letter, an RFC
// 2812 special ([ ] \ ` _ ^ { | }), or any byte above 0x7F.
func isNickStart(b byte) bool {
	switch {
	case b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z', b >= 0x80:
		return true
	}
	switch b {
	case '[', ']', '\\', '`', '_', '^', '{', '|', '}':
		return true
	}
	return false
}

// IsZero reports whether n is the invalid zero value.
func (n BotNick) IsZero() bool { return len(n.nick) == 0 }

// Bytes returns a copy of the nick's bytes, or nil for the zero value.
func (n BotNick) Bytes() []byte {
	if n.nick == "" {
		return nil
	}
	return []byte(n.nick)
}

// Equal reports whether two nicks have identical bytes.
func (n BotNick) Equal(o BotNick) bool { return n.nick == o.nick }

// String renders the nick with non-printable bytes escaped, for logs.
func (n BotNick) String() string { return "BotNick(" + escapeASCII(n.nick) + ")" }

// lineLen is the length of "PRIVMSG <bot> :<body>", or false if it overflows.
func lineLen(bot, body int) (int, bool) {
	n := len(privmsgHead)
	for _, part := range [...]int{bot, len(privmsgSeparator), body} {
		if part < 0 || n > math.MaxInt-part {
			return 0, false
		}
		n += part
	}
	return n, true
}

// messageLine builds the line only after it is known to fit, so a refused
// body costs nothing beyond a TooLong error value.
func messageLine(bot BotNick, body []byte, budget LineBudget) (OutboundLine, error) {
	if bot.IsZero() {
		return OutboundLine{}, outboundError(OutboundEmpty)
	}
	if hasLineBreakOrNul(body) {
		return OutboundLine{}, outboundError(OutboundForbiddenByte)
	}
	limit := budget.Limit()
	n, ok := lineLen(len(bot.nick), len(body))
	if !ok {
		n = math.MaxInt
	}
	if n > limit {
		return OutboundLine{}, tooLong(n, limit)
	}
	var line strings.Builder
	line.Grow(n)
	line.WriteString(privmsgHead)
	line.WriteString(bot.nick)
	line.WriteString(privmsgSeparator)
	line.Write(body)
	return OutboundLine{line: line.String()}, nil
}

// Privmsg builds a PRIVMSG of plain text. Empty text is refused as
// OutboundEmpty, since servers answer "PRIVMSG bot :" with ERR_NOTEXTTOSEND,
// and a 0x01 in text is refused. Errors are OutboundError values.
func Privmsg(bot BotNick, text []byte, budget LineBudget) (OutboundLine, error) {
	if len(text) == 0 {
		return OutboundLine{}, outboundError(OutboundEmpty)
	}
	if bytes.IndexByte(text, ctcpDelimiter) >= 0 {
		return OutboundLine{}, outboundError(OutboundForbiddenByte)
	}
	return messageLine(bot, text, budget)
}

// CTCPPrivmsg builds a PRIVMSG from a CTCP body made by DCCMessage.Encode or
// EncodePassiveReply. It is the Rust ctcp_privmsg.
//
// The body must be one complete delimited CTCP message. Errors are
// OutboundError values.
func CTCPPrivmsg(bot BotNick, body []byte, budget LineBudget) (OutboundLine, error) {
	delimiters := 0
	for _, b := range body {
		if b == ctcpDelimiter {
			delimiters++
		}
	}
	if delimiters != 2 || body[0] != ctcpDelimiter || body[len(body)-1] != ctcpDelimiter {
		return OutboundLine{}, outboundError(OutboundForbiddenByte)
	}
	return messageLine(bot, body, budget)
}
