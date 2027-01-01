// SPDX-License-Identifier: GPL-3.0-or-later

package downloads

import (
	"encoding/json"
	"log/slog"
	"time"

	"github.com/KRDucky/xdcc-core/internal/database"
	"github.com/KRDucky/xdcc-core/link/ircclient"
)

// stsStore keeps the networks' demands for TLS in the database, so that a
// restart doesn't open a way back to plaintext.
type stsStore struct {
	db  *database.Store
	log *slog.Logger
}

func stsName(host string) string { return "sts:" + host }

// Load returns the policy for host. One that can't be read still demands TLS,
// on the usual port; the server then replaces it.
func (s *stsStore) Load(host string) (p ircclient.STSPolicy, ok bool) {
	raw, err := s.db.Value(stsName(host))
	if err == nil && raw == "" {
		return p, false
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &p)
	}
	if err != nil {
		s.log.Error("can't read a network's TLS policy", "host", host, "error", err)
		p = ircclient.STSPolicy{Port: 6697, Duration: time.Hour, Expires: time.Now().Add(time.Hour)}
	}
	return p, true
}

// Store replaces the policy for host.
func (s *stsStore) Store(host string, p ircclient.STSPolicy) {
	b, err := json.Marshal(p)
	if err == nil {
		err = s.db.SetValue(stsName(host), string(b))
	}
	if err != nil {
		s.log.Error("can't save a network's TLS policy", "host", host, "error", err)
	}
}

// Delete removes the policy for host.
func (s *stsStore) Delete(host string) {
	if err := s.db.DeleteValue(stsName(host)); err != nil {
		s.log.Error("can't remove a network's TLS policy", "host", host, "error", err)
	}
}
