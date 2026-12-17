// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/policy"
)

// TestRecoveryCleanupFailures: a failed step during recovery's cleanup
// leaves CleanupPending, and the next pass finishes.
func TestRecoveryCleanupFailures(t *testing.T) {
	data := content(30, 1500)
	cases := []struct {
		name  string
		prep  func(e *env)
		fp    Failpoint
		row   Row
		final bool
	}{
		{"row 1 F3", nil, Failpoint{Step: StepF3, Mode: FailBefore, Err: syscall.EIO}, RowRepublish, true},
		{"row 1 F5 unlink", nil, Failpoint{Step: StepF5Unlink, Mode: FailBefore, Err: syscall.EIO}, RowRepublish, true},
		{"row 1 F5 sync", nil, Failpoint{Step: StepF5Sync, Mode: FailBefore, Err: syscall.EIO}, RowRepublish, true},
		{"row 1 link path F4", func(e *env) { e.arm(Failpoint{Step: StepF2Rename, Mode: FailBefore, Err: unix.EINVAL}) },
			Failpoint{Step: StepF4Unlink, Mode: FailBefore, Err: syscall.EIO}, RowRepublish, true},
		{"row 1 link path F4 sync", func(e *env) { e.arm(Failpoint{Step: StepF2Rename, Mode: FailBefore, Err: unix.EINVAL}) },
			Failpoint{Step: StepF4Sync, Mode: FailBefore, Err: syscall.EIO}, RowRepublish, true},
		{"row 2 F3", func(e *env) {
			os.Rename(filepath.Join(e.dir, "c.bin.xdccpart"), filepath.Join(e.dir, "c.bin"))
		}, Failpoint{Step: StepF3, Mode: FailBefore, Err: syscall.EIO}, RowPublished, true},
		{"row 3 F4", func(e *env) {
			os.Link(filepath.Join(e.dir, "c.bin.xdccpart"), filepath.Join(e.dir, "c.bin"))
		}, Failpoint{Step: StepF4Unlink, Mode: FailBefore, Err: syscall.EIO}, RowTwoNames, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			finalizing(t, e, data)
			if c.prep != nil {
				c.prep(e)
			}
			e.arm(c.fp)
			rep := e.s.Recover()
			en := rep.Entries[0]
			if en.Row != c.row || !en.CleanupPending || en.Err == nil || en.Published != c.final {
				t.Fatalf("%+v", en)
			}
			e.reopen()
			rep = e.s.Recover()
			// After a failed F5 sync the sidecar is already gone: nothing is left to recover.
			done := len(rep.Entries) == 0 && c.fp.Step == StepF5Sync
			if !done && (len(rep.Entries) != 1 || rep.Entries[0].CleanupPending || rep.Entries[0].Err != nil) {
				t.Fatalf("second pass %+v", rep)
			}
			mustEqual(t, e.read("c.bin"), data)
			if len(e.listing()) != 1 {
				t.Fatal(names(e.listing()))
			}
		})
	}
	t.Run("row 2 wrong size", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		os.Rename(filepath.Join(e.dir, "c.bin.xdccpart"), filepath.Join(e.dir, "c.bin"))
		os.Truncate(filepath.Join(e.dir, "c.bin"), 10)
		if en := e.s.Recover().Entries[0]; !en.CleanupPending || en.Err == nil || !e.exists("c.bin.xdccmeta") {
			t.Fatalf("%+v", en)
		}
	})
	t.Run("row 1 short partial", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		os.Truncate(filepath.Join(e.dir, "c.bin.xdccpart"), 10)
		if en := e.s.Recover().Entries[0]; en.Held != HeldShorterThanCheckpoint || e.exists("c.bin") {
			t.Fatalf("%+v", en)
		}
	})
	t.Run("row 1 digest unreadable", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		e.arm(Failpoint{Step: StepRead, Mode: FailBefore, Err: syscall.EIO})
		if en := e.s.Recover().Entries[0]; en.Held != HeldPublicationUnknown || e.exists("c.bin") {
			t.Fatalf("%+v", en)
		}
	})
	t.Run("row 1 repeated F2 different", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		// N appears between the lookups and F2.
		e.arm(Failpoint{Step: StepF2Rename, Mode: FailBefore, Err: syscall.EEXIST})
		e.arm(Failpoint{Step: StepLookupFinal, Mode: FailBefore, Err: syscall.ENOENT, Times: 1})
		e.write("c.bin", []byte("racer"))
		if en := e.s.Recover().Entries[0]; en.Held != HeldFinalConflict || string(e.read("c.bin")) != "racer" {
			t.Fatalf("%+v", en)
		}
	})
	t.Run("corrupt and unknown sidecars", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		e.write("c.bin.xdccmeta", []byte(`{"version":7}`))
		if en := e.s.Recover().Entries[0]; en.Held != HeldUnknownVersion {
			t.Fatalf("%+v", en)
		}
		e.write("c.bin.xdccmeta", []byte(`{"version":1}`))
		if en := e.s.Recover().Entries[0]; en.Held != HeldCorruptSidecar {
			t.Fatalf("%+v", en)
		}
	})
}

func TestPartialsListing(t *testing.T) {
	e := newEnv(t)
	data := content(31, 1000)
	// receiving, healthy
	w, _, _ := e.begin(e.req("ok.bin", 1000))
	feed(w, data[:500], 0, 100)
	close(w.Jobs())
	<-w.Exited()
	side := e.read("ok.bin.xdccmeta")
	// finalizing
	finalizing(t, e, data)
	// orphan, missing partial, longer, shorter, version, corrupt, links, dir
	e.write("orphan.bin.xdccpart", []byte("x"))
	e.write("missing.bin.xdccmeta", side)
	for _, n := range []string{"long", "short", "links", "dir"} {
		e.write(n+".bin.xdccmeta", side)
	}
	e.write("long.bin.xdccpart", make([]byte, 2000))
	e.write("short.bin.xdccpart", make([]byte, 10))
	e.write("links.bin.xdccpart", make([]byte, 500))
	os.Link(filepath.Join(e.dir, "links.bin.xdccpart"), filepath.Join(e.dir, "links2"))
	os.Mkdir(filepath.Join(e.dir, "dir.bin.xdccpart"), 0o700)
	e.write("ver.bin.xdccmeta", []byte(`{"version":3}`))
	e.write("bad.bin.xdccmeta", []byte(`{`))

	parts, err := e.s.Partials()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]HeldReason{
		"ok.bin": HeldNone, "c.bin": HeldPublicationUnknown, "orphan.bin": HeldOrphan,
		"missing.bin": HeldPartialMissing, "long.bin": HeldLongerThanSize, "short.bin": HeldShorterThanCheckpoint,
		"links.bin": HeldUnexpectedLinks, "dir.bin": HeldNotRegular, "ver.bin": HeldUnknownVersion,
		"bad.bin": HeldCorruptSidecar,
	}
	if len(parts) != len(want) {
		t.Fatalf("%d partials: %+v", len(parts), parts)
	}
	for _, p := range parts {
		if want[p.Name] != p.Held {
			t.Errorf("%s: held %v, want %v", p.Name, p.Held, want[p.Name])
		}
	}
	if e.s.Path() != e.dir {
		t.Fatal("path")
	}
}

func TestNames(t *testing.T) {
	for s := Step(0); s <= stepCount; s++ {
		if s.String() == "" {
			t.Fatal(s)
		}
	}
	if stepCount.String() != "unknown step" || heldCount.String() != "unknown held reason" ||
		kindCount.String() != "unknown kind" || rowCount.String() != "unknown row" ||
		probeCount.String() != "unknown probe result" || jobKindCount.String() != "unknown job" {
		t.Fatal("out-of-range names")
	}
	for r := HeldReason(0); r < heldCount; r++ {
		if r.String() == "" || r.String() == "unknown held reason" {
			t.Fatal(r)
		}
	}
	for r := Row(0); r < rowCount; r++ {
		_ = r.String()
	}
	for p := ProbeResult(0); p < probeCount; p++ {
		_ = p.String()
	}
	for k := JobKind(0); k < jobKindCount; k++ {
		_ = k.String()
	}
	if KindOf(os.ErrClosed) != KindInternal || HeldOf(os.ErrClosed) != HeldNone {
		t.Fatal("foreign errors")
	}
	if err := (&Error{Kind: KindHeld, Held: HeldBusy, Op: "x", Err: os.ErrClosed}); err.Error() == "" || err.Unwrap() != os.ErrClosed {
		t.Fatal("error text")
	}
	if conflictName("noext", 3) != "noext (3)" || conflictName("a.b.c", 1) != "a.b (1).c" || conflictName(".hidden", 2) != ".hidden (2)" {
		t.Fatal("conflict names")
	}
}

func TestInspect(t *testing.T) {
	e := newEnv(t)
	if _, ok := e.s.Inspect(safe(t, "none.bin")); ok {
		t.Fatal("nothing exists")
	}
	w, _, _ := e.begin(e.req("x.bin", 1000))
	feed(w, content(40, 1000)[:300], 0, 100)
	close(w.Jobs())
	<-w.Exited()
	p, ok := e.s.Inspect(safe(t, "x.bin"))
	if !ok || p.Held != HeldNone || p.Length != 300 || p.Size != 1000 || p.DurableOffset != 300 {
		t.Fatalf("%+v", p)
	}
	// Inspect only reads: a finalizing partial is reported held, and left
	// to recovery, which a worker's JobInspect runs (TestJobInspect).
	data := content(41, 1500)
	finalizing(t, e, data)
	if p, ok := e.s.Inspect(safe(t, "c.bin")); !ok || p.Held != HeldPublicationUnknown {
		t.Fatalf("finalizing partial: %+v", p)
	}
	if e.exists("c.bin") {
		t.Fatal("Inspect published")
	}
	var got []machine.Outcome
	sh := &Shared{Committed: func(o machine.Outcome, _ string, _ error) { got = append(got, o) }}
	sh.commit(machine.Outcome{Kind: machine.TerminalCancelled}, "", nil)
	sh.commit(machine.Outcome{Kind: machine.TerminalCancelled}, "", nil)
	if len(got) != 1 {
		t.Fatal("Committed must run once")
	}
}

// Restart deletes an ordinary partial and its sidecar, and refuses, changing
// nothing, in every case a host decision is still needed.
func TestRestart(t *testing.T) {
	e := newEnv(t)
	w, _, _ := e.begin(e.req("x.bin", 1000))
	feed(w, content(40, 1000)[:300], 0, 100)

	// Busy while the worker holds the lock.
	before := e.listing()
	if err := e.s.Restart(safe(t, "x.bin")); KindOf(err) != KindHeld || HeldOf(err) != HeldBusy {
		t.Fatalf("busy: %v", err)
	}
	close(w.Jobs())
	<-w.Exited()
	if len(e.listing()) != len(before) {
		t.Fatal("a refused restart changed files")
	}
	if err := e.s.Restart(safe(t, "x.bin")); err != nil {
		t.Fatal(err)
	}
	if e.exists("x.bin.xdccpart") || e.exists("x.bin.xdccmeta") {
		t.Fatalf("left behind: %v", e.listing())
	}
	if _, ok := e.s.Inspect(safe(t, "x.bin")); ok {
		t.Fatal("still inspectable")
	}

	// Nothing there, or a sidecar alone: both end with nothing.
	if err := e.s.Restart(safe(t, "none.bin")); err != nil {
		t.Fatal(err)
	}
	e.write("s.bin.xdccmeta", []byte("{}"))
	if err := e.s.Restart(safe(t, "s.bin")); err != nil || e.exists("s.bin.xdccmeta") {
		t.Fatalf("sidecar alone: %v", err)
	}

	// A partial with a second hard link is held.
	w, _, _ = e.begin(e.req("l.bin", 1000))
	feed(w, content(41, 1000)[:200], 0, 100)
	close(w.Jobs())
	<-w.Exited()
	if err := os.Link(filepath.Join(e.dir, "l.bin.xdccpart"), filepath.Join(e.dir, "other")); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Restart(safe(t, "l.bin")); HeldOf(err) != HeldUnexpectedLinks || !e.exists("l.bin.xdccpart") {
		t.Fatalf("links: %v", err)
	}

	// A symlink in the partial's place is not followed.
	if err := os.Symlink("other", filepath.Join(e.dir, "y.bin.xdccpart")); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Restart(safe(t, "y.bin")); HeldOf(err) != HeldNotRegular {
		t.Fatalf("symlink: %v", err)
	}

	// Publication unknown: refused.
	data := content(42, 1500)
	finalizing(t, e, data) // crashed at F2: the sidecar says finalizing
	if err := e.s.Restart(safe(t, "c.bin")); HeldOf(err) != HeldPublicationUnknown {
		t.Fatalf("finalizing: %v", err)
	}
	if err := e.s.Restart(policy.SafeName{}); KindOf(err) != KindInvalid {
		t.Fatal("zero name accepted")
	}
}

// TestRestartSidecarUnreadable: a sidecar that cannot be read for a reason
// other than its version or corruption may record a finalisation, so Restart
// refuses with an I/O error and deletes nothing.
func TestRestartSidecarUnreadable(t *testing.T) {
	e := newEnv(t)
	w, _, _ := e.begin(e.req("x.bin", 1000))
	noErr(t, feed(w, content(43, 1000)[:300], 0, 100))
	close(w.Jobs())
	<-w.Exited()
	before := e.listing()
	e.arm(Failpoint{Step: StepReadSidecar, Mode: FailBefore, Err: syscall.EIO})
	if err := e.s.Restart(safe(t, "x.bin")); KindOf(err) != KindIO {
		t.Fatalf("unreadable sidecar: %v", err)
	}
	if after := e.listing(); len(after) != len(before) || !e.exists("x.bin.xdccpart") || !e.exists("x.bin.xdccmeta") {
		t.Fatalf("a refused restart changed files: %v", names(after))
	}
}

// TestRestartFinalizingMeanwhile: a sidecar that turns finalizing before
// Restart holds the partial's lock is seen, because Restart reads it under
// the lock; a read taken before the lock would delete a file whose
// publication is unknown.
func TestRestartFinalizingMeanwhile(t *testing.T) {
	e := newEnv(t)
	finalizing(t, e, content(44, 1500))
	meta := filepath.Join(e.dir, "c.bin.xdccmeta")
	fin, err := os.ReadFile(meta)
	noErr(t, err)
	sc, err := decodeSidecar(fin)
	noErr(t, err)
	sc.Phase = PhaseReceiving
	noErr(t, os.WriteFile(meta, sc.encode(), 0o600))

	release, entered := make(chan struct{}), make(chan struct{})
	e.arm(Failpoint{Step: StepLock, Mode: FailBlock, Times: 1, Release: release, Entered: entered})
	done := make(chan error, 1)
	go func() { done <- e.s.Restart(safe(t, "c.bin")) }()
	<-entered
	noErr(t, os.WriteFile(meta, fin, 0o600)) // the finaliser records F1 meanwhile
	close(release)
	if err := <-done; HeldOf(err) != HeldPublicationUnknown {
		t.Fatalf("finalizing meanwhile: %v", err)
	}
	if !e.exists("c.bin.xdccpart") || !e.exists("c.bin.xdccmeta") {
		t.Fatalf("a refused restart changed files: %v", names(e.listing()))
	}
}

// TestRestartRacesCreate: Restart of a name with no partial must not remove
// the sidecar of a transfer created meanwhile. A create writes its first
// sidecar while it holds the new partial's lock, so Restart claims the name
// the same way before it reads or removes a sidecar, and the create is held
// busy instead.
func TestRestartRacesCreate(t *testing.T) {
	e := newEnv(t)
	release, entered := make(chan struct{}), make(chan struct{})
	e.arm(Failpoint{Step: StepReadSidecar, Mode: FailBlock, Times: 1, Release: release, Entered: entered})
	done := make(chan error, 1)
	go func() { done <- e.s.Restart(safe(t, "r.bin")) }()
	<-entered
	w, _, err := e.s.Begin(e.req("r.bin", 1000), &Shared{})
	close(release)
	rerr := <-done
	if err == nil {
		close(w.Jobs())
		<-w.Exited()
		if !e.exists("r.bin.xdccpart") || !e.exists("r.bin.xdccmeta") {
			t.Fatalf("restart (%v) removed a live transfer's files: %v", rerr, names(e.listing()))
		}
		return
	}
	if HeldOf(err) != HeldBusy {
		t.Fatalf("begin during restart: %v", err)
	}
	noErr(t, rerr)
	if l := e.listing(); len(l) != 0 {
		t.Fatalf("restart left %v", names(l))
	}
}

// TestRestartClaimRefused: when the name cannot be claimed, Restart changes
// nothing; a sidecar alone stays for a later restart.
func TestRestartClaimRefused(t *testing.T) {
	e := newEnv(t)
	e.write("s.bin.xdccmeta", []byte("{}"))
	e.arm(Failpoint{Step: StepCreate, Mode: FailBefore, Err: syscall.EEXIST, Times: 1})
	if err := e.s.Restart(safe(t, "s.bin")); HeldOf(err) != HeldBusy {
		t.Fatalf("created meanwhile: %v", err)
	}
	e.arm(Failpoint{Step: StepLock, Mode: FailBefore, Err: syscall.EIO, Times: 1})
	if err := e.s.Restart(safe(t, "s.bin")); KindOf(err) != KindIO {
		t.Fatalf("lock failed: %v", err)
	}
	if got := names(e.listing()); len(got) != 1 || got[0] != "s.bin.xdccmeta" {
		t.Fatalf("a refused restart changed files: %v", got)
	}
	// Busy: a request that opened the empty claim locked it first. The
	// claim is that request's now and stays, as does the sidecar.
	e.arm(Failpoint{Step: StepLock, Mode: FailBefore, Err: syscall.EWOULDBLOCK, Times: 1})
	if err := e.s.Restart(safe(t, "s.bin")); HeldOf(err) != HeldBusy {
		t.Fatalf("claim adopted meanwhile: %v", err)
	}
	if got := names(e.listing()); len(got) != 2 || len(e.read("s.bin.xdccpart")) != 0 {
		t.Fatalf("adopted claim: %v", got)
	}
}
