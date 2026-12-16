// SPDX-License-Identifier: GPL-3.0-or-later

// Package proto holds pure, byte-oriented protocol codecs for IRC, CTCP, DCC
// and XDCC.
//
// Nothing in this package performs I/O, reads a clock, or starts a goroutine.
// Every parser works on []byte, because IRC is byte-oriented and filenames must
// survive byte-exact for RESUME. See docs/PROTOCOL_SPEC.md.
//
// Parsed values are untrusted. An address in a DCCOffer is what a remote party
// claimed, not an approved destination, and a WireName is not a safe filename.
// Those decisions belong to package policy and later layers.
//
// Values that Rust borrowed from the input are subslices of the input here. A
// caller must not modify the input while such a value is in use.
package proto
