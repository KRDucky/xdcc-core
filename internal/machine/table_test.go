// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import (
	"math/rand/v2"
	"sort"
	"strings"
	"testing"
)

// The exhaustive state × input table. Each row is a state reached through the
// simulated world with Z = 1000, L = D = 400 and O = 64; each column is a
// representative input. The table lists only the inputs that move the state
// to another kind; every other input must leave the kind unchanged. A failure
// is written "failed: <ErrorKind>".

type column struct {
	name string
	in   func(w *world) Input
}

func timerCol(k TimerKind) column {
	return column{"timer " + k.String(), func(w *world) Input {
		gen := w.timers[k].gen
		if !w.timers[k].armed {
			gen++ // no current timer: this one is stale
		}
		return Input{Kind: InTimer, Timer: k, Gen: gen}
	}}
}

var columns = []column{
	{"preflight", func(w *world) Input {
		return Input{Kind: InPreflight, OK: true, L: uint64(len(w.disk)), D: w.D}
	}},
	{"request sent", func(*world) Input { return Input{Kind: InRequestSent} }},
	{"notice queued", func(*world) Input { return Input{Kind: InNotice, Hint: HintQueued} }},
	{"notice slot", func(*world) Input { return Input{Kind: InNotice, Hint: HintSlotOpen} }},
	{"notice denied", func(*world) Input { return Input{Kind: InNotice, Hint: HintDenied} }},
	{"notice completed", func(*world) Input { return Input{Kind: InNotice, Hint: HintTransferCompleted} }},
	{"offer same", func(w *world) Input { return Input{Kind: InOffer, Offer: w.offer, FromBot: true} }},
	{"offer changed", func(w *world) Input {
		o := w.offer
		o.Size++
		return Input{Kind: InOffer, Offer: o, FromBot: true}
	}},
	{"offer moved", func(w *world) Input {
		o := w.offer
		o.Port++
		return Input{Kind: InOffer, Offer: o, FromBot: true}
	}},
	{"offer other nick", func(w *world) Input { return Input{Kind: InOffer, Offer: w.offer} }},
	{"verdict ok", func(*world) Input { return Input{Kind: InVerdict, OK: true} }},
	{"verdict refused", func(*world) Input { return Input{Kind: InVerdict, Err: KindPolicyRefused} }},
	{"accept ok", func(w *world) Input {
		return Input{Kind: InAccept, Port: w.offer.Port, Position: w.s.acct.P, Token: w.offer.Token}
	}},
	{"accept bad", func(w *world) Input {
		return Input{Kind: InAccept, Port: w.offer.Port, Position: w.s.acct.P + 1, Token: w.offer.Token}
	}},
	{"socket ready", func(*world) Input { return Input{Kind: InSocketReady} }},
	{"socket failed", func(*world) Input { return Input{Kind: InSocketFailed} }},
	{"bytes", func(w *world) Input {
		s := w.sent()
		w.pending = w.src[s:min(s+10, w.z())]
		if len(w.pending) == 0 {
			w.pending = []byte{1}
		}
		return Input{Kind: InBytes, N: uint64(len(w.pending))}
	}},
	{"chunk done", func(*world) Input { return Input{Kind: InChunkDone, N: 10, Chunk: ChunkOK} }},
	{"peer closed", func(*world) Input { return Input{Kind: InPeerClosed} }},
	timerCol(TimerOffer), timerCol(TimerQueue), timerCol(TimerAccept), timerCol(TimerConnect),
	timerCol(TimerListen), timerCol(TimerStall), timerCol(TimerDrain), timerCol(TimerCheckpoint), timerCol(TimerRate),
	{"checkpoint skipped", func(*world) Input { return Input{Kind: InCheckpointDone, Checkpoint: CheckpointSkipped} }},
	{"checkpoint sync failed", func(*world) Input { return Input{Kind: InCheckpointDone, Checkpoint: CheckpointSyncFailed} }},
	{"verify ok", func(w *world) Input {
		return Input{Kind: InVerifyDone, OK: true, Length: w.z(), Digest: DigestMatch, Integrity: IntegritySHA256HostSupplied}
	}},
	{"verify short", func(w *world) Input {
		return Input{Kind: InVerifyDone, OK: true, Length: w.z() - 1, Digest: DigestMatch}
	}},
	{"gate claimed", func(*world) Input { return Input{Kind: InGateClaimed} }},
	{"gate lost", func(*world) Input { return Input{Kind: InGateLost} }},
	{"finalize published", func(*world) Input { return Input{Kind: InFinalizeDone, Finalize: FinalizePublished} }},
	{"finalize indeterminate", func(*world) Input { return Input{Kind: InFinalizeDone, Finalize: FinalizeIndeterminate} }},
	{"reconciled same", func(*world) Input { return Input{Kind: InReconciled, Probe: ProbeSame} }},
	{"cancel", func(*world) Input { return Input{Kind: InCancel} }},
	{"link down", func(*world) Input { return Input{Kind: InLinkDown} }},
	{"abort", func(*world) Input { return Input{Kind: InAbort, Err: KindLinkStalled} }},
}

const (
	cancelled = "cancelled"
	linkLost  = "failed: IRC link lost"
	// The engine aborts with LinkStalled here; any kind behaves the same.
	linkStalled = "failed: IRC link stalled"
)

// negotiationCommon are the moves every non-terminal Negotiation state shares.
var negotiationCommon = map[string]string{"cancel": cancelled, "link down": linkLost, "abort": linkStalled}

var transitions = map[string]map[string]string{
	"preflight":  {"preflight": "requesting"},
	"requesting": {"request sent": "awaiting offer"},
	"awaiting offer": {
		"notice queued": "queued", "notice denied": "failed: bot denied the request",
		"offer same": "offer received", "offer changed": "offer received", "offer moved": "offer received",
		"timer offer": "failed: no offer in time",
	},
	"queued": {
		"notice slot": "awaiting offer", "notice denied": "failed: bot denied the request",
		"offer same": "offer received", "offer changed": "offer received", "offer moved": "offer received",
		"timer queue": "failed: queue wait ran out",
	},
	"offer received": {
		"offer changed": "failed: offer changed", "offer moved": "failed: offer changed",
		"verdict ok": "resume requested", "verdict refused": "failed: refused by policy",
	},
	"resume requested": {
		"offer changed": "failed: offer changed", "offer moved": "failed: offer changed",
		"accept ok": "connecting", "accept bad": "failed: ACCEPT mismatch",
		"timer accept": "failed: no ACCEPT in time", "notice denied": "failed: bot denied the request",
	},
	"connecting": {
		"socket ready": "verifying overlap", "socket failed": "failed: connect failed",
		"timer connect": "failed: connect failed",
	},
	"listening": {
		"socket ready": "verifying overlap", "socket failed": "failed: passive listen failed",
		"timer listen": "failed: passive listen timed out",
	},
	"verifying overlap": dataMoves(),
	"receiving":         dataMoves(),
	"draining": {
		"bytes": "failed: sender sent more than the offered size", "peer closed": "verifying",
		"timer drain": "verifying", "checkpoint sync failed": "failed: durability failed",
		"cancel": cancelled, "abort": linkStalled,
	},
	"verifying": {
		"verify short": "failed: size mismatch", "checkpoint sync failed": "failed: durability failed",
		"cancel": cancelled,
	},
	"verifying, claim pending": {
		"gate claimed": "finalizing", "gate lost": cancelled, "cancel": cancelled,
		"checkpoint sync failed": "failed: durability failed",
	},
	"finalizing":                      {"finalize published": "completed"},
	"finalizing, publication unknown": {"reconciled same": "completed"},
	"completed":                       {},
	"failed":                          {},
	"cancelled":                       {},
	// An offer without a size, ended by the sender's clean close (§7.4).
	"ended unverified": {},
}

func dataMoves() map[string]string {
	return map[string]string{
		"chunk done":             "failed: internal error", // nothing was submitted
		"peer closed":            "failed: connection closed early",
		"timer stall":            "failed: transfer stalled",
		"checkpoint sync failed": "failed: durability failed",
		"cancel":                 cancelled,
		"abort":                  linkStalled,
	}
}

// reach drives a fresh world to the named row's state.
func reach(t *testing.T, row string) *world {
	t.Helper()
	w := newWorld(t, rand.New(rand.NewPCG(11, 12)), 1000, 64)
	if row == "listening" {
		w.offer.Passive, w.offer.Port, w.offer.Token = true, 0, 99
	}
	if row == "ended unverified" {
		w.offer.NoSize, w.offer.Size = true, 0
	}
	w.disk = append([]byte(nil), w.src[:400]...)
	w.D = 400
	w.start(0)
	steps := []func(){
		func() { w.step(columns[0].in(w)) },
		func() { w.step(Input{Kind: InRequestSent}) },
		func() {
			if row == "queued" {
				w.step(Input{Kind: InNotice, Hint: HintQueued})
				return
			}
			w.step(Input{Kind: InOffer, Offer: w.offer, FromBot: true})
		},
		func() { w.step(Input{Kind: InVerdict, OK: true}) },
		func() { w.step(Input{Kind: InAccept, Port: w.offer.Port, Position: 336, Token: w.offer.Token}) },
		func() { w.step(Input{Kind: InSocketReady}) },
		func() { w.bytesIn(w.src[336:400]); w.runJob() },
		func() {
			w.bytesIn(w.src[400:1000])
			for len(w.jobs) > 0 {
				w.runJob()
			}
		},
		func() { w.step(Input{Kind: InPeerClosed, OK: true}) },
		func() { w.step(w.verifyResult()); w.verify = false },
		func() { w.step(Input{Kind: InGateClaimed}); w.finalize = false },
		func() { w.step(Input{Kind: InFinalizeDone, Finalize: FinalizeIndeterminate}) },
	}
	target := map[string]int{
		"preflight": 0, "requesting": 1, "awaiting offer": 2, "queued": 3, "offer received": 3,
		"resume requested": 4, "connecting": 5, "listening": 5, "verifying overlap": 6,
		"receiving": 7, "draining": 8, "verifying": 9, "verifying, claim pending": 10,
		"finalizing": 11, "finalizing, publication unknown": 12, "completed": 12, "ended unverified": 10,
	}
	switch row {
	case "failed":
		steps[0]()
		w.step(Input{Kind: InLinkDown})
		return w
	case "cancelled":
		w.step(Input{Kind: InCancel})
		return w
	}
	n, ok := target[row]
	if !ok {
		t.Fatalf("no route to %q", row)
	}
	for i := range n {
		steps[i]()
	}
	if row == "completed" {
		w.step(Input{Kind: InReconciled, Probe: ProbeSame})
	}
	want := strings.SplitN(row, ",", 2)[0]
	if w.s.kind.String() != want {
		t.Fatalf("reached %v, want %s", w.s.kind, row)
	}
	return w
}

func TestTransitionTable(t *testing.T) {
	rows := make([]string, 0, len(transitions))
	for r := range transitions {
		rows = append(rows, r)
	}
	sort.Strings(rows)
	known := map[string]bool{}
	for _, c := range columns {
		known[c.name] = true
	}
	covered := map[StateKind]bool{}
	for _, row := range rows {
		moves := map[string]string{}
		for c, to := range transitions[row] {
			moves[c] = to
		}
		if k := reach(t, row).s.kind; k.Negotiating() {
			for c, to := range negotiationCommon {
				moves[c] = to
			}
		}
		for c := range moves {
			if !known[c] {
				t.Fatalf("row %q names unknown column %q", row, c)
			}
		}
		for _, col := range columns {
			w := reach(t, row)
			covered[w.s.kind] = true
			before := w.s
			w.step(col.in(w))
			got := w.s.kind.String()
			if o, ok := w.s.Outcome(); ok && o.Kind == TerminalFailed {
				got += ": " + o.Failure.String()
			}
			want, moved := moves[col.name]
			if !moved {
				want = before.kind.String()
				if before.kind == StateFailed {
					want += ": " + before.outcome.Failure.String()
				}
			}
			if got != want {
				t.Errorf("%s × %s: got %q, want %q", row, col.name, got, want)
			}
		}
	}
	for k := range stateCount {
		if !covered[k] {
			t.Errorf("state %v has no row", k)
		}
	}
}
