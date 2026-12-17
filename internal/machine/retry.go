// SPDX-License-Identifier: GPL-3.0-or-later

package machine

import (
	"math/bits"
	"time"
)

// RetryPolicy is the §7.8 schedule. The zero value is not useful; use
// DefaultRetryPolicy.
type RetryPolicy struct {
	Base        time.Duration // first delay before jitter
	Cap         time.Duration // largest delay before jitter
	MaxAttempts uint32        // retries: failed attempts allowed before giving up
	// ProgressReset is the W an attempt must reach for the failure count to
	// start again. Overlap bytes never count, so a sender that delivers only
	// the overlap makes no progress.
	ProgressReset uint64
	// AfterDelayBase is the first delay for RetryAfterDelay failures.
	AfterDelayBase time.Duration
	// BotBudget bounds the automatic retries of all transfers from one bot
	// within BotWindow (SECURITY.md T19). The engine enforces it; once it
	// is spent, a retryable failure is final. 0 disables it.
	BotBudget uint32
	// BotWindow is the budget's window, default 1 h.
	BotWindow time.Duration
}

// DefaultRetryPolicy is 30 s doubling to 10 min, full jitter, 5 retries,
// progress reset at 1 MiB, a 10 min first delay for AfterDelay failures,
// and at most 20 retries per bot per hour.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		Base:           30 * time.Second,
		Cap:            10 * time.Minute,
		MaxAttempts:    5,
		ProgressReset:  1 << 20,
		AfterDelayBase: 10 * time.Minute,
		BotBudget:      20,
		BotWindow:      time.Hour,
	}
}

// RetryState is the per-transfer retry count. The zero value is a transfer
// with no failures yet.
type RetryState struct {
	Failures uint32 // failed attempts since the last progress reset
}

// NextRetry decides whether a failed attempt is retried, and after what delay.
// w is the attempt's W. jitter is a uniform random value supplied by the
// engine, since the machine reads no randomness; the delay is
// jitter/2^32 of the capped exponential delay (full jitter).
func (p RetryPolicy) NextRetry(s RetryState, kind ErrorKind, w uint64, jitter uint32) (RetryState, time.Duration, bool) {
	class := Classify(kind)
	if class == RetryNever {
		return s, 0, false
	}
	if p.ProgressReset > 0 && w >= p.ProgressReset {
		s.Failures = 0
	}
	if s.Failures >= p.MaxAttempts {
		return s, 0, false
	}
	base := p.Base
	if class == RetryAfterDelay {
		base = max(p.AfterDelayBase, p.Base)
	}
	base = max(base, 0)
	limit := max(p.Cap, base)
	d := base
	for i := uint32(0); i < s.Failures && d < limit; i++ {
		if d > limit/2 {
			d = limit
		} else {
			d *= 2
		}
	}
	hi, lo := bits.Mul64(uint64(d), uint64(jitter))
	delay := time.Duration(hi<<32 | lo>>32)
	s.Failures++
	return s, delay, true
}
