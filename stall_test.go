// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/internal/store"
)

// The second 24-hour soak stopped after 3 h 16 min on a flood run of 4,177
// bytes that sat in Verifying on attempt 2 for the flood's whole 10 s wait
// (docs/M9_REPORT.md). This replays that run with the storage stall that
// produced it, and shows it is no hang. Then a stalled fsync while the
// first partial's sidecar was written ran on the transfer task and outlasted
// the bot's connect wait, so attempt 1 failed to connect. The open is now a
// job the task does not wait for (R4): the attempt connects at once and
// receives the whole file while the fsync stalls, and the stall timer waits
// for the disk instead of blaming the sender. Its finalize fsync stalls too,
// and the F0 sync runs while the public state is still Verifying (the gate
// is claimed after it). When the disk answers, the transfer completes on
// its first attempt. The soak's flood wait treats every state from
// Receiving to publication as progress (floodReady).
func TestStorageStallDuringRetryIsNotAHang(t *testing.T) {
	content := sim.Seeded(9, 4177)
	cp4, cp4In := make(chan struct{}), make(chan struct{})
	f0, f0In := make(chan struct{}), make(chan struct{})
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, ConnectWait: 300 * time.Millisecond,
		Packs:  []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults: []sim.Fault{{Kind: sim.FaultSlow, N: 8 << 10, Delay: time.Millisecond}}},
		func(c *Config) {
			// The soak's timeouts and retry policy.
			c.Timeouts = Timeouts{Offer: 2 * time.Second, Connect: 2 * time.Second, Stall: 300 * time.Millisecond,
				DrainGrace: 500 * time.Millisecond, Accept: 300 * time.Millisecond}
			c.Retry = RetryPolicy{Base: 20 * time.Millisecond, Cap: 100 * time.Millisecond, MaxAttempts: 4, ProgressReset: 1,
				AfterDelayBase: 50 * time.Millisecond, BotBudget: 6, BotWindow: time.Minute}
			c.failpoints = []store.Failpoint{
				{Step: store.StepCP4, Mode: store.FailBlock, Times: 1, Release: cp4, Entered: cp4In},
				{Step: store.StepF0, Mode: store.FailBlock, Times: 1, Release: f0, Entered: f0In},
			}
		})
	tr := r.request(1)
	reached := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s never reached, status %+v", what, tr.Status())
		}
	}

	// The first sidecar's fsync stalls; the attempt connects and receives
	// the whole file meanwhile, past the bot's connect wait and the stall
	// timer, without failing.
	reached(cp4In, "the first sidecar's fsync")
	connected := func() bool {
		for _, e := range r.bot.Trace() {
			if e.Kind == "connect" {
				return true
			}
		}
		return false
	}
	deadline := time.Now().Add(10 * time.Second)
	for !connected() {
		if time.Now().After(deadline) {
			t.Fatalf("no connection while the open stalls, status %+v", tr.Status())
		}
		time.Sleep(time.Millisecond)
	}
	// Hold the disk for twice the stall wait and past the bot's connect
	// wait: the attempt must survive it.
	for until := time.Now().Add(700 * time.Millisecond); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
		if st := tr.Status(); st.Attempt != 1 || st.State.Terminal() || st.State == StateRetryWait {
			t.Fatalf("status %+v while the open stalls", st)
		}
	}
	close(cp4)

	// The first attempt writes everything and stalls in the finalize fsync.
	reached(f0In, "the finalize fsync")
	st := tr.Status()
	want := Status{State: StateVerifying, Attempt: 1, Name: "file.bin",
		Progress: Progress{Position: 4177, Size: 4177, NewBytes: 4177}}
	if st != want {
		t.Fatalf("status %+v, want %+v", st, want)
	}
	if !floodReady(st.State) {
		t.Fatal("the soak's flood wait does not take Verifying as progress")
	}
	if _, done := tr.Outcome(); done {
		t.Fatal("an outcome while the finalize fsync is blocked")
	}

	close(f0)
	o := r.mustComplete(tr, content)
	if o.Completed.Attempts != 1 {
		t.Fatalf("%d attempts", o.Completed.Attempts)
	}
}
