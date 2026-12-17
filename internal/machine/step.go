// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import "time"

// Step applies one input to a state and returns the next state and the
// actions the engine must carry out, in order. now is monotonic time since an
// origin the engine chooses; Step reads no clock. Step never panics, and an
// input that is invalid in the current state leaves the state unchanged except
// for its ignored count.
func Step(s State, in Input, now time.Duration, p *Params) (State, []Action) {
	if p == nil {
		d := DefaultParams()
		p = &d
	}
	t := stepper{s: s, now: now, p: p}
	if s.kind.Terminal() || s.kind >= stateCount {
		t.ignore() // INV-12: terminal states have no outgoing transitions
		return t.s, t.acts
	}
	if in.Kind == InTimer && !t.timerCurrent(in) {
		t.ignore() // a stale or disarmed timer
		return t.s, t.acts
	}
	switch {
	case in.Kind == InOpenFailed || in.Kind == InRecovered:
		t.storageAnswer(in)
	case s.kind.Negotiating():
		t.negotiation(in)
	default:
		t.data(in)
	}
	return t.s, t.acts
}

// storageAnswer handles what the storage worker answers about the partial
// before any data job: the open failed, or the request's recovery pass
// published its file. Either ends the attempt, as long as the Finalize job
// is not queued; the worker answers its jobs in order, so the answer comes
// before every data job's, and before Verify's for a complete partial that
// skips the network.
func (t *stepper) storageAnswer(in Input) {
	if t.s.kind > StateVerifying || t.s.awaitingClaim {
		t.ignore()
		return
	}
	if in.Kind == InOpenFailed {
		t.fail(in.Err)
		return
	}
	if k := t.s.kind; k >= StateAwaitingOffer && k <= StateResumeRequested {
		t.emit(Action{Kind: ActSendCancel}) // withdraw the request: the file is here
	}
	t.s.integrity = in.Integrity
	t.complete(in.Publication, in.CleanupPending)
}

type stepper struct {
	s    State
	now  time.Duration
	p    *Params
	acts []Action
}

func (t *stepper) emit(a Action) { t.acts = append(t.acts, a) }

func (t *stepper) ignore() { t.s.ignored++ }

func (t *stepper) timerCurrent(in Input) bool {
	if in.Timer >= timerCount {
		return false
	}
	return t.s.timerArmed[in.Timer] && t.s.timerGen[in.Timer] == in.Gen
}

func (t *stepper) setTimer(k TimerKind, d time.Duration) {
	t.s.timerGen[k]++
	t.s.timerArmed[k] = true
	t.emit(Action{Kind: ActSetTimer, Timer: k, At: t.now + d, Gen: t.s.timerGen[k]})
}

func (t *stepper) stopTimer(k TimerKind) {
	if t.s.timerArmed[k] {
		t.s.timerArmed[k] = false
		t.emit(Action{Kind: ActStopTimer, Timer: k})
	}
}

func (t *stepper) stopAllTimers() {
	for k := range timerCount {
		t.stopTimer(k)
	}
}

// socketOpen reports whether a DCC connection may be open in this state.
func (t *stepper) socketOpen() bool {
	switch t.s.kind {
	case StateConnecting, StateListening, StateVerifyingOverlap, StateReceiving, StateDraining:
		return t.s.sockets > 0
	}
	return false
}

// terminate commits an outcome. Every terminal transition goes through here.
func (t *stepper) terminate(kind StateKind, o Outcome) {
	inData := t.s.kind >= StateVerifyingOverlap
	if t.socketOpen() {
		t.emit(Action{Kind: ActCloseSocket})
	}
	t.stopAllTimers()
	if inData && kind != StateCompleted && t.s.kind != StateFinalizing {
		trigger := TriggerFailure
		if kind == StateCancelled {
			trigger = TriggerCancel
		}
		t.emit(Action{Kind: ActCheckpoint, Trigger: trigger})
	}
	t.s.kind = kind
	t.s.outcome = o
	t.emit(Action{Kind: ActCommit, Outcome: o})
}

func (t *stepper) fail(k ErrorKind) {
	t.failWith(Outcome{Kind: TerminalFailed, Failure: k, Retry: Classify(k)})
}

func (t *stepper) failWith(o Outcome) {
	if k := t.s.kind; k >= StateAwaitingOffer && k <= StateResumeRequested && o.Failure != KindAlreadyRequested {
		// A request is outstanding at the bot; withdraw it on a best-effort basis.
		t.emit(Action{Kind: ActSendCancel})
	}
	t.terminate(StateFailed, o)
}

func (t *stepper) cancel() {
	switch {
	case t.s.kind == StateQueued:
		t.emit(Action{Kind: ActSendRemove})
	case t.s.kind >= StateAwaitingOffer && t.s.kind != StateVerifying:
		t.emit(Action{Kind: ActSendCancel})
	}
	t.terminate(StateCancelled, Outcome{Kind: TerminalCancelled})
}

// negotiation handles the §7.2 states.
func (t *stepper) negotiation(in Input) {
	switch in.Kind {
	case InCancel:
		t.cancel()
		return
	case InLinkDown:
		t.fail(KindLinkLost)
		return
	case InAbort:
		t.fail(in.Err)
		return
	}
	switch t.s.kind {
	case StatePreflight:
		t.preflight(in)
	case StateRequesting:
		if in.Kind == InRequestSent {
			t.s.requestedAt = t.now
			t.s.kind = StateAwaitingOffer
			t.startOfferWait()
			return
		}
		t.ignore()
	case StateAwaitingOffer, StateQueued:
		t.awaiting(in)
	case StateOfferReceived:
		t.offerReceived(in)
	case StateResumeRequested:
		t.resumeRequested(in)
	case StateConnecting, StateListening:
		t.connecting(in)
	}
}

func (t *stepper) preflight(in Input) {
	if in.Kind != InPreflight {
		t.ignore()
		return
	}
	if !in.OK {
		k := in.Err
		if k == KindInternal {
			k = KindHeld
		}
		t.fail(k)
		return
	}
	if in.L < in.D {
		t.fail(KindHeld) // §7.9 Held(ShorterThanCheckpoint)
		return
	}
	t.s.partialL, t.s.partialD = in.L, in.D
	t.s.sidecarSize, t.s.hasSidecarSize = in.SidecarSize, in.HasSidecarSize
	t.s.kind = StateRequesting
	t.emit(Action{Kind: ActSendRequest})
}

func (t *stepper) awaiting(in Input) {
	switch in.Kind {
	case InOffer:
		if !in.FromBot {
			t.ignore()
			return
		}
		t.firstOffer(in.Offer)
	case InNotice:
		t.notice(in.Hint)
	case InTimer:
		switch in.Timer {
		case TimerOffer:
			t.fail(KindOfferTimeout)
		case TimerQueue:
			t.fail(KindQueueTimeout)
		default:
			t.ignore()
		}
	default:
		t.ignore()
	}
}

func (t *stepper) notice(h NoticeHint) {
	if k, ok := refusal(h); ok {
		t.fail(k)
		return
	}
	switch h {
	case HintQueued:
		if t.s.kind == StateAwaitingOffer {
			t.stopTimer(TimerOffer)
			t.s.kind = StateQueued
			if t.p.QueueWait > 0 {
				// One queue wait per attempt, from the first queue
				// notice: a bot that alternates "queued" and "sending
				// you queued pack" cannot restart it for ever.
				if !t.s.queueSet {
					t.s.queueUntil, t.s.queueSet = t.now+t.p.QueueWait, true
				}
				if t.now >= t.s.queueUntil {
					t.fail(KindQueueTimeout)
					return
				}
				t.setTimer(TimerQueue, t.s.queueUntil-t.now)
			}
		}
	case HintSlotOpen:
		if t.s.kind == StateQueued {
			t.stopTimer(TimerQueue)
			t.s.kind = StateAwaitingOffer
			t.startOfferWait()
		}
	case HintAlreadyRequested:
		// §7.8: XDCC CANCEL, wait, new request.
		t.emit(Action{Kind: ActSendCancel})
		t.fail(KindAlreadyRequested)
	case HintClosingConnection:
		t.fail(KindClosingConnection)
	default:
		// Other hints, including "Transfer Completed", end nothing. They
		// show the bot's output is arriving, so an offer behind them in
		// its paced queue may still come (§7.7).
		if t.s.kind == StateAwaitingOffer {
			t.extendOffer(t.now + t.p.OfferWait)
		}
	}
}

// refusal returns the failure a notice hint gives when it is the bot's
// final refusal of the request: denied, locked, invalid pack, queue full,
// or removed from the queue. Other hints, including the retryable "already
// requested" and a close notice, are not refusals.
func refusal(h NoticeHint) (ErrorKind, bool) {
	switch h {
	case HintDenied, HintLocked:
		return KindBotDenied, true
	case HintInvalidPack:
		return KindInvalidPack, true
	case HintQueueFull:
		return KindQueueFull, true
	case HintQueueRemoved:
		return KindQueueRemoved, true
	}
	return KindInternal, false
}

// startOfferWait arms the offer timer for a new wait: after the request,
// or when a queued request gets its slot.
func (t *stepper) startOfferWait() {
	t.s.offerFrom, t.s.offerDue = t.now, t.now+t.p.OfferWait
	t.setTimer(TimerOffer, t.p.OfferWait)
}

// extendOffer moves the offer timer out to at, never past OfferLimit after
// the wait began and never earlier than it is (§7.7), as extendAccept does
// for the ACCEPT. iroffer queues its offer behind every line it sends
// before it; a bot that is still talking is lagging, not gone. A bot that
// says nothing still fails after OfferWait.
func (t *stepper) extendOffer(at time.Duration) {
	if t.p.OfferLimit <= t.p.OfferWait {
		return
	}
	at = min(at, t.s.offerFrom+t.p.OfferLimit)
	if at <= t.s.offerDue {
		return
	}
	t.s.offerDue = at
	t.setTimer(TimerOffer, at-t.now)
}

func (t *stepper) firstOffer(o OfferInfo) {
	if t.s.hasSidecarSize && (o.NoSize || o.Size != t.s.sidecarSize) {
		t.fail(KindSizeChanged)
		return
	}
	z := o.Size
	if o.NoSize {
		// No size: Z is only the most the sender may deliver, and the
		// attempt can never pass check 1 of §7.5.
		z = t.p.UnsizedLimit
		if z == 0 {
			z = ^uint64(0)
		}
	}
	acct, err := NewAccounting(z, t.s.partialL, t.s.partialD, t.p.Overlap)
	if err != nil {
		t.fail(KindHeld)
		return
	}
	t.stopTimer(TimerOffer)
	t.stopTimer(TimerQueue)
	if !t.s.queueSet && t.now > t.s.requestedAt {
		// The offer answers the request: how late it came is the bot's
		// reply lag. A queued request waited for a slot, not for lag.
		t.s.offerLag = t.now - t.s.requestedAt
	}
	t.s.offer, t.s.haveOffer, t.s.acct, t.s.unsized = o, true, acct, o.NoSize
	t.s.kind = StateOfferReceived
	t.emit(Action{Kind: ActCheckOffer, Offer: o})
}

// repeatOffer handles an offer after the first. It reports whether the input
// was handled.
func (t *stepper) repeatOffer(in Input) bool {
	if in.Kind != InOffer || !in.FromBot {
		return false
	}
	if in.Offer != t.s.offer {
		t.fail(KindOfferChanged) // resume state would be ambiguous
	}
	return true // identical offers are a no-op
}

func (t *stepper) offerReceived(in Input) {
	if t.repeatOffer(in) {
		return
	}
	if in.Kind != InVerdict {
		t.ignore()
		return
	}
	if !in.OK {
		k := in.Err
		if k == KindInternal {
			k = KindPolicyRefused
		}
		t.fail(k)
		return
	}
	a := t.s.acct
	switch {
	case a.SkipsNetwork():
		// Complete partial, overlap off: no connection; withdraw the request.
		t.emit(Action{Kind: ActSendCancel})
		t.s.kind = StateVerifying
		t.enterVerifying()
	case a.SendsResume():
		t.s.kind = StateResumeRequested
		t.emit(Action{Kind: ActSendResume, Position: a.P})
		// The first deadline allows for the lag the offer had (§7.7).
		wait := t.p.AcceptWait
		if t.p.AcceptLimit > wait {
			wait = min(wait+t.s.offerLag, t.p.AcceptLimit)
		}
		t.s.resumeAt, t.s.acceptDue = t.now, t.now+wait
		t.setTimer(TimerAccept, wait)
	default:
		t.connect()
	}
}

func (t *stepper) connect() {
	t.s.sockets++
	if t.s.offer.Passive {
		t.s.kind = StateListening
		t.emit(Action{Kind: ActListen, Offer: t.s.offer})
		t.setTimer(TimerListen, t.p.ListenWait)
		return
	}
	t.s.kind = StateConnecting
	t.emit(Action{Kind: ActConnect, Offer: t.s.offer})
	t.setTimer(TimerConnect, t.p.ConnectWait)
}

func (t *stepper) resumeRequested(in Input) {
	if t.repeatOffer(in) {
		if t.s.kind == StateResumeRequested {
			t.extendAccept(t.now + t.p.AcceptWait) // the bot repeated its offer
		}
		return
	}
	switch in.Kind {
	case InNotice:
		// A refusal ends the attempt as it does while the offer is
		// awaited, with the same failure (F15, owner decision): waiting
		// on for an ACCEPT the bot has refused to send only turned it
		// into a retryable AcceptTimeout. Any other notice changes
		// nothing here, but shows the bot's output is still arriving. A
		// close notice does not: it may end the transfer the ACCEPT
		// would be for.
		if k, ok := refusal(in.Hint); ok {
			t.fail(k)
			return
		}
		if in.Hint != HintClosingConnection {
			t.extendAccept(t.now + t.p.AcceptWait)
		}
	case InAccept:
		o := t.s.offer
		if in.Position != t.s.acct.P || in.Port != o.Port || (o.Passive && in.Token != o.Token) {
			t.fail(KindAcceptMismatch)
			return
		}
		t.stopTimer(TimerAccept)
		t.connect()
	case InTimer:
		if in.Timer == TimerAccept {
			t.fail(KindAcceptTimeout)
			return
		}
		t.ignore()
	default:
		t.ignore()
	}
}

// extendAccept moves the accept timer out to at, never past AcceptLimit
// after the RESUME and never earlier than it is (§7.7). iroffer applies a
// RESUME as soon as it reads it, but its ACCEPT waits in the bot's paced
// output, behind every line queued before it: in M11 it came 57 s after the
// RESUME. A late ACCEPT is the answer to this RESUME on this offer, so the
// attempt waits for it while the bot shows lag: by the lag its offer had,
// and for AcceptWait after each line from it. A sender that does not
// answer RESUME and says nothing still fails after AcceptWait.
func (t *stepper) extendAccept(at time.Duration) {
	if t.p.AcceptLimit <= t.p.AcceptWait {
		return
	}
	at = min(at, t.s.resumeAt+t.p.AcceptLimit)
	if at <= t.s.acceptDue {
		return
	}
	t.s.acceptDue = at
	t.setTimer(TimerAccept, at-t.now)
}

func (t *stepper) connecting(in Input) {
	switch in.Kind {
	case InSocketReady:
		t.stopTimer(TimerConnect)
		t.stopTimer(TimerListen)
		t.enterData()
	case InSocketFailed:
		if t.s.kind == StateListening {
			t.fail(KindListenFailed)
			return
		}
		t.fail(KindConnectFailed)
	case InTimer:
		switch in.Timer {
		case TimerConnect:
			t.fail(KindConnectFailed)
		case TimerListen:
			t.fail(KindListenTimeout)
		default:
			t.ignore()
		}
	default:
		t.ignore() // offers included (§7.2)
	}
}

// enterData starts the Data machine (§7.3) once the socket is ready.
func (t *stepper) enterData() {
	a := t.s.acct
	if t.p.CheckpointGap > 0 {
		t.setTimer(TimerCheckpoint, t.p.CheckpointGap)
	}
	switch {
	case a.Z == 0:
		t.enterDraining()
	case a.Vt > 0:
		t.s.kind = StateVerifyingOverlap
		t.setTimer(TimerStall, t.p.StallWait)
		t.startRate()
	default:
		t.s.kind = StateReceiving
		t.setTimer(TimerStall, t.p.StallWait)
		t.startRate()
	}
}

// startRate opens a minimum-rate window, if one is configured.
func (t *stepper) startRate() {
	if t.p.RateWindow > 0 && t.p.RateBytes > 0 {
		t.s.rateRx = 0
		t.setTimer(TimerRate, t.p.RateWindow)
	}
}

// rateWindowEnded fails a sender that delivered less than the minimum in
// the window just ended; otherwise the next window starts. The stall timer
// catches a sender that sends nothing, and this one a sender that trickles
// just often enough to keep the stall timer from firing (SECURITY.md T8).
func (t *stepper) rateWindowEnded() {
	if t.s.rateRx < t.p.RateBytes && t.s.inflight == 0 { // a disk behind is not a slow sender
		t.fail(KindTooSlow)
		return
	}
	t.startRate()
}

func (t *stepper) enterDraining() {
	t.stopTimer(TimerStall)
	t.stopTimer(TimerRate)
	t.s.kind = StateDraining
	t.s.drained = true
	if t.s.peerClosed {
		t.toVerifying()
		return
	}
	t.setTimer(TimerDrain, t.p.DrainGrace)
}

func (t *stepper) toVerifying() {
	if t.socketOpen() {
		t.emit(Action{Kind: ActCloseSocket})
	}
	t.s.kind = StateVerifying
	t.enterVerifying()
}

func (t *stepper) enterVerifying() {
	t.stopAllTimers()
	t.emit(Action{Kind: ActVerify})
}

// data handles the §7.3 states.
func (t *stepper) data(in Input) {
	if in.Kind == InAbort {
		// Once verification runs, the attempt has every byte; from the
		// Finalize job on, only the worker may decide (§6).
		if t.s.kind >= StateVerifying {
			t.ignore()
			return
		}
		t.fail(in.Err)
		return
	}
	if in.Kind == InCancel {
		if t.s.kind == StateFinalizing {
			t.ignore() // the gate is claimed: too late (§6)
			return
		}
		t.cancel()
		return
	}
	switch t.s.kind {
	case StateVerifyingOverlap, StateReceiving:
		t.receiving(in)
	case StateDraining:
		t.draining(in)
	case StateVerifying:
		t.verifying(in)
	case StateFinalizing:
		t.finalizing(in)
	}
}

func (t *stepper) common(in Input) bool {
	switch in.Kind {
	case InTimer:
		if in.Timer == TimerCheckpoint {
			t.emit(Action{Kind: ActCheckpoint, Trigger: TriggerTimer})
			t.setTimer(TimerCheckpoint, t.p.CheckpointGap)
			return true
		}
	case InCheckpointDone:
		t.checkpointDone(in)
		return true
	}
	return false
}

func (t *stepper) receiving(in Input) {
	if t.common(in) {
		return
	}
	switch in.Kind {
	case InBytes:
		t.bytes(in.N)
	case InChunkDone:
		t.chunkDone(in)
	case InPeerClosed:
		t.s.peerClosed = true
		a := t.s.acct
		if t.s.unsized {
			// Without a size, only a clean close ends the data, and
			// only once this attempt has brought something past a
			// complete overlap. A reset is an early end as ever.
			if !in.OK {
				t.fail(KindEarlyEOF)
				return
			}
			t.stopTimer(TimerStall)
			t.stopTimer(TimerRate)
			t.unsizedEnd()
			return
		}
		if a.P+a.R+t.s.inflight < a.Z {
			t.fail(KindEarlyEOF)
			return
		}
		// Every byte is read and some are still being processed; Draining
		// follows when they are. The sender is not stalling.
		t.stopTimer(TimerStall)
		t.stopTimer(TimerRate)
	case InTimer:
		switch in.Timer {
		case TimerStall:
			if t.s.inflight > 0 {
				// Bytes received wait for the disk, and the sender for
				// their ACK: the silence is this side's, not the
				// sender's (§6, "Back-pressure"). Wait on.
				t.setTimer(TimerStall, t.p.StallWait)
				return
			}
			t.fail(KindStalled)
		case TimerRate:
			t.rateWindowEnded()
		default:
			t.ignore()
		}
	default:
		t.ignore()
	}
}

func (t *stepper) bytes(n uint64) {
	if n == 0 {
		t.ignore()
		return
	}
	a := t.s.acct
	r := a.R + t.s.inflight
	if t.s.peerClosed || n > a.Z-a.P-r { // P + R + inflight <= Z always holds
		// AC-3: refused before any accounting. The bytes were read into a
		// bounded buffer and are discarded.
		t.s.overrun = true
		t.fail(KindOverrun)
		return
	}
	compare, write := a.Split(r, n)
	plannedW := r - min(a.Vt, r)
	t.emit(Action{
		Kind:      ActProcessChunk,
		Compare:   compare,
		CompareAt: a.P + min(a.Vt, r),
		Write:     write,
		WriteAt:   a.E + plannedW,
		Truncate:  write > 0 && plannedW == 0,
	})
	t.s.inflight += n
	t.s.inflightChunks++
	t.s.rateRx += n
	t.setTimer(TimerStall, t.p.StallWait)
}

// unsizedEnd ends an attempt of an offer without a size once the sender has
// closed cleanly and every chunk read is processed. With nothing new past a
// verified overlap the close is an early end; otherwise the partial goes to
// Verifying, which ends it as EndedUnverified (§7.4).
func (t *stepper) unsizedEnd() {
	if t.s.inflight > 0 {
		return // chunkDone calls again when the last chunk is processed
	}
	a := t.s.acct
	if a.R == 0 || a.V < a.Vt {
		t.fail(KindEarlyEOF)
		return
	}
	t.toVerifying()
}

func (t *stepper) chunkDone(in Input) {
	if t.s.inflightChunks == 0 || in.N == 0 || in.N > t.s.inflight {
		t.fail(KindInternal) // the worker reported a chunk that was not submitted
		return
	}
	a := t.s.acct
	compare, write := a.Split(a.R, in.N)
	switch in.Chunk {
	case ChunkOK:
	case ChunkMismatch:
		if compare == 0 {
			t.fail(KindInternal)
			return
		}
		t.fail(KindResumeMismatch) // V unchanged, nothing written, no ACK
		return
	case ChunkShortWrite:
		t.s.uncheckedWrite = true
		t.fail(KindStorage)
		return
	case ChunkDiskFull:
		t.fail(KindDiskFull)
		return
	default:
		t.fail(KindStorage)
		return
	}
	t.s.inflight -= in.N
	t.s.inflightChunks--
	a.V += compare
	a.W += write
	a.R += in.N
	t.s.acct = a
	t.s.wSinceRecord += write
	if pos := a.A(); pos > a.P && (!t.s.acked || pos > t.s.lastAck) {
		t.s.lastAck, t.s.acked = pos, true
		t.emit(Action{Kind: ActSendAck, Position: pos})
	}
	if t.p.CheckpointBytes > 0 && t.s.wSinceRecord >= t.p.CheckpointBytes {
		t.s.wSinceRecord = 0
		t.emit(Action{Kind: ActCheckpoint, Trigger: TriggerByteThreshold})
	}
	if t.s.kind == StateVerifyingOverlap && a.V == a.Vt {
		t.s.kind = StateReceiving
	}
	if a.A() == a.Z {
		t.enterDraining()
		return
	}
	if t.s.unsized && t.s.peerClosed {
		t.unsizedEnd()
	}
}

func (t *stepper) checkpointDone(in Input) {
	switch in.Checkpoint {
	case CheckpointRecorded:
		a := t.s.acct
		if in.Position <= a.D || in.Position > a.A() || in.Position > a.Z || a.V != a.Vt {
			t.fail(KindInternal) // AC-6, AC-7: D only moves forward, to a validated position
			return
		}
		a.D = in.Position
		t.s.acct = a
	case CheckpointSkipped:
	case CheckpointSyncFailed:
		t.s.poisoned = true
		t.fail(KindDurabilityFailed)
	default:
		t.fail(KindStorage)
	}
}

func (t *stepper) draining(in Input) {
	if t.common(in) {
		return
	}
	switch in.Kind {
	case InBytes:
		if in.N == 0 {
			t.ignore()
			return
		}
		t.s.overrun = true
		t.fail(KindOverrun)
	case InPeerClosed:
		t.s.peerClosed = true
		t.toVerifying()
	case InTimer:
		if in.Timer == TimerDrain {
			t.toVerifying()
			return
		}
		t.ignore()
	default:
		t.ignore()
	}
}

func (t *stepper) verifying(in Input) {
	switch in.Kind {
	case InCheckpointDone:
		t.checkpointDone(in)
	case InVerifyDone:
		if t.s.awaitingClaim {
			t.ignore()
			return
		}
		if t.s.unsized {
			t.endUnverified(&in)
			return
		}
		if k, ok := runChecks(&t.s, &in, t.p); !ok {
			t.fail(k)
			return
		}
		t.s.integrity = in.Integrity
		if in.Digest != DigestMatch {
			t.s.integrity = IntegritySizeOnly
		}
		t.s.awaitingClaim = true
		t.emit(Action{Kind: ActFinalize})
	case InGateClaimed:
		if !t.s.awaitingClaim {
			t.ignore()
			return
		}
		t.s.kind = StateFinalizing
	case InGateLost:
		if !t.s.awaitingClaim {
			t.ignore()
			return
		}
		t.terminate(StateCancelled, Outcome{Kind: TerminalCancelled})
	case InFinalizeFailed:
		if !t.s.awaitingClaim {
			t.ignore()
			return
		}
		t.fail(in.Err) // nothing was claimed or published
	default:
		t.ignore()
	}
}

func (t *stepper) finalizing(in Input) {
	switch in.Kind {
	case InFinalizeDone:
		if t.s.pubUnknown {
			t.ignore()
			return
		}
		switch in.Finalize {
		case FinalizePublished: // check 10
			t.complete(in.Publication, in.CleanupPending)
		case FinalizeF1Failed:
			t.failWith(Outcome{Kind: TerminalFailed, Failure: KindDurabilityFailed, Retry: RetryNever, IntentPersisted: in.IntentPersisted})
		case FinalizeAbsent:
			t.failWith(Outcome{Kind: TerminalFailed, Failure: KindStorage, Retry: RetryNever, IntentPersisted: true})
		case FinalizeDifferent:
			t.fail(KindFinalExists)
		default:
			t.s.pubUnknown = true // commits nothing (INV-20)
		}
	case InReconciled:
		if !t.s.pubUnknown {
			t.ignore()
			return
		}
		if o, ok := ProbeCommit(in.Probe, false); ok {
			if o.Kind == TerminalCompleted {
				t.complete(o.Publication, o.CleanupPending)
				return
			}
			t.failWith(o)
		}
	default:
		t.ignore()
	}
}

// endUnverified ends an offer without a size (§7.4). The checks of §7.5
// that do not need Z still apply, with the validated position A in place of
// Z; check 1 cannot hold, so nothing is claimed or published, and the
// outcome is EndedUnverified, never Completed. The failure checkpoint that
// terminate requests syncs the partial and records D = A.
func (t *stepper) endUnverified(in *Input) {
	a := t.s.acct
	var k ErrorKind
	switch {
	case t.s.inflight != 0 || a.R != a.V+a.W || a.V != a.Vt:
		k = KindInternal
	case t.s.overrun:
		k = KindOverrun
	case t.s.uncheckedWrite || t.s.poisoned:
		k = KindStorage
	case !in.OK:
		k = KindDurabilityFailed
	case in.Length != a.A():
		k = KindSizeMismatch
	case !completionChecks[len(completionChecks)-1].ok(&t.s, in, t.p):
		k = KindHashMismatch
	default:
		t.terminate(StateEndedUnverified, Outcome{Kind: TerminalEndedUnverified, Bytes: a.A()})
		return
	}
	t.fail(k)
}

func (t *stepper) complete(pub Publication, cleanup bool) {
	if pub >= publicationCount {
		pub = PublicationNameUnconfirmed
	}
	t.terminate(StateCompleted, Outcome{
		Kind:           TerminalCompleted,
		Integrity:      t.s.integrity,
		Publication:    pub,
		CleanupPending: cleanup,
	})
}
