// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/KRDucky/xdcc-core/policy"
)

// Row is a row of the §7.10 recovery table.
type Row uint8

const (
	RowNone           Row = iota
	RowRepublish          // 1: P present, N absent
	RowPublished          // 2: P absent, N same file
	RowTwoNames           // 3: P present, N same file
	RowConflict           // 4: N is another file
	RowBothMissing        // 5: both absent
	RowUnknown            // 6: a lookup failed
	RowCleanupBlocked     // 7: P lookup failed, N same file
	rowCount
)

var rowNames = [rowCount]string{"none", "1 republish", "2 published", "3 two names",
	"4 conflict", "5 both missing", "6 unknown", "7 cleanup blocked"}

func (r Row) String() string {
	if r < rowCount {
		return rowNames[r]
	}
	return "unknown row"
}

// RecoveryEntry reports one recovery of one partial.
type RecoveryEntry struct {
	Name           string // base name
	Final          string // N from the sidecar
	Row            Row
	Held           HeldReason
	Published      bool // the file is at N
	CleanupPending bool // names or the sidecar remain to be removed
	Err            error
}

// RecoveryReport lists what a recovery pass did.
type RecoveryReport struct {
	Entries []RecoveryEntry
	// ScanErr is set when the directory could not be scanned; nothing is
	// concluded about its contents.
	ScanErr error
}

// Recover runs finalisation recovery for every finalizing sidecar. It needs
// no network and is idempotent: a crash during it is resolved by running it
// again.
func (s *Store) Recover() RecoveryReport {
	if err := s.ref("recover"); err != nil {
		return RecoveryReport{ScanErr: err}
	}
	defer s.unref()
	bases, err := s.sidecars()
	if err != nil {
		return RecoveryReport{ScanErr: err}
	}
	var rep RecoveryReport
	for _, b := range bases {
		sc, present, err := s.fs.readSidecar(b + suffixSidecar)
		if !present || (err == nil && sc.Phase != PhaseFinalizing) {
			continue
		}
		if e, ok := s.recoverOne(b); ok {
			rep.Entries = append(rep.Entries, e)
		}
	}
	return rep
}

// sidecars lists the base names that have a sidecar, sorted.
func (s *Store) sidecars() ([]string, error) {
	d, err := s.fs.open(stepCount, ".", os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range names {
		if b, ok := strings.CutSuffix(n, suffixSidecar); ok && b != "" {
			out = append(out, b)
		}
	}
	sort.Strings(out)
	return out, nil
}

// recoverOne applies the §7.10 table to one finalizing sidecar. It reports
// false, with no entry, when the sidecar is gone or no longer finalizing by
// the time it is read here: another request or pass settled it after the
// caller looked, and there is nothing to recover.
func (s *Store) recoverOne(base string) (e RecoveryEntry, ok bool) {
	e.Name = base
	partial := base + suffixPartial
	sc, present, err := s.fs.readSidecar(base + suffixSidecar)
	switch {
	case errors.Is(err, errSidecarVersion):
		e.Held = HeldUnknownVersion
		return e, true
	case errors.Is(err, errSidecarCorrupt):
		e.Held = HeldCorruptSidecar
		return e, true
	case err != nil:
		e.Row, e.Held, e.Err = RowUnknown, HeldPublicationUnknown, err // an I/O error reading it is row 6
		return e, true
	case !present || sc.Phase != PhaseFinalizing:
		return RecoveryEntry{}, false
	case sc.FinalName == nil || !validFinalName(base, *sc.FinalName):
		e.Held = HeldCorruptSidecar
		return e, true
	}
	final := *sc.FinalName
	e.Final = final
	id, haveID := s.sidecarIdentity(sc)

	// Lock the file before acting, so two passes cannot overlap. The lock is
	// on the inode, whichever name holds it. If the file cannot be opened to
	// lock it, the rows that change names are refused (lockErr); the rows
	// that only report are still classified.
	lockName := partial
	p := s.fs.stat(StepLookupPartial, partial)
	if p.absent {
		lockName = final
	}
	var lockErr error
	var lockedInfo fileInfo // the locked file, when lockErr is nil and P was looked up
	if !p.failed() {
		// O_NONBLOCK: a FIFO planted at the name must not block the open.
		f, err := s.fs.open(stepCount, lockName, os.O_RDONLY|unix.O_NONBLOCK, 0)
		if err != nil {
			lockErr = err
		} else {
			if err := s.fs.lock(f); err != nil {
				f.Close()
				if errors.Is(err, unix.EWOULDBLOCK) {
					e.Held = HeldBusy
					return e, true
				}
				e.Err = err
				e.Row, e.Held = RowUnknown, HeldPublicationUnknown
				return e, true
			}
			defer f.Close()
			if lockedInfo, err = fstat(f); err != nil {
				e.Row, e.Held, e.Err = RowUnknown, HeldPublicationUnknown, err
				return e, true
			}
		}
		p = s.fs.stat(StepLookupPartial, partial) // lookups made after taking the lock
	}
	n := s.fs.stat(StepLookupFinal, final)
	// The lock covers the file it was taken on, not the name. The file every
	// row acts on is P, or N when P is absent; if that name now holds
	// another file, the name changed after the open, so another actor is at
	// work, and this pass leaves it as it leaves a locked one.
	if !p.failed() && lockErr == nil {
		on := n
		if p.present {
			on = p
		}
		if on.present && !on.info.sameFile(lockedInfo) {
			e.Held = HeldBusy
			return e, true
		}
	}
	// locked reports whether this pass holds the lock, so it may act. Without
	// it the entry is row 6 with the open error, and nothing is changed.
	locked := func() bool {
		if lockErr == nil {
			return true
		}
		e.Row, e.Held, e.Err = RowUnknown, HeldPublicationUnknown, lockErr
		return false
	}

	pMatches := p.present && (!haveID || id.is(p.info))
	nSameAsP := p.present && n.present && p.info.sameFile(n.info)
	nSameAsID := n.present && haveID && id.is(n.info)

	switch {
	case p.failed() && nSameAsID:
		e.Row, e.Published, e.CleanupPending = RowCleanupBlocked, true, true
	case p.failed() || n.failed():
		e.Row, e.Held = RowUnknown, HeldPublicationUnknown
	case p.present && !pMatches:
		e.Row, e.Held = RowUnknown, HeldPublicationUnknown // P was replaced
	case p.present && n.absent:
		if locked() {
			e.Row = RowRepublish
			s.republish(&e, sc, id, haveID, p.info)
		}
	case p.absent && n.present && !haveID:
		e.Row, e.Held = RowUnknown, HeldPublicationUnknown // a null file_id is a failed lookup
	case p.absent && nSameAsID:
		if locked() {
			e.Row = RowPublished
			s.finishPublished(&e, n.info, sc)
		}
	case p.present && nSameAsP:
		if locked() {
			e.Row = RowTwoNames
			e.Published = true
			// N may not be durable yet: F3 before F4, as in row 1, so a
			// power loss cannot keep the unlink and lose the link.
			if _, err := s.fs.syncDir(StepF3); err != nil {
				e.CleanupPending, e.Err = true, err
				break
			}
			s.removePartialName(&e, partial)
		}
	case n.present:
		e.Row, e.Held = RowConflict, HeldFinalConflict
	default:
		e.Row, e.Held = RowBothMissing, HeldPartialMissing
	}
	return e, true
}

// republish is row 1: check length and digest, then repeat from F2.
func (s *Store) republish(e *RecoveryEntry, sc Sidecar, id identity, haveID bool, pinfo fileInfo) {
	partial := e.Name + suffixPartial
	if uint64(pinfo.size) != sc.Size {
		e.Held, e.Err = HeldShorterThanCheckpoint, fmt.Errorf("partial length %d, want %d", pinfo.size, sc.Size)
		return
	}
	if sc.SHA256 != nil {
		ok, err := s.digestMatches(partial, *sc.SHA256)
		if err != nil {
			e.Row, e.Held, e.Err = RowUnknown, HeldPublicationUnknown, err
			return
		}
		if !ok {
			e.Held, e.Err = HeldCorruptSidecar, errors.New("partial does not match its recorded SHA-256")
			return
		}
	}
	if !haveID {
		id = s.idOf(pinfo)
	}
	err := s.fs.renameNoReplace(partial, e.Final)
	linked := false
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
		linked = true
		err = s.fs.link(partial, e.Final)
	}
	if errors.Is(err, errCrash) {
		e.Err = err
		return
	}
	res := ProbeSame
	if err != nil {
		res = s.probe(e.Final, partial, id)
	}
	switch res {
	case ProbeSame:
		e.Published = true
		if linked || (err != nil && s.stillHolds(partial, id)) {
			// Two names: F3 makes N durable before F4 removes P, so a
			// power loss cannot keep the unlink and lose the link.
			if _, err := s.fs.syncDir(StepF3); err != nil {
				e.CleanupPending, e.Err = true, err
				return
			}
			s.removePartialName(e, partial)
			return
		}
		n := s.fs.stat(StepLookupFinal, e.Final)
		if !n.present {
			// Published, but N cannot be checked: the sidecar is kept, and
			// the next recovery sees row 2.
			e.Published, e.CleanupPending, e.Err = true, true, n.err
			if n.absent {
				e.Err = errors.New("published file is gone")
			}
			return
		}
		s.finishPublished(e, n.info, sc)
	case ProbeAbsent:
		e.Err = err // stop: the sidecar is kept, the next recovery sees row 1
	case ProbeDifferent:
		e.Row, e.Held, e.Err = RowConflict, HeldFinalConflict, err // as row 4
	default:
		e.Row, e.Held, e.Err = RowUnknown, HeldPublicationUnknown, err // as row 6: stop, with no cleanup
	}
}

// finishPublished is row 2: check N is regular with length Z, then F3 and F5.
func (s *Store) finishPublished(e *RecoveryEntry, n fileInfo, sc Sidecar) {
	e.Published = true
	if !n.regular() || uint64(n.size) != sc.Size {
		e.CleanupPending = true
		e.Err = errors.New("published file is not a regular file of the recorded size")
		return
	}
	if _, err := s.fs.syncDir(StepF3); err != nil {
		e.CleanupPending, e.Err = true, err
		return
	}
	s.removeSidecar(e)
}

// removePartialName is F4 then F5, removing only the P name. Its callers
// have made N durable with F3 first.
func (s *Store) removePartialName(e *RecoveryEntry, partial string) {
	if err := s.fs.unlink(StepF4Unlink, partial); err != nil && !isNotExist(err) {
		e.CleanupPending, e.Err = true, err
		return
	}
	if _, err := s.fs.syncDir(StepF4Sync); err != nil {
		e.CleanupPending, e.Err = true, err
		return
	}
	s.removeSidecar(e)
}

func (s *Store) removeSidecar(e *RecoveryEntry) {
	if err := s.fs.unlink(StepF5Unlink, e.Name+suffixSidecar); err != nil && !isNotExist(err) {
		e.CleanupPending, e.Err = true, err
		return
	}
	if _, err := s.fs.syncDir(StepF5Sync); err != nil {
		e.CleanupPending, e.Err = true, err
	}
}

func (s *Store) digestMatches(name, want string) (bool, error) {
	f, err := s.fs.open(StepRead, name, os.O_RDONLY, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	h := sha256.New()
	if err := s.fs.fp.do(StepRead, func() error { _, err := io.Copy(h, f); return err }); err != nil {
		return false, err
	}
	return fmt.Sprintf("%x", h.Sum(nil)) == want, nil
}

// Partial describes one partial in the directory.
type Partial struct {
	Name          string
	Phase         Phase
	Size          uint64
	Unsized       bool // the offer had no size, and Size is 0
	DurableOffset uint64
	Length        uint64
	Held          HeldReason
}

// Partials lists every partial and sidecar in the directory with its status.
// It changes nothing.
func (s *Store) Partials() ([]Partial, error) {
	if err := s.ref("partials"); err != nil {
		return nil, err
	}
	defer s.unref()
	d, err := s.fs.open(stepCount, ".", os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, ioError("partials", err)
	}
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		return nil, ioError("partials", err)
	}
	bases := map[string]bool{}
	for _, n := range names {
		if b, ok := strings.CutSuffix(n, suffixPartial); ok && b != "" {
			bases[b] = true
		} else if b, ok := strings.CutSuffix(n, suffixSidecar); ok && b != "" {
			bases[b] = true
		}
	}
	var out []Partial
	for b := range bases {
		out = append(out, s.describe(b))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *Store) describe(base string) Partial {
	p := Partial{Name: base}
	sc, present, err := s.fs.readSidecar(base + suffixSidecar)
	l := s.fs.stat(stepCount, base+suffixPartial)
	if l.present {
		p.Length = uint64(l.info.size)
	}
	switch {
	case errors.Is(err, errSidecarVersion):
		p.Held = HeldUnknownVersion
		return p
	case errors.Is(err, errSidecarCorrupt):
		p.Held = HeldCorruptSidecar
		return p
	case err != nil:
		// A failed read proves nothing about the sidecar: as in recoverOne
		// (row 6) and a failed lookup of the partial below.
		p.Held = HeldPublicationUnknown
		return p
	case !present:
		p.Held = HeldOrphan
		return p
	}
	p.Phase, p.Size, p.Unsized, p.DurableOffset = sc.Phase, sc.Size, sc.Unsized, sc.DurableOffset
	switch {
	case sc.Phase == PhaseFinalizing:
		p.Held = HeldPublicationUnknown // only recovery may settle it
	case l.absent:
		p.Held = HeldPartialMissing
	case l.failed():
		p.Held = HeldPublicationUnknown
	case !l.info.regular():
		p.Held = HeldNotRegular
	case l.info.nlink != 1:
		p.Held = HeldUnexpectedLinks
	case p.Length < sc.DurableOffset:
		p.Held = HeldShorterThanCheckpoint
	case p.Length > sc.Size && !sc.Unsized:
		p.Held = HeldLongerThanSize
	}
	return p
}

// Inspect reports the state of name's partial before a transfer begins, for
// the preflight check. A finalizing sidecar is recovered first, as Begin
// would. It reports false when neither partial nor sidecar exists.
func (s *Store) Inspect(name policy.SafeName) (Partial, bool) {
	base := string(name.Bytes())
	if sc, present, err := s.fs.readSidecar(base + suffixSidecar); err == nil && present && sc.Phase == PhaseFinalizing {
		s.recoverOne(base)
	}
	if !s.exists(base+suffixSidecar) && !s.exists(base+suffixPartial) {
		return Partial{Name: base}, false
	}
	return s.describe(base), true
}

func (s *Store) exists(name string) bool { return !s.fs.stat(stepCount, name).absent }

// RecoverName runs recovery for one partial, by its final name, as a
// reconciler recovery job does (ARCHITECTURE.md §6, "Reconciler jobs"). Its
// lock is taken without blocking: a busy partial is reported and unchanged.
// It reports false when there is nothing left to recover: the sidecar is
// gone, or no longer finalizing.
func (s *Store) RecoverName(name string) (RecoveryEntry, bool) { return s.recoverOne(name) }
