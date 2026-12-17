// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"debug/elf"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"
)

// Images reused from E1 (docs/research/e1): the ircd, and the probe image
// as the receiver's base, for its Debian userland and tcpdump.
const (
	ircdImage     = "xdcc-e1-ircd"
	receiverImage = "xdcc-e1-probe"
	channel       = "#m11"
	botNick       = "m11bot"
	senderNick    = "m11snd"
	ircPort       = 6667
)

// irofferBuilds are the iroffer-dinoex versions the harness can build.
var irofferBuilds = map[string]string{
	"3.34":     "daa26c6fb7db7df39c8641754691fa9cfcd93a15", // latest release, tag mod3_34
	"3.35-dev": "c4dbbeeeedcd53dadeb058255d0e85accdad7d82", // E1's pin, unreleased
}

type driver struct {
	ctx                    context.Context
	repo, data, evidence   string
	results                string
	sender, version        string // "iroffer" with its version, or a contract sender
	label                  string // results and evidence name, e.g. iroffer-3.34
	runs, bigRuns          int
	prefix, bin            string
	uid, gid               int
	commit                 string
	dirty                  bool
	senderImage, senderID  string
	senderVersion          string
	session                string // evidence directory of this invocation
	keepData, keepDownload bool
	hashes                 map[string]string
	subnetSeq              int
}

func runDriver(args []string) int {
	fset := flag.NewFlagSet("run", flag.ExitOnError)
	d := &driver{}
	fset.StringVar(&d.sender, "sender", "iroffer", `"iroffer", "ref" (the reference sender), or a directory name under -senders`)
	fset.StringVar(&d.version, "iroffer", "3.34", "iroffer-dinoex build: 3.34 or 3.35-dev")
	cells := fset.String("cells", "all", "comma-separated cell IDs, or all")
	fset.IntVar(&d.runs, "runs", 3, "runs per cell")
	fset.IntVar(&d.bigRuns, "big-runs", 2, "runs per 5 GiB cell")
	fset.StringVar(&d.data, "data", "", "directory for generated files and downloads (needs ~12 GiB for 5 GiB cells)")
	fset.StringVar(&d.evidence, "evidence", "", "evidence root: logs, captures, results per run")
	fset.StringVar(&d.results, "results", "", "JSONL results file, appended to; a CSV is written beside it (default <label>.jsonl in this run's directory under -evidence)")
	senders := fset.String("senders", "", "directory of contract sender images (default docs/research/m11/senders)")
	fset.BoolVar(&d.keepData, "keep-data", false, "keep the 5 GiB file after the run")
	fset.BoolVar(&d.keepDownload, "keep-downloads", false, "keep downloaded files")
	fset.Parse(args)
	if d.data == "" || d.evidence == "" {
		fmt.Fprintln(os.Stderr, "run: -data and -evidence are required")
		return 2
	}
	// Absolute, for the containers' bind mounts and for redact.
	for _, p := range []*string{&d.data, &d.evidence} {
		abs, err := filepath.Abs(*p)
		if err != nil {
			fmt.Fprintln(os.Stderr, "run:", err)
			return 2
		}
		*p = abs
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	d.ctx = ctx
	if err := d.setup(*senders); err != nil {
		fmt.Fprintln(os.Stderr, "run:", err)
		return 2
	}
	selected, err := selectCells(cellsFor(d.sender), *cells)
	if err != nil {
		fmt.Fprintln(os.Stderr, "run:", err)
		return 2
	}
	defer cleanup(d.prefix)
	var all []Record
	bigMade := false
	for _, c := range selected {
		if ctx.Err() != nil {
			break
		}
		if c.big() {
			bigMade = true
		}
		recs, err := d.runCell(c)
		all = append(all, recs...)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cell %s: %v\n", c.ID, err)
		}
	}
	if bigMade && !d.keepData {
		os.Remove(filepath.Join(d.data, "files", file5G.Name))
	}
	summarise(os.Stdout, all)
	fmt.Fprintf(os.Stderr, "records: %s (and .csv)\n", d.results)
	if ctx.Err() != nil {
		return 1
	}
	return 0
}

func (d *driver) setup(senders string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := checkStatic(exe); err != nil {
		return err
	}
	d.bin = exe
	d.uid, d.gid = os.Getuid(), os.Getgid()
	top, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return errors.New("run from inside the xdcc-core repository")
	}
	d.repo = strings.TrimSpace(string(top))
	// The receiver runs this binary, so the library under test is the one
	// it was built from, not the worktree's HEAD now.
	if d.commit, d.dirty = buildRevision(); d.commit == "" {
		return errors.New("the binary carries no VCS revision; build it inside the repository with go build")
	}
	if senders == "" {
		senders = filepath.Join(d.repo, "docs", "research", "m11", "senders")
	}
	var rnd [3]byte
	rand.Read(rnd[:])
	d.prefix = "xdcc-m11h-" + hex.EncodeToString(rnd[:]) + "-"

	for tag, dir := range map[string]string{ircdImage: "ircd", receiverImage: "probe"} {
		if !dockerExists("image", tag) {
			fmt.Fprintf(os.Stderr, "building %s\n", tag)
			if _, err := docker(d.ctx, "build", "-q", "-t", tag, filepath.Join(d.repo, "docs", "research", "e1", dir)); err != nil {
				return err
			}
		}
	}
	switch d.sender {
	case "iroffer":
		commit, ok := irofferBuilds[d.version]
		if !ok {
			return fmt.Errorf("unknown iroffer build %q", d.version)
		}
		d.label = "iroffer-" + d.version
		d.senderImage = "xdcc-m11-iroffer:" + d.version
		if !dockerExists("image", d.senderImage) {
			fmt.Fprintf(os.Stderr, "building %s\n", d.senderImage)
			if _, err := docker(d.ctx, "build", "-q", "--build-arg", "IROFFER_COMMIT="+commit, "-t", d.senderImage,
				filepath.Join(d.repo, "docs", "research", "m11", "iroffer")); err != nil {
				return err
			}
		}
		v, err := docker(d.ctx, "run", "--rm", "--entrypoint", "/usr/local/bin/iroffer", d.senderImage, "-v")
		if err != nil {
			return err
		}
		first, _, _ := strings.Cut(v, "\n")
		d.senderVersion = strings.TrimSpace(first) + " (commit " + commit + ")"
	case "ref":
		d.label = "ref"
		d.senderImage = receiverImage
		d.senderVersion = refVersion
	default:
		dir := filepath.Join(senders, d.sender)
		if _, err := os.Stat(filepath.Join(dir, "Dockerfile")); err != nil && !dockerExists("image", "xdcc-m11-"+d.sender) {
			return fmt.Errorf("sender %q: %w", d.sender, err)
		}
		d.label = d.sender
		// An image built by the senders' own tooling is used as it is.
		d.senderImage = "xdcc-m11-" + d.sender
		if !dockerExists("image", d.senderImage) {
			d.senderImage = "xdcc-m11-sender-" + d.sender
			fmt.Fprintf(os.Stderr, "building %s\n", d.senderImage)
			if _, err := docker(d.ctx, "build", "-q", "-t", d.senderImage, dir); err != nil {
				return err
			}
		}
	}
	d.senderID = imageID(d.senderImage)
	d.session = filepath.Join(d.evidence, d.label, time.Now().UTC().Format("20060102T150405Z"))
	// By default the records go to this invocation's evidence directory,
	// never straight into the committed evidence set: a self-test or a
	// single-cell rerun must not extend docs/research/m11/results by
	// accident. Records of record are copied there deliberately, or written
	// there with an explicit -results (which appends).
	if d.results == "" {
		d.results = filepath.Join(d.session, d.label+".jsonl")
	}
	for _, p := range []string{filepath.Dir(d.results), d.session, filepath.Join(d.data, "files"), filepath.Join(d.data, "dl")} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			return err
		}
	}
	d.hashes = map[string]string{}
	return nil
}

// checkStatic refuses a dynamically linked binary: it runs in a Debian
// container whose C library may differ from the host's.
func checkStatic(path string) error {
	f, err := elf.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			return errors.New("the binary is dynamically linked; build it with CGO_ENABLED=0")
		}
	}
	return nil
}

// cellNet is one cell's network: the ircd at .2, the sender at .3, the
// receiver at .4, in both families.
type cellNet struct {
	name   string
	v4, v6 netip.Prefix
}

func (n cellNet) host(v6 bool, i byte) netip.Addr {
	if v6 {
		b := n.v6.Addr().As16()
		b[15] = i
		return netip.AddrFrom16(b)
	}
	b := n.v4.Addr().As4()
	b[3] = i
	return netip.AddrFrom4(b)
}

// newNetwork creates an internal dual-stack network, trying subnets until
// one is free: other test runs may hold some.
func (d *driver) newNetwork(name string) (cellNet, error) {
	for i := 0; i < 100; i++ {
		d.subnetSeq++
		n := 100 + (d.subnetSeq+int(time.Now().UnixNano()%97))%150
		v4 := netip.MustParsePrefix(fmt.Sprintf("172.30.%d.0/24", n))
		v6 := netip.MustParsePrefix(fmt.Sprintf("fd4d:6d31:0:%x::/64", n))
		_, err := docker(d.ctx, "network", "create", "--internal", "--ipv6",
			"--subnet", v4.String(), "--subnet", v6.String(), name)
		if err == nil {
			return cellNet{name: name, v4: v4, v6: v6}, nil
		}
		if !strings.Contains(err.Error(), "overlap") {
			return cellNet{}, err
		}
	}
	return cellNet{}, errors.New("no free subnet")
}

// irofferConfig writes the bot's configuration for a cell.
func irofferConfig(c Cell, server netip.Addr) string {
	slots, perPerson := c.Bot.Slots, c.Bot.PerPerson
	if slots == 0 {
		slots = 4
	}
	if perPerson == 0 {
		perPerson = 1
	}
	lines := []string{
		"pidfile /tmp/m11.pid", "logfile /logs/bot.log", "statefile /tmp/m11.state", "xdcclistfile /tmp/m11.txt",
		"network local", fmt.Sprintf("server %s %d", server, ircPort), "channel " + channel + " -noannounce",
		"user_nick " + botNick, "user_realname M11 research bot", "user_modes +i", "loginname " + botNick,
		"downloadhost *!*@*", fmt.Sprintf("slotsmax %d", slots), fmt.Sprintf("maxtransfersperperson %d", perPerson), "queuesize 10",
		"nomd5sum", "nocrc32",
	}
	if c.IPv6 {
		lines = append(lines, "local_vhost ::")
	}
	if c.Bot.Passive {
		lines = append(lines, "passive_dcc")
	}
	if c.Bot.Mirc64 {
		lines = append(lines, "mirc_dcc64")
	}
	if c.Bot.Restrict {
		lines = append(lines, "restrictsend")
	}
	if c.Bot.RestrictTimeout > 0 {
		lines = append(lines, fmt.Sprintf("restrictsend_timeout %d", c.Bot.RestrictTimeout))
	}
	if c.Bot.MaxSpeedKB > 0 {
		lines = append(lines, fmt.Sprintf("overallmaxspeed %d", c.Bot.MaxSpeedKB))
	}
	return strings.Join(lines, "\n") + "\n"
}

func (c Cell) senderConfig() string {
	var o []string
	if c.Bot.Passive {
		o = append(o, "passive_dcc")
	}
	if c.Bot.Mirc64 {
		o = append(o, "mirc_dcc64")
	}
	if c.Bot.Slots > 0 {
		o = append(o, fmt.Sprintf("slotsmax %d", c.Bot.Slots))
	}
	if c.Bot.PerPerson > 0 {
		o = append(o, fmt.Sprintf("maxtransfersperperson %d", c.Bot.PerPerson))
	}
	if c.Bot.Restrict {
		o = append(o, "restrictsend")
	}
	if c.Bot.RestrictTimeout > 0 {
		o = append(o, fmt.Sprintf("restrictsend_timeout %d", c.Bot.RestrictTimeout))
	}
	if c.Bot.MaxSpeedKB > 0 {
		o = append(o, fmt.Sprintf("overallmaxspeed %d", c.Bot.MaxSpeedKB))
	}
	if len(o) == 0 {
		return "default"
	}
	return strings.Join(o, ",")
}

// bot is a running iroffer, driven through its console on stdin.
type bot struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	logDir string
	mu     sync.Mutex
	lines  []string // console output
	more   chan struct{}
}

func (d *driver) startBot(c Cell, n cellNet, cellDir string) (*bot, error) {
	logDir := filepath.Join(cellDir, "bot")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return nil, err
	}
	cfg := filepath.Join(logDir, "bot.config")
	if err := os.WriteFile(cfg, []byte(irofferConfig(c, n.host(c.IPv6, 2))), 0o644); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(d.ctx, "docker", "--context", "default", "run", "-i", "--rm",
		"--name", d.prefix+"bot", "--network", n.name,
		"--ip", n.host(false, 3).String(), "--ip6", n.host(true, 3).String(),
		"--user", fmt.Sprintf("%d:%d", d.uid, d.gid),
		"-v", filepath.Join(d.data, "files")+":/data:ro", "-v", logDir+":/logs", "-v", cfg+":/cfg/bot.config:ro",
		d.senderImage)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	b := &bot{cmd: cmd, stdin: stdin, logDir: logDir, more: make(chan struct{}, 1)}
	go func() {
		f, _ := os.Create(filepath.Join(logDir, "console.log"))
		defer f.Close()
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			fmt.Fprintln(f, sc.Text())
			b.mu.Lock()
			b.lines = append(b.lines, sc.Text())
			b.mu.Unlock()
			select {
			case b.more <- struct{}{}:
			default:
			}
		}
	}()
	// The bot joins its channel about 20 s after registering.
	if err := waitFor(d.ctx, 90*time.Second, func() bool {
		log, _ := os.ReadFile(filepath.Join(logDir, "bot.log"))
		return strings.Contains(string(log), "Joined "+strings.ToUpper(channel))
	}); err != nil {
		b.stop()
		return nil, fmt.Errorf("bot did not join: %w", err)
	}
	return b, nil
}

var addedRE = regexp.MustCompile(`Added: \[Pack (\d+)\] \[File /data/(.*)\]`)

// add adds files through the console and returns each one's pack number,
// or 0 for a file the bot refused, with the bot's answer.
func (b *bot) add(ctx context.Context, files []DataFile) (map[string]uint32, map[string]string, error) {
	packs, answers := map[string]uint32{}, map[string]string{}
	for _, f := range files {
		if _, ok := answers[f.Name]; ok {
			continue
		}
		b.mu.Lock()
		from := len(b.lines)
		b.mu.Unlock()
		if _, err := fmt.Fprintf(b.stdin, "ADD /data/%s\n", f.Name); err != nil {
			return nil, nil, err
		}
		err := waitFor(ctx, 20*time.Second, func() bool {
			b.mu.Lock()
			defer b.mu.Unlock()
			for _, l := range b.lines[from:] {
				if m := addedRE.FindStringSubmatch(l); m != nil && m[2] == f.Name {
					n, _ := strconv.Atoi(m[1])
					packs[f.Name], answers[f.Name] = uint32(n), strings.TrimPrefix(l, "** ")
					return true
				}
				if strings.Contains(l, f.Name) && (strings.Contains(l, "size of 0") || strings.Contains(l, "too large") ||
					strings.Contains(l, "Cant Access") || strings.Contains(l, "already")) {
					answers[f.Name] = strings.TrimPrefix(l, "** ")
					return true
				}
			}
			return false
		})
		if err != nil {
			return nil, nil, fmt.Errorf("ADD %s: no answer", f.Name)
		}
	}
	return packs, answers, nil
}

// stop closes the console, which shuts the bot down, and waits.
func (b *bot) stop() {
	b.stdin.Close()
	done := make(chan struct{})
	go func() { b.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		b.cmd.Process.Kill()
		<-done
	}
}

func waitFor(ctx context.Context, limit time.Duration, ok func() bool) error {
	end := time.Now().Add(limit)
	for time.Now().Before(end) {
		if ok() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return errors.New("timed out")
}

func (d *driver) runCell(c Cell) ([]Record, error) {
	fmt.Fprintf(os.Stderr, "== cell %s: %s\n", c.ID, c.Desc)
	for _, f := range c.Files {
		sum, err := ensureFile(filepath.Join(d.data, "files"), f)
		if err != nil {
			return nil, err
		}
		d.hashes[f.Name] = sum
	}
	cellDir := filepath.Join(d.session, c.ID)
	if err := os.MkdirAll(cellDir, 0o755); err != nil {
		return nil, err
	}
	n, err := d.newNetwork(d.prefix + "net")
	if err != nil {
		return nil, err
	}
	defer func() {
		docker(context.Background(), "rm", "-f", d.prefix+"ircd")
		docker(context.Background(), "network", "rm", n.name)
	}()
	if _, err := docker(d.ctx, "run", "-d", "--name", d.prefix+"ircd", "--network", n.name,
		"--ip", n.host(false, 2).String(), "--ip6", n.host(true, 2).String(), ircdImage); err != nil {
		return nil, err
	}
	var b *bot
	packs := map[string]uint32{}
	if d.sender == "iroffer" {
		if b, err = d.startBot(c, n, cellDir); err != nil {
			return nil, err
		}
		defer b.stop()
		var answers map[string]string
		if packs, answers, err = b.add(d.ctx, c.Files); err != nil {
			return nil, err
		}
		writeJSON(filepath.Join(cellDir, "bot", "packs.json"), map[string]any{"packs": packs, "answers": answers})
	}
	runs := d.runs
	if c.big() {
		runs = d.bigRuns
	}
	var recs []Record
	for i := 1; i <= runs && d.ctx.Err() == nil; i++ {
		r, err := d.runOne(c, n, cellDir, i, packs, b)
		if err != nil {
			fmt.Fprintf(os.Stderr, "   run %d: harness error: %v\n", i, err)
			r.Notes = strings.TrimSpace(r.Notes + " harness error: " + err.Error())
		}
		fmt.Fprintf(os.Stderr, "   run %d: %s hash=%v %dms %s\n", i, r.Outcome, r.HashMatch, r.DurationMS, r.SenderClose)
		r.Notes = d.redact(r.Notes)
		if err := appendRecord(d.results, r); err != nil {
			return recs, err
		}
		recs = append(recs, r)
	}
	return recs, nil
}

// redact replaces the host directories the harness knows with
// placeholders: the data and evidence roots, the repository, and the home
// directory (for anything else under it).
func (d *driver) redact(s string) string {
	home, _ := os.UserHomeDir()
	return redactPaths(s, []pathRoot{
		{d.data, "<data>"}, {d.evidence, "<evidence>"}, {d.repo, "<repo>"}, {home, "<home>"},
	})
}

func (d *driver) runOne(c Cell, n cellNet, cellDir string, i int, packs map[string]uint32, b *bot) (Record, error) {
	runDir := filepath.Join(cellDir, fmt.Sprintf("run-%d", i))
	outDir := filepath.Join(runDir, "out")
	dlDir := filepath.Join(d.data, "dl", fmt.Sprintf("%s-%s-%d", d.label, c.ID, i))
	// The receiver runs as root and gives its files to the owner only when
	// it ends, so an interrupted session can leave a partial here that
	// RemoveAll cannot delete; the next run would resume from it.
	if err := os.RemoveAll(dlDir); err != nil {
		return Record{}, fmt.Errorf("clear %s (files left by an interrupted run?): %w", dlDir, err)
	}
	for _, p := range []string{outDir, dlDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			return Record{}, err
		}
	}
	if !d.keepDownload {
		defer os.RemoveAll(dlDir)
	}
	nick := fmt.Sprintf("r-%s-%d", c.ID, i)
	if len(nick) > 30 {
		nick = nick[:28] + strconv.Itoa(i)
	}
	rel, _ := filepath.Rel(d.evidence, runDir)
	rec := Record{
		Date: time.Now().UTC().Format(time.RFC3339), LibraryCommit: d.commit, LibraryDirty: d.dirty,
		Sender: d.senderName(), SenderVersion: d.senderVersion, SenderImage: d.senderID, Network: "tier1-docker",
		Cell: c.ID, Run: i, Mode: c.Mode, IP: c.ipFamily(), AckPolicy: ackPolicyName(c.Ack), Style: styleName(c.Style),
		SenderConfig: c.senderConfig(), Expected: c.expect(), Evidence: filepath.ToSlash(rel),
	}
	var names []string
	for _, f := range c.Files {
		names = append(names, f.Name)
		rec.Size += uint64(f.Size)
	}
	rec.File = strings.Join(names, ",")
	if d.sender != "iroffer" {
		rec.SenderConfig = "contract MODE=" + c.Mode
	}

	server := n.host(c.IPv6, 2)
	spec := ReceiverSpec{
		Server: netip.AddrPortFrom(server, ircPort).String(), Nick: nick, Bot: botNick, WaitBot: true,
		Style: c.Style, Passive: c.Mode == "passive", Advertise: n.host(c.IPv6, 4).String(),
		PortFirst: 41000, PortLast: 41009, Allow: []string{n.v4.String(), n.v6.String()}, Ack: c.Ack,
		InterruptAt: c.Interrupt, PartAt: c.PartAt, ReRequestDelayMS: 2000,
		TimeoutS: c.runTimeout(), CaptureIface: "eth0", OwnerUID: d.uid, OwnerGID: d.gid, DownloadDir: "/dl", OutDir: "/out",
	}
	if !c.NoJoin {
		spec.Channels = []string{channel}
	}
	if len(c.Files) > 1 {
		spec.QueueNick, spec.QueueAfter = nick+"q", 8*mib
	}
	if d.sender == "iroffer" {
		next := uint32(len(packs) + 1) // a file the bot refused gets a number it does not have
		for _, f := range c.Files {
			p, ok := packs[f.Name]
			if !ok {
				p = next
			}
			spec.Packs = append(spec.Packs, p)
		}
	} else {
		spec.Bot, spec.Packs, spec.Channels = senderNick, []uint32{1}, nil
		spec.JoinOnRequest = []string{channel}
		spec.ResendTrigger = c.Interrupt > 0
		spec.QuitTrigger = true
	}
	if err := writeJSON(filepath.Join(outDir, "spec.json"), spec); err != nil {
		return rec, err
	}

	var logFrom int64
	if b != nil {
		if st, err := os.Stat(filepath.Join(b.logDir, "bot.log")); err == nil {
			logFrom = st.Size()
		}
	}
	var sender *contractSender
	sndOut := filepath.Join(runDir, "sender")
	if d.sender != "iroffer" {
		var err error
		if sender, err = d.startContractSender(c, n, nick, sndOut, spec.TimeoutS); err != nil {
			return rec, err
		}
	}

	rctx, cancel := context.WithTimeout(d.ctx, time.Duration(spec.TimeoutS+60)*time.Second)
	defer cancel()
	recvName := d.prefix + "recv"
	cmd := exec.CommandContext(rctx, "docker", "--context", "default", "run", "--name", recvName,
		"--network", n.name, "--ip", n.host(false, 4).String(), "--ip6", n.host(true, 4).String(),
		"-v", d.bin+":/opt/interop/interop:ro", "-v", outDir+":/out", "-v", dlDir+":/dl",
		"--entrypoint", "/opt/interop/interop", receiverImage, "receive", "-spec", "/out/spec.json")
	clog, _ := os.Create(filepath.Join(runDir, "receiver-container.log"))
	cmd.Stdout, cmd.Stderr = clog, clog
	// A sender that cannot do the cell exits 3 at once: stop the receiver
	// rather than let it wait for an offer until its timeout. The watcher
	// ends before the sender is read again.
	watchStop, watchEnded := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watchEnded)
		if sender == nil {
			return
		}
		select {
		case code := <-sender.exited:
			sender.code, sender.done = code, true
			if code == exitUnsupported {
				docker(context.Background(), "stop", "-t", "2", recvName)
			}
		case <-watchStop:
		}
	}()
	runErr := cmd.Run()
	close(watchStop)
	<-watchEnded
	clog.Close()
	docker(context.Background(), "rm", "-f", recvName)

	if sender != nil {
		rec.Notes = d.finishContractSender(sender, spec.TimeoutS)
		if v, err := os.ReadFile(filepath.Join(sndOut, "version.txt")); err == nil {
			rec.SenderVersion = strings.TrimSpace(string(v))
			d.senderVersion = rec.SenderVersion
		}
	}
	if b != nil {
		rec.SenderLog = botLines(filepath.Join(b.logDir, "bot.log"), logFrom, nick, filepath.Join(runDir, "bot-lines.txt"))
	}

	if sender != nil && sender.code == exitUnsupported {
		rec.Outcome, rec.Expected, rec.AsExpected = "unsupported", "unsupported", true
		return rec, nil
	}
	var res ReceiverResult
	if err := readJSON(filepath.Join(outDir, "result.json"), &res); err != nil {
		rec.Outcome = "no-result"
		return rec, fmt.Errorf("receiver: %v (container: %v)", err, runErr)
	}
	d.fillRecord(&rec, c, res, outDir, n, spec.Packs)
	if res.Error != "" {
		rec.Notes = strings.TrimSpace(rec.Notes + " receiver: " + res.Error)
	}
	return rec, nil
}

func (d *driver) senderName() string {
	if d.sender == "iroffer" {
		return "iroffer-dinoex"
	}
	return d.sender
}

func ackPolicyName(a string) string {
	if a == "" || a == "auto" {
		return "auto (D9: 4-byte up to 4 GiB, 8-byte above), no initial ACK"
	}
	return a + "-byte, no initial ACK"
}

func styleName(s string) string {
	switch s {
	case "", "upper":
		return "XDCC SEND #n"
	case "lower":
		return "xdcc send #n"
	case "bare":
		return "XDCC SEND n"
	case "get":
		return "XDCC GET #n"
	case "ctcp":
		return "CTCP XDCC SEND #n"
	}
	return s
}

// startContractSender starts a sender container under the contract.
// contractSender is a running contract sender; exited receives its exit
// code once (-1 when it could not be read).
type contractSender struct {
	exited chan int
	code   int
	done   bool
}

// Sender exit codes beyond the contract's 0 and non-zero, agreed with the
// sender images: 3 means the cell's mode is unsupported by the client.
const (
	exitClientFailure = 1
	exitBadEnv        = 2
	exitUnsupported   = 3
	exitCrash         = 4
)

func exitMeaning(code int) string {
	switch code {
	case 0:
		return "ok"
	case exitClientFailure:
		return "client failure"
	case exitBadEnv:
		return "bad environment"
	case exitUnsupported:
		return "unsupported by the client"
	case exitCrash:
		return "crash or hang"
	default:
		return "unknown"
	}
}

func (d *driver) startContractSender(c Cell, n cellNet, target, out string, timeout int) (*contractSender, error) {
	if err := os.MkdirAll(out, 0o777); err != nil {
		return nil, err
	}
	args := []string{"--context", "default", "run", "--name", d.prefix + "snd"}
	if d.sender == "mirc" {
		// mIRC runs as the owner of its Wine prefix, uid 10003, and needs
		// /out writable by it; the files it writes are world-writable.
		os.Chmod(out, 0o777)
		if c.big() {
			// mIRC's default 4096-byte packets give about 2.8 MiB/s under
			// Wine; the senders' own 5 GiB runs used 65536.
			args = append(args, "-e", "MIRC_PACKETSIZE=65536")
		}
	} else {
		args = append(args, "--user", fmt.Sprintf("%d:%d", d.uid, d.gid)) // the owner of /out
	}
	args = append(args,
		"--network", n.name, "--ip", n.host(false, 3).String(), "--ip6", n.host(true, 3).String(),
		"-e", "IRC_HOST="+n.host(c.IPv6, 2).String(), "-e", fmt.Sprintf("IRC_PORT=%d", ircPort),
		"-e", "NICK="+senderNick, "-e", "CHANNEL="+channel, "-e", "TARGET="+target,
		"-e", "FILE=/data/"+c.Files[0].Name, "-e", "MODE="+c.Mode,
		"-e", "DCC_IP="+n.host(c.IPv6, 3).String(), "-e", "DCC_PORTS=40000-40100",
		"-e", fmt.Sprintf("TIMEOUT_S=%d", timeout),
		"-v", filepath.Join(d.data, "files")+":/data:ro", "-v", out+":/out")
	if d.sender == "ref" {
		args = append(args, "-v", d.bin+":/opt/interop/interop:ro", "--entrypoint", "/opt/interop/interop",
			d.senderImage, "refsender")
	} else {
		args = append(args, d.senderImage)
	}
	cmd := exec.CommandContext(d.ctx, "docker", args...)
	f, err := os.Create(filepath.Join(out, "container.log"))
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		f.Close()
		return nil, err
	}
	cs := &contractSender{exited: make(chan int, 1)}
	go func() {
		defer f.Close()
		code := -1
		var ee *exec.ExitError
		switch err := cmd.Wait(); {
		case err == nil:
			code = 0
		case errors.As(err, &ee):
			code = ee.ExitCode()
		}
		cs.exited <- code
	}()
	return cs, nil
}

// finishContractSender waits for the sender to exit, at most its timeout
// plus 30 s, and returns a note with its exit status.
func (d *driver) finishContractSender(cs *contractSender, timeout int) string {
	note := ""
	if !cs.done {
		select {
		case cs.code = <-cs.exited:
		case <-time.After(time.Duration(timeout+30) * time.Second):
			docker(context.Background(), "stop", "-t", "5", d.prefix+"snd")
			cs.code = <-cs.exited
			note = "sender did not exit; stopped; "
		}
		cs.done = true
	}
	docker(context.Background(), "rm", "-f", d.prefix+"snd")
	return note + fmt.Sprintf("sender exit %d (%s)", cs.code, exitMeaning(cs.code))
}

// botLines extracts the bot log lines written since from that mention
// nick, saves them to save, and returns the outcome lines.
func botLines(logPath string, from int64, nick, save string) string {
	f, err := os.Open(logPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	f.Seek(from, io.SeekStart)
	var all, key []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	lower := strings.ToLower(nick)
	for sc.Scan() {
		l := sc.Text()
		if !strings.Contains(strings.ToLower(l), lower) {
			continue
		}
		all = append(all, l)
		for _, k := range []string{"Transfer Completed", "Connection closed", "Closing", "forcing 64bit", "Resumed",
			"Log:", "denied", "Queued", "Removed", "Invalid", "Acknowleged", "known channel", "passive", "Passive"} {
			if strings.Contains(l, k) {
				_, msg, _ := strings.Cut(l, ": ")
				key = append(key, msg)
				break
			}
		}
	}
	os.WriteFile(save, []byte(strings.Join(all, "\n")+"\n"), 0o644)
	return strings.Join(key, " | ")
}

// fillRecord derives the record's outcome fields from the receiver's result
// and the capture. packs are the requested packs, in the order of c.Files.
func (d *driver) fillRecord(rec *Record, c Cell, res ReceiverResult, outDir string, n cellNet, packs []uint32) {
	var outcomes, kinds, events, attempts []string
	final := map[uint32]TransferResult{} // each pack's last phase
	var starts []uint64
	var sumMS, maxMS int64
	for _, t := range res.Transfers {
		o := t.Outcome
		if t.ErrorKind != "" {
			o += "(" + t.ErrorKind + ")"
			kinds = append(kinds, t.ErrorKind)
		}
		outcomes = append(outcomes, t.Phase+":"+o)
		final[t.Pack] = t
		sumMS += t.DurationMS
		maxMS = max(maxMS, t.DurationMS)
		var evk []string
		start, connected := uint64(0), false
		for _, e := range t.Events {
			evk = append(evk, e.Kind)
			switch e.Kind {
			case "resume-accepted":
				start = e.Position
			case "connected":
				connected = true
			}
		}
		events = append(events, t.Phase+"["+strings.Join(evk, " ")+"]")
		attempts = append(attempts, strconv.FormatUint(uint64(t.Attempts), 10))
		for _, e := range t.Events {
			if e.Kind == "queued" && rec.Queued == "" {
				rec.Queued = fmt.Sprintf("position %d", e.Queue)
			}
		}
		switch t.Phase {
		case "resumed":
			rec.Resume = fmt.Sprintf("yes@%d", start)
		case "first":
			rec.InterruptedAt = t.Position
		}
		if connected {
			starts = append(starts, start)
		}
	}
	if rec.Resume == "" {
		rec.Resume = "no"
	}
	rec.Outcome = strings.Join(outcomes, ",")
	rec.ErrorKind = strings.Join(kinds, ",")
	rec.Events = strings.Join(events, " ")
	rec.Attempts = strings.Join(attempts, ",")
	rec.DurationMS = sumMS // phases of one pack run one after the other
	if len(c.Files) > 1 {
		rec.DurationMS = maxMS // queued packs overlap: the last one ended last
	}
	rec.HashMatch, rec.AsExpected = true, true
	for i, f := range c.Files {
		t, ok := final[packs[i]]
		if !ok || t.SHA256 != d.hashes[f.Name] {
			rec.HashMatch = false
		}
		if !ok || t.Outcome != c.expect() {
			rec.AsExpected = false
		}
	}
	// The rate is over the data phase: from the connection to the outcome.
	if t, ok := final[packs[0]]; ok && len(c.Files) == 1 && c.Interrupt == 0 && rec.HashMatch {
		var from, to int64 = -1, -1
		for _, e := range t.Events {
			switch e.Kind {
			case "connected":
				from = e.MS
			case "finished":
				to = e.MS
			}
		}
		if from >= 0 && to > from {
			rec.MBps = float64(rec.Size) / 1e6 / (float64(to-from) / 1000)
		}
	}

	// The capture: one summary per DCC connection.
	pcap := filepath.Join(outDir, "dcc.pcap")
	conns, total, err := summariseDCC(pcap, n.host(c.IPv6, 4), starts)
	if err != nil {
		rec.Notes = strings.TrimSpace(rec.Notes + " capture: " + err.Error())
	} else {
		var widths, closes []string
		for _, cn := range conns {
			widths = append(widths, orDash(ackWidthSeen(cn)))
			cl := "FIN:" + orDash(cn.FirstFIN)
			if cn.RST != "" {
				cl += "+RST:" + cn.RST
			}
			closes = append(closes, cl)
		}
		rec.AckWidthSeen = strings.Join(widths, ",")
		rec.SenderClose = strings.Join(closes, ",")
		writeJSON(filepath.Join(outDir, "dcc-summary.json"), conns)
		if st, err := os.Stat(pcap); err == nil && st.Size() > 64<<20 {
			if err := trimPcap(pcap, filepath.Join(outDir, "dcc-trim.pcap"), total, 40, 120); err == nil {
				os.Remove(pcap)
			}
		}
	}
	for _, cs := range res.Capture {
		for _, l := range strings.Split(cs.Stderr, "\n") {
			if n, rest, ok := strings.Cut(strings.TrimSpace(l), " "); ok && rest == "packets dropped by kernel" && n != "0" {
				rec.Notes = strings.TrimSpace(rec.Notes + " " + cs.File + ": " + l)
			}
		}
	}
	logs, _ := filepath.Glob(filepath.Join(outDir, "irc*.log"))
	var offers, accepts, notices []string
	for _, l := range logs {
		o, a, nt := ircLines(l)
		offers, accepts, notices = appendNonEmpty(offers, o), appendNonEmpty(accepts, a), appendNonEmpty(notices, nt)
	}
	rec.Offers, rec.Accepts, rec.Notices = strings.Join(offers, " | "), strings.Join(accepts, " | "), strings.Join(notices, " | ")
}

func appendNonEmpty(list []string, s string) []string {
	if s == "" {
		return list
	}
	return append(list, s)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// ircLines returns the DCC offers, the RESUME and ACCEPT lines, and the
// notices in a receiver's irc.log, with \x01 shown as ^A.
func ircLines(path string) (offers, accepts, notices string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	var o, a, n []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		fields := strings.SplitN(strings.TrimSpace(sc.Text()), " ", 3)
		if len(fields) < 3 {
			continue
		}
		text, err := strconv.Unquote(fields[2])
		if err != nil {
			continue
		}
		text = strings.ReplaceAll(text, "\x01", "^A")
		mark := fields[1]
		switch {
		case strings.Contains(text, "DCC SEND"):
			o = append(o, mark+" "+text)
		case strings.Contains(text, "DCC RESUME") || strings.Contains(text, "DCC ACCEPT"):
			a = append(a, mark+" "+text)
		case mark == "<" && strings.Contains(text, " NOTICE ") && !strings.HasPrefix(text, ":irc."):
			if _, msg, ok := strings.Cut(text, " :"); ok {
				n = append(n, msg)
			}
		}
	}
	return strings.Join(o, " | "), strings.Join(a, " | "), strings.Join(n, " | ")
}

// summarise prints one line per cell: runs, outcomes and hash matches.
func summarise(w io.Writer, recs []Record) {
	type agg struct {
		runs, expected, hash int
		outcomes             map[string]int
	}
	var order []string
	m := map[string]*agg{}
	for _, r := range recs {
		a := m[r.Cell]
		if a == nil {
			a = &agg{outcomes: map[string]int{}}
			m[r.Cell] = a
			order = append(order, r.Cell)
		}
		a.runs++
		if r.AsExpected {
			a.expected++
		}
		if r.HashMatch {
			a.hash++
		}
		a.outcomes[r.Outcome]++
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "cell\truns\tas expected\thash ok\toutcomes")
	for _, id := range order {
		a := m[id]
		var o []string
		for k, v := range a.outcomes {
			o = append(o, fmt.Sprintf("%dx %s", v, k))
		}
		fmt.Fprintf(tw, "%s\t%d\t%d/%d\t%d/%d\t%s\n", id, a.runs, a.expected, a.runs, a.hash, a.runs, strings.Join(o, "; "))
	}
	tw.Flush()
}

// buildRevision returns the commit this binary was built from and whether
// the build had uncommitted changes (go's vcs.modified, which also counts
// untracked files).
func buildRevision() (commit string, dirty bool) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "", false
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			commit = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	return commit, dirty
}
