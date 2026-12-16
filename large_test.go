// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
)

// M9: large files and ACK modes, acceptance A20 to A22
// (DEVELOPMENT_PLAN.md §4). The packs are sim.Seeded, generated on demand,
// so only the receiving side touches the disk. Each test still writes up
// to 17 GiB and runs for minutes, so they run only with XDCC_LARGE=1;
// docs/M9_REPORT.md records the runs.

const gib = uint64(1) << 30

// envLarge enables the large-file tests.
const envLarge = "XDCC_LARGE"

func largeOnly(t *testing.T) {
	t.Helper()
	if os.Getenv(envLarge) != "1" {
		t.Skip("set " + envLarge + "=1 to run the large-file tests (up to 17 GiB on disk, minutes)")
	}
	if raceEnabled {
		t.Skip("too slow under the race detector")
	}
}

// needDisk skips the test unless the download directory's filesystem has
// room for size bytes and a margin.
func needDisk(t *testing.T, dir string, size uint64) {
	t.Helper()
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		t.Fatal(err)
	}
	if free := st.Bavail * uint64(st.Bsize); free < size+gib {
		t.Skipf("%.1f GiB free in %s, need %.1f GiB", float64(free)/float64(gib), dir, float64(size+gib)/float64(gib))
	}
}

// largeRig is a rig with one pack of content, for transfers that take
// minutes.
func largeRig(t *testing.T, bc sim.BotConfig, content sim.Content, opts ...rigOpt) *rig {
	t.Helper()
	bc.Profile = sim.IrofferLike
	bc.Packs = []sim.Pack{{Number: 1, Name: "big.bin", Content: content}}
	r := newRig(t, bc, opts...)
	needDisk(t, r.dir, content.Size())
	return r
}

// fileSHA256 hashes a file as a stream.
func fileSHA256(t *testing.T, path string) ([32]byte, uint64) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		t.Fatal(err)
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, uint64(n)
}

// checkPublished fails unless the outcome is Completed with exactly the
// content.
func checkPublished(t *testing.T, dir string, o TerminalState, content sim.Content) {
	t.Helper()
	if o.Kind != TerminalCompleted {
		t.Fatalf("outcome %v: %v", o.Kind, o.Err())
	}
	sum, n := fileSHA256(t, filepath.Join(dir, o.Completed.Path))
	if n != content.Size() || sum != content.SHA256() {
		t.Fatalf("published file differs: %d bytes, SHA-256 %x", n, sum)
	}
}

// checkResumable fails unless the outcome is a resumable failure that
// leaves a partial short of the size, and nothing published: a lost tail
// must never look like success. It returns the partial's length.
// TransferError.Partial is not filled in by the engine yet, so the partial
// is read from Client.Partials.
func checkResumable(t *testing.T, r *rig, o TerminalState, size uint64) uint64 {
	t.Helper()
	if o.Kind != TerminalFailed || o.Failure == nil {
		t.Fatalf("outcome %v: %v", o.Kind, o.Err())
	}
	if f := o.Failure; f.Retry != RetryResumable {
		t.Fatalf("not resumable: %v, retry %v", f, f.Retry)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "big.bin")); !os.IsNotExist(err) {
		t.Fatalf("published after a failure: %v", err)
	}
	ps, err := r.c.Partials(context.Background())
	if err != nil || len(ps) != 1 || ps[0].Held != HeldNone || ps[0].Length >= size || ps[0].Size != size {
		t.Fatalf("partials %+v, %v", ps, err)
	}
	return ps[0].Length
}

// ackReport waits for the bot's report on its attempt-th transfer.
func ackReport(t *testing.T, b *sim.Bot, attempt int) sim.AckReport {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		for _, a := range b.AckReports() {
			if a.Attempt == attempt {
				return a
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no report for attempt %d: %+v", attempt, b.AckReports())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func withAck(p AckPolicy) func(PackRequest) PackRequest {
	return func(r PackRequest) PackRequest { return r.WithAckPolicy(p) }
}

// overlap is the default resume overlap (ResumeAuto(64 << 10)): a partial
// of resume+overlap bytes is requested from resume.
const overlap = 64 << 10

// A22: every row of the PROTOCOL_SPEC.md §11.3 table against the
// iroffer-like profile, with a 6 GiB file as in the model and E1. Each row
// checks the sender's view, the table's three columns, and our local
// outcome: a correct file whenever it completes, and otherwise a resumable
// failure that a transfer with the default policy then finishes. A row
// whose sender closes early may lose the tail or not, by timing, as in E1;
// either way it must never be a false success.
//
// Each row runs twice: with the receiver at full speed, and with a receiver
// that reads the last 32 MiB slowly, as E1's 200 MB/s receiver did. A
// sender that closes early then always cuts the tail, which must end as a
// resumable failure; a sender that waits for the final ACK never does.
func TestAckModesIroffer(t *testing.T) {
	largeOnly(t)
	content := sim.Seeded(1122, 6*gib)
	rows := []struct {
		name    string
		resume  uint64
		width   AckWidth
		initial bool
		mirc64  bool
		// The table's columns. forced is "n/a" with mirc_dcc64: the width
		// is configured, not guessed, so the report says false.
		forced, finalOK, early bool
	}{
		{"fresh, 4-byte wrapping", 0, AckWidth4, false, false, false, true, false},
		{"fresh, 8-byte", 0, AckWidth8, false, false, true, true, false},
		{"fresh, 4-byte, initial ACK of 0", 0, AckWidth4, true, false, true, false, true},
		{"resume 1 GiB, 4-byte", gib, AckWidth4, false, false, false, true, false},
		{"resume 1 GiB, 8-byte", gib, AckWidth8, false, false, true, true, false},
		{"resume 1 GiB, 4-byte, initial ACK", gib, AckWidth4, true, false, true, false, true},
		{"resume 5 GiB, 4-byte wrapping", 5 * gib, AckWidth4, false, false, true, false, true},
		{"resume 5 GiB, 8-byte", 5 * gib, AckWidth8, false, false, true, true, false},
		{"resume 5 GiB, 8-byte, initial ACK", 5 * gib, AckWidth8, true, false, true, true, false},
		{"mirc_dcc64, 4-byte", 0, AckWidth4, false, true, false, false, true},
		{"mirc_dcc64, 8-byte", 0, AckWidth8, false, true, false, true, false},
		// Not in the table; E1 ran it, and it behaved as the model predicts.
		{"resume 5 GiB, 4-byte, initial ACK", 5 * gib, AckWidth4, true, false, true, false, true},
		// The default policy is the 8-byte rows: rule D9.
		{"resume 5 GiB, default policy", 5 * gib, AckWidthAuto, false, false, true, true, false},
	}
	content.SHA256()            // once, outside the timings
	var slowAfter atomic.Uint64 // bytes read on a connection before it slows; 0 for full speed
	slowDial := func(c *Config) {
		c.NoRetry = true
		c.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			var d net.Dialer
			conn, err := d.DialContext(ctx, network, address)
			if after := slowAfter.Load(); err == nil && after > 0 {
				conn = &slowTailConn{Conn: conn, after: after}
			}
			return conn, err
		}
	}
	for _, row := range rows {
		for _, slow := range []bool{false, true} {
			name := row.name + "/full speed"
			if slow {
				name = row.name + "/slow tail"
			}
			t.Run(name, func(t *testing.T) {
				start := time.Now()
				bc := sim.BotConfig{Mirc64: row.mirc64}
				attempt := 1
				if row.resume > 0 {
					// The first transfer stops at resume+overlap, so the next
					// requests from resume.
					bc.Faults = []sim.Fault{{Kind: sim.FaultCloseAt, Offset: row.resume + overlap, Attempt: 1}}
					attempt = 2
				}
				r := largeRig(t, bc, content, slowDial)
				slowAfter.Store(0)
				if row.resume > 0 {
					checkResumable(t, r, wait(t, r.request(1), 10*time.Minute), content.Size())
				}
				if slow {
					slowAfter.Store(content.Size() - row.resume - slowTail)
				}
				o := wait(t, r.request(1, withAck(AckPolicy{Width: row.width, Initial: row.initial})), 10*time.Minute)
				slowAfter.Store(0)
				rep := ackReport(t, r.bot, attempt)
				t.Logf("sender: start %d sent %d acked %d guessed-wide %v wide %v early %v, %q", rep.Start, rep.Sent, rep.Acked,
					rep.GuessedWide, rep.Wide, rep.Early, rep.Reason)
				if rep.Start != row.resume {
					t.Fatalf("requested from %d, want %d", rep.Start, row.resume)
				}
				if got, want := [3]bool{rep.GuessedWide, rep.FinalCorrect(), rep.Early}, [3]bool{row.forced, row.finalOK, row.early}; got != want {
					t.Fatalf("sender's view (forced 8-byte, final state correct, early) %v, want %v", got, want)
				}
				if row.mirc64 && !rep.Wide {
					t.Fatal("mirc_dcc64 did not read 8-byte frames")
				}
				outcome := "completed"
				if row.early {
					// The sender closed as soon as all was queued. The file
					// completes only if every byte arrived first.
					if slow && o.Kind == TerminalCompleted {
						t.Fatal("the sender closed early on a slow receiver, and no tail was lost")
					}
					if o.Kind != TerminalCompleted {
						l := checkResumable(t, r, o, content.Size())
						outcome = fmt.Sprintf("failed resumable (%v, partial %d bytes, %d short)",
							o.Failure.Kind, l, content.Size()-l)
						o = wait(t, r.request(1), 10*time.Minute) // the default policy finishes it
						if o.Kind == TerminalCompleted {
							outcome += ", then completed"
						}
					}
				} else if rep.Reason != "completed" {
					t.Fatalf("the sender ended with %q", rep.Reason)
				}
				checkPublished(t, r.dir, o, content)
				t.Logf("local: %s, SHA-256 matches; %v", outcome, time.Since(start).Round(time.Second))
			})
		}
	}
}

// slowTail is how much of a transfer slowTailConn reads slowly.
const slowTail = 32 << 20

// slowTailConn reads at full speed until after bytes, then at about
// 50 MB/s, so data is still queued when an early sender closes.
type slowTailConn struct {
	net.Conn
	after, read uint64
}

func (c *slowTailConn) Read(b []byte) (int, error) {
	if c.read >= c.after && len(b) > 64<<10 {
		b = b[:64<<10]
	}
	n, err := c.Conn.Read(b)
	c.read += uint64(n)
	if c.read > c.after {
		time.Sleep(time.Duration(n) * time.Second / 50e6) // pacing a reader, not waiting for a condition
	}
	return n, err
}

// A20 and A21: 5 GiB and 17 GiB transfers in a child process, whose peak
// resident set must stay under 64 MiB, as A12 measures it.
func TestLargeTransfer(t *testing.T) {
	largeOnly(t)
	for _, size := range []uint64{5 * gib, 17 * gib} {
		t.Run(fmt.Sprintf("%d GiB", size/gib), func(t *testing.T) {
			content := sim.Seeded(1124, size)
			content.SHA256()
			// TestCrashChild asks for pack 1 and publishes file.bin.
			r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}})
			dir := testDir(t)
			needDisk(t, dir, size)
			peak, took := childDownload(t, r, dir, "large")
			sum, n := fileSHA256(t, filepath.Join(dir, "file.bin"))
			t.Logf("%d GiB in %v (%.0f MiB/s), peak RSS %.1f MiB", size/gib, took.Round(time.Second),
				float64(size)/(1<<20)/took.Seconds(), float64(peak)/(1<<20))
			if n != size || sum != content.SHA256() {
				t.Fatalf("published file differs: %d bytes", n)
			}
			if peak >= 64<<20 {
				t.Fatalf("peak RSS %d bytes, limit 64 MiB", peak)
			}
		})
	}
}

// A20: resume across the 4 GiB boundary on both sides, with the default
// policy. The first transfer stops at 3 GiB, the second resumes below 4 GiB
// and stops above it at 4.5 GiB, the third resumes above 4 GiB and
// finishes. The width depends on the size alone, so every attempt sends
// 8-byte ACKs, and the sender's view stays right in each.
func TestResumeAcross4GiB(t *testing.T) {
	largeOnly(t)
	content := sim.Seeded(1123, 5*gib)
	content.SHA256()
	stops := []uint64{3 * gib, 4*gib + gib/2}
	r := largeRig(t, sim.BotConfig{Faults: []sim.Fault{
		{Kind: sim.FaultCloseAt, Offset: stops[0], Attempt: 1},
		{Kind: sim.FaultCloseAt, Offset: stops[1], Attempt: 2},
	}}, content)
	start := time.Now()
	o := wait(t, r.request(1), 20*time.Minute)
	checkPublished(t, r.dir, o, content)
	if o.Completed.Attempts != 3 {
		t.Fatalf("attempts %d, want 3", o.Completed.Attempts)
	}
	for i, from := range []uint64{0, stops[0] - overlap, stops[1] - overlap} {
		rep := ackReport(t, r.bot, i+1)
		t.Logf("attempt %d: start %d sent %d acked %d early %v, %q", i+1, rep.Start, rep.Sent, rep.Acked, rep.Early, rep.Reason)
		if rep.Start != from || rep.Early || !rep.Wide {
			t.Fatalf("attempt %d: %+v, want start %d, 8-byte, not early", i+1, rep, from)
		}
		if i == 2 && (!rep.FinalCorrect() || rep.Reason != "completed") {
			t.Fatalf("final attempt: %+v", rep)
		}
	}
	t.Logf("5 GiB in three attempts, %v", time.Since(start).Round(time.Second))
}
