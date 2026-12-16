// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"fmt"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/KRDucky/xdcc-core/internal/sim"
)

// ackFaultConn fails the first failWrites ACK writes. A timeout first
// writes half of the frame, when partial is set, as a write cut off by its
// deadline can. A hard error fails every write from the first one on.
type ackFaultConn struct {
	net.Conn
	mu         sync.Mutex
	writes     int
	failWrites int
	partial    bool
	hard       error
}

func (c *ackFaultConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	k := c.writes
	c.writes++
	c.mu.Unlock()
	if c.hard != nil {
		return 0, &net.OpError{Op: "write", Net: "tcp", Err: c.hard}
	}
	if k >= c.failWrites {
		return c.Conn.Write(b)
	}
	n := 0
	if c.partial && len(b) > 1 {
		n, _ = c.Conn.Write(b[:len(b)/2])
	}
	return n, &net.OpError{Op: "write", Net: "tcp", Err: os.ErrDeadlineExceeded}
}

// faultFirstDial makes the first DCC connection an ackFaultConn.
func faultFirstDial(mk func(net.Conn) net.Conn) rigOpt {
	var dials atomic.Int32
	return func(c *Config) {
		c.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			var d net.Dialer
			conn, err := d.DialContext(ctx, network, address)
			if err != nil || dials.Add(1) > 1 {
				return conn, err
			}
			return mk(conn), nil
		}
	}
}

// A write timeout is not the end of the ACK stream: the writer finishes the
// frame it started and goes on (PROTOCOL_SPEC.md §10 rules 4 and 5). A
// stop-and-wait sender then gets every ACK, the final one included, and the
// transfer completes in its first attempt. Before, the writer gave up after
// one timed-out write, and the sender stalled waiting for an ACK.
func TestAckWriteTimeoutRecovers(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%v", partial), func(t *testing.T) {
			t.Parallel()
			content := sim.Seeded(41, 50_000)
			r := newRig(t, sim.BotConfig{Profile: sim.Spec1994, Packs: []sim.Pack{{Number: 1, Name: "a.bin", Content: content}}},
				faultFirstDial(func(c net.Conn) net.Conn {
					return &ackFaultConn{Conn: c, failWrites: 2, partial: partial}
				}))
			o := r.mustComplete(r.request(1), content)
			if o.Completed.Attempts != 1 {
				t.Fatalf("attempts %d, want 1", o.Completed.Attempts)
			}
			r.botEnded(1)
			tr := r.bot.Trace()
			want := sim.Event{Kind: "data", Text: fmt.Sprintf("#1 sent %d acked %d wide-guess false", content.Size(), content.Size())}
			if !slices.Contains(tr, want) || !slices.Contains(tr, sim.Event{Kind: "end", Text: "#1 completed"}) {
				t.Fatalf("the sender did not see every ACK: %v", tr)
			}
		})
	}
}

// A hard write error means the write half is gone, so no ACK can follow.
// It does not fail the attempt: ACKs are advisory (§10 rule 7), and a
// sender that resets right after its last byte leaves that byte readable
// while our ACK write already fails. The read path decides.
func TestAckWriteErrorLeavesReadPath(t *testing.T) {
	content := sim.Seeded(42, 200_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "b.bin", Content: content}}},
		faultFirstDial(func(c net.Conn) net.Conn { return &ackFaultConn{Conn: c, hard: syscall.EPIPE} }))
	o := r.mustComplete(r.request(1), content)
	if o.Completed.Attempts != 1 {
		t.Fatalf("attempts %d, want 1", o.Completed.Attempts)
	}
}
