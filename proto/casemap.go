// SPDX-License-Identifier: GPL-3.0-or-later

package proto

// CaseMapping is how a server compares case-insensitive names.
//
// The values and their definitions come from the CASEMAPPING section of Modern
// IRC docs. rfc7613 is deliberately unsupported, since it is a PRECIS
// comparison and needs Unicode tables this package does not carry.
//
// The zero value is CaseMappingRFC1459, because clients should assume it when a
// server does not publish the parameter.
type CaseMapping uint8

const (
	// CaseMappingRFC1459 folds A-Z to a-z, and '[', ']', '\', '~' to '{', '}',
	// '|', '^'. It is the default.
	CaseMappingRFC1459 CaseMapping = iota
	// CaseMappingASCII folds A-Z to a-z.
	CaseMappingASCII
	// CaseMappingRFC1459Strict is CaseMappingRFC1459, except that '~' and '^'
	// are distinct.
	CaseMappingRFC1459Strict
)

// ErrUnsupportedCaseMapping reports a CASEMAPPING value this package cannot
// perform.
//
// Callers should fail closed rather than compare under a guessed mapping, since
// a false match would attribute a message to the wrong nick.
var ErrUnsupportedCaseMapping = errUnsupportedCaseMapping{}

type errUnsupportedCaseMapping struct{}

func (errUnsupportedCaseMapping) Error() string { return "unsupported CASEMAPPING value" }

// CaseMappingFromISupport reads the value of an ISUPPORT CASEMAPPING= token.
// Values are exact.
func CaseMappingFromISupport(value []byte) (CaseMapping, error) {
	switch string(value) {
	case "ascii":
		return CaseMappingASCII, nil
	case "rfc1459":
		return CaseMappingRFC1459, nil
	case "rfc1459-strict":
		return CaseMappingRFC1459Strict, nil
	default:
		return CaseMappingRFC1459, ErrUnsupportedCaseMapping
	}
}

// String returns the token value for this mapping.
func (m CaseMapping) String() string {
	switch m {
	case CaseMappingASCII:
		return "ascii"
	case CaseMappingRFC1459:
		return "rfc1459"
	case CaseMappingRFC1459Strict:
		return "rfc1459-strict"
	default:
		return "invalid"
	}
}

// Fold folds one byte to its lower-case equivalent. Bytes above 0x7F are
// unchanged.
func (m CaseMapping) Fold(b byte) byte {
	if m == CaseMappingRFC1459 || m == CaseMappingRFC1459Strict {
		switch b {
		case '[':
			return '{'
		case ']':
			return '}'
		case '\\':
			return '|'
		case '~':
			if m == CaseMappingRFC1459 {
				return '^'
			}
		}
	}
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

// Equal compares two names under this mapping, without allocating.
func (m CaseMapping) Equal(left, right []byte) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if m.Fold(left[i]) != m.Fold(right[i]) {
			return false
		}
	}
	return true
}
