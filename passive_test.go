// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/policy"
)

var (
	lo4  = netip.MustParseAddr("127.0.0.1")
	lo4b = netip.MustParseAddr("127.0.0.2")
	lo4c = netip.MustParseAddr("127.0.0.3")
	lo6  = netip.MustParseAddr("::1")
)

// passiveOpt enables passive DCC, advertising and binding addr.
func passiveOpt(addr netip.Addr, mods ...func(*PassivePolicy)) rigOpt {
	return func(c *Config) {
		c.Security.Passive = PassivePolicy{Enabled: true, Advertise: addr, Bind: addr}
		for _, m := range mods {
			m(&c.Security.Passive)
		}
	}
}

func noRetry(c *Config) { c.NoRetry = true }

func listenWindow(d time.Duration) rigOpt { return func(c *Config) { c.Timeouts.Listen = d } }

// events returns the events of a finished subscription.
func events(items []EventItem, k EventKind) []Event {
	var out []Event
	for _, it := range items {
		if it.Kind == ItemEvent && it.Event.Kind == k {
			out = append(out, it.Event)
		}
	}
	return out
}

// refuses reports whether nothing accepts on addr any more.
func refuses(t *testing.T, addr netip.AddrPort) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr.String(), time.Second)
	if err == nil {
		c.Close()
		t.Fatalf("%v still accepts after the listener's attempt", addr)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("%v: %v, want connection refused", addr, err)
	}
}

// checkListeners checks that every listener the transfer opened refuses
// connections once the transfer has ended (M8 acceptance), and returns the
// listening events. bind is the address listened on, when it differs from
// the advertised one.
func checkListeners(t *testing.T, items []EventItem, bind netip.Addr) []Event {
	t.Helper()
	ls := events(items, EventListening)
	for _, e := range ls {
		ap := e.Peer
		if bind.IsValid() {
			ap = netip.AddrPortFrom(bind, ap.Port())
		}
		refuses(t, ap)
	}
	return ls
}

// firstListening reports the first EventListening's address, as it happens.
func firstListening(tr *Transfer) <-chan netip.AddrPort {
	out := make(chan netip.AddrPort, 1)
	go func() {
		for it := range tr.Events(context.Background()) {
			if it.Kind == ItemEvent && it.Event.Kind == EventListening {
				out <- it.Event.Peer
				break
			}
		}
		close(out)
	}()
	return out
}

func failedWith(t *testing.T, o TerminalState, k ErrorKind) {
	t.Helper()
	if o.Kind != TerminalFailed || o.Failure == nil || o.Failure.Kind != k {
		t.Fatalf("outcome %v %v, want failure %v", o.Kind, o.Err(), k)
	}
}

// M8: passive is off by default, and a passive offer is then refused
// without listening.
func TestPassiveOffByDefault(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Passive: true}, noRetry)
	tr := r.request(1)
	items := collect(tr)
	failedWith(t, wait(t, tr, 10*time.Second), KindPolicyRefused)
	if got := <-items; count(got, EventListening) != 0 || count(got, EventOfferRejected) != 1 {
		t.Fatalf("listening %d, rejected %d", count(got, EventListening), count(got, EventOfferRejected))
	}
}

// M8: a passive download completes, its listener accepts exactly once, and
// a second connection is refused while the data still flows.
func TestPassiveDownload(t *testing.T) {
	content := sim.Seeded(81, 2_000_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Passive: true,
		Packs:  []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults: []sim.Fault{{Kind: sim.FaultSlow, N: 64 << 10, Delay: 5 * time.Millisecond}}},
		passiveOpt(lo4))
	tr := r.request(1)
	listening := firstListening(tr)
	items := collect(tr)
	waitState(t, tr, StateReceiving)
	advertised, ok := <-listening
	if !ok {
		t.Fatal("no listening event")
	}
	if tr.Status().State != StateReceiving {
		t.Fatalf("state %v: the probe must run during the transfer", tr.Status().State)
	}
	refuses(t, advertised) // second connection, during the transfer
	r.mustComplete(tr, content)
	got := <-items
	if ls := checkListeners(t, got, netip.Addr{}); len(ls) != 1 || ls[0].Peer.Addr() != lo4 {
		t.Fatalf("listening events %+v", ls)
	}
	if n := count(got, EventSourceMismatch); n != 0 {
		t.Fatalf("%d source mismatches", n)
	}
	if c := events(got, EventConnected); len(c) != 1 || c[0].Peer.Addr() != lo4 {
		t.Fatalf("connected %+v", c)
	}
}

// M8: passive resume, RESUME and ACCEPT carrying the token (§8).
func TestPassiveResume(t *testing.T) {
	content := sim.Seeded(82, 400_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Passive: true,
		Packs:  []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults: []sim.Fault{{Kind: sim.FaultStallAt, Offset: 100_000, Attempt: 1}}},
		passiveOpt(lo4), func(c *Config) {
			c.Timeouts.Stall = time.Minute
			c.Timeouts.Checkpoint = 10 * time.Millisecond
		})
	seedPartial(t, r, 100_000)
	tr := r.request(1)
	items := collect(tr)
	r.mustComplete(tr, content)
	got := <-items
	if !resumed(got) || count(got, EventResumeAccepted) != 1 {
		t.Fatal("not resumed")
	}
	checkListeners(t, got, netip.Addr{})
	resumeLine := false
	for _, l := range r.p.lines() {
		if strings.Contains(l, "DCC RESUME") && strings.HasSuffix(strings.TrimRight(l, "\x01"), " 2") {
			resumeLine = true // the second transfer's token is 2
		}
	}
	if !resumeLine {
		t.Fatalf("no passive RESUME with the token: %q", r.p.lines())
	}
}

// A passive ACCEPT with another token is refused (§8).
func TestPassiveAcceptWrongToken(t *testing.T) {
	content := sim.Seeded(86, 400_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Passive: true,
		Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}},
		Faults: []sim.Fault{{Kind: sim.FaultStallAt, Offset: 100_000, Attempt: 1},
			{Kind: sim.FaultAcceptWrongToken, Attempt: 2}}},
		passiveOpt(lo4), noRetry, func(c *Config) {
			c.Timeouts.Stall = time.Minute
			c.Timeouts.Checkpoint = 10 * time.Millisecond
		})
	seedPartial(t, r, 100_000)
	tr := r.request(1)
	items := collect(tr)
	failedWith(t, wait(t, tr, 10*time.Second), KindAcceptMismatch)
	if count(<-items, EventListening) != 0 {
		t.Fatal("listened after a mismatched ACCEPT")
	}
}

// M8: the bot never connects, so the window runs out and the listener
// closes with it.
func TestPassiveTimeout(t *testing.T) {
	// The bot dials the advertised 127.0.0.1, but the listener is bound to
	// 127.0.0.2: nothing ever reaches it.
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Passive: true}, noRetry, listenWindow(300*time.Millisecond),
		passiveOpt(lo4, func(p *PassivePolicy) { p.Bind = lo4b }))
	tr := r.request(1)
	items := collect(tr)
	start := time.Now()
	failedWith(t, wait(t, tr, 10*time.Second), KindListenTimeout)
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
	if ls := checkListeners(t, <-items, lo4b); len(ls) != 1 {
		t.Fatalf("%d listeners", len(ls))
	}
}

// M8: a connection from an address other than the offer's.
func TestPassiveWrongSource(t *testing.T) {
	content := sim.Seeded(83, 200_000)
	bc := sim.BotConfig{Profile: sim.IrofferLike, Passive: true, PassiveSource: lo4c,
		Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}}

	t.Run("warn only", func(t *testing.T) {
		r := newRig(t, bc, passiveOpt(lo4))
		tr := r.request(1)
		items := collect(tr)
		r.mustComplete(tr, content)
		got := <-items
		m := events(got, EventSourceMismatch)
		if len(m) != 1 || m[0].Refused || m[0].Peer.Addr() != lo4c {
			t.Fatalf("mismatch events %+v", m)
		}
		checkListeners(t, got, netip.Addr{})
	})
	t.Run("require match", func(t *testing.T) {
		r := newRig(t, bc, noRetry, listenWindow(time.Second),
			passiveOpt(lo4, func(p *PassivePolicy) { p.SourceCheck = SourceCheckRequireMatch }))
		tr := r.request(1)
		items := collect(tr)
		failedWith(t, wait(t, tr, 10*time.Second), KindListenTimeout)
		got := <-items
		m := events(got, EventSourceMismatch)
		if len(m) == 0 || !m[0].Refused || m[0].Peer.Addr() != lo4c {
			t.Fatalf("mismatch events %+v", m)
		}
		if count(got, EventConnected) != 0 {
			t.Fatal("connected from the wrong source")
		}
		checkListeners(t, got, netip.Addr{})
	})
	t.Run("require match, intruder", func(t *testing.T) {
		// An intruder connects from another address as soon as the
		// listener exists; the bot's own connection still gets through.
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Passive: true,
			Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}},
			passiveOpt(lo4, func(p *PassivePolicy) { p.SourceCheck = SourceCheckRequireMatch }))
		tr := r.request(1)
		listening := firstListening(tr)
		intruded := make(chan struct{})
		go func() {
			defer close(intruded)
			if ap, ok := <-listening; ok {
				d := net.Dialer{LocalAddr: net.TCPAddrFromAddrPort(netip.AddrPortFrom(lo4c, 0))}
				if c, err := d.Dial("tcp", ap.String()); err == nil {
					c.Close() // refused by the source check, or by the closed listener
				}
			}
		}()
		r.mustComplete(tr, content)
		<-intruded
	})
	t.Run("require match, unusable address", func(t *testing.T) {
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Passive: true, Host: "0.0.0.0"}, noRetry,
			passiveOpt(lo4, func(p *PassivePolicy) { p.SourceCheck = SourceCheckRequireMatch }))
		tr := r.request(1)
		items := collect(tr)
		failedWith(t, wait(t, tr, 10*time.Second), KindPolicyRefused)
		if count(<-items, EventListening) != 0 {
			t.Fatal("listened for an offer it cannot check")
		}
	})
}

// M8: port exhaustion. Every port of the range taken fails the attempt;
// a free one in the range is used.
func TestPassivePortExhaustion(t *testing.T) {
	held, err := net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(netip.AddrPortFrom(lo4, 0)))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	p := uint16(held.Addr().(*net.TCPAddr).Port)

	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Passive: true}, noRetry,
		passiveOpt(lo4, func(pp *PassivePolicy) { pp.Ports = PortRange{p, p} }))
	tr := r.request(1)
	items := collect(tr)
	failedWith(t, wait(t, tr, 10*time.Second), KindListenFailed)
	if count(<-items, EventListening) != 0 {
		t.Fatal("listening without a port")
	}

	if p == 65535 {
		t.Skip("no port above the held one")
	}
	if free, err := net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(netip.AddrPortFrom(lo4, p+1))); err != nil {
		t.Skipf("port %d is taken", p+1)
	} else {
		free.Close()
	}
	content := sim.Seeded(84, 100_000)
	r2 := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Passive: true,
		Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}},
		passiveOpt(lo4, func(pp *PassivePolicy) { pp.Ports = PortRange{p, p + 1} }))
	tr2 := r2.request(1)
	items2 := collect(tr2)
	r2.mustComplete(tr2, content)
	if ls := checkListeners(t, <-items2, netip.Addr{}); len(ls) != 1 || ls[0].Peer.Port() != p+1 {
		t.Fatalf("listening %+v, want port %d", ls, p+1)
	}
}

// M8: IPv6, active and passive.
func TestIPv6(t *testing.T) {
	if ln, err := net.Listen("tcp6", "[::1]:0"); err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	} else {
		ln.Close()
	}
	allow6 := func(c *Config) {
		prefix, err := policy.NewIPPrefix(lo6, 128)
		if err != nil {
			t.Fatal(err)
		}
		np, err := policy.NewNetPolicy(policy.NetPolicyConfig{Allow: []policy.IPPrefix{prefix}})
		if err != nil {
			t.Fatal(err)
		}
		c.Security.Net = np
	}
	content := sim.Seeded(85, 300_000)
	packs := []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}

	t.Run("active", func(t *testing.T) {
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Host: "::1", Packs: packs}, allow6)
		tr := r.request(1)
		items := collect(tr)
		r.mustComplete(tr, content)
		if c := events(<-items, EventConnected); len(c) != 1 || c[0].Peer.Addr() != lo6 {
			t.Fatalf("connected %+v", c)
		}
	})
	t.Run("active refused by the default policy", func(t *testing.T) {
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Host: "::1", Packs: packs}, noRetry)
		tr := r.request(1)
		failedWith(t, wait(t, tr, 10*time.Second), KindPolicyRefused)
	})
	t.Run("passive", func(t *testing.T) {
		r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Host: "::1", Passive: true, Packs: packs},
			passiveOpt(lo6, func(p *PassivePolicy) { p.SourceCheck = SourceCheckRequireMatch }))
		tr := r.request(1)
		items := collect(tr)
		r.mustComplete(tr, content)
		got := <-items
		if ls := checkListeners(t, got, netip.Addr{}); len(ls) != 1 || ls[0].Peer.Addr() != lo6 {
			t.Fatalf("listening %+v", ls)
		}
		if c := events(got, EventConnected); len(c) != 1 || c[0].Peer.Addr() != lo6 {
			t.Fatalf("connected %+v", c)
		}
	})
}

// PassivePolicy validation.
func TestPassivePolicyValidation(t *testing.T) {
	bad := []PassivePolicy{
		{Enabled: true},
		{Enabled: true, Advertise: netip.IPv4Unspecified()},
		{Enabled: true, Advertise: netip.MustParseAddr("0.1.2.3")},
		{Enabled: true, Advertise: netip.MustParseAddr("::ffff:192.0.2.1")},
		{Enabled: true, Advertise: netip.MustParseAddr("fe80::1%eth0")},
		{Enabled: true, Advertise: lo4, Bind: lo6},
		{Enabled: true, Advertise: lo4, Ports: PortRange{10, 9}},
		{Enabled: true, Advertise: lo4, Ports: PortRange{0, 9}},
		{Enabled: true, Advertise: lo4, SourceCheck: 9},
	}
	for _, p := range bad {
		if err := p.validate(); err == nil {
			t.Errorf("%+v accepted", p)
		}
	}
	good := []PassivePolicy{
		{},
		{Advertise: netip.MustParseAddr("0.1.2.3")}, // not enabled: not checked
		{Enabled: true, Advertise: lo4},
		{Enabled: true, Advertise: lo6, Bind: netip.IPv6Unspecified(), Ports: PortRange{40000, 40000}},
	}
	for _, p := range good {
		if err := p.validate(); err != nil {
			t.Errorf("%+v: %v", p, err)
		}
	}
	irc := newRig(t, sim.BotConfig{}).cfg
	irc.Security.Passive = bad[0]
	if _, err := NewClient(context.Background(), irc); err == nil {
		t.Fatal("NewClient took an invalid PassivePolicy")
	}
	if SourceCheckWarnOnly.String() != "warn only" || SourceCheckRequireMatch.String() != "require match" || SourceCheck(9).String() != "unknown source check" {
		t.Fatal("SourceCheck names")
	}
}
