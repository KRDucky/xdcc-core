// SPDX-License-Identifier: GPL-3.0-or-later

package policy

import (
	"bytes"
	"unicode"
	"unicode/utf8"

	"github.com/KRDucky/xdcc-core/proto"
)

// MaxInput is the longest input accepted, in bytes.
const MaxInput = 512

// MaxOutput is the longest result, in bytes.
const MaxOutput = 200

// MaxExtension is the longest extension kept when truncating, dot included.
const MaxExtension = 32

// MaxPasses is the most passes tried before the input is called unstable.
const MaxPasses = 4

// NameRefusalKind says why a name was refused.
type NameRefusalKind uint8

const (
	// NameEmpty: the input is empty.
	NameEmpty NameRefusalKind = iota
	// NameTooLong: the input exceeds MaxInput bytes.
	NameTooLong
	// NameEmptyAfterSanitizing: nothing is left after sanitising.
	NameEmptyAfterSanitizing
	// NameReservedSuffix: the name ends in .xdccpart, .xdccmeta or
	// .xdccmeta.tmp.
	NameReservedSuffix
	// NameUnstable: the passes did not settle, or the result failed its final
	// check.
	NameUnstable
)

// String returns the Rust variant name.
func (k NameRefusalKind) String() string {
	switch k {
	case NameEmpty:
		return "Empty"
	case NameTooLong:
		return "TooLong"
	case NameEmptyAfterSanitizing:
		return "EmptyAfterSanitizing"
	case NameReservedSuffix:
		return "ReservedSuffix"
	case NameUnstable:
		return "Unstable"
	default:
		return "Invalid"
	}
}

// NameRefusal reports why a name was refused. It holds none of the input, and
// it is one byte, so returning it as an error allocates nothing.
type NameRefusal struct {
	// Kind says why.
	Kind NameRefusalKind
}

// Error matches the Rust Display text.
func (e NameRefusal) Error() string {
	switch e.Kind {
	case NameEmpty:
		return "empty filename"
	case NameTooLong:
		return "filename is too long"
	case NameEmptyAfterSanitizing:
		return "nothing is left of the filename"
	case NameReservedSuffix:
		return "filename uses a reserved suffix"
	case NameUnstable:
		return "filename did not settle"
	default:
		return "filename refused"
	}
}

// SafeName is a filename that is one portable path component.
//
// It has no separators, no control characters, no format (Cf),
// default-ignorable or variation-selector characters, at least one character
// that is neither one of those nor white space, no characters that Windows
// forbids, no leading dot, space or dash, no trailing dot or space, no
// reserved device stem, and no reserved suffix. It is NFC and at most
// [MaxOutput] bytes. It does not establish containment, and sanitising can make
// two different remote names equal. See the package documentation.
//
// Only [SafeNameFromBytes] and [SafeNameFromWire] make a non-zero SafeName,
// because its field is unexported. The zero value is invalid: IsZero reports
// it, String returns "" and Bytes returns nil, and every later API that accepts
// a SafeName must refuse the zero value. Values are comparable with ==.
type SafeName struct {
	text string
}

// SafeNameFromWire sanitises the unquoted name of a DCC offer. It uses
// WireName.Name, so quotes are not part of the name, and so it allocates one
// copy of the name (at most proto.MaxMessageLen bytes) beyond what
// SafeNameFromBytes does. The zero WireName is refused as NameEmpty.
func SafeNameFromWire(name proto.WireName) (SafeName, error) {
	return SafeNameFromBytes(name.Name())
}

// SafeNameFromBytes sanitises raw bytes, such as a name a host supplies. The
// error is a [NameRefusal].
//
// Empty and oversized input is refused before anything is allocated.
func SafeNameFromBytes(b []byte) (SafeName, error) {
	if len(b) == 0 {
		return SafeName{}, NameRefusal{NameEmpty}
	}
	if len(b) > MaxInput {
		return SafeName{}, NameRefusal{NameTooLong}
	}
	// Passes alternate between two stack buffers, so the only allocations are
	// lossy decoding of invalid input and the accepted name itself.
	var bufs [2][nfcMax + 1]byte
	current := decodeLossy(b)
	normalize := true
	for i := range MaxPasses {
		next, removed, kind, ok := pass(&bufs[i%2], current, normalize)
		if !ok {
			return SafeName{}, NameRefusal{kind}
		}
		// Only removal can break NFC in a result that already was NFC, so later
		// passes skip the costly step unless something was removed.
		normalize = removed
		if bytes.Equal(next, current) {
			if isValidSafeName(current) {
				return SafeName{text: string(current)}, nil
			}
			return SafeName{}, NameRefusal{NameUnstable}
		}
		current = next
	}
	return SafeName{}, NameRefusal{NameUnstable}
}

// IsZero reports whether n is the invalid zero value.
func (n SafeName) IsZero() bool { return n.text == "" }

// String returns the name.
func (n SafeName) String() string { return n.text }

// Bytes returns a copy of the name as UTF-8 bytes, or nil for the zero value.
func (n SafeName) Bytes() []byte {
	if n.text == "" {
		return nil
	}
	return []byte(n.text)
}

// decodeLossy decodes UTF-8, replacing each maximal invalid subsequence with
// one U+FFFD, as Rust's String::from_utf8_lossy does. (strings.ToValidUTF8
// would replace whole runs, and utf8.DecodeRune each byte.)
//
// Valid input is returned as is, without copying; it is only read.
func decodeLossy(b []byte) []byte {
	if utf8.Valid(b) {
		return b
	}
	var stack [3 * MaxInput]byte
	out := stack[:0]
	for i := 0; i < len(b); {
		c := b[i]
		if c < 0x80 {
			out = append(out, c)
			i++
			continue
		}
		need, lo, hi := 0, byte(0x80), byte(0xBF)
		switch {
		case c >= 0xC2 && c <= 0xDF:
			need = 1
		case c == 0xE0:
			need, lo = 2, 0xA0
		case c >= 0xE1 && c <= 0xEC, c == 0xEE, c == 0xEF:
			need = 2
		case c == 0xED:
			need, hi = 2, 0x9F
		case c == 0xF0:
			need, lo = 3, 0x90
		case c >= 0xF1 && c <= 0xF3:
			need = 3
		case c == 0xF4:
			need, hi = 3, 0x8F
		}
		j := i + 1
		got := 0
		for got < need && j < len(b) && b[j] >= lo && b[j] <= hi {
			lo, hi = 0x80, 0xBF
			j++
			got++
		}
		if need > 0 && got == need {
			out = append(out, b[i:j]...)
		} else {
			out = utf8.AppendRune(out, utf8.RuneError)
		}
		i = j
	}
	return append(make([]byte, 0, len(out)), out...)
}

// isRemoved reports characters that are deleted: controls, and every
// character that is invisible by definition.
//
// That is C0, DEL and C1; U+2028 and U+2029 (line and paragraph separators);
// every format character (general category Cf, which includes the
// bidirectional controls, zero-width characters, U+FEFF, the interlinear
// annotation controls, tags and the musical, shorthand and Egyptian format
// controls); and every other Default_Ignorable_Code_Point (U+034F, Hangul
// fillers, U+17B4-17B5, the reserved ignorable ranges such as U+2065 and
// U+E0000-E0FFF) and variation selector. The sets come from the standard
// library's Unicode tables (unicode.Version); the explicit list before them is
// the original set, kept so a table change can only add removals.
func isRemoved(r rune) bool {
	switch {
	case r < 0x20, r >= 0x7F && r <= 0x9F:
		return true
	case r < 0xAD:
		return false
	case r == 0xAD, r == 0x034F, r == 0x061C, r == 0x180E,
		r >= 0x200B && r <= 0x200F,
		r >= 0x2028 && r <= 0x202E,
		r >= 0x2060 && r <= 0x2064,
		r >= 0x2066 && r <= 0x2069,
		r == 0xFEFF,
		r >= 0xFFF9 && r <= 0xFFFB,
		r >= 0xE0000 && r <= 0xE007F:
		return true
	}
	return unicode.Is(unicode.Cf, r) ||
		unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) ||
		unicode.Is(unicode.Variation_Selector, r)
}

// isBlank reports characters that show nothing on their own: White_Space,
// such as U+00A0, U+2000-200A and U+3000, and anything removed.
func isBlank(r rune) bool {
	return r == ' ' || (r >= 0x80 && unicode.Is(unicode.White_Space, r)) || isRemoved(r)
}

// hasVisible reports whether text holds a character that is not blank. A name
// of spaces and invisible characters alone would render as nothing.
func hasVisible(text []byte) bool {
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRune(text[i:])
		i += size
		if !isBlank(r) {
			return true
		}
	}
	return false
}

// isReplaced reports characters that become '_'.
func isReplaced(r rune) bool {
	switch r {
	case '<', '>', ':', '"', '|', '?', '*',
		'⁄', '∕', '⧸', '／', '＼', '﹨':
		return true
	}
	return false
}

// reservedStems are the stems Windows treats as devices. Superscript digits are
// listed separately by Microsoft, so they are spelled out here.
var reservedStems = [...]string{
	"CON", "PRN", "AUX", "NUL",
	"COM0", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
	"LPT0", "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
	"COM¹", "COM²", "COM³", "LPT¹", "LPT²", "LPT³",
	"CONIN$", "CONOUT$",
}

var reservedSuffixes = [...]string{".xdccpart", ".xdccmeta", ".xdccmeta.tmp"}

type text interface{ ~string | ~[]byte }

// equalFoldASCII compares ignoring ASCII case only. strings.EqualFold would also
// fold Unicode, so U+0131 would match 'I'.
func equalFoldASCII[T text](a T, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if x >= 'A' && x <= 'Z' {
			x += 'a' - 'A'
		}
		if y >= 'A' && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// hasReservedStem reports whether the text before the first dot, ignoring
// trailing spaces, is reserved.
func hasReservedStem[T text](name T) bool {
	end := 0
	for end < len(name) && name[end] != '.' {
		end++
	}
	for end > 0 && name[end-1] == ' ' {
		end--
	}
	stem := name[:end]
	for _, reserved := range reservedStems {
		if equalFoldASCII(stem, reserved) {
			return true
		}
	}
	return false
}

func hasReservedSuffix[T text](name T) bool {
	for _, suffix := range reservedSuffixes {
		if len(name) >= len(suffix) && equalFoldASCII(name[len(name)-len(suffix):], suffix) {
			return true
		}
	}
	return false
}

// pass runs one sanitising pass over input into buf, and returns the result as
// a slice of buf. normalize may be false only if input is already NFC. removed
// says whether any character was removed. On refusal ok is false.
//
// Every buffer is on the stack, so a pass allocates nothing; the caller
// allocates only when the result differs from its input.
func pass(buf *[nfcMax + 1]byte, input []byte, normalize bool) (out []byte, removed bool, kind NameRefusalKind, ok bool) {
	var nfcBuf [nfcMax]byte
	var normalized []byte
	if normalize {
		normalized = appendNFC(nfcBuf[:0], input)
	} else {
		normalized = append(nfcBuf[:0], input...)
	}

	component := normalized
	if at := bytes.LastIndexAny(normalized, "/\\"); at >= 0 {
		component = normalized[at+1:]
	}
	if len(component) == 0 {
		return nil, false, NameEmptyAfterSanitizing, false
	}

	// Replacements are never longer than what they replace, and a reserved
	// stem adds one byte, so the spare byte at the front is enough.
	out = buf[:1]
	for len(component) > 0 {
		r, size := utf8.DecodeRune(component)
		switch {
		case isRemoved(r):
			removed = true
		case isReplaced(r):
			out = append(out, '_')
		default:
			out = append(out, component[:size]...)
		}
		component = component[size:]
	}
	start, end := 1, len(out)
	for start < end && (out[start] == '.' || out[start] == ' ' || out[start] == '-') {
		start++
	}
	for end > start && (out[end-1] == '.' || out[end-1] == ' ') {
		end--
	}
	if start == end || !hasVisible(out[start:end]) {
		return nil, removed, NameEmptyAfterSanitizing, false
	}
	// out[start-1] is free, either the spare byte or a stripped one.
	if hasReservedStem(out[start:end]) {
		start--
		out[start] = '_'
	}
	out = out[start:end]
	if hasReservedSuffix(out) {
		return nil, removed, NameReservedSuffix, false
	}
	return truncate(out), removed, 0, true
}

// truncate cuts text to MaxOutput bytes, keeping a short extension when the
// text has a non-empty stem. It works in place.
//
// The cut falls on a character boundary that does not split what reads as one
// character: never before a combining mark, so a base keeps its marks or goes
// with them, and never between the two regional indicators of a flag. This is
// a grapheme-ish rule, not full UAX #29: ZWJ and variation selectors never
// reach it (they are removed), and Hangul jamo were composed by NFC.
func truncate(text []byte) []byte {
	if len(text) <= MaxOutput {
		return text
	}
	extension := 0
	if at := bytes.LastIndexByte(text, '.'); at > 0 && len(text)-at <= MaxExtension {
		extension = len(text) - at
	}
	stemEnd := len(text) - extension
	cut := MaxOutput - extension
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	cut = clusterBoundary(text[:stemEnd], cut)
	n := copy(text[cut:], text[stemEnd:])
	return text[:cut+n]
}

// maxClusterMarks is the most combining marks the cut backs over. A longer run
// is not a character anyone reads (the Stream-Safe Text Format of UAX #15 caps
// a run at 30 non-starters), so it is cut on a character boundary instead.
const maxClusterMarks = 30

// clusterBoundary moves a cut at a character boundary of text back until it
// splits no combining sequence and no regional-indicator pair. It never moves
// the cut to the start of text, and it backs over at most maxClusterMarks
// marks; in either case the character boundary stands.
func clusterBoundary(text []byte, cut int) int {
	if cut <= 0 || cut >= len(text) {
		return cut
	}
	at := cut
	for marks := 0; ; marks++ {
		r, _ := utf8.DecodeRune(text[at:])
		if !isMark(r) {
			break
		}
		if marks == maxClusterMarks {
			return cut
		}
		_, size := utf8.DecodeLastRune(text[:at])
		at -= size
		if at == 0 {
			return cut
		}
	}
	if r, _ := utf8.DecodeRune(text[at:]); isRegionalIndicator(r) {
		// Pairs run from the start of a sequence of indicators, so the cut
		// splits one if an odd number of them precede it.
		before := 0
		for i := at; i > 0; {
			p, size := utf8.DecodeLastRune(text[:i])
			if !isRegionalIndicator(p) {
				break
			}
			before++
			i -= size
		}
		if before%2 == 1 {
			_, size := utf8.DecodeLastRune(text[:at])
			if at-size == 0 {
				return cut
			}
			at -= size
		}
	}
	return at
}

// isMark reports a combining mark (general category M), which belongs to the
// character before it.
func isMark(r rune) bool { return r >= 0x300 && unicode.Is(unicode.M, r) }

// isRegionalIndicator reports U+1F1E6-1F1FF, which pair into flags.
func isRegionalIndicator(r rune) bool { return r >= 0x1F1E6 && r <= 0x1F1FF }

// isValidSafeName is the acceptance check. It reads the result and transforms
// nothing.
func isValidSafeName(name []byte) bool {
	if len(name) == 0 || len(name) > MaxOutput {
		return false
	}
	for i := 0; i < len(name); {
		r, size := utf8.DecodeRune(name[i:])
		i += size
		if r == '/' || r == '\\' || isRemoved(r) || isReplaced(r) {
			return false
		}
	}
	if !hasVisible(name) {
		return false
	}
	first, last := name[0], name[len(name)-1]
	if first == '.' || first == ' ' || first == '-' || last == '.' || last == ' ' {
		return false
	}
	return !hasReservedStem(name) && !hasReservedSuffix(name) && isNFC(name)
}
