// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// TestGateOnce: INV-15, the gate leaves Open at most once, even when cancel
// and claim race.
func TestGateOnce(t *testing.T) {
	for range 2000 {
		var g Gate
		var wg sync.WaitGroup
		var wins [3]int32
		var mu sync.Mutex
		for i := range 3 {
			wg.Go(func() {
				var ok bool
				switch i {
				case 0:
					_, ok = g.Close(false)
				case 1:
					_, ok = g.Close(true)
				default:
					_, ok = g.Claim()
				}
				if ok {
					mu.Lock()
					wins[i]++
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		if n := wins[0] + wins[1] + wins[2]; n != 1 {
			t.Fatalf("%d transitions out of Open", n)
		}
		v := g.Load()
		if _, ok := g.Close(false); ok || g.Load() != v {
			t.Fatal("gate changed after leaving Open")
		}
		if _, ok := g.Claim(); ok || g.Load() != v {
			t.Fatal("gate changed after leaving Open")
		}
	}
}

func TestCancelDisposition(t *testing.T) {
	var g Gate
	if d := g.Cancel(true, true); d != CancelAlreadyFinished || g.Load() != GateOpen {
		t.Fatalf("committed: %v %v", d, g.Load())
	}
	if d := g.Cancel(true, false); d != CancelAccepted || g.Load() != GateClosedDiscard {
		t.Fatalf("open: %v %v", d, g.Load())
	}
	if d := g.Cancel(false, false); d != CancelAccepted || g.Load() != GateClosedDiscard {
		t.Fatalf("closed again: %v %v", d, g.Load())
	}
	var c Gate
	c.Claim()
	if d := c.Cancel(false, false); d != CancelTooLate || c.Load() != GateClaimed {
		t.Fatalf("claimed: %v %v", d, c.Load())
	}
}

func TestLedgerOrder(t *testing.T) {
	path := []LedgerStage{LedgerClaimed, LedgerIntentDurable, LedgerPublishInFlight, LedgerPublishUnknown, LedgerPublished, LedgerCleaned}
	var l Ledger
	for _, s := range path {
		if !l.Advance(s) {
			t.Fatalf("refused %v from %v", s, l.Load())
		}
	}
	for s := range ledgerCount + 1 {
		if l.Advance(s) {
			t.Fatalf("moved from Cleaned to %v", s)
		}
	}
	// The only moves are the §6 order, plus PublishInFlight back to
	// IntentDurable when a probe found another file and a new name is chosen.
	allowed := map[[2]LedgerStage]bool{
		{LedgerNone, LedgerClaimed}:                   true,
		{LedgerClaimed, LedgerIntentDurable}:          true,
		{LedgerIntentDurable, LedgerPublishInFlight}:  true,
		{LedgerPublishInFlight, LedgerPublished}:      true,
		{LedgerPublishInFlight, LedgerPublishUnknown}: true,
		{LedgerPublishInFlight, LedgerIntentDurable}:  true,
		{LedgerPublishUnknown, LedgerPublished}:       true,
		{LedgerPublished, LedgerCleaned}:              true,
	}
	for from := range ledgerCount + 1 {
		for to := range ledgerCount + 1 {
			if got := ledgerAllowed(from, to); got != allowed[[2]LedgerStage{from, to}] {
				t.Errorf("%v -> %v allowed %v", from, to, got)
			}
		}
	}
}

func TestOutcomeCellOnce(t *testing.T) {
	var c OutcomeCell
	if c.Commit(Outcome{}) {
		t.Fatal("committed TerminalNone")
	}
	var wg sync.WaitGroup
	var wins sync.Map
	for i := range 8 {
		wg.Go(func() {
			if c.Commit(Outcome{Kind: TerminalFailed, Failure: ErrorKind(i)}) {
				wins.Store(i, true)
			}
		})
	}
	wg.Wait()
	n := 0
	wins.Range(func(any, any) bool { n++; return true })
	o, ok := c.Load()
	if n != 1 || !ok || o.Kind != TerminalFailed {
		t.Fatalf("%d winners, %+v", n, o)
	}
}

// TestSupervisorTables covers the §6 decisions after a task or worker exits
// and at the shutdown deadline.
func TestSupervisorTables(t *testing.T) {
	var open Gate
	if a := AfterTaskExit(&open, false); a != TaskExitCommitCancelled || open.Load() != GateClosed {
		t.Fatalf("open gate: %v", a)
	}
	var panicked Gate
	if a := AfterTaskExit(&panicked, true); a != TaskExitCommitInternal {
		t.Fatalf("panic: %v", a)
	}
	var claimed Gate
	claimed.Claim()
	if a := AfterTaskExit(&claimed, true); a != TaskExitWaitWorker || claimed.Load() != GateClaimed {
		t.Fatalf("claimed: %v", a)
	}

	for _, c := range []struct {
		stage  LedgerStage
		action WorkerExitAction
		intent bool
	}{
		{LedgerNone, WorkerExitNothing, false},
		{LedgerClaimed, WorkerExitCommitInternal, false},
		{LedgerIntentDurable, WorkerExitCommitInternal, true},
		{LedgerPublishInFlight, WorkerExitHandOver, false},
		{LedgerPublishUnknown, WorkerExitNothing, false},
		{LedgerPublished, WorkerExitCommitCompleted, false},
		{LedgerCleaned, WorkerExitCommitCompleted, false},
	} {
		a, o := AfterWorkerExit(c.stage)
		if a != c.action || o.IntentPersisted != c.intent {
			t.Errorf("%v: %v %+v", c.stage, a, o)
		}
		if a == WorkerExitCommitCompleted && (o.Publication != PublicationNameUnconfirmed || !o.CleanupPending) {
			t.Errorf("%v: completion claims too much: %+v", c.stage, o)
		}
	}

	// INV-21: a claimed transfer always has an owner, and nothing below
	// Published commits at the deadline.
	for s := LedgerClaimed; s < ledgerCount; s++ {
		for _, gone := range []bool{false, true} {
			a, o := AtShutdownDeadline(s, gone)
			published := s == LedgerPublished || s == LedgerCleaned
			if published != (a == ShutdownCommitCompleted) || (o.Kind != TerminalNone) != published {
				t.Errorf("%v gone %v: %v %+v", s, gone, a, o)
			}
		}
	}
}

func TestProbe(t *testing.T) {
	for n := range lookupCount {
		for p := range lookupCount {
			got := Probe(n, p)
			want := ProbeIndeterminate
			switch {
			case n == LookupSame:
				want = ProbeSame
			case n == LookupAbsent && p == LookupSame:
				want = ProbeAbsent
			case n == LookupDifferent && p == LookupSame:
				want = ProbeDifferent
			}
			if got != want {
				t.Errorf("final %v partial %v: %v", n, p, got)
			}
		}
	}
	if _, ok := ProbeCommit(ProbeIndeterminate, false); ok {
		t.Error("INV-20: Indeterminate commits")
	}
	if o, _ := ProbeCommit(ProbeAbsent, true); o.Failure != KindInternal || !o.IntentPersisted {
		t.Errorf("absent after panic: %+v", o)
	}
	if o, _ := ProbeCommit(ProbeDifferent, false); o.Failure != KindFinalExists {
		t.Errorf("different: %+v", o)
	}
}

func TestRetrySchedule(t *testing.T) {
	p := DefaultRetryPolicy()
	const top = ^uint32(0)
	var s RetryState
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}
	for i, w := range want {
		var d time.Duration
		var ok bool
		s, d, ok = p.NextRetry(s, KindEarlyEOF, 0, top)
		if !ok || d > w || d < w-w/1000 {
			t.Fatalf("retry %d: %v %v, want about %v", i, d, ok, w)
		}
	}
	if _, _, ok := p.NextRetry(s, KindEarlyEOF, 0, top); ok {
		t.Fatal("a sixth attempt")
	}
	// Progress of 1 MiB of new bytes resets the count; overlap does not count.
	if s2, _, ok := p.NextRetry(s, KindEarlyEOF, 1<<20, 0); !ok || s2.Failures != 1 {
		t.Fatalf("progress reset: %+v %v", s2, ok)
	}
	if _, _, ok := p.NextRetry(RetryState{}, KindHashMismatch, 0, 0); ok {
		t.Fatal("retried a Never failure")
	}
	if _, d, ok := p.NextRetry(RetryState{}, KindQueueFull, 0, top); !ok || d < 9*time.Minute {
		t.Fatalf("queue full: %v %v", d, ok)
	}
	// The cap holds for any count, and huge settings do not overflow.
	big := RetryPolicy{Base: time.Duration(1 << 62), Cap: time.Duration(1<<63 - 1), MaxAttempts: 100}
	for f := range uint32(100) {
		if _, d, _ := big.NextRetry(RetryState{Failures: f}, KindEarlyEOF, 0, top); d < 0 {
			t.Fatalf("overflow at %d: %v", f, d)
		}
	}
	if _, d, _ := p.NextRetry(RetryState{Failures: 4}, KindStalled, 0, 0); d != 0 {
		t.Fatalf("zero jitter gives %v", d)
	}
}

// TestClassify pins the §7.8 classes.
func TestClassify(t *testing.T) {
	resumable := []ErrorKind{KindEarlyEOF, KindStalled, KindConnectFailed, KindListenTimeout, KindListenFailed, KindLinkLost,
		KindClosingConnection, KindOfferTimeout, KindAlreadyRequested, KindLinkStalled, KindMailboxOverflow, KindAcceptTimeout, KindTooSlow}
	delay := []ErrorKind{KindQueueFull, KindQueueTimeout, KindQueueRemoved}
	want := map[ErrorKind]RetryClass{}
	for _, k := range resumable {
		want[k] = RetryResumable
	}
	for _, k := range delay {
		want[k] = RetryAfterDelay
	}
	for k := range kindCount {
		if got := Classify(k); got != want[k] {
			t.Errorf("%v: %v, want %v", k, got, want[k])
		}
	}
}

// TestNames: every enum value has a distinct name and out-of-range values
// say so.
func TestNames(t *testing.T) {
	check := func(what string, n int, name func(int) string) {
		t.Helper()
		seen := map[string]bool{}
		for i := range n {
			s := name(i)
			if s == "" || seen[s] || strings.HasPrefix(s, "unknown") {
				t.Errorf("%s %d: %q", what, i, s)
			}
			seen[s] = true
		}
		if s := name(n); !strings.HasPrefix(s, "unknown") {
			t.Errorf("%s out of range: %q", what, s)
		}
	}
	check("kind", int(kindCount), func(i int) string { return ErrorKind(i).String() })
	check("retry", int(retryCount), func(i int) string { return RetryClass(i).String() })
	check("terminal", int(terminalCount), func(i int) string { return TerminalKind(i).String() })
	check("integrity", int(integrityCount), func(i int) string { return IntegrityLevel(i).String() })
	check("publication", int(publicationCount), func(i int) string { return Publication(i).String() })
	check("trigger", int(triggerCount), func(i int) string { return Trigger(i).String() })
	check("gate", int(gateCount), func(i int) string { return GateValue(i).String() })
	check("cancel", int(cancelCount), func(i int) string { return CancelDisposition(i).String() })
	check("ledger", int(ledgerCount), func(i int) string { return LedgerStage(i).String() })
	check("task exit", int(taskExitCount), func(i int) string { return TaskExitAction(i).String() })
	check("worker exit", int(workerExitCount), func(i int) string { return WorkerExitAction(i).String() })
	check("shutdown", int(shutdownCount), func(i int) string { return ShutdownAction(i).String() })
	check("probe", int(probeCount), func(i int) string { return ProbeResult(i).String() })
	check("lookup", int(lookupCount), func(i int) string { return Lookup(i).String() })
	check("state", int(stateCount), func(i int) string { return StateKind(i).String() })
	check("hint", int(hintCount), func(i int) string { return NoticeHint(i).String() })
	check("timer", int(timerCount), func(i int) string { return TimerKind(i).String() })
	check("chunk", int(chunkCount), func(i int) string { return ChunkOutcome(i).String() })
	check("checkpoint", int(checkpointCount), func(i int) string { return CheckpointOutcome(i).String() })
	check("digest", int(digestCount), func(i int) string { return DigestOutcome(i).String() })
	check("finalize", int(finalizeCount), func(i int) string { return FinalizeOutcome(i).String() })
	check("input", int(inputCount), func(i int) string { return InputKind(i).String() })
	check("action", int(actionCount), func(i int) string { return ActionKind(i).String() })
}
