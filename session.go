// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"bytes"
	"errors"
	"sync/atomic"
	"time"

	"github.com/KRDucky/xdcc-core/internal/linkside"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/policy"
	"github.com/KRDucky/xdcc-core/proto"
)

// The session actor (ARCHITECTURE.md §6) owns the library end of the link.
// It never waits on a transfer: mail goes to each transfer's mailbox with a
// non-blocking send, and lines leave through a queue whose send case is
// enabled only while a line is waiting.

const (
	mailboxCapacity  = 64   // §6
	sessionQueueSize = 1024 // outbound lines held by the session
	sessionReqSize   = 256
)

var (
	errLinkDown   = errors.New("xdcc: IRC link down")
	errLinkClosed = errors.New("xdcc: IRC link closed")
	errQueueFull  = errors.New("xdcc: outbound queue full")
)

type mailKind uint8

const (
	mailOffer mailKind = iota
	mailAccept
	mailNotice
	mailLinkDown
	mailLinkClosed
)

// mail is one item for a transfer. Byte slices point into an InboundLine,
// which nothing modifies after delivery.
//
// gen and idle say which request the mail belongs to, as the session saw
// it when it delivered the mail: the transfer's request generation (sent
// with expectOffer), and whether the route was between requests. The
// mailbox is the transfer's, not the attempt's, so an attempt uses them to
// tell mail for its own request from mail left by an earlier one or by the
// retry wait (R1).
type mail struct {
	kind   mailKind
	gen    uint64
	idle   bool
	offer  proto.DCCOffer
	accept proto.DCCAccept
	text   []byte
}

// lineReq asks the session to queue a line. state arbitrates between the
// session taking it and the transfer abandoning it, so an abandoned request
// is never sent later.
type lineReq struct {
	line      proto.OutboundLine
	class     link.LineClass
	waitReady bool         // hold until the link is ready instead of failing
	reply     chan error   // capacity 1
	state     atomic.Int32 // 0 pending, 1 taken by the session, 2 abandoned
}

func newLineReq(line proto.OutboundLine, class link.LineClass, waitReady bool) *lineReq {
	return &lineReq{line: line, class: class, waitReady: waitReady, reply: make(chan error, 1)}
}

func (r *lineReq) take() bool    { return r.state.CompareAndSwap(0, 1) }
func (r *lineReq) abandon() bool { return r.state.CompareAndSwap(0, 2) }

type sessionReqKind uint8

const (
	reqRegister sessionReqKind = iota
	reqUnregister
	reqLine
	reqExpect
)

// expectKind is what a transfer tells the session it is about to wait for,
// before it sends the line that asks for it.
type expectKind uint8

const (
	expectNothing expectKind = iota // the attempt ended
	expectOffer                     // XDCC SEND follows
	expectAccept                    // DCC RESUME follows; tail is set
)

type sessionReq struct {
	kind   sessionReqKind
	t      *transfer
	line   *lineReq
	expect expectKind
	tail   proto.ReplyTail
	pos    uint64 // expectAccept: the RESUME's position
	gen    uint64 // expectOffer: the transfer's request generation
}

// routePhase is where a route is in its current request, as the session
// sees it.
type routePhase uint8

const (
	phaseAwaiting routePhase = iota // request sent, no offer delivered yet
	phaseOffered                    // an offer was delivered for this request
	phaseIdle                       // registered, or between attempts
)

// route is one registered transfer. Several routes can match one nick: a
// nick named in WithAcceptNicks can also be another transfer's bot, and
// routes follow nick changes. pick chooses among them (§6, "Routing").
type route struct {
	t     *transfer
	bots  [][]byte // the requested bot first, then accepted nicks
	phase routePhase
	gen   uint64          // the transfer's generation of the current request
	order uint64          // when the current request was made: lower is older
	name  []byte          // wire name of the last offer delivered, nil before one
	tail  proto.ReplyTail // the pending RESUME's tail; Kind None when none
	pos   uint64          // the pending RESUME's position
	// earlier are the RESUMEs of this transfer's earlier attempts, newest
	// last, at most maxEarlierResumes: an ACCEPT for one of them is late.
	earlier []sentResume
}

// sentResume is a RESUME as sent: the tail and position its ACCEPT echoes.
type sentResume struct {
	tail proto.ReplyTail
	pos  uint64
}

// maxEarlierResumes bounds the earlier RESUMEs a route remembers.
const maxEarlierResumes = 4

// retire moves the pending RESUME, if any, to the earlier ones.
func (rt *route) retire() {
	if rt.tail.Kind == proto.ReplyTailNone {
		return
	}
	if len(rt.earlier) >= maxEarlierResumes {
		rt.earlier = append(rt.earlier[:0], rt.earlier[1:]...)
	}
	rt.earlier = append(rt.earlier, sentResume{rt.tail, rt.pos})
	rt.tail, rt.pos = proto.ReplyTail{}, 0
}

// mail returns mail of kind stamped with the route's current request.
func (rt *route) mail(kind mailKind) mail {
	return mail{kind: kind, gen: rt.gen, idle: rt.phase == phaseIdle}
}

// lateAccept reports whether a CTCP is an ACCEPT that answers one of the
// route's earlier RESUMEs exactly: the same port or token, and the same
// position (PROTOCOL_SPEC.md §9 rules 2 and 3).
func (rt *route) lateAccept(ctcp proto.CTCP) bool {
	for _, e := range rt.earlier {
		m, err := proto.ParseDCC(ctcp, e.tail.Kind)
		if err == nil && m.Kind == proto.DCCMessageAccept && tailMatches(e.tail, m.Accept.Tail) && m.Accept.Position == e.pos {
			return true
		}
	}
	return false
}

// acceptRank is how well an ACCEPT fits the route, lower first: 0 answers
// the pending RESUME by its tail, 1 answers an earlier RESUME exactly and
// not the pending one (late), 2 is for the pending RESUME's kind but
// matches neither (the machine fails it as a mismatch).
func (rt *route) acceptRank(ctcp proto.CTCP) (bool, uint8) {
	if rt.tail.Kind != proto.ReplyTailNone {
		m, err := proto.ParseDCC(ctcp, rt.tail.Kind)
		if err == nil && m.Kind == proto.DCCMessageAccept {
			switch {
			case tailMatches(rt.tail, m.Accept.Tail) && m.Accept.Position == rt.pos:
				return true, 0
			case rt.lateAccept(ctcp):
				return true, 1
			case tailMatches(rt.tail, m.Accept.Tail):
				return true, 0
			}
			return true, 2
		}
	}
	return rt.lateAccept(ctcp), 1
}

type session struct {
	l      *linkCore
	reqs   chan sessionReq
	stop   chan struct{} // closed by Shutdown
	exited chan struct{}

	epoch  link.Epoch
	ready  bool
	closed bool // permanently down
	own    []byte
	cm     proto.CaseMapping
	routes map[*transfer]*route
	order  uint64 // last route order handed out
	out    []link.OutboundItem
	held   []*lineReq // waiting for the link to be ready

	dropped atomic.Uint64 // lines dropped: best effort when full, or stale
	ignored atomic.Uint64 // inbound lines not routed
	limited atomic.Uint64 // matched offers dropped by the rate limit

	// rate limits offers per requested nick (SECURITY.md T9); nil means
	// none. Only this goroutine uses it, on time since start.
	rate  *policy.OfferRateLimiter
	start time.Time
}

// linkCore is the library side of a link (internal/linkside).
type linkCore = linkside.Core[link.Event, link.OutboundItem]

// libraryEnd returns l's library side, or nil for a nil or zero link.
func libraryEnd(l *link.Link) *linkCore {
	if l == nil {
		return nil
	}
	return linkside.Of[link.Event, link.OutboundItem](l)
}

func newSession(l *linkCore) *session {
	return &session{
		l:      l,
		reqs:   make(chan sessionReq, sessionReqSize),
		stop:   make(chan struct{}),
		exited: make(chan struct{}),
		routes: map[*transfer]*route{},
		start:  time.Now(),
	}
}

func (s *session) run() {
	defer close(s.exited)
	defer func() {
		if recover() != nil {
			s.goDown(true) // fail what depends on the link; the Client stays usable for Shutdown
		}
		s.flush()
		s.l.Close()
	}()
	hostClosed, readerClosed := s.l.HostClosed(), s.l.ReaderClosed()
	for {
		var outCh chan<- link.OutboundItem
		var head link.OutboundItem
		if len(s.out) > 0 {
			outCh, head = s.l.Outbound(), s.out[0]
		}
		select {
		case ev := <-s.l.Events():
			s.event(ev)
		case <-hostClosed:
			hostClosed = nil
			s.goDown(true)
		case <-readerClosed:
			readerClosed = nil
			s.goDown(true)
		case r := <-s.reqs:
			s.request(r)
		case outCh <- head:
			s.out[0] = link.OutboundItem{}
			s.out = s.out[1:]
		case <-s.stop:
			return
		}
	}
}

// flush hands over queued lines without waiting, before the outbound channel
// closes at shutdown.
func (s *session) flush() {
	for _, it := range s.out {
		select {
		case s.l.Outbound() <- it:
		default:
			s.dropped.Add(1)
		}
	}
	s.out = nil
}

func (s *session) event(ev link.Event) {
	if s.closed {
		return
	}
	switch ev.Kind {
	case link.EventReady:
		if ev.Epoch < s.epoch || ev.Epoch == s.epoch && s.ready {
			return // stale or repeated
		}
		if s.ready {
			// A new connection means the old one is gone, even if its
			// EventDown has not arrived: requests sent on it are lost.
			s.goDown(false)
		}
		s.epoch, s.ready = ev.Epoch, true
		s.own, s.cm = append([]byte(nil), ev.OwnNick...), ev.CaseMapping
		if s.rate != nil {
			s.rate.SetCaseMapping(ev.CaseMapping) // an unsupported mapping keeps the last one
		}
		held := s.held
		s.held = nil
		for _, r := range held {
			s.queue(r)
		}
	case link.EventNickChanged:
		if ev.Epoch == s.epoch {
			s.own = append([]byte(nil), ev.Nick...)
		}
	case link.EventDown:
		if ev.Epoch == s.epoch {
			s.goDown(false)
		}
	case link.EventLine:
		if ev.Epoch == s.epoch && s.ready {
			s.line(ev.Line)
		}
	}
}

// goDown drops queued lines and tells every transfer. Transfers in Data
// continue: DCC is a separate connection.
func (s *session) goDown(permanent bool) {
	s.ready = false
	s.dropped.Add(uint64(len(s.out)))
	s.out = nil
	// A held request fails as the link does: for good when it closed.
	errHeld, kind := errLinkDown, mailLinkDown
	if permanent {
		s.closed = true
		errHeld, kind = errLinkClosed, mailLinkClosed
	}
	for _, r := range s.held {
		if r.take() {
			r.reply <- errHeld
		}
	}
	s.held = nil
	for t, rt := range s.routes {
		t.deliver(rt.mail(kind))
	}
}

func (s *session) request(r sessionReq) {
	switch r.kind {
	case reqRegister:
		s.order++
		rt := &route{t: r.t, bots: [][]byte{r.t.req.bot.Bytes()}, phase: phaseIdle, order: s.order}
		for _, n := range r.t.req.acceptNicks {
			rt.bots = append(rt.bots, n.Bytes())
		}
		s.routes[r.t] = rt
		if s.closed {
			r.t.deliver(mail{kind: mailLinkClosed})
		}
	case reqUnregister:
		delete(s.routes, r.t)
	case reqExpect:
		rt := s.routes[r.t]
		if rt == nil {
			return
		}
		switch r.expect {
		case expectNothing:
			rt.retire()
			rt.phase = phaseIdle
		case expectOffer:
			rt.retire()
			s.order++
			rt.phase, rt.order, rt.gen = phaseAwaiting, s.order, r.gen
		case expectAccept:
			rt.retire()
			rt.tail, rt.pos = r.tail, r.pos
		}
	case reqLine:
		switch {
		case s.closed:
			if r.line.take() {
				r.line.reply <- errLinkClosed
			}
		case !s.ready && r.line.waitReady:
			s.hold(r.line)
		case !s.ready:
			if r.line.take() {
				r.line.reply <- errLinkDown
			}
			s.dropped.Add(1)
		default:
			s.queue(r.line)
		}
	}
}

// hold keeps a request until the link is ready. The held list is bounded by
// sessionQueueSize, the most that EventReady could queue anyway (SEC-7).
// Requests the transfer abandoned, after LineSendTimeout, are dropped first;
// if the list is still full, the new request fails as a full queue does.
func (s *session) hold(r *lineReq) {
	if len(s.held) >= sessionQueueSize {
		live := s.held[:0]
		for _, h := range s.held {
			if h.state.Load() == 0 {
				live = append(live, h)
			}
		}
		clear(s.held[len(live):])
		s.held = live
	}
	if len(s.held) >= sessionQueueSize {
		if r.take() {
			r.reply <- errQueueFull
		}
		s.dropped.Add(1)
		return
	}
	s.held = append(s.held, r)
}

func (s *session) queue(r *lineReq) {
	if !r.take() {
		return // abandoned by the transfer
	}
	if len(s.out) >= sessionQueueSize {
		s.dropped.Add(1)
		r.reply <- errQueueFull
		return
	}
	s.out = append(s.out, link.OutboundItem{Epoch: s.epoch, Line: r.line, Class: r.class})
	r.reply <- nil
}

// line routes one inbound line. Parse failures change nothing (§6, rule 1).
func (s *session) line(l link.InboundLine) {
	msg, err := proto.ParseIRCMessage(l.Bytes())
	if err != nil {
		s.ignored.Add(1)
		return
	}
	sender, ok := msg.SourceNick()
	if !ok {
		s.ignored.Add(1)
		return
	}
	cmd := msg.Command()
	if equalFoldASCII(cmd, "NICK") && msg.NumParams() >= 1 {
		s.nickChange(sender, msg.Param(0))
		return
	}
	c, isCtcp, cerr := proto.ExtractCTCP(&msg)
	if isCtcp {
		if cerr != nil || !c.MayCarryDCCOffer(s.own, s.cm) {
			s.ignored.Add(1) // §4 rule 5: DCC only by PRIVMSG to us
			return
		}
		// An offer parses without a pending tail; ACCEPT needs the
		// route's tail kind, so it is parsed per candidate.
		if m, err := proto.ParseDCC(c.CTCP, proto.ReplyTailNone); err == nil {
			rt := (*route)(nil)
			if m.Kind == proto.DCCMessageSend {
				rt = s.pick(sender, func(rt *route) (bool, uint8) {
					name := m.Offer.WireName.Bytes()
					return true, b2u(!(rt.name != nil && bytes.Equal(rt.name, name)))*4 + uint8(rt.phase)
				})
			}
			if rt == nil {
				s.ignored.Add(1)
				return
			}
			// Repeat offers for a request that already has one are
			// rate limited per nick, only after matching (SECURITY.md
			// §10): a flood from the bot itself ends here, before the
			// transfer's mailbox, which it would otherwise overflow,
			// failing the attempt. The first offer for each request
			// always passes and spends nothing, so retries and later
			// requests never wait for a flood's budget to refill.
			// Offers to a route between requests answer none, and are
			// limited the same way.
			if rt.phase != phaseAwaiting && s.rate != nil && !s.rate.Check(sender, time.Since(s.start)).IsAllowed() {
				s.limited.Add(1)
				s.ignored.Add(1)
				return
			}
			ml := rt.mail(mailOffer)
			ml.offer = m.Offer
			if !ml.idle {
				rt.phase = phaseOffered
			}
			rt.name = append(rt.name[:0], m.Offer.WireName.Bytes()...)
			rt.t.deliver(ml)
			return
		}
		var acc proto.DCCAccept
		rt := s.pick(sender, func(rt *route) (bool, uint8) { return rt.acceptRank(c.CTCP) })
		if rt == nil {
			s.ignored.Add(1)
			return
		}
		if _, r := rt.acceptRank(c.CTCP); r == 1 {
			// The late answer to a RESUME an earlier attempt gave up on
			// (ARCHITECTURE.md §7.8): not for the pending RESUME, so it
			// is ignored, not a mismatch. It shows the sender answers
			// RESUME, so the transfer need not restart from zero.
			rt.t.lateAccept.Store(true)
			s.ignored.Add(1)
			return
		}
		if m, err := proto.ParseDCC(c.CTCP, rt.tail.Kind); err == nil {
			acc = m.Accept
		}
		ml := rt.mail(mailAccept)
		ml.accept = acc
		rt.t.deliver(ml)
		return
	}
	if equalFoldASCII(cmd, "NOTICE") && msg.NumParams() == 2 && s.cm.Equal(msg.Param(0), s.own) {
		if rt := s.pick(sender, func(rt *route) (bool, uint8) { return true, uint8(rt.phase) }); rt != nil {
			ml := rt.mail(mailNotice)
			ml.text = msg.Param(1)
			rt.t.deliver(ml)
			return
		}
	}
	s.ignored.Add(1)
}

// pick chooses the route for a message from nick, deterministically (§6,
// "Routing"). rank says whether a route may take the message and how well
// it fits, lower first. Ties go to the route whose bot is nick over one that
// only accepts nick, then to the oldest request.
func (s *session) pick(nick []byte, rank func(*route) (bool, uint8)) *route {
	var best *route
	var bestKey [3]uint64
	for _, rt := range s.routes {
		idx := -1
		for i, b := range rt.bots {
			if s.cm.Equal(b, nick) {
				idx = i
				break
			}
		}
		if idx < 0 {
			continue
		}
		ok, r := rank(rt)
		if !ok {
			continue
		}
		key := [3]uint64{uint64(r), uint64(b2u(idx > 0)), rt.order}
		if best == nil || less(key, bestKey) {
			best, bestKey = rt, key
		}
	}
	return best
}

func less(a, b [3]uint64) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func b2u(b bool) uint8 {
	if b {
		return 1
	}
	return 0
}

// tailMatches reports whether an ACCEPT's tail answers the RESUME sent: the
// same port for active DCC, the same token for passive.
func tailMatches(sent, got proto.ReplyTail) bool {
	if sent.Kind != got.Kind {
		return false
	}
	if sent.Kind == proto.ReplyTailPassive {
		return sent.Token == got.Token
	}
	return sent.Port == got.Port
}

// nickChange follows a bot that changes nick, so its offer still matches.
func (s *session) nickChange(old, now []byte) {
	if s.cm.Equal(old, s.own) {
		s.own = append([]byte(nil), now...)
		return
	}
	for _, rt := range s.routes {
		for i, b := range rt.bots {
			if s.cm.Equal(b, old) {
				rt.bots[i] = append([]byte(nil), now...)
				if i == 0 {
					// Lines to the bot follow it too (R10). A nick
					// that cannot address a line keeps the last one.
					if nick, err := proto.ParseBotNick(rt.bots[0]); err == nil {
						rt.t.botNick.Store(&nick)
					}
				}
			}
		}
	}
}

func equalFoldASCII(b []byte, upper string) bool {
	if len(b) != len(upper) {
		return false
	}
	for i := range b {
		c := b[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if c != upper[i] {
			return false
		}
	}
	return true
}
