// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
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

// M11: iroffer repeats an unanswered offer after 30 s, and with its paced
// output the repeat can arrive after the client gave the transfer up and
// asked again. Taken as the new answer it led to a closed port (or a
// RESUME the bot matched to its newest transfer by name), and in the Tier
// 1 run the 255-byte-name resume never finished. A repeat of an offer an
// attempt abandoned is now dropped.
func TestM11StaleReOfferAfterRetry(t *testing.T) {
	content := sim.Seeded(62, 200_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, OutputLag: time.Second, ReOfferAfter: 200 * time.Millisecond,
		Packs:  []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults: []sim.Fault{{Kind: sim.FaultUnreachable, Attempt: 1}}})
	tr := r.request(1)
	items := collect(tr)
	r.mustComplete(tr, content)
	got := <-items
	// The unreachable offer, then the one that completed: the repeat of
	// the first was never taken. (A retry may also meet "You already
	// requested that pack" when the bot reads the new request before the
	// abandoned attempt's CANCEL; that costs a retry, not an offer.)
	if n := count(got, EventOfferAccepted); n != 2 {
		t.Fatalf("%d offers taken, want 2: a stale repeat of the unreachable offer was taken", n)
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
	o, other := testOffer(t, 4000), testOffer(t, 4001)
	e.abandoned(bot, o, now)
	if !e.stale(bot, o, now) || e.stale(bot, other, now) || e.stale([]byte("Other"), o, now) {
		t.Fatal("stale offer match")
	}
	if e.stale(bot, o, now.Add(closeEchoWindow)) {
		t.Fatal("stale offer outlived the window")
	}
	for i := range maxStaleOffers + 2 {
		e.abandoned(bot, testOffer(t, 5000+i), now)
	}
	if n := len(e.offers[string(foldRFC1459(bot))]); n != maxStaleOffers {
		t.Fatalf("%d offers kept", n)
	}
	for i := range maxEchoBots + 10 {
		e.aborted([]byte("n"+strconv.Itoa(i)), now)
	}
	if len(e.bots) > maxEchoBots || len(e.offers) > len(e.bots) {
		t.Fatalf("%d bots, %d offer lists", len(e.bots), len(e.offers))
	}
}

func testOffer(t *testing.T, port int) proto.DCCOffer {
	t.Helper()
	msg, err := proto.ParseIRCMessage([]byte(":Bot!u@h PRIVMSG me :\x01DCC SEND f.bin 2130706433 " + strconv.Itoa(port) + " 100\x01"))
	if err != nil {
		t.Fatal(err)
	}
	c, ok, err := proto.ExtractCTCP(&msg)
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	m, err := proto.ParseDCC(c.CTCP, proto.ReplyTailNone)
	if err != nil {
		t.Fatal(err)
	}
	return m.Offer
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
