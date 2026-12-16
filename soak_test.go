// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/proto"
)

// The M9 soak test (DEVELOPMENT_PLAN.md M9: "24-hour soak with stable
// memory"). It runs only with XDCC_SOAK set to a duration, such as
// XDCC_SOAK=24h, and runs transfers continuously for that long: clean
// downloads, the fault sweep, slow and silent senders, offer floods,
// resumes and offers without a size, each against a fresh simulated
// network, bot and client. Every outcome is checked as TestFaultSweep
// checks it.
//
// At each sample the workers pause between transfers, so the process is
// idle, and the heap after a collection, the goroutines and the open file
// descriptors are read. The first sample after the warm-up is the
// baseline; any later sample above it by more than the slack fails the
// test. Optional settings:
//
//	XDCC_SOAK_WORKERS       concurrent transfers, default 4
//	XDCC_SOAK_SAMPLE        time between samples, default duration/48 within 10 s to 10 min
//	XDCC_SOAK_HEAP_SLACK    heap growth allowed in bytes, default 32 MiB
//	XDCC_SOAK_SEED          first seed, default 1

func TestSoak(t *testing.T) {
	spec := os.Getenv("XDCC_SOAK")
	if spec == "" {
		t.Skip("XDCC_SOAK=<duration> runs the soak test")
	}
	total, err := time.ParseDuration(spec)
	if err != nil || total <= 0 {
		t.Fatalf("XDCC_SOAK=%q: want a positive duration", spec)
	}
	workers := envInt(t, "XDCC_SOAK_WORKERS", 4)
	sampleEvery := min(max(total/48, 10*time.Second), 10*time.Minute)
	if s := os.Getenv("XDCC_SOAK_SAMPLE"); s != "" {
		if sampleEvery, err = time.ParseDuration(s); err != nil || sampleEvery <= 0 {
			t.Fatalf("XDCC_SOAK_SAMPLE=%q", s)
		}
	}
	heapSlack := uint64(envInt(t, "XDCC_SOAK_HEAP_SLACK", 32<<20))
	const goroutineSlack, fdSlack = 16, 16
	seed := uint64(envInt(t, "XDCC_SOAK_SEED", 1))
	warmup := min(max(total/10, sampleEvery), 10*time.Minute)

	s := &soak{t: t}
	start := time.Now()
	end := start.Add(total)
	t.Logf("soak: %v, %d workers, sample every %v, warm-up %v, heap slack %d MiB, seed %d, %s %s/%s",
		total, workers, sampleEvery, warmup, heapSlack>>20, seed, runtime.Version(), runtime.GOOS, runtime.GOARCH)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(seed, uint64(w)))
			for i := 0; time.Now().Before(end) && !s.failed.Load(); i++ {
				s.gate.RLock()
				s.iteration(rng, fmt.Sprintf("w%d-%d", w, i))
				s.gate.RUnlock()
			}
		}()
	}

	var base, peak soakSample
	haveBase := false
	next := start.Add(warmup)
	for time.Now().Before(end) && !s.failed.Load() {
		until := next
		if end.Before(until) {
			until = end
		}
		wait := time.Until(until)
		if wait > 0 {
			select {
			case <-time.After(wait):
			case <-s.stop():
			}
			continue
		}
		next = time.Now().Add(sampleEvery)
		cur := s.sample()
		if !haveBase {
			base, peak, haveBase = cur, cur, true
		}
		peak = peak.max(cur)
		t.Logf("soak: %v %s | %s", time.Since(start).Round(time.Second), cur, s.counts())
		switch {
		case cur.heap > base.heap+max(heapSlack, base.heap/2):
			s.fail("heap %d MiB, baseline %d MiB", cur.heap>>20, base.heap>>20)
		case cur.goroutines > base.goroutines+goroutineSlack:
			s.fail("%d goroutines, baseline %d", cur.goroutines, base.goroutines)
		case cur.fds > base.fds+fdSlack:
			s.fail("%d open files, baseline %d", cur.fds, base.fds)
		}
	}
	wg.Wait()
	final := s.sample()
	peak = peak.max(final)
	t.Logf("soak: end %v %s | %s", time.Since(start).Round(time.Second), final, s.counts())
	if haveBase {
		t.Logf("soak: baseline %s; peak %s", base, peak)
		if final.goroutines > base.goroutines+goroutineSlack || final.fds > base.fds+fdSlack ||
			final.heap > base.heap+max(heapSlack, base.heap/2) {
			s.fail("final sample %s above baseline %s", final, base)
		}
	}
	if s.runs.Load() == 0 {
		t.Fatal("no transfer ran")
	}
}

func envInt(t *testing.T, name string, def int) int {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		t.Fatalf("%s=%q: want a positive integer", name, v)
	}
	return n
}

type soak struct {
	t      *testing.T
	gate   sync.RWMutex // workers hold it shared for a transfer; sampling takes it
	failed atomic.Bool
	once   sync.Once
	dump   sync.Once // dumpGoroutines logs once
	halt   chan struct{}
	haltMu sync.Mutex

	runs     atomic.Uint64
	mu       sync.Mutex
	outcomes map[string]uint64
}

func (s *soak) stop() chan struct{} {
	s.haltMu.Lock()
	defer s.haltMu.Unlock()
	if s.halt == nil {
		s.halt = make(chan struct{})
	}
	return s.halt
}

func (s *soak) fail(format string, args ...any) {
	s.t.Errorf("soak: "+format, args...)
	s.failed.Store(true)
	stop := s.stop()
	s.once.Do(func() { close(stop) })
}

func (s *soak) count(label string) {
	s.runs.Add(1)
	s.mu.Lock()
	if s.outcomes == nil {
		s.outcomes = map[string]uint64{}
	}
	s.outcomes[label]++
	s.mu.Unlock()
}

func (s *soak) counts() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.outcomes))
	for k := range s.outcomes {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := fmt.Sprintf("runs %d:", s.runs.Load())
	for _, k := range keys {
		out += fmt.Sprintf(" %s=%d", k, s.outcomes[k])
	}
	return out
}

type soakSample struct {
	heap, sys  uint64
	goroutines int
	fds        int
}

func (a soakSample) max(b soakSample) soakSample {
	return soakSample{max(a.heap, b.heap), max(a.sys, b.sys), max(a.goroutines, b.goroutines), max(a.fds, b.fds)}
}

func (a soakSample) String() string {
	return fmt.Sprintf("heap %.1f MiB sys %.1f MiB goroutines %d fds %d",
		float64(a.heap)/(1<<20), float64(a.sys)/(1<<20), a.goroutines, a.fds)
}

// sample waits for every running transfer to end, lets goroutines that
// are already finishing exit, collects garbage and measures.
func (s *soak) sample() soakSample {
	s.gate.Lock()
	defer s.gate.Unlock()
	last, same := -1, 0
	for deadline := time.Now().Add(10 * time.Second); same < 5 && time.Now().Before(deadline); {
		runtime.GC()
		if n := runtime.NumGoroutine(); n == last {
			same++
		} else {
			last, same = n, 0
		}
		time.Sleep(100 * time.Millisecond) // settling, not synchronisation: the reading is retaken until stable
	}
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	fds := -1
	if ents, err := os.ReadDir("/proc/self/fd"); err == nil {
		fds = len(ents)
	}
	return soakSample{heap: m.HeapInuse, sys: m.Sys, goroutines: runtime.NumGoroutine(), fds: fds}
}

// soakNet is one simulated network, bot and client, closed explicitly: a
// soak cannot pile up t.Cleanup functions for hours.
type soakNet struct {
	srv    *sim.Server
	bot    *sim.Bot
	p      *pump
	c      *Client
	parent string
	dir    string
}

func (s *soak) open(bc sim.BotConfig, opts ...rigOpt) (*soakNet, error) {
	n := &soakNet{}
	var err error
	if n.parent, err = os.MkdirTemp(os.Getenv("TMPDIR"), "xdcc-soak-"); err != nil {
		return nil, err
	}
	n.dir = filepath.Join(n.parent, "dl")
	if err := os.Mkdir(n.dir, 0o700); err != nil {
		n.close()
		return nil, err
	}
	if n.srv, err = sim.NewServer(sim.ServerConfig{}); err != nil {
		n.close()
		return nil, err
	}
	bc.Nick, bc.Channels = "Bot", []string{"#chan"}
	bc.ConnectWait, bc.IdleTimeout = 5*time.Second, 5*time.Second // as the rig: a loaded host is slow
	if n.bot, err = sim.NewBot(n.srv, bc); err != nil {
		n.close()
		return nil, err
	}
	irc, host := link.New(link.Config{})
	cfg := Config{
		Link: irc, Network: "sim", DownloadDir: n.dir,
		Security: SecurityPolicy{Net: loopbackPolicy(s.t)},
		Timeouts: Timeouts{Offer: 2 * time.Second, Connect: 2 * time.Second, Stall: 300 * time.Millisecond,
			DrainGrace: 500 * time.Millisecond, Accept: 300 * time.Millisecond},
		Retry: RetryPolicy{Base: 20 * time.Millisecond, Cap: 100 * time.Millisecond, MaxAttempts: 4, ProgressReset: 1,
			AfterDelayBase: 50 * time.Millisecond, BotBudget: 6, BotWindow: time.Minute},
		ShutdownDeadline: 5 * time.Second,
	}
	for _, o := range opts {
		o(&cfg)
	}
	if n.c, err = NewClient(context.Background(), cfg); err != nil {
		n.close()
		return nil, err
	}
	n.p = startPump(s.t, n.srv.Addr(), "me", host)
	return n, nil
}

func (n *soakNet) close() error {
	var err error
	if n.c != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		start := time.Now()
		n.c.Shutdown(ctx, ShutdownGraceful)
		cancel()
		if d := time.Since(start); d > 10*time.Second {
			err = fmt.Errorf("shutdown took %v", d)
		}
	}
	if n.p != nil {
		n.p.close()
	}
	if n.bot != nil {
		n.bot.Stop()
	}
	if n.srv != nil {
		n.srv.Close()
	}
	if n.parent != "" {
		os.RemoveAll(n.parent)
	}
	return err
}

func (n *soakNet) request(pack uint32, mods ...func(PackRequest) PackRequest) (*Transfer, error) {
	bot, err := proto.ParseBotNick([]byte("Bot"))
	if err != nil {
		return nil, err
	}
	req := NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: pack})
	for _, m := range mods {
		req = m(req)
	}
	return n.c.Request(context.Background(), req)
}

// soakScenario is what one iteration runs and what it may end as.
type soakScenario struct {
	name     string
	bc       sim.BotConfig
	opts     []rigOpt
	digest   bool
	unsized  bool // EndedUnverified allowed, Completed not
	flood    bool // inject an offer flood once receiving
	wantKind ErrorKind
	wantFail bool
}

var soakExtraFaults = []sim.FaultKind{sim.FaultHalfOpen, sim.FaultNoAckRead}

func (s *soak) scenario(rng *rand.Rand) (soakScenario, sim.Content) {
	size := 1 + rng.Uint64N(512<<10)
	if rng.IntN(50) == 0 {
		size = 4 << 20
	}
	content := sim.Seeded(rng.Uint64(), size)
	prof := profiles[rng.IntN(2)]
	sc := soakScenario{bc: sim.BotConfig{Profile: prof, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}}}
	switch k := rng.IntN(10); {
	case k < 2:
		sc.name = "clean"
	case k < 6:
		sc.name = "faults"
		kinds := append(append([]sim.FaultKind(nil), sweepFaults...), soakExtraFaults...)
		for range 1 + rng.IntN(2) {
			f := sim.Fault{Kind: kinds[rng.IntN(len(kinds))], Offset: rng.Uint64N(size), N: 1 + rng.Uint64N(4096),
				Attempt: rng.IntN(3), Text: "Mallory"}
			if f.Kind == sim.FaultSlow {
				// A trickle of N bytes per millisecond. Bound N so one pass
				// over the file takes at most about 5 s: with a fault that
				// forces a full re-download (corruption, a reset with no
				// resume), a 4 MiB file at a few bytes per millisecond
				// needs minutes, and the run would outlast its own 2-minute
				// deadline however the client behaved.
				f.Delay = time.Millisecond
				f.N = max(f.N, size/5000+1)
			}
			sc.bc.Faults = append(sc.bc.Faults, f)
		}
		sc.digest = rng.IntN(2) == 0
	case k == 6:
		sc.name = "unsized"
		sc.unsized = true
		sc.bc.Faults = []sim.Fault{{Kind: sim.FaultNoSize}}
		if rng.IntN(2) == 0 {
			kind := []sim.FaultKind{sim.FaultResetAt, sim.FaultCloseAt, sim.FaultStallAt}[rng.IntN(3)]
			sc.bc.Faults = append(sc.bc.Faults, sim.Fault{Kind: kind, Offset: rng.Uint64N(size), Attempt: 1})
		}
		sc.opts = append(sc.opts, func(c *Config) { c.Security.AllowUnknownSize = true })
	case k == 7:
		sc.name = "trickle"
		sc.bc.Profile = sim.IrofferLike
		sc.bc.Packs[0].Content = sim.Seeded(rng.Uint64(), 64<<10+size)
		sc.bc.Faults = []sim.Fault{{Kind: sim.FaultSlow, N: 16, Delay: 20 * time.Millisecond}}
		sc.opts = append(sc.opts, func(c *Config) {
			// No retry: the bot is still trickling to the closed
			// connection, so a retry could end "already requested"
			// rather than TooSlow, which is correct but not this check.
			c.MinRate, c.NoRetry = MinRate{BytesPerSec: 10_000, Window: 300 * time.Millisecond}, true
		})
		sc.wantFail, sc.wantKind = true, KindTooSlow
		return sc, sc.bc.Packs[0].Content
	case k == 8:
		sc.name = "flood"
		sc.bc.Profile = sim.IrofferLike
		sc.bc.Faults = []sim.Fault{{Kind: sim.FaultSlow, N: 8 << 10, Delay: time.Millisecond}}
		sc.flood = true
	default:
		sc.name = "resume"
		sc.bc.Faults = []sim.Fault{{Kind: sim.FaultResetAt, Offset: rng.Uint64N(size), Attempt: 1}}
	}
	return sc, content
}

// dumpGoroutines logs every goroutine's stack, once per soak, so a run that
// stops making progress shows where it waits: the second 24-hour run's
// failure could only be diagnosed by reproducing it.
func (s *soak) dumpGoroutines() {
	s.dump.Do(func() {
		var b strings.Builder
		pprof.Lookup("goroutine").WriteTo(&b, 2)
		s.t.Logf("soak: goroutines at the first stuck run:\n%s", b.String())
	})
}

// floodReady reports whether the flood scenario may inject its offers: the
// transfer has taken its offer and data flows, or it has ended. A small
// file can pass Receiving between two polls and spend the next ones
// verifying or publishing, which on a slow disk takes seconds (TestSoak's
// second 24-hour run, docs/M9_REPORT.md), so every state from Receiving to
// publication counts. RetryWait does not: offers then would race the next
// attempt's own. A transfer that stops in one of these states is caught by
// the Wait deadline instead.
func floodReady(s PublicState) bool {
	return s >= StateReceiving && s <= StatePublicationUnknown || s.Terminal()
}

// iteration runs one scenario and checks its outcome. A broken invariant,
// a hang or a slow shutdown fails the soak.
func (s *soak) iteration(rng *rand.Rand, id string) {
	sc, content := s.scenario(rng)
	n, err := s.open(sc.bc, sc.opts...)
	if err != nil {
		s.fail("%s: setup: %v", id, err)
		return
	}
	label, err := s.run(n, sc, content)
	if cerr := n.close(); err == nil {
		err = cerr
	}
	if err != nil {
		s.fail("%s %s %v: %v", id, sc.name, sc.bc.Faults, err)
		return
	}
	s.count(sc.name + "/" + label)
}

func (s *soak) run(n *soakNet, sc soakScenario, content sim.Content) (string, error) {
	want := digestOf(content)
	tr, err := n.request(1, func(p PackRequest) PackRequest {
		if sc.digest {
			return p.WithExpectedSHA256(want)
		}
		return p
	})
	if err != nil {
		return "", err
	}
	if sc.flood {
		for deadline := time.Now().Add(10 * time.Second); ; {
			st := tr.Status()
			if floodReady(st.State) {
				break
			}
			if time.Now().After(deadline) {
				s.dumpGoroutines()
				return "", fmt.Errorf("never receiving: %+v", st)
			}
			time.Sleep(5 * time.Millisecond)
		}
		for i := range 200 {
			n.srv.InjectRaw("me", fmt.Appendf(nil, ":Bot!x@y PRIVMSG me :\x01DCC SEND file.bin 2130706433 %d %d\x01\r\n", 1024+i, i))
			n.srv.InjectRaw("me", fmt.Appendf(nil, ":Evil%d!x@y PRIVMSG me :\x01DCC SEND file.bin 2130706433 %d 9\x01\r\n", i, 2048+i))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	o, err := tr.Wait(ctx)
	if err != nil {
		s.dumpGoroutines()
		return "", fmt.Errorf("no outcome: %v, status %+v", err, tr.Status())
	}
	final := filepath.Join(n.dir, "file.bin")
	switch o.Kind {
	case TerminalCompleted:
		if sc.unsized {
			return "", errors.New("an offer without a size completed")
		}
		if sc.wantFail {
			return "", fmt.Errorf("completed, want %v", sc.wantKind)
		}
		got, err := os.ReadFile(filepath.Join(n.dir, o.Completed.Path))
		if err != nil {
			return "", fmt.Errorf("completed, not published: %v", err)
		}
		if uint64(len(got)) != content.Size() || o.Completed.Size != content.Size() {
			return "", fmt.Errorf("completed with %d bytes, offered %d", len(got), content.Size())
		}
		if sc.digest && (sha256.Sum256(got) != want || o.Completed.Integrity != IntegritySHA256HostSupplied) {
			return "", errors.New("completed with the wrong content")
		}
		if (sc.name == "clean" || sc.name == "flood" || sc.name == "resume") && sha256.Sum256(got) != want {
			return "", errors.New("content differs")
		}
		if ents, _ := os.ReadDir(n.dir); len(ents) != 1 {
			return "", fmt.Errorf("completed, %d files left", len(ents))
		}
		return "completed", nil
	case TerminalFailed:
		if o.Failure.Kind == KindInternal {
			return "", fmt.Errorf("failure without a specific kind: %v", o.Err())
		}
		if sc.wantFail && o.Failure.Kind != sc.wantKind {
			return "", fmt.Errorf("failed %v, want %v", o.Err(), sc.wantKind)
		}
		if sc.name == "clean" || sc.name == "flood" {
			return "", fmt.Errorf("a clean transfer failed: %v", o.Err())
		}
		if _, err := os.Stat(final); err == nil {
			return "", errors.New("failed with the file published")
		}
		return "failed-" + o.Failure.Kind.String(), nil
	case TerminalEndedUnverified:
		if !sc.unsized {
			return "", errors.New("a sized offer ended unverified")
		}
		if _, err := os.Stat(final); err == nil {
			return "", errors.New("ended unverified with the file published")
		}
		fi, err := os.Stat(filepath.Join(n.dir, o.Unverified.Path))
		if err != nil || uint64(fi.Size()) != o.Unverified.Bytes || o.Unverified.Bytes > content.Size() {
			return "", fmt.Errorf("unverified %+v, partial %v %v", o.Unverified, fi, err)
		}
		return "unverified", nil
	}
	return "", fmt.Errorf("outcome %v", o.Kind)
}
