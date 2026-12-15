// SPDX-License-Identifier: GPL-3.0-or-later

package policy

import (
	"sync"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// This file holds plain Unicode NFC, built on the tables of
// golang.org/x/text/unicode/norm.
//
// x/text's own NFC follows the Stream-Safe Text Format: after 30 non-starters
// it inserts U+034F COMBINING GRAPHEME JOINER, and it reports such text as not
// normalised. The sanitiser removes U+034F, so using x/text's NFC directly would
// make every name with a long run of marks unstable, which the Rust
// implementation (unicode-normalization, plain NFC) accepted. So decomposition
// data and combining classes come from x/text, and the canonical ordering and
// composition algorithm of UAX #15 is written here.

const (
	hangulSBase  = 0xAC00
	hangulLBase  = 0x1100
	hangulVBase  = 0x1161
	hangulTBase  = 0x11A7
	hangulLCount = 19
	hangulVCount = 21
	hangulTCount = 28
	hangulNCount = hangulVCount * hangulTCount
	hangulSCount = hangulLCount * hangulNCount
)

// nfcMax is the most bytes NFC can produce from one pass's input, and so the
// size of the stack buffers. Larger input still works, through append growth.
const nfcMax = 3 * MaxInput

func properties(r rune) norm.Properties {
	var b [utf8.UTFMax]byte
	n := utf8.EncodeRune(b[:], r)
	return norm.NFD.Properties(b[:n])
}

// combiningClass returns the canonical combining class of r.
func combiningClass(r rune) uint8 {
	if r < 0x300 {
		return 0
	}
	return properties(r).CCC()
}

func isHangulSyllable(r rune) bool { return r >= hangulSBase && r < hangulSBase+hangulSCount }

// appendDecomposed appends the full canonical decomposition of r.
func appendDecomposed(dst []rune, r rune) []rune {
	if r < 0xC0 {
		return append(dst, r)
	}
	if isHangulSyllable(r) {
		s := r - hangulSBase
		dst = append(dst, hangulLBase+s/hangulNCount, hangulVBase+(s%hangulNCount)/hangulTCount)
		if t := s % hangulTCount; t != 0 {
			dst = append(dst, hangulTBase+t)
		}
		return dst
	}
	d := properties(r).Decomposition()
	if len(d) == 0 {
		return append(dst, r)
	}
	for len(d) > 0 {
		x, n := utf8.DecodeRune(d)
		dst = append(dst, x)
		d = d[n:]
	}
	return dst
}

var (
	compositionOnce  sync.Once
	compositionTable map[uint64]rune
)

func pairKey(a, b rune) uint64 { return uint64(a)<<21 | uint64(b) }

// buildCompositions derives the primary composites from x/text's tables. A
// composite is primary if NFC leaves it alone and it decomposes to more than
// one character. Its pair is the NFC of all but the last character of its
// decomposition, then that last character, and each pair is confirmed by
// x/text's NFC before it is used.
func buildCompositions() {
	table := make(map[uint64]rune, 1024)
	var buf []rune
	for r := rune(0xC0); r <= utf8.MaxRune; r++ {
		if (r >= 0xD800 && r <= 0xDFFF) || isHangulSyllable(r) {
			continue
		}
		d := properties(r).Decomposition()
		if len(d) == 0 {
			continue
		}
		buf = appendDecomposed(buf[:0], r)
		if len(buf) < 2 {
			continue
		}
		self := string(r)
		if norm.NFC.String(self) != self {
			continue
		}
		last := buf[len(buf)-1]
		first := []rune(norm.NFC.String(string(buf[:len(buf)-1])))
		if len(first) != 1 {
			continue
		}
		if norm.NFC.String(string(first[0])+string(last)) != self {
			continue
		}
		table[pairKey(first[0], last)] = r
	}
	compositionTable = table
}

// compose returns the primary composite of a and b, if there is one.
func compose(a, b rune) (rune, bool) {
	if a >= hangulLBase && a < hangulLBase+hangulLCount && b >= hangulVBase && b < hangulVBase+hangulVCount {
		return hangulSBase + ((a-hangulLBase)*hangulVCount+(b-hangulVBase))*hangulTCount, true
	}
	if isHangulSyllable(a) && (a-hangulSBase)%hangulTCount == 0 && b > hangulTBase && b < hangulTBase+hangulTCount {
		return a + (b - hangulTBase), true
	}
	compositionOnce.Do(buildCompositions)
	r, ok := compositionTable[pairKey(a, b)]
	return r, ok
}

// quickNFC reports text that is NFC without looking anything up: every
// character below U+0300 is a starter that neither decomposes to something
// else nor composes with a neighbour.
func quickNFC(s []byte) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0xCC {
			return false
		}
	}
	return true
}

// appendNFC appends the NFC form of s to dst. s should be valid UTF-8; an
// invalid byte is read as U+FFFD.
func appendNFC(dst []byte, s []byte) []byte {
	if quickNFC(s) {
		return append(dst, s...)
	}
	var runeBuf [nfcMax]rune
	var classBuf [nfcMax]uint8
	runes, classes := runeBuf[:0], classBuf[:0]
	// A range over string(s) would copy s to the heap.
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRune(s[i:])
		i += size
		start := len(runes)
		runes = appendDecomposed(runes, r)
		for i := start; i < len(runes); i++ {
			classes = append(classes, combiningClass(runes[i]))
			// Canonical ordering: a stable insertion sort of each run of
			// non-starters by combining class.
			for j := i; j > 0 && classes[j] != 0 && classes[j-1] > classes[j]; j-- {
				runes[j], runes[j-1] = runes[j-1], runes[j]
				classes[j], classes[j-1] = classes[j-1], classes[j]
			}
		}
	}

	// Canonical composition, in place. last is the class of the last character
	// kept since the starter, or -1 if none was.
	starter, last, w := -1, -1, 0
	for i := range runes {
		r, class := runes[i], int(classes[i])
		if starter >= 0 && (last == -1 || last < class) {
			if c, ok := compose(runes[starter], r); ok {
				runes[starter] = c
				continue
			}
		}
		if class == 0 {
			starter, last = w, -1
		} else if starter >= 0 {
			last = class
		}
		runes[w] = r
		w++
	}
	for _, r := range runes[:w] {
		dst = utf8.AppendRune(dst, r)
	}
	return dst
}

// isNFC reports whether s is in NFC.
func isNFC(s []byte) bool {
	if quickNFC(s) {
		return true
	}
	var buf [nfcMax]byte
	return string(appendNFC(buf[:0], s)) == string(s)
}
