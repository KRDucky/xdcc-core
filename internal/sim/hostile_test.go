// SPDX-License-Identifier: GPL-3.0-or-later

package sim

import (
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// The faults M9 adds for slow and vanished peers and for legacy offers.

func TestFaultHalfOpen(t *testing.T) {
	content := Seeded(11, 200_000)
	srv, b := newWorld(t, BotConfig{Profile: IrofferLike, Faults: []Fault{{Kind: FaultHalfOpen, Offset: 50_000}},
		IdleTimeout: 200 * time.Millisecond, Packs: []Pack{{Number: 1, Name: "f.bin", Content: content}}})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	o := c.expectOffer()
	conn, err := net.Dial("tcp", o.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// Longer than the bot's idle timeout: a stall would have closed by now.
	conn.SetReadDeadline(time.Now().Add(time.Second))
	var got int
	buf := make([]byte, 64<<10)
	for {
		n, err := conn.Read(buf)
		got += n
		if err != nil {
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("half-open ended with %v after %d bytes, want silence", err, got)
			}
			break
		}
	}
	if got != 50_000 {
		t.Fatalf("got %d", got)
	}
	if traceHas(b, "end", "#1") {
		t.Fatal("the transfer ended while half-open")
	}
	c.privmsg("Bot", "XDCC CANCEL") // only the bot giving up ends it
	waitTrace(t, b, "end", "#1 half-open")
}

func TestFaultNoAckRead(t *testing.T) {
	content := Seeded(12, 300_000)
	_, r, _, b := faultRun(t, content, Fault{Kind: FaultNoAckRead})
	if r.err != nil || sha(r.data) != content.SHA256() {
		t.Fatalf("got %d bytes, err %v", len(r.data), r.err)
	}
	waitTrace(t, b, "end", "#1 completed")
}

func TestFaultNoSize(t *testing.T) {
	srv, _ := newWorld(t, BotConfig{Profile: Spec1994, Faults: []Fault{{Kind: FaultNoSize}},
		Packs: []Pack{{Number: 1, Name: "f.bin", Content: Seeded(13, 1000)}}})
	c := dialClient(t, srv, "me")
	c.privmsg("Bot", "XDCC SEND 1")
	l := c.expect("DCC SEND")
	body := strings.Trim(l[strings.IndexByte(l, '\x01'):], "\x01")
	if f := strings.Fields(body); len(f) != 5 || f[2] != "f.bin" {
		t.Fatalf("offer %q: want DCC SEND <name> <ip> <port>", body)
	}
}
