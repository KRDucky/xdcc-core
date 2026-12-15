// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"math"
	"testing"
)

func TestAcceptsFullU64Range(t *testing.T) {
	cases := []struct {
		in   string
		want uint64
	}{{"0", 0}, {"00123", 123}, {"18446744073709551615", math.MaxUint64}}
	for _, c := range cases {
		if got, ok := parseDecimal([]byte(c.in)); !ok || got != c.want {
			t.Fatalf("%q: got %d, %v", c.in, got, ok)
		}
	}
}

func TestRefusesAnythingElse(t *testing.T) {
	for _, field := range []string{
		"", "-1", "+5", "1k", " 1", "1 ", "0x10", "\xd9\xa1",
		"18446744073709551616", "99999999999999999999", "000000000000000000001",
	} {
		if _, ok := parseDecimal([]byte(field)); ok {
			t.Fatalf("%q accepted", field)
		}
	}
}

func TestZeroValuedObeysTheNumberLengthLimit(t *testing.T) {
	if !isZeroValued([]byte("0")) || !isZeroValued([]byte("00000000000000000000")) {
		t.Fatal("zero refused")
	}
	for _, f := range []string{"000000000000000000000", "", "-0"} {
		if isZeroValued([]byte(f)) {
			t.Fatalf("%q", f)
		}
	}
}
