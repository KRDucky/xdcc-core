// SPDX-License-Identifier: GPL-3.0-or-later

package machine

// completionCheck is one §7.5 precondition. It returns true when the
// precondition holds, and otherwise the failure kind.
type completionCheck struct {
	name string
	kind ErrorKind
	ok   func(s *State, in *Input, p *Params) bool
}

// completionChecks are the §7.5 preconditions checked in Verifying, in the
// documented order. Check 10, the no-replace publication, is the Finalize
// job's and is checked in Finalizing. Every check is load-bearing: the
// mutation test in checks_test.go disables each in turn and requires a test to
// fail. Notices, "Transfer Completed", EOF, ACK counts and elapsed time appear
// nowhere here and are never evidence.
var completionChecks = [...]completionCheck{
	{"1: Z known and fixed", KindInternal, func(s *State, _ *Input, _ *Params) bool {
		return s.haveOffer && !s.unsized && !s.offer.NoSize && s.acct.Z == s.offer.Size
	}},
	{"2: P + V + W == Z", KindSizeMismatch, func(s *State, _ *Input, _ *Params) bool {
		a := s.acct
		return a.A() == a.Z && s.inflight == 0
	}},
	{"3: V == Vt", KindInternal, func(s *State, _ *Input, _ *Params) bool {
		return s.acct.V == s.acct.Vt
	}},
	{"4: R == V + W", KindInternal, func(s *State, _ *Input, _ *Params) bool {
		return s.acct.R == s.acct.V+s.acct.W
	}},
	{"5: nothing accepted beyond Z", KindOverrun, func(s *State, _ *Input, _ *Params) bool {
		return !s.overrun
	}},
	{"6: writes checked", KindStorage, func(s *State, _ *Input, _ *Params) bool {
		return !s.uncheckedWrite && !s.poisoned
	}},
	{"7: partial.Sync succeeded", KindDurabilityFailed, func(_ *State, in *Input, _ *Params) bool {
		return in.OK
	}},
	{"8: fstat length == Z", KindSizeMismatch, func(s *State, in *Input, _ *Params) bool {
		return in.Length == s.acct.Z
	}},
	{"9: digest matches", KindHashMismatch, func(_ *State, in *Input, p *Params) bool {
		switch in.Digest {
		case DigestMatch:
			return in.Integrity < integrityCount
		case DigestNone:
			return !p.DigestRequired
		}
		return false // a mismatch, or a digest that could not be computed
	}},
}

// runChecks applies the completion checks in order and returns the first
// failure's kind.
func runChecks(s *State, in *Input, p *Params) (ErrorKind, bool) {
	for i := range completionChecks {
		c := &completionChecks[i]
		if !c.ok(s, in, p) {
			return c.kind, false
		}
	}
	return 0, true
}
