// SPDX-License-Identifier: GPL-3.0-or-later

package proto

// CTCP extraction and encoding, with no quoting layer in either direction.

const ctcpDelimiter = 0x01

// DefaultTruncationThreshold is the line length treated as possibly cut by a
// server, without CRLF.
const DefaultTruncationThreshold = 480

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
// and DefaultTruncationThreshold. A negative length counts as 0.
func NewLineContext(messageLen int) LineContext {
	return LineContext{messageLen: max(messageLen, 0), threshold: DefaultTruncationThreshold}
}

// LineContextOf reads the length from a parsed message.
func LineContextOf(m *IrcMessage) LineContext { return NewLineContext(m.MessageLen()) }

// WithThreshold replaces the threshold. A negative threshold counts as 0.
func (c LineContext) WithThreshold(threshold int) LineContext {
	c.threshold = max(threshold, 0)
	return c
}

// NearLimit reports whether the line reached the threshold. Tags never count.
func (c LineContext) NearLimit() bool { return c.messageLen >= c.threshold }

// CtcpErrorKind says why a message body is not usable CTCP.
type CtcpErrorKind uint8

const (
	// CtcpNotCtcp: the first byte is not 0x01. An embedded delimiter is plain text.
	CtcpNotCtcp CtcpErrorKind = iota
	// CtcpEmptyTag: there is no tag after the delimiter.
	CtcpEmptyTag
	// CtcpForbiddenByte: the body contains CR, LF, or NUL.
	CtcpForbiddenByte
	// CtcpTooLong: the body exceeds MaxMessageLen.
	CtcpTooLong
)

// String returns the kind's name, as in the Rust implementation.
func (k CtcpErrorKind) String() string {
	switch k {
	case CtcpNotCtcp:
		return "NotCtcp"
	case CtcpEmptyTag:
		return "EmptyTag"
	case CtcpForbiddenByte:
		return "ForbiddenByte"
	case CtcpTooLong:
		return "TooLong"
	default:
		return "Invalid"
	}
}

// CtcpError reports why a message body is not usable CTCP. Use errors.As with
// a *CtcpError target. Returned errors are shared values and must not be
// modified.
type CtcpError struct {
	Kind CtcpErrorKind // why the value was refused
}

// Error returns the message text, identical to the Rust Display text.
func (e *CtcpError) Error() string {
	switch e.Kind {
	case CtcpNotCtcp:
		return "not a CTCP message"
	case CtcpEmptyTag:
		return "empty CTCP tag"
	case CtcpForbiddenByte:
		return "CTCP body contains CR, LF, or NUL"
	case CtcpTooLong:
		return "CTCP body is too long"
	default:
		return "invalid CTCP message"
	}
}

var ctcpErrors = [...]CtcpError{{CtcpNotCtcp}, {CtcpEmptyTag}, {CtcpForbiddenByte}, {CtcpTooLong}}

func ctcpError(k CtcpErrorKind) error { return &ctcpErrors[k] }

// Ctcp is one CTCP message.
//
// Its byte slices are subslices of the parsed body. The caller must not modify
// the body while the value is in use. Only ParseCtcp makes a meaningful Ctcp;
// the zero value has an empty tag, which ParseDcc refuses as not DCC.
type Ctcp struct {
	tag            []byte
	args           []byte
	finalDelimiter bool
	nearLimit      bool
}

// Tag returns the tag, in the case received. Compare it ignoring ASCII case.
func (c Ctcp) Tag() []byte { return c.tag }

// Args returns the bytes after the tag and its separating space.
func (c Ctcp) Args() []byte { return c.args }

// FinalDelimiter reports whether the closing 0x01 was present.
func (c Ctcp) FinalDelimiter() bool { return c.finalDelimiter }

// NearLimit reports whether the carrying line reached the truncation threshold.
func (c Ctcp) NearLimit() bool { return c.nearLimit }

// ParseCtcp parses a PRIVMSG or NOTICE body.
//
// The body ends at the next 0x01 or at the end of the message, and anything
// after that delimiter is ignored. Low-level and CTCP-level quoting are not
// applied. Errors are *CtcpError.
func ParseCtcp(body []byte, line LineContext) (Ctcp, error) {
	if len(body) == 0 || body[0] != ctcpDelimiter {
		return Ctcp{}, ctcpError(CtcpNotCtcp)
	}
	if len(body) > MaxMessageLen {
		return Ctcp{}, ctcpError(CtcpTooLong)
	}
	for _, b := range body {
		if b == '\r' || b == '\n' || b == 0 {
			return Ctcp{}, ctcpError(CtcpForbiddenByte)
		}
	}
	rest := body[1:]
	end := indexByte(rest, ctcpDelimiter)
	content := rest
	if end >= 0 {
		content = rest[:end]
	}
	tag, args := content, content[len(content):]
	if space := indexByte(content, ' '); space >= 0 {
		tag, args = content[:space], content[space+1:]
	}
	if len(tag) == 0 {
		return Ctcp{}, ctcpError(CtcpEmptyTag)
	}
	return Ctcp{tag: tag, args: args, finalDelimiter: end >= 0, nearLimit: line.NearLimit()}, nil
}

// CtcpEncodeErrorKind says why a CTCP body cannot be built.
type CtcpEncodeErrorKind uint8

const (
	// CtcpEncodeBadTag: the tag is empty or contains a space.
	CtcpEncodeBadTag CtcpEncodeErrorKind = iota
	// CtcpEncodeForbiddenByte: a field contains 0x01, CR, LF, or NUL.
	CtcpEncodeForbiddenByte
	// CtcpEncodeTooLong: the body would exceed MaxMessageLen.
	CtcpEncodeTooLong
)

// String returns the kind's name, as in the Rust implementation.
func (k CtcpEncodeErrorKind) String() string {
	switch k {
	case CtcpEncodeBadTag:
		return "BadTag"
	case CtcpEncodeForbiddenByte:
		return "ForbiddenByte"
	case CtcpEncodeTooLong:
		return "TooLong"
	default:
		return "Invalid"
	}
}

// CtcpEncodeError reports why a CTCP body cannot be built. Use errors.As with
// a *CtcpEncodeError target. Returned errors are shared values and must not
// be modified.
type CtcpEncodeError struct {
	Kind CtcpEncodeErrorKind // why the value was refused
}

// Error returns the message text, identical to the Rust Display text.
func (e *CtcpEncodeError) Error() string {
	switch e.Kind {
	case CtcpEncodeBadTag:
		return "invalid CTCP tag"
	case CtcpEncodeForbiddenByte:
		return "CTCP field contains a forbidden byte"
	case CtcpEncodeTooLong:
		return "CTCP body is too long"
	default:
		return "invalid CTCP field"
	}
}

var ctcpEncodeErrors = [...]CtcpEncodeError{{CtcpEncodeBadTag}, {CtcpEncodeForbiddenByte}, {CtcpEncodeTooLong}}

func ctcpEncodeError(k CtcpEncodeErrorKind) error { return &ctcpEncodeErrors[k] }

func ctcpForbidden(b byte) bool {
	return b == ctcpDelimiter || b == '\r' || b == '\n' || b == 0
}

// EncodeCtcp builds 0x01 tag [SPACE args] 0x01, always with the closing
// delimiter. It returns a new slice, and allocates nothing for a refused
// value. Errors are *CtcpEncodeError.
func EncodeCtcp(tag, args []byte) ([]byte, error) {
	if len(tag) == 0 || indexByte(tag, ' ') >= 0 {
		return nil, ctcpEncodeError(CtcpEncodeBadTag)
	}
	for _, b := range tag {
		if ctcpForbidden(b) {
			return nil, ctcpEncodeError(CtcpEncodeForbiddenByte)
		}
	}
	for _, b := range args {
		if ctcpForbidden(b) {
			return nil, ctcpEncodeError(CtcpEncodeForbiddenByte)
		}
	}
	separator := 0
	if len(args) > 0 {
		separator = 1
	}
	if len(tag) > MaxMessageLen || len(args) > MaxMessageLen ||
		len(tag)+len(args)+separator+2 > MaxMessageLen {
		return nil, ctcpEncodeError(CtcpEncodeTooLong)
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

// CtcpCarrier is the IRC command that carried a CTCP message.
type CtcpCarrier uint8

const (
	// CtcpCarrierPrivmsg: a query.
	CtcpCarrierPrivmsg CtcpCarrier = iota
	// CtcpCarrierNotice: a reply.
	CtcpCarrierNotice
)

// String returns the variant's name, as in the Rust implementation.
func (c CtcpCarrier) String() string {
	switch c {
	case CtcpCarrierPrivmsg:
		return "Privmsg"
	case CtcpCarrierNotice:
		return "Notice"
	default:
		return "Invalid"
	}
}

// InboundCtcp is a CTCP message with the IRC context needed to judge it.
//
// Its byte slices are subslices of the parsed line. The caller must not modify
// the line while the value is in use.
type InboundCtcp struct {
	// Carrier is the command that carried it.
	Carrier CtcpCarrier
	// Target is the first parameter, as received.
	Target []byte
	// Sender is the sending nick, if HasSender is set.
	Sender []byte
	// HasSender reports whether the message had a source.
	HasSender bool
	// Ctcp is the CTCP message.
	Ctcp Ctcp
}

// MayCarryDccOffer reports true only for a PRIVMSG addressed to ownNick.
//
// A DCC offer sent any other way must be logged and ignored
// (PROTOCOL_SPEC.md §4 rule 5).
func (c *InboundCtcp) MayCarryDccOffer(ownNick []byte, mapping CaseMapping) bool {
	return c.Carrier == CtcpCarrierPrivmsg && mapping.Equal(c.Target, ownNick)
}

// ExtractCtcp extracts CTCP from a PRIVMSG or NOTICE. It is the Rust
// inbound_ctcp.
//
// ok is false for any other command, for a message without exactly a target
// and a body, or for plain text, including text with an embedded 0x01. When ok
// is true, err is nil or a *CtcpError for a body that starts like CTCP but is
// not usable.
func ExtractCtcp(m *IrcMessage) (c InboundCtcp, ok bool, err error) {
	var carrier CtcpCarrier
	switch {
	case asciiEqualFold(m.Command(), []byte("PRIVMSG")):
		carrier = CtcpCarrierPrivmsg
	case asciiEqualFold(m.Command(), []byte("NOTICE")):
		carrier = CtcpCarrierNotice
	default:
		return InboundCtcp{}, false, nil
	}
	if m.NumParams() != 2 {
		return InboundCtcp{}, false, nil
	}
	parsed, perr := ParseCtcp(m.Param(1), LineContextOf(m))
	if perr != nil {
		if e, isCtcp := perr.(*CtcpError); isCtcp && e.Kind == CtcpNotCtcp {
			return InboundCtcp{}, false, nil
		}
		return InboundCtcp{}, true, perr
	}
	sender, hasSender := m.SourceNick()
	return InboundCtcp{Carrier: carrier, Target: m.Param(0), Sender: sender, HasSender: hasSender, Ctcp: parsed}, true, nil
}

// asciiEqualFold compares ignoring ASCII case only. bytes.EqualFold also
// applies Unicode folding, which would match, for example, U+017F to 's'.
func asciiEqualFold(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if CaseMappingASCII.Fold(a[i]) != CaseMappingASCII.Fold(b[i]) {
			return false
		}
	}
	return true
}
