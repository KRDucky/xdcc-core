// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import (
	"net/netip"
	"testing"
	"time"
)

// acceptTimer returns the At of the accept timer set by acts, if any.
func acceptTimer(acts []Action) (time.Duration, bool) {
	at, ok := time.Duration(0), false
	for _, a := range acts {
		if a.Kind == ActSetTimer && a.Timer == TimerAccept {
			at, ok = a.At, true
		}
	}
	return at, ok
}

// M12, §7.7: the accept deadline allows for the bot's lag. It starts at
// AcceptWait plus the offer's lag, moves to AcceptWait after each later
// line from the bot except a close notice, never moves earlier, and never
// passes AcceptLimit after the RESUME.
func TestAcceptDeadlineFollowsLag(t *testing.T) {
	s := func(d float64) time.Duration { return time.Duration(d * float64(time.Second)) }
	p := DefaultParams() // AcceptWait 30 s, AcceptLimit 120 s
	offer := OfferInfo{Name: "f.bin", Addr: netip.MustParseAddr("192.0.2.1"), Port: 4000, Size: 1 << 20}
	start := func(t *testing.T, queued bool) (State, time.Duration) {
		t.Helper()
		st := NewState(1)
		st, _ = Step(st, Input{Kind: InPreflight, OK: true, L: 200_000, D: 200_000}, 0, &p)
		st, _ = Step(st, Input{Kind: InRequestSent}, s(1), &p)
		if queued {
			st, _ = Step(st, Input{Kind: InNotice, Hint: HintQueued}, s(2), &p)
		}
		st, _ = Step(st, Input{Kind: InOffer, Offer: offer, FromBot: true}, s(21), &p)
		st, acts := Step(st, Input{Kind: InVerdict, OK: true}, s(21), &p)
		if st.Kind() != StateResumeRequested {
			t.Fatalf("state %v", st.Kind())
		}
		at, ok := acceptTimer(acts)
		if !ok {
			t.Fatal("no accept timer")
		}
		return st, at
	}

	t.Run("queued: no lag measured", func(t *testing.T) {
		if _, at := start(t, true); at != s(51) {
			t.Fatalf("first deadline %v, want 51s", at)
		}
	})

	st, at := start(t, false)
	if at != s(71) { // RESUME at 21 s + 30 s + 20 s of offer lag
		t.Fatalf("first deadline %v, want 71s", at)
	}
	steps := []struct {
		at   float64
		in   Input
		want float64 // 0: the timer does not move
	}{
		{30, Input{Kind: InNotice, Hint: HintOther}, 0},               // 60 s is earlier than 71 s
		{50, Input{Kind: InNotice, Hint: HintOther}, 80},              // a reminder
		{55, Input{Kind: InNotice, Hint: HintClosingConnection}, 0},   // a close notice
		{70, Input{Kind: InOffer, Offer: offer, FromBot: true}, 100},  // the offer repeated
		{80, Input{Kind: InNotice, Hint: HintTransferCompleted}, 110}, // any other notice
		{120, Input{Kind: InNotice, Hint: HintOther}, 141},            // capped: 21 s + 120 s
		{130, Input{Kind: InOffer, Offer: offer, FromBot: true}, 0},   // still capped
		{140, Input{Kind: InTimer, Timer: TimerAccept, Gen: 1}, 0},    // a superseded fire
		{140.5, Input{Kind: InNotice, Hint: HintQueued}, 0},           // still capped
	}
	for _, c := range steps {
		var acts []Action
		st, acts = Step(st, c.in, s(c.at), &p)
		if st.Kind() != StateResumeRequested {
			t.Fatalf("at %vs: state %v", c.at, st.Kind())
		}
		got, moved := acceptTimer(acts)
		switch {
		case c.want == 0 && moved:
			t.Fatalf("at %vs: timer moved to %v", c.at, got)
		case c.want != 0 && (!moved || got != s(c.want)):
			t.Fatalf("at %vs: timer %v (moved %v), want %vs", c.at, got, moved, c.want)
		}
	}
	gen := st.timerGen[TimerAccept]
	st, _ = Step(st, Input{Kind: InTimer, Timer: TimerAccept, Gen: gen}, s(141), &p)
	if o, _ := st.Outcome(); st.Kind() != StateFailed || o.Failure != KindAcceptTimeout {
		t.Fatalf("state %v, outcome %+v", st.Kind(), o)
	}

	t.Run("no limit: a fixed wait", func(t *testing.T) {
		q := p
		q.AcceptLimit = 0
		st := NewState(1)
		st, _ = Step(st, Input{Kind: InPreflight, OK: true, L: 200_000, D: 200_000}, 0, &q)
		st, _ = Step(st, Input{Kind: InRequestSent}, s(1), &q)
		st, _ = Step(st, Input{Kind: InOffer, Offer: offer, FromBot: true}, s(21), &q)
		st, acts := Step(st, Input{Kind: InVerdict, OK: true}, s(21), &q)
		if at, _ := acceptTimer(acts); at != s(51) {
			t.Fatalf("deadline %v, want 51s", at)
		}
		if _, acts = Step(st, Input{Kind: InNotice, Hint: HintOther}, s(40), &q); len(acts) != 0 {
			t.Fatalf("a notice moved a fixed wait: %+v", acts)
		}
	})
}

// F15 (owner decision): a refusal notice while the RESUME waits ends the
// attempt at once with the failure, retry class and cancel the same notice
// gives while the offer is awaited. It was taken as lag: it only moved the
// accept deadline, and the attempt failed later as a retryable
// AcceptTimeout. Every other notice still only moves the deadline.
func TestResumeRefusalEndsAttempt(t *testing.T) {
	s := func(d float64) time.Duration { return time.Duration(d * float64(time.Second)) }
	p := DefaultParams()
	offer := OfferInfo{Name: "f.bin", Addr: netip.MustParseAddr("192.0.2.1"), Port: 4000, Size: 1 << 20}
	awaiting := func() State {
		st := NewState(1)
		st, _ = Step(st, Input{Kind: InPreflight, OK: true, L: 200_000, D: 200_000}, 0, &p)
		st, _ = Step(st, Input{Kind: InRequestSent}, s(1), &p)
		return st
	}
	resuming := func(t *testing.T) State {
		t.Helper()
		st := awaiting()
		st, _ = Step(st, Input{Kind: InOffer, Offer: offer, FromBot: true}, s(2), &p)
		st, _ = Step(st, Input{Kind: InVerdict, OK: true}, s(2), &p)
		if st.Kind() != StateResumeRequested {
			t.Fatalf("state %v", st.Kind())
		}
		return st
	}
	cancels := func(acts []Action) int {
		n := 0
		for _, a := range acts {
			if a.Kind == ActSendCancel {
				n++
			}
		}
		return n
	}
	for _, h := range []NoticeHint{HintDenied, HintLocked, HintInvalidPack, HintQueueFull, HintQueueRemoved} {
		t.Run(h.String(), func(t *testing.T) {
			want, wantActs := Step(awaiting(), Input{Kind: InNotice, Hint: h}, s(3), &p)
			wo, ok := want.Outcome()
			if !ok || want.Kind() != StateFailed {
				t.Fatalf("offer wait: state %v", want.Kind())
			}
			st, acts := Step(resuming(t), Input{Kind: InNotice, Hint: h}, s(3), &p)
			o, ok := st.Outcome()
			if !ok || st.Kind() != StateFailed {
				t.Fatalf("state %v: the refusal did not end the attempt", st.Kind())
			}
			if o != wo {
				t.Fatalf("outcome %+v, want %+v as in the offer wait", o, wo)
			}
			if _, moved := acceptTimer(acts); moved {
				t.Fatal("the accept timer moved")
			}
			if c, wc := cancels(acts), cancels(wantActs); c != wc || c != 1 {
				t.Fatalf("%d cancels, %d in the offer wait, want 1", c, wc)
			}
		})
	}
	for _, h := range []NoticeHint{HintOther, HintQueued, HintSlotOpen, HintAlreadyRequested, HintTransferCompleted} {
		t.Run(h.String(), func(t *testing.T) {
			st, acts := Step(resuming(t), Input{Kind: InNotice, Hint: h}, s(20), &p)
			if st.Kind() != StateResumeRequested {
				t.Fatalf("state %v", st.Kind())
			}
			if at, moved := acceptTimer(acts); !moved || at != s(50) {
				t.Fatalf("timer %v (moved %v), want 50s", at, moved)
			}
			if c := cancels(acts); c != 0 {
				t.Fatalf("%d cancels", c)
			}
		})
	}
}
