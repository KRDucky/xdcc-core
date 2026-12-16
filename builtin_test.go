// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/link/ircclient"
)

// builtinHost is the built-in IRC client as a rig host. Its connections go
// through recConn, which records what is written and can hold writes, so
// the tests observe and stall the real client without reaching into it.
type builtinHost struct {
	t      *testing.T
	c      *ircclient.Client
	cancel context.CancelFunc
	done   chan error

	mu      sync.Mutex
	conn    net.Conn
	sent    []string
	release chan struct{} // nil, or open while writes are held
}

func startBuiltin(t *testing.T, addr, nick string, host link.HostLink) *builtinHost {
	t.Helper()
	b := &builtinHost{t: t, done: make(chan error, 1)}
	c, err := ircclient.New(ircclient.Config{
		Server: addr, Plaintext: true, Nick: nick,
		Channels:  []ircclient.Channel{{Name: "#chan"}},
		Flood:     ircclient.FloodControl{Off: true},
		Reconnect: ircclient.Backoff{Base: 10 * time.Millisecond, Max: 50 * time.Millisecond},
		Dial:      b.dial,
	}, host)
	if err != nil {
		t.Fatal(err)
	}
	b.c = c
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	go func() { b.done <- c.Run(ctx) }()
	t.Cleanup(b.stop)
	return b
}

func (b *builtinHost) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	rc := &recConn{Conn: c, b: b}
	b.mu.Lock()
	b.conn = rc
	b.mu.Unlock()
	return rc, nil
}

type recConn struct {
	net.Conn
	b *builtinHost
}

func (c *recConn) Write(p []byte) (int, error) {
	b := c.b
	b.mu.Lock()
	release := b.release
	b.mu.Unlock()
	if release != nil {
		<-release
	}
	b.mu.Lock()
	b.sent = append(b.sent, strings.Split(strings.TrimSuffix(string(p), "\r\n"), "\r\n")...)
	b.mu.Unlock()
	return c.Conn.Write(p)
}

func (b *builtinHost) pause() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.release == nil {
		b.release = make(chan struct{})
	}
}

func (b *builtinHost) resume() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.release != nil {
		close(b.release)
		b.release = nil
	}
}

func (b *builtinHost) reconnect() {
	b.mu.Lock()
	conn := b.conn
	b.mu.Unlock()
	conn.Close()
}

func (b *builtinHost) lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.sent...)
}

// closeInbound stops the client: Run closes both host halves.
func (b *builtinHost) closeInbound() {
	b.cancel()
	select {
	case err := <-b.done:
		if err != nil {
			b.t.Errorf("Run: %v", err)
		}
		b.done <- nil
	case <-time.After(10 * time.Second):
		b.t.Fatal("Run did not return")
	}
}

func (b *builtinHost) stop() {
	b.resume()
	b.closeInbound()
}

// A download over the built-in client.
func TestBuiltinDownload(t *testing.T) {
	r := newRigOn(t, hostBuiltin, sim.BotConfig{Profile: sim.IrofferLike})
	r.mustComplete(r.request(1), sim.Seeded(1, 300_000))
}

// Link loss during a transfer: the IRC connection drops while data flows,
// and the DCC connection is then reset. The retry waits for the built-in
// client's next LinkReady, on a new connection, and resumes from the
// partial.
func TestBuiltinLinkLossResume(t *testing.T) {
	content := sim.Seeded(32, 1_000_000)
	r := newRigOn(t, hostBuiltin, sim.BotConfig{Profile: sim.IrofferLike,
		Packs: []sim.Pack{{Number: 1, Name: "r.bin", Content: content}},
		Faults: []sim.Fault{
			{Kind: sim.FaultSlow, N: 32 << 10, Delay: 10 * time.Millisecond},
			{Kind: sim.FaultResetAt, Offset: 400_000, Attempt: 1},
		}})
	tr := r.request(1)
	waitState(t, tr, StateReceiving)
	r.h.reconnect()
	o := r.mustComplete(tr, content)
	if o.Completed.Attempts != 2 {
		t.Fatalf("%d attempts", o.Completed.Attempts)
	}
	resumes := 0
	for _, l := range r.h.lines() {
		if strings.Contains(l, "DCC RESUME") {
			resumes++
		}
	}
	if s := r.h.(*builtinHost).c.Stats(); resumes != 1 || s.Registrations < 2 {
		t.Fatalf("%d DCC RESUME lines, %+v", resumes, s)
	}
}
