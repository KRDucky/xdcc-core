// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/internal/store"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/proto"
)

// A3: process kills. The test binary runs itself as a child that downloads
// from the parent's simulated bot, and the parent kills it with SIGKILL,
// either at a random time or while a store failpoint holds it at one step.
// A new client on the same directory then recovers and finishes the file.
// Durability level L1: the process dies, the kernel does not.

const (
	envCrashChild = "XDCC_CRASH_CHILD"
	envCrashAddr  = "XDCC_CRASH_ADDR"
	envCrashDir   = "XDCC_CRASH_DIR"
	envCrashNick  = "XDCC_CRASH_NICK"
	envCrashStep  = "XDCC_CRASH_STEP" // "" for a random kill
	envCrashSkip  = "XDCC_CRASH_SKIP"
	envChildRun   = "XDCC_CHILD_RUN" // "1": download to the end and exit
)

var crashContent = sim.Seeded(80, 1<<20)

// crashConfig is the client configuration both processes use.
func crashConfig(t *testing.T, dir string) (Config, link.HostLink) {
	irc, host := link.New(link.LinkConfig{})
	return Config{
		Link: irc, Network: "sim", DownloadDir: dir,
		Security: SecurityPolicy{Net: loopbackPolicy(t)},
		Timeouts: Timeouts{Offer: 5 * time.Second, Connect: 5 * time.Second, Stall: 5 * time.Second,
			DrainGrace: time.Second, Accept: 5 * time.Second},
		Retry:            RetryPolicy{Base: 50 * time.Millisecond, Cap: 200 * time.Millisecond, MaxAttempts: 5, ProgressReset: 1, AfterDelayBase: 100 * time.Millisecond},
		ShutdownDeadline: 5 * time.Second,
	}, host
}

// TestCrashChild is the child. It does nothing unless the parent started it.
func TestCrashChild(t *testing.T) {
	if os.Getenv(envCrashChild) != "1" {
		t.Skip("run by TestProcessKills")
	}
	cfg, host := crashConfig(t, os.Getenv(envCrashDir))
	entered := make(chan struct{})
	if s := os.Getenv(envCrashStep); s != "" {
		step, _ := strconv.Atoi(s)
		skip, _ := strconv.Atoi(os.Getenv(envCrashSkip))
		// Held at the step until the kill: Release is never closed.
		cfg.failpoints = []store.Failpoint{{Step: store.Step(step), Mode: store.FailBlock, Skip: skip, Times: 1,
			Release: make(chan struct{}), Entered: entered}}
	}
	c, err := NewClient(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	newPump(t, os.Getenv(envCrashAddr), os.Getenv(envCrashNick), host)
	tr, err := c.Request(context.Background(), botRequest(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("STARTED")
	if os.Getenv(envChildRun) == "1" {
		o, err := tr.Wait(context.Background())
		if err != nil || o.Kind != TerminalCompleted {
			t.Fatalf("%v %v %v", o.Kind, o.Err(), err)
		}
		c.Shutdown(context.Background(), ShutdownGraceful)
		return
	}
	done := make(chan struct{})
	go func() { tr.Wait(context.Background()); close(done) }()
	select {
	case <-entered:
		fmt.Println("BLOCKED")
	case <-done:
		fmt.Println("DONE")
	}
	select {} // wait for SIGKILL
}

func TestProcessKills(t *testing.T) {
	if os.Getenv(envCrashChild) == "1" {
		t.Skip("child")
	}
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: crashContent}}})
	buf := make([]byte, crashContent.Size())
	crashContent.ReadAt(buf, 0)
	want := sha256.Sum256(buf)

	rng := rand.New(rand.NewPCG(3, 9))
	type run struct {
		step  string // "" for a random kill
		skip  int
		after time.Duration
		name  string
	}
	var plan []run
	for s := store.StepCreate; s <= store.StepDiscard; s++ {
		skip := 0
		if s == store.StepWrite || s == store.StepCP2 {
			skip = 1 + rng.IntN(8) // partway through, with data behind it
		}
		plan = append(plan, run{step: strconv.Itoa(int(s)), skip: skip, name: s.String()})
	}
	for i := range runs(200, 10) {
		d := time.Duration(rng.IntN(250)) * time.Millisecond
		plan = append(plan, run{after: d, name: fmt.Sprintf("random %d at %v", i, d)})
	}
	for i, p := range plan {
		t.Run(p.name, func(t *testing.T) {
			dir := testDir(t)
			nick := fmt.Sprintf("kid%d", i)
			outcome := killChild(t, r.srv.Addr(), dir, nick, p.step, p.skip, p.after)
			t.Log(outcome)
			recoverAndCheck(t, r, dir, fmt.Sprintf("re%d", i), want)
		})
	}
}

// killChild starts the child, kills it, and says what it was doing.
func killChild(t *testing.T, addr, dir, nick, step string, skip int, after time.Duration) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), envCrashChild+"=1", envCrashAddr+"="+addr, envCrashDir+"="+dir,
		envCrashNick+"="+nick, envCrashStep+"="+step, envCrashSkip+"="+strconv.Itoa(skip))
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 8)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			lines <- strings.TrimSpace(sc.Text())
		}
		close(lines)
	}()
	kill := func(state string) string {
		cmd.Process.Kill()
		err := cmd.Wait()
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("child: %v", err)
		}
		return state
	}
	deadline := time.After(30 * time.Second)
	var timer <-chan time.Time
	for {
		select {
		case l, ok := <-lines:
			switch {
			case !ok:
				cmd.Wait()
				t.Fatal("child exited by itself")
			case l == "STARTED" && step == "":
				timer = time.After(after)
			case l == "BLOCKED":
				return kill("killed at the failpoint")
			case l == "DONE":
				return kill("killed after it finished")
			}
		case <-timer:
			return kill("killed at random")
		case <-deadline:
			kill("")
			t.Fatal("child neither blocked nor finished")
		}
	}
}

// recoverAndCheck runs a new client on dir, as a restarted process would,
// and checks that the file ends published and byte-identical, with nothing
// left behind.
func recoverAndCheck(t *testing.T, r *rig, dir, nick string, want [32]byte) {
	t.Helper()
	cfg, host := crashConfig(t, dir)
	c, err := NewClient(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Shutdown(context.Background(), ShutdownGraceful)
	newPump(t, r.srv.Addr(), nick, host)
	final := filepath.Join(dir, "file.bin")
	if _, err := os.Stat(final); err != nil {
		// Not published: a new request recovers and resumes. A kill
		// before the first sidecar leaves Held(Orphan) (§7.9), which only
		// the host may settle: this host restarts it.
		req := botRequest(t, 1)
		ps, err := c.Partials(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		held := len(ps) == 1 && ps[0].Held != HeldNone
		if held {
			req = req.WithResumePolicy(ResumeAsk())
		}
		tr, err := c.Request(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if held {
			tr.DecideResume(DecideRestartFromZero)
		}
		if o := wait(t, tr, 30*time.Second); o.Kind != TerminalCompleted {
			ps, _ := c.Partials(context.Background())
			t.Fatalf("after recovery: %v %v; partials %+v; files %v", o.Kind, o.Err(), ps, listDir(t, dir))
		}
	}
	got, err := os.ReadFile(final)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(got) != want {
		t.Fatalf("published file differs: %d bytes", len(got))
	}
	// Startup recovery finishes F4 and F5 for a file published before the
	// kill; give the reconciler a moment, then nothing may be left behind.
	deadline := time.Now().Add(5 * time.Second)
	for {
		left := leftovers(t, dir)
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("left behind: %v", left)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func leftovers(t *testing.T, dir string) []string {
	var out []string
	for _, n := range listDir(t, dir) {
		if n != "file.bin" {
			out = append(out, n)
		}
	}
	return out
}

// botRequest asks Bot for pack n.
func botRequest(t *testing.T, n uint32) PackRequest {
	t.Helper()
	bot, err := proto.ParseBotNick([]byte("Bot"))
	if err != nil {
		t.Fatal(err)
	}
	return NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: n})
}

// A12: peak memory under 64 MiB for a 1 GiB transfer, measured as the
// child process's peak resident set (getrusage ru_maxrss), which covers
// the engine, the store and the Go runtime together.
func TestMemoryBound(t *testing.T) {
	if os.Getenv(envCrashChild) == "1" {
		t.Skip("child")
	}
	if raceEnabled {
		t.Skip("the race detector's shadow memory multiplies RSS; the bound is checked without -race")
	}
	size := uint64(256 << 20)
	switch {
	case acceptance():
		size = 1 << 30
	case testing.Short():
		size = 64 << 20
	}
	content := sim.Seeded(81, size)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}})
	dir := testDir(t)
	peak, took := childDownload(t, r, dir, "mem")
	t.Logf("%d MiB transferred in %v, peak RSS %.1f MiB", size>>20, took.Round(time.Millisecond), float64(peak)/(1<<20))
	if peak >= 64<<20 {
		t.Fatalf("peak RSS %d bytes, limit 64 MiB", peak)
	}
	if fi, err := os.Stat(filepath.Join(dir, "file.bin")); err != nil || uint64(fi.Size()) != size {
		t.Fatalf("not published: %v", err)
	}
}

// childDownload downloads pack 1 of r's bot into dir in a child process,
// to the end, and returns the child's peak resident set and how long it
// ran. The peak covers the engine, the store and the Go runtime together.
func childDownload(t *testing.T, r *rig, dir, nick string) (int64, time.Duration) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashChild$", "-test.count=1", "-test.timeout=0")
	cmd.Env = append(os.Environ(), envCrashChild+"=1", envChildRun+"=1", envCrashAddr+"="+r.srv.Addr(),
		envCrashDir+"="+dir, envCrashNick+"="+nick)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	start := time.Now()
	if err := cmd.Run(); err != nil {
		t.Fatalf("child: %v", err)
	}
	took := time.Since(start)
	ru, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage)
	if !ok {
		t.Fatal("no rusage")
	}
	return ru.Maxrss << 10, took // KiB on Linux
}
