// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import (
	"math/rand/v2"
	"testing"
)

// TestRandomisedMultiAttempt ports the randomised runs of
// docs/research/accounting_check.py through Step: an honest bot and sender,
// a sender that stops at a random point, random checkpoint timers, and a tail
// beyond D garbled between attempts. Every transfer must complete with the
// source's bytes, and D must never decrease.
func TestRandomisedMultiAttempt(t *testing.T) {
	runs := 4000
	if testing.Short() {
		runs = 400
	}
	rng := rand.New(rand.NewPCG(20261031, 0))
	var completed, attempts, checkpoints int
	for range runs {
		z := rng.IntN(4001)
		o := [...]uint64{0, 1, 16, 64, 5000}[rng.IntN(5)]
		w := newWorld(t, rng, z, o)
		w.digest = rng.IntN(2) == 0
		out, n := w.transfer(6)
		attempts += int(n)
		checkpoints += int(w.D)
		if out.Kind != TerminalCompleted {
			t.Fatalf("Z %d O %d: transfer ended %v %v after %d attempts", z, o, out.Kind, out.Failure, n)
		}
		completed++
	}
	t.Logf("%d runs completed in %d attempts", completed, attempts)
}

// TestInvariantSequences runs 100,000 transfers with every fault the world
// can inject: forged IRC and DCC inputs, a lying sender, worker failures,
// sync failures, failed F0, unknown publication, and host cancellation.
// checkStep checks every step; the world checks D, the durable prefix, and
// the bytes of every Completed transfer.
func TestInvariantSequences(t *testing.T) {
	runs := 100000
	if testing.Short() {
		runs = 5000
	}
	rng := rand.New(rand.NewPCG(7, 20261215))
	outcomes := map[string]int{}
	for i := range runs {
		z := rng.IntN(1500)
		if i%10 == 0 {
			z = rng.IntN(8)
		}
		o := [...]uint64{0, 1, 16, 64, 5000}[rng.IntN(5)]
		w := newWorld(t, rng, z, o)
		w.digest = rng.IntN(5) != 0
		w.p.DigestRequired = w.digest && rng.IntN(2) == 0
		w.offer.Passive = rng.IntN(4) == 0
		if w.offer.Passive {
			w.offer.Port, w.offer.Token = 0, rng.Uint64()
		}
		w.faults = faults{
			chunk:      pick(rng, 0, 0.002),
			sync:       pick(rng, 0, 0.01),
			verifySync: pick(rng, 0, 0.05),
			finalize:   pick(rng, 0, 0.3),
			chaos:      pick(rng, 0, 0.02),
			cancel:     pick(rng, 0, 0.001),
		}
		if rng.IntN(20) == 0 && z > 0 {
			// Corrupt the trusted region before a resume: only a digest or
			// the overlap can see it.
			w.disk = append([]byte(nil), w.src[:rng.IntN(z)]...)
			w.D = uint64(len(w.disk))
			if w.D > 0 {
				w.disk[rng.IntN(int(w.D))] ^= 1
				w.bitrot = true
			}
		}
		out, _ := w.transfer(8)
		key := out.Kind.String()
		if out.Kind == TerminalFailed {
			key += ": " + out.Failure.String()
		}
		outcomes[key]++
	}
	if outcomes["completed"] < runs/4 {
		t.Errorf("only %d of %d transfers completed; the faults are too dense to test much", outcomes["completed"], runs)
	}
	t.Logf("outcomes: %v", outcomes)
}

func pick(rng *rand.Rand, zero, p float64) float64 {
	if rng.IntN(3) == 0 {
		return zero
	}
	return p
}
