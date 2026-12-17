// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"errors"
	"math"
	"math/bits"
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
	Offer      time.Duration // request to offer, default 60 s; up to 4 × while the bot's lines show it lags (§7.7)
	Queue      time.Duration // in a bot's queue, default 6 h
	Accept     time.Duration // RESUME to ACCEPT, default 30 s; up to 4 × while the bot lags (§7.7)
	Connect    time.Duration // default 20 s
	Stall      time.Duration // no data while receiving, default 120 s
	DrainGrace time.Duration // after the last byte, waiting for EOF, default 10 s
	Checkpoint time.Duration // periodic checkpoint, default 30 s
	Decision   time.Duration // a pending resume decision (ResumeAsk), default 300 s
	Listen     time.Duration // a passive listener's window, default 60 s
}

// MinRate is an optional minimum transfer rate (SECURITY.md T8). The stall
// timer ends a sender that sends nothing; MinRate also ends one that
// trickles a byte now and then to keep the stall timer from firing. While
// receiving, every Window must bring BytesPerSec × Window bytes, or the
// attempt fails with KindTooSlow, which is retried like a stall. Zero
// BytesPerSec, the default, disables it; zero Window means 60 s.
type MinRate struct {
	BytesPerSec uint64        // the minimum average rate; 0 turns the check off
	Window      time.Duration // the averaging window, default 60 s
}

// RetryPolicy is how failed attempts are retried (ARCHITECTURE.md §7.8).
// Delays use full jitter: each is a random duration up to the computed one.
// The zero value means DefaultRetryPolicy, and so does each zero field but
// BotBudget, whose zero turns the budget off: RetryPolicy{BotBudget: 5}
// keeps the default schedule. To turn retries off, set Config.NoRetry.
type RetryPolicy struct {
	Base        time.Duration // first delay before jitter, doubled for each failure
	Cap         time.Duration // largest delay before jitter
	MaxAttempts uint32        // retries allowed: failed attempts before the failure is final
	// ProgressReset is the number of new bytes an attempt must write for the
	// failure count to start again. Resumed overlap bytes never count, so a
	// sender that delivers only the overlap makes no progress.
	ProgressReset uint64
	// AfterDelayBase is the first delay for RetryAfterDelay failures, such as
	// a full queue.
	AfterDelayBase time.Duration
	// BotBudget bounds the automatic retries of all transfers from one bot
	// within BotWindow (SECURITY.md T19). Once it is spent, a retryable
	// failure is final. 0 turns the budget off.
	BotBudget uint32
	// BotWindow is the budget's window; 0 means 1 h.
	BotWindow time.Duration
}

// DefaultRetryPolicy is 30 s doubling to 10 min with full jitter, 5 retries
// (6 attempts in all), 10 min after a full queue, and 20 retries per bot per
// hour.
func DefaultRetryPolicy() RetryPolicy { return RetryPolicy(machine.DefaultRetryPolicy()) }

// SecurityPolicy is what offers the client accepts (SECURITY.md).
type SecurityPolicy struct {
	// Net decides which offered addresses may be connected to. Nil is the
	// default policy, which refuses private, loopback and special ranges.
	Net *policy.NetPolicy
	// MaxFileSize refuses larger offers. Zero means no limit for offers
	// with a size; an offer without one is still held to
	// policy.DefaultLimitsConfig().MaxFileSize (64 GiB).
	MaxFileSize uint64
	// AllowUnknownSize accepts the legacy offer shape without a size
	// (PROTOCOL_SPEC.md §7.4), as 1994-era senders send it. Such a transfer
	// ends when the sender closes cleanly, as TerminalEndedUnverified,
	// never TerminalCompleted: the file stays at its partial name, because
	// nothing shows it is whole (ARCHITECTURE.md §7.4). It may deliver at
	// most MaxFileSize bytes, or 64 GiB when that is zero, before it fails
	// with Overrun. Off by default: such offers are refused by policy.
	AllowUnknownSize bool
	// Passive configures passive DCC. The zero value refuses passive
	// offers (SECURITY.md §7).
	Passive PassivePolicy
}

// DefaultSecurityPolicy is the strict default.
func DefaultSecurityPolicy() SecurityPolicy { return SecurityPolicy{} }

// Config configures a Client. Link and DownloadDir are required; every
// other field has a documented default, and its zero value selects it.
// Write Config literals with field names: fields may be added in a minor
// release (docs/VERSIONING.md).
type Config struct {
	// Link is the library end of an IRC link (package link), whose host
	// end is driven by the host's own IRC connection or by the built-in
	// client. A link serves one Client.
	Link *link.Link
	// Network names the IRC network in sidecars, so a partial is only
	// resumed from the same network.
	Network string
	// DownloadDir is the absolute path of the download directory.
	DownloadDir string
	// FileMode is the final file permission, default 0640.
	FileMode os.FileMode

	// Security is what offers the client accepts, default
	// DefaultSecurityPolicy.
	Security SecurityPolicy
	// Timeouts are the transfer timers. Zero fields take their defaults.
	Timeouts Timeouts
	// Retry configures automatic retries. The zero value means
	// DefaultRetryPolicy.
	Retry RetryPolicy
	// NoRetry disables retries: every failure is terminal.
	NoRetry bool
	// MinRate is the optional minimum rate, off by default.
	MinRate MinRate

	// Resume is what a transfer does with a partial that existed before
	// it, default ResumeAuto(64 << 10). PackRequest.WithResumePolicy
	// overrides it for one request.
	Resume ResumePolicy

	// Ack is how transfers acknowledge data, default DefaultAckPolicy (rule
	// D9, no initial ACK). PackRequest.WithAckPolicy overrides it for one
	// request.
	Ack AckPolicy

	// XDCCStyle is how XDCC requests are written, default "XDCC SEND #n".
	XDCCStyle proto.XDCCStyle

	// MaxConcurrentTransfers caps the transfers that hold a slot at once.
	// Zero means policy.DefaultLimitsConfig().MaxConcurrentTransfers; above
	// policy.MaxConcurrentTransfers, NewClient fails.
	MaxConcurrentTransfers int

	// OfferRate limits the repeat offers a requested bot may send for a
	// request that already has one (SECURITY.md T9, §10): duplicates,
	// reminders and floods. The first offer for each request always
	// passes, and unrequested offers never reach the limiter. Offers over
	// the limit are dropped before they reach the transfer. The zero value
	// is policy.DefaultRateConfig(): 5 at once, then one every 12 s.
	OfferRate policy.RateConfig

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
	p.OfferLimit = 4 * p.OfferWait // §7.7: a lagging bot's offer (R3)
	set(&p.QueueWait, t.Queue)
	set(&p.AcceptWait, t.Accept)
	p.AcceptLimit = 4 * p.AcceptWait // §7.7: a lagging bot's ACCEPT
	set(&p.ConnectWait, t.Connect)
	set(&p.ListenWait, t.Listen)
	set(&p.StallWait, t.Stall)
	set(&p.DrainGrace, t.DrainGrace)
	set(&p.CheckpointGap, t.Checkpoint)
	p.Overlap = c.Resume.overlapOr(p.Overlap)
	p.UnsizedLimit = c.Security.MaxFileSize
	if p.UnsizedLimit == 0 {
		p.UnsizedLimit = policy.DefaultLimitsConfig().MaxFileSize
	}
	if r := c.MinRate; r.BytesPerSec > 0 {
		p.RateWindow = r.Window
		if p.RateWindow <= 0 {
			p.RateWindow = time.Minute
		}
		p.RateBytes = rateBytes(r.BytesPerSec, p.RateWindow)
	}
	return p
}

// rateBytes is perSec × window in bytes, at least 1 and saturating.
func rateBytes(perSec uint64, window time.Duration) uint64 {
	hi, lo := bits.Mul64(perSec, uint64(window))
	if hi >= uint64(time.Second) {
		return math.MaxUint64
	}
	q, _ := bits.Div64(hi, lo, uint64(time.Second))
	return max(q, 1)
}

// withDefaults fills each zero field of r from DefaultRetryPolicy, but
// BotBudget, whose zero turns the budget off (R11). A zero policy is the
// default one, budget included.
func (r RetryPolicy) withDefaults() RetryPolicy {
	d := DefaultRetryPolicy()
	if r == (RetryPolicy{}) {
		return d
	}
	if r.Base <= 0 {
		r.Base = d.Base
	}
	if r.Cap <= 0 {
		r.Cap = max(d.Cap, r.Base)
	}
	if r.MaxAttempts == 0 {
		r.MaxAttempts = d.MaxAttempts
	}
	if r.ProgressReset == 0 {
		r.ProgressReset = d.ProgressReset
	}
	if r.AfterDelayBase <= 0 {
		r.AfterDelayBase = d.AfterDelayBase
	}
	if r.BotWindow <= 0 {
		r.BotWindow = d.BotWindow
	}
	return r
}

func (c *Config) withDefaults() (Config, error) {
	out := *c
	if libraryEnd(out.Link) == nil {
		return out, errors.New("xdcc: Config.Link is required, from link.New")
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
	if out.OfferRate == (policy.RateConfig{}) {
		out.OfferRate = policy.DefaultRateConfig()
	}
	if err := out.OfferRate.Validate(); err != nil {
		return out, err
	}
	out.Retry = out.Retry.withDefaults()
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
