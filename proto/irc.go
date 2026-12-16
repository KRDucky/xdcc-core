// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import "iter"

// IrcErrorKind says why a line is not a message.
type IrcErrorKind uint8

const (
	// IrcForbiddenByte: the line contains CR, LF, or NUL.
	IrcForbiddenByte IrcErrorKind = iota
	// IrcTagsTooLong: the tag section exceeds MaxTagSectionLen.
	IrcTagsTooLong
	// IrcMessageTooLong: the part after the tags exceeds MaxMessageLen.
	IrcMessageTooLong
	// IrcEmptyPrefix: a ':' was not followed by a source.
	IrcEmptyPrefix
	// IrcMissingCommand: there is no command.
	IrcMissingCommand
	// IrcBadCommand: the command is not letters or exactly three digits.
	IrcBadCommand
)

// String returns the kind's name, as in the Rust implementation.
func (k IrcErrorKind) String() string {
	switch k {
	case IrcForbiddenByte:
		return "ForbiddenByte"
	case IrcTagsTooLong:
		return "TagsTooLong"
	case IrcMessageTooLong:
		return "MessageTooLong"
	case IrcEmptyPrefix:
		return "EmptyPrefix"
	case IrcMissingCommand:
		return "MissingCommand"
	case IrcBadCommand:
		return "BadCommand"
	default:
		return "Invalid"
	}
}

// IrcError reports why a line is not a message. Use errors.As with a
// *IrcError target. Returned errors are shared values and must not be
// modified.
type IrcError struct {
	Kind IrcErrorKind // why the value was refused
}

// Error returns the message text, identical to the Rust Display text.
func (e *IrcError) Error() string {
	switch e.Kind {
	case IrcForbiddenByte:
		return "line contains CR, LF, or NUL"
	case IrcTagsTooLong:
		return "tag section is too long"
	case IrcMessageTooLong:
		return "message is too long"
	case IrcEmptyPrefix:
		return "empty message source"
	case IrcMissingCommand:
		return "message has no command"
	case IrcBadCommand:
		return "invalid command"
	default:
		return "invalid IRC message"
	}
}

// Static values, so a refused line allocates nothing.
var ircErrors = [...]IrcError{{IrcForbiddenByte}, {IrcTagsTooLong}, {IrcMessageTooLong},
	{IrcEmptyPrefix}, {IrcMissingCommand}, {IrcBadCommand}}

func ircError(k IrcErrorKind) error { return &ircErrors[k] }

// Tag is one IRCv3 tag, with its value still escaped as received.
//
// Key and Value are subslices of the parsed line. The caller must not modify
// the line while the tag is in use.
type Tag struct {
	// Key is the key, including any '+' or vendor prefix.
	Key []byte
	// Value is the raw value. It is meaningful only if HasValue is set.
	Value []byte
	// HasValue is false if the tag has no '='.
	HasValue bool
}

// Tags iterates tags lazily, so a long tag section is never collected.
type Tags struct {
	rest []byte
	more bool
}

// Next returns the next tag, or false when there are no more. Empty tags,
// as in "a;;b", are skipped.
func (t *Tags) Next() (Tag, bool) {
	for t.more {
		rest := t.rest
		var tag []byte
		if at := indexByte(rest, ';'); at >= 0 {
			tag, t.rest = rest[:at], rest[at+1:]
		} else {
			tag, t.rest, t.more = rest, nil, false
		}
		if len(tag) == 0 {
			continue
		}
		if at := indexByte(tag, '='); at >= 0 {
			return Tag{Key: tag[:at], Value: tag[at+1:], HasValue: true}, true
		}
		return Tag{Key: tag}, true
	}
	return Tag{}, false
}

// All returns an iterator over the remaining tags.
func (t Tags) All() iter.Seq[Tag] {
	return func(yield func(Tag) bool) {
		for {
			tag, ok := t.Next()
			if !ok || !yield(tag) {
				return
			}
		}
	}
}

// IrcMessage is one parsed message, without its terminator.
//
// Every byte slice it returns is a subslice of the parsed line. Parsing does
// not copy, and the caller must not modify the line while the message is in
// use. The zero value is not a parsed message.
type IrcMessage struct {
	tags       []byte
	hasTags    bool
	source     []byte
	hasSource  bool
	command    []byte
	params     [MaxParams][]byte
	paramCount int
	messageLen int
}

// ParseIrcMessage parses a line with no terminator.
//
// The tag and message budgets are independent, so spare tag space cannot
// lengthen a message. Spaces between fields may repeat. Bytes need not be
// UTF-8. Errors are *IrcError.
func ParseIrcMessage(line []byte) (IrcMessage, error) {
	for _, b := range line {
		if b == '\r' || b == '\n' || b == 0 {
			return IrcMessage{}, ircError(IrcForbiddenByte)
		}
	}
	var m IrcMessage
	message := line
	if len(line) > 0 && line[0] == '@' {
		afterAt := line[1:]
		space := indexByte(afterAt, ' ')
		if space < 0 {
			if len(line) > MaxTagSectionLen {
				return IrcMessage{}, ircError(IrcTagsTooLong)
			}
			return IrcMessage{}, ircError(IrcMissingCommand)
		}
		if space+2 > MaxTagSectionLen {
			return IrcMessage{}, ircError(IrcTagsTooLong)
		}
		m.tags, m.hasTags = afterAt[:space], true
		message = afterAt[space+1:]
	}
	if len(message) > MaxMessageLen {
		return IrcMessage{}, ircError(IrcMessageTooLong)
	}
	rest := skipSpaces(message)
	if len(rest) > 0 && rest[0] == ':' {
		source, after := splitWord(rest[1:])
		if len(source) == 0 {
			return IrcMessage{}, ircError(IrcEmptyPrefix)
		}
		m.source, m.hasSource = source, true
		rest = skipSpaces(after)
	}
	command, after := splitWord(rest)
	if len(command) == 0 {
		return IrcMessage{}, ircError(IrcMissingCommand)
	}
	if !isCommand(command) {
		return IrcMessage{}, ircError(IrcBadCommand)
	}
	m.command = command
	m.splitParams(after)
	m.messageLen = len(message)
	return m, nil
}

// Tags returns the tags, in order. Values stay escaped, because no codec here
// reads them.
func (m *IrcMessage) Tags() Tags { return Tags{rest: m.tags, more: m.hasTags} }

// Source returns the full source, such as "nick!user@host", if present.
func (m *IrcMessage) Source() ([]byte, bool) { return m.source, m.hasSource }

// SourceNick returns the nick or server name part of the source, if present.
func (m *IrcMessage) SourceNick() ([]byte, bool) {
	if !m.hasSource {
		return nil, false
	}
	for i, b := range m.source {
		if b == '!' || b == '@' {
			return m.source[:i], true
		}
	}
	return m.source, true
}

// Command returns the command, in the case received.
func (m *IrcMessage) Command() []byte { return m.command }

// Params returns the parameters. A trailing parameter is included, without its
// colon. The returned slice aliases m's storage, so m escapes to the heap if
// the result does; NumParams and Param avoid that.
func (m *IrcMessage) Params() [][]byte { return m.params[:m.paramCount] }

// NumParams returns the number of parameters, at most MaxParams.
func (m *IrcMessage) NumParams() int { return m.paramCount }

// Param returns parameter i, or nil if there is no such parameter.
func (m *IrcMessage) Param(i int) []byte {
	if i < 0 || i >= m.paramCount {
		return nil
	}
	return m.params[i]
}

// MessageLen returns the number of bytes outside the tag section, without
// CRLF.
//
// This is what a server's 512-byte limit acts on, so it is the length to
// compare with a truncation threshold.
func (m *IrcMessage) MessageLen() int { return m.messageLen }

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

func skipSpaces(b []byte) []byte {
	i := 0
	for i < len(b) && b[i] == ' ' {
		i++
	}
	return b[i:]
}

func splitWord(b []byte) ([]byte, []byte) {
	end := indexByte(b, ' ')
	if end < 0 {
		end = len(b)
	}
	return b[:end], b[end:]
}

func isCommand(command []byte) bool {
	alpha := true
	digits := len(command) == 3
	for _, b := range command {
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z') {
			alpha = false
		}
		if b < '0' || b > '9' {
			digits = false
		}
	}
	return alpha || digits
}

func (m *IrcMessage) splitParams(rest []byte) {
	count := 0
	for {
		rest = skipSpaces(rest)
		if len(rest) == 0 {
			m.paramCount = count
			return
		}
		if rest[0] == ':' {
			m.params[count] = rest[1:]
			m.paramCount = count + 1
			return
		}
		if count == MaxParams-1 {
			m.params[count] = rest
			m.paramCount = MaxParams
			return
		}
		param, after := splitWord(rest)
		m.params[count] = param
		count++
		rest = after
	}
}
