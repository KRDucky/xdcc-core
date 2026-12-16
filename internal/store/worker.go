// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash/crc32"
	"os"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"golang.org/x/sys/unix"
)

// Shared is the state a transfer's tasks share with its worker: the gate, the
// ledger and the outcome cell (ARCHITECTURE.md §6). It outlives the worker.
type Shared struct {
	Gate    machine.Gate
	Ledger  machine.Ledger
	Outcome machine.OutcomeCell
	// Committed, if set, is called once by whichever goroutine commits the
	// outcome, right after the commit, with the published name for a
	// completion. It must not block.
	Committed func(o machine.Outcome, final string)
	// Handoff receives the record when publication is unknown and the worker
	// exits without an outcome. Nil means no reconciler: the record is closed
	// and startup recovery owns the partial.
	//
	// The send blocks: until a receiver takes the record, the finalize job
	// does not return and the worker keeps its goroutine, and the record its
	// descriptor and lock. A non-nil channel must therefore always be drained,
	// or be buffered with room for every worker that can hand off at once.
	// The store cannot fall back to closing the record instead, because the
	// caller decides from Handoff alone whether the reconciler or the next
	// startup owns the transfer.
	Handoff chan<- *Record
}

// JobKind is a storage job.
type JobKind uint8

const (
	JobChunk JobKind = iota
	JobCheckpoint
	JobVerify
	JobFinalize
	JobDiscard
	jobKindCount
)

var jobNames = [jobKindCount]string{"chunk", "checkpoint", "verify", "finalize", "discard"}

func (k JobKind) String() string {
	if k < jobKindCount {
		return jobNames[k]
	}
	return "unknown job"
}

// ConflictPolicy decides what happens when the final name exists.
type ConflictPolicy uint8

const (
	ConflictFail   ConflictPolicy = iota // FinalExists
	ConflictRename                       // "name (1).ext", through the same no-replace path
)

var conflictNames = [...]string{"fail", "rename"}

func (c ConflictPolicy) String() string {
	if int(c) < len(conflictNames) {
		return conflictNames[c]
	}
	return "unknown conflict policy"
}

// maxRename bounds the rename candidates tried.
const maxRename = 99

// Job is one storage job. Reply, if not nil, receives exactly one Result.
type Job struct {
	Kind      JobKind
	Data      []byte          // JobChunk
	Trigger   machine.Trigger // JobCheckpoint
	Final     string          // JobFinalize: the final name N, default the request name
	Conflict  ConflictPolicy  // JobFinalize
	Integrity machine.IntegrityLevel
	SHA256    *[32]byte // JobFinalize: recorded in the sidecar, checked by recovery
	MD5       *[16]byte
	Reply     chan<- Result
}

// Result is a job's result.
type Result struct {
	Kind       JobKind
	Err        error
	Accounting machine.Accounting
	Durable    uint64 // D after the job
	Recorded   bool   // a checkpoint advanced the sidecar
	DirSync    bool   // false once a directory sync (CP6 or F3) was unsupported
	// JobVerify
	SHA256 [32]byte
	MD5    [16]byte
	CRC32  uint32
	Length uint64 // fstat length of the open partial (§7.5 check 8)
	// JobFinalize
	Claimed bool   // false: the gate was closed first and nothing was done, or the job panicked (read the ledger)
	Path    string // the published name
	// Panicked: the job panicked. Err says so, and the worker's Exit,
	// with Panicked set, follows at once: an owner decides the outcome
	// from the Exit and the ledger, not from this result.
	Panicked bool
}

// Exit describes how a worker ended.
type Exit struct {
	Panicked bool // a job or the exit checkpoint panicked
	Crashed  bool // a FailCrash failpoint stopped it
}

// Worker owns one partial: its descriptor, lock, sidecar, V, W, D and the
// poison flag. It runs jobs strictly in order on its own goroutine.
type Worker struct {
	s    *Store
	req  Request
	sh   *Shared
	part *os.File
	id   identity
	sc   Sidecar // the last sidecar made durable
	acc  machine.Accounting

	poisoned  bool // a sync failed: nothing after D is trusted, ever (INV-19)
	ended     bool // the attempt ended: chunk jobs are dropped
	crashed   bool
	discarded bool // the partial and sidecar are deleted: every later job is refused
	panicked  bool // a job panicked: no state is trusted, every later job is refused
	dirSync   bool
	final     string // the name F2 is publishing to, while it runs

	jobs   chan Job
	exited chan Exit
	exit   Exit
}

// JobQueue is the depth of a worker's job channel.
const JobQueue = 16

func newWorker(s *Store, req Request, sh *Shared, part *os.File, info fileInfo, sc Sidecar, acc machine.Accounting) *Worker {
	return &Worker{s: s, req: req, sh: sh, part: part, id: s.idOf(info), sc: sc, acc: acc,
		dirSync: true, jobs: make(chan Job, JobQueue), exited: make(chan Exit, 1)}
}

func (w *Worker) start() { go w.run() }

// Jobs is the job channel. The transfer task is its only sender and closes it
// when it ends; closing cannot interrupt a running job.
func (w *Worker) Jobs() chan<- Job { return w.jobs }

// Exited receives one Exit when the worker has stopped and released its lock.
// After a job panics it is sent at once, without waiting for the job channel
// to close; the worker then only answers later jobs as closed.
func (w *Worker) Exited() <-chan Exit { return w.exited }

// Do submits j and waits for its result. It is for callers that own the job
// channel.
func (w *Worker) Do(j Job) Result {
	reply := make(chan Result, 1)
	j.Reply = reply
	w.jobs <- j
	return <-reply
}

func (w *Worker) run() {
	sent := false
	defer func() {
		if r := recover(); r != nil { // a panic outside a job: the exit checkpoint
			w.exit.Panicked = true
			if w.sh.Ledger.Load() == machine.LedgerPublishInFlight && w.part != nil {
				// F2 may have acted: keep the lock and let the
				// reconciler probe (machine.WorkerExitHandOver).
				w.handOff(w.final, true)
			}
			w.release()
		}
		if !sent {
			w.exited <- w.exit
		}
	}()
	for j := range w.jobs {
		r := w.runJob(j)
		if j.Reply != nil {
			j.Reply <- r
		}
		if w.panicked && !sent {
			// Report the exit now, as a panic that ended the goroutine
			// would, but keep receiving: every later job is answered as
			// closed, so no caller in Do waits forever. A panic during F2
			// may have published: keep the lock and let the reconciler
			// probe (machine.WorkerExitHandOver), as for any other panic.
			if w.sh.Ledger.Load() == machine.LedgerPublishInFlight && w.part != nil {
				w.handOff(w.final, true)
			}
			w.release()
			w.exited <- w.exit
			sent = true
		}
	}
	// A checkpoint would recreate a discarded sidecar, and after a panic
	// nothing the worker holds is trusted enough to record.
	if !w.crashed && !w.discarded && !w.panicked {
		w.checkpoint(machine.TriggerFailure)
	}
	w.release()
}

// errPanicked is the cause of the error a panicking job returns, and of every
// later job's refusal.
var errPanicked = errors.New("the storage worker panicked")

// runJob runs j and turns a panic in it into a KindInternal result, so the
// job's caller is answered. The worker is then poisoned for good: the panic
// may have left the accounting, the sidecar record or the descriptor half
// updated, so no later job, and not the exit checkpoint, acts on them.
func (w *Worker) runJob(j Job) (r Result) {
	defer func() {
		if p := recover(); p != nil {
			w.panicked, w.ended = true, true
			w.exit.Panicked = true
			r = w.result(j.Kind, &Error{Kind: KindInternal, Op: j.Kind.String(), Err: fmt.Errorf("%w: %v", errPanicked, p)})
			r.Panicked = true
		}
	}()
	return w.do(j)
}

func (w *Worker) release() {
	if w.part != nil {
		w.part.Close() // closing the descriptor releases the flock
		w.part = nil
		w.s.unref() // the worker's reference goes with its descriptor
	}
}

func (w *Worker) result(k JobKind, err error) Result {
	return Result{Kind: k, Err: err, Accounting: w.acc, Durable: w.acc.D, DirSync: w.dirSync}
}

func (w *Worker) do(j Job) Result {
	if w.crashed {
		return w.result(j.Kind, &Error{Kind: KindClosed, Op: j.Kind.String(), Err: errCrash})
	}
	if w.panicked {
		return w.result(j.Kind, &Error{Kind: KindClosed, Op: j.Kind.String(), Err: errPanicked})
	}
	if w.discarded {
		// A chunk or checkpoint now would write a sidecar with no partial,
		// which every later request would hold as partial missing.
		return w.result(j.Kind, &Error{Kind: KindClosed, Op: j.Kind.String(), Err: errDiscarded})
	}
	var r Result
	switch j.Kind {
	case JobChunk:
		if w.ended {
			// Queued chunks are dropped once the attempt ends (M3 finding).
			return w.result(j.Kind, &Error{Kind: KindClosed, Op: "chunk"})
		}
		r = w.result(j.Kind, w.chunk(j.Data))
	case JobCheckpoint:
		rec, err := w.checkpoint(j.Trigger)
		r = w.result(j.Kind, err)
		r.Recorded = rec
	case JobVerify:
		r = w.verify()
	case JobFinalize:
		r = w.finalize(j)
	case JobDiscard:
		err := w.discard()
		w.discarded = err == nil
		r = w.result(j.Kind, err)
	default:
		r = w.result(j.Kind, &Error{Kind: KindInvalid, Op: "job"})
	}
	// A job can move D and the directory-sync state after its result was
	// started (finalize's F1 and F3), so the result reports them as they are
	// now.
	r.Accounting, r.Durable, r.DirSync = w.acc, w.acc.D, w.dirSync
	if r.Err != nil {
		w.ended = true
		if errors.Is(r.Err, errCrash) {
			w.crashed = true
			w.exit.Crashed = true
			w.release() // a killed process's descriptors close with it
		}
	}
	return r
}

// chunk processes received bytes (§7.6 "Processing a chunk"): the first part
// is compared with the partial at P + V, the rest written at E + W.
func (w *Worker) chunk(data []byte) error {
	n := uint64(len(data))
	a := &w.acc
	if a.P+a.R+n > a.Z || a.P+a.R+n < a.P+a.R {
		return &Error{Kind: KindOverrun, Op: "chunk"}
	}
	compare, write := a.Split(a.R, n)
	if compare > 0 {
		buf := make([]byte, compare)
		if err := w.s.fs.fp.do(StepRead, func() error {
			_, err := w.part.ReadAt(buf, int64(a.P+a.V))
			return err
		}); err != nil {
			return ioError("chunk", err)
		}
		if !bytes.Equal(buf, data[:compare]) {
			return &Error{Kind: KindResumeMismatch, Op: "chunk"}
		}
		a.V += compare
		a.R += compare
	}
	if write == 0 {
		return nil
	}
	if a.W == 0 && a.L > a.E {
		// The tail after E is untrusted; it is cut at the first new write
		// (§7.9 "Between checkpoints").
		if err := w.s.fs.fp.do(StepTruncate, func() error { return w.part.Truncate(int64(a.E)) }); err != nil {
			return ioError("chunk", err)
		}
		a.L = a.E
	}
	if err := w.s.fs.fp.do(StepWrite, func() error {
		_, err := w.part.WriteAt(data[compare:], int64(a.E+a.W))
		return err
	}); err != nil {
		return ioError("chunk", err)
	}
	a.W += write
	a.R += write
	return nil
}

// checkpoint is CP1 to CP7 (§7.9). It reports whether the sidecar advanced.
// Every failure ends the attempt; a sync failure also poisons the worker.
func (w *Worker) checkpoint(t machine.Trigger) (bool, error) {
	target, ok, err := machine.PlanCheckpoint(w.acc, w.acc.D, w.poisoned, t) // CP1
	if err != nil {
		return false, &Error{Kind: KindInternal, Op: "checkpoint", Err: err}
	}
	if !ok {
		return false, nil
	}
	if err := w.s.fs.fdatasync(StepCP2, w.part); err != nil { // CP2
		return false, w.syncFailed("CP2", err)
	}
	next := w.sc
	next.DurableOffset = target
	if err := w.writeSidecar(next); err != nil {
		return false, err
	}
	w.acc.D = target // CP7
	return true, nil
}

// writeSidecar is CP3 to CP6: temp file, fsync, rename, directory sync.
func (w *Worker) writeSidecar(next Sidecar) error {
	base := w.req.base()
	next.Seq = w.sc.Seq + 1
	next.Updated = w.s.timestamp()
	tmp, err := w.s.fs.open(stepCount, base+suffixTemp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return ioError("CP3", err)
	}
	b := next.encode()
	err = w.s.fs.fp.do(StepCP3, func() error { _, err := tmp.Write(b); return err })
	if err != nil {
		tmp.Close()
		return ioError("CP3", err)
	}
	if err := w.s.fs.fsync(StepCP4, tmp); err != nil {
		tmp.Close()
		return w.syncFailed("CP4", err)
	}
	if err := tmp.Close(); err != nil {
		return ioError("CP4", err)
	}
	if err := w.s.fs.rename(StepCP5, base+suffixTemp, base+suffixSidecar); err != nil {
		return ioError("CP5", err)
	}
	w.sc = next // the rename happened: readers see the new record
	unsupported, err := w.s.fs.syncDir(StepCP6)
	if err != nil {
		return w.syncFailed("CP6", err)
	}
	if unsupported {
		w.dirSync = false
	}
	return nil
}

func (w *Worker) syncFailed(op string, err error) error {
	if errors.Is(err, errCrash) {
		return err
	}
	w.poisoned = true // never retried on the same data (LWN 752063)
	return &Error{Kind: KindDurability, Op: op, Err: err}
}

// verify reads the whole file and returns its digests. For an unsized
// request it first makes the partial durable up to A (CP1 to CP7), since an
// unsized transfer ends at its partial name, not through finalize's F0:
// an error then means the bytes the outcome reports are not known to be on
// disk (ARCHITECTURE.md §7.4).
func (w *Worker) verify() Result {
	r := w.result(JobVerify, nil)
	if w.req.Unsized {
		if _, err := w.checkpoint(machine.TriggerFailure); err != nil {
			r.Err = err
			return r
		}
	}
	sh, mh, ch := sha256.New(), md5.New(), crc32.NewIEEE()
	buf := make([]byte, 256<<10)
	var off uint64
	end := w.acc.Z
	if w.req.Unsized {
		end = w.acc.A() // Z is only a limit: digest what was received
	}
	for off < end {
		n := min(uint64(len(buf)), end-off)
		err := w.s.fs.fp.do(StepRead, func() error {
			_, err := w.part.ReadAt(buf[:n], int64(off))
			return err
		})
		if err != nil {
			r.Err = ioError("verify", err)
			return r
		}
		sh.Write(buf[:n])
		mh.Write(buf[:n])
		ch.Write(buf[:n])
		off += n
	}
	copy(r.SHA256[:], sh.Sum(nil))
	copy(r.MD5[:], mh.Sum(nil))
	r.CRC32 = ch.Sum32()
	info, err := fstat(w.part)
	if err != nil {
		r.Err = ioError("verify", err)
		return r
	}
	r.Length = uint64(info.size)
	return r
}

// finalize is F0 to F6 (§7.10), one uninterrupted job. The gate claim is its
// first action after F0, so it can never say Claimed for work not started.
func (w *Worker) finalize(j Job) Result {
	r := w.result(JobFinalize, nil)
	base := w.req.base()
	final := j.Final
	if final == "" {
		final = base
	}
	// The final name is used as a path relative to the directory: refuse
	// anything but one safe component ("../x", "a/b", "..", NUL), before any
	// step runs or the gate is claimed.
	if !isSafeName(final) {
		r.Err = &Error{Kind: KindInvalid, Op: "finalize", Err: errFinalName}
		return r
	}
	// An offer without a size is never published (ARCHITECTURE.md §7.4):
	// its length proves nothing. The machine never asks; refuse anyway.
	if w.req.Unsized {
		r.Err = &Error{Kind: KindInvalid, Op: "finalize", Err: errUnsizedFinalize}
		return r
	}
	// F0: final permissions, then fsync. Still cancellable.
	err := w.s.fs.fp.do(StepF0, func() error {
		if err := w.part.Chmod(w.s.mode); err != nil {
			return err
		}
		return ignoringEINTR(func() error { return unix.Fsync(int(w.part.Fd())) })
	})
	if err != nil {
		if !errors.Is(err, errCrash) {
			w.restorePrivate()
		}
		r.Err = w.syncFailed("F0", err)
		return r
	}
	// G: claim the gate. Losing to Cancel means publishing nothing, and the
	// partial that stays behind gets its private mode back from F0.
	if _, ok := w.sh.Gate.Claim(); !ok {
		if err := w.restorePrivate(); err != nil {
			r.Err = ioError("F0", err)
		}
		return r
	}
	r.Claimed = true
	w.sh.Ledger.Advance(machine.LedgerClaimed)
	// fail ends a claimed finalisation that did not publish: F1 failed, or F2
	// is conclusively not published (Absent, or Different with no rename
	// left). The partial stays at P, so it gets its private mode back from
	// F0. This is best effort: r.Err already says why the job failed.
	fail := func(kind machine.ErrorKind, intent bool, err error) Result {
		w.restorePrivate()
		r.Err = err
		w.sh.commit(machine.Outcome{Kind: machine.TerminalFailed, Failure: kind,
			Retry: machine.Classify(kind), IntentPersisted: intent}, "")
		return r
	}
	for attempt := 0; ; attempt++ {
		if err := w.recordIntent(j, final); err != nil { // F1
			if errors.Is(err, errCrash) {
				r.Err = err
				return r
			}
			intent := w.sc.Phase == PhaseFinalizing
			return fail(machine.KindDurabilityFailed, intent, err)
		}
		w.sh.Ledger.Advance(machine.LedgerIntentDurable)
		w.sh.Ledger.Advance(machine.LedgerPublishInFlight)
		w.final = final
		linked, res, err := w.publish(final) // F2
		if errors.Is(err, errCrash) {
			r.Err = err
			return r
		}
		switch res {
		case ProbeSame:
			w.sh.Ledger.Advance(machine.LedgerPublished)
			r.Path = final
			return w.cleanup(r, j, final, linked) // F3 to F6
		case ProbeAbsent:
			var se *Error
			if !errors.As(err, &se) { // publish's own errors already carry their kind
				err = &Error{Kind: KindIO, Op: "F2", Err: err}
			}
			return fail(machine.KindStorage, true, err)
		case ProbeDifferent:
			if j.Conflict != ConflictRename || attempt >= maxRename {
				return fail(machine.KindFinalExists, true, &Error{Kind: KindFinalExists, Op: "F2", Err: err})
			}
			// The ledger's only backward move: back to IntentDurable for
			// the new name's F1.
			w.sh.Ledger.Advance(machine.LedgerIntentDurable)
			final = conflictName(base, attempt+1)
			continue
		}
		// Indeterminate: hand the record over and exit with no outcome.
		w.sh.Ledger.Advance(machine.LedgerPublishUnknown)
		w.handOff(final, false)
		r.Err = &Error{Kind: KindIO, Op: "F2", Err: fmt.Errorf("publication unknown: %w", err)}
		return r
	}
}

// restorePrivate gives an unpublished partial back the mode it is created
// with, undoing F0's chmod, so a partial that stays behind after a cancelled
// or failed finalisation is not readable by the group.
func (w *Worker) restorePrivate() error {
	return w.part.Chmod(partialMode)
}

// errDiscarded refuses a job sent after a successful discard.
var errDiscarded = errors.New("the transfer was discarded")

// Reasons the F1 checkpoint plan declines to advance without an error.
var (
	errPoisoned          = errors.New("an earlier sync failed: data after the durable offset is not trusted")
	errOverlapUnverified = errors.New("the resume overlap is not yet verified")
)

// recordIntent is F1: phase finalizing, final name, file id, D = Z, through
// rule CE with trigger Finalize, then CP2 to CP7.
func (w *Worker) recordIntent(j Job, final string) error {
	target, ok, err := machine.PlanCheckpoint(w.acc, w.acc.D, w.poisoned, machine.TriggerFinalize)
	switch {
	case err != nil:
		return &Error{Kind: KindInternal, Op: "F1", Err: err}
	case !ok && w.poisoned:
		return &Error{Kind: KindDurability, Op: "F1", Err: errPoisoned}
	case !ok:
		return &Error{Kind: KindInternal, Op: "F1", Err: errOverlapUnverified}
	}
	if err := w.s.fs.fdatasync(StepCP2, w.part); err != nil {
		return w.syncFailed("F1", err)
	}
	next := w.sc
	next.Phase = PhaseFinalizing
	next.FinalName = &final
	ino := w.id.ino
	next.FileID = &ino
	if w.id.birth != 0 {
		birth := w.id.birth
		next.FileBirth = &birth
	}
	next.DurableOffset = target
	if j.SHA256 != nil {
		s := fmt.Sprintf("%x", *j.SHA256)
		next.SHA256 = &s
	}
	if j.MD5 != nil {
		s := fmt.Sprintf("%x", *j.MD5)
		next.MD5 = &s
	}
	if err := w.writeSidecar(next); err != nil {
		return err
	}
	w.acc.D = target
	return nil
}

// publish is F2: no-replace rename, or a hard link where renameat2 is
// unsupported. A returned error proves nothing, so anything but success
// goes through the probe. It reports whether the hard-link path was used.
func (w *Worker) publish(final string) (bool, ProbeResult, error) {
	partial := w.req.base() + suffixPartial
	// F2 acts on names. Refuse if P no longer names this file, and confirm
	// N's identity afterwards, so a swapped name is never reported as ours.
	if l := w.s.fs.stat(StepLookupPartial, partial); !l.present || !w.id.is(l.info) {
		return false, w.s.probe(final, partial, w.id), &Error{Kind: KindIO, Op: "F2", Err: errors.New("partial name no longer holds this file")}
	}
	confirm := func(linked bool) (bool, ProbeResult, error) {
		res := w.s.probe(final, partial, w.id)
		if res == ProbeSame {
			return linked, res, nil
		}
		return linked, res, &Error{Kind: KindIO, Op: "F2", Err: errors.New("published name does not hold this file")}
	}
	err := w.s.fs.renameNoReplace(partial, final)
	if err == nil {
		return confirm(false)
	}
	if errors.Is(err, errCrash) {
		return false, ProbeIndeterminate, err
	}
	linked := false
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
		linked = true
		err = w.s.fs.link(partial, final)
		if err == nil {
			return confirm(true)
		}
		if errors.Is(err, errCrash) {
			return true, ProbeIndeterminate, err
		}
		if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EOPNOTSUPP) {
			// Neither path exists here: fail explicitly, never check-then-rename.
			if res := w.s.probe(final, partial, w.id); res != ProbeAbsent {
				return true, res, err
			}
			return true, ProbeAbsent, &Error{Kind: KindUnsupported, Op: "F2", Err: err}
		}
	}
	res := w.s.probe(final, partial, w.id)
	if res == ProbeSame && !linked && w.s.stillHolds(partial, w.id) {
		linked = true // N holds this file and P still does: F4 removes P
	}
	return linked, res, err
}

// cleanup is F3 to F6. Once F2 has succeeded the transfer is not reported as
// failed; later problems are reported on Completed.
func (w *Worker) cleanup(r Result, j Job, final string, linked bool) Result {
	out := machine.Outcome{Kind: machine.TerminalCompleted, Integrity: j.Integrity, Publication: machine.PublicationDurable}
	unsupported, err := w.s.fs.syncDir(StepF3)
	switch {
	case errors.Is(err, errCrash):
		r.Err = err
		return r
	case err != nil:
		out.Publication = machine.PublicationNameUnconfirmed
	case unsupported:
		out.Publication = machine.PublicationNameDurabilityUnknown
		w.dirSync = false
	}
	if err == nil && linked {
		err = w.s.fs.unlink(StepF4Unlink, w.req.base()+suffixPartial)
		if err == nil {
			_, err = w.s.fs.syncDir(StepF4Sync)
		}
	}
	if err == nil {
		err = w.s.fs.unlink(StepF5Unlink, w.req.base()+suffixSidecar)
		if err == nil {
			_, err = w.s.fs.syncDir(StepF5Sync)
		}
	}
	if errors.Is(err, errCrash) {
		r.Err = err
		return r
	}
	if err != nil {
		out.CleanupPending = true
	} else {
		w.sh.Ledger.Advance(machine.LedgerCleaned)
	}
	w.sh.commit(out, final) // F6
	return r
}

// handOff passes the record to the reconciler, keeping the descriptor and
// lock. Without one, it closes the record and startup recovery owns it.
func (w *Worker) handOff(final string, afterPanic bool) {
	// The record takes the descriptor and, with it, the worker's reference
	// on the store.
	rec := &Record{s: w.s, sh: w.sh, part: w.part, id: w.id, base: w.req.base(), final: final, afterPanic: afterPanic}
	w.part = nil
	w.ended = true
	if w.sh.Handoff == nil {
		rec.Close()
		return
	}
	w.sh.Handoff <- rec
}

// discard deletes the partial and sidecar of a cancelled transfer. It runs
// only after the gate is closed with discard, so it never races publication,
// and deletes only the file this worker holds.
func (w *Worker) discard() error {
	if w.sh.Gate.Load() != machine.GateClosedDiscard {
		return &Error{Kind: KindInvalid, Op: "discard", Err: errors.New("gate is not closed for discard")}
	}
	base := w.req.base()
	return w.s.fs.fp.do(StepDiscard, func() error {
		if l := w.s.fs.stat(stepCount, base+suffixPartial); l.present && w.id.is(l.info) {
			if err := w.s.fs.unlink(stepCount, base+suffixPartial); err != nil && !isNotExist(err) {
				return ioError("discard", err)
			}
		}
		if err := w.s.fs.unlink(stepCount, base+suffixSidecar); err != nil && !isNotExist(err) {
			return ioError("discard", err)
		}
		_, err := w.s.fs.syncDir(stepCount)
		return err
	})
}

// Record is a reconciliation record: a claimed transfer whose publication is
// unknown (§6 "Reconciliation"). It holds the partial's descriptor and lock,
// so the inode is not reused and new requests see Held(Busy).
type Record struct {
	s           *Store
	sh          *Shared
	part        *os.File
	id          identity
	base, final string
	afterPanic  bool
}

// AfterPanic reports whether the worker panicked during F2, so a probe that
// finds the file absent commits Internal rather than Storage.
func (rec *Record) AfterPanic() bool { return rec.afterPanic }

// Probe is a probe job: it only inspects and commits. It never runs F2 to
// F5, deletes, or applies a conflict policy. It reports whether the record is
// settled; a settled record has released its lock.
func (rec *Record) Probe(afterPanic bool) (ProbeResult, bool) {
	res := rec.s.probe(rec.final, rec.base+suffixPartial, rec.id)
	switch res {
	case ProbeSame:
		rec.sh.Ledger.Advance(machine.LedgerPublished)
		rec.sh.commit(machine.Outcome{Kind: machine.TerminalCompleted,
			Publication: machine.PublicationNameUnconfirmed, CleanupPending: true}, rec.final)
	case ProbeAbsent:
		kind := machine.KindStorage
		if afterPanic {
			kind = machine.KindInternal
		}
		rec.sh.commit(machine.Outcome{Kind: machine.TerminalFailed, Failure: kind,
			Retry: machine.Classify(kind), IntentPersisted: true}, "")
	case ProbeDifferent:
		rec.sh.commit(machine.Outcome{Kind: machine.TerminalFailed, Failure: machine.KindFinalExists,
			Retry: machine.Classify(machine.KindFinalExists), IntentPersisted: true}, "")
	default:
		return res, false
	}
	rec.Close()
	return res, true
}

// Close releases the record's descriptor and lock, and its reference on the
// store.
func (rec *Record) Close() {
	if rec.part != nil {
		rec.part.Close()
		rec.part = nil
		rec.s.unref()
	}
}

// commit commits o and, if it won, calls Committed.
func (sh *Shared) commit(o machine.Outcome, final string) bool {
	if !sh.Outcome.Commit(o) {
		return false
	}
	if sh.Committed != nil {
		sh.Committed(o, final)
	}
	return true
}

// Shared returns the transfer state the record belongs to.
func (rec *Record) Shared() *Shared { return rec.sh }

// Final returns the final name the record was publishing.
func (rec *Record) Final() string { return rec.final }
