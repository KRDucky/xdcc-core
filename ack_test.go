// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/policy"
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

// ackStream runs an ACK writer for a file of size bytes and an attempt
// that requested from, sets each position in turn, closes it and returns
// every byte it wrote. A position above from is set only once the frames
// before it are read, so none coalesces: the test sees one frame per
// position, after the initial one if the policy sends it.
func ackStream(t *testing.T, size, from uint64, p AckPolicy, positions ...uint64) []byte {
	t.Helper()
	ours, peer := net.Pipe()
	var mu sync.Mutex
	var all []byte
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 64)
		for {
			n, err := peer.Read(buf)
			mu.Lock()
			all = append(all, buf[:n]...)
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	frame := 4
	if p.wide(size) {
		frame = 8
	}
	want := 0
	if p.Initial && size > 0 {
		want = frame
	}
	await := func(n int) {
		deadline := time.Now().Add(10 * time.Second)
		for {
			mu.Lock()
			got := len(all)
			mu.Unlock()
			if got >= n {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d bytes written, want %d", got, n)
			}
			time.Sleep(time.Millisecond)
		}
	}
	w := newAckWriter(ours, size, from, p)
	await(want)
	for _, pos := range positions {
		w.set(pos)
		if pos > from {
			want += frame
			await(want)
		}
	}
	w.close()
	ours.Close()
	<-done
	return all
}

// The ACK policy sets the frame width and the initial ACK (§11.4). The
// default is rule D9: 4 bytes up to 0xFFFFFFFF, 8 above, nothing before
// data.
func TestAckPolicyFrames(t *testing.T) {
	const big = uint64(6) << 30
	be4 := func(v uint64) []byte { return binary.BigEndian.AppendUint32(nil, uint32(v)) }
	be8 := func(v uint64) []byte { return binary.BigEndian.AppendUint64(nil, v) }
	cat := func(bs ...[]byte) []byte { return slices.Concat(bs...) }
	cases := []struct {
		name       string
		size, from uint64
		p          AckPolicy
		positions  []uint64
		want       []byte
	}{
		{"auto, 32 bits", math.MaxUint32, 0, AckPolicy{}, []uint64{100, math.MaxUint32}, cat(be4(100), be4(math.MaxUint32))},
		{"auto, over 32 bits", math.MaxUint32 + 1, 0, AckPolicy{}, []uint64{100}, be8(100)},
		{"4 bytes wrap above 4 GiB", big, 5 << 30, AckPolicy{Width: AckWidth4}, []uint64{5<<30 + 7}, be4(1<<30 + 7)},
		{"8 bytes on a small file", 1000, 0, AckPolicy{Width: AckWidth8}, []uint64{1000}, be8(1000)},
		{"initial, fresh", 1000, 0, AckPolicy{Initial: true}, []uint64{10}, cat(be4(0), be4(10))},
		{"initial, resume, 8 bytes", big, 5 << 30, AckPolicy{Initial: true}, []uint64{5<<30 + 1}, cat(be8(5<<30), be8(5<<30+1))},
		{"initial, resume, 4 bytes", big, 5 << 30, AckPolicy{Width: AckWidth4, Initial: true}, nil, be4(1 << 30)},
		{"no initial ACK for an empty file", 0, 0, AckPolicy{Initial: true}, nil, nil},
		{"nothing at or below the request position", 1000, 500, AckPolicy{}, []uint64{400, 500}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ackStream(t, c.size, c.from, c.p, c.positions...); !bytes.Equal(got, c.want) {
				t.Fatalf("wrote %x, want %x", got, c.want)
			}
		})
	}
}

func TestAckPolicyValidation(t *testing.T) {
	if AckWidthAuto.String() != "auto" || AckWidth4.String() != "4 bytes" || AckWidth8.String() != "8 bytes" ||
		AckWidth(9).String() != "unknown ACK width" {
		t.Fatal("AckWidth names")
	}
	if DefaultAckPolicy() != (AckPolicy{}) {
		t.Fatal("the default is the zero value")
	}
	irc, _ := link.New(link.Config{})
	if _, err := NewClient(context.Background(), Config{Link: irc, DownloadDir: testDir(t), Ack: AckPolicy{Width: 3}}); err == nil {
		t.Fatal("NewClient took an unknown width")
	}
	r := newRig(t, sim.BotConfig{})
	_, err := r.c.Request(context.Background(), botRequest(t, 1).WithAckPolicy(AckPolicy{Width: 3}))
	var te *TransferError
	if !errors.As(err, &te) || te.Kind != KindPolicyRefused {
		t.Fatalf("Request took an unknown width: %v", err)
	}
}

// The policy reaches the wire, per request over Config: the sender's
// trace shows the initial ACK of 0, then 8-byte frames read as pairs of
// 4-byte values (a zero high word, then the position) on a small file.
func TestAckPolicyOnTheWire(t *testing.T) {
	content := sim.Seeded(43, 100_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, TraceAcks: true, Packs: []sim.Pack{{Number: 1, Name: "c.bin", Content: content}}},
		func(c *Config) { c.Ack = AckPolicy{Width: AckWidth4} })
	r.mustComplete(r.request(1, func(p PackRequest) PackRequest {
		return p.WithAckPolicy(AckPolicy{Width: AckWidth8, Initial: true})
	}), content)
	r.botEnded(1)
	var acks []string
	for _, e := range r.bot.Trace() {
		if e.Kind == "ack" {
			acks = append(acks, e.Text)
		}
	}
	// initial 8-byte 0: two 4-byte zeros; then (0, position) pairs.
	if len(acks) < 4 || acks[0] != "#1 0" || acks[1] != "#1 0" || acks[2] != "#1 0" || acks[len(acks)-1] != fmt.Sprintf("#1 %d", content.Size()) {
		t.Fatalf("ACKs as the sender read them: %v", acks)
	}
	rep := r.bot.AckReports()
	if len(rep) != 1 || !rep[0].FinalCorrect() || rep[0].Early || rep[0].GuessedWide {
		t.Fatalf("sender's view: %+v", rep)
	}
}

// WithFileName takes a string and Request refuses a name that cannot be made
// safe, with the policy's refusal as the cause.
func TestWithFileNameRefused(t *testing.T) {
	r := newRig(t, sim.BotConfig{})
	for _, name := range []string{"x.xdccpart", "...", strings.Repeat("a", 64<<10)} {
		_, err := r.c.Request(context.Background(), botRequest(t, 1).WithFileName(name))
		var te *TransferError
		var nr policy.NameRefusal
		if !errors.As(err, &te) || te.Kind != KindPolicyRefused || !errors.As(err, &nr) {
			t.Errorf("Request took file name %.20q: %v", name, err)
		}
	}
}
