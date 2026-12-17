// SPDX-License-Identifier: GPL-3.0-or-later

package ircclient

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/KRDucky/xdcc-core/link"
)

// Client is the built-in IRC client. It is a host of package link: it owns
// the IRC connection and drives one [link.Host]. Create it with [New],
// then call [Client.Run].
type Client struct {
	cfg   Config
	host  hostEnd
	nicks []string

	running    atomic.Bool
	readyEpoch atomic.Uint64 // the connection whose EventReady was delivered, 0 if none
	libClosed  atomic.Bool   // the library closed its end of the link

	stats struct {
		connections, registrations, received, sent, stale, bestEffort, control atomic.Uint64
	}
	upgraded int // STS upgrade port for the rest of this run, 0 if none

	regainEvery time.Duration // between attempts to take Nick back; tests shorten it
}

// regainInterval is the default pause between attempts to take the
// preferred nick back once ready.
const regainInterval = 90 * time.Second

// Stats counts what a [Client] did since it was created.
type Stats struct {
	// Connections is the number of connections that completed TCP and,
	// if used, TLS.
	Connections uint64
	// Registrations is the number of connections that reached 001.
	Registrations uint64
	// LinesReceived counts inbound lines, delivered or not.
	LinesReceived uint64
	// LinesSent counts lines written to a socket.
	LinesSent uint64
	// StaleDropped counts outbound items discarded because their epoch was
	// not the current connection's.
	StaleDropped uint64
	// BestEffortDropped counts [link.ClassBestEffort] items dropped because
	// flood control had no token for them.
	BestEffortDropped uint64
	// ControlDropped counts the client's own lines not sent: a PONG replaced
	// by the answer to a later PING before it could be written, or a line
	// dropped because the control queue was full.
	ControlDropped uint64
}

// New checks cfg and returns a client for host. host is the host end of a
// [link.New] pair whose library end a Client of package xdcc consumes; a
// nil half, or a zero [link.InboundTx] or [link.OutboundRx] that New did
// not make, is refused. Errors are *ClientError of kind KindConfig.
func New(cfg Config, host link.Host) (*Client, error) {
	if host.Inbound == nil || host.Outbound == nil {
		return nil, clientErr(KindConfig, "host link is incomplete", nil)
	}
	if *host.Inbound == (link.InboundTx{}) || *host.Outbound == (link.OutboundRx{}) {
		return nil, clientErr(KindConfig, "host link was not made by link.New", nil)
	}
	return newClient(cfg, linkHost{host})
}

func newClient(cfg Config, host hostEnd) (*Client, error) {
	nicks, err := cfg.normalize()
	if err != nil {
		return nil, err
	}
	return &Client{cfg: cfg, host: host, nicks: nicks, regainEvery: regainInterval}, nil
}

// hostEnd is what the client uses of the link: only the host half. Tests
// replace it with a fake library end.
type hostEnd interface {
	deliver(ctx context.Context, ev link.Event) error
	outbound() <-chan link.OutboundItem
	close() // both halves, for good
}

type linkHost struct{ h link.Host }

func (l linkHost) deliver(ctx context.Context, ev link.Event) error {
	return l.h.Inbound.Deliver(ctx, ev)
}

func (l linkHost) outbound() <-chan link.OutboundItem { return l.h.Outbound.C() }

func (l linkHost) close() {
	l.h.Inbound.Close()
	l.h.Outbound.Close()
}

// Stats returns the counters. Safe for concurrent use.
func (c *Client) Stats() Stats {
	s := &c.stats
	return Stats{
		Connections: s.connections.Load(), Registrations: s.registrations.Load(),
		LinesReceived: s.received.Load(), LinesSent: s.sent.Load(), StaleDropped: s.stale.Load(),
		BestEffortDropped: s.bestEffort.Load(), ControlDropped: s.control.Load(),
	}
}

// Run connects, and reconnects after each failure with backoff, until ctx
// ends, the library closes its end of the link, or a fatal error occurs
// (see [ErrorKind.Fatal]). On ctx it sends QUIT and waits up to
// Timeouts.Quit for the server to close.
//
// When Run returns, it has closed both host halves of the link, so the
// library sees a permanent EventDown: new requests fail with LinkClosed and
// transfers already in their data phase finish. Run returns nil after a
// shutdown through ctx or the library, and a *ClientError otherwise. It
// may be called only once.
func (c *Client) Run(ctx context.Context) error {
	if !c.running.CompareAndSwap(false, true) {
		return clientErr(KindAlreadyRunning, "", nil)
	}
	defer func() {
		c.host.close()
	}()
	var epoch link.Epoch
	failures := 0
	for {
		if ctx.Err() != nil || c.libClosed.Load() {
			return nil
		}
		t := c.target()
		epoch++
		res := c.connect(ctx, t, epoch)
		if ctx.Err() != nil || c.libClosed.Load() {
			return nil
		}
		if res.upgrade != 0 {
			c.upgraded = res.upgrade
			c.cfg.Logger.Info("ircclient: STS upgrade", "port", res.upgrade)
			continue
		}
		var ce *ClientError
		if errors.As(res.err, &ce) && ce.Kind.Fatal() {
			c.cfg.Logger.Error("ircclient: giving up", "error", ce)
			return ce
		}
		if res.registered && res.up >= c.healthyUp() {
			failures = 0
		}
		delay := c.backoff(failures)
		failures++
		c.cfg.Logger.Info("ircclient: reconnecting", "error", res.err, "delay", delay)
		if !c.idle(ctx, delay) {
			return nil
		}
	}
}

// healthyUp is how long a connection must stay registered to reset the
// backoff: Reconnect.Max, but at most a minute. A server that drops the
// client right after 001 (a proxy scanner, a connect-flood limit, a kill)
// would otherwise get a reconnect every Base, forever.
func (c *Client) healthyUp() time.Duration {
	return min(time.Minute, c.cfg.Reconnect.Max)
}

// backoff returns the delay after n consecutive failures.
func (c *Client) backoff(n int) time.Duration {
	d := c.cfg.Reconnect.Base
	for i := 0; i < n && d < c.cfg.Reconnect.Max; i++ {
		d *= 2
	}
	d = min(d, c.cfg.Reconnect.Max)
	half := d / 2
	return half + rand.N(d-half+1)
}

// idle waits between connections. Outbound items that arrive meanwhile
// belong to a connection that is gone, so they are discarded. It reports
// false if Run should end.
func (c *Client) idle(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	out := c.host.outbound()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		case _, ok := <-out:
			if !ok {
				c.libClosed.Store(true)
				return false
			}
			c.stats.stale.Add(1)
		}
	}
}

// target applies STS to the configured server.
func (c *Client) target() target {
	host, port, _ := splitServer(c.cfg.Server)
	t := target{host: host, port: port, secure: !c.cfg.Plaintext}
	if t.secure {
		return t
	}
	if c.upgraded != 0 {
		t.port, t.secure = c.upgraded, true
		return t
	}
	if p, ok := c.cfg.STS.Load(stsKey(host)); ok && time.Now().Before(p.Expires) {
		t.port, t.secure = p.Port, true
	}
	return t
}

type result struct {
	err        error
	registered bool
	up         time.Duration // how long the connection stayed registered
	upgrade    int
}

var errPinMismatch = errors.New("no pinned key matches the server's certificate")

func (c *Client) tlsConfig(t target) *tls.Config {
	tc := &c.cfg.TLS
	cfg := &tls.Config{
		ServerName:   tc.ServerName,
		RootCAs:      tc.RootCAs,
		Certificates: tc.Certificates,
		MinVersion:   tc.MinVersion,
	}
	if cfg.ServerName == "" {
		cfg.ServerName = t.host
	}
	if len(tc.PinnedKeys) > 0 {
		// The chain is replaced by the pin, which VerifyConnection checks.
		cfg.InsecureSkipVerify = true
		pins := tc.PinnedKeys
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errPinMismatch
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].RawSubjectPublicKeyInfo)
			for _, p := range pins {
				if p == sum {
					return nil
				}
			}
			return errPinMismatch
		}
	}
	return cfg
}

// certificateError reports whether a handshake failed on verification.
func certificateError(err error) bool {
	var cve *tls.CertificateVerificationError
	var ua x509.UnknownAuthorityError
	var he x509.HostnameError
	var ci x509.CertificateInvalidError
	return errors.Is(err, errPinMismatch) || errors.As(err, &cve) || errors.As(err, &ua) ||
		errors.As(err, &he) || errors.As(err, &ci)
}

func (c *Client) connect(ctx context.Context, t target, epoch link.Epoch) result {
	addr := net.JoinHostPort(t.host, strconv.Itoa(t.port))
	dctx, cancel := context.WithTimeout(ctx, c.cfg.Timeouts.Dial)
	defer cancel()
	c.cfg.Logger.Info("ircclient: connecting", "addr", addr, "tls", t.secure)
	nc, err := c.cfg.Dial(dctx, "tcp", addr)
	if err != nil {
		return result{err: clientErr(KindDial, "", err)}
	}
	if t.secure {
		tc := tls.Client(nc, c.tlsConfig(t))
		if err := tc.HandshakeContext(dctx); err != nil {
			nc.Close()
			if certificateError(err) {
				return result{err: clientErr(KindCertificate, "", err)}
			}
			return result{err: clientErr(KindTLS, "", err)}
		}
		nc = tc
	}
	c.stats.connections.Add(1)
	cn := newConn(c, nc, t, epoch)
	return cn.serve(ctx)
}

// deliverDown tells the library a connection is gone. The session drains
// its inbound channel continuously, so the wait is short; the bound only
// keeps a broken library from holding Run.
func (c *Client) deliverDown(epoch link.Epoch, reason link.DownReason) {
	c.readyEpoch.Store(0)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.host.deliver(ctx, link.Event{Kind: link.EventDown, Epoch: epoch, Reason: reason}); errors.Is(err, link.ErrClosed) {
		c.libClosed.Store(true)
	}
}

func (c *Client) log() *slog.Logger { return c.cfg.Logger }
