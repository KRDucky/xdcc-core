// SPDX-License-Identifier: GPL-3.0-or-later

package policy

// Fingerprinter, NewOfferRateLimiterWithFingerprinter and
// ErrNilFingerprinter let tests build a limiter with fixed fingerprints.
// They were public until the M10 API freeze (GO_PORT.md GD-10).
type Fingerprinter = fingerprinter

// NewOfferRateLimiterWithFingerprinter builds a limiter with f.
var NewOfferRateLimiterWithFingerprinter = newOfferRateLimiter

// ErrNilFingerprinter reports a nil Fingerprinter.
var ErrNilFingerprinter = errNilFingerprinter

// FNV is the fixed fingerprint the Rust tests, fuzz target and golden exporter
// use: Rust's Hasher::write_usize(len) (eight little-endian bytes on 64-bit)
// then each folded byte, through FNV-1a with an initial state of 0 (Rust's
// derived Default, not the FNV offset basis). It exists only in tests.
type FNV struct{}

// Fingerprint implements Fingerprinter.
func (FNV) Fingerprint(folded []byte) uint64 {
	var h uint64
	n := uint64(len(folded))
	for i := range 8 {
		h = (h ^ (n >> (8 * i) & 0xff)) * 0x0000_0100_0000_01b3
	}
	for _, b := range folded {
		h = (h ^ uint64(b)) * 0x0000_0100_0000_01b3
	}
	return h
}

// Constant sends every nick to the same fingerprint.
type Constant struct{}

// Fingerprint implements Fingerprinter.
func (Constant) Fingerprint([]byte) uint64 { return 0 }

// IsValidSafeName exposes the acceptance predicate to external tests.
func IsValidSafeName(name string) bool { return isValidSafeName([]byte(name)) }

// AppendNFC exposes the NFC used by the sanitiser to external tests.
func AppendNFC(dst []byte, s string) []byte { return appendNFC(dst, []byte(s)) }

// CombiningClass exposes the combining class lookup to external tests.
var CombiningClass = combiningClass

// AppendDecomposed exposes canonical decomposition to external tests.
var AppendDecomposed = appendDecomposed

// NewNetRefusal builds a refusal, for comparisons in external tests.
var NewNetRefusal = newRefusal

// IsRemoved exposes the removal set to external tests.
var IsRemoved = isRemoved
