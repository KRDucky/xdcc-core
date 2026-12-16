// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/proto"
)

// M11: iroffer-dinoex paces its output, so the "Closing Connection" notice
// for a transfer the receiver cancelled can arrive after the receiver has
// asked again, before the new offer. Taken as the answer to the new
// request, it failed the attempt, whose XDCC CANCEL then closed the new
// transfer, whose notice failed the next attempt: in the Tier 1 run each
// retry was cancelled by the echo of the last until the delays outgrew the
// lag. The notice is now taken as the echo of the client's own abort.
func TestM11LateCloseNoticeAfterCancel(t *testing.T) {
	content := sim.Seeded(60, 400_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, CloseNotices: true, Texts34: true,
		OutputLag: time.Second,
		Packs:     []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults:    []sim.Fault{{Kind: sim.FaultStallAt, Offset: 100_000, Attempt: 1}}},
		func(c *Config) {
			c.Timeouts.Stall = time.Minute
			c.Timeouts.Checkpoint = 10 * time.Millisecond
		})
	first := r.request(1)
	waitState(t, first, StateReceiving)
	deadline := time.Now().Add(10 * time.Second)
	for first.Status().Progress.Position < 100_000 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	first.Cancel()
	if o := wait(t, first, 5*time.Second); o.Kind != TerminalCancelled {
		t.Fatal(o.Kind)
	}
	<-first.taskDone

	// Asked again at once, as a host resuming does: the bot's notice for
	// the cancelled transfer is still in its output queue.
	tr := r.request(1)
	items := collect(tr)
	r.mustComplete(tr, content)
	got := <-items
	if n := count(got, EventRetrying); n != 0 {
		t.Fatalf("%d retries: a late close notice failed the new request", n)
	}
	if !resumed(got) {
		t.Fatal("started from zero")
	}
	if a := tr.Status().Attempt; a != 1 {
		t.Fatalf("%d attempts", a)
	}
}

// The echo window is scoped to aborts: with none before it, a close notice
// that arrives while the request waits for its offer fails the attempt as
// before (§7.8), and the retry gets the file.
func TestM11CloseNoticeWithoutAbortStillFails(t *testing.T) {
	content := sim.Seeded(61, 100_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, OutputLag: 500 * time.Millisecond,
		Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}})
	tr := r.request(1)
	items := collect(tr)
	waitState(t, tr, StateAwaitingOffer)
	if !r.srv.InjectRaw("me", []byte(":Bot!iroffer@bot.sim NOTICE me :** Closing Connection: Pack file changed\r\n")) {
		t.Fatal("no client")
	}
	r.mustComplete(tr, content)
	got := <-items
	retried := false
	for _, it := range got {
		if it.Event.Kind == EventRetrying && it.Event.Cause == KindClosingConnection {
			retried = true
		}
	}
	if !retried {
		t.Fatal("the close notice did not fail the attempt")
	}
}

// The notices iroffer-dinoex 3.34 sent in the M11 Tier 1 runs, verbatim,
// classify as the profile's texts do.
func TestM11NoticeTexts34(t *testing.T) {
	for _, c := range []struct {
		text string
		hint machine.NoticeHint
		pos  uint32
	}{
		{`** All Slots Full, Added you to the main queue for pack 2 ("m11-queued-64MiB.bin") in position 1. To Remove yourself at a later time type "/MSG m11bot XDCC REMOVE 2".`, machine.HintQueued, 1},
		{`** You can only have 1 transfer at a time, Added you to the main queue for pack 2 ("m11-queued-64MiB.bin") in position 1. To Remove yourself at a later time type "/MSG m11bot XDCC REMOVE 2".`, machine.HintQueued, 1},
		{`** Sending you queued pack #2 ("m11-queued-64MiB.bin"), which is 64MB. (resume supported)`, machine.HintSlotOpen, 0},
		{`** Sending you pack #1 ("m11-64MiB.bin"), which is 64MB. (resume supported)`, machine.HintOther, 0},
		{`** Closing Connection: Unable to transfer data (Connection reset by peer)`, machine.HintClosingConnection, 0},
		{`** Closing Connection: Transfer canceled by user`, machine.HintClosingConnection, 0},
		{`You don't have a transfer running`, machine.HintOther, 0},
		{`** XDCC SEND denied, you must be on a known channel to request a pack`, machine.HintDenied, 0},
		{`** Invalid Pack Number, Try Again`, machine.HintInvalidPack, 0},
		{`** Transfer Completed (65536 kB, 29.712 sec, 2205.7 kB/sec)`, machine.HintTransferCompleted, 0},
	} {
		hint, pos, _ := classifyNotice([]byte(c.text))
		if hint != c.hint || pos != c.pos {
			t.Errorf("%q: hint %v position %d, want %v %d", c.text, hint, pos, c.hint, c.pos)
		}
	}
}

// M11: a sender with one fixed DCC port (mIRC) offers a new transfer with
// exactly the offer of the one before. A host that cancels and asks again
// must take it: a library change (10875ae, reverted) dropped offers equal
// to an abandoned one as late repeats, and mIRC's resume never got an
// offer. Equal offers are therefore always taken.
func TestM11FixedPortReOfferAfterCancel(t *testing.T) {
	content := sim.Seeded(64, 400_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, ReusePort: true,
		Packs:  []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults: []sim.Fault{{Kind: sim.FaultStallAt, Offset: 100_000, Attempt: 1}}},
		func(c *Config) {
			c.Timeouts.Stall = time.Minute
			c.Timeouts.Checkpoint = 10 * time.Millisecond
		})
	first := r.request(1)
	waitState(t, first, StateReceiving)
	deadline := time.Now().Add(10 * time.Second)
	for first.Status().Progress.Position < 100_000 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	first.Cancel()
	if o := wait(t, first, 5*time.Second); o.Kind != TerminalCancelled {
		t.Fatal(o.Kind)
	}
	<-first.taskDone

	tr := r.request(1)
	items := collect(tr)
	r.mustComplete(tr, content)
	got := <-items
	if !resumed(got) {
		t.Fatal("started from zero")
	}
	if a := tr.Status().Attempt; a != 1 {
		t.Fatalf("%d attempts: the fixed-port offer was not taken", a)
	}
}

// M11: iroffer repeats an unanswered offer after 30 s, and with its paced
// output the repeat can arrive after the client gave the transfer up and
// asked again. The library takes it (it cannot tell it from a fixed-port
// sender's new offer, above); when the connection to it fails, it sees the
// offer equals the one the abandoned attempt took and goes back to waiting
// for the bot's real offer, with no attempt or retry spent and no XDCC
// CANCEL to close the bot's live transfer.
func TestM11StaleReOfferCostsNoAttempt(t *testing.T) {
	content := sim.Seeded(62, 200_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, OutputLag: time.Second, ReOfferAfter: 200 * time.Millisecond,
		Packs:  []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults: []sim.Fault{{Kind: sim.FaultUnreachable, Attempt: 1}}})
	tr := r.request(1)
	items := collect(tr)
	r.mustComplete(tr, content)
	checkStaleCost(t, tr, <-items, -1)
}

// checkStaleCost: only the unreachable offer of attempt 1 failed a
// connection as an attempt; a later attempt may meet "You already requested
// that pack" (the bot reads the new request before the CANCEL, R16), so at
// most 3 attempts. stale, if not -1, is the stale offers dropped.
func checkStaleCost(t *testing.T, tr *Transfer, got []EventItem, stale int) {
	t.Helper()
	failed, dropped := 0, 0
	for _, it := range got {
		switch {
		case it.Event.Kind == EventRetrying && it.Event.Cause == KindConnectFailed:
			failed++
		case it.Event.Kind == EventOfferRejected && it.Event.Cause == KindConnectFailed:
			dropped++
		}
	}
	if failed != 1 {
		t.Errorf("%d retries after a failed connection, want 1: a stale repeat cost an attempt", failed)
	}
	if a := tr.Status().Attempt; a > 3 {
		t.Errorf("%d attempts", a)
	}
	if stale >= 0 && dropped != stale {
		t.Errorf("%d stale offers dropped, want %d", dropped, stale)
	}
}

// The cascade the stale repeat caused (CI, about 1 run in 120 of the test
// above): with no retry delay the repeat of the dead offer, sent 500 ms
// after it, lands in attempt 2, half a second clear of attempt 1's end and
// of the bot's next reply on either side. Taken and failed, it used to cost attempt 2 and send XDCC
// CANCEL, which closed the bot's live transfer #2; attempt 3 then took #2's
// offer (closed) or its repeat, failed and cancelled #3, and so on until
// MaxAttempts was spent. Now the repeat is dropped on its failed connection.
//
// Whether the repeat lands inside attempt 2 depends on scheduling: under
// load it can arrive after attempt 2 already has the bot's real offer, and
// then nothing is dropped. Every run must keep the cost at one failed
// connection; the scenario repeats until one run has really dropped a stale
// repeat, so the test cannot pass without exercising the drop.
func TestM11StaleReOfferCascade(t *testing.T) {
	const tries = 5
	for i := range tries {
		if staleCascadeRun(t, i) > 0 {
			return
		}
	}
	t.Fatalf("no run of %d dropped a stale repeat: the drop path was never exercised", tries)
}

// staleCascadeRun runs the cascade scenario once and returns the stale
// offers dropped; it fails the test if a stale repeat cost an attempt.
func staleCascadeRun(t *testing.T, i int) int {
	t.Helper()
	content := sim.Seeded(65+uint64(i), 200_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, OutputLag: time.Second, ReOfferAfter: 500 * time.Millisecond,
		Packs:  []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults: []sim.Fault{{Kind: sim.FaultUnreachable, Attempt: 1}}},
		func(c *Config) {
			c.Retry.Base, c.Retry.Cap = time.Millisecond, time.Millisecond
		})
	tr := r.request(1)
	items := collect(tr)
	r.mustComplete(tr, content)
	got := <-items
	checkStaleCost(t, tr, got, -1)
	dropped := 0
	for _, it := range got {
		if it.Event.Kind == EventOfferRejected && it.Event.Cause == KindConnectFailed {
			dropped++
		}
	}
	return dropped
}

// A bot whose every offer is dead cannot hold the transfer: the stale drops
// are bounded per attempt, the offer timer keeps its first deadline, and the
// retries end in a connect failure as before.
func TestM11StaleReOfferBounded(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, ReOfferAfter: 100 * time.Millisecond,
		Faults: []sim.Fault{{Kind: sim.FaultUnreachable}}},
		func(c *Config) {
			c.Timeouts.Offer = time.Second
			c.Retry.MaxAttempts = 3
		})
	start := time.Now()
	tr := r.request(1)
	o := wait(t, tr, 30*time.Second)
	if o.Kind != TerminalFailed {
		t.Fatalf("%v %v", o.Kind, o.Err())
	}
	// 3 attempts, each at most its offer timeout plus a short retry delay.
	if d := time.Since(start); d > 6*time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestM11EchoWindow(t *testing.T) {
	var e closeEchoes
	now := time.Now()
	bot := []byte("Bot[1]")
	if e.echo(bot, now) {
		t.Fatal("echo with no abort")
	}
	e.aborted([]byte("bot{1}"), now) // the same nick under rfc1459 folding
	if !e.echo(bot, now.Add(closeEchoWindow-time.Second)) || e.echo(bot, now.Add(closeEchoWindow)) {
		t.Fatal("window")
	}
	o, other := testOffer(4000), testOffer(4001)
	e.abandoned(bot, o, now)
	if !e.stale(bot, o, now) || e.stale(bot, other, now) || e.stale([]byte("Other"), o, now) {
		t.Fatal("stale offer match")
	}
	if e.stale(bot, o, now.Add(closeEchoWindow)) {
		t.Fatal("stale offer outlived the window")
	}
	for i := range maxStaleOffers + 2 {
		e.abandoned(bot, testOffer(5000+i), now)
	}
	if n := len(e.offers[string(foldRFC1459(bot))]); n != maxStaleOffers {
		t.Fatalf("%d offers kept", n)
	}
	if e.echo(bot, now.Add(2*closeEchoWindow)); len(e.offers) != 0 {
		t.Fatal("offers outlived their bot's window")
	}
	for i := range maxEchoBots + 10 {
		e.aborted([]byte("n"+strconv.Itoa(i)), now)
	}
	e.abandoned([]byte("last"), o, now)
	if len(e.bots) > maxEchoBots || len(e.offers) > len(e.bots) {
		t.Fatalf("%d bots, %d offer lists", len(e.bots), len(e.offers))
	}
}

// testOffer is an active offer of f.bin from 127.0.0.1 on port.
func testOffer(port int) proto.DCCOffer {
	name, _ := proto.NewWireName([]byte("f.bin"))
	return proto.DCCOffer{WireName: name, Size: 100, HasSize: true,
		Endpoint: proto.OfferEndpoint{Kind: proto.EndpointActive, Addr: netip.AddrFrom4([4]byte{127, 0, 0, 1}), Port: uint16(port)}}
}

// M11: iroffer quotes the pack's file name in its notices, and mIRC
// announces a send with the bare name. The classifier matched fragments
// anywhere, so a file whose name held "denied", "closing connection" or
// "transfer completed" turned its own "Sending you pack" notice into a
// denial or a close.
func TestM11NoticeNamesDoNotClassify(t *testing.T) {
	for _, c := range []struct {
		text string
		hint machine.NoticeHint
		pos  uint32
	}{
		{`** Sending you pack #1 ("Access Denied (2020).mkv"), which is 1GB. (resume supported)`, machine.HintOther, 0},
		{`** Sending you pack #1 ("Closing Connection.bin")`, machine.HintOther, 0},
		{`** Sending you pack #1 ("Transfer Completed") ("x").bin")`, machine.HintOther, 0},
		{`** Sending you pack #1 ("Invalid Pack Number.txt")`, machine.HintOther, 0},
		{`** Sending you queued pack #2 ("denied.bin"), which is 64MB. (resume supported)`, machine.HintSlotOpen, 0},
		{`** All Slots Full, Added you to the main queue for pack 2 ("in position 9 denied.bin") in position 3. To Remove yourself at a later time type "/MSG bot XDCC REMOVE 2".`, machine.HintQueued, 3},
		{`DCC Send Access Denied.mkv (172.30.0.3)`, machine.HintOther, 0},
		{`dcc send closing connection.bin (10.0.0.1)`, machine.HintOther, 0},
		// Text outside the quotes still counts.
		{`** XDCC SEND denied, you must be on a known channel to request a pack`, machine.HintDenied, 0},
		{`** Closing Connection: Transfer canceled by user ("x")`, machine.HintClosingConnection, 0},
		{`** Unbalanced ("denied`, machine.HintDenied, 0},
	} {
		hint, pos, _ := classifyNotice([]byte(c.text))
		if hint != c.hint || pos != c.pos {
			t.Errorf("%q: hint %v position %d, want %v %d", c.text, hint, pos, c.hint, c.pos)
		}
	}
}

// End to end: a pack whose name reads like a denial downloads.
func TestM11DeniedNamedPackCompletes(t *testing.T) {
	content := sim.Seeded(63, 50_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Texts34: true,
		Packs: []sim.Pack{{Number: 1, Name: "Access Denied.bin", Content: content}}})
	r.mustComplete(r.request(1), content)
}
