// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"bufio"
	"context"
	"crypto/sha256"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/policy"
	"github.com/KRDucky/xdcc-core/proto"
)

// pump is a minimal host: it connects to the simulated server, registers,
// joins, and bridges the socket to a link pair. It answers PING, filters
// outbound items by epoch, and reconnects on Reconnect.
type pump struct {
	t    *testing.T
	addr string
	nick string
	host link.Host

	mu    sync.Mutex
	epoch link.Epoch
	conn  net.Conn
	wg    sync.WaitGroup
	quit  chan struct{}
	sent  []string      // outbound lines written, for assertions
	gate  chan struct{} // the writer reads outbound only while this is closed

	hold sync.Mutex // held by the writer for each line it writes
}

func newPump(t *testing.T, addr, nick string, host link.Host) *pump {
	p := startPump(t, addr, nick, host)
	t.Cleanup(p.close)
	return p
}

// startPump is newPump for a caller that closes the pump itself, such as
// the soak test, which must not pile up cleanups for hours.
func startPump(t *testing.T, addr, nick string, host link.Host) *pump {
	p := &pump{t: t, addr: addr, nick: nick, host: host, quit: make(chan struct{}), gate: make(chan struct{})}
	close(p.gate)
	p.wg.Add(1)
	go p.writer()
	p.connect()
	return p
}

func (p *pump) connect() {
	conn, err := net.Dial("tcp", p.addr)
	if err != nil {
		p.t.Fatal(err)
	}
	p.mu.Lock()
	p.epoch++
	epoch := p.epoch
	p.conn = conn
	p.mu.Unlock()
	conn.Write([]byte("NICK " + p.nick + "\r\nUSER u 0 * :u\r\n"))
	p.wg.Add(1)
	go p.reader(conn, epoch)
}

func (p *pump) reader(conn net.Conn, epoch link.Epoch) {
	defer p.wg.Done()
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 16<<10), link.MaxInboundLineLen+2)
	ctx := context.Background()
	for sc.Scan() {
		raw := sc.Bytes()
		switch {
		case strings.HasPrefix(string(raw), "PING"):
			conn.Write([]byte("PONG" + string(raw[4:]) + "\r\n"))
			continue
		case strings.Contains(string(raw), " 001 "):
			conn.Write([]byte("JOIN #chan\r\n"))
			continue
		case strings.Contains(string(raw), " 366 "):
			p.host.Inbound.Deliver(ctx, link.Event{Kind: link.EventReady, Epoch: epoch,
				OwnNick: []byte(p.nick), CaseMapping: proto.CaseMappingRFC1459})
			continue
		}
		l, err := link.NewInboundLine(raw)
		if err != nil {
			continue
		}
		if p.host.Inbound.Deliver(ctx, link.Event{Kind: link.EventLine, Epoch: epoch, Line: l}) != nil {
			return
		}
	}
	p.host.Inbound.Deliver(ctx, link.Event{Kind: link.EventDown, Epoch: epoch, Reason: link.DownConnectionLost})
}

func (p *pump) writer() {
	defer p.wg.Done()
	for {
		p.mu.Lock()
		gate := p.gate
		p.mu.Unlock()
		<-gate
		it, ok := <-p.host.Outbound.C()
		if !ok {
			return
		}
		p.mu.Lock()
		conn, cur := p.conn, p.epoch
		if it.Epoch == cur {
			p.sent = append(p.sent, string(it.Line.Bytes()))
		}
		p.mu.Unlock()
		if it.Epoch == cur && conn != nil {
			p.hold.Lock()
			conn.Write(it.Line.ToWire())
			p.hold.Unlock()
		}
	}
}

// pause stops the writer reading outbound lines: a host whose IRC
// connection is not draining.
func (p *pump) pause() {
	p.mu.Lock()
	p.gate = make(chan struct{})
	p.mu.Unlock()
}

func (p *pump) resume() {
	p.mu.Lock()
	select {
	case <-p.gate:
	default:
		close(p.gate)
	}
	p.mu.Unlock()
}

// reconnect drops the IRC connection and opens a new one, a new epoch.
func (p *pump) reconnect() {
	p.mu.Lock()
	conn := p.conn
	p.mu.Unlock()
	conn.Close()
	p.connect()
}

func (p *pump) lines() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.sent...)
}

// closeInbound closes the host's inbound side: the library sees a
// permanent EventDown.
func (p *pump) closeInbound() { p.host.Inbound.Close() }

func (p *pump) close() {
	p.mu.Lock()
	conn := p.conn
	p.mu.Unlock()
	if conn != nil {
		conn.Close()
	}
	p.resume()
	p.host.Inbound.Close()
}

// rigHost is what the shared link tests (DEVELOPMENT_PLAN.md §3.6) need
// from the host: the test pump or the built-in IRC client.
type rigHost interface {
	// pause stops writing outbound lines: a connection that is not
	// draining. resume undoes it.
	pause()
	resume()
	// reconnect drops the IRC connection; a new one, a new epoch, follows.
	reconnect()
	// lines returns the lines written to the server so far.
	lines() []string
	// closeInbound ends the host's inbound side for good.
	closeInbound()
}

// hostKind selects the rig's host.
type hostKind uint8

const (
	hostPump    hostKind = iota // the minimal test pump below
	hostBuiltin                 // package link/ircclient
)

func (k hostKind) String() string {
	if k == hostBuiltin {
		return "builtin"
	}
	return "pump"
}

// forEachHost runs a link test against the test pump and against the
// built-in client.
func forEachHost(t *testing.T, test func(*testing.T, hostKind)) {
	for _, k := range []hostKind{hostPump, hostBuiltin} {
		t.Run(k.String(), func(t *testing.T) { test(t, k) })
	}
}

// rig is a simulated network, a bot, a host and a client.
type rig struct {
	t   *testing.T
	srv *sim.Server
	bot *sim.Bot
	p   *pump   // the pump, if the host is hostPump
	h   rigHost // the host
	c   *Client
	dir string
	cfg Config
}

type rigOpt func(*Config)

func loopbackPolicy(t *testing.T) *policy.NetPolicy {
	prefix, err := policy.NewIPPrefix(netip.MustParseAddr("127.0.0.0"), 8)
	if err != nil {
		t.Fatal(err)
	}
	np, err := policy.NewNetPolicy(policy.NetPolicyConfig{Allow: []policy.IPPrefix{prefix}})
	if err != nil {
		t.Fatal(err)
	}
	return np
}

// testDir is a download directory inside a parent of its own, so a test
// that lists the parent (TestContainment) sees only what this test made,
// not other tests or processes sharing TMPDIR.
func testDir(t *testing.T) string {
	parent, err := os.MkdirTemp(os.Getenv("TMPDIR"), "xdcc-engine-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(parent) })
	dir := filepath.Join(parent, "dl")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newRig(t *testing.T, bc sim.BotConfig, opts ...rigOpt) *rig {
	t.Helper()
	return newRigOn(t, hostPump, bc, opts...)
}

// newRigOn is newRig with a chosen host.
func newRigOn(t *testing.T, kind hostKind, bc sim.BotConfig, opts ...rigOpt) *rig {
	t.Helper()
	srv, err := sim.NewServer(sim.ServerConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	if bc.Nick == "" {
		bc.Nick = "Bot"
	}
	if bc.Channels == nil {
		bc.Channels = []string{"#chan"}
	}
	if bc.ConnectWait == 0 {
		bc.ConnectWait = 5 * time.Second
	}
	if bc.IdleTimeout == 0 {
		bc.IdleTimeout = 5 * time.Second
	}
	if bc.Packs == nil {
		bc.Packs = []sim.Pack{{Number: 1, Name: "file.bin", Content: sim.Seeded(1, 300_000)}}
	}
	bot, err := sim.NewBot(srv, bc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bot.Stop)
	r := &rig{t: t, srv: srv, bot: bot, dir: testDir(t)}
	irc, host := link.New(link.Config{})
	r.cfg = Config{
		Link: irc, Network: "sim", DownloadDir: r.dir,
		Security: SecurityPolicy{Net: loopbackPolicy(t)},
		Timeouts: Timeouts{Offer: 5 * time.Second, Connect: 5 * time.Second, Stall: 5 * time.Second,
			DrainGrace: time.Second, Accept: 5 * time.Second},
		Retry:            RetryPolicy{Base: 50 * time.Millisecond, Cap: 200 * time.Millisecond, MaxAttempts: 5, ProgressReset: 1, AfterDelayBase: 100 * time.Millisecond},
		ShutdownDeadline: 5 * time.Second,
	}
	for _, o := range opts {
		o(&r.cfg)
	}
	c, err := NewClient(context.Background(), r.cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.c = c
	t.Cleanup(func() { c.Shutdown(context.Background(), ShutdownGraceful) })
	if kind == hostBuiltin {
		r.h = startBuiltin(t, srv.Addr(), "me", host)
	} else {
		r.p = newPump(t, srv.Addr(), "me", host)
		r.h = r.p
	}
	return r
}

// second is another client on the same download directory, with its own
// IRC connection: a second process.
func (r *rig) second(nick string) *Client {
	irc, host := link.New(link.Config{})
	cfg := r.cfg
	cfg.Link, cfg.failpoints, cfg.taskHook = irc, nil, nil
	c, err := NewClient(context.Background(), cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { c.Shutdown(context.Background(), ShutdownGraceful) })
	newPump(r.t, r.srv.Addr(), nick, host)
	return c
}

// watch requests a pack and collects its events. The request goes out only
// once the subscriptions are there, also those that also makes, so the bot's
// answer can't come before them. It needs the pump.
func (r *rig) watch(pack uint32, also ...func(*Transfer)) (*Transfer, <-chan []EventItem) {
	r.t.Helper()
	r.p.hold.Lock()
	defer r.p.hold.Unlock()
	tr := r.request(pack)
	for _, f := range also {
		f(tr)
	}
	return tr, collect(tr)
}

func (r *rig) request(pack uint32, mods ...func(PackRequest) PackRequest) *Transfer {
	r.t.Helper()
	bot, err := proto.ParseBotNick([]byte("Bot"))
	if err != nil {
		r.t.Fatal(err)
	}
	req := NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: pack})
	for _, m := range mods {
		req = m(req)
	}
	tr, err := r.c.Request(context.Background(), req)
	if err != nil {
		r.t.Fatal(err)
	}
	return tr
}

func wait(t *testing.T, tr *Transfer, d time.Duration) TerminalState {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	o, err := tr.Wait(ctx)
	if err != nil {
		t.Fatalf("no outcome: %v, status %+v", err, tr.Status())
	}
	return o
}

func (r *rig) mustComplete(tr *Transfer, content sim.Content) TerminalState {
	r.t.Helper()
	o := wait(r.t, tr, 30*time.Second)
	if o.Kind != TerminalCompleted {
		r.t.Fatalf("outcome %v: %v", o.Kind, o.Err())
	}
	data, err := os.ReadFile(filepath.Join(r.dir, o.Completed.Path))
	if err != nil {
		r.t.Fatal(err)
	}
	if sha256.Sum256(data) != content.SHA256() || uint64(len(data)) != content.Size() {
		r.t.Fatalf("content differs: %d bytes", len(data))
	}
	return o
}

// botEnded waits until the bot has ended n transfers. A transfer the client
// cancelled can stay open on the bot for a moment, and iroffer answers a
// new request for the same pack meanwhile with "You already requested that
// pack" (AlreadyRequested), as the simulator does.
func (r *rig) botEnded(n int) {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		ended := 0
		for _, e := range r.bot.Trace() {
			if e.Kind == "end" {
				ended++
			}
		}
		if ended >= n {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("the bot ended %d transfers, want %d", ended, n)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// drained waits until the session has handled every line the server sent
// before now: the pump answers a PING only after delivering what came
// before it, and the session takes the next request only after the line it
// is handling. Lines injected earlier can then no longer reach a transfer
// requested later.
func (r *rig) drained(token string) {
	r.t.Helper()
	if !r.srv.InjectRaw("me", []byte("PING :"+token+"\r\n")) {
		r.t.Fatal("no client to ping")
	}
	deadline := time.Now().Add(10 * time.Second)
	for ponged := false; !ponged || len(r.c.sess.l.Events()) > 0; {
		ponged = ponged || r.srv.Ponged(token) // consumes the PONG: test once
		if time.Now().After(deadline) {
			r.t.Fatalf("lines before %q were never handled", token)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (r *rig) listing() []string {
	ents, _ := os.ReadDir(r.dir)
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}
