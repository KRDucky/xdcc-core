// SPDX-License-Identifier: GPL-3.0-or-later

// Package rawline builds a proto.OutboundLine from raw text, for this
// module's tests and tools. A host has no such constructor: it sends through
// the client, whose lines come from proto's builders (Privmsg, CTCPPrivmsg,
// XDCCCommand.ToLine). Tests and the interop harness need lines the builders
// do not make, such as PING, JOIN or ISON.
//
// Package proto registers its validating constructor from init. New is
// generic over the line and budget types so that this package does not import
// proto, which imports it; the same pattern as internal/linkside.
package rawline

import "errors"

var constructor any

// Register sets the constructor. Package proto calls it once, from init.
func Register[L, B any](f func(line []byte, budget B) (L, error)) { constructor = f }

// errUnregistered reports a call with types that do not match the registered
// constructor, or before any registration.
var errUnregistered = errors.New("rawline: no constructor registered for these types")

// New validates line as proto does, refusing CR, LF, NUL, tags, and anything
// over budget, and copies it. Call it as
// rawline.New[proto.OutboundLine](line, proto.DefaultLineBudget()).
func New[L, B any](line []byte, budget B) (L, error) {
	f, ok := constructor.(func([]byte, B) (L, error))
	if !ok {
		var zero L
		return zero, errUnregistered
	}
	return f(line, budget)
}
