// SPDX-License-Identifier: GPL-3.0-or-later

package policy_test

import (
	"strings"
	"testing"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// isPlainNFC checks NFC with x/text, independently of the package's own NFC.
// x/text inserts U+034F after 30 non-starters (the stream-safe format), so
// that joiner is dropped from its output before comparing. A SafeName never
// holds U+034F, since the sanitiser removes it.
func isPlainNFC(s string) bool {
	return strings.ReplaceAll(norm.NFC.String(s), "\u034F", "") == s
}

var reservedStemsOracle = map[string]bool{}

func init() {
	for _, s := range []string{"CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$"} {
		reservedStemsOracle[s] = true
	}
	for _, p := range []string{"COM", "LPT"} {
		for _, d := range []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "\u00B9", "\u00B2", "\u00B3"} {
			reservedStemsOracle[p+d] = true
		}
	}
}

func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - ('a' - 'A')
		}
	}
	return string(b)
}

// checkPortable states what every accepted name must satisfy without the
// library's helpers. It returns "" or the broken property.
func checkPortable(name string) string {
	if name == "" || len(name) > 200 {
		return "length"
	}
	if !isPlainNFC(name) {
		return "not NFC"
	}
	if strings.ContainsAny(name[:1], ". -") || strings.ContainsAny(name[len(name)-1:], ". ") {
		return "leading or trailing junk"
	}
	if name == "." || name == ".." {
		return "dot name"
	}
	for _, c := range name {
		if c < 0x20 || (c >= 0x7F && c <= 0x9F) {
			return "control"
		}
		if strings.ContainsRune("/\\<>:\"|?*", c) {
			return "forbidden character"
		}
		switch {
		case c == 0xAD, c == 0x34F, c == 0x61C, c == 0x180E,
			c >= 0x200B && c <= 0x200F, c >= 0x2028 && c <= 0x202E,
			c >= 0x2060 && c <= 0x2064, c >= 0x2066 && c <= 0x2069,
			c == 0xFEFF, c >= 0xFFF9 && c <= 0xFFFB, c >= 0xE0000 && c <= 0xE007F,
			c == 0x2044, c == 0x2215, c == 0x29F8, c == 0xFF0F, c == 0xFF3C, c == 0xFE68:
			return "invisible or look-alike"
		}
		if unicode.In(c, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) {
			return "format or default-ignorable"
		}
	}
	if strings.TrimFunc(name, func(c rune) bool { return unicode.Is(unicode.White_Space, c) }) == "" {
		return "nothing visible"
	}
	stem, _, _ := strings.Cut(name, ".")
	// ASCII case only: U+0131 must not become I.
	if reservedStemsOracle[asciiUpper(strings.TrimRight(stem, " "))] {
		return "reserved stem"
	}
	low := []byte(name)
	for i, c := range low {
		if c >= 'A' && c <= 'Z' {
			low[i] = c + ('a' - 'A')
		}
	}
	for _, suffix := range []string{".xdccpart", ".xdccmeta", ".xdccmeta.tmp"} {
		if strings.HasSuffix(string(low), suffix) {
			return "reserved suffix"
		}
	}
	return ""
}

func assertPortable(t testing.TB, name string) {
	t.Helper()
	if problem := checkPortable(name); problem != "" {
		t.Fatalf("%+q: %s", name, problem)
	}
}
