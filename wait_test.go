// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"testing"
	"time"
)

// waitUntil polls cond until it holds, and fails the test with what() if
// it does not within timeout. Tests synchronise on observable conditions
// this way, never on fixed sleeps: a sleep long enough for a slow runner
// slows every run, and one short enough for a fast run fails a slow one.
//
// A test that asserts something never happens waits for a positive
// condition that shows the system is past the point where it would have
// happened, then checks.
func waitUntil(t testing.TB, timeout time.Duration, cond func() bool, what func() string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("not within %v: %s", timeout, what())
		}
		time.Sleep(2 * time.Millisecond)
	}
}
