// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"sync"
	"time"
)

// The per-bot retry budget (ARCHITECTURE.md §7.8, SECURITY.md T19). Each
// transfer's own retries are bounded by RetryPolicy.MaxAttempts; this bounds
// the automatic retries all transfers from one bot make together in a
// window, so a queue of requests to a bot that keeps failing them cannot
// add up to hundreds of reconnects, which bots punish with bans.

// maxBotBudgets bounds the tracked bots. A bot's entry is dropped once its
// window has passed, so only bots retried within one window are held.
const maxBotBudgets = 1024

type botWindow struct {
	start time.Time
	used  uint32
}

// botBudget is the client's per-bot retry count, fixed windows per bot.
type botBudget struct {
	limit  uint32 // retries per window; 0 disables the budget
	window time.Duration

	mu   sync.Mutex
	bots map[string]*botWindow
}

func newBotBudget(p RetryPolicy) *botBudget {
	b := &botBudget{limit: p.BotBudget, window: p.BotWindow, bots: map[string]*botWindow{}}
	if b.window <= 0 {
		b.window = time.Hour
	}
	return b
}

// take spends one retry of bot's budget at now. It reports false when the
// budget is spent: the failure is then final. With the table full of bots
// still inside their windows it refuses as well, so the table stays
// bounded and nothing retries unbudgeted.
func (b *botBudget) take(bot []byte, now time.Time) bool {
	if b == nil || b.limit == 0 {
		return true
	}
	key := string(foldRFC1459(bot))
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.bots[key]
	if w != nil && now.Sub(w.start) >= b.window {
		w.start, w.used = now, 0
	}
	if w == nil {
		if len(b.bots) >= maxBotBudgets {
			for k, v := range b.bots {
				if now.Sub(v.start) >= b.window {
					delete(b.bots, k)
				}
			}
			if len(b.bots) >= maxBotBudgets {
				return false
			}
		}
		w = &botWindow{start: now}
		b.bots[key] = w
	}
	if w.used >= b.limit {
		return false
	}
	w.used++
	return true
}
