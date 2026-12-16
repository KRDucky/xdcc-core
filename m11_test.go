// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/sim"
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
