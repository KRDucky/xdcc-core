// SPDX-License-Identifier: GPL-3.0-or-later

package ircclient

import (
	"strconv"
	"strings"
	"sync"
	"time"
)

// STSPolicy is a stored IRCv3 STS persistence policy for one host
// (ircv3.net/specs/extensions/sts). While it has not expired, the client
// connects to the host only with TLS, on Port.
type STSPolicy struct {
	// Port is the port of the TLS connection that advertised the policy.
	Port int
	// Duration is the policy's duration as last advertised.
	Duration time.Duration
	// Expires is when the policy lapses: the time it was last advertised,
	// or the connection closed, plus Duration.
	Expires time.Time
}

// STSStore keeps STS policies, keyed by lower-case host name. A host that
// wants policies to survive a restart provides a store that persists them,
// as the specification requires of clients that can. Implementations must
// be safe for concurrent use.
type STSStore interface {
	// Load returns the policy for host, if one is stored. Expired policies
	// may be returned; the client ignores them.
	Load(host string) (STSPolicy, bool)
	// Store replaces the policy for host.
	Store(host string, p STSPolicy)
	// Delete removes the policy for host, after a duration of 0.
	Delete(host string)
}

// MemorySTSStore is an [STSStore] in memory, the default. It is safe for
// concurrent use. The zero value is not ready; use [NewMemorySTSStore].
type MemorySTSStore struct {
	mu sync.Mutex
	m  map[string]STSPolicy
}

// NewMemorySTSStore returns an empty store.
func NewMemorySTSStore() *MemorySTSStore { return &MemorySTSStore{m: map[string]STSPolicy{}} }

// Load returns the policy for host.
func (s *MemorySTSStore) Load(host string) (STSPolicy, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.m[host]
	return p, ok
}

// Store replaces the policy for host.
func (s *MemorySTSStore) Store(host string, p STSPolicy) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[host] = p
}

// Delete removes the policy for host.
func (s *MemorySTSStore) Delete(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, host)
}

// stsValue is a parsed sts capability value. Unknown keys are ignored, as
// the specification requires.
type stsValue struct {
	port        int
	hasPort     bool
	duration    time.Duration
	hasDuration bool
}

// maxSTSDuration bounds a duration so that time arithmetic cannot
// overflow: about 68 years.
const maxSTSDuration = 1<<31 - 1

func parseSTS(v string) stsValue {
	var out stsValue
	for _, kv := range strings.Split(v, ",") {
		key, val, _ := strings.Cut(kv, "=")
		switch key {
		case "port":
			if p, err := strconv.Atoi(val); err == nil && p >= 1 && p <= 65535 {
				out.port, out.hasPort = p, true
			}
		case "duration":
			if d, err := strconv.ParseUint(val, 10, 64); err == nil {
				out.duration, out.hasDuration = time.Duration(min(d, maxSTSDuration))*time.Second, true
			}
		}
	}
	return out
}

func stsKey(host string) string { return strings.ToLower(host) }
