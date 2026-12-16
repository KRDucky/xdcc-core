// SPDX-License-Identifier: GPL-3.0-or-later

// Command l3replay is the workload and the checker of durability level L3
// (docs/DEVELOPMENT_PLAN.md, acceptance A23): power-loss replay with
// dm-log-writes. run-l3.sh drives it inside a disposable privileged VM; see
// README.md. It is not part of the library and never runs in CI.
//
//	l3replay workload -dir MOUNT [-dm NAME]
//	l3replay verify   -dir MOUNT [-marks a,b,...] [-point N]
//
// workload runs the store on MOUNT and, with -dm, writes a dm-log-writes
// mark after each step whose effect the checker may rely on. It prints each
// mark as "MARK <label>" and exits without finishing its last transfer.
//
// verify runs on a replica replayed to one log entry. -marks lists the marks
// at or before that entry. It prints one JSON report and exits 0 when every
// invariant holds, 1 when one is broken, and 2 when it cannot run.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "workload":
		os.Exit(runWorkload(os.Args[2:]))
	case "verify":
		os.Exit(runVerify(os.Args[2:]))
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: l3replay workload -dir MOUNT [-dm NAME]\n       l3replay verify -dir MOUNT [-marks a,b,...] [-point N]")
	os.Exit(2)
}

func runWorkload(args []string) int {
	fs := flag.NewFlagSet("workload", flag.ExitOnError)
	dir := fs.String("dir", "", "mounted directory to run the store on")
	dm := fs.String("dm", "", "dm-log-writes device name to mark; empty for no marks")
	fs.Parse(args)
	if *dir == "" {
		usage()
	}
	mark := func(label string) error {
		if *dm != "" {
			out, err := exec.Command("dmsetup", "message", *dm, "0", "mark", label).CombinedOutput()
			if err != nil {
				return fmt.Errorf("mark %s: %v: %s", label, err, out)
			}
		}
		fmt.Println("MARK", label)
		return nil
	}
	// The stop function is not called: the process exits with c.bin's
	// worker still open, as a crash would leave it.
	if _, err := workload(*dir, mark); err != nil {
		fmt.Fprintln(os.Stderr, "workload:", err)
		return 1
	}
	return 0
}

func runVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	dir := fs.String("dir", "", "mounted replica")
	marks := fs.String("marks", "", "comma-separated marks at or before the point")
	point := fs.Int64("point", -1, "log entry the replica was replayed to, for the report")
	timeout := fs.Duration("timeout", 2*time.Minute, "give up, exit 2, after this long")
	fs.Parse(args)
	if *dir == "" {
		usage()
	}
	// A store call that blocks would stall the whole replay: report it.
	time.AfterFunc(*timeout, func() {
		fmt.Fprintln(os.Stderr, "verify: timed out")
		os.Exit(2)
	})
	passed := map[string]bool{}
	for m := range strings.SplitSeq(*marks, ",") {
		if m != "" {
			passed[m] = true
		}
	}
	r := verify(*dir, passed)
	r.Point = *point
	out, err := json.Marshal(r)
	if err != nil {
		fmt.Fprintln(os.Stderr, "verify:", err)
		return 2
	}
	fmt.Println(string(out))
	if !r.OK {
		return 1
	}
	return 0
}
