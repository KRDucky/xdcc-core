// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"cmp"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Record is the evidence record of one run (DEVELOPMENT_PLAN.md §5,
// "Evidence record"), one JSON line in the results file.
type Record struct {
	Date          string // UTC, RFC 3339
	LibraryCommit string // the commit the receiver was built from
	LibraryDirty  bool   // the build had uncommitted changes, untracked files included (vcs.modified)
	Sender        string // "iroffer-dinoex", or the contract sender's name
	SenderVersion string // the exact version string
	SenderImage   string // the image ID it ran from
	Network       string // always "tier1-docker"
	Cell          string
	Run           int
	Mode          string // active or passive
	IP            string // ipv4 or ipv6
	File          string // the requested file; the queue cell lists both
	Size          uint64 // bytes
	AckPolicy     string // the library's ACK policy
	AckWidthSeen  string // the width of the final ACK in the capture, per connection
	Resume        string // "no", or "yes@<position>" where the second attempt resumed
	InterruptedAt uint64 // the partial's length when the first attempt was cancelled
	Style         string // request form
	SenderConfig  string // the iroffer options the cell set
	Outcome       string // the library's outcome, per transfer
	ErrorKind     string `json:",omitempty"`
	Expected      string
	AsExpected    bool
	HashMatch     bool // every completed transfer's file has the source's SHA-256
	DurationMS    int64
	MBps          float64 `json:",omitempty"` // MB/s from the connection to the outcome
	Queued        string  `json:",omitempty"` // "position N" when a transfer was queued
	Attempts      string  `json:",omitempty"` // the library's attempts, per transfer
	SenderClose   string  // first FIN, and RST, per DCC connection, from the capture
	SenderLog     string  `json:",omitempty"` // the sender's outcome lines for this run
	Offers        string  `json:",omitempty"` // the DCC SEND lines received, \x01 as ^A
	Accepts       string  `json:",omitempty"` // the DCC ACCEPT lines received
	Notices       string  `json:",omitempty"` // the sender's notices, " | " separated
	Events        string  // the library's event kinds, in order
	Notes         string  `json:",omitempty"`
	Evidence      string  // the run's directory under the evidence root
}

// appendRecord appends r to the JSONL file and to the CSV file beside it,
// writing the CSV header if the file is new.
func appendRecord(jsonlPath string, r Record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(jsonlPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	csvPath := strings.TrimSuffix(jsonlPath, ".jsonl") + ".csv"
	_, statErr := os.Stat(csvPath)
	cf, err := os.OpenFile(csvPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	w := csv.NewWriter(cf)
	if os.IsNotExist(statErr) {
		w.Write(csvColumns)
	}
	w.Write(csvRow(r))
	w.Flush()
	if err := w.Error(); err != nil {
		cf.Close()
		return err
	}
	return cf.Close()
}

// pathRoot is a host directory and the placeholder that replaces it in a
// record.
type pathRoot struct{ dir, name string }

// redactPaths replaces every occurrence of each root directory in s with
// its placeholder, so that a record committed to the repository does not
// carry the operator's absolute paths (user name, mount layout). Error
// text from the harness (a download directory that cannot be cleared, a
// missing result.json, a docker argv with its -v mounts) names them. The
// longest root is replaced first, so a root inside another keeps its own
// placeholder. Empty and relative roots, and the file system root, are
// skipped.
func redactPaths(s string, roots []pathRoot) string {
	rs := slices.Clone(roots)
	slices.SortStableFunc(rs, func(a, b pathRoot) int { return cmp.Compare(len(b.dir), len(a.dir)) })
	for _, r := range rs {
		dir := filepath.Clean(r.dir)
		if r.dir == "" || !filepath.IsAbs(dir) || dir == string(filepath.Separator) {
			continue
		}
		s = strings.ReplaceAll(s, dir, r.name)
	}
	return s
}

// csvColumns are the CSV columns: the record's fields without the long
// text ones, which stay in the JSONL.
var csvColumns = []string{"Date", "LibraryCommit", "Sender", "SenderVersion", "Network", "Cell", "Run",
	"Mode", "IP", "Size", "AckPolicy", "AckWidthSeen", "Resume", "Style", "SenderConfig", "Outcome",
	"ErrorKind", "Expected", "AsExpected", "HashMatch", "DurationMS", "MBps", "Queued", "Attempts", "SenderClose"}

func csvRow(r Record) []string {
	u := func(v uint64) string { return strconv.FormatUint(v, 10) }
	return []string{r.Date, r.LibraryCommit, r.Sender, r.SenderVersion, r.Network, r.Cell, strconv.Itoa(r.Run),
		r.Mode, r.IP, u(r.Size), r.AckPolicy, r.AckWidthSeen, r.Resume, r.Style, r.SenderConfig, r.Outcome,
		r.ErrorKind, r.Expected, strconv.FormatBool(r.AsExpected), strconv.FormatBool(r.HashMatch),
		strconv.FormatInt(r.DurationMS, 10), strconv.FormatFloat(r.MBps, 'f', 1, 64), r.Queued, r.Attempts, r.SenderClose}
}
