// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"encoding/binary"
	"errors"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// readBuffer is the largest single read handed to the storage worker.
const readBuffer = 64 << 10

// readLoop reads the DCC connection and hands each read to the transfer
// task. It waits for the task to take each read, so a slow disk throttles
// TCP (§6, "Back-pressure"). It ends at EOF, on error, or when end closes;
// a pending Read returns because closeSocket closes conn together with end.
//
// A panic, in a host-supplied conn for one, is reported to the task as
// errPanic: the attempt fails with Internal, not as a stall (R13).
func readLoop(conn net.Conn, out chan<- readResult, end <-chan struct{}, panics chan<- struct{}) {
	defer recoverTo(panics)
	for {
		buf := make([]byte, readBuffer)
		n, err := conn.Read(buf)
		select {
		case out <- readResult{data: buf[:n:n], err: err}:
		case <-end:
			return
		}
		if err != nil {
			return
		}
	}
}

// ackWriter owns the write half (PROTOCOL_SPEC.md §10). It reads a
// latest-value cell, always sends the newest position, finishes every frame
// it starts, and never stalls the read path.
//
// A write that times out is not the end of the stream: the peer may only be
// slow to read, and a stop-and-wait sender waits for the next ACK, the final
// one above all (rule 5). The writer keeps the unwritten rest of a started
// frame and tries again, so the stream stays aligned; a frame of which
// nothing was written is dropped for the newest position. Any other write
// error means the write half is gone and nothing more can be sent, so the
// writer stops. That does not fail the attempt: ACKs are advisory (rule 7),
// and a sender that resets right after its last byte leaves that byte
// readable while the ACK write already fails. The read path decides.
type ackWriter struct {
	conn   net.Conn
	wide   bool // 8-byte ACKs (§11.4, D9, or as the AckPolicy forces)
	mu     sync.Mutex
	pos    uint64
	sent   uint64 // the newest position whose frame is fully written
	notify chan struct{}
	quit   chan struct{}
	once   sync.Once
	exited chan struct{}
	reset  atomic.Bool // a write saw the peer's reset (see wasReset)
	panics chan<- struct{}
}

// wasReset reports whether a write saw ECONNRESET or EPIPE. Linux reports
// a received RST once, to whichever call comes first; when that is an ACK
// write, the next read returns a plain EOF. Only an offer without a size
// cares, since there a clean EOF is the end (ARCHITECTURE.md §7.4).
func (w *ackWriter) wasReset() bool { return w != nil && w.reset.Load() }

// ackWriteTimeout bounds one write call. A peer that stops reading our ACKs
// cannot block anything: the writer tries again with the frame it started.
const ackWriteTimeout = 30 * time.Second

// newAckWriter starts the writer for an attempt that requested from. It
// sends nothing until a position above from is set (rule 2), except the
// initial ACK of from that the policy can ask for.
func newAckWriter(conn net.Conn, size, from uint64, p AckPolicy) *ackWriter {
	return newAckWriterTo(conn, size, from, p, nil)
}

// newAckWriterTo is newAckWriter whose writer wakes the task through panics
// if it panics (R13).
func newAckWriterTo(conn net.Conn, size, from uint64, p AckPolicy, panics chan<- struct{}) *ackWriter {
	w := &ackWriter{conn: conn, wide: p.wide(size), pos: from, sent: from, notify: make(chan struct{}, 1),
		quit: make(chan struct{}), exited: make(chan struct{}), panics: panics}
	go w.run(p.Initial && size > 0) // no ACK at all for a zero-length file (§10.1)
	return w
}

func (w *ackWriter) set(pos uint64) {
	w.mu.Lock()
	if pos > w.pos {
		w.pos = pos
	}
	w.mu.Unlock()
	select {
	case w.notify <- struct{}{}:
	default:
	}
}

// run writes frames until close. With initial set, the first frame is the
// position the writer started at, already in the cell.
func (w *ackWriter) run(initial bool) {
	defer close(w.exited)
	defer recoverTo(w.panics)
	var frame [8]byte
	var rest []byte // the unwritten part of the current frame
	var cur uint64  // the position rest encodes
	last := false   // close was called: send the newest position once more, briefly
	encode := func(pos uint64) {
		if w.wide {
			binary.BigEndian.PutUint64(frame[:], pos)
			rest = frame[:8]
		} else {
			binary.BigEndian.PutUint32(frame[:4], uint32(pos)) // the low word: wraps above 4 GiB
			rest = frame[:4]
		}
		cur = pos
	}
	if initial {
		encode(w.sent)
	}
	for {
		if len(rest) == 0 {
			w.mu.Lock()
			pos := w.pos
			w.mu.Unlock()
			if pos == w.sent {
				if last {
					return
				}
				select {
				case <-w.notify:
				case <-w.quit:
					last = true
				}
				continue
			}
			encode(pos)
		}
		if !last {
			select {
			case <-w.quit:
				last = true
			default:
			}
		}
		timeout := ackWriteTimeout
		if last {
			timeout = time.Second
		}
		w.conn.SetWriteDeadline(time.Now().Add(timeout))
		untouched := len(rest) == 4 && !w.wide || len(rest) == 8
		n, err := w.conn.Write(rest)
		rest = rest[n:]
		if len(rest) == 0 {
			w.sent = cur
		}
		if err == nil {
			continue
		}
		if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
			w.reset.Store(true)
		}
		if !errors.Is(err, os.ErrDeadlineExceeded) || last {
			return // the write half is gone, or close is waiting
		}
		if n == 0 && untouched {
			rest = nil // nothing of it was written: send the newest instead
		}
	}
}

// close stops the writer after it sends the newest position, and waits up
// to a second for that. The caller then closes the connection.
func (w *ackWriter) close() {
	if w == nil {
		return
	}
	w.once.Do(func() { close(w.quit) })
	select {
	case <-w.exited:
	case <-time.After(time.Second):
	}
}
