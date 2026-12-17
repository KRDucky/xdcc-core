// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	xdcc "github.com/KRDucky/xdcc-core"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/link/ircclient"
	"github.com/KRDucky/xdcc-core/policy"
	"github.com/KRDucky/xdcc-core/proto"
)

func runReceiver(args []string) int {
	fset := flag.NewFlagSet("receive", flag.ExitOnError)
	specPath := fset.String("spec", "/out/spec.json", "the run's ReceiverSpec")
	fset.Parse(args)
	var spec ReceiverSpec
	if err := readJSON(*specPath, &spec); err != nil {
		fmt.Fprintln(os.Stderr, "receive:", err)
		return 2
	}
	res := receive(spec)
	path := filepath.Join(spec.OutDir, "result.json")
	if err := writeJSON(path, res); err != nil {
		fmt.Fprintln(os.Stderr, "receive:", err)
		return 2
	}
	chownTree(spec.OutDir, spec.OwnerUID, spec.OwnerGID)
	chownTree(spec.DownloadDir, spec.OwnerUID, spec.OwnerGID)
	if res.Error != "" {
		fmt.Fprintln(os.Stderr, "receive:", res.Error)
		return 1
	}
	return 0
}

func receive(spec ReceiverSpec) (res ReceiverResult) {
	res.Started = time.Now().UTC().Format(time.RFC3339Nano)
	timeout := time.Duration(spec.TimeoutS) * time.Second
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var caps []*capture
	if spec.CaptureIface != "" {
		for _, c := range []struct{ file, filter, snap string }{
			{"irc.pcap", "tcp port 6667", "0"},
			{"dcc.pcap", "tcp and not port 6667", "160"},
		} {
			cp, err := startCapture(spec.CaptureIface, filepath.Join(spec.OutDir, c.file), c.filter, c.snap)
			if err != nil {
				res.Error = err.Error()
				return res
			}
			caps = append(caps, cp)
		}
	}
	defer func() {
		for _, cp := range caps {
			res.Capture = append(res.Capture, cp.stop())
		}
	}()

	logFile, err := os.Create(filepath.Join(spec.OutDir, "receiver.log"))
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer logFile.Close()
	logger := slog.New(slog.NewTextHandler(logFile, &slog.HandlerOptions{Level: slog.LevelDebug}))

	// One library stack per nick: the queue cell needs a second one,
	// because a Client has at most one transfer per bot (the per-bot gate).
	ircCtx, ircStop := context.WithCancel(context.Background())
	var bg sync.WaitGroup
	var stacks []*stack
	defer func() {
		for _, st := range stacks {
			st.shutdown()
		}
		ircStop()
		bg.Wait()
		for _, st := range stacks {
			st.logFile.Close()
		}
	}()
	nicks := []string{spec.Nick}
	if spec.QueueNick != "" {
		nicks = append(nicks, spec.QueueNick)
	}
	for i, nick := range nicks {
		dir, logName := filepath.Join(spec.DownloadDir, nick), "irc.log"
		if i > 0 {
			logName = "irc-" + nick + ".log"
		}
		st, err := newStack(ctx, spec, nick, dir, filepath.Join(spec.OutDir, logName), logger.With("nick", nick))
		if err != nil {
			res.Error = err.Error()
			return res
		}
		stacks = append(stacks, st)
		st.start(ircCtx, &bg)
	}

	bot, err := proto.ParseBotNick([]byte(spec.Bot))
	for _, st := range stacks {
		if err == nil && spec.WaitBot {
			if err = st.rl.waitNick(ctx, spec.Bot); err != nil {
				err = fmt.Errorf("waiting for %s: %w", spec.Bot, err)
			}
		}
	}
	if err != nil {
		res.Error = "bot: " + err.Error()
		return res
	}
	// Requests go out in order. With a second stack, each later pack waits
	// until the previous transfer holds QueueAfter bytes, so that it holds
	// the sender's slot; otherwise until the previous request has gone out.
	// If the previous request failed there is nothing to wait for: its
	// line may never have gone out, and waiting for it would hold the run
	// until its timeout and hide the real error.
	var mu sync.Mutex
	var wg sync.WaitGroup
	var prev *xdcc.Transfer
	for i, pack := range spec.Packs {
		st := stacks[min(i, len(stacks)-1)]
		if i > 0 && prev == nil {
			st.lines.add("#", fmt.Sprintf("requesting pack %d: the previous request failed, not waiting for it", pack))
		} else if i > 0 && len(stacks) > 1 {
			s := waitStatus(ctx, prev, func(s xdcc.Status) bool {
				return s.Progress.Position >= spec.QueueAfter || s.State.Terminal()
			})
			st.lines.add("#", fmt.Sprintf("requesting pack %d while the previous transfer is %v at %d", pack, s.State, s.Progress.Position))
		} else if i > 0 {
			waitRequests(ctx, st.rl, i)
		}
		wg.Add(1)
		started := make(chan *xdcc.Transfer, 1)
		go func() {
			defer wg.Done()
			out := runPack(ctx, st.client, bot, pack, spec, st.lines, st.rl, started)
			for j := range out {
				out[j].Nick = st.nick
				if out[j].Outcome == xdcc.TerminalCompleted.String() && out[j].Path != "" {
					out[j].SHA256, out[j].FileBytes = hashFile(filepath.Join(st.dir, out[j].Path))
				}
			}
			mu.Lock()
			res.Transfers = append(res.Transfers, out...)
			mu.Unlock()
		}()
		prev = <-started
	}
	wg.Wait()
	if spec.QuitTrigger {
		st := stacks[0]
		st.lines.add("#", "quit trigger")
		if err := st.rl.send("PRIVMSG " + spec.Bot + " :quit"); err != nil {
			st.lines.add("#", err.Error())
		}
		time.Sleep(time.Second) // let the line leave before the IRC connection closes
	}
	if ctx.Err() != nil && res.Error == "" {
		res.Error = "run timed out"
	}
	return res
}

// stack is one receiver identity: a Client, the built-in IRC client, and
// the relay between them.
type stack struct {
	nick, dir string
	client    *xdcc.Client
	irc       *ircclient.Client
	rl        *relay
	lines     *lineLog
	logFile   *os.File
}

func newStack(ctx context.Context, spec ReceiverSpec, nick, dir, logPath string, logger *slog.Logger) (*stack, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	lf, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}
	st := &stack{nick: nick, dir: dir, logFile: lf, lines: newLineLog(lf)}
	cfg, err := clientConfig(spec)
	if err != nil {
		return nil, err
	}
	libLink, libHost := link.New(link.Config{})
	ircLink, ircHost := link.New(link.Config{})
	cfg.Link, cfg.DownloadDir = libLink, dir
	if st.client, err = xdcc.NewClient(ctx, cfg); err != nil {
		return nil, fmt.Errorf("NewClient: %w", err)
	}
	var chans []ircclient.Channel
	for _, ch := range spec.Channels {
		chans = append(chans, ircclient.Channel{Name: ch})
	}
	st.irc, err = ircclient.New(ircclient.Config{
		Server: spec.Server, Plaintext: true, Nick: nick, Channels: chans,
		Logger: logger, QuitMessage: "m11 receiver done",
	}, ircHost)
	if err != nil {
		return nil, fmt.Errorf("ircclient.New: %w", err)
	}
	st.rl = newRelay(libHost, ircLink, st.lines, spec.Bot, spec.Style == "ctcp")
	st.rl.onRequest = func(n int) {
		if n == 1 {
			for _, ch := range spec.JoinOnRequest {
				st.lines.add("#", "joining "+ch+" after the first request")
				if err := st.rl.send("JOIN " + ch); err != nil {
					st.lines.add("#", err.Error())
				}
			}
		}
		if n == 2 && spec.ResendTrigger {
			st.lines.add("#", "re-offer trigger")
			if err := st.rl.send("PRIVMSG " + spec.Bot + " :resend"); err != nil {
				st.lines.add("#", err.Error())
			}
		}
	}
	return st, nil
}

func (st *stack) start(ctx context.Context, bg *sync.WaitGroup) {
	bg.Add(2)
	go func() { defer bg.Done(); st.rl.run(ctx) }()
	go func() {
		defer bg.Done()
		if err := st.irc.Run(ctx); err != nil {
			st.lines.add("#", "ircclient: "+err.Error())
		}
	}()
}

func (st *stack) shutdown() {
	sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := st.client.Shutdown(sctx, xdcc.ShutdownGraceful); err != nil {
		st.lines.add("#", "shutdown: "+err.Error())
	}
}

// waitRequests waits until the relay has passed n request lines, so that
// requests reach the sender in order.
func waitRequests(ctx context.Context, rl *relay, n int) {
	for ctx.Err() == nil {
		if rl.requestCount() >= n {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func clientConfig(spec ReceiverSpec) (xdcc.Config, error) {
	var allow []policy.IPPrefix
	for _, s := range spec.Allow {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return xdcc.Config{}, err
		}
		ip, err := policy.NewIPPrefix(p.Addr(), uint8(p.Bits()))
		if err != nil {
			return xdcc.Config{}, err
		}
		allow = append(allow, ip)
	}
	np, err := policy.NewNetPolicy(policy.NetPolicyConfig{Allow: allow})
	if err != nil {
		return xdcc.Config{}, err
	}
	sec := xdcc.SecurityPolicy{Net: np, MaxFileSize: spec.MaxFileSize}
	if spec.Passive {
		adv, err := netip.ParseAddr(spec.Advertise)
		if err != nil {
			return xdcc.Config{}, fmt.Errorf("advertise: %w", err)
		}
		sec.Passive = xdcc.PassivePolicy{Enabled: true, Advertise: adv,
			Ports: xdcc.PortRange{First: spec.PortFirst, Last: spec.PortLast}}
	}
	var ack xdcc.AckPolicy
	switch spec.Ack {
	case "", "auto":
	case "4":
		ack.Width = xdcc.AckWidth4
	case "8":
		ack.Width = xdcc.AckWidth8
	default:
		return xdcc.Config{}, fmt.Errorf("ack %q", spec.Ack)
	}
	style, ok := styles[spec.Style]
	if !ok {
		return xdcc.Config{}, fmt.Errorf("style %q", spec.Style)
	}
	return xdcc.Config{
		Network: "m11", DownloadDir: spec.DownloadDir,
		Security: sec, Ack: ack, XDCCStyle: style,
		MaxConcurrentTransfers: max(1, len(spec.Packs)),
	}, nil
}

// styles are the request forms. "ctcp" writes the default form, and the
// relay wraps it in CTCP markers.
var styles = map[string]proto.XDCCStyle{
	"":      {},
	"upper": {},
	"lower": {Case: proto.XDCCLower},
	"bare":  {PackForm: proto.XDCCPackBare},
	"get":   {Verb: proto.XDCCVerbGet},
	"ctcp":  {},
}

// runPack requests one pack, and for a resume run interrupts the first
// attempt and requests it again. started is closed once the first request
// has been made.
func runPack(ctx context.Context, c *xdcc.Client, bot proto.BotNick, pack uint32, spec ReceiverSpec,
	lines *lineLog, rl *relay, started chan<- *xdcc.Transfer) []TransferResult {
	req := xdcc.NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: pack})
	if spec.InterruptAt == 0 {
		r := runTransfer(ctx, c, req, "only", func(tr *xdcc.Transfer) {
			started <- tr
			if spec.PartAt > 0 && tr != nil {
				go partAt(ctx, tr, spec, rl, lines)
			}
		}, nil)
		r.Pack = pack
		return []TransferResult{r}
	}
	first := runTransfer(ctx, c, req, "first", func(tr *xdcc.Transfer) { started <- tr },
		func(tr *xdcc.Transfer) uint64 {
			s := waitStatus(ctx, tr, func(s xdcc.Status) bool {
				return s.Progress.Position >= spec.InterruptAt || s.State.Terminal()
			})
			lines.add("#", fmt.Sprintf("interrupting at position %d: %v", s.Progress.Position, tr.Cancel()))
			return s.Progress.Position
		})
	first.Pack = pack
	if ctx.Err() != nil {
		return []TransferResult{first}
	}
	time.Sleep(time.Duration(spec.ReRequestDelayMS) * time.Millisecond)
	second := runTransfer(ctx, c, req, "resumed", nil, nil)
	second.Pack = pack
	return []TransferResult{first, second}
}

// partAt leaves every channel once the file holds spec.PartAt bytes.
func partAt(ctx context.Context, tr *xdcc.Transfer, spec ReceiverSpec, rl *relay, lines *lineLog) {
	s := waitStatus(ctx, tr, func(s xdcc.Status) bool {
		return s.Progress.Position >= spec.PartAt || s.State.Terminal()
	})
	if s.State.Terminal() {
		return
	}
	for _, ch := range append(append([]string(nil), spec.Channels...), spec.JoinOnRequest...) {
		lines.add("#", fmt.Sprintf("leaving %s at position %d", ch, s.Progress.Position))
		if err := rl.send("PART " + ch); err != nil {
			lines.add("#", err.Error())
		}
	}
}

// runTransfer makes one request and waits for its outcome. onStart runs
// once the transfer exists; interrupt, if set, runs alongside and returns
// the position at which it cancelled.
func runTransfer(ctx context.Context, c *xdcc.Client, req xdcc.PackRequest, phase string,
	onStart func(*xdcc.Transfer), interrupt func(*xdcc.Transfer) uint64) TransferResult {
	r := TransferResult{Phase: phase}
	t0 := time.Now()
	tr, err := c.Request(ctx, req)
	if onStart != nil {
		onStart(tr) // nil when the request failed
	}
	if err != nil {
		r.Outcome, r.Error = "request-failed", err.Error()
		return r
	}
	evDone := make(chan []EventRecord, 1)
	go func() { evDone <- collectEvents(ctx, tr, t0) }()
	var cut uint64
	if interrupt != nil {
		cut = interrupt(tr)
	}
	out, err := tr.Wait(ctx)
	r.DurationMS = time.Since(t0).Milliseconds()
	if err != nil {
		r.Outcome, r.Error = "wait-ended", err.Error()
		tr.Cancel()
		out, _ = tr.Wait(context.Background())
	}
	r.Events = <-evDone
	r.Position = tr.Status().Progress.Position
	if interrupt != nil {
		r.Position = cut
	}
	if r.Outcome == "" {
		r.Outcome = out.Kind.String()
	}
	switch out.Kind {
	case xdcc.TerminalCompleted:
		cp := out.Completed
		r.Path, r.Size, r.Attempts = cp.Path, cp.Size, cp.Attempts
		r.Integrity, r.Publication = cp.Integrity.String(), cp.Publication.String()
	case xdcc.TerminalFailed:
		if f := out.Failure; f != nil {
			r.ErrorKind, r.Retry = f.Kind.String(), f.Retry.String()
		}
	}
	if e := out.Err(); e != nil && r.Error == "" {
		r.Error = e.Error()
	}
	return r
}

func waitStatus(ctx context.Context, tr *xdcc.Transfer, ok func(xdcc.Status) bool) xdcc.Status {
	w := tr.WatchStatus()
	defer w.Close()
	for {
		s := w.Status()
		if ok(s) || ctx.Err() != nil {
			return s
		}
		select {
		case <-w.Changed():
		case <-ctx.Done():
		}
	}
}

func collectEvents(ctx context.Context, tr *xdcc.Transfer, t0 time.Time) []EventRecord {
	var evs []EventRecord
	for item := range tr.Events(ctx) {
		ms := time.Since(t0).Milliseconds()
		switch item.Kind {
		case xdcc.ItemLagged:
			evs = append(evs, EventRecord{MS: ms, Kind: "lagged", Position: item.Missed})
		case xdcc.ItemEvent:
			ev := item.Event
			er := EventRecord{MS: ms, Kind: strings.ReplaceAll(ev.Kind.String(), " ", "-"), Attempt: ev.Attempt}
			switch ev.Kind {
			case xdcc.EventQueued:
				er.Queue, er.Notice = ev.QueuePosition, string(ev.Notice)
			case xdcc.EventBotNotice:
				er.Notice = string(ev.Notice)
			case xdcc.EventOfferAccepted:
				er.Name, er.Size = ev.Name.String(), ev.Size
			case xdcc.EventOfferRejected:
				er.Cause = ev.Cause.String()
			case xdcc.EventResumeRequested, xdcc.EventResumeAccepted:
				er.Position = ev.Position
			case xdcc.EventConnected, xdcc.EventListening, xdcc.EventSourceMismatch:
				er.Peer = ev.Peer.String()
			case xdcc.EventRetrying:
				er.Cause, er.After = ev.Cause.String(), ev.After.String()
			case xdcc.EventFinished:
				er.Outcome = ev.Outcome.Kind.String()
			}
			evs = append(evs, er)
		}
	}
	return evs
}

func hashFile(path string) (string, int64) {
	f, err := os.Open(path)
	if err != nil {
		return "open: " + err.Error(), -1
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.CopyBuffer(h, f, make([]byte, 4<<20))
	if err != nil {
		return "read: " + err.Error(), n
	}
	return hex.EncodeToString(h.Sum(nil)), n
}

// capture is one tcpdump process.
type capture struct {
	file   string
	cmd    *exec.Cmd
	stderr *strings.Builder
	mu     *sync.Mutex
	done   chan struct{}
}

// startCapture starts tcpdump and waits until it is listening, so that no
// packet of the run is missed.
func startCapture(iface, file, filter, snap string) (*capture, error) {
	cmd := exec.Command("tcpdump", "-i", iface, "-p", "-Z", "root", "-n", "-U", "-s", snap, "-w", file, filter)
	pipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("tcpdump: %w", err)
	}
	c := &capture{file: filepath.Base(file), cmd: cmd, stderr: &strings.Builder{}, mu: &sync.Mutex{}, done: make(chan struct{})}
	listening := make(chan struct{})
	go func() {
		defer close(c.done)
		sc := bufio.NewScanner(pipe)
		var once sync.Once
		for sc.Scan() {
			c.mu.Lock()
			c.stderr.WriteString(sc.Text() + "\n")
			c.mu.Unlock()
			if strings.Contains(sc.Text(), "listening on") {
				once.Do(func() { close(listening) })
			}
		}
	}()
	select {
	case <-listening:
		return c, nil
	case <-c.done:
		cmd.Wait()
		return nil, fmt.Errorf("tcpdump exited: %s", c.stderr.String())
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		cmd.Wait()
		return nil, errors.New("tcpdump did not start listening within 10 s")
	}
}

func (c *capture) stop() CaptureStat {
	time.Sleep(200 * time.Millisecond) // let the last packets reach the file
	c.cmd.Process.Signal(syscall.SIGINT)
	select {
	case <-c.done:
	case <-time.After(10 * time.Second):
		c.cmd.Process.Kill()
	}
	c.cmd.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	return CaptureStat{File: c.file, Stderr: strings.TrimSpace(c.stderr.String()), Started: true}
}

func chownTree(root string, uid, gid int) {
	if uid <= 0 || root == "" {
		return
	}
	filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil {
			os.Lchown(path, uid, gid)
		}
		return nil
	})
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
