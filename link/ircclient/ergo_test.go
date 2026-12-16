// SPDX-License-Identifier: GPL-3.0-or-later

package ircclient

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/link"
)

// ergoImage is the Ergo release the integration test was run against,
// pinned by digest (ergo-2.19.1).
const ergoImage = "ghcr.io/ergochat/ergo:stable@sha256:72db5b93b437ea0512fb79d9d4d035f0916ccba07ed736dec19e8d5b5a73f972"

// TestErgo runs the client against a real, self-hosted IRC server: Ergo in
// a local Docker container, bound to the loopback interface. It needs
// Docker and is off unless XDCC_ERGO=1. It never touches a public network.
func TestErgo(t *testing.T) {
	if os.Getenv("XDCC_ERGO") != "1" {
		t.Skip("set XDCC_ERGO=1 to run against Ergo in Docker")
	}
	// Docker picks the host ports, and they stay bound while the container
	// runs, so no dial here can reach a port another test has since taken.
	// The client is configured with the container's own ports (6697 TLS,
	// 6667 plaintext), which is also what STS advertises, and its Dial hook
	// maps them to the host ports and refuses any other. Connection limits
	// are off: every connection arrives from the Docker gateway.
	out, err := exec.Command("docker", "--context", "default", "run", "-d", "--rm",
		"-p", "127.0.0.1::6697", "-p", "127.0.0.1::6667",
		"-e", "ERGO__SERVER__STS__ENABLED=true", "-e", "ERGO__SERVER__STS__PORT=6697",
		"-e", "ERGO__SERVER__STS__DURATION=1h",
		"-e", "ERGO__SERVER__IP_LIMITS__COUNT=false", "-e", "ERGO__SERVER__IP_LIMITS__THROTTLE=false",
		ergoImage).CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v: %s", err, out)
	}
	id := strings.TrimSpace(string(out))
	t.Cleanup(func() { exec.Command("docker", "--context", "default", "stop", id).Run() })
	hostAddr := map[string]string{
		"127.0.0.1:6697": dockerPort(t, id, "6697/tcp"),
		"127.0.0.1:6667": dockerPort(t, id, "6667/tcp"),
	}
	const tlsAddr, plainAddr = "127.0.0.1:6697", "127.0.0.1:6667"
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		a, ok := hostAddr[addr]
		if !ok {
			return nil, fmt.Errorf("no Ergo port %s", addr)
		}
		return (&net.Dialer{}).DialContext(ctx, network, a)
	}

	// The container makes a self-signed certificate. The test trusts its
	// key on first use and pins it, as a host would for such a network.
	var pin [32]byte
	eventually(t, "Ergo to accept TLS", func() bool {
		c, err := tls.Dial("tcp", hostAddr[tlsAddr], &tls.Config{InsecureSkipVerify: true})
		if err != nil {
			return false
		}
		defer c.Close()
		pin = sha256.Sum256(c.ConnectionState().PeerCertificates[0].RawSubjectPublicKeyInfo)
		return true
	})
	config := func(nick string) Config {
		cfg := baseConfig(tlsAddr)
		cfg.Plaintext, cfg.Nick, cfg.Dial = false, nick, dial
		cfg.TLS.PinnedKeys = [][32]byte{pin}
		cfg.Channels = []Channel{{Name: "#xdcc"}}
		return cfg
	}

	// Register an account over a TLS connection with a client certificate,
	// so Ergo records its fingerprint for EXTERNAL.
	clientCert := newPKI(t).leaf(t, time.Now().Add(time.Hour), true, "client")
	cfg := config("acct")
	cfg.TLS.Certificates = []tls.Certificate{clientCert}
	h := start(t, cfg)
	ev := h.ready()
	h.sendItem(ev.Epoch, link.ClassRequest, "PRIVMSG NickServ :REGISTER s3cret-pass")
	waitLine(h, "Account created")
	h.cancel()
	h.runErr()

	t.Run("STS upgrade", func(t *testing.T) {
		store := NewMemorySTSStore()
		cfg := config("stsuser")
		cfg.Server, cfg.Plaintext, cfg.STS = plainAddr, true, store
		h := start(t, cfg)
		h.ready()
		p, ok := store.Load("127.0.0.1")
		if !ok || p.Port != 6697 || p.Duration != time.Hour {
			t.Fatalf("%+v %v", p, ok)
		}
		if s := h.c.Stats(); s.Connections != 2 {
			t.Fatalf("%+v", s)
		}
	})
	for _, mech := range []SASLMechanism{SASLPlain, SASLSCRAMSHA256, SASLExternal} {
		t.Run("SASL "+mech.String(), func(t *testing.T) {
			cfg := config("u" + strings.ReplaceAll(mech.String(), "-", ""))
			cfg.SASL = SASLConfig{Mechanism: mech, Username: "acct", Password: NewSecret("s3cret-pass")}
			if mech == SASLExternal {
				cfg.SASL = SASLConfig{Mechanism: mech}
				cfg.TLS.Certificates = []tls.Certificate{clientCert}
			}
			h := start(t, cfg)
			ev := h.ready()
			h.sendItem(ev.Epoch, link.ClassRequest, "PRIVMSG NickServ :STATUS")
			waitLine(h, "acct")
		})
	}
	t.Run("SASL failure", func(t *testing.T) {
		cfg := config("bad")
		cfg.SASL = SASLConfig{Mechanism: SASLPlain, Username: "acct", Password: NewSecret("wrong")}
		start(t, cfg).wantKind(KindSASLFailed)
	})
	t.Run("nick collision", func(t *testing.T) {
		a := start(t, config("dup"))
		a.ready()
		b := start(t, config("dup"))
		if ev := b.ready(); string(ev.OwnNick) != "dup_" {
			t.Fatalf("%q", ev.OwnNick)
		}
	})
}

func waitLine(h *harness, substr string) {
	h.t.Helper()
	for {
		if l := h.line(); strings.Contains(l, substr) {
			return
		}
	}
}

// dockerPort returns the loopback address Docker published the
// container's port on.
func dockerPort(t *testing.T, id, port string) string {
	t.Helper()
	out, err := exec.Command("docker", "--context", "default", "port", id, port).Output()
	if err != nil {
		t.Fatalf("docker port %s: %v", port, err)
	}
	for _, l := range strings.Fields(string(out)) {
		if strings.HasPrefix(l, "127.0.0.1:") {
			return l
		}
	}
	t.Fatalf("docker port %s: %q", port, out)
	return ""
}
