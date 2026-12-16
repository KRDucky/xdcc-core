// SPDX-License-Identifier: GPL-3.0-or-later

package ircclient

import "time"

// bucket is a token bucket: burst tokens, one more per interval. Time is
// passed in.
type bucket struct {
	burst    int
	interval time.Duration
	tokens   int
	last     time.Time // when tokens was last brought up to date
}

func newBucket(burst int, interval time.Duration, now time.Time) *bucket {
	return &bucket{burst: burst, interval: interval, tokens: burst, last: now}
}

func (b *bucket) refill(now time.Time) {
	if b.tokens >= b.burst {
		b.last = now
		return
	}
	if el := now.Sub(b.last); el >= b.interval {
		n := int(min(el/b.interval, time.Duration(b.burst)))
		b.tokens = min(b.burst, b.tokens+n)
		b.last = b.last.Add(time.Duration(n) * b.interval)
		if b.tokens == b.burst {
			b.last = now
		}
	}
}

// take spends a token if one is available.
func (b *bucket) take(now time.Time) bool {
	b.refill(now)
	if b.tokens == 0 {
		return false
	}
	b.tokens--
	return true
}

// next returns when the next token is earned.
func (b *bucket) next(now time.Time) time.Duration {
	b.refill(now)
	if b.tokens > 0 {
		return 0
	}
	return b.last.Add(b.interval).Sub(now)
}
