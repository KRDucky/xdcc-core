// SPDX-License-Identifier: GPL-3.0-or-later

//go:build race

package xdcc

// raceEnabled: the race detector's shadow memory multiplies a process's
// RSS, so memory bounds are not measured under it.
const raceEnabled = true
