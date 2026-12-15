// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"errors"
	"testing"
)

func TestZeroCaseMappingIsRFC1459AsDocumentedForAnAbsentParameter(t *testing.T) {
	var m CaseMapping
	if m != CaseMappingRFC1459 {
		t.Fatalf("zero value = %v", m)
	}
}

func TestISupportValuesRoundTrip(t *testing.T) {
	for _, m := range []CaseMapping{CaseMappingASCII, CaseMappingRFC1459, CaseMappingRFC1459Strict} {
		got, err := CaseMappingFromISupport([]byte(m.String()))
		if err != nil || got != m {
			t.Fatalf("%v: got %v, %v", m, got, err)
		}
	}
}

func TestUnknownAndUnsupportedValuesAreReported(t *testing.T) {
	for _, v := range []string{"rfc7613", "RFC1459", "", "unicode"} {
		if _, err := CaseMappingFromISupport([]byte(v)); !errors.Is(err, ErrUnsupportedCaseMapping) {
			t.Fatalf("%q: err = %v", v, err)
		}
	}
}

func TestFoldingMatchesEachDefinition(t *testing.T) {
	cases := []struct {
		left, right                string
		ascii, rfc1459, rfc1459Str bool
	}{
		{"Bot", "bOT", true, true, true},
		{"a[b]", "a{b}", false, true, true},
		{"a\\b", "a|b", false, true, true},
		{"a~b", "a^b", false, true, false},
		{"bot", "bots", false, false, false},
		{"\xc3\x89", "\xc3\xa9", false, false, false},
	}
	for _, c := range cases {
		l, r := []byte(c.left), []byte(c.right)
		if CaseMappingASCII.Equal(l, r) != c.ascii ||
			CaseMappingRFC1459.Equal(l, r) != c.rfc1459 ||
			CaseMappingRFC1459Strict.Equal(l, r) != c.rfc1459Str {
			t.Fatalf("%q vs %q", c.left, c.right)
		}
	}
}
