// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import (
	"math/rand/v2"
	"testing"
	"time"
)

// A bot that alternates "queued" and "sending you queued pack" notices, a
// slowloris on the IRC side, cannot hold a transfer for ever: the queue
// wait runs from the first queue notice of the attempt, and staying out of
// the queue is bounded by the offer wait. Before M9 each queue notice
// restarted the full queue wait.
func TestQueueWaitSurvivesToggling(t *testing.T) {
	w := newWorld(t, rand.New(rand.NewPCG(43, 44)), 1000, 64)
	w.p.QueueWait, w.p.OfferWait = 10*time.Second, 60*time.Second
	w.start(1)
	w.step(Input{Kind: InPreflight, OK: true})
	w.step(Input{Kind: InRequestSent})
	var deadline time.Duration
	for i := 0; ; i++ {
		acts := w.step(Input{Kind: InNotice, Hint: HintQueued})
		if w.s.kind == StateFailed {
			if o, _ := w.s.Outcome(); o.Failure != KindQueueTimeout || w.now < deadline {
				t.Fatalf("%+v at %v, deadline %v", o, w.now, deadline)
			}
			return
		}
		for _, a := range acts {
			if a.Kind != ActSetTimer || a.Timer != TimerQueue {
				continue
			}
			if i == 0 {
				deadline = a.At
			} else if a.At != deadline {
				t.Fatalf("toggle %d moved the queue deadline from %v to %v", i, deadline, a.At)
			}
		}
		if i > 10 {
			t.Fatalf("still queued at %v, deadline %v", w.now, deadline)
		}
		w.step(Input{Kind: InNotice, Hint: HintSlotOpen})
		w.now += 4 * time.Second
	}
}
