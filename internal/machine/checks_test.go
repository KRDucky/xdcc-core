// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import (
	"math/rand/v2"
	"testing"
)

// verifyingWorld returns a world in Verifying, with the Verify action
// outstanding, after an honest resume of the edge table's normal case.
func verifyingWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t, rand.New(rand.NewPCG(21, 22)), 1000, 64)
	w.disk = append([]byte(nil), w.src[:400]...)
	w.D = 400
	w.start(0)
	for w.s.kind != StateVerifying {
		w.honest(w.z())
	}
	for len(w.jobs) > 0 {
		w.runJob()
	}
	return w
}

// completionCases breaks exactly one §7.5 precondition each, in a state that
// satisfies all the others. Cases for checks the machine's own transitions
// already guarantee are built by editing the state directly; they stand for
// a bug elsewhere in the package.
var completionCases = [len(completionChecks)]func(s *State, in *Input){
	func(s *State, _ *Input) { s.offer.Size++ },
	func(s *State, _ *Input) { s.inflight = 1 },
	func(s *State, _ *Input) { s.acct.V--; s.acct.W++ },
	func(s *State, _ *Input) { s.acct.R++ },
	func(s *State, _ *Input) { s.overrun = true },
	func(s *State, _ *Input) { s.uncheckedWrite = true },
	func(_ *State, in *Input) { in.OK = false },
	func(_ *State, in *Input) { in.Length-- },
	func(_ *State, in *Input) { in.Digest = DigestMismatch },
}

// TestCompletionChecks: the honest result passes, and each broken
// precondition fails with its check's kind.
func TestCompletionChecks(t *testing.T) {
	w := verifyingWorld(t)
	in := w.verifyResult()
	if k, ok := runChecks(&w.s, &in, &w.p); !ok {
		t.Fatalf("honest transfer fails %v", k)
	}
	for i, breakIt := range completionCases {
		s, in2 := w.s, in
		breakIt(&s, &in2)
		k, ok := runChecks(&s, &in2, &w.p)
		if ok || k != completionChecks[i].kind {
			t.Errorf("%s: broken state gives %v %v", completionChecks[i].name, k, ok)
		}
		// Through Step: a broken check never reaches Finalize.
		next, acts := Step(s, in2, w.now, &w.p)
		for _, a := range acts {
			if a.Kind == ActFinalize {
				t.Errorf("%s: Finalize submitted", completionChecks[i].name)
			}
		}
		if next.kind != StateFailed {
			t.Errorf("%s: %v after a failed check", completionChecks[i].name, next.kind)
		}
	}
	// Digest rules: none is accepted only when not required; an unavailable
	// digest never is.
	for _, c := range []struct {
		d        DigestOutcome
		required bool
		ok       bool
	}{
		{DigestNone, false, true}, {DigestNone, true, false},
		{DigestUnavailable, false, false}, {DigestMismatch, false, false},
		{DigestMatch, true, true},
	} {
		in2 := in
		in2.Digest = c.d
		p := w.p
		p.DigestRequired = c.required
		if _, ok := runChecks(&w.s, &in2, &p); ok != c.ok {
			t.Errorf("digest %v required %v: %v", c.d, c.required, ok)
		}
	}
}

// TestCompletionMutation disables each §7.5 check in turn and requires that
// the matching broken case is then accepted: no other check covers for it,
// so every check is load-bearing and its removal fails TestCompletionChecks.
func TestCompletionMutation(t *testing.T) {
	w := verifyingWorld(t)
	in := w.verifyResult()
	for i := range completionChecks {
		saved := completionChecks[i].ok
		completionChecks[i].ok = func(*State, *Input, *Params) bool { return true }
		s, in2 := w.s, in
		completionCases[i](&s, &in2)
		_, ok := runChecks(&s, &in2, &w.p)
		completionChecks[i].ok = saved
		if !ok {
			t.Errorf("%s is not load-bearing: another check rejects its case", completionChecks[i].name)
		}
	}
}

// TestNoEvidenceFromNotices: "Transfer Completed", EOF, ACKs and time never
// complete a transfer; only the Finalize job's report does.
func TestNoEvidenceFromNotices(t *testing.T) {
	w := verifyingWorld(t)
	w.step(w.verifyResult())
	w.step(Input{Kind: InGateClaimed})
	for _, in := range []Input{
		{Kind: InNotice, Hint: HintTransferCompleted},
		{Kind: InPeerClosed},
		{Kind: InTimer, Timer: TimerDrain, Gen: w.timers[TimerDrain].gen},
		{Kind: InVerifyDone, OK: true, Length: 1000, Digest: DigestMatch},
		{Kind: InReconciled, Probe: ProbeSame},
	} {
		w.step(in)
		if w.s.kind != StateFinalizing {
			t.Fatalf("%v moved Finalizing to %v", in.Kind, w.s.kind)
		}
	}
	w.step(Input{Kind: InFinalizeDone, Finalize: FinalizePublished, Publication: PublicationDurable})
	o, _ := w.s.Outcome()
	if o.Kind != TerminalCompleted || o.Integrity != IntegritySha256HostSupplied || o.Publication != PublicationDurable {
		t.Fatalf("outcome %+v", o)
	}
}
