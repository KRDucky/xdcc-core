// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"errors"
	"strconv"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/store"
)

// ErrorKind says why a transfer failed (ARCHITECTURE.md §8.7). Every kind
// the library produces is listed here. Its String method returns a short
// description. Kinds may be added in a minor release, so a switch over them
// needs a default case.
type ErrorKind uint8

// The failure kinds. TransferError.Retry says whether each is retried.

const (
	KindInternal              ErrorKind = iota // a library bug or an unexpected state
	KindBotDenied                              // the bot refused the request
	KindInvalidPack                            // the bot reports the pack does not exist
	KindOfferTimeout                           // no offer within Timeouts.Offer
	KindOfferChanged                           // the bot sent a different offer after the first
	KindPolicyRefused                          // SecurityPolicy, NetPolicy or a request limit refused the offer
	KindResumeMismatch                         // the resumed overlap bytes differ from the partial
	KindAcceptMismatch                         // the ACCEPT does not match the RESUME sent
	KindAcceptTimeout                          // no ACCEPT within Timeouts.Accept
	KindConnectFailed                          // the DCC connection could not be opened
	KindListenTimeout                          // no connection to a passive listener within Timeouts.Listen
	KindStalled                                // no data within Timeouts.Stall
	KindEarlyEOF                               // the sender closed before the offered size
	KindOverrun                                // the sender sent more than the offered size or limit
	KindSizeMismatch                           // the file's length on disk differs from the bytes received
	KindHashMismatch                           // the file does not match its expected digest
	KindDiskFull                               // no space left in the download directory
	KindStorage                                // another storage error; see TransferError.Unwrap
	KindDurabilityFailed                       // a sync failed, so the data is not known to be durable
	KindFinalExists                            // the final name exists, under ConflictFail
	KindLinkLost                               // the IRC connection went down during the transfer
	KindLinkClosed                             // the host closed the link for good (InboundTx.Close or OutboundRx.Close)
	KindLinkStalled                            // a line could not be handed to the link within Config.LineSendTimeout
	KindMailboxOverflow                        // the transfer's inbound mailbox filled up
	KindResumeDecisionTimeout                  // no Transfer.DecideResume within Timeouts.Decision
	KindQueueFull                              // the bot's queue or slots are full
	KindQueueTimeout                           // still queued after Timeouts.Queue
	KindQueueRemoved                           // the bot removed the request from its queue
	KindAlreadyRequested                       // the bot reports a request already pending
	KindClosingConnection                      // the bot announced it is closing the connection
	KindSizeChanged                            // the offered size differs from the partial's sidecar or from PackRequest.WithExpectedSize
	KindHeld                                   // the partial is held for a host decision; see HeldReason
	KindListenFailed                           // no passive listener could be opened, as when every port is taken
	KindTooSlow                                // below Config.MinRate
)

// RetryClass says whether a failure may be retried (§7.8). The zero value is
// RetryNever.
type RetryClass uint8

const (
	RetryNever      RetryClass = iota // final: retrying cannot help
	RetryResumable                    // retried at once, resuming the partial
	RetryAfterDelay                   // retried after RetryPolicy.AfterDelayBase, as for a full queue
)

// IntegrityLevel is how a completed file was checked. The zero value is the
// weakest, IntegritySizeOnly.
type IntegrityLevel uint8

const (
	IntegritySizeOnly           IntegrityLevel = iota // the size matched; same-length corruption goes undetected
	IntegrityCRC32Filename                            // a CRC32 in the bot's filename matched: accidental corruption only
	IntegrityMD5BotSupplied                           // an MD5 the bot sent matched: accidental corruption only
	IntegritySHA256HostSupplied                       // the host's trusted SHA-256 matched
)

// Publication is how far the final name is known to be durable. The zero
// value is the weakest, PublicationNameUnconfirmed.
type Publication uint8

const (
	PublicationNameUnconfirmed       Publication = iota // the directory sync failed or had not finished; recovery retries it
	PublicationNameDurabilityUnknown                    // the filesystem does not support directory sync
	PublicationDurable                                  // the directory sync succeeded
)

// TerminalKind is the kind of a committed outcome. TerminalNone is the zero
// value and is never committed.
type TerminalKind uint8

const (
	TerminalNone      TerminalKind = iota // no outcome; never committed
	TerminalCompleted                     // the file is published: TerminalState.Completed
	TerminalFailed                        // TerminalState.Failure says why
	TerminalCancelled                     // TerminalState.Partial says what became of the partial
	// TerminalEndedUnverified: an offer without a size ended when the
	// sender closed (Security.AllowUnknownSize). Never a completion.
	TerminalEndedUnverified
)

// PublicationStage is the publication ledger's stage (§6): how far
// publication went before it became unknown. It is diagnostic; its String
// method names the stage. The stages are ordered, so a later stage compares
// greater.
type PublicationStage uint8

// The publication stages, in order.
const (
	StageNone            PublicationStage = iota // the gate was not claimed
	StageClaimed                                 // claimed; nothing changed on disk yet
	StageIntentDurable                           // the intent to publish is durable; recovery would publish
	StagePublishInFlight                         // the rename had begun; only the worker or a probe can know the result
	StagePublishUnknown                          // a probe could not tell, and the record was handed over
	StagePublished                               // the file is at its final name
	StageCleaned                                 // the sidecar and partial name were removed
)

// TransferID names a transfer within one Client.
type TransferID uint64

// String returns the ID as "transfer-N", for logs and diagnostics.
func (id TransferID) String() string { return "transfer-" + strconv.FormatUint(uint64(id), 10) }

// PartialID names a partial file: its final name in the download directory.
type PartialID string

// HeldReason is why a partial is held for a host decision (§7.9).
type HeldReason uint8

// The reasons a partial is held (§7.9).
const (
	HeldNone                  HeldReason = iota
	HeldOrphan                           // no sidecar
	HeldCorruptSidecar                   // empty, or a bad crc32
	HeldUnknownVersion                   // a sidecar of a newer version
	HeldShorterThanCheckpoint            // synced data has gone missing
	HeldLongerThanSize
	HeldIdentityMismatch // bot, pack, name or size differs
	HeldBusy             // locked, for example by a running transfer
	HeldUnexpectedLinks
	HeldPublicationUnknown // only recovery may settle it
	HeldFinalConflict
	HeldPartialMissing // a sidecar alone
	HeldNotRegular     // the partial name is not a regular file
	HeldForeignOwner   // another user's file (SECURITY.md §6)
)

// PartialInfo describes a partial file.
type PartialInfo struct {
	ID            PartialID  // the partial's name
	Length        uint64     // bytes in the partial
	Size          uint64     // the offered size, from the sidecar
	SizeUnknown   bool       // the offer had no size, and Size is 0
	DurableOffset uint64     // bytes known to be synced, from the last checkpoint (D)
	Finalizing    bool       // publication had begun; recovery owns it
	Held          HeldReason // why it is held for the host, or HeldNone
}

func partialInfo(p store.Partial) PartialInfo {
	return PartialInfo{ID: PartialID(p.Name), Length: p.Length, Size: p.Size, SizeUnknown: p.Unsized,
		DurableOffset: p.DurableOffset, Finalizing: p.Phase == store.PhaseFinalizing, Held: HeldReason(p.Held)}
}

// TransferError is a failed transfer's error. It is shared and immutable once
// committed: do not modify it.
type TransferError struct {
	Kind            ErrorKind    // why it failed
	Retry           RetryClass   // whether the kind is retryable; it is final now either way
	Partial         *PartialInfo // the partial kept, nil when none
	IntentPersisted bool         // recovery may still publish
	op              string
	err             error
}

// Error returns "xdcc: " and the kind's description, then the operation and
// cause when there are any.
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
	PartialKept           PartialDisposition = iota // the partial stays, for a later resume
	PartialDiscarded                                // the partial and its sidecar were deleted
	PartialDiscardPending                           // CancelAndDiscard could not delete it, so it still exists for the host
	partialDispositionCount
)

var partialDispositionNames = [...]string{"kept", "discarded", "discard pending"}

// String returns the disposition's name, for logs and diagnostics.
func (d PartialDisposition) String() string {
	if d < partialDispositionCount {
		return partialDispositionNames[d]
	}
	return "unknown disposition"
}

// Completed describes a published file.
type Completed struct {
	Path           string         // relative to the download directory
	Size           uint64         // the file's size in bytes
	Integrity      IntegrityLevel // how the content was checked
	Publication    Publication    // how durable the final name is known to be
	CleanupPending bool           // the sidecar or partial name remain to be removed
	Attempts       uint32         // the attempts used, from 1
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
	Kind       TerminalKind       // which field is set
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

// ErrClientClosed is returned by Request and Shutdown called after Shutdown.
var ErrClientClosed = errors.New("xdcc: client closed")

// CancelDisposition is Cancel's result (§6, "Cancellation").
type CancelDisposition uint8

const (
	CancelAccepted        CancelDisposition = iota // the transfer will end as cancelled
	CancelTooLate                                  // publication had begun; the transfer will complete or fail
	CancelAlreadyFinished                          // an outcome was already committed
)

// ConflictPolicy is what publication does when the final name exists. The
// zero value is ConflictFail.
type ConflictPolicy uint8

const (
	ConflictFail   ConflictPolicy = iota // fail with KindFinalExists; the existing file is untouched
	ConflictRename                       // publish under a free name, "name (1).ext" and so on
)

// ResolutionOwner is who may still resolve an unknown publication.
type ResolutionOwner uint8

const (
	OwnerWorker      ResolutionOwner = iota // the storage worker, which is still running
	OwnerReconciler                         // the reconciler, which probes again
	OwnerNextStartup                        // recovery at the next NewClient
	resolutionOwnerCount
)

var ownerNames = [...]string{"worker", "reconciler", "next startup"}

// String returns the owner's name, for logs and diagnostics.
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

// String returns the cause's name, for logs and diagnostics.
func (c UnresolvedCause) String() string {
	if c < unresolvedCauseCount {
		return causeNames[c]
	}
	return "unknown cause"
}

// UnresolvedTransfer is a claimed transfer with no outcome (§6, OE-14).
type UnresolvedTransfer struct {
	ID        TransferID       // the transfer
	Stage     PublicationStage // how far publication went
	FinalName string           // the name it was being published under
	Owner     ResolutionOwner  // who may still resolve it
	Cause     UnresolvedCause  // why it is unknown
	Attempts  uint32           // the attempts used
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
	Finished     int                  // transfers with a committed outcome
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
		out.Entries[i] = RecoveryEntry{ID: PartialID(e.Name), FinalName: e.Final, Held: HeldReason(e.Held),
			Published: e.Published, CleanupPending: e.CleanupPending, Err: e.Err}
	}
	return out
}

// String returns the error kind's description, for logs and diagnostics.
func (v ErrorKind) String() string { return machine.ErrorKind(v).String() }

// String returns the retry class's description, for logs and diagnostics.
func (v RetryClass) String() string { return machine.RetryClass(v).String() }

// String returns the integrity level's description, for logs and diagnostics.
func (v IntegrityLevel) String() string { return machine.IntegrityLevel(v).String() }

// String returns the publication's description, for logs and diagnostics.
func (v Publication) String() string { return machine.Publication(v).String() }

// String returns the terminal kind's description, for logs and diagnostics.
func (v TerminalKind) String() string { return machine.TerminalKind(v).String() }

// String returns the held reason's description, for logs and diagnostics.
func (v HeldReason) String() string { return store.HeldReason(v).String() }

// String returns the cancel disposition's description, for logs and diagnostics.
func (v CancelDisposition) String() string { return machine.CancelDisposition(v).String() }

// String returns the conflict policy's description, for logs and diagnostics.
func (v ConflictPolicy) String() string { return store.ConflictPolicy(v).String() }

// String returns the stage's name, for logs and diagnostics.
func (v PublicationStage) String() string { return machine.LedgerStage(v).String() }
