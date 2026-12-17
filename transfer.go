// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"iter"
	"sync"
	"sync/atomic"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/store"
	"github.com/KRDucky/xdcc-core/policy"
	"github.com/KRDucky/xdcc-core/proto"
)

// Transfer is a handle to one requested pack. It is safe for concurrent
// use. A handle the host stops using needs no action (OE-11).
type Transfer struct {
	c   *Client
	id  TransferID
	req PackRequest
	sh  store.Shared

	ctx  context.Context // cancelled by Cancel, CancelAndDiscard and Shutdown
	stop context.CancelFunc

	mailbox  chan mail
	overflow atomic.Bool // an offer or ACCEPT was lost to a full mailbox
	// lateAccept: an ACCEPT answered a RESUME of an earlier attempt
	// after it gave up (session.go), so the sender answers RESUME.
	lateAccept atomic.Bool
	nudge      chan struct{} // capacity 1: wakes the task after an overflow
	dropped    atomic.Uint64 // notices lost to a full mailbox

	status statusCell
	hub    *hub

	done       chan struct{} // closed after the outcome is committed
	term       atomic.Pointer[TerminalState]
	unresolved atomic.Pointer[UnresolvedTransfer]

	mu        sync.Mutex
	name      policy.SafeName // the final name, once known
	size      uint64
	attempts  uint32
	discarded PartialDisposition

	decide        chan struct{} // capacity 1: wakes the task after DecideResume
	decision      ResumeDecision
	hasDecision   bool
	resumeChecked bool          // the first look for an existing partial is done
	failPartial   *PartialInfo  // the partial a failure leaves, for TransferError
	lastReq       store.Request // the store request of the last offer taken

	reqGen uint64 // generation of the last request sent; the task's alone

	taskDone   chan struct{} // closed when the transfer task returns
	workerBusy atomic.Bool   // the task waits for its storage worker to exit
	storageOps atomic.Int32  // storage jobs the task submitted and has not seen answered
	handedOff  atomic.Bool   // a reconciliation record holds the slot
	slotHeld   atomic.Bool
	// closing is set before the task closes the gate to commit a failure,
	// so a Cancel that finds the gate closed by it answers AlreadyFinished.
	closing atomic.Bool
	// botNick is the bot's current nick: the session follows its NICK
	// changes, and outbound lines go to it (nil: the requested nick).
	botNick atomic.Pointer[proto.BotNick]
	// preexisting: the transfer resumed a partial that existed before it,
	// which it never deletes without a decision (ResumePolicy).
	preexisting atomic.Bool
}

// bot returns the nick lines to the bot go to.
func (t *Transfer) bot() proto.BotNick {
	if p := t.botNick.Load(); p != nil {
		return *p
	}
	return t.req.bot
}

// storageBusy reports whether a storage job of this transfer may still run.
func (t *Transfer) storageBusy() bool { return t.workerBusy.Load() || t.storageOps.Load() > 0 }

type transfer = Transfer

func (t *Transfer) deliver(m mail) {
	select {
	case t.mailbox <- m:
		return
	default:
	}
	switch m.kind {
	case mailNotice:
		t.dropped.Add(1) // a lost notice is a lost IRC message
	default:
		t.overflow.Store(true) // §6: fails the attempt with MailboxOverflow
		select {
		case t.nudge <- struct{}{}:
		default:
		}
	}
}

// ID returns the transfer's ID.
func (t *Transfer) ID() TransferID { return t.id }

// Status returns the latest status.
func (t *Transfer) Status() Status { return t.status.get() }

// WatchStatus returns a watch on the status. Close it when done.
func (t *Transfer) WatchStatus() *StatusWatch { return t.status.watch() }

// Events returns the event stream. Each range over it is one subscription:
// Snapshot first, then events, with Lagged where some were dropped, then
// Finished if there is an outcome (§6, OE-1 to OE-8).
func (t *Transfer) Events(ctx context.Context) iter.Seq[EventItem] { return t.events(ctx) }

// Outcome returns the committed outcome without waiting.
func (t *Transfer) Outcome() (TerminalState, bool) {
	if p := t.term.Load(); p != nil {
		return *p, true
	}
	return TerminalState{}, false
}

// Unresolved reports an unknown publication (§6). It is false once
// terminal.
func (t *Transfer) Unresolved() (UnresolvedTransfer, bool) {
	if _, ok := t.Outcome(); ok {
		return UnresolvedTransfer{}, false
	}
	if p := t.unresolved.Load(); p != nil {
		return *p, true
	}
	return UnresolvedTransfer{}, false
}

// Wait waits for the outcome. It needs no event consumer, and may stay
// pending while publication is unknown (§6); returning because ctx ended
// changes nothing.
func (t *Transfer) Wait(ctx context.Context) (TerminalState, error) {
	select {
	case <-t.done:
		o, _ := t.Outcome()
		return o, nil
	case <-ctx.Done():
		return TerminalState{}, ctx.Err()
	}
}

// Cancel stops the transfer and keeps its partial. It is synchronous and
// idempotent, and never waits for the link.
func (t *Transfer) Cancel() CancelDisposition { return t.cancel(false) }

// CancelAndDiscard stops the transfer and deletes its partial and sidecar.
// A published file is never deleted: after TooLate nothing is discarded.
func (t *Transfer) CancelAndDiscard() CancelDisposition { return t.cancel(true) }

func (t *Transfer) cancel(discard bool) CancelDisposition {
	if _, committed := t.sh.Outcome.Load(); committed {
		return CancelAlreadyFinished
	}
	v, changed := t.sh.Gate.Close(discard)
	switch {
	case changed:
		t.stop()
		return CancelAccepted
	case v == machine.GateClaimed:
		return CancelTooLate
	case t.closing.Load():
		// The task closed the gate to commit a failure (§6, "Who may
		// commit"): the transfer has finished, or is about to.
		return CancelAlreadyFinished
	}
	t.stop() // an earlier cancel closed it: idempotent
	return CancelAccepted
}

// closeForFailure closes the gate before the task commits a failure that is
// not a publication's, as §6 "Who may commit" requires. It reports false
// when a cancel closed it first: the transfer is then Cancelled, not Failed.
func (t *Transfer) closeForFailure() bool {
	t.closing.Store(true)
	v, changed := t.sh.Gate.Close(false)
	if !changed && v.IsClosed() {
		t.closing.Store(false)
		return false
	}
	return true
}

// onCommit runs once, in whichever goroutine committed the outcome: the
// transfer task, the storage worker, the reconciler or the supervisor.
// cause is the error behind a failure, when one is known (§6, "Error
// propagation", rule 4).
func (t *Transfer) onCommit(o machine.Outcome, final string, cause error) {
	t.mu.Lock()
	name, size, attempts, disc := t.name, t.size, t.attempts, t.discarded
	t.mu.Unlock()
	ts := TerminalState{Kind: TerminalKind(o.Kind)}
	switch o.Kind {
	case machine.TerminalCompleted:
		if final == "" {
			final = string(name.Bytes())
		}
		ts.Completed = Completed{Path: final, Size: size, Integrity: IntegrityLevel(o.Integrity),
			Publication: Publication(o.Publication), CleanupPending: o.CleanupPending, Attempts: attempts}
	case machine.TerminalFailed:
		e := &TransferError{Kind: ErrorKind(o.Failure), Retry: RetryClass(o.Retry), IntentPersisted: o.IntentPersisted, err: cause}
		t.mu.Lock()
		e.Partial = t.failPartial
		t.mu.Unlock()
		ts.Failure = e
	case machine.TerminalCancelled:
		ts.Partial = disc
	case machine.TerminalEndedUnverified:
		ts.Unverified = Unverified{Path: string(name.Bytes()) + store.PartialSuffix, Bytes: o.Bytes}
	}
	t.term.Store(&ts)
	t.unresolved.Store(nil)
	st := map[machine.TerminalKind]PublicState{machine.TerminalCompleted: StateCompleted,
		machine.TerminalFailed: StateFailed, machine.TerminalCancelled: StateCancelled,
		machine.TerminalEndedUnverified: StateEndedUnverified}[o.Kind]
	t.status.update(func(s *Status) { s.State = st })
	close(t.done) // OE-1: the cell first, then Finished from it
	t.hub.finish()
	if t.handedOff.Load() {
		t.c.releaseSlot(t)
	}
	t.c.finished(t)
}

// commit commits o, with no cause.
func (t *Transfer) commit(o machine.Outcome) bool { return t.commitCause(o, nil) }

// commitCause commits o with the error that caused a failure.
func (t *Transfer) commitCause(o machine.Outcome, cause error) bool {
	if !t.sh.Outcome.Commit(o) {
		return false
	}
	t.onCommit(o, "", cause)
	return true
}

func (t *Transfer) emit(ev Event) { t.hub.publish(ev) }

// setFailurePartial records the partial a failure leaves in place, for
// TransferError.Partial.
func (t *Transfer) setFailurePartial(p store.Partial) {
	info := partialInfo(p)
	t.mu.Lock()
	t.failPartial = &info
	t.mu.Unlock()
}

// clearFailurePartial forgets the partial an earlier failure left: the
// last attempt's is the one reported.
func (t *Transfer) clearFailurePartial() {
	t.mu.Lock()
	t.failPartial = nil
	t.mu.Unlock()
}

// setUnresolved records who owns an unknown publication. NextStartup is
// final: once shutdown has closed the record, a late write from the task or
// the reconciler, which race with it, cannot hand the transfer back.
func (t *Transfer) setUnresolved(owner ResolutionOwner, cause UnresolvedCause) {
	t.mu.Lock()
	if cur := t.unresolved.Load(); cur != nil && cur.Owner == OwnerNextStartup && owner != OwnerNextStartup {
		t.mu.Unlock()
		return
	}
	u := UnresolvedTransfer{ID: t.id, Stage: PublicationStage(t.sh.Ledger.Load()), FinalName: string(t.name.Bytes()),
		Owner: owner, Cause: cause, Attempts: t.attempts}
	t.unresolved.Store(&u)
	t.mu.Unlock()
	t.status.update(func(s *Status) { s.State = StatePublicationUnknown })
	t.emit(Event{Kind: EventPublicationUnresolved, Unresolved: u})
	if owner == OwnerNextStartup {
		t.hub.finishUnresolved() // the stream ends with no Finished (§6)
	}
}

// onClaim runs on the storage worker right after it claims the gate:
// publication has begun, and Cancel now answers TooLate (§6). The status
// says so at once, not when the task next steps the machine.
func (t *Transfer) onClaim() {
	t.status.update(func(s *Status) {
		if s.State == StateVerifying {
			s.State = StateFinalizing
		}
	})
}
