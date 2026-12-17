// SPDX-License-Identifier: GPL-3.0-or-later

package proto

// Unexported parts of the package that its external tests (package
// proto_test) exercise. They were public until the v0.1.0-rc.2 API cleanup
// (docs/VERSIONING.md). This file is compiled only into the tests.

// NewOutboundLine validates a raw line.
var NewOutboundLine = newOutboundLine
