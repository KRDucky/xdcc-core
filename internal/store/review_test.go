// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/policy"
	"golang.org/x/sys/unix"
)

// Regression tests for the findings of the PR #9 review.

// TestRecoveryLockOpenFails: when recovery cannot open the file to lock it,
// it must not act unlocked, so two passes can never overlap.
func TestRecoveryLockOpenFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	data := content(40, 2000)
	e := newEnv(t)
	finalizing(t, e, data)
	// Row 3: both names hold the file, and recovery would unlink P.
	part := filepath.Join(e.dir, "c.bin.xdccpart")
	if err := os.Link(part, filepath.Join(e.dir, "c.bin")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(part, 0); err != nil {
		t.Fatal(err)
	}
	rep := e.s.Recover()
	if len(rep.Entries) != 1 {
		t.Fatalf("%+v", rep)
	}
	en := rep.Entries[0]
	if en.Row != RowUnknown || en.Held != HeldPublicationUnknown || !errors.Is(en.Err, unix.EACCES) {
		t.Fatalf("%+v", en)
	}
	if !e.exists("c.bin.xdccpart") || !e.exists("c.bin.xdccmeta") {
		t.Fatalf("acted without the lock: %v", names(e.listing()))
	}
	// Once the file can be locked, the next pass finishes row 3.
	if err := os.Chmod(part, 0o640); err != nil {
		t.Fatal(err)
	}
	if en := e.s.Recover().Entries[0]; en.Row != RowTwoNames || !en.Published || en.Err != nil {
		t.Fatalf("%+v", en)
	}
	if e.exists("c.bin.xdccpart") || e.exists("c.bin.xdccmeta") {
		t.Fatalf("not cleaned: %v", names(e.listing()))
	}
	mustEqual(t, e.read("c.bin"), data)
}

// TestRecoveryFIFOAtFinal: opening a FIFO planted at N to lock it must not
// block recovery.
func TestRecoveryFIFOAtFinal(t *testing.T) {
	e := newEnv(t)
	finalizing(t, e, content(41, 500))
	holdInode(t, e, "c.bin.xdccpart")
	if err := os.Remove(filepath.Join(e.dir, "c.bin.xdccpart")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(e.dir, "c.bin"), 0o600); err != nil {
		t.Fatal(err)
	}
	en := e.s.Recover().Entries[0]
	if en.Row != RowConflict || en.Held != HeldFinalConflict {
		t.Fatalf("%+v", en)
	}
}

// TestPartialsSidecarReadError: a sidecar that cannot be read is not proof of
// corruption. Partials reports it as Recover does: publication unknown.
func TestPartialsSidecarReadError(t *testing.T) {
	e := newEnv(t)
	w, _, _ := e.begin(e.req("io.bin", 1000))
	close(w.Jobs())
	<-w.Exited()
	e.arm(Failpoint{Step: StepReadSidecar, Mode: FailBefore, Err: syscall.EIO, Times: 1})
	parts, err := e.s.Partials()
	if err != nil || len(parts) != 1 || parts[0].Held != HeldPublicationUnknown {
		t.Fatalf("%+v %v", parts, err)
	}
	// The failure was transient: the same sidecar now reads as healthy.
	if parts, _ := e.s.Partials(); len(parts) != 1 || parts[0].Held != HeldNone {
		t.Fatalf("%+v", parts)
	}
}

// TestFinalNameConfinement: a JobFinalize final name is one safe component.
// Anything else is refused before any step runs, and nothing is written
// outside the directory.
func TestFinalNameConfinement(t *testing.T) {
	bad := []string{
		"../outside.bin", "sub/x.bin", "/abs.bin", "..", ".", "x\x00y.bin", "x.bin.xdccpart",
		"x.bin.xdccmeta", ".hidden", "trail.", strings.Repeat("a", policy.MaxOutput+1),
	}
	for _, final := range bad {
		t.Run(final, func(t *testing.T) {
			e := newEnv(t)
			data := content(42, 1000)
			res, sh := e.download("conf.bin", data, Job{Final: final})
			if KindOf(res.Err) != KindInvalid || !errors.Is(res.Err, errFinalName) || res.Claimed || res.Path != "" {
				t.Fatalf("%+v", res)
			}
			if _, ok := sh.Outcome.Load(); ok {
				t.Fatal("outcome committed for a refused name")
			}
			if _, err := os.Lstat(filepath.Join(e.dir, "..", "outside.bin")); err == nil {
				t.Fatal("published outside the directory")
			}
			if got := names(e.listing()); len(got) != 2 || got[0] != "conf.bin.xdccmeta" || got[1] != "conf.bin.xdccpart" {
				t.Fatalf("directory %v", got)
			}
			sc, _, err := e.s.fs.readSidecar("conf.bin.xdccmeta")
			if err != nil || sc.Phase != PhaseReceiving {
				t.Fatalf("sidecar %+v %v", sc, err)
			}
		})
	}
	t.Run("custom safe name", func(t *testing.T) {
		e := newEnv(t)
		data := content(43, 1000)
		res, _ := e.download("conf.bin", data, Job{Final: "custom name.bin"})
		if res.Err != nil || res.Path != "custom name.bin" {
			t.Fatalf("%+v", res)
		}
		mustEqual(t, e.read("custom name.bin"), data)
	})
}

// TestCreateSidecarFailureLeavesNothing: a failed first sidecar removes the
// new partial, so the next request starts again instead of holding an orphan.
func TestCreateSidecarFailureLeavesNothing(t *testing.T) {
	for _, c := range []struct {
		step Step
		kind ErrorKind
	}{
		{StepCP3, KindIO},
		{StepCP4, KindDurability},
		{StepCP5, KindIO},
		{StepCP6, KindDurability}, // after the rename: the sidecar exists and is removed too
	} {
		t.Run(c.step.String(), func(t *testing.T) {
			e := newEnv(t)
			e.arm(Failpoint{Step: c.step, Mode: FailBefore, Err: syscall.EIO, Times: 1})
			r := e.req("cr.bin", 1000)
			if _, _, err := e.s.Begin(r, &Shared{}); KindOf(err) != c.kind || !errors.Is(err, syscall.EIO) {
				t.Fatalf("begin: %v", err)
			}
			if got := names(e.listing()); len(got) != 0 {
				t.Fatalf("left behind: %v", got)
			}
			data := content(44, 1000)
			w, acc, _ := e.begin(r)
			if acc.E != 0 {
				t.Fatalf("%+v", acc)
			}
			if err := feed(w, data, 0, 100); err != nil {
				t.Fatal(err)
			}
			if res := w.Do(Job{Kind: JobFinalize}); res.Err != nil {
				t.Fatal(res.Err)
			}
			close(w.Jobs())
			<-w.Exited()
			mustEqual(t, e.read("cr.bin"), data)
		})
	}
}

// TestLongConflictNameRecovers: a conflict candidate of a long name can
// exceed policy.MaxOutput. A crash after its intent is recorded must still
// recover and publish under that name.
func TestLongConflictNameRecovers(t *testing.T) {
	base := strings.Repeat("a", policy.MaxOutput-4) + ".bin"
	cand := conflictName(base, 1)
	if len(cand) <= policy.MaxOutput || isSafeName(cand) {
		t.Fatalf("candidate %d bytes is not over the limit", len(cand))
	}
	e := newEnv(t)
	e.write(base, []byte("existing"))
	// The first F2 meets the existing name; crash at the second, for cand.
	e.arm(Failpoint{Step: StepF2Rename, Mode: FailCrash, Skip: 1})
	data := content(45, 3000)
	w, _, _ := e.begin(e.req(base, uint64(len(data))))
	if err := feed(w, data, 0, 1000); err != nil {
		t.Fatal(err)
	}
	if res := w.Do(Job{Kind: JobFinalize, Conflict: ConflictRename}); !errors.Is(res.Err, errCrash) {
		t.Fatalf("%+v", res)
	}
	close(w.Jobs())
	<-w.Exited()
	e.reopen()
	rep := e.s.Recover()
	if len(rep.Entries) != 1 {
		t.Fatalf("%+v", rep)
	}
	en := rep.Entries[0]
	if en.Row != RowRepublish || !en.Published || en.Final != cand || en.Err != nil {
		t.Fatalf("%+v", en)
	}
	mustEqual(t, e.read(cand), data)
	if string(e.read(base)) != "existing" {
		t.Fatal("existing file changed")
	}
}

func TestValidFinalName(t *testing.T) {
	long := strings.Repeat("b", policy.MaxOutput-4) + ".bin"
	other := strings.Repeat("c", policy.MaxOutput-4) + ".bin"
	cases := []struct {
		base, n string
		want    bool
	}{
		{"f.bin", "f.bin", true},
		{"f.bin", "custom.bin", true},
		{"f.bin", "f (1).bin", true},
		{long, conflictName(long, 1), true},
		{long, conflictName(long, maxRename), true},
		{long, conflictName(long, maxRename+1), false},
		{long, conflictName(other, 1), false},
		{long, "../" + long, false},
		{"f.bin", "", false},
		{"f.bin", "..", false},
		{"f.bin", "a/b", false},
		{"../f.bin", conflictName("../f.bin", 1), false},
	}
	for _, c := range cases {
		if got := validFinalName(c.base, c.n); got != c.want {
			t.Errorf("validFinalName(%q, %q) = %v", c.base, c.n, got)
		}
	}
}

// TestIOErrorKeepsCallerOp: classifying a storage error keeps its kind and
// cause and names both operations.
func TestIOErrorKeepsCallerOp(t *testing.T) {
	inner := &Error{Kind: KindDurability, Op: "CP4", Err: syscall.EIO}
	got := ioError("create", inner)
	if got.Kind != KindDurability || got.Op != "create: CP4" || !errors.Is(got, syscall.EIO) {
		t.Fatalf("%+v", got)
	}
	if want := "store: create: CP4: durability failed: " + syscall.EIO.Error(); got.Error() != want {
		t.Fatalf("%q, want %q", got.Error(), want)
	}
	if ioError("CP4", inner) != inner {
		t.Fatal("same op rewrapped")
	}
	h := ioError("begin", held("recover", HeldBusy))
	if HeldOf(h) != HeldBusy || h.Op != "begin: recover" {
		t.Fatalf("%+v", h)
	}
	// A storage error inside another wrapper keeps the wrapper as the cause.
	wrapped := ioError("begin", &os.PathError{Op: "x", Path: "p", Err: inner})
	if wrapped.Kind != KindDurability || wrapped.Op != "begin" || !errors.Is(wrapped, syscall.EIO) {
		t.Fatalf("%+v", wrapped)
	}
	if e := ioError("open", syscall.ENOSPC); e.Kind != KindNoSpace || e.Op != "open" {
		t.Fatalf("%+v", e)
	}
}

// TestFinalizeDeclinedPlanHasCause: when the F1 plan declines to advance,
// the error says why.
func TestFinalizeDeclinedPlanHasCause(t *testing.T) {
	t.Run("poisoned", func(t *testing.T) {
		e := newEnv(t)
		data := content(46, 1000)
		w, _, sh := e.begin(e.req("p.bin", 1000))
		if err := feed(w, data, 0, 100); err != nil {
			t.Fatal(err)
		}
		w.poisoned = true
		res := w.Do(Job{Kind: JobFinalize})
		close(w.Jobs())
		<-w.Exited()
		if KindOf(res.Err) != KindDurability || !errors.Is(res.Err, errPoisoned) || e.exists("p.bin") {
			t.Fatalf("%+v", res)
		}
		if out, _ := sh.Outcome.Load(); out.Kind != machine.TerminalFailed || out.Failure != machine.KindDurabilityFailed {
			t.Fatalf("%+v", out)
		}
	})
	t.Run("overlap unverified", func(t *testing.T) {
		e := newEnv(t)
		data := content(47, 1000)
		r := e.req("o.bin", 1000)
		w, _, _ := e.begin(r)
		if err := feed(w, data[:500], 0, 100); err != nil {
			t.Fatal(err)
		}
		close(w.Jobs())
		<-w.Exited()
		w, acc, _ := e.begin(r)
		if acc.Vt == 0 {
			t.Fatalf("no overlap to verify: %+v", acc)
		}
		res := w.Do(Job{Kind: JobFinalize})
		close(w.Jobs())
		<-w.Exited()
		if KindOf(res.Err) != KindInternal || !errors.Is(res.Err, errOverlapUnverified) || e.exists("o.bin") {
			t.Fatalf("%+v", res)
		}
	})
}

// Regression tests for the second round of the PR #9 review.

// TestRecoverSidecarSettledMeanwhile: a sidecar that is removed between the
// scan and recoverOne's own read adds no entry to the report.
func TestRecoverSidecarSettledMeanwhile(t *testing.T) {
	e := newEnv(t)
	finalizing(t, e, content(48, 2000))
	release, entered := make(chan struct{}), make(chan struct{})
	// The scan's read passes; recoverOne's read waits.
	e.arm(Failpoint{Step: StepReadSidecar, Mode: FailBlock, Skip: 1, Times: 1, Release: release, Entered: entered})
	done := make(chan RecoveryReport, 1)
	go func() { done <- e.s.Recover() }()
	<-entered
	noErr(t, os.Remove(filepath.Join(e.dir, "c.bin.xdccmeta")))
	close(release)
	if rep := <-done; len(rep.Entries) != 0 || rep.ScanErr != nil {
		t.Fatalf("%+v", rep)
	}
}

// TestIdentityBirthNotWildcard: an unknown birth time matches only an
// unknown birth time, so a reused inode number is not taken for the file.
func TestIdentityBirthNotWildcard(t *testing.T) {
	cases := []struct {
		recorded, current int64
		want              bool
	}{{0, 0, true}, {5, 5, true}, {0, 5, false}, {5, 0, false}, {5, 6, false}}
	for _, c := range cases {
		id := identity{dev: 1, ino: 2, birth: c.recorded}
		if got := id.is(fileInfo{dev: 1, ino: 2, birth: c.current}); got != c.want {
			t.Errorf("recorded birth %d, current %d: %v", c.recorded, c.current, got)
		}
	}

	// A sidecar with no birth time, for a partial whose filesystem gives one:
	// recovery cannot confirm the file and must not publish it.
	e := newEnv(t)
	data := content(49, 2000)
	finalizing(t, e, data)
	f, err := os.Open(filepath.Join(e.dir, "c.bin.xdccpart"))
	noErr(t, err)
	info, err := fstat(f)
	f.Close()
	noErr(t, err)
	if info.birth == 0 {
		t.Skip("the test directory's filesystem gives no birth time")
	}
	sc, present, err := e.s.fs.readSidecar("c.bin.xdccmeta")
	if err != nil || !present || sc.FileBirth == nil {
		t.Fatalf("sidecar %+v %v %v", sc, present, err)
	}
	sc.FileBirth = nil
	e.write("c.bin.xdccmeta", sc.encode())
	rep := e.s.Recover()
	if len(rep.Entries) != 1 {
		t.Fatalf("%+v", rep)
	}
	if en := rep.Entries[0]; en.Row != RowUnknown || en.Held != HeldPublicationUnknown || en.Published {
		t.Fatalf("%+v", en)
	}
	if e.exists("c.bin") || !e.exists("c.bin.xdccpart") || !e.exists("c.bin.xdccmeta") {
		t.Fatalf("acted on an unconfirmed file: %v", names(e.listing()))
	}
}

// TestFinalizeNotClaimedKeepsPartialPrivate: a partial left behind after F0
// gets its private mode back, whether finalisation lost the gate to a cancel
// or F0 itself failed.
func TestFinalizeNotClaimedKeepsPartialPrivate(t *testing.T) {
	mode := func(t *testing.T, e *env, n string) os.FileMode {
		t.Helper()
		fi, err := os.Stat(filepath.Join(e.dir, n))
		noErr(t, err)
		return fi.Mode().Perm()
	}
	t.Run("cancelled during F0", func(t *testing.T) {
		e := newEnv(t)
		w, _, sh := e.begin(e.req("q.bin", 1000))
		noErr(t, feed(w, content(50, 1000), 0, 100))
		release, entered := make(chan struct{}), make(chan struct{})
		e.arm(Failpoint{Step: StepF0, Mode: FailBlock, Release: release, Entered: entered})
		done := make(chan Result, 1)
		go func() { done <- w.Do(Job{Kind: JobFinalize}) }()
		<-entered
		if d := sh.Gate.Cancel(false, false); d != machine.CancelAccepted {
			t.Fatalf("cancel %v", d)
		}
		close(release) // F0 runs its chmod, then loses the gate
		res := <-done
		close(w.Jobs())
		<-w.Exited()
		if res.Claimed || res.Err != nil || e.exists("q.bin") {
			t.Fatalf("%+v", res)
		}
		if m := mode(t, e, "q.bin.xdccpart"); m != partialMode {
			t.Fatalf("partial mode %o, want %o", m, partialMode)
		}
	})
	t.Run("F0 failed", func(t *testing.T) {
		e := newEnv(t)
		w, _, _ := e.begin(e.req("q.bin", 1000))
		noErr(t, feed(w, content(51, 1000), 0, 100))
		e.arm(Failpoint{Step: StepF0, Mode: FailAfter, Err: syscall.EIO})
		res := w.Do(Job{Kind: JobFinalize})
		close(w.Jobs())
		<-w.Exited()
		if res.Claimed || KindOf(res.Err) != KindDurability || e.exists("q.bin") {
			t.Fatalf("%+v", res)
		}
		if m := mode(t, e, "q.bin.xdccpart"); m != partialMode {
			t.Fatalf("partial mode %o, want %o", m, partialMode)
		}
	})
}

// TestNoJobsAfterDiscard: once discard has deleted the files, no later job,
// and not the exit checkpoint, may write a sidecar with no partial.
func TestNoJobsAfterDiscard(t *testing.T) {
	e := newEnv(t)
	r := e.req("y.bin", 1000)
	data := content(52, 1000)
	w, _, sh := e.begin(r)
	noErr(t, feed(w, data[:500], 0, 100))
	sh.Gate.Close(true)
	if res := w.Do(Job{Kind: JobDiscard}); res.Err != nil {
		t.Fatal(res.Err)
	}
	if res := w.Do(Job{Kind: JobChunk, Data: data[500:600]}); KindOf(res.Err) != KindClosed || !errors.Is(res.Err, errDiscarded) {
		t.Fatalf("chunk after discard: %+v", res)
	}
	if res := w.Do(Job{Kind: JobCheckpoint, Trigger: machine.TriggerTimer}); KindOf(res.Err) != KindClosed || res.Recorded {
		t.Fatalf("checkpoint after discard: %+v", res)
	}
	close(w.Jobs())
	<-w.Exited()
	if l := e.listing(); len(l) != 0 {
		t.Fatalf("left behind: %v", names(l))
	}
	// The name is free: a new request starts again.
	w, acc, _ := e.begin(r)
	close(w.Jobs())
	<-w.Exited()
	if acc.D != 0 || acc.E != 0 {
		t.Fatalf("%+v", acc)
	}
}

// TestWrappedStoreErrorMessage: a storage error inside another wrapper is
// named once in the message, with the wrapper's context kept.
func TestWrappedStoreErrorMessage(t *testing.T) {
	inner := &Error{Kind: KindDurability, Op: "CP4", Err: syscall.EIO}
	got := ioError("begin", &os.PathError{Op: "x", Path: "p", Err: inner}).Error()
	if want := "store: begin: x p: store: CP4: durability failed: " + syscall.EIO.Error(); got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	h := ioError("begin", fmt.Errorf("recover: %w", held("lock", HeldBusy))).Error()
	if want := "store: begin: recover: store: lock: held (busy)"; h != want {
		t.Fatalf("%q, want %q", h, want)
	}
	// A wrapper of another kind still names its own kind.
	d := (&Error{Kind: KindFinalExists, Op: "F2", Err: &Error{Kind: KindIO, Op: "F2", Err: syscall.EIO}}).Error()
	if want := "store: F2: final name exists: store: F2: I/O error: " + syscall.EIO.Error(); d != want {
		t.Fatalf("%q, want %q", d, want)
	}
}

// Regression tests for the third round of the PR #9 review.

// doWithin runs w.Do(j), failing the test if no result arrives in time, so a
// lost reply fails instead of hanging the test binary.
func doWithin(t *testing.T, w *Worker, j Job) Result {
	t.Helper()
	done := make(chan Result, 1)
	go func() { done <- w.Do(j) }()
	select {
	case r := <-done:
		return r
	case <-time.After(10 * time.Second):
		t.Fatalf("%v job: no reply", j.Kind)
		return Result{}
	}
}

// TestJobPanicAnswersCaller: a job that panics answers its caller with an
// internal error, the worker exits at once and releases its lock, and every
// later job is refused as closed instead of blocking its caller.
func TestJobPanicAnswersCaller(t *testing.T) {
	for _, c := range []struct {
		name string
		step Step
		job  func(data []byte) Job
	}{
		{"chunk", StepWrite, func(data []byte) Job { return Job{Kind: JobChunk, Data: data[500:600]} }},
		{"verify", StepRead, func([]byte) Job { return Job{Kind: JobVerify} }},
		{"finalize", StepF2Rename, func([]byte) Job { return Job{Kind: JobFinalize} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			r := e.req("p.bin", 1000)
			data := content(60, 1000)
			w, _, _ := e.begin(r)
			noErr(t, feed(w, data[:500], 0, 100))
			if res := w.Do(Job{Kind: JobCheckpoint, Trigger: machine.TriggerTimer}); res.Err != nil || !res.Recorded {
				t.Fatalf("checkpoint: %+v", res)
			}
			if c.name != "chunk" {
				noErr(t, feed(w, data, 500, 100))
			}
			e.arm(Failpoint{Step: c.step, Mode: FailPanic, Times: 1})
			res := doWithin(t, w, c.job(data))
			if KindOf(res.Err) != KindInternal || !errors.Is(res.Err, errPanicked) ||
				!strings.Contains(res.Err.Error(), "injected panic") {
				t.Fatalf("panicking job: %+v", res)
			}
			// The exit is reported without closing the job channel.
			select {
			case ex := <-w.Exited():
				if !ex.Panicked || ex.Crashed {
					t.Fatalf("%+v", ex)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("no exit after the panic")
			}
			// More jobs than the queue holds: each is answered, none blocks.
			for range JobQueue + 2 {
				if res := doWithin(t, w, Job{Kind: JobChunk, Data: data[600:700]}); KindOf(res.Err) != KindClosed || !errors.Is(res.Err, errPanicked) {
					t.Fatalf("job after the panic: %+v", res)
				}
			}
			close(w.Jobs())
			if e.exists("p.bin") {
				t.Fatal("published after a panic")
			}
			sc, present, err := e.s.fs.readSidecar("p.bin.xdccmeta")
			if err != nil || !present {
				t.Fatalf("sidecar: present %v, err %v", present, err)
			}
			if c.name == "finalize" {
				// F1 recorded the intent before F2 panicked; the lock is
				// released, so recovery can take the partial.
				f, err := os.Open(filepath.Join(e.dir, "p.bin.xdccpart"))
				noErr(t, err)
				defer f.Close()
				if sc.Phase != PhaseFinalizing || unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
					t.Fatalf("sidecar %+v, or the lock is still held", sc)
				}
				return
			}
			// No exit checkpoint ran: the sidecar still says D = 500, and the
			// lock is released, so the request resumes from there.
			if sc.DurableOffset != 500 {
				t.Fatalf("sidecar %+v", sc)
			}
			w2, acc, _ := e.begin(r)
			close(w2.Jobs())
			<-w2.Exited()
			if acc.D != 500 {
				t.Fatalf("%+v", acc)
			}
		})
	}
}

// TestCreateLockFailureLeavesNothing: when the lock fails right after the
// exclusive create, the new partial is removed, so the next request creates
// it again instead of holding it as an orphan. A crash leaves it.
func TestCreateLockFailureLeavesNothing(t *testing.T) {
	for _, c := range []struct {
		name string
		mode FailMode
	}{{"before", FailBefore}, {"after", FailAfter}} { // after: the lock was taken
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.arm(Failpoint{Step: StepLock, Mode: c.mode, Err: syscall.EIO, Times: 1})
			r := e.req("lk.bin", 1000)
			if _, _, err := e.s.Begin(r, &Shared{}); KindOf(err) != KindIO || !errors.Is(err, syscall.EIO) {
				t.Fatalf("begin: %v", err)
			}
			if got := names(e.listing()); len(got) != 0 {
				t.Fatalf("left behind: %v", got)
			}
			w, acc, _ := e.begin(r)
			close(w.Jobs())
			<-w.Exited()
			if acc.E != 0 || acc.D != 0 {
				t.Fatalf("%+v", acc)
			}
		})
	}
	t.Run("crash", func(t *testing.T) {
		e := newEnv(t)
		e.arm(Failpoint{Step: StepLock, Mode: FailCrash, Times: 1})
		if _, _, err := e.s.Begin(e.req("lk.bin", 1000), &Shared{}); !errors.Is(err, errCrash) {
			t.Fatalf("begin: %v", err)
		}
		if !e.exists("lk.bin.xdccpart") {
			t.Fatal("a simulated crash removed the partial")
		}
	})
}

// TestFinalizeFailureKeepsPartialPrivate: a claimed finalisation that fails
// without publishing (F1 failed, F2 absent, F2 different) leaves the partial
// with its private mode, not the final mode F0 gave it.
func TestFinalizeFailureKeepsPartialPrivate(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(e *env)
		kind  ErrorKind
	}{
		{"F1 failed", func(e *env) {
			e.arm(Failpoint{Step: StepCP3, Mode: FailBefore, Err: syscall.EIO, Times: 1})
		}, KindIO},
		{"F2 absent", func(e *env) {
			e.arm(Failpoint{Step: StepF2Rename, Mode: FailBefore, Err: syscall.EIO, Times: 1})
		}, KindIO},
		{"F2 different", func(e *env) { e.write("fp.bin", []byte("someone else's")) }, KindFinalExists},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			w, _, sh := e.begin(e.req("fp.bin", 1000))
			noErr(t, feed(w, content(61, 1000), 0, 100))
			c.setup(e)
			res := w.Do(Job{Kind: JobFinalize})
			close(w.Jobs())
			<-w.Exited()
			if !res.Claimed || res.Path != "" || KindOf(res.Err) != c.kind {
				t.Fatalf("%+v", res)
			}
			if o, ok := sh.Outcome.Load(); !ok || o.Kind != machine.TerminalFailed {
				t.Fatalf("outcome %+v %v", o, ok)
			}
			fi, err := os.Stat(filepath.Join(e.dir, "fp.bin.xdccpart"))
			noErr(t, err)
			if m := fi.Mode().Perm(); m != partialMode {
				t.Fatalf("partial mode %o, want %o", m, partialMode)
			}
		})
	}
}

// Regression tests for the fourth round of the PR #9 review.

// TestRecoveryLinkPathSyncsBeforeUnlink: row 1 repeats F2 to F5, so on the
// hard-link path the final name is made durable (F3) before the partial name
// is removed (F4). If F3 fails, the partial name stays: a power loss could
// otherwise keep the unlink and lose the link, leaving neither name.
func TestRecoveryLinkPathSyncsBeforeUnlink(t *testing.T) {
	data := content(70, 1500)
	e := newEnv(t)
	finalizing(t, e, data)
	e.arm(Failpoint{Step: StepF2Rename, Mode: FailBefore, Err: unix.EINVAL})
	e.arm(Failpoint{Step: StepF3, Mode: FailBefore, Err: syscall.EIO})
	en := e.s.Recover().Entries[0]
	if en.Row != RowRepublish || !en.Published || !en.CleanupPending || !errors.Is(en.Err, syscall.EIO) {
		t.Fatalf("%+v", en)
	}
	if !e.exists("c.bin.xdccpart") || !e.exists("c.bin.xdccmeta") {
		t.Fatalf("partial name removed before F3: %v", names(e.listing()))
	}
	e.reopen()
	if en := e.s.Recover().Entries[0]; en.Row != RowTwoNames || en.CleanupPending || en.Err != nil {
		t.Fatalf("second pass %+v", en)
	}
	mustEqual(t, e.read("c.bin"), data)
	if len(e.listing()) != 1 {
		t.Fatal(names(e.listing()))
	}
}

// linkDuringRename blocks the F2 rename until the final name has been made a
// second link of the partial, so the no-replace rename fails with EEXIST
// while the final name already holds this file.
func linkDuringRename(t *testing.T, e *env, partial, final string) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	e.arm(Failpoint{Step: StepF2Rename, Mode: FailBlock, Entered: entered, Release: release, Times: 1})
	go func() {
		<-entered
		os.Link(filepath.Join(e.dir, partial), filepath.Join(e.dir, final))
		close(release)
	}()
}

// TestPublishedByOtherLinkRemovesPartial: when F2's rename fails but the
// probe finds this file at the final name with the partial name still
// holding it, F4 removes the partial name, in recovery and in the worker,
// instead of leaving a second name that later scans hold as an orphan.
func TestPublishedByOtherLinkRemovesPartial(t *testing.T) {
	data := content(71, 1500)
	t.Run("recovery", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		linkDuringRename(t, e, "c.bin.xdccpart", "c.bin")
		en := e.s.Recover().Entries[0]
		if en.Row != RowRepublish || !en.Published || en.CleanupPending || en.Err != nil {
			t.Fatalf("%+v", en)
		}
		mustEqual(t, e.read("c.bin"), data)
		if len(e.listing()) != 1 {
			t.Fatal(names(e.listing()))
		}
	})
	t.Run("worker", func(t *testing.T) {
		e := newEnv(t)
		w, _, sh := e.begin(e.req("w.bin", uint64(len(data))))
		noErr(t, feed(w, data, 0, 500))
		linkDuringRename(t, e, "w.bin.xdccpart", "w.bin")
		res := w.Do(Job{Kind: JobFinalize})
		close(w.Jobs())
		<-w.Exited()
		if res.Err != nil || res.Path != "w.bin" {
			t.Fatalf("%+v", res)
		}
		if o, _ := sh.Outcome.Load(); o.Kind != machine.TerminalCompleted || o.CleanupPending {
			t.Fatalf("outcome %+v", o)
		}
		mustEqual(t, e.read("w.bin"), data)
		if len(e.listing()) != 1 {
			t.Fatal(names(e.listing()))
		}
	})
}

// TestCloseWaitsForWorkers: closing the store while a worker runs leaves the
// directory descriptor open until the worker exits, so its checkpoints and
// publication still work; new work is refused at once.
func TestCloseWaitsForWorkers(t *testing.T) {
	e := newEnv(t)
	data := content(72, 1500)
	w, _, _ := e.begin(e.req("cl.bin", uint64(len(data))))
	noErr(t, feed(w, data[:700], 0, 100))
	noErr(t, e.s.Close())
	if _, _, err := e.s.Begin(e.req("other.bin", 10), &Shared{}); KindOf(err) != KindClosed {
		t.Fatalf("begin after close: %v", err)
	}
	if rep := e.s.Recover(); KindOf(rep.ScanErr) != KindClosed {
		t.Fatalf("recover after close: %+v", rep)
	}
	if _, err := e.s.Partials(); KindOf(err) != KindClosed {
		t.Fatalf("partials after close: %v", err)
	}
	if r := w.Do(Job{Kind: JobCheckpoint, Trigger: machine.TriggerTimer}); r.Err != nil || !r.Recorded {
		t.Fatalf("checkpoint after close: %+v", r)
	}
	noErr(t, feed(w, data, 700, 100))
	if r := w.Do(Job{Kind: JobFinalize}); r.Err != nil || r.Path != "cl.bin" {
		t.Fatalf("finalize after close: %+v", r)
	}
	close(w.Jobs())
	<-w.Exited()
	mustEqual(t, e.read("cl.bin"), data)
	if len(e.listing()) != 1 {
		t.Fatal(names(e.listing()))
	}
	if e.s.fs.dir.Fd() != ^uintptr(0) {
		t.Fatal("directory descriptor still open after the last worker exited")
	}
	if err := e.s.Close(); KindOf(err) != KindClosed {
		t.Fatalf("second close: %v", err)
	}
}

// TestIntentFailedAtCP6IsPersisted: a failed directory sync at F1 comes after
// the rename, so the finalizing sidecar may be on disk. The worker's record
// of the sidecar follows the rename and the outcome reports the intent as
// persisted, so recovery row 1 may publish; D does not advance (§7.9).
func TestIntentFailedAtCP6IsPersisted(t *testing.T) {
	e := newEnv(t)
	data := content(73, 1000)
	w, _, sh := e.begin(e.req("i.bin", 1000))
	noErr(t, feed(w, data, 0, 100))
	e.arm(Failpoint{Step: StepCP6, Mode: FailBefore, Err: syscall.EIO})
	res := w.Do(Job{Kind: JobFinalize})
	close(w.Jobs())
	<-w.Exited()
	if KindOf(res.Err) != KindDurability || res.Durable != 0 {
		t.Fatalf("%+v", res)
	}
	if o, _ := sh.Outcome.Load(); o.Kind != machine.TerminalFailed || !o.IntentPersisted {
		t.Fatalf("outcome %+v", o)
	}
	e.reopen()
	if en := e.s.Recover().Entries[0]; en.Row != RowRepublish || !en.Published || en.Err != nil {
		t.Fatalf("recovery %+v", en)
	}
	mustEqual(t, e.read("i.bin"), data)
}

// Regression tests for the fifth round of the PR #9 review.

// TestRecoveryTwoNamesSyncsBeforeUnlink: row 3 finds N and P naming one file
// after a crash, and N's entry may not be durable yet. F3 makes it durable
// before F4 removes P; if F3 fails, P and the sidecar stay, so a power loss
// cannot keep the unlink and lose the link, leaving neither name.
func TestRecoveryTwoNamesSyncsBeforeUnlink(t *testing.T) {
	data := content(80, 1500)
	e := newEnv(t)
	finalizing(t, e, data)
	noErr(t, os.Link(filepath.Join(e.dir, "c.bin.xdccpart"), filepath.Join(e.dir, "c.bin")))
	e.arm(Failpoint{Step: StepF3, Mode: FailBefore, Err: syscall.EIO})
	en := e.s.Recover().Entries[0]
	if en.Row != RowTwoNames || !en.Published || !en.CleanupPending || !errors.Is(en.Err, syscall.EIO) {
		t.Fatalf("%+v", en)
	}
	if !e.exists("c.bin.xdccpart") || !e.exists("c.bin.xdccmeta") {
		t.Fatalf("partial name removed before F3: %v", names(e.listing()))
	}
	e.reopen()
	if en := e.s.Recover().Entries[0]; en.Row != RowTwoNames || en.CleanupPending || en.Err != nil {
		t.Fatalf("second pass %+v", en)
	}
	mustEqual(t, e.read("c.bin"), data)
	if len(e.listing()) != 1 {
		t.Fatal(names(e.listing()))
	}
}

// TestFinalizeResultIsCurrent: a finalize result reports D, the accounting
// and DirSync as they are after its own F1 checkpoint and directory syncs,
// not as they were when the job started.
func TestFinalizeResultIsCurrent(t *testing.T) {
	data := content(81, 1500)
	for _, step := range []Step{StepCP6, StepF3} {
		t.Run(step.String(), func(t *testing.T) {
			e := newEnv(t)
			w, _, _ := e.begin(e.req("r.bin", uint64(len(data))))
			noErr(t, feed(w, data, 0, 500))
			e.arm(Failpoint{Step: step, Mode: FailBefore, Err: unix.EINVAL})
			r := w.Do(Job{Kind: JobFinalize})
			close(w.Jobs())
			<-w.Exited()
			if r.Err != nil || r.Path != "r.bin" {
				t.Fatalf("%+v", r)
			}
			if r.Durable != uint64(len(data)) || r.Accounting.D != r.Durable || r.DirSync {
				t.Fatalf("stale result: durable %d, accounting D %d, dir sync %v", r.Durable, r.Accounting.D, r.DirSync)
			}
		})
	}
}

// TestSidecarTrailingDataRejected: a valid record followed by anything but
// white space, a stray closing bracket included, is not an intact sidecar.
func TestSidecarTrailingDataRejected(t *testing.T) {
	e := newEnv(t)
	data := content(82, 1500)
	w, _, _ := e.begin(e.req("t.bin", uint64(len(data))))
	noErr(t, feed(w, data[:1000], 0, 500))
	if r := w.Do(Job{Kind: JobCheckpoint, Trigger: machine.TriggerTimer}); r.Err != nil || !r.Recorded {
		t.Fatalf("%+v", r)
	}
	close(w.Jobs())
	<-w.Exited()
	b := e.read("t.bin.xdccmeta")
	if _, err := decodeSidecar(b); err != nil {
		t.Fatalf("valid sidecar: %v", err)
	}
	if _, err := decodeSidecar(append(append([]byte{}, b...), " \n\t"...)); err != nil {
		t.Fatalf("trailing white space: %v", err)
	}
	for _, tail := range []string{"]", "}", "]}", "{}", "0", "x"} {
		if _, err := decodeSidecar(append(append([]byte{}, b...), tail...)); err != errSidecarCorrupt {
			t.Errorf("trailing %q: %v", tail, err)
		}
	}
}

// TestFailpointsCountEveryHit: every failpoint armed for a step counts each
// hit of that step, even while an earlier one fires, so Skip and Times mean
// the same with one failpoint or several.
func TestFailpointsCountEveryHit(t *testing.T) {
	var f failpoints
	first, second := errors.New("first"), errors.New("second")
	f.arm(Failpoint{Step: StepF3, Mode: FailBefore, Err: first, Times: 1})
	f.arm(Failpoint{Step: StepF3, Mode: FailBefore, Err: second, Skip: 1, Times: 1})
	ok := func() error { return nil }
	for i, want := range []error{first, second, nil} {
		if got := f.do(StepF3, ok); got != want {
			t.Fatalf("hit %d: %v, want %v", i+1, got, want)
		}
	}
}

// Regression tests for the third review of PR #9.

// TestRecoveryActsOnlyOnLockedFile: recovery locks whatever file P names
// when it opens it, then looks P up again. If the name now holds another
// file, the lock does not cover it, so recovery must leave it: here a
// sidecar with no file_id and no digest, which cannot tell the files apart,
// would otherwise publish the replacement.
func TestRecoveryActsOnlyOnLockedFile(t *testing.T) {
	data := content(50, 2000)
	e := newEnv(t)
	finalizing(t, e, data)
	sc, present, err := e.s.fs.readSidecar("c.bin.xdccmeta")
	if err != nil || !present {
		t.Fatalf("sidecar %v %v", present, err)
	}
	sc.FileID, sc.FileBirth, sc.SHA256 = nil, nil, nil
	e.write("c.bin.xdccmeta", sc.encode())
	holdInode(t, e, "c.bin.xdccpart")
	other := content(51, 2000)

	release, entered := make(chan struct{}), make(chan struct{})
	e.arm(Failpoint{Step: StepLock, Mode: FailBlock, Times: 1, Release: release, Entered: entered})
	done := make(chan RecoveryReport, 1)
	go func() { done <- e.s.Recover() }()
	<-entered
	e.write("other", other)
	noErr(t, os.Rename(filepath.Join(e.dir, "other"), filepath.Join(e.dir, "c.bin.xdccpart")))
	close(release)
	rep := <-done
	if len(rep.Entries) != 1 {
		t.Fatalf("%+v", rep)
	}
	if en := rep.Entries[0]; en.Held != HeldBusy || en.Published {
		t.Fatalf("%+v", en)
	}
	if e.exists("c.bin") || !e.exists("c.bin.xdccmeta") {
		t.Fatalf("acted on a file it had not locked: %v", names(e.listing()))
	}
	mustEqual(t, e.read("c.bin.xdccpart"), other)
}

// TestRecoveryRepeatedF2Conflict: when the repeated F2 finds another file at
// N, the entry is row 4, as the §7.10 table directs, not row 1 with row 4's
// hold.
func TestRecoveryRepeatedF2Conflict(t *testing.T) {
	data := content(52, 2000)
	e := newEnv(t)
	finalizing(t, e, data)
	release, entered := make(chan struct{}), make(chan struct{})
	e.arm(Failpoint{Step: StepF2Rename, Mode: FailBlock, Times: 1, Release: release, Entered: entered})
	done := make(chan RecoveryReport, 1)
	go func() { done <- e.s.Recover() }()
	<-entered
	e.write("c.bin", []byte("someone else's"))
	close(release)
	rep := <-done
	if len(rep.Entries) != 1 {
		t.Fatalf("%+v", rep)
	}
	if en := rep.Entries[0]; en.Row != RowConflict || en.Held != HeldFinalConflict || en.Published {
		t.Fatalf("%+v", en)
	}
	if !e.exists("c.bin.xdccpart") || !e.exists("c.bin.xdccmeta") || string(e.read("c.bin")) != "someone else's" {
		t.Fatalf("a conflict changed files: %v", names(e.listing()))
	}
}

// TestRecoveryLookupAfterRepublishFails: a failed lookup of N after the
// repeated F2 published it is reported as that failure, with the sidecar
// kept for a later pass, not as a published file of the wrong kind.
func TestRecoveryLookupAfterRepublishFails(t *testing.T) {
	data := content(53, 2000)
	e := newEnv(t)
	finalizing(t, e, data)
	e.arm(Failpoint{Step: StepLookupFinal, Mode: FailBefore, Err: syscall.EIO, Skip: 1, Times: 1})
	rep := e.s.Recover()
	if len(rep.Entries) != 1 {
		t.Fatalf("%+v", rep)
	}
	en := rep.Entries[0]
	if en.Row != RowRepublish || !en.Published || !en.CleanupPending || !errors.Is(en.Err, syscall.EIO) {
		t.Fatalf("%+v", en)
	}
	if !e.exists("c.bin.xdccmeta") {
		t.Fatal("sidecar removed without a lookup of N")
	}
	if en := e.s.Recover().Entries[0]; en.Row != RowPublished || en.Err != nil {
		t.Fatalf("next pass: %+v", en)
	}
	if e.exists("c.bin.xdccmeta") || e.exists("c.bin.xdccpart") {
		t.Fatalf("not cleaned: %v", names(e.listing()))
	}
	mustEqual(t, e.read("c.bin"), data)
}
