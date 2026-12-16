// SPDX-License-Identifier: GPL-3.0-or-later

// Package store keeps partial downloads safe on disk (milestone M5).
//
// A Store holds one directory descriptor. Every later lookup is relative to
// it, through openat2 with RESOLVE_BENEATH, RESOLVE_NO_SYMLINKS and
// RESOLVE_NO_MAGICLINKS (SECURITY.md §6). Each transfer gets a Worker, a
// goroutine that owns the partial, its advisory lock and its sidecar, and
// runs storage jobs strictly in order (ARCHITECTURE.md §6 "Storage worker and
// publication"). Checkpoints follow rule CE and the ordered protocol CP1 to
// CP7 (§7.9); publication follows F0 to F6 without ever replacing a file
// (§7.10); a failed inspection is never evidence about publication (§6
// "Publication probe"); startup recovery implements the §7.10 table.
//
// Durability means "subject to the platform honouring its sync calls".
// Tests here are process-crash tests (level L1) and models (L2). They say
// nothing about power loss.
package store
