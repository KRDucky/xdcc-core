// SPDX-License-Identifier: GPL-3.0-or-later

package machine

// checkStep asserts the invariants of ARCHITECTURE.md §7.6.1 and the
// forbidden transitions of §7.3 that one step can show. fileLen is the
// partial's length after the step's input was produced; it is used for AC-5.
//
// INV-8, INV-9 (checked in the world's record), INV-13, INV-18, INV-22 and
// INV-23 concern the runtime and the store, which arrive in M4 to M6; the
// pure machine has no files, goroutines or observers to break them with.
func checkStep(t fataler, prev, next State, in Input, acts []Action, fileLen uint64, digestRequired bool) {
	t.Helper()
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("%v --%v--> %v: "+format, append([]any{prev.kind, in.Kind, next.kind}, args...)...)
	}

	// INV-12: terminal states have no outgoing transitions and no actions.
	if prev.kind.Terminal() {
		want := prev
		want.ignored++
		if next != want || len(acts) != 0 {
			fail("terminal state changed or acted: %v", acts)
		}
		return
	}

	// INV-6: an outcome is committed exactly when the state becomes
	// terminal, and it is the state's outcome.
	commits := 0
	for _, a := range acts {
		if a.Kind == ActCommit {
			commits++
			if a.Outcome != next.outcome {
				fail("committed %+v, state holds %+v", a.Outcome, next.outcome)
			}
		}
	}
	if want := b2i(next.kind.Terminal()); commits != want {
		fail("INV-6: %d commits", commits)
	}
	if next.kind.Terminal() {
		o := next.outcome
		wantKind := map[StateKind]TerminalKind{StateCompleted: TerminalCompleted, StateFailed: TerminalFailed, StateCancelled: TerminalCancelled,
			StateEndedUnverified: TerminalEndedUnverified}[next.kind]
		if o.Kind != wantKind {
			fail("outcome kind %v", o.Kind)
		}
		if o.Kind == TerminalFailed && o.Retry != Classify(o.Failure) {
			fail("retry class %v for %v", o.Retry, o.Failure)
		}
	}

	// An offer without a size never completes: it ends unverified, only from
	// Verifying, only for an unsized offer, with the partial's length A.
	if next.kind == StateCompleted && next.unsized {
		fail("§7.4: an offer without a size completed")
	}
	if next.kind == StateEndedUnverified {
		if prev.kind != StateVerifying || !next.unsized || in.Kind != InVerifyDone || next.outcome.Bytes != next.acct.A() {
			fail("§7.4: EndedUnverified without its preconditions")
		}
	}

	// INV-5 and the forbidden transitions into Completed: only Finalizing,
	// only on F2 success or a probe returning Same, only with §7.5 holding.
	if next.kind == StateCompleted {
		viaF2 := in.Kind == InFinalizeDone && in.Finalize == FinalizePublished && !prev.pubUnknown
		viaProbe := in.Kind == InReconciled && in.Probe == ProbeSame && prev.pubUnknown
		// The new-request recovery pass published this request's file
		// before any data job: the store's evidence, not the machine's.
		viaRecovery := in.Kind == InRecovered && prev.kind <= StateVerifying && !prev.awaitingClaim
		if !viaRecovery && (prev.kind != StateFinalizing || !(viaF2 || viaProbe)) {
			fail("INV-5/INV-17: Completed without publication evidence")
		}
		a := next.acct
		if !viaRecovery && (!next.haveOffer || a.Z != next.offer.Size || a.A() != a.Z || a.V != a.Vt || a.R != a.V+a.W ||
			next.overrun || next.uncheckedWrite || next.poisoned || next.inflight != 0) {
			fail("INV-5: Completed with §7.5 failing: %+v", a)
		}
	}

	if prev.kind == StateFinalizing {
		switch next.kind {
		case StateCancelled:
			fail("Finalizing -> Cancelled")
		case StateFailed:
			// INV-17: after a claim, Failed needs positive evidence.
			ok := in.Kind == InFinalizeDone && !prev.pubUnknown &&
				(in.Finalize == FinalizeF1Failed || in.Finalize == FinalizeAbsent || in.Finalize == FinalizeDifferent)
			ok = ok || (in.Kind == InReconciled && prev.pubUnknown && (in.Probe == ProbeAbsent || in.Probe == ProbeDifferent))
			if !ok {
				fail("INV-17: Failed after the claim without evidence")
			}
		}
		// INV-20: Indeterminate commits nothing.
		if (in.Kind == InFinalizeDone && in.Finalize == FinalizeIndeterminate) ||
			(in.Kind == InReconciled && in.Probe == ProbeIndeterminate) {
			if next.kind != StateFinalizing || commits != 0 {
				fail("INV-20: Indeterminate committed")
			}
		}
		if in.Kind == InCancel && next.kind != StateFinalizing {
			fail("cancel after the claim took effect")
		}
	}

	// INV-16: Cancelled only by the engine closing the gate.
	if next.kind == StateCancelled && in.Kind != InCancel && in.Kind != InGateLost {
		fail("INV-16: Cancelled without the gate closing")
	}

	// Receiving -> Verifying is forbidden: Verifying is entered after
	// Draining, or with no network for a complete partial. An offer
	// without a size has no end to drain past: it enters Verifying only
	// once the sender has closed, when nothing more can arrive (§7.4).
	if next.kind == StateVerifying && prev.kind != StateVerifying {
		unsizedEnd := next.unsized && next.peerClosed
		if !next.drained && !unsizedEnd && !(prev.kind == StateOfferReceived && next.acct.SkipsNetwork()) {
			fail("Verifying entered without Draining")
		}
	}
	if next.kind == StateFinalizing && prev.kind != StateFinalizing {
		if prev.kind != StateVerifying || in.Kind != InGateClaimed || !prev.awaitingClaim {
			fail("Finalizing entered without the gate claim")
		}
	}
	if prev.kind == StateQueued && next.kind > StateListening && !next.kind.Terminal() && next.kind != StateVerifying {
		fail("Queued -> data state")
	}
	if prev.kind.Negotiating() && next.kind > StateListening && !next.kind.Terminal() {
		if next.kind != StateVerifying && in.Kind != InSocketReady {
			fail("data entered without a socket")
		}
	}

	// INV-14: the Finalize job is submitted only after F0 and the other
	// §7.5 checks passed.
	for _, a := range acts {
		if a.Kind != ActFinalize {
			continue
		}
		digestOK := in.Digest == DigestMatch || (in.Digest == DigestNone && !digestRequired)
		if in.Kind != InVerifyDone || !in.OK || in.Length != next.acct.Z || !digestOK {
			fail("INV-14: Finalize submitted without passing checks")
		}
	}

	// INV-19: poison is sticky.
	if prev.poisoned && !next.poisoned {
		fail("INV-19: poison cleared")
	}
	// INV-7: at most one socket per attempt.
	if next.sockets > 1 {
		fail("INV-7: %d sockets", next.sockets)
	}

	if !prev.haveOffer {
		if next.haveOffer {
			checkAccounting(t, fail, next, fileLen)
		}
		return
	}

	// INV-11: Z, the wire name, port and token are fixed within an attempt;
	// so are the inputs to E, Vt and P.
	pa, na := prev.acct, next.acct
	if next.offer != prev.offer || na.Z != pa.Z || na.L != pa.L || na.O != pa.O ||
		na.E != pa.E || na.Vt != pa.Vt || na.P != pa.P {
		fail("INV-11: attempt constants changed: %+v -> %+v", pa, na)
	}
	// INV-1: monotonic counters; AC-6: D never decreases.
	if na.R < pa.R || na.V < pa.V || na.W < pa.W || na.A() < pa.A() || na.D < pa.D {
		fail("INV-1/AC-6: a counter went back: %+v -> %+v", pa, na)
	}
	// AC-7: D moves only by a recorded checkpoint, to a validated position.
	if na.D != pa.D {
		if in.Kind != InCheckpointDone || in.Checkpoint != CheckpointRecorded || na.D != in.Position || na.D > na.A() || na.V != na.Vt {
			fail("AC-7: D moved from %d to %d", pa.D, na.D)
		}
		if prev.poisoned {
			fail("INV-19: D moved after poison")
		}
	}
	if !next.kind.Terminal() {
		checkAccounting(t, fail, next, fileLen)
	}
	if k := next.kind; k == StateVerifyingOverlap || k == StateReceiving {
		if (k == StateVerifyingOverlap) != (na.V < na.Vt) {
			fail("%v with V %d, Vt %d", k, na.V, na.Vt)
		}
	}

	// AK-1 to AK-5.
	last, acked := prev.lastAck, prev.acked
	for _, a := range acts {
		switch a.Kind {
		case ActSendAck:
			if a.Position <= na.P {
				fail("INV-4/AK-2: ACK %d while A == P (%d)", a.Position, na.P)
			}
			if acked && a.Position <= last {
				fail("AK-3: ACK %d after %d", a.Position, last)
			}
			if a.Position != na.A() || a.Position > na.Z {
				fail("AK-1/INV-3: ACK %d, A %d, Z %d", a.Position, na.A(), na.Z)
			}
			last, acked = a.Position, true
		case ActProcessChunk:
			if a.Truncate && (a.WriteAt != na.E || a.Write == 0) {
				fail("truncate to %d, E is %d", a.WriteAt, na.E)
			}
			if a.Compare > 0 && a.CompareAt+a.Compare > na.E {
				fail("comparing beyond E: %d+%d > %d", a.CompareAt, a.Compare, na.E)
			}
		}
	}
	if next.acked && (next.lastAck > na.A() || next.lastAck != last) {
		fail("INV-3: last ACK %d, A %d", next.lastAck, na.A())
	}

	// A VerifyingOverlap failure never follows a write; an overlap mismatch
	// writes nothing, ACKs nothing and truncates nothing.
	if prev.kind == StateVerifyingOverlap && pa.W != 0 {
		fail("VerifyingOverlap with W = %d", pa.W)
	}
	if next.kind == StateFailed && next.outcome.Failure == KindResumeMismatch {
		if na.W != 0 {
			fail("overlap mismatch after a write")
		}
		for _, a := range acts {
			if a.Kind == ActSendAck {
				fail("ACK on an overlap mismatch")
			}
		}
	}
}

// checkAccounting checks INV-2 and INV-10 when no chunk is mid-processing.
func checkAccounting(t fataler, fail func(string, ...any), s State, fileLen uint64) {
	t.Helper()
	a := s.acct
	if a.E > a.D {
		fail("INV-10: E %d > D %d", a.E, a.D)
	}
	if a.D > a.Z {
		fail("AC-6: D %d > Z %d", a.D, a.Z)
	}
	if s.inflight != 0 {
		return
	}
	if fileLen == unknownLen {
		fileLen = a.E + a.W
	}
	if err := a.Check(fileLen); err != nil {
		fail("INV-2: %v (%+v, file %d)", err, a, fileLen)
	}
}

// fataler is what checkStep needs from *testing.T and *rapid.T.
type fataler interface {
	Helper()
	Fatalf(format string, args ...any)
}

// unknownLen tells checkStep the partial's length is not modelled.
const unknownLen = ^uint64(0)

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
