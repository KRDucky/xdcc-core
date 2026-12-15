// SPDX-License-Identifier: GPL-3.0-or-later

// Package machine holds the transfer state machines of ARCHITECTURE.md §7 as
// pure values and functions: the Negotiation and Data machines, the §7.6
// accounting, checkpoint rule CE (§7.9), the §7.5 completion checks, retry
// classification (§7.8), and the publication gate and ledger (§6).
//
// Nothing here performs I/O, reads a clock, draws randomness, or starts a
// goroutine. Step takes the time and returns actions for an engine to carry
// out; the engine reports their results back as inputs. Property tests run the
// machine against a simulated world with no sockets or files.
//
// The package is internal: its API is free to change until the public client
// in package xdcc is designed (M7).
package machine
