// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/internal/store"
	"github.com/KRDucky/xdcc-core/proto"
)

// R4: a Cancel while the open stalls on the disk is served at once. The
// open ran on the transfer task, so its outcome waited for the disk.
func TestCancelDuringSlowOpenIsPrompt(t *testing.T) {
	release, entered := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, withFailpoints(
		store.Failpoint{Step: store.StepCP4, Mode: store.FailBlock, Release: release, Entered: entered, Times: 1}))
	tr := r.request(1)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the first sidecar's fsync not reached")
	}
	if d := tr.Cancel(); d != CancelAccepted {
		t.Fatalf("cancel: %v", d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	o, err := tr.Wait(ctx)
	if err != nil {
		t.Fatalf("no outcome while the disk stalls: %+v", tr.Status())
	}
	if o.Kind != TerminalCancelled {
		t.Fatalf("outcome %v", o.Kind)
	}
	close(release)
}

// R1, R2: mail left for no request of the next attempt fails nothing. A
// link-down and an offer that arrive after attempt 1 gave up were read by
// attempt 2 after its own request: the link-down failed it as LinkLost,
// and the offer was taken as its first, sending RESUME to a dead port;
// the bot's real offer then failed the transfer as OfferChanged.
func TestStaleMailBetweenAttempts(t *testing.T) {
	content := sim.Seeded(41, 300_000)
	var tp atomic.Pointer[Transfer]
	var r *rig
	requests := 0
	r = newRig(t, sim.BotConfig{Profile: sim.IrofferLike,
		Packs:  []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults: []sim.Fault{{Kind: sim.FaultResetAt, Offset: 100_000, Attempt: 1}}},
		func(c *Config) {
			c.Retry = RetryPolicy{Base: time.Millisecond, Cap: time.Millisecond, MaxAttempts: 5}
			c.taskHook = func(k machine.ActionKind) {
				if k != machine.ActSendRequest {
					return
				}
				if requests++; requests != 2 {
					return
				}
				// Attempt 1 has failed and attempt 2 is about to send its
				// request. A link-down, and a late offer of the same file
				// on a dead port, reach the mailbox first.
				tp.Load().deliver(mail{kind: mailLinkDown})
				r.srv.InjectRaw("me", []byte(":Bot!bot@sim PRIVMSG me :\x01DCC SEND file.bin 2130706433 1 300000\x01\r\n"))
				r.drained("stale")
			}
		})
	tr := r.request(1)
	tp.Store(tr)
	o := r.mustComplete(tr, content)
	if requests < 2 {
		t.Fatal("attempt 2 never ran")
	}
	if o.Completed.Attempts != 2 {
		t.Fatalf("%d attempts", o.Completed.Attempts)
	}
}

// R5, R6: a storage failure carries its cause, and the partial it keeps.
func TestStorageFailureCarriesCauseAndPartial(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, withFailpoints(
		store.Failpoint{Step: store.StepWrite, Mode: store.FailBefore, Err: os.ErrPermission, Skip: 1, Times: 1}))
	tr := r.request(1)
	o := wait(t, tr, 30*time.Second)
	if o.Kind != TerminalFailed {
		t.Fatalf("outcome %v", o.Kind)
	}
	var te *TransferError
	if !errors.As(o.Err(), &te) || te.Kind != KindStorage {
		t.Fatalf("err %v", o.Err())
	}
	if !errors.Is(o.Err(), os.ErrPermission) {
		t.Fatalf("errors.Is does not reach the cause: %v", o.Err())
	}
	if te.Partial == nil || te.Partial.ID != "file.bin" || te.Partial.Length == 0 {
		t.Fatalf("partial %+v", te.Partial)
	}
}

// F1: an F0 failure ends the transfer Failed, not Cancelled: nothing
// cancelled it.
func TestF0FailureIsFailed(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, withFailpoints(
		store.Failpoint{Step: store.StepF0, Mode: store.FailBefore, Err: errors.New("EIO"), Times: 1}))
	tr := r.request(1)
	o := wait(t, tr, 30*time.Second)
	if o.Kind != TerminalFailed || o.Failure.Kind != KindDurabilityFailed {
		t.Fatalf("outcome %v %v", o.Kind, o.Err())
	}
	if _, err := os.Stat(filepath.Join(r.dir, "file.bin")); !os.IsNotExist(err) {
		t.Fatal("published")
	}
}

// R12: once the worker claims the gate, Status says Finalizing, the state
// in which Cancel answers TooLate.
func TestStatusFinalizingAtClaim(t *testing.T) {
	release, entered := make(chan struct{}), make(chan struct{})
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, withFailpoints(
		store.Failpoint{Step: store.StepF2Rename, Mode: store.FailBlock, Release: release, Entered: entered, Times: 1}))
	tr := r.request(1)
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("F2 not reached")
	}
	if st := tr.Status(); st.State != StateFinalizing {
		close(release)
		t.Fatalf("status %v during F2", st.State)
	}
	if d := tr.Cancel(); d != CancelTooLate {
		close(release)
		t.Fatalf("cancel: %v", d)
	}
	close(release)
	if o := wait(t, tr, 10*time.Second); o.Kind != TerminalCompleted {
		t.Fatalf("outcome %v", o.Kind)
	}
}

// R13: a panic in the host's dial function fails the transfer as Internal,
// a bug, not as a connect failure retried until it runs out.
func TestDialPanicIsInternal(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike}, func(c *Config) {
		c.Dial = func(context.Context, string, string) (net.Conn, error) { panic("host bug") }
	})
	tr := r.request(1)
	o := wait(t, tr, 30*time.Second)
	if o.Kind != TerminalFailed || o.Failure.Kind != KindInternal {
		t.Fatalf("outcome %v %v", o.Kind, o.Err())
	}
	if o.Failure.Retry != RetryNever {
		t.Fatalf("retry %v", o.Failure.Retry)
	}
}

// R9: Shutdown closes the download directory; Partials refuses afterwards.
func TestShutdownClosesStore(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike})
	if _, err := r.c.Partials(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.c.Shutdown(context.Background(), ShutdownGraceful); err != nil {
		t.Fatal(err)
	}
	if _, err := r.c.Partials(context.Background()); err == nil {
		t.Fatal("Partials after Shutdown")
	}
}

// F9: CancelAndDiscard between attempts deletes the transfer's own partial
// through a storage worker, and leaves another transfer's for the host.
// It was always reported DiscardPending, with the partial kept.
func TestDiscardBetweenAttempts(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike,
		Faults: []sim.Fault{{Kind: sim.FaultResetAt, Offset: 100_000}}},
		func(c *Config) { c.NoRetry = true })
	tr := r.request(1)
	if o := wait(t, tr, 30*time.Second); o.Kind != TerminalFailed {
		t.Fatalf("outcome %v", o.Kind)
	}
	r.botEnded(1)
	for _, c := range []struct {
		name string
		pack uint32
		want PartialDisposition
	}{{"another pack's", 2, PartialDiscardPending}, {"ours", 1, PartialDiscarded}} {
		t.Run(c.name, func(t *testing.T) {
			tr.mu.Lock()
			name, req := tr.name, tr.lastReq
			tr.mu.Unlock()
			req.Pack = c.pack
			t2 := &Transfer{c: r.c, req: tr.req, name: name, lastReq: req}
			t2.sh.Gate.Close(true)
			t2.discardBetweenAttempts()
			if t2.discarded != c.want {
				t.Fatalf("disposition %v", t2.discarded)
			}
			_, err := os.Stat(filepath.Join(r.dir, "file.bin.xdccpart"))
			if kept := err == nil; kept != (c.want != PartialDiscarded) {
				t.Fatalf("partial kept %v", kept)
			}
		})
	}
}

// R21: a partial that existed before the transfer is not deleted when the
// bot does not answer RESUME: the next attempt resumes it again, and the
// failure is final with the partial kept. It was deleted and downloaded
// again, against ResumePolicy's promise.
func TestAcceptTimeoutKeepsPreexistingPartial(t *testing.T) {
	content := sim.Seeded(42, 300_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike,
		Packs:  []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults: []sim.Fault{{Kind: sim.FaultResetAt, Offset: 150_000, Attempt: 1}, {Kind: sim.FaultIgnoreResume}}},
		func(c *Config) {
			c.Timeouts.Accept = 200 * time.Millisecond
			c.NoRetry = true
		})
	if o := wait(t, r.request(1), 30*time.Second); o.Kind != TerminalFailed {
		t.Fatalf("first transfer: %v", o.Kind)
	}
	r.botEnded(1)
	// A second client on the directory, one retry: the partial is not this
	// transfer's own.
	r.cfg.NoRetry = false
	r.cfg.Retry.MaxAttempts = 1
	c2 := r.second("me2")
	bot, _ := proto.ParseBotNick([]byte("Bot"))
	tr, err := c2.Request(context.Background(), NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: 1}))
	if err != nil {
		t.Fatal(err)
	}
	o := wait(t, tr, 30*time.Second)
	if o.Kind != TerminalFailed {
		t.Fatalf("outcome %v", o.Kind)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "file.bin")); err == nil {
		t.Fatal("downloaded again from zero")
	}
	info, err := os.Stat(filepath.Join(r.dir, "file.bin.xdccpart"))
	if err != nil || info.Size() < 100_000 {
		t.Fatalf("partial: %v %v", info, err)
	}
}

// R15: a Cancel racing the commit of a failure answers AlreadyFinished once
// the task has closed the gate for it, never Accepted for a transfer that
// ends Failed.
func TestCancelAfterFailureClose(t *testing.T) {
	tr := &Transfer{stop: func() {}}
	if !tr.closeForFailure() {
		t.Fatal("the gate was not open")
	}
	if d := tr.cancel(false); d != CancelAlreadyFinished {
		t.Fatalf("cancel: %v", d)
	}
	tr2 := &Transfer{stop: func() {}}
	if d := tr2.cancel(true); d != CancelAccepted {
		t.Fatalf("cancel: %v", d)
	}
	if tr2.closeForFailure() {
		t.Fatal("a failure closed the gate a cancel had closed")
	}
	if d := tr2.cancel(false); d != CancelAccepted {
		t.Fatalf("a second cancel: %v", d)
	}
}

// R11: each zero field of a partly set RetryPolicy takes its default, but
// BotBudget, whose zero turns the budget off.
func TestRetryPolicyFieldDefaults(t *testing.T) {
	d := DefaultRetryPolicy()
	if got := (RetryPolicy{}).withDefaults(); got != d {
		t.Fatalf("zero policy: %+v", got)
	}
	got := RetryPolicy{BotBudget: 5}.withDefaults()
	if got.MaxAttempts != d.MaxAttempts || got.Base != d.Base || got.Cap != d.Cap || got.BotBudget != 5 {
		t.Fatalf("%+v", got)
	}
	got = RetryPolicy{MaxAttempts: 10}.withDefaults()
	if got.Base != d.Base || got.Cap != d.Cap || got.AfterDelayBase != d.AfterDelayBase || got.BotBudget != 0 {
		t.Fatalf("%+v", got)
	}
}

// R14: requests held for the link fail as LinkClosed when it closes for
// good, not as LinkDown, which was retried.
func TestHeldLinesFailClosed(t *testing.T) {
	s := newSession(nil)
	r := newLineReq(proto.OutboundLine{}, 0, true)
	s.hold(r)
	s.goDown(true)
	if err := <-r.reply; !errors.Is(err, errLinkClosed) {
		t.Fatalf("held request: %v", err)
	}
}

// R10: lines to the bot follow its NICK change.
func TestOutboundFollowsBotNick(t *testing.T) {
	bot, _ := proto.ParseBotNick([]byte("Bot"))
	tr := &Transfer{req: NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: 1}),
		mailbox: make(chan mail, mailboxCapacity), nudge: make(chan struct{}, 1)}
	s := newSession(nil)
	s.own = []byte("me")
	s.request(sessionReq{kind: reqRegister, t: tr})
	s.nickChange([]byte("Bot"), []byte("Bot|away"))
	if got := string(tr.bot().Bytes()); got != "Bot|away" {
		t.Fatalf("lines go to %q", got)
	}
}
