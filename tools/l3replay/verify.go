// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/KRDucky/xdcc-core/internal/store"
)

// report is the checker's result for one replay point.
type report struct {
	Point      int64    `json:"point"`
	Marks      []string `json:"marks"`      // marks at or before the point
	Pre        []string `json:"pre"`        // state found before recovery, per transfer
	Recovery   []string `json:"recovery"`   // what the first recovery pass did
	Held       []string `json:"held"`       // allowed held states left after recovery
	Converged  []string `json:"converged"`  // transfers resumed and published by the checker
	Violations []string `json:"violations"` // broken invariants; empty means pass
	OK         bool     `json:"ok"`
}

func (r *report) fail(format string, a ...any) {
	r.Violations = append(r.Violations, fmt.Sprintf(format, a...))
}

// entry is one name in the directory listing.
type entry struct {
	size  int64
	nlink uint64
	mode  os.FileMode
	sum   [32]byte
}

// verify checks the replayed directory dir against the invariants of A23,
// given the marks the log had passed:
//
//  1. Before recovery, durable_offset never exceeds valid data: every
//     sidecar's D is within the partial's length and every byte below D is
//     the expected byte. A file at a final name is complete and correct.
//  2. Every mark's claim holds (see marker).
//  3. Recovery converges: a second pass changes nothing, and what is left
//     is a state §7.9/§7.10 allows. Every transfer that is not held is then
//     resumed from D, finalised, and must publish the expected bytes, and a
//     last recovery pass must leave no store files behind.
//
// Files outside the store must never change.
func verify(dir string, passed map[string]bool) *report {
	r := &report{}
	for m := range passed {
		r.Marks = append(r.Marks, m)
	}
	sort.Strings(r.Marks)
	s, err := store.Open(dir, store.Options{})
	if err != nil {
		r.fail("open store: %v", err)
		return r
	}
	defer s.Close()

	r.checkOutside(dir, passed)
	r.checkFinals(dir)

	// 1. The replayed state, before anything changes it.
	before, err := s.Partials()
	if err != nil {
		r.fail("partials before recovery: %v", err)
		return r
	}
	pre := map[string]store.Partial{}
	for _, p := range before {
		pre[p.Name] = p
	}
	for _, t := range transfers {
		p, ok := pre[t.name]
		if !ok {
			if exists(dir, t.final) {
				r.Pre = append(r.Pre, t.name+": published")
			}
			continue
		}
		r.Pre = append(r.Pre, fmt.Sprintf("%s: phase=%q D=%d L=%d held=%v", t.name, p.Phase, p.DurableOffset, p.Length, p.Held))
		r.checkDurable(dir, t, p)
	}
	for m := range passed {
		name, d, ok := parseCkpt(m)
		if !ok {
			continue
		}
		t, _ := byName(name)
		p, have := pre[name]
		switch {
		case have && p.Phase == store.PhaseFinalizing:
		case have && p.Phase != "" && p.DurableOffset >= d:
		case !have && exists(dir, t.final):
		default:
			r.fail("%s: mark %s passed but the replayed state has D=%d (phase %q, held %v, present %v)",
				name, m, p.DurableOffset, p.Phase, p.Held, have)
		}
	}

	// 3. Recovery, twice.
	rep := s.Recover()
	if rep.ScanErr != nil {
		r.fail("recovery scan: %v", rep.ScanErr)
	}
	for _, e := range rep.Entries {
		r.Recovery = append(r.Recovery, fmt.Sprintf("%s: row=%v held=%v published=%v cleanup=%v err=%v",
			e.Name, e.Row, e.Held, e.Published, e.CleanupPending, e.Err))
	}
	first, err := listing(dir)
	if err != nil {
		r.fail("listing: %v", err)
		return r
	}
	rep2 := s.Recover()
	if rep2.ScanErr != nil {
		r.fail("second recovery scan: %v", rep2.ScanErr)
	}
	// Partials reports every finalizing sidecar as PublicationUnknown; the
	// recovery pass says why it is still held.
	recHeld := map[string]store.HeldReason{}
	for _, e := range rep2.Entries {
		recHeld[e.Name] = e.Held
	}
	second, err := listing(dir)
	if err != nil {
		r.fail("listing: %v", err)
		return r
	}
	if d := diff(first, second); d != "" {
		r.fail("recovery is not idempotent: %s", d)
	}
	r.checkFinals(dir)

	after, err := s.Partials()
	if err != nil {
		r.fail("partials after recovery: %v", err)
		return r
	}
	left := map[string]store.Partial{}
	for _, p := range after {
		left[p.Name] = p
	}
	var resume []transfer
	for _, t := range transfers {
		p, ok := left[t.name]
		published := exists(dir, t.final)
		if (passed[t.name+".published"] || passed[t.name+".recovered"]) && (!published || ok) {
			r.fail("%s: published before the point, but after recovery final present=%v, partial or sidecar left=%v", t.name, published, ok)
		}
		if passed[t.name+".begun"] && !published && (!ok || p.Held == store.HeldOrphan) {
			r.fail("%s: begun before the point, but after recovery it is neither published nor resumable (%+v, present %v)", t.name, p, ok)
		}
		if !ok {
			continue
		}
		if p.Phase == store.PhaseFinalizing {
			p.Held = recHeld[t.name]
			if p.Held == store.HeldNone {
				r.fail("%s: sidecar still finalizing after recovery, yet not held (%+v)", t.name, p)
				continue
			}
		}
		switch {
		case p.Held == store.HeldNone:
			resume = append(resume, t)
		case p.Held == store.HeldOrphan && !passed[t.name+".begun"]:
			// Creation interrupted before the first sidecar was durable
			// (§7.9 "Creation"). The host decides; the checker restarts it.
			r.Held = append(r.Held, t.name+": Orphan")
			resume = append(resume, t)
		case p.Held == store.HeldFinalConflict && t.conflict == store.ConflictRename && !passed[t.name+".published"]:
			// Power lost after the intent for the taken name was durable and
			// before the intent for the new name: recovery has no conflict
			// policy, so it holds the partial (§7.10 row 4) and deletes
			// nothing. A host decision is needed; nothing to converge.
			r.Held = append(r.Held, t.name+": FinalConflict")
		default:
			r.fail("%s: held %v after recovery (%+v)", t.name, p.Held, p)
		}
	}

	// Convergence: resume everything that recovery left resumable.
	for _, t := range resume {
		if err := converge(s, dir, t, left[t.name].Held == store.HeldOrphan); err != nil {
			r.fail("%s: does not converge: %v", t.name, err)
			continue
		}
		r.Converged = append(r.Converged, t.name)
	}
	if rep := s.Recover(); rep.ScanErr != nil {
		r.fail("last recovery scan: %v", rep.ScanErr)
	}
	r.checkFinals(dir)
	r.checkOutside(dir, passed)
	r.checkLeftovers(dir)
	r.OK = len(r.Violations) == 0
	return r
}

// checkDurable is invariant 1 for one partial found before recovery.
func (r *report) checkDurable(dir string, t transfer, p store.Partial) {
	switch p.Held {
	case store.HeldCorruptSidecar, store.HeldUnknownVersion:
		r.fail("%s: sidecar unreadable after power loss (%v)", t.name, p.Held)
		return
	case store.HeldShorterThanCheckpoint:
		r.fail("%s: durable_offset %d exceeds the partial's length %d", t.name, p.DurableOffset, p.Length)
		return
	case store.HeldLongerThanSize:
		r.fail("%s: partial length %d exceeds the size %d", t.name, p.Length, p.Size)
		return
	}
	if p.Phase == "" {
		return // no sidecar: an orphan, judged after recovery
	}
	if p.DurableOffset > uint64(t.size) {
		r.fail("%s: durable_offset %d exceeds the size %d", t.name, p.DurableOffset, t.size)
		return
	}
	got, err := readPrefix(filepath.Join(dir, t.name+".xdccpart"), int64(p.DurableOffset))
	switch {
	case errors.Is(err, os.ErrNotExist) && p.Phase == store.PhaseFinalizing:
		return // published and the partial name removed: checkFinals covers N
	case err != nil:
		r.fail("%s: reading the partial below D=%d: %v", t.name, p.DurableOffset, err)
		return
	}
	want := t.data()[:p.DurableOffset]
	if !bytes.Equal(got, want) {
		r.fail("%s: durable_offset %d exceeds valid data: first bad byte at %d", t.name, p.DurableOffset, firstDiff(got, want))
	}
}

// checkFinals: a file at a final name is complete and correct, whatever the
// state of its transfer.
func (r *report) checkFinals(dir string) {
	for _, t := range transfers {
		got, err := os.ReadFile(filepath.Join(dir, t.final))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			r.fail("%s: reading final %q: %v", t.name, t.final, err)
			continue
		}
		if want := t.data(); !bytes.Equal(got, want) {
			r.fail("%s: published %q is not the expected file: length %d of %d, first bad byte at %d",
				t.name, t.final, len(got), len(want), firstDiff(got, want))
		}
	}
}

// checkOutside: the files outside the store are intact once they were
// synced, and no step ever changes them.
func (r *report) checkOutside(dir string, passed map[string]bool) {
	if !passed["pre.synced"] {
		return
	}
	for name, want := range map[string][]byte{keepName: keepContent(), conflictName: conflictContent()} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Equal(got, want) {
			r.fail("%s: changed or lost after it was synced (err %v, length %d)", name, err, len(got))
		}
	}
}

// checkLeftovers: after convergence and a last recovery, only expected names
// remain, and store files only for transfers left held.
func (r *report) checkLeftovers(dir string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		r.fail("reading directory: %v", err)
		return
	}
	allowed := map[string]bool{keepName: true, conflictName: true, "lost+found": true}
	for _, t := range transfers {
		allowed[t.final] = true
	}
	for _, h := range r.Held {
		// A held partial is left exactly as found, including a temporary
		// sidecar from an interrupted CP3 to CP5; resume or restart, after
		// the host's decision, removes it.
		name, _, _ := strings.Cut(h, ":")
		allowed[name+".xdccpart"] = true
		allowed[name+".xdccmeta"] = true
		allowed[name+".xdccmeta.tmp"] = true
	}
	for _, e := range ents {
		if !allowed[e.Name()] {
			r.fail("left behind after convergence: %q", e.Name())
		}
	}
}

// converge resumes t from its durable offset, or from zero for an orphan
// the host chose to restart, and publishes it.
func converge(s *store.Store, dir string, t transfer, orphan bool) error {
	req := t.request()
	if orphan {
		if err := s.Restart(req.Name); err != nil {
			return fmt.Errorf("restart: %w", err)
		}
	}
	w, acc, err := s.Begin(req, &store.Shared{})
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	data := t.data()
	if err := feed(w, data, acc.P, len(data)); err != nil {
		close(w.Jobs())
		<-w.Exited()
		return fmt.Errorf("resume from P=%d (D=%d): %w", acc.P, acc.D, err)
	}
	sum := sha256.Sum256(data)
	res := w.Do(store.Job{Kind: store.JobFinalize, SHA256: &sum, Conflict: t.conflict})
	close(w.Jobs())
	<-w.Exited()
	if res.Err != nil {
		return fmt.Errorf("finalize: %w", res.Err)
	}
	if res.Path != t.final {
		return fmt.Errorf("published as %q, want %q", res.Path, t.final)
	}
	got, err := os.ReadFile(filepath.Join(dir, t.final))
	if err != nil {
		return err
	}
	if !bytes.Equal(got, data) {
		return fmt.Errorf("published content differs at byte %d", firstDiff(got, data))
	}
	return nil
}

// parseCkpt splits "name.ckpt.T".
func parseCkpt(m string) (string, uint64, bool) {
	i := strings.LastIndex(m, ".ckpt.")
	if i <= 0 {
		return "", 0, false
	}
	d, err := strconv.ParseUint(m[i+len(".ckpt."):], 10, 64)
	if err != nil {
		return "", 0, false
	}
	_, known := byName(m[:i])
	return m[:i], d, known
}

func exists(dir, name string) bool {
	_, err := os.Lstat(filepath.Join(dir, name))
	return err == nil
}

// readPrefix reads the first n bytes of a file, or fewer if it is shorter.
func readPrefix(path string, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, n))
}

func firstDiff(a, b []byte) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

// listing is every name in dir with its length, links, mode and digest.
func listing(dir string) (map[string]entry, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]entry{}
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		info, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		en := entry{size: info.Size(), mode: info.Mode()}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			en.nlink = uint64(st.Nlink)
		}
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, err
			}
			en.sum = sha256.Sum256(b)
		}
		out[e.Name()] = en
	}
	return out, nil
}

func diff(a, b map[string]entry) string {
	var d []string
	for n, x := range a {
		if y, ok := b[n]; !ok {
			d = append(d, "-"+n)
		} else if x != y {
			d = append(d, "~"+n)
		}
	}
	for n := range b {
		if _, ok := a[n]; !ok {
			d = append(d, "+"+n)
		}
	}
	sort.Strings(d)
	return strings.Join(d, " ")
}
