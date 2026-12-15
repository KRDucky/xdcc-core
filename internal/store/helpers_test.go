// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"bytes"
	"crypto/sha256"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/policy"
)

type env struct {
	t   *testing.T
	dir string
	s   *Store
	fp  *failpoints
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, dir: t.TempDir()}
	e.reopen()
	return e
}

// reopen opens a new Store on the same directory: a restart.
func (e *env) reopen() {
	e.t.Helper()
	if e.s != nil {
		e.s.Close()
	}
	e.fp = &failpoints{}
	s, err := open(e.dir, Options{Now: func() time.Time { return time.Unix(1_800_000_000, 0) }}, e.fp)
	if err != nil {
		e.t.Fatal(err)
	}
	e.s = s
	e.t.Cleanup(func() { s.Close() })
}

func (e *env) arm(p Failpoint) { e.fp.arm(p) }

func safe(t *testing.T, n string) policy.SafeName {
	t.Helper()
	s, err := policy.SafeNameFromBytes([]byte(n))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (e *env) req(name string, size uint64) Request {
	return Request{Name: safe(e.t, name), Network: "net", Bot: "Bot", Pack: 5, WireName: []byte(name), Size: size, Overlap: 64}
}

func (e *env) begin(r Request) (*Worker, machine.Accounting, *Shared) {
	e.t.Helper()
	sh := &Shared{}
	w, acc, err := e.s.Begin(r, sh)
	if err != nil {
		e.t.Fatalf("begin: %v", err)
	}
	return w, acc, sh
}

func content(seed uint64, n int) []byte {
	r := rand.New(rand.NewPCG(seed, 1))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

// feed sends data[from:] in chunks of size step; it stops at the first error.
func feed(w *Worker, data []byte, from uint64, step int) error {
	for off := int(from); off < len(data); off += step {
		r := w.Do(Job{Kind: JobChunk, Data: data[off:min(off+step, len(data))]})
		if r.Err != nil {
			return r.Err
		}
	}
	return nil
}

// download runs a whole transfer through finalisation.
func (e *env) download(name string, data []byte, j Job) (Result, *Shared) {
	e.t.Helper()
	w, acc, sh := e.begin(e.req(name, uint64(len(data))))
	if err := feed(w, data, acc.P, 1000); err != nil {
		e.t.Fatalf("feed: %v", err)
	}
	j.Kind = JobFinalize
	r := w.Do(j)
	close(w.Jobs())
	<-w.Exited()
	return r, sh
}

// listing is the directory's names and content digests.
func (e *env) listing() map[string][32]byte {
	e.t.Helper()
	out := map[string][32]byte{}
	ents, err := os.ReadDir(e.dir)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, d := range ents {
		b, err := os.ReadFile(filepath.Join(e.dir, d.Name()))
		if err != nil {
			continue
		}
		out[d.Name()] = sha256.Sum256(b)
	}
	return out
}

func names(m map[string][32]byte) []string {
	var out []string
	for n := range m {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func (e *env) write(name string, b []byte) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.dir, name), b, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) read(name string) []byte {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.dir, name))
	if err != nil {
		e.t.Fatalf("read %s: %v", name, err)
	}
	return b
}

func (e *env) exists(name string) bool {
	_, err := os.Lstat(filepath.Join(e.dir, name))
	return err == nil
}

func (e *env) mustHold(r Request, want HeldReason) {
	e.t.Helper()
	_, _, err := e.s.Begin(r, &Shared{})
	if got := HeldOf(err); got != want {
		e.t.Fatalf("begin: held %v (err %v), want %v", got, err, want)
	}
}

func mustEqual(t *testing.T, got, want []byte) {
	t.Helper()
	if !bytes.Equal(got, want) {
		t.Fatalf("content differs: %d bytes, want %d", len(got), len(want))
	}
}

// noErr fails the test at once on a setup error, so a failed setup is never
// reported as the behaviour under test.
func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// statName is the identity of the file at name in the test directory.
func statName(t *testing.T, e *env, name string) fileInfo {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(e.dir, name), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	noErr(t, err)
	defer f.Close()
	info, err := fstat(f)
	noErr(t, err)
	return info
}

// skipIfIndistinguishable skips a test whose replacement file reused the
// original's inode on a filesystem that gives no birth time. Nothing can
// tell the two files apart there (store.go, identity), so recovery
// treating the replacement as the original is the documented limit, not
// the behaviour under test.
func skipIfIndistinguishable(t *testing.T, before, after fileInfo) {
	t.Helper()
	if before.dev == after.dev && before.ino == after.ino && before.birth == 0 && after.birth == 0 {
		t.Skip("the filesystem reused the inode and gives no birth time: the files are indistinguishable by design")
	}
}
