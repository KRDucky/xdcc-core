// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/sim"
)

func TestActiveDownload(t *testing.T) {
	content := sim.Seeded(7, 1_000_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike,
		Packs: []sim.Pack{{Number: 1, Name: "file.bin", Content: content}}})
	tr := r.request(1)
	o := r.mustComplete(tr, content)
	if o.Completed.Path != "file.bin" || o.Completed.Size != 1_000_000 || o.Completed.Attempts != 1 {
		t.Fatalf("%+v", o.Completed)
	}
	if l := r.listing(); len(l) != 1 {
		t.Fatalf("left behind: %v", l)
	}
}

func TestStandardScenarios(t *testing.T) {
	small := sim.Seeded(2, 200_000)
	cases := []struct {
		name string
		bc   sim.BotConfig
		file string
	}{
		{"spec 1994", sim.BotConfig{Profile: sim.Spec1994}, "file.bin"},
		{"iroffer", sim.BotConfig{Profile: sim.IrofferLike}, "file.bin"},
		{"quoted name with spaces", sim.BotConfig{Profile: sim.IrofferLike, SpacesInFilenames: true,
			Packs: []sim.Pack{{Number: 1, Name: "a file 2.bin", Content: small}}}, "a file 2.bin"},
		{"numeric-ending name", sim.BotConfig{Profile: sim.IrofferLike,
			Packs: []sim.Pack{{Number: 1, Name: "1234", Content: small}}}, "1234"},
		{"no notice", sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultNoNotice}}}, "file.bin"},
		{"notice after offer", sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultNoticeAfterOffer}}}, "file.bin"},
		{"duplicate offer", sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultDuplicateOffer}}}, "file.bin"},
		{"lowercase tag", sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultLowercaseTag}}}, "file.bin"},
		{"misleading completed notice", sim.BotConfig{Profile: sim.IrofferLike,
			Faults: []sim.Fault{{Kind: sim.FaultMisleadingCompleted, Offset: 1000}}}, "file.bin"},
		{"slow sender", sim.BotConfig{Profile: sim.IrofferLike,
			Faults: []sim.Fault{{Kind: sim.FaultSlow, N: 4096, Delay: time.Millisecond}}}, "file.bin"},
		{"close before final ack", sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultCloseBeforeFinalAck}}}, "file.bin"},
		// The changed re-offer arrives once the attempt is connecting, where
		// §7.2 ignores offers.
		{"changed re-offer while connecting", sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultChangedReOffer}}}, "file.bin"},
		{"rst after last byte", sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultRSTAfterLastByte}}}, "file.bin"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			content := sim.Seeded(1, 300_000)
			if c.bc.Packs != nil {
				content = c.bc.Packs[0].Content
			}
			r := newRig(t, c.bc)
			o := r.mustComplete(r.request(1), content)
			if o.Completed.Path != c.file {
				t.Fatalf("path %q", o.Completed.Path)
			}
		})
	}
}

func TestZeroLength(t *testing.T) {
	empty := sim.Seeded(3, 0)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "empty.bin", Content: empty}}})
	o := r.mustComplete(r.request(1), empty)
	if o.Completed.Size != 0 {
		t.Fatal(o.Completed)
	}
}

func TestPacksInSequence(t *testing.T) {
	a, b, c := sim.Seeded(10, 100_000), sim.Seeded(11, 150_000), sim.Seeded(12, 50_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{
		{Number: 1, Name: "a.bin", Content: a}, {Number: 2, Name: "b.bin", Content: b}, {Number: 3, Name: "c.bin", Content: c}}})
	ta, tb, tc := r.request(1), r.request(2), r.request(3) // the per-bot gate runs them in turn
	r.mustComplete(ta, a)
	r.mustComplete(tb, b)
	r.mustComplete(tc, c)
}

func TestResumeAfterReset(t *testing.T) {
	content := sim.Seeded(20, 2_000_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Packs: []sim.Pack{{Number: 1, Name: "r.bin", Content: content}},
		Faults: []sim.Fault{{Kind: sim.FaultResetAt, Offset: 700_000, Attempt: 1}}},
		func(c *Config) { c.Timeouts.Checkpoint = 10 * time.Millisecond })
	tr := r.request(1)
	o := r.mustComplete(tr, content)
	if o.Completed.Attempts < 2 {
		t.Fatalf("attempts %d", o.Completed.Attempts)
	}
}

func TestFailures(t *testing.T) {
	cases := []struct {
		name string
		bc   sim.BotConfig
		kind ErrorKind
		cfg  func(*Config)
	}{
		{"invalid pack", sim.BotConfig{Profile: sim.IrofferLike}, KindInvalidPack, nil},
		{"extra bytes", sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultExtraBytes, N: 10}}}, KindOverrun, nil},
		{"refused connection", sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultRefuse}}}, KindConnectFailed, nil},
		{"stall", sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultStallAt, Offset: 1000}}}, KindStalled,
			func(c *Config) { c.Timeouts.Stall = 300 * time.Millisecond }},
		{"early close", sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultCloseAt, Offset: 5000}}}, KindEarlyEOF, nil},
		{"size limit", sim.BotConfig{Profile: sim.IrofferLike}, KindPolicyRefused,
			func(c *Config) { c.Security.MaxFileSize = 1000 }},
		{"default net policy refuses loopback", sim.BotConfig{Profile: sim.IrofferLike}, KindPolicyRefused,
			func(c *Config) { c.Security.Net = nil }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			opts := []rigOpt{func(cf *Config) { cf.NoRetry = true }}
			if c.cfg != nil {
				opts = append(opts, c.cfg)
			}
			r := newRig(t, c.bc, opts...)
			pack := uint32(1)
			if c.kind == KindInvalidPack {
				pack = 9
			}
			o := wait(t, r.request(pack), 30*time.Second)
			if o.Kind != TerminalFailed || o.Failure.Kind != c.kind {
				t.Fatalf("got %v %v", o.Kind, o.Err())
			}
			for _, n := range r.listing() {
				if n == "file.bin" {
					t.Fatal("a failed transfer published")
				}
			}
		})
	}
}

func TestHashMismatchNeverPublishes(t *testing.T) {
	content := sim.Seeded(1, 300_000)
	r := newRig(t, sim.BotConfig{Profile: sim.IrofferLike, Faults: []sim.Fault{{Kind: sim.FaultCorruptAt, Offset: 1234}}},
		func(c *Config) { c.NoRetry = true })
	o := wait(t, r.request(1, func(p PackRequest) PackRequest { return p.WithExpectedSHA256(content.SHA256()) }), 30*time.Second)
	if o.Kind != TerminalFailed || o.Failure.Kind != KindHashMismatch {
		t.Fatalf("%v %v", o.Kind, o.Err())
	}
	ok := wait(t, newRig(t, sim.BotConfig{Profile: sim.IrofferLike}).request(1,
		func(p PackRequest) PackRequest { return p.WithExpectedSHA256(content.SHA256()) }), 30*time.Second)
	if ok.Kind != TerminalCompleted || ok.Completed.Integrity != IntegritySha256HostSupplied {
		t.Fatalf("%+v %v", ok, ok.Err())
	}
}
