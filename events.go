// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"iter"
	"net/netip"
	"sync"
	"time"

	"github.com/KRDucky/xdcc-core/policy"
)

// EventKind says which fields of an Event are set.
type EventKind uint8

const (
	EventRequested              EventKind = iota // Attempt
	EventQueued                                  // QueuePosition, Notice
	EventOfferAccepted                           // Name, Size
	EventOfferRejected                           // Cause
	EventResumeRequested                         // Position
	EventResumeAccepted                          // Position
	EventConnected                               // Peer
	EventBotNotice                               // Notice
	EventRetrying                                // Attempt, After, Cause
	EventPublicationUnresolved                   // Unresolved
	EventResumeDecisionRequired                  // Partial
	EventListening                               // Peer: the advertised address and port
	EventSourceMismatch                          // Peer: the connecting address; Refused
	EventFinished                                // Outcome: always last, from the outcome cell
	eventKindCount
)

var eventKindNames = [...]string{
	"requested", "queued", "offer accepted", "offer rejected", "resume requested",
	"resume accepted", "connected", "bot notice", "retrying", "publication unresolved",
	"resume decision required", "listening", "source mismatch", "finished",
}

// String returns the kind's name, for logs and diagnostics.
func (k EventKind) String() string {
	if k < eventKindCount {
		return eventKindNames[k]
	}
	return "unknown event"
}

// NoticeText is a bot notice with control bytes replaced, safe to display.
type NoticeText string

func noticeText(b []byte) NoticeText {
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if c < 0x20 || c == 0x7f {
			c = '?'
		}
		out = append(out, c)
	}
	return NoticeText(out)
}

// Event is one observation. Kind says which fields are set; the comment
// on each EventKind constant lists them, and the others are zero.
type Event struct {
	Kind             EventKind          // which observation this is
	Attempt          uint32             // Requested, Retrying: the attempt number, from 1
	QueuePosition    uint32             // Queued: the bot's queue position, if HasQueuePosition
	HasQueuePosition bool               // Queued: the bot named a position
	Notice           NoticeText         // Queued, BotNotice: the bot's notice
	Name             policy.SafeName    // OfferAccepted: the offered name, sanitised
	Size             uint64             // OfferAccepted: the offered size
	SizeUnknown      bool               // OfferAccepted: the offer had no size, and Size is 0
	Position         uint64             // ResumeRequested, ResumeAccepted: the resume position
	Peer             netip.AddrPort     // Connected, Listening, SourceMismatch: see the kind
	Refused          bool               // SourceMismatch: the connection was closed (SourceCheckRequireMatch)
	After            time.Duration      // Retrying: the delay before the next attempt
	Cause            ErrorKind          // OfferRejected, Retrying: why
	Unresolved       UnresolvedTransfer // PublicationUnresolved: what is unknown
	Partial          PartialInfo        // ResumeDecisionRequired: the partial to decide about
	Outcome          TerminalState      // Finished: the committed outcome
}

// EventItemKind says which field of an EventItem is set.
type EventItemKind uint8

const (
	ItemSnapshot EventItemKind = iota // first item of every stream
	ItemEvent                         // one event
	ItemLagged                        // events were dropped for this subscriber
)

// EventItem is one item of an event stream.
type EventItem struct {
	Kind     EventItemKind // which field is set
	Snapshot Status        // ItemSnapshot
	Event    Event         // ItemEvent
	Missed   uint64        // ItemLagged
}

// subscriberCapacity is each subscriber's channel capacity (§6).
const subscriberCapacity = 256

type subscriber struct {
	ch     chan Event
	mu     sync.Mutex
	missed uint64
}

// hub fans events out to subscribers without ever waiting (OE-2).
type hub struct {
	mu         sync.Mutex
	subs       map[*subscriber]struct{}
	closed     bool          // the stream has ended: no new events
	unresolved bool          // it ended at shutdown with no outcome
	end        chan struct{} // closed when the stream ends
}

func newHub() *hub { return &hub{subs: map[*subscriber]struct{}{}, end: make(chan struct{})} }

func (h *hub) publish(ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	for s := range h.subs {
		select {
		case s.ch <- ev:
		default: // OE-3: drop the new event and count it
			s.mu.Lock()
			s.missed++
			s.mu.Unlock()
		}
	}
}

// finish ends every stream. Streams then yield Finished, derived from the
// outcome cell, if there is an outcome.
func (h *hub) finish() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.closed {
		h.closed = true
		close(h.end)
	}
}

// finishUnresolved ends every stream with no outcome: shutdown with the
// publication unknown (OT-26). Streams that were live get no Finished, even
// if the outcome is committed later.
func (h *hub) finishUnresolved() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.closed {
		h.closed, h.unresolved = true, true
		close(h.end)
	}
}

func (h *hub) endedUnresolved() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.unresolved
}

func (h *hub) subscribe() (*subscriber, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := &subscriber{ch: make(chan Event, subscriberCapacity)}
	if h.closed {
		return s, false
	}
	h.subs[s] = struct{}{}
	return s, true
}

func (h *hub) unsubscribe(s *subscriber) {
	h.mu.Lock()
	delete(h.subs, s)
	h.mu.Unlock()
}

func (s *subscriber) takeMissed() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.missed
	s.missed = 0
	return m
}

// events is Transfer.Events: Snapshot, then events with Lagged where some
// were dropped, then Finished if there is an outcome.
func (t *Transfer) events(ctx context.Context) iter.Seq[EventItem] {
	return func(yield func(EventItem) bool) {
		s, live := t.hub.subscribe()
		subscribedLive := live
		defer t.hub.unsubscribe(s)
		if !yield(EventItem{Kind: ItemSnapshot, Snapshot: t.status.get()}) {
			return
		}
		lagged := func() bool {
			if m := s.takeMissed(); m > 0 {
				return yield(EventItem{Kind: ItemLagged, Missed: m})
			}
			return true
		}
		for live {
			select {
			case ev := <-s.ch:
				if !lagged() || !yield(EventItem{Kind: ItemEvent, Event: ev}) {
					return
				}
			case <-t.hub.end:
				live = false
			case <-ctx.Done():
				return
			}
		}
		// Deliver what is already buffered, then the outcome.
		for {
			select {
			case ev := <-s.ch:
				if !lagged() || !yield(EventItem{Kind: ItemEvent, Event: ev}) {
					return
				}
				continue
			default:
			}
			break
		}
		if !lagged() {
			return
		}
		if subscribedLive && t.hub.endedUnresolved() {
			return // ended by shutdown with no outcome (OT-26)
		}
		if o, ok := t.Outcome(); ok {
			yield(EventItem{Kind: ItemEvent, Event: Event{Kind: EventFinished, Outcome: o}})
		}
	}
}
