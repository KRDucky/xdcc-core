// SPDX-License-Identifier: GPL-3.0-or-later

package machine

// The decision tables of ARCHITECTURE.md §6 that say who may commit what.
// They read only the gate and the ledger, never the filesystem.

// TaskExitAction is what the supervisor does when the transfer task has exited
// and no outcome is committed (§6 "Supervisor algorithm", steps 3 and 4).
type TaskExitAction uint8

const (
	// TaskExitWaitWorker: the gate is claimed; commit nothing, wait for the worker.
	TaskExitWaitWorker TaskExitAction = iota
	// TaskExitCommitCancelled: the gate is closed; commit Cancelled.
	TaskExitCommitCancelled
	// TaskExitCommitInternal: the gate is closed after a panic; commit Failed(Internal).
	TaskExitCommitInternal
	taskExitCount
)

var taskExitNames = [taskExitCount]string{"wait for worker", "commit cancelled", "commit internal failure"}

func (a TaskExitAction) String() string {
	if a < taskExitCount {
		return taskExitNames[a]
	}
	return "unknown task exit action"
}

// AfterTaskExit applies steps 3 and 4: it attempts Open → Closed, then decides
// from the gate's value. The commit itself is the caller's, through an
// OutcomeCell, so an earlier commit still wins.
func AfterTaskExit(g *Gate, panicked bool) TaskExitAction {
	v, _ := g.Close(false)
	if v == GateClaimed {
		return TaskExitWaitWorker
	}
	if panicked {
		return TaskExitCommitInternal
	}
	return TaskExitCommitCancelled
}

// WorkerExitAction is what the supervisor does when the storage worker exited
// with no outcome committed (§6 "After the worker exits").
type WorkerExitAction uint8

const (
	// WorkerExitNothing: the gate was never claimed, or the record was
	// already handed to the reconciler.
	WorkerExitNothing WorkerExitAction = iota
	// WorkerExitCommitInternal: F2 never started; commit Failed(Internal).
	WorkerExitCommitInternal
	// WorkerExitHandOver: F2 may have acted; hand the record to the reconciler
	// for an immediate probe.
	WorkerExitHandOver
	// WorkerExitCommitCompleted: the file reached its final name; commit
	// Completed with NameUnconfirmed and CleanupPending.
	WorkerExitCommitCompleted
	workerExitCount
)

var workerExitNames = [workerExitCount]string{"nothing", "commit internal failure", "hand over to reconciler", "commit completed"}

func (a WorkerExitAction) String() string {
	if a < workerExitCount {
		return workerExitNames[a]
	}
	return "unknown worker exit action"
}

// AfterWorkerExit reads the ledger and returns the action, with the outcome
// to commit for the two commit actions.
func AfterWorkerExit(stage LedgerStage) (WorkerExitAction, Outcome) {
	switch stage {
	case LedgerClaimed, LedgerIntentDurable:
		return WorkerExitCommitInternal, Outcome{
			Kind:            TerminalFailed,
			Failure:         KindInternal,
			Retry:           RetryNever,
			IntentPersisted: stage == LedgerIntentDurable,
		}
	case LedgerPublishInFlight:
		return WorkerExitHandOver, Outcome{}
	case LedgerPublished, LedgerCleaned:
		return WorkerExitCommitCompleted, Outcome{
			Kind:           TerminalCompleted,
			Publication:    PublicationNameUnconfirmed,
			CleanupPending: true,
		}
	}
	return WorkerExitNothing, Outcome{}
}

// ShutdownAction is what shutdown does at its deadline for a claimed transfer
// with no outcome (§6 "Shutdown", step 7).
type ShutdownAction uint8

const (
	// ShutdownCommitCompleted: publication is known; commit Completed with
	// conservative fields.
	ShutdownCommitCompleted ShutdownAction = iota
	// ShutdownUnresolvedWorker: commit nothing; owner Worker.
	ShutdownUnresolvedWorker
	// ShutdownUnresolvedNextStartup: commit nothing; owner NextStartup.
	ShutdownUnresolvedNextStartup
	shutdownCount
)

var shutdownNames = [shutdownCount]string{"commit completed", "unresolved, worker", "unresolved, next startup"}

func (a ShutdownAction) String() string {
	if a < shutdownCount {
		return shutdownNames[a]
	}
	return "unknown shutdown action"
}

// AtShutdownDeadline decides from the ledger and whether the worker is gone.
// No terminal value is ever committed below Published, because it could be
// false.
func AtShutdownDeadline(stage LedgerStage, workerGone bool) (ShutdownAction, Outcome) {
	if stage == LedgerPublished || stage == LedgerCleaned {
		return ShutdownCommitCompleted, Outcome{
			Kind:           TerminalCompleted,
			Publication:    PublicationNameUnconfirmed,
			CleanupPending: true,
		}
	}
	if workerGone && (stage == LedgerPublishInFlight || stage == LedgerPublishUnknown) {
		return ShutdownUnresolvedNextStartup, Outcome{}
	}
	return ShutdownUnresolvedWorker, Outcome{}
}

// ProbeResult classifies a publication probe (§6 "Publication probe").
type ProbeResult uint8

const (
	// ProbeIndeterminate is the zero value: a failed inspection is never evidence.
	ProbeIndeterminate ProbeResult = iota
	ProbeSame
	ProbeAbsent
	ProbeDifferent
	probeCount
)

var probeNames = [probeCount]string{"indeterminate", "same", "absent", "different"}

func (p ProbeResult) String() string {
	if p < probeCount {
		return probeNames[p]
	}
	return "unknown probe result"
}

// Lookup is the result of one no-follow lookup of a name.
type Lookup uint8

const (
	// LookupFailed is the zero value: any error other than ENOENT, or no
	// stable identity.
	LookupFailed Lookup = iota
	// LookupAbsent: ENOENT.
	LookupAbsent
	// LookupSame: the name has the transfer's file identity.
	LookupSame
	// LookupDifferent: the name holds another file.
	LookupDifferent
	lookupCount
)

var lookupNames = [lookupCount]string{"failed", "absent", "same file", "different file"}

func (l Lookup) String() string {
	if l < lookupCount {
		return lookupNames[l]
	}
	return "unknown lookup"
}

// Probe classifies lookups of the final name n and the partial name p.
func Probe(n, p Lookup) ProbeResult {
	switch {
	case n == LookupSame:
		return ProbeSame
	case n == LookupAbsent && p == LookupSame:
		return ProbeAbsent
	case n == LookupDifferent && p == LookupSame:
		return ProbeDifferent
	}
	return ProbeIndeterminate
}

// ProbeCommit is a probe job's commit for a probe result (§6 "Reconciliation").
// It returns false for Indeterminate, which commits nothing. panicked selects
// Failed(Internal) over Failed(Storage) for Absent.
func ProbeCommit(r ProbeResult, panicked bool) (Outcome, bool) {
	switch r {
	case ProbeSame:
		return Outcome{Kind: TerminalCompleted, Publication: PublicationNameUnconfirmed, CleanupPending: true}, true
	case ProbeAbsent:
		k := KindStorage
		if panicked {
			k = KindInternal
		}
		return Outcome{Kind: TerminalFailed, Failure: k, Retry: RetryNever, IntentPersisted: true}, true
	case ProbeDifferent:
		return Outcome{Kind: TerminalFailed, Failure: KindFinalExists, Retry: RetryNever}, true
	}
	return Outcome{}, false
}
