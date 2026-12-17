// SPDX-License-Identifier: GPL-3.0-or-later

package ircclient

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/link"
)

// waitFor bounds every wait in these tests. Nothing sleeps for a fixed
// time: tests wait for a condition, up to this deadline.
const waitFor = 10 * time.Second

// fakeServer is a scriptable IRC server: the test reads what the client
// sends and writes the replies.
type fakeServer struct {
	t     *testing.T
	ln    net.Listener
	conns chan *fakeConn
}

func newFakeServer(t *testing.T, cfg *tls.Config) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if cfg != nil {
		ln = tls.NewListener(ln, cfg)
	}
	s := &fakeServer{t: t, ln: ln, conns: make(chan *fakeConn, 16)}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				close(s.conns)
				return
			}
			s.conns <- newFakeConn(t, c)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return s
}

func (s *fakeServer) addr() string { return s.ln.Addr().String() }

func (s *fakeServer) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *fakeServer) accept() *fakeConn {
	s.t.Helper()
	select {
	case c, ok := <-s.conns:
		if !ok {
			s.t.Fatal("listener closed")
		}
		return c
	case <-time.After(waitFor):
		s.t.Fatal("no connection")
	}
	return nil
}

// noConnection checks that nothing connected within d, for tests where a
// connection would be the failure. It is a bounded wait for an absence,
// not a sleep standing in for a condition.
func (s *fakeServer) noConnection(d time.Duration) {
	s.t.Helper()
	select {
	case c, ok := <-s.conns:
		if ok {
			s.t.Fatalf("unexpected connection from %v", c.c.RemoteAddr())
		}
	case <-time.After(d):
	}
}

type fakeConn struct {
	t     *testing.T
	c     net.Conn
	lines chan string
	mu    sync.Mutex
	err   error
}

func newFakeConn(t *testing.T, c net.Conn) *fakeConn {
	fc := &fakeConn{t: t, c: c, lines: make(chan string, 4096)}
	go func() {
		defer close(fc.lines)
		sc := bufio.NewScanner(c)
		sc.Buffer(make([]byte, 4096), 1<<16)
		for sc.Scan() {
			fc.lines <- sc.Text()
		}
		fc.mu.Lock()
		fc.err = sc.Err()
		fc.mu.Unlock()
	}()
	t.Cleanup(func() { c.Close() })
	return fc
}

// next returns the next line the client sent.
func (fc *fakeConn) next() string {
	fc.t.Helper()
	select {
	case l, ok := <-fc.lines:
		if !ok {
			fc.t.Fatal("connection closed while a line was expected")
		}
		return l
	case <-time.After(waitFor):
		fc.t.Fatal("no line from the client")
	}
	return ""
}

// expect reads the next line and checks it.
func (fc *fakeConn) expect(want string) {
	fc.t.Helper()
	if got := fc.next(); got != want {
		fc.t.Fatalf("got %q, want %q", got, want)
	}
}

// skipTo reads lines until one starts with prefix, and returns it.
func (fc *fakeConn) skipTo(prefix string) string {
	fc.t.Helper()
	for {
		if l := fc.next(); strings.HasPrefix(l, prefix) {
			return l
		}
	}
}

// closed waits for the client to close the connection, and returns what it
// sent first.
func (fc *fakeConn) closed() []string {
	fc.t.Helper()
	var got []string
	deadline := time.After(waitFor)
	for {
		select {
		case l, ok := <-fc.lines:
			if !ok {
				return got
			}
			got = append(got, l)
		case <-deadline:
			fc.t.Fatalf("connection still open after %q", got)
		}
	}
}

func (fc *fakeConn) send(format string, args ...any) {
	fmt.Fprintf(fc.c, format+"\r\n", args...)
}

// handshake answers the opening lines of a client without SASL or
// password, and sends the welcome burst.
func (fc *fakeConn) handshake(nick, caps string) {
	fc.t.Helper()
	fc.expect("CAP LS 302")
	fc.expect("NICK " + nick)
	fc.skipTo("USER ")
	fc.send(":irc.test CAP * LS :%s", caps)
	fc.expect("CAP END")
	fc.welcome(nick)
}

func (fc *fakeConn) welcome(nick string) {
	fc.send(":irc.test 001 %s :Welcome", nick)
	fc.send(":irc.test 005 %s CASEMAPPING=ascii CHANTYPES=# :are supported", nick)
	fc.send(":irc.test 422 %s :MOTD File is missing", nick)
}

// pki is a test certificate authority, made fresh for each test: no
// private key is committed.
type pki struct {
	pool   *x509.CertPool
	caCert *x509.Certificate
	caKey  *ecdsa.PrivateKey
}

func newPKI(t *testing.T) *pki {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &pki{pool: pool, caCert: cert, caKey: key}
}

var serial int64 = 100

// leaf issues a certificate. names are DNS names or IP addresses.
func (p *pki) leaf(t *testing.T, notAfter time.Time, client bool, names ...string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial++
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "leaf"},
		NotBefore: time.Now().Add(-2 * time.Hour), NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if client {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.caCert, &key.PublicKey, p.caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// serverTLS is a TLS server config for a valid leaf for localhost.
func (p *pki) serverTLS(t *testing.T) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{p.leaf(t, time.Now().Add(time.Hour), false, "localhost", "127.0.0.1")}}
}

// fakeLib is the library end of the link, for tests: the client reaches
// it only through hostEnd, the host half, as it reaches a real link. It
// keeps the link's semantics that matter here: bounded channels, copied
// nicks, ErrClosed once the library has closed, and both halves closed
// by the host.
type fakeLib struct {
	events   chan link.Event
	out      chan link.OutboundItem
	libDone  chan struct{} // the library shut down
	hostDone chan struct{} // the host closed both halves
	libOnce  sync.Once
	hostOnce sync.Once
}

func newFakeLib() *fakeLib {
	return &fakeLib{events: make(chan link.Event, link.DefaultInboundCapacity),
		out:     make(chan link.OutboundItem, link.DefaultOutboundCapacity),
		libDone: make(chan struct{}), hostDone: make(chan struct{})}
}

func (f *fakeLib) deliver(ctx context.Context, ev link.Event) error {
	ev.OwnNick = append([]byte(nil), ev.OwnNick...)
	ev.Nick = append([]byte(nil), ev.Nick...)
	select {
	case <-f.libDone:
		return link.ErrClosed
	case <-f.hostDone:
		return link.ErrClosed
	default:
	}
	select {
	case f.events <- ev:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-f.libDone:
		return link.ErrClosed
	}
}

func (f *fakeLib) outbound() <-chan link.OutboundItem { return f.out }

func (f *fakeLib) close() { f.hostOnce.Do(func() { close(f.hostDone) }) }

// shutdown is the library shutting down: it closes the outbound channel.
func (f *fakeLib) shutdown() {
	f.libOnce.Do(func() {
		close(f.libDone)
		close(f.out)
	})
}

// harness is a client under test with the library end of its link.
type harness struct {
	t      *testing.T
	lib    *fakeLib
	c      *Client
	cancel context.CancelFunc
	done   chan error
}

func baseConfig(addr string) Config {
	return Config{
		Server: addr, Plaintext: true, Nick: "me",
		Flood:     FloodControl{Off: true},
		Reconnect: Backoff{Base: 10 * time.Millisecond, Max: 50 * time.Millisecond},
		Timeouts:  Timeouts{Registration: waitFor, Join: waitFor},
	}
}

func start(t *testing.T, cfg Config) *harness {
	t.Helper()
	return startWith(t, cfg, nil)
}

// startWith is start with set applied to the client before Run.
func startWith(t *testing.T, cfg Config, set func(*Client)) *harness {
	t.Helper()
	lib := newFakeLib()
	c, err := newClient(cfg, lib)
	if err != nil {
		t.Fatal(err)
	}
	if set != nil {
		set(c)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &harness{t: t, lib: lib, c: c, cancel: cancel, done: make(chan error, 1)}
	go func() { h.done <- c.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-h.done:
		case <-time.After(waitFor):
			t.Error("Run did not return")
		}
	})
	return h
}

// event returns the next link event that is not a line.
func (h *harness) event() link.Event {
	h.t.Helper()
	deadline := time.After(waitFor)
	for {
		select {
		case ev := <-h.lib.events:
			if ev.Kind != link.EventLine {
				return ev
			}
		case <-deadline:
			h.t.Fatal("no link event")
		}
	}
}

// line returns the next delivered line, skipping other events.
func (h *harness) line() string {
	h.t.Helper()
	deadline := time.After(waitFor)
	for {
		select {
		case ev := <-h.lib.events:
			if ev.Kind == link.EventLine {
				return string(ev.Line.Bytes())
			}
		case <-deadline:
			h.t.Fatal("no line")
		}
	}
}

func (h *harness) ready() link.Event {
	h.t.Helper()
	ev := h.event()
	if ev.Kind != link.EventReady {
		h.t.Fatalf("event %v, want Ready", ev.Kind)
	}
	return ev
}

// runErr waits for Run to end.
func (h *harness) runErr() error {
	h.t.Helper()
	select {
	case err := <-h.done:
		h.done <- err
		return err
	case <-time.After(waitFor):
		h.t.Fatal("Run did not end")
	}
	return nil
}

func (h *harness) wantKind(k ErrorKind) {
	h.t.Helper()
	err := h.runErr()
	var ce *ClientError
	if !errors.As(err, &ce) || ce.Kind != k {
		h.t.Fatalf("Run returned %v, want %v", err, k)
	}
}

// sendItem queues an outbound line on the library side.
func (h *harness) sendItem(epoch link.Epoch, class link.LineClass, line string) {
	h.t.Helper()
	l, err := newLine(line)
	if err != nil {
		h.t.Fatal(err)
	}
	select {
	case h.lib.out <- link.OutboundItem{Epoch: epoch, Line: l, Class: class}:
	case <-time.After(waitFor):
		h.t.Fatal("outbound full")
	}
}

// noLine checks that no line starting with prefix arrives within d: a
// bounded wait for an absence, like noConnection.
func (fc *fakeConn) noLine(prefix string, d time.Duration) {
	fc.t.Helper()
	deadline := time.After(d)
	for {
		select {
		case l, ok := <-fc.lines:
			if !ok {
				return
			}
			if strings.HasPrefix(l, prefix) {
				fc.t.Fatalf("unexpected %q", l)
			}
		case <-deadline:
			return
		}
	}
}

// eventually polls cond, for state with no channel to wait on.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitFor)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}
