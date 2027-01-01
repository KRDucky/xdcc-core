// SPDX-License-Identifier: GPL-3.0-or-later

package downloads

import "sync"

// Update tells a subscriber what changed.
type Update struct {
	Type string `json:"type"` // "download", "removed", "networks", "stats" or "categories"
	Data any    `json:"data"`
}

// hub passes updates on. A subscriber that falls behind is closed, and has to
// read the state again: nobody can slow a transfer down.
type hub struct {
	mu   sync.Mutex
	subs map[chan Update]bool
}

// Subscribe returns a channel of updates and a function that ends it.
func (m *Manager) Subscribe() (<-chan Update, func()) {
	ch := make(chan Update, 256)
	m.hub.mu.Lock()
	m.hub.subs[ch] = true
	m.hub.mu.Unlock()
	return ch, func() { m.hub.drop(ch) }
}

func (h *hub) drop(ch chan Update) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(ch)
}

func (h *hub) dropLocked(ch chan Update) {
	if h.subs[ch] {
		delete(h.subs, ch)
		close(ch)
	}
}

func (h *hub) publish(kind string, data any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- Update{kind, data}:
		default:
			h.dropLocked(ch)
		}
	}
}

func (h *hub) closeAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		h.dropLocked(ch)
	}
}
