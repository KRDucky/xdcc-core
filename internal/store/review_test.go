// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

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
