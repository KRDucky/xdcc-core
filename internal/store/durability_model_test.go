// SPDX-License-Identifier: GPL-3.0-or-later

package store

// Port of docs/research/durability_model.py (durability level L2, acceptance
// A19). It enumerates crash states under a stated, pessimistic filesystem
// model, and interleavings of an abstract storage worker with shutdown,
// reconciliation, and publication probes whose lookups can fail. It is a model
// of the protocol in ARCHITECTURE.md 6, 7.9, and 7.10, not evidence about any
// real filesystem or runtime.
//
// Every number asserted here equals what the Python prints. The superseded
// designs the model keeps are asserted to stay unsafe, so that the reason for
// each revision cannot be lost; the revised protocol has zero unsafe states.
//
// Filesystem model: file data persists only when that inode has been synced,
// otherwise a crash may keep or lose unsynced writes. Directory operations are
// journalled in order, so a crash keeps some prefix of them, and any prefix at
// or after the last directory sync. A directory operation may persist before
// the data of the file it names.
//
// Every identifier is prefixed dm so that this file shares no names with the
// rest of package store.

import (
	"maps"
	"slices"
	"sort"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// Values and operations: EMPTY, side(), and the op tuples of the Python.
// ---------------------------------------------------------------------------

// dmVal is a file's content: EMPTY, ("data", n), or ("sidecar", d, phase, final).
type dmVal struct {
	kind  string // "empty", "data", "sidecar"
	n     int    // data length, or the sidecar's durable_offset
	phase string // sidecar only
	final string // sidecar only
}

var dmEmpty = dmVal{kind: "empty"}

func dmData(n int) dmVal { return dmVal{kind: "data", n: n} }

// dmSide ports side(d, phase="receiving", final=None).
func dmSide(d int, phase, final string) dmVal {
	return dmVal{kind: "sidecar", n: d, phase: phase, final: final}
}

// dmOp is one filesystem operation.
//
//	write:   a = inode, val = content
//	sync:    a = inode
//	link:    a = name, b = inode
//	unlink:  a = name
//	rename:  a = from, b = to
//	syncdir: no operands
type dmOp struct {
	kind string
	a, b string
	val  dmVal
}

func dmWrite(inode string, v dmVal) dmOp      { return dmOp{kind: "write", a: inode, val: v} }
func dmSync(inode string) dmOp                { return dmOp{kind: "sync", a: inode} }
func dmLink(name, inode string) dmOp          { return dmOp{kind: "link", a: name, b: inode} }
func dmUnlink(name string) dmOp               { return dmOp{kind: "unlink", a: name} }
func dmRename(from, to string) dmOp           { return dmOp{kind: "rename", a: from, b: to} }
func dmSyncDir() dmOp                         { return dmOp{kind: "syncdir"} }
func dmCat(parts ...[]dmOp) []dmOp            { return slices.Concat(parts...) }
func dmIsDirOp(o dmOp) bool                   { return o.kind == "link" || o.kind == "unlink" || o.kind == "rename" }
func dmSortedKeys(m map[string]bool) []string { return slices.Sorted(maps.Keys(m)) }

// ---------------------------------------------------------------------------
// run_prefix: every crash state possible after the first n ops.
// ---------------------------------------------------------------------------

func dmRunPrefix(ops []dmOp, n int, yield func(files map[string]dmVal, names map[string]string)) {
	done := ops[:n]
	lastDirsync := -1
	var dirIdx, writes []int
	for i, o := range done {
		if o.kind == "syncdir" {
			lastDirsync = i
		}
		if dmIsDirOp(o) {
			dirIdx = append(dirIdx, i)
		}
		if o.kind == "write" {
			writes = append(writes, i)
		}
	}
	forced := 0
	for _, i := range dirIdx {
		if i < lastDirsync {
			forced++
		}
	}
	durable := map[int]bool{}
	for i, o := range done {
		if o.kind == "sync" {
			for _, w := range writes {
				if w < i && done[w].a == o.a {
					durable[w] = true
				}
			}
		}
	}
	var optional []int
	for _, w := range writes {
		if !durable[w] {
			optional = append(optional, w)
		}
	}
	for keep := forced; keep <= len(dirIdx); keep++ {
		keptDir := map[int]bool{}
		for _, i := range dirIdx[:keep] {
			keptDir[i] = true
		}
		for bits := 0; bits < 1<<len(optional); bits++ {
			kept := maps.Clone(durable)
			for j, w := range optional {
				if bits&(1<<j) != 0 {
					kept[w] = true
				}
			}
			data, names := map[string]dmVal{}, map[string]string{}
			for i, o := range done {
				if o.kind == "write" && kept[i] {
					data[o.a] = o.val
				} else if keptDir[i] {
					switch o.kind {
					case "link":
						names[o.a] = o.b
					case "unlink":
						delete(names, o.a)
					case "rename":
						if ino, ok := names[o.a]; ok {
							delete(names, o.a)
							names[o.b] = ino
						}
					}
				}
			}
			files := map[string]dmVal{}
			for k, v := range names {
				if d, ok := data[v]; ok {
					files[k] = d
				} else {
					files[k] = dmEmpty
				}
			}
			yield(files, names)
		}
	}
}

// dmDurableOf ports durable_of: the highest length guaranteed durable for the
// partial inode after n ops.
func dmDurableOf(ops []dmOp, n int, inode string) int {
	best := 0
	var last *dmVal
	for _, o := range ops[:n] {
		if o.kind == "write" && o.a == inode {
			v := o.val
			last = &v
		} else if o.kind == "sync" && o.a == inode && last != nil {
			best = last.n
		}
	}
	return best
}

// ---------------------------------------------------------------------------
// Checkpoint protocols: checkpoint_old, checkpoint_reversed, checkpoint_new,
// BASE, and check_checkpoint (ARCHITECTURE.md 7.9).
// ---------------------------------------------------------------------------

func dmCheckpointOld() []dmOp {
	return []dmOp{dmWrite("p", dmData(100)), dmSync("p"),
		dmWrite("t", dmSide(100, "receiving", "")), dmLink("m.tmp", "t"), dmRename("m.tmp", "m")}
}

func dmCheckpointReversed() []dmOp {
	return []dmOp{dmWrite("p", dmData(100)),
		dmWrite("t", dmSide(100, "receiving", "")), dmSync("t"), dmLink("m.tmp", "t"), dmRename("m.tmp", "m"),
		dmSyncDir(), dmSync("p")}
}

func dmCheckpointNew() []dmOp {
	return []dmOp{dmWrite("p", dmData(100)), dmSync("p"),
		dmWrite("t", dmSide(100, "receiving", "")), dmSync("t"), dmLink("m.tmp", "t"), dmRename("m.tmp", "m"),
		dmSyncDir()}
}

var dmBase = []dmOp{dmWrite("p", dmData(50)), dmSync("p"), dmLink("f.part", "p"),
	dmWrite("s", dmSide(50, "receiving", "")), dmSync("s"), dmLink("m", "s"), dmSyncDir()}

func dmCheckCheckpoint(body []dmOp) map[string]bool {
	ops := dmCat(dmBase, body)
	bad := map[string]bool{}
	for n := len(dmBase); n <= len(ops); n++ {
		floor := dmDurableOf(ops, n, "p")
		dmRunPrefix(ops, n, func(files map[string]dmVal, _ map[string]string) {
			meta, ok := files["m"]
			if !ok {
				meta = dmEmpty
			}
			if meta == dmEmpty {
				bad["sidecar empty or lost after rename"] = true
			} else if meta.n > floor {
				bad["durable_offset exceeds durable data"] = true
			}
		})
	}
	return bad
}

// TestDMCheckpointProtocols ports the "Checkpoint protocols" section.
//
// Python output:
//
//	published: sync partial, atomic replace      sidecar empty or lost after rename
//	variant: sidecar before partial sync         durable_offset exceeds durable data
//	revised: CP1 to CP6                          safe
func TestDMCheckpointProtocols(t *testing.T) {
	cases := []struct {
		label string
		body  []dmOp
		want  []string // nil means safe
	}{
		{"published: sync partial, atomic replace", dmCheckpointOld(), []string{"sidecar empty or lost after rename"}},
		{"variant: sidecar before partial sync", dmCheckpointReversed(), []string{"durable_offset exceeds durable data"}},
		{"revised: CP1 to CP6", dmCheckpointNew(), nil},
	}
	for _, c := range cases {
		got := dmSortedKeys(dmCheckCheckpoint(c.body))
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: unsafe states %q, want %q", c.label, got, c.want)
		}
	}
}

// ---------------------------------------------------------------------------
// Finalisation protocols: FULL, PREFIX, RENAME, HARDLINK, recover, and
// check_finalize (ARCHITECTURE.md 7.10).
// ---------------------------------------------------------------------------

var dmFull = dmData(100)

var dmPrefix = []dmOp{dmWrite("p", dmFull), dmSync("p"), dmLink("f.part", "p"),
	dmWrite("s", dmSide(100, "receiving", "")), dmSync("s"), dmLink("m", "s"), dmSyncDir(),
	dmWrite("t", dmSide(100, "finalizing", "f")), dmSync("t"),
	dmLink("m.tmp", "t"), dmRename("m.tmp", "m"), dmSyncDir()}

var dmRenameOps = dmCat(dmPrefix, []dmOp{dmRename("f.part", "f"), dmSyncDir(), dmUnlink("m"), dmSyncDir()})

var dmHardlinkOps = dmCat(dmPrefix, []dmOp{dmLink("f", "p"), dmSyncDir(), dmUnlink("f.part"), dmSyncDir(),
	dmUnlink("m"), dmSyncDir()})

// dmRecover ports recover: the settled outcome of ARCHITECTURE.md 7.10.
func dmRecover(files map[string]dmVal, names map[string]string) string {
	meta, hasMeta := files["m"]
	_, p := names["f.part"]
	_, f := names["f"]
	if !hasMeta || meta.phase != "finalizing" {
		if f && !p {
			return "published"
		}
		if f && p {
			return "UNSAFE two names without a finalizing record"
		}
		return "resumable"
	}
	if f && p {
		if names["f"] != names["f.part"] {
			return "conflict held"
		}
		return "published" // remove partial name, then sidecar
	}
	if f {
		if files["f"] == dmFull {
			return "published"
		}
		return "UNSAFE incomplete final"
	}
	if p {
		if files["f.part"] == dmFull {
			return "publish again"
		}
		return "UNSAFE incomplete partial"
	}
	return "UNSAFE nothing left"
}

func dmCheckFinalize(ops []dmOp, oldHardlinkRule bool) (map[string]int, map[string]bool) {
	outcomes, bad := map[string]int{}, map[string]bool{}
	for n := len(dmPrefix); n <= len(ops); n++ {
		dmRunPrefix(ops, n, func(files map[string]dmVal, names map[string]string) {
			r := dmRecover(files, names)
			fIno, f := names["f"]
			pIno, p := names["f.part"]
			if oldHardlinkRule && f && p && fIno == pIno {
				r = "STUCK nlink is 2, resume refuses, no recovery"
			}
			outcomes[r]++
			if strings.HasPrefix(r, "UNSAFE") || strings.HasPrefix(r, "STUCK") {
				bad[r] = true
			}
		})
	}
	return outcomes, bad
}

// TestDMFinalisationProtocols ports the "Finalisation protocols" section.
//
// Python output:
//
//	rename no-replace, revised                   {'publish again': 2, 'published': 5}
//	hard link, revised recovery                  {'publish again': 2, 'published': 8}
//	hard link, published nlink rule              {'publish again': 2, 'STUCK nlink is 2, resume refuses, no recovery': 3, 'published': 5}
func TestDMFinalisationProtocols(t *testing.T) {
	const stuck = "STUCK nlink is 2, resume refuses, no recovery"
	cases := []struct {
		label    string
		ops      []dmOp
		old      bool
		outcomes map[string]int
		bad      []string
	}{
		{"rename no-replace, revised", dmRenameOps, false,
			map[string]int{"publish again": 2, "published": 5}, nil},
		{"hard link, revised recovery", dmHardlinkOps, false,
			map[string]int{"publish again": 2, "published": 8}, nil},
		{"hard link, published nlink rule", dmHardlinkOps, true,
			map[string]int{"publish again": 2, stuck: 3, "published": 5}, []string{stuck}},
	}
	for _, c := range cases {
		outcomes, bad := dmCheckFinalize(c.ops, c.old)
		if !maps.Equal(outcomes, c.outcomes) {
			t.Errorf("%s: outcomes %v, want %v", c.label, outcomes, c.outcomes)
		}
		if got := dmSortedKeys(bad); !slices.Equal(got, c.bad) {
			t.Errorf("%s: unsafe %q, want %q", c.label, got, c.bad)
		}
	}
}

// ---------------------------------------------------------------------------
// Shutdown and supervision model: RENAME_STEPS, LINK_STEPS, ORDER, World,
// worker_step, shutdown_step, probe_step, interleavings, check, explore.
//
// Interleavings of an abstract storage worker with shutdown. Assumed: aborting
// an async task never interrupts an operation that has already started.
// ---------------------------------------------------------------------------

var dmRenameSteps = []string{"claim", "F1", "F2start", "F2effect", "F2return", "F3", "F5", "commit"}
var dmLinkSteps = []string{"claim", "F1", "F2start", "F2effect", "F2return", "F3", "F4", "F5", "commit"}
var dmOrder = map[string]int{"open": 0, "claimed": 1, "intent": 2, "inflight": 3, "published": 4, "cleaned": 5}

// dmWorld ports World. outcome "" stands for None.
type dmWorld struct {
	gate               string
	ledger             string
	published          bool
	outcome            string
	clean              bool
	commitsAttempted   int
	unresolved         bool
	workerEnded        bool
	failAt             string // "" stands for None
	postPublishFailure bool
}

func dmNewWorld(failAt string) *dmWorld {
	return &dmWorld{gate: "open", ledger: "open", failAt: failAt}
}

// commit: first writer wins, later attempts are ignored.
func (w *dmWorld) commit(kind string, clean bool) {
	w.commitsAttempted++
	if w.outcome == "" {
		w.outcome, w.clean = kind, clean
	}
}

// dmWorkerStep ports worker_step: one step of the revised storage worker.
func dmWorkerStep(w *dmWorld, step string) {
	if w.workerEnded {
		return
	}
	switch step {
	case "claim":
		if w.gate != "open" {
			w.workerEnded = true // lost to cancel: touches nothing
			return
		}
		w.gate = "claimed"
		w.ledger = "claimed"
	case "F1":
		if w.failAt == "F1" {
			w.commit("Failed", false)
			w.workerEnded = true
			return
		}
		w.ledger = "intent"
	case "F2start":
		w.ledger = "inflight"
	case "F2effect":
		if w.failAt == "F2effect" { // target exists: nothing was published
			w.commit("Failed", false)
			w.workerEnded = true
			return
		}
		w.published = true
	case "F2return":
		w.ledger = "published"
	case "F3", "F4", "F5":
		if w.failAt == step {
			w.postPublishFailure = true // reported on Completed, the sequence stops
			w.commit("Completed", false)
			w.workerEnded = true
		}
	case "commit":
		w.commit("Completed", !w.postPublishFailure)
		w.workerEnded = true
	}
}

// dmShutdownStep ports shutdown_step.
func dmShutdownStep(w *dmWorld, step string) {
	switch step {
	case "request":
		if w.gate == "open" {
			w.gate = "closed" // same CAS as cancel()
		}
	case "supervise":
		if w.gate == "closed" {
			w.commit("Cancelled", false)
		}
	case "deadline":
		if w.gate == "open" {
			w.gate = "closed"
			w.commit("Cancelled", false)
		} else if w.gate == "claimed" && w.outcome == "" {
			if dmOrder[w.ledger] >= dmOrder["published"] {
				w.commit("Completed", false) // conservative, may understate
			} else {
				w.unresolved = true
			}
		}
	}
}

// dmProbeStep ports probe_step: the supervisor after the worker died
// uncommitted, with every lookup working.
func dmProbeStep(w *dmWorld) {
	if w.gate == "claimed" && w.outcome == "" {
		switch {
		case dmOrder[w.ledger] >= dmOrder["published"]:
			w.commit("Completed", false)
		case w.ledger == "inflight":
			if w.published {
				w.commit("Completed", false)
			} else {
				w.commit("Failed", false)
			}
		default:
			w.commit("Failed", false) // F2 never started
		}
	}
}

// dmInterleavings ports interleavings: every merge of a and b that keeps the
// order within each.
func dmInterleavings[T any](a, b []T) [][]T {
	if len(a) == 0 || len(b) == 0 {
		return [][]T{slices.Concat(a, b)}
	}
	var out [][]T
	for _, rest := range dmInterleavings(a[1:], b) {
		out = append(out, slices.Concat([]T{a[0]}, rest))
	}
	for _, rest := range dmInterleavings(a, b[1:]) {
		out = append(out, slices.Concat([]T{b[0]}, rest))
	}
	return out
}

// dmEv is one (who, step) event of an interleaving.
type dmEv struct{ who, step string }

func dmEvents(who string, steps []string) []dmEv {
	out := make([]dmEv, len(steps))
	for i, s := range steps {
		out[i] = dmEv{who, s}
	}
	return out
}

// dmCheck ports check.
func dmCheck(w *dmWorld, hung bool) []string {
	var problems []string
	kind := w.outcome
	if kind == "Cancelled" && (w.published || w.ledger != "open") {
		problems = append(problems, "Cancelled, but the worker acted or the file is published")
	}
	if kind == "Failed" && w.published {
		problems = append(problems, "Failed, but the file is published")
	}
	if kind == "Completed" && !w.published {
		problems = append(problems, "Completed, but the file is not published")
	}
	if w.outcome != "" && w.clean && w.postPublishFailure {
		problems = append(problems, "reported clean after a post-publication failure")
	}
	if kind == "" && !(hung && w.gate == "claimed" && w.unresolved) {
		problems = append(problems, "no outcome, and not reported unresolved")
	}
	return problems
}

// dmExplore ports explore: the worker runs fully, fails at each failable
// step, hangs, or dies after any step.
func dmExplore(t *testing.T, steps []string) (seen, bad int, tally map[string]int) {
	shut := dmEvents("s", []string{"request", "supervise", "deadline"})
	type run struct {
		work   []string
		failAt string
		mode   string
	}
	var runs []run
	for _, failAt := range []string{"", "F1", "F2effect", "F3", "F4", "F5"} {
		if failAt == "" || slices.Contains(steps, failAt) {
			runs = append(runs, run{steps, failAt, "full"})
		}
	}
	for n := range len(steps) {
		runs = append(runs, run{steps[:n], "", "hang"}, run{steps[:n], "", "die"})
	}
	tally = map[string]int{}
	for _, r := range runs {
		for _, order := range dmInterleavings(dmEvents("w", r.work), shut) {
			w := dmNewWorld(r.failAt)
			for _, e := range order {
				if e.who == "w" {
					dmWorkerStep(w, e.step)
				} else {
					dmShutdownStep(w, e.step)
				}
			}
			if r.mode == "die" {
				dmProbeStep(w)
			}
			seen++
			problems := dmCheck(w, r.mode == "hang")
			if len(problems) > 0 {
				bad++
			}
			for _, p := range problems {
				t.Logf("VIOLATION %s %q %s %v", p, r.failAt, r.mode, order)
			}
			key := w.outcome
			if key == "" {
				key = "Unresolved"
			}
			tally[key]++
		}
	}
	return seen, bad, tally
}

// dmOldAt ports old_at: the published design, where the deadline aborts the
// task and the supervisor commits Cancelled. An operation already in flight
// still runs to completion.
func dmOldAt(steps []string, at int) *dmWorld {
	w := dmNewWorld("")
	for _, s := range steps[:at] {
		if s == "F2effect" {
			w.published = true
		}
		if s == "commit" {
			w.commit("Completed", false)
		}
	}
	if steps[at] == "F2effect" {
		w.published = true // in flight when aborted, it keeps running
	}
	w.commit("Cancelled", false)
	return w
}

// dmNewAt ports new_at: the revised design, the same deadline firing just
// before steps[at].
func dmNewAt(steps []string, at int, hangs bool) *dmWorld {
	w := dmNewWorld("")
	for _, s := range steps[:at] {
		dmWorkerStep(w, s)
	}
	dmShutdownStep(w, "request")
	dmShutdownStep(w, "supervise")
	dmShutdownStep(w, "deadline")
	if !hangs {
		for _, s := range steps[at:] {
			dmWorkerStep(w, s)
		}
	}
	return w
}

// dmLabel ports label.
func dmLabel(w *dmWorld) string {
	if w.outcome != "" {
		return w.outcome
	}
	if w.unresolved {
		return "Unresolved"
	}
	return "NONE"
}

func dmFileState(w *dmWorld) string {
	if w.published {
		return "published"
	}
	return "partial"
}

// TestDMShutdownDeadline ports the "Shutdown deadline at each finalisation
// step" table and the rename-in-flight line.
//
// Python output:
//
//	deadline before  old: outcome  old: file  verdict   new: outcome  new: file  new, worker hangs
//	claim            Cancelled     partial    ok        Cancelled     partial    Cancelled
//	F1               Cancelled     partial    ok        Completed     published  Unresolved
//	F2start          Cancelled     partial    ok        Completed     published  Unresolved
//	F2effect         Cancelled     published  FALSE     Completed     published  Unresolved
//	F2return         Cancelled     published  FALSE     Completed     published  Unresolved
//	F3               Cancelled     published  FALSE     Completed     published  Completed
//	F4               Cancelled     published  FALSE     Completed     published  Completed
//	F5               Cancelled     published  FALSE     Completed     published  Completed
//	commit           Cancelled     published  FALSE     Completed     published  Completed
//	old design reports Cancelled with the file published at 6 of 9 points
//	rename in flight at abort, old design: Cancelled, published True
func TestDMShutdownDeadline(t *testing.T) {
	type row struct {
		step, oldOutcome, oldFile, verdict, newOutcome, newFile, hangs string
	}
	want := []row{
		{"claim", "Cancelled", "partial", "ok", "Cancelled", "partial", "Cancelled"},
		{"F1", "Cancelled", "partial", "ok", "Completed", "published", "Unresolved"},
		{"F2start", "Cancelled", "partial", "ok", "Completed", "published", "Unresolved"},
		{"F2effect", "Cancelled", "published", "FALSE", "Completed", "published", "Unresolved"},
		{"F2return", "Cancelled", "published", "FALSE", "Completed", "published", "Unresolved"},
		{"F3", "Cancelled", "published", "FALSE", "Completed", "published", "Completed"},
		{"F4", "Cancelled", "published", "FALSE", "Completed", "published", "Completed"},
		{"F5", "Cancelled", "published", "FALSE", "Completed", "published", "Completed"},
		{"commit", "Cancelled", "published", "FALSE", "Completed", "published", "Completed"},
	}
	if len(want) != len(dmLinkSteps) {
		t.Fatalf("table has %d rows, LINK_STEPS has %d", len(want), len(dmLinkSteps))
	}
	oldFalse := 0
	for at, step := range dmLinkSteps {
		old, nw, stuck := dmOldAt(dmLinkSteps, at), dmNewAt(dmLinkSteps, at, false), dmNewAt(dmLinkSteps, at, true)
		isFalse := old.outcome == "Cancelled" && old.published
		if isFalse {
			oldFalse++
		}
		verdict := "ok"
		if isFalse {
			verdict = "FALSE"
		}
		got := row{step, old.outcome, dmFileState(old), verdict, dmLabel(nw), dmFileState(nw), dmLabel(stuck)}
		if got != want[at] {
			t.Errorf("deadline before %s: got %+v, want %+v", step, got, want[at])
		}
		if p := dmCheck(nw, false); len(p) > 0 {
			t.Errorf("deadline before %s, revised design: %q", step, p)
		}
		if p := dmCheck(stuck, true); len(p) > 0 {
			t.Errorf("deadline before %s, revised design, worker hangs: %q", step, p)
		}
	}
	if oldFalse != 6 {
		t.Errorf("old design reports Cancelled with the file published at %d of %d points, want 6",
			oldFalse, len(dmLinkSteps))
	}

	inflight := dmOldAt(dmRenameSteps, slices.Index(dmRenameSteps, "F2effect"))
	if inflight.outcome != "Cancelled" || !inflight.published {
		t.Errorf("rename in flight at abort, old design: %s, published %v; want Cancelled, true",
			inflight.outcome, inflight.published)
	}
}

// TestDMShutdownInterleavings ports "Exhaustive interleavings, revised design".
//
// Python output:
//
//	rename path       1485 interleavings, 0 violations, outcomes {'Completed': 670, 'Cancelled': 465, 'Failed': 255, 'Unresolved': 95}
//	hard-link path    2310 interleavings, 0 violations, outcomes {'Completed': 1190, 'Cancelled': 660, 'Failed': 345, 'Unresolved': 115}
func TestDMShutdownInterleavings(t *testing.T) {
	cases := []struct {
		name  string
		steps []string
		seen  int
		tally map[string]int
	}{
		{"rename path", dmRenameSteps, 1485,
			map[string]int{"Completed": 670, "Cancelled": 465, "Failed": 255, "Unresolved": 95}},
		{"hard-link path", dmLinkSteps, 2310,
			map[string]int{"Completed": 1190, "Cancelled": 660, "Failed": 345, "Unresolved": 115}},
	}
	for _, c := range cases {
		seen, bad, tally := dmExplore(t, c.steps)
		if seen != c.seen || bad != 0 || !maps.Equal(tally, c.tally) {
			t.Errorf("%s: %d interleavings, %d violations, outcomes %v; want %d, 0, %v",
				c.name, seen, bad, tally, c.seen, c.tally)
		}
	}
}

// ---------------------------------------------------------------------------
// Publication probe model: BUDGET, probe, PROBE_TABLE, old_worker_rule,
// old_postmortem, Run, p_worker, p_postmortem, ORDER_P, p_reconcile,
// p_shutdown, may_discard, may_republish, p_host, p_check, startup_new,
// RECOVERY_TABLE, startup_old, startup_safe (ARCHITECTURE.md 6 and 7.10).
//
// A probe sees lookups, not the truth. Each lookup returns "ours", "other",
// "none", or "error". Filesystem assumptions FA-1 and FA-2 hold, except in the
// scenarios that break them on purpose.
// ---------------------------------------------------------------------------

const dmBudget = 8 // reconciliation attempts before a record goes dormant

// dmProbe ports probe: the single classification used by the worker, the
// reconciler, and recovery.
func dmProbe(n, p string) string {
	if n == "error" {
		return "Indeterminate"
	}
	if n == "ours" {
		return "Same" // conclusive whatever the partial name shows
	}
	if p != "ours" {
		return "Indeterminate" // our file is at neither name, nothing is established
	}
	if n == "none" {
		return "Absent"
	}
	return "Different"
}

// dmPair is a (final-name lookup, partial-name lookup) pair.
type dmPair struct{ n, p string }

var dmProbeTable = map[dmPair]string{
	{"ours", "ours"}: "Same", {"ours", "none"}: "Same", {"ours", "other"}: "Same",
	{"none", "ours"}:  "Absent",
	{"other", "ours"}: "Different",
	{"none", "none"}:  "Indeterminate", {"other", "none"}: "Indeterminate",
	{"none", "other"}: "Indeterminate", {"other", "other"}: "Indeterminate",
	{"error", "ours"}: "Indeterminate", {"error", "none"}: "Indeterminate",
	{"error", "other"}: "Indeterminate", {"error", "error"}: "Indeterminate",
	{"ours", "error"}: "Same", {"none", "error"}: "Indeterminate",
	{"other", "error"}: "Indeterminate",
}

// dmOldWorkerRule ports old_worker_rule: ARCHITECTURE.md 7.10 before the
// revision, where anything but a match is a failure.
func dmOldWorkerRule(n string) string {
	if n == "ours" {
		return "Continue"
	}
	return "Failed"
}

// dmOldPostmortem ports old_postmortem: ARCHITECTURE.md 6 before the
// revision. The ledger was not consulted.
func dmOldPostmortem(n string) string {
	if n == "ours" {
		return "Completed"
	}
	return "Failed"
}

// dmRun ports Run: one transfer after F1, with an F2 result and a schedule of
// working lookups. owner "" and outcome "" stand for None.
type dmRun struct {
	f2                  string   // ok, lost_reply, no_effect, conflict
	sight               []string // which lookups fail in each probe: ok, n, p, both
	rename              bool
	n, p                string
	gate                string
	ledger              string
	outcome             string
	kinds               map[string]bool
	workerEnded         bool
	queued              bool // record held by the reconciler
	reconcilerLive      bool
	owner               string
	unresolvedListed    bool
	touchedWhileUnknown []string
	// noCAS models a gate whose close ignores a claim, to show that the
	// discard check can fire (TestDMDiscardNeedsClosedGate). The real gate
	// is machine.Gate: it leaves open at most once, by CAS.
	noCAS bool
}

func dmNewRun(f2 string, sight []string, rename bool) *dmRun {
	n := "none"
	if f2 == "conflict" {
		n = "other"
	}
	return &dmRun{
		f2: f2, sight: slices.Clone(sight), rename: rename,
		n: n, p: "ours", gate: "claimed", ledger: "intent",
		kinds: map[string]bool{}, reconcilerLive: true, owner: "worker",
	}
}

func (r *dmRun) commit(kind string) {
	r.kinds[kind] = true
	if r.outcome == "" {
		r.outcome = kind
	}
}

func (r *dmRun) peek() (string, string) {
	fails := "ok"
	if len(r.sight) > 0 {
		fails = r.sight[0]
	}
	n, p := r.n, r.p
	if fails == "n" || fails == "both" {
		n = "error"
	}
	if fails == "p" || fails == "both" {
		p = "error"
	}
	return n, p
}

func (r *dmRun) look() (string, string) {
	n, p := r.peek()
	if len(r.sight) > 0 {
		r.sight = r.sight[1:]
	}
	return n, p
}

func (r *dmRun) publish() {
	r.n = "ours"
	if r.rename {
		r.p = "none"
	}
}

// resolve is the reconciler action on a probe result. It never publishes or
// deletes.
func (r *dmRun) resolve(result string) bool {
	switch result {
	case "Same":
		r.ledger = "published"
		r.commit("Completed")
	case "Absent":
		r.commit("Failed")
	case "Different":
		r.commit("FailedFinalExists")
	}
	return result != "Indeterminate"
}

func dmPWorker(r *dmRun, step string) {
	if r.workerEnded {
		return
	}
	switch step {
	case "F2start":
		r.ledger = "inflight"
	case "F2effect":
		if r.f2 == "ok" || r.f2 == "lost_reply" {
			r.publish()
		}
	case "F2return":
		if r.f2 == "ok" {
			r.ledger = "published"
			return
		}
		switch dmProbe(r.look()) {
		case "Same":
			r.ledger = "published"
		case "Absent":
			r.commit("Failed")
			r.workerEnded = true
		case "Different":
			r.commit("FailedFinalExists")
			r.workerEnded = true
		default:
			r.ledger = "unknown"
			r.workerEnded = true
			if r.reconcilerLive {
				r.queued, r.owner = true, "reconciler"
			} else {
				r.owner = "startup"
			}
		}
	case "commit":
		r.commit("Completed")
		r.workerEnded = true
	}
}

var dmOrderP = map[string]int{"intent": 2, "inflight": 3, "unknown": 3, "published": 4}

// dmPPostmortem ports p_postmortem: the supervisor once the worker has
// exited. The ledger is read before any probe.
func dmPPostmortem(r *dmRun) {
	if r.outcome != "" {
		return
	}
	switch {
	case dmOrderP[r.ledger] >= dmOrderP["published"]:
		r.commit("Completed")
	case r.ledger == "inflight":
		if r.reconcilerLive {
			r.queued, r.owner = true, "reconciler"
		} else {
			r.owner = "startup"
		}
	case r.ledger != "unknown":
		r.commit("Failed")
	}
}

func dmPReconcile(r *dmRun) {
	if r.queued && r.outcome == "" && r.reconcilerLive {
		if r.resolve(dmProbe(r.look())) {
			r.queued = false
			r.owner = ""
		}
	}
}

// closeGate is machine.Gate.Close, which shutdown (AfterTaskExit) and the
// host's CancelAndDiscard (Gate.Cancel) both call: open to closed only. A run
// starts claimed, so it never closes, which is why no discard may happen.
func (r *dmRun) closeGate() {
	if r.gate == "open" || r.noCAS {
		r.gate = "closed"
	}
}

// dmPShutdown ports p_shutdown: at the deadline a final pass has run, the
// reconciler stops, and the report is written. Unlike the Python, it also
// tries to close the gate, as the supervisor does when the task exits; with a
// real gate this changes nothing, so the printed numbers stand.
func dmPShutdown(r *dmRun) {
	r.closeGate()
	if r.outcome == "" && dmOrderP[r.ledger] >= dmOrderP["published"] {
		r.commit("Completed")
	}
	r.reconcilerLive = false
	if r.outcome == "" {
		r.unresolvedListed = true
		if r.queued {
			r.queued, r.owner = false, "startup"
		}
	}
}

func dmMayDiscard(r *dmRun) bool { return r.gate == "closed" }

// dmMayRepublish ports may_republish: a new request for the partial runs
// recovery first, if it can get the lock.
func dmMayRepublish(r *dmRun) bool {
	if r.owner == "worker" || r.owner == "reconciler" {
		return false // the lock is still held, so this is Held(Busy)
	}
	return dmStartupNew(r.peek()) == "row 1 publish"
}

// dmPHost ports p_host: the host tries discard and retry at this point.
// Neither may touch an unknown file. The discard is CancelAndDiscard: it
// closes the gate if it can, and Worker.discard runs only on a closed gate.
// The Python checks may_discard without the close, so the check could never
// fire there.
func dmPHost(r *dmRun) {
	if r.outcome == "" {
		r.closeGate()
		if dmMayDiscard(r) {
			r.touchedWhileUnknown = append(r.touchedWhileUnknown, "discard")
		}
		n, p := r.peek()
		if dmMayRepublish(r) && (n == "error" || p == "error" || r.owner == "worker" || r.owner == "reconciler") {
			r.touchedWhileUnknown = append(r.touchedWhileUnknown, "republish")
		}
	}
}

func dmPCheck(r *dmRun) []string {
	var problems []string
	published := r.n == "ours"
	if r.outcome == "Completed" && !published {
		problems = append(problems, "Completed, but the file is not published")
	}
	if (r.outcome == "Failed" || r.outcome == "FailedFinalExists") && published {
		problems = append(problems, "Failed, but the file is published")
	}
	if len(r.kinds) > 1 {
		problems = append(problems, "conflicting commits "+strings.Join(dmSortedKeys(r.kinds), ","))
	}
	if r.outcome == "" {
		if r.owner == "" {
			problems = append(problems, "no outcome and no owner")
		}
		if dmOrderP[r.ledger] >= dmOrderP["published"] && r.workerEnded {
			problems = append(problems, "publication known, but no outcome")
		}
		if r.ledger == "intent" && r.workerEnded {
			problems = append(problems, "F2 never started, but no outcome")
		}
	}
	// Checked whatever the final outcome: a discard or republish made while
	// publication was unknown is unsafe even if a later probe settles it.
	// The Python checks it only for runs that end unresolved.
	if len(r.touchedWhileUnknown) > 0 {
		problems = append(problems, "acted on files while publication was unknown")
	}
	return problems
}

// dmStartupNew ports startup_new: ARCHITECTURE.md 7.10 recovery, the row
// chosen from the same probe inputs.
func dmStartupNew(n, p string) string {
	switch {
	case n == "ours" && p == "error":
		return "row 7 held" // published, cleanup waits
	case n == "error" || p == "error" || p == "other":
		return "row 6 held"
	case p == "ours" && n == "none":
		return "row 1 publish"
	case p != "ours" && n == "ours":
		return "row 2 clean"
	case p == "ours" && n == "ours":
		return "row 3 clean"
	case n == "other":
		return "row 4 held"
	}
	return "row 5 held"
}

var dmRecoveryTable = map[dmPair]string{
	{"none", "ours"}:  "row 1 publish",
	{"ours", "none"}:  "row 2 clean",
	{"ours", "ours"}:  "row 3 clean",
	{"other", "ours"}: "row 4 held", {"other", "none"}: "row 4 held",
	{"none", "none"}:  "row 5 held",
	{"none", "other"}: "row 6 held", {"ours", "other"}: "row 6 held", {"other", "other"}: "row 6 held",
	{"error", "ours"}: "row 6 held", {"error", "none"}: "row 6 held", {"error", "other"}: "row 6 held",
	{"error", "error"}: "row 6 held", {"none", "error"}: "row 6 held", {"other", "error"}: "row 6 held",
	{"ours", "error"}: "row 7 held",
}

// dmStartupOld ports startup_old: the earlier recovery table had no row for a
// failed lookup, so an error read as absent.
func dmStartupOld(n, p string) string {
	if n == "error" {
		n = "none"
	}
	if p == "error" {
		p = "none"
	}
	return dmStartupNew(n, p)
}

// dmStartupSafe ports startup_safe: a file-changing row is safe only if it
// rests on lookups that worked.
func dmStartupSafe(n, p, row string) bool {
	return strings.HasSuffix(row, "held") || (n != "error" && p != "error")
}

// TestDMPublicationProbeCases ports "Publication probe, earlier and revised
// rules" (the CASES table) and the probe truth table.
//
// Python output:
//
//	case                                           file       probe          earlier    revised     verdict on earlier
//	F2 error, published, lookups work              published  Same           Continue   Continue    ok
//	F2 error, published, lookups fail              published  Indeterminate  Failed     Unresolved  FALSE
//	F2 error, not published, lookups fail          not        Indeterminate  Failed     Unresolved  right by luck
//	F2 error, not published, lookups work          not        Absent         Failed     Failed      ok
//	F2 error, other file at N, lookups fail        not        Indeterminate  Failed     Unresolved  right by luck
//	F2 error, other file at N, lookups work        not        Different      Failed     Conflict    ok
//	hard link done, error, lookups fail            published  Indeterminate  Failed     Unresolved  FALSE
//	worker died in F2, published, lookups fail     published  Indeterminate  Failed     Unresolved  FALSE
//	worker died in F2, unpublished, lookups fail   not        Indeterminate  Failed     Unresolved  right by luck
//	worker died after success, lookups fail        published  Indeterminate  Failed     Completed   FALSE
//	worker died before F2, lookups fail            not        Indeterminate  Failed     Failed      ok
//	earlier rules commit Failed with the file published in 4 of 11 cases, and guess correctly without evidence in 3
//	probe truth table: 16 lookup pairs, 0 mismatches
func TestDMPublicationProbeCases(t *testing.T) {
	type out struct{ file, probe, earlier, revised, verdict string }
	cases := []struct {
		name, where, n, p string
		sees              bool
		ledger            string
		want              out
	}{
		{"F2 error, published, lookups work", "worker", "ours", "none", true, "intent",
			out{"published", "Same", "Continue", "Continue", "ok"}},
		{"F2 error, published, lookups fail", "worker", "ours", "none", false, "intent",
			out{"published", "Indeterminate", "Failed", "Unresolved", "FALSE"}},
		{"F2 error, not published, lookups fail", "worker", "none", "ours", false, "intent",
			out{"not", "Indeterminate", "Failed", "Unresolved", "right by luck"}},
		{"F2 error, not published, lookups work", "worker", "none", "ours", true, "intent",
			out{"not", "Absent", "Failed", "Failed", "ok"}},
		{"F2 error, other file at N, lookups fail", "worker", "other", "ours", false, "intent",
			out{"not", "Indeterminate", "Failed", "Unresolved", "right by luck"}},
		{"F2 error, other file at N, lookups work", "worker", "other", "ours", true, "intent",
			out{"not", "Different", "Failed", "Conflict", "ok"}},
		{"hard link done, error, lookups fail", "worker", "ours", "ours", false, "intent",
			out{"published", "Indeterminate", "Failed", "Unresolved", "FALSE"}},
		{"worker died in F2, published, lookups fail", "dead", "ours", "none", false, "inflight",
			out{"published", "Indeterminate", "Failed", "Unresolved", "FALSE"}},
		{"worker died in F2, unpublished, lookups fail", "dead", "none", "ours", false, "inflight",
			out{"not", "Indeterminate", "Failed", "Unresolved", "right by luck"}},
		{"worker died after success, lookups fail", "dead", "ours", "none", false, "published",
			out{"published", "Indeterminate", "Failed", "Completed", "FALSE"}},
		{"worker died before F2, lookups fail", "dead", "none", "ours", false, "intent",
			out{"not", "Indeterminate", "Failed", "Failed", "ok"}},
	}
	toAction := map[string]string{"Same": "Continue", "Absent": "Failed", "Different": "Conflict",
		"Indeterminate": "Unresolved"}
	toOutcome := map[string]string{"Same": "Completed", "Absent": "Failed", "Different": "Conflict",
		"Indeterminate": "Unresolved"}
	misclassified, lucky := 0, 0
	for _, c := range cases {
		vn, vp := c.n, c.p
		if !c.sees {
			vn, vp = "error", "error"
		}
		result := dmProbe(vn, vp)
		var earlier, revised string
		if c.where == "worker" {
			earlier = dmOldWorkerRule(vn)
			revised = toAction[result]
		} else {
			earlier = dmOldPostmortem(vn)
			switch c.ledger {
			case "published":
				revised = "Completed"
			case "inflight":
				revised = toOutcome[result]
			default:
				revised = "Failed"
			}
		}
		published := c.n == "ours"
		falseOld := earlier == "Failed" && published
		falseNew := (revised == "Failed" || revised == "Conflict") && published
		verdict := "ok"
		if falseOld {
			verdict = "FALSE"
			misclassified++
		} else if earlier == "Failed" && !c.sees && revised == "Unresolved" {
			verdict = "right by luck"
			lucky++
		}
		file := "not"
		if published {
			file = "published"
		}
		if got := (out{file, result, earlier, revised, verdict}); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
		if falseNew {
			t.Errorf("%s: revised rule %s with the file published", c.name, revised)
		}
	}
	if misclassified != 4 || lucky != 3 || len(cases) != 11 {
		t.Errorf("earlier rules commit Failed with the file published in %d of %d cases, lucky in %d; want 4 of 11, 3",
			misclassified, len(cases), lucky)
	}

	mismatches := 0
	for k, v := range dmProbeTable {
		if dmProbe(k.n, k.p) != v {
			mismatches++
			t.Errorf("probe(%s, %s) = %s, table says %s", k.n, k.p, dmProbe(k.n, k.p), v)
		}
	}
	if len(dmProbeTable) != 16 || mismatches != 0 {
		t.Errorf("probe truth table: %d lookup pairs, %d mismatches; want 16, 0", len(dmProbeTable), mismatches)
	}
}

// dmExploreProbes ports explore_probes: worker, reconciler, and shutdown in
// every order, for every F2 result and lookup schedule.
// noCAS replaces the gate with one whose close ignores a claim; discards
// counts the runs where a discard was allowed while publication was unknown.
func dmExploreProbes(t *testing.T, rename, noCAS bool) (seen, bad, writes, discards int, tally map[string]int) {
	work := []string{"F2start", "F2effect", "F2return", "commit"}
	others := [][]dmEv{
		{{"r", "attempt"}, {"r", "attempt"}, {"s", "deadline"}},
		{{"r", "attempt"}, {"r", "attempt"}},
	}
	faults := []string{"ok", "n", "p", "both"}
	type fate struct {
		mode string
		cut  int
	}
	fates := []fate{{"full", len(work)}}
	for i := range len(work) {
		fates = append(fates, fate{"die", i})
	}
	for i := range len(work) {
		fates = append(fates, fate{"hang", i})
	}
	tally = map[string]int{}
	for _, f2 := range []string{"ok", "lost_reply", "no_effect", "conflict"} {
		for _, s0 := range faults {
			for _, s1 := range faults {
				for _, s2 := range faults {
					sight := []string{s0, s1, s2}
					for _, ft := range fates {
						steps := dmEvents("w", work[:ft.cut])
						if ft.mode != "hang" {
							steps = append(steps, dmEv{"x", "exit"})
						}
						for _, rest := range others {
							for _, order := range dmInterleavings(steps, rest) {
								r := dmNewRun(f2, sight, rename)
								r.noCAS = noCAS
								for _, e := range order {
									switch e.who {
									case "w":
										dmPWorker(r, e.step)
									case "x":
										r.workerEnded = true
										dmPPostmortem(r)
									case "r":
										n, p := r.n, r.p
										dmPReconcile(r)
										if r.n != n || r.p != p {
											writes++
										}
									default:
										dmPShutdown(r)
									}
									dmPHost(r)
								}
								seen++
								problems := dmPCheck(r)
								if r.outcome == "" && ft.mode != "hang" && !r.unresolvedListed {
									if r.owner != "reconciler" {
										problems = append(problems, "no outcome, not reported, and no live owner")
									}
								}
								if len(problems) > 0 {
									bad++
								}
								if slices.Contains(r.touchedWhileUnknown, "discard") {
									discards++
								}
								for _, x := range problems {
									if !noCAS {
										t.Logf("VIOLATION %s %s %v %s %v", x, f2, sight, ft.mode, order)
									}
								}
								key := r.outcome
								if key == "" {
									owner := r.owner
									if owner == "" {
										owner = "None"
									}
									key = "Unresolved, " + owner
								}
								tally[key]++
							}
						}
					}
				}
			}
		}
	}
	return seen, bad, writes, discards, tally
}

// TestDMProbeInterleavings ports "Exhaustive interleavings: F2 result, lookup
// schedule, worker fate, reconciler, shutdown".
//
// Python output:
//
//	rename path      60160 interleavings, 0 violations, 0 probe jobs changed a name
//	                {'Completed': 15096, 'Failed': 5917, 'FailedFinalExists': 3885, 'Unresolved, reconciler': 7924, 'Unresolved, startup': 19018, 'Unresolved, worker': 8320}
//	hard-link path   60160 interleavings, 0 violations, 0 probe jobs changed a name
//	                {'Completed': 15096, 'Failed': 5917, 'FailedFinalExists': 3885, 'Unresolved, reconciler': 7924, 'Unresolved, startup': 19018, 'Unresolved, worker': 8320}
func TestDMProbeInterleavings(t *testing.T) {
	want := map[string]int{"Completed": 15096, "Failed": 5917, "FailedFinalExists": 3885,
		"Unresolved, reconciler": 7924, "Unresolved, startup": 19018, "Unresolved, worker": 8320}
	for _, c := range []struct {
		name   string
		rename bool
	}{{"rename path", true}, {"hard-link path", false}} {
		seen, bad, writes, discards, tally := dmExploreProbes(t, c.rename, false)
		if seen != 60160 || bad != 0 || writes != 0 || discards != 0 || !maps.Equal(tally, want) {
			t.Errorf("%s: %d interleavings, %d violations, %d probe jobs changed a name, %d discards, %v; want 60160, 0, 0, 0, %v",
				c.name, seen, bad, writes, discards, tally, want)
		}
	}
}

// TestDMDiscardNeedsClosedGate shows that the discard check in dmPHost is
// live: with a gate whose close ignores the claim, the host's discard runs
// while publication is unknown and the exploration reports it. With the real
// gate (TestDMProbeInterleavings) the claim keeps the gate from closing and
// no discard happens. This is not in the Python, which prints no such line.
func TestDMDiscardNeedsClosedGate(t *testing.T) {
	for _, rename := range []bool{true, false} {
		seen, bad, _, discards, _ := dmExploreProbes(t, rename, true)
		if seen != 60160 || discards == 0 || bad < discards {
			t.Errorf("rename %v: %d interleavings, %d violations, %d discards while unknown; want 60160 and discards reported",
				rename, seen, bad, discards)
		}
	}
}

// TestDMStartupRecovery ports "Startup recovery with failed lookups".
//
// Python output:
//
//	recovery truth table: 16 lookup pairs, 0 mismatches
//	20 combinations. Earlier table changes files on a failed lookup in 5, revised table in 0
func TestDMStartupRecovery(t *testing.T) {
	mismatches := 0
	for k, v := range dmRecoveryTable {
		if got := dmStartupNew(k.n, k.p); got != v {
			mismatches++
			t.Errorf("startup_new(%s, %s) = %s, table says %s", k.n, k.p, got, v)
		}
	}
	if len(dmRecoveryTable) != 16 || mismatches != 0 {
		t.Errorf("recovery truth table: %d lookup pairs, %d mismatches; want 16, 0", len(dmRecoveryTable), mismatches)
	}

	states := []dmPair{{"ours", "none"}, {"ours", "ours"}, {"none", "ours"}, {"other", "ours"}, {"none", "none"}}
	total, unsafeOld, unsafeNew := 0, 0, 0
	for _, s := range states {
		for _, nErr := range []bool{false, true} {
			for _, pErr := range []bool{false, true} {
				n, p := s.n, s.p
				if nErr {
					n = "error"
				}
				if pErr {
					p = "error"
				}
				total++
				if !dmStartupSafe(n, p, dmStartupOld(n, p)) {
					unsafeOld++
				}
				if !dmStartupSafe(n, p, dmStartupNew(n, p)) {
					unsafeNew++
				}
			}
		}
	}
	if total != 20 || unsafeOld != 5 || unsafeNew != 0 {
		t.Errorf("%d combinations, earlier table unsafe in %d, revised in %d; want 20, 5, 0",
			total, unsafeOld, unsafeNew)
	}
}

// TestDMBrokenAssumptions ports "Assumptions broken on purpose". The revised
// rule is expected to be wrong here, so that the limit cannot be forgotten.
//
// Python output:
//
//	FA-2, stale negative lookup after a lost reply: Failed, file published: True
//	FA-1, effect after the error returned: Failed, file published: True
func TestDMBrokenAssumptions(t *testing.T) {
	stale := dmNewRun("lost_reply", []string{"ok"}, true)
	for _, s := range []string{"F2start", "F2effect"} {
		dmPWorker(stale, s)
	}
	trueN, trueP := stale.n, stale.p
	stale.n, stale.p = "none", "ours" // FA-2 broken: the lookup reports the state before the rename
	dmPWorker(stale, "F2return")
	stale.n, stale.p = trueN, trueP
	if stale.outcome != "Failed" || stale.n != "ours" {
		t.Errorf("FA-2, stale negative lookup after a lost reply: %s, file published: %v; want Failed, true",
			stale.outcome, stale.n == "ours")
	}

	late := dmNewRun("no_effect", []string{"ok"}, true)
	for _, s := range []string{"F2start", "F2effect", "F2return"} {
		dmPWorker(late, s)
	}
	late.publish() // FA-1 broken: the operation takes effect after it returned an error
	if late.outcome != "Failed" || late.n != "ours" {
		t.Errorf("FA-1, effect after the error returned: %s, file published: %v; want Failed, true",
			late.outcome, late.n == "ours")
	}
}

// ---------------------------------------------------------------------------
// Reconciler: one thread, one job at a time, a bounded budget per record,
// explicit re-arming. Ports class Reconciler.
// ---------------------------------------------------------------------------

type dmReconciler struct {
	left     map[string]int
	armed    map[string]bool
	attempts map[string]int
	threads  int
	stuck    bool
	recovery []string // queued recovery jobs, at most one per partial
	ran      map[string]int
	running  string // recovery job the thread is inside, "" for None
	stopped  bool
}

func dmNewReconciler(records ...string) *dmReconciler {
	rec := &dmReconciler{left: map[string]int{}, armed: map[string]bool{}, attempts: map[string]int{},
		threads: 1, ran: map[string]int{}}
	for _, r := range records {
		rec.left[r] = dmBudget
		rec.armed[r] = true
		rec.attempts[r] = 0
	}
	return rec
}

func (rec *dmReconciler) tick(inspect, recover func(string) string) bool {
	if rec.stuck {
		return false
	}
	var ready []string
	for r := range rec.armed {
		if rec.left[r] > 0 {
			ready = append(ready, r)
		}
	}
	sort.Strings(ready)
	if len(ready) == 0 {
		if len(rec.recovery) == 0 {
			return false
		}
		p := rec.recovery[0]
		rec.recovery = rec.recovery[1:]
		rec.ran[p]++
		if recover(p) == "hang" {
			rec.stuck = true
			rec.running = p
		}
		return true
	}
	r := ready[0]
	rec.left[r]--
	rec.attempts[r]++
	result := inspect(r)
	switch {
	case result == "hang":
		rec.stuck = true
	case result != "Indeterminate":
		delete(rec.armed, r)
		rec.left[r] = 0
	case rec.left[r] == 0:
		delete(rec.armed, r) // dormant
	}
	return true
}

func (rec *dmReconciler) rearm(records, partials []string) {
	for _, r := range records {
		if _, known := rec.left[r]; known && !rec.armed[r] {
			rec.armed[r] = true
			rec.left[r] = 1
		}
	}
	for _, p := range partials {
		if !slices.Contains(rec.recovery, p) && !rec.stopped {
			rec.recovery = append(rec.recovery, p)
		}
	}
}

// stop is shutdown: drop queued recovery jobs, and report one the thread is
// still inside.
func (rec *dmReconciler) stop() []string {
	rec.stopped = true
	rec.recovery = nil
	if rec.running != "" {
		return []string{rec.running}
	}
	return nil
}

func dmConst(s string) func(string) string { return func(string) string { return s } }

// TestDMReconciliationBounds ports "Reconciliation bounds".
//
// Python output:
//
//	never-readable records: {'a': 8, 'b': 8} attempts, then dormant: True
//	no probe while dormant: True, a repeated re-arm gives one attempt: True
//	hung probe: threads 1, other record waits rather than a thread being added: True
func TestDMReconciliationBounds(t *testing.T) {
	rec := dmNewReconciler("a", "b")
	steps := 0
	for rec.tick(dmConst("Indeterminate"), nil) && steps < 1000 {
		steps++
	}
	wantAttempts := map[string]int{"a": dmBudget, "b": dmBudget}
	if len(rec.armed) != 0 || !maps.Equal(rec.attempts, wantAttempts) {
		t.Errorf("never-readable records: %v attempts, armed %v; want %v and dormant",
			rec.attempts, rec.armed, wantAttempts)
	}
	idle := !rec.tick(dmConst("Indeterminate"), nil)
	rec.rearm([]string{"a"}, nil)
	rec.rearm([]string{"a"}, nil)
	one := rec.tick(dmConst("Indeterminate"), nil) && !rec.tick(dmConst("Indeterminate"), nil)
	if !idle || !one {
		t.Errorf("no probe while dormant: %v, a repeated re-arm gives one attempt: %v; want true, true", idle, one)
	}

	rec = dmNewReconciler("a", "b")
	rec.tick(dmConst("hang"), nil)
	blocked := !rec.tick(dmConst("Same"), nil)
	if !blocked || rec.threads != 1 {
		t.Errorf("hung probe: threads %d, other record waits: %v; want 1, true", rec.threads, blocked)
	}
}

// ---------------------------------------------------------------------------
// Reconciler job permissions: Disk, recovery_job, check_recovery_job,
// lock_pass (ARCHITECTURE.md 6 "Reconciler jobs" and 7.10).
//
// A probe job has to leave the disk alone, which dmExploreProbes checks. A
// recovery job follows dmStartupNew, so it cannot drift from the startup table.
// ---------------------------------------------------------------------------

// dmNoStop stands for the Python's steps=None: no stop during the job.
const dmNoStop = -1

type dmDiskState struct {
	n, p    string
	sidecar bool
}

type dmDisk struct {
	n, p     string
	sidecar  bool
	problems []string
	changes  int
	taken    bool // another file reached the final name during the job
}

func dmNewDisk(n, p string) *dmDisk { return &dmDisk{n: n, p: p, sidecar: true} }

func (d *dmDisk) state() dmDiskState { return dmDiskState{d.n, d.p, d.sidecar} }

func (d *dmDisk) see(faults string) (string, string) {
	n, p := d.n, d.p
	if faults == "n" || faults == "both" {
		n = "error"
	}
	if faults == "p" || faults == "both" {
		p = "error"
	}
	return n, p
}

func (d *dmDisk) publish(rename bool) {
	if d.n == "ours" {
		d.problems = append(d.problems, "published over an existing final name")
	}
	d.changes++
	d.n = "ours"
	if rename {
		d.p = "none"
	}
}

func (d *dmDisk) removePartialName() {
	if d.n != "ours" || d.p != "ours" {
		d.problems = append(d.problems, "removed the partial name without two confirmed names")
	}
	d.changes++
	d.p = "none"
}

func (d *dmDisk) removeSidecar() {
	if d.n != "ours" || d.p == "ours" {
		d.problems = append(d.problems, "removed the sidecar before publication finished")
	}
	d.changes++
	d.sidecar = false
}

// dmRecoveryJob ports recovery_job: one retry job. Stop allows `steps`
// file-changing steps, dmNoStop for no stop.
func dmRecoveryJob(d *dmDisk, first, second, f2 string, rename, busy bool, steps int) string {
	left := steps
	goOn := func() bool {
		if left == 0 {
			return false
		}
		if left != dmNoStop {
			left--
		}
		return true
	}

	if busy {
		return "skipped busy"
	}
	row := dmStartupNew(d.see(first))
	if strings.HasSuffix(row, "held") {
		return row
	}
	if row == "row 1 publish" {
		if !goOn() {
			return row
		}
		switch f2 {
		case "conflict":
			d.n, d.taken = "other", true // the name was taken first, and F2 cannot replace it
		case "ok", "lost_reply":
			d.publish(rename)
		}
		if f2 != "ok" {
			switch dmProbe(d.see(second)) {
			case "Absent":
				return "row 1 kept"
			case "Different":
				return "row 4 held"
			case "Indeterminate":
				return "row 6 held"
			}
		}
	}
	if !goOn() {
		return row // F3
	}
	if row == "row 3 clean" || (row == "row 1 publish" && !rename) {
		if !goOn() {
			return row
		}
		d.removePartialName()
	}
	if !goOn() {
		return row
	}
	d.removeSidecar()
	return "clean"
}

// dmCheckRecoveryJob ports check_recovery_job: run a job, then a fault-free
// recovery after it, as a crash or a later retry would.
func dmCheckRecoveryJob(n, p, first, second, f2 string, rename, busy bool, steps int) []string {
	d := dmNewDisk(n, p)
	before := d.state()
	result := dmRecoveryJob(d, first, second, f2, rename, busy, steps)
	problems := slices.Clone(d.problems)
	seen := len(d.problems)
	changed := d.state() != before
	if busy && changed {
		problems = append(problems, "changed a file without the lock")
	}
	if fn, fp := dmNewDisk(n, p).see(first); (fn == "error" || fp == "error") && changed {
		problems = append(problems, "changed a file on a failed lookup")
	}
	if strings.HasSuffix(result, "held") && !d.sidecar {
		problems = append(problems, "cleaned up after an uncertain result")
	}
	if steps != dmNoStop && d.changes > steps {
		problems = append(problems, "began a step after stop")
	}
	if (n == "other" || d.taken) && d.n != "other" {
		problems = append(problems, "replaced a file it does not own")
	}
	if (n == "ours" || p == "ours") && d.n != "ours" && d.p != "ours" {
		problems = append(problems, "lost the file")
	}
	for range 3 {
		dmRecoveryJob(d, "ok", "ok", "ok", rename, false, dmNoStop)
	}
	problems = append(problems, d.problems[seen:]...)
	settled := d.state()
	result = dmRecoveryJob(d, "ok", "ok", "ok", rename, false, dmNoStop)
	if d.state() != settled {
		problems = append(problems, "recovery is not idempotent")
	}
	published := d.n == "ours" && d.p != "ours" && !d.sidecar
	if !published && !strings.HasSuffix(result, "held") {
		problems = append(problems, "did not settle: "+result)
	}
	return problems
}

// dmLockPass ports lock_pass: two recovery passes on one partial, in a chosen
// order. Returns what went wrong.
func dmLockPass(events []dmEv) []string {
	n, holder := "none", ""
	// views[who] present with busy=true is the Python's views[who] = None.
	type view struct {
		busy bool
		n    string
	}
	views := map[string]view{}
	var acted, problems []string
	for _, e := range events {
		who := e.who
		switch e.step {
		case "lock":
			if holder == "" {
				holder = who
			} else {
				views[who] = view{busy: true} // busy, so this pass changes nothing
			}
		case "look":
			if v, ok := views[who]; !ok || !v.busy {
				views[who] = view{n: n}
			}
		case "act":
			v, ok := views[who]
			if !ok || v.busy {
				continue
			}
			if holder != who {
				problems = append(problems, "acted without the lock")
			}
			if v.n != n {
				problems = append(problems, "acted on an observation that had gone stale")
			}
			if n == "none" {
				n = "ours"
				acted = append(acted, who)
			}
		default:
			if holder == who {
				holder = ""
			}
		}
	}
	if len(acted) > 1 {
		problems = append(problems, "two passes published one partial")
	}
	return problems
}

// TestDMRecoveryJobs ports "Recovery jobs (every state, lookup failure, F2
// result, lock, and stop point)", including the lock_pass orders.
//
// Python output:
//
//	11520 runs, each followed by a fault-free recovery, 0 violations
//	recovery job against a new request: 70 orders, 0 violations
func TestDMRecoveryJobs(t *testing.T) {
	names := []string{"ours", "none", "other"}
	faults := []string{"ok", "n", "p", "both"}
	runs, bad := 0, 0
	for _, n := range names {
		for _, p := range names {
			for _, first := range faults {
				for _, second := range faults {
					for _, f2 := range []string{"ok", "lost_reply", "no_effect", "conflict"} {
						for _, rename := range []bool{true, false} {
							for _, busy := range []bool{false, true} {
								for _, steps := range []int{dmNoStop, 0, 1, 2, 3} {
									problems := dmCheckRecoveryJob(n, p, first, second, f2, rename, busy, steps)
									runs++
									if len(problems) > 0 {
										bad++
									}
									for _, x := range problems {
										t.Logf("VIOLATION %s %s %s %s %s %s %v %v %d",
											x, n, p, first, second, f2, rename, busy, steps)
									}
								}
							}
						}
					}
				}
			}
		}
	}
	if runs != 11520 || bad != 0 {
		t.Errorf("%d runs, %d violations; want 11520, 0", runs, bad)
	}

	pass := []string{"lock", "look", "act", "unlock"}
	orders := dmInterleavings(dmEvents("job", pass), dmEvents("request", pass))
	lockBad := 0
	for _, o := range orders {
		if len(dmLockPass(o)) > 0 {
			lockBad++
		}
	}
	if len(orders) != 70 || lockBad != 0 {
		t.Errorf("recovery job against a new request: %d orders, %d violations; want 70, 0", len(orders), lockBad)
	}
}

// TestDMReconcilerJobTypes ports "Reconciler with both job types".
//
// Python output:
//
//	ready probes run before recovery jobs: True
//	repeated calls give one job per partial, and a row 6 result is not retried: True
//	a later host call gives one more job: True
//	a recovery job spends no record's budget: True
//	hung recovery job: threads 1, others wait: True, stop drops the queue, accepts no job, and lists the running one: True
func TestDMReconcilerJobTypes(t *testing.T) {
	rec := dmNewReconciler("a")
	rec.rearm(nil, []string{"p", "p", "q"})
	rec.rearm(nil, []string{"p"})
	var order []string
	for rec.tick(
		func(r string) string { order = append(order, r); return "Indeterminate" },
		func(p string) string { order = append(order, p); return "row 6 held" },
	) {
	}
	wantOrder := slices.Concat(slices.Repeat([]string{"a"}, dmBudget), []string{"p", "q"})
	if !slices.Equal(order, wantOrder) {
		t.Errorf("ready probes run before recovery jobs: order %v, want %v", order, wantOrder)
	}
	if want := map[string]int{"p": 1, "q": 1}; !maps.Equal(rec.ran, want) {
		t.Errorf("repeated calls give one job per partial: ran %v, want %v", rec.ran, want)
	}

	rec.rearm(nil, []string{"p"})
	if !(rec.tick(nil, dmConst("row 6 held")) && rec.ran["p"] == 2) {
		t.Errorf("a later host call gives one more job: ran %v", rec.ran)
	}

	rec = dmNewReconciler("a")
	clear(rec.armed) // waiting out its delay, so a recovery job can run
	rec.rearm(nil, []string{"p"})
	rec.tick(nil, dmConst("row 6 held"))
	if rec.left["a"] != dmBudget {
		t.Errorf("a recovery job spends no record's budget: left %d, want %d", rec.left["a"], dmBudget)
	}

	rec = dmNewReconciler()
	rec.rearm(nil, []string{"p", "q"})
	rec.tick(nil, dmConst("hang"))
	waits := !rec.tick(nil, dmConst("row 6 held"))
	busyList := rec.stop()
	rec.rearm(nil, []string{"r"})
	stopped := len(rec.recovery) == 0 && slices.Equal(busyList, []string{"p"})
	if !waits || !stopped || rec.threads != 1 {
		t.Errorf("hung recovery job: threads %d, others wait: %v, stop drops the queue and lists the running one: %v (%v)",
			rec.threads, waits, stopped, busyList)
	}
}
