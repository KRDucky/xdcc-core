// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"bytes"
	"sync"
	"time"

	"github.com/KRDucky/xdcc-core/proto"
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
//
// The same lag delivers stale offers: iroffer repeats the offer of a
// transfer nobody has connected to after 30 s, and that repeat can reach
// the client after it has given the transfer up and asked again. Taken as
// the answer to the new request, it led the client to a closed port, or
// to a RESUME iroffer matched by name to its newest transfer. In the
// window an offer identical to one an abandoned attempt took (name,
// endpoint, size) is dropped: the bot's transfer behind it is closed.

// maxStaleOffers bounds the offers remembered per bot.
const maxStaleOffers = 8

// closeEchoWindow is how long after an abort a bot's close notice is taken
// as its echo. In M11 the echo came about 5 s late, and later still behind
// the repeated requests and cancels it caused.
const closeEchoWindow = 60 * time.Second

// maxEchoBots bounds the tracked bots. An entry is dropped once its window
// has passed.
const maxEchoBots = 1024

// closeEchoes is the client's per-bot echo window.
type closeEchoes struct {
	mu     sync.Mutex
	bots   map[string]time.Time    // folded nick -> end of the window
	offers map[string][]staleOffer // folded nick -> offers abandoned in it
}

type staleOffer struct {
	offer proto.DCCOffer
	until time.Time
}

func sameOffer(a, b proto.DCCOffer) bool {
	return a.Endpoint.Kind == b.Endpoint.Kind && a.Endpoint.Addr == b.Endpoint.Addr &&
		a.Endpoint.Port == b.Endpoint.Port && bytes.Equal(a.Endpoint.Token.Bytes(), b.Endpoint.Token.Bytes()) &&
		bytes.Equal(a.WireName.Bytes(), b.WireName.Bytes()) && a.Size == b.Size && a.HasSize == b.HasSize
}

// abandoned remembers an offer an attempt took and gave up, and opens the
// bot's window.
func (e *closeEchoes) abandoned(bot []byte, o proto.DCCOffer, now time.Time) {
	e.aborted(bot, now)
	key := string(foldRFC1459(bot))
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.offers == nil {
		e.offers = map[string][]staleOffer{}
	}
	kept := e.offers[key][:0]
	for _, s := range e.offers[key] {
		if now.Before(s.until) && !sameOffer(s.offer, o) {
			kept = append(kept, s)
		}
	}
	if len(kept) >= maxStaleOffers {
		kept = kept[1:]
	}
	e.offers[key] = append(kept, staleOffer{o, now.Add(closeEchoWindow)})
}

// stale reports whether an offer from bot at now repeats one abandoned in
// the window.
func (e *closeEchoes) stale(bot []byte, o proto.DCCOffer, now time.Time) bool {
	key := foldRFC1459(bot)
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, s := range e.offers[string(key)] {
		if now.Before(s.until) && sameOffer(s.offer, o) {
			return true
		}
	}
	return false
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
		for k := range e.offers {
			if _, ok := e.bots[k]; !ok {
				delete(e.offers, k)
			}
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
