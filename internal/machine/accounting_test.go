// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"testing"
)

// TestEdgeTable checks every row of the ARCHITECTURE.md §7.6 edge table,
// with O = 64, through a full transfer in the simulated world.
func TestEdgeTable(t *testing.T) {
	rows := []struct {
		name            string
		z, l, d, o      uint64
		p, vt, w        uint64
		resume, network bool
	}{
		{"fresh", 1000, 0, 0, 64, 0, 0, 1000, false, true},
		{"normal resume", 1000, 400, 400, 64, 336, 64, 600, true, true},
		{"untrusted tail", 1000, 500, 400, 64, 336, 64, 600, true, true},
		{"partial smaller than overlap", 1000, 40, 40, 64, 0, 40, 960, false, true},
		{"partial equal to overlap", 1000, 64, 64, 64, 0, 64, 936, false, true},
		{"complete partial, overlap on", 1000, 1000, 1000, 64, 936, 64, 0, true, true},
		{"complete partial, overlap off", 1000, 1000, 1000, 0, 1000, 0, 0, false, false},
		{"overlap off", 1000, 400, 400, 0, 400, 0, 600, true, true},
		{"zero-length", 0, 0, 0, 64, 0, 0, 0, false, true},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			a, err := NewAccounting(r.z, r.l, r.d, r.o)
			if err != nil {
				t.Fatal(err)
			}
			if a.P != r.p || a.Vt != r.vt || a.SendsResume() != r.resume || a.SkipsNetwork() == r.network {
				t.Fatalf("P %d Vt %d resume %v skip %v", a.P, a.Vt, a.SendsResume(), a.SkipsNetwork())
			}
			w := newWorld(t, rand.New(rand.NewPCG(1, 2)), int(r.z), r.o)
			w.disk = append([]byte(nil), w.src[:r.l]...)
			if r.l > r.d { // the untrusted tail holds garbage
				for i := r.d; i < r.l; i++ {
					w.disk[i] ^= 0xff
				}
			}
			w.D = r.d
			w.start(0)
			var acts []Action
			for !w.s.kind.Terminal() {
				w.honestLog(w.z(), &acts)
			}
			for len(w.jobs) > 0 {
				w.runJob()
			}
			out, _ := w.s.Outcome()
			if out.Kind != TerminalCompleted {
				t.Fatalf("ended %v %v", out.Kind, out.Failure)
			}
			got := w.s.acct
			if got.W != r.w || got.P != r.p || got.V != r.vt {
				t.Fatalf("W %d P %d V %d", got.W, got.P, got.V)
			}
			if !bytes.Equal(w.disk, w.src) {
				t.Fatal("wrong bytes")
			}
			count := map[ActionKind]int{}
			for _, a := range acts {
				count[a.Kind]++
			}
			if (count[ActSendResume] > 0) != r.resume {
				t.Fatalf("RESUME sent: %d", count[ActSendResume])
			}
			if (count[ActConnect]+count[ActListen] > 0) != r.network {
				t.Fatalf("network used: %v", count)
			}
			if !r.network && count[ActSendCancel] != 1 {
				t.Fatalf("no XDCC CANCEL for a complete partial: %v", count)
			}
			if r.z == 0 && count[ActSendAck] != 0 {
				t.Fatalf("ACK for a zero-length file")
			}
			if r.w == 0 && count[ActProcessChunk] > 0 {
				for _, a := range acts {
					if a.Kind == ActProcessChunk && (a.Write > 0 || a.Truncate) {
						t.Fatalf("a write or truncation with W = 0: %+v", a)
					}
				}
			}
		})
	}
}

// honestLog is honest with the actions of each step appended to log.
func (w *world) honestLog(cut uint64, log *[]Action) {
	w.t.Helper()
	w.onStep = func(acts []Action) { *log = append(*log, acts...) }
	w.honest(cut)
	w.onStep = nil
}

func TestRefusedPartials(t *testing.T) {
	for _, c := range []struct {
		z, l, d uint64
		err     error
	}{
		{1000, 300, 400, ErrShorterThanCheckpoint},
		{1000, 1001, 400, ErrLongerThanSize},
		{0, 1, 0, ErrLongerThanSize},
	} {
		if _, err := NewAccounting(c.z, c.l, c.d, 64); !errors.Is(err, c.err) {
			t.Errorf("Z %d L %d D %d: %v, want %v", c.z, c.l, c.d, err, c.err)
		}
	}
	// D > Z with L >= D implies L > Z, so it is reported as that.
	if _, err := NewAccounting(10, 20, 20, 0); !errors.Is(err, ErrLongerThanSize) {
		t.Errorf("D > Z: %v", err)
	}
}

// TestCheckpointExample is the §7.9 table: D = E = 400, O = 64.
func TestCheckpointExample(t *testing.T) {
	base, err := NewAccounting(1000, 400, 400, 64)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		name string
		v, w uint64
		a    uint64
		rec  bool
	}{
		{"before overlap", 0, 0, 336, false},
		{"mid-overlap", 32, 0, 368, false},
		{"boundary", 64, 0, 400, false},
		{"after new bytes", 64, 10, 410, true},
	} {
		a := base
		a.V, a.W, a.R = r.v, r.w, r.v+r.w
		if a.A() != r.a {
			t.Fatalf("%s: A %d", r.name, a.A())
		}
		got, ok, err := PlanCheckpoint(a, 400, false, TriggerTimer)
		if err != nil || ok != r.rec || (ok && got != r.a) {
			t.Errorf("%s: %d %v %v", r.name, got, ok, err)
		}
	}
}

// TestCheckpointTriggers applies every trigger at each §7.9 eligibility
// point.
func TestCheckpointTriggers(t *testing.T) {
	mk := func(v, w uint64) Accounting {
		a, _ := NewAccounting(1000, 400, 400, 64)
		a.V, a.W, a.R = v, w, v+w
		return a
	}
	points := []struct {
		name     string
		a        Accounting
		d        uint64
		poisoned bool
		// want gives T, or 0 for a skip; finalize is separate.
		want, finalize uint64
		finalizeErr    bool
	}{
		{"poisoned", mk(64, 100), 400, true, 0, 0, false},
		{"overlap unfinished", mk(10, 0), 400, false, 0, 0, false},
		{"A == D", mk(64, 0), 400, false, 0, 0, true},
		{"A < D", mk(64, 50), 500, false, 0, 0, true},
		{"A > D", mk(64, 50), 400, false, 450, 0, true},
		{"A == Z", mk(64, 600), 400, false, 1000, 1000, false},
		{"A == Z == D", mk(64, 600), 1000, false, 0, 1000, false},
	}
	for _, pt := range points {
		for tr := range triggerCount {
			got, ok, err := PlanCheckpoint(pt.a, pt.d, pt.poisoned, tr)
			want, wantErr := pt.want, false
			if tr == TriggerFinalize && !pt.poisoned {
				want, wantErr = pt.finalize, pt.finalizeErr
			}
			if wantErr != (err != nil) || ok != (want != 0) || got != want {
				t.Errorf("%s, %v: T %d ok %v err %v; want %d err %v", pt.name, tr, got, ok, err, want, wantErr)
			}
		}
	}
}

// TestStraddle splits chunks across the overlap boundary at every offset.
func TestStraddle(t *testing.T) {
	a, _ := NewAccounting(1000, 400, 400, 64)
	for r := uint64(0); r <= 70; r++ {
		for n := uint64(1); n <= 70; n++ {
			c, w := a.Split(r, n)
			wantC := min(n, 64-min(r, 64))
			if c != wantC || c+w != n {
				t.Fatalf("Split(%d, %d) = %d, %d", r, n, c, w)
			}
		}
	}
	// Through Step: one chunk straddling the boundary compares 40 bytes at
	// 360 and writes 20 at 400, truncating first.
	w := newWorld(t, rand.New(rand.NewPCG(3, 4)), 1000, 64)
	w.disk = append([]byte(nil), w.src[:450]...)
	w.D = 400
	w.start(0)
	for w.s.kind != StateVerifyingOverlap {
		w.honest(w.z())
	}
	w.bytesIn(w.src[336:360])
	var last []Action
	w.onStep = func(acts []Action) { last = acts }
	w.bytesIn(w.src[360:420])
	w.onStep = nil
	want := Action{Kind: ActProcessChunk, Compare: 40, CompareAt: 360, Write: 20, WriteAt: 400, Truncate: true}
	if len(last) == 0 || last[0] != want {
		t.Fatalf("straddling chunk: %+v", last)
	}
	w.runJob()
	w.runJob()
	if w.s.kind != StateReceiving || w.s.acct.V != 64 || w.s.acct.W != 20 || len(w.disk) != 420 {
		t.Fatalf("after straddle: %v %+v len %d", w.s.kind, w.s.acct, len(w.disk))
	}
}

// TestOverlapMismatch: a differing byte in the overlap is terminal, class
// Never, with nothing written, no ACK and no truncation.
func TestOverlapMismatch(t *testing.T) {
	w := newWorld(t, rand.New(rand.NewPCG(5, 6)), 1000, 64)
	w.disk = append([]byte(nil), w.src[:500]...)
	w.disk[380] ^= 1
	w.D = 400
	w.start(0)
	for w.s.kind != StateVerifyingOverlap {
		w.honest(w.z())
	}
	var acts []Action
	w.onStep = func(a []Action) { acts = append(acts, a...) }
	w.bytesIn(w.src[336:500])
	w.runJob()
	for len(w.jobs) > 0 {
		w.runJob()
	}
	out, _ := w.s.Outcome()
	if out.Kind != TerminalFailed || out.Failure != KindResumeMismatch || out.Retry != RetryNever {
		t.Fatalf("outcome %+v", out)
	}
	if w.s.acct.W != 0 || w.s.acct.V != 0 || len(w.disk) != 500 || w.D != 400 {
		t.Fatalf("after mismatch: %+v len %d D %d", w.s.acct, len(w.disk), w.D)
	}
	for _, a := range acts {
		if a.Kind == ActSendAck {
			t.Fatalf("ACK %d on a mismatch", a.Position)
		}
	}
}

func TestPositionNeverGoesBack(t *testing.T) {
	a, _ := NewAccounting(1000, 400, 400, 64)
	if a.Position() != 400 {
		t.Fatalf("position %d", a.Position())
	}
	a.V, a.R = 30, 30
	if a.Position() != 400 {
		t.Fatalf("position during overlap %d", a.Position())
	}
	a.V, a.W, a.R = 64, 5, 69
	if a.Position() != 405 {
		t.Fatalf("position after new bytes %d", a.Position())
	}
}

// TestAccountingCheck: each broken relation is reported.
func TestAccountingCheck(t *testing.T) {
	good, _ := NewAccounting(1000, 400, 400, 64)
	good.V, good.W, good.R = 64, 100, 164
	if err := good.Check(500); err != nil {
		t.Fatalf("consistent accounting: %v", err)
	}
	for _, c := range []struct {
		name    string
		mut     func(a *Accounting)
		fileLen uint64
	}{
		{"V > Vt", func(a *Accounting) { a.V = 65; a.R = 165 }, 500},
		{"AC-1", func(a *Accounting) { a.R++ }, 500},
		{"AC-2", func(a *Accounting) { a.V = 10; a.R = 110 }, 500},
		{"AC-3", func(a *Accounting) { a.W = 700; a.R = 764 }, 1100},
		{"AC-5", func(a *Accounting) {}, 499},
		{"AC-6", func(a *Accounting) { a.D = 1001 }, 500},
		{"INV-10", func(a *Accounting) { a.D = 300 }, 500},
		{"AC-8", func(a *Accounting) { a.V, a.W, a.R, a.D = 10, 0, 10, 450 }, 400},
	} {
		a := good
		c.mut(&a)
		if err := a.Check(c.fileLen); err == nil || err.Error() == "" {
			t.Errorf("%s: not reported", c.name)
		}
	}
}

// TestAccessors covers the read-only view the engine uses.
func TestAccessors(t *testing.T) {
	w := reach(t, "receiving")
	s := w.s
	if s.Kind() != StateReceiving || s.Attempt() != 0 || s.Accounting() != s.acct || s.Ignored() != 0 {
		t.Fatalf("accessors: %v %d", s.Kind(), s.Attempt())
	}
	if o, ok := s.Offer(); !ok || o != w.offer {
		t.Fatal("offer")
	}
	if ack, ok := s.LastAck(); !ok || ack != 400 {
		t.Fatalf("last ACK %d %v", ack, ok)
	}
	if _, ok := s.Outcome(); ok || s.PublicationUnknown() {
		t.Fatal("outcome before the end")
	}
	if _, ok := NextAttempt(s); ok {
		t.Fatal("next attempt from a live state")
	}
	u := reach(t, "finalizing, publication unknown")
	if !u.s.PublicationUnknown() {
		t.Fatal("publication unknown")
	}
	// A nil Params means the defaults; an out-of-range timer is stale.
	n, _ := Step(NewState(0), Input{Kind: InPreflight, OK: true}, 0, nil)
	if n.Kind() != StateRequesting {
		t.Fatalf("nil params: %v", n.Kind())
	}
	n2, acts := Step(n, Input{Kind: InTimer, Timer: timerCount}, 0, nil)
	if n2.Ignored() != 1 || len(acts) != 0 {
		t.Fatal("out-of-range timer")
	}
	var g Ledger
	if g.Load() != LedgerNone {
		t.Fatal("ledger zero value")
	}
	var c OutcomeCell
	if _, ok := c.Load(); ok {
		t.Fatal("empty outcome cell")
	}
}
