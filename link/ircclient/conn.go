// SPDX-License-Identifier: GPL-3.0-or-later

package ircclient

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/proto"
)

// errQuitDone ends the reader when the server did not close in time
// after QUIT.
var errQuitDone = errors.New("quit deadline passed")

// errUpgrade ends a plaintext connection for an STS upgrade.
var errUpgrade = errors.New("STS upgrade")

// controlQueue bounds the client's own pending lines: the writer holds at
// most this many, and the channel from the reader as many again. When both
// are full, send drops the line and counts it. PONGs do not take this
// path: only the latest PING needs an answer, so a PONG still waiting is
// replaced by the newer one (sendPong). A server that floods PINGs
// therefore costs the client one pending line, not one per PING.
const controlQueue = 64

// randomNicks is how many random nicks follow the configured sequence when
// a nick in it was refused as in use or unavailable (see nextNick).
const randomNicks = 5

// capWait bounds how long a plaintext connection with a server password
// waits for the capability list before registering without it (see read).
const capWait = 10 * time.Second

// maxCaps bounds the capabilities collected from CAP LS.
const maxCaps = 256

// conn is one connection. The reader (serve) owns the registration state;
// the writer goroutine owns the socket's write side and the flood bucket.
type conn struct {
	c      *Client
	nc     net.Conn
	t      target
	epoch  link.Epoch
	ctrl   chan []byte
	pong   chan []byte // the latest PONG, capacity 1; see sendPong
	quit   chan []byte
	done   chan struct{}
	ctx    context.Context // ended by quit and by the end of the connection
	cancel context.CancelFunc

	paced    atomic.Bool  // registered: flood control applies
	quitting atomic.Bool  // QUIT is due or sent
	quitBy   atomic.Int64 // UnixNano deadline for the server to close after QUIT
	failOnce sync.Once
	writeErr error
	hostQuit atomic.Bool // the quit was the host's
	wg       sync.WaitGroup

	// Reader state.
	registered   bool
	registeredAt time.Time
	ready        bool
	nickIdx      int
	nickBusy     bool      // a nick was refused as in use or unavailable, not as erroneous
	nickGaveUp   bool      // every nick was refused; waiting for the registration timeout
	regHeld      bool      // PASS, NICK and USER wait for the capability list
	capWaitBy    time.Time // when regHeld gives up waiting
	nick         string
	cm           proto.CaseMapping
	caps         map[string]string
	capsDone     bool
	sasl         saslExchange
	saslBuf      []byte
	saslDone     bool
	stsDuration  time.Duration
	stsSeen      bool
	upgrade      int
	sawError     bool
	errorText    string
	eof          bool // the server closed the socket cleanly
	motdDone     bool
	joining      bool
	pending      map[string]bool // folded channel names whose JOIN has no answer yet
	channels     map[string]Channel
	rejoinAt     map[string]time.Time
	regBy        time.Time
	motdBy       time.Time
	joinBy       time.Time
	lastRead     time.Time
	pinged       bool
	pingedAt     time.Time
	monitor      bool      // the server advertises MONITOR (ISUPPORT)
	monitoring   bool      // MONITOR + Nick was sent
	regainAt     time.Time // next attempt to take Nick back, zero if none is due
	regainLast   time.Time // the last attempt
}

func newConn(c *Client, nc net.Conn, t target, epoch link.Epoch) *conn {
	ctx, cancel := context.WithCancel(context.Background())
	cn := &conn{c: c, nc: nc, t: t, epoch: epoch,
		ctrl: make(chan []byte, controlQueue), pong: make(chan []byte, 1), quit: make(chan []byte, 1), done: make(chan struct{}),
		ctx: ctx, cancel: cancel, caps: map[string]string{}, pending: map[string]bool{},
		channels: map[string]Channel{}, rejoinAt: map[string]time.Time{}}
	for _, ch := range c.cfg.Channels {
		cn.channels[cn.fold(ch.Name)] = ch
	}
	return cn
}

func (cn *conn) fold(s string) string { return foldWith(cn.cm, s) }

func foldWith(cm proto.CaseMapping, s string) string {
	b := []byte(s)
	for i := range b {
		b[i] = cm.Fold(b[i])
	}
	return string(b)
}

// serve runs the connection until it ends.
func (cn *conn) serve(ctx context.Context) result {
	c := cn.c
	stop := context.AfterFunc(ctx, func() { cn.hostQuit.Store(true); cn.startQuit() })
	cn.wg.Add(1)
	wdone := make(chan struct{})
	go func() { defer close(wdone); cn.writer() }()
	err := cn.read()
	stop()
	if err != nil && !cn.quitting.Load() {
		// The client ends the connection: say QUIT if the socket still
		// works, without waiting long.
		cn.startQuit()
		select {
		case <-wdone:
		case <-time.After(cn.c.cfg.Timeouts.Quit):
		}
	}
	close(cn.done)
	cn.cancel()
	cn.nc.Close()
	cn.wg.Wait()
	var rerr *ClientError
	if cn.writeErr != nil && errors.As(err, &rerr) && rerr.Kind == KindConnectionLost {
		err = clientErr(KindConnectionLost, "write", cn.writeErr)
	}
	if cn.stsSeen && cn.t.secure {
		// Reschedule the expiry from the close, as the specification
		// requires.
		c.cfg.STS.Store(stsKey(cn.t.host), STSPolicy{Port: cn.t.port, Duration: cn.stsDuration, Expires: time.Now().Add(cn.stsDuration)})
	}
	if cn.ready {
		reason := link.DownConnectionLost
		var ce *ClientError
		switch {
		case cn.hostQuit.Load() || c.libClosed.Load():
			reason = link.DownHostRequest
		case cn.sawError || cn.eof || errors.As(err, &ce) && ce.Kind == KindServerError:
			reason = link.DownServerClosed
		}
		c.deliverDown(cn.epoch, reason)
	}
	res := result{err: err, registered: cn.registered, upgrade: cn.upgrade}
	if cn.registered {
		res.up = time.Since(cn.registeredAt)
	}
	return res
}

// startQuit sends QUIT ahead of everything and bounds the wait for the
// server to close. Safe from any goroutine.
func (cn *conn) startQuit() {
	if !cn.quitting.CompareAndSwap(false, true) {
		return
	}
	cn.quitBy.Store(time.Now().Add(cn.c.cfg.Timeouts.Quit).UnixNano())
	cn.cancel()
	select {
	case cn.quit <- []byte("QUIT :" + cn.c.cfg.QuitMessage):
	default:
	}
	cn.nc.SetReadDeadline(time.Now()) // wake the reader to apply the deadline
}

// fail ends the connection after a write error.
func (cn *conn) fail(err error) {
	cn.failOnce.Do(func() {
		cn.writeErr = err
		cn.nc.Close()
	})
}

// send queues one of the client's own lines without waiting. The line
// must be short and free of CR, LF and NUL, which the callers ensure.
func (cn *conn) send(line string) {
	if len(line) > proto.MaxMessageLen {
		line = line[:proto.MaxMessageLen]
	}
	select {
	case cn.ctrl <- []byte(line):
	default:
		cn.c.stats.control.Add(1)
	}
}

// sendPong queues the answer to a PING, replacing a PONG that is still
// waiting: servers accept an answer to their latest PING, and one answer
// proves liveness. The replaced PONG counts as a dropped control line. Only
// the reader calls it, so after the waiting PONG is taken out the send
// cannot find the slot full again.
func (cn *conn) sendPong(line string) {
	b := []byte(line)
	for {
		select {
		case cn.pong <- b:
			return
		default:
		}
		select {
		case <-cn.pong:
			cn.c.stats.control.Add(1)
		default:
		}
	}
}

func (cn *conn) write(line []byte) bool {
	cn.nc.SetWriteDeadline(time.Now().Add(cn.c.cfg.Timeouts.Write))
	buf := make([]byte, 0, len(line)+2)
	buf = append(append(buf, line...), '\r', '\n')
	if _, err := cn.nc.Write(buf); err != nil {
		cn.fail(err)
		return false
	}
	cn.c.stats.sent.Add(1)
	return true
}

// writer sends the client's lines and the library's items. QUIT goes
// first; then the client's control lines (the latest PONG, then the rest in
// order); then library items, one held at a time, in the order the library
// queued them. Once registered, each line costs a token, and while both a
// control line and a library item wait they take turns, so a server that
// makes the client talk (a PING flood) cannot starve the library.
func (cn *conn) writer() {
	defer cn.wg.Done()
	c := cn.c
	b := newBucket(c.cfg.Flood.Burst, c.cfg.Flood.Interval, time.Now())
	var ctrlQ [][]byte
	var pongLine []byte // the latest PONG, nil if none waits
	lastCtrl := false   // the last line written was a control line
	var head *link.OutboundItem
	out := c.host.outbound()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	token := func() bool {
		return c.cfg.Flood.Off || !cn.paced.Load() || b.take(time.Now())
	}
	for {
		if head != nil && (head.Epoch != cn.epoch || c.readyEpoch.Load() != uint64(cn.epoch)) {
			head = nil
			c.stats.stale.Add(1)
			continue
		}
		var wake <-chan time.Time
		ctrlWaiting := pongLine != nil || len(ctrlQ) > 0
		useCtrl := ctrlWaiting && (head == nil || !lastCtrl)
		if useCtrl || head != nil {
			if token() {
				if useCtrl {
					var l []byte
					if pongLine != nil {
						l, pongLine = pongLine, nil
					} else {
						l, ctrlQ[0] = ctrlQ[0], nil
						ctrlQ = ctrlQ[1:]
					}
					if !cn.write(l) {
						return
					}
					lastCtrl = true
					continue
				}
				ok := cn.write(head.Line.Bytes())
				head, lastCtrl = nil, false
				if !ok {
					return
				}
				continue
			}
			if !useCtrl && head.Class == link.ClassBestEffort {
				head = nil
				c.stats.bestEffort.Add(1)
				continue
			}
			timer.Reset(max(b.next(time.Now()), time.Millisecond))
			wake = timer.C
		}
		var outCh <-chan link.OutboundItem
		if head == nil {
			outCh = out
		}
		ctrlCh := cn.ctrl
		if len(ctrlQ) >= controlQueue {
			ctrlCh = nil // full: send drops and counts until it drains
		}
		select {
		case l := <-cn.quit:
			cn.write(l)
			return
		case l := <-cn.pong:
			if pongLine != nil {
				c.stats.control.Add(1)
			}
			pongLine = l
		case l := <-ctrlCh:
			ctrlQ = append(ctrlQ, l)
		case it, ok := <-outCh:
			if !ok {
				c.libClosed.Store(true)
				out = nil
				go cn.startQuit()
				continue
			}
			head = &it
		case <-wake:
		case <-cn.done:
			return
		}
	}
}

// read is the reader loop. It returns why the connection ended.
func (cn *conn) read() error {
	c := cn.c
	now := time.Now()
	cn.regBy = now.Add(c.cfg.Timeouts.Registration)
	cn.lastRead = now
	cn.nick = c.nicks[0]
	cn.send("CAP LS 302")
	if !c.cfg.Password.IsZero() && !cn.t.secure {
		// The capability list may carry an STS upgrade: hold the password
		// until it has been seen, so that it never crosses a connection
		// the server wants upgraded. CAP LS suspends registration on IRCv3
		// servers; one without CAP answers 421 or 451, and capWait bounds
		// a server that says nothing.
		cn.regHeld = true
		cn.capWaitBy = now.Add(min(capWait, c.cfg.Timeouts.Registration/2))
	} else {
		cn.register()
	}

	framer := proto.NewLineFramer()
	buf := make([]byte, 16<<10)
	for {
		cn.setDeadline()
		n, err := cn.nc.Read(buf)
		if n > 0 {
			cn.lastRead, cn.pinged = time.Now(), false
			in := buf[:n]
			for len(in) > 0 {
				step := framer.Push(in)
				in = in[step.Consumed:]
				if step.HasFrame && step.Frame.Kind == proto.FrameLine {
					if err := cn.line(step.Frame.Line); err != nil {
						return err
					}
				}
			}
		}
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				if err := cn.timers(); errors.Is(err, errQuitDone) {
					return nil
				} else if err != nil {
					return err
				}
				continue
			}
			if cn.quitting.Load() {
				return nil
			}
			if cn.sawError {
				return clientErr(KindServerError, sanitize(cn.errorText), nil)
			}
			if errors.Is(err, io.EOF) {
				cn.eof = true
				return clientErr(KindConnectionLost, "closed by server", nil)
			}
			return clientErr(KindConnectionLost, "", err)
		}
	}
}

// register sends PASS, NICK and USER.
func (cn *conn) register() {
	c := cn.c
	cn.regHeld = false
	if !c.cfg.Password.IsZero() {
		cn.send("PASS :" + string(c.cfg.Password.v))
	}
	cn.send("NICK " + cn.nick)
	cn.send("USER " + c.cfg.User + " 0 * :" + c.cfg.RealName)
}

// setDeadline sets the read deadline to the next timer.
func (cn *conn) setDeadline() {
	set := func() {
		if cn.quitting.Load() {
			cn.nc.SetReadDeadline(time.Unix(0, cn.quitBy.Load()))
			return
		}
		cn.nc.SetReadDeadline(cn.nextTimer())
	}
	set()
	// startQuit may have set its wake-up deadline between nextTimer and
	// the call above, and been overwritten; check again.
	if cn.quitting.Load() {
		set()
	}
}

func (cn *conn) nextTimer() time.Time {
	t := cn.c.cfg.Timeouts
	next := cn.lastRead.Add(t.PingInterval)
	if cn.pinged {
		next = cn.pingedAt.Add(t.PingTimeout)
	}
	earlier := func(x time.Time) {
		if !x.IsZero() && x.Before(next) {
			next = x
		}
	}
	if cn.regHeld {
		earlier(cn.capWaitBy)
	}
	if !cn.registered {
		earlier(cn.regBy)
	} else if !cn.motdDone {
		earlier(cn.motdBy)
	}
	if cn.joining && !cn.ready {
		earlier(cn.joinBy)
	}
	for _, at := range cn.rejoinAt {
		earlier(at)
	}
	earlier(cn.regainAt)
	return next
}

// timers runs whatever is due after a read deadline.
func (cn *conn) timers() error {
	now := time.Now()
	t := cn.c.cfg.Timeouts
	if cn.quitting.Load() {
		if !now.Before(time.Unix(0, cn.quitBy.Load())) {
			return errQuitDone
		}
		return nil
	}
	if cn.regHeld && !now.Before(cn.capWaitBy) {
		cn.register()
	}
	if !cn.registered && !now.Before(cn.regBy) {
		if cn.nickGaveUp {
			return clientErr(KindRegistrationTimeout, "every nick refused", nil)
		}
		return clientErr(KindRegistrationTimeout, "", nil)
	}
	if cn.registered && !cn.motdDone && !now.Before(cn.motdBy) {
		cn.endOfMOTD()
	}
	if cn.joining && !cn.ready && !now.Before(cn.joinBy) {
		cn.c.log().Warn("ircclient: joins unanswered, going ready", "pending", len(cn.pending))
		cn.becomeReady()
	}
	for key, at := range cn.rejoinAt {
		if !now.Before(at) {
			delete(cn.rejoinAt, key)
			cn.join(cn.channels[key])
		}
	}
	if !cn.regainAt.IsZero() && !now.Before(cn.regainAt) {
		cn.tryRegain(now)
	}
	if cn.pinged {
		if !now.Before(cn.pingedAt.Add(t.PingTimeout)) {
			return clientErr(KindPingTimeout, "", nil)
		}
	} else if !now.Before(cn.lastRead.Add(t.PingInterval)) {
		cn.pinged, cn.pingedAt = true, now
		cn.send("PING :xdcc-core")
	}
	return nil
}

// line handles one inbound line.
func (cn *conn) line(raw []byte) error {
	c := cn.c
	c.stats.received.Add(1)
	m, err := proto.ParseIRCMessage(raw)
	if err != nil {
		return nil
	}
	cmd := strings.ToUpper(string(m.Command()))
	p := func(i int) string { return string(m.Param(i)) }
	wasReady := cn.ready
	switch cmd {
	case "PING":
		cn.sendPong(pong(&m))
		return nil
	case "ERROR":
		cn.sawError, cn.errorText = true, p(0)
	case "CAP":
		if err := cn.capability(&m); err != nil {
			return err
		}
	case "AUTHENTICATE":
		if err := cn.authenticate(p(0)); err != nil {
			return err
		}
	case "001":
		if err := cn.welcome(p(0)); err != nil {
			return err
		}
	case "005":
		for i := 1; i < m.NumParams()-1; i++ {
			if name, _, _ := strings.Cut(p(i), "="); name == "MONITOR" {
				cn.monitor = true
			} else if p(i) == "-MONITOR" {
				cn.monitor = false
			}
			if v, ok := strings.CutPrefix(p(i), "CASEMAPPING="); ok {
				cm, err := proto.CaseMappingFromISupport([]byte(v))
				if err != nil {
					// Fold as little as possible: an unsupported mapping
					// must not make two different nicks look equal.
					cm = proto.CaseMappingASCII
					c.log().Warn("ircclient: unsupported CASEMAPPING, using ascii", "value", sanitize(v))
				}
				cn.setCaseMapping(cm)
			}
		}
	case "376", "422":
		if cn.registered && !cn.motdDone {
			cn.endOfMOTD()
		}
	case "432", "433", "436", "437":
		if !cn.registered && (cmd != "437" || strings.EqualFold(p(1), cn.nick)) {
			return cn.nextNick(cmd)
		}
		if cmd == "437" {
			cn.joinRefused(p(1))
		}
	case "421", "451": // CAP unknown, or not registered: a server without CAP
		if cn.regHeld {
			cn.register()
		}
	case "431":
		if !cn.registered {
			return clientErr(KindNickUnavailable, "431", nil)
		}
	case "464":
		return clientErr(KindPasswordMismatch, "464", nil)
	case "463", "465":
		return clientErr(KindBanned, cmd, nil)
	case "902", "904", "905", "906":
		if !cn.saslDone && c.cfg.SASL.Mechanism != SASLNone {
			return clientErr(KindSASLFailed, cmd, nil)
		}
	case "903", "907":
		if !cn.saslDone && c.cfg.SASL.Mechanism != SASLNone {
			if s, ok := cn.sasl.(*scramExchange); ok && s.stage < 3 {
				return clientErr(KindSASLFailed, "server skipped the SCRAM proof", errSASLServerProof)
			}
			cn.saslDone = true
			cn.send("CAP END")
		}
	case "JOIN":
		if cn.isMe(&m) {
			cn.joined(p(0))
		}
	case "366":
		cn.joined(p(1))
	case "403", "405", "471", "473", "474", "475", "476", "477", "489":
		cn.joinRefused(p(1))
	case "470": // ERR_LINKCHANNEL: forwarded, as Solanum does from #a to ##a
		cn.joinForwarded(p(1), p(2))
	case "731": // RPL_MONOFFLINE
		cn.monitorOffline(p(m.NumParams() - 1))
	case "KICK":
		if cn.registered && cn.cm.Equal(m.Param(1), []byte(cn.nick)) {
			key := cn.fold(p(0))
			if _, ok := cn.channels[key]; ok && c.cfg.RejoinOnKick {
				cn.rejoinAt[key] = time.Now().Add(c.cfg.Timeouts.Rejoin)
			}
		}
	}
	if wasReady {
		if err := cn.deliver(raw); err != nil {
			return nil
		}
	}
	if cmd == "NICK" && cn.registered && cn.isMe(&m) && m.NumParams() >= 1 {
		cn.nick = p(0)
		if cn.ready {
			c.host.deliver(cn.ctx, link.Event{Kind: link.EventNickChanged, Epoch: cn.epoch, Nick: m.Param(0)})
		}
		cn.updateRegain()
	}
	return nil
}

func (cn *conn) deliver(raw []byte) error {
	l, err := link.NewInboundLine(raw)
	if err != nil {
		return nil
	}
	err = cn.c.host.deliver(cn.ctx, link.Event{Kind: link.EventLine, Epoch: cn.epoch, Line: l})
	if errors.Is(err, link.ErrClosed) {
		cn.c.libClosed.Store(true)
		cn.startQuit()
	}
	return err
}

func (cn *conn) isMe(m *proto.IRCMessage) bool {
	nick, ok := m.SourceNick()
	return ok && cn.cm.Equal(nick, []byte(cn.nick))
}

// pong echoes a PING's parameters, without any 0x01 (PROTOCOL_SPEC.md §4
// rule 6).
func pong(m *proto.IRCMessage) string {
	var sb strings.Builder
	sb.WriteString("PONG")
	for i := 0; i < m.NumParams(); i++ {
		v := strings.ReplaceAll(string(m.Param(i)), "\x01", "")
		if i == m.NumParams()-1 {
			sb.WriteString(" :")
		} else {
			sb.WriteString(" ")
		}
		sb.WriteString(v)
	}
	return sb.String()
}

// setCaseMapping applies a CASEMAPPING, which a server may also announce,
// or change, after registration. Every map keyed by a folded channel name
// is keyed again under the new mapping, so that a pending join or a
// scheduled rejoin is still found. Only configured channels are keys.
func (cn *conn) setCaseMapping(cm proto.CaseMapping) {
	if cm == cn.cm {
		return
	}
	old := cn.cm
	cn.cm = cm
	channels := make(map[string]Channel, len(cn.channels))
	pending := make(map[string]bool, len(cn.pending))
	rejoinAt := make(map[string]time.Time, len(cn.rejoinAt))
	for _, ch := range cn.c.cfg.Channels {
		was, now := foldWith(old, ch.Name), cn.fold(ch.Name)
		channels[now] = ch
		if cn.pending[was] {
			pending[now] = true
		}
		if at, ok := cn.rejoinAt[was]; ok {
			rejoinAt[now] = at
		}
	}
	cn.channels, cn.pending, cn.rejoinAt = channels, pending, rejoinAt
}

// capability handles CAP LS, ACK, NAK and NEW.
func (cn *conn) capability(m *proto.IRCMessage) error {
	if m.NumParams() < 3 {
		return nil
	}
	sub := strings.ToUpper(string(m.Param(1)))
	last := string(m.Param(m.NumParams() - 1))
	more := m.NumParams() >= 4 && string(m.Param(2)) == "*"
	switch sub {
	case "LS":
		if cn.capsDone {
			return nil
		}
		cn.addCaps(last)
		if more {
			return nil
		}
		cn.capsDone = true
		if v, ok := cn.caps["sts"]; ok && cn.sts(v) {
			return errUpgrade
		}
		if cn.regHeld {
			cn.register()
		}
		return cn.requestCaps()
	case "NEW":
		for _, tok := range strings.Fields(last) {
			if name, v, _ := strings.Cut(tok, "="); name == "sts" && cn.sts(v) {
				return errUpgrade
			}
		}
	case "ACK":
		if cn.c.cfg.SASL.Mechanism == SASLNone || !hasCap(last, "sasl") {
			return nil
		}
		if cn.c.cfg.SASL.Mechanism == SASLPlain && !cn.t.secure {
			return clientErr(KindSASLInsecure, "", nil)
		}
		if cn.c.cfg.SASL.Mechanism == SASLSCRAMSHA256 && !cn.t.secure {
			cn.c.log().Warn("ircclient: SCRAM on a plaintext connection: an eavesdropper can attempt an offline dictionary attack on the password")
		}
		cn.sasl = newExchange(cn.c.cfg.SASL)
		cn.send("AUTHENTICATE " + cn.c.cfg.SASL.Mechanism.String())
	case "NAK":
		if cn.c.cfg.SASL.Mechanism != SASLNone {
			return clientErr(KindSASLUnavailable, "CAP NAK", nil)
		}
		cn.send("CAP END")
	}
	return nil
}

func hasCap(list, name string) bool {
	for _, tok := range strings.Fields(list) {
		if n, _, _ := strings.Cut(strings.TrimPrefix(tok, "-"), "="); n == name && tok[0] != '-' {
			return true
		}
	}
	return false
}

func (cn *conn) addCaps(list string) {
	for _, tok := range strings.Fields(list) {
		if len(cn.caps) >= maxCaps {
			return
		}
		name, v, _ := strings.Cut(tok, "=")
		cn.caps[name] = v
	}
}

// sts applies an sts capability value. It reports true if the connection
// is to be dropped for an upgrade.
func (cn *conn) sts(v string) bool {
	val := parseSTS(v)
	if !cn.t.secure {
		if !val.hasPort {
			return false // no usable upgrade: continue as if none was advertised
		}
		cn.upgrade = val.port
		return true
	}
	if !val.hasDuration {
		return false
	}
	key := stsKey(cn.t.host)
	if val.duration == 0 {
		cn.stsSeen = false
		cn.c.cfg.STS.Delete(key)
		return false
	}
	cn.stsSeen, cn.stsDuration = true, val.duration
	cn.c.cfg.STS.Store(key, STSPolicy{Port: cn.t.port, Duration: val.duration, Expires: time.Now().Add(val.duration)})
	return false
}

func (cn *conn) requestCaps() error {
	if cn.c.cfg.SASL.Mechanism == SASLNone {
		cn.send("CAP END")
		return nil
	}
	v, ok := cn.caps["sasl"]
	if !ok {
		return clientErr(KindSASLUnavailable, "server offers no sasl capability", nil)
	}
	if v != "" {
		found := false
		for _, mech := range strings.Split(v, ",") {
			found = found || strings.EqualFold(mech, cn.c.cfg.SASL.Mechanism.String())
		}
		if !found {
			return clientErr(KindSASLUnavailable, "server does not offer "+cn.c.cfg.SASL.Mechanism.String(), nil)
		}
	}
	cn.send("CAP REQ :sasl")
	return nil
}

// authenticate handles one AUTHENTICATE chunk from the server.
func (cn *conn) authenticate(chunk string) error {
	if cn.sasl == nil || cn.saslDone {
		return nil
	}
	if chunk != "+" {
		cn.saslBuf = append(cn.saslBuf, chunk...)
		if len(cn.saslBuf) > maxSASLChallenge {
			cn.send("AUTHENTICATE *")
			return clientErr(KindSASLFailed, "challenge too long", nil)
		}
		if len(chunk) == saslChunk {
			return nil // more follows
		}
	}
	challenge, err := base64.StdEncoding.DecodeString(string(cn.saslBuf))
	cn.saslBuf = cn.saslBuf[:0]
	if err != nil {
		cn.send("AUTHENTICATE *")
		return clientErr(KindSASLFailed, "challenge is not base64", nil)
	}
	resp, err := cn.sasl.step(challenge)
	if err != nil {
		cn.send("AUTHENTICATE *")
		return clientErr(KindSASLFailed, "", err)
	}
	for _, l := range authenticateLines(resp) {
		cn.send(l)
	}
	return nil
}

// nextNick tries the next nick during registration, after the server
// refused the current one with cmd.
//
// In use (433) and unavailable (436, 437) are passing conditions: another
// user, or a ghost of this client after a lost connection, holds the nick.
// Once the configured sequence is used up, randomNicks random ones follow,
// which nobody can register in advance. If those are refused too, the
// client sends nothing more and the registration timeout ends the
// connection, which is retried with backoff and starts again at Nick. Only
// when every configured nick was refused as erroneous (432), which retrying
// cannot change, is the result KindNickUnavailable, which is fatal.
func (cn *conn) nextNick(cmd string) error {
	if cmd != "432" {
		cn.nickBusy = true
	}
	cn.nickIdx++
	switch n := len(cn.c.nicks); {
	case cn.nickIdx < n:
		cn.nick = cn.c.nicks[cn.nickIdx]
	case !cn.nickBusy:
		return clientErr(KindNickUnavailable, "every nick refused as erroneous", nil)
	case cn.nickIdx < n+randomNicks:
		cn.nick = randomNick(cn.c.cfg.Nick)
	default:
		if !cn.nickGaveUp {
			cn.nickGaveUp = true
			cn.c.log().Warn("ircclient: every nick refused, retrying after the registration timeout")
		}
		return nil
	}
	cn.send("NICK " + cn.nick)
	return nil
}

// randomNick is a fallback nick: the start of nick, at most five bytes and
// cut at a UTF-8 boundary, then four random letters or digits. It is at
// most nine bytes, the smallest NICKLEN in use, which is not known before
// registration. Others cannot predict it, so they cannot hold it in
// advance.
func randomNick(nick string) string {
	n := min(len(nick), 5)
	for n > 1 && n < len(nick) && !utf8.RuneStart(nick[n]) {
		n--
	}
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := []byte(nick[:n])
	for range 4 {
		b = append(b, alphabet[rand.N(len(alphabet))])
	}
	return string(b)
}

func (cn *conn) welcome(nick string) error {
	if cn.registered {
		return nil
	}
	if cn.c.cfg.SASL.Mechanism != SASLNone && !cn.saslDone {
		// Registered without authenticating, as a server without CAP
		// does: never continue without the configured account.
		return clientErr(KindSASLUnavailable, "registered without SASL", nil)
	}
	cn.registered, cn.registeredAt = true, time.Now()
	cn.paced.Store(true)
	cn.c.stats.registrations.Add(1)
	if nick != "" && nick != "*" {
		cn.nick = nick
	}
	cn.motdBy = time.Now().Add(cn.c.cfg.Timeouts.Join)
	cn.c.log().Info("ircclient: registered", "nick", sanitize(cn.nick))
	return nil
}

func (cn *conn) endOfMOTD() {
	cn.motdDone = true
	if len(cn.channels) == 0 {
		cn.becomeReady()
		return
	}
	cn.joining = true
	cn.joinBy = time.Now().Add(cn.c.cfg.Timeouts.Join)
	for _, ch := range cn.c.cfg.Channels {
		cn.join(ch)
	}
}

func (cn *conn) join(ch Channel) {
	if ch.Name == "" {
		return
	}
	if !cn.ready {
		cn.pending[cn.fold(ch.Name)] = true
	}
	if ch.Key.IsZero() {
		cn.send("JOIN " + ch.Name)
	} else {
		cn.send("JOIN " + ch.Name + " " + string(ch.Key.v))
	}
}

func (cn *conn) joined(name string) {
	delete(cn.pending, cn.fold(name))
	cn.maybeReady()
}

func (cn *conn) joinRefused(name string) {
	key := cn.fold(name)
	if cn.pending[key] {
		cn.c.log().Warn("ircclient: join refused", "channel", sanitize(name))
	}
	delete(cn.pending, key)
	cn.maybeReady()
}

// joinForwarded handles a join the server forwarded to another channel.
// The configured channel is answered; the client is now in the other one,
// which it neither tracks nor rejoins, and whose lines reach the library
// like any other.
func (cn *conn) joinForwarded(name, to string) {
	key := cn.fold(name)
	if cn.pending[key] {
		cn.c.log().Info("ircclient: join forwarded", "channel", sanitize(name), "to", sanitize(to))
	}
	delete(cn.pending, key)
	cn.maybeReady()
}

func (cn *conn) maybeReady() {
	if cn.joining && !cn.ready && len(cn.pending) == 0 {
		cn.becomeReady()
	}
}

func (cn *conn) becomeReady() {
	if cn.ready {
		return
	}
	cn.ready = true
	c := cn.c
	c.readyEpoch.Store(uint64(cn.epoch))
	err := c.host.deliver(cn.ctx, link.Event{Kind: link.EventReady, Epoch: cn.epoch,
		OwnNick: []byte(cn.nick), CaseMapping: cn.cm})
	if errors.Is(err, link.ErrClosed) {
		c.libClosed.Store(true)
		cn.startQuit()
	}
	c.log().Info("ircclient: link ready", "epoch", uint64(cn.epoch))
	cn.updateRegain()
}

// regainGap is the shortest pause between two attempts to take the
// preferred nick back, whatever the server reports through MONITOR.
const regainGap = 10 * time.Second

// updateRegain starts or stops taking the preferred nick (Config.Nick) back.
// Once ready under another nick, the client sends NICK for it every
// regainEvery; if the server advertises MONITOR it also watches the nick
// and tries at once when the server reports it offline. A refusal (433,
// 437) after registration changes nothing, and the next attempt follows.
// It all stops once the client has the nick.
func (cn *conn) updateRegain() {
	pref := cn.c.nicks[0]
	if !cn.ready || cn.cm.Equal([]byte(cn.nick), []byte(pref)) {
		cn.regainAt = time.Time{}
		if cn.monitoring {
			cn.monitoring = false
			cn.send("MONITOR - " + pref)
		}
		return
	}
	if cn.monitor && !cn.monitoring {
		cn.monitoring = true
		cn.send("MONITOR + " + pref)
	}
	if cn.regainAt.IsZero() {
		cn.regainAt = time.Now().Add(cn.c.regainEvery)
	}
}

func (cn *conn) tryRegain(now time.Time) {
	cn.regainLast, cn.regainAt = now, now.Add(cn.c.regainEvery)
	cn.send("NICK " + cn.c.nicks[0])
}

// monitorOffline handles RPL_MONOFFLINE: a target list of nicks, each
// possibly with !user@host.
func (cn *conn) monitorOffline(targets string) {
	if !cn.monitoring || cn.regainAt.IsZero() {
		return
	}
	now := time.Now()
	if !cn.regainLast.IsZero() && now.Sub(cn.regainLast) < min(regainGap, cn.c.regainEvery) {
		return
	}
	for _, t := range strings.Split(targets, ",") {
		nick, _, _ := strings.Cut(t, "!")
		if cn.cm.Equal([]byte(nick), []byte(cn.c.nicks[0])) {
			cn.tryRegain(now)
			return
		}
	}
}
