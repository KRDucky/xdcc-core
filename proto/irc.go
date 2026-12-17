// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"bytes"
	"iter"
)

// IRCErrorKind says why a line is not a message.
type IRCErrorKind uint8

const (
	// IRCForbiddenByte: the line contains CR, LF, or NUL.
	IRCForbiddenByte IRCErrorKind = iota
	// IRCTagsTooLong: the tag section exceeds MaxTagSectionLen.
	IRCTagsTooLong
	// IRCMessageTooLong: the part after the tags exceeds MaxMessageLen.
	IRCMessageTooLong
	// IRCEmptyPrefix: a ':' was not followed by a source.
	IRCEmptyPrefix
	// IRCMissingCommand: there is no command.
	IRCMissingCommand
	// IRCBadCommand: the command is not letters or exactly three digits.
	IRCBadCommand
)

// String returns the kind's name, as in the Rust implementation.
func (k IRCErrorKind) String() string {
	switch k {
	case IRCForbiddenByte:
		return "ForbiddenByte"
	case IRCTagsTooLong:
		return "TagsTooLong"
	case IRCMessageTooLong:
		return "MessageTooLong"
	case IRCEmptyPrefix:
		return "EmptyPrefix"
	case IRCMissingCommand:
		return "MissingCommand"
	case IRCBadCommand:
		return "BadCommand"
	default:
		return "Invalid"
	}
}

// IRCError reports why a line is not a message. It is returned as a value:
// match a kind with errors.Is(err, IRCError{Kind: k}), or read it with
// errors.As and an IRCError target. It is one byte, so returning it allocates
// nothing.
type IRCError struct {
	Kind IRCErrorKind // why the value was refused
}

// Error returns the message text, identical to the Rust Display text.
func (e IRCError) Error() string {
	switch e.Kind {
	case IRCForbiddenByte:
		return "line contains CR, LF, or NUL"
	case IRCTagsTooLong:
		return "tag section is too long"
	case IRCMessageTooLong:
		return "message is too long"
	case IRCEmptyPrefix:
		return "empty message source"
	case IRCMissingCommand:
		return "message has no command"
	case IRCBadCommand:
		return "invalid command"
	default:
		return "invalid IRC message"
	}
}

func ircError(k IRCErrorKind) error { return IRCError{Kind: k} }

// Is reports whether target is an IRCError of the same Kind, so that
// errors.Is(err, IRCError{Kind: k}) matches by kind.
func (e IRCError) Is(target error) bool {
	t, ok := target.(IRCError)
	return ok && t.Kind == e.Kind
}

// ircTag is one IRCv3 tag, with its value still escaped as received.
//
// Key and Value are subslices of the parsed line. The caller must not modify
// the line while the tag is in use.
type ircTag struct {
	// Key is the key, including any '+' or vendor prefix.
	Key []byte
	// Value is the raw value. It is meaningful only if HasValue is set.
	Value []byte
	// HasValue is false if the tag has no '='.
	HasValue bool
}

// ircTags iterates tags lazily, so a long tag section is never collected.
type ircTags struct {
	rest []byte
	more bool
}

// Next returns the next tag, or false when there are no more. Empty tags,
// as in "a;;b", are skipped.
func (t *ircTags) Next() (ircTag, bool) {
	for t.more {
		rest := t.rest
		var tag []byte
		if at := bytes.IndexByte(rest, ';'); at >= 0 {
			tag, t.rest = rest[:at], rest[at+1:]
		} else {
			tag, t.rest, t.more = rest, nil, false
		}
		if len(tag) == 0 {
			continue
		}
		if at := bytes.IndexByte(tag, '='); at >= 0 {
			return ircTag{Key: tag[:at], Value: tag[at+1:], HasValue: true}, true
		}
		return ircTag{Key: tag}, true
	}
	return ircTag{}, false
}

// All returns an iterator over the remaining tags.
func (t ircTags) All() iter.Seq[ircTag] {
	return func(yield func(ircTag) bool) {
		for {
			tag, ok := t.Next()
			if !ok || !yield(tag) {
				return
			}
		}
	}
}

// IRCMessage is one parsed message, without its terminator.
//
// Every byte slice it returns is a subslice of the parsed line. Parsing does
// not copy, and the caller must not modify the line while the message is in
// use. The zero value is not a parsed message.
type IRCMessage struct {
	tags       []byte
	hasTags    bool
	source     []byte
	hasSource  bool
	command    []byte
	params     [maxParams][]byte
	paramCount int
	messageLen int
}

// ParseIRCMessage parses a line with no terminator.
//
// The tag and message budgets are independent, so spare tag space cannot
// lengthen a message. Spaces between fields may repeat. Bytes need not be
// UTF-8. Errors are IRCError values.
func ParseIRCMessage(line []byte) (IRCMessage, error) {
	for _, b := range line {
		if b == '\r' || b == '\n' || b == 0 {
			return IRCMessage{}, ircError(IRCForbiddenByte)
		}
	}
	var m IRCMessage
	message := line
	if len(line) > 0 && line[0] == '@' {
		afterAt := line[1:]
		space := bytes.IndexByte(afterAt, ' ')
		if space < 0 {
			if len(line) > MaxTagSectionLen {
				return IRCMessage{}, ircError(IRCTagsTooLong)
			}
			return IRCMessage{}, ircError(IRCMissingCommand)
		}
		if space+2 > MaxTagSectionLen {
			return IRCMessage{}, ircError(IRCTagsTooLong)
		}
		m.tags, m.hasTags = afterAt[:space], true
		message = afterAt[space+1:]
	}
	if len(message) > MaxMessageLen {
		return IRCMessage{}, ircError(IRCMessageTooLong)
	}
	rest := skipSpaces(message)
	if len(rest) > 0 && rest[0] == ':' {
		source, after := splitWord(rest[1:])
		if len(source) == 0 {
			return IRCMessage{}, ircError(IRCEmptyPrefix)
		}
		m.source, m.hasSource = source, true
		rest = skipSpaces(after)
	}
	command, after := splitWord(rest)
	if len(command) == 0 {
		return IRCMessage{}, ircError(IRCMissingCommand)
	}
	if !isCommand(command) {
		return IRCMessage{}, ircError(IRCBadCommand)
	}
	m.command = command
	m.splitParams(after)
	m.messageLen = len(message)
	return m, nil
}

// tagList returns the tags, in order. Values stay escaped, because no codec here
// reads them.
func (m *IRCMessage) tagList() ircTags { return ircTags{rest: m.tags, more: m.hasTags} }

// Source returns the full source, such as "nick!user@host", if present.
func (m *IRCMessage) Source() ([]byte, bool) { return m.source, m.hasSource }

// SourceNick returns the nick or server name part of the source, if present.
func (m *IRCMessage) SourceNick() ([]byte, bool) {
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
func (m *IRCMessage) Command() []byte { return m.command }

// Params returns the parameters. A trailing parameter is included, without its
// colon. The returned slice aliases m's storage, so m escapes to the heap if
// the result does; NumParams and Param avoid that.
func (m *IRCMessage) Params() [][]byte { return m.params[:m.paramCount] }

// NumParams returns the number of parameters, at most 15.
func (m *IRCMessage) NumParams() int { return m.paramCount }

// Param returns parameter i, or nil if there is no such parameter.
func (m *IRCMessage) Param(i int) []byte {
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
func (m *IRCMessage) MessageLen() int { return m.messageLen }

func skipSpaces(b []byte) []byte {
	i := 0
	for i < len(b) && b[i] == ' ' {
		i++
	}
	return b[i:]
}

func splitWord(b []byte) ([]byte, []byte) {
	end := bytes.IndexByte(b, ' ')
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

func (m *IRCMessage) splitParams(rest []byte) {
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
		if count == maxParams-1 {
			m.params[count] = rest
			m.paramCount = maxParams
			return
		}
		param, after := splitWord(rest)
		m.params[count] = param
		count++
		rest = after
	}
}
