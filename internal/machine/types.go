// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import (
	"net/netip"
	"time"
)

// StateKind is a state of the Negotiation machine (§7.2), the Data machine
// (§7.3), or a terminal state (§7.4).
type StateKind uint8

const (
	StatePreflight StateKind = iota
	StateRequesting
	StateAwaitingOffer
	StateQueued
	StateOfferReceived
	StateResumeRequested
	StateConnecting
	StateListening
	StateVerifyingOverlap
	StateReceiving
	StateDraining
	StateVerifying
	StateFinalizing
	StateCompleted
	StateFailed
	StateCancelled
	stateCount
)

var stateNames = [stateCount]string{
	"preflight", "requesting", "awaiting offer", "queued", "offer received",
	"resume requested", "connecting", "listening", "verifying overlap",
	"receiving", "draining", "verifying", "finalizing", "completed", "failed",
	"cancelled",
}

func (k StateKind) String() string {
	if k < stateCount {
		return stateNames[k]
	}
	return "unknown state"
}

// Terminal reports Completed, Failed and Cancelled.
func (k StateKind) Terminal() bool {
	return k == StateCompleted || k == StateFailed || k == StateCancelled
}

// Negotiating reports the non-terminal Negotiation states.
func (k StateKind) Negotiating() bool { return k <= StateListening }

// OfferInfo is an approved-for-matching DCC SEND offer, reduced to what the
// machine compares. Two offers are identical when they are equal.
type OfferInfo struct {
	Name    string // the wire name's bytes
	Addr    netip.Addr
	Port    uint16 // 0 for a passive offer
	Size    uint64
	Token   uint64
	Passive bool
}

// NoticeHint is a bot notice, classified by the engine's profile. Notices are
// untrusted: they steer negotiation only, never completion.
type NoticeHint uint8

const (
	HintOther NoticeHint = iota
	HintQueued
	HintSlotOpen
	HintDenied
	HintInvalidPack
	HintLocked
	HintQueueFull
	HintQueueRemoved
	HintAlreadyRequested
	HintClosingConnection
	HintTransferCompleted // never evidence of anything (§7.5)
	hintCount
)

var hintNames = [hintCount]string{
	"other", "queued", "slot open", "denied", "invalid pack", "locked",
	"queue full", "removed from queue", "already requested",
	"closing connection", "transfer completed",
}

func (h NoticeHint) String() string {
	if h < hintCount {
		return hintNames[h]
	}
	return "unknown hint"
}

// TimerKind names a timer (§7.7).
type TimerKind uint8

const (
	TimerOffer TimerKind = iota
	TimerQueue
	TimerAccept
	TimerConnect
	TimerListen
	TimerStall
	TimerDrain
	TimerCheckpoint
	timerCount
)

var timerNames = [timerCount]string{"offer", "queue", "accept", "connect", "listen", "stall", "drain", "checkpoint"}

func (t TimerKind) String() string {
	if t < timerCount {
		return timerNames[t]
	}
	return "unknown timer"
}

// ChunkOutcome is the storage worker's result for one chunk.
type ChunkOutcome uint8

const (
	ChunkOK         ChunkOutcome = iota
	ChunkMismatch                // the compared part differs from the file
	ChunkShortWrite              // a write could not be completed
	ChunkDiskFull
	ChunkStorageError
	chunkCount
)

var chunkNames = [chunkCount]string{"ok", "mismatch", "short write", "disk full", "storage error"}

func (c ChunkOutcome) String() string {
	if c < chunkCount {
		return chunkNames[c]
	}
	return "unknown chunk outcome"
}

// CheckpointOutcome is the storage worker's result for a checkpoint job.
type CheckpointOutcome uint8

const (
	CheckpointSkipped     CheckpointOutcome = iota // rule CE skipped
	CheckpointRecorded                             // CP2 to CP7 done; D is now T
	CheckpointSyncFailed                           // CP2, CP4 or CP6 failed: poison set
	CheckpointWriteFailed                          // CP3 or CP5 failed: attempt aborted
	checkpointCount
)

var checkpointNames = [checkpointCount]string{"skipped", "recorded", "sync failed", "write failed"}

func (c CheckpointOutcome) String() string {
	if c < checkpointCount {
		return checkpointNames[c]
	}
	return "unknown checkpoint outcome"
}

// DigestOutcome is the result of the digest check in Verifying.
type DigestOutcome uint8

const (
	DigestNone        DigestOutcome = iota // no digest to check
	DigestMatch                            // the digest matched
	DigestMismatch                         // the digest differed
	DigestUnavailable                      // a digest was expected and could not be computed
	digestCount
)

var digestNames = [digestCount]string{"none", "match", "mismatch", "unavailable"}

func (d DigestOutcome) String() string {
	if d < digestCount {
		return digestNames[d]
	}
	return "unknown digest outcome"
}

// FinalizeOutcome is the storage worker's result for the Finalize job, G to F6
// (§7.10).
type FinalizeOutcome uint8

const (
	FinalizeIndeterminate FinalizeOutcome = iota // probe Indeterminate: nothing committed
	FinalizePublished                            // F2 succeeded or a probe returned Same
	FinalizeF1Failed                             // nothing published
	FinalizeAbsent                               // probe Absent: not published
	FinalizeDifferent                            // probe Different, no new name chosen
	finalizeCount
)

var finalizeNames = [finalizeCount]string{"indeterminate", "published", "F1 failed", "absent", "different"}

func (f FinalizeOutcome) String() string {
	if f < finalizeCount {
		return finalizeNames[f]
	}
	return "unknown finalize outcome"
}

// InputKind selects the fields of an Input.
type InputKind uint8

const (
	InPreflight      InputKind = iota // OK, Err, L, D, SidecarSize, HasSidecarSize
	InRequestSent                     // the XDCC request line was handed to the link
	InNotice                          // Hint
	InOffer                           // Offer, FromBot
	InVerdict                         // OK, Err: the policy decision on the offer
	InAccept                          // Port, Position, Token
	InSocketReady                     // the DCC connection is established
	InSocketFailed                    // connect or accept failed
	InBytes                           // N bytes read from the socket
	InChunkDone                       // N, Chunk: the worker processed the oldest chunk
	InPeerClosed                      // EOF from the sender
	InTimer                           // Timer, Gen
	InCheckpointDone                  // Checkpoint, Position
	InVerifyDone                      // OK (F0 sync), Length, Digest, Integrity
	InGateClaimed                     // the Finalize job claimed the gate
	InGateLost                        // the Finalize job found the gate closed
	InFinalizeDone                    // Finalize, Publication, CleanupPending, IntentPersisted
	InReconciled                      // Probe: a reconciler probe for an unknown publication
	InCancel                          // the engine closed the gate for this transfer
	InLinkDown                        // the IRC link went down
	InAbort                           // Err: the engine ended the attempt, such as LinkStalled
	inputCount
)

var inputNames = [inputCount]string{
	"preflight", "request sent", "notice", "offer", "verdict", "accept",
	"socket ready", "socket failed", "bytes", "chunk done", "peer closed",
	"timer", "checkpoint done", "verify done", "gate claimed", "gate lost",
	"finalize done", "reconciled", "cancel", "link down", "abort",
}

func (k InputKind) String() string {
	if k < inputCount {
		return inputNames[k]
	}
	return "unknown input"
}

// Input is one event for Step. Only the fields named for its Kind are read.
type Input struct {
	Kind InputKind

	OK  bool      // InPreflight, InVerdict, InVerifyDone (F0 sync succeeded)
	Err ErrorKind // InPreflight, InVerdict: the refusal when !OK

	L, D           uint64 // InPreflight: partial length and durable position
	SidecarSize    uint64 // InPreflight
	HasSidecarSize bool   // InPreflight

	Hint    NoticeHint // InNotice
	Offer   OfferInfo  // InOffer
	FromBot bool       // InOffer: from the requested bot

	Port     uint16 // InAccept
	Position uint64 // InAccept, InCheckpointDone (T)
	Token    uint64 // InAccept

	N     uint64       // InBytes, InChunkDone
	Chunk ChunkOutcome // InChunkDone

	Timer TimerKind // InTimer
	Gen   uint32    // InTimer

	Checkpoint CheckpointOutcome // InCheckpointDone

	Length    uint64         // InVerifyDone: fstat length of the open partial
	Digest    DigestOutcome  // InVerifyDone
	Integrity IntegrityLevel // InVerifyDone: level of a matched digest

	Finalize        FinalizeOutcome // InFinalizeDone
	Publication     Publication     // InFinalizeDone
	CleanupPending  bool            // InFinalizeDone
	IntentPersisted bool            // InFinalizeDone

	Probe ProbeResult // InReconciled
}

// ActionKind selects the fields of an Action.
type ActionKind uint8

const (
	ActSendRequest  ActionKind = iota // send XDCC SEND
	ActSendCancel                     // best-effort XDCC CANCEL
	ActSendRemove                     // best-effort XDCC REMOVE
	ActCheckOffer                     // run the policy checks on Offer
	ActSendResume                     // DCC RESUME at Position
	ActConnect                        // connect to Offer
	ActListen                         // listen for a passive offer
	ActCloseSocket                    // close the DCC connection
	ActSetTimer                       // arm Timer to fire at At, with Gen
	ActStopTimer                      // disarm Timer
	ActProcessChunk                   // compare and write one chunk
	ActSendAck                        // send ACK of Position
	ActCheckpoint                     // submit Checkpoint(Trigger) to the worker
	ActVerify                         // F0, fstat and digest
	ActFinalize                       // submit the Finalize job, G to F6
	ActCommit                         // commit Outcome
	actionCount
)

var actionNames = [actionCount]string{
	"send request", "send cancel", "send remove", "check offer", "send resume",
	"connect", "listen", "close socket", "set timer", "stop timer",
	"process chunk", "send ack", "checkpoint", "verify", "finalize", "commit",
}

func (k ActionKind) String() string {
	if k < actionCount {
		return actionNames[k]
	}
	return "unknown action"
}

// Action is one thing the engine must do. Only the fields named for its Kind
// are set.
type Action struct {
	Kind ActionKind

	Offer    OfferInfo // ActCheckOffer, ActConnect, ActListen
	Position uint64    // ActSendResume, ActSendAck

	Timer TimerKind     // ActSetTimer, ActStopTimer
	At    time.Duration // ActSetTimer
	Gen   uint32        // ActSetTimer

	// ActProcessChunk: compare the first Compare bytes of the chunk with the
	// file at CompareAt, then write the remaining Write bytes at WriteAt. When
	// Truncate is set, cut the file to WriteAt before writing (§7.6, "The
	// untrusted tail").
	Compare, CompareAt uint64
	Write, WriteAt     uint64
	Truncate           bool

	Trigger Trigger // ActCheckpoint

	Outcome Outcome // ActCommit
}

// Params is the configuration Step reads. Step never modifies it.
type Params struct {
	Overlap uint64 // O, maximum overlap

	OfferWait     time.Duration
	QueueWait     time.Duration // 0 means no limit
	AcceptWait    time.Duration
	ConnectWait   time.Duration
	ListenWait    time.Duration
	StallWait     time.Duration
	DrainGrace    time.Duration
	CheckpointGap time.Duration // 0 disables the periodic checkpoint

	// CheckpointBytes is the W since the last record that triggers a
	// checkpoint. 0 disables it.
	CheckpointBytes uint64

	// DigestRequired makes a digest that cannot be computed a failure.
	DigestRequired bool
}

// DefaultParams returns the §7.7 defaults with a 64 KiB overlap.
func DefaultParams() Params {
	return Params{
		Overlap:         64 << 10,
		OfferWait:       60 * time.Second,
		QueueWait:       6 * time.Hour,
		AcceptWait:      30 * time.Second,
		ConnectWait:     20 * time.Second,
		ListenWait:      60 * time.Second,
		StallWait:       120 * time.Second,
		DrainGrace:      10 * time.Second,
		CheckpointGap:   30 * time.Second,
		CheckpointBytes: 256 << 20,
	}
}
