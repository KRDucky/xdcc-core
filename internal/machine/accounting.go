// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import "errors"

// Accounting holds the §7.6 symbols for one attempt. Z, L, D and O are inputs;
// E, Vt and P are derived at the start of the attempt; R, V and W count this
// attempt's bytes. All are uint64 and no computation here subtracts a larger
// value from a smaller one.
type Accounting struct {
	Z  uint64 // offered size
	L  uint64 // partial length on disk at attempt start
	D  uint64 // position covered by the last completed checkpoint
	O  uint64 // maximum overlap
	E  uint64 // trusted length, min(L, D)
	Vt uint64 // overlap target, min(O, E)
	P  uint64 // request position, E - Vt
	R  uint64 // bytes read and accepted this attempt
	V  uint64 // overlap bytes verified this attempt
	W  uint64 // bytes newly written this attempt
}

// Refusals of a partial before negotiation (§7.6, §7.9).
var (
	// ErrShorterThanCheckpoint: L < D, synced data has gone missing.
	ErrShorterThanCheckpoint = errors.New("machine: partial is shorter than its checkpoint")
	// ErrLongerThanSize: L > Z.
	ErrLongerThanSize = errors.New("machine: partial is longer than the offered size")
	// ErrCheckpointBeyondSize: D > Z.
	ErrCheckpointBeyondSize = errors.New("machine: checkpoint is beyond the offered size")
)

// NewAccounting derives E, Vt and P for an attempt. It refuses the partials
// that §7.9 holds for a host decision.
func NewAccounting(z, l, d, o uint64) (Accounting, error) {
	switch {
	case l < d:
		return Accounting{}, ErrShorterThanCheckpoint
	case l > z:
		return Accounting{}, ErrLongerThanSize
	case d > z:
		return Accounting{}, ErrCheckpointBeyondSize
	}
	e := min(l, d)
	vt := min(o, e)
	return Accounting{Z: z, L: l, D: d, O: o, E: e, Vt: vt, P: e - vt}, nil
}

// A is the validated position, P + V + W.
func (a Accounting) A() uint64 { return a.P + a.V + a.W }

// SkipsNetwork reports the complete-partial case with overlap disabled: no
// connection is made and the transfer goes straight to verification.
func (a Accounting) SkipsNetwork() bool { return a.E == a.Z && a.Z > 0 && a.Vt == 0 }

// SendsResume reports whether the attempt asks the sender to start at P > 0.
func (a Accounting) SendsResume() bool { return a.P > 0 && !a.SkipsNetwork() }

// Position is the public progress position, max(E, A), which never moves
// backwards during overlap.
func (a Accounting) Position() uint64 { return max(a.E, a.A()) }

// Check returns the first of AC-1 to AC-5 and AC-8 that does not hold, or nil.
// fileLen is the partial's current length, used for AC-5. It must be called
// only when no chunk is mid-processing. AC-6 and AC-7 concern how D changes
// and are checked where D changes.
func (a Accounting) Check(fileLen uint64) error {
	switch {
	case a.V > a.Vt:
		return errAccounting("V exceeds Vt")
	case a.R != a.V+a.W:
		return errAccounting("AC-1: R != V + W")
	case a.W > 0 && a.V != a.Vt:
		return errAccounting("AC-2: written before the overlap passed")
	case a.P+a.R > a.Z:
		return errAccounting("AC-3: P + R > Z")
	case a.A() != a.P+a.R:
		return errAccounting("AC-4: A != P + R")
	case a.W > 0 && fileLen != a.E+a.W:
		return errAccounting("AC-5: file length != E + W")
	case a.D > a.Z:
		return errAccounting("AC-6: D > Z")
	case a.E > a.D:
		return errAccounting("INV-10: E > D")
	case a.V < a.Vt && !(a.A() < a.E && a.E == a.D):
		return errAccounting("AC-8: overlap could move D")
	}
	return nil
}

type accountingError string

func (e accountingError) Error() string { return "machine: accounting: " + string(e) }

func errAccounting(s string) error { return accountingError(s) }

// Trigger is what asked for a checkpoint (§7.9).
type Trigger uint8

const (
	TriggerTimer Trigger = iota
	TriggerByteThreshold
	TriggerCancel
	TriggerFailure
	TriggerFinalize
	triggerCount
)

var triggerNames = [triggerCount]string{"timer", "byte threshold", "cancel", "failure", "finalize"}

func (t Trigger) String() string {
	if t < triggerCount {
		return triggerNames[t]
	}
	return "unknown trigger"
}

// ErrFinalizeIncomplete is rule CE's internal error: Finalize on a file whose
// validated position is not Z.
var ErrFinalizeIncomplete = errors.New("machine: finalize checkpoint on an incomplete file")

// PlanCheckpoint is rule CE (§7.9), the one eligibility rule for every caller.
// It returns the position T to record and true, or false to skip. d is the
// current durable position. Finalize on an incomplete file also returns
// ErrFinalizeIncomplete.
func PlanCheckpoint(a Accounting, d uint64, poisoned bool, t Trigger) (uint64, bool, error) {
	if poisoned {
		return 0, false, nil
	}
	if a.V < a.Vt {
		return 0, false, nil
	}
	if t == TriggerFinalize {
		if a.A() == a.Z {
			return a.Z, true, nil
		}
		return 0, false, ErrFinalizeIncomplete
	}
	if a.A() <= d {
		return 0, false, nil
	}
	return a.A(), true, nil
}

// Split divides a chunk of n bytes arriving when r bytes of the attempt are
// already accepted or in flight: the first part is compared with the file at
// P + V, the rest written at E + W (§7.6 "Processing a chunk").
func (a Accounting) Split(r, n uint64) (compare, write uint64) {
	v := min(a.Vt, r) // overlap bytes already covered by earlier chunks
	compare = min(a.Vt-v, n)
	return compare, n - compare
}
