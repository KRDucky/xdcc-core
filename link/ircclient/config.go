// SPDX-License-Identifier: GPL-3.0-or-later

package ircclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/KRDucky/xdcc-core/proto"
)

// Config configures a [Client]. Zero durations and counts mean the
// defaults named on each field.
type Config struct {
	// Server is "host:port". The host names the TLS server (unless
	// TLS.ServerName is set) and keys the STS policy.
	Server string
	// Plaintext connects without TLS. It is an explicit opt-in: the zero
	// value uses TLS. An STS upgrade, or a stored STS policy for the host,
	// overrides it. On a plaintext connection SASL PLAIN is refused
	// (KindSASLInsecure), SCRAM-SHA-256 is allowed but exposes the password
	// to an offline dictionary attack (see [SASLSCRAMSHA256]), and Password
	// waits for the capability list, in case it carries an STS upgrade.
	Plaintext bool
	// TLS configures verification and the client certificate.
	TLS TLSConfig
	// Password is sent as PASS before registration, if set. On a plaintext
	// connection it waits for the server's capability list, so that it is
	// never sent on a connection the server asks to upgrade by STS (for a
	// server without CAP, until it refuses CAP, or 10 s at most).
	Password Secret

	// Nick is the preferred nick. Required. Once ready under another nick,
	// the client sends NICK for it every 90 s, and at once when the server
	// reports it free through MONITOR (if advertised), until it has it.
	Nick string
	// AltNicks are tried in order when the server refuses Nick. After them,
	// GeneratedNicks more are tried: Nick + "_", then Nick + "_2", "_3" and
	// so on. If one of these was refused as in use or unavailable (433,
	// 436, 437), up to five random nicks follow: the first five bytes of
	// Nick and four random letters or digits. If they are refused too, the
	// connection ends at Timeouts.Registration and is retried with backoff,
	// from Nick again. Only when every nick is refused as erroneous (432)
	// does Run end with KindNickUnavailable.
	AltNicks []string
	// GeneratedNicks is how many generated alternatives follow AltNicks.
	// Default 4; negative means none.
	GeneratedNicks int
	// User is the USER name. Default "xdcc".
	User string
	// RealName is the USER real name. Default "xdcc-core".
	RealName string

	// SASL configures authentication. The zero value authenticates with
	// nothing.
	SASL SASLConfig

	// Channels are joined after each registration. [link.EventReady] is
	// delivered once each has been joined, refused or forwarded, or after
	// Timeouts.Join. A channel the server forwards elsewhere (470, as from
	// #a to ##a) counts as answered: the client stays where the server put
	// it, but does not track that channel or rejoin it after a KICK.
	Channels []Channel
	// RejoinOnKick joins a configured channel again, Timeouts.Rejoin after
	// a KICK of the client.
	RejoinOnKick bool

	// STS stores Strict Transport Security policies between connections
	// and, if the host provides persistent storage, between runs. Nil means
	// a new in-memory store.
	STS STSStore

	// Flood paces outbound lines.
	Flood FloodControl
	// Timeouts bound each phase.
	Timeouts Timeouts
	// Reconnect is the delay between connections.
	Reconnect Backoff

	// Dial opens the TCP connection. Nil means a net.Dialer. A host can use
	// it for a proxy or a specific source address; tests use it to observe
	// the connection.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// Logger receives connection events. Nil discards them. Secrets are
	// never logged, and nor are lines.
	Logger *slog.Logger
	// QuitMessage is sent with QUIT on shutdown. Default "bye".
	QuitMessage string
}

// TLSConfig configures how the server is verified and how the client
// identifies itself.
type TLSConfig struct {
	// RootCAs verifies the server's chain. Nil means the system roots.
	RootCAs *x509.CertPool
	// ServerName is the name to verify and to send as SNI. Default: the
	// host part of Config.Server.
	ServerName string
	// Certificates are offered as the client certificate, as SASL
	// EXTERNAL and CertFP need.
	Certificates []tls.Certificate
	// PinnedKeys, if set, replaces chain and name verification: the
	// server's leaf certificate must have a SubjectPublicKeyInfo whose
	// SHA-256 is in this list. It is the option for networks with a
	// self-signed certificate (SECURITY.md §9). Verification is never
	// simply turned off.
	PinnedKeys [][32]byte
	// MinVersion is the lowest TLS version accepted. Default TLS 1.2.
	MinVersion uint16
}

// Channel is one channel to join.
type Channel struct {
	// Name is the channel, such as "#xdcc".
	Name string
	// Key is the channel key, if the channel needs one.
	Key Secret
}

// Timeouts bound each phase of a connection. Zero means the default.
type Timeouts struct {
	// Dial bounds the TCP connection and the TLS handshake. Default 30 s.
	Dial time.Duration
	// Registration bounds the time from connection to the welcome (001),
	// SASL included. Default 60 s.
	Registration time.Duration
	// PingInterval is how long the connection may be silent before the
	// client sends its own PING. Default 90 s.
	PingInterval time.Duration
	// PingTimeout is how long the client then waits for any line before it
	// treats the connection as lost. Default 60 s.
	PingTimeout time.Duration
	// Write bounds each socket write. Default 30 s.
	Write time.Duration
	// Join bounds the wait for the end of the MOTD after 001, and then the
	// wait for the joins, before EventReady is delivered anyway. Default
	// 30 s.
	Join time.Duration
	// Rejoin is the delay before joining again after a KICK. Default 5 s.
	Rejoin time.Duration
	// Quit bounds the wait for the server to close after QUIT. Default 2 s.
	Quit time.Duration
}

// Backoff is the delay before reconnecting: Base after the first failure,
// doubling to Max, each delay drawn uniformly between half and all of it.
// A connection that stays registered for Max, or for a minute if Max is
// longer, resets it; one that is dropped sooner after registering counts as
// a failure, so a server that kills the client right after the welcome is
// not reconnected to every Base.
type Backoff struct {
	// Base is the first delay. Default 2 s.
	Base time.Duration
	// Max caps the delay. Default 5 min.
	Max time.Duration
}

// FloodControl is a token bucket over outbound lines, once registered.
// Registration lines are not paced. The client's own control lines (PONG,
// JOIN, QUIT) are sent before the library's, which stay in their order
// ([link.OutboundItem]s are never reordered); but while both wait, a
// control line and a library line take turns, so a server that floods the
// client with PINGs cannot hold back the library. Only the latest PING is
// answered, and the client's own pending lines are bounded: what does not
// fit is dropped and counted in [Stats].ControlDropped. A
// [link.ClassBestEffort] item that finds the bucket empty is dropped, not
// delayed.
type FloodControl struct {
	// Off disables pacing, for a server that has none or for tests.
	Off bool
	// Burst is the bucket's size. Default 5.
	Burst int
	// Interval is the time to earn one line. Default 2 s.
	Interval time.Duration
}

// Defaults for the zero values of [Config].
const (
	// DefaultDialTimeout is the default Timeouts.Dial.
	DefaultDialTimeout = 30 * time.Second
	// DefaultRegistrationTimeout is the default Timeouts.Registration.
	DefaultRegistrationTimeout = 60 * time.Second
	// DefaultPingInterval is the default Timeouts.PingInterval.
	DefaultPingInterval = 90 * time.Second
	// DefaultPingTimeout is the default Timeouts.PingTimeout.
	DefaultPingTimeout = 60 * time.Second
	// DefaultWriteTimeout is the default Timeouts.Write.
	DefaultWriteTimeout = 30 * time.Second
	// DefaultJoinTimeout is the default Timeouts.Join.
	DefaultJoinTimeout = 30 * time.Second
	// DefaultRejoinDelay is the default Timeouts.Rejoin.
	DefaultRejoinDelay = 5 * time.Second
	// DefaultQuitTimeout is the default Timeouts.Quit.
	DefaultQuitTimeout = 2 * time.Second
	// DefaultBackoffBase is the default Backoff.Base.
	DefaultBackoffBase = 2 * time.Second
	// DefaultBackoffMax is the default Backoff.Max.
	DefaultBackoffMax = 5 * time.Minute
	// DefaultFloodBurst is the default FloodControl.Burst.
	DefaultFloodBurst = 5
	// DefaultFloodInterval is the default FloodControl.Interval.
	DefaultFloodInterval = 2 * time.Second
	// DefaultGeneratedNicks is the default Config.GeneratedNicks.
	DefaultGeneratedNicks = 4
)

func orDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

// target is where one connection goes.
type target struct {
	host   string // host part of Config.Server, the STS key
	port   int
	secure bool
}

// normalize checks c and fills defaults. It returns the nick sequence.
func (c *Config) normalize() ([]string, *ClientError) {
	bad := func(detail string) ([]string, *ClientError) { return nil, clientErr(KindConfig, detail, nil) }
	if _, _, err := splitServer(c.Server); err != nil {
		return bad("Server: " + err.Error())
	}
	if c.Nick == "" {
		return bad("Nick is empty")
	}
	nicks := []string{c.Nick}
	nicks = append(nicks, c.AltNicks...)
	gen := c.GeneratedNicks
	if gen == 0 {
		gen = DefaultGeneratedNicks
	}
	for k := 1; k <= gen; k++ {
		if k == 1 {
			nicks = append(nicks, c.Nick+"_")
		} else {
			nicks = append(nicks, c.Nick+"_"+strconv.Itoa(k))
		}
	}
	for _, n := range nicks {
		if _, err := proto.ParseBotNick([]byte(n)); err != nil || strings.ContainsAny(n, ":") || n[0] >= '0' && n[0] <= '9' || n[0] == '-' {
			return bad(fmt.Sprintf("nick %q is not usable", n))
		}
	}
	if c.User == "" {
		c.User = "xdcc"
	}
	if c.RealName == "" {
		c.RealName = "xdcc-core"
	}
	if c.QuitMessage == "" {
		c.QuitMessage = "bye"
	}
	if !isWord(c.User) {
		return bad("User contains a space or a control byte")
	}
	if hasControl(c.RealName) || hasControl(c.QuitMessage) {
		return bad("RealName or QuitMessage contains a control byte")
	}
	if hasControl(string(c.Password.v)) {
		return bad("Password contains a control byte")
	}
	for _, ch := range c.Channels {
		if !isChannel(ch.Name) {
			return bad(fmt.Sprintf("channel %q is not a channel name", ch.Name))
		}
		if len(ch.Key.v) > 0 && !isWord(string(ch.Key.v)) || strings.ContainsRune(string(ch.Key.v), ',') {
			return bad("a channel key contains a space, comma or control byte")
		}
	}
	if err := c.SASL.check(c); err != nil {
		return nil, err
	}
	t := &c.Timeouts
	t.Dial = orDefault(t.Dial, DefaultDialTimeout)
	t.Registration = orDefault(t.Registration, DefaultRegistrationTimeout)
	t.PingInterval = orDefault(t.PingInterval, DefaultPingInterval)
	t.PingTimeout = orDefault(t.PingTimeout, DefaultPingTimeout)
	t.Write = orDefault(t.Write, DefaultWriteTimeout)
	t.Join = orDefault(t.Join, DefaultJoinTimeout)
	t.Rejoin = orDefault(t.Rejoin, DefaultRejoinDelay)
	t.Quit = orDefault(t.Quit, DefaultQuitTimeout)
	c.Reconnect.Base = orDefault(c.Reconnect.Base, DefaultBackoffBase)
	c.Reconnect.Max = max(orDefault(c.Reconnect.Max, DefaultBackoffMax), c.Reconnect.Base)
	if c.Flood.Burst <= 0 {
		c.Flood.Burst = DefaultFloodBurst
	}
	c.Flood.Interval = orDefault(c.Flood.Interval, DefaultFloodInterval)
	if c.TLS.MinVersion == 0 {
		c.TLS.MinVersion = tls.VersionTLS12
	}
	if c.STS == nil {
		c.STS = NewMemorySTSStore()
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
	if c.Dial == nil {
		d := &net.Dialer{}
		c.Dial = d.DialContext
	}
	return nicks, nil
}

func splitServer(s string) (string, int, error) {
	host, portText, err := net.SplitHostPort(s)
	if err != nil {
		return "", 0, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("port %q is not a port number", portText)
	}
	if host == "" {
		return "", 0, fmt.Errorf("no host")
	}
	return host, port, nil
}

func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// isWord reports a non-empty value usable as a middle parameter.
func isWord(s string) bool {
	return s != "" && !hasControl(s) && !strings.ContainsRune(s, ' ') && s[0] != ':'
}

func isChannel(s string) bool {
	if len(s) < 2 || len(s) > 200 || !strings.ContainsRune("#&+!", rune(s[0])) {
		return false
	}
	return !hasControl(s) && !strings.ContainsAny(s, " ,")
}

// Secret holds a password or key. It never prints its value: fmt and
// log/slog show "[redacted]" (SECURITY.md §11). The zero value is empty.
type Secret struct{ v []byte }

// NewSecret makes a secret from s.
func NewSecret(s string) Secret { return Secret{v: []byte(s)} }

// IsZero reports whether the secret is empty.
func (s Secret) IsZero() bool { return len(s.v) == 0 }

// String returns "[redacted]".
func (Secret) String() string { return "[redacted]" }

// GoString returns "[redacted]".
func (Secret) GoString() string { return "[redacted]" }

// Format writes "[redacted]" for every verb.
func (Secret) Format(f fmt.State, _ rune) { f.Write([]byte("[redacted]")) }

// LogValue returns "[redacted]".
func (Secret) LogValue() slog.Value { return slog.StringValue("[redacted]") }
