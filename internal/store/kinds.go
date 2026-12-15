// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"errors"
	"io/fs"

	"golang.org/x/sys/unix"
)

// HeldReason is why a partial is held for a host decision (§7.9, §7.10). A
// held partial is never resumed and never deleted automatically.
type HeldReason uint8

const (
	HeldNone HeldReason = iota
	HeldOrphan
	HeldCorruptSidecar
	HeldUnknownVersion
	HeldShorterThanCheckpoint
	HeldLongerThanSize
	HeldIdentityMismatch
	HeldBusy
	HeldUnexpectedLinks
	HeldPublicationUnknown
	HeldFinalConflict
	HeldPartialMissing
	HeldNotRegular   // the partial name is a directory, device or other non-file
	HeldForeignOwner // the partial belongs to another user (SECURITY.md §6)
	heldCount
)

var heldNames = [heldCount]string{
	"none", "orphan", "corrupt sidecar", "unknown version", "shorter than checkpoint",
	"longer than size", "identity mismatch", "busy", "unexpected links",
	"publication unknown", "final conflict", "partial missing", "not a regular file",
	"foreign owner",
}

func (r HeldReason) String() string {
	if r < heldCount {
		return heldNames[r]
	}
	return "unknown held reason"
}

// ErrorKind classifies a storage error.
type ErrorKind uint8

const (
	KindInternal       ErrorKind = iota
	KindHeld                     // see Error.Held
	KindIO                       // a read, write or lookup failed
	KindNoSpace                  // ENOSPC or EDQUOT
	KindDurability               // a sync failed: the attempt ends, never retried on the same data
	KindFinalExists              // another file owns the final name
	KindUnsupported              // neither RENAME_NOREPLACE nor hard links are available
	KindResumeMismatch           // overlap bytes differ from the partial
	KindOverrun                  // more bytes than the offered size
	KindInvalid                  // a bad argument, such as a relative directory path
	KindClosed                   // the worker has stopped
	kindCount
)

var kindNames = [kindCount]string{
	"internal", "held", "I/O error", "no space", "durability failed", "final name exists",
	"no-replace publication unsupported", "resume mismatch", "overrun", "invalid", "closed",
}

func (k ErrorKind) String() string {
	if k < kindCount {
		return kindNames[k]
	}
	return "unknown kind"
}

// Error is a storage error.
type Error struct {
	Kind ErrorKind
	Held HeldReason // KindHeld
	Op   string
	Err  error
}

func (e *Error) Error() string {
	s := "store: " + e.Op
	// A cause that wraps a storage error of the same kind and held reason
	// already names them; saying them again would repeat its text.
	var inner *Error
	if e.Err == nil || !errors.As(e.Err, &inner) || inner.Kind != e.Kind || inner.Held != e.Held {
		s += ": " + e.Kind.String()
		if e.Kind == KindHeld {
			s += " (" + e.Held.String() + ")"
		}
	}
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

func (e *Error) Unwrap() error { return e.Err }

func held(op string, r HeldReason) *Error { return &Error{Kind: KindHeld, Held: r, Op: op} }

// ioError classifies a filesystem error. An error that is already a storage
// error keeps its kind and held reason, and op is prefixed to its own, so the
// message names both the caller's operation and the step that failed.
func ioError(op string, err error) *Error {
	if e, ok := err.(*Error); ok {
		if e.Op == op {
			return e
		}
		return &Error{Kind: e.Kind, Held: e.Held, Op: op + ": " + e.Op, Err: e.Err}
	}
	var e *Error
	if errors.As(err, &e) {
		return &Error{Kind: e.Kind, Held: e.Held, Op: op, Err: err}
	}
	kind := KindIO
	if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) {
		kind = KindNoSpace
	}
	return &Error{Kind: kind, Op: op, Err: err}
}

func isNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOENT) }

// HeldOf returns the held reason of err, or HeldNone.
func HeldOf(err error) HeldReason {
	var e *Error
	if errors.As(err, &e) && e.Kind == KindHeld {
		return e.Held
	}
	return HeldNone
}

// KindOf returns the kind of err, or KindInternal for an error from elsewhere.
func KindOf(err error) ErrorKind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return KindInternal
}
