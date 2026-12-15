// SPDX-License-Identifier: GPL-3.0-or-later

package proto

// Checked decimal fields, as defined by PROTOCOL_SPEC.md §7.4.

// maxDigits is the longest digit string accepted for any number.
const maxDigits = 20

// parseDecimal parses one or more ASCII digits, at most 20 characters, without
// overflow. A sign, a suffix, or an empty field is not a number.
func parseDecimal(field []byte) (uint64, bool) {
	if len(field) == 0 || len(field) > maxDigits {
		return 0, false
	}
	var value uint64
	for _, b := range field {
		if b < '0' || b > '9' {
			return 0, false
		}
		d := uint64(b - '0')
		if value > (^uint64(0)-d)/10 {
			return 0, false
		}
		value = value*10 + d
	}
	return value, true
}

// isZeroValued reports a number equal to zero, such as "0" or "00".
func isZeroValued(field []byte) bool {
	v, ok := parseDecimal(field)
	return ok && v == 0
}
