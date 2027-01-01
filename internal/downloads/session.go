// SPDX-License-Identifier: GPL-3.0-or-later

package downloads

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	xdcc "github.com/KRDucky/xdcc-core"
	"github.com/KRDucky/xdcc-core/internal/database"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/link/ircclient"
	"github.com/KRDucky/xdcc-core/policy"
)

// NetworkState is what a network's connection is doing.
type NetworkState string

// The network states.
const (
	Off        NetworkState = "off"           // turned off by the user
	Idle       NetworkState = "idle"          // joined when a download needs it
	Connecting NetworkState = "connecting"    // or reconnecting, or joining channels
	Connected  NetworkState = "connected"     // registered, and every channel answered
	Leaving    NetworkState = "disconnecting" // leaving
	Refused    NetworkState = "failed"        // given up until the user acts
)

// session is one network's IRC connection and transfer client. Its fields
// are guarded by Manager.mu, except those set once.
type session struct {
	net     database.Network
	client  *xdcc.Client
	cancel  context.CancelFunc // ends the IRC connection
	done    chan struct{}      // closed once the IRC client has returned
	watches sync.WaitGroup     // one per transfer

	state    NetworkState
	nick     string
	problem  string
	refused  map[string]bool // channels that refused us
	lastUsed time.Time
	restart  bool // with new settings, once no transfer runs
}

// connect starts a session. It is called with m.mu held.
func (m *Manager) connect(n database.Network) *session {
	s := &session{net: n, state: Connecting, lastUsed: time.Now(), refused: map[string]bool{}, done: make(chan struct{})}
	m.sessions[n.ID] = s
	if err := m.open(s); err != nil {
		s.state, s.problem = Refused, err.Error()
		m.note(n.ID, "Can't start: "+err.Error())
		if s.client == nil {
			close(s.done)
		}
	}
	m.networksChanged()
	return s
}

func (m *Manager) open(s *session) error {
	n, set := s.net, m.settings
	netPolicy := m.cfg.NetPolicy
	if netPolicy == nil {
		p, err := policy.NewNetPolicy(policy.NetPolicyConfig{AllowPrivateDestinations: set.AllowPrivate})
		if err != nil {
			return err
		}
		netPolicy = p
	}
	sec := xdcc.SecurityPolicy{Net: netPolicy}
	if set.PassiveEnabled {
		addr, err := netip.ParseAddr(set.PassiveAddress)
		if err != nil {
			return errors.New("passive DCC needs your public IP address")
		}
		sec.Passive = xdcc.PassivePolicy{Enabled: true, Advertise: addr,
			Ports: xdcc.PortRange{First: uint16(set.PassiveFirstPort), Last: uint16(set.PassiveLastPort)}}
	}
	retry := xdcc.DefaultRetryPolicy()
	retry.MaxAttempts = uint32(set.MaxAttempts)
	if m.cfg.RetryBase > 0 {
		retry.Base, retry.AfterDelayBase = m.cfg.RetryBase, m.cfg.RetryBase
	}
	root, err := m.incomplete(n.ID) // makes the folder
	if err != nil {
		return err
	}
	root.Close()
	lib, host := link.New(link.Config{})
	client, err := xdcc.NewClient(context.Background(), xdcc.Config{
		Link: lib, Network: n.ID, DownloadDir: filepath.Join(m.cfg.IncompleteDir, n.ID), FileMode: 0o664,
		Security: sec, Retry: retry, NoRetry: set.MaxAttempts == 0,
		Timeouts:               xdcc.Timeouts{Queue: time.Duration(set.QueueWaitHours) * time.Hour},
		MaxConcurrentTransfers: maxStarted, // the scheduler sets the real limits
		Dial:                   m.limit.dial,
	})
	if err != nil {
		return err
	}
	s.client = client
	cfg := ircclient.Config{
		Server: net.JoinHostPort(n.Host, strconv.Itoa(n.Port)), Plaintext: !n.TLS, Nick: n.Nick, AltNicks: n.AltNicks,
		RealName: n.RealName, Password: ircclient.NewSecret(n.ServerPassword), RejoinOnKick: true, STS: m.sts,
		Logger: slog.New(&ircLog{m: m, s: s}),
	}
	for _, c := range n.Channels {
		cfg.Channels = append(cfg.Channels, ircclient.Channel{Name: c.Name, Key: ircclient.NewSecret(c.Key)})
	}
	if n.SASLUser != "" {
		cfg.SASL = ircclient.SASLConfig{Mechanism: ircclient.SASLPlain, Username: n.SASLUser, Password: ircclient.NewSecret(n.SASLPassword)}
	}
	irc, err := ircclient.New(cfg, host)
	if err != nil {
		host.Inbound.Close()
		host.Outbound.Close()
		close(s.done)
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go func() {
		defer close(s.done)
		err := irc.Run(ctx)
		m.mu.Lock()
		defer m.mu.Unlock()
		if err != nil && s.state != Leaving {
			s.state, s.problem = Refused, err.Error()
			m.networksChanged()
			m.poke()
		}
	}()
	return nil
}

// leave ends a session, keeping partials. It is called with m.mu held and
// works in the background; the session is gone once m.sessions drops it.
func (m *Manager) leave(s *session) {
	if s.state == Leaving {
		return
	}
	s.state = Leaving
	m.networksChanged()
	m.leaving.Go(func() {
		if s.client != nil {
			s.client.Shutdown(context.Background(), xdcc.ShutdownGraceful)
		}
		if s.cancel != nil {
			s.cancel()
		}
		<-s.done
		s.watches.Wait()
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.sessions[s.net.ID] == s {
			delete(m.sessions, s.net.ID)
		}
		m.note(s.net.ID, "Disconnected")
		m.networksChanged()
		m.poke()
	})
}

// ircLog follows the IRC client through its log, the only place that says
// when the connection is ready and why it isn't. TestNetworkStates pins the
// messages it relies on.
type ircLog struct {
	m *Manager
	s *session
}

func (*ircLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *ircLog) WithAttrs([]slog.Attr) slog.Handler     { return h }
func (h *ircLog) WithGroup(string) slog.Handler          { return h }

func (h *ircLog) Handle(ctx context.Context, r slog.Record) error {
	a := map[string]string{}
	r.Attrs(func(v slog.Attr) bool { a[v.Key] = v.Value.String(); return true })
	m, s := h.m, h.s
	m.log.LogAttrs(ctx, slog.LevelDebug, r.Message, slog.String("network", s.net.Name), slog.Any("detail", a))
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.state == Leaving {
		return nil
	}
	switch r.Message {
	case "ircclient: connecting":
		s.state, s.refused = Connecting, map[string]bool{}
		m.note(s.net.ID, "Connecting to "+a["addr"])
	case "ircclient: registered":
		s.nick = a["nick"]
		m.note(s.net.ID, "Registered as "+s.nick)
	case "ircclient: join refused":
		s.refused[fold(a["channel"])] = true
		m.note(s.net.ID, "Couldn't join "+a["channel"])
	case "ircclient: join forwarded":
		m.note(s.net.ID, fmt.Sprintf("%s sent us to %s", a["channel"], a["to"]))
	case "ircclient: link ready":
		s.state, s.problem, s.lastUsed = Connected, "", time.Now()
		m.note(s.net.ID, "Ready")
	case "ircclient: reconnecting":
		s.state, s.problem = Connecting, a["error"]
		m.note(s.net.ID, "Lost: "+a["error"]+". Trying again in "+a["delay"])
	case "ircclient: giving up":
		m.note(s.net.ID, "Gave up: "+a["error"])
	default:
		return nil
	}
	m.networksChanged()
	m.poke()
	return nil
}
