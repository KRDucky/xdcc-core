// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
)

const (
	kib = 1 << 10
	mib = 1 << 20
	gib = 1 << 30
)

// DataFile is one generated test file. Content is a seeded ChaCha8 stream,
// so a file is reproducible from its name and seed.
type DataFile struct {
	Name string
	Size int64
	Seed uint64
	Big  bool // generated only for the cells that need it, deleted after
}

var (
	file16M   = DataFile{Name: "m11-16MiB.bin", Size: 16 * mib, Seed: 16}
	file64M   = DataFile{Name: "m11-64MiB.bin", Size: 64 * mib, Seed: 64}
	file64Mq  = DataFile{Name: "m11-queued-64MiB.bin", Size: 64 * mib, Seed: 65}
	file1G    = DataFile{Name: "m11-1GiB.bin", Size: gib, Seed: 1024}
	fileEmpty = DataFile{Name: "m11-empty.bin", Size: 0}
	file5G    = DataFile{Name: "m11-5GiB.bin", Size: 5 * gib, Seed: 5120, Big: true}
	// fileLong has the longest name Linux allows, 255 bytes, for Q8: the
	// RESUME that echoes it must still fit in one line.
	fileLong = DataFile{Name: "m11-long-" + strings.Repeat("n", 255-len("m11-long-")-len(".bin")) + ".bin",
		Size: 32 * mib, Seed: 255}
)

// BotOpts are the iroffer settings a cell changes. Senders under the
// contract ignore them; their mode comes from Cell.Mode.
type BotOpts struct {
	Passive         bool // passive_dcc
	Mirc64          bool // mirc_dcc64
	Slots           int  // slotsmax, default 4
	PerPerson       int  // maxtransfersperperson, default 1; iroffer counts per host
	Restrict        bool // restrictsend
	RestrictTimeout int  // restrictsend_timeout, seconds; 0 leaves the default
	MaxSpeedKB      int  // overallmaxspeed, KB/s; 0 for none
}

// Cell is one matrix cell: one configuration, run several times.
type Cell struct {
	ID    string
	Desc  string
	Files []DataFile // requested in order, at once; more than one is the queue cell
	Mode  string     // "active" or "passive"
	IPv6  bool
	Style string // request form, see styles
	Ack   string // "auto" unless the cell is about ACK width
	// Interrupt cancels the first attempt at this many bytes and requests
	// again, which resumes through the library's normal path.
	Interrupt uint64
	// NoJoin: the receiver joins no channel (restrictsend cells).
	NoJoin bool
	// PartAt: the receiver leaves its channels at this many bytes.
	PartAt uint64
	Bot    BotOpts
	Expect string // the expected library outcome, default "completed"
	// Questions are the COMPATIBILITY.md questions the cell bears on.
	Questions []string
}

// runTimeout is the time a run may take: 300 s, or enough for the cell's
// files at 2 MiB/s (the slowest sender, mIRC under Wine with its default
// 4096-byte packets, moved about 2.8 MiB/s), plus two minutes for the IRC
// side.
func (c Cell) runTimeout() int {
	var total int64
	for _, f := range c.Files {
		total += f.Size
	}
	return max(300, int(total/(2*mib))+120)
}

func (c Cell) big() bool {
	for _, f := range c.Files {
		if f.Big {
			return true
		}
	}
	return false
}

func (c Cell) expect() string {
	if c.Expect == "" {
		return "completed"
	}
	return c.Expect
}

func (c Cell) ipFamily() string {
	if c.IPv6 {
		return "ipv6"
	}
	return "ipv4"
}

// irofferCells is the iroffer-dinoex matrix (DEVELOPMENT_PLAN.md §5, M11).
// Big cells come last, so the 5 GiB file exists only at the end.
var irofferCells = []Cell{
	{ID: "active", Desc: "active DCC, IPv4", Files: []DataFile{file64M}, Mode: "active", Questions: []string{"Q10", "Q13"}},
	{ID: "passive", Desc: "passive DCC (passive_dcc), IPv4", Files: []DataFile{file64M}, Mode: "passive",
		Bot: BotOpts{Passive: true}, Questions: []string{"Q13", "Q18"}},
	{ID: "dcc64-small", Desc: "mirc_dcc64 on, file below 4 GiB", Files: []DataFile{file64M}, Mode: "active",
		Bot: BotOpts{Mirc64: true}, Questions: []string{"Q1"}},
	{ID: "resume-active", Desc: "interrupted at 128 MiB, resumed (active)", Files: []DataFile{file1G}, Mode: "active",
		Interrupt: 128 * mib, Questions: []string{"Q7"}},
	{ID: "resume-passive", Desc: "interrupted at 128 MiB, resumed (passive)", Files: []DataFile{file1G}, Mode: "passive",
		Bot: BotOpts{Passive: true}, Interrupt: 128 * mib, Questions: []string{"Q7", "Q13", "Q18"}},
	{ID: "ipv6-active", Desc: "active DCC over IPv6", Files: []DataFile{file64M}, Mode: "active", IPv6: true},
	{ID: "ipv6-passive", Desc: "passive DCC over IPv6", Files: []DataFile{file64M}, Mode: "passive", IPv6: true,
		Bot: BotOpts{Passive: true}, Questions: []string{"Q13", "Q18"}},
	// Both receiver nicks connect from one address, which iroffer counts
	// as one person: maxtransfersperperson 2 lets the second request reach
	// the slot check, so the queue is for slots, not for the person.
	{ID: "queue", Desc: "slotsmax 1, 8 MB/s: a second nick's request queued, sent after the first",
		Files: []DataFile{file64M, file64Mq}, Mode: "active", Bot: BotOpts{Slots: 1, PerPerson: 2, MaxSpeedKB: 8192}},
	{ID: "form-lower", Desc: `request "xdcc send #n"`, Files: []DataFile{file16M}, Mode: "active", Style: "lower", Questions: []string{"Q5"}},
	{ID: "form-bare", Desc: `request "XDCC SEND n"`, Files: []DataFile{file16M}, Mode: "active", Style: "bare", Questions: []string{"Q5"}},
	{ID: "form-get", Desc: `request "XDCC GET #n"`, Files: []DataFile{file16M}, Mode: "active", Style: "get", Questions: []string{"Q5"}},
	{ID: "form-ctcp", Desc: `request as CTCP "\x01XDCC SEND #n\x01"`, Files: []DataFile{file16M}, Mode: "active", Style: "ctcp", Questions: []string{"Q5"}},
	{ID: "long-name-resume", Desc: "255-byte file name, interrupted and resumed", Files: []DataFile{fileLong}, Mode: "active",
		Interrupt: 4 * mib, Bot: BotOpts{MaxSpeedKB: 16 * 1024}, Questions: []string{"Q8"}},
	{ID: "zero-length", Desc: "a 0-byte file offered for adding", Files: []DataFile{fileEmpty}, Mode: "active",
		Expect: "failed", Questions: []string{"Q17"}},
	{ID: "restrictsend-default", Desc: "default config, receiver in no channel", Files: []DataFile{file16M}, Mode: "active",
		NoJoin: true, Questions: []string{"Q15"}},
	{ID: "restrictsend-on", Desc: "restrictsend, receiver in no channel", Files: []DataFile{file16M}, Mode: "active",
		NoJoin: true, Bot: BotOpts{Restrict: true}, Expect: "failed", Questions: []string{"Q15"}},
	// iroffer checks restrictsend once a minute: at 128 kB/s the 16 MiB
	// transfer lasts 128 s, past the timeout and the next check.
	{ID: "restrictsend-leave", Desc: "restrictsend, timeout 5 s, receiver leaves during the transfer",
		Files: []DataFile{file16M}, Mode: "active", PartAt: mib,
		Bot: BotOpts{Restrict: true, RestrictTimeout: 5, MaxSpeedKB: 128}, Expect: "failed", Questions: []string{"Q15"}},
	{ID: "5gib-dcc64-off", Desc: "5 GiB, default ACK policy (8-byte above 4 GiB)", Files: []DataFile{file5G}, Mode: "active",
		Questions: []string{"Q1", "Q2"}},
	{ID: "5gib-dcc64-on", Desc: "5 GiB, mirc_dcc64 on", Files: []DataFile{file5G}, Mode: "active",
		Bot: BotOpts{Mirc64: true}, Questions: []string{"Q1", "Q2"}},
	{ID: "5gib-resume-past-4gib", Desc: "5 GiB, interrupted past 4.5 GiB, resumed", Files: []DataFile{file5G}, Mode: "active",
		Interrupt: 4*gib + 512*mib, Questions: []string{"Q1", "Q2", "Q7"}},
}

// contractCells is the matrix for a sender under the contract (§5: active,
// passive, resume, 5 GiB), plus IPv6.
var contractCells = []Cell{
	{ID: "active", Desc: "active DCC, IPv4", Files: []DataFile{file64M}, Mode: "active"},
	{ID: "passive", Desc: "passive DCC, IPv4", Files: []DataFile{file64M}, Mode: "passive"},
	{ID: "resume-active", Desc: "interrupted at 128 MiB, re-offered, resumed (active)", Files: []DataFile{file1G},
		Mode: "active", Interrupt: 128 * mib, Questions: []string{"Q7"}},
	{ID: "resume-passive", Desc: "interrupted at 128 MiB, re-offered, resumed (passive)", Files: []DataFile{file1G},
		Mode: "passive", Interrupt: 128 * mib, Questions: []string{"Q7"}},
	{ID: "ipv6-active", Desc: "active DCC over IPv6", Files: []DataFile{file64M}, Mode: "active", IPv6: true},
	{ID: "ipv6-passive", Desc: "passive DCC over IPv6", Files: []DataFile{file64M}, Mode: "passive", IPv6: true},
	{ID: "5gib-active", Desc: "5 GiB, default ACK policy", Files: []DataFile{file5G}, Mode: "active", Questions: []string{"Q1"}},
	{ID: "5gib-active-ack4", Desc: "5 GiB, 4-byte ACKs (AckWidth4)", Files: []DataFile{file5G}, Mode: "active", Ack: "4",
		Questions: []string{"Q1"}},
}

func cellsFor(sender string) []Cell {
	if sender == "iroffer" {
		return irofferCells
	}
	return contractCells
}

// selectCells returns the cells named in list, comma-separated, or all.
func selectCells(all []Cell, list string) ([]Cell, error) {
	if list == "" || list == "all" {
		return all, nil
	}
	var out []Cell
	for _, id := range strings.Split(list, ",") {
		found := false
		for _, c := range all {
			if c.ID == strings.TrimSpace(id) {
				out = append(out, c)
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("no cell %q", id)
		}
	}
	return out, nil
}

func runCells(args []string) int {
	fset := flag.NewFlagSet("cells", flag.ExitOnError)
	sender := fset.String("sender", "iroffer", "iroffer, or a contract sender's name")
	fset.Parse(args)
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "cell\tmode\tip\tsize\texpect\tdescription")
	for _, c := range cellsFor(*sender) {
		var size int64
		for _, f := range c.Files {
			size += f.Size
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n", c.ID, c.Mode, c.ipFamily(), size, c.expect(), c.Desc)
	}
	tw.Flush()
	return 0
}
