// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/internal/store"
	"github.com/KRDucky/xdcc-core/link"
)

// M7 acceptance tests (DEVELOPMENT_PLAN.md §4). The plan's counts run with
// XDCC_ACCEPTANCE=1 (docs/M7_REPORT.md records such a run); a plain
// go test runs a tenth of them, and -short fewer still.

// acceptance reports whether the plan's full counts were asked for.
func acceptance() bool { return os.Getenv("XDCC_ACCEPTANCE") == "1" }

func runs(full, short int) int {
	switch {
	case acceptance():
		return full
	case testing.Short():
		return short
	}
	return max(short, full/10)
}

var profiles = []sim.Profile{sim.Spec1994, sim.IrofferLike}

// A2: seeded disconnects at random offsets, by reset and by early close, on
// both profiles; after resume the file is byte-identical.
func TestResumeAtSeededOffsets(t *testing.T) {
	n := runs(1000, 40)
	rng := rand.New(rand.NewPCG(2, 7))
	const size = 256 << 10
	content := sim.Seeded(60, size)
	kinds := []sim.FaultKind{sim.FaultResetAt, sim.FaultCloseAt}
	for i := range n {
		off := 1 + rng.Uint64N(size-1)
		kind, prof := kinds[i%2], profiles[(i/2)%2]
		t.Run(fmt.Sprintf("%d %v %v at %d", i, prof, kind, off), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, sim.BotConfig{Profile: prof, Packs: []sim.Pack{{Number: 1, Name: "r.bin", Content: content}},
				Faults: []sim.Fault{{Kind: kind, Offset: off, Attempt: 1}}},
				// spec-1994 never answers RESUME: the attempt after the
				// missed ACCEPT starts from zero.
				func(c *Config) { c.Timeouts.Accept = 500 * time.Millisecond })
			o := r.mustComplete(r.request(1), content)
			if o.Completed.Attempts < 2 {
				t.Fatalf("one attempt despite the fault at %d", off)
			}
		})
	}
}

// A9: changed content on resume. Inside the overlap: ResumeMismatch and the
// partial unchanged. Outside, with a trusted digest: HashMismatch. Outside,
// with none: Completed at SizeOnly, which is the documented limit.
func TestChangedContentOnResume(t *testing.T) {
	original := sim.Seeded(61, 400_000)
	buf := make([]byte, original.Size())
	original.ReadAt(buf, 0)
	sum := sha256.Sum256(buf)
	changedAt := func(off int) sim.Content {
		b := append([]byte(nil), buf...)
		b[off] ^= 0x5a
		return sim.Bytes(b)
	}
	noRetry := func(c *Config) { c.NoRetry = true }

	t.Run("inside the overlap", func(t *testing.T) {
		r, _ := resumeRigWith(t, original, 100_000,
			[]sim.Fault{{Kind: sim.FaultContentChanged, Content: changedAt(80_000), Attempt: 2}}, noRetry)
		before := readPartial(t, r)
		o := wait(t, r.request(1), 10*time.Second)
		if o.Kind != TerminalFailed || o.Failure.Kind != KindResumeMismatch {
			t.Fatalf("%v %v", o.Kind, o.Err())
		}
		if after := readPartial(t, r); string(after) != string(before) {
			t.Fatal("partial changed")
		}
	})
	t.Run("outside the overlap with a digest", func(t *testing.T) {
		r, _ := resumeRigWith(t, original, 100_000,
			[]sim.Fault{{Kind: sim.FaultContentChanged, Content: changedAt(300_000), Attempt: 2}}, noRetry)
		o := wait(t, r.request(1, func(p PackRequest) PackRequest { return p.WithExpectedSHA256(sum) }), 10*time.Second)
		if o.Kind != TerminalFailed || o.Failure.Kind != KindHashMismatch {
			t.Fatalf("%v %v", o.Kind, o.Err())
		}
		if _, err := os.Stat(filepath.Join(r.dir, "file.bin")); err == nil {
			t.Fatal("published despite the mismatch")
		}
	})
	t.Run("outside the overlap without a digest", func(t *testing.T) {
		changed := changedAt(300_000)
		r, _ := resumeRigWith(t, original, 100_000,
			[]sim.Fault{{Kind: sim.FaultContentChanged, Content: changed, Attempt: 2}}, noRetry)
		o := r.mustComplete(r.request(1), changed)
		if o.Completed.Integrity != IntegritySizeOnly {
			t.Fatalf("integrity %v", o.Completed.Integrity)
		}
	})
}

func readPartial(t *testing.T, r *rig) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, "file.bin.xdccpart"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// M7 required tests: wrong ACCEPT position or port, missing ACCEPT, and an
// ACCEPT naming file.ext as mIRC does.
func TestAcceptFaults(t *testing.T) {
	cases := []struct {
		name  string
		fault sim.Fault
		want  ErrorKind // KindInternal: Completed
	}{
		{"wrong position", sim.Fault{Kind: sim.FaultAcceptWrongPosition, Attempt: 2}, KindAcceptMismatch},
		{"wrong port", sim.Fault{Kind: sim.FaultAcceptWrongPort, Attempt: 2}, KindAcceptMismatch},
		{"missing", sim.Fault{Kind: sim.FaultIgnoreResume, Attempt: 2}, KindAcceptTimeout},
		{"file.ext", sim.Fault{Kind: sim.FaultAcceptName, Text: "file.ext", Attempt: 2}, KindInternal},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, content := resumeRigWith(t, sim.Seeded(62, 400_000), 100_000, []sim.Fault{c.fault}, func(cf *Config) {
				cf.NoRetry = true
				cf.Timeouts.Accept = 300 * time.Millisecond
			})
			tr := r.request(1)
			if c.want == KindInternal {
				r.mustComplete(tr, content)
				return
			}
			o := wait(t, tr, 10*time.Second)
			if o.Kind != TerminalFailed || o.Failure.Kind != c.want {
				t.Fatalf("%v %v", o.Kind, o.Err())
			}
			if p, _ := r.c.Partials(context.Background()); len(p) != 1 || p[0].Length == 0 {
				t.Fatalf("partial lost: %+v", p)
			}
		})
	}
}

// M7 required tests: a partial smaller than the overlap, one as long as the
// file (all data, not finalised), and one longer than the offered size.
func TestPartialSizes(t *testing.T) {
	t.Run("smaller than the overlap", func(t *testing.T) {
		r, content := resumeRigWith(t, sim.Seeded(63, 400_000), 1000, nil)
		tr := r.request(1)
		items := collect(tr)
		r.mustComplete(tr, content)
		// The overlap covers the whole partial, so P is 0: no RESUME, and
		// the first 1,000 bytes are compared, not rewritten (§7.6).
		if resumed(<-items) {
			t.Fatal("sent RESUME at 0")
		}
	})
	t.Run("as long as the file", func(t *testing.T) {
		// Cancel while F0 runs: every byte is durable, nothing published.
		content := sim.Seeded(64, 300_000)
		release, entered := make(chan struct{}), make(chan struct{})
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}},
			withFailpoints(store.Failpoint{Step: store.StepF0, Mode: store.FailBlock, Times: 1, Release: release, Entered: entered}))
		first := r.request(1)
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("F0 not reached")
		}
		first.Cancel()
		close(release)
		if o := wait(t, first, 10*time.Second); o.Kind != TerminalCancelled {
			t.Fatalf("%v %v", o.Kind, o.Err())
		}
		p, _ := r.c.Partials(context.Background())
		if len(p) != 1 || p[0].Length != content.Size() {
			t.Fatalf("%+v", p)
		}
		r.botEnded(1)
		r.mustComplete(r.request(1), content)
	})
	t.Run("longer than the offered size", func(t *testing.T) {
		r, _ := resumeRig(t)
		f, err := os.OpenFile(filepath.Join(r.dir, "file.bin.xdccpart"), os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.Write(make([]byte, 400_000))
		f.Close()
		o := wait(t, r.request(1), 10*time.Second)
		if o.Kind != TerminalFailed || o.Failure.Kind != KindHeld {
			t.Fatalf("%v %v", o.Kind, o.Err())
		}
		if p, _ := r.c.Partials(context.Background()); len(p) != 1 || p[0].Held != HeldLongerThanSize {
			t.Fatalf("%+v", p)
		}
	})
}

// A5: existing target content is never changed.
func TestNoOverwrite(t *testing.T) {
	content := sim.Seeded(65, 200_000)
	existing := []byte("the host's own file")
	for _, policy := range []ConflictPolicy{ConflictFail, ConflictRename} {
		t.Run(policy.String(), func(t *testing.T) {
			r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}})
			if err := os.WriteFile(filepath.Join(r.dir, "file.bin"), existing, 0o644); err != nil {
				t.Fatal(err)
			}
			o := wait(t, r.request(1, func(p PackRequest) PackRequest { return p.WithConflictPolicy(policy) }), 10*time.Second)
			switch policy {
			case ConflictFail:
				if o.Kind != TerminalFailed || o.Failure.Kind != KindFinalExists {
					t.Fatalf("%v %v", o.Kind, o.Err())
				}
			default:
				if o.Kind != TerminalCompleted || o.Completed.Path == "file.bin" {
					t.Fatalf("%v %+v", o.Kind, o.Completed)
				}
			}
			if b, _ := os.ReadFile(filepath.Join(r.dir, "file.bin")); string(b) != string(existing) {
				t.Fatal("existing file changed")
			}
		})
	}
}

// A6: names that try to leave the download directory are written inside it,
// and nothing appears outside.
func TestContainment(t *testing.T) {
	names := []string{"../escape.bin", "../../escape.bin", "/etc/escape.bin", "sub/dir/escape.bin", `..\escape.bin`, ".hidden", "..", "COM1"}
	for i, name := range names {
		t.Run(fmt.Sprintf("%d", i), func(t *testing.T) {
			content := sim.Seeded(uint64(70+i), 50_000)
			r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: name, Content: content}}})
			parent := filepath.Dir(r.dir)
			before := listDir(t, parent)
			o := wait(t, r.request(1), 10*time.Second)
			if after := listDir(t, parent); len(after) != len(before) {
				t.Fatalf("%q: files appeared outside the directory", name)
			}
			if o.Kind == TerminalCompleted {
				if filepath.Dir(filepath.Join(r.dir, o.Completed.Path)) != r.dir {
					t.Fatalf("%q published as %q", name, o.Completed.Path)
				}
			} else if o.Failure.Kind != KindPolicyRefused {
				t.Fatalf("%q: %v", name, o.Err())
			}
		})
	}
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// countingDial counts connection attempts, the listener-side measure of A7
// and A8.
func countingDial(n *atomic.Int32) rigOpt {
	return func(c *Config) {
		c.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			n.Add(1)
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		}
	}
}

// A7: offers to every class of SECURITY.md §4 destination are refused under
// the default policy, with no connection attempt.
func TestSSRFDestinations(t *testing.T) {
	dests := []string{
		"2130706433 5000",       // 127.0.0.1
		"167772161 5000",        // 10.0.0.1
		"2886729729 5000",       // 172.16.0.1
		"3232235521 5000",       // 192.168.0.1
		"1681915905 5000",       // 100.64.0.1
		"2851995905 5000",       // 169.254.0.1
		"2852039166 5000",       // 169.254.169.254, metadata
		"1684300900 5000",       // 100.100.100.200, metadata
		"0 5000",                // 0.0.0.0
		"3758096385 5000",       // 224.0.0.1
		"4294967295 5000",       // broadcast
		"3221225985 5000",       // 192.0.2.1
		"134744072 80",          // 8.8.8.8, low port
		"134744072 0",           // port 0
		"::1 5000",              // IPv6 loopback
		"fe80::1 5000",          // link-local
		"fd00:ec2::254 5000",    // AWS metadata
		"::ffff:127.0.0.1 5000", // mapped loopback
		"2002:7f00:1:: 5000",    // 6to4 of loopback
		"64:ff9b::7f00:1 5000",  // NAT64 of loopback
		"2001:db8::1 5000",      // documentation
		"ff02::1 5000",          // multicast
	}
	for _, d := range dests {
		t.Run(d, func(t *testing.T) {
			t.Parallel()
			var dials atomic.Int32
			r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike,
				Faults: []sim.Fault{{Kind: sim.FaultOfferText, Text: "DCC SEND file.bin " + d + " 300000"}}},
				countingDial(&dials), func(c *Config) {
					c.Security.Net = nil // the default policy
					c.NoRetry = true
					c.Timeouts.Offer = time.Second
				})
			o := wait(t, r.request(1), 10*time.Second)
			// Address 0 and port 0 do not parse as an offer at all, so
			// they end as no offer: refused just the same.
			want := KindPolicyRefused
			if d == "0 5000" || d == "134744072 0" {
				want = KindOfferTimeout
			}
			refused := o.Kind == TerminalFailed && o.Failure.Kind == want
			if !refused || dials.Load() != 0 {
				t.Fatalf("%v %v, %d dials", o.Kind, o.Err(), dials.Load())
			}
		})
	}
}

// A8: offers and ACCEPTs nobody asked for cause no connection or file.
func TestUnsolicited(t *testing.T) {
	content := sim.Seeded(66, 200_000)
	for _, f := range []sim.Fault{
		{Kind: sim.FaultThirdPartyOffer, Text: "Mallory"},
		{Kind: sim.FaultUnsolicitedAccept},
	} {
		t.Run(f.Kind.String(), func(t *testing.T) {
			var dials atomic.Int32
			r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
				Faults: []sim.Fault{f}}, countingDial(&dials))
			r.mustComplete(r.request(1), content)
			if dials.Load() != 1 {
				t.Fatalf("%d connections, want only the bot's", dials.Load())
			}
			if l := r.listing(); len(l) != 1 {
				t.Fatalf("files: %v", l)
			}
		})
	}
}

// A13: the same seeded scenario gives the same outcome every time.
func TestDeterminism(t *testing.T) {
	n := runs(100, 10)
	content := sim.Seeded(67, 128<<10)
	for i := range n {
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "d.bin", Content: content}},
			Faults: []sim.Fault{{Kind: sim.FaultResetAt, Offset: 77_777, Attempt: 1}, {Kind: sim.FaultCorruptAt, Offset: 99_999, Attempt: 2}}})
		o := wait(t, r.request(1), 10*time.Second)
		if o.Kind != TerminalCompleted || o.Completed.Integrity != IntegritySizeOnly || o.Completed.Attempts != 2 {
			t.Fatalf("run %d: %v %+v", i, o.Kind, o.Completed)
		}
	}
}

// A16: every row of the ARCHITECTURE.md §7.6 edge-case table, end to end,
// with Z = 1000 and O = 64 as in research/accounting_check.py.
func TestAccountingEdgeTable(t *testing.T) {
	const z = 1000
	content := sim.Seeded(90, z)
	buf := make([]byte, z)
	content.ReadAt(buf, 0)
	on, off := ResumeAuto(64), ResumeAuto(0)

	// stalled leaves a partial of l bytes, all durable (L = D).
	stalled := func(t *testing.T, l uint64, opts ...rigOpt) *rig {
		r, _ := resumeRigWith(t, content, l, nil, opts...)
		if p, _ := r.c.Partials(context.Background()); len(p) != 1 || p[0].Length != l || p[0].DurableOffset != l {
			t.Fatalf("setup: %+v", p)
		}
		return r
	}
	// complete leaves every byte durable and nothing published, by
	// cancelling during F0 (L = D = Z).
	complete := func(t *testing.T, opts ...rigOpt) *rig {
		release, entered := make(chan struct{}), make(chan struct{})
		opts = append(opts, withFailpoints(store.Failpoint{Step: store.StepF0, Mode: store.FailBlock, Times: 1, Release: release, Entered: entered}))
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}}, opts...)
		first := r.request(1)
		<-entered
		first.Cancel()
		close(release)
		wait(t, first, 10*time.Second)
		<-first.taskDone
		if p, _ := r.c.Partials(context.Background()); len(p) != 1 || p[0].Length != z || p[0].DurableOffset != z {
			t.Fatalf("setup: %+v", p)
		}
		r.botEnded(1)
		return r
	}
	rows := []struct {
		name         string
		setup        func(t *testing.T, opts ...rigOpt) *rig
		policy       ResumePolicy
		p            uint64 // RESUME position; ^0 for none
		vt, w        uint64
		noConnection bool
	}{
		{"fresh", func(t *testing.T, o ...rigOpt) *rig {
			return newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}}, o...)
		}, on, ^uint64(0), 0, 1000, false},
		{"normal resume", func(t *testing.T, o ...rigOpt) *rig { return stalled(t, 400, o...) }, on, 336, 64, 600, false},
		{"untrusted tail", func(t *testing.T, o ...rigOpt) *rig {
			r := stalled(t, 400, o...)
			f, err := os.OpenFile(filepath.Join(r.dir, "file.bin.xdccpart"), os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			f.Write(make([]byte, 100)) // 100 bytes past D, never synced as valid
			f.Close()
			return r
		}, on, 336, 64, 600, false},
		{"smaller than the overlap", func(t *testing.T, o ...rigOpt) *rig { return stalled(t, 40, o...) }, on, ^uint64(0), 40, 960, false},
		{"equal to the overlap", func(t *testing.T, o ...rigOpt) *rig { return stalled(t, 64, o...) }, on, ^uint64(0), 64, 936, false},
		{"complete, overlap on", complete, on, 936, 64, 0, false},
		{"complete, overlap off", complete, off, ^uint64(0), 0, 0, true},
		{"overlap off", func(t *testing.T, o ...rigOpt) *rig { return stalled(t, 400, o...) }, off, 400, 0, 600, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var dials atomic.Int32
			r := row.setup(t, countingDial(&dials))
			before := dials.Load()
			tr := r.request(1, func(p PackRequest) PackRequest { return p.WithResumePolicy(row.policy) })
			items := collect(tr)
			r.mustComplete(tr, content)
			var resumeAt []uint64
			for _, it := range <-items {
				if it.Event.Kind == EventResumeRequested {
					resumeAt = append(resumeAt, it.Event.Position)
				}
			}
			switch {
			case row.p == ^uint64(0) && len(resumeAt) != 0:
				t.Fatalf("RESUME at %v, want none", resumeAt)
			case row.p != ^uint64(0) && (len(resumeAt) != 1 || resumeAt[0] != row.p):
				t.Fatalf("RESUME at %v, want %d", resumeAt, row.p)
			}
			if pr := tr.Status().Progress; pr.OverlapVerified != row.vt || pr.NewBytes != row.w {
				t.Fatalf("V %d W %d, want %d %d", pr.OverlapVerified, pr.NewBytes, row.vt, row.w)
			}
			if row.noConnection && dials.Load() != before {
				t.Fatal("connected with nothing to fetch")
			}
		})
	}
	t.Run("zero-length file", func(t *testing.T) {
		t.Parallel()
		empty := sim.Seeded(91, 0)
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: empty}}})
		tr := r.request(1)
		r.mustComplete(tr, empty)
		if pr := tr.Status().Progress; pr.NewBytes != 0 || pr.OverlapVerified != 0 {
			t.Fatalf("%+v", pr)
		}
	})
}

// M7's named risk, retry loops: a 1994 sender (no RESUME) that resets at
// the same offset every time must exhaust the retry budget. Each attempt
// restarts from zero and moves bytes, but reaches no new ground.
func TestNoRetryLoopWithoutResume(t *testing.T) {
	content := sim.Seeded(92, 150_000)
	r := newRig(t, sim.BotConfig{Profile: sim.Spec1994, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults: []sim.Fault{{Kind: sim.FaultResetAt, Offset: 100_000}}}, fastTimers) // past the 64 KiB overlap
	tr := r.request(1)
	items := collect(tr)
	o := wait(t, tr, 30*time.Second)
	if o.Kind != TerminalFailed {
		t.Fatalf("%v %v", o.Kind, o.Err())
	}
	// The first attempt reaches new ground; after it, MaxAttempts failures.
	if n := tr.Status().Attempt; n > r.cfg.Retry.MaxAttempts+1 {
		t.Fatalf("%d attempts, budget %d", n, r.cfg.Retry.MaxAttempts)
	}
	// One RESUME at most: after the missed ACCEPT, later attempts restart.
	if n := count(<-items, EventResumeRequested); n > 1 {
		t.Fatalf("%d RESUMEs", n)
	}
}

// A11: the hostile inputs available at M7 cause no panic, and the client
// keeps working: a 1 MB line, an offer flood from the bot and from others,
// malformed CTCP and DCC, NULs and binary noise, mid-transfer.
func TestHostileServer(t *testing.T) {
	content := sim.Seeded(93, 2<<20)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content},
		{Number: 2, Name: "second.bin", Content: sim.Seeded(94, 1000)}},
		Faults: []sim.Fault{{Kind: sim.FaultSlow, N: 64 << 10, Delay: 5 * time.Millisecond, Attempt: 1}}})
	tr := r.request(1)
	waitState(t, tr, StateReceiving)
	var hostile [][]byte
	// A 1 MB line never reaches the engine: the host's framer must refuse
	// it, and NewInboundLine does. The longest line it accepts is sent.
	if _, err := link.NewInboundLine(make([]byte, 1<<20)); err == nil {
		t.Fatal("a 1 MB inbound line was accepted")
	}
	longest := append([]byte(":Bot!x@y PRIVMSG me :"), bytes.Repeat([]byte{'x'}, link.MaxInboundLineLen-21)...)
	hostile = append(hostile, append(longest, "\r\n"...))
	for i := range 500 {
		hostile = append(hostile, fmt.Appendf(nil, ":Bot!x@y PRIVMSG me :\x01DCC SEND file.bin 2130706433 %d 2097152\x01\r\n", 1024+i))
		hostile = append(hostile, fmt.Appendf(nil, ":Evil%d!x@y PRIVMSG me :\x01DCC SEND file.bin 2130706433 %d 2097152\x01\r\n", i, 2048+i))
	}
	for _, s := range []string{
		":Bot!x@y PRIVMSG me :\x01DCC SEND\x01\r\n",
		":Bot!x@y PRIVMSG me :\x01DCC ACCEPT file.bin 0 999999999999999999999\x01\r\n",
		":Bot!x@y PRIVMSG me :\x01DCC RESUME \"a b\" 1 2\x01\r\n",
		":Bot!x@y PRIVMSG me :\x01\x01\x01\r\n",
		":Bot!x@y NOTICE me :** Transfer Completed (2097152 bytes)\r\n",
		":!@ PRIVMSG\r\n", ":\r\n", "\r\n", "PING\r\n", ":Bot PRIVMSG me :\x00\x00\x00\r\n",
		":Bot!x@y PRIVMSG me :\x01DCC SEND ../../etc/passwd 2130706433 1 1\x01\r\n",
		string([]byte{0xff, 0xfe, 0x80, 0x0a}),
	} {
		hostile = append(hostile, []byte(s))
	}
	for _, h := range hostile {
		r.srv.InjectRaw("me", h)
	}
	o := wait(t, tr, 30*time.Second)
	switch o.Kind {
	case TerminalCompleted:
		if got := checkCompleted(t, r.dir, o, content.Size()); sha256.Sum256(got) != digestOf(content) {
			t.Fatal("content differs")
		}
	case TerminalFailed:
		if o.Failure.Kind == KindInternal {
			t.Fatalf("unspecific failure: %v", o.Err())
		}
	default:
		t.Fatal(o.Kind)
	}
	// Still usable afterwards, once the injected offers, some of which may
	// still be in flight on a slow machine, can no longer reach the new
	// transfer.
	r.drained("hostile-done")
	r.mustComplete(r.request(2), sim.Seeded(94, 1000))
}

// A10 for the states M7 adds to OT-9 (TestCancelInEachState): queued,
// resume requested, overlap verification, awaiting decision and retry
// wait. Cancel ends Cancelled within 2 s with no event consumer, keeps the
// partial, and leaves no task behind.
func TestCancelInResumeStates(t *testing.T) {
	cases := []struct {
		name    string
		rig     func(t *testing.T) (*rig, *Transfer)
		partial bool
	}{
		{"queued", func(t *testing.T) (*rig, *Transfer) {
			r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Slots: 1,
				Faults: []sim.Fault{{Kind: sim.FaultStallAt, Offset: 1000}}}, func(c *Config) { c.Timeouts.Stall = time.Minute })
			other := r.second("other")
			holder, err := other.Request(context.Background(), botRequest(t, 1))
			if err != nil {
				t.Fatal(err)
			}
			waitState(t, holder, StateReceiving) // the other nick holds the slot
			tr := r.request(1)
			waitState(t, tr, StateQueued)
			return r, tr
		}, false},
		{"resume requested", func(t *testing.T) (*rig, *Transfer) {
			r, _ := resumeRigWith(t, sim.Seeded(95, 400_000), 100_000, []sim.Fault{{Kind: sim.FaultIgnoreResume}},
				func(c *Config) { c.Timeouts.Accept = time.Minute })
			tr := r.request(1)
			waitFor(t, tr, func(s Status) bool { return s.State == StateNegotiating && s.Name != "" })
			// The bot has the RESUME, and ignores it: no ACCEPT is coming.
			waitUntil(t, 10*time.Second, func() bool {
				return slices.ContainsFunc(r.bot.Trace(), func(e sim.Event) bool {
					return e.Kind == "recv" && strings.Contains(e.Text, "DCC RESUME")
				})
			}, func() string { return fmt.Sprintf("the bot never got the RESUME: %v", r.bot.Trace()) })
			return r, tr
		}, true},
		{"verifying the overlap", func(t *testing.T) (*rig, *Transfer) {
			r, _ := resumeRigWith(t, sim.Seeded(96, 400_000), 100_000,
				[]sim.Fault{{Kind: sim.FaultSlow, N: 1024, Delay: 20 * time.Millisecond, Attempt: 2}})
			tr := r.request(1)
			waitFor(t, tr, func(s Status) bool { return s.Progress.OverlapVerified > 0 && s.Progress.NewBytes == 0 })
			return r, tr
		}, true},
		{"awaiting decision", func(t *testing.T) (*rig, *Transfer) {
			r, _ := resumeRig(t)
			tr := r.request(1, func(p PackRequest) PackRequest { return p.WithResumePolicy(ResumeAsk()) })
			waitState(t, tr, StateAwaitingDecision)
			return r, tr
		}, true},
		{"retry wait", func(t *testing.T) (*rig, *Transfer) {
			// FIN, not RST: an RST discards data not yet read, and the
			// partial could then be empty on a slow machine.
			r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultCloseAt, Offset: 100_000, Attempt: 1}}},
				func(c *Config) { c.Retry.Base, c.Retry.Cap = time.Minute, time.Minute })
			tr := r.request(1)
			waitState(t, tr, StateRetryWait)
			return r, tr
		}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, tr := c.rig(t)
			start := time.Now()
			tr.Cancel()
			o := wait(t, tr, 2*time.Second)
			if o.Kind != TerminalCancelled || time.Since(start) > 2*time.Second {
				t.Fatalf("%v after %v", o.Kind, time.Since(start))
			}
			select {
			case <-tr.taskDone:
			case <-time.After(2 * time.Second):
				t.Fatal("task left running")
			}
			if c.partial {
				if p, _ := r.c.Partials(context.Background()); len(p) != 1 || p[0].Held != HeldNone || p[0].Length == 0 {
					t.Fatalf("partial: %+v", p)
				}
			}
		})
	}
}

// waitFor waits until the transfer's status satisfies ok.
func waitFor(t *testing.T, tr *Transfer, ok func(Status) bool) {
	t.Helper()
	waitUntil(t, 10*time.Second, func() bool { return ok(tr.Status()) },
		func() string { return fmt.Sprintf("status %+v", tr.Status()) })
}
