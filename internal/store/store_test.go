// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"golang.org/x/sys/unix"
)

func TestDownloadAndPublish(t *testing.T) {
	e := newEnv(t)
	data := content(1, 50_000)
	sum := sha256.Sum256(data)
	r, sh := e.download("file.bin", data, Job{SHA256: &sum, Integrity: machine.IntegritySha256HostSupplied})
	if r.Err != nil || !r.Claimed || r.Path != "file.bin" {
		t.Fatalf("finalize: %+v", r)
	}
	mustEqual(t, e.read("file.bin"), data)
	if got := names(e.listing()); len(got) != 1 {
		t.Fatalf("left behind: %v", got)
	}
	out, ok := sh.Outcome.Load()
	if !ok || out.Kind != machine.TerminalCompleted || out.Integrity != machine.IntegritySha256HostSupplied || out.CleanupPending {
		t.Fatalf("outcome %+v", out)
	}
	if sh.Ledger.Load() != machine.LedgerCleaned {
		t.Fatalf("ledger %v", sh.Ledger.Load())
	}
	fi, _ := os.Stat(filepath.Join(e.dir, "file.bin"))
	if fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v", fi.Mode())
	}
}

func TestEmptyFile(t *testing.T) {
	e := newEnv(t)
	r, _ := e.download("empty.bin", nil, Job{})
	if r.Err != nil || len(e.read("empty.bin")) != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestOpenRefusesRelative(t *testing.T) {
	if _, err := Open("relative/dir", Options{}); KindOf(err) != KindInvalid {
		t.Fatal(err)
	}
	if _, err := Open("/nonexistent/xdcc-core-test", Options{}); KindOf(err) != KindIO {
		t.Fatal(err)
	}
}

func TestVerifyDigests(t *testing.T) {
	e := newEnv(t)
	data := content(2, 300_000)
	w, acc, _ := e.begin(e.req("v.bin", uint64(len(data))))
	if err := feed(w, data, acc.P, 7000); err != nil {
		t.Fatal(err)
	}
	r := w.Do(Job{Kind: JobVerify})
	if r.Err != nil || r.SHA256 != sha256.Sum256(data) {
		t.Fatal("digest")
	}
	close(w.Jobs())
	<-w.Exited()
}

func TestResumeFromCheckpoint(t *testing.T) {
	e := newEnv(t)
	data := content(3, 40_000)
	r := e.req("r.bin", uint64(len(data)))
	w, _, _ := e.begin(r)
	if err := feed(w, data[:25_000], 0, 1000); err != nil {
		t.Fatal(err)
	}
	if res := w.Do(Job{Kind: JobCheckpoint, Trigger: machine.TriggerTimer}); !res.Recorded || res.Durable != 25_000 {
		t.Fatalf("%+v", res)
	}
	noErr(t, feed(w, data[25_000:30_000], 0, 1000)) // written after D: untrusted on resume
	close(w.Jobs())                                 // the task ends: Checkpoint(Failure) records 30000
	<-w.Exited()

	w, acc, _ := e.begin(r)
	if acc.D != 30_000 || acc.E != 30_000 || acc.Vt != 64 || acc.P != 30_000-64 {
		t.Fatalf("accounting %+v", acc)
	}
	if err := feed(w, data, acc.P, 999); err != nil {
		t.Fatal(err)
	}
	if res := w.Do(Job{Kind: JobFinalize}); res.Err != nil {
		t.Fatal(res.Err)
	}
	close(w.Jobs())
	<-w.Exited()
	mustEqual(t, e.read("r.bin"), data)
}

func TestTailCutAtFirstWrite(t *testing.T) {
	e := newEnv(t)
	data := content(4, 10_000)
	r := e.req("t.bin", uint64(len(data)))
	w, _, _ := e.begin(r)
	if err := feed(w, data[:5000], 0, 1000); err != nil {
		t.Fatalf("feed: %v", err)
	}
	if res := w.Do(Job{Kind: JobCheckpoint, Trigger: machine.TriggerTimer}); res.Err != nil || res.Durable != 5000 {
		t.Fatalf("checkpoint: %+v", res)
	}
	// Garbage after D, as after a crash between checkpoints.
	if res := w.Do(Job{Kind: JobChunk, Data: make([]byte, 3000)}); res.Err != nil {
		t.Fatalf("garbage chunk: %v", res.Err)
	}
	w.poisoned = true // keep the failure checkpoint from recording it
	close(w.Jobs())
	<-w.Exited()
	if got := len(e.read("t.bin.xdccpart")); got != 8000 {
		t.Fatalf("partial %d", got)
	}
	w, acc, _ := e.begin(r)
	if acc.E != 5000 || acc.L != 8000 {
		t.Fatalf("%+v", acc)
	}
	if err := feed(w, data, acc.P, 1000); err != nil {
		t.Fatalf("feed after resume: %v", err)
	}
	if res := w.Do(Job{Kind: JobFinalize}); res.Err != nil || res.Path != "t.bin" {
		t.Fatalf("finalize: %+v", res)
	}
	close(w.Jobs())
	<-w.Exited()
	mustEqual(t, e.read("t.bin"), data)
}

func TestResumeMismatch(t *testing.T) {
	e := newEnv(t)
	data := content(5, 10_000)
	r := e.req("m.bin", uint64(len(data)))
	w, _, _ := e.begin(r)
	noErr(t, feed(w, data[:5000], 0, 1000))
	close(w.Jobs())
	<-w.Exited()
	before := e.read("m.bin.xdccpart")
	w, acc, _ := e.begin(r)
	changed := append([]byte(nil), data...)
	changed[acc.P+10] ^= 1
	if err := feed(w, changed, acc.P, 1000); KindOf(err) != KindResumeMismatch {
		t.Fatalf("got %v", err)
	}
	// Queued chunks after the end are dropped, not written.
	if res := w.Do(Job{Kind: JobChunk, Data: data[5000:6000]}); KindOf(res.Err) != KindClosed {
		t.Fatalf("got %v", res.Err)
	}
	close(w.Jobs())
	<-w.Exited()
	mustEqual(t, e.read("m.bin.xdccpart"), before)
}

func TestOverrun(t *testing.T) {
	e := newEnv(t)
	w, _, _ := e.begin(e.req("o.bin", 100))
	if res := w.Do(Job{Kind: JobChunk, Data: make([]byte, 101)}); KindOf(res.Err) != KindOverrun {
		t.Fatal(res.Err)
	}
	close(w.Jobs())
	<-w.Exited()
}

func TestBusy(t *testing.T) {
	e := newEnv(t)
	r := e.req("b.bin", 100)
	w, _, _ := e.begin(r)
	e.mustHold(r, HeldBusy)
	close(w.Jobs())
	<-w.Exited()
	w, _, _ = e.begin(r)
	close(w.Jobs())
	<-w.Exited()
}

func TestHeldReasons(t *testing.T) {
	e := newEnv(t)
	r := e.req("h.bin", 1000)
	w, _, _ := e.begin(r)
	noErr(t, feed(w, content(6, 500), 0, 100))
	close(w.Jobs())
	<-w.Exited()
	side := e.read("h.bin.xdccmeta")
	reset := func() {
		e.write("h.bin.xdccmeta", side)
		e.write("h.bin.xdccpart", content(6, 500))
	}

	t.Run("identity", func(t *testing.T) {
		reset()
		other := r
		other.Bot = "Other"
		e.mustHold(other, HeldIdentityMismatch)
		other = r
		other.Size = 1001
		e.mustHold(other, HeldIdentityMismatch)
	})
	t.Run("corrupt", func(t *testing.T) {
		reset()
		e.write("h.bin.xdccmeta", append(append([]byte(nil), side[:len(side)-5]...), "1\"}\n"...))
		e.mustHold(r, HeldCorruptSidecar)
		e.write("h.bin.xdccmeta", nil)
		e.mustHold(r, HeldCorruptSidecar)
		e.write("h.bin.xdccmeta", []byte(`{"version":1,"extra":true}`))
		e.mustHold(r, HeldCorruptSidecar)
	})
	t.Run("version", func(t *testing.T) {
		reset()
		e.write("h.bin.xdccmeta", []byte(`{"version":2}`))
		e.mustHold(r, HeldUnknownVersion)
		if string(e.read("h.bin.xdccmeta")) != `{"version":2}` {
			t.Fatal("unknown version overwritten")
		}
	})
	t.Run("orphan", func(t *testing.T) {
		reset()
		noErr(t, os.Remove(filepath.Join(e.dir, "h.bin.xdccmeta")))
		e.mustHold(r, HeldOrphan)
	})
	t.Run("shorter", func(t *testing.T) {
		reset()
		e.write("h.bin.xdccpart", content(6, 100))
		e.mustHold(r, HeldShorterThanCheckpoint)
	})
	t.Run("longer", func(t *testing.T) {
		reset()
		e.write("h.bin.xdccpart", content(6, 1001))
		e.mustHold(r, HeldLongerThanSize)
	})
	t.Run("partial missing", func(t *testing.T) {
		reset()
		noErr(t, os.Remove(filepath.Join(e.dir, "h.bin.xdccpart")))
		e.mustHold(r, HeldPartialMissing)
	})
	t.Run("stale temp removed", func(t *testing.T) {
		reset()
		e.write("h.bin.xdccmeta.tmp", []byte("torn"))
		w, _, _ := e.begin(r)
		close(w.Jobs())
		<-w.Exited()
		if e.exists("h.bin.xdccmeta.tmp") {
			t.Fatal("stale temp kept")
		}
	})
	parts, err := e.s.Partials()
	if err != nil || len(parts) != 1 || parts[0].Name != "h.bin" {
		t.Fatalf("partials %+v %v", parts, err)
	}
}

// TestAttacks covers SECURITY.md §6: symlinks, hard links and swapped files.
func TestAttacks(t *testing.T) {
	t.Run("symlink partial", func(t *testing.T) {
		e := newEnv(t)
		outside := filepath.Join(t.TempDir(), "victim")
		noErr(t, os.WriteFile(outside, []byte("secret"), 0o600))
		noErr(t, os.Symlink(outside, filepath.Join(e.dir, "s.bin.xdccpart")))
		e.mustHold(e.req("s.bin", 10), HeldNotRegular)
		if b, _ := os.ReadFile(outside); string(b) != "secret" {
			t.Fatal("victim changed")
		}
	})
	t.Run("symlink sidecar", func(t *testing.T) {
		e := newEnv(t)
		r := e.req("s.bin", 10)
		w, _, _ := e.begin(r)
		close(w.Jobs())
		<-w.Exited()
		outside := filepath.Join(t.TempDir(), "victim")
		noErr(t, os.WriteFile(outside, e.read("s.bin.xdccmeta"), 0o600))
		noErr(t, os.Remove(filepath.Join(e.dir, "s.bin.xdccmeta")))
		noErr(t, os.Symlink(outside, filepath.Join(e.dir, "s.bin.xdccmeta")))
		e.mustHold(r, HeldCorruptSidecar)
	})
	t.Run("directory partial", func(t *testing.T) {
		e := newEnv(t)
		noErr(t, os.Mkdir(filepath.Join(e.dir, "d.bin.xdccpart"), 0o700))
		e.mustHold(e.req("d.bin", 10), HeldNotRegular)
	})
	t.Run("hard link", func(t *testing.T) {
		e := newEnv(t)
		r := e.req("l.bin", 10)
		w, _, _ := e.begin(r)
		close(w.Jobs())
		<-w.Exited()
		noErr(t, os.Link(filepath.Join(e.dir, "l.bin.xdccpart"), filepath.Join(e.dir, "elsewhere")))
		e.mustHold(r, HeldUnexpectedLinks)
	})
	t.Run("symlink final", func(t *testing.T) {
		e := newEnv(t)
		outside := filepath.Join(t.TempDir(), "victim")
		noErr(t, os.WriteFile(outside, []byte("secret"), 0o600))
		noErr(t, os.Symlink(outside, filepath.Join(e.dir, "f.bin")))
		data := content(7, 100)
		res, sh := e.download("f.bin", data, Job{})
		if KindOf(res.Err) != KindFinalExists {
			t.Fatalf("got %v", res.Err)
		}
		if out, _ := sh.Outcome.Load(); out.Failure != machine.KindFinalExists || !out.IntentPersisted {
			t.Fatalf("%+v", out)
		}
		if b, _ := os.ReadFile(outside); string(b) != "secret" {
			t.Fatal("victim changed")
		}
		if l, _ := os.Readlink(filepath.Join(e.dir, "f.bin")); l != outside {
			t.Fatal("symlink replaced")
		}
	})
	t.Run("swapped partial before finalize", func(t *testing.T) {
		e := newEnv(t)
		data := content(8, 1000)
		w, _, sh := e.begin(e.req("w.bin", 1000))
		noErr(t, feed(w, data, 0, 100))
		// An attacker swaps the partial name for another file.
		noErr(t, os.Rename(filepath.Join(e.dir, "w.bin.xdccpart"), filepath.Join(e.dir, "moved")))
		e.write("w.bin.xdccpart", []byte("evil"))
		res := w.Do(Job{Kind: JobFinalize})
		close(w.Jobs())
		<-w.Exited()
		// F2 refuses: P no longer names this file. The probe finds the file
		// at neither name, so publication is unresolved, never Completed.
		if out, ok := sh.Outcome.Load(); ok && out.Kind == machine.TerminalCompleted {
			t.Fatalf("completed with a swapped file: %+v %v", out, res.Err)
		}
		if e.exists("w.bin") || string(e.read("w.bin.xdccpart")) != "evil" {
			t.Fatal("the swapped-in file was published")
		}
	})
}

func TestConflictPolicies(t *testing.T) {
	e := newEnv(t)
	e.write("c.bin", []byte("existing"))
	e.write("c (1).bin", []byte("existing 1"))
	data := content(9, 1000)
	res, sh := e.download("c.bin", data, Job{})
	if KindOf(res.Err) != KindFinalExists {
		t.Fatalf("fail policy: %v", res.Err)
	}
	if string(e.read("c.bin")) != "existing" {
		t.Fatal("overwritten")
	}
	if out, _ := sh.Outcome.Load(); out.Failure != machine.KindFinalExists {
		t.Fatalf("%+v", out)
	}
	// The partial and its finalizing sidecar stay: recovery may publish later.
	if !e.exists("c.bin.xdccpart") || !e.exists("c.bin.xdccmeta") {
		t.Fatal("partial not kept")
	}
	rep := e.s.Recover()
	if len(rep.Entries) != 1 || rep.Entries[0].Row != RowConflict || rep.Entries[0].Held != HeldFinalConflict {
		t.Fatalf("%+v", rep)
	}
	noErr(t, os.Remove(filepath.Join(e.dir, "c.bin.xdccpart")))
	noErr(t, os.Remove(filepath.Join(e.dir, "c.bin.xdccmeta")))

	res, _ = e.download("c.bin", data, Job{Conflict: ConflictRename})
	if res.Err != nil || res.Path != "c (2).bin" {
		t.Fatalf("rename policy: %+v", res)
	}
	mustEqual(t, e.read("c (2).bin"), data)
	if string(e.read("c.bin")) != "existing" || string(e.read("c (1).bin")) != "existing 1" {
		t.Fatal("overwritten")
	}
}

func TestDiskFull(t *testing.T) {
	e := newEnv(t)
	e.arm(Failpoint{Step: StepWrite, Mode: FailBefore, Err: syscall.ENOSPC, Skip: 3})
	r := e.req("full.bin", 10_000)
	w, _, _ := e.begin(r)
	err := feed(w, content(10, 10_000), 0, 1000)
	if KindOf(err) != KindNoSpace {
		t.Fatalf("got %v", err)
	}
	close(w.Jobs())
	<-w.Exited()
	// The failure checkpoint recorded what was written: resume works.
	e.reopen()
	w, acc, _ := e.begin(r)
	if acc.D != 3000 {
		t.Fatalf("D %d", acc.D)
	}
	close(w.Jobs())
	<-w.Exited()
}

func TestDiscard(t *testing.T) {
	e := newEnv(t)
	w, _, _ := e.begin(e.req("x.bin", 100))
	noErr(t, feed(w, content(11, 50), 0, 10))
	if res := w.Do(Job{Kind: JobDiscard}); KindOf(res.Err) != KindInvalid {
		t.Fatal("discard with an open gate")
	}
	close(w.Jobs())
	<-w.Exited()

	w, _, sh := e.begin(e.req("x.bin", 100))
	if sh.Gate.Cancel(true, false) != machine.CancelAccepted {
		t.Fatal("cancel")
	}
	if res := w.Do(Job{Kind: JobDiscard}); res.Err != nil {
		t.Fatal(res.Err)
	}
	// Finalize after cancel does nothing.
	if res := w.Do(Job{Kind: JobFinalize}); res.Claimed {
		t.Fatal("claimed after cancel")
	}
	close(w.Jobs())
	<-w.Exited()
	if len(e.listing()) != 0 {
		t.Fatalf("left %v", names(e.listing()))
	}
}

func TestCancelBeforeFinalizeKeepsPartial(t *testing.T) {
	e := newEnv(t)
	data := content(12, 1000)
	w, _, sh := e.begin(e.req("k.bin", 1000))
	noErr(t, feed(w, data, 0, 100))
	sh.Gate.Cancel(false, false)
	res := w.Do(Job{Kind: JobFinalize})
	close(w.Jobs())
	<-w.Exited()
	if res.Claimed || e.exists("k.bin") || !e.exists("k.bin.xdccpart") {
		t.Fatalf("%+v", res)
	}
	if _, ok := sh.Outcome.Load(); ok {
		t.Fatal("worker committed after losing the gate")
	}
}

func TestHardLinkPath(t *testing.T) {
	e := newEnv(t)
	e.arm(Failpoint{Step: StepF2Rename, Mode: FailBefore, Err: unix.EINVAL})
	data := content(13, 5000)
	res, sh := e.download("hl.bin", data, Job{})
	if res.Err != nil || res.Path != "hl.bin" {
		t.Fatalf("%+v", res)
	}
	mustEqual(t, e.read("hl.bin"), data)
	if e.exists("hl.bin.xdccpart") || e.exists("hl.bin.xdccmeta") {
		t.Fatal("cleanup")
	}
	if out, _ := sh.Outcome.Load(); out.Kind != machine.TerminalCompleted {
		t.Fatalf("%+v", out)
	}
}

func TestNoPublicationPath(t *testing.T) {
	e := newEnv(t)
	e.arm(Failpoint{Step: StepF2Rename, Mode: FailBefore, Err: unix.EINVAL})
	e.arm(Failpoint{Step: StepF2Link, Mode: FailBefore, Err: unix.EPERM})
	res, sh := e.download("np.bin", content(14, 10), Job{})
	// Both failures are injected before any syscall, so the path is the same
	// on every platform: rename EINVAL, link EPERM, probe Absent, Unsupported
	// carrying the link's EPERM.
	if KindOf(res.Err) != KindUnsupported || !errors.Is(res.Err, unix.EPERM) {
		t.Fatalf("got %v, want %v wrapping EPERM", res.Err, KindUnsupported)
	}
	if out, _ := sh.Outcome.Load(); out.Kind != machine.TerminalFailed || !out.IntentPersisted {
		t.Fatalf("%+v", out)
	}
	if e.exists("np.bin") {
		t.Fatal("published")
	}
}
