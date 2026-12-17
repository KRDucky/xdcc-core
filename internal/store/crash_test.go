// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"golang.org/x/sys/unix"
)

// crashRun runs a whole transfer with a FailCrash failpoint armed, as a
// process killed at that step. It returns whether the crash fired.
func crashRun(e *env, data []byte, step Step, skip int, linkPath bool) bool {
	e.t.Helper()
	if linkPath {
		e.arm(Failpoint{Step: StepF2Rename, Mode: FailBefore, Err: unix.EINVAL})
	}
	e.arm(Failpoint{Step: step, Mode: FailCrash, Skip: skip, Times: 1})
	sum := sha256.Sum256(data)
	w, acc, err := e.s.Begin(e.req("c.bin", uint64(len(data))), &Shared{})
	if err != nil {
		return errors.Is(err, errCrash)
	}
	crashed := false
	half := len(data) / 2
	steps := []Job{{Kind: JobChunk, Data: data[acc.P:half]},
		{Kind: JobCheckpoint, Trigger: machine.TriggerTimer},
		{Kind: JobChunk, Data: data[half:]},
		{Kind: JobCheckpoint, Trigger: machine.TriggerByteThreshold},
		{Kind: JobVerify},
		{Kind: JobFinalize, SHA256: &sum}}
	for _, j := range steps {
		if r := w.Do(j); errors.Is(r.Err, errCrash) {
			crashed = true
			break
		}
	}
	close(w.Jobs())
	ex := <-w.Exited()
	return crashed || ex.Crashed
}

// converge restarts, recovers twice, and resumes until published. It checks
// idempotency and the final content.
func converge(t *testing.T, e *env, data []byte) {
	t.Helper()
	e.reopen()
	e.s.Recover()
	first := e.listing()
	e.s.Recover()
	if fmt.Sprint(e.listing()) != fmt.Sprint(first) {
		t.Fatalf("recovery is not idempotent:\n%v\n%v", names(first), names(e.listing()))
	}
	if e.exists("c.bin") {
		mustEqual(t, e.read("c.bin"), data)
		if e.exists("c.bin.xdccpart") || e.exists("c.bin.xdccmeta") {
			t.Fatalf("published but not cleaned: %v", names(e.listing()))
		}
		return
	}
	w, acc, err := e.s.Begin(e.req("c.bin", uint64(len(data))), &Shared{})
	if r := HeldOf(err); r != HeldNone {
		// Only creation before the first sidecar is durable may leave an
		// orphan (§7.9 "Creation").
		if r != HeldOrphan {
			t.Fatalf("held %v after recovery: %v", r, names(e.listing()))
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if acc.E > uint64(len(data)) {
		t.Fatalf("E %d", acc.E)
	}
	if err := feed(w, data, acc.P, 1777); err != nil {
		t.Fatal(err)
	}
	if r := w.Do(Job{Kind: JobFinalize}); r.Err != nil {
		t.Fatal(r.Err)
	}
	close(w.Jobs())
	<-w.Exited()
	mustEqual(t, e.read("c.bin"), data)
}

// TestCrashAtEveryStep is level L1: a process crash at every CP and F step,
// at each of its hits, then recovery and resume. The page cache survives a
// process crash, so this proves recovery logic and ordering, not power-loss
// durability.
func TestCrashAtEveryStep(t *testing.T) {
	data := content(20, 20_000)
	runs := 0
	for _, link := range []bool{false, true} {
		for s := Step(0); s < stepCount; s++ {
			if s == StepDiscard {
				continue
			}
			for skip := 0; ; skip++ {
				e := newEnv(t)
				e.write("unrelated.bin", []byte("keep me"))
				if !crashRun(e, data, s, skip, link) {
					break
				}
				runs++
				t.Run(fmt.Sprintf("link=%v/%v/%d", link, s, skip), func(t *testing.T) {
					converge(t, e, data)
					if string(e.read("unrelated.bin")) != "keep me" {
						t.Fatal("unrelated file changed")
					}
				})
			}
		}
	}
	if runs < 40 {
		t.Fatalf("only %d crash points fired", runs)
	}
}

// finalizing leaves a partial with a durable finalizing sidecar and no
// publication: a crash just before F2.
func finalizing(t *testing.T, e *env, data []byte) {
	t.Helper()
	e.arm(Failpoint{Step: StepF2Rename, Mode: FailCrash})
	e.arm(Failpoint{Step: StepF2Link, Mode: FailCrash})
	w, _, _ := e.begin(e.req("c.bin", uint64(len(data))))
	noErr(t, feed(w, data, 0, 1000))
	sum := sha256.Sum256(data)
	w.Do(Job{Kind: JobFinalize, SHA256: &sum})
	close(w.Jobs())
	<-w.Exited()
	e.reopen()
}

func TestRecoveryRows(t *testing.T) {
	data := content(21, 3000)
	dir := func(e *env, n string) string { return filepath.Join(e.dir, n) }
	one := func(t *testing.T, e *env) RecoveryEntry {
		t.Helper()
		rep := e.s.Recover()
		if len(rep.Entries) != 1 {
			t.Fatalf("%+v", rep)
		}
		return rep.Entries[0]
	}
	t.Run("1 republish", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		en := one(t, e)
		if en.Row != RowRepublish || !en.Published || en.Held != HeldNone || en.Err != nil {
			t.Fatalf("%+v", en)
		}
		mustEqual(t, e.read("c.bin"), data)
		if len(e.listing()) != 1 {
			t.Fatal(names(e.listing()))
		}
	})
	t.Run("1 digest mismatch holds", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		f, _ := os.OpenFile(dir(e, "c.bin.xdccpart"), os.O_WRONLY, 0)
		f.WriteAt([]byte{0}, 5)
		f.Close()
		if en := one(t, e); en.Held != HeldCorruptSidecar || e.exists("c.bin") {
			t.Fatalf("%+v", en)
		}
	})
	t.Run("2 published", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		os.Rename(dir(e, "c.bin.xdccpart"), dir(e, "c.bin"))
		if en := one(t, e); en.Row != RowPublished || !en.Published || en.CleanupPending {
			t.Fatalf("%+v", en)
		}
		if e.exists("c.bin.xdccmeta") {
			t.Fatal("sidecar kept")
		}
	})
	t.Run("3 two names", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		os.Link(dir(e, "c.bin.xdccpart"), dir(e, "c.bin"))
		if en := one(t, e); en.Row != RowTwoNames || !en.Published {
			t.Fatalf("%+v", en)
		}
		if e.exists("c.bin.xdccpart") || e.exists("c.bin.xdccmeta") {
			t.Fatal(names(e.listing()))
		}
		mustEqual(t, e.read("c.bin"), data)
	})
	t.Run("4 conflict", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		e.write("c.bin", []byte("someone else"))
		before := e.listing()
		if en := one(t, e); en.Row != RowConflict || en.Held != HeldFinalConflict {
			t.Fatalf("%+v", en)
		}
		if fmt.Sprint(e.listing()) != fmt.Sprint(before) {
			t.Fatal("changed files")
		}
		os.Remove(dir(e, "c.bin.xdccpart"))
		if en := one(t, e); en.Row != RowConflict {
			t.Fatalf("P gone: %+v", en)
		}
	})
	t.Run("5 both missing", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		os.Remove(dir(e, "c.bin.xdccpart"))
		if en := one(t, e); en.Row != RowBothMissing || en.Held != HeldPartialMissing || !e.exists("c.bin.xdccmeta") {
			t.Fatalf("%+v", en)
		}
	})
	t.Run("6 lookup failed", func(t *testing.T) {
		for _, s := range []Step{StepLookupFinal, StepLookupPartial} {
			e := newEnv(t)
			finalizing(t, e, data)
			e.arm(Failpoint{Step: s, Mode: FailBefore, Err: syscall.EIO})
			before := e.listing()
			if en := one(t, e); en.Row != RowUnknown || en.Held != HeldPublicationUnknown {
				t.Fatalf("%v: %+v", s, en)
			}
			if fmt.Sprint(e.listing()) != fmt.Sprint(before) {
				t.Fatal("changed files on a failed lookup")
			}
		}
	})
	t.Run("6 replaced partial", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		holdInode(t, e, "c.bin.xdccpart")
		os.Remove(dir(e, "c.bin.xdccpart"))
		e.write("c.bin.xdccpart", data)
		if en := one(t, e); en.Row != RowUnknown || e.exists("c.bin") {
			t.Fatalf("%+v", en)
		}
	})
	t.Run("6 unreadable sidecar", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		e.arm(Failpoint{Step: StepReadSidecar, Mode: FailBefore, Err: syscall.EIO})
		if en := one(t, e); en.Row != RowUnknown || en.Held != HeldPublicationUnknown {
			t.Fatalf("%+v", en)
		}
	})
	t.Run("7 cleanup blocked", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		os.Rename(dir(e, "c.bin.xdccpart"), dir(e, "c.bin"))
		e.arm(Failpoint{Step: StepLookupPartial, Mode: FailBefore, Err: syscall.EIO})
		if en := one(t, e); en.Row != RowCleanupBlocked || !en.Published || !en.CleanupPending || !e.exists("c.bin.xdccmeta") {
			t.Fatalf("%+v", en)
		}
		e.reopen()
		if en := one(t, e); en.Row != RowPublished || e.exists("c.bin.xdccmeta") {
			t.Fatalf("second pass %+v", en)
		}
	})
	t.Run("busy", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		f, _ := os.Open(dir(e, "c.bin.xdccpart"))
		defer f.Close()
		unix.Flock(int(f.Fd()), unix.LOCK_EX)
		if en := one(t, e); en.Held != HeldBusy || e.exists("c.bin") {
			t.Fatalf("%+v", en)
		}
	})
	t.Run("new request runs recovery", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		// Recovery published the file of this very request (F2): Begin
		// says so, and opens nothing, so the request is not downloaded
		// again under the name it now holds.
		_, _, err := e.s.Begin(e.req("c.bin", uint64(len(data))), &Shared{})
		if KindOf(err) != KindPublished {
			t.Fatalf("err %v, want published by recovery", err)
		}
		mustEqual(t, e.read("c.bin"), data)
		if e.exists("c.bin.xdccpart") {
			t.Fatal("a fresh partial was created")
		}
	})
	t.Run("new request for another pack runs recovery", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		req := e.req("c.bin", uint64(len(data)))
		req.Pack++
		// Another transfer's file: this request opens a fresh partial,
		// and its own publication meets the name as a conflict.
		w, _, err := e.s.Begin(req, &Shared{})
		if err != nil {
			t.Fatal(err)
		}
		close(w.Jobs())
		<-w.Exited()
		mustEqual(t, e.read("c.bin"), data)
	})
}

// TestRepeatedF2InRecovery: every probe result after row 1's repeated F2.
func TestRepeatedF2InRecovery(t *testing.T) {
	data := content(22, 2000)
	cases := []struct {
		name  string
		fps   []Failpoint
		setup func(e *env)
		check func(t *testing.T, e *env, en RecoveryEntry)
	}{
		{"same after an error that acted", []Failpoint{{Step: StepF2Rename, Mode: FailAfter, Err: syscall.EIO}}, nil,
			func(t *testing.T, e *env, en RecoveryEntry) {
				if en.Row != RowRepublish || !en.Published || e.exists("c.bin.xdccmeta") {
					t.Fatalf("%+v", en)
				}
			}},
		{"absent", []Failpoint{{Step: StepF2Rename, Mode: FailBefore, Err: syscall.EIO}}, nil,
			func(t *testing.T, e *env, en RecoveryEntry) {
				if en.Row != RowRepublish || en.Published || en.Held != HeldNone || !e.exists("c.bin.xdccmeta") || !e.exists("c.bin.xdccpart") {
					t.Fatalf("%+v", en)
				}
			}},
		{"indeterminate", []Failpoint{{Step: StepF2Rename, Mode: FailBefore, Err: syscall.EIO},
			{Step: StepLookupFinal, Mode: FailBefore, Err: syscall.EIO, Skip: 1}}, nil,
			func(t *testing.T, e *env, en RecoveryEntry) {
				if en.Row != RowUnknown || en.Held != HeldPublicationUnknown || !e.exists("c.bin.xdccmeta") {
					t.Fatalf("%+v", en)
				}
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			finalizing(t, e, data)
			for _, f := range c.fps {
				e.arm(f)
			}
			rep := e.s.Recover()
			if len(rep.Entries) != 1 {
				t.Fatalf("%+v", rep)
			}
			c.check(t, e, rep.Entries[0])
		})
	}
}

// TestF2Results: every F2 result in the worker, including an error after
// the operation acted.
func TestF2Results(t *testing.T) {
	data := content(23, 2000)
	run := func(t *testing.T, fps ...Failpoint) (*env, Result, *Shared, *Record) {
		e := newEnv(t)
		for _, f := range fps {
			e.arm(f)
		}
		handoff := make(chan *Record, 1)
		sh := &Shared{Handoff: handoff}
		w, _, err := e.s.Begin(e.req("f.bin", uint64(len(data))), sh)
		if err != nil {
			t.Fatal(err)
		}
		feed(w, data, 0, 500)
		r := w.Do(Job{Kind: JobFinalize})
		close(w.Jobs())
		<-w.Exited()
		var rec *Record
		select {
		case rec = <-handoff:
		default:
		}
		return e, r, sh, rec
	}
	t.Run("error after acting is Same", func(t *testing.T) {
		e, r, sh, _ := run(t, Failpoint{Step: StepF2Rename, Mode: FailAfter, Err: syscall.EIO})
		out, _ := sh.Outcome.Load()
		if r.Path != "f.bin" || out.Kind != machine.TerminalCompleted {
			t.Fatalf("%+v %+v", r, out)
		}
		mustEqual(t, e.read("f.bin"), data)
	})
	t.Run("EEXIST is probed", func(t *testing.T) {
		_, _, sh, _ := run(t, Failpoint{Step: StepF2Rename, Mode: FailBefore, Err: syscall.EEXIST})
		// Nothing is at N, so the probe says Absent: Failed(Storage), intent kept.
		if out, _ := sh.Outcome.Load(); out.Failure != machine.KindStorage || !out.IntentPersisted {
			t.Fatalf("%+v", out)
		}
	})
	t.Run("indeterminate hands off", func(t *testing.T) {
		e, r, sh, rec := run(t, Failpoint{Step: StepF2Rename, Mode: FailBefore, Err: syscall.EIO},
			Failpoint{Step: StepLookupFinal, Mode: FailBefore, Err: syscall.EIO, Times: 1})
		if _, ok := sh.Outcome.Load(); ok || rec == nil || sh.Ledger.Load() != machine.LedgerPublishUnknown || r.Err == nil {
			t.Fatalf("outcome committed or no record: %+v", r)
		}
		// The record holds the lock: a new request is Held(Busy).
		e.mustHold(e.req("f.bin", uint64(len(data))), HeldBusy)
		// A probe job finds the file still at P: Absent.
		if res, settled := rec.Probe(false); res != ProbeAbsent || !settled {
			t.Fatalf("probe %v", res)
		}
		if out, _ := sh.Outcome.Load(); out.Failure != machine.KindStorage || !out.IntentPersisted {
			t.Fatalf("%+v", out)
		}
	})
	t.Run("no reconciler closes the record", func(t *testing.T) {
		e := newEnv(t)
		e.arm(Failpoint{Step: StepF2Rename, Mode: FailBefore, Err: syscall.EIO})
		e.arm(Failpoint{Step: StepLookupFinal, Mode: FailBefore, Err: syscall.EIO, Times: 1})
		w, _, sh := e.begin(e.req("f.bin", uint64(len(data))))
		feed(w, data, 0, 500)
		w.Do(Job{Kind: JobFinalize})
		close(w.Jobs())
		<-w.Exited()
		if _, ok := sh.Outcome.Load(); ok {
			t.Fatal("committed")
		}
		e.reopen()
		if rep := e.s.Recover(); len(rep.Entries) != 1 || !rep.Entries[0].Published {
			t.Fatalf("startup recovery did not own it: %+v", rep)
		}
	})
}

// TestProbeResults: every probe result in a probe job, with lookups failed
// by failpoint, and each result's action.
func TestProbeResults(t *testing.T) {
	data := content(24, 1000)
	setup := func(t *testing.T) (*env, *Shared, *Record) {
		e := newEnv(t)
		e.arm(Failpoint{Step: StepF2Rename, Mode: FailBefore, Err: syscall.EIO})
		e.arm(Failpoint{Step: StepLookupFinal, Mode: FailBefore, Err: syscall.EIO, Times: 1})
		handoff := make(chan *Record, 1)
		sh := &Shared{Handoff: handoff}
		w, _, _ := e.s.Begin(e.req("p.bin", uint64(len(data))), sh)
		feed(w, data, 0, 100)
		w.Do(Job{Kind: JobFinalize})
		close(w.Jobs())
		<-w.Exited()
		return e, sh, <-handoff
	}
	dir := func(e *env, n string) string { return filepath.Join(e.dir, n) }
	t.Run("same", func(t *testing.T) {
		e, sh, rec := setup(t)
		os.Rename(dir(e, "p.bin.xdccpart"), dir(e, "p.bin"))
		if res, ok := rec.Probe(false); res != ProbeSame || !ok {
			t.Fatal(res)
		}
		out, _ := sh.Outcome.Load()
		if out.Kind != machine.TerminalCompleted || !out.CleanupPending || out.Publication != machine.PublicationNameUnconfirmed {
			t.Fatalf("%+v", out)
		}
		if !e.exists("p.bin.xdccmeta") {
			t.Fatal("probe job cleaned up")
		}
	})
	t.Run("different", func(t *testing.T) {
		e, sh, rec := setup(t)
		e.write("p.bin", []byte("other"))
		if res, _ := rec.Probe(false); res != ProbeDifferent {
			t.Fatal(res)
		}
		if out, _ := sh.Outcome.Load(); out.Failure != machine.KindFinalExists {
			t.Fatalf("%+v", out)
		}
		if string(e.read("p.bin")) != "other" {
			t.Fatal("changed N")
		}
	})
	t.Run("absent after panic", func(t *testing.T) {
		_, sh, rec := setup(t)
		rec.Probe(true)
		if out, _ := sh.Outcome.Load(); out.Failure != machine.KindInternal || !out.IntentPersisted {
			t.Fatalf("%+v", out)
		}
	})
	t.Run("indeterminate", func(t *testing.T) {
		for _, s := range []Step{StepLookupFinal, StepLookupPartial} {
			e, sh, rec := setup(t)
			e.arm(Failpoint{Step: s, Mode: FailBefore, Err: syscall.ESTALE})
			before := e.listing()
			if res, ok := rec.Probe(false); res != ProbeIndeterminate || ok {
				t.Fatal(res)
			}
			if _, ok := sh.Outcome.Load(); ok || fmt.Sprint(e.listing()) != fmt.Sprint(before) {
				t.Fatal("indeterminate committed or changed files")
			}
			rec.Close()
		}
	})
	t.Run("file at neither name", func(t *testing.T) {
		e, _, rec := setup(t)
		os.Rename(dir(e, "p.bin.xdccpart"), dir(e, "moved"))
		if res, ok := rec.Probe(false); res != ProbeIndeterminate || ok {
			t.Fatal(res)
		}
		rec.Close()
	})
}

// TestPostPublicationFailures: after F2 the transfer is Completed, with the
// problem reported on it.
func TestPostPublicationFailures(t *testing.T) {
	data := content(25, 1000)
	cases := []struct {
		fp      Failpoint
		link    bool
		pub     machine.Publication
		cleanup bool
		row     Row
	}{
		{Failpoint{Step: StepF3, Mode: FailBefore, Err: syscall.EIO}, false, machine.PublicationNameUnconfirmed, true, RowPublished},
		{Failpoint{Step: StepF3, Mode: FailBefore, Err: syscall.EINVAL}, false, machine.PublicationNameDurabilityUnknown, false, RowNone},
		{Failpoint{Step: StepF4Unlink, Mode: FailBefore, Err: syscall.EIO}, true, machine.PublicationDurable, true, RowTwoNames},
		{Failpoint{Step: StepF5Unlink, Mode: FailBefore, Err: syscall.EIO}, false, machine.PublicationDurable, true, RowPublished},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%v %v", c.fp.Step, c.fp.Err), func(t *testing.T) {
			e := newEnv(t)
			if c.link {
				e.arm(Failpoint{Step: StepF2Rename, Mode: FailBefore, Err: unix.EINVAL})
			}
			e.arm(c.fp)
			r, sh := e.download("pp.bin", data, Job{})
			out, _ := sh.Outcome.Load()
			if r.Err != nil || out.Kind != machine.TerminalCompleted || out.Publication != c.pub || out.CleanupPending != c.cleanup {
				t.Fatalf("%+v %+v", r, out)
			}
			e.reopen()
			rep := e.s.Recover()
			if c.row == RowNone {
				if len(rep.Entries) != 0 {
					t.Fatalf("%+v", rep)
				}
				return
			}
			if len(rep.Entries) != 1 || rep.Entries[0].Row != c.row || len(e.listing()) != 1 {
				t.Fatalf("%+v %v", rep, names(e.listing()))
			}
		})
	}
}

// TestSyncFailureThenEveryTrigger: after a failed sync the worker is
// poisoned, and no later checkpoint, of any trigger, records anything.
func TestSyncFailureThenEveryTrigger(t *testing.T) {
	for _, step := range []Step{StepCP2, StepCP4, StepCP6} {
		for tr := machine.TriggerTimer; tr <= machine.TriggerFinalize; tr++ {
			t.Run(fmt.Sprintf("%v/%v", step, tr), func(t *testing.T) {
				e := newEnv(t)
				data := content(26, 4000)
				w, _, sh := e.begin(e.req("s.bin", 4000))
				noErr(t, feed(w, data[:1000], 0, 500))
				if r := w.Do(Job{Kind: JobCheckpoint, Trigger: machine.TriggerTimer}); r.Err != nil || !r.Recorded {
					t.Fatalf("first checkpoint: %+v", r)
				}
				e.arm(Failpoint{Step: step, Mode: FailBefore, Err: syscall.EIO, Times: 1})
				w.feedRaw(data[1000:2000])
				r := w.Do(Job{Kind: JobCheckpoint, Trigger: machine.TriggerTimer})
				if KindOf(r.Err) != KindDurability || !w.poisoned {
					t.Fatalf("%+v", r)
				}
				w.feedRaw(data[2000:])
				if tr == machine.TriggerFinalize {
					if res := w.Do(Job{Kind: JobFinalize}); res.Claimed && res.Path != "" {
						t.Fatal("published after a failed sync")
					}
					if out, ok := sh.Outcome.Load(); ok && out.Kind == machine.TerminalCompleted {
						t.Fatal("completed after a failed sync")
					}
				} else if r := w.Do(Job{Kind: JobCheckpoint, Trigger: tr}); r.Recorded {
					t.Fatal("recorded after a failed sync")
				}
				close(w.Jobs())
				<-w.Exited()
				e.reopen()
				// The sidecar recorded D = 1000 before the failure, so it must
				// be readable; a zero value would pass the check below.
				sc, present, err := e.s.fs.readSidecar("s.bin.xdccmeta")
				if err != nil || !present {
					t.Fatalf("sidecar: present %v, err %v", present, err)
				}
				if sc.DurableOffset < 1000 {
					t.Fatalf("D %d lost the first checkpoint", sc.DurableOffset)
				}
				if sc.DurableOffset > 1000 && step == StepCP2 {
					t.Fatalf("D %d covers unsynced data", sc.DurableOffset)
				}
			})
		}
	}
}

// feedRaw bypasses the ended check, as the attempt's remaining queued bytes.
func (w *Worker) feedRaw(b []byte) { w.ended = false; w.chunk(b) }

// TestBlockedJob: a job blocked in the kernel keeps running after the task
// ends; closing the job channel and cancelling cannot stop it.
func TestBlockedJob(t *testing.T) {
	e := newEnv(t)
	release, entered := make(chan struct{}), make(chan struct{})
	e.arm(Failpoint{Step: StepCP2, Mode: FailBlock, Release: release, Entered: entered, Times: 1})
	w, _, sh := e.begin(e.req("bl.bin", 100))
	w.Jobs() <- Job{Kind: JobChunk, Data: content(27, 50)}
	w.Jobs() <- Job{Kind: JobCheckpoint, Trigger: machine.TriggerTimer}
	<-entered
	close(w.Jobs()) // the transfer task ends
	sh.Gate.Cancel(false, false)
	select {
	case <-w.Exited():
		t.Fatal("worker exited during a blocked job")
	case <-time.After(100 * time.Millisecond):
	}
	e.mustHold(e.req("bl.bin", 100), HeldBusy) // still holds the lock
	close(release)
	select {
	case ex := <-w.Exited():
		if ex.Crashed || ex.Panicked {
			t.Fatal(ex)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not exit")
	}
	e.reopen()
	sc, _, _ := e.s.fs.readSidecar("bl.bin.xdccmeta")
	if sc.DurableOffset != 50 {
		t.Fatalf("D %d: the blocked checkpoint did not finish", sc.DurableOffset)
	}
}

// TestCheckpointEligibility is A25: every trigger at every §7.9 eligibility
// point; across 10,000 randomised runs D never decreases and never covers
// unverified bytes.
func TestCheckpointEligibility(t *testing.T) {
	e := newEnv(t)
	// A25 is about rule CE, not the disk: skip the sync system calls (a
	// FailBefore failpoint with a nil error), which dominate on real disks.
	for _, st := range []Step{StepCP2, StepCP4, StepCP6} {
		e.arm(Failpoint{Step: st, Mode: FailBefore})
	}
	const size = 600
	data := content(28, size)
	r := e.req("ce.bin", size)
	r.Overlap = 64
	runs := 10_000
	if testing.Short() {
		runs = 1000
	}
	rng := rand.New(rand.NewPCG(28, 28))
	for i := range runs {
		w, acc, err := e.s.Begin(r, &Shared{})
		if err != nil {
			t.Fatal(err)
		}
		d := acc.D
		pos := acc.P
		for pos < size && rng.IntN(8) != 0 {
			n := uint64(1 + rng.IntN(90))
			n = min(n, size-pos)
			if res := w.Do(Job{Kind: JobChunk, Data: data[pos : pos+n]}); res.Err != nil {
				t.Fatal(res.Err)
			}
			pos += n
			tr := machine.Trigger(rng.IntN(4))
			res := w.Do(Job{Kind: JobCheckpoint, Trigger: tr})
			if res.Err != nil {
				t.Fatal(res.Err)
			}
			a := res.Accounting
			if res.Durable < d {
				t.Fatalf("run %d: D decreased %d -> %d", i, d, res.Durable)
			}
			if res.Recorded && (a.V < a.Vt || res.Durable > a.A()) {
				t.Fatalf("run %d: D %d covers unverified bytes (%+v)", i, res.Durable, a)
			}
			d = res.Durable
		}
		close(w.Jobs())
		<-w.Exited()
		if i%97 == 96 { // start over now and then
			os.Remove(filepath.Join(e.dir, "ce.bin.xdccpart"))
			os.Remove(filepath.Join(e.dir, "ce.bin.xdccmeta"))
		}
	}
}
