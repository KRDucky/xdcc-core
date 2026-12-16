// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	xdcc "github.com/KRDucky/xdcc-core"
	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/policy"
	"github.com/KRDucky/xdcc-core/proto"
)

// The examples run against the module's simulator: an IRC server and an
// iroffer-like bot on loopback, offering pack #1, "file.bin", 64 KiB. The
// helpers at the end of this file start them and play the host's part of
// the link; go doc shows only each example's own body.

// This example downloads one pack: create a link, give its library end to a
// Client, connect the host end to IRC, request the pack and wait for the
// outcome.
func Example() {
	network := startNetwork()
	defer network.Close()
	dir := downloadDir()
	defer os.RemoveAll(dir)

	irc, host := link.New(link.Config{})
	c, err := xdcc.NewClient(context.Background(), xdcc.Config{
		Link:        irc,
		Network:     "example",
		DownloadDir: dir,
		// The simulated bot is on loopback, which the default policy
		// refuses. Real hosts keep the default.
		Security: xdcc.SecurityPolicy{Net: loopbackPolicy()},
	})
	if err != nil {
		log.Fatal(err)
	}
	defer c.Shutdown(context.Background(), xdcc.ShutdownGraceful)
	disconnect := connectIRC(network.Addr(), "me", host)
	defer disconnect()

	bot, err := proto.ParseBotNick([]byte("Bot"))
	if err != nil {
		log.Fatal(err)
	}
	req := xdcc.NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: 1})
	tr, err := c.Request(context.Background(), req)
	if err != nil {
		log.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := tr.Wait(ctx)
	if err != nil {
		log.Fatal(err) // ctx ended; the transfer goes on
	}
	if err := out.Err(); err != nil {
		var te *xdcc.TransferError
		if errors.As(err, &te) {
			fmt.Println("failed:", te.Kind, "retryable:", te.Retry)
		}
		return
	}
	fmt.Println(out.Completed.Path, out.Completed.Size, "bytes")
	// out.Completed.Integrity says how the content was checked, and
	// Publication how durable the name is known to be.
	// Output: file.bin 65536 bytes
}

// This example observes a transfer through its event stream. Each range
// over Events is one subscription: a snapshot of the status first, then
// events as they happen, and EventFinished last. A subscriber that falls
// behind gets ItemLagged instead of blocking the transfer.
func ExampleTransfer_Events() {
	c, bot, done := newExampleClient()
	defer done()

	tr, err := c.Request(context.Background(),
		xdcc.NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: 1}))
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for item := range tr.Events(ctx) {
		switch item.Kind {
		case xdcc.ItemSnapshot:
			// item.Snapshot is the status when the subscription began.
		case xdcc.ItemLagged:
			log.Println("missed", item.Missed, "events")
		case xdcc.ItemEvent:
			ev := item.Event
			switch ev.Kind {
			case xdcc.EventFinished:
				fmt.Println("finished:", ev.Outcome.Kind)
			case xdcc.EventRetrying:
				// Whether a transfer retries depends on the network, so this
				// example logs it outside its checked output.
				log.Println("retrying after", ev.After, "because", ev.Cause)
			default:
				// Kinds may be added in a minor release.
			}
		}
	}
	// Output: finished: completed
}

// This example cancels a transfer. Cancel is synchronous and never waits
// for the link; here the host has not connected yet, so the transfer is
// still waiting for it. Cancel keeps any partial; CancelAndDiscard deletes
// it.
func ExampleTransfer_Cancel() {
	dir := downloadDir()
	defer os.RemoveAll(dir)
	irc, _ := link.New(link.Config{}) // a host that never connects
	c, err := xdcc.NewClient(context.Background(), xdcc.Config{Link: irc, Network: "example", DownloadDir: dir})
	if err != nil {
		log.Fatal(err)
	}
	defer c.Shutdown(context.Background(), xdcc.ShutdownGraceful)

	bot, _ := proto.ParseBotNick([]byte("Bot"))
	tr, err := c.Request(context.Background(),
		xdcc.NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: 1}))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("cancel:", tr.Cancel())
	out, _ := tr.Wait(context.Background())
	fmt.Println("outcome:", out.Kind, "partial:", out.Partial)
	fmt.Println(errors.Is(out.Err(), xdcc.ErrCancelled))
	// Output:
	// cancel: accepted
	// outcome: cancelled partial: kept
	// true
}

// This example resumes after a restart. A first client is stopped while it
// receives, which keeps the partial file. A second client on the same
// download directory, as after a process restart, lists it with Partials
// and requests the pack again with ResumeAsk, so that the host decides:
// the transfer waits in StateAwaitingDecision, with the partial in
// Status.Decision, until DecideResume.
func ExampleClient_Partials() {
	network := startNetwork(sim.Fault{Kind: sim.FaultSlow, N: 4096, Delay: 5 * time.Millisecond})
	defer network.Close()
	dir := downloadDir()
	defer os.RemoveAll(dir)
	bot, _ := proto.ParseBotNick([]byte("Bot"))
	pack := proto.PackRef{Kind: proto.PackNumber, Value: 1}

	// The first run: stopped while receiving.
	first, disconnect := startClient(network, dir, "me")
	tr, err := first.Request(context.Background(), xdcc.NewPackRequest(bot, pack))
	if err != nil {
		log.Fatal(err)
	}
	waitFor(tr, func(s xdcc.Status) bool { return s.Progress.Position > 0 })
	first.Shutdown(context.Background(), xdcc.ShutdownGraceful)
	disconnect()

	// The second run.
	c, disconnect := startClient(network, dir, "me2")
	defer disconnect()
	defer c.Shutdown(context.Background(), xdcc.ShutdownGraceful)
	partials, err := c.Partials(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	for _, p := range partials {
		fmt.Println("partial:", p.ID, "held:", p.Held, "has data:", p.Length > 0)
	}

	tr, err = c.Request(context.Background(), xdcc.NewPackRequest(bot, pack).WithResumePolicy(xdcc.ResumeAsk()))
	if err != nil {
		log.Fatal(err)
	}
	s := waitFor(tr, func(s xdcc.Status) bool { return s.State == xdcc.StateAwaitingDecision })
	fmt.Println("decide about:", s.Decision.ID)
	tr.DecideResume(xdcc.DecideResume)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := tr.Wait(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("outcome:", out.Kind, out.Completed.Path)
	// Output:
	// partial: file.bin held: none has data: true
	// decide about: file.bin
	// outcome: completed file.bin
}

// This example configures the client's policies. Every field has a default,
// and the zero value selects it; these are the ones a host is most likely
// to change.
func ExampleConfig() {
	dir := downloadDir()
	defer os.RemoveAll(dir)

	// Refuse one more range than the default policy does; private,
	// loopback and special ranges stay refused.
	deny, err := policy.NewIPPrefix(netip.MustParseAddr("192.0.2.0"), 24)
	if err != nil {
		log.Fatal(err)
	}
	np, err := policy.NewNetPolicy(policy.NetPolicyConfig{Deny: []policy.IPPrefix{deny}})
	if err != nil {
		log.Fatal(err)
	}

	irc, _ := link.New(link.Config{})
	cfg := xdcc.Config{
		Link:        irc,
		Network:     "example",
		DownloadDir: dir,
		Security: xdcc.SecurityPolicy{
			Net:         np,
			MaxFileSize: 8 << 30, // refuse offers over 8 GiB
		},
		Timeouts: xdcc.Timeouts{Queue: time.Hour}, // give up on a bot's queue after an hour
		// End a sender that trickles below 1 KiB/s over two minutes.
		MinRate: xdcc.MinRate{BytesPerSec: 1 << 10, Window: 2 * time.Minute},
		// Ask the host before resuming a partial that existed before.
		Resume:                 xdcc.ResumeAsk(),
		MaxConcurrentTransfers: 2,
	}
	retry := xdcc.DefaultRetryPolicy()
	retry.BotBudget = 10 // at most 10 automatic retries per bot an hour
	cfg.Retry = retry

	c, err := xdcc.NewClient(context.Background(), cfg)
	if err != nil {
		log.Fatal(err)
	}
	rep, err := c.Shutdown(context.Background(), xdcc.ShutdownGraceful)
	fmt.Println(rep.Finished, err)
	// Output: 0 <nil>
}

// This example sets per-request options. Each With method returns a
// modified copy, so a base request can be shared.
func ExamplePackRequest() {
	bot, err := proto.ParseBotNick([]byte("Bot"))
	if err != nil {
		log.Fatal(err)
	}
	base := xdcc.NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: 7})
	var digest [32]byte // a SHA-256 the host trusts, from elsewhere
	req := base.
		WithFileName([]byte("episode 07.mkv")). // sanitised at Request
		WithExpectedSize(734003200).
		WithExpectedSHA256(digest).
		WithConflictPolicy(xdcc.ConflictRename)
	fmt.Printf("%s #%d %v %v\n", req.Bot().Bytes(), req.Pack().Value, base.IsZero(), xdcc.PackRequest{}.IsZero())
	// Output: Bot #7 false true
}

// startNetwork starts a simulated IRC server with one bot, "Bot", in
// #chan, offering pack #1.
func startNetwork(faults ...sim.Fault) *exampleNetwork {
	srv, err := sim.NewServer(sim.ServerConfig{})
	if err != nil {
		log.Fatal(err)
	}
	bot, err := sim.NewBot(srv, sim.BotConfig{
		Nick: "Bot", Profile: sim.IrofferLike, Channels: []string{"#chan"},
		Packs:       []sim.Pack{{Number: 1, Name: "file.bin", Content: sim.Seeded(1, 64<<10)}},
		ConnectWait: 10 * time.Second, IdleTimeout: 10 * time.Second,
		Faults: faults,
	})
	if err != nil {
		log.Fatal(err)
	}
	return &exampleNetwork{srv: srv, bot: bot}
}

type exampleNetwork struct {
	srv *sim.Server
	bot *sim.Bot
}

func (n *exampleNetwork) Addr() string { return n.srv.Addr() }

func (n *exampleNetwork) Close() {
	n.bot.Stop()
	n.srv.Close()
}

// loopbackPolicy is the default network policy, except that it allows
// 127.0.0.0/8, where the simulated bot listens.
func loopbackPolicy() *policy.NetPolicy {
	prefix, err := policy.NewIPPrefix(netip.MustParseAddr("127.0.0.0"), 8)
	if err != nil {
		log.Fatal(err)
	}
	np, err := policy.NewNetPolicy(policy.NetPolicyConfig{Allow: []policy.IPPrefix{prefix}})
	if err != nil {
		log.Fatal(err)
	}
	return np
}

func downloadDir() string {
	dir, err := os.MkdirTemp("", "xdcc-example-")
	if err != nil {
		log.Fatal(err)
	}
	return dir
}

// startClient starts a client on dir and connects its link to network as
// nick.
func startClient(network *exampleNetwork, dir, nick string) (*xdcc.Client, func()) {
	irc, host := link.New(link.Config{})
	retry := xdcc.DefaultRetryPolicy()
	// A retry depends on the rest of the host: a process that dials the
	// bot's DCC port first takes the transfer (TestStrayConnectionRetries).
	// The examples print nothing about retries, and retry quickly.
	retry.Base, retry.AfterDelayBase = 100*time.Millisecond, 100*time.Millisecond
	c, err := xdcc.NewClient(context.Background(), xdcc.Config{
		Link: irc, Network: "example", DownloadDir: dir,
		Security: xdcc.SecurityPolicy{Net: loopbackPolicy()},
		Retry:    retry,
	})
	if err != nil {
		log.Fatal(err)
	}
	return c, connectIRC(network.Addr(), nick, host)
}

// newExampleClient starts a network and a client connected to it, and
// returns the bot's nick and a function that stops everything.
func newExampleClient() (*xdcc.Client, proto.BotNick, func()) {
	network := startNetwork()
	dir := downloadDir()
	c, disconnect := startClient(network, dir, "me")
	bot, err := proto.ParseBotNick([]byte("Bot"))
	if err != nil {
		log.Fatal(err)
	}
	return c, bot, func() {
		c.Shutdown(context.Background(), xdcc.ShutdownGraceful)
		disconnect()
		network.Close()
		os.RemoveAll(dir)
	}
}

// waitFor waits, through WatchStatus, until ok accepts the transfer's
// status, and returns that status.
func waitFor(tr *xdcc.Transfer, ok func(xdcc.Status) bool) xdcc.Status {
	w := tr.WatchStatus()
	defer w.Close()
	deadline := time.After(time.Minute)
	for {
		if s := w.Status(); ok(s) {
			return s
		} else if s.State.Terminal() {
			log.Fatalf("transfer ended in %v", s.State)
		}
		select {
		case <-w.Changed():
		case <-deadline:
			log.Fatalf("status %+v", w.Status())
		}
	}
}

// connectIRC is the host's part: it registers on the IRC server at addr as
// nick, joins #chan, and bridges the connection to the host end of a link.
// It delivers each inbound line, EventReady once registered, and EventDown
// when the connection ends, and writes each outbound line of the current
// epoch. A host's own IRC client, or the built-in one, does the same. The
// returned function disconnects.
func connectIRC(addr, nick string, host link.Host) func() {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	const epoch link.Epoch = 1 // one connection; a reconnect would be epoch 2
	var wg sync.WaitGroup
	quit := make(chan struct{})
	fmt.Fprintf(conn, "NICK %s\r\nUSER %s 0 * :%s\r\n", nick, nick, nick)

	wg.Add(2)
	go func() { // IRC to the library
		defer wg.Done()
		ctx := context.Background()
		sc := bufio.NewScanner(conn)
		sc.Buffer(make([]byte, 0, 4096), link.MaxInboundLineLen+2)
		for sc.Scan() {
			raw := sc.Text()
			switch {
			case strings.HasPrefix(raw, "PING"):
				fmt.Fprintf(conn, "PONG%s\r\n", raw[4:])
				continue
			case strings.Contains(raw, " 001 "):
				fmt.Fprint(conn, "JOIN #chan\r\n")
				continue
			case strings.Contains(raw, " 366 "): // joined: ready to request
				host.Inbound.Deliver(ctx, link.Event{Kind: link.EventReady, Epoch: epoch,
					OwnNick: []byte(nick), CaseMapping: proto.CaseMappingRFC1459})
				continue
			}
			line, err := link.NewInboundLine(sc.Bytes())
			if err != nil {
				continue // not a valid IRC line
			}
			if host.Inbound.Deliver(ctx, link.Event{Kind: link.EventLine, Epoch: epoch, Line: line}) != nil {
				return
			}
		}
		host.Inbound.Deliver(ctx, link.Event{Kind: link.EventDown, Epoch: epoch, Reason: link.DownConnectionLost})
	}()
	go func() { // the library to IRC
		defer wg.Done()
		for {
			select {
			case item, ok := <-host.Outbound.C():
				if !ok {
					return // the client has shut down
				}
				if item.Epoch == epoch {
					conn.Write(item.Line.ToWire())
				}
			case <-quit:
				return
			}
		}
	}()
	return func() {
		close(quit)
		conn.Close()
		host.Inbound.Close()
		host.Outbound.Close()
		wg.Wait()
	}
}
