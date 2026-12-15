// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import (
	"bytes"
	"math/rand/v2"
	"net/netip"
	"testing"
	"time"
)

// The simulated world: a source file, a partial on "disk" with a durable
// position D, a FIFO storage worker, timers, and an IRC side that may lie.
// It drives Step the way the engine will and checks every step with
// checkStep. Worker reports are trusted and come only from the world; IRC and
// DCC inputs are untrusted and the chaos generator forges them freely.

type job struct {
	act  Action
	data []byte // chunk jobs: the bytes read
}

type faults struct {
	chunk      float64 // a chunk job fails (disk full, short write, storage)
	sync       float64 // a checkpoint sync fails
	verifySync float64 // F0 fails
	finalize   float64 // the Finalize job ends other than Published
	chaos      float64 // an untrusted input is forged before a step
	cancel     float64 // the host cancels before a step
}

type world struct {
	t   testing.TB
	p   Params
	rng *rand.Rand

	src    []byte
	disk   []byte
	D      uint64
	offer  OfferInfo
	digest bool // a host-supplied SHA-256 is available

	now    time.Duration
	s      State
	jobs   []job
	timers [timerCount]struct {
		armed bool
		gen   uint32
	}
	pending []byte // the data of the InBytes being stepped

	commits   int
	sockets   int
	truncates int
	steps     int
	verify    bool // ActVerify outstanding
	finalize  bool // ActFinalize outstanding
	tainted   bool // the sender sent bytes that are not the source's
	bitrot    bool // the durable prefix was corrupted on purpose
	// poisoned is the worker's own flag (INV-19). It outlives the attempt: a
	// sync can fail after the attempt is terminal, when the machine no
	// longer takes reports, so the worker's flag is the authority.
	poisoned     bool
	attemptStart State
	faults       faults
	onStep       func([]Action)
}

func newWorld(t testing.TB, rng *rand.Rand, z int, overlap uint64) *world {
	src := make([]byte, z)
	for i := range src {
		src[i] = byte(rng.Uint32())
	}
	p := DefaultParams()
	p.Overlap = overlap
	p.CheckpointBytes = 512
	return &world{
		t: t, p: p, rng: rng, src: src,
		offer: OfferInfo{
			Name: "pack.bin", Addr: netip.MustParseAddr("192.0.2.7"),
			Port: 5000, Size: uint64(z), Token: 0,
		},
		digest: true,
	}
}

func (w *world) z() uint64 { return uint64(len(w.src)) }

// start begins an attempt: a fresh Preflight state.
func (w *world) start(attempt uint32) {
	w.s = NewState(attempt)
	w.jobs = nil
	w.timers = [timerCount]struct {
		armed bool
		gen   uint32
	}{}
	w.commits, w.sockets, w.truncates = 0, 0, 0
	w.verify, w.finalize = false, false
	w.attemptStart = w.s
}

func (w *world) step(in Input) []Action {
	w.t.Helper()
	prev := w.s
	next, acts := Step(prev, in, w.now, &w.p)
	w.now += time.Millisecond
	w.steps++
	checkStep(w.t, prev, next, in, acts, uint64(len(w.disk)), w.p.DigestRequired)
	w.s = next
	for _, a := range acts {
		w.dispatch(a)
	}
	if w.onStep != nil {
		w.onStep(acts)
	}
	return acts
}

func (w *world) dispatch(a Action) {
	w.t.Helper()
	switch a.Kind {
	case ActProcessChunk:
		if uint64(len(w.pending)) != a.Compare+a.Write {
			w.t.Fatalf("chunk action covers %d+%d bytes, read %d", a.Compare, a.Write, len(w.pending))
		}
		w.jobs = append(w.jobs, job{act: a, data: w.pending})
		w.pending = nil
	case ActCheckpoint:
		w.jobs = append(w.jobs, job{act: a})
	case ActSetTimer:
		w.timers[a.Timer].armed, w.timers[a.Timer].gen = true, a.Gen
	case ActStopTimer:
		w.timers[a.Timer].armed = false
	case ActCommit:
		w.commits++
		if w.commits > 1 {
			w.t.Fatalf("INV-6: second commit %+v", a.Outcome)
		}
	case ActConnect, ActListen:
		w.sockets++
		if w.sockets > 1 {
			w.t.Fatalf("INV-7: second socket in one attempt")
		}
	case ActVerify:
		w.verify = true
	case ActFinalize:
		w.finalize = true
	}
}

// bytesIn steps InBytes with data.
func (w *world) bytesIn(data []byte) {
	w.pending = data
	w.step(Input{Kind: InBytes, N: uint64(len(data))})
	w.pending = nil // refused bytes are discarded
}

func (w *world) fire(k TimerKind) bool {
	if !w.timers[k].armed {
		return false
	}
	w.step(Input{Kind: InTimer, Timer: k, Gen: w.timers[k].gen})
	return true
}

// runJob runs the oldest worker job and reports its result.
func (w *world) runJob() {
	w.t.Helper()
	j := w.jobs[0]
	w.jobs = w.jobs[1:]
	switch j.act.Kind {
	case ActProcessChunk:
		if w.s.kind.Terminal() {
			return // the attempt is over; queued chunks are dropped unprocessed
		}
		res := w.applyChunk(j)
		w.step(Input{Kind: InChunkDone, N: uint64(len(j.data)), Chunk: res})
	case ActCheckpoint:
		t, ok, err := PlanCheckpoint(w.s.acct, w.D, w.poisoned, j.act.Trigger)
		if err != nil {
			w.t.Fatalf("checkpoint: %v", err)
		}
		out := CheckpointSkipped
		if ok {
			if w.rng.Float64() < w.faults.sync {
				out = CheckpointSyncFailed
				w.poisoned = true
			} else {
				w.record(t)
				out = CheckpointRecorded
			}
		}
		if !w.s.kind.Terminal() {
			w.step(Input{Kind: InCheckpointDone, Checkpoint: out, Position: t})
		}
	}
}

// record moves the world's durable position, checking AC-6, AC-7 and INV-9.
func (w *world) record(t uint64) {
	w.t.Helper()
	if w.poisoned {
		w.t.Fatalf("INV-19: checkpoint %d recorded after a sync failure", t)
	}
	if t <= w.D {
		w.t.Fatalf("AC-6: checkpoint %d does not advance D %d", t, w.D)
	}
	if t > uint64(len(w.disk)) {
		w.t.Fatalf("INV-9: checkpoint %d beyond the partial's length %d", t, len(w.disk))
	}
	if !w.tainted && !w.bitrot && !bytes.Equal(w.disk[:t], w.src[:t]) {
		w.t.Fatalf("checkpoint %d records bytes that differ from the source", t)
	}
	w.D = t
}

func (w *world) applyChunk(j job) ChunkOutcome {
	w.t.Helper()
	a, d := j.act, j.data
	if a.Compare > 0 {
		end := a.CompareAt + a.Compare
		if end > uint64(len(w.disk)) || !bytes.Equal(w.disk[a.CompareAt:end], d[:a.Compare]) {
			if w.truncates != 0 {
				w.t.Fatalf("overlap mismatch after the tail was truncated")
			}
			return ChunkMismatch
		}
	}
	if a.Write > 0 && w.rng.Float64() < w.faults.chunk {
		return [...]ChunkOutcome{ChunkDiskFull, ChunkShortWrite, ChunkStorageError}[w.rng.IntN(3)]
	}
	if a.Truncate {
		w.truncates++
		if w.truncates > 1 {
			w.t.Fatalf("the untrusted tail was truncated twice")
		}
		if a.WriteAt > uint64(len(w.disk)) || a.WriteAt < w.D {
			w.t.Fatalf("truncate to %d: partial %d, D %d", a.WriteAt, len(w.disk), w.D)
		}
		w.disk = w.disk[:a.WriteAt]
	}
	if a.Write > 0 {
		if a.WriteAt != uint64(len(w.disk)) {
			w.t.Fatalf("AC-5: write at %d, partial length %d", a.WriteAt, len(w.disk))
		}
		w.disk = append(w.disk, d[a.Compare:]...)
	}
	return ChunkOK
}

// sent is the stream position the sender has reached.
func (w *world) sent() uint64 { return w.s.acct.P + w.s.acct.R + w.s.inflight }

// honest advances the machine with the input a correct bot, sender and worker
// would give next. cut is where the sender stops in this attempt.
func (w *world) honest(cut uint64) {
	w.t.Helper()
	s := &w.s
	switch s.kind {
	case StatePreflight:
		w.step(Input{Kind: InPreflight, OK: true, L: uint64(len(w.disk)), D: w.D,
			SidecarSize: w.z(), HasSidecarSize: s.attempt > 0})
	case StateRequesting:
		w.step(Input{Kind: InRequestSent})
	case StateAwaitingOffer:
		if w.rng.IntN(8) == 0 {
			w.step(Input{Kind: InNotice, Hint: HintQueued})
			return
		}
		w.step(Input{Kind: InOffer, Offer: w.offer, FromBot: true})
	case StateQueued:
		w.step(Input{Kind: InNotice, Hint: HintSlotOpen})
	case StateOfferReceived:
		w.step(Input{Kind: InVerdict, OK: true})
	case StateResumeRequested:
		w.step(Input{Kind: InAccept, Port: w.offer.Port, Position: s.acct.P, Token: w.offer.Token})
	case StateConnecting, StateListening:
		w.step(Input{Kind: InSocketReady})
	case StateVerifyingOverlap, StateReceiving:
		sent := w.sent()
		switch r := w.rng.IntN(10); {
		case sent < cut && (r < 6 || len(w.jobs) == 0):
			n := min(uint64(1+w.rng.IntN(97)), cut-sent)
			w.bytesIn(bytes.Clone(w.src[sent : sent+n]))
		case len(w.jobs) > 0 && r < 9:
			w.runJob()
		case r == 9 && w.fire(TimerCheckpoint):
		case len(w.jobs) > 0:
			w.runJob()
		case sent >= cut:
			w.step(Input{Kind: InPeerClosed})
		}
	case StateDraining:
		switch {
		case len(w.jobs) > 0:
			w.runJob()
		case w.rng.IntN(2) == 0:
			w.step(Input{Kind: InPeerClosed})
		default:
			w.fire(TimerDrain)
		}
	case StateVerifying:
		switch {
		case len(w.jobs) > 0:
			w.runJob()
		case w.verify:
			w.verify = false
			w.step(w.verifyResult())
		case w.finalize:
			w.finalize = false
			w.step(Input{Kind: InGateClaimed})
		}
	case StateFinalizing:
		if s.pubUnknown {
			probe := [...]ProbeResult{ProbeIndeterminate, ProbeSame, ProbeAbsent, ProbeDifferent}[w.rng.IntN(4)]
			w.step(Input{Kind: InReconciled, Probe: probe})
			return
		}
		out := FinalizePublished
		if w.rng.Float64() < w.faults.finalize {
			out = [...]FinalizeOutcome{FinalizeIndeterminate, FinalizeF1Failed, FinalizeAbsent, FinalizeDifferent}[w.rng.IntN(4)]
		}
		w.step(Input{Kind: InFinalizeDone, Finalize: out, Publication: PublicationDurable})
	}
}

// verifyResult is the storage worker's F0, fstat and digest result.
func (w *world) verifyResult() Input {
	in := Input{Kind: InVerifyDone, OK: w.rng.Float64() >= w.faults.verifySync, Length: uint64(len(w.disk))}
	switch {
	case !w.digest:
		in.Digest = DigestNone
	case bytes.Equal(w.disk, w.src):
		in.Digest, in.Integrity = DigestMatch, IntegritySha256HostSupplied
	default:
		in.Digest = DigestMismatch
	}
	return in
}

// chaosInput forges an untrusted input: a notice, an offer, an ACCEPT, a
// timer, socket events, or bytes the source does not contain.
func (w *world) chaosInput() {
	w.t.Helper()
	r := w.rng
	switch r.IntN(11) {
	case 0:
		w.step(Input{Kind: InNotice, Hint: NoticeHint(r.IntN(int(hintCount) + 1))})
	case 1:
		w.step(Input{Kind: InOffer, Offer: w.offer, FromBot: true})
	case 2:
		o := w.offer
		switch r.IntN(3) {
		case 0:
			o.Size++
		case 1:
			o.Port++
		default:
			o.Addr = netip.MustParseAddr("198.51.100.1")
		}
		w.step(Input{Kind: InOffer, Offer: o, FromBot: r.IntN(2) == 0})
	case 3:
		pos := w.s.acct.P
		if r.IntN(2) == 0 {
			pos = r.Uint64N(w.z() + 2)
		}
		w.step(Input{Kind: InAccept, Port: w.offer.Port + uint16(r.IntN(2)), Position: pos})
	case 4:
		k := TimerKind(r.IntN(int(timerCount)))
		gen := w.timers[k].gen
		if r.IntN(2) == 0 {
			gen += uint32(r.IntN(3)) - 1
		}
		w.step(Input{Kind: InTimer, Timer: k, Gen: gen})
	case 5:
		w.step(Input{Kind: InPeerClosed})
	case 6:
		w.step(Input{Kind: InSocketFailed})
	case 7:
		w.step(Input{Kind: InSocketReady})
	case 8:
		data := make([]byte, 1+r.IntN(40))
		for i := range data {
			data[i] = byte(r.Uint32())
		}
		if w.s.kind == StateVerifyingOverlap || w.s.kind == StateReceiving {
			w.tainted = true
		}
		w.bytesIn(data)
	case 9:
		w.step(Input{Kind: InLinkDown})
	case 10:
		w.step(Input{Kind: InRequestSent})
	}
}

// runAttempt drives one attempt until it is terminal, then lets the worker
// finish its queue, which holds at most the failure or cancel checkpoint.
func (w *world) runAttempt(cut uint64) {
	w.t.Helper()
	const limit = 200000
	for n := 0; !w.s.kind.Terminal(); n++ {
		if n > limit {
			w.t.Fatalf("attempt did not end in %d steps; state %v", limit, w.s.kind)
		}
		switch {
		case w.rng.Float64() < w.faults.cancel:
			w.step(Input{Kind: InCancel})
		case w.rng.Float64() < w.faults.chaos:
			w.chaosInput()
		default:
			w.honest(cut)
		}
	}
	for len(w.jobs) > 0 {
		w.runJob()
	}
	if w.commits != 1 {
		w.t.Fatalf("INV-6: attempt ended with %d commits", w.commits)
	}
}

// transfer runs attempts until one is not retried. Between attempts, the
// tail beyond D may be garbled, as a crash would leave it.
func (w *world) transfer(maxAttempts uint32) (Outcome, uint32) {
	w.t.Helper()
	var attempt uint32
	for {
		w.start(attempt)
		cut := w.z()
		if attempt+1 < maxAttempts && w.rng.IntN(2) == 0 {
			cut = w.rng.Uint64N(w.z() + 1)
		}
		startD := w.D
		w.runAttempt(cut)
		if w.D < startD {
			w.t.Fatalf("AC-6: D decreased from %d to %d", startD, w.D)
		}
		o, _ := w.s.Outcome()
		if o.Kind == TerminalCompleted {
			w.checkCompleted(o)
		}
		if w.rng.IntN(2) == 0 && uint64(len(w.disk)) > w.D {
			for i := w.D; i < uint64(len(w.disk)); i++ {
				w.disk[i] ^= 0x5a
			}
		}
		next, ok := NextAttempt(w.s)
		if !ok || attempt+1 >= maxAttempts {
			return o, attempt + 1
		}
		_ = next
		attempt++
	}
}

func (w *world) checkCompleted(o Outcome) {
	w.t.Helper()
	honest := !w.tainted && !w.bitrot
	if (honest || o.Integrity == IntegritySha256HostSupplied) && !bytes.Equal(w.disk, w.src) {
		t := w.t
		t.Fatalf("Completed (integrity %v, tainted %v) with bytes that differ from the source", o.Integrity, w.tainted)
	}
	if uint64(len(w.disk)) != w.z() {
		w.t.Fatalf("Completed with length %d, offered %d", len(w.disk), w.z())
	}
}
