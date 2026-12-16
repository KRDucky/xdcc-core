// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"sync"
	"time"
)

// Close echoes (ARCHITECTURE.md §7.8). When the client gives up a request
// or a transfer, the bot answers with "** Closing Connection: ..." for it.
// iroffer-dinoex paces its output, and in the M11 Tier 1 runs that notice
// reached the client seconds later, after the client had asked again and
// before the new offer. Read as an answer to the new request it failed the
// new attempt, whose XDCC CANCEL closed the new transfer, whose notice
// failed the next attempt, and so on. For closeEchoWindow after an abort,
// a close notice from that bot is taken as the echo of the abort: it is
// reported as a notice and fails nothing. A genuine close in the window
// then costs the offer timeout, as a lost notice would.

// closeEchoWindow is how long after an abort a bot's close notice is taken
// as its echo. In M11 the echo came about 5 s late, and later still behind
// the repeated requests and cancels it caused.
const closeEchoWindow = 60 * time.Second

// maxEchoBots bounds the tracked bots. An entry is dropped once its window
// has passed.
const maxEchoBots = 1024

// closeEchoes is the client's per-bot echo window.
type closeEchoes struct {
	mu   sync.Mutex
	bots map[string]time.Time // folded nick -> end of the window
}

// aborted opens bot's window at now. With the table full of open windows
// the oldest is dropped: an echo is then taken as a close, as before.
func (e *closeEchoes) aborted(bot []byte, now time.Time) {
	key := string(foldRFC1459(bot))
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.bots == nil {
		e.bots = map[string]time.Time{}
	}
	if _, ok := e.bots[key]; !ok && len(e.bots) >= maxEchoBots {
		oldest, first := "", time.Time{}
		for k, until := range e.bots {
			if !now.Before(until) {
				delete(e.bots, k)
				continue
			}
			if oldest == "" || until.Before(first) {
				oldest, first = k, until
			}
		}
		if len(e.bots) >= maxEchoBots {
			delete(e.bots, oldest)
		}
	}
	e.bots[key] = now.Add(closeEchoWindow)
}

// echo reports whether a close notice from bot at now falls in its window.
func (e *closeEchoes) echo(bot []byte, now time.Time) bool {
	key := string(foldRFC1459(bot))
	e.mu.Lock()
	defer e.mu.Unlock()
	until, ok := e.bots[key]
	if ok && !now.Before(until) {
		delete(e.bots, key)
		return false
	}
	return ok
}
