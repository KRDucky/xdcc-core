// SPDX-License-Identifier: GPL-3.0-or-later

package policy_test

// Native Go fuzz targets with the invariants and input layouts of
// fuzz/fuzz_targets/policy_{name,net,rate}.rs (Rust, removed in G0). Seeds converted from
// fuzz/seeds/policy_*/ are in testdata/fuzz/<target>/.
//
// Allocation checks use TotalAlloc deltas (see alloc_test.go). The fuzzing
// engine runs its own goroutines in the worker process, so a repeatable call
// is measured three times and the smallest figure kept. The limiter's Check
// changes its state, so three identical limiters run the same operations in
// step, each call is measured once, and the smallest figure is kept. (A single
// measurement under -fuzz saw 784 stray bytes that did not reproduce.)

import (
	"encoding/binary"
	"net/netip"
	"runtime"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/policy"
	"github.com/KRDucky/xdcc-core/proto"
)

func checkBound(t *testing.T, n uint64) {
	t.Helper()
	if n > limit {
		t.Fatalf("library allocated %d bytes for one input", n)
	}
}

func FuzzPolicyName(f *testing.F) {
	_, _ = policy.SafeNameFromBytes([]byte("e\u0301"))
	f.Fuzz(func(t *testing.T, data []byte) {
		var name policy.SafeName
		var err error
		n := measure(func() { name, err = policy.SafeNameFromBytes(data) })
		checkBound(t, n)
		if err == nil {
			if problem := checkPortable(name.String()); problem != "" {
				t.Fatalf("%+q: %s", name.String(), problem)
			}
			if len(data) == 0 || len(data) > policy.MaxInput {
				t.Fatal("accepted an empty or oversized input")
			}
			// Sanitising a result changes nothing.
			var again policy.SafeName
			var err2 error
			checkBound(t, measure(func() { again, err2 = policy.SafeNameFromBytes(name.Bytes()) }))
			if err2 != nil || again != name {
				t.Fatalf("not stable: %v", err2)
			}
		} else {
			kind := err.(policy.NameRefusal).Kind
			if len(data) == 0 && kind != policy.NameEmpty {
				t.Fatal(kind)
			}
			if len(data) > policy.MaxInput && kind != policy.NameTooLong {
				t.Fatal(kind)
			}
			if (len(data) == 0 || len(data) > policy.MaxInput) && n != 0 {
				t.Fatalf("an oversized or empty name allocated %d bytes", n)
			}
		}

		// The same bytes as an offer's filename field, quoted or not.
		if wire, err := proto.NewWireName(data); err == nil {
			var viewed policy.SafeName
			var viewErr error
			checkBound(t, measure(func() { viewed, viewErr = policy.SafeNameFromWire(wire) }))
			direct, directErr := policy.SafeNameFromBytes(wire.Name())
			if viewed != direct || viewErr != directErr {
				t.Fatalf("wire %v %v, direct %v %v", viewed, viewErr, direct, directErr)
			}
			if viewErr == nil {
				if problem := checkPortable(viewed.String()); problem != "" {
					t.Fatalf("%+q: %s", viewed.String(), problem)
				}
			}
		}
	})
}

const (
	netHeader      = 19
	netRule        = 18
	maxFuzzNetRule = 8
)

// fuzzRule reads a kind-and-length byte, a length byte and 16 address bytes.
func fuzzRule(b []byte) (deny bool, p policy.IPPrefix, ok bool) {
	kind, length := b[0], b[1]
	var a [16]byte
	copy(a[:], b[2:18])
	var err error
	if kind&1 != 0 {
		length %= 129
		p, err = policy.NewIPPrefix(netip.PrefixFrom(netip.AddrFrom16(a), int(length)).Masked().Addr(), length)
	} else {
		length %= 33
		v4 := netip.AddrFrom4([4]byte(a[:4]))
		p, err = policy.NewIPPrefix(netip.PrefixFrom(v4, int(length)).Masked().Addr(), length)
	}
	return kind&2 != 0, p, err == nil
}

// embeddedV4 lists the IPv4 addresses a transition address embeds, found
// without the library.
func embeddedV4(a netip.Addr) []netip.Addr {
	b := a.As16()
	hi, lo := binary.BigEndian.Uint64(b[:8]), binary.BigEndian.Uint64(b[8:])
	low := uint32(lo)
	v4 := func(n uint32) netip.Addr {
		return netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)})
	}
	switch {
	case hi == 0x0064_ff9b_0000_0000 && lo>>32 == 0: // 64:ff9b::/96
		return []netip.Addr{v4(low)}
	case hi>>48 == 0x2002: // 2002::/16, bits 16 to 47
		return []netip.Addr{v4(uint32(hi >> 16))}
	case hi == 0 && lo>>32 == 0 && low > 1: // ::/96, other than :: and ::1
		return []netip.Addr{v4(low)}
	case hi == 0 && lo>>32 == 0xffff_0000: // ::ffff:0:0:0/96
		return []netip.Addr{v4(low)}
	case hi>>32 == 0x2001_0000: // Teredo: server in bits 32 to 63, client inverted
		return []netip.Addr{v4(uint32(hi)), v4(^low)}
	}
	return nil
}

func FuzzPolicyNet(f *testing.F) {
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < netHeader {
			return
		}
		head, rules := data[:netHeader], data[netHeader:]
		flags := head[0]
		port := binary.BigEndian.Uint16(head[1:3])
		var addr netip.Addr
		if flags&1 != 0 {
			addr = netip.AddrFrom16([16]byte(head[3:19]))
		} else {
			addr = netip.AddrFrom4([4]byte(head[3:7]))
		}
		config := policy.NetPolicyConfig{AllowPrivateDestinations: flags&2 != 0, AllowLowPorts: flags&4 != 0}
		var denied []policy.IPPrefix
		for i := 0; i+netRule <= len(rules) && i/netRule < maxFuzzNetRule; i += netRule {
			if deny, p, ok := fuzzRule(rules[i : i+netRule]); ok {
				if deny {
					denied = append(denied, p)
					config.Deny = append(config.Deny, p)
				} else {
					config.Allow = append(config.Allow, p)
				}
			}
		}
		p, err := policy.NewNetPolicy(config)
		if err != nil {
			return
		}

		var approved policy.ApprovedAddr
		var refusal error
		n := measure(func() { approved, refusal = p.Check(addr, port) })
		checkBound(t, n)
		if n != 0 {
			t.Fatalf("check allocated %d bytes", n)
		}
		canonical := addr.Unmap()
		if refusal == nil {
			if approved.Addr() != canonical || approved.Port() != port || port == 0 || approved.AddrPort().Port() != port {
				t.Fatalf("approved %v for %v port %d", approved, canonical, port)
			}
		}
		if port == 0 && refusal != policy.NewNetRefusal(policy.RefusedPortZero, 0, false) {
			t.Fatalf("port zero: %v", refusal)
		}

		// An IPv4 address and its mapped form get the same answer.
		if canonical.Is4() {
			mappedApproved, mappedRefusal := p.Check(netip.AddrFrom16(canonical.As16()), port)
			if mappedApproved != approved || mappedRefusal != refusal {
				t.Fatalf("%v: %v vs mapped %v", canonical, refusal, mappedRefusal)
			}
			if first := canonical.As4()[0]; first == 0 || first >= 224 {
				k := refusal.(policy.NetRefusal).Kind()
				if k != policy.RefusedPortZero && k != policy.RefusedLowPort && k != policy.RefusedAlways {
					t.Fatalf("%v: %v", canonical, refusal)
				}
			}
		}

		// A deny rule always wins, whatever else the address is.
		for _, d := range denied {
			if netip.PrefixFrom(d.Addr(), int(d.Len())).Contains(canonical) && refusal == nil {
				t.Fatalf("%v approved inside deny rule %v", canonical, d)
			}
		}

		// Decoding only adds refusals: an approved transition address has an
		// approved embedded address under the same policy.
		if refusal == nil && canonical.Is6() {
			for _, inner := range embeddedV4(canonical) {
				if _, err := p.Check(inner, port); err != nil {
					t.Fatalf("%v approved but %v is refused: %v", canonical, inner, err)
				}
			}
		}
	})
}

func FuzzPolicyRate(f *testing.F) {
	mappings := []proto.CaseMapping{proto.CaseMappingASCII, proto.CaseMappingRFC1459, proto.CaseMappingRFC1459Strict}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 3 {
			return
		}
		config := policy.RateConfig{
			Burst:       int(data[0]%8) + 1,
			Window:      time.Duration(data[1]%120+1) * time.Second,
			TrackedKeys: int(data[2]%64) + 1,
		}
		var limiters [3]*policy.OfferRateLimiter
		for i := range limiters {
			l, err := policy.NewOfferRateLimiterWithFingerprinter(config, policy.FNV{})
			if err != nil {
				return
			}
			limiters[i] = l
		}
		limiter := limiters[0]
		slots := limiter.SlotCount()
		windowMS := uint64(config.Window / time.Millisecond)
		ceiling := 2*config.Burst - 1

		type offer struct {
			nick string
			at   uint64
		}
		var allowed []offer
		var clock, high uint64
		var before, after runtime.MemStats
		rest := data[3:]
		for len(rest) > 0 {
			control := rest[0]
			tail := rest[1:]
			length := int(control & 31)
			oversized := length == 31
			take := 0
			if !oversized {
				take = min(length, len(tail))
			}
			nickBytes, after2 := tail[:take], tail[take:]
			if len(after2) < 2 {
				break
			}
			stepHigh, stepLow := after2[0], after2[1]
			rest = after2[2:]

			nick := nickBytes
			if oversized {
				nick = make([]byte, policy.MaxNickLen+1)
				for i := range nick {
					nick[i] = stepHigh
				}
			}
			step := uint64(stepHigh)<<8 | uint64(stepLow)
			if control&32 != 0 {
				step *= 1000
			}
			if control&64 != 0 {
				clock -= min(clock, step)
			} else {
				clock += step
			}
			high = max(high, clock)
			if control&128 != 0 {
				for _, l := range limiters {
					if err := l.SetCaseMapping(mappings[int(stepLow)%len(mappings)]); err != nil {
						t.Fatal(err)
					}
				}
			}

			n := ^uint64(0)
			var decision policy.RateDecision
			for i, l := range limiters {
				runtime.ReadMemStats(&before)
				d := l.Check(nick, time.Duration(clock)*time.Millisecond)
				runtime.ReadMemStats(&after)
				n = min(n, after.TotalAlloc-before.TotalAlloc)
				if i == 0 {
					decision = d
				} else if d != decision {
					t.Fatal("identical limiters disagree")
				}
				if l.SlotCount() != slots {
					t.Fatal("the table changed size")
				}
			}
			checkBound(t, n)
			if n != 0 {
				t.Fatalf("the limiter allocated %d bytes after construction", n)
			}
			if decision.IsAllowed() {
				allowed = append(allowed, offer{string(nick), high})
				// No nick gets more than 2 * burst - 1 offers in any window.
				inside := 0
				for _, o := range allowed {
					if o.nick == string(nick) && high-o.at < windowMS {
						inside++
					}
				}
				if inside > ceiling {
					t.Fatalf("%d offers in one window", inside)
				}
			}
		}
	})
}
