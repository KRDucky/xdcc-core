// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import (
	"net/netip"
	"testing"
	"time"
)

func offerTimer(acts []Action) (time.Duration, bool) {
	at, ok := time.Duration(0), false
	for _, a := range acts {
		if a.Kind == ActSetTimer && a.Timer == TimerOffer {
			at, ok = a.At, true
		}
	}
	return at, ok
}

// §7.7: the offer wait follows the bot's lag as the accept wait does. Each
// line from the bot that neither answers nor ends the request moves the
// deadline to OfferWait after it, never earlier, and never past OfferLimit
// after the wait began. A bot that says nothing still fails at OfferWait.
func TestOfferDeadlineFollowsLag(t *testing.T) {
	s := func(d float64) time.Duration { return time.Duration(d * float64(time.Second)) }
	p := DefaultParams() // OfferWait 60 s, OfferLimit 240 s
	st := NewState(1)
	st, _ = Step(st, Input{Kind: InPreflight, OK: true}, 0, &p)
	st, acts := Step(st, Input{Kind: InRequestSent}, s(1), &p)
	if at, ok := offerTimer(acts); !ok || at != s(61) {
		t.Fatalf("first deadline %v %v, want 61s", at, ok)
	}
	steps := []struct {
		at   float64
		in   Input
		want float64 // 0: the timer does not move
	}{
		{10, Input{Kind: InNotice, Hint: HintOther}, 70},              // a reminder
		{5, Input{Kind: InNotice, Hint: HintOther}, 0},                // never earlier
		{60, Input{Kind: InNotice, Hint: HintTransferCompleted}, 120}, // another transfer's notice
		{200, Input{Kind: InNotice, Hint: HintOther}, 241},            // capped: 1 s + 240 s
		{230, Input{Kind: InNotice, Hint: HintOther}, 0},              // still capped
	}
	for _, c := range steps {
		st, acts = Step(st, c.in, s(c.at), &p)
		if st.Kind() != StateAwaitingOffer {
			t.Fatalf("at %vs: state %v", c.at, st.Kind())
		}
		got, moved := offerTimer(acts)
		switch {
		case c.want == 0 && moved:
			t.Fatalf("at %vs: timer moved to %v", c.at, got)
		case c.want != 0 && (!moved || got != s(c.want)):
			t.Fatalf("at %vs: timer %v (moved %v), want %vs", c.at, got, moved, c.want)
		}
	}
	st, _ = Step(st, Input{Kind: InTimer, Timer: TimerOffer, Gen: st.timerGen[TimerOffer]}, s(241), &p)
	if o, _ := st.Outcome(); st.Kind() != StateFailed || o.Failure != KindOfferTimeout {
		t.Fatalf("state %v, outcome %+v", st.Kind(), o)
	}

	t.Run("no limit: a fixed wait", func(t *testing.T) {
		q := p
		q.OfferLimit = 0
		st := NewState(1)
		st, _ = Step(st, Input{Kind: InPreflight, OK: true}, 0, &q)
		st, _ = Step(st, Input{Kind: InRequestSent}, s(1), &q)
		if _, acts := Step(st, Input{Kind: InNotice, Hint: HintOther}, s(30), &q); len(acts) != 0 {
			t.Fatalf("timer moved: %+v", acts)
		}
	})
}

// The storage worker's answers about the partial (R4): the open fails, or
// the request's recovery pass published its file. Both end the attempt
// before any data job, and neither is taken once Verifying has passed.
func TestStorageAnswers(t *testing.T) {
	p := DefaultParams()
	offer := OfferInfo{Name: "f.bin", Addr: netip.MustParseAddr("192.0.2.1"), Port: 4000, Size: 1000}
	big := offer
	big.Size = 1 << 20
	upTo := func(t *testing.T, resume bool) State {
		t.Helper()
		st := NewState(1)
		pre, o := Input{Kind: InPreflight, OK: true}, offer
		if resume {
			pre.L, pre.D, o = 200_000, 200_000, big
		}
		st, _ = Step(st, pre, 0, &p)
		st, _ = Step(st, Input{Kind: InRequestSent}, 0, &p)
		st, _ = Step(st, Input{Kind: InOffer, Offer: o, FromBot: true}, 0, &p)
		st, _ = Step(st, Input{Kind: InVerdict, OK: true}, 0, &p)
		return st
	}
	has := func(acts []Action, k ActionKind) bool {
		for _, a := range acts {
			if a.Kind == k {
				return true
			}
		}
		return false
	}

	t.Run("open failed while connecting", func(t *testing.T) {
		st := upTo(t, false)
		st, acts := Step(st, Input{Kind: InOpenFailed, Err: KindHeld}, 0, &p)
		if o, _ := st.Outcome(); st.Kind() != StateFailed || o.Failure != KindHeld {
			t.Fatalf("state %v outcome %+v", st.Kind(), o)
		}
		if has(acts, ActSendCancel) {
			t.Fatal("cancel sent: the request was answered")
		}
	})
	t.Run("open failed while a RESUME waits", func(t *testing.T) {
		st := upTo(t, true)
		st, acts := Step(st, Input{Kind: InOpenFailed, Err: KindStorage}, 0, &p)
		if o, _ := st.Outcome(); st.Kind() != StateFailed || o.Failure != KindStorage {
			t.Fatalf("state %v outcome %+v", st.Kind(), o)
		}
		if !has(acts, ActSendCancel) {
			t.Fatal("the offer was not withdrawn")
		}
	})
	t.Run("recovered at preflight", func(t *testing.T) {
		st := NewState(1)
		st, acts := Step(st, Input{Kind: InRecovered, Integrity: IntegritySizeOnly,
			Publication: PublicationNameUnconfirmed}, 0, &p)
		if o, _ := st.Outcome(); st.Kind() != StateCompleted || o.Publication != PublicationNameUnconfirmed {
			t.Fatalf("state %v outcome %+v", st.Kind(), o)
		}
		if has(acts, ActSendCancel) || has(acts, ActSendRequest) {
			t.Fatalf("lines sent: %+v", acts)
		}
	})
	t.Run("recovered while connecting", func(t *testing.T) {
		st := upTo(t, false)
		st, acts := Step(st, Input{Kind: InRecovered, Integrity: IntegritySizeOnly, CleanupPending: true}, 0, &p)
		if o, _ := st.Outcome(); st.Kind() != StateCompleted || !o.CleanupPending {
			t.Fatalf("state %v outcome %+v", st.Kind(), o)
		}
		if has(acts, ActCheckpoint) {
			t.Fatal("a checkpoint after recovery published")
		}
	})
	t.Run("ignored once the Finalize job is queued", func(t *testing.T) {
		st := upTo(t, false)
		st, _ = Step(st, Input{Kind: InSocketReady}, 0, &p)
		st, _ = Step(st, Input{Kind: InBytes, N: 1000}, 0, &p)
		st, _ = Step(st, Input{Kind: InChunkDone, N: 1000, Chunk: ChunkOK}, 0, &p)
		st, _ = Step(st, Input{Kind: InPeerClosed, OK: true}, 0, &p)
		st, _ = Step(st, Input{Kind: InVerifyDone, OK: true, Length: 1000}, 0, &p)
		if !st.awaitingClaim {
			t.Fatalf("state %v: not awaiting the claim", st.Kind())
		}
		for _, k := range []InputKind{InOpenFailed, InRecovered} {
			if s2, acts := Step(st, Input{Kind: k, Err: KindStorage}, 0, &p); s2.Kind() != StateVerifying || len(acts) != 0 {
				t.Fatalf("%v: state %v, %+v", k, s2.Kind(), acts)
			}
		}
	})
	t.Run("finalize failed before the claim", func(t *testing.T) {
		st := upTo(t, false)
		st, _ = Step(st, Input{Kind: InSocketReady}, 0, &p)
		st, _ = Step(st, Input{Kind: InBytes, N: 1000}, 0, &p)
		st, _ = Step(st, Input{Kind: InChunkDone, N: 1000, Chunk: ChunkOK}, 0, &p)
		st, _ = Step(st, Input{Kind: InPeerClosed, OK: true}, 0, &p)
		st, _ = Step(st, Input{Kind: InVerifyDone, OK: true, Length: 1000}, 0, &p)
		if !st.awaitingClaim {
			t.Fatalf("state %v: not awaiting the claim", st.Kind())
		}
		st, _ = Step(st, Input{Kind: InFinalizeFailed, Err: KindDurabilityFailed}, 0, &p)
		if o, _ := st.Outcome(); st.Kind() != StateFailed || o.Failure != KindDurabilityFailed {
			t.Fatalf("state %v outcome %+v", st.Kind(), o)
		}
	})
}

// A stall while received bytes wait for the disk is this side's: the
// sender waits for their ACK. The stall timer re-arms until the disk has
// answered, then judges the sender again (R4).
func TestStallWaitsForTheDisk(t *testing.T) {
	p := DefaultParams()
	offer := OfferInfo{Name: "f.bin", Addr: netip.MustParseAddr("192.0.2.1"), Port: 4000, Size: 1000}
	st := NewState(1)
	for _, in := range []Input{{Kind: InPreflight, OK: true}, {Kind: InRequestSent},
		{Kind: InOffer, Offer: offer, FromBot: true}, {Kind: InVerdict, OK: true}, {Kind: InSocketReady},
		{Kind: InBytes, N: 100}} {
		st, _ = Step(st, in, 0, &p)
	}
	st, acts := Step(st, Input{Kind: InTimer, Timer: TimerStall, Gen: st.timerGen[TimerStall]}, p.StallWait, &p)
	if st.Kind() != StateReceiving {
		t.Fatalf("state %v with a chunk in flight", st.Kind())
	}
	rearmed := false
	for _, a := range acts {
		rearmed = rearmed || a.Kind == ActSetTimer && a.Timer == TimerStall
	}
	if !rearmed {
		t.Fatalf("stall timer not re-armed: %+v", acts)
	}
	st, _ = Step(st, Input{Kind: InChunkDone, N: 100, Chunk: ChunkOK}, p.StallWait, &p)
	st, _ = Step(st, Input{Kind: InTimer, Timer: TimerStall, Gen: st.timerGen[TimerStall]}, 2*p.StallWait, &p)
	if o, _ := st.Outcome(); st.Kind() != StateFailed || o.Failure != KindStalled {
		t.Fatalf("state %v outcome %+v", st.Kind(), o)
	}
}
