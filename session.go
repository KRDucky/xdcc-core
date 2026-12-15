// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"errors"
	"sync/atomic"

	"github.com/KRDucky/xdcc-core/link"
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
type mail struct {
	kind   mailKind
	epoch  link.LinkEpoch
	offer  proto.DccOffer
	accept proto.DccAccept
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
	reqTail
)

type sessionReq struct {
	kind sessionReqKind
	t    *transfer
	line *lineReq
	tail proto.ReplyTailKind
}

type route struct {
	t    *transfer
	bots [][]byte // the requested bot first, then accepted nicks
	tail proto.ReplyTailKind
}

type session struct {
	l      *link.IrcLink
	reqs   chan sessionReq
	stop   chan struct{} // closed by Shutdown
	exited chan struct{}

	epoch  link.LinkEpoch
	ready  bool
	closed bool // permanently down
	own    []byte
	cm     proto.CaseMapping
	routes map[*transfer]*route
	out    []link.OutboundItem
	held   []*lineReq // waiting for the link to be ready

	dropped atomic.Uint64 // lines dropped: best effort when full, or stale
	ignored atomic.Uint64 // inbound lines not routed
}

func newSession(l *link.IrcLink) *session {
	return &session{
		l:      l,
		reqs:   make(chan sessionReq, sessionReqSize),
		stop:   make(chan struct{}),
		exited: make(chan struct{}),
		routes: map[*transfer]*route{},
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

func (s *session) event(ev link.LinkEvent) {
	if s.closed {
		return
	}
	switch ev.Kind {
	case link.LinkReady:
		if ev.Epoch < s.epoch || ev.Epoch == s.epoch && s.ready {
			return // stale or repeated
		}
		if s.ready {
			// A new connection means the old one is gone, even if its
			// LinkDown has not arrived: requests sent on it are lost.
			s.goDown(false)
		}
		s.epoch, s.ready = ev.Epoch, true
		s.own, s.cm = append([]byte(nil), ev.OwnNick...), ev.CaseMapping
		held := s.held
		s.held = nil
		for _, r := range held {
			s.queue(r)
		}
	case link.LinkNickChanged:
		if ev.Epoch == s.epoch {
			s.own = append([]byte(nil), ev.Nick...)
		}
	case link.LinkDown:
		if ev.Epoch == s.epoch {
			s.goDown(false)
		}
	case link.LinkLine:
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
	for _, r := range s.held {
		if r.take() {
			r.reply <- errLinkDown
		}
	}
	s.held = nil
	kind := mailLinkDown
	if permanent {
		s.closed = true
		kind = mailLinkClosed
	}
	for t := range s.routes {
		t.deliver(mail{kind: kind, epoch: s.epoch})
	}
}

func (s *session) request(r sessionReq) {
	switch r.kind {
	case reqRegister:
		rt := &route{t: r.t, bots: [][]byte{r.t.req.bot.Bytes()}}
		for _, n := range r.t.req.acceptNicks {
			rt.bots = append(rt.bots, n.Bytes())
		}
		s.routes[r.t] = rt
		if s.closed {
			r.t.deliver(mail{kind: mailLinkClosed})
		}
	case reqUnregister:
		delete(s.routes, r.t)
	case reqTail:
		if rt := s.routes[r.t]; rt != nil {
			rt.tail = r.tail
		}
	case reqLine:
		switch {
		case s.closed:
			if r.line.take() {
				r.line.reply <- errLinkClosed
			}
		case !s.ready && r.line.waitReady:
			s.held = append(s.held, r.line)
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
	msg, err := proto.ParseIrcMessage(l.Bytes())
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
	c, isCtcp, cerr := proto.ExtractCtcp(&msg)
	if isCtcp {
		if cerr != nil || !c.MayCarryDccOffer(s.own, s.cm) {
			s.ignored.Add(1) // §4 rule 5: DCC only by PRIVMSG to us
			return
		}
		rt := s.routeFor(sender)
		if rt == nil {
			s.ignored.Add(1)
			return
		}
		m, err := proto.ParseDcc(c.Ctcp, rt.tail)
		if err != nil {
			s.ignored.Add(1)
			return
		}
		switch m.Kind {
		case proto.DccMessageSend:
			rt.t.deliver(mail{kind: mailOffer, epoch: s.epoch, offer: m.Offer})
		case proto.DccMessageAccept:
			rt.t.deliver(mail{kind: mailAccept, epoch: s.epoch, accept: m.Accept})
		default:
			s.ignored.Add(1)
		}
		return
	}
	if equalFoldASCII(cmd, "NOTICE") && msg.NumParams() == 2 && s.cm.Equal(msg.Param(0), s.own) {
		if rt := s.routeFor(sender); rt != nil {
			rt.t.deliver(mail{kind: mailNotice, epoch: s.epoch, text: msg.Param(1)})
			return
		}
	}
	s.ignored.Add(1)
}

func (s *session) routeFor(nick []byte) *route {
	for _, rt := range s.routes {
		for _, b := range rt.bots {
			if s.cm.Equal(b, nick) {
				return rt
			}
		}
	}
	return nil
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
