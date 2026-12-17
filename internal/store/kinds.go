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

// The held reasons.
const (
	// HeldNone: the error is not a held partial.
	HeldNone HeldReason = iota
	// HeldOrphan: a partial with no sidecar.
	HeldOrphan
	// HeldCorruptSidecar: the sidecar is empty, torn or fails its checksum,
	// or the partial does not match the digest it records.
	HeldCorruptSidecar
	// HeldUnknownVersion: the sidecar has a version this build cannot read.
	HeldUnknownVersion
	// HeldShorterThanCheckpoint: the partial is shorter than its durable offset.
	HeldShorterThanCheckpoint
	// HeldLongerThanSize: the partial is longer than the offered size.
	HeldLongerThanSize
	// HeldIdentityMismatch: the sidecar records another network, bot, pack,
	// wire name or size than the request.
	HeldIdentityMismatch
	// HeldBusy: another transfer or recovery pass holds the partial's lock.
	HeldBusy
	// HeldUnexpectedLinks: the partial has more than one hard link.
	HeldUnexpectedLinks
	// HeldPublicationUnknown: a finalisation was recorded and whether it
	// published cannot be established.
	HeldPublicationUnknown
	// HeldFinalConflict: another file owns the recorded final name.
	HeldFinalConflict
	// HeldPartialMissing: a sidecar whose partial is gone.
	HeldPartialMissing
	// HeldNotRegular: the partial name is a directory, device or other non-file.
	HeldNotRegular
	// HeldForeignOwner: the partial belongs to another user (SECURITY.md §6).
	HeldForeignOwner
	heldCount
)

var heldNames = [heldCount]string{
	"none", "orphan", "corrupt sidecar", "unknown version", "shorter than checkpoint",
	"longer than size", "identity mismatch", "busy", "unexpected links",
	"publication unknown", "final conflict", "partial missing", "not a regular file",
	"foreign owner",
}

// String returns the reason's name, as used in error messages.
func (r HeldReason) String() string {
	if r < heldCount {
		return heldNames[r]
	}
	return "unknown held reason"
}

// ErrorKind classifies a storage error.
type ErrorKind uint8

// The error kinds.
const (
	// KindInternal: a bug, such as a job that panicked, or an error from
	// outside the store.
	KindInternal ErrorKind = iota
	// KindHeld: the partial is held for a host decision; see Error.Held.
	KindHeld
	// KindIO: a read, write or lookup failed.
	KindIO
	// KindNoSpace: ENOSPC or EDQUOT.
	KindNoSpace
	// KindDurability: a sync failed. The attempt ends, and the same data is
	// never retried.
	KindDurability
	// KindFinalExists: another file owns the final name.
	KindFinalExists
	// KindUnsupported: neither RENAME_NOREPLACE nor hard links are available.
	KindUnsupported
	// KindResumeMismatch: the overlap bytes differ from the partial.
	KindResumeMismatch
	// KindOverrun: more bytes than the offered size.
	KindOverrun
	// KindInvalid: a bad argument, such as a relative directory path.
	KindInvalid
	// KindClosed: the worker has stopped, or refuses jobs after a crash,
	// discard or panic.
	KindClosed
	// KindPublished: Begin's recovery pass published the request's file,
	// so nothing is opened (§7.10, "Where recovery runs").
	KindPublished
	kindCount
)

var kindNames = [kindCount]string{
	"internal", "held", "I/O error", "no space", "durability failed", "final name exists",
	"no-replace publication unsupported", "resume mismatch", "overrun", "invalid", "closed",
	"published by recovery",
}

// String returns the kind's name, as used in error messages.
func (k ErrorKind) String() string {
	if k < kindCount {
		return kindNames[k]
	}
	return "unknown kind"
}

// Error is a storage error.
type Error struct {
	// Kind classifies the error.
	Kind ErrorKind
	// Held is why the partial is held, for KindHeld; HeldNone otherwise.
	Held HeldReason
	// Op names the operation or step that failed, such as "begin" or "F2".
	Op string
	// Err is the underlying cause, or nil.
	Err error
}

// Error formats the error as "store: op: kind: cause".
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

// Unwrap returns the underlying cause.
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
