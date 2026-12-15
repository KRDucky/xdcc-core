// SPDX-License-Identifier: GPL-3.0-or-later

// Package sim is the test harness of DEVELOPMENT_PLAN.md §3.3: a fake IRC
// server and scriptable XDCC bots that serve seeded content over real TCP,
// with fault injection.
//
// Independence rule: nothing here imports the library's packages (proto,
// policy, machine, or the engine). The sim writes and parses its own bytes,
// so a misreading shared by the library and the harness cannot pass both
// sides. TestIndependence enforces this.
//
// Every simulated behaviour cites its source in docs/PROTOCOL_SPEC.md, as
// [S…], [V…] or [I…] references in comments and in Fault.Source.
//
// Determinism: a bot draws every choice from its seed, and its trace records
// events in the order its single actor goroutine handles them. With a client
// that acts in a fixed order, the same seed gives the same trace.
package sim
