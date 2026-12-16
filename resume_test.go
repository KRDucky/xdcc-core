// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/proto"
)

// resumeRig is a rig whose bot stalls the first transfer at 100,000 bytes,
// with a partial left by cancelling it. Later requests get the whole file.
func resumeRig(t *testing.T, opts ...rigOpt) (*rig, sim.Content) {
	t.Helper()
	return resumeRigWith(t, sim.Seeded(50, 400_000), 100_000, nil, opts...)
}

// resumeRigWith stalls the first transfer of content at stall, cancels it,
// and applies later to every later transfer.
func resumeRigWith(t *testing.T, content sim.Content, stall uint64, later []sim.Fault, opts ...rigOpt) (*rig, sim.Content) {
	t.Helper()
	opts = append([]rigOpt{func(c *Config) {
		c.Timeouts.Stall = time.Minute
		c.Timeouts.Checkpoint = 10 * time.Millisecond
	}}, opts...)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults: append([]sim.Fault{{Kind: sim.FaultStallAt, Offset: stall, Attempt: 1}}, later...)}, opts...)
	seedPartial(t, r, stall)
	return r, content
}

// seedPartial requests pack 1 from a bot that stalls its first transfer at
// stall, and cancels it there, leaving a partial.
func seedPartial(t *testing.T, r *rig, stall uint64) {
	t.Helper()
	first := r.request(1)
	waitState(t, first, StateReceiving)
	deadline := time.Now().Add(10 * time.Second)
	for first.Status().Progress.Position < stall && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	first.Cancel()
	if o := wait(t, first, 5*time.Second); o.Kind != TerminalCancelled {
		t.Fatal(o.Kind)
	}
	select {
	case <-first.taskDone: // its last checkpoint has run
	case <-time.After(5 * time.Second):
		t.Fatal("task did not end")
	}
	p, err := r.c.Partials(context.Background())
	if err != nil || len(p) != 1 || p[0].Length == 0 {
		t.Fatalf("no partial: %+v %v", p, err)
	}
	r.botEnded(1)
}

func resumed(items []EventItem) bool { return count(items, EventResumeRequested) > 0 }

// A2 and M7: a partial left by an earlier transfer is resumed by a new one,
// in the same process and from a new process on the same directory.
func TestResumeAcrossRequests(t *testing.T) {
	r, content := resumeRig(t)
	tr := r.request(1)
	items := collect(tr)
	r.mustComplete(tr, content)
	if !resumed(<-items) {
		t.Fatal("started from zero")
	}

	r2, content2 := resumeRig(t)
	r2.c.Shutdown(context.Background(), ShutdownGraceful) // the first process exits
	other := r2.second("me2")
	bot, _ := proto.ParseBotNick([]byte("Bot"))
	tr2, err := other.Request(context.Background(), NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: 1}))
	if err != nil {
		t.Fatal(err)
	}
	items2 := collect(tr2)
	if o := wait(t, tr2, 10*time.Second); o.Kind != TerminalCompleted {
		p, _ := other.Partials(context.Background())
		t.Fatalf("%v %v %+v", o.Kind, o.Err(), p)
	}
	r2.mustComplete(tr2, content2)
	if !resumed(<-items2) {
		t.Fatal("new process started from zero")
	}
}

// ResumeAsk, with the name known before the request (preflight) and learnt
// from the offer: each decision does what it says, with no subscriber.
func TestResumeAsk(t *testing.T) {
	for _, known := range []bool{true, false} {
		for _, d := range []ResumeDecision{DecideResume, DecideRestartFromZero, DecideAbort} {
			name := d.String()
			if known {
				name += " name known"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r, content := resumeRig(t, func(c *Config) { c.Resume = ResumeAsk() })
				var tr *Transfer
				if known {
					tr = r.request(1, func(p PackRequest) PackRequest { return p.WithFileName([]byte("file.bin")) })
				} else {
					tr = r.request(1)
				}
				waitState(t, tr, StateAwaitingDecision)
				st := tr.Status()
				if st.Decision.Length == 0 || st.Decision.ID != "file.bin" {
					t.Fatalf("%+v", st.Decision)
				}
				items := collect(tr)
				tr.DecideResume(d)
				switch d {
				case DecideAbort:
					if o := wait(t, tr, 5*time.Second); o.Kind != TerminalCancelled || o.Partial != PartialKept {
						t.Fatalf("%+v", o)
					}
					if p, _ := r.c.Partials(context.Background()); len(p) != 1 {
						t.Fatal("partial not kept")
					}
				default:
					r.mustComplete(tr, content)
					got := <-items
					if resumed(got) != (d == DecideResume) {
						t.Fatalf("%v: resumed %v", d, resumed(got))
					}
				}
				if tr.Status().Decision != (PartialInfo{}) {
					t.Fatal("decision still shown")
				}
			})
		}
	}
}

// OT-12: ResumeAsk with no decision ends with ResumeDecisionTimeout and the
// partial kept. A decision given before it is asked for is used at once.
func TestResumeDecisionTimeout(t *testing.T) {
	r, _ := resumeRig(t, func(c *Config) {
		c.Resume = ResumeAsk()
		c.Timeouts.Decision = 200 * time.Millisecond
	})
	start := time.Now()
	o := wait(t, r.request(1), 5*time.Second)
	if o.Kind != TerminalFailed || o.Failure.Kind != KindResumeDecisionTimeout || o.Failure.Partial == nil || o.Failure.Partial.Length == 0 {
		t.Fatalf("%v %+v", o.Kind, o.Failure)
	}
	if d := time.Since(start); d < 200*time.Millisecond {
		t.Fatalf("timed out after %v", d)
	}
	var te *TransferError
	if !errors.As(o.Err(), &te) || te.Kind != KindResumeDecisionTimeout {
		t.Fatal(o.Err())
	}
	if p, _ := r.c.Partials(context.Background()); len(p) != 1 {
		t.Fatal("partial not kept")
	}

	r2, content := resumeRig(t, func(c *Config) { c.Resume = ResumeAsk() })
	tr := r2.request(1)
	tr.DecideResume(DecideResume)
	r2.mustComplete(tr, content)
}

// ResumeNever: an existing partial fails the request with KindHeld and is
// left unchanged; a per-request policy overrides the client's.
func TestResumeNever(t *testing.T) {
	r, content := resumeRig(t, func(c *Config) { c.Resume = ResumeNever() })
	before, _ := r.c.Partials(context.Background())
	o := wait(t, r.request(1), 5*time.Second)
	if o.Kind != TerminalFailed || o.Failure.Kind != KindHeld || o.Failure.Partial == nil {
		t.Fatalf("%v %+v", o.Kind, o.Failure)
	}
	after, _ := r.c.Partials(context.Background())
	if len(after) != 1 || after[0] != before[0] {
		t.Fatalf("partial changed: %+v -> %+v", before, after)
	}
	tr := r.request(1, func(p PackRequest) PackRequest { return p.WithResumePolicy(ResumeAuto(0)) })
	items := collect(tr)
	r.mustComplete(tr, content)
	if !resumed(<-items) {
		t.Fatal("per-request ResumeAuto did not resume")
	}
}

func TestResumeNames(t *testing.T) {
	for d := range resumeDecisionCount + 1 {
		if d.String() == "" {
			t.Fatal(d)
		}
	}
	for _, p := range []ResumePolicy{{}, ResumeAuto(1), ResumeNever(), ResumeAsk()} {
		if p.String() == "" {
			t.Fatal(p)
		}
	}
	if StateAwaitingDecision.String() != "awaiting decision" || EventResumeDecisionRequired.String() != "resume decision required" {
		t.Fatal("names")
	}
	var tr Transfer
	tr.decide = make(chan struct{}, 1)
	tr.DecideResume(resumeDecisionCount) // ignored
	if _, ok := tr.storedDecision(); ok {
		t.Fatal("unknown decision stored")
	}
}

// A held partial goes to the host under ResumeAsk, which may restart it but
// not resume it; under the default policy it stays held (§7.9).
func TestHeldPartialDecision(t *testing.T) {
	content := sim.Seeded(68, 200_000)
	orphan := func(t *testing.T) *rig {
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}},
			func(c *Config) { c.NoRetry = true })
		// A partial with no sidecar, as a kill during creation leaves.
		if err := os.WriteFile(filepath.Join(r.dir, "file.bin.xdccpart"), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		return r
	}
	t.Run("auto keeps it held", func(t *testing.T) {
		r := orphan(t)
		o := wait(t, r.request(1), 10*time.Second)
		if o.Kind != TerminalFailed || o.Failure.Kind != KindHeld {
			t.Fatalf("%v %v", o.Kind, o.Err())
		}
	})
	t.Run("ask, resume refused", func(t *testing.T) {
		r := orphan(t)
		tr := r.request(1, func(p PackRequest) PackRequest { return p.WithResumePolicy(ResumeAsk()) })
		waitState(t, tr, StateAwaitingDecision)
		if d := tr.Status().Decision; d.Held != HeldOrphan {
			t.Fatalf("decision %+v", d)
		}
		tr.DecideResume(DecideResume)
		o := wait(t, tr, 10*time.Second)
		if o.Kind != TerminalFailed || o.Failure.Kind != KindHeld {
			t.Fatalf("%v %v", o.Kind, o.Err())
		}
		if b, _ := os.ReadFile(filepath.Join(r.dir, "file.bin.xdccpart")); string(b) != "stale" {
			t.Fatal("held partial changed")
		}
	})
	t.Run("ask, restart", func(t *testing.T) {
		r := orphan(t)
		tr := r.request(1, func(p PackRequest) PackRequest { return p.WithResumePolicy(ResumeAsk()) })
		waitState(t, tr, StateAwaitingDecision)
		tr.DecideResume(DecideRestartFromZero)
		r.mustComplete(tr, content)
	})
}

// A sender that has answered RESUME in this transfer supports it, so one
// ACCEPT that comes too late later is not taken for a 1994 sender: the next
// attempt resumes, keeping the partial, rather than starting from zero.
func TestLateAcceptAfterResumeKeepsPartial(t *testing.T) {
	r, content := resumeRigWith(t, sim.Seeded(97, 400_000), 100_000, []sim.Fault{
		{Kind: sim.FaultCloseAt, Offset: 200_000, Attempt: 2}, // resumed, then FIN early
		{Kind: sim.FaultIgnoreResume, Attempt: 3},             // no ACCEPT in time
	}, func(c *Config) { c.Timeouts.Accept = 300 * time.Millisecond })
	tr := r.request(1)
	items := collect(tr)
	o := r.mustComplete(tr, content)
	if o.Completed.Attempts != 3 {
		t.Fatalf("%d attempts, want 3", o.Completed.Attempts)
	}
	if n := count(<-items, EventResumeRequested); n != 3 {
		t.Fatalf("%d RESUMEs, want 3: the attempt after the late ACCEPT restarted from zero", n)
	}
}
