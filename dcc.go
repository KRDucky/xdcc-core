// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"encoding/binary"
	"math"
	"net"
	"sync"
	"time"
)

// readBuffer is the largest single read handed to the storage worker.
const readBuffer = 64 << 10

// readLoop reads the DCC connection and hands each read to the transfer
// task. It waits for the task to take each read, so a slow disk throttles
// TCP (§6, "Back-pressure"). It ends at EOF, on error, or when end closes;
// a pending Read returns because closeSocket closes conn together with end.
func readLoop(conn net.Conn, out chan<- readResult, end <-chan struct{}) {
	defer func() { recover() }()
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
type ackWriter struct {
	conn   net.Conn
	wide   bool // 8-byte ACKs (§11.4, provisional)
	mu     sync.Mutex
	pos    uint64
	sent   uint64
	notify chan struct{}
	quit   chan struct{}
	once   sync.Once
	exited chan struct{}
}

// ackWriteTimeout bounds one frame write. A peer that stops reading our
// ACKs cannot block anything: the writer only gives up on itself.
const ackWriteTimeout = 30 * time.Second

func newAckWriter(conn net.Conn, size uint64) *ackWriter {
	w := &ackWriter{conn: conn, wide: size > math.MaxUint32, notify: make(chan struct{}, 1),
		quit: make(chan struct{}), exited: make(chan struct{})}
	go w.run()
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

func (w *ackWriter) run() {
	defer close(w.exited)
	defer func() { recover() }()
	var frame [8]byte
	for last := false; !last; {
		select {
		case <-w.notify:
		case <-w.quit:
			last = true // send the newest position once more, briefly, then stop
		}
		w.mu.Lock()
		pos := w.pos
		w.mu.Unlock()
		if pos == w.sent {
			continue
		}
		var b []byte
		if w.wide {
			binary.BigEndian.PutUint64(frame[:], pos)
			b = frame[:8]
		} else {
			binary.BigEndian.PutUint32(frame[:4], uint32(pos))
			b = frame[:4]
		}
		timeout := ackWriteTimeout
		if last {
			timeout = time.Second
		}
		w.conn.SetWriteDeadline(time.Now().Add(timeout))
		for len(b) > 0 { // a started frame is always finished
			n, err := w.conn.Write(b)
			if err != nil {
				return
			}
			b = b[n:]
		}
		w.sent = pos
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
