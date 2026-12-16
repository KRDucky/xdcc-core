// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"errors"
	"net"
	"os"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/store"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/policy"
	"github.com/KRDucky/xdcc-core/proto"
)

// Timeouts are the §7.7 timers. Zero fields take the defaults.
type Timeouts struct {
	Offer      time.Duration // request to offer, default 60 s
	Queue      time.Duration // in a bot's queue, default 6 h
	Accept     time.Duration // RESUME to ACCEPT, default 30 s
	Connect    time.Duration // default 20 s
	Stall      time.Duration // no data while receiving, default 120 s
	DrainGrace time.Duration // after the last byte, waiting for EOF, default 10 s
	Checkpoint time.Duration // periodic checkpoint, default 30 s
	Decision   time.Duration // a pending resume decision (ResumeAsk), default 300 s
	Listen     time.Duration // a passive listener's window, default 60 s
}

// RetryPolicy is the §7.8 retry engine's configuration.
type RetryPolicy = machine.RetryPolicy

// DefaultRetryPolicy is 30 s doubling to 10 min with full jitter, 5 attempts.
func DefaultRetryPolicy() RetryPolicy { return machine.DefaultRetryPolicy() }

// SecurityPolicy is what offers the client accepts (SECURITY.md).
type SecurityPolicy struct {
	// Net decides which offered addresses may be connected to. Nil is the
	// default policy, which refuses private, loopback and special ranges.
	Net *policy.NetPolicy
	// MaxFileSize refuses larger offers. Zero means no limit.
	MaxFileSize uint64
	// AllowUnknownSize is reserved for accepting the legacy offer shape
	// without a size, which would end as EndedUnverified, never Completed
	// (ARCHITECTURE.md §7.4). That outcome is not implemented yet, so
	// NewClient refuses a Config that sets it; offers without a size are
	// refused with a policy error.
	AllowUnknownSize bool
	// Passive configures passive DCC. The zero value refuses passive
	// offers (SECURITY.md §7).
	Passive PassivePolicy
}

// DefaultSecurityPolicy is the strict default.
func DefaultSecurityPolicy() SecurityPolicy { return SecurityPolicy{} }

// Config configures a Client. The built-in IRC client is M10; until then
// Link is required.
type Config struct {
	// Link is the library end of an IRC link (package link).
	Link *link.IrcLink
	// Network names the IRC network in sidecars, so a partial is only
	// resumed from the same network.
	Network string
	// DownloadDir is the absolute path of the download directory.
	DownloadDir string
	// FileMode is the final file permission, default 0640.
	FileMode os.FileMode

	Security SecurityPolicy
	Timeouts Timeouts
	Retry    RetryPolicy // zero value means DefaultRetryPolicy
	// NoRetry disables retries: every failure is terminal.
	NoRetry bool

	// Resume is what a transfer does with a partial that existed before
	// it, default ResumeAuto(64 << 10). PackRequest.WithResumePolicy
	// overrides it for one request.
	Resume ResumePolicy

	// Ack is how transfers acknowledge data, default DefaultAckPolicy (rule
	// D9, no initial ACK). PackRequest.WithAckPolicy overrides it for one
	// request.
	Ack AckPolicy

	// XdccStyle is how XDCC requests are written, default "XDCC SEND #n".
	XdccStyle proto.XdccStyle

	// Limits caps concurrency. Zero fields take policy.DefaultLimits.
	MaxConcurrentTransfers int

	// LineSendTimeout bounds how long a transfer waits to hand a line to
	// the link, default 30 s.
	LineSendTimeout time.Duration
	// ShutdownDeadline bounds Shutdown, default 30 s.
	ShutdownDeadline time.Duration
	// FinishedRetention is how many finished outcomes Transfer(id) keeps,
	// default 1024 (SEC-7).
	FinishedRetention int

	// Dial opens DCC connections. Nil means net.Dialer.DialContext.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)

	// For tests in this package only.
	failpoints     []store.Failpoint
	reconcileFirst time.Duration
	taskHook       func(machine.ActionKind)
	afterHard      func() // Shutdown, right after the deadline is signalled
}

func (c *Config) params() machine.Params {
	p := machine.DefaultParams()
	t := c.Timeouts
	set := func(dst *time.Duration, v time.Duration) {
		if v > 0 {
			*dst = v
		}
	}
	set(&p.OfferWait, t.Offer)
	set(&p.QueueWait, t.Queue)
	set(&p.AcceptWait, t.Accept)
	set(&p.ConnectWait, t.Connect)
	set(&p.ListenWait, t.Listen)
	set(&p.StallWait, t.Stall)
	set(&p.DrainGrace, t.DrainGrace)
	set(&p.CheckpointGap, t.Checkpoint)
	p.Overlap = c.Resume.overlapOr(p.Overlap)
	return p
}

func (c *Config) withDefaults() (Config, error) {
	out := *c
	if out.Link == nil {
		return out, errors.New("xdcc: Config.Link is required until the built-in client (M10)")
	}
	if out.DownloadDir == "" {
		return out, errors.New("xdcc: Config.DownloadDir is required")
	}
	if err := out.Security.Passive.validate(); err != nil {
		return out, err
	}
	if err := out.Ack.validate(); err != nil {
		return out, err
	}
	if out.Security.AllowUnknownSize {
		return out, errors.New("xdcc: Security.AllowUnknownSize is not supported yet: offers without a size are always refused")
	}
	if out.Retry == (RetryPolicy{}) {
		out.Retry = DefaultRetryPolicy()
	}
	if out.MaxConcurrentTransfers <= 0 {
		out.MaxConcurrentTransfers = policy.DefaultLimitsConfig().MaxConcurrentTransfers
	}
	if out.MaxConcurrentTransfers > policy.MaxConcurrentTransfers {
		return out, errors.New("xdcc: MaxConcurrentTransfers above policy.MaxConcurrentTransfers")
	}
	if out.LineSendTimeout <= 0 {
		out.LineSendTimeout = 30 * time.Second
	}
	if out.Timeouts.Decision <= 0 {
		out.Timeouts.Decision = DefaultDecisionTimeout
	}
	if out.ShutdownDeadline <= 0 {
		out.ShutdownDeadline = 30 * time.Second
	}
	if out.Dial == nil {
		var d net.Dialer
		out.Dial = d.DialContext
	}
	if out.FinishedRetention <= 0 {
		out.FinishedRetention = 1024
	}
	return out, nil
}
