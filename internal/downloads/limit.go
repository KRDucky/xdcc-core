// SPDX-License-Identifier: GPL-3.0-or-later

package downloads

import (
	"context"
	"net"
	"sync"
	"time"
)

// limiter shares one speed between all transfers. It slows the reads, so TCP
// slows the sender; the protocol above doesn't notice.
type limiter struct {
	mu   sync.Mutex
	rate int64     // bytes a second; 0 is no limit
	next time.Time // when the bytes granted so far are paid for
}

func (l *limiter) set(rate int64) {
	l.mu.Lock()
	l.rate, l.next = rate, time.Time{}
	l.mu.Unlock()
}

// size is the most one read may take: about 50 ms worth.
func (l *limiter) size(n int) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rate > 0 {
		n = min(n, max(int(l.rate/20), 512))
	}
	return n
}

// spend books n bytes and returns how long to wait for them.
func (l *limiter) spend(n int, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rate <= 0 || n <= 0 {
		return 0
	}
	if l.next.Before(now) {
		l.next = now
	}
	l.next = l.next.Add(time.Duration(float64(n) / float64(l.rate) * float64(time.Second)))
	return l.next.Sub(now)
}

func (l *limiter) dial(ctx context.Context, network, address string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &limitedConn{Conn: c, l: l, closed: make(chan struct{})}, nil
}

type limitedConn struct {
	net.Conn
	l      *limiter
	once   sync.Once
	closed chan struct{}
}

func (c *limitedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b[:c.l.size(len(b))])
	if d := c.l.spend(n, time.Now()); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
		case <-c.closed:
		}
	}
	return n, err
}

func (c *limitedConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}
