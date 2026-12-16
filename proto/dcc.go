// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"errors"
	"net/netip"
	"strconv"
)

// DCC SEND, RESUME, and ACCEPT, as defined by PROTOCOL_SPEC.md §7 and §9.
//
// The shape is chosen first, from token count and one literal check, and field
// values are validated afterwards. A field that fails refuses the whole message,
// so a malformed standard offer can never become a legacy one.

// MaxTokenLen is the longest passive token.
const MaxTokenLen = 64

// maxTail is the most fields any tail has.
const maxTail = 4

// DccParseErrorKind says why a DCC message was refused. Each one is a refusal
// of the whole message.
type DccParseErrorKind uint8

const (
	// DccParseNotDcc: the CTCP tag is not a DCC tag.
	DccParseNotDcc DccParseErrorKind = iota
	// DccParseMissingType: there is no DCC type.
	DccParseMissingType
	// DccParseTooFewFields: an unquoted form has too few tokens.
	DccParseTooFewFields
	// DccParseBadFieldCount: a quoted form has the wrong number of tail fields.
	DccParseBadFieldCount
	// DccParseEmptyName: the name is empty.
	DccParseEmptyName
	// DccParseUnterminatedQuote: a quoted name has no closing quote followed by
	// a space.
	DccParseUnterminatedQuote
	// DccParseUnexpectedToken: a quoted form has four tail fields and a
	// nonzero port.
	DccParseUnexpectedToken
	// DccParsePortZeroWithoutToken: an offer has port zero and no token.
	DccParsePortZeroWithoutToken
	// DccParseBadPort: the port is not a number from 1 to 65535.
	DccParseBadPort
	// DccParseBadAddress: the address is not IPv4 or IPv6.
	DccParseBadAddress
	// DccParseImplausibleAddress: an active offer claims an address in
	// 0.0.0.0/8, so its fields have shifted.
	DccParseImplausibleAddress
	// DccParseBadSize: the size is not a 64-bit number.
	DccParseBadSize
	// DccParseBadPosition: the position is not a 64-bit number.
	DccParseBadPosition
	// DccParseBadToken: the token is not 1 to 64 printable ASCII bytes,
	// excluding space and '"'.
	DccParseBadToken
	// DccParseSuspectedTruncation: the closing delimiter is missing and the
	// message may have been cut.
	DccParseSuspectedTruncation
	// DccParseUnsolicited: a RESUME or ACCEPT arrived with no pending attempt
	// to give its tail.
	DccParseUnsolicited
	// DccParseBadName: the name cannot be a WireName. ParseCtcp already bounds
	// the body and refuses forbidden bytes, so this is a guard and not an
	// expected outcome.
	DccParseBadName
)

var dccParseNames = [...]string{"NotDcc", "MissingType", "TooFewFields", "BadFieldCount",
	"EmptyName", "UnterminatedQuote", "UnexpectedToken", "PortZeroWithoutToken", "BadPort",
	"BadAddress", "ImplausibleAddress", "BadSize", "BadPosition", "BadToken",
	"SuspectedTruncation", "Unsolicited", "BadName"}

var dccParseTexts = [...]string{"not a DCC message", "missing DCC type", "too few fields",
	"wrong number of fields after a quoted name", "empty filename",
	"unterminated quoted filename", "token with a nonzero port", "port zero without a token",
	"invalid port", "invalid address", "implausible active address", "invalid size",
	"invalid position", "invalid token", "message may have been truncated",
	"unsolicited RESUME or ACCEPT", "invalid filename"}

// String returns the kind's name, as in the Rust implementation.
func (k DccParseErrorKind) String() string {
	if int(k) < len(dccParseNames) {
		return dccParseNames[k]
	}
	return "Invalid"
}

// DccParseError reports why a DCC message was refused. Use errors.As with a
// *DccParseError target. Returned errors are shared values and must not be
// modified.
type DccParseError struct {
	Kind DccParseErrorKind // why the value was refused
}

// Error returns the message text, identical to the Rust Display text.
func (e *DccParseError) Error() string {
	if int(e.Kind) < len(dccParseTexts) {
		return dccParseTexts[e.Kind]
	}
	return "invalid DCC message"
}

var dccParseErrors = func() (all [len(dccParseNames)]DccParseError) {
	for i := range all {
		all[i].Kind = DccParseErrorKind(i)
	}
	return all
}()

func dccParseError(k DccParseErrorKind) error { return &dccParseErrors[k] }

// ErrInvalidToken reports bytes that are not a valid passive token. It is the
// Rust TokenError.
var ErrInvalidToken = errors.New("invalid passive token")

// Token is an opaque passive correlation value. It is not a secret.
//
// Only NewToken makes a valid Token. The zero value is invalid: IsZero reports
// it, and encoders refuse it. Tokens compare with ==.
type Token struct {
	bytes [MaxTokenLen]byte
	n     uint8
}

// NewToken accepts 1 to 64 bytes of printable ASCII, excluding space and '"'.
// It copies field and does not allocate.
func NewToken(field []byte) (Token, error) {
	if len(field) == 0 || len(field) > MaxTokenLen {
		return Token{}, ErrInvalidToken
	}
	for _, b := range field {
		if b < 33 || b > 126 || b == '"' {
			return Token{}, ErrInvalidToken
		}
	}
	var t Token
	copy(t.bytes[:], field)
	t.n = uint8(len(field))
	return t, nil
}

// IsZero reports whether t is the invalid zero value.
func (t *Token) IsZero() bool { return t.n == 0 }

// Bytes returns the token, for echoing verbatim. The result aliases t and the
// caller must not modify it.
func (t *Token) Bytes() []byte { return t.bytes[:t.n] }

// String renders the token with non-printable bytes escaped, for logs.
func (t *Token) String() string { return "Token(" + escapeASCII(t.bytes[:t.n]) + ")" }

// EndpointKind says where an offer says the data is.
type EndpointKind uint8

const (
	// EndpointActive: the sender is listening.
	EndpointActive EndpointKind = iota
	// EndpointPassive: the receiver must listen. The address is never
	// connected to.
	EndpointPassive
)

// String returns the variant's name, as in the Rust implementation.
func (k EndpointKind) String() string {
	switch k {
	case EndpointActive:
		return "Active"
	case EndpointPassive:
		return "Passive"
	default:
		return "Invalid"
	}
}

// OfferEndpoint is where an offer says the data is. The address is a claim,
// not an approval.
type OfferEndpoint struct {
	// Kind says which fields apply.
	Kind EndpointKind
	// Addr is the claimed address. For EndpointPassive it is the zero Addr
	// when the offer claimed an address in 0.0.0.0/8.
	Addr netip.Addr
	// Port is the claimed port, for EndpointActive. It is never 0 in a parsed
	// offer.
	Port uint16
	// Token is the correlation value to echo, for EndpointPassive.
	Token Token
}

// DccOffer is a DCC SEND offer.
type DccOffer struct {
	// WireName is the exact filename field.
	WireName WireName
	// Endpoint is the claimed endpoint.
	Endpoint OfferEndpoint
	// Size is the claimed size, if HasSize is set.
	Size uint64
	// HasSize is false for the legacy shape.
	HasSize bool
}

// Equal reports whether two offers are the same value. Fields that do not
// apply to the endpoint's kind are ignored.
func (o *DccOffer) Equal(p *DccOffer) bool {
	return o.WireName.Equal(p.WireName) && endpointEqual(&o.Endpoint, &p.Endpoint) &&
		o.HasSize == p.HasSize && (!o.HasSize || o.Size == p.Size)
}

func endpointEqual(a, b *OfferEndpoint) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case EndpointActive:
		return a.Addr == b.Addr && a.Port == b.Port
	case EndpointPassive:
		return a.Addr == b.Addr && a.Token == b.Token
	default:
		return false
	}
}

// ReplyTailKind says which tail a RESUME or ACCEPT has. As a ParseDcc
// argument it names the tail the pending attempt expects.
type ReplyTailKind uint8

const (
	// ReplyTailNone: no attempt is pending. It is never the kind of a valid
	// tail.
	ReplyTailNone ReplyTailKind = iota
	// ReplyTailActive: the attempt came from an active offer.
	ReplyTailActive
	// ReplyTailPassive: the attempt came from a passive offer.
	ReplyTailPassive
)

// String returns the variant's name.
func (k ReplyTailKind) String() string {
	switch k {
	case ReplyTailNone:
		return "None"
	case ReplyTailActive:
		return "Active"
	case ReplyTailPassive:
		return "Passive"
	default:
		return "Invalid"
	}
}

// ReplyTail is the tail of a RESUME or ACCEPT, identifying the pending attempt.
type ReplyTail struct {
	// Kind is ReplyTailActive for "<port> <position>", or ReplyTailPassive for
	// "0 <position> <token>".
	Kind ReplyTailKind
	// Port is the port from the offer, for ReplyTailActive. Never 0 when parsed.
	Port uint16
	// Token is the token from the offer, for ReplyTailPassive.
	Token Token
}

func tailEqual(a, b *ReplyTail) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case ReplyTailActive:
		return a.Port == b.Port
	case ReplyTailPassive:
		return a.Token == b.Token
	default:
		return true
	}
}

// DccResume is a DCC RESUME.
type DccResume struct {
	// WireName is the name, echoed from the offer.
	WireName WireName
	// Tail is the identifying tail.
	Tail ReplyTail
	// Position is the requested position.
	Position uint64
}

// DccAccept is a DCC ACCEPT. Its name is not compared, since senders may
// rewrite it.
type DccAccept struct {
	// WireName is the name as the sender wrote it.
	WireName WireName
	// Tail is the identifying tail.
	Tail ReplyTail
	// Position is the accepted position.
	Position uint64
}

// DccKind is a DCC type that is parsed but not supported.
type DccKind uint8

const (
	// DccTurbo: DCC TSEND, or anything under the TDCC tag.
	DccTurbo DccKind = iota
	// DccSecureSend: DCC SSEND.
	DccSecureSend
	// DccChat: DCC CHAT.
	DccChat
	// DccSecureChat: DCC SCHAT.
	DccSecureChat
	// DccUnknown: any other type.
	DccUnknown
)

// String returns the variant's name, as in the Rust implementation.
func (k DccKind) String() string {
	switch k {
	case DccTurbo:
		return "Turbo"
	case DccSecureSend:
		return "SecureSend"
	case DccChat:
		return "Chat"
	case DccSecureChat:
		return "SecureChat"
	case DccUnknown:
		return "Unknown"
	default:
		return "Invalid"
	}
}

// DccMessageKind says which kind of DCC message was decoded.
type DccMessageKind uint8

const (
	// DccMessageSend: an offer, in DccMessage.Offer.
	DccMessageSend DccMessageKind = iota
	// DccMessageResume: a resume request, in DccMessage.Resume.
	DccMessageResume
	// DccMessageAccept: a resume acceptance, in DccMessage.Accept.
	DccMessageAccept
	// DccMessageOther: a type this package does not handle, named in
	// DccMessage.Other. Its arguments are not read.
	DccMessageOther
)

// String returns the variant's name, as in the Rust implementation.
func (k DccMessageKind) String() string {
	switch k {
	case DccMessageSend:
		return "Send"
	case DccMessageResume:
		return "Resume"
	case DccMessageAccept:
		return "Accept"
	case DccMessageOther:
		return "Other"
	default:
		return "Invalid"
	}
}

// DccMessage is a decoded DCC message. Kind says which other field holds it.
//
// It is untrusted. A well-formed offer is not an approved one.
type DccMessage struct {
	// Kind says which of the other fields is set.
	Kind DccMessageKind
	// Offer is set for DccMessageSend.
	Offer DccOffer
	// Resume is set for DccMessageResume.
	Resume DccResume
	// Accept is set for DccMessageAccept.
	Accept DccAccept
	// Other is set for DccMessageOther.
	Other DccKind
}

// Equal reports whether two messages are the same value. Fields that do not
// apply to the message's kind are ignored.
func (m *DccMessage) Equal(o *DccMessage) bool {
	if m.Kind != o.Kind {
		return false
	}
	switch m.Kind {
	case DccMessageSend:
		return m.Offer.Equal(&o.Offer)
	case DccMessageResume:
		return m.Resume.WireName.Equal(o.Resume.WireName) && tailEqual(&m.Resume.Tail, &o.Resume.Tail) &&
			m.Resume.Position == o.Resume.Position
	case DccMessageAccept:
		return m.Accept.WireName.Equal(o.Accept.WireName) && tailEqual(&m.Accept.Tail, &o.Accept.Tail) &&
			m.Accept.Position == o.Accept.Position
	case DccMessageOther:
		return m.Other == o.Other
	default:
		return false
	}
}

// DccEncodeErrorKind says why a message cannot be encoded as a parseable DCC
// message.
type DccEncodeErrorKind uint8

const (
	// DccEncodeUnsupported: DccMessageOther has no wire form here.
	DccEncodeUnsupported DccEncodeErrorKind = iota
	// DccEncodeLegacyNameNeedsQuotes: a legacy offer with an unquoted
	// multi-word name would be refused on parsing.
	DccEncodeLegacyNameNeedsQuotes
	// DccEncodeUnrepresentableAddress: the address would not survive parsing
	// unchanged.
	DccEncodeUnrepresentableAddress
	// DccEncodePassiveNeedsSize: a legacy offer cannot be passive.
	DccEncodePassiveNeedsSize
	// DccEncodeTooLong: the body would exceed the message budget.
	DccEncodeTooLong
	// DccEncodeInvalidValue: a field holds a value no parser produces, such as
	// a zero WireName, Token, or port, an invalid address, or an unknown kind.
	// Rust's types rule these out; Go has zero values.
	DccEncodeInvalidValue
)

// String returns the kind's name, as in the Rust implementation.
func (k DccEncodeErrorKind) String() string {
	switch k {
	case DccEncodeUnsupported:
		return "Unsupported"
	case DccEncodeLegacyNameNeedsQuotes:
		return "LegacyNameNeedsQuotes"
	case DccEncodeUnrepresentableAddress:
		return "UnrepresentableAddress"
	case DccEncodePassiveNeedsSize:
		return "PassiveNeedsSize"
	case DccEncodeTooLong:
		return "TooLong"
	case DccEncodeInvalidValue:
		return "InvalidValue"
	default:
		return "Invalid"
	}
}

// DccEncodeError reports why a message cannot be encoded. Use errors.As with a
// *DccEncodeError target. Returned errors are shared values and must not be
// modified.
type DccEncodeError struct {
	Kind DccEncodeErrorKind // why the value was refused
}

// Error returns the message text, identical to the Rust Display text.
func (e *DccEncodeError) Error() string {
	switch e.Kind {
	case DccEncodeUnsupported:
		return "message type cannot be encoded"
	case DccEncodeLegacyNameNeedsQuotes:
		return "legacy offer needs a quoted multi-word name"
	case DccEncodeUnrepresentableAddress:
		return "address would not survive parsing"
	case DccEncodePassiveNeedsSize:
		return "passive offer needs a size"
	case DccEncodeTooLong:
		return "DCC body is too long"
	case DccEncodeInvalidValue:
		return "message has a missing or invalid field"
	default:
		return "message cannot be encoded"
	}
}

var dccEncodeErrors = [...]DccEncodeError{{DccEncodeUnsupported}, {DccEncodeLegacyNameNeedsQuotes},
	{DccEncodeUnrepresentableAddress}, {DccEncodePassiveNeedsSize}, {DccEncodeTooLong}, {DccEncodeInvalidValue}}

func dccEncodeError(k DccEncodeErrorKind) error { return &dccEncodeErrors[k] }

// Encode encodes the canonical CTCP body. Errors are *DccEncodeError.
//
// IPv4 is written as a decimal number, and an absent passive address as "0".
// parse(encode(m)) equals m for every encodable message.
func (m *DccMessage) Encode() ([]byte, error) {
	args := make([]byte, 0, MaxMessageLen)
	var err error
	switch m.Kind {
	case DccMessageSend:
		args, err = encodeOffer(&m.Offer, args)
	case DccMessageResume:
		args = append(args, "RESUME "...)
		args, err = encodeReply(m.Resume.WireName, &m.Resume.Tail, m.Resume.Position, args)
	case DccMessageAccept:
		args = append(args, "ACCEPT "...)
		args, err = encodeReply(m.Accept.WireName, &m.Accept.Tail, m.Accept.Position, args)
	case DccMessageOther:
		return nil, dccEncodeError(DccEncodeUnsupported)
	default:
		return nil, dccEncodeError(DccEncodeInvalidValue)
	}
	if err != nil {
		return nil, err
	}
	body, cerr := EncodeCtcp([]byte("DCC"), args)
	if cerr != nil {
		return nil, dccEncodeError(DccEncodeTooLong)
	}
	return body, nil
}

func pushAddress(out []byte, addr netip.Addr) []byte {
	if addr.Is4() {
		a := addr.As4()
		v := uint64(a[0])<<24 | uint64(a[1])<<16 | uint64(a[2])<<8 | uint64(a[3])
		return strconv.AppendUint(out, v, 10)
	}
	return addr.AppendTo(out)
}

func inZeroNetwork(addr netip.Addr) bool {
	return addr.Is4() && addr.As4()[0] == 0
}

// checkAddress refuses what the Rust IpAddr type cannot hold.
func checkAddress(addr netip.Addr) error {
	if !addr.IsValid() {
		return dccEncodeError(DccEncodeInvalidValue)
	}
	if addr.Zone() != "" || inZeroNetwork(addr) {
		return dccEncodeError(DccEncodeUnrepresentableAddress)
	}
	return nil
}

func encodeOffer(offer *DccOffer, args []byte) ([]byte, error) {
	if offer.WireName.IsZero() {
		return nil, dccEncodeError(DccEncodeInvalidValue)
	}
	args = append(args, "SEND "...)
	args = append(args, offer.WireName.Bytes()...)
	args = append(args, ' ')
	ep := &offer.Endpoint
	switch ep.Kind {
	case EndpointActive:
		if err := checkAddress(ep.Addr); err != nil {
			return nil, err
		}
		if ep.Port == 0 {
			return nil, dccEncodeError(DccEncodeInvalidValue)
		}
		if !offer.HasSize && !offer.WireName.IsQuoted() && indexByte(offer.WireName.Bytes(), ' ') >= 0 {
			return nil, dccEncodeError(DccEncodeLegacyNameNeedsQuotes)
		}
		args = pushAddress(args, ep.Addr)
		args = append(args, ' ')
		args = strconv.AppendUint(args, uint64(ep.Port), 10)
		if offer.HasSize {
			args = append(args, ' ')
			args = strconv.AppendUint(args, offer.Size, 10)
		}
	case EndpointPassive:
		if ep.Token.IsZero() {
			return nil, dccEncodeError(DccEncodeInvalidValue)
		}
		if !offer.HasSize {
			return nil, dccEncodeError(DccEncodePassiveNeedsSize)
		}
		if ep.Addr.IsValid() {
			if err := checkAddress(ep.Addr); err != nil {
				return nil, err
			}
			args = pushAddress(args, ep.Addr)
		} else {
			args = append(args, '0')
		}
		args = append(args, " 0 "...)
		args = strconv.AppendUint(args, offer.Size, 10)
		args = append(args, ' ')
		args = append(args, ep.Token.Bytes()...)
	default:
		return nil, dccEncodeError(DccEncodeInvalidValue)
	}
	return args, nil
}

func encodeReply(name WireName, tail *ReplyTail, position uint64, args []byte) ([]byte, error) {
	if name.IsZero() {
		return nil, dccEncodeError(DccEncodeInvalidValue)
	}
	args = append(args, name.Bytes()...)
	args = append(args, ' ')
	switch tail.Kind {
	case ReplyTailActive:
		if tail.Port == 0 {
			return nil, dccEncodeError(DccEncodeInvalidValue)
		}
		args = strconv.AppendUint(args, uint64(tail.Port), 10)
		args = append(args, ' ')
		args = strconv.AppendUint(args, position, 10)
	case ReplyTailPassive:
		if tail.Token.IsZero() {
			return nil, dccEncodeError(DccEncodeInvalidValue)
		}
		args = append(args, "0 "...)
		args = strconv.AppendUint(args, position, 10)
		args = append(args, ' ')
		args = append(args, tail.Token.Bytes()...)
	default:
		return nil, dccEncodeError(DccEncodeInvalidValue)
	}
	return args, nil
}

// ParseDcc decodes a DCC message from CTCP. Errors are *DccParseError.
//
// pending tells the parser which tail a RESUME or ACCEPT must have. With
// ReplyTailNone, either is refused as DccParseUnsolicited, because its shape
// cannot be chosen.
//
// The result is untrusted. A well-formed offer is not an approved one. A
// decoded message allocates only its name, and a refused one nothing.
func ParseDcc(c Ctcp, pending ReplyTailKind) (DccMessage, error) {
	turbo := asciiEqualFold(c.Tag(), []byte("TDCC"))
	if !turbo && !asciiEqualFold(c.Tag(), []byte("DCC")) {
		return DccMessage{}, dccParseError(DccParseNotDcc)
	}
	args := trimSpaces(c.Args())
	kind, rest := args, args[len(args):]
	if space := indexByte(args, ' '); space >= 0 {
		kind, rest = args[:space], args[space+1:]
	}
	if len(kind) == 0 {
		return DccMessage{}, dccParseError(DccParseMissingType)
	}
	if turbo {
		return DccMessage{Kind: DccMessageOther, Other: DccTurbo}, nil
	}
	is := func(name string) bool { return asciiEqualFold(kind, []byte(name)) }
	switch {
	case is("SEND"):
		offer, err := parseSend(rest, &c)
		if err != nil {
			return DccMessage{}, err
		}
		return DccMessage{Kind: DccMessageSend, Offer: offer}, nil
	case is("RESUME"):
		name, tail, position, err := parseReply(rest, &c, pending)
		if err != nil {
			return DccMessage{}, err
		}
		return DccMessage{Kind: DccMessageResume, Resume: DccResume{WireName: name, Tail: tail, Position: position}}, nil
	case is("ACCEPT"):
		name, tail, position, err := parseReply(rest, &c, pending)
		if err != nil {
			return DccMessage{}, err
		}
		return DccMessage{Kind: DccMessageAccept, Accept: DccAccept{WireName: name, Tail: tail, Position: position}}, nil
	}
	other := DccUnknown
	switch {
	case is("TSEND"):
		other = DccTurbo
	case is("SSEND"):
		other = DccSecureSend
	case is("CHAT"):
		other = DccChat
	case is("SCHAT"):
		other = DccSecureChat
	}
	return DccMessage{Kind: DccMessageOther, Other: other}, nil
}

func trimSpaces(b []byte) []byte {
	start := 0
	for start < len(b) && b[start] == ' ' {
		start++
	}
	end := len(b)
	for end > start && b[end-1] == ' ' {
		end--
	}
	return b[start:end]
}

// tail holds the last tokens of a field, found from the right with no
// allocation.
type tail struct {
	// count is the token count, stopping at maxTail+1.
	count int
	// tokens are tokens from the right.
	tokens [maxTail][]byte
	// starts is where each of those tokens starts.
	starts [maxTail]int
}

func tailOf(b []byte) tail {
	var t tail
	end := len(b)
	for t.count <= maxTail {
		for end > 0 && b[end-1] == ' ' {
			end--
		}
		if end == 0 {
			break
		}
		start := end
		for start > 0 && b[start-1] != ' ' {
			start--
		}
		if t.count < maxTail {
			t.tokens[t.count] = b[start:end]
			t.starts[t.count] = start
		}
		t.count++
		end = start
	}
	return t
}

// field returns field at of the last n tokens, in wire order.
func (t *tail) field(n, at int) []byte { return t.tokens[n-1-at] }

// nameBefore returns everything left of the last n tokens, without trailing
// spaces.
func (t *tail) nameBefore(b []byte, n int) []byte { return trimSpaces(b[:t.starts[n-1]]) }

// splitQuoted splits a quoted field at the last '"' followed by a space.
func splitQuoted(args []byte) ([]byte, []byte, error) {
	closing := -1
	for i := len(args) - 2; i >= 0; i-- {
		if args[i] == '"' && args[i+1] == ' ' {
			closing = i
			break
		}
	}
	if closing <= 0 {
		return nil, nil, dccParseError(DccParseUnterminatedQuote)
	}
	return args[:closing+1], args[closing+2:], nil
}

type shape uint8

const (
	shapeLegacy shape = iota
	shapeStandard
	shapePassive
)

func isEmptyName(wire []byte) bool {
	return len(wire) == 0 || (len(wire) == 2 && wire[0] == '"' && wire[1] == '"')
}

func parseSend(args []byte, c *Ctcp) (DccOffer, error) {
	args = trimSpaces(args)
	var sh shape
	var wire []byte
	var t tail
	if len(args) > 0 && args[0] == '"' {
		w, rest, err := splitQuoted(args)
		if err != nil {
			return DccOffer{}, err
		}
		wire, t = w, tailOf(rest)
		switch {
		case t.count == 2:
			sh = shapeLegacy
		case t.count == 3:
			sh = shapeStandard
		case t.count == 4 && isZeroValued(t.tokens[2]):
			sh = shapePassive
		case t.count == 4:
			return DccOffer{}, dccParseError(DccParseUnexpectedToken)
		default:
			return DccOffer{}, dccParseError(DccParseBadFieldCount)
		}
	} else {
		t = tailOf(args)
		var fields int
		switch {
		case t.count <= 2:
			return DccOffer{}, dccParseError(DccParseTooFewFields)
		case t.count == 3:
			sh, fields = shapeLegacy, 2
		case t.count > 4 && isZeroValued(t.tokens[2]):
			sh, fields = shapePassive, 4
		default:
			sh, fields = shapeStandard, 3
		}
		wire = t.nameBefore(args, fields)
	}
	if isEmptyName(wire) {
		return DccOffer{}, dccParseError(DccParseEmptyName)
	}
	var offer DccOffer
	switch sh {
	case shapeLegacy:
		ep, err := activeEndpoint(t.field(2, 0), t.field(2, 1))
		if err != nil {
			return DccOffer{}, err
		}
		offer.Endpoint = ep
	case shapeStandard:
		ep, err := activeEndpoint(t.field(3, 0), t.field(3, 1))
		if err != nil {
			return DccOffer{}, err
		}
		size, ok := parseDecimal(t.field(3, 2))
		if !ok {
			return DccOffer{}, dccParseError(DccParseBadSize)
		}
		offer.Endpoint, offer.Size, offer.HasSize = ep, size, true
	case shapePassive:
		claimed, ok := parseAddress(t.field(4, 0))
		if !ok {
			return DccOffer{}, dccParseError(DccParseBadAddress)
		}
		token, err := NewToken(t.field(4, 3))
		if err != nil {
			return DccOffer{}, dccParseError(DccParseBadToken)
		}
		size, ok := parseDecimal(t.field(4, 2))
		if !ok {
			return DccOffer{}, dccParseError(DccParseBadSize)
		}
		if inZeroNetwork(claimed) {
			claimed = netip.Addr{}
		}
		offer.Endpoint = OfferEndpoint{Kind: EndpointPassive, Addr: claimed, Token: token}
		offer.Size, offer.HasSize = size, true
	}
	if !c.FinalDelimiter() && (sh == shapeLegacy || c.NearLimit()) {
		return DccOffer{}, dccParseError(DccParseSuspectedTruncation)
	}
	name, err := ownedName(wire)
	if err != nil {
		return DccOffer{}, err
	}
	offer.WireName = name
	return offer, nil
}

func activeEndpoint(addr, port []byte) (OfferEndpoint, error) {
	if isZeroValued(port) {
		return OfferEndpoint{}, dccParseError(DccParsePortZeroWithoutToken)
	}
	p, ok := parsePort(port)
	if !ok {
		return OfferEndpoint{}, dccParseError(DccParseBadPort)
	}
	a, ok := parseAddress(addr)
	if !ok {
		return OfferEndpoint{}, dccParseError(DccParseBadAddress)
	}
	if inZeroNetwork(a) {
		return OfferEndpoint{}, dccParseError(DccParseImplausibleAddress)
	}
	return OfferEndpoint{Kind: EndpointActive, Addr: a, Port: p}, nil
}

func parsePort(field []byte) (uint16, bool) {
	v, ok := parseDecimal(field)
	if !ok || v == 0 || v > 65535 {
		return 0, false
	}
	return uint16(v), true
}

// parseAddress reads an address. A hostname is refused, and nothing is ever
// resolved. The grammar is Rust's std::net parser, so that both
// implementations accept the same literals.
func parseAddress(field []byte) (netip.Addr, bool) {
	if indexByte(field, ':') >= 0 {
		p := addrParser{s: field}
		a, ok := p.readIPv6()
		if !ok || p.pos != len(field) {
			return netip.Addr{}, false
		}
		return netip.AddrFrom16(a), true
	}
	if indexByte(field, '.') >= 0 {
		if len(field) > 15 {
			return netip.Addr{}, false
		}
		p := addrParser{s: field}
		a, ok := p.readIPv4()
		if !ok || p.pos != len(field) {
			return netip.Addr{}, false
		}
		return netip.AddrFrom4(a), true
	}
	v, ok := parseDecimal(field)
	if !ok || v > 0xFFFFFFFF {
		return netip.Addr{}, false
	}
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}), true
}

// addrParser mirrors core::net::parser. Every read either succeeds or leaves
// pos unchanged.
type addrParser struct {
	s   []byte
	pos int
}

func hexDigit(b byte, radix uint32) (uint32, bool) {
	var d uint32
	switch {
	case b >= '0' && b <= '9':
		d = uint32(b - '0')
	case b >= 'a' && b <= 'f':
		d = uint32(b-'a') + 10
	case b >= 'A' && b <= 'F':
		d = uint32(b-'A') + 10
	default:
		return 0, false
	}
	return d, d < radix
}

// readNumber reads at most maxDigits digits, refusing a value above limit and,
// unless allowed, a leading zero.
func (p *addrParser) readNumber(radix uint32, maxDigits int, allowZeroPrefix bool, limit uint32) (uint32, bool) {
	start := p.pos
	hasLeadingZero := p.pos < len(p.s) && p.s[p.pos] == '0'
	var result uint32
	count := 0
	for p.pos < len(p.s) {
		d, ok := hexDigit(p.s[p.pos], radix)
		if !ok {
			break
		}
		p.pos++
		result = result*radix + d
		count++
		if result > limit || count > maxDigits {
			p.pos = start
			return 0, false
		}
	}
	if count == 0 || (!allowZeroPrefix && hasLeadingZero && count > 1) {
		p.pos = start
		return 0, false
	}
	return result, true
}

func (p *addrParser) readChar(c byte) bool {
	if p.pos < len(p.s) && p.s[p.pos] == c {
		p.pos++
		return true
	}
	return false
}

func (p *addrParser) readIPv4() ([4]byte, bool) {
	start := p.pos
	var out [4]byte
	for i := range out {
		if i > 0 && !p.readChar('.') {
			p.pos = start
			return out, false
		}
		v, ok := p.readNumber(10, 3, false, 255)
		if !ok {
			p.pos = start
			return out, false
		}
		out[i] = byte(v)
	}
	return out, true
}

// readGroups reads up to len(groups) groups, and reports whether the last two
// came from an embedded IPv4 address.
func (p *addrParser) readGroups(groups []uint16) (int, bool) {
	limit := len(groups)
	for i := range groups {
		if i < limit-1 {
			save := p.pos
			if i == 0 || p.readChar(':') {
				if v4, ok := p.readIPv4(); ok {
					groups[i] = uint16(v4[0])<<8 | uint16(v4[1])
					groups[i+1] = uint16(v4[2])<<8 | uint16(v4[3])
					return i + 2, true
				}
			}
			p.pos = save
		}
		save := p.pos
		if i > 0 && !p.readChar(':') {
			return i, false
		}
		v, ok := p.readNumber(16, 4, true, 0xFFFF)
		if !ok {
			p.pos = save
			return i, false
		}
		groups[i] = uint16(v)
	}
	return limit, false
}

func (p *addrParser) readIPv6() ([16]byte, bool) {
	start := p.pos
	var head [8]uint16
	headSize, headIPv4 := p.readGroups(head[:])
	if headSize < 8 {
		if headIPv4 || !p.readChar(':') || !p.readChar(':') {
			p.pos = start
			return [16]byte{}, false
		}
		var tail [7]uint16
		limit := 8 - (headSize + 1)
		tailSize, _ := p.readGroups(tail[:limit])
		copy(head[8-tailSize:], tail[:tailSize])
	}
	var out [16]byte
	for i, g := range head {
		out[2*i], out[2*i+1] = byte(g>>8), byte(g)
	}
	return out, true
}

// ownedName builds the name last, so a refused message allocates nothing.
func ownedName(wire []byte) (WireName, error) {
	name, err := NewWireName(wire)
	if err == nil {
		return name, nil
	}
	var ne *NameError
	if errors.As(err, &ne) {
		switch ne.Kind {
		case NameEmpty:
			return WireName{}, dccParseError(DccParseEmptyName)
		case NameUnterminatedQuote:
			return WireName{}, dccParseError(DccParseUnterminatedQuote)
		}
	}
	return WireName{}, dccParseError(DccParseBadName)
}

func parseReply(args []byte, c *Ctcp, pending ReplyTailKind) (WireName, ReplyTail, uint64, error) {
	var fields int
	switch pending {
	case ReplyTailActive:
		fields = 2
	case ReplyTailPassive:
		fields = 3
	default:
		return WireName{}, ReplyTail{}, 0, dccParseError(DccParseUnsolicited)
	}
	args = trimSpaces(args)
	var wire []byte
	var t tail
	if len(args) > 0 && args[0] == '"' {
		w, rest, err := splitQuoted(args)
		if err != nil {
			return WireName{}, ReplyTail{}, 0, err
		}
		wire, t = w, tailOf(rest)
		if t.count != fields {
			return WireName{}, ReplyTail{}, 0, dccParseError(DccParseBadFieldCount)
		}
	} else {
		t = tailOf(args)
		if t.count <= fields {
			return WireName{}, ReplyTail{}, 0, dccParseError(DccParseTooFewFields)
		}
		wire = t.nameBefore(args, fields)
	}
	if isEmptyName(wire) {
		return WireName{}, ReplyTail{}, 0, dccParseError(DccParseEmptyName)
	}
	var rt ReplyTail
	var position uint64
	if pending == ReplyTailActive {
		port, ok := parsePort(t.field(2, 0))
		if !ok {
			return WireName{}, ReplyTail{}, 0, dccParseError(DccParseBadPort)
		}
		if position, ok = parseDecimal(t.field(2, 1)); !ok {
			return WireName{}, ReplyTail{}, 0, dccParseError(DccParseBadPosition)
		}
		rt = ReplyTail{Kind: ReplyTailActive, Port: port}
	} else {
		if !isZeroValued(t.field(3, 0)) {
			return WireName{}, ReplyTail{}, 0, dccParseError(DccParseBadPort)
		}
		var ok bool
		if position, ok = parseDecimal(t.field(3, 1)); !ok {
			return WireName{}, ReplyTail{}, 0, dccParseError(DccParseBadPosition)
		}
		token, err := NewToken(t.field(3, 2))
		if err != nil {
			return WireName{}, ReplyTail{}, 0, dccParseError(DccParseBadToken)
		}
		rt = ReplyTail{Kind: ReplyTailPassive, Token: token}
	}
	// A cut position would otherwise abort the attempt as a mismatch.
	if !c.FinalDelimiter() && c.NearLimit() {
		return WireName{}, ReplyTail{}, 0, dccParseError(DccParseSuspectedTruncation)
	}
	name, err := ownedName(wire)
	if err != nil {
		return WireName{}, ReplyTail{}, 0, err
	}
	return name, rt, position, nil
}

// EncodePassiveReply encodes the receiver's answer to a passive offer,
// "DCC SEND <name> <addr> <port> <size> <token>" (PROTOCOL_SPEC.md §8): the
// address and port it listens on, with the offer's name, size and token
// echoed. Errors are *DccEncodeError.
//
// ParseDcc refuses this shape, which only a sender reads, so it is not a
// DccMessage and has no round trip.
func EncodePassiveReply(name WireName, addr netip.Addr, port uint16, size uint64, token Token) ([]byte, error) {
	if name.IsZero() || port == 0 || token.IsZero() {
		return nil, dccEncodeError(DccEncodeInvalidValue)
	}
	if err := checkAddress(addr); err != nil {
		return nil, err
	}
	args := make([]byte, 0, MaxMessageLen)
	args = append(args, "SEND "...)
	args = append(args, name.Bytes()...)
	args = append(args, ' ')
	args = pushAddress(args, addr)
	args = append(args, ' ')
	args = strconv.AppendUint(args, uint64(port), 10)
	args = append(args, ' ')
	args = strconv.AppendUint(args, size, 10)
	args = append(args, ' ')
	args = append(args, token.Bytes()...)
	body, err := EncodeCtcp([]byte("DCC"), args)
	if err != nil {
		return nil, dccEncodeError(DccEncodeTooLong)
	}
	return body, nil
}
