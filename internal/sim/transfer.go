// SPDX-License-Identifier: GPL-3.0-or-later

package sim

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type transfer struct {
	bot     *Bot
	id      int
	nick    string
	pack    *Pack
	attempt int
	passive bool
	content Content
	size    uint64
	name    string
	token   string
	port    int
	ln      net.Listener
	hold    int // FaultRefuse: a bound, non-listening socket holding port; 0 if none
	faults  []Fault
	seed    uint64

	cancel     chan struct{}
	cancelOnce sync.Once
	peer       chan netip.AddrPort
	finished   chan struct{}

	mu      sync.Mutex
	resume  uint64
	started bool

	// Owned by the bot's actor.
	closing bool // CANCEL or restrictsend has closed it
}

type evKind uint8

const (
	evReminder evKind = iota
	evConnected
	evMisleading
	evAck
	evEnded
)

type transferEvent struct {
	t       *transfer
	kind    evKind
	n       uint64
	sent    uint64
	left    time.Duration
	reason  string
	guessed bool
	wide    bool // the view read 8-byte frames at the end
	early   bool // lastack >= size came too early (ackView.early)
	start   uint64
	md5     [16]byte
	elapsed time.Duration // connected to end, for Texts34
}

func (t *transfer) has(k FaultKind) bool {
	_, ok := t.fault(k)
	return ok
}

func (t *transfer) fault(k FaultKind) (Fault, bool) {
	for _, f := range t.faults {
		if f.Kind == k {
			return f, true
		}
	}
	return Fault{}, false
}

func (t *transfer) abort() {
	t.cancelOnce.Do(func() {
		close(t.cancel)
		if t.ln != nil {
			t.ln.Close()
		}
	})
}

// setResume records a RESUME position. It fails once data has started.
func (t *transfer) setResume(pos uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.started {
		return false
	}
	t.resume = pos
	return true
}

func (t *transfer) post(ev transferEvent) {
	ev.t = t
	t.bot.post(ev)
}

func (t *transfer) run() {
	defer close(t.finished)
	if t.hold > 0 {
		defer syscall.Close(t.hold)
	}
	conn, reason := t.connect()
	if conn == nil {
		t.post(transferEvent{kind: evEnded, reason: reason})
		return
	}
	t.mu.Lock()
	t.started = true
	start := t.resume
	t.mu.Unlock()
	t.post(transferEvent{kind: evConnected, n: start})
	t.post(t.send(conn, start))
}

// connect waits for the receiver: an inbound connection for an active offer,
// or the receiver's reply and an outbound connection for a passive one. It
// repeats the "DCC pending" reminder [I1 §12].
func (t *transfer) connect() (net.Conn, string) {
	cfg := &t.bot.cfg
	deadline := time.NewTimer(cfg.ConnectWait)
	defer deadline.Stop()
	// Reminders post through post(), so connect waits for any callback
	// already running before it returns.
	var rwg sync.WaitGroup
	var reminders []*time.Timer
	for _, at := range cfg.Reminders {
		if at < cfg.ConnectWait {
			left := cfg.ConnectWait - at
			rwg.Add(1)
			reminders = append(reminders, time.AfterFunc(at, func() {
				defer rwg.Done()
				t.post(transferEvent{kind: evReminder, left: left})
			}))
		}
	}
	defer func() {
		for _, r := range reminders {
			if r.Stop() {
				rwg.Done() // stopped before it ran
			}
		}
		rwg.Wait()
	}()

	if !t.passive && t.has(FaultUnreachable) {
		// The advertised port refuses, but the transfer waits as a bot
		// behind an unreachable port does, until cancelled or timed out.
		select {
		case <-t.cancel:
			return nil, "cancelled"
		case <-deadline.C:
			return nil, "timeout waiting for connection"
		}
	}
	if !t.passive {
		got := make(chan net.Conn, 1)
		go func() {
			c, err := t.ln.Accept()
			if err != nil {
				c = nil
			}
			got <- c // nil once the listener is closed
		}()
		take := func() net.Conn {
			t.ln.Close() // accept exactly one connection; ends a pending Accept
			return <-got
		}
		select {
		case c := <-got:
			t.ln.Close()
			if c == nil {
				return nil, "cancelled"
			}
			return c, ""
		case <-t.cancel:
			if c := take(); c != nil {
				c.Close()
			}
			return nil, "cancelled"
		case <-deadline.C:
			if c := take(); c != nil {
				return c, "" // accepted at the deadline: use it, never leak it
			}
			return nil, "timeout waiting for connection"
		}
	}
	select {
	case ap := <-t.peer:
		ctx, stop := context.WithTimeout(context.Background(), cfg.ConnectWait)
		defer stop()
		go func() {
			select {
			case <-t.cancel:
				stop()
			case <-ctx.Done():
			}
		}()
		var d net.Dialer
		if src := cfg.PassiveSource; src.IsValid() && src.Unmap().Is4() == ap.Addr().Unmap().Is4() {
			d.LocalAddr = net.TCPAddrFromAddrPort(netip.AddrPortFrom(src, 0))
		}
		c, err := d.DialContext(ctx, "tcp", ap.String())
		if err != nil {
			return nil, "passive connect failed"
		}
		return c, ""
	case <-t.cancel:
		return nil, "cancelled"
	case <-deadline.C:
		return nil, "timeout waiting for connection"
	}
}

// send runs the data phase from start. iroffer-like sends run ahead of the
// ACKs, then waits until lastack >= size or the idle timeout, and closes
// with shutdown then close [I1 §10]. spec-1994 sends a packet and waits for
// its ACK [S4].
func (t *transfer) send(conn net.Conn, start uint64) transferEvent {
	began := time.Now()
	cfg := &t.bot.cfg
	iroffer := cfg.Profile == IrofferLike
	end := transferEvent{kind: evEnded}
	tc, _ := conn.(*net.TCPConn)
	watching := make(chan struct{})
	defer close(watching)
	go func() {
		select {
		case <-t.cancel:
			conn.Close() // unblock a pending Write or Read at once
		case <-watching:
		}
	}()

	var mu sync.Mutex
	view := newAckView(t.size, start, iroffer && cfg.Mirc64, iroffer)
	view.keep = cfg.TraceAcks
	// written is the position up to which data has been handed to the
	// socket, raised before each write: no honest ACK can exceed it, which
	// is how the view tells an early lastack >= size (§11.3).
	var written atomic.Uint64
	written.Store(start)
	notify := make(chan struct{}, 1)
	readerDone := make(chan struct{})
	var readErr error
	// FaultNoAckRead: the ACKs are not read while data is sent; they queue
	// in the socket buffers. Reading starts once the data is out, so the
	// close stays a FIN: closing with ACKs unread would make it a reset.
	// The buffers keep their default sizes. Shrinking them to make the
	// receiver's ACK writes block is host-dependent: on some kernels it
	// stops the data too. A test that needs the writes to block holds
	// them in the receiver's connection (TestAckNeverRead's ackGate).
	readNow := make(chan struct{})
	noAckRead := iroffer && t.has(FaultNoAckRead)
	if !noAckRead {
		close(readNow)
	}
	startReading := sync.OnceFunc(func() {
		if noAckRead {
			close(readNow)
		}
	})
	go func() {
		defer close(readerDone)
		select {
		case <-readNow:
		case <-watching:
			return
		}
		buf := make([]byte, 4096)
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				mu.Lock()
				view.feed(buf[:n])
				view.judge(written.Load())
				mu.Unlock()
				select {
				case notify <- struct{}{}:
				default:
				}
			}
			if err != nil {
				mu.Lock()
				readErr = err
				mu.Unlock()
				select {
				case notify <- struct{}{}:
				default:
				}
				return
			}
		}
	}()
	highwater := func() (uint64, error) {
		mu.Lock()
		defer mu.Unlock()
		return view.highwater, readErr
	}
	hard := false // set with SetLinger(0): the close is meant to be a reset
	finish := func(reason string, sent uint64) transferEvent {
		startReading()
		if tc != nil && !hard {
			// Send FIN, then let the reader drain until the receiver
			// closes. Closing with unread ACKs queued makes the kernel
			// send RST, and the receiver's kernel then discards data the
			// receiver has not read yet.
			tc.CloseWrite()
			select {
			case <-readerDone:
			case <-time.After(min(cfg.IdleTimeout, time.Second)):
			case <-t.cancel:
			}
		}
		conn.Close()
		<-readerDone
		mu.Lock()
		end.reason, end.sent, end.n, end.guessed = reason, sent, view.highwater, view.guessedWide
		end.wide, end.early, end.start = view.wide, view.early, start
		end.elapsed = time.Since(began)
		values := append([]uint64(nil), view.values...)
		mu.Unlock()
		for _, v := range values {
			t.post(transferEvent{kind: evAck, n: v})
		}
		if reason == "completed" && iroffer {
			end.md5 = digestMD5(t.content)
		}
		return end
	}
	// waitAck waits until the high-water mark reaches target, the reader
	// fails, the idle timeout passes, or the transfer is cancelled.
	waitAck := func(target uint64) string {
		idle := time.NewTimer(cfg.IdleTimeout)
		defer idle.Stop()
		last, _ := highwater()
		for {
			hw, err := highwater()
			if hw >= target {
				return ""
			}
			if err != nil {
				return "peer closed"
			}
			if hw != last {
				last = hw
				idle.Reset(cfg.IdleTimeout) // the timeout is for no contact, not the whole wait
			}
			select {
			case <-notify:
			case <-idle.C:
				return "timeout waiting for ack"
			case <-t.cancel:
				return "cancelled"
			}
		}
	}

	if t.has(FaultBlackHole) {
		select {
		case <-t.cancel:
		case <-time.After(cfg.IdleTimeout):
		}
		return finish("black hole", 0)
	}

	rng := rand.New(rand.NewPCG(t.seed, uint64(t.attempt)))
	limit := t.size
	if f, ok := t.fault(FaultExtraBytes); ok {
		limit += f.N
	}
	chunk := uint64(8192)
	if !iroffer {
		chunk = 1024 // S4's packets; the size is not specified, 1 KiB was usual
	}
	var delay time.Duration
	if f, ok := t.fault(FaultSlow); ok {
		chunk, delay = max(f.N, 1), f.Delay
	}
	misleading := false
	buf := make([]byte, chunk)
	pos := start
	for pos < limit {
		select {
		case <-t.cancel:
			return finish("cancelled", pos-start)
		default:
		}
		n := min(chunk, limit-pos)
		for _, f := range t.faults {
			switch f.Kind {
			case FaultResetAt, FaultCloseAt, FaultStallAt, FaultMisleadingCompleted, FaultHalfOpen:
				if f.Offset > pos && f.Offset < pos+n {
					n = f.Offset - pos
				}
				if f.Offset != pos {
					continue
				}
				switch f.Kind {
				case FaultResetAt:
					if tc != nil {
						tc.SetLinger(0)
						hard = true
					}
					return finish("reset", pos-start)
				case FaultCloseAt:
					return finish("closed early", pos-start)
				case FaultStallAt:
					select {
					case <-t.cancel:
					case <-time.After(cfg.IdleTimeout):
					}
					return finish("stalled", pos-start)
				case FaultHalfOpen:
					// The peer is gone without a word: nothing more is
					// sent, and nothing is closed until the bot stops.
					<-t.cancel
					if tc != nil {
						tc.SetLinger(0)
						hard = true
					}
					return finish("half-open", pos-start)
				case FaultMisleadingCompleted:
					if !misleading {
						misleading = true
						t.post(transferEvent{kind: evMisleading})
					}
				}
			}
		}
		p := buf[:n]
		got := uint64(0)
		if pos < t.size {
			got = uint64(t.content.ReadAt(p[:min(n, t.size-pos)], pos))
		}
		for i := got; i < n; i++ {
			p[i] = byte(rng.Uint32()) // bytes beyond the offered size
		}
		if f, ok := t.fault(FaultCorruptAt); ok && f.Offset >= pos && f.Offset < pos+n {
			p[f.Offset-pos] ^= 0xff
		}
		written.Store(pos + n)
		conn.SetWriteDeadline(time.Now().Add(cfg.IdleTimeout))
		if _, err := conn.Write(p); err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return finish("timeout writing", pos-start)
			}
			return finish("peer closed", pos-start)
		}
		pos += n
		if !iroffer {
			if r := waitAck(min(pos, t.size)); r != "" {
				return finish(r, pos-start)
			}
		}
		if delay > 0 {
			select {
			case <-t.cancel:
				return finish("cancelled", pos-start)
			case <-time.After(delay):
			}
		}
	}
	if t.has(FaultCloseBeforeFinalAck) {
		return finish("closed before final ack", pos-start)
	}
	if t.has(FaultRSTAfterLastByte) {
		if tc != nil {
			tc.SetLinger(0)
			hard = true
		}
		return finish("reset after last byte", pos-start)
	}
	startReading()
	if iroffer {
		if r := waitAck(t.size); r != "" {
			return finish(r, pos-start)
		}
		if tc != nil {
			tc.CloseWrite()
			tc.CloseRead()
		}
	}
	return finish("completed", pos-start)
}

// holdPort binds a TCP socket to an ephemeral port on addr without
// listening, and returns it with the port.
func holdPort(addr netip.Addr) (int, int, error) {
	family := syscall.AF_INET
	if !addr.Is4() {
		family = syscall.AF_INET6
	}
	fd, err := syscall.Socket(family, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, 0, err
	}
	var sa syscall.Sockaddr
	if addr.Is4() {
		sa = &syscall.SockaddrInet4{Addr: addr.As4()}
	} else {
		sa = &syscall.SockaddrInet6{Addr: addr.As16()}
	}
	if err := syscall.Bind(fd, sa); err != nil {
		syscall.Close(fd)
		return 0, 0, err
	}
	got, err := syscall.Getsockname(fd)
	if err != nil {
		syscall.Close(fd)
		return 0, 0, err
	}
	switch a := got.(type) {
	case *syscall.SockaddrInet4:
		return fd, a.Port, nil
	case *syscall.SockaddrInet6:
		return fd, a.Port, nil
	}
	syscall.Close(fd)
	return 0, 0, errors.New("sim: unexpected socket address")
}
