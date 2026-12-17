// SPDX-License-Identifier: GPL-3.0-or-later

// Package xdcc downloads files from XDCC bots: a Client requests packs over
// an IRC link (package link), receives them over DCC, and publishes each
// file in the download directory only after it is complete, checked and
// durable (ARCHITECTURE.md §8).
//
// # Use
//
// A host creates a link with link.New, keeps the host end, and passes the
// library end in Config.Link to NewClient. It delivers the IRC connection's
// lines through the host end and writes the lines it reads from it, or lets
// the built-in client do both. Client.Request starts the download of one
// PackRequest and returns a Transfer at once; Transfer.Wait returns its
// TerminalState. Events, Status and WatchStatus observe a transfer; Cancel
// and CancelAndDiscard stop it; Client.Shutdown stops them all. After a
// restart, Client.Partials lists the partial files left behind, and a new
// request for the same pack from the same bot resumes its partial as the
// ResumePolicy says. The examples show each step.
//
// # Concurrency
//
// Client and Transfer are safe for concurrent use. Everything the library
// starts runs in its own goroutines and never waits on the host: event
// streams are optional, and Wait alone is enough. A panic in library or host
// code running in them, such as a Config.Dial function or a net.Conn it
// returns, is recovered and fails the transfer with KindInternal; helper
// goroutines that only forward a value have no recover (ARCHITECTURE.md §6,
// "Panics"). A context
// passed to a method bounds that call only; a transfer outlives the context
// given to Request.
//
// # Errors
//
// A failed transfer's TerminalState.Err is a *TransferError: use errors.As,
// and switch on its Kind with a default case, because kinds may be added.
// ErrCancelled, ErrEndedUnverified and ErrClientClosed are sentinels for
// errors.Is.
//
// # Compatibility
//
// The module is at v0. docs/VERSIONING.md says what may change between
// releases: within a v0 minor release nothing documented as stable changes
// incompatibly, and constants and struct fields may be added in any minor
// release.
package xdcc
