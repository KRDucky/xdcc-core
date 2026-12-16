// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
	"github.com/KRDucky/xdcc-core/internal/store"
	"github.com/KRDucky/xdcc-core/link"
)

// Once stop is signalled, the run loop takes no job, even one that was due
// when it last checked stop: shutdown may already have taken the records,
// and a probe started then would hold its record past Shutdown (§6 step 6).
func TestReconcilerNoJobAfterStop(t *testing.T) {
	r := newReconciler(&Client{})
	r.recs = []*record{{due: time.Now().Add(-time.Second)}}
	r.queue, r.inQ = []string{"a"}, map[string]bool{"a": true}
	close(r.stop)
	if _, ok := r.nextJob(); ok {
		t.Fatal("a job was taken after stop")
	}
	r.mu.Lock()
	stopping := r.stopping
	r.stopping = true // as shutdown sets it after the deadline
	r.mu.Unlock()
	if _, ok := r.nextJob(); ok || stopping {
		t.Fatal("a job was taken while stopping")
	}
}

// A recovery job's update replaces the report's entries; it never rewrites
// the array a caller of RecoveryReport holds, which it reads without the
// client's lock.
func TestRecoveryReportNotRewritten(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike})
	r.c.mu.Lock()
	r.c.recovery.Entries = []store.RecoveryEntry{{Name: "a", Row: store.RowUnknown}, {Name: "b", Row: store.RowUnknown}}
	r.c.mu.Unlock()
	held := r.c.RecoveryReport()
	held.Entries[1].FinalName = "mine" // a caller's own edit stays its own
	r.c.recon.recover("a")             // nothing on disk: settled, so "a" is dropped
	if len(held.Entries) != 2 || held.Entries[0].ID != "a" || held.Entries[1].ID != "b" {
		t.Fatalf("the held report changed: %+v", held.Entries)
	}
	now := r.c.RecoveryReport().Entries
	if len(now) != 1 || now[0].ID != "b" || now[0].FinalName != "" {
		t.Fatalf("report after recovery: %+v", now)
	}
}

// NewClient honours a context that has already ended, before it opens
// anything: the link stays unclaimed for another client.
func TestNewClientCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	irc, _ := link.New(link.Config{})
	if c, err := NewClient(ctx, Config{Link: irc, DownloadDir: testDir(t)}); !errors.Is(err, context.Canceled) || c != nil {
		t.Fatalf("NewClient with a cancelled context: %v %v", c, err)
	}
	if !libraryEnd(irc).Claim() {
		t.Fatal("the link was claimed")
	}
}

// NewClient refuses a link that link.New did not make.
func TestNewClientZeroLink(t *testing.T) {
	for _, l := range []*link.Link{nil, {}} {
		if c, err := NewClient(context.Background(), Config{Link: l, DownloadDir: testDir(t)}); err == nil || c != nil {
			t.Fatalf("NewClient with link %v: %v %v", l, c, err)
		}
	}
}

// Partials honours a context that has already ended, before scanning.
func TestPartialsCancelled(t *testing.T) {
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if ps, err := r.c.Partials(ctx); !errors.Is(err, context.Canceled) || ps != nil {
		t.Fatalf("Partials with a cancelled context: %v %v", ps, err)
	}
	if _, err := r.c.Partials(context.Background()); err != nil {
		t.Fatal(err)
	}
}
