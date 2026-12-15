// SPDX-License-Identifier: GPL-3.0-or-later

package policy_test

// Property tests for the safety policies. Port of tests/policy_properties.rs (Rust, removed in G0)
// from proptest to rapid. Each property runs propertyRounds rapid checks, so
// with rapid's default of 100 cases a run sees about as many cases as the Rust
// suite's 2000.

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/policy"
	"github.com/KRDucky/xdcc-core/proto"
	"pgregory.net/rapid"
)

const propertyRounds = 20

func property(t *testing.T, f func(*rapid.T)) {
	for range propertyRounds {
		rapid.Check(t, f)
		if t.Failed() {
			return
		}
	}
}

// interesting holds characters that exercise every step of the sanitiser.
var interesting = []rune{
	'/', '\\', '.', ' ', '-', '_', ':', '<', '>', '"', '|', '?', '*', '%', '$', 0, '\n',
	0x7f, 0x85, 0xAD, 0x34F, 0x200B, 0x200E, 0x202E, 0x2066, 0xFEFF, 0xE0041, 0x2044,
	0x2215, 0xFF0F, 0x212A, 0x37E, 0x301, 0x323, 0x338, 0xFFFD, 'e', 'E', 'C', 'O', 'N',
	'U', 'L', 'P', 'R', 'A', 'X', 'M', 'T', 'D', 'c', 'o', 'n', 'x', 'd', 'p', 'a', 'r',
	't', 'm', 'e', 't', 'a', '0', '1', '9', 0xB9, 0xB2, 0x2074, 0x1D160, 0x4e2d, 0xe9,
}

var nameText = rapid.Custom(func(t *rapid.T) string {
	pick := rapid.OneOf(
		rapid.SampledFrom(interesting), rapid.SampledFrom(interesting),
		rapid.SampledFrom(interesting), rapid.SampledFrom(interesting), rapid.Rune())
	return string(rapid.SliceOfN(pick, 0, 259).Draw(t, "chars"))
})

var nameBytes = rapid.OneOf(
	rapid.Map(nameText, func(s string) []byte { return []byte(s) }),
	rapid.Map(nameText, func(s string) []byte { return []byte(s) }),
	rapid.Map(nameText, func(s string) []byte { return []byte(s) }),
	rapid.SliceOfN(rapid.Byte(), 0, 599),
	rapid.Custom(func(t *rapid.T) []byte {
		text := nameText.Draw(t, "text")
		junk := rapid.SliceOfN(rapid.Byte(), 0, 7).Draw(t, "junk")
		return append([]byte(text), junk...)
	}),
)

func TestAcceptedNamesAreValidAndStable(t *testing.T) {
	property(t, func(t *rapid.T) {
		input := nameBytes.Draw(t, "input")
		name, err := policy.SafeNameFromBytes(input)
		if err == nil {
			if problem := checkPortable(name.String()); problem != "" {
				t.Fatalf("%+q: %s", name.String(), problem)
			}
			again, err := policy.SafeNameFromBytes(name.Bytes())
			if err != nil || again != name {
				t.Fatalf("not stable: %v", err)
			}
			return
		}
		// Refusals are limited to the documented reasons.
		var r policy.NameRefusal
		if !errors.As(err, &r) || r.Kind == policy.NameUnstable {
			t.Fatalf("refusal %v", err)
		}
		if len(input) == 0 && r.Kind != policy.NameEmpty {
			t.Fatal(r.Kind)
		}
		if len(input) > 512 && r.Kind != policy.NameTooLong {
			t.Fatal(r.Kind)
		}
	})
}

func TestANameInsideAPathIsTheSameAsTheNameAlone(t *testing.T) {
	property(t, func(t *rapid.T) {
		name := rapid.StringMatching(`[a-zA-Z0-9_]{1,20}\.[a-z]{1,4}`).Draw(t, "name")
		dirs := rapid.SliceOfN(rapid.StringMatching(`[a-z.]{0,8}`), 0, 3).Draw(t, "dirs")
		sep := "/"
		if rapid.Bool().Draw(t, "backslash") {
			sep = "\\"
		}
		path := strings.Join(dirs, sep) + sep + name
		a1, e1 := policy.SafeNameFromBytes([]byte(name))
		a2, e2 := policy.SafeNameFromBytes([]byte(path))
		if a1 != a2 || e1 != e2 {
			t.Fatalf("%q vs %q", a1, a2)
		}
	})
}

func v4(bits uint32) netip.Addr {
	return netip.AddrFrom4([4]byte{byte(bits >> 24), byte(bits >> 16), byte(bits >> 8), byte(bits)})
}

func mapped(a netip.Addr) netip.Addr { return netip.AddrFrom16(a.As16()) }

type rule struct {
	bits   uint32
	length uint8
}

func (r rule) prefix(t *rapid.T) policy.IPPrefix {
	masked := uint32(0)
	if r.length > 0 {
		masked = r.bits & (^uint32(0) << (32 - r.length))
	}
	p, err := policy.NewIPPrefix(v4(masked), r.length)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

var rules = rapid.SliceOfN(rapid.Custom(func(t *rapid.T) rule {
	return rule{rapid.Uint32().Draw(t, "bits"), rapid.Uint8Range(0, 32).Draw(t, "len")}
}), 0, 3)

func v4Policy(t *rapid.T, private, low bool, allow, deny []rule) *policy.NetPolicy {
	c := policy.NetPolicyConfig{AllowPrivateDestinations: private, AllowLowPorts: low}
	for _, r := range allow {
		c.Allow = append(c.Allow, r.prefix(t))
	}
	for _, r := range deny {
		c.Deny = append(c.Deny, r.prefix(t))
	}
	p, err := policy.NewNetPolicy(c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// v4Address falls in one of the sensitive ranges more often than chance.
var v4Address = rapid.OneOf(
	rapid.Uint32(),
	rapid.Map(rapid.Uint32(), func(n uint32) uint32 { return 127<<24 | n&0x00ff_ffff }),
	rapid.Map(rapid.Uint32(), func(n uint32) uint32 { return 10<<24 | n&0x00ff_ffff }),
	rapid.Map(rapid.Uint32(), func(n uint32) uint32 { return 0xa9fe_0000 | n&0xffff }),
	rapid.Map(rapid.Uint32(), func(n uint32) uint32 { return 0xc0a8_0000 | n&0xffff }),
	rapid.Map(rapid.Uint32(), func(n uint32) uint32 { return n & 0x00ff_ffff }),
	rapid.Map(rapid.Uint32(), func(n uint32) uint32 { return 0xe000_0000 | n&0x1fff_ffff }),
	rapid.Just(uint32(0xa9fe_a9fe)),
	rapid.Just(uint32(0x6464_64c8)),
	rapid.Just(^uint32(0)),
)

var ports = rapid.OneOf(rapid.Uint16(), rapid.SampledFrom([]uint16{0, 1, 1023, 1024, 65535}))

func sameResult(a1 policy.ApprovedAddr, e1 error, a2 policy.ApprovedAddr, e2 error) bool {
	return a1 == a2 && e1 == e2
}

func TestIPv4AndItsMappedFormGetTheSameAnswer(t *testing.T) {
	property(t, func(t *rapid.T) {
		bits := v4Address.Draw(t, "bits")
		port := ports.Draw(t, "port")
		p := v4Policy(t, rapid.Bool().Draw(t, "private"), rapid.Bool().Draw(t, "low"), rules.Draw(t, "allow"), rules.Draw(t, "deny"))
		a1, e1 := p.Check(v4(bits), port)
		a2, e2 := p.Check(mapped(v4(bits)), port)
		if !sameResult(a1, e1, a2, e2) {
			t.Fatalf("%v %v vs %v %v", a1, e1, a2, e2)
		}
	})
}

func TestTheNeverTierIgnoresEverySetting(t *testing.T) {
	property(t, func(t *rapid.T) {
		offset := rapid.Uint32().Draw(t, "offset")
		var bits uint32
		switch rapid.IntRange(0, 2).Draw(t, "family") {
		case 0:
			bits = offset & 0x00ff_ffff
		case 1:
			bits = 0xe000_0000 | offset&0x1fff_ffff
		default:
			bits = 0xf000_0000 | offset&0x0fff_ffff
		}
		port := ports.Draw(t, "port")
		low := rapid.Bool().Draw(t, "low")
		p := v4Policy(t, rapid.Bool().Draw(t, "private"), low, rules.Draw(t, "allow"), nil)
		_, err := p.Check(v4(bits), port)
		if err == nil {
			t.Fatal("approved")
		}
		if port != 0 && (port >= 1024 || low) && err.(policy.NetRefusal).Kind() != policy.RefusedAlways {
			t.Fatal(err)
		}
	})
}

func TestPortsDecideAloneForAPublicAddress(t *testing.T) {
	property(t, func(t *rapid.T) {
		port := rapid.Uint16().Draw(t, "port")
		low := rapid.Bool().Draw(t, "low")
		p, _ := policy.NewNetPolicy(policy.NetPolicyConfig{AllowLowPorts: low})
		_, err := p.Check(netip.MustParseAddr("8.8.8.8"), port)
		if (err == nil) != (port != 0 && (low || port >= 1024)) {
			t.Fatal(err)
		}
	})
}

func TestDecodingAddsRefusalsAndNeverApproves(t *testing.T) {
	outers := []struct {
		addr   string
		length uint8
	}{{"64:ff9b::", 96}, {"2002::", 16}, {"::", 96}, {"::ffff:0:0:0", 96}, {"2001::", 32}}
	property(t, func(t *rapid.T) {
		bits := v4Address.Draw(t, "bits")
		client := v4Address.Draw(t, "client")
		shape := rapid.IntRange(0, 4).Draw(t, "shape")
		// :: and ::1 are more specific than ::/96, and decode nothing.
		if shape == 2 && bits <= 1 {
			t.Skip("not decoded")
		}
		var b [16]byte
		put := func(at int, v uint32) {
			b[at], b[at+1], b[at+2], b[at+3] = byte(v>>24), byte(v>>16), byte(v>>8), byte(v)
		}
		switch shape {
		case 0:
			b[1], b[2], b[3] = 0x64, 0xff, 0x9b
			put(12, bits)
		case 1:
			b[0], b[1] = 0x20, 0x02
			put(2, bits)
			b[15] = 1
		case 2:
			put(12, bits)
		case 3:
			b[8], b[9] = 0xff, 0xff
			put(12, bits)
		default:
			b[0], b[1] = 0x20, 0x01
			put(4, bits)
			put(12, ^client)
		}
		address := netip.AddrFrom16(b)
		private := rapid.Bool().Draw(t, "private")
		allow, deny := rules.Draw(t, "allow"), rules.Draw(t, "deny")
		without := v4Policy(t, private, false, allow, deny)
		c := without.Config()
		outer, err := policy.NewIPPrefix(netip.MustParseAddr(outers[shape].addr), outers[shape].length)
		if err != nil {
			t.Fatal(err)
		}
		c.Allow = append(c.Allow, outer)
		with, _ := policy.NewNetPolicy(c)

		// Without the outer allow rule the whole prefix is refused.
		if _, err := without.Check(address, 6000); err == nil {
			t.Fatal("approved without the outer rule")
		}
		// With it, the answer is exactly the answer for the embedded addresses.
		_, e := without.Check(v4(bits), 6000)
		expected := e == nil
		if shape == 4 {
			_, e := without.Check(v4(client), 6000)
			expected = expected && e == nil
		}
		if _, err := with.Check(address, 6000); (err == nil) != expected {
			t.Fatalf("%v: %v, expected approval %v", address, err, expected)
		}
	})
}

func TestMappedRulesEqualIPv4Rules(t *testing.T) {
	property(t, func(t *rapid.T) {
		r := rule{rapid.Uint32().Draw(t, "bits"), rapid.Uint8Range(0, 32).Draw(t, "len")}
		plain := r.prefix(t)
		m, err := policy.NewIPPrefix(mapped(plain.Addr()), r.length+96)
		if err != nil || m != plain {
			t.Fatalf("%v %v", m, err)
		}
		one, _ := policy.NewNetPolicy(policy.NetPolicyConfig{Deny: []policy.IPPrefix{plain}})
		two, _ := policy.NewNetPolicy(policy.NetPolicyConfig{Deny: []policy.IPPrefix{m}})
		host := v4(rapid.Uint32().Draw(t, "probe"))
		a1, e1 := one.Check(host, 6000)
		a2, e2 := two.Check(host, 6000)
		if !sameResult(a1, e1, a2, e2) {
			t.Fatal()
		}
	})
}

func TestPrefixesWithHostBitsAreNeverAccepted(t *testing.T) {
	property(t, func(t *rapid.T) {
		var b [16]byte
		copy(b[:], rapid.SliceOfN(rapid.Byte(), 16, 16).Draw(t, "bytes"))
		length := rapid.Uint8Range(0, 128).Draw(t, "len")
		addr := netip.AddrFrom16(b)
		p, err := policy.NewIPPrefix(addr, length)
		if err != nil {
			return
		}
		if netip.PrefixFrom(addr, int(length)).Masked().Addr() != addr {
			t.Fatal("host bits accepted")
		}
		// A rule never changes meaning when rebuilt from its parts.
		again, err := policy.NewIPPrefix(p.Addr(), p.Len())
		if err != nil || again != p {
			t.Fatal(again, err)
		}
	})
}

func TestAcceptedLimitsKeepTheirRelations(t *testing.T) {
	property(t, func(t *rapid.T) {
		c := policy.DefaultLimitsConfig()
		c.MaxConcurrentTransfers = rapid.IntRange(0, 4999).Draw(t, "concurrent")
		c.MaxPerBotTransfers = rapid.IntRange(0, 4999).Draw(t, "perBot")
		c.ReadBuffer = rapid.IntRange(0, 32<<20-1).Draw(t, "readBuffer")
		c.EventRing = rapid.IntRange(0, 2<<20-1).Draw(t, "ring")
		c.BotNoticeBytes = rapid.IntRange(0, 9999).Draw(t, "notice")
		c.OffersPerWindow = rapid.IntRange(0, 2<<20-1).Draw(t, "burst")
		c.OfferWindow = time.Duration(rapid.Int64Range(0, 99_999_999).Draw(t, "windowMS")) * time.Millisecond
		c.TrackedOfferKeys = rapid.IntRange(0, 2<<20-1).Draw(t, "keys")
		limits, err := policy.NewLimits(c)
		if err != nil {
			return
		}
		a := limits.Config()
		ok := a.MaxPerBotTransfers >= 1 && a.MaxPerBotTransfers <= a.MaxConcurrentTransfers &&
			a.MaxConcurrentTransfers <= 4096 && a.ReadBuffer >= 1 && a.ReadBuffer <= 16<<20 &&
			a.BotNoticeBytes >= 1 && a.BotNoticeBytes <= 8192 && a.EventRing >= 1 && a.EventRing <= 1<<20 &&
			a.TrackedOfferKeys >= 1 && a.TrackedOfferKeys <= 1<<20 && a.OfferWindow >= time.Millisecond &&
			a.OfferWindow <= 86_400*time.Second && uint64(a.MaxConcurrentTransfers)*uint64(a.ReadBuffer) <= 64<<30
		if !ok {
			t.Fatalf("%+v", a)
		}
		if _, err := policy.NewOfferRateLimiterWithFingerprinter(limits.RateConfig(), policy.FNV{}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestNoKeyExceedsTwiceTheBurstLessOneInAWindow(t *testing.T) {
	nicks := [][]byte{[]byte("Bot"), []byte("bot"), []byte("Bot[1]"), []byte("bot{1}"), []byte("x~y"), []byte("x^y"), []byte("other"), []byte("z")}
	mappings := []proto.CaseMapping{proto.CaseMappingRFC1459, proto.CaseMappingASCII, proto.CaseMappingRFC1459Strict}
	type step struct {
		nick    int
		step    uint64
		back    bool
		mapping int
	}
	steps := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) step {
		return step{rapid.IntRange(0, 7).Draw(t, "nick"), rapid.Uint64Range(0, 39_999).Draw(t, "step"), rapid.Bool().Draw(t, "back"), rapid.IntRange(0, 3).Draw(t, "mapping")}
	}), 1, 159)
	property(t, func(t *rapid.T) {
		burst := rapid.IntRange(1, 5).Draw(t, "burst")
		windowS := rapid.IntRange(1, 119).Draw(t, "windowS")
		keys := rapid.IntRange(1, 5).Draw(t, "keys")
		l, err := policy.NewOfferRateLimiterWithFingerprinter(policy.RateConfig{Burst: burst, Window: time.Duration(windowS) * time.Second, TrackedKeys: keys}, policy.FNV{})
		if err != nil {
			t.Fatal(err)
		}
		window := uint64(windowS) * 1000
		var clock, high uint64
		allowed := make([][]uint64, len(nicks))
		for _, s := range steps.Draw(t, "schedule") {
			if s.back {
				clock -= min(clock, s.step/2)
			} else {
				clock += s.step
			}
			high = max(high, clock)
			// Only some steps change the mapping, so the carry logic is
			// exercised without being swamped.
			if s.mapping < 3 && s.step%3 == 0 {
				_ = l.SetCaseMapping(mappings[s.mapping])
			}
			if l.Check(nicks[s.nick], time.Duration(clock)*time.Millisecond).IsAllowed() {
				allowed[s.nick] = append(allowed[s.nick], high)
			}
		}
		for _, times := range allowed {
			for i, start := range times {
				inside := 0
				for _, at := range times[i:] {
					if at >= start+window {
						break
					}
					inside++
				}
				if inside >= 2*burst {
					t.Fatalf("%d in one window of %d", inside, window)
				}
			}
		}
		pow := 1
		for pow < keys {
			pow <<= 1
		}
		if l.SlotCount() != pow {
			t.Fatal(l.SlotCount())
		}
	})
}

func TestASingleKeyGetsTheDocumentedRate(t *testing.T) {
	property(t, func(t *rapid.T) {
		burst := rapid.IntRange(1, 7).Draw(t, "burst")
		windowS := rapid.IntRange(1, 89).Draw(t, "windowS")
		gaps := rapid.SliceOfN(rapid.Uint64Range(0, 29_999), 1, 79).Draw(t, "gaps")
		config := policy.DefaultRateConfig()
		config.Burst, config.Window = burst, time.Duration(windowS)*time.Second
		l, _ := policy.NewOfferRateLimiterWithFingerprinter(config, policy.FNV{})
		emission := (uint64(windowS)*1000 + uint64(burst) - 1) / uint64(burst)
		// A reference GCRA with plain integers.
		var tat, now uint64
		for _, gap := range gaps {
			now += gap
			expected := tat <= now+uint64(burst-1)*emission
			if expected {
				tat = max(tat, now) + emission
			}
			if got := l.Check([]byte("nick"), time.Duration(now)*time.Millisecond).IsAllowed(); got != expected {
				t.Fatalf("at %d: got %v", now, got)
			}
		}
	})
}
