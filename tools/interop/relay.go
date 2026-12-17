// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KRDucky/xdcc-core/internal/linkside"
	"github.com/KRDucky/xdcc-core/internal/rawline"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/proto"
)

// relay sits between two links: the library's (a Client consumes its
// library end, the relay holds its host end) and the built-in IRC client's
// (ircclient holds its host end, the relay plays its library end). Lines
// pass through unchanged, except that:
//
//   - every line in both directions is logged with a timestamp;
//   - an optional rewrite changes the library's XDCC requests, to send a
//     form the library does not write itself (CTCP XDCC);
//   - the harness can inject lines (JOIN, PART, PRIVMSG <sender> :resend)
//     into the current connection;
//   - a hook runs after each XDCC request has been handed to ircclient.
//
// The library and ircclient are exercised exactly as a host would use them;
// the relay only observes and adds lines, so it reaches the library end of
// the second link through internal/linkside, which hosts cannot import.
type relay struct {
	lib  link.Host                                     // host end of the library's link
	irc  *linkside.Core[link.Event, link.OutboundItem] // library end of ircclient's link
	log  *lineLog
	bot  []byte // the sender's nick, for request detection
	ctcp bool   // rewrite plain XDCC requests as CTCP

	inject    chan link.OutboundItem
	epoch     atomic.Uint64
	onRequest func(n int) // after the n-th request line, from 1
	requests  atomic.Int64
	ready     chan struct{} // closed at the first EventReady
	readyOnce sync.Once
	ison      chan string // the nick lists of ISON replies (303)
}

func newRelay(lib link.Host, ircLink *link.Link, log *lineLog, bot string, ctcp bool) *relay {
	return &relay{
		lib: lib, irc: linkside.Of[link.Event, link.OutboundItem](ircLink),
		log: log, bot: []byte(bot), ctcp: ctcp,
		inject: make(chan link.OutboundItem, 16),
		ready:  make(chan struct{}),
		ison:   make(chan string, 4),
	}
}

// run pumps both directions until the library shuts down or ircclient
// closes its end.
func (r *relay) run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); r.inbound(ctx) }()
	go func() { defer wg.Done(); r.outbound() }()
	wg.Wait()
}

func (r *relay) inbound(ctx context.Context) {
	defer r.lib.Inbound.Close()
	for {
		select {
		case ev := <-r.irc.Events():
			switch ev.Kind {
			case link.EventReady:
				r.epoch.Store(uint64(ev.Epoch))
				r.log.add("*", fmt.Sprintf("ready epoch=%d nick=%s", ev.Epoch, ev.OwnNick))
				r.readyOnce.Do(func() { close(r.ready) })
			case link.EventLine:
				r.epoch.Store(uint64(ev.Epoch))
				r.log.add("<", string(ev.Line.Bytes()))
				if f := bytes.SplitN(ev.Line.Bytes(), []byte(" "), 4); len(f) == 4 && string(f[1]) == "303" {
					select {
					case r.ison <- string(bytes.TrimPrefix(f[3], []byte(":"))):
					default:
					}
				}
			case link.EventDown:
				r.log.add("*", fmt.Sprintf("down epoch=%d reason=%v", ev.Epoch, ev.Reason))
			case link.EventNickChanged:
				r.log.add("*", fmt.Sprintf("nick %s", ev.Nick))
			}
			if err := r.lib.Inbound.Deliver(ctx, ev); err != nil {
				return
			}
		case <-r.irc.HostClosed():
			return
		}
	}
}

func (r *relay) outbound() {
	defer r.irc.Close()
	libOut := r.lib.Outbound.C()
	for {
		var item link.OutboundItem
		var ok, injected bool
		select {
		case item, ok = <-libOut:
			if !ok {
				return
			}
		case item = <-r.inject:
			ok, injected = true, true
		}
		isReq := !injected && r.isRequest(item.Line.Bytes())
		if isReq && r.ctcp {
			item.Line = r.toCTCP(item.Line)
		}
		mark := ">"
		if injected {
			mark = "+"
		}
		r.log.add(mark, string(item.Line.Bytes()))
		select {
		case r.irc.Outbound() <- item:
		case <-r.irc.ReaderClosed():
			r.lib.Outbound.Close()
			return
		}
		if isReq {
			n := int(r.requests.Add(1))
			if r.onRequest != nil {
				go r.onRequest(n)
			}
		}
	}
}

// waitNick waits until nick is on IRC, asking with ISON once a second. The
// library ignores the replies.
func (r *relay) waitNick(ctx context.Context, nick string) error {
	select {
	case <-r.ready:
	case <-ctx.Done():
		return ctx.Err()
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if err := r.send("ISON " + nick); err != nil {
			return err
		}
		select {
		case list := <-r.ison:
			for _, n := range strings.Fields(list) {
				if strings.EqualFold(n, nick) {
					return nil
				}
			}
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// requestCount is the number of request lines passed so far.
func (r *relay) requestCount() int { return int(r.requests.Load()) }

// isRequest reports whether line is "PRIVMSG <bot> :XDCC SEND ..." or
// "XDCC GET ...", in any case. XDCC CANCEL and REMOVE are not requests: a
// cancel counted as one made the resend trigger fire before the library's
// new request, so the re-offer arrived with no request to answer.
func (r *relay) isRequest(line []byte) bool {
	f := bytes.SplitN(line, []byte(" "), 3)
	if len(f) < 3 || !bytes.EqualFold(f[0], []byte("PRIVMSG")) || !bytes.EqualFold(f[1], r.bot) {
		return false
	}
	w := bytes.Fields(bytes.TrimPrefix(f[2], []byte(":")))
	return len(w) >= 2 && bytes.EqualFold(w[0], []byte("XDCC")) &&
		(bytes.EqualFold(w[1], []byte("SEND")) || bytes.EqualFold(w[1], []byte("GET")))
}

// toCTCP wraps the request text in CTCP markers: "PRIVMSG bot :\x01XDCC
// SEND #1\x01". The library has no CTCP request form; this rewrite is the
// harness's, to ask the sender whether it accepts one (Q5).
func (r *relay) toCTCP(l proto.OutboundLine) proto.OutboundLine {
	b := l.Bytes()
	i := bytes.Index(b, []byte(" :"))
	if i < 0 {
		return l
	}
	out := append(append(append([]byte(nil), b[:i+2]...), 1), b[i+2:]...)
	out = append(out, 1)
	nl, err := rawline.New[proto.OutboundLine](out, proto.DefaultLineBudget())
	if err != nil {
		return l
	}
	return nl
}

// send injects a raw line into the current connection.
func (r *relay) send(line string) error {
	l, err := rawline.New[proto.OutboundLine]([]byte(line), proto.DefaultLineBudget())
	if err != nil {
		return err
	}
	select {
	case r.inject <- link.OutboundItem{Epoch: link.Epoch(r.epoch.Load()), Line: l, Class: link.ClassReply}:
		return nil
	case <-time.After(10 * time.Second):
		return fmt.Errorf("relay: inject %q timed out", line)
	}
}

// lineLog is a timestamped log of IRC lines and harness notes.
type lineLog struct {
	mu    sync.Mutex
	start time.Time
	w     io.Writer
}

func newLineLog(w io.Writer) *lineLog { return &lineLog{start: time.Now(), w: w} }

func (l *lineLog) add(mark, text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(l.w, "%9.3f %s %q\n", time.Since(l.start).Seconds(), mark, text)
}
