// SPDX-License-Identifier: GPL-3.0-or-later

// Command interop is the M11 Tier 1 interoperability harness
// (docs/DEVELOPMENT_PLAN.md §5). It runs a real sender, iroffer-dinoex or a
// client in a container that follows the sender contract
// (docs/research/m11/README.md), against the finished library on a private
// Docker network with a local ircd, and writes one evidence record per run.
// It is not part of the library, needs Docker, and never runs in CI.
//
//	interop run      [flags]            drive a matrix on the host
//	interop receive  -spec FILE         the receiver, inside its container
//	interop refsender                   the reference sender, inside its container
//	interop cells    [-sender NAME]     list the cells of a matrix
//
// "run" builds nothing but the images it needs, creates one internal
// network per cell (IPv4 and IPv6), starts the ircd and the sender, and for
// each run starts a receiver container that executes this same binary with
// "receive". The receiver drives the library through link/ircclient, the
// built-in IRC client, and captures its own traffic with tcpdump. The binary
// must be built with CGO_ENABLED=0, because it is mounted into a Debian
// container.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var code int
	switch os.Args[1] {
	case "run":
		code = runDriver(os.Args[2:])
	case "receive":
		code = runReceiver(os.Args[2:])
	case "refsender":
		code = runRefSender(os.Args[2:])
	case "cells":
		code = runCells(os.Args[2:])
	default:
		usage()
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  interop run [-sender iroffer|ref|<client>] [-cells a,b] [-runs N] -data DIR -evidence DIR
             [-results FILE] [-iroffer 3.34|3.35-dev] [-big-runs N] [-senders DIR]
             [-keep-data] [-keep-downloads]
  interop receive [-spec FILE]
  interop refsender
  interop cells [-sender NAME]`)
	os.Exit(2)
}
