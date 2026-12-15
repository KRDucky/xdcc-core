// SPDX-License-Identifier: GPL-3.0-or-later

package policy

import (
	"math/rand/v2"
	"testing"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// The hand-written NFC must agree with x/text's NFC wherever x/text does not
// apply its stream-safe segmentation, that is on runs of at most 30
// non-starters.

func TestNFCMatchesXTextForEveryScalarAlone(t *testing.T) {
	var buf []byte
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		s := string(r)
		buf = appendNFC(buf[:0], []byte(s))
		if string(buf) != norm.NFC.String(s) {
			t.Fatalf("U+%04X: %q vs %q", r, buf, norm.NFC.String(s))
		}
	}
}

func TestNFCMatchesXTextForEveryCompositeDecomposed(t *testing.T) {
	var buf []byte
	var runes []rune
	for r := rune(0xC0); r <= utf8.MaxRune; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		runes = appendDecomposed(runes[:0], r)
		if len(runes) < 2 {
			continue
		}
		s := string(runes)
		buf = appendNFC(buf[:0], []byte(s))
		if string(buf) != norm.NFC.String(s) {
			t.Fatalf("NFD(U+%04X): %q vs %q", r, buf, norm.NFC.String(s))
		}
	}
}

func interestingRunes() []rune {
	var marks, starters []rune
	for r := rune(0x300); r <= 0x1FFFF; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		if combiningClass(r) != 0 {
			marks = append(marks, r)
		} else if len(properties(r).Decomposition()) > 0 {
			starters = append(starters, r)
		}
	}
	out := append([]rune{'a', 'e', 'o', 'A', 'u', 0x1100, 0x1161, 0x11A8, 0xAC00, 0x0B47, 0x0B3E, 0x0CC6, 0x0CD5}, starters...)
	return append(out, marks...)
}

func TestNFCMatchesXTextOnRandomShortText(t *testing.T) {
	pool := interestingRunes()
	rng := rand.New(rand.NewPCG(1, 2))
	var buf []byte
	for range 200_000 {
		n := 1 + rng.IntN(8)
		runes := make([]rune, n)
		for i := range runes {
			if rng.IntN(3) == 0 {
				runes[i] = pool[rng.IntN(13)]
			} else {
				runes[i] = pool[rng.IntN(len(pool))]
			}
		}
		s := string(runes)
		buf = appendNFC(buf[:0], []byte(s))
		if want := norm.NFC.String(s); string(buf) != want {
			t.Fatalf("%+q: %+q vs %+q", s, buf, want)
		}
		if isNFC([]byte(s)) != norm.NFC.IsNormalString(s) {
			t.Fatalf("%+q: isNFC disagrees", s)
		}
	}
}
