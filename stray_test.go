// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc_test

import (
	"context"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	xdcc "github.com/KRDucky/xdcc-core"
	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/proto"
)

// TestStrayConnectionRetries is the cause of the one failure of
// ExampleTransfer_Events seen in M10: another connection reaches the bot's
// DCC port first. A sender listens for one connection and takes the first
// that arrives (iroffer does, and so does the simulator), so on a shared
// host any process that dials that port number, such as another test's
// reconnect loop aimed at a port the kernel has just reused, takes the
// transfer. The receiver's own connect then fails. The library handles it as
// it should: KindConnectFailed, retried, then completed. The example printed
// retries, so its output depended on the rest of the host; it now prints
// only the outcome.
func TestStrayConnectionRetries(t *testing.T) {
	network := startNetwork()
	defer network.Close()
	dir := downloadDir()
	defer os.RemoveAll(dir)
	irc, host := link.New(link.Config{})
	retry := xdcc.DefaultRetryPolicy()
	retry.Base = 50 * time.Millisecond
	var once sync.Once
	simBot := network.bot
	c, err := xdcc.NewClient(context.Background(), xdcc.Config{
		Link: irc, Network: "test", DownloadDir: dir,
		Security: xdcc.SecurityPolicy{Net: loopbackPolicy()},
		Retry:    retry,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			once.Do(func() { // the stray connection, before the first real one
				if s, err := net.Dial(network, address); err == nil {
					defer s.Close()
					// The bot records the connection once it has closed
					// its listener: the real dial below is then refused.
					// This runs in the library's goroutine, so it cannot
					// fail the test; if the wait runs out, the outcome
					// check does.
					for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
						if slices.ContainsFunc(simBot.Trace(), func(e sim.Event) bool {
							return e.Kind == "connect" && strings.HasPrefix(e.Text, "#1 ")
						}) {
							break
						}
					}
				}
			})
			var d net.Dialer
			return d.DialContext(ctx, network, address)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Shutdown(context.Background(), xdcc.ShutdownGraceful)
	disconnect := connectIRC(network.Addr(), "me", host)
	defer disconnect()

	bot, _ := proto.ParseBotNick([]byte("Bot"))
	tr, err := c.Request(context.Background(), xdcc.NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: 1}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var retried bool
	var out xdcc.TerminalState
	for item := range tr.Events(ctx) {
		switch ev := item.Event; {
		case item.Kind != xdcc.ItemEvent:
		case ev.Kind == xdcc.EventRetrying:
			if ev.Cause != xdcc.KindConnectFailed {
				t.Errorf("retry because %v, want %v", ev.Cause, xdcc.KindConnectFailed)
			}
			retried = true
		case ev.Kind == xdcc.EventFinished:
			out = ev.Outcome
		}
	}
	if !retried || out.Kind != xdcc.TerminalCompleted {
		t.Fatalf("retried %v, outcome %v: %v", retried, out.Kind, out.Err())
	}
}
