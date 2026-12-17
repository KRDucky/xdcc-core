// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/store"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/policy"
	"github.com/KRDucky/xdcc-core/proto"
)

// The transfer task (ARCHITECTURE.md §6): one goroutine per transfer. It runs
// the attempts, feeds the state machine its inputs, and carries out the
// machine's actions. It never decides an outcome the machine did not.

// run is the transfer task.
func (t *Transfer) run() {
	defer close(t.taskDone)
	defer func() {
		if r := recover(); r != nil {
			// A panic in the task: commit only what the gate allows (§6).
			switch machine.AfterTaskExit(&t.sh.Gate, true) {
			case machine.TaskExitCommitCancelled:
				t.commit(machine.Outcome{Kind: machine.TerminalCancelled})
			case machine.TaskExitCommitInternal:
				t.commit(machine.Outcome{Kind: machine.TerminalFailed, Failure: machine.KindInternal})
			}
		}
		if !t.handedOff.Load() {
			t.c.releaseSlot(t)
		}
	}()
	if !t.c.sessionSend(t.ctx, sessionReq{kind: reqRegister, t: t}) {
		t.commit(machine.Outcome{Kind: machine.TerminalCancelled})
		return
	}
	defer t.c.sessionSend(context.Background(), sessionReq{kind: reqUnregister, t: t})

	var retry machine.RetryState
	restartNext := false // the bot did not answer RESUME: start from zero
	answered := false    // the bot answered a RESUME of this transfer
	var furthest uint64  // the furthest position any attempt reached
	for attempt := uint32(1); ; attempt++ {
		t.mu.Lock()
		t.attempts = attempt
		t.mu.Unlock()
		t.status.update(func(s *Status) { s.Attempt = attempt })
		t.emit(Event{Kind: EventRequested, Attempt: attempt})
		if t.lateAccept.Load() {
			// An earlier RESUME was answered after its attempt gave
			// up: the sender answers RESUME, so keep the partial.
			answered, restartNext = true, false
		}
		a := newAttempt(t, attempt)
		a.fromZero = restartNext
		end := a.run()
		answered = answered || a.accepted
		if end.handedOff || end.final {
			return
		}
		// Between attempts nothing is expected: offers go to other routes.
		t.c.sessionSend(t.ctx, sessionReq{kind: reqExpect, t: t, expect: expectNothing})
		// The machine failed the attempt and nothing was committed: retry
		// if the policy and the gate allow it, else commit the failure.
		o := end.outcome
		var delay time.Duration
		ok := false
		// Progress for the retry budget is only what no earlier attempt
		// reached: an attempt that restarts from zero and fails at the
		// same place again has made none, however many bytes it moved.
		gain := uint64(0)
		if pos := t.Status().Progress.Position; pos > furthest {
			gain, furthest = pos-furthest, pos
		}
		if !t.c.cfg.NoRetry && o.Retry != machine.RetryNever && t.sh.Gate.Load() == machine.GateOpen && !end.linkClosed {
			retry, delay, ok = machine.RetryPolicy(t.c.cfg.Retry).NextRetry(retry, o.Failure, min(end.w, gain), rand.Uint32())
			// The per-bot budget bounds what every transfer from this
			// bot retries together; spent, the failure is final.
			ok = ok && t.c.budget.take(t.req.bot.Bytes(), time.Now())
		}
		if !ok {
			t.commit(o)
			return
		}
		// A sender without RESUME (the 1994 DCC) never answers it, so the
		// partial can never be resumed from it: the next attempt deletes
		// it and downloads from the start. Nothing unverified is kept.
		// Kept for the rest of the transfer, so later attempts do not each
		// wait for an ACCEPT that will not come. A sender that has answered
		// a RESUME of this transfer has one: its late ACCEPT is a delay,
		// and the next attempt resumes again.
		restartNext = restartNext || (o.Failure == machine.KindAcceptTimeout && !answered)
		t.status.update(func(s *Status) { s.State = StateRetryWait })
		t.emit(Event{Kind: EventRetrying, Attempt: attempt + 1, After: delay, Cause: ErrorKind(o.Failure)})
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-t.ctx.Done():
			timer.Stop()
			t.discardBetweenAttempts()
			t.commit(machine.Outcome{Kind: machine.TerminalCancelled})
			return
		}
	}
}

// discardBetweenAttempts answers CancelAndDiscard during the retry wait. No
// worker holds the partial's lock then, and files are deleted only by a
// worker holding it, so an existing partial is reported as DiscardPending
// for the host to decide, as discardIfAsked does without a worker.
func (t *Transfer) discardBetweenAttempts() {
	if t.sh.Gate.Load() != machine.GateClosedDiscard {
		return
	}
	t.mu.Lock()
	name := t.name
	t.mu.Unlock()
	if name.IsZero() {
		return
	}
	if _, exists := t.c.store.Inspect(name); exists {
		t.mu.Lock()
		t.discarded = PartialDiscardPending
		t.mu.Unlock()
	}
}

// attemptEnd is how an attempt ended.
type attemptEnd struct {
	outcome    machine.Outcome // a failure that the task may retry
	final      bool            // an outcome was committed
	handedOff  bool            // publication unknown: the reconciler owns it
	w          uint64
	linkClosed bool
}

type readResult struct {
	data []byte
	err  error
}

type timerFire struct {
	kind machine.TimerKind
	gen  uint32
}

type dialResult struct {
	conn net.Conn
	err  error
	// Passive only: the connecting address, and whether it differed from
	// the offer's (mismatch) or was closed for that (refused).
	source   netip.AddrPort
	mismatch bool
	refused  bool
}

// attempt is one attempt's I/O around the machine.
type attempt struct {
	t      *Transfer
	c      *Client
	n      uint32
	params machine.Params
	s      machine.State
	start  time.Time

	name      policy.SafeName
	haveName  bool
	sidecar   bool // preflight found a partial for name
	offer     proto.DCCOffer
	approved  policy.ApprovedAddr
	worker    *store.Worker
	results   chan store.Result
	chunks    []uint64 // sizes of chunks submitted, oldest first
	pending   []byte   // the chunk read for the current InBytes
	integrity machine.IntegrityLevel

	timers  [machine.NumTimers]*time.Timer
	fires   chan timerFire
	dials   chan dialResult
	conn    net.Conn
	ln      *net.TCPListener // the passive listener, until it accepts or the attempt ends
	reads   chan readResult
	readEnd chan struct{} // closed to stop the reader
	ack     *ackWriter

	choice      *pendingChoice // a resume decision the attempt waits for
	fromZero    bool           // delete the partial and start from zero
	accepted    bool           // an ACCEPT reached this attempt
	sentRequest bool           // XDCC SEND reached the link
	tookOffer   bool           // offer holds the offer this attempt took
	// takenStale: when taken, the offer equalled one abandoned in the
	// bot's echo window (echo.go). It is judged then, not when the offer
	// is found dead: in M11 and M12 iroffer's real offer came 62 s after
	// the cancel, past the 60 s window, though the repeat came at 21 s.
	takenStale  bool
	requestedAt time.Duration // when XDCC SEND reached the link
	staleSkips  int           // stale offers dropped (staleOffer)
	// resumeTail and resumePos are the last RESUME sent; droppedTail and
	// droppedPos the one sent for an offer staleOffer dropped, whose
	// ACCEPT the session may already have routed here (mail).
	resumeTail, droppedTail proto.ReplyTail
	resumePos, droppedPos   uint64

	linkClosed bool
	cancelCh   <-chan struct{} // the transfer's ctx.Done, nil once the gate is claimed
	done       chan struct{}   // closed when the attempt ends: timers and dialers stop posting
	end        attemptEnd
	ended      bool
}

func newAttempt(t *Transfer, n uint32) *attempt {
	return &attempt{
		t: t, c: t.c, n: n, params: t.c.paramsFor(t.req), s: machine.NewState(n), start: time.Now(),
		results:  make(chan store.Result, store.JobQueue+4),
		fires:    make(chan timerFire, 16),
		dials:    make(chan dialResult, 1),
		done:     make(chan struct{}),
		cancelCh: t.ctx.Done(),
	}
}

// maxChunksInFlight bounds chunk jobs submitted and not yet answered. With
// the one checkpoint, verify or finalize job the machine allows at a time,
// every reply fits in results, so the worker never blocks on a reply and the
// task never blocks on a full job queue (a cycle otherwise). It also bounds
// buffered data to maxChunksInFlight × readBuffer.
const maxChunksInFlight = store.JobQueue / 2

func (a *attempt) now() time.Duration { return time.Since(a.start) }

func (a *attempt) run() attemptEnd {
	defer close(a.done)
	defer a.clearChoice()
	defer a.closeSocket()
	defer a.stopTimers()
	defer a.releaseWorker()

	a.preflight()
	for !a.ended {
		var reads chan readResult
		if a.pending == nil && len(a.chunks) < maxChunksInFlight {
			reads = a.reads
		}
		var exited <-chan store.Exit
		if a.worker != nil {
			exited = a.worker.Exited()
		}
		var decide, decideTimeout chan struct{}
		if a.choice != nil {
			decide, decideTimeout = a.t.decide, a.choice.fire
		}
		select {
		case <-decide:
			a.decided(false)
		case <-decideTimeout:
			a.decided(true)
		case ex := <-exited:
			// The worker stopped by itself: it panicked or crashed.
			a.worker = nil
			a.c.workerGone()
			a.workerExited(ex)
		case m := <-a.t.mailbox:
			a.mail(m)
		case <-a.t.nudge:
			if a.t.overflow.Swap(false) {
				a.step(machine.Input{Kind: machine.InAbort, Err: machine.KindMailboxOverflow})
			}
		case r := <-reads:
			a.read(r)
		case r := <-a.results:
			a.result(r)
		case f := <-a.fires:
			a.step(machine.Input{Kind: machine.InTimer, Timer: f.kind, Gen: f.gen})
		case d := <-a.dials:
			a.dialed(d)
		case <-a.cancelCh:
			a.cancelled()
		case <-a.c.hard:
			// Shutdown deadline: stop without waiting on storage (§6 step 5).
			a.end = attemptEnd{final: true}
			a.ended = true
			a.hardStop()
		}
	}
	return a.end
}

// hardStop commits what a closed gate allows when the shutdown deadline
// ends the attempt: Cancelled, as the supervisor would (§6 step 5), so the
// outcome never depends on whether Shutdown sees this task still running.
// A claimed gate commits nothing here: Shutdown reads the ledger. Nothing
// waits on storage, so a discard asked for is reported pending.
func (a *attempt) hardStop() {
	gate := a.t.sh.Gate.Load()
	if !gate.IsClosed() {
		return
	}
	if gate == machine.GateClosedDiscard && (a.worker != nil || a.haveName && a.sidecar) {
		a.t.mu.Lock()
		a.t.discarded = PartialDiscardPending
		a.t.mu.Unlock()
	}
	a.t.commit(machine.Outcome{Kind: machine.TerminalCancelled})
}

// cancelled runs when the transfer's context ends. The gate decides: a
// closed gate cancels; a claimed one means publication goes on.
func (a *attempt) cancelled() {
	if a.t.sh.Gate.Load().IsClosed() {
		if a.s.Kind().Terminal() {
			return
		}
		a.step(machine.Input{Kind: machine.InCancel})
		return
	}
	// Claimed: keep running until the worker answers. Stop watching ctx.
	a.cancelCh = nil
}

func (a *attempt) preflight() {
	t := a.t
	if len(t.req.fileName) > 0 {
		name, err := policy.SafeNameFromBytes([]byte(t.req.fileName))
		if err != nil {
			a.step(machine.Input{Kind: machine.InPreflight, OK: false, Err: machine.KindPolicyRefused})
			return
		}
		a.setName(name)
	} else {
		t.mu.Lock()
		known := t.name
		t.mu.Unlock()
		if !known.IsZero() {
			a.setName(known) // known from an earlier attempt's offer
		}
	}
	if a.haveName && a.fromZero {
		a.t.needsChoice() // decided: this transfer restarts its own partial
		if a.restartFromZero(func(k machine.ErrorKind) {
			a.step(machine.Input{Kind: machine.InPreflight, OK: false, Err: k})
		}) {
			a.step(a.preflightInput())
		}
		return
	}
	if a.haveName && a.t.needsChoice() {
		if p, exists := a.c.store.Inspect(a.name); exists && a.t.askable(p) {
			preflightFail := func(k machine.ErrorKind) {
				a.step(machine.Input{Kind: machine.InPreflight, OK: false, Err: k})
			}
			a.choose(p, func(d ResumeDecision) {
				switch d {
				case DecideResume:
					a.step(a.preflightInput())
				case DecideRestartFromZero:
					if a.restartFromZero(preflightFail) {
						a.step(a.preflightInput())
					}
				case DecideAbort:
					a.t.cancel(false)
				default:
					preflightFail(machine.KindHeld)
				}
			}, func() { preflightFail(machine.KindResumeDecisionTimeout) })
			return
		}
	}
	a.step(a.preflightInput())
}

func (a *attempt) setName(n policy.SafeName) {
	a.name, a.haveName = n, true
	a.t.mu.Lock()
	a.t.name = n
	a.t.mu.Unlock()
	a.t.status.update(func(s *Status) { s.Name = string(n.Bytes()) })
}

func (a *attempt) preflightInput() machine.Input {
	in := machine.Input{Kind: machine.InPreflight, OK: true}
	if !a.haveName {
		return in
	}
	p, exists := a.c.store.Inspect(a.name)
	if !exists {
		return in
	}
	a.sidecar = true
	if p.Held != store.HeldNone {
		return machine.Input{Kind: machine.InPreflight, OK: false, Err: machine.KindHeld}
	}
	in.L, in.D = p.Length, p.DurableOffset
	in.SidecarSize, in.HasSidecarSize = p.Size, p.Phase == store.PhaseReceiving && p.Size > 0
	return in
}

// step feeds one input to the machine and carries out its actions.
func (a *attempt) step(in machine.Input) {
	var acts []machine.Action
	a.s, acts = machine.Step(a.s, in, a.now(), &a.params)
	for _, act := range acts {
		a.act(act)
	}
	if !a.ended {
		a.publishStatus()
	}
}

func (a *attempt) publishStatus() {
	acct := a.s.Accounting()
	st := publicState(a.s)
	if a.choice != nil {
		st = StateAwaitingDecision
	}
	size := acct.Z
	if a.s.Unsized() {
		size = 0 // Z is only a limit
	}
	a.t.status.update(func(s *Status) {
		s.State = st
		s.Progress = Progress{Position: max(acct.E, acct.A()), Size: size,
			OverlapVerified: acct.V, NewBytes: acct.W}
	})
}

func (a *attempt) act(act machine.Action) {
	if h := a.c.cfg.taskHook; h != nil {
		h(act.Kind)
	}
	switch act.Kind {
	case machine.ActSendRequest:
		a.sendRequest()
	case machine.ActSendCancel:
		a.bestEffort(proto.XDCCCancel)
	case machine.ActSendRemove:
		a.bestEffort(proto.XDCCRemove)
	case machine.ActCheckOffer:
		a.checkOffer()
	case machine.ActSendResume:
		a.sendResume(act.Position)
	case machine.ActConnect:
		a.connect()
	case machine.ActListen:
		a.listen()
	case machine.ActCloseSocket:
		a.closeSocket()
	case machine.ActSetTimer:
		a.setTimer(act.Timer, act.At, act.Gen)
	case machine.ActStopTimer:
		if tm := a.timers[act.Timer]; tm != nil {
			tm.Stop()
		}
	case machine.ActProcessChunk:
		data := a.pending
		a.pending = nil
		a.chunks = append(a.chunks, uint64(len(data)))
		a.job(store.Job{Kind: store.JobChunk, Data: data})
	case machine.ActSendAck:
		if a.ack != nil {
			a.ack.set(act.Position)
		}
	case machine.ActCheckpoint:
		a.job(store.Job{Kind: store.JobCheckpoint, Trigger: act.Trigger})
	case machine.ActVerify:
		a.job(store.Job{Kind: store.JobVerify})
	case machine.ActFinalize:
		a.job(store.Job{Kind: store.JobFinalize, Final: string(a.name.Bytes()),
			Conflict: store.ConflictPolicy(a.t.req.conflict), Integrity: a.integrity, SHA256: a.t.req.sha256})
	case machine.ActCommit:
		a.commit(act.Outcome)
	}
}

// commit ends the attempt. A retryable failure goes back to the task; any
// other outcome is committed here.
func (a *attempt) commit(o machine.Outcome) {
	if o.Kind != machine.TerminalCompleted && a.sentRequest {
		// The bot may still answer for what this attempt gives up, and
		// may repeat the offer it took (echo.go).
		if a.tookOffer {
			a.c.echoes.abandoned(a.t.req.bot.Bytes(), a.offer, time.Now())
		} else {
			a.c.echoes.aborted(a.t.req.bot.Bytes(), time.Now())
		}
	}
	a.ended = true
	a.end.w = a.s.Accounting().W
	a.end.linkClosed = a.linkClosed
	if o.Kind == machine.TerminalFailed && o.Retry != machine.RetryNever && !a.t.sh.Gate.Load().IsClosed() {
		if _, committed := a.t.sh.Outcome.Load(); !committed {
			a.end.outcome = o
			return
		}
	}
	a.end.final = true
	if o.Kind == machine.TerminalCancelled {
		a.discardIfAsked()
	}
	a.t.commit(o)
}

func (a *attempt) discardIfAsked() {
	if a.t.sh.Gate.Load() != machine.GateClosedDiscard {
		return
	}
	disp := PartialKept
	if a.worker != nil {
		r := a.do(store.Job{Kind: store.JobDiscard})
		disp = PartialDiscarded
		if r.Err != nil {
			disp = PartialDiscardPending
		}
	} else if a.haveName && a.sidecar {
		disp = PartialDiscardPending // no worker holds the lock: never delete unowned files
	}
	a.t.mu.Lock()
	a.t.discarded = disp
	a.t.mu.Unlock()
}

// job submits a storage job. The worker's queue is bounded, so this is the
// back-pressure point; it gives up only at the shutdown deadline.
func (a *attempt) job(j store.Job) {
	if a.worker == nil {
		a.result(store.Result{Kind: j.Kind, Err: &store.Error{Kind: store.KindClosed, Op: j.Kind.String()}})
		return
	}
	j.Reply = a.results
	select {
	case a.worker.Jobs() <- j:
	case <-a.c.hard:
	}
}

// do runs one job and waits for it, for jobs after the attempt ended.
func (a *attempt) do(j store.Job) store.Result {
	reply := make(chan store.Result, 1)
	j.Reply = reply
	select {
	case a.worker.Jobs() <- j:
	case <-a.c.hard:
		return store.Result{Err: errors.New("shutdown")}
	}
	select {
	case r := <-reply:
		return r
	case <-a.c.hard:
		return store.Result{Err: errors.New("shutdown")}
	}
}

func (a *attempt) result(r store.Result) {
	if r.Panicked {
		return // the worker's exit follows and decides (§6, "Panic in the worker")
	}
	switch r.Kind {
	case store.JobChunk:
		if len(a.chunks) == 0 {
			return // a chunk dropped after the attempt ended
		}
		n := a.chunks[0]
		a.chunks = a.chunks[1:]
		a.step(machine.Input{Kind: machine.InChunkDone, N: n, Chunk: chunkOutcome(r.Err)})
	case store.JobCheckpoint:
		in := machine.Input{Kind: machine.InCheckpointDone, Position: r.Durable}
		switch {
		case r.Err == nil && r.Recorded:
			in.Checkpoint = machine.CheckpointRecorded
		case r.Err == nil:
			in.Checkpoint = machine.CheckpointSkipped
		case store.KindOf(r.Err) == store.KindDurability:
			in.Checkpoint = machine.CheckpointSyncFailed
		default:
			in.Checkpoint = machine.CheckpointWriteFailed
		}
		a.step(in)
	case store.JobVerify:
		in := machine.Input{Kind: machine.InVerifyDone, OK: r.Err == nil, Length: r.Length}
		if exp := a.t.req.sha256; exp != nil && r.Err == nil {
			in.Digest, in.Integrity = machine.DigestMismatch, machine.IntegritySHA256HostSupplied
			if *exp == r.SHA256 {
				in.Digest = machine.DigestMatch
			}
		} else if exp != nil {
			in.Digest = machine.DigestUnavailable
		}
		a.integrity = machine.IntegritySizeOnly
		if in.Digest == machine.DigestMatch {
			a.integrity = in.Integrity
		}
		a.step(in)
	case store.JobFinalize:
		a.finalized(r)
	}
}

func chunkOutcome(err error) machine.ChunkOutcome {
	switch {
	case err == nil:
		return machine.ChunkOK
	case store.KindOf(err) == store.KindResumeMismatch:
		return machine.ChunkMismatch
	case store.KindOf(err) == store.KindNoSpace:
		return machine.ChunkDiskFull
	default:
		return machine.ChunkStorageError
	}
}

// finalized maps the Finalize job's result. The worker has committed any
// conclusive outcome itself; the machine follows.
func (a *attempt) finalized(r store.Result) {
	if !r.Claimed {
		a.step(machine.Input{Kind: machine.InGateLost})
		return
	}
	a.step(machine.Input{Kind: machine.InGateClaimed})
	o, ok := a.t.sh.Outcome.Load()
	in := machine.Input{Kind: machine.InFinalizeDone, Finalize: machine.FinalizeIndeterminate}
	if ok {
		in.Publication, in.CleanupPending, in.IntentPersisted = o.Publication, o.CleanupPending, o.IntentPersisted
		switch {
		case o.Kind == machine.TerminalCompleted:
			in.Finalize = machine.FinalizePublished
		case o.Failure == machine.KindFinalExists:
			in.Finalize = machine.FinalizeDifferent
		case o.Failure == machine.KindDurabilityFailed:
			in.Finalize = machine.FinalizeF1Failed
		default:
			in.Finalize = machine.FinalizeAbsent
		}
	}
	a.step(in)
	if !ok {
		// Publication unknown: the worker handed the record to the
		// reconciler, or closed it for startup recovery (§6).
		owner := OwnerReconciler
		if a.c.handoff == nil {
			owner = OwnerNextStartup
		}
		a.t.handedOff.Store(owner == OwnerReconciler)
		a.t.setUnresolved(owner, CauseLookupFailed)
		a.ended = true
		a.end = attemptEnd{handedOff: true}
	}
}

func (a *attempt) releaseWorker() {
	if a.worker == nil {
		return
	}
	close(a.worker.Jobs())
	a.t.workerBusy.Store(true)
	select {
	case ex := <-a.worker.Exited():
		a.t.workerBusy.Store(false)
		a.c.workerGone()
		if ex.Panicked || ex.Crashed {
			a.workerExited(ex)
		}
	case <-a.c.hard:
		// Stop waiting, but count the worker until it ends: it may still
		// hand off a record, which the late drain must close.
		go func(w *store.Worker) {
			<-w.Exited()
			a.c.workerGone()
		}(a.worker)
	}
	a.worker = nil
}

// workerExited handles a worker that panicked or crashed: commit only what
// the ledger establishes (§6, machine.AfterWorkerExit).
func (a *attempt) workerExited(ex store.Exit) {
	if _, done := a.t.Outcome(); done || a.end.handedOff {
		return
	}
	switch act, o := machine.AfterWorkerExit(a.t.sh.Ledger.Load()); act {
	case machine.WorkerExitCommitInternal, machine.WorkerExitCommitCompleted:
		a.t.commit(o)
		a.end = attemptEnd{final: true}
	case machine.WorkerExitHandOver:
		// The worker handed its record over before exiting.
		owner := OwnerReconciler
		if a.c.handoff == nil {
			owner = OwnerNextStartup
		}
		a.t.handedOff.Store(owner == OwnerReconciler)
		a.t.setUnresolved(owner, CauseWorkerPanicked)
		a.end = attemptEnd{handedOff: true}
	default:
		// Nothing was claimed: the transfer fails and the partial stays,
		// up to its last durable checkpoint.
		a.t.commit(machine.Outcome{Kind: machine.TerminalFailed, Failure: machine.KindInternal,
			Retry: machine.Classify(machine.KindInternal)})
		a.end = attemptEnd{final: true}
	}
	a.ended = true
}

// mail handles one item from the session.
func (a *attempt) mail(m mail) {
	switch m.kind {
	case mailOffer:
		a.offerMail(m.offer)
	case mailAccept:
		if a.droppedAccept(m.accept) {
			// The ACCEPT for the RESUME sent to a dropped offer, routed
			// before the session saw the next RESUME: late (session.go).
			a.t.lateAccept.Store(true)
			a.c.sess.ignored.Add(1)
			return
		}
		in := machine.Input{Kind: machine.InAccept, Port: m.accept.Tail.Port, Position: m.accept.Position}
		if !bytes.Equal(m.accept.Tail.Token.Bytes(), a.offer.Endpoint.Token.Bytes()) {
			// The machine compares tokens as numbers; the engine compares
			// the bytes, echoed verbatim (PROTOCOL_SPEC.md §8).
			in.Token = 1
		}
		a.t.emit(Event{Kind: EventResumeAccepted, Position: m.accept.Position})
		a.accepted = true
		a.step(in)
	case mailNotice:
		hint, pos, hasPos := classifyNotice(m.text)
		text := noticeText(m.text)
		if hint == machine.HintClosingConnection && a.c.echoes.echo(a.t.req.bot.Bytes(), time.Now()) {
			// The late answer to this client's own abort (echo.go).
			hint = machine.HintOther
		}
		if hint == machine.HintQueued {
			a.t.emit(Event{Kind: EventQueued, QueuePosition: pos, HasQueuePosition: hasPos, Notice: text})
		} else {
			a.t.emit(Event{Kind: EventBotNotice, Notice: text})
		}
		a.step(machine.Input{Kind: machine.InNotice, Hint: hint})
	case mailLinkDown:
		a.step(machine.Input{Kind: machine.InLinkDown})
	case mailLinkClosed:
		a.linkClosed = true
		if a.s.Kind().Negotiating() {
			a.step(machine.Input{Kind: machine.InAbort, Err: machine.KindLinkClosed})
		}
	}
}

// droppedAccept reports whether an ACCEPT answers exactly the RESUME sent to
// an offer staleOffer dropped, and not the pending one.
func (a *attempt) droppedAccept(acc proto.DCCAccept) bool {
	d := a.droppedTail
	if d.Kind == proto.ReplyTailNone || acc.Position != a.droppedPos || !tailMatches(d, acc.Tail) {
		return false
	}
	return a.resumeTail.Kind == proto.ReplyTailNone || !tailMatches(a.resumeTail, acc.Tail) || acc.Position != a.resumePos
}

func (a *attempt) offerMail(o proto.DCCOffer) {
	if a.choice != nil {
		return // a resume decision is pending: the held offer is the one used
	}
	if a.superseded(o) {
		// The RESUME went to a late repeat of an abandoned offer (M12):
		// drop it and take this one as the answer to the request.
		a.staleOffer(machine.KindOfferChanged)
	} else if a.lateRepeat(o) {
		// The other order: the real offer came first (M12).
		a.t.emit(Event{Kind: EventOfferRejected, Cause: ErrorKind(machine.KindOfferChanged)})
		return
	}
	k := a.s.Kind()
	first := k == machine.StateAwaitingOffer || k == machine.StateQueued
	info := machine.OfferInfo{Name: string(o.WireName.Bytes()), Addr: o.Endpoint.Addr, Port: o.Endpoint.Port,
		Size: o.Size, Passive: o.Endpoint.Kind == proto.EndpointPassive, NoSize: !o.HasSize}
	offer := func() { a.step(machine.Input{Kind: machine.InOffer, Offer: info, FromBot: true}) }
	if first {
		a.offer, a.tookOffer = o, true
		a.takenStale = o.Endpoint.Kind == proto.EndpointActive && a.c.echoes.stale(a.t.req.bot.Bytes(), o, time.Now())
		if !a.haveName {
			name, err := policy.SafeNameFromWire(o.WireName)
			if err == nil {
				a.setName(name)
				choice := a.t.needsChoice()
				if p, exists := a.c.store.Inspect(name); exists {
					// A partial exists under the offered name: preflight
					// again with it, as if the name had been known (§7.2),
					// after the resume policy allows it.
					resume := func() {
						a.sidecar = true
						a.restart(p)
						offer()
					}
					if !choice || !a.t.askable(p) {
						resume()
						return
					}
					abort := func(k machine.ErrorKind) { a.step(machine.Input{Kind: machine.InAbort, Err: k}) }
					a.choose(p, func(d ResumeDecision) {
						switch d {
						case DecideResume:
							resume()
						case DecideRestartFromZero:
							if a.restartFromZero(abort) {
								offer()
							}
						case DecideAbort:
							a.t.cancel(false)
						default:
							abort(machine.KindHeld)
						}
					}, func() { abort(machine.KindResumeDecisionTimeout) })
					return
				}
			}
		}
	}
	offer()
}

// restart replays preflight and the sent request with the partial's state.
// It changes no file and sends no line.
func (a *attempt) restart(p store.Partial) {
	in := machine.Input{Kind: machine.InPreflight, OK: p.Held == store.HeldNone, Err: machine.KindHeld,
		L: p.Length, D: p.DurableOffset, SidecarSize: p.Size, HasSidecarSize: p.Phase == store.PhaseReceiving && p.Size > 0}
	s, _ := machine.Step(machine.NewState(a.n), in, a.now(), &a.params)
	if s.Kind() != machine.StateRequesting {
		a.step(in) // held: let the machine fail this attempt
		return
	}
	// At the time the request was sent, so the offer's lag is measured
	// from it (§7.7), as staleOffer does.
	s, acts := machine.Step(s, machine.Input{Kind: machine.InRequestSent}, a.requestedAt, &a.params)
	a.stopTimers()
	a.s = s
	for _, act := range acts {
		a.act(act)
	}
}

// checkOffer is the policy decision on the first offer (SECURITY.md), then
// the storage begin under the offered size.
func (a *attempt) checkOffer() {
	refuse := func(k machine.ErrorKind) {
		a.t.emit(Event{Kind: EventOfferRejected, Cause: ErrorKind(k)})
		a.step(machine.Input{Kind: machine.InVerdict, OK: false, Err: k})
	}
	o, sec := a.offer, a.c.cfg.Security
	switch {
	case !a.haveName:
		refuse(machine.KindPolicyRefused) // the offered name could not be made safe
		return
	case o.Endpoint.Kind == proto.EndpointPassive && !a.c.cfg.Security.Passive.Enabled:
		refuse(machine.KindPolicyRefused) // passive is off by default (SECURITY.md §7)
		return
	case o.Endpoint.Kind == proto.EndpointPassive && a.c.cfg.Security.Passive.SourceCheck == SourceCheckRequireMatch &&
		!func() bool { _, ok := usableClaim(o.Endpoint.Addr); return ok }():
		refuse(machine.KindPolicyRefused) // no address to require a match with
		return
	case !o.HasSize && !sec.AllowUnknownSize:
		refuse(machine.KindPolicyRefused) // SECURITY.md §9: unknown size refused by default
		return
	case sec.MaxFileSize > 0 && o.Size > sec.MaxFileSize:
		refuse(machine.KindPolicyRefused)
		return
	case a.t.req.hasSize && (!o.HasSize || o.Size != a.t.req.size):
		refuse(machine.KindSizeChanged)
		return
	}
	if o.Endpoint.Kind == proto.EndpointActive {
		// SEC-2. A passive offer's address is never connected to.
		approved, err := a.c.net.Check(o.Endpoint.Addr, o.Endpoint.Port)
		if err != nil {
			refuse(machine.KindPolicyRefused)
			return
		}
		a.approved = approved
	}
	req := store.Request{Name: a.name, Network: a.c.cfg.Network, Bot: string(a.t.req.bot.Bytes()),
		Pack: a.t.req.pack.Value, WireName: o.WireName.Bytes(), Size: o.Size, Overlap: a.params.Overlap}
	if !o.HasSize {
		req.Size, req.Unsized = a.s.Accounting().Z, true // the limit the machine set as Z
	}
	if !a.c.reserveWorker() {
		refuse(machine.KindStorage) // the client has shut down
		return
	}
	w, acct, err := a.c.store.Begin(req, &a.t.sh)
	if err != nil {
		a.c.workerGone()
		k := machine.KindStorage
		if store.KindOf(err) == store.KindHeld {
			k = machine.KindHeld
		}
		refuse(k)
		return
	}
	a.worker = w
	if acct != a.s.Accounting() {
		// The files changed between preflight and Begin.
		refuse(machine.KindHeld)
		return
	}
	a.t.mu.Lock()
	a.t.size = o.Size
	a.t.mu.Unlock()
	a.t.emit(Event{Kind: EventOfferAccepted, Name: a.name, Size: o.Size, SizeUnknown: !o.HasSize})
	a.step(machine.Input{Kind: machine.InVerdict, OK: true})
}

// sendRequest hands XDCC SEND to the link, waiting for it to be ready, and
// fails the attempt with LinkStalled after LineSendTimeout.
func (a *attempt) sendRequest() {
	cmd := proto.XDCCCommand{Kind: proto.XDCCSend, Pack: a.t.req.pack}
	line, err := cmd.ToLine(a.t.req.bot, a.c.cfg.XDCCStyle, proto.DefaultLineBudget())
	if err != nil {
		a.step(machine.Input{Kind: machine.InAbort, Err: machine.KindPolicyRefused})
		return
	}
	a.publishStatus() // the wait for the link can be long
	// Before the line, so the session knows of the request before any reply.
	a.c.sessionSend(a.t.ctx, sessionReq{kind: reqExpect, t: a.t, expect: expectOffer})
	switch err := a.c.sendLine(a.t.ctx, line, link.ClassRequest, true); {
	case err == nil:
		a.sentRequest = true
		a.requestedAt = a.now()
		a.step(machine.Input{Kind: machine.InRequestSent})
	case errors.Is(err, errLinkClosed):
		a.linkClosed = true
		a.step(machine.Input{Kind: machine.InAbort, Err: machine.KindLinkClosed})
	case errors.Is(err, errLinkDown):
		a.step(machine.Input{Kind: machine.InLinkDown})
	case a.t.ctx.Err() != nil:
		a.cancelled()
	default:
		a.step(machine.Input{Kind: machine.InAbort, Err: machine.KindLinkStalled})
	}
}

func (a *attempt) bestEffort(kind proto.XDCCCommandKind) {
	cmd := proto.XDCCCommand{Kind: kind}
	if line, err := cmd.ToLine(a.t.req.bot, a.c.cfg.XDCCStyle, proto.DefaultLineBudget()); err == nil {
		a.c.sendBestEffort(line)
	}
}

func (a *attempt) sendResume(pos uint64) {
	tail := proto.ReplyTail{Kind: proto.ReplyTailActive, Port: a.offer.Endpoint.Port}
	if a.offer.Endpoint.Kind == proto.EndpointPassive {
		tail = proto.ReplyTail{Kind: proto.ReplyTailPassive, Token: a.offer.Endpoint.Token}
	}
	msg := proto.DCCMessage{Kind: proto.DCCMessageResume, Resume: proto.DCCResume{
		WireName: a.offer.WireName,
		Tail:     tail,
		Position: pos,
	}}
	body, err := msg.Encode()
	var line proto.OutboundLine
	if err == nil {
		line, err = proto.CTCPPrivmsg(a.t.req.bot, body, proto.DefaultLineBudget())
	}
	if err != nil {
		a.step(machine.Input{Kind: machine.InAbort, Err: machine.KindPolicyRefused})
		return
	}
	a.c.sessionSend(a.t.ctx, sessionReq{kind: reqExpect, t: a.t, expect: expectAccept, tail: msg.Resume.Tail, pos: pos})
	a.resumeTail, a.resumePos = msg.Resume.Tail, pos
	// Failures are classified as in sendRequest.
	switch err := a.c.sendLine(a.t.ctx, line, link.ClassReply, false); {
	case err == nil:
		a.t.emit(Event{Kind: EventResumeRequested, Position: pos})
	case errors.Is(err, errLinkClosed):
		a.linkClosed = true
		a.step(machine.Input{Kind: machine.InAbort, Err: machine.KindLinkClosed})
	case errors.Is(err, errLinkDown):
		a.step(machine.Input{Kind: machine.InLinkDown})
	case a.t.ctx.Err() != nil:
		a.cancelled()
	default:
		a.step(machine.Input{Kind: machine.InAbort, Err: machine.KindLinkStalled})
	}
}

func (a *attempt) setTimer(k machine.TimerKind, at time.Duration, gen uint32) {
	if tm := a.timers[k]; tm != nil {
		tm.Stop()
	}
	fires, done := a.fires, a.done
	a.timers[k] = time.AfterFunc(max(at-a.now(), 0), func() {
		select {
		case fires <- timerFire{kind: k, gen: gen}:
		case <-done:
		}
	})
}

func (a *attempt) stopTimers() {
	for i, tm := range a.timers {
		if tm != nil {
			tm.Stop()
			a.timers[i] = nil
		}
	}
}

func (a *attempt) connect() {
	// SEC-2: refuse the zero value (GD-2) and check again immediately
	// before connecting.
	if a.approved.IsZero() {
		a.step(machine.Input{Kind: machine.InAbort, Err: machine.KindPolicyRefused})
		return
	}
	addr := a.approved.AddrPort()
	if _, err := a.c.net.Check(addr.Addr(), addr.Port()); err != nil {
		a.step(machine.Input{Kind: machine.InAbort, Err: machine.KindPolicyRefused})
		return
	}
	ctx, done, dials := a.t.ctx, a.done, a.dials
	dial := a.c.cfg.Dial
	go func() {
		defer func() { recover() }() // a host dial function must not end the process
		dctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			select {
			case <-done:
				cancel()
			case <-dctx.Done():
			}
		}()
		conn, err := dial(dctx, "tcp", addr.String())
		select {
		case dials <- dialResult{conn: conn, err: err}:
		case <-done:
			if conn != nil {
				conn.Close()
			}
		}
	}()
}

func (a *attempt) dialed(d dialResult) {
	if d.refused || d.mismatch {
		a.t.emit(Event{Kind: EventSourceMismatch, Peer: d.source, Refused: d.refused})
		if d.refused {
			return // the listener keeps listening
		}
	}
	if d.err != nil {
		if a.t.ctx.Err() != nil {
			// Cancelling the transfer cancels the dial too, and this result
			// can win the select over cancelCh: it is the cancellation, not
			// a connect failure.
			a.cancelled()
			return
		}
		if a.staleOffer(machine.KindConnectFailed) {
			return
		}
		a.step(machine.Input{Kind: machine.InSocketFailed})
		return
	}
	if k := a.s.Kind(); k != machine.StateConnecting && k != machine.StateListening {
		d.conn.Close() // the attempt moved on
		return
	}
	a.ln = nil // acceptPassive closed it on accepting
	a.conn = d.conn
	a.reads = make(chan readResult, 1)
	a.readEnd = make(chan struct{})
	acct := a.s.Accounting()
	ackSize := acct.Z
	if a.s.Unsized() {
		ackSize = 0 // a sender without a size is a 1994 one: 4-byte ACKs under AckWidthAuto
	}
	a.ack = newAckWriter(d.conn, ackSize, acct.P, a.t.req.ack)
	go readLoop(d.conn, a.reads, a.readEnd)
	if ap, err := netip.ParseAddrPort(d.conn.RemoteAddr().String()); err == nil {
		a.t.emit(Event{Kind: EventConnected, Peer: ap})
	}
	a.step(machine.Input{Kind: machine.InSocketReady})
}

// superseded reports whether o, arriving while a RESUME waits, shows that
// the offer the attempt took was a late repeat: the taken offer equals one
// an abandoned attempt took in the bot's window, and o offers the same file
// (name and size) on another endpoint. In the M11 long-name cell iroffer's
// repeat of the cancelled transfer's offer arrived after the new request;
// the attempt took it and sent RESUME for its port, which iroffer matched
// by name to the new transfer; the new transfer's own offer then failed
// the attempt as OfferChanged. A fixed-port sender never sends o here: its
// new offer equals the old one. The RESUME already sent is retired by the
// next one, so its ACCEPT is ignored as late (session.go).
func (a *attempt) superseded(o proto.DCCOffer) bool {
	if a.s.Kind() != machine.StateResumeRequested || !a.tookOffer || sameOffer(o, a.offer) ||
		o.Endpoint.Kind != proto.EndpointActive || !o.HasSize || o.Size != a.offer.Size ||
		!bytes.Equal(o.WireName.Bytes(), a.offer.WireName.Bytes()) {
		return false
	}
	return a.takenStale || a.c.echoes.stale(a.t.req.bot.Bytes(), a.offer, time.Now())
}

// lateRepeat reports whether o, arriving after the attempt took an offer,
// is a late repeat of an offer an abandoned attempt took in the bot's echo
// window, while the offer taken was not: the bot's repeat of a transfer it
// has closed, queued behind the real offer. It is ignored; before, it
// differed from the offer taken and failed the attempt as OfferChanged. A
// fixed-port sender's offers are all equal, so this never fires for one.
func (a *attempt) lateRepeat(o proto.DCCOffer) bool {
	if !a.tookOffer || a.takenStale || o.Endpoint.Kind != proto.EndpointActive || sameOffer(o, a.offer) {
		return false
	}
	return a.c.echoes.stale(a.t.req.bot.Bytes(), o, time.Now())
}

// maxStaleOffersPerAttempt bounds the stale offers one attempt drops. A bot
// that only ever repeats a dead offer then fails the attempt as before.
const maxStaleOffersPerAttempt = 3

// staleOffer drops the offer the attempt took when it equals an active
// offer an abandoned attempt took in the bot's window (echo.go): a late
// repeat of a transfer the bot has closed, not the answer to this request.
// It is called when the connection to the offer failed, or when, while a
// RESUME waits, a new offer of the same file came on another endpoint
// (superseded). The attempt goes back to waiting for the offer, as replayed
// from its request, with the offer timer at its first deadline; it sends
// nothing, so the bot's live transfer is not cancelled, and no attempt or
// retry is spent. cause is the EventOfferRejected cause. It reports
// whether it did so.
func (a *attempt) staleOffer(cause machine.ErrorKind) bool {
	o, bot, now := a.offer, a.t.req.bot.Bytes(), time.Now()
	if a.staleSkips >= maxStaleOffersPerAttempt || !a.tookOffer || o.Endpoint.Kind != proto.EndpointActive ||
		a.choice != nil || !(a.takenStale || a.c.echoes.stale(bot, o, now)) {
		return false
	}
	a.staleSkips++
	a.c.echoes.abandoned(bot, o, now) // dead: a further repeat is stale too
	a.droppedTail, a.droppedPos = a.resumeTail, a.resumePos
	a.resumeTail = proto.ReplyTail{}
	a.releaseWorker() // Begin's worker; no data was written
	a.offer, a.tookOffer, a.takenStale, a.approved = proto.DCCOffer{}, false, false, policy.ApprovedAddr{}
	in := a.preflightInput()
	s, _ := machine.Step(machine.NewState(a.n), in, a.requestedAt, &a.params)
	if s.Kind() != machine.StateRequesting {
		a.step(machine.Input{Kind: machine.InAbort, Err: machine.KindHeld})
		return true
	}
	s, acts := machine.Step(s, machine.Input{Kind: machine.InRequestSent}, a.requestedAt, &a.params)
	a.stopTimers()
	for drained := false; !drained; {
		select {
		case <-a.fires: // a fire of a stopped timer: its generation may recur
		default:
			drained = true
		}
	}
	a.s = s
	a.t.emit(Event{Kind: EventOfferRejected, Cause: ErrorKind(cause)})
	for _, act := range acts {
		a.act(act)
	}
	a.publishStatus()
	return true
}

func (a *attempt) read(r readResult) {
	if len(r.data) > 0 {
		a.pending = r.data
		a.step(machine.Input{Kind: machine.InBytes, N: uint64(len(r.data))})
		if a.pending != nil {
			a.pending = nil // the machine refused the bytes (overrun)
		}
	}
	if r.err != nil && !a.ended && a.conn != nil {
		// Only a clean EOF can end an offer without a size; a reset or
		// other error never does (§7.4), including a reset the ACK
		// writer saw first. Stopping the writer sends the final ACK
		// and waits for it, so a reset it meets is known here.
		clean := errors.Is(r.err, io.EOF)
		if clean && a.s.Unsized() {
			a.ack.close()
			clean = !a.ack.wasReset()
		}
		a.step(machine.Input{Kind: machine.InPeerClosed, OK: clean})
	}
}

func (a *attempt) closeSocket() {
	a.closeListener()
	if a.conn == nil {
		return
	}
	a.ack.close()
	close(a.readEnd)
	a.conn.Close()
	a.conn, a.reads, a.ack = nil, nil, nil
}
