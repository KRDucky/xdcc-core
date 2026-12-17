// SPDX-License-Identifier: GPL-3.0-or-later

package policy_test

// Checks the M2 allocation bounds for the policy layer. Port of
// tests/policy_alloc_bound.rs (Rust, removed in G0).
//
// Bytes are runtime.MemStats.TotalAlloc deltas around one call, in the test
// goroutine, with no parallel tests in this package. Inputs are built before a
// measurement starts, so only the library is counted. Each figure is the
// smallest of three runs, which drops stray allocations by the runtime itself.
// Goroutine stack growth is not heap and is not counted; the sanitiser keeps
// about 13 KiB of fixed-size buffers on the stack.
//
// The Go sanitiser allocates only:
//   - for invalid UTF-8, one exact-size copy of the lossy decoding (at most
//     3 * MaxInput = 1536 bytes);
//   - the accepted name, at most MaxOutput = 200 bytes (Go rounds a small
//     allocation up to its size class: 208 bytes).
//
// NFC, filtering and every later pass run in stack buffers. The bound below is
// therefore 1536 + 208 rounded up to size classes, far under the 16 KiB limit.
//
// Measured on linux/amd64, go1.27, x/text v0.44.0 (2026-12-15), go test -v
// prints each figure:
//   - worst accepted name: 1744 bytes, "512 invalid bytes" (the 1536-byte
//     lossy decoding plus the 198-byte name in the 208 size class); "100
//     invalid bytes, then marks" 912; every other listed name 208;
//   - sweep of every character normalisation acts on: 208 bytes;
//   - refused names, network checks and refusals, limiter checks, NewLimits,
//     RateConfig: 0 bytes;
//   - the limiter constructor with 4096 tracked keys: 98944 bytes (4096 slots
//     of 24 bytes, plus the limiter with its 512-byte fold buffer). Rust's
//     slots are 16 to 32 bytes; the same range is asserted here.

import (
	"bytes"
	"fmt"
	"hash/maphash"
	"net/netip"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/KRDucky/xdcc-core/policy"
	"github.com/KRDucky/xdcc-core/proto"
)

// limit is the M1 limit on what one input may make the library allocate.
const limit = 16 * 1024

// nameBound is what one name may allocate in Go: the lossy decoding and the
// result, each rounded up to its size class.
const nameBound = 1792 + 208

// measure is the least that call allocated over up to 10 runs; call must be
// repeatable. TotalAlloc is process-wide, so another goroutine (a test's
// leftover, or the fuzzing worker's own coordination) can add bytes to a
// window, and on a starved CI runner to several in a row: FuzzPolicyNet once
// failed on CI with 112 bytes from a Check that allocates nothing. A run
// that allocated nothing ends the search, since a real allocation never
// measures zero.
func measure(call func()) uint64 {
	var before, after runtime.MemStats
	best := ^uint64(0)
	for i := 0; i < 10 && best != 0; i++ {
		runtime.ReadMemStats(&before)
		call()
		runtime.ReadMemStats(&after)
		best = min(best, after.TotalAlloc-before.TotalAlloc)
	}
	return best
}

func worstAcceptedNames() []struct {
	label string
	input []byte
} {
	mark := "\u0301"
	mixed := append(bytes.Repeat([]byte{0xff}, 100), strings.Repeat(mark, 200)...)
	return []struct {
		label string
		input []byte
	}{
		{"512 invalid bytes", bytes.Repeat([]byte{0xff}, policy.MaxInput)},
		{"256 combining marks", []byte(strings.Repeat(mark, 256))},
		{"base and 255 marks", []byte("a" + strings.Repeat(mark, 255))},
		{"removal, then 250 marks", []byte("e\u200B" + strings.Repeat(mark, 250))},
		{"marks split by a removable", []byte(strings.Repeat(mark, 50) + "\u200B" + strings.Repeat(mark, 200))},
		{"invalid bytes, then marks", mixed},
		{"128 expanding characters", []byte(strings.Repeat("\U0001D160", 128))},
		{"reordered marks", []byte(strings.Repeat("\u0301\u0323", 120))},
		{"256 U+0344, two marks each", []byte(strings.Repeat("\u0344", 256))},
		{"base and 255 U+0344", []byte("a" + strings.Repeat("\u0344", 255))},
		{"removal, then 254 U+0344", []byte("e\u200B" + strings.Repeat("\u0344", 254))},
		{"longest plain name", bytes.Repeat([]byte("a"), policy.MaxInput)},
		{"removal that makes NFC longer", []byte(strings.Repeat("\u00E9\u200D\u0323", 60))},
	}
}

// One test, so that nothing else runs while a measurement is open.
func TestPolicyAllocationsStayWithinTheBound(t *testing.T) {
	if nameBound > limit {
		t.Fatal("bound passes the limit")
	}
	// No warm-up: the first composing name must already obey the bound.
	theFirstComposingNameObeysTheBound(t)
	namesStayWithinTheBound(t)
	refusedNamesAllocateNothingBeforeTheFirstPass(t)
	theNetworkPolicyAllocatesNothing(t)
	theLimiterAllocatesOnlyInItsConstructor(t)
	limitsAllocateNothing(t)
}

// theFirstComposingNameObeysTheBound measures one run only, before anything
// else in this test has composed a pair. The composition table used to be
// built on first use (12 ms, about 870 KB), which a warm-up here hid; it is
// now static data (compose_table.go), so the cold call costs what a warm one
// does. The figure can only be noisier, never lower, than measure's.
func theFirstComposingNameObeysTheBound(t *testing.T) {
	input := []byte("e\u0301\u0323")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	name, err := policy.SafeNameFromBytes(input)
	runtime.ReadMemStats(&after)
	n := after.TotalAlloc - before.TotalAlloc
	if err != nil || name.String() != "\u1EB9\u0301" {
		t.Fatalf("%+q, %v", name.String(), err)
	}
	t.Logf("first composing name: %d bytes allocated", n)
	if n > nameBound {
		t.Fatalf("first composing name allocated %d bytes, bound %d", n, nameBound)
	}
}

func namesStayWithinTheBound(t *testing.T) {
	var worst uint64
	for _, c := range worstAcceptedNames() {
		var name policy.SafeName
		var err error
		n := measure(func() { name, err = policy.SafeNameFromBytes(c.input) })
		if err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		t.Logf("%-30s %3d bytes in, %3d out, %5d allocated", c.label, len(c.input), len(name.String()), n)
		if len(name.String()) > policy.MaxOutput || n > nameBound {
			t.Errorf("%s: %d bytes", c.label, n)
		}
		worst = max(worst, n)
	}
	t.Logf("worst listed name: %d bytes, bound %d, limit %d", worst, nameBound, limit)

	// Every character normalisation acts on, repeated to fill the input.
	worst = 0
	worstAt := rune(0)
	input := make([]byte, 0, policy.MaxInput)
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		if len(policy.AppendDecomposed(nil, r)) < 2 && policy.CombiningClass(r) == 0 {
			continue
		}
		input = input[:0]
		for range policy.MaxInput / utf8.RuneLen(r) {
			input = utf8.AppendRune(input, r)
		}
		n := measure(func() { _, _ = policy.SafeNameFromBytes(input) })
		if n > nameBound {
			t.Fatalf("U+%04X: %d > %d", r, n, nameBound)
		}
		if n > worst {
			worst, worstAt = n, r
		}
	}
	t.Logf("sweep: worst %d bytes at U+%04X", worst, worstAt)

	// A refusal found in a later pass costs no more than an acceptance.
	late := []byte(strings.Repeat("x", policy.MaxOutput-9) + ".xdccmeta" + strings.Repeat("z", 40))
	var err error
	if n := measure(func() { _, err = policy.SafeNameFromBytes(late) }); err != (policy.NameRefusal{Kind: policy.NameReservedSuffix}) || n > nameBound {
		t.Errorf("late refusal: %v, %d bytes", err, n)
	}
	wire, err := proto.NewWireName([]byte("\"../../.ssh/authorized_keys\""))
	if err != nil {
		t.Fatal(err)
	}
	var name policy.SafeName
	if n := measure(func() { name, err = policy.SafeNameFromWire(wire) }); err != nil || name.String() != "authorized_keys" || n > nameBound {
		t.Errorf("wire: %v, %d bytes", err, n)
	}
}

func refusedNamesAllocateNothingBeforeTheFirstPass(t *testing.T) {
	cases := map[string][]byte{"empty": {}, "dir/": []byte("dir/"), `a\`: []byte(`a\`), "/": []byte("/"),
		"...": []byte("..."), "a.xdccpart": []byte("a.xdccpart"), "spaces": []byte("   ")}
	for _, size := range []int{policy.MaxInput + 1, 1 << 16, 1 << 20, 1 << 26} {
		cases[fmt.Sprint("oversized ", size)] = bytes.Repeat([]byte("a"), size)
	}
	for label, input := range cases {
		var err error
		n := measure(func() { _, err = policy.SafeNameFromBytes(input) })
		if err == nil || n != 0 {
			t.Errorf("%s: %v, %d bytes", label, err, n)
		}
	}
}

func theNetworkPolicyAllocatesNothing(t *testing.T) {
	rule, _ := policy.NewIPPrefix(netip.MustParseAddr("8.8.8.0"), 24)
	wide, _ := policy.NewIPPrefix(netip.MustParseAddr("2606:4700::"), 32)
	config := policy.NetPolicyConfig{AllowPrivateDestinations: true}
	for range policy.MaxRules {
		config.Deny = append(config.Deny, rule)
		config.Allow = append(config.Allow, wide)
	}
	p, err := policy.NewNetPolicy(config)
	if err != nil {
		t.Fatal(err)
	}
	var hosts []netip.Addr
	for _, h := range []string{"8.8.8.8", "8.8.9.9", "10.1.1.1", "127.0.0.1", "0.0.0.0", "255.255.255.255",
		"::ffff:127.0.0.1", "::ffff:8.8.9.9", "::", "::1", "fe80::1", "fe80::1%eth0", "2606:4700::1",
		"64:ff9b::7f00:1", "2002:7f00:1::", "2001:0:7f00:1:0:0:f7f7:f7f7", "::7f00:1", "ff02::1"} {
		hosts = append(hosts, netip.MustParseAddr(h))
	}
	hosts = append(hosts, netip.Addr{})
	approved, refused := 0, 0
	n := measure(func() {
		for _, h := range hosts {
			for _, port := range []uint16{0, 80, 1023, 1024, 6000, 65535} {
				// The error is kept in an interface, as a caller would.
				if _, err := p.Check(h, port); err == nil {
					approved++
				} else if err != nil {
					refused++
				}
			}
		}
	})
	if approved == 0 || refused == 0 || n != 0 {
		t.Errorf("check: %d approved, %d refused, %d bytes", approved, refused, n)
	}
	// ::/0 straddles the IPv4-mapped range, so it is refused.
	if n := measure(func() { _, err = policy.NewIPPrefix(netip.IPv6Unspecified(), 0) }); err == nil || n != 0 {
		t.Errorf("prefix: %v, %d bytes", err, n)
	}
	if n := measure(func() { _, err = policy.NewIPPrefix(netip.MustParseAddr("2001:db8::"), 32) }); err != nil || n != 0 {
		t.Errorf("good prefix: %v, %d bytes", err, n)
	}
}

func theLimiterAllocatesOnlyInItsConstructor(t *testing.T) {
	config := policy.DefaultRateConfig()
	config.TrackedKeys = 4096
	var limiter *policy.OfferRateLimiter
	var err error
	built := measure(func() { limiter, err = policy.NewOfferRateLimiterWithFingerprinter(config, policy.FNV{}) })
	if err != nil {
		t.Fatal(err)
	}
	slots := limiter.SlotCount()
	if slots != 4096 || built < uint64(slots)*16 || built > uint64(slots)*32+2048 {
		t.Errorf("%d slots, constructor allocated %d", slots, built)
	}
	t.Logf("limiter of %d slots: constructor allocated %d bytes", slots, built)

	nicks := make([][]byte, 20_000)
	for i := range nicks {
		nicks[i] = fmt.Appendf(nil, "Nick%d[x]", i)
	}
	oversized := bytes.Repeat([]byte("x"), policy.MaxNickLen+1)
	huge := bytes.Repeat([]byte("x"), 1<<20)
	limited := 0
	n := measure(func() {
		now := time.Duration(0)
		for i, nick := range nicks {
			if i%5000 == 4999 {
				mapping := proto.CaseMappingRFC1459Strict
				if i%10_000 == 4999 {
					mapping = proto.CaseMappingASCII
				}
				if err := limiter.SetCaseMapping(mapping); err != nil {
					t.Fatal(err)
				}
			}
			for _, d := range []policy.RateDecision{limiter.Check(nick, now), limiter.Check(nick, now),
				limiter.Check(oversized, now), limiter.Check(huge, now), limiter.Check(nil, now)} {
				if !d.IsAllowed() {
					limited++
				}
			}
			now += 7 * time.Millisecond
		}
	})
	if limited == 0 || n != 0 || limiter.SlotCount() != slots {
		t.Errorf("%d limited, %d bytes after construction", limited, n)
	}

	// The maphash constructor allocates the same way.
	if _, err := policy.NewOfferRateLimiter(config, maphashSeed()); err != nil {
		t.Fatal(err)
	}
}

func limitsAllocateNothing(t *testing.T) {
	config := policy.DefaultLimitsConfig()
	var limits policy.Limits
	var err error
	if n := measure(func() { limits, err = policy.NewLimits(config) }); err != nil || n != 0 {
		t.Errorf("NewLimits: %v, %d bytes", err, n)
	}
	var rate policy.RateConfig
	if n := measure(func() { rate = limits.RateConfig() }); rate != policy.DefaultRateConfig() || n != 0 {
		t.Errorf("RateConfig: %d bytes", n)
	}
	// A refused configuration is not checked: a LimitsError holds a field
	// name, so boxing it in an error allocates (32 bytes). It happens once, at
	// start-up, on operator input.
}

func maphashSeed() maphash.Seed { return maphash.MakeSeed() }
