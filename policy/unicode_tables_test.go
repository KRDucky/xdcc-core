// SPDX-License-Identifier: GPL-3.0-or-later

package policy_test

// Checks every Unicode fact the sanitiser's buffer sizes rest on, for every
// scalar value, against the tables this package actually uses (x/text). If a
// future Unicode update breaks one, this fails rather than a bound quietly
// becoming false. Port of tests/policy_unicode_tables.rs (Rust, removed in G0).

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/KRDucky/xdcc-core/policy"
	"golang.org/x/text/unicode/norm"
)

func forScalars(f func(r rune)) {
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if r < 0xD800 || r > 0xDFFF {
			f(r)
		}
	}
}

// rustRemoved restates the removal set of the Rust implementation, which the
// golden vectors were made with.
func rustRemoved(c rune) bool {
	return c < 0x20 || (c >= 0x7F && c <= 0x9F) || c == 0xAD || c == 0x34F || c == 0x61C ||
		c == 0x180E || (c >= 0x200B && c <= 0x200F) || (c >= 0x2028 && c <= 0x202E) ||
		(c >= 0x2060 && c <= 0x2064) || (c >= 0x2066 && c <= 0x2069) || c == 0xFEFF ||
		(c >= 0xFFF9 && c <= 0xFFFB) || (c >= 0xE0000 && c <= 0xE007F)
}

// gd11Removed restates what Go removes beyond Rust (GO_PORT.md GD-11): every
// format character, default-ignorable character and variation selector.
func gd11Removed(c rune) bool {
	return !rustRemoved(c) && (unicode.Is(unicode.Cf, c) ||
		unicode.Is(unicode.Other_Default_Ignorable_Code_Point, c) ||
		unicode.Is(unicode.Variation_Selector, c))
}

// removed restates the sanitiser's removal set.
func removed(c rune) bool { return rustRemoved(c) || gd11Removed(c) }

func nfd(r rune) string { return string(policy.AppendDecomposed(nil, r)) }

func TestTheTablesAreTheReviewedUnicodeVersion(t *testing.T) {
	// GD-1: the Rust tables were 18.0.0.
	if norm.Version != "17.0.0" {
		t.Fatalf("x/text tables are Unicode %s; re-run the golden replay and review GD-1", norm.Version)
	}
}

func TestDecompositionIsAtMostThreeBytesPerInputByte(t *testing.T) {
	forScalars(func(r rune) {
		if len(nfd(r)) > 3*utf8.RuneLen(r) {
			t.Fatalf("U+%04X", r)
		}
	})
}

func TestCompositionNeverOutgrowsTheDecomposedForm(t *testing.T) {
	// A singleton such as U+037E may shrink, so only composites are compared.
	forScalars(func(r rune) {
		d := nfd(r)
		if utf8.RuneCountInString(d) > 1 && utf8.RuneLen(r) > len(d) {
			t.Fatalf("U+%04X", r)
		}
	})
}

func TestACharacterGivesAtMostOneNonStarterPerInputByte(t *testing.T) {
	forScalars(func(r rune) {
		marks := 0
		for _, m := range nfd(r) {
			if policy.CombiningClass(m) != 0 {
				marks++
			}
		}
		if marks > utf8.RuneLen(r) {
			t.Fatalf("U+%04X: %d", r, marks)
		}
	})
}

func TestANonStarterInNFCOutputTakesAtLeastTwoBytes(t *testing.T) {
	forScalars(func(r rune) {
		if policy.CombiningClass(r) != 0 && utf8.RuneLen(r) < 2 {
			t.Fatalf("U+%04X", r)
		}
	})
}

func TestNormalizationNeverProducesARemovedCharacter(t *testing.T) {
	forScalars(func(r rune) {
		d := nfd(r)
		if removed(r) {
			if d != string(r) {
				t.Fatalf("U+%04X", r)
			}
		} else if strings.IndexFunc(d, removed) >= 0 {
			t.Fatalf("U+%04X", r)
		}
	})
}

// The false assumption an earlier bound held: re-normalising after a removal
// can make text longer.
func TestNormalizingAfterARemovalCanLengthenText(t *testing.T) {
	joined := "ẹ́"
	got := string(policy.AppendNFC(nil, joined))
	if got != "ẹ́" || len(got) <= len(joined) {
		t.Fatalf("%+q", got)
	}
}

func TestReplacementCharacterIsAStableStarter(t *testing.T) {
	if policy.CombiningClass(0xFFFD) != 0 || nfd(0xFFFD) != "�" {
		t.Fatal()
	}
}

// The table-driven removal set covers the characters the review found kept
// (F1), and every Default_Ignorable_Code_Point, which is
// Other_Default_Ignorable_Code_Point + Cf + Variation_Selector minus
// White_Space and a few visible Cf exceptions that are removed too.
func TestTheRemovalSetCoversInvisibleCharacters(t *testing.T) {
	for _, r := range []rune{0x115F, 0x1160, 0x17B4, 0x17B5, 0x180B, 0x180F, 0x2065, 0x206A, 0x206F, 0x3164,
		0xFE00, 0xFE0F, 0xFFA0, 0x1BCA0, 0x1BCA3, 0x1D173, 0x1D17A, 0xE0001, 0xE0100, 0xE01EF, 0xE0FFF} {
		if !removed(r) {
			t.Errorf("U+%04X kept", r)
		}
	}
	forScalars(func(r rune) {
		if unicode.Is(unicode.White_Space, r) && r >= 0xA0 && removed(r) && r != 0x2028 && r != 0x2029 {
			t.Fatalf("white space U+%04X removed", r)
		}
	})
}

func TestTheRemovalSetIsExactlyTheRestatedOne(t *testing.T) {
	forScalars(func(r rune) {
		if policy.IsRemoved(r) != removed(r) {
			t.Fatalf("U+%04X: library %t, restated %t", r, policy.IsRemoved(r), removed(r))
		}
	})
}
