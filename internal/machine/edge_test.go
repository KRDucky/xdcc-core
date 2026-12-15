// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import (
	"math/rand/v2"
	"testing"
)

// receivingWorld is a world in Receiving after a resume from D = 400.
func receivingWorld(t *testing.T) *world {
	t.Helper()
	w := reach(t, "receiving")
	if w.s.acct.A() != 400 || w.s.acct.D != 400 {
		t.Fatalf("receiving at A %d D %d", w.s.acct.A(), w.s.acct.D)
	}
	return w
}

// TestCheckpointReportChecked: D moves only forward, to a validated position
// (AC-6, AC-7). The worker is trusted, but a report that breaks these is a
// bug and fails the transfer rather than moving D.
func TestCheckpointReportChecked(t *testing.T) {
	for _, c := range []struct {
		name string
		pos  uint64
	}{
		{"T == D", 400}, {"T < D", 300}, {"T > A", 411}, {"T > Z", 2000},
	} {
		w := receivingWorld(t)
		w.bytesIn(w.src[400:410])
		w.runJob()
		next, _ := Step(w.s, Input{Kind: InCheckpointDone, Checkpoint: CheckpointRecorded, Position: c.pos}, w.now, &w.p)
		o, _ := next.Outcome()
		if o.Failure != KindInternal || next.acct.D != 400 {
			t.Errorf("%s: %v %v D %d", c.name, next.kind, o.Failure, next.acct.D)
		}
	}
	w := receivingWorld(t)
	w.bytesIn(w.src[400:410])
	w.runJob()
	w.step(Input{Kind: InCheckpointDone, Checkpoint: CheckpointRecorded, Position: 410})
	if w.s.kind != StateReceiving || w.s.acct.D != 410 {
		t.Fatalf("valid record: %v D %d", w.s.kind, w.s.acct.D)
	}
}

// TestNoStallAfterEOF: once every byte is read, a slow worker is not a
// stalled sender.
func TestNoStallAfterEOF(t *testing.T) {
	w := receivingWorld(t)
	w.bytesIn(w.src[400:1000])
	gen := w.timers[TimerStall].gen
	w.step(Input{Kind: InPeerClosed})
	w.step(Input{Kind: InTimer, Timer: TimerStall, Gen: gen})
	if w.s.kind != StateReceiving {
		t.Fatalf("stall after EOF: %v", w.s.kind)
	}
	for len(w.jobs) > 0 {
		w.runJob()
	}
	if w.s.kind != StateVerifying {
		t.Fatalf("after the worker caught up: %v", w.s.kind)
	}
}

// TestSidecarSizeChanged: a resumed attempt refuses an offer whose size
// differs from the sidecar's; the partial is never touched.
func TestSidecarSizeChanged(t *testing.T) {
	w := newWorld(t, rand.New(rand.NewPCG(31, 32)), 1000, 64)
	w.start(1)
	w.step(Input{Kind: InPreflight, OK: true, L: 0, D: 0, SidecarSize: 999, HasSidecarSize: true})
	w.step(Input{Kind: InRequestSent})
	w.step(Input{Kind: InOffer, Offer: w.offer, FromBot: true})
	o, _ := w.s.Outcome()
	if o.Failure != KindSizeChanged || o.Retry != RetryNever {
		t.Fatalf("outcome %+v", o)
	}
}

// TestQueuedNoticeRepeated: a repeated queue notice does not restart the
// queue timer, so a bot cannot hold a transfer forever with notices.
func TestQueuedNoticeRepeated(t *testing.T) {
	w := reach(t, "queued")
	gen := w.timers[TimerQueue].gen
	acts := w.step(Input{Kind: InNotice, Hint: HintQueued})
	if len(acts) != 0 || w.timers[TimerQueue].gen != gen {
		t.Fatalf("queue notice in Queued acted: %+v", acts)
	}
	if !w.fire(TimerQueue) || w.s.kind != StateFailed {
		t.Fatalf("queue timer: %v", w.s.kind)
	}
}

// TestOneByteOverlap: Vt = 1 still verifies the overlap before writing.
func TestOneByteOverlap(t *testing.T) {
	w := newWorld(t, rand.New(rand.NewPCG(41, 42)), 100, 1)
	w.disk = append([]byte(nil), w.src[:50]...)
	w.disk[49] ^= 1
	w.D = 50
	w.start(0)
	for w.s.kind != StateVerifyingOverlap {
		w.honest(w.z())
		if w.s.kind.Terminal() || w.s.kind == StateReceiving {
			t.Fatalf("reached %v", w.s.kind)
		}
	}
	w.bytesIn(w.src[49:60])
	w.runJob()
	if o, _ := w.s.Outcome(); o.Failure != KindResumeMismatch {
		t.Fatalf("one-byte overlap mismatch: %v %+v", w.s.kind, o)
	}
}

// TestShutdownOwners pins INV-21's owner for every stage at the deadline.
func TestShutdownOwners(t *testing.T) {
	want := map[LedgerStage][2]ShutdownAction{ // worker alive, worker gone
		LedgerClaimed:         {ShutdownUnresolvedWorker, ShutdownUnresolvedWorker},
		LedgerIntentDurable:   {ShutdownUnresolvedWorker, ShutdownUnresolvedWorker},
		LedgerPublishInFlight: {ShutdownUnresolvedWorker, ShutdownUnresolvedNextStartup},
		LedgerPublishUnknown:  {ShutdownUnresolvedWorker, ShutdownUnresolvedNextStartup},
		LedgerPublished:       {ShutdownCommitCompleted, ShutdownCommitCompleted},
		LedgerCleaned:         {ShutdownCommitCompleted, ShutdownCommitCompleted},
	}
	for stage, w := range want {
		for i, gone := range []bool{false, true} {
			if a, _ := AtShutdownDeadline(stage, gone); a != w[i] {
				t.Errorf("%v gone %v: %v, want %v", stage, gone, a, w[i])
			}
		}
	}
}

// TestOverrunBoundary: exactly Z - P bytes are accepted; one more is refused
// before any accounting, with nothing handed to the worker (AC-3).
func TestOverrunBoundary(t *testing.T) {
	w := receivingWorld(t)
	w.bytesIn(w.src[400:999])
	acts := func() []Action {
		w.pending = []byte{w.src[999], 0}
		return w.step(Input{Kind: InBytes, N: 2})
	}()
	o, _ := w.s.Outcome()
	if o.Failure != KindOverrun || o.Retry != RetryNever {
		t.Fatalf("one byte over: %v %+v", w.s.kind, o)
	}
	for _, a := range acts {
		if a.Kind == ActProcessChunk || a.Kind == ActSendAck {
			t.Fatalf("overrun bytes reached the worker: %+v", a)
		}
	}
	w = receivingWorld(t)
	w.bytesIn(w.src[400:1000])
	if w.s.kind != StateReceiving || w.s.InFlight() != 600 {
		t.Fatalf("exactly Z: %v in flight %d", w.s.kind, w.s.InFlight())
	}
}

// TestSyncFailurePoisons: a failed checkpoint sync sets the sticky poison
// flag and fails the transfer, class Never.
func TestSyncFailurePoisons(t *testing.T) {
	w := receivingWorld(t)
	w.step(Input{Kind: InCheckpointDone, Checkpoint: CheckpointSyncFailed})
	o, _ := w.s.Outcome()
	if !w.s.Poisoned() || o.Failure != KindDurabilityFailed || o.Retry != RetryNever {
		t.Fatalf("after sync failure: poisoned %v %+v", w.s.Poisoned(), o)
	}
}
