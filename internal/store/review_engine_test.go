// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KRDucky/xdcc-core/internal/machine"
)

// F1: an F0 failure is the job's error, not a lost gate. The worker does
// not claim the gate, and the transfer is not reported Cancelled.
func TestF0FailureIsNotGateLost(t *testing.T) {
	e := newEnv(t)
	data := content(31, 2000)
	e.arm(Failpoint{Step: StepF0, Mode: FailBefore, Err: unix.EIO})
	w, _, sh := e.begin(e.req("c.bin", uint64(len(data))))
	noErr(t, feed(w, data, 0, 1000))
	r := w.Do(Job{Kind: JobFinalize, Final: "c.bin"})
	close(w.Jobs())
	<-w.Exited()
	if r.Claimed || r.GateLost || r.Err == nil {
		t.Fatalf("claimed %v, gate lost %v, err %v", r.Claimed, r.GateLost, r.Err)
	}
	if KindOf(r.Err) != KindDurability || !errors.Is(r.Err, unix.EIO) {
		t.Fatalf("err %v", r.Err)
	}
	if g := sh.Gate.Load(); g != machine.GateOpen {
		t.Fatalf("gate %v", g)
	}
}

// F3: recovery row 1 gives the file the final mode before it publishes it.
// A failed F1 or F2 gave the partial its private mode back, and the file
// was published with it.
func TestRecoveryRepublishSetsFinalMode(t *testing.T) {
	e := newEnv(t)
	data := content(33, 3000)
	finalizing(t, e, data)
	part := filepath.Join(e.dir, "c.bin.xdccpart")
	if err := os.Chmod(part, partialMode); err != nil {
		t.Fatal(err)
	}
	rep := e.s.Recover()
	if len(rep.Entries) != 1 || !rep.Entries[0].Published {
		t.Fatalf("%+v", rep)
	}
	info, err := os.Stat(filepath.Join(e.dir, "c.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != DefaultMode {
		t.Fatalf("published with mode %v, want %v", info.Mode().Perm(), DefaultMode)
	}
}

// F12: a partial longer than the recorded size is reported as such.
func TestRecoveryLongerPartialHeldLonger(t *testing.T) {
	e := newEnv(t)
	data := content(34, 3000)
	finalizing(t, e, data)
	f, err := os.OpenFile(filepath.Join(e.dir, "c.bin.xdccpart"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("more"))
	f.Close()
	rep := e.s.Recover()
	if len(rep.Entries) != 1 || rep.Entries[0].Held != HeldLongerThanSize || rep.Entries[0].Published {
		t.Fatalf("%+v", rep)
	}
}

// F4: a FIFO planted at a sidecar's name blocks no read of it. Before, the
// open waited for a writer that never came, and every Partials, Inspect and
// recovery pass hung.
func TestSidecarFIFODoesNotHang(t *testing.T) {
	e := newEnv(t)
	if err := unix.Mkfifo(filepath.Join(e.dir, "c.bin.xdccmeta"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan Partial, 1)
	go func() {
		p, _ := e.s.Inspect(safe(t, "c.bin"))
		done <- p
	}()
	select {
	case p := <-done:
		if p.Held == HeldNone {
			t.Fatalf("a FIFO sidecar not held: %+v", p)
		}
	case <-time.After(10 * time.Second):
		// Unblock the reader before failing, so the test can end.
		if f, err := os.OpenFile(filepath.Join(e.dir, "c.bin.xdccmeta"), os.O_WRONLY|unix.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		t.Fatal("reading a FIFO sidecar hung")
	}
}

// F6: the sidecar that decides a resume is read under the partial's lock.
// A finalisation recorded after the request's recovery pass looked, and
// before the lock, is seen: the request is held, publication unknown, and
// does not overwrite the intent.
func TestOpenReadsSidecarUnderLock(t *testing.T) {
	data := content(35, 3000)
	// A finalizing sidecar for the same name, from another directory.
	other := newEnv(t)
	finalizing(t, other, data)
	intent, err := os.ReadFile(filepath.Join(other.dir, "c.bin.xdccmeta"))
	if err != nil {
		t.Fatal(err)
	}

	e := newEnv(t)
	w, _, _ := e.begin(e.req("c.bin", uint64(len(data))))
	noErr(t, feed(w, data[:1500], 0, 500))
	close(w.Jobs())
	<-w.Exited()
	release, entered := make(chan struct{}), make(chan struct{})
	e.arm(Failpoint{Step: StepOpen, Mode: FailBlock, Release: release, Entered: entered, Times: 1})
	w2, err := e.s.Start(&Shared{})
	if err != nil {
		t.Fatal(err)
	}
	reply := make(chan Result, 1)
	w2.Jobs() <- Job{Kind: JobOpen, Request: e.req("c.bin", uint64(len(data))), Reply: reply}
	<-entered
	if err := os.WriteFile(filepath.Join(e.dir, "c.bin.xdccmeta"), intent, 0o600); err != nil {
		t.Fatal(err)
	}
	close(release)
	r := <-reply
	close(w2.Jobs())
	<-w2.Exited()
	if KindOf(r.Err) != KindHeld {
		t.Fatalf("open: %v", r.Err)
	}
	got, err := os.ReadFile(filepath.Join(e.dir, "c.bin.xdccmeta"))
	if err != nil || string(got) != string(intent) {
		t.Fatal("the finalisation intent was overwritten")
	}
}

// F2: Inspect only reads; the worker's JobInspect runs the new-request
// recovery pass, reports its entry, and says whether it published this
// request's file.
func TestJobInspectRecovers(t *testing.T) {
	data := content(36, 3000)
	for _, c := range []struct {
		name string
		pack uint32
		ours bool
	}{{"ours", 5, true}, {"another pack's", 6, false}} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			finalizing(t, e, data)
			req := e.req("c.bin", uint64(len(data)))
			req.Pack = c.pack
			w, err := e.s.Start(&Shared{})
			if err != nil {
				t.Fatal(err)
			}
			r := w.Do(Job{Kind: JobInspect, Request: req})
			close(w.Jobs())
			<-w.Exited()
			if r.Recovery == nil || !r.Recovery.Published || r.Published != c.ours {
				t.Fatalf("recovery %+v, published %v", r.Recovery, r.Published)
			}
			if c.ours && (r.Path != "c.bin" || r.Length != uint64(len(data))) {
				t.Fatalf("path %q length %d", r.Path, r.Length)
			}
			mustEqual(t, e.read("c.bin"), data)
		})
	}
}

// F9: a discard by name deletes only this transfer's partial, under its
// lock, and never publishes.
func TestDiscardByName(t *testing.T) {
	data := content(37, 3000)
	t.Run("ours", func(t *testing.T) {
		e := newEnv(t)
		w, _, _ := e.begin(e.req("c.bin", uint64(len(data))))
		noErr(t, feed(w, data[:1500], 0, 500))
		close(w.Jobs())
		<-w.Exited()
		existed, err := e.s.discardName(e.req("c.bin", uint64(len(data))))
		if err != nil || !existed || e.exists("c.bin.xdccpart") || e.exists("c.bin.xdccmeta") {
			t.Fatalf("existed %v err %v, files %v %v", existed, err, e.exists("c.bin.xdccpart"), e.exists("c.bin.xdccmeta"))
		}
	})
	t.Run("another pack's", func(t *testing.T) {
		e := newEnv(t)
		w, _, _ := e.begin(e.req("c.bin", uint64(len(data))))
		noErr(t, feed(w, data[:1500], 0, 500))
		close(w.Jobs())
		<-w.Exited()
		req := e.req("c.bin", uint64(len(data)))
		req.Pack = 6
		if _, err := e.s.discardName(req); KindOf(err) != KindHeld || !e.exists("c.bin.xdccpart") {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("finalizing", func(t *testing.T) {
		e := newEnv(t)
		finalizing(t, e, data)
		if _, err := e.s.discardName(e.req("c.bin", uint64(len(data)))); KindOf(err) != KindHeld {
			t.Fatalf("err %v", err)
		}
		if e.exists("c.bin") || !e.exists("c.bin.xdccpart") {
			t.Fatal("a discard published or deleted a finalizing partial")
		}
	})
}

// R8: a recovery job stops at its next stop check once shutdown begins,
// and publishes nothing after it.
func TestRecoverNameStops(t *testing.T) {
	e := newEnv(t)
	data := content(38, 3000)
	finalizing(t, e, data)
	en, ok := e.s.RecoverName("c.bin", func() bool { return true })
	if !ok || !errors.Is(en.Err, errRecoveryStopped) || en.Published {
		t.Fatalf("%v %+v", ok, en)
	}
	if e.exists("c.bin") {
		t.Fatal("published after the stop")
	}
	if en, ok := e.s.RecoverName("c.bin", nil); !ok || !en.Published {
		t.Fatalf("%v %+v", ok, en)
	}
	mustEqual(t, e.read("c.bin"), data)
}

// F7, R9: a store closed while a worker runs keeps its directory until the
// worker exits, and refuses new work at once.
func TestClosedStoreRefusesNewWork(t *testing.T) {
	e := newEnv(t)
	data := content(39, 2000)
	w, _, _ := e.begin(e.req("c.bin", uint64(len(data))))
	e.s.Close()
	noErr(t, feed(w, data, 0, 1000))
	sum := sha256.Sum256(data)
	if r := w.Do(Job{Kind: JobFinalize, Final: "c.bin", SHA256: &sum}); !r.Claimed || r.Err != nil {
		t.Fatalf("finalize after Close: %+v", r)
	}
	close(w.Jobs())
	<-w.Exited()
	if _, err := e.s.Start(&Shared{}); err == nil {
		t.Fatal("a worker started on a closed store")
	}
	if _, err := e.s.Partials(); err == nil {
		t.Fatal("Partials on a closed store")
	}
}
