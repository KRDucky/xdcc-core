// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"errors"
	"strconv"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/store"
)

// ErrorKind says why a transfer failed (ARCHITECTURE.md §8.7). It is the same
// type the state machine uses, so every kind it can produce is listed here.
type ErrorKind = machine.ErrorKind

const (
	KindInternal              = machine.KindInternal
	KindBotDenied             = machine.KindBotDenied
	KindInvalidPack           = machine.KindInvalidPack
	KindOfferTimeout          = machine.KindOfferTimeout
	KindOfferChanged          = machine.KindOfferChanged
	KindPolicyRefused         = machine.KindPolicyRefused
	KindResumeMismatch        = machine.KindResumeMismatch
	KindAcceptMismatch        = machine.KindAcceptMismatch
	KindAcceptTimeout         = machine.KindAcceptTimeout
	KindConnectFailed         = machine.KindConnectFailed
	KindListenTimeout         = machine.KindListenTimeout
	KindListenFailed          = machine.KindListenFailed
	KindTooSlow               = machine.KindTooSlow // below Config.MinRate
	KindStalled               = machine.KindStalled
	KindEarlyEOF              = machine.KindEarlyEOF
	KindOverrun               = machine.KindOverrun
	KindSizeMismatch          = machine.KindSizeMismatch
	KindHashMismatch          = machine.KindHashMismatch
	KindDiskFull              = machine.KindDiskFull
	KindStorage               = machine.KindStorage
	KindDurabilityFailed      = machine.KindDurabilityFailed
	KindFinalExists           = machine.KindFinalExists
	KindLinkLost              = machine.KindLinkLost
	KindLinkClosed            = machine.KindLinkClosed
	KindLinkStalled           = machine.KindLinkStalled
	KindMailboxOverflow       = machine.KindMailboxOverflow
	KindResumeDecisionTimeout = machine.KindResumeDecisionTimeout
	KindQueueFull             = machine.KindQueueFull
	KindQueueTimeout          = machine.KindQueueTimeout
	KindQueueRemoved          = machine.KindQueueRemoved
	KindAlreadyRequested      = machine.KindAlreadyRequested
	KindClosingConnection     = machine.KindClosingConnection
	KindSizeChanged           = machine.KindSizeChanged
	KindHeld                  = machine.KindHeld
)

// RetryClass says whether a failure may be retried (§7.8). The zero value is
// RetryNever.
type RetryClass = machine.RetryClass

const (
	RetryNever      = machine.RetryNever
	RetryResumable  = machine.RetryResumable
	RetryAfterDelay = machine.RetryAfterDelay
)

// IntegrityLevel is how a completed file was checked. The zero value is the
// weakest, IntegritySizeOnly.
type IntegrityLevel = machine.IntegrityLevel

const (
	IntegritySizeOnly           = machine.IntegritySizeOnly
	IntegrityCRC32Filename      = machine.IntegrityCrc32Filename
	IntegrityMD5BotSupplied     = machine.IntegrityMd5BotSupplied
	IntegritySHA256HostSupplied = machine.IntegritySha256HostSupplied
)

// Publication is how far the final name is known to be durable. The zero
// value is the weakest, PublicationNameUnconfirmed.
type Publication = machine.Publication

const (
	PublicationNameUnconfirmed       = machine.PublicationNameUnconfirmed
	PublicationNameDurabilityUnknown = machine.PublicationNameDurabilityUnknown
	PublicationDurable               = machine.PublicationDurable
)

// TerminalKind is the kind of a committed outcome. TerminalNone is the zero
// value and is never committed.
type TerminalKind = machine.TerminalKind

const (
	TerminalNone      = machine.TerminalNone
	TerminalCompleted = machine.TerminalCompleted
	TerminalFailed    = machine.TerminalFailed
	TerminalCancelled = machine.TerminalCancelled
	// TerminalEndedUnverified: an offer without a size ended when the
	// sender closed (Security.AllowUnknownSize). Never a completion.
	TerminalEndedUnverified = machine.TerminalEndedUnverified
)

// PublicationStage is the publication ledger's stage (§6).
type PublicationStage = machine.LedgerStage

// TransferID names a transfer within one Client.
type TransferID uint64

func (id TransferID) String() string { return "transfer-" + strconv.FormatUint(uint64(id), 10) }

// PartialID names a partial file: its final name in the download directory.
type PartialID string

// HeldReason is why a partial is held for a host decision (§7.9).
type HeldReason = store.HeldReason

// The reasons a partial is held (§7.9).
const (
	HeldNone                  = store.HeldNone
	HeldOrphan                = store.HeldOrphan                // no sidecar
	HeldCorruptSidecar        = store.HeldCorruptSidecar        // empty, or a bad crc32
	HeldUnknownVersion        = store.HeldUnknownVersion        // a sidecar of a newer version
	HeldShorterThanCheckpoint = store.HeldShorterThanCheckpoint // synced data has gone missing
	HeldLongerThanSize        = store.HeldLongerThanSize
	HeldIdentityMismatch      = store.HeldIdentityMismatch // bot, pack, name or size differs
	HeldBusy                  = store.HeldBusy             // locked, for example by a running transfer
	HeldUnexpectedLinks       = store.HeldUnexpectedLinks
	HeldPublicationUnknown    = store.HeldPublicationUnknown // only recovery may settle it
	HeldFinalConflict         = store.HeldFinalConflict
	HeldPartialMissing        = store.HeldPartialMissing // a sidecar alone
	HeldNotRegular            = store.HeldNotRegular     // the partial name is not a regular file
	HeldForeignOwner          = store.HeldForeignOwner   // another user's file (SECURITY.md §6)
)

// PartialInfo describes a partial file.
type PartialInfo struct {
	ID            PartialID
	Length        uint64 // bytes in the partial
	Size          uint64 // the offered size, from the sidecar
	Unsized       bool   // the offer had no size, and Size is 0
	DurableOffset uint64 // D
	Finalizing    bool
	Held          HeldReason
}

func partialInfo(p store.Partial) PartialInfo {
	return PartialInfo{ID: PartialID(p.Name), Length: p.Length, Size: p.Size, Unsized: p.Unsized,
		DurableOffset: p.DurableOffset, Finalizing: p.Phase == store.PhaseFinalizing, Held: p.Held}
}

// TransferError is a failed transfer's error. It is shared and immutable once
// committed: do not modify it.
type TransferError struct {
	Kind            ErrorKind
	Retry           RetryClass
	Partial         *PartialInfo // nil when none
	IntentPersisted bool         // recovery may still publish
	op              string
	err             error
}

func (e *TransferError) Error() string {
	s := "xdcc: " + e.Kind.String()
	if e.op != "" {
		s += ": " + e.op
	}
	if e.err != nil {
		s += ": " + e.err.Error()
	}
	return s
}

// Unwrap returns the wrapped cause, such as an *os.PathError.
func (e *TransferError) Unwrap() error { return e.err }

// PartialDisposition is what happened to the partial of a cancelled transfer.
type PartialDisposition uint8

const (
	PartialKept PartialDisposition = iota
	PartialDiscarded
	PartialDiscardPending
	partialDispositionCount
)

var partialDispositionNames = [...]string{"kept", "discarded", "discard pending"}

func (d PartialDisposition) String() string {
	if d < partialDispositionCount {
		return partialDispositionNames[d]
	}
	return "unknown disposition"
}

// Completed describes a published file.
type Completed struct {
	Path           string // relative to the download directory
	Size           uint64
	Integrity      IntegrityLevel
	Publication    Publication
	CleanupPending bool
	Attempts       uint32
}

// Unverified describes the end of an offer without a size
// (ARCHITECTURE.md §7.4). The bytes are kept at the partial name and are not
// published: nothing shows the sender sent the whole file, and nothing about
// the content was checked. Whether to use, rename or delete the file is the
// host's decision.
type Unverified struct {
	Path  string // the partial, relative to the download directory
	Bytes uint64 // bytes received and synced
}

// TerminalState is a committed outcome. Kind says which field is set.
type TerminalState struct {
	Kind       TerminalKind
	Completed  Completed          // TerminalCompleted
	Failure    *TransferError     // TerminalFailed
	Partial    PartialDisposition // TerminalCancelled
	Unverified Unverified         // TerminalEndedUnverified
}

// Err returns nil for TerminalCompleted and an error otherwise.
func (s TerminalState) Err() error {
	switch s.Kind {
	case TerminalCompleted:
		return nil
	case TerminalFailed:
		if s.Failure != nil {
			return s.Failure
		}
		return &TransferError{Kind: KindInternal}
	case TerminalCancelled:
		return ErrCancelled
	case TerminalEndedUnverified:
		return ErrEndedUnverified
	}
	return errors.New("xdcc: no outcome")
}

// ErrCancelled is TerminalState.Err for a cancelled transfer.
var ErrCancelled = errors.New("xdcc: transfer cancelled")

// ErrEndedUnverified is TerminalState.Err for an offer without a size that
// ended unverified: not a failure, and not a completion either.
var ErrEndedUnverified = errors.New("xdcc: transfer ended unverified: the offer had no size")

// ErrClientClosed is returned by methods called after Shutdown.
var ErrClientClosed = errors.New("xdcc: client closed")

// CancelDisposition is Cancel's result (§6, "Cancellation").
type CancelDisposition = machine.CancelDisposition

const (
	CancelAccepted        = machine.CancelAccepted
	CancelTooLate         = machine.CancelTooLate
	CancelAlreadyFinished = machine.CancelAlreadyFinished
)

// ConflictPolicy is what Finalize does when the final name exists.
type ConflictPolicy = store.ConflictPolicy

const (
	ConflictFail   = store.ConflictFail
	ConflictRename = store.ConflictRename
)

// ResolutionOwner is who may still resolve an unknown publication.
type ResolutionOwner uint8

const (
	OwnerWorker ResolutionOwner = iota
	OwnerReconciler
	OwnerNextStartup
	resolutionOwnerCount
)

var ownerNames = [...]string{"worker", "reconciler", "next startup"}

func (o ResolutionOwner) String() string {
	if o < resolutionOwnerCount {
		return ownerNames[o]
	}
	return "unknown owner"
}

// UnresolvedCause is why a publication is unknown.
type UnresolvedCause uint8

const (
	CauseOperationRunning    UnresolvedCause = iota // the worker has not returned from F1 or F2
	CauseLookupFailed                               // a name could not be inspected
	CauseIdentityUnavailable                        // the filesystem gives no stable identity
	CauseFileAtNeitherName                          // the file is at neither name
	CauseWorkerPanicked                             // the storage worker panicked during F2
	unresolvedCauseCount
)

var causeNames = [...]string{"operation running", "lookup failed", "identity unavailable", "file at neither name", "worker panicked"}

func (c UnresolvedCause) String() string {
	if c < unresolvedCauseCount {
		return causeNames[c]
	}
	return "unknown cause"
}

// UnresolvedTransfer is a claimed transfer with no outcome (§6, OE-14).
type UnresolvedTransfer struct {
	ID        TransferID
	Stage     PublicationStage
	FinalName string
	Owner     ResolutionOwner
	Cause     UnresolvedCause
	Attempts  uint32
}

// ShutdownMode selects how Shutdown treats running transfers.
type ShutdownMode uint8

const (
	// ShutdownGraceful cancels every transfer whose gate is open, waits for
	// the rest until the deadline, and reports what is left.
	ShutdownGraceful ShutdownMode = iota
)

// ShutdownReport is Shutdown's result (§6, "Shutdown").
type ShutdownReport struct {
	Finished     int
	Unresolved   []UnresolvedTransfer // no outcome committed
	StorageBusy  []TransferID         // Cancelled, but a job is still running
	RecoveryBusy []PartialID          // a recovery job has not reached a stop check
}

// RecoveryReport is the latest finalisation recovery result (§7.10):
// what NewClient's recovery pass, and each later recovery job, found for
// partials whose finalisation a crash interrupted.
type RecoveryReport struct {
	// Entries has one entry per partial that recovery found finalizing.
	Entries []RecoveryEntry
	// ScanErr is set when the download directory could not be scanned;
	// nothing is concluded about its contents.
	ScanErr error
}

// RecoveryEntry reports the recovery of one partial whose finalisation was
// interrupted.
type RecoveryEntry struct {
	ID             PartialID  // the partial
	FinalName      string     // the final name recorded in its sidecar
	Held           HeldReason // why it is held for the host, or HeldNone
	Published      bool       // the file is at FinalName
	CleanupPending bool       // the partial's names or sidecar remain to be removed
	Err            error      // why recovery could not finish, if it could not
}

// recoveryReport converts the store's report for hosts, leaving out the
// internal recovery table row.
func recoveryReport(r store.RecoveryReport) RecoveryReport {
	out := RecoveryReport{ScanErr: r.ScanErr}
	if r.Entries != nil {
		out.Entries = make([]RecoveryEntry, len(r.Entries))
	}
	for i, e := range r.Entries {
		out.Entries[i] = RecoveryEntry{ID: PartialID(e.Name), FinalName: e.Final, Held: e.Held,
			Published: e.Published, CleanupPending: e.CleanupPending, Err: e.Err}
	}
	return out
}
