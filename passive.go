// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"errors"
	"math/rand/v2"
	"net"
	"net/netip"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/proto"
)

// SourceCheck is what a passive listener does when the connecting address
// differs from the address the offer claimed (SECURITY.md §7, D7).
type SourceCheck uint8

const (
	// SourceCheckWarnOnly accepts the connection and emits EventSourceMismatch.
	// It is the default, because passive offers often carry a useless
	// address (PROTOCOL_SPEC.md §7.2).
	SourceCheckWarnOnly SourceCheck = iota
	// SourceCheckRequireMatch closes a connection from any other address and
	// keeps listening. An offer whose address is unusable is refused,
	// since nothing could match it.
	SourceCheckRequireMatch
	sourceCheckCount
)

// String returns the check's name, for logs and diagnostics.
func (s SourceCheck) String() string {
	switch s {
	case SourceCheckWarnOnly:
		return "warn only"
	case SourceCheckRequireMatch:
		return "require match"
	default:
		return "unknown source check"
	}
}

// PortRange is an inclusive range of TCP ports. The zero value means any
// free port the system picks.
type PortRange struct {
	First, Last uint16 // the lowest and highest port, both included
}

// PassivePolicy configures passive (reverse) DCC, in which the bot offers
// port 0 and the receiver listens (PROTOCOL_SPEC.md §8). It is off by
// default: passive offers are refused.
//
// Each passive attempt opens one listener, sends the bot its address,
// accepts exactly one connection and closes the listener at once. The
// listener never outlives Timeouts.Listen. The inbound connection carries
// no token, so the first connector that passes SourceCheck wins
// (SECURITY.md §7, T12). Listening reveals the advertised address to the bot
// (T18).
type PassivePolicy struct {
	// Enabled accepts passive offers.
	Enabled bool
	// Advertise is the address sent to the bot: one it can reach. Behind
	// NAT it is the public address, with Ports forwarded to this host. The
	// library never guesses it (PROTOCOL_SPEC.md §8). Required when
	// Enabled.
	Advertise netip.Addr
	// Bind is the local address to listen on. The zero value is the
	// unspecified address of Advertise's family.
	Bind netip.Addr
	// Ports is where listeners open, for a firewall or a port forward.
	Ports PortRange
	// SourceCheck says what happens when the connecting address differs
	// from the offer's.
	SourceCheck SourceCheck
}

var errPassiveConfig = errors.New("xdcc: invalid PassivePolicy")

func (p *PassivePolicy) validate() error {
	if !p.Enabled {
		return nil
	}
	a := p.Advertise
	switch {
	case !a.IsValid() || a.IsUnspecified() || a.Zone() != "" || a.Is4() && a.As4()[0] == 0 || a.Is4In6():
		return errors.Join(errPassiveConfig, errors.New("the advertised address must be a usable IPv4 or IPv6 address"))
	case p.Bind.IsValid() && (p.Bind.Is4() != a.Is4() || p.Bind.Is4In6()):
		return errors.Join(errPassiveConfig, errors.New("the bind and advertised addresses must be the same family"))
	case p.Ports.First > p.Ports.Last || p.Ports.First == 0 && p.Ports.Last != 0:
		return errors.Join(errPassiveConfig, errors.New("the port range must be zero, or First <= Last with both nonzero"))
	case p.SourceCheck >= sourceCheckCount:
		return errors.Join(errPassiveConfig, errors.New("unknown SourceCheck"))
	}
	return nil
}

// listen opens a listener on a free port of the range, starting at a random
// one. It fails only when every port is taken or the bind fails.
func (p *PassivePolicy) listen() (*net.TCPListener, error) {
	bind, network := p.Bind, "tcp4"
	if !p.Advertise.Is4() {
		network = "tcp6"
	}
	if !bind.IsValid() {
		bind = netip.IPv4Unspecified()
		if network == "tcp6" {
			bind = netip.IPv6Unspecified()
		}
	}
	if p.Ports == (PortRange{}) {
		return net.ListenTCP(network, net.TCPAddrFromAddrPort(netip.AddrPortFrom(bind, 0)))
	}
	n := uint32(p.Ports.Last-p.Ports.First) + 1
	start := rand.Uint32N(n)
	var err error
	for i := range n {
		port := p.Ports.First + uint16((start+i)%n)
		var ln *net.TCPListener
		if ln, err = net.ListenTCP(network, net.TCPAddrFromAddrPort(netip.AddrPortFrom(bind, port))); err == nil {
			return ln, nil
		}
	}
	return nil, err
}

// usableClaim is the offer's address when a source can be compared with it.
func usableClaim(a netip.Addr) (netip.Addr, bool) {
	a = a.Unmap()
	return a, a.IsValid() && !a.IsUnspecified()
}

// sourceMatches reports whether a connection from src comes from the offer's
// claimed address. An IPv4-mapped source compares as IPv4. Zones are
// ignored: a link-local source carries the local interface it arrived on,
// which is not part of the peer's address, and a claim parsed from the wire
// never has one, so the claim cannot say which interface the bot is on.
// When the listener is bound to a scoped address (lnZone), the source must
// have arrived on that interface; the kernel already ensures it, and the
// check keeps the comparison from depending on that.
func sourceMatches(src, claimed netip.Addr, lnZone string) bool {
	if lnZone != "" && src.Zone() != "" && src.Zone() != lnZone {
		return false
	}
	return src.Unmap().WithZone("") == claimed.WithZone("")
}

// acceptPassive accepts one connection that passes the source check, hands
// it to the attempt and closes the listener. It reports refused connections
// as it goes. It returns when the attempt ends, the listener closes, or
// Accept fails.
func acceptPassive(ln *net.TCPListener, claim netip.Addr, check SourceCheck, out chan<- dialResult, done <-chan struct{}) {
	defer ln.Close()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-done:
			ln.Close() // ends a pending Accept
		case <-stop:
		}
	}()
	claimed, canCheck := usableClaim(claim)
	// checkOffer refuses such offers under require-match before listening;
	// should one get here, every connection is refused, never the first
	// accepted.
	failClosed := check == SourceCheckRequireMatch && !canCheck
	lnZone := ln.Addr().(*net.TCPAddr).Zone
	post := func(d dialResult) bool {
		select {
		case out <- d:
			return true
		case <-done:
			if d.conn != nil {
				d.conn.Close()
			}
			return false
		}
	}
	for {
		conn, err := ln.AcceptTCP()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				post(dialResult{err: err})
			}
			return
		}
		src := conn.RemoteAddr().(*net.TCPAddr).AddrPort()
		mismatch := failClosed || canCheck && !sourceMatches(src.Addr(), claimed, lnZone)
		if mismatch && check == SourceCheckRequireMatch {
			conn.Close()
			if !post(dialResult{refused: true, source: src}) {
				return
			}
			continue
		}
		ln.Close() // exactly one connection
		post(dialResult{conn: conn, mismatch: mismatch, source: src})
		return
	}
}

// listen runs ActListen: open the listener, then tell the bot where it is.
func (a *attempt) listen() {
	pp := &a.c.cfg.Security.Passive
	if !pp.Enabled {
		a.step(machine.Input{Kind: machine.InAbort, Err: machine.KindPolicyRefused})
		return
	}
	ln, err := pp.listen()
	if err != nil {
		a.step(machine.Input{Kind: machine.InSocketFailed})
		return
	}
	a.ln = ln
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	go func(claim netip.Addr, dials chan<- dialResult, done <-chan struct{}, panics chan<- struct{}) {
		defer recoverTo(panics) // R13
		acceptPassive(ln, claim, pp.SourceCheck, dials, done)
	}(a.offer.Endpoint.Addr, a.dials, a.done, a.panics)
	o := &a.offer
	body, err := proto.EncodePassiveReply(o.WireName, pp.Advertise, port, o.Size, o.Endpoint.Token)
	var line proto.OutboundLine
	if err == nil {
		line, err = proto.CTCPPrivmsg(a.t.bot(), body, proto.DefaultLineBudget())
	}
	if err != nil {
		a.closeListener()
		a.step(machine.Input{Kind: machine.InAbort, Err: machine.KindPolicyRefused})
		return
	}
	if err := a.c.sendLine(a.t.ctx, line, link.ClassReply, false); err != nil {
		a.closeListener()
		a.lineFailed(err) // as for XDCC SEND and RESUME (R7)
		return
	}
	a.t.emit(Event{Kind: EventListening, Peer: netip.AddrPortFrom(pp.Advertise, port)})
}

func (a *attempt) closeListener() {
	if a.ln != nil {
		a.ln.Close()
		a.ln = nil
	}
}
