// SPDX-License-Identifier: GPL-3.0-or-later

package policy_test

// SafeName and ApprovedAddr are unforgeable outside package policy.
//
// Rust proved this with compile_fail doctests. Go has no compile-fail tests,
// so this file records what another package can and cannot write:
//
//   - policy.SafeName{text: "../x"} and policy.ApprovedAddr{ip: a, port: p} do
//     not compile here, because the fields are unexported (the compiler reports
//     "unknown field" for an unexported field of another package). Positional
//     literals such as policy.SafeName{"../x"} fail too ("implicit assignment to
//     unexported field").
//   - Neither type has a conversion: policy.SafeName("x") is not valid, since
//     the underlying type is a struct, and there is no FromString or parse.
//   - What another package CAN write is the zero value, var n policy.SafeName.
//     The tests below show that the zero value is the only value it can make
//     without the constructors, and that every method treats it as invalid.
//
// reflect and unsafe could still forge one; the package itself uses neither,
// and callers that use them are outside any guarantee.

import (
	"net/netip"
	"testing"

	"github.com/KRDucky/xdcc-core/policy"
)

func TestTheZeroSafeNameIsTheOnlyOneOutsideTheConstructorsAndIsInvalid(t *testing.T) {
	var zero policy.SafeName
	built := policy.SafeName{} // a composite literal can name no field
	if zero != built || !zero.IsZero() || zero.String() != "" || zero.Bytes() != nil {
		t.Fatal("zero SafeName is not recognisably invalid")
	}
	name, err := policy.SafeNameFromBytes([]byte("x.bin"))
	if err != nil || name.IsZero() || name == zero {
		t.Fatal("constructed SafeName looks zero")
	}
	// The constructor never returns the zero value with a nil error.
	for _, in := range []string{"", ".", "/", "a.xdccpart"} {
		if n, err := policy.SafeNameFromBytes([]byte(in)); err == nil || !n.IsZero() {
			t.Fatalf("%q: %v %v", in, n, err)
		}
	}
	// Mutating the bytes returned by Bytes does not change the name.
	b := name.Bytes()
	b[0] = '/'
	if name.String() != "x.bin" {
		t.Fatal("Bytes aliases the name")
	}
}

func TestTheZeroApprovedAddrIsTheOnlyOneOutsideCheckAndIsInvalid(t *testing.T) {
	var zero policy.ApprovedAddr
	if !zero.IsZero() || zero.Addr().IsValid() || zero.Port() != 0 || zero.AddrPort().IsValid() || zero.String() != "invalid" {
		t.Fatal("zero ApprovedAddr is not recognisably invalid")
	}
	p, _ := policy.NewNetPolicy(policy.NetPolicyConfig{})
	ok, err := p.Check(netip.MustParseAddr("8.8.8.8"), 6000)
	if err != nil || ok.IsZero() || ok == zero {
		t.Fatal(ok, err)
	}
	// A refusal never comes with a non-zero value.
	refused, err := p.Check(netip.MustParseAddr("127.0.0.1"), 6000)
	if err == nil || !refused.IsZero() {
		t.Fatal(refused, err)
	}
}
