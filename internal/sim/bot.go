// SPDX-License-Identifier: GPL-3.0-or-later

package sim

import (
	"crypto/md5"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Pack is one file a bot serves.
type Pack struct {
	Number  int
	Name    string
	Content Content
}

// BotConfig configures a bot. Zero values take the iroffer defaults of
// PROTOCOL_SPEC.md §12 where one exists.
type BotConfig struct {
	Nick     string
	Profile  Profile
	Packs    []Pack
	Channels []string
	Seed     uint64

	// Slots is the number of simultaneous transfers; more requests queue
	// [I1, §6 "Queued"]. 0 means 1. Spec1994 ignores it: no queue.
	Slots int
	// Passive makes every offer passive, as iroffer's passive_dcc [I1, §8].
	Passive bool
	// PassiveSource is the local address passive connections come from;
	// zero lets the system choose. On Linux any 127.0.0.0/8 address works
	// on loopback, which lets a test connect from an unexpected source. It
	// applies to receivers of its own family only: a socket cannot bind
	// one family and connect to the other, so other receivers are dialed
	// from an address the system chooses.
	PassiveSource netip.Addr
	// SpacesInFilenames sends spaces, quoted, instead of '_' [I1 §7.3].
	SpacesInFilenames bool
	// Mirc64 forces 8-byte ACK frames for files over 32 bits, as
	// iroffer's mirc_dcc64 [I1 §11.3].
	Mirc64 bool
	// RequireChannel refuses requests from nicks not in a bot channel, and
	// closes a transfer when its nick leaves, as iroffer's restrictsend
	// [I1 §6 "Denied", §12].
	RequireChannel bool
	// Host is the address the bot listens on and advertises, default
	// 127.0.0.1.
	Host string

	ConnectWait time.Duration // waiting for the receiver, default 180 s [I1 §12]
	IdleTimeout time.Duration // no contact during a transfer, default 180 s [I1 §12]
	// Reminders are the times, while waiting for a connection, at which the
	// "DCC pending" notice repeats, default 30, 90, 150 s [I1 §12].
	Reminders []time.Duration

	Faults []Fault
	// TraceAcks records every ACK value the bot decodes.
	TraceAcks bool

	// The options below model what iroffer-dinoex 3.34 did in the M11
	// Tier 1 runs where it differs from the profile above
	// (docs/M11_REPORT.md). They are off by default, so earlier scenarios
	// keep their meaning.

	// OutputLag delays every line the bot sends, in order. iroffer paces
	// its output: in M11 its notices reached the receiver seconds after the
	// event they report, behind replies to requests made since.
	OutputLag time.Duration
	// CloseNotices sends "** Closing Connection: <reason>" for every
	// transfer that ends early, as iroffer's t_closeconn does, and answers
	// XDCC CANCEL with no transfer "You don't have a transfer running".
	CloseNotices bool
	// Texts34 uses iroffer 3.34's notice texts: the size suffix of
	// "Sending you pack", the "** All Slots Full, " prefix of the queue
	// notice, "Transfer Completed" with time and rate instead of the
	// md5sum, and its refusal of a RESUME past the end.
	Texts34 bool
	// ReOfferAfter repeats the offer of a transfer nobody has connected to
	// once, this long after the first, as iroffer did after 30 s in M11.
	ReOfferAfter time.Duration
	// ReusePort listens for every active transfer on the port of the
	// first, when it is free, as a sender with one fixed DCC port does
	// (mIRC in M11): a new transfer's offer can equal an old one's.
	ReusePort bool
	// RefuseEmpty refuses zero-byte packs as unknown pack numbers: iroffer
	// will not add an empty file, so it is never offered.
	RefuseEmpty bool
	// RestrictTimeout, with RequireChannel, closes a transfer whose nick
	// left the bot channels only once it has been gone this long, as
	// iroffer's restrictsend_timeout (default 300 s, checked once a
	// minute). Zero closes at once, as before.
	RestrictTimeout time.Duration
}

// AckReport is what the sender believed about a transfer's ACKs when it
// ended: the three columns of PROTOCOL_SPEC.md §11.3, and more.
type AckReport struct {
	Transfer int    // the transfer's id, as in the trace
	Attempt  int    // counted from 1 per nick and pack, as Fault.Attempt
	Start    uint64 // the resume position, 0 for a fresh transfer
	Sent     uint64 // bytes written in this transfer
	Size     uint64
	Acked    uint64 // the high-water mark at the end: iroffer's lastack
	// GuessedWide: the first 4-byte value made the sender switch to
	// 8-byte frames (B2), the "Forced 8-byte" column. It stays false when
	// Mirc64 configured the width.
	GuessedWide bool
	Wide        bool // the sender read 8-byte frames at the end
	// Early: the high-water mark reached the size before the receiver
	// could have received it all, the "lastack >= size too early" column.
	Early  bool
	Reason string // why the transfer ended, as in the trace's "end" event
}

// FinalCorrect reports whether the sender's final state was right, the
// "Final state correct" column of §11.3: lastack equals the size.
func (r AckReport) FinalCorrect() bool { return r.Acked == r.Size }

// Event is one entry in a bot's trace.
type Event struct {
	Kind string // "recv", "send", "listen", "connect", "resume", "data", "ack", "end"
	Text string
}

func (e Event) String() string { return e.Kind + " " + e.Text }

// Bot is a scriptable XDCC bot attached to a Server.
type Bot struct {
	cfg    BotConfig
	srv    *Server
	rng    *rand.Rand
	inbox  chan any
	done   chan struct{}
	exited chan struct{}
	stop   sync.Once
	port   int // the first active transfer's port, for ReusePort

	mu    sync.Mutex
	trace []Event
	acks  []AckReport

	lagged chan laggedLine // OutputLag's queue, nil without a lag

	// actor state
	nextID    int
	transfers []*transfer
	queue     []*request
	attempts  map[string]int // folded nick + pack -> transfers started
}

type request struct {
	nick string
	pack *Pack
}

type laggedLine struct {
	line string
	at   time.Time
}

// restrictCheck is posted RestrictTimeout after nick left the channels.
type restrictCheck struct{ nick string }

// lateLine is a line posted to be sent later (FaultLateAccept,
// FaultResumeNotice).
type lateLine struct{ line string }

// reOffer is posted ReOfferAfter after a transfer's offer.
type reOffer struct {
	t    *transfer
	host netip.Addr
}

// NewBot creates a bot and attaches it to srv.
func NewBot(srv *Server, cfg BotConfig) (*Bot, error) {
	if cfg.Slots <= 0 {
		cfg.Slots = 1
	}
	if cfg.Host == "" {
		cfg.Host = "127.0.0.1"
	}
	if cfg.ConnectWait <= 0 {
		cfg.ConnectWait = 180 * time.Second
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 180 * time.Second
	}
	if cfg.Reminders == nil {
		cfg.Reminders = []time.Duration{30 * time.Second, 90 * time.Second, 150 * time.Second}
	}
	b := &Bot{
		cfg: cfg, srv: srv,
		rng:      rand.New(rand.NewPCG(cfg.Seed, 0x5eed)),
		inbox:    make(chan any, 1024),
		done:     make(chan struct{}),
		exited:   make(chan struct{}),
		attempts: map[string]int{},
		nextID:   1,
	}
	if err := srv.attach(b); err != nil {
		return nil, err
	}
	if cfg.OutputLag > 0 {
		b.lagged = make(chan laggedLine, 4096)
		go b.drainLagged()
	}
	go b.run()
	return b, nil
}

// drainLagged delivers lagged lines in order, each OutputLag after it was
// sent.
func (b *Bot) drainLagged() {
	for {
		select {
		case <-b.done:
			return
		case l := <-b.lagged:
			if d := time.Until(l.at); d > 0 {
				select {
				case <-b.done:
					return
				case <-time.After(d):
				}
			}
			b.srv.fromBot(b, l.line)
		}
	}
}

// Stop ends the bot and its transfers and waits for the actor to exit.
func (b *Bot) Stop() {
	b.stop.Do(func() { close(b.done) })
	<-b.exited
}

// Trace returns a copy of the bot's trace.
func (b *Bot) Trace() []Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Event(nil), b.trace...)
}

// AckReports returns a copy of the ACK reports of the transfers that have
// ended, in the order they ended.
func (b *Bot) AckReports() []AckReport {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]AckReport(nil), b.acks...)
}

func (b *Bot) record(kind, text string) {
	b.mu.Lock()
	b.trace = append(b.trace, Event{kind, text})
	b.mu.Unlock()
}

// ircIn is called by the server with a line addressed to the bot.
func (b *Bot) ircIn(line []byte) {
	select {
	case b.inbox <- line:
	case <-b.done:
	}
}

func (b *Bot) post(ev any) {
	select {
	case b.inbox <- ev:
	case <-b.done:
	}
}

func (b *Bot) send(line string) {
	b.record("send", line)
	if b.lagged != nil && !strings.HasPrefix(line, "QUIT ") {
		select {
		case b.lagged <- laggedLine{line, time.Now().Add(b.cfg.OutputLag)}:
		case <-b.done:
		}
		return
	}
	b.srv.fromBot(b, line)
}

func (b *Bot) notice(nick, text string) {
	if b.cfg.Profile == Spec1994 {
		return // the 1994 protocol has no bot notices
	}
	b.send("NOTICE " + nick + " :" + text)
}

func (b *Bot) run() {
	defer close(b.exited)
	for {
		select {
		case <-b.done:
			for _, t := range b.transfers {
				t.abort()
			}
			for _, t := range b.transfers {
				<-t.finished
			}
			// Leave the server, so the nick and channels are free for a
			// replacement bot. A bot that already quit is not found.
			b.send("QUIT :Bot stopped")
			return
		case ev := <-b.inbox:
			switch ev := ev.(type) {
			case []byte:
				b.handleLine(ev)
			case transferEvent:
				b.handleTransfer(ev)
			case restrictCheck:
				b.closeAway(ev.nick)
			case reOffer:
				b.repeatOffer(ev.t, ev.host)
			case lateLine:
				b.send(ev.line)
			}
		}
	}
}

func (b *Bot) handleLine(line []byte) {
	m := parseLine(line)
	b.record("recv", string(line))
	nick := nickOf(m.prefix)
	switch m.command {
	case "PRIVMSG":
		if fold(m.param(0)) != fold(b.cfg.Nick) {
			return
		}
		text := m.param(1)
		if body, ok := ctcp(text); ok {
			b.handleCTCP(nick, body)
			return
		}
		b.handleCommand(nick, text)
	case "PART", "QUIT", "KICK":
		gone := nick
		if m.command == "KICK" {
			gone = m.param(1)
		}
		if b.cfg.RequireChannel && b.cfg.Profile == IrofferLike {
			if d := b.cfg.RestrictTimeout; d > 0 {
				time.AfterFunc(d, func() { b.post(restrictCheck{gone}) })
				return
			}
			b.closeAway(gone)
		}
	}
}

// repeatOffer sends a transfer's offer again if it is still waiting.
func (b *Bot) repeatOffer(t *transfer, host netip.Addr) {
	if t.closing {
		return
	}
	t.mu.Lock()
	started := t.started
	t.mu.Unlock()
	for _, x := range b.transfers {
		if x == t && !started {
			b.record("reoffer", fmt.Sprintf("#%d", t.id))
			b.offer(t, host, t.size)
			return
		}
	}
}

// busySlots counts the transfers holding a slot: a closed one is done.
func (b *Bot) busySlots() int {
	n := 0
	for _, t := range b.transfers {
		if !t.closing {
			n++
		}
	}
	return n
}

// closeAway closes the transfers of a nick that is in no bot channel.
func (b *Bot) closeAway(nick string) {
	for _, t := range b.transfers {
		if fold(t.nick) == fold(nick) && !b.inBotChannel(nick) && !t.closing {
			t.closing = true
			b.notice(t.nick, "** Closing Connection: You are no longer on a known channel")
			t.abort()
		}
	}
}

func (b *Bot) inBotChannel(nick string) bool {
	for _, ch := range b.cfg.Channels {
		if b.srv.InChannel(ch, nick) {
			return true
		}
	}
	return false
}

// handleCommand handles a plain-text XDCC command. iroffer accepts XDCC and
// its alias CDCC as plain text or as a CTCP tag, and upper-cases the command
// [I1, §4, §5].
func (b *Bot) handleCommand(nick, text string) {
	f := strings.Fields(text)
	if len(f) < 2 {
		return
	}
	tag := strings.ToUpper(f[0])
	if tag != "XDCC" && !(tag == "CDCC" && b.cfg.Profile == IrofferLike) {
		return
	}
	switch strings.ToUpper(f[1]) {
	case "SEND", "GET":
		if len(f) < 3 {
			b.notice(nick, "** Invalid Pack Number, Try Again")
			return
		}
		b.requestPack(nick, f[2])
	case "CANCEL":
		found := false
		for _, t := range b.transfers {
			if fold(t.nick) == fold(nick) && !t.closing {
				found = true
				t.closing = true
				if b.cfg.CloseNotices {
					// iroffer's t_closeconn tells the nick at once.
					b.notice(nick, "** Closing Connection: Transfer canceled by user")
				}
				t.abort()
			}
		}
		if !found && b.cfg.CloseNotices {
			b.notice(nick, "You don't have a transfer running")
		}
	case "REMOVE":
		// XDCC REMOVE [n]: with a pack number, only that pack leaves the
		// queue; without one, all of the nick's requests do.
		only := -1
		if len(f) >= 3 {
			n, err := strconv.Atoi(strings.TrimPrefix(f[2], "#"))
			if err != nil {
				return
			}
			only = n
		}
		kept := b.queue[:0]
		for _, q := range b.queue {
			if fold(q.nick) != fold(nick) || (only >= 0 && q.pack.Number != only) {
				kept = append(kept, q)
			}
		}
		b.queue = kept
	case "OPTION":
		// Accepted and ignored: per-nick options are not modelled beyond
		// the bot-wide Passive setting.
	}
}

func (b *Bot) handleCTCP(nick, body string) {
	f := strings.Fields(body)
	if len(f) == 0 {
		return
	}
	switch strings.ToUpper(f[0]) {
	case "XDCC", "CDCC":
		b.handleCommand(nick, body)
	case "DCC":
		if len(f) < 2 {
			return
		}
		switch strings.ToUpper(f[1]) {
		case "RESUME":
			b.handleResume(nick, body)
		case "SEND":
			b.handlePassiveReply(nick, body)
		}
	}
}

// requestPack handles XDCC SEND. Pack syntax is #5 or 5 [I1 packnumtonum, §5].
func (b *Bot) requestPack(nick, arg string) {
	n, err := strconv.Atoi(strings.TrimPrefix(arg, "#"))
	var pack *Pack
	for i := range b.cfg.Packs {
		if err == nil && b.cfg.Packs[i].Number == n {
			pack = &b.cfg.Packs[i]
		}
	}
	if pack == nil || b.cfg.RefuseEmpty && pack.Content.Size() == 0 {
		b.notice(nick, "** Invalid Pack Number, Try Again")
		return
	}
	if b.cfg.Profile == IrofferLike {
		if b.cfg.RequireChannel && !b.inBotChannel(nick) {
			b.notice(nick, "** XDCC SEND denied, you must be on a known channel to request a pack")
			return
		}
		for _, t := range b.transfers {
			// A closed transfer is done at once, as t_closeconn marks it,
			// though its goroutine may still be ending.
			if fold(t.nick) == fold(nick) && t.pack == pack && !t.closing {
				b.notice(nick, "** You already requested that pack")
				return
			}
		}
		for _, q := range b.queue {
			if fold(q.nick) == fold(nick) && q.pack == pack {
				b.notice(nick, "** You already requested that pack")
				return
			}
		}
		if b.busySlots() >= b.cfg.Slots {
			b.queue = append(b.queue, &request{nick, pack})
			prefix := ""
			if b.cfg.Texts34 {
				prefix = "** All Slots Full, "
			}
			b.notice(nick, prefix+fmt.Sprintf("Added you to the main queue for pack %d (%q) in position %d. To Remove yourself at a later time type \"/MSG %s XDCC REMOVE %d\".",
				pack.Number, pack.Name, len(b.queue), b.cfg.Nick, pack.Number))
			return
		}
	}
	b.start(nick, pack, false)
}

// sendName is the name a bot puts in an offer. iroffer substitutes '_' for
// | : ? * < > / \ " ' ` and DEL, and for spaces unless spaces_in_filenames is
// set, then quotes a name with spaces [I1 getsendname, §7.3].
func (b *Bot) sendName(name string) string {
	if b.cfg.Profile == Spec1994 {
		return strings.ReplaceAll(name, " ", "_")
	}
	r := []byte(name)
	for i, c := range r {
		if strings.IndexByte("|:?*<>/\\\"'`\x7f", c) >= 0 || (c == ' ' && !b.cfg.SpacesInFilenames) {
			r[i] = '_'
		}
	}
	s := string(r)
	if strings.Contains(s, " ") {
		return `"` + s + `"`
	}
	return s
}

// encodeAddr writes an IPv4 address as a decimal integer and IPv6 as text
// [S3, S7, §7.2].
func encodeAddr(a netip.Addr) string {
	if a.Is4() {
		v := a.As4()
		return strconv.FormatUint(uint64(be32(v[:])), 10)
	}
	return a.String()
}

func (b *Bot) faultsFor(nick string, pack *Pack, attempt int) []Fault {
	var out []Fault
	for _, f := range b.cfg.Faults {
		if f.Attempt == 0 || f.Attempt == attempt {
			out = append(out, f)
		}
	}
	return out
}

func (b *Bot) start(nick string, pack *Pack, queued bool) {
	key := fold(nick) + "\x00" + strconv.Itoa(pack.Number)
	b.attempts[key]++
	t := &transfer{
		bot: b, id: b.nextID, nick: nick, pack: pack, attempt: b.attempts[key],
		passive:  b.cfg.Passive && b.cfg.Profile == IrofferLike,
		content:  pack.Content,
		cancel:   make(chan struct{}),
		peer:     make(chan netip.AddrPort, 1),
		finished: make(chan struct{}),
		seed:     b.rng.Uint64(),
	}
	b.nextID++
	t.faults = b.faultsFor(nick, pack, t.attempt)
	for _, f := range t.faults {
		if f.Kind == FaultContentChanged && f.Content != nil {
			t.content = f.Content
		}
	}
	t.size = t.content.Size()
	t.name = b.sendName(pack.Name)
	t.token = strconv.Itoa(t.id) // iroffer's token is its transfer id [I1 §8]

	host, err := netip.ParseAddr(b.cfg.Host)
	if err != nil {
		b.record("end", fmt.Sprintf("#%d bad host %q", t.id, b.cfg.Host))
		return
	}
	if !t.passive {
		var ln net.Listener
		var err error
		if b.cfg.ReusePort && b.port != 0 {
			ln, err = net.Listen("tcp", net.JoinHostPort(b.cfg.Host, strconv.Itoa(b.port)))
		}
		if ln == nil {
			ln, err = net.Listen("tcp", net.JoinHostPort(b.cfg.Host, "0"))
		}
		if err != nil {
			b.record("end", fmt.Sprintf("#%d listen failed", t.id))
			b.notice(nick, "** Closing Connection: Unable to open a listening socket")
			return
		}
		t.ln = ln
		t.port = ln.Addr().(*net.TCPAddr).Port
		if b.port == 0 {
			b.port = t.port
		}
		if t.has(FaultRefuse) || t.has(FaultUnreachable) {
			// Advertise a port held by a socket that is bound but never
			// listens: connections are refused, and no other listener in
			// the process can be given the port while the transfer lives.
			// Closing a listener instead let a parallel test reuse it.
			if fd, port, err := holdPort(host); err == nil {
				t.hold, t.port = fd, port
			}
		}
		b.record("listen", fmt.Sprintf("#%d", t.id))
	}
	b.transfers = append(b.transfers, t)

	starting := fmt.Sprintf("** Sending you pack #%d (%q)", pack.Number, pack.Name)
	if queued {
		starting = fmt.Sprintf("** Sending you queued pack #%d (%q)", pack.Number, pack.Name)
	}
	if b.cfg.Texts34 {
		starting += ", which is " + sizeStr(t.size) + ". (resume supported)"
	}
	if t.has(FaultUnsolicitedAccept) {
		b.ctcp(nick, fmt.Sprintf("DCC ACCEPT %s %d %d", t.name, 4000+t.id, 1024))
	}
	if !t.has(FaultNoNotice) && !t.has(FaultNoticeAfterOffer) {
		b.notice(nick, starting)
	}
	b.offer(t, host, t.size)
	if t.has(FaultDuplicateOffer) {
		b.offer(t, host, t.size)
	}
	if t.has(FaultChangedReOffer) {
		b.offer(t, host, t.size+1)
	}
	if f, ok := t.fault(FaultThirdPartyOffer); ok {
		b.thirdParty(f.Text, nick, t, host)
	}
	if t.has(FaultNoticeAfterOffer) {
		b.notice(nick, starting)
	}
	if d := b.cfg.ReOfferAfter; d > 0 {
		time.AfterFunc(d, func() { b.post(reOffer{t, host}) })
	}
	if (t.has(FaultRefuse) || t.has(FaultUnreachable)) && t.ln != nil {
		t.ln.Close()
	}
	go t.run()
	if t.has(FaultQuit) {
		b.send("QUIT :Bot shutting down")
	}
}

func (b *Bot) offerBody(t *transfer, host netip.Addr, size uint64) string {
	if f, ok := t.fault(FaultOfferText); ok {
		return f.Text
	}
	tag := "DCC SEND"
	if t.has(FaultLowercaseTag) {
		tag = "dcc send"
	}
	if t.passive {
		return fmt.Sprintf("%s %s %s 0 %d %s", tag, t.name, encodeAddr(host), size, t.token)
	}
	if t.has(FaultNoSize) {
		return fmt.Sprintf("%s %s %s %d", tag, t.name, encodeAddr(host), t.port) // [S3]: size optional
	}
	return fmt.Sprintf("%s %s %s %d %d", tag, t.name, encodeAddr(host), t.port, size)
}

func (b *Bot) offer(t *transfer, host netip.Addr, size uint64) {
	body := b.offerBody(t, host, size)
	if t.has(FaultNoFinalCTCP) {
		b.send("PRIVMSG " + t.nick + " :\x01" + body)
		return
	}
	b.ctcp(t.nick, body)
}

func (b *Bot) ctcp(nick, body string) { b.send("PRIVMSG " + nick + " :\x01" + body + "\x01") }

// thirdParty makes another nick send the same offer: an offer the receiver
// never asked that nick for.
func (b *Bot) thirdParty(nick, target string, t *transfer, host netip.Addr) {
	if nick == "" {
		nick = "Intruder"
	}
	u := &user{nick: nick, ident: "x", host: "elsewhere.sim", registered: true}
	b.srv.relay(u, "PRIVMSG", target, "\x01"+b.offerBody(t, host, t.size)+"\x01")
	b.record("send", "third party "+nick)
}

// handleResume answers DCC RESUME <name> <port> <position>, or the passive
// form <name> 0 <position> <token> [V1, §8, §9].
func (b *Bot) handleResume(nick, body string) {
	if b.cfg.Profile == Spec1994 {
		return // RESUME is a later mIRC extension [V1]
	}
	f := strings.Fields(body)
	if len(f) < 5 {
		return
	}
	// The tail is the last two fields, or three for a passive request.
	var portStr, posStr, token string
	// The passive form ends "0 <position> <token>" [§8]. A filename can end
	// in a "0" word too, so the form counts as passive only when the token
	// names one of this nick's passive transfers.
	passive := len(f) >= 6 && f[len(f)-3] == "0" && b.hasPassiveToken(nick, f[len(f)-1])
	if passive {
		portStr, posStr, token = f[len(f)-3], f[len(f)-2], f[len(f)-1]
	} else {
		portStr, posStr = f[len(f)-2], f[len(f)-1]
	}
	name := strings.Join(f[2:len(f)-2-b2i(passive)], " ")
	pos, err := strconv.ParseUint(posStr, 10, 64)
	if err != nil {
		return
	}
	t := b.findResume(nick, name, portStr, token)
	if t == nil {
		return
	}
	b.record("resume", fmt.Sprintf("#%d at %d", t.id, pos))
	if f, ok := t.fault(FaultResumeNotice); ok {
		// A notice in answer to the RESUME: a refusal, with
		// FaultIgnoreResume, or a line of the bot's output ahead of the
		// ACCEPT. Delay later, as paced output would send it.
		if f.Delay > 0 {
			line := "NOTICE " + nick + " :" + f.Text
			time.AfterFunc(f.Delay, func() { b.post(lateLine{line}) })
		} else {
			b.notice(nick, f.Text)
		}
	}
	if t.has(FaultIgnoreResume) {
		return
	}
	if pos >= t.size {
		// iroffer refuses position >= size with a notice and no ACCEPT [I1 §9].
		if b.cfg.Texts34 {
			b.notice(nick, "You can't resume the transfer at a point greater than the size of the file")
		} else {
			b.notice(nick, "** Resume position is past the end of the file, transfer not resumed")
		}
		return
	}
	if !t.setResume(pos) {
		return // already connected: iroffer resumes only before the data starts
	}
	acceptName := t.name
	if f, ok := t.fault(FaultAcceptName); ok {
		acceptName = f.Text
	}
	if t.has(FaultAcceptWrongPosition) {
		posStr = strconv.FormatUint(pos+1, 10)
	}
	var accept string
	if passive {
		if t.has(FaultAcceptWrongToken) {
			token += "9"
		}
		accept = fmt.Sprintf("DCC ACCEPT %s 0 %s %s", acceptName, posStr, token)
	} else {
		if t.has(FaultAcceptWrongPort) {
			portStr = strconv.Itoa(t.port + 1)
		}
		// The bot echoes the receiver's position string verbatim [I1 §9].
		accept = fmt.Sprintf("DCC ACCEPT %s %s %s", acceptName, portStr, posStr)
	}
	if f, ok := t.fault(FaultLateAccept); ok && f.Delay > 0 {
		// iroffer applies the RESUME at once (t_setresume) and queues the
		// ACCEPT in its paced output, whatever happens to the transfer
		// meanwhile: it is sent even if the transfer has ended.
		line := "PRIVMSG " + nick + " :\x01" + accept + "\x01"
		time.AfterFunc(f.Delay, func() { b.post(lateLine{line}) })
		return
	}
	b.ctcp(nick, accept)
}

func (b *Bot) hasPassiveToken(nick, token string) bool {
	for _, t := range b.transfers {
		if t.passive && fold(t.nick) == fold(nick) && t.token == token {
			return true
		}
	}
	return false
}

// findResume is t_find_resume: by nick, then a case-insensitive substring of
// the filename, or the port or token, then the nick's first transfer [I1 §9].
func (b *Bot) findResume(nick, name, port, token string) *transfer {
	// Exact identifiers first, in every transfer, before the loose name
	// match: a token, then a port, then a name containing the given one.
	var mine []*transfer
	for _, t := range b.transfers {
		if fold(t.nick) == fold(nick) {
			mine = append(mine, t)
		}
	}
	for _, t := range mine {
		if token != "" && token == t.token {
			return t
		}
	}
	for _, t := range mine {
		if port != "0" && port == strconv.Itoa(t.port) {
			return t
		}
	}
	if n := strings.ToLower(strings.Trim(name, `"`)); n != "" {
		for _, t := range mine {
			if strings.Contains(strings.ToLower(t.name), n) {
				return t
			}
		}
	}
	if len(mine) > 0 {
		return mine[0]
	}
	return nil
}

// handlePassiveReply takes the receiver's DCC SEND <name> <ip> <port> <size>
// <token> answer to a passive offer [V2 v5.4, §8].
func (b *Bot) handlePassiveReply(nick, body string) {
	f := strings.Fields(body)
	if len(f) < 6 {
		return
	}
	token, portStr, ipStr := f[len(f)-1], f[len(f)-3], f[len(f)-4]
	port, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || port == 0 {
		return
	}
	var addr netip.Addr
	if v, err := strconv.ParseUint(ipStr, 10, 32); err == nil {
		var a [4]byte
		putBE32(a[:], uint32(v))
		addr = netip.AddrFrom4(a)
	} else if addr, err = netip.ParseAddr(ipStr); err != nil {
		return
	}
	for _, t := range b.transfers {
		if t.passive && fold(t.nick) == fold(nick) && t.token == token {
			b.record("connect", fmt.Sprintf("#%d passive reply", t.id))
			select {
			case t.peer <- netip.AddrPortFrom(addr, uint16(port)):
			default:
			}
			return
		}
	}
}

func (b *Bot) handleTransfer(ev transferEvent) {
	t := ev.t
	switch ev.kind {
	case evReminder:
		b.notice(t.nick, fmt.Sprintf("** You have a DCC pending, Set your client to receive the transfer. Type \"/MSG %s XDCC CANCEL\" to abort the transfer. (%d seconds remaining until timeout)",
			b.cfg.Nick, int(ev.left/time.Second)))
	case evConnected:
		b.record("connect", fmt.Sprintf("#%d from %d", t.id, ev.n))
	case evMisleading:
		b.notice(t.nick, "** Transfer Completed (misleading, mid-transfer)")
	case evAck:
		b.record("ack", fmt.Sprintf("#%d %d", t.id, ev.n))
	case evEnded:
		b.record("data", fmt.Sprintf("#%d sent %d acked %d wide-guess %v", t.id, ev.sent, ev.n, ev.guessed))
		b.mu.Lock()
		b.acks = append(b.acks, AckReport{Transfer: t.id, Attempt: t.attempt, Start: ev.start, Sent: ev.sent, Size: t.size,
			Acked: ev.n, GuessedWide: ev.guessed, Wide: ev.wide, Early: ev.early, Reason: ev.reason})
		b.mu.Unlock()
		b.record("end", fmt.Sprintf("#%d %s", t.id, ev.reason))
		if ev.reason == "completed" {
			sum := ev.md5
			if t.has(FaultWrongMD5) {
				sum[0] ^= 0xff
			}
			if b.cfg.Texts34 {
				b.notice(t.nick, fmt.Sprintf("** Transfer Completed (%d kB, %.3f sec, %.1f kB/sec)", t.size/1024,
					ev.elapsed.Seconds(), float64(ev.sent)/1024/max(ev.elapsed.Seconds(), 0.001)))
			} else {
				b.notice(t.nick, fmt.Sprintf("** Transfer Completed (%d kB, md5sum: %x)", t.size/1024, sum))
			}
		} else if ev.reason == "timeout waiting for connection" {
			b.notice(t.nick, fmt.Sprintf("** Closing Connection: DCC Timeout (%d Sec Timeout)", int(b.cfg.ConnectWait/time.Second)))
		} else if b.cfg.CloseNotices && !t.closing {
			b.notice(t.nick, "** Closing Connection: "+closeReason(ev.reason))
		}
		for i, x := range b.transfers {
			if x == t {
				b.transfers = append(b.transfers[:i], b.transfers[i+1:]...)
				break
			}
		}
		// Fill free slots from the queue. A start that fails (no listener)
		// adds no transfer, so the loop goes on to the next request rather
		// than stranding the queue.
		for len(b.queue) > 0 && b.busySlots() < b.cfg.Slots {
			q := b.queue[0]
			b.queue = b.queue[1:]
			if b.cfg.RequireChannel && !b.inBotChannel(q.nick) {
				// Gone from the channels while queued: iroffer drops the
				// request instead of sending to a nick it would refuse now.
				b.record("end", fmt.Sprintf("dropped queued pack %d for %s: left the channels", q.pack.Number, q.nick))
				continue
			}
			b.start(q.nick, q.pack, true)
		}
	}
}

// closeReason is iroffer's t_closeconn text for how a transfer ended.
func closeReason(r string) string {
	switch r {
	case "peer closed", "reset", "timeout writing":
		return "Unable to transfer data (Connection reset by peer)"
	case "stalled", "half-open", "black hole":
		return "DCC Timeout (180 Sec Timeout)"
	default:
		return "Transfer ended early (" + r + ")"
	}
}

// sizeStr formats a size as iroffer's sizestr does for notices: whole
// units up to 1000, then one decimal [I1 sizestr].
func sizeStr(n uint64) string {
	units := []string{"B", "kB", "MB", "GB", "TB"}
	v, i := float64(n), 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i < 2 || v >= 10 {
		return fmt.Sprintf("%.0f%s", v, units[i])
	}
	return fmt.Sprintf("%.1f%s", v, units[i])
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// digestMD5 is the MD5 iroffer reports in its completion notice [I1 §6].
// Seeded content computes it once: a 17 GiB pack is not hashed again for
// every transfer of it.
func digestMD5(c Content) [16]byte {
	if s, ok := c.(*seeded); ok {
		s.md5Once.Do(func() { s.md5Sum = computeMD5(c) })
		return s.md5Sum
	}
	return computeMD5(c)
}

func computeMD5(c Content) [16]byte {
	h := md5.New()
	buf := make([]byte, seededBlock)
	for off := uint64(0); off < c.Size(); {
		n := c.ReadAt(buf, off)
		if n == 0 {
			break
		}
		h.Write(buf[:n])
		off += uint64(n)
	}
	var out [16]byte
	copy(out[:], h.Sum(nil))
	return out
}
