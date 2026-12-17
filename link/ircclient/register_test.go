// SPDX-License-Identifier: GPL-3.0-or-later

package ircclient

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/KRDucky/xdcc-core/internal/rawline"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/proto"
)

func newLine(s string) (proto.OutboundLine, error) {
	return rawline.New[proto.OutboundLine]([]byte(s), proto.DefaultLineBudget())
}

// Plain registration: CAP LS, PASS, NICK, USER, the welcome, the joins,
// then EventReady with the nick and CASEMAPPING; lines flow both ways and
// PING is answered without reaching the library.
func TestRegisterPlain(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.Password = NewSecret("server pass")
	cfg.Channels = []Channel{{Name: "#a"}, {Name: "#b", Key: NewSecret("k")}}
	h := start(t, cfg)
	fc := srv.accept()
	fc.expect("CAP LS 302")
	// On plaintext the password waits for the capability list.
	fc.send("@time=2026-12-16T00:00:00Z :irc.test CAP * LS * :multi-prefix")
	fc.send(":irc.test CAP * LS :message-tags away-notify")
	fc.expect("PASS :server pass")
	fc.expect("NICK me")
	fc.expect("USER xdcc 0 * :xdcc-core")
	fc.expect("CAP END")
	fc.welcome("me")
	fc.expect("JOIN #a")
	fc.expect("JOIN #b k")
	fc.send(":me!u@h JOIN #a")
	fc.send(":irc.test 366 me #a :End of /NAMES list")
	fc.send(":irc.test 366 me #B :End of /NAMES list")
	ev := h.ready()
	if ev.Epoch != 1 || string(ev.OwnNick) != "me" || ev.CaseMapping != proto.CaseMappingASCII {
		t.Fatalf("%+v", ev)
	}
	fc.send("PING :tok\x01en")
	fc.expect("PONG :token")
	fc.send("@account=bot :Bot!b@h PRIVMSG me :hello")
	if l := h.line(); l != "@account=bot :Bot!b@h PRIVMSG me :hello" {
		t.Fatalf("%q", l)
	}
	h.sendItem(ev.Epoch, link.ClassRequest, "PRIVMSG Bot :XDCC SEND #1")
	fc.expect("PRIVMSG Bot :XDCC SEND #1")
	if s := h.c.Stats(); s.Registrations != 1 || s.Connections != 1 {
		t.Fatalf("%+v", s)
	}
}

// TLS registration, verified against the configured roots.
func TestRegisterTLS(t *testing.T) {
	p := newPKI(t)
	srv := newFakeServer(t, p.serverTLS(t))
	cfg := baseConfig(srv.addr())
	cfg.Plaintext = false
	cfg.TLS.RootCAs = p.pool
	h := start(t, cfg)
	fc := srv.accept()
	fc.handshake("me", "")
	h.ready()
	if _, ok := fc.c.(*tls.Conn); !ok {
		t.Fatal("not TLS")
	}
}

// Without Plaintext the client speaks TLS, even to a plaintext port: the
// first byte it sends is a TLS handshake record.
func TestPlaintextIsOptIn(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// Closed by a cleanup registered before start's, so only after Run has
	// returned: the client never redials a port number that was let go.
	t.Cleanup(func() { ln.Close() })
	cfg := baseConfig(ln.Addr().String())
	cfg.Plaintext = false
	start(t, cfg)
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	buf := make([]byte, 1)
	c.SetReadDeadline(time.Now().Add(waitFor))
	if _, err := io.ReadFull(c, buf); err != nil || buf[0] != 0x16 {
		t.Fatalf("first byte %#x (%v), want a TLS handshake record (0x16)", buf[0], err)
	}
}

// A refused certificate ends Run with KindCertificate before any IRC line
// is sent: unknown authority, wrong name, expired, and a key that is not
// pinned.
func TestCertificateRefused(t *testing.T) {
	p := newPKI(t)
	other := newPKI(t)
	valid := p.leaf(t, time.Now().Add(time.Hour), false, "localhost", "127.0.0.1")
	cases := []struct {
		name string
		cert tls.Certificate
		cfg  func(*Config)
	}{
		{"unknown authority", valid, func(c *Config) { c.TLS.RootCAs = other.pool }},
		{"wrong name", p.leaf(t, time.Now().Add(time.Hour), false, "irc.example.net"), func(c *Config) { c.TLS.RootCAs = p.pool }},
		{"expired", p.leaf(t, time.Now().Add(-time.Minute), false, "localhost", "127.0.0.1"), func(c *Config) { c.TLS.RootCAs = p.pool }},
		{"pin mismatch", valid, func(c *Config) { c.TLS.PinnedKeys = [][32]byte{{1}} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeServer(t, &tls.Config{Certificates: []tls.Certificate{tc.cert}})
			cfg := baseConfig(srv.addr())
			cfg.Plaintext = false
			tc.cfg(&cfg)
			h := start(t, cfg)
			h.wantKind(KindCertificate)
			fc := srv.accept()
			if got := fc.closed(); len(got) != 0 {
				t.Fatalf("sent %q", got)
			}
			if s := h.c.Stats(); s.Connections != 0 {
				t.Fatalf("%+v", s)
			}
		})
	}
}

// A pinned key replaces chain verification, for a self-signed network.
func TestPinnedKey(t *testing.T) {
	p := newPKI(t)
	cert := p.leaf(t, time.Now().Add(time.Hour), false, "irc.example.net")
	srv := newFakeServer(t, &tls.Config{Certificates: []tls.Certificate{cert}})
	cfg := baseConfig(srv.addr())
	cfg.Plaintext = false
	cfg.TLS.PinnedKeys = [][32]byte{{9}, sha256.Sum256(mustParse(t, cert).RawSubjectPublicKeyInfo)}
	h := start(t, cfg)
	srv.accept().handshake("me", "")
	h.ready()
}

func expectSASLStart(fc *fakeConn, mech, caps string) {
	fc.expect("CAP LS 302")
	fc.expect("NICK me")
	fc.skipTo("USER ")
	fc.send(":irc.test CAP * LS :%s", caps)
	fc.expect("CAP REQ :sasl")
	fc.send(":irc.test CAP * ACK :sasl")
	fc.expect("AUTHENTICATE " + mech)
	fc.send("AUTHENTICATE +")
}

// SASL PLAIN: the credentials go in one base64 response, and CAP END
// follows 903.
func TestSASLPlain(t *testing.T) {
	p := newPKI(t)
	srv := newFakeServer(t, p.serverTLS(t))
	cfg := baseConfig(srv.addr())
	cfg.Plaintext, cfg.TLS.RootCAs = false, p.pool
	cfg.SASL = SASLConfig{Mechanism: SASLPlain, Username: "acct", Password: NewSecret("pw")}
	h := start(t, cfg)
	fc := srv.accept()
	expectSASLStart(fc, "PLAIN", "sasl=PLAIN,EXTERNAL")
	fc.expect("AUTHENTICATE " + base64.StdEncoding.EncodeToString([]byte("\x00acct\x00pw")))
	fc.send(":irc.test 900 me me!u@h acct :You are now logged in")
	fc.send(":irc.test 903 me :SASL authentication successful")
	fc.expect("CAP END")
	fc.welcome("me")
	h.ready()
}

// SASL PLAIN failure ends Run without registering or reconnecting.
func TestSASLPlainFailure(t *testing.T) {
	p := newPKI(t)
	srv := newFakeServer(t, p.serverTLS(t))
	cfg := baseConfig(srv.addr())
	cfg.Plaintext, cfg.TLS.RootCAs = false, p.pool
	cfg.SASL = SASLConfig{Mechanism: SASLPlain, Username: "acct", Password: NewSecret("wrong")}
	h := start(t, cfg)
	fc := srv.accept()
	expectSASLStart(fc, "PLAIN", "sasl")
	fc.next()
	fc.send(":irc.test 904 me :SASL authentication failed")
	h.wantKind(KindSASLFailed)
	for _, l := range fc.closed() {
		if strings.HasPrefix(l, "CAP END") {
			t.Fatal("registration continued after the failure")
		}
	}
	srv.noConnection(100 * time.Millisecond)
}

// SASL PLAIN is never sent on a plaintext connection.
func TestSASLPlainNeedsTLS(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.SASL = SASLConfig{Mechanism: SASLPlain, Username: "acct", Password: NewSecret("pw")}
	h := start(t, cfg)
	fc := srv.accept()
	fc.skipTo("USER ")
	fc.send(":irc.test CAP * LS :sasl")
	fc.expect("CAP REQ :sasl")
	fc.send(":irc.test CAP * ACK :sasl")
	h.wantKind(KindSASLInsecure)
	for _, l := range fc.closed() {
		if strings.HasPrefix(l, "AUTHENTICATE") {
			t.Fatalf("sent %q", l)
		}
	}
}

// SCRAM on a plaintext connection goes ahead, as documented, with a
// warning in the log (review finding L7).
func TestSASLScramPlaintextWarns(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.SASL = SASLConfig{Mechanism: SASLSCRAMSHA256, Username: "acct", Password: NewSecret("pw")}
	logs := &syncBuffer{}
	cfg.Logger = slog.New(slog.NewTextHandler(logs, nil))
	start(t, cfg)
	fc := srv.accept()
	expectSASLStart(fc, "SCRAM-SHA-256", "sasl=SCRAM-SHA-256")
	if !strings.Contains(logs.String(), "SCRAM on a plaintext connection") {
		t.Fatalf("no warning in %q", logs.String())
	}
}

// syncBuffer is a log destination safe for the client's goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A configured mechanism the server lacks, or a server without CAP, ends
// Run: the client never registers without its account.
func TestSASLUnavailable(t *testing.T) {
	for _, tc := range []struct{ name, caps string }{
		{"no sasl capability", "multi-prefix"},
		{"mechanism not offered", "sasl=EXTERNAL"},
		{"no CAP at all", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPKI(t)
			srv := newFakeServer(t, p.serverTLS(t))
			cfg := baseConfig(srv.addr())
			cfg.Plaintext, cfg.TLS.RootCAs = false, p.pool
			cfg.SASL = SASLConfig{Mechanism: SASLSCRAMSHA256, Username: "acct", Password: NewSecret("pw")}
			h := start(t, cfg)
			fc := srv.accept()
			fc.skipTo("USER ")
			if tc.caps == "" {
				fc.send(":irc.test 421 * CAP :Unknown command")
				fc.welcome("me")
			} else {
				fc.send(":irc.test CAP * LS :%s", tc.caps)
			}
			h.wantKind(KindSASLUnavailable)
		})
	}
}

// SASL EXTERNAL: the TLS client certificate is the credential, and the
// response is empty.
func TestSASLExternal(t *testing.T) {
	p := newPKI(t)
	clientCert := p.leaf(t, time.Now().Add(time.Hour), true, "client")
	scfg := p.serverTLS(t)
	scfg.ClientAuth, scfg.ClientCAs = tls.RequireAndVerifyClientCert, p.pool
	srv := newFakeServer(t, scfg)
	cfg := baseConfig(srv.addr())
	cfg.Plaintext, cfg.TLS.RootCAs = false, p.pool
	cfg.TLS.Certificates = []tls.Certificate{clientCert}
	cfg.SASL = SASLConfig{Mechanism: SASLExternal}
	h := start(t, cfg)
	fc := srv.accept()
	expectSASLStart(fc, "EXTERNAL", "sasl=PLAIN,EXTERNAL")
	fc.expect("AUTHENTICATE +")
	tc := fc.c.(*tls.Conn)
	if certs := tc.ConnectionState().PeerCertificates; len(certs) != 1 {
		t.Fatalf("%d client certificates", len(certs))
	}
	fc.send(":irc.test 903 me :SASL authentication successful")
	fc.expect("CAP END")
	fc.welcome("me")
	h.ready()
}

// SCRAM-SHA-256 against a server that checks the proof and signs its
// answer; and against one whose signature is wrong.
func TestSASLScram(t *testing.T) {
	for _, forged := range []bool{false, true} {
		t.Run(fmt.Sprint("forged=", forged), func(t *testing.T) {
			p := newPKI(t)
			srv := newFakeServer(t, p.serverTLS(t))
			cfg := baseConfig(srv.addr())
			cfg.Plaintext, cfg.TLS.RootCAs = false, p.pool
			cfg.SASL = SASLConfig{Mechanism: SASLSCRAMSHA256, Username: "us,er", Password: NewSecret("pencil")}
			h := start(t, cfg)
			fc := srv.accept()
			expectSASLStart(fc, "SCRAM-SHA-256", "sasl=SCRAM-SHA-256")
			clientFirst := decodeAuth(t, fc.next())
			if !strings.HasPrefix(clientFirst, "n,,n=us=2Cer,r=") {
				t.Fatalf("%q", clientFirst)
			}
			srvScram := &scramExchange{cfg: SASLConfig{Password: NewSecret("pencil")}}
			serverFirst := "r=" + strings.TrimPrefix(clientFirst, "n,,n=us=2Cer,r=") + "srvnonce,s=" +
				base64.StdEncoding.EncodeToString([]byte("salt")) + ",i=4096"
			fc.send("AUTHENTICATE %s", base64.StdEncoding.EncodeToString([]byte(serverFirst)))
			clientFinal := decodeAuth(t, fc.next())
			// The server computes the same values from the password.
			srvScram.gs2, srvScram.first = "n,,", strings.TrimPrefix(clientFirst, "n,,")
			srvScram.nonce = strings.TrimPrefix(clientFirst, "n,,n=us=2Cer,r=")
			want, err := srvScram.final(serverFirst)
			if err != nil || string(want) != clientFinal {
				t.Fatalf("proof %q, want %q (%v)", clientFinal, want, err)
			}
			sig := srvScram.sig
			if forged {
				sig = make([]byte, len(sig))
			}
			fc.send("AUTHENTICATE %s", base64.StdEncoding.EncodeToString([]byte("v="+base64.StdEncoding.EncodeToString(sig))))
			if forged {
				h.wantKind(KindSASLFailed)
				return
			}
			fc.expect("AUTHENTICATE +")
			fc.send(":irc.test 903 me :SASL authentication successful")
			fc.expect("CAP END")
			fc.welcome("me")
			h.ready()
		})
	}
}

func decodeAuth(t *testing.T, line string) string {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(line, "AUTHENTICATE "))
	if err != nil {
		t.Fatalf("%q: %v", line, err)
	}
	return string(b)
}

// RFC 7677 §3's example exchange, with its client nonce.
func TestScramVector(t *testing.T) {
	s := &scramExchange{cfg: SASLConfig{Username: "user", Password: NewSecret("pencil")}, nonce: "rOprNGfwEbeRWgbNEkqO"}
	first, _ := s.step(nil)
	if string(first) != "n,,n=user,r=rOprNGfwEbeRWgbNEkqO" {
		t.Fatalf("%q", first)
	}
	final, err := s.step([]byte("r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0,s=W22ZaJ0SNY7soEsUEjb6gQ==,i=4096"))
	if err != nil || string(final) != "c=biws,r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0,p=dHzbZapWIk4jUhN+Ute9ytag9zjfMHgsqmmiz7AndVQ=" {
		t.Fatalf("%q %v", final, err)
	}
	if _, err := s.step([]byte("v=6rriTRBi23WpRR/wtup+mMhUZUn/dB5nLTJRsjl95G4=")); err != nil {
		t.Fatal(err)
	}
	bad := &scramExchange{cfg: s.cfg, nonce: "abc"}
	bad.step(nil)
	for _, sf := range []string{"r=xyz,s=c2FsdA==,i=4096", "r=abcd,s=c2FsdA==,i=10", "r=abcd,s=,i=4096", "r=abcd,s=c2FsdA==,i=4096,m=x"} {
		b := *bad
		if _, err := b.step([]byte(sf)); err == nil {
			t.Fatalf("%q accepted", sf)
		}
	}
}

// SCRAM credentials are prepared with PRECIS (review finding L5): the
// password with OpaqueString, the username with UsernameCasePreserved, and
// what PRECIS refuses fails New with KindConfig.
func TestScramPRECIS(t *testing.T) {
	for _, tc := range []struct{ user, pass, wantUser, wantPass string }{
		{"user", "pencil", "user", "pencil"},                 // the RFC 7677 vector is unchanged
		{"user", "pen\u00a0cil\u3000x", "user", "pen cil x"}, // non-ASCII spaces become ASCII
		{"user", "caf\u0065\u0301", "user", "caf\u00e9"},     // decomposed becomes composed
		{"\uff35ser", "pw", "User", "pw"},                    // fullwidth name is width-mapped
		{"us,er", "pass word", "us,er", "pass word"},         // ASCII is kept as is
	} {
		cfg := Config{Server: "h:6697", Nick: "me", SASL: SASLConfig{Mechanism: SASLSCRAMSHA256, Username: tc.user, Password: NewSecret(tc.pass)}}
		c, err := newClient(cfg, newFakeLib())
		if err != nil {
			t.Fatalf("%q/%q: %v", tc.user, tc.pass, err)
		}
		if got := c.cfg.SASL; got.Username != tc.wantUser || string(got.Password.v) != tc.wantPass {
			t.Errorf("%q/%q prepared as %q/%q", tc.user, tc.pass, got.Username, got.Password.v)
		}
	}
	for _, sc := range []SASLConfig{
		{Username: "user", Password: NewSecret("bell\u0007")},   // control character
		{Username: "user", Password: NewSecret("soft\u00adhy")}, // prohibited by OpaqueString
		{Username: "us er", Password: NewSecret("pw")},          // space in a username
	} {
		sc.Mechanism = SASLSCRAMSHA256
		var ce *ClientError
		if _, err := newClient(Config{Server: "h:6697", Nick: "me", SASL: sc}, newFakeLib()); !errors.As(err, &ce) || ce.Kind != KindConfig {
			t.Errorf("%q accepted: %v", sc.Username, err)
		}
	}
	// PLAIN is sent as given.
	c, err := newClient(Config{Server: "h:6697", Nick: "me", SASL: SASLConfig{Mechanism: SASLPlain, Username: "u", Password: NewSecret("a\u00a0b")}}, newFakeLib())
	if err != nil || string(c.cfg.SASL.Password.v) != "a\u00a0b" {
		t.Fatalf("PLAIN password changed: %v", err)
	}
}

// AUTHENTICATE responses are cut into 400-byte chunks, with "+" after a
// final chunk of exactly 400 and for an empty response.
func TestAuthenticateChunks(t *testing.T) {
	if got := authenticateLines(nil); len(got) != 1 || got[0] != "AUTHENTICATE +" {
		t.Fatal(got)
	}
	got := authenticateLines(make([]byte, 300)) // exactly 400 base64 bytes
	if len(got) != 2 || len(got[0]) != len("AUTHENTICATE ")+400 || got[1] != "AUTHENTICATE +" {
		t.Fatal(got)
	}
	got = authenticateLines(make([]byte, 301))
	if len(got) != 2 || got[1] == "AUTHENTICATE +" {
		t.Fatal(got)
	}
}

// On plaintext, the server password never goes out before the capability
// list has shown whether the server wants an STS upgrade (review finding
// L6); on the upgraded TLS connection it is sent at once. A server without
// CAP gets it once it refuses CAP, and a silent one after capWait.
func TestPasswordWaitsForSTS(t *testing.T) {
	t.Run("upgrade", func(t *testing.T) {
		p := newPKI(t)
		tlsSrv := newFakeServer(t, p.serverTLS(t))
		plain := newFakeServer(t, nil)
		cfg := baseConfig("localhost:" + fmt.Sprint(plain.port()))
		cfg.TLS.RootCAs = p.pool
		cfg.Password = NewSecret("server pass")
		h := start(t, cfg)
		fc := plain.accept()
		fc.expect("CAP LS 302")
		fc.send(":irc.test CAP * LS :sts=port=%d", tlsSrv.port())
		for _, l := range fc.closed() {
			if strings.HasPrefix(l, "PASS") {
				t.Fatalf("password sent on plaintext: %q", l)
			}
		}
		sc := tlsSrv.accept()
		sc.expect("CAP LS 302")
		sc.expect("PASS :server pass")
		sc.expect("NICK me")
		sc.skipTo("USER ")
		sc.send(":irc.test CAP * LS :")
		sc.expect("CAP END")
		sc.welcome("me")
		h.ready()
	})
	t.Run("no CAP", func(t *testing.T) {
		srv := newFakeServer(t, nil)
		cfg := baseConfig(srv.addr())
		cfg.Password = NewSecret("server pass")
		h := start(t, cfg)
		fc := srv.accept()
		fc.expect("CAP LS 302")
		fc.send(":irc.test 421 * CAP :Unknown command")
		fc.expect("PASS :server pass")
		fc.expect("NICK me")
		fc.skipTo("USER ")
		fc.welcome("me")
		h.ready()
	})
	t.Run("silent", func(t *testing.T) {
		srv := newFakeServer(t, nil)
		cfg := baseConfig(srv.addr())
		cfg.Password = NewSecret("server pass")
		cfg.Timeouts.Registration = 400 * time.Millisecond // capWait is half
		h := start(t, cfg)
		fc := srv.accept()
		fc.expect("CAP LS 302")
		fc.expect("PASS :server pass")
		fc.expect("NICK me")
		fc.skipTo("USER ")
		fc.welcome("me")
		h.ready()
	})
}

// Nick collisions during registration walk the configured alternatives,
// then the generated ones, deterministically.
func TestNickCollision(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.AltNicks = []string{"alt"}
	h := start(t, cfg)
	fc := srv.accept()
	fc.expect("CAP LS 302")
	fc.expect("NICK me")
	fc.skipTo("USER ")
	fc.send(":irc.test 433 * me :Nickname is already in use")
	fc.expect("NICK alt")
	fc.send(":irc.test 437 * alt :Nick/channel is temporarily unavailable")
	fc.expect("NICK me_")
	fc.send(":irc.test 436 * me_ :Nickname collision KILL")
	fc.expect("NICK me_2")
	fc.send(":irc.test CAP * LS :")
	fc.expect("CAP END")
	fc.welcome("me_2")
	if ev := h.ready(); string(ev.OwnNick) != "me_2" {
		t.Fatalf("%q", ev.OwnNick)
	}
	// A later nick change is reported to the library.
	fc.send(":me_2!u@h NICK :me")
	if ev := h.event(); ev.Kind != link.EventNickChanged || string(ev.Nick) != "me" {
		t.Fatalf("%+v", ev)
	}
}

func TestNickExhausted(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.GeneratedNicks = -1
	h := start(t, cfg)
	fc := srv.accept()
	fc.skipTo("USER ")
	fc.send(":irc.test 432 * me :Erroneous nickname")
	h.wantKind(KindNickUnavailable)
}

// When every configured nick is in use (review finding L2), random ones
// follow instead of a fatal error.
func TestNickRandomFallback(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.Nick, cfg.GeneratedNicks = "longnick", -1
	h := start(t, cfg)
	fc := srv.accept()
	fc.expect("CAP LS 302")
	fc.expect("NICK longnick")
	fc.skipTo("USER ")
	fc.send(":irc.test 433 * longnick :Nickname is already in use")
	first := strings.TrimPrefix(fc.next(), "NICK ")
	fc.send(":irc.test 433 * %s :Nickname is already in use", first)
	second := strings.TrimPrefix(fc.next(), "NICK ")
	for _, n := range []string{first, second} {
		if !randomNickRE.MatchString(n) {
			t.Fatalf("random nick %q", n)
		}
	}
	fc.send(":irc.test CAP * LS :")
	fc.expect("CAP END")
	fc.welcome(second)
	if ev := h.ready(); string(ev.OwnNick) != second {
		t.Fatalf("%q, want %q", ev.OwnNick, second)
	}
}

var randomNickRE = regexp.MustCompile(`^longn[a-z0-9]{4}$`)

// randomNick keeps to nine bytes and never cuts a UTF-8 sequence.
func TestRandomNick(t *testing.T) {
	for _, tc := range []struct{ nick, prefix string }{
		{"me", "me"}, {"abcde", "abcde"}, {"abcdefgh", "abcde"}, {"abcdéf", "abcd"},
	} {
		got := randomNick(tc.nick)
		if len(got) != len(tc.prefix)+4 || !strings.HasPrefix(got, tc.prefix) || !utf8.ValidString(got) {
			t.Errorf("randomNick(%q) = %q", tc.nick, got)
		}
	}
}

// When the random nicks are refused too, the client stops proposing nicks;
// the registration timeout ends the connection, and it is retried from
// Nick, not given up.
func TestNickAllBusyRetried(t *testing.T) {
	srv := newFakeServer(t, nil)
	cfg := baseConfig(srv.addr())
	cfg.GeneratedNicks = -1
	cfg.Timeouts.Registration = 300 * time.Millisecond
	h := start(t, cfg)
	fc := srv.accept()
	fc.skipTo("USER ")
	nick := "me"
	for range randomNicks {
		fc.send(":irc.test 433 * %s :Nickname is already in use", nick)
		l := fc.next()
		if !strings.HasPrefix(l, "NICK ") {
			t.Fatalf("%q", l)
		}
		nick = strings.TrimPrefix(l, "NICK ")
	}
	fc.send(":irc.test 436 * %s :Nickname collision KILL", nick)
	for _, l := range fc.closed() {
		if strings.HasPrefix(l, "NICK ") {
			t.Fatalf("%q after %d random nicks", l, randomNicks)
		}
	}
	srv.accept().handshake("me", "")
	h.ready()
}

// Once ready under another nick, the client takes its preferred nick back
// when it frees up (review finding L4): without MONITOR by a slow NICK
// retry, which a refusal does not stop, and not after it succeeded.
func TestNickRegain(t *testing.T) {
	srv := newFakeServer(t, nil)
	h := startWith(t, baseConfig(srv.addr()), func(c *Client) { c.regainEvery = 100 * time.Millisecond })
	fc := srv.accept()
	fc.expect("CAP LS 302")
	fc.expect("NICK me")
	fc.skipTo("USER ")
	fc.send(":irc.test 433 * me :Nickname is already in use")
	fc.expect("NICK me_")
	fc.send(":irc.test CAP * LS :")
	fc.expect("CAP END")
	fc.welcome("me_")
	h.ready()
	fc.expect("NICK me")
	fc.send(":irc.test 433 me_ me :Nickname is already in use")
	fc.expect("NICK me")
	fc.send(":me_!u@h NICK :me")
	if ev := h.event(); ev.Kind != link.EventNickChanged || string(ev.Nick) != "me" {
		t.Fatalf("%+v", ev)
	}
	// A NICK queued before the change was read may still be written:
	// after two PING round trips anything written is new.
	for _, tok := range []string{"x", "y"} {
		fc.send("PING :%s", tok)
		fc.skipTo("PONG :" + tok)
	}
	fc.noLine("NICK", 500*time.Millisecond)
}

// With MONITOR the client watches its preferred nick and takes it as soon
// as the server reports it offline, then stops watching.
func TestNickRegainMonitor(t *testing.T) {
	srv := newFakeServer(t, nil)
	h := startWith(t, baseConfig(srv.addr()), func(c *Client) { c.regainEvery = time.Hour })
	fc := srv.accept()
	fc.expect("CAP LS 302")
	fc.expect("NICK me")
	fc.skipTo("USER ")
	fc.send(":irc.test 433 * me :Nickname is already in use")
	fc.expect("NICK me_")
	fc.send(":irc.test CAP * LS :")
	fc.expect("CAP END")
	fc.send(":irc.test 001 me_ :Welcome")
	fc.send(":irc.test 005 me_ CASEMAPPING=ascii MONITOR=100 :are supported")
	fc.send(":irc.test 422 me_ :MOTD File is missing")
	h.ready()
	fc.expect("MONITOR + me")
	fc.send(":irc.test 730 me_ :me!u@h")
	fc.send(":irc.test 731 me_ :other,ME")
	fc.expect("NICK me")
	fc.send(":me_!u@h NICK :me")
	fc.expect("MONITOR - me")
}

// Error numerics during registration: a refused password or a ban ends
// Run; ERROR and a registration timeout are retried.
func TestRegistrationErrors(t *testing.T) {
	for _, tc := range []struct {
		line string
		kind ErrorKind
	}{
		{":irc.test 464 * :Password incorrect", KindPasswordMismatch},
		{":irc.test 465 * :You are banned from this server", KindBanned},
		{":irc.test 463 * :Your host isn't among the privileged", KindBanned},
	} {
		t.Run(tc.kind.String(), func(t *testing.T) {
			srv := newFakeServer(t, nil)
			h := start(t, baseConfig(srv.addr()))
			fc := srv.accept()
			fc.skipTo("USER ")
			fc.send("%s", tc.line)
			h.wantKind(tc.kind)
			srv.noConnection(100 * time.Millisecond)
		})
	}
	t.Run("ERROR is retried", func(t *testing.T) {
		srv := newFakeServer(t, nil)
		h := start(t, baseConfig(srv.addr()))
		fc := srv.accept()
		fc.skipTo("USER ")
		fc.send("ERROR :Closing Link: throttled")
		fc.c.Close()
		srv.accept().handshake("me", "")
		h.ready()
	})
	t.Run("registration timeout is retried", func(t *testing.T) {
		srv := newFakeServer(t, nil)
		cfg := baseConfig(srv.addr())
		cfg.Timeouts.Registration = 100 * time.Millisecond
		h := start(t, cfg)
		fc := srv.accept()
		fc.closed()
		cfg2 := srv.accept()
		cfg2.handshake("me", "")
		h.ready()
	})
}

// STS: a plaintext connection that advertises an upgrade is dropped at
// once for TLS on the advertised port; the TLS connection's duration is
// stored; a later client with the same store goes straight to TLS; and a
// duration of 0 deletes the policy.
func TestSTSUpgrade(t *testing.T) {
	p := newPKI(t)
	tlsSrv := newFakeServer(t, p.serverTLS(t))
	plain := newFakeServer(t, nil)
	store := NewMemorySTSStore()
	cfg := baseConfig(plain.addr())
	cfg.Server = "localhost:" + fmt.Sprint(plain.port())
	cfg.TLS.RootCAs = p.pool
	cfg.STS = store
	h := start(t, cfg)
	fc := plain.accept()
	fc.skipTo("USER ")
	fc.send(":irc.test CAP * LS :sts=port=%d,duration=999 sasl", tlsSrv.port())
	for _, l := range fc.closed() {
		if strings.HasPrefix(l, "CAP END") || strings.HasPrefix(l, "CAP REQ") {
			t.Fatalf("negotiation went on after the upgrade: %q", l)
		}
	}
	if _, ok := store.Load("localhost"); ok {
		t.Fatal("a duration from a plaintext connection was stored")
	}
	sc := tlsSrv.accept()
	sc.handshake("me", "sts=port=1,duration=300")
	h.ready()
	pol, ok := store.Load("localhost")
	if !ok || pol.Port != tlsSrv.port() || pol.Duration != 300*time.Second || time.Until(pol.Expires) < 290*time.Second {
		t.Fatalf("%+v %v", pol, ok)
	}
	h.cancel()
	h.runErr()

	h2 := start(t, cfg)
	sc2 := tlsSrv.accept()
	sc2.handshake("me", "sts=duration=0")
	h2.ready()
	if _, ok := store.Load("localhost"); ok {
		t.Fatal("duration=0 left the policy")
	}
	plain.noConnection(50 * time.Millisecond)
}

// An STS policy forbids plaintext: with the TLS port refusing the
// certificate, the client never falls back to the plaintext port.
func TestSTSNoFallback(t *testing.T) {
	p := newPKI(t)
	tlsSrv := newFakeServer(t, p.serverTLS(t))
	plain := newFakeServer(t, nil)
	store := NewMemorySTSStore()
	store.Store("localhost", STSPolicy{Port: tlsSrv.port(), Duration: time.Hour, Expires: time.Now().Add(time.Hour)})
	cfg := baseConfig("localhost:" + fmt.Sprint(plain.port()))
	cfg.STS = store
	cfg.TLS.RootCAs = newPKI(t).pool // wrong roots
	h := start(t, cfg)
	h.wantKind(KindCertificate)
	plain.noConnection(50 * time.Millisecond)
}

func mustParse(t *testing.T, c tls.Certificate) *x509.Certificate {
	t.Helper()
	cert, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// Config errors are reported by New.
func TestConfigErrors(t *testing.T) {
	_, host := link.New(link.Config{})
	for _, cfg := range []Config{
		{Server: "nohost", Nick: "me"},
		{Server: "h:0", Nick: "me"},
		{Server: "h:6697"},
		{Server: "h:6697", Nick: "a b"},
		{Server: "h:6697", Nick: "#chan"},
		{Server: "h:6697", Nick: "me", User: "a b"},
		{Server: "h:6697", Nick: "me", RealName: "x\r\nQUIT"},
		{Server: "h:6697", Nick: "me", Channels: []Channel{{Name: "nochan"}}},
		{Server: "h:6697", Nick: "me", Channels: []Channel{{Name: "#a,#b"}}},
		{Server: "h:6697", Nick: "me", SASL: SASLConfig{Mechanism: SASLPlain}},
		{Server: "h:6697", Nick: "me", SASL: SASLConfig{Mechanism: SASLExternal}},
		{Server: "h:6697", Nick: "me", SASL: SASLConfig{Mechanism: 9}},
	} {
		var ce *ClientError
		if _, err := New(cfg, host); !errors.As(err, &ce) || ce.Kind != KindConfig {
			t.Errorf("%+v: %v", cfg, err)
		}
	}
	if _, err := New(Config{Server: "h:6697", Nick: "me"}, link.Host{}); err == nil {
		t.Error("empty host link accepted")
	}
	// Zero halves would panic in Run if they were accepted.
	for _, h := range []link.Host{
		{Inbound: &link.InboundTx{}, Outbound: &link.OutboundRx{}},
		{Inbound: host.Inbound, Outbound: &link.OutboundRx{}},
		{Inbound: &link.InboundTx{}, Outbound: host.Outbound},
	} {
		var ce *ClientError
		if _, err := New(Config{Server: "h:6697", Nick: "me"}, h); !errors.As(err, &ce) || ce.Kind != KindConfig {
			t.Errorf("zero host half accepted: %v", err)
		}
	}
	if _, err := New(Config{Server: "h:6697", Nick: "me"}, host); err != nil {
		t.Errorf("a link from link.New refused: %v", err)
	}
}

// Secrets never print, through fmt or slog.
func TestSecretRedacted(t *testing.T) {
	s := NewSecret("hunter2")
	cfg := Config{Password: s, SASL: SASLConfig{Password: s}}
	var sb strings.Builder
	slog.New(slog.NewTextHandler(&sb, nil)).Info("x", "secret", s, "cfg", cfg)
	for _, out := range []string{fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %s %x %q %d", s, cfg, cfg, s, s, s, s), sb.String()} {
		if strings.Contains(out, "hunter2") || strings.Contains(out, fmt.Sprintf("%x", "hunter2")) {
			t.Fatalf("leaked: %s", out)
		}
	}
}

// Run may be called once.
func TestRunOnce(t *testing.T) {
	srv := newFakeServer(t, nil)
	h := start(t, baseConfig(srv.addr()))
	srv.accept()
	var ce *ClientError
	if err := h.c.Run(context.Background()); !errors.As(err, &ce) || ce.Kind != KindAlreadyRunning {
		t.Fatal(err)
	}
}
