// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/store"
	"golang.org/x/sys/unix"
)

// marker records that the workload has passed a point. In the VM it writes a
// dm-log-writes mark, so the log shows which calls had returned before each
// write. Every mark is a claim the checker holds the replayed state to:
//
//	pre.synced     keep.bin and d.bin are complete and durable
//	X.begun        Begin returned for X: its first sidecar is durable
//	X.ckpt.T       a checkpoint returned with D = T
//	X.published    finalisation returned Completed at X's final name
//	X.recovered    recovery after a crash reported X published and clean
//
// Other marks (b.closed, b.resumed, X.crashed, end) only label the log.
type marker func(label string) error

func ckptMark(name string, d uint64) string { return name + ".ckpt." + strconv.FormatUint(d, 10) }

// workload runs the transfers on dir, with marks between steps. It returns
// a stop function that ends the transfer it leaves running (c.bin); the
// command does not call it, so the process exits mid-transfer, as a crash
// would. Tests call it to release c.bin's lock.
func workload(dir string, mark marker) (stop func(), err error) {
	stop = func() {}
	// Files outside the store, synced with their directory entries.
	if err := writeSynced(dir, keepName, keepContent()); err != nil {
		return stop, err
	}
	if err := writeSynced(dir, conflictName, conflictContent()); err != nil {
		return stop, err
	}
	if err := mark("pre.synced"); err != nil {
		return stop, err
	}

	s, err := store.Open(dir, store.Options{})
	if err != nil {
		return stop, err
	}

	// c.bin: started first and never finished. Its last chunk is written
	// after the last checkpoint, so the log ends with data beyond D.
	c, _ := byName("c.bin")
	cw, cacc, err := begin(s, c, mark)
	if err != nil {
		return stop, err
	}
	stop = func() {
		close(cw.Jobs())
		<-cw.Exited()
	}
	cdata := c.data()
	if err := feed(cw, cdata, cacc.P, 200<<10); err != nil {
		return stop, fmt.Errorf("c.bin: %w", err)
	}
	if err := checkpoint(cw, c, machine.TriggerTimer, mark); err != nil {
		return stop, err
	}
	if err := feed(cw, cdata, 200<<10, 300<<10); err != nil {
		return stop, fmt.Errorf("c.bin: %w", err)
	}

	// a.bin: a whole transfer through the rename path, with a checkpoint
	// every 256 KiB, a verify, and a finalisation that records SHA-256.
	a, _ := byName("a.bin")
	if err := whole(s, a, 256<<10, mark); err != nil {
		return stop, err
	}

	// b.bin: half a transfer, the worker closed (its Failure checkpoint
	// records what was written), a restart with a new Store, a resume over
	// the overlap, and publication through the hard-link path (F2 linkat,
	// then F4), forced by failing RENAME_NOREPLACE with EINVAL.
	b, _ := byName("b.bin")
	bdata := b.data()
	bw, bacc, err := begin(s, b, mark)
	if err != nil {
		return stop, err
	}
	if err := feed(bw, bdata, bacc.P, 300<<10); err != nil {
		return stop, fmt.Errorf("b.bin: %w", err)
	}
	if err := checkpoint(bw, b, machine.TriggerByteThreshold, mark); err != nil {
		return stop, err
	}
	if err := feed(bw, bdata, 300<<10, 400<<10); err != nil {
		return stop, fmt.Errorf("b.bin: %w", err)
	}
	close(bw.Jobs())
	<-bw.Exited()
	if p, ok := s.Inspect(b.request().Name); ok && p.DurableOffset > 0 {
		// The exit checkpoint is a checkpoint like any other: claim it.
		if err := mark(ckptMark(b.name, p.DurableOffset)); err != nil {
			return stop, err
		}
	}
	if err := mark("b.closed"); err != nil {
		return stop, err
	}
	s2, err := store.Open(dir, store.Options{Failpoints: []store.Failpoint{
		{Step: store.StepF2Rename, Mode: store.FailBefore, Err: unix.EINVAL}}})
	if err != nil {
		return stop, err
	}
	defer s2.Close()
	bw, bacc, err = s2.Begin(b.request(), &store.Shared{})
	if err != nil {
		return stop, fmt.Errorf("b.bin resume: %w", err)
	}
	if err := mark("b.resumed"); err != nil {
		return stop, err
	}
	if err := feed(bw, bdata, bacc.P, len(bdata)); err != nil {
		return stop, fmt.Errorf("b.bin: %w", err)
	}
	if err := finalize(bw, b, mark); err != nil {
		return stop, err
	}

	// d.bin: its name is taken by another file, so finalisation records
	// one intent for d.bin, finds the conflict, and records and publishes
	// a second one for "d (1).bin".
	d, _ := byName("d.bin")
	if err := whole(s, d, 128<<10, mark); err != nil {
		return stop, err
	}

	// e.bin and f.bin: the process is killed during publication, and a new
	// Store's recovery finishes it, so recovery's own writes are in the log
	// too. e.bin dies after the rename, before F3 (recovery row 2); f.bin
	// after the hard link, before F4 removes the partial name (row 3).
	if err := crashThenRecover(dir, "e.bin", []store.Failpoint{
		{Step: store.StepF3, Mode: store.FailCrash, Times: 1}}, mark); err != nil {
		return stop, err
	}
	if err := crashThenRecover(dir, "f.bin", []store.Failpoint{
		{Step: store.StepF2Rename, Mode: store.FailBefore, Err: unix.EINVAL},
		{Step: store.StepF4Unlink, Mode: store.FailCrash, Times: 1}}, mark); err != nil {
		return stop, err
	}

	// c.bin again: more data, no checkpoint.
	if err := feed(cw, cdata, 300<<10, 400<<10); err != nil {
		return stop, fmt.Errorf("c.bin: %w", err)
	}
	return stop, mark("end")
}

// crashThenRecover runs a whole transfer on a Store with fps armed, which
// must stop it as a killed process during finalisation, then opens a new
// Store and recovers. It marks X.crashed, and X.recovered once recovery
// reports the file published with nothing left to clean.
func crashThenRecover(dir, name string, fps []store.Failpoint, mark marker) error {
	t, _ := byName(name)
	s, err := store.Open(dir, store.Options{Failpoints: fps})
	if err != nil {
		return err
	}
	data := t.data()
	w, acc, err := begin(s, t, mark)
	if err != nil {
		s.Close()
		return err
	}
	ferr := feed(w, data, acc.P, len(data))
	if ferr == nil {
		ferr = checkpoint(w, t, machine.TriggerByteThreshold, mark)
	}
	var r store.Result
	if ferr == nil {
		sum := sha256.Sum256(data)
		r = w.Do(store.Job{Kind: store.JobFinalize, SHA256: &sum})
	}
	close(w.Jobs())
	ex := <-w.Exited()
	s.Close()
	if ferr != nil {
		return fmt.Errorf("%s: %w", name, ferr)
	}
	if !ex.Crashed {
		return fmt.Errorf("%s: finalisation did not stop at the failpoint (%v)", name, r.Err)
	}
	if err := mark(name + ".crashed"); err != nil {
		return err
	}
	rs, err := store.Open(dir, store.Options{})
	if err != nil {
		return err
	}
	defer rs.Close()
	for _, e := range rs.Recover().Entries {
		if e.Name != name {
			continue
		}
		if !e.Published || e.CleanupPending || e.Held != store.HeldNone || e.Err != nil {
			return fmt.Errorf("%s: recovery after the crash: %+v", name, e)
		}
		return mark(name + ".recovered")
	}
	return fmt.Errorf("%s: recovery after the crash found nothing to do", name)
}

func begin(s *store.Store, t transfer, mark marker) (*store.Worker, machine.Accounting, error) {
	w, acc, err := s.Begin(t.request(), &store.Shared{})
	if err != nil {
		return nil, acc, fmt.Errorf("%s begin: %w", t.name, err)
	}
	return w, acc, mark(t.name + ".begun")
}

// whole runs t from Begin to Completed, checkpointing every ckptEvery bytes.
func whole(s *store.Store, t transfer, ckptEvery int, mark marker) error {
	data := t.data()
	w, acc, err := begin(s, t, mark)
	if err != nil {
		return err
	}
	for off := int(acc.P); off < len(data); off += ckptEvery {
		if err := feed(w, data, uint64(off), min(off+ckptEvery, len(data))); err != nil {
			close(w.Jobs())
			<-w.Exited()
			return fmt.Errorf("%s: %w", t.name, err)
		}
		if err := checkpoint(w, t, machine.TriggerByteThreshold, mark); err != nil {
			close(w.Jobs())
			<-w.Exited()
			return err
		}
	}
	if r := w.Do(store.Job{Kind: store.JobVerify}); r.Err != nil {
		close(w.Jobs())
		<-w.Exited()
		return fmt.Errorf("%s verify: %w", t.name, r.Err)
	}
	return finalize(w, t, mark)
}

// feed sends data[from:to] in chunks.
func feed(w *store.Worker, data []byte, from uint64, to int) error {
	for off := int(from); off < to; off += chunkSize {
		if r := w.Do(store.Job{Kind: store.JobChunk, Data: data[off:min(off+chunkSize, to)]}); r.Err != nil {
			return r.Err
		}
	}
	return nil
}

func checkpoint(w *store.Worker, t transfer, trig machine.Trigger, mark marker) error {
	r := w.Do(store.Job{Kind: store.JobCheckpoint, Trigger: trig})
	if r.Err != nil {
		return fmt.Errorf("%s checkpoint: %w", t.name, r.Err)
	}
	if r.Recorded {
		return mark(ckptMark(t.name, r.Durable))
	}
	return nil
}

// finalize runs F0 to F6 and closes the worker.
func finalize(w *store.Worker, t transfer, mark marker) error {
	sum := sha256.Sum256(t.data())
	r := w.Do(store.Job{Kind: store.JobFinalize, SHA256: &sum, Conflict: t.conflict})
	close(w.Jobs())
	<-w.Exited()
	if r.Err != nil {
		return fmt.Errorf("%s finalize: %w", t.name, r.Err)
	}
	if r.Path != t.final {
		return fmt.Errorf("%s published as %q, want %q", t.name, r.Path, t.final)
	}
	return mark(t.name + ".published")
}

// writeSynced creates name exclusively, writes data, and syncs the file and
// the directory.
func writeSynced(dir, name string, data []byte) error {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
