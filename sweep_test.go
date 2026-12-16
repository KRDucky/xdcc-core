// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
)

// A1, A4a, A4b, A4c and A14 (DEVELOPMENT_PLAN.md §4): seeded sweeps over
// sizes, profiles, faults and integrity levels.

// fastTimers makes faults that wait on a timer end quickly.
func fastTimers(c *Config) {
	c.Timeouts.Stall = 300 * time.Millisecond
	c.Timeouts.Connect = 300 * time.Millisecond
	c.Timeouts.Accept = 300 * time.Millisecond
	c.Timeouts.Offer = 2 * time.Second
}

func digestOf(c sim.Content) [32]byte {
	b := make([]byte, c.Size())
	c.ReadAt(b, 0)
	return sha256.Sum256(b)
}

// checkCompleted checks the structural guarantees of every Completed
// (ARCHITECTURE.md §7.5): the file is published under the reported name
// with exactly the offered length, and nothing of the transfer is left.
func checkCompleted(t *testing.T, dir string, o TerminalState, size uint64) []byte {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dir, o.Completed.Path))
	if err != nil {
		t.Fatalf("Completed, not published: %v", err)
	}
	if uint64(len(got)) != size || o.Completed.Size != size {
		t.Fatalf("Completed with %d bytes (reported %d), offered %d", len(got), o.Completed.Size, size)
	}
	for _, n := range listDir(t, dir) {
		if n != o.Completed.Path {
			t.Fatalf("Completed, but %q is left", n)
		}
	}
	return got
}

// A1: clean downloads. 1,000 runs, sizes 0 B to 256 MiB: log-uniform to
// 16 MiB, with 0, 1, and a few large files up to 256 MiB.
func TestCleanDownloads(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 1))
	sizes := []uint64{0, 1, 1023, 1024, 1025}
	switch {
	case acceptance():
		sizes = append(sizes, 64<<20, 128<<20, 256<<20)
	case !testing.Short():
		sizes = append(sizes, 64<<20)
	}
	for len(sizes) < runs(1000, 30) {
		sizes = append(sizes, uint64(1)<<rng.IntN(24)+rng.Uint64N(1<<rng.IntN(24)+1))
	}
	for i, size := range sizes {
		prof := profiles[i%2]
		t.Run(fmt.Sprintf("%d %v %d", i, prof, size), func(t *testing.T) {
			t.Parallel()
			content := sim.Seeded(uint64(1000+i), size)
			r := newRig(t, sim.BotConfig{Profile: prof, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}},
				func(c *Config) { c.Timeouts.Stall = time.Minute })
			o := wait(t, r.request(1), 5*time.Minute)
			if o.Kind != TerminalCompleted {
				t.Fatalf("%v %v", o.Kind, o.Err())
			}
			if got := checkCompleted(t, r.dir, o, size); sha256.Sum256(got) != digestOf(content) {
				t.Fatal("content differs")
			}
		})
	}
}

// sweepFaults are the faults A4a draws from: everything a sender can do to
// one transfer at M7.
var sweepFaults = []sim.FaultKind{
	sim.FaultResetAt, sim.FaultCloseAt, sim.FaultStallAt, sim.FaultExtraBytes, sim.FaultCorruptAt,
	sim.FaultRefuse, sim.FaultBlackHole, sim.FaultCloseBeforeFinalAck, sim.FaultRSTAfterLastByte,
	sim.FaultDuplicateOffer, sim.FaultChangedReOffer, sim.FaultNoNotice, sim.FaultNoticeAfterOffer,
	sim.FaultMisleadingCompleted, sim.FaultWrongMD5, sim.FaultIgnoreResume, sim.FaultAcceptWrongPosition,
	sim.FaultAcceptWrongPort, sim.FaultUnsolicitedAccept, sim.FaultNoFinalCTCP, sim.FaultLowercaseTag,
	sim.FaultThirdPartyOffer, sim.FaultSlow,
}

// A4a and A14: 10,000 fault-injected runs (200 with -short), with and
// without a trusted digest. No Completed may have the wrong length, be
// unpublished, or have accepted an overrun; with a digest, none may have
// the wrong content. Every failure names a specific ErrorKind.
func TestFaultSweep(t *testing.T) {
	rng := rand.New(rand.NewPCG(4, 4))
	for i := range runs(10000, 200) {
		size := 1 + rng.Uint64N(200_000)
		var faults []sim.Fault
		for range 1 + rng.IntN(2) {
			f := sim.Fault{Kind: sweepFaults[rng.IntN(len(sweepFaults))], Offset: rng.Uint64N(size),
				N: 1 + rng.Uint64N(4096), Attempt: rng.IntN(3), Text: "Mallory"}
			if f.Kind == sim.FaultSlow {
				f.Delay = time.Millisecond
			}
			faults = append(faults, f)
		}
		prof, digest := profiles[rng.IntN(2)], rng.IntN(2) == 0
		t.Run(fmt.Sprintf("%d %v %v", i, prof, faults[0].Kind), func(t *testing.T) {
			t.Parallel()
			content := sim.Seeded(uint64(5000+i), size)
			r := newRig(t, sim.BotConfig{Profile: prof, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
				Faults: faults}, fastTimers)
			want := digestOf(content)
			tr := r.request(1, func(p PackRequest) PackRequest {
				if digest {
					return p.WithExpectedSHA256(want)
				}
				return p
			})
			o := wait(t, tr, time.Minute)
			switch o.Kind {
			case TerminalCompleted:
				got := checkCompleted(t, r.dir, o, size)
				if digest && (sha256.Sum256(got) != want || o.Completed.Integrity != IntegritySHA256HostSupplied) {
					t.Fatalf("%v %v: Completed at %v with the wrong content", prof, faults, o.Completed.Integrity)
				}
			case TerminalFailed:
				if o.Failure.Kind == KindInternal {
					t.Fatalf("%v %v: failure without a specific kind: %v", prof, faults, o.Err())
				}
				if _, err := os.Stat(filepath.Join(r.dir, "file.bin")); err == nil {
					t.Fatalf("%v %v: Failed with the file published", prof, faults)
				}
			default:
				t.Fatalf("%v %v: %v", prof, faults, o.Kind)
			}
		})
	}
}

// A4b: same-length corruption or substitution with a trusted digest ends
// HashMismatch every time, never Completed; clean runs with the digest
// report Sha256HostSupplied.
func TestTrustedDigest(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 5))
	for i := range runs(1000, 30) {
		size := 1 + rng.Uint64N(200_000)
		off := rng.Uint64N(size)
		clean := i%10 == 9
		t.Run(fmt.Sprintf("%d", i), func(t *testing.T) {
			t.Parallel()
			content := sim.Seeded(uint64(7000+i), size)
			var faults []sim.Fault
			switch {
			case clean:
			case i%2 == 0:
				faults = []sim.Fault{{Kind: sim.FaultCorruptAt, Offset: off}}
			default:
				faults = []sim.Fault{{Kind: sim.FaultContentChanged, Content: sim.Seeded(uint64(9000+i), size)}}
			}
			r := newRig(t, sim.BotConfig{Profile: profiles[i%2], Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
				Faults: faults}, fastTimers)
			o := wait(t, r.request(1, func(p PackRequest) PackRequest { return p.WithExpectedSHA256(digestOf(content)) }), time.Minute)
			if clean {
				if o.Kind != TerminalCompleted || o.Completed.Integrity != IntegritySHA256HostSupplied {
					t.Fatalf("clean: %v %v %v", o.Kind, o.Completed.Integrity, o.Err())
				}
				checkCompleted(t, r.dir, o, size)
				return
			}
			if o.Kind != TerminalFailed || o.Failure.Kind != KindHashMismatch {
				t.Fatalf("%v: %v %v", faults[0].Kind, o.Kind, o.Err())
			}
		})
	}
}

// A4c: same-length corruption with no digest is expected to complete at
// SizeOnly. The test asserts the level, so the limit stays visible.
func TestSizeOnlyBoundary(t *testing.T) {
	rng := rand.New(rand.NewPCG(6, 6))
	for i := range runs(100, 10) {
		size := 1 + rng.Uint64N(200_000)
		off := rng.Uint64N(size)
		t.Run(fmt.Sprintf("%d", i), func(t *testing.T) {
			t.Parallel()
			content := sim.Seeded(uint64(8000+i), size)
			// iroffer-like sends an MD5 notice; spec-1994 has none, so only
			// it shows the bare boundary.
			r := newRig(t, sim.BotConfig{Profile: sim.Spec1994, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
				Faults: []sim.Fault{{Kind: sim.FaultCorruptAt, Offset: off}}}, fastTimers)
			o := wait(t, r.request(1), time.Minute)
			if o.Kind != TerminalCompleted || o.Completed.Integrity != IntegritySizeOnly {
				t.Fatalf("%v %v %v", o.Kind, o.Completed.Integrity, o.Err())
			}
			if got := checkCompleted(t, r.dir, o, size); sha256.Sum256(got) == digestOf(content) {
				t.Fatal("the corruption was not delivered")
			}
		})
	}
}
