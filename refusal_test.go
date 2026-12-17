// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/sim"
)

// F15 (owner decision, 2026-12-17): a refusal notice while a RESUME waits
// ends the transfer as the same notice does while the offer is awaited.
// It only moved the accept deadline, so the attempt failed later as a
// retryable AcceptTimeout and spent the retries on a bot that had refused.

// resumeSent returns a channel that receives the time of the transfer's
// first RESUME, or is closed without one when its events end.
func resumeSent(tr *Transfer) <-chan time.Time {
	ch := make(chan time.Time, 1)
	go func() {
		defer close(ch)
		for it := range tr.Events(context.Background()) {
			if it.Kind == ItemEvent && it.Event.Kind == EventResumeRequested {
				ch <- time.Now()
				return
			}
		}
	}()
	return ch
}

// The bot answers the RESUME with a refusal and no ACCEPT. The transfer
// fails with the refusal's kind at once, well before the accept timeout,
// is not retried, and keeps the partial it found (R21).
func TestResumeRefusalEndsTransfer(t *testing.T) {
	const accept = 5 * time.Second
	for _, c := range []struct {
		name, text string
		kind       ErrorKind
	}{
		{"locked", "** XDCC SEND denied, this pack is locked", KindBotDenied},
		{"invalid", "** Invalid Pack Number, Try Again", KindInvalidPack},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, _ := lateRig(t, 130, sim.BotConfig{Reminders: []time.Duration{}}, []sim.Fault{
				{Kind: sim.FaultResumeNotice, Text: c.text, Attempt: 2},
				{Kind: sim.FaultIgnoreResume, Attempt: 2},
			}, func(cf *Config) {
				cf.Timeouts.Accept = accept
				cf.Retry = RetryPolicy{Base: time.Millisecond, Cap: time.Millisecond, MaxAttempts: 5}
			})
			tr := r.request(1)
			items := collect(tr)
			sent := resumeSent(tr)
			o := wait(t, tr, 30*time.Second)
			ended := time.Now()
			failedWith(t, o, c.kind)
			if o.Failure.Retry != RetryNever {
				t.Fatalf("retry class %v", o.Failure.Retry)
			}
			at, ok := <-sent
			if !ok {
				t.Fatal("no RESUME")
			}
			if d := ended.Sub(at); d >= accept/2 {
				t.Fatalf("failed %v after the RESUME: the refusal waited for the accept timeout", d)
			}
			got := <-items
			if n := count(got, EventRetrying); n != 0 {
				t.Fatalf("%d retries", n)
			}
			if n := count(got, EventResumeRequested); n != 1 {
				t.Fatalf("%d RESUMEs", n)
			}
			if o.Failure.Partial == nil || o.Failure.Partial.Length < 100_000 {
				t.Fatalf("partial in the outcome: %+v", o.Failure.Partial)
			}
			if p, _ := r.c.Partials(context.Background()); len(p) != 1 || p[0].Length < 100_000 {
				t.Fatalf("partial lost: %+v", p)
			}
			if _, err := os.Stat(filepath.Join(r.dir, "file.bin")); err == nil {
				t.Fatal("published")
			}
		})
	}
}

// A notice that is not a refusal, in answer to the RESUME and after the
// accept deadline would have passed without it, still only moves the
// deadline (M12): the ACCEPT behind it is taken and the transfer resumes.
func TestResumeInformationalNoticeExtendsWait(t *testing.T) {
	const accept = 500 * time.Millisecond
	for _, c := range []struct{ name, text string }{
		{"pending", "** You have a DCC pending, Set your client to receive the transfer."},
		{"queued", `Added you to the main queue for pack 1 ("file.bin") in position 1.`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, content := lateRig(t, 131, sim.BotConfig{Reminders: []time.Duration{}}, []sim.Fault{
				{Kind: sim.FaultResumeNotice, Text: c.text, Delay: accept - 100*time.Millisecond, Attempt: 2},
				{Kind: sim.FaultLateAccept, Delay: accept + 150*time.Millisecond, Attempt: 2},
			}, func(cf *Config) { cf.Timeouts.Accept = accept })
			tr := r.request(1)
			items := collect(tr)
			o := r.mustComplete(tr, content)
			got := <-items
			resumedOnce(t, o, got)
			if count(got, EventBotNotice)+count(got, EventQueued) == 0 {
				t.Fatal("the notice was not seen")
			}
		})
	}
}

// A refusal left in the mailbox by an earlier request (R1) is stale: it
// reaches no attempt's machine, so it cannot end the attempt whose RESUME
// waits. Attempt 1 is reset; while attempt 2's RESUME waits, refusals
// stamped with attempt 1's request and with the wait between requests
// arrive before the ACCEPT. The transfer completes in attempt 2.
func TestStaleRefusalDuringResume(t *testing.T) {
	content := sim.Seeded(132, 300_000)
	var tp atomic.Pointer[Transfer]
	resumes := 0
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike,
		Packs:  []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults: []sim.Fault{{Kind: sim.FaultResetAt, Offset: 100_000, Attempt: 1}}},
		func(c *Config) {
			c.Timeouts.Checkpoint = 10 * time.Millisecond
			c.Retry = RetryPolicy{Base: time.Millisecond, Cap: time.Millisecond, MaxAttempts: 5}
			c.taskHook = func(k machine.ActionKind) {
				if k != machine.ActSendResume {
					return
				}
				if resumes++; resumes != 1 {
					return
				}
				// On the task, as the attempt enters ResumeRequested.
				tr := tp.Load()
				text := []byte("** XDCC SEND denied, this pack is locked")
				tr.deliver(mail{kind: mailNotice, gen: tr.reqGen - 1, text: text})
				tr.deliver(mail{kind: mailNotice, gen: tr.reqGen, idle: true, text: text})
			}
		})
	tr := r.request(1)
	tp.Store(tr)
	items := collect(tr)
	o := r.mustComplete(tr, content)
	if resumes != 1 {
		t.Fatalf("%d RESUMEs", resumes)
	}
	if o.Completed.Attempts != 2 {
		t.Fatalf("%d attempts", o.Completed.Attempts)
	}
	got := <-items
	if n := count(got, EventResumeAccepted); n != 1 {
		t.Fatalf("%d ACCEPTs", n)
	}
	if n := count(got, EventBotNotice); n < 2 {
		t.Fatalf("%d notices reported, want the 2 stale ones", n)
	}
}
