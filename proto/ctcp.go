// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import "bytes"

// CTCP extraction and encoding, with no quoting layer in either direction.

const ctcpDelimiter = 0x01

// defaultTruncationThreshold is the line length treated as possibly cut by a
// server, without CRLF.
const defaultTruncationThreshold = 480

// LineContext records how long the carrying line was.
//
// Every CTCP parse needs this, so the evidence for SuspectedTruncation cannot
// be lost between the IRC layer and the DCC layer.
//
// The zero value has a threshold of 0, so it always reports a line near the
// limit, which is the cautious reading. Use NewLineContext.
type LineContext struct {
	messageLen int
	threshold  int
}

// NewLineContext uses messageLen bytes outside the tag section, without CRLF,
// and a truncation threshold of 480 bytes. A negative length counts as 0.
func NewLineContext(messageLen int) LineContext {
	return LineContext{messageLen: max(messageLen, 0), threshold: defaultTruncationThreshold}
}

// LineContextOf reads the length from a parsed message.
func LineContextOf(m *IRCMessage) LineContext { return NewLineContext(m.MessageLen()) }

// withThreshold replaces the threshold. A negative threshold counts as 0.
func (c LineContext) withThreshold(threshold int) LineContext {
	c.threshold = max(threshold, 0)
	return c
}

// NearLimit reports whether the line reached the threshold. Tags never count.
func (c LineContext) NearLimit() bool { return c.messageLen >= c.threshold }

// CTCPErrorKind says why a message body is not usable CTCP.
type CTCPErrorKind uint8

const (
	// CTCPNotCTCP: the first byte is not 0x01. An embedded delimiter is plain text.
	CTCPNotCTCP CTCPErrorKind = iota
	// CTCPEmptyTag: there is no tag after the delimiter.
	CTCPEmptyTag
	// CTCPForbiddenByte: the body contains CR, LF, or NUL.
	CTCPForbiddenByte
	// CTCPTooLong: the body exceeds MaxMessageLen.
	CTCPTooLong
)

// String returns the kind's name, as in the Rust implementation.
func (k CTCPErrorKind) String() string {
	switch k {
	case CTCPNotCTCP:
		return "NotCtcp"
	case CTCPEmptyTag:
		return "EmptyTag"
	case CTCPForbiddenByte:
		return "ForbiddenByte"
	case CTCPTooLong:
		return "TooLong"
	default:
		return "Invalid"
	}
}

// CTCPError reports why a message body is not usable CTCP. It is returned as a
// value: match a kind with errors.Is(err, CTCPError{Kind: k}), or read it
// with errors.As and a CTCPError target. It is one byte, so returning it
// allocates nothing.
type CTCPError struct {
	Kind CTCPErrorKind // why the value was refused
}

// Error returns the message text, identical to the Rust Display text.
func (e CTCPError) Error() string {
	switch e.Kind {
	case CTCPNotCTCP:
		return "not a CTCP message"
	case CTCPEmptyTag:
		return "empty CTCP tag"
	case CTCPForbiddenByte:
		return "CTCP body contains CR, LF, or NUL"
	case CTCPTooLong:
		return "CTCP body is too long"
	default:
		return "invalid CTCP message"
	}
}

func ctcpError(k CTCPErrorKind) error { return CTCPError{Kind: k} }

// Is reports whether target is a CTCPError of the same Kind, so that
// errors.Is(err, CTCPError{Kind: k}) matches by kind.
func (e CTCPError) Is(target error) bool {
	t, ok := target.(CTCPError)
	return ok && t.Kind == e.Kind
}

// CTCP is one CTCP message.
//
// Its byte slices are subslices of the parsed body. The caller must not modify
// the body while the value is in use. Only ParseCTCP makes a meaningful CTCP;
// the zero value has an empty tag, which ParseDCC refuses as not DCC.
type CTCP struct {
	tag            []byte
	args           []byte
	finalDelimiter bool
	nearLimit      bool
}

// Tag returns the tag, in the case received. Compare it ignoring ASCII case.
func (c CTCP) Tag() []byte { return c.tag }

// Args returns the bytes after the tag and its separating space.
func (c CTCP) Args() []byte { return c.args }

// FinalDelimiter reports whether the closing 0x01 was present.
func (c CTCP) FinalDelimiter() bool { return c.finalDelimiter }

// NearLimit reports whether the carrying line reached the truncation threshold.
func (c CTCP) NearLimit() bool { return c.nearLimit }

// ParseCTCP parses a PRIVMSG or NOTICE body.
//
// The body ends at the next 0x01 or at the end of the message, and anything
// after that delimiter is ignored. Low-level and CTCP-level quoting are not
// applied. Errors are CTCPError values.
func ParseCTCP(body []byte, line LineContext) (CTCP, error) {
	if len(body) == 0 || body[0] != ctcpDelimiter {
		return CTCP{}, ctcpError(CTCPNotCTCP)
	}
	if len(body) > MaxMessageLen {
		return CTCP{}, ctcpError(CTCPTooLong)
	}
	for _, b := range body {
		if b == '\r' || b == '\n' || b == 0 {
			return CTCP{}, ctcpError(CTCPForbiddenByte)
		}
	}
	rest := body[1:]
	end := bytes.IndexByte(rest, ctcpDelimiter)
	content := rest
	if end >= 0 {
		content = rest[:end]
	}
	tag, args := content, content[len(content):]
	if space := bytes.IndexByte(content, ' '); space >= 0 {
		tag, args = content[:space], content[space+1:]
	}
	if len(tag) == 0 {
		return CTCP{}, ctcpError(CTCPEmptyTag)
	}
	return CTCP{tag: tag, args: args, finalDelimiter: end >= 0, nearLimit: line.NearLimit()}, nil
}

// CTCPEncodeErrorKind says why a CTCP body cannot be built.
type CTCPEncodeErrorKind uint8

const (
	// CTCPEncodeBadTag: the tag is empty or contains a space.
	CTCPEncodeBadTag CTCPEncodeErrorKind = iota
	// CTCPEncodeForbiddenByte: a field contains 0x01, CR, LF, or NUL.
	CTCPEncodeForbiddenByte
	// CTCPEncodeTooLong: the body would exceed MaxMessageLen.
	CTCPEncodeTooLong
)

// String returns the kind's name, as in the Rust implementation.
func (k CTCPEncodeErrorKind) String() string {
	switch k {
	case CTCPEncodeBadTag:
		return "BadTag"
	case CTCPEncodeForbiddenByte:
		return "ForbiddenByte"
	case CTCPEncodeTooLong:
		return "TooLong"
	default:
		return "Invalid"
	}
}

// CTCPEncodeError reports why a CTCP body cannot be built. It is returned as
// a value: match a kind with errors.Is(err, CTCPEncodeError{Kind: k}), or read
// it with errors.As and a CTCPEncodeError target. It is one byte, so returning
// it allocates nothing.
type CTCPEncodeError struct {
	Kind CTCPEncodeErrorKind // why the value was refused
}

// Error returns the message text, identical to the Rust Display text.
func (e CTCPEncodeError) Error() string {
	switch e.Kind {
	case CTCPEncodeBadTag:
		return "invalid CTCP tag"
	case CTCPEncodeForbiddenByte:
		return "CTCP field contains a forbidden byte"
	case CTCPEncodeTooLong:
		return "CTCP body is too long"
	default:
		return "invalid CTCP field"
	}
}

func ctcpEncodeError(k CTCPEncodeErrorKind) error { return CTCPEncodeError{Kind: k} }

// Is reports whether target is a CTCPEncodeError of the same Kind, so that
// errors.Is(err, CTCPEncodeError{Kind: k}) matches by kind.
func (e CTCPEncodeError) Is(target error) bool {
	t, ok := target.(CTCPEncodeError)
	return ok && t.Kind == e.Kind
}

func ctcpForbidden(b byte) bool {
	return b == ctcpDelimiter || b == '\r' || b == '\n' || b == 0
}

// encodeCTCP builds 0x01 tag [SPACE args] 0x01, always with the closing
// delimiter. It returns a new slice, and allocates nothing for a refused
// value. Errors are CTCPEncodeError values.
func encodeCTCP(tag, args []byte) ([]byte, error) {
	if len(tag) == 0 || bytes.IndexByte(tag, ' ') >= 0 {
		return nil, ctcpEncodeError(CTCPEncodeBadTag)
	}
	for _, b := range tag {
		if ctcpForbidden(b) {
			return nil, ctcpEncodeError(CTCPEncodeForbiddenByte)
		}
	}
	for _, b := range args {
		if ctcpForbidden(b) {
			return nil, ctcpEncodeError(CTCPEncodeForbiddenByte)
		}
	}
	separator := 0
	if len(args) > 0 {
		separator = 1
	}
	if len(tag) > MaxMessageLen || len(args) > MaxMessageLen ||
		len(tag)+len(args)+separator+2 > MaxMessageLen {
		return nil, ctcpEncodeError(CTCPEncodeTooLong)
	}
	body := make([]byte, 0, len(tag)+len(args)+separator+2)
	body = append(body, ctcpDelimiter)
	body = append(body, tag...)
	if len(args) > 0 {
		body = append(body, ' ')
		body = append(body, args...)
	}
	return append(body, ctcpDelimiter), nil
}

// CTCPCarrier is the IRC command that carried a CTCP message.
type CTCPCarrier uint8

const (
	// CTCPCarrierPrivmsg: a query.
	CTCPCarrierPrivmsg CTCPCarrier = iota
	// CTCPCarrierNotice: a reply.
	CTCPCarrierNotice
)

// String returns the variant's name, as in the Rust implementation.
func (c CTCPCarrier) String() string {
	switch c {
	case CTCPCarrierPrivmsg:
		return "Privmsg"
	case CTCPCarrierNotice:
		return "Notice"
	default:
		return "Invalid"
	}
}

// InboundCTCP is a CTCP message with the IRC context needed to judge it.
//
// Its byte slices are subslices of the parsed line. The caller must not modify
// the line while the value is in use.
type InboundCTCP struct {
	// Carrier is the command that carried it.
	Carrier CTCPCarrier
	// Target is the first parameter, as received.
	Target []byte
	// Sender is the sending nick, if HasSender is set.
	Sender []byte
	// HasSender reports whether the message had a source.
	HasSender bool
	// CTCP is the CTCP message.
	CTCP CTCP
}

// MayCarryDCCOffer reports true only for a PRIVMSG addressed to ownNick.
//
// A DCC offer sent any other way must be logged and ignored
// (PROTOCOL_SPEC.md §4 rule 5).
func (c *InboundCTCP) MayCarryDCCOffer(ownNick []byte, mapping CaseMapping) bool {
	return c.Carrier == CTCPCarrierPrivmsg && mapping.Equal(c.Target, ownNick)
}

// ExtractCTCP extracts CTCP from a PRIVMSG or NOTICE. It is the Rust
// inbound_ctcp.
//
// ok is false for any other command, for a message without exactly a target
// and a body, or for plain text, including text with an embedded 0x01. When ok
// is true, err is nil or a CTCPError for a body that starts like CTCP but is
// not usable.
func ExtractCTCP(m *IRCMessage) (c InboundCTCP, ok bool, err error) {
	var carrier CTCPCarrier
	switch {
	case CaseMappingASCII.Equal(m.Command(), []byte("PRIVMSG")):
		carrier = CTCPCarrierPrivmsg
	case CaseMappingASCII.Equal(m.Command(), []byte("NOTICE")):
		carrier = CTCPCarrierNotice
	default:
		return InboundCTCP{}, false, nil
	}
	if m.NumParams() != 2 {
		return InboundCTCP{}, false, nil
	}
	parsed, perr := ParseCTCP(m.Param(1), LineContextOf(m))
	if perr != nil {
		if e, isCtcp := perr.(CTCPError); isCtcp && e.Kind == CTCPNotCTCP {
			return InboundCTCP{}, false, nil
		}
		return InboundCTCP{}, true, perr
	}
	sender, hasSender := m.SourceNick()
	return InboundCTCP{Carrier: carrier, Target: m.Param(0), Sender: sender, HasSender: hasSender, CTCP: parsed}, true, nil
}
