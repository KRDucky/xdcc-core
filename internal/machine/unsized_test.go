// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import (
	"math/rand/v2"
	"testing"
	"time"
)

// M9: offers without a size (ARCHITECTURE.md §7.4) and the optional minimum
// rate (SECURITY.md T8). Every step runs through checkStep, so the §7.6.1
// invariants and the EndedUnverified preconditions hold throughout.

// unsizedWorld is a world whose offer has no size, with an empty partial.
func unsizedWorld(t *testing.T, z int) *world {
	w := newWorld(t, rand.New(rand.NewPCG(31, 32)), z, 64)
	w.offer.NoSize, w.offer.Size = true, 0
	w.digest = false
	w.start(1)
	w.step(Input{Kind: InPreflight, OK: true})
	w.step(Input{Kind: InRequestSent})
	w.step(Input{Kind: InOffer, Offer: w.offer, FromBot: true})
	w.step(Input{Kind: InVerdict, OK: true})
	w.step(Input{Kind: InSocketReady})
	if w.s.kind != StateReceiving || !w.s.Unsized() {
		t.Fatalf("setup reached %v, unsized %v", w.s.kind, w.s.Unsized())
	}
	return w
}

func (w *world) drainJobs() {
	for len(w.jobs) > 0 {
		w.runJob()
	}
}

func TestUnsizedEndsUnverifiedOnCleanClose(t *testing.T) {
	w := unsizedWorld(t, 1000)
	w.bytesIn(w.src[:600])
	w.step(Input{Kind: InPeerClosed, OK: true}) // a chunk is still in flight
	if w.s.kind != StateReceiving {
		t.Fatalf("ended with a chunk in flight: %v", w.s.kind)
	}
	w.drainJobs()
	if w.s.kind != StateVerifying || !w.verify {
		t.Fatalf("after the last chunk: %v, verify %v", w.s.kind, w.verify)
	}
	w.step(w.verifyResult())
	o, ok := w.s.Outcome()
	if !ok || o.Kind != TerminalEndedUnverified || o.Bytes != 600 || w.s.kind != StateEndedUnverified {
		t.Fatalf("%v %+v", w.s.kind, o)
	}
	if w.finalize {
		t.Fatal("an unsized offer reached the Finalize job")
	}
	// The failure checkpoint terminate requests records D = A.
	w.drainJobs()
	if w.D != 600 {
		t.Fatalf("D %d after the end, want 600", w.D)
	}
}

func TestUnsizedEarlyEnds(t *testing.T) {
	cases := []struct {
		name string
		run  func(w *world)
		want ErrorKind
	}{
		{"reset", func(w *world) {
			w.bytesIn(w.src[:100])
			w.drainJobs()
			w.step(Input{Kind: InPeerClosed}) // a read error, not EOF
		}, KindEarlyEOF},
		{"close before any byte", func(w *world) {
			w.step(Input{Kind: InPeerClosed, OK: true})
		}, KindEarlyEOF},
		{"past the limit", func(w *world) {
			w.bytesIn(w.src[:200])
		}, KindOverrun},
		{"stall", func(w *world) {
			w.bytesIn(w.src[:10])
			w.drainJobs() // with bytes waiting for the disk, a stall re-arms (TestStallWaitsForTheDisk)
			w.fire(TimerStall)
		}, KindStalled},
		{"length differs at verify", func(w *world) {
			w.bytesIn(w.src[:100])
			w.drainJobs()
			w.step(Input{Kind: InPeerClosed, OK: true})
			w.step(Input{Kind: InVerifyDone, OK: true, Length: 99})
		}, KindSizeMismatch},
		{"sync fails at verify", func(w *world) {
			w.bytesIn(w.src[:100])
			w.drainJobs()
			w.step(Input{Kind: InPeerClosed, OK: true})
			w.step(Input{Kind: InVerifyDone, OK: false, Length: 100})
		}, KindDurabilityFailed},
		{"digest mismatch", func(w *world) {
			w.bytesIn(w.src[:100])
			w.drainJobs()
			w.step(Input{Kind: InPeerClosed, OK: true})
			w.step(Input{Kind: InVerifyDone, OK: true, Length: 100, Digest: DigestMismatch})
		}, KindHashMismatch},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t, rand.New(rand.NewPCG(33, 34)), 1000, 64)
			w.offer.NoSize, w.offer.Size = true, 0
			w.p.UnsizedLimit = 150
			w.start(1)
			for _, in := range []Input{{Kind: InPreflight, OK: true}, {Kind: InRequestSent},
				{Kind: InOffer, Offer: w.offer, FromBot: true}, {Kind: InVerdict, OK: true}, {Kind: InSocketReady}} {
				w.step(in)
			}
			c.run(w)
			o, ok := w.s.Outcome()
			if !ok || o.Kind != TerminalFailed || o.Failure != c.want {
				t.Fatalf("%v %+v, want failed %v", w.s.kind, o, c.want)
			}
		})
	}
}

// Reaching the limit exactly is not an end: the sender must still close,
// and the end is unverified even though A equals Z.
func TestUnsizedAtTheLimitStillEndsUnverified(t *testing.T) {
	w := newWorld(t, rand.New(rand.NewPCG(35, 36)), 1000, 64)
	w.offer.NoSize, w.offer.Size = true, 0
	w.p.UnsizedLimit = 300
	w.digest = false
	w.start(1)
	for _, in := range []Input{{Kind: InPreflight, OK: true}, {Kind: InRequestSent},
		{Kind: InOffer, Offer: w.offer, FromBot: true}, {Kind: InVerdict, OK: true}, {Kind: InSocketReady}} {
		w.step(in)
	}
	w.bytesIn(w.src[:300])
	w.drainJobs()
	if w.s.kind != StateDraining {
		t.Fatalf("%v at the limit", w.s.kind)
	}
	w.step(Input{Kind: InPeerClosed, OK: true})
	w.step(w.verifyResult())
	if o, _ := w.s.Outcome(); o.Kind != TerminalEndedUnverified || o.Bytes != 300 {
		t.Fatalf("%+v", o)
	}
}

// A resumed unsized attempt verifies the overlap like any other, and a
// close before the overlap is verified is an early end.
func TestUnsizedResume(t *testing.T) {
	setup := func(t *testing.T) *world {
		w := newWorld(t, rand.New(rand.NewPCG(37, 38)), 1000, 64)
		w.offer.NoSize, w.offer.Size = true, 0
		w.digest = false
		w.disk = append([]byte(nil), w.src[:400]...)
		w.D = 400
		w.start(2)
		for _, in := range []Input{{Kind: InPreflight, OK: true, L: 400, D: 400}, {Kind: InRequestSent},
			{Kind: InOffer, Offer: w.offer, FromBot: true}, {Kind: InVerdict, OK: true},
			{Kind: InAccept, Port: w.offer.Port, Position: 336}, {Kind: InSocketReady}} {
			w.step(in)
		}
		if w.s.kind != StateVerifyingOverlap {
			t.Fatalf("setup: %v", w.s.kind)
		}
		return w
	}
	t.Run("overlap then more", func(t *testing.T) {
		w := setup(t)
		w.bytesIn(w.src[336:700])
		w.drainJobs()
		w.step(Input{Kind: InPeerClosed, OK: true})
		w.step(w.verifyResult())
		if o, _ := w.s.Outcome(); o.Kind != TerminalEndedUnverified || o.Bytes != 700 {
			t.Fatalf("%+v", o)
		}
	})
	t.Run("close inside the overlap", func(t *testing.T) {
		w := setup(t)
		w.bytesIn(w.src[336:350])
		w.drainJobs()
		w.step(Input{Kind: InPeerClosed, OK: true})
		if o, _ := w.s.Outcome(); o.Kind != TerminalFailed || o.Failure != KindEarlyEOF {
			t.Fatalf("%+v", o)
		}
	})
}

// A sidecar that records a size refuses an offer without one, and the
// sized completion checks refuse an unsized state outright.
func TestUnsizedAgainstASizedSidecar(t *testing.T) {
	w := newWorld(t, rand.New(rand.NewPCG(39, 40)), 1000, 64)
	w.offer.NoSize, w.offer.Size = true, 0
	w.start(1)
	w.step(Input{Kind: InPreflight, OK: true, SidecarSize: 1000, HasSidecarSize: true})
	w.step(Input{Kind: InRequestSent})
	w.step(Input{Kind: InOffer, Offer: w.offer, FromBot: true})
	if o, _ := w.s.Outcome(); o.Kind != TerminalFailed || o.Failure != KindSizeChanged {
		t.Fatalf("%+v", o)
	}
	s := State{haveOffer: true, unsized: true, offer: OfferInfo{NoSize: true}}
	if completionChecks[0].ok(&s, &Input{}, &Params{}) {
		t.Fatal("check 1 passes for an unsized offer")
	}
}

func TestMinimumRate(t *testing.T) {
	setup := func(t *testing.T, window time.Duration, perWindow uint64) *world {
		w := newWorld(t, rand.New(rand.NewPCG(41, 42)), 1000, 64)
		w.p.RateWindow, w.p.RateBytes = window, perWindow
		w.start(1)
		for _, in := range []Input{{Kind: InPreflight, OK: true}, {Kind: InRequestSent},
			{Kind: InOffer, Offer: w.offer, FromBot: true}, {Kind: InVerdict, OK: true}, {Kind: InSocketReady}} {
			w.step(in)
		}
		return w
	}
	t.Run("trickle fails", func(t *testing.T) {
		w := setup(t, time.Second, 100)
		w.bytesIn(w.src[:60])
		w.drainJobs()
		if !w.fire(TimerRate) {
			t.Fatal("no rate timer")
		}
		if o, _ := w.s.Outcome(); o.Kind != TerminalFailed || o.Failure != KindTooSlow || o.Retry != RetryResumable {
			t.Fatalf("%+v", o)
		}
	})
	t.Run("enough goes on, window by window", func(t *testing.T) {
		w := setup(t, time.Second, 100)
		w.bytesIn(w.src[:100])
		w.drainJobs()
		w.fire(TimerRate)
		if w.s.kind != StateReceiving || !w.timers[TimerRate].armed {
			t.Fatalf("%v, rate timer armed %v", w.s.kind, w.timers[TimerRate].armed)
		}
		w.bytesIn(w.src[100:150]) // the next window brings too little
		w.drainJobs()
		w.fire(TimerRate)
		if o, _ := w.s.Outcome(); o.Failure != KindTooSlow {
			t.Fatalf("%+v", o)
		}
	})
	t.Run("stops once every byte is in", func(t *testing.T) {
		w := setup(t, time.Second, 100)
		w.bytesIn(w.src[:1000])
		w.drainJobs()
		if w.s.kind != StateDraining || w.timers[TimerRate].armed {
			t.Fatalf("%v, rate timer armed %v", w.s.kind, w.timers[TimerRate].armed)
		}
	})
	t.Run("off by default", func(t *testing.T) {
		w := setup(t, 0, 0)
		if w.timers[TimerRate].armed {
			t.Fatal("rate timer armed without a minimum rate")
		}
	})
}
