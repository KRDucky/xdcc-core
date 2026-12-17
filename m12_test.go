// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/proto"
)

// M12: a late ACCEPT under lag. In the M11 long-name cell iroffer-dinoex
// 3.34 logged "Resumed" as soon as the RESUME reached it, but its ACCEPT
// reached the receiver 57 s later through its paced output, past the 30 s
// accept timeout. The attempt failed, the next restarted from zero, and the
// retries met stale offers and "already requested". The accept wait now
// allows for the lag the bot shows (ARCHITECTURE.md §7.7).

// every returns n reminder times, step apart from step: a bot whose output
// keeps arriving while the ACCEPT waits in it.
func every(step time.Duration, n int) []time.Duration {
	out := make([]time.Duration, n)
	for i := range out {
		out[i] = step * time.Duration(i+1)
	}
	return out
}

// lateRig is resumeRigWith with a bot configuration of its own: a partial
// of 100,000 bytes of a 400,000-byte pack, and later faults from the
// resuming request on (the bot's attempt 2).
func lateRig(t *testing.T, seed uint64, bc sim.BotConfig, later []sim.Fault, opts ...rigOpt) (*rig, sim.Content) {
	t.Helper()
	content := sim.Seeded(seed, 400_000)
	bc.Profile = sim.IrofferLike
	bc.Packs = []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}
	bc.Faults = append([]sim.Fault{{Kind: sim.FaultStallAt, Offset: 100_000, Attempt: 1}}, later...)
	opts = append([]rigOpt{func(c *Config) {
		c.Timeouts.Stall = time.Minute
		c.Timeouts.Checkpoint = 10 * time.Millisecond
	}}, opts...)
	r := newRig(t, bc, opts...)
	seedPartial(t, r, 100_000)
	return r, content
}

// resumedOnce checks that the transfer completed in one attempt that
// resumed: one RESUME, its ACCEPT taken, no retry, so nothing restarted
// from zero.
func resumedOnce(t *testing.T, o TerminalState, items []EventItem) {
	t.Helper()
	if n := count(items, EventRetrying); n != 0 {
		var causes []string
		for _, it := range items {
			if it.Kind == ItemEvent && it.Event.Kind == EventRetrying {
				causes = append(causes, it.Event.Cause.String())
			}
		}
		t.Fatalf("%d retries (%s): the late ACCEPT was not waited for", n, strings.Join(causes, ", "))
	}
	if o.Completed.Attempts != 1 {
		t.Fatalf("%d attempts", o.Completed.Attempts)
	}
	if r, a := count(items, EventResumeRequested), count(items, EventResumeAccepted); r != 1 || a != 1 {
		t.Fatalf("%d RESUMEs, %d ACCEPTs, want 1 and 1", r, a)
	}
}

// The ACCEPT reaches the receiver after Timeouts.Accept, behind the bot's
// lagging output, which keeps arriving meanwhile ("DCC pending" reminders,
// as iroffer's in M11). The attempt waits for it and resumes.
func TestM12LateAcceptWhileBotTalks(t *testing.T) {
	const accept = 400 * time.Millisecond
	r, content := lateRig(t, 120, sim.BotConfig{Reminders: every(100*time.Millisecond, 30)},
		[]sim.Fault{{Kind: sim.FaultLateAccept, Delay: 2 * accept, Attempt: 2}},
		func(c *Config) { c.Timeouts.Accept = accept })
	tr := r.request(1)
	items := collect(tr)
	o := r.mustComplete(tr, content)
	resumedOnce(t, o, <-items)
}

// The bot's output lags as a whole: its offer came late, and its ACCEPT
// comes as late, after Timeouts.Accept, with nothing from the bot between.
// The first deadline allows for the lag the offer had.
func TestM12LateAcceptBehindOutputLag(t *testing.T) {
	const accept = 400 * time.Millisecond
	r, content := lateRig(t, 121, sim.BotConfig{OutputLag: 2 * accept, Reminders: []time.Duration{}}, nil,
		func(c *Config) { c.Timeouts.Accept = accept })
	tr := r.request(1)
	items := collect(tr)
	o := r.mustComplete(tr, content)
	resumedOnce(t, o, <-items)
}

// The wait is bounded: a bot that keeps talking but never answers the
// RESUME fails the attempt with KindAcceptTimeout 4 × Timeouts.Accept after
// the RESUME, not later; a silent one after Timeouts.Accept, as before.
func TestM12AcceptWaitBounded(t *testing.T) {
	const accept = 300 * time.Millisecond
	for _, c := range []struct {
		name     string
		bc       sim.BotConfig
		min, max time.Duration
	}{
		{"talking", sim.BotConfig{Reminders: every(50*time.Millisecond, 200)}, 4*accept - 50*time.Millisecond, 4*accept + time.Second},
		{"silent", sim.BotConfig{Reminders: []time.Duration{}}, accept - 50*time.Millisecond, 2 * accept},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, _ := lateRig(t, 122, c.bc, []sim.Fault{{Kind: sim.FaultIgnoreResume, Attempt: 2}},
				noRetry, func(cf *Config) { cf.Timeouts.Accept = accept })
			tr := r.request(1)
			sentCh := make(chan time.Time, 1)
			go func() {
				for it := range tr.Events(context.Background()) {
					if it.Kind == ItemEvent && it.Event.Kind == EventResumeRequested {
						sentCh <- time.Now()
						return
					}
				}
				close(sentCh)
			}()
			failedWith(t, wait(t, tr, 10*time.Second), KindAcceptTimeout)
			ended := time.Now()
			sent, ok := <-sentCh
			if !ok {
				t.Fatal("no RESUME")
			}
			if d := ended.Sub(sent); d < c.min || d > c.max {
				t.Fatalf("failed %v after the RESUME, want %v to %v", d, c.min, c.max)
			}
			if p, _ := r.c.Partials(context.Background()); len(p) != 1 || p[0].Length == 0 {
				t.Fatalf("partial lost: %+v", p)
			}
		})
	}
}

// A late ACCEPT is still checked against the RESUME it answers
// (PROTOCOL_SPEC.md §9): with the wrong position, port or token it is a
// mismatch, however long the attempt waited for it, and nothing connects.
func TestM12LateAcceptMismatchRefused(t *testing.T) {
	const accept = 400 * time.Millisecond
	for _, c := range []struct {
		name    string
		fault   sim.FaultKind
		passive bool
	}{
		{"wrong position", sim.FaultAcceptWrongPosition, false},
		{"wrong port", sim.FaultAcceptWrongPort, false},
		{"wrong token", sim.FaultAcceptWrongToken, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			opts := []rigOpt{noRetry, func(cf *Config) { cf.Timeouts.Accept = accept }}
			if c.passive {
				opts = append(opts, passiveOpt(lo4))
			}
			r, _ := lateRig(t, 123, sim.BotConfig{Passive: c.passive, Reminders: every(100*time.Millisecond, 30)},
				[]sim.Fault{{Kind: sim.FaultLateAccept, Delay: 2 * accept, Attempt: 2}, {Kind: c.fault, Attempt: 2}}, opts...)
			before, _ := r.c.Partials(context.Background())
			tr := r.request(1)
			items := collect(tr)
			failedWith(t, wait(t, tr, 10*time.Second), KindAcceptMismatch)
			got := <-items
			if n := count(got, EventResumeAccepted); n != 1 {
				t.Fatalf("%d ACCEPTs reached the attempt, want the late one", n)
			}
			if count(got, EventConnected) != 0 || count(got, EventListening) != 0 {
				t.Fatal("connected on a mismatched ACCEPT")
			}
			after, _ := r.c.Partials(context.Background())
			if len(before) != 1 || len(after) != 1 || after[0].Length != before[0].Length {
				t.Fatalf("partial changed: %+v, then %+v", before, after)
			}
		})
	}
}

// An ACCEPT that answers a RESUME an earlier attempt gave up on arrives
// while the next RESUME waits (routing, ARCHITECTURE.md §7.8). It is
// ignored, not taken for the pending RESUME nor failed as a mismatch, and
// it records that the sender answers RESUME. An ACCEPT that matches no RESUME
// exactly is not late, and goes to the pending RESUME as before.
func TestM12StaleAcceptForEarlierResume(t *testing.T) {
	s := testSession(t)
	tr := routed(t, s, "Bot")
	resume := func(port uint16, pos uint64) {
		s.request(sessionReq{kind: reqExpect, t: tr, expect: expectAccept,
			tail: proto.ReplyTail{Kind: proto.ReplyTailActive, Port: port}, pos: pos})
	}
	accept := func(port string, pos string) {
		feed(t, s, ":Bot!u@h PRIVMSG me :\x01DCC ACCEPT f.bin "+port+" "+pos+"\x01")
	}
	expect(s, tr, expectOffer, 0)
	resume(5000, 1000) // attempt 1
	expect(s, tr, expectNothing, 0)
	expect(s, tr, expectOffer, 0)
	resume(6000, 1000) // attempt 2, a new port

	accept("5000", "1000") // attempt 1's, late
	if g := got(tr); len(g) != 0 {
		t.Fatalf("late ACCEPT delivered: %v", g)
	}
	if !tr.lateAccept.Load() {
		t.Fatal("late ACCEPT not recorded")
	}
	accept("5000", "2000") // no RESUME had this position: a mismatch
	if g := got(tr); len(g) != 1 || g[0] != mailAccept {
		t.Fatalf("mismatched ACCEPT: %v", g)
	}
	accept("6000", "1000") // the answer
	if g := got(tr); len(g) != 1 || g[0] != mailAccept {
		t.Fatalf("pending ACCEPT: %v", g)
	}

	// A fixed-port sender: the same port, a later position. The ACCEPT
	// for the earlier position is late, not a mismatch.
	tr.lateAccept.Store(false)
	expect(s, tr, expectNothing, 0)
	expect(s, tr, expectOffer, 0)
	resume(6000, 3000)
	accept("6000", "1000")
	if g := got(tr); len(g) != 0 || !tr.lateAccept.Load() {
		t.Fatalf("same port, earlier position: %v, recorded %v", g, tr.lateAccept.Load())
	}
	accept("6000", "3000")
	if g := got(tr); len(g) != 1 {
		t.Fatalf("pending ACCEPT on the same port: %v", g)
	}

	// Between attempts nothing is pending: a late ACCEPT is recorded and
	// ignored; anything else is ignored.
	tr.lateAccept.Store(false)
	expect(s, tr, expectNothing, 0)
	accept("7000", "1000")
	if g := got(tr); len(g) != 0 || tr.lateAccept.Load() {
		t.Fatalf("unsolicited: %v, recorded %v", g, tr.lateAccept.Load())
	}
	accept("6000", "3000")
	if g := got(tr); len(g) != 0 || !tr.lateAccept.Load() {
		t.Fatalf("between attempts: %v, recorded %v", g, tr.lateAccept.Load())
	}
}

// The second failure of the first M12 rerun (run 2): the host cancelled
// and asked again; iroffer's repeat of the cancelled transfer's offer
// arrived after the new request and before the new transfer's offer. The
// attempt took it and sent RESUME for its port, which iroffer matched by
// name to the new transfer. With the longer accept wait, the new transfer's
// own offer then arrived while the RESUME waited and failed the attempt as
// OfferChanged. Now that offer shows the taken one was a late repeat (it
// equals the abandoned offer): the attempt drops it, takes the new offer and
// resumes on it, and the ACCEPT for the first RESUME is ignored as late.
//
// Whether the repeat lands inside the new attempt depends on scheduling, as
// in TestM11StaleReOfferCascade: every run must complete in one attempt,
// and the scenario repeats until one run has dropped a superseded offer.
func TestM12SupersededStaleOffer(t *testing.T) {
	const tries = 5
	for i := range tries {
		if supersededRun(t, i) > 0 {
			return
		}
	}
	t.Fatalf("no run of %d dropped a superseded offer: the path was never exercised", tries)
}

func supersededRun(t *testing.T, i int) int {
	t.Helper()
	r, content := lateRig(t, 130+uint64(i), sim.BotConfig{OutputLag: time.Second, ReOfferAfter: 500 * time.Millisecond,
		CloseNotices: true, Texts34: true}, nil)
	tr := r.request(1)
	items := collect(tr)
	o := r.mustComplete(tr, content)
	got := <-items
	if n := count(got, EventRetrying); n != 0 || o.Completed.Attempts != 1 {
		var causes []string
		for _, it := range got {
			if it.Kind == ItemEvent && it.Event.Kind == EventRetrying {
				causes = append(causes, it.Event.Cause.String())
			}
		}
		t.Fatalf("run %d: %d attempts, retries: %s", i, o.Completed.Attempts, strings.Join(causes, ", "))
	}
	if !resumed(got) {
		t.Fatalf("run %d: started from zero", i)
	}
	dropped := 0
	for _, it := range got {
		if it.Kind == ItemEvent && it.Event.Kind == EventOfferRejected && it.Event.Cause == KindOfferChanged {
			dropped++
		}
	}
	return dropped
}

// The race the stress run of TestM12SupersededStaleOffer found (1 run in
// 300, -cpu 1): the ACCEPT for the RESUME sent to the dropped offer reached
// the session before the next RESUME's expectation, so the session routed
// it as the pending RESUME's answer, and the attempt, by then waiting for
// the next ACCEPT, failed it as an AcceptMismatch. The attempt now ignores
// an ACCEPT that answers exactly the dropped offer's RESUME.
func TestM12DroppedOfferAccept(t *testing.T) {
	act := func(port uint16) proto.ReplyTail { return proto.ReplyTail{Kind: proto.ReplyTailActive, Port: port} }
	a := &attempt{droppedTail: act(5000), droppedPos: 100, resumeTail: act(6000), resumePos: 100}
	for _, c := range []struct {
		name string
		acc  proto.DCCAccept
		want bool
	}{
		{"answers the dropped RESUME", proto.DCCAccept{Tail: act(5000), Position: 100}, true},
		{"answers the pending RESUME", proto.DCCAccept{Tail: act(6000), Position: 100}, false},
		{"dropped port, other position", proto.DCCAccept{Tail: act(5000), Position: 101}, false},
		{"other port", proto.DCCAccept{Tail: act(5001), Position: 100}, false},
	} {
		if got := a.droppedAccept(c.acc); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// A fixed-port sender: the pending RESUME has the dropped one's port
	// and position, so the ACCEPT is the pending one's.
	a.resumeTail = act(5000)
	if a.droppedAccept(proto.DCCAccept{Tail: act(5000), Position: 100}) {
		t.Error("an ACCEPT that also answers the pending RESUME was dropped")
	}
	// Nothing dropped.
	if (&attempt{resumeTail: act(5000), resumePos: 100}).droppedAccept(proto.DCCAccept{Tail: act(5000), Position: 100}) {
		t.Error("dropped with no dropped offer")
	}
}

// The M12 rerun with the superseded-offer drop still failed once in the
// same way: the drop did not fire, because iroffer's real offer came 62 s
// after the cancel, past the 60 s echo window, though the repeat it
// superseded came 21 s after it, inside. Whether the taken offer was a
// stale repeat is now judged when it is taken. The window here is 1.2 s,
// the bot's output lags 1.5 s: the repeat of the cancelled transfer's
// offer arrives about 0.9 s after the cancel, the real offer about 1.5 s.
// The bot sends no close notices: the shortened window also governs the
// close-notice echo, and the notice for the cancel, 1.5 s late, would fall
// outside it and fail the new attempt (the M11 tests cover that echo).
func TestM12StaleJudgedWhenTaken(t *testing.T) {
	content := sim.Seeded(140, 400_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, OutputLag: 1500 * time.Millisecond,
		ReOfferAfter: 900 * time.Millisecond, Texts34: true,
		Packs:  []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults: []sim.Fault{{Kind: sim.FaultStallAt, Offset: 100_000, Attempt: 1}}},
		func(c *Config) { c.Timeouts.Stall = time.Minute })
	r.c.echoes.window = 1200 * time.Millisecond
	first := r.request(1)
	waitFor(t, first, func(s Status) bool { return s.Progress.Position >= 100_000 })
	if d := first.Cancel(); d != CancelAccepted {
		t.Fatalf("cancel: %v", d)
	}
	if o := wait(t, first, 10*time.Second); o.Kind != TerminalCancelled {
		t.Fatalf("first: %v %v", o.Kind, o.Err())
	}
	tr := r.request(1)
	items := collect(tr)
	o := r.mustComplete(tr, content)
	got := <-items
	if n := count(got, EventRetrying); n != 0 || o.Completed.Attempts != 1 || !resumed(got) {
		t.Fatalf("%d attempts, %d retries, resumed %v", o.Completed.Attempts, n, resumed(got))
	}
}

// The other order of TestM12StaleJudgedWhenTaken (1 run in 300 there at
// -cpu 4): the real offer came first and was taken, then the late repeat
// of the cancelled transfer's offer, which differed from the offer taken
// and failed the attempt as OfferChanged. It is now ignored.
func TestM12LateRepeatAfterRealOffer(t *testing.T) {
	bot, err := proto.ParseBotNick([]byte("Bot"))
	if err != nil {
		t.Fatal(err)
	}
	stale, real, other := testOffer(4000), testOffer(4001), testOffer(4002)
	a := &attempt{c: &Client{}, t: &Transfer{req: NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: 1})}}
	a.c.echoes.abandoned([]byte("Bot"), stale, time.Now())
	a.offer, a.tookOffer = real, true
	if !a.lateRepeat(stale) {
		t.Error("a late repeat of the abandoned offer after the real one was not ignored")
	}
	if a.lateRepeat(real) || a.lateRepeat(other) {
		t.Error("an offer that is no repeat of an abandoned one was ignored")
	}
	// Taken offer stale itself: superseded handles the other order.
	a.takenStale = true
	if a.lateRepeat(stale) {
		t.Error("ignored while the offer taken was the stale one")
	}
	// A fixed-port sender: the new offer equals the abandoned one.
	a.offer, a.takenStale = stale, false
	if a.lateRepeat(stale) {
		t.Error("a fixed-port sender's repeat of the offer taken was ignored")
	}
}
