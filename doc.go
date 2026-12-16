// SPDX-License-Identifier: GPL-3.0-or-later

// Package xdcc downloads files from XDCC bots: a Client requests packs over
// an IRC link (package link), receives them over DCC, and publishes each
// file in the download directory only after it is complete, checked and
// durable (ARCHITECTURE.md §8).
//
// Everything the library starts runs in its own goroutines, recovers panics,
// and never waits on the host: event streams are optional, and Wait alone is
// enough. The API is a draft until M10 (ARCHITECTURE.md §8.1).
package xdcc
