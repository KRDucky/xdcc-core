// SPDX-License-Identifier: GPL-3.0-or-later

package downloads

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/database"
	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/link/ircclient"
	"github.com/KRDucky/xdcc-core/policy"
)

func loopback(t testing.TB) *policy.NetPolicy {
	t.Helper()
	p, err := policy.NewIPPrefix(netip.MustParseAddr("127.0.0.0"), 8)
	if err != nil {
		t.Fatal(err)
	}
	np, err := policy.NewNetPolicy(policy.NetPolicyConfig{Allow: []policy.IPPrefix{p}})
	if err != nil {
		t.Fatal(err)
	}
	return np
}

// app is a manager on temporary folders, which can be restarted.
type app struct {
	*Manager
	t    *testing.T
	dir  string
	db   *database.Store
	stop func()
	net  string
}

func start(t *testing.T, dir string) *app {
	t.Helper()
	db, err := database.Open(filepath.Join(dir, "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(db, Config{IncompleteDir: filepath.Join(dir, "incomplete"), CompleteDir: filepath.Join(dir, "complete"),
		NetPolicy: loopback(t), RetryBase: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	stopped := false
	a := &app{Manager: m, t: t, dir: dir, db: db}
	a.stop = func() {
		if !stopped {
			stopped = true
			cancel()
			<-done
			db.Close()
		}
	}
	t.Cleanup(a.stop)
	for _, n := range m.Networks() {
		a.net = n.ID
	}
	return a
}

func server(t *testing.T) *sim.Server {
	t.Helper()
	s, err := sim.NewServer(sim.ServerConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func bot(t *testing.T, s *sim.Server, cfg sim.BotConfig) *sim.Bot {
	t.Helper()
	cfg.Profile, cfg.Channels = sim.IrofferLike, []string{"#chan"}
	if cfg.Nick == "" {
		cfg.Nick = "Bot"
	}
	if cfg.Packs == nil {
		for i := 1; i <= 4; i++ {
			cfg.Packs = append(cfg.Packs, sim.Pack{Number: i, Name: "file" + strconv.Itoa(i) + ".bin", Content: sim.Seeded(uint64(i), 1<<20)})
		}
	}
	b, err := sim.NewBot(s, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Stop)
	return b
}

func network(t *testing.T, s *sim.Server) database.Network {
	t.Helper()
	host, port, err := net.SplitHostPort(s.Addr())
	if err != nil {
		t.Fatal(err)
	}
	p, _ := strconv.Atoi(port)
	return database.Network{Name: "Sim", Host: host, Port: p, Nick: "me", Enabled: true, Channels: []database.Channel{{Name: "#chan"}}}
}

func (a *app) join(s *sim.Server) {
	a.t.Helper()
	id, err := a.SaveNetwork(network(a.t, s))
	if err != nil {
		a.t.Fatal(err)
	}
	a.net = id
}

func (a *app) add(q Request) Download {
	a.t.Helper()
	if q.NetworkID == "" {
		q.NetworkID = a.net
	}
	if q.Bot == "" {
		q.Bot = "Bot"
	}
	d, added, err := a.Add(q)
	if err != nil || !added {
		a.t.Fatalf("Add(%+v) = %v, %v", q, added, err)
	}
	return d
}

func (a *app) wait(id string, want ...database.Status) Download {
	a.t.Helper()
	return a.until(id, func(d Download) bool {
		for _, w := range want {
			if d.Status == w {
				return true
			}
		}
		return false
	})
}

func (a *app) until(id string, ok func(Download) bool) Download {
	a.t.Helper()
	var d Download
	var log []database.LogEntry
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		var err error
		if d, log, err = a.Get(id); err != nil {
			a.t.Fatal(err)
		}
		if ok(d) {
			return d
		}
	}
	a.t.Fatalf("still %s %q, %d bytes\n%s\nnetworks %+v", d.Status, d.Reason, d.Received, logText(log), a.Networks()[0].Log)
	return d
}

func (a *app) check(d Download, c sim.Content) {
	a.t.Helper()
	got, err := os.ReadFile(d.FullPath)
	if err != nil {
		a.t.Fatal(err)
	}
	want := make([]byte, c.Size())
	c.ReadAt(want, 0)
	if string(got) != string(want) {
		a.t.Fatalf("%s has the wrong content", d.FullPath)
	}
}

func (a *app) files(dir string) (l []string) {
	a.t.Helper()
	err := filepath.WalkDir(filepath.Join(a.dir, dir), func(p string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			rel, _ := filepath.Rel(filepath.Join(a.dir, dir), p)
			l = append(l, rel)
		}
		return err
	})
	if err != nil {
		a.t.Fatal(err)
	}
	return l
}

func TestDownload(t *testing.T) {
	s := server(t)
	bot(t, s, sim.BotConfig{})
	a := start(t, t.TempDir())
	a.join(s)
	if _, err := a.SaveCategory(database.Category{Name: "Anime", Folder: "anime/new"}); err != nil {
		t.Fatal(err)
	}
	d := a.add(Request{Pack: 1, Category: "anime", Ref: "curator-1"})
	got := a.wait(d.ID, database.Completed, database.Failed)
	if got.Path != "anime/new/file1.bin" || got.Size != 1<<20 || got.Received != got.Size || got.Integrity != "size" || got.Category != "Anime" {
		t.Errorf("finished as %+v", got)
	}
	a.check(got, sim.Seeded(1, 1<<20))
	if l := a.files("incomplete"); len(l) > 0 {
		t.Errorf("left behind %v", l)
	}
	// The same ref is the same download, even when it is finished.
	if again, added, err := a.Add(Request{NetworkID: a.net, Bot: "Bot", Pack: 1, Ref: "curator-1"}); err != nil || added || again.ID != d.ID {
		t.Errorf("adding the ref again: %v %v %v", again.ID, added, err)
	}
	// Without one it is a new wish, and never replaces the first file.
	e := a.wait(a.add(Request{Pack: 1, Category: "Anime"}).ID, database.Completed, database.Failed)
	if e.Path != "anime/new/file1 (1).bin" {
		t.Errorf("the second file is at %q", e.Path)
	}
	if err := a.Remove(t.Context(), d.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := a.Remove(t.Context(), e.ID, false); err != nil {
		t.Fatal(err)
	}
	if l := a.files("complete"); len(l) != 1 || l[0] != "anime/new/file1 (1).bin" {
		t.Errorf("after removing both, %v is left", l)
	}
}

func TestQueueInBot(t *testing.T) {
	s := server(t)
	slow := sim.Fault{Kind: sim.FaultSlow, N: 16 << 10, Delay: 40 * time.Millisecond}
	bot(t, s, sim.BotConfig{Slots: 1, Faults: []sim.Fault{slow}})
	bot(t, s, sim.BotConfig{Nick: "Other"})
	a, b := start(t, t.TempDir()), start(t, t.TempDir())
	a.join(s)
	b.join(s)
	set := b.Settings()
	set.MaxActive = 1
	if err := b.SaveSettings(set); err != nil {
		t.Fatal(err)
	}
	if err := b.Connect(b.net); err != nil { // so that only the bot makes it wait
		t.Fatal(err)
	}
	first := a.add(Request{Pack: 1})
	a.wait(first.ID, database.Downloading)
	second := b.add(Request{Pack: 2})
	q := b.until(second.ID, func(d Download) bool { return d.Status == database.BotQueued && d.QueuePosition > 0 })
	if q.Reason == "" {
		t.Error("the bot's words are missing")
	}
	// One bot's queue must not hold up another bot, even at a limit of one.
	b.wait(b.add(Request{Bot: "Other", Pack: 1}).ID, database.Completed)
	b.wait(second.ID, database.Completed)
	a.wait(first.ID, database.Completed)
}

func TestPauseResumeCancel(t *testing.T) {
	s := server(t)
	b0 := bot(t, s, sim.BotConfig{Slots: 4, Faults: []sim.Fault{{Kind: sim.FaultSlow, N: 16 << 10, Delay: 25 * time.Millisecond}}})
	a := start(t, t.TempDir())
	a.join(s)
	d := a.add(Request{Pack: 1})
	a.until(d.ID, func(d Download) bool { return d.Received > 200<<10 })
	if err := a.Pause(d.ID); err != nil {
		t.Fatal(err)
	}
	p := a.wait(d.ID, database.Paused)
	if p.Received < 200<<10 || len(a.files("incomplete")) == 0 {
		t.Fatalf("paused without its data: %+v", p)
	}
	if err := a.Resume(d.ID); err != nil {
		t.Fatal(err)
	}
	done := a.wait(d.ID, database.Completed, database.Failed)
	a.check(done, sim.Seeded(1, 1<<20))
	if !resumed(b0) {
		t.Error("it started over")
	}

	c := a.add(Request{Pack: 2})
	a.until(c.ID, func(d Download) bool { return d.Received > 0 })
	if err := a.Cancel(c.ID); err != nil {
		t.Fatal(err)
	}
	a.wait(c.ID, database.Cancelled)
	if l := a.files("incomplete"); len(l) > 0 {
		t.Errorf("cancelling left %v", l)
	}
	if err := a.Pause(c.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("pausing a cancelled download: %v", err)
	}

	r := a.add(Request{Pack: 3})
	a.until(r.ID, func(d Download) bool { return d.Received > 0 })
	if err := a.Remove(t.Context(), r.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.Get(r.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a removed download: %v", err)
	}
	if l := a.files("incomplete"); len(l) > 0 {
		t.Errorf("removing left %v", l)
	}
}

func resumed(b *sim.Bot) bool {
	for _, e := range b.Trace() {
		if e.Kind == "resume" {
			return true
		}
	}
	return false
}

func logText(l []database.LogEntry) string {
	var b strings.Builder
	for _, e := range l {
		b.WriteString(e.Text + "\n")
	}
	return b.String()
}

func TestRestart(t *testing.T) {
	s := server(t)
	b0 := bot(t, s, sim.BotConfig{Slots: 4, Faults: []sim.Fault{{Kind: sim.FaultSlow, N: 16 << 10, Delay: 25 * time.Millisecond}}})
	dir := t.TempDir()
	a := start(t, dir)
	a.join(s)
	d := a.add(Request{Pack: 1})
	a.until(d.ID, func(d Download) bool { return d.Received > 200<<10 })
	paused := a.add(Request{Pack: 2, Paused: true})
	a.stop()

	b := start(t, dir)
	b.check(b.wait(d.ID, database.Completed, database.Failed), sim.Seeded(1, 1<<20))
	if !resumed(b0) {
		t.Error("it started over")
	}
	if p := b.wait(paused.ID, database.Paused); p.Attempts != 0 {
		t.Errorf("a paused download ran: %+v", p)
	}
}

// TestSettle covers a crash on either side of the move into place.
func TestSettle(t *testing.T) {
	for _, where := range []string{"before", "after", "copied", "taken", "twin"} {
		t.Run(where, func(t *testing.T) {
			s := server(t)
			bot(t, s, sim.BotConfig{Packs: []sim.Pack{}})
			a := start(t, t.TempDir())
			a.join(s)
			d := a.add(Request{Pack: 9, Paused: true})
			raw := d.Download
			raw.File, raw.Size, raw.Status = "whole.bin", 5, database.Paused
			in := filepath.Join(a.dir, "incomplete", a.net)
			os.MkdirAll(in, 0o755)
			if where != "after" {
				os.WriteFile(filepath.Join(in, "whole.bin"), []byte("12345"), 0o644)
			}
			if where != "before" {
				raw.Path = "whole.bin"
				there := "12345"
				if where == "taken" { // by another file of the same size
					there = "other"
				}
				os.WriteFile(filepath.Join(a.dir, "complete", "whole.bin"), []byte(there), 0o644)
			}
			if where == "twin" { // the same file, moved by a download that didn't finish
				e := a.add(Request{Pack: 8, Paused: true}).Download
				e.Path = raw.Path
				if err := a.db.SaveDownload(e); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.db.SaveDownload(raw); err != nil {
				t.Fatal(err)
			}
			if err := a.Resume(d.ID); err != nil {
				t.Fatal(err)
			}
			got := a.wait(d.ID, database.Completed, database.Failed)
			want, left := "whole.bin", 1
			if where == "taken" || where == "twin" {
				want, left = "whole (1).bin", 2
			}
			if b, _ := os.ReadFile(got.FullPath); got.Path != want || string(b) != "12345" {
				t.Errorf("%q in %+v", b, got)
			}
			if l := append(a.files("complete"), a.files("incomplete")...); len(l) != left {
				t.Errorf("files: %v", l)
			}
		})
	}
}

func TestFailures(t *testing.T) {
	s := server(t)
	bot(t, s, sim.BotConfig{})
	a := start(t, t.TempDir())
	a.join(s)
	if d := a.wait(a.add(Request{Pack: 99}).ID, database.Failed); d.Error != "invalid_pack" || d.Reason == "" {
		t.Errorf("a pack that isn't there: %q %q", d.Error, d.Reason)
	}
	for _, q := range []Request{{Bot: "Bot", Pack: 1}, {NetworkID: a.net, Bot: "a b", Pack: 1}, {NetworkID: a.net, Bot: "Bot"},
		{NetworkID: a.net, Bot: "Bot", Pack: 1, Category: "nope"}, {NetworkID: a.net, Bot: "Bot", Pack: 1, Folder: "../up"},
		{NetworkID: a.net, Bot: "Bot", Pack: 1, Channel: "#a,#b"}, {NetworkID: a.net, Bot: "Bot", Pack: 1, Priority: 2}} {
		if _, _, err := a.Add(q); !errors.Is(err, ErrInvalid) {
			t.Errorf("Add(%+v): %v", q, err)
		}
	}
}

// A broken connection is retried, and goes on where it stopped.
func TestRetry(t *testing.T) {
	s := server(t)
	bot(t, s, sim.BotConfig{Faults: []sim.Fault{{Kind: sim.FaultResetAt, Offset: 300 << 10, Attempt: 1}}})
	a := start(t, t.TempDir())
	a.join(s)
	d := a.wait(a.add(Request{Pack: 1}).ID, database.Completed, database.Failed)
	a.check(d, sim.Seeded(1, 1<<20))
	if d.Attempts < 2 {
		t.Errorf("finished in %d attempts", d.Attempts)
	}
}

func TestNetworkStates(t *testing.T) {
	s := server(t)
	bot(t, s, sim.BotConfig{})
	a := start(t, t.TempDir())
	n := network(t, s)
	n.Enabled = false
	id, err := a.SaveNetwork(n)
	if err != nil {
		t.Fatal(err)
	}
	a.net, n.ID = id, id
	state := func(want NetworkState) Network {
		t.Helper()
		var v Network
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if v = a.Networks()[0]; v.State == want {
				return v
			}
		}
		t.Fatalf("the network is %+v, want %s", v, want)
		return v
	}
	state(Off)
	d := a.add(Request{Pack: 1})
	a.until(d.ID, func(d Download) bool { return d.Status == database.WaitingNetwork && d.Attention })
	n.Enabled = true
	if _, err := a.SaveNetwork(n); err != nil {
		t.Fatal(err)
	}
	a.wait(d.ID, database.Completed)
	if v := state(Connected); v.CurrentNick != "me" {
		t.Errorf("connected as %q", v.CurrentNick)
	}
	if err := a.Disconnect(id); err != nil {
		t.Fatal(err)
	}
	state(Idle)
	if err := a.Connect(id); err != nil {
		t.Fatal(err)
	}
	state(Connected)
	// A download that names a new channel has the network join it first.
	a.wait(a.add(Request{Pack: 2, Channel: "#new"}).ID, database.Completed)
	if !s.InChannel("#new", "me") {
		t.Error("the new channel wasn't joined")
	}
	if err := a.DeleteNetwork(id); err != nil {
		t.Fatal(err)
	}
}

func TestOrder(t *testing.T) {
	s := server(t)
	a := start(t, t.TempDir())
	n := network(t, s)
	n.Enabled = false
	a.net, _ = a.SaveNetwork(n)
	var ids []string
	for i := range 4 {
		ids = append(ids, a.add(Request{Pack: uint32(i + 1)}).ID)
	}
	if err := a.Reorder([]string{ids[2], ids[0]}); err != nil {
		t.Fatal(err)
	}
	if err := a.SetPriority(ids[3], 1); err != nil {
		t.Fatal(err)
	}
	l, err := a.List(database.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{3, 2, 1, 0} {
		if l[i].ID != ids[want] {
			t.Errorf("place %d has pack %d", i, l[i].Pack)
		}
	}
	if _, added, err := a.Add(Request{NetworkID: a.net, Bot: "bOT", Pack: 1}); err != nil || added {
		t.Errorf("the same pack twice: %v %v", added, err)
	}
	if err := a.DeleteNetwork(a.net); !errors.Is(err, ErrConflict) {
		t.Errorf("deleting a network in use: %v", err)
	}
}

func TestSpeedLimit(t *testing.T) {
	s := server(t)
	bot(t, s, sim.BotConfig{})
	a := start(t, t.TempDir())
	set := a.Settings()
	set.SpeedLimit = 512 << 10
	if err := a.SaveSettings(set); err != nil {
		t.Fatal(err)
	}
	a.join(s)
	d := a.add(Request{Pack: 1})
	a.wait(d.ID, database.Downloading)
	began := time.Now()
	a.check(a.wait(d.ID, database.Completed), sim.Seeded(1, 1<<20))
	if took := time.Since(began); took < 1500*time.Millisecond || took > 6*time.Second {
		t.Errorf("1 MiB at 512 KiB/s took %v", took)
	}
}

func TestMoveAcrossFilesystems(t *testing.T) {
	shm, err := os.MkdirTemp("/dev/shm", "xdcc-test-")
	if err != nil {
		t.Skip("no second filesystem")
	}
	t.Cleanup(func() { os.RemoveAll(shm) })
	from, _ := os.OpenRoot(shm)
	defer from.Close()
	root, _ := os.OpenRoot(t.TempDir())
	defer root.Close()
	m := &Manager{complete: root}
	for _, name := range []string{"a.bin", "b.bin"} {
		if err := from.WriteFile(name, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.move(from, "a.bin", "a.bin", "1"); err != nil {
		t.Fatal(err)
	}
	if b, _ := root.ReadFile("a.bin"); string(b) != "a.bin" || regular(from, "a.bin") >= 0 {
		t.Error("not moved")
	}
	// Another download's copy on its way to the same name is left alone.
	if err := root.WriteFile(".2"+copySuffix, []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.move(from, "b.bin", "a.bin", "1"); !errors.Is(err, os.ErrExist) {
		t.Errorf("replacing a file: %v", err)
	}
	if b, _ := root.ReadFile("a.bin"); string(b) != "a.bin" || regular(from, "b.bin") != 5 {
		t.Error("a refused move changed something")
	}
	if b, _ := root.ReadFile(".2" + copySuffix); string(b) != "other" {
		t.Errorf("another download's copy is now %q", b)
	}
}

// A file that is in place stays this download's when the cleanup after the
// move fails.
func TestPlacedButNotCleanedUp(t *testing.T) {
	shm, err := os.MkdirTemp("/dev/shm", "xdcc-test-")
	if err != nil || os.Geteuid() == 0 {
		t.Skip("needs a second filesystem, and a user that permissions stop")
	}
	t.Cleanup(func() { os.Chmod(shm, 0o755); os.RemoveAll(shm) })
	a := start(t, t.TempDir())
	n := network(t, server(t))
	n.Enabled = false
	a.net, _ = a.SaveNetwork(n)
	from, _ := os.OpenRoot(shm)
	defer from.Close()
	if err := errors.Join(from.WriteFile("a.bin", []byte("12345"), 0o644), os.Chmod(shm, 0o555)); err != nil {
		t.Fatal(err)
	}
	d := a.add(Request{Pack: 1}).Download
	d.File, d.Size = "a.bin", 5
	if err := a.publish(&running{d: d}, from, &d); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("publish: %v", err)
	}
	if d.Path != "a.bin" {
		t.Errorf("the path is forgotten: %q", d.Path)
	}
	if ours, err := a.ours(from, &d, true); err != nil || !ours {
		t.Errorf("ours: %v %v", ours, err)
	}
}

// What the user changes while a file is moved into place neither brings the
// old path back nor gets lost.
func TestChangeWhileMoving(t *testing.T) {
	a := start(t, t.TempDir())
	n := network(t, server(t))
	n.Enabled = false
	a.net, _ = a.SaveNetwork(n)
	d := a.add(Request{Pack: 1}).Download
	r := &running{d: d, s: &session{}, done: make(chan struct{})}
	a.mu.Lock()
	a.live[d.ID] = r
	a.mu.Unlock()
	d.Path = "new.bin"
	if err := a.place(r, &d); err != nil {
		t.Fatal(err)
	}
	if err := a.SetPriority(d.ID, 1); err != nil {
		t.Fatal(err)
	}
	if got, err := a.db.Download(d.ID); err != nil || got.Path != "new.bin" {
		t.Errorf("after a change: path %q, %v", got.Path, err)
	}
	a.finish(r, d, nil)
	if got, err := a.db.Download(d.ID); err != nil || got.Path != "new.bin" || got.Priority != 1 || got.Status != database.Completed {
		t.Errorf("finished as %+v, %v", got, err)
	}
}

// A download whose channel can't be saved isn't added at all.
func TestAddIsWhole(t *testing.T) {
	a := start(t, t.TempDir())
	n := network(t, server(t))
	n.Enabled = false
	a.net, _ = a.SaveNetwork(n)
	db, err := sql.Open("sqlite", filepath.Join(a.dir, "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TRIGGER no BEFORE UPDATE ON networks BEGIN SELECT RAISE(FAIL, 'no'); END"); err != nil {
		t.Fatal(err)
	}
	q := Request{NetworkID: a.net, Bot: "Bot", Pack: 1, Channel: "#new"}
	if _, _, err := a.Add(q); err == nil {
		t.Fatal("no error")
	}
	if l, err := a.List(database.Filter{}); err != nil || len(l) != 0 {
		t.Errorf("left %v, %v", l, err)
	}
	if _, err := db.Exec("DROP TRIGGER no"); err != nil {
		t.Fatal(err)
	}
	a.add(q)
	if l := a.Networks()[0].Channels; len(l) != 2 {
		t.Errorf("channels: %v", l)
	}
}

// Of two cancelled downloads of one pack, only one can go on.
func TestResumeTwins(t *testing.T) {
	a := start(t, t.TempDir())
	n := network(t, server(t))
	n.Enabled = false
	a.net, _ = a.SaveNetwork(n)
	var ids []string
	for range 2 {
		id := a.add(Request{Pack: 1}).ID
		if err := a.Cancel(id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for range 50 {
		res := make(chan error, 2)
		for _, id := range ids {
			go func() { res <- a.Resume(id) }()
		}
		if x, y := <-res, <-res; (x == nil) == (y == nil) {
			t.Fatalf("resumed: %v, %v", x, y)
		}
		for _, id := range ids {
			if err := a.Cancel(id); err != nil && !errors.Is(err, ErrConflict) {
				t.Fatal(err)
			}
		}
	}
}

func TestTLSPolicyIsKept(t *testing.T) {
	dir := t.TempDir()
	a := start(t, dir)
	p := ircclient.STSPolicy{Port: 6697, Duration: time.Hour, Expires: time.Now().Add(time.Hour)}
	a.sts.Store("irc.example.net", p)
	a.stop()
	b := start(t, dir)
	if got, ok := b.sts.Load("irc.example.net"); !ok || got.Port != p.Port || got.Duration != p.Duration || !got.Expires.Equal(p.Expires) {
		t.Errorf("after a restart: %+v %v", got, ok)
	}
	if err := b.db.SetValue(stsName("irc.example.net"), "{"); err != nil {
		t.Fatal(err)
	}
	if got, ok := b.sts.Load("irc.example.net"); !ok || got.Port != 6697 || !got.Expires.After(time.Now()) {
		t.Errorf("unreadable: %+v %v", got, ok)
	}
	b.sts.Delete("irc.example.net")
	if _, ok := b.sts.Load("irc.example.net"); ok {
		t.Error("not deleted")
	}
}

func TestCleanFolder(t *testing.T) {
	for in, want := range map[string]string{"": "", "/": "", "a": "a", " /a/b/ ": "a/b"} {
		if got, err := CleanFolder(in); err != nil || got != want {
			t.Errorf("CleanFolder(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"..", "a/../b", "a//b", ".hidden", "a\\b", "a\nb"} {
		if got, err := CleanFolder(in); err == nil {
			t.Errorf("CleanFolder(%q) = %q", in, got)
		}
	}
}
