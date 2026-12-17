// SPDX-License-Identifier: GPL-3.0-or-later

package proto

// Unexported parts of the package that its external tests (package
// proto_test) exercise. They were public until the v0.1.0-rc.2 API cleanup
// (docs/VERSIONING.md). This file is compiled only into the tests.
//
// They are functions, not function variables: a call through a variable
// makes its arguments escape, and the allocation tests would then count
// the caller's own buffers.

// NewOutboundLine validates a raw line.
func NewOutboundLine(line []byte, budget LineBudget) (OutboundLine, error) {
	return newOutboundLine(line, budget)
}

// EncodeCTCP builds a CTCP body.
func EncodeCTCP(tag, args []byte) ([]byte, error) { return encodeCTCP(tag, args) }

// LineBudgetReserving reserves a fixed number of bytes.
func LineBudgetReserving(reserved int) LineBudget { return lineBudgetReserving(reserved) }

// Tags returns the message's tags.
func (m *IRCMessage) Tags() ircTags { return m.tagList() }
