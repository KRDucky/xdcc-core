// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KRDucky/xdcc-core/policy"
)

// These tests run the workload and the checker on an ordinary directory, with
// no device mapper and no power loss. They show the checker passes the state
// the workload leaves and catches each kind of broken state; the L3 runs
// themselves need root and a VM (README.md).

func run(t *testing.T) (string, map[string]bool) {
	t.Helper()
	dir := t.TempDir()
	passed := map[string]bool{}
	stop, err := workload(dir, func(m string) error { passed[m] = true; return nil })
	stop()
	if err != nil {
		t.Fatal(err)
	}
	return dir, passed
}

func mustPass(t *testing.T, r *report) {
	t.Helper()
	if !r.OK {
		t.Fatalf("violations: %q", r.Violations)
	}
}

func mustFail(t *testing.T, r *report, want string) {
	t.Helper()
	for _, v := range r.Violations {
		if strings.Contains(v, want) {
			return
		}
	}
	t.Fatalf("no violation containing %q in %q", want, r.Violations)
}

func TestNamesAreSafe(t *testing.T) {
	for _, tr := range transfers {
		for _, n := range []string{tr.name, tr.final} {
			if _, err := policy.SafeNameFromBytes([]byte(n)); err != nil {
				t.Errorf("%q: %v", n, err)
			}
		}
	}
}

func TestWorkloadMarks(t *testing.T) {
	t.Parallel()
	_, passed := run(t)
	for _, m := range []string{"pre.synced", "a.bin.begun", "a.bin.published", "b.bin.begun", "b.closed", "b.resumed",
		"b.bin.published", "c.bin.begun", "d.bin.begun", "d.bin.published", "e.bin.crashed", "e.bin.recovered",
		"f.bin.crashed", "f.bin.recovered", "end"} {
		if !passed[m] {
			t.Errorf("mark %s missing", m)
		}
	}
	n := 0
	for m := range passed {
		if _, _, ok := parseCkpt(m); ok {
			n++
		}
	}
	if n < 6 {
		t.Errorf("%d checkpoint marks, want at least 6: %v", n, passed)
	}
}

func TestVerifyFinalState(t *testing.T) {
	t.Parallel()
	dir, passed := run(t)
	r := verify(dir, passed)
	mustPass(t, r)
	if len(r.Converged) != 1 || r.Converged[0] != "c.bin" {
		t.Fatalf("converged %v, want c.bin only", r.Converged)
	}
	// Converged and recovered: a second check finds nothing to do.
	mustPass(t, verify(dir, passed))
}

func TestVerifyEmpty(t *testing.T) {
	mustPass(t, verify(t.TempDir(), map[string]bool{}))
}

func TestVerifyCatches(t *testing.T) {
	t.Parallel()
	t.Run("bad byte below D", func(t *testing.T) {
		t.Parallel()
		dir, passed := run(t)
		p := filepath.Join(dir, "c.bin.xdccpart")
		f, err := os.OpenFile(p, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteAt([]byte{0}, 1000)
		f.Close()
		mustFail(t, verify(dir, passed), "exceeds valid data")
	})
	t.Run("partial shorter than D", func(t *testing.T) {
		t.Parallel()
		dir, passed := run(t)
		os.Truncate(filepath.Join(dir, "c.bin.xdccpart"), 1000)
		mustFail(t, verify(dir, passed), "exceeds the partial's length")
	})
	t.Run("torn published file", func(t *testing.T) {
		t.Parallel()
		dir, passed := run(t)
		os.Truncate(filepath.Join(dir, "a.bin"), 4096)
		mustFail(t, verify(dir, passed), "is not the expected file")
	})
	t.Run("published file lost", func(t *testing.T) {
		t.Parallel()
		dir, passed := run(t)
		os.Remove(filepath.Join(dir, "a.bin"))
		mustFail(t, verify(dir, passed), "published before the point")
	})
	t.Run("checkpoint not durable", func(t *testing.T) {
		t.Parallel()
		dir, passed := run(t)
		passed["c.bin.ckpt.999999"] = true
		mustFail(t, verify(dir, passed), "mark c.bin.ckpt.999999 passed")
	})
	t.Run("sidecar lost after begin", func(t *testing.T) {
		t.Parallel()
		dir, passed := run(t)
		os.Remove(filepath.Join(dir, "c.bin.xdccmeta"))
		mustFail(t, verify(dir, passed), "neither published nor resumable")
	})
	t.Run("outside file changed", func(t *testing.T) {
		t.Parallel()
		dir, passed := run(t)
		os.WriteFile(filepath.Join(dir, keepName), []byte("x"), 0o644)
		mustFail(t, verify(dir, passed), "keep.bin: changed")
	})
	t.Run("leftover", func(t *testing.T) {
		t.Parallel()
		dir, passed := run(t)
		os.WriteFile(filepath.Join(dir, "a.bin.xdccmeta.tmp"), []byte("x"), 0o600)
		mustFail(t, verify(dir, passed), "left behind")
	})
}
