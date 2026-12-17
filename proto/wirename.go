// SPDX-License-Identifier: GPL-3.0-or-later

package proto

// NameErrorKind says why a filename field was refused.
type NameErrorKind uint8

const (
	// NameEmpty: the name, or the quoted name, is empty.
	NameEmpty NameErrorKind = iota
	// NameTooLong: the name exceeds MaxMessageLen.
	NameTooLong
	// NameForbiddenByte: the name contains CR, LF, NUL, or 0x01.
	NameForbiddenByte
	// NameUnterminatedQuote: a quoted name lacks its closing quote.
	NameUnterminatedQuote
	// NameOuterSpace: an unquoted name has a leading or trailing space.
	NameOuterSpace
)

// String returns the kind's name, as in the Rust implementation.
func (k NameErrorKind) String() string {
	switch k {
	case NameEmpty:
		return "Empty"
	case NameTooLong:
		return "TooLong"
	case NameForbiddenByte:
		return "ForbiddenByte"
	case NameUnterminatedQuote:
		return "UnterminatedQuote"
	case NameOuterSpace:
		return "OuterSpace"
	default:
		return "Invalid"
	}
}

// NameError reports a filename field that is not valid in its wire form. It
// is returned as a value: match a kind with errors.Is(err, NameError{Kind: k}),
// or read it with errors.As and a NameError target. It is one byte, so
// returning it allocates nothing.
type NameError struct {
	Kind NameErrorKind // why the value was refused
}

// Error returns the message text, identical to the Rust Display text.
func (e NameError) Error() string {
	switch e.Kind {
	case NameEmpty:
		return "empty name"
	case NameTooLong:
		return "name is too long"
	case NameForbiddenByte:
		return "name contains a forbidden byte"
	case NameUnterminatedQuote:
		return "unterminated quoted name"
	case NameOuterSpace:
		return "unquoted name has an outer space"
	default:
		return "invalid name"
	}
}

func nameError(k NameErrorKind) error { return NameError{Kind: k} }

// Is reports whether target is a NameError of the same Kind, so that
// errors.Is(err, NameError{Kind: k}) matches by kind.
func (e NameError) Is(target error) bool {
	t, ok := target.(NameError)
	return ok && t.Kind == e.Kind
}

// WireName is the exact filename field a sender used, quotes included.
//
// It is untrusted, may not be UTF-8, and is not a path. Echo it in RESUME.
// Filesystem use needs policy.SafeName.
//
// Only NewWireName makes a valid WireName. The zero value is invalid: IsZero
// reports it, and APIs that accept a WireName refuse it. A name is immutable:
// it keeps its bytes in a string, and Bytes and Name return copies.
type WireName struct {
	wire string
}

// NewWireName validates a filename field in its wire form. It copies wire.
func NewWireName(wire []byte) (WireName, error) {
	if len(wire) == 0 {
		return WireName{}, nameError(NameEmpty)
	}
	if len(wire) > MaxMessageLen {
		return WireName{}, nameError(NameTooLong)
	}
	for _, b := range wire {
		if b == '\r' || b == '\n' || b == 0 || b == 0x01 {
			return WireName{}, nameError(NameForbiddenByte)
		}
	}
	if wire[0] == '"' {
		if len(wire) < 2 || wire[len(wire)-1] != '"' {
			return WireName{}, nameError(NameUnterminatedQuote)
		}
		if len(wire) == 2 {
			return WireName{}, nameError(NameEmpty)
		}
	} else if wire[0] == ' ' || wire[len(wire)-1] == ' ' {
		return WireName{}, nameError(NameOuterSpace)
	}
	return WireName{wire: string(wire)}, nil
}

// IsZero reports whether w is the invalid zero value.
func (w WireName) IsZero() bool { return len(w.wire) == 0 }

// Bytes returns a copy of the exact field bytes, for echoing, or nil for the
// zero value.
func (w WireName) Bytes() []byte {
	if w.wire == "" {
		return nil
	}
	return []byte(w.wire)
}

// IsQuoted reports whether the sender quoted the name.
func (w WireName) IsQuoted() bool { return len(w.wire) > 0 && w.wire[0] == '"' }

// Name returns a copy of the name without its quotes, or nil for the zero
// value.
func (w WireName) Name() []byte {
	if w.IsQuoted() {
		return []byte(w.wire[1 : len(w.wire)-1])
	}
	return w.Bytes()
}

// Equal reports whether two names have identical wire bytes.
func (w WireName) Equal(o WireName) bool { return w.wire == o.wire }

// String renders the name with non-printable bytes escaped, for logs.
func (w WireName) String() string { return "WireName(" + escapeASCII(w.wire) + ")" }

func escapeASCII[T ~string | ~[]byte](b T) string {
	const hex = "0123456789abcdef"
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case c == '\t':
			out = append(out, '\\', 't')
		case c == '\r':
			out = append(out, '\\', 'r')
		case c == '\n':
			out = append(out, '\\', 'n')
		case c == '\\' || c == '\'' || c == '"':
			out = append(out, '\\', c)
		case c >= 0x20 && c < 0x7f:
			out = append(out, c)
		default:
			out = append(out, '\\', 'x', hex[c>>4], hex[c&0xf])
		}
	}
	return string(out)
}
