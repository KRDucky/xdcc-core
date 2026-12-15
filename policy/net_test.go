// SPDX-License-Identifier: GPL-3.0-or-later

package policy

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"testing"
)

func ip(text string) netip.Addr { return netip.MustParseAddr(text) }

func prefix(t testing.TB, text string) IPPrefix {
	t.Helper()
	addr, length, _ := strings.Cut(text, "/")
	n, err := strconv.Atoi(length)
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewIPPrefix(ip(addr), uint8(n))
	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return p
}

func newPolicy(t testing.TB, change func(*NetPolicyConfig)) *NetPolicy {
	t.Helper()
	var config NetPolicyConfig
	change(&config)
	p, err := NewNetPolicy(config)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func withAllow(t testing.TB, rules ...string) *NetPolicy {
	return newPolicy(t, func(c *NetPolicyConfig) {
		for _, r := range rules {
			c.Allow = append(c.Allow, prefix(t, r))
		}
	})
}

func withDeny(t testing.TB, rules ...string) *NetPolicy {
	return newPolicy(t, func(c *NetPolicyConfig) {
		for _, r := range rules {
			c.Deny = append(c.Deny, prefix(t, r))
		}
	})
}

func rangeRefusal(class NetClass) NetRefusal  { return newRefusal(RefusedRange, class, false) }
func via(class NetClass) NetRefusal           { return newRefusal(RefusedRange, class, true) }
func alwaysRefusal(class NetClass) NetRefusal { return newRefusal(RefusedAlways, class, false) }

var deniedPlain = newRefusal(RefusedDenied, 0, false)
var deniedEmbedded = newRefusal(RefusedDenied, 0, true)

// outcome is a verdict: the approved address, or the refusal.
type outcome struct {
	addr    netip.Addr
	refusal NetRefusal
	ok      bool
}

func verdict(p *NetPolicy, text string) outcome {
	approved, err := p.Check(ip(text), 6000)
	if err != nil {
		return outcome{refusal: err.(NetRefusal)}
	}
	return outcome{addr: approved.Addr(), ok: true}
}

func okAt(text string) outcome       { return outcome{addr: ip(text), ok: true} }
func refusedBy(r NetRefusal) outcome { return outcome{refusal: r} }
func (o outcome) String() string {
	if o.ok {
		return "ok " + o.addr.String()
	}
	return "refused " + o.refusal.Error()
}

func expect(t *testing.T, p *NetPolicy, text string, want outcome) {
	t.Helper()
	if got := verdict(p, text); got != want {
		t.Errorf("%s: got %v, want %v", text, got, want)
	}
}

type row struct {
	cidr   string
	class  NetClass
	always bool
}

// rows is an independent description of every range.
var rows = []row{
	{"0.0.0.0/8", NetUnspecified, true},
	{"224.0.0.0/4", NetMulticast, true},
	{"240.0.0.0/4", NetReserved, true},
	{"127.0.0.0/8", NetLoopback, false},
	{"10.0.0.0/8", NetPrivate, false},
	{"172.16.0.0/12", NetPrivate, false},
	{"192.168.0.0/16", NetPrivate, false},
	{"100.64.0.0/10", NetPrivate, false},
	{"169.254.0.0/16", NetLinkLocal, false},
	{"169.254.169.254/32", NetMetadata, false},
	{"100.100.100.200/32", NetMetadata, false},
	{"192.0.0.0/24", NetSpecialUse, false},
	{"192.0.2.0/24", NetSpecialUse, false},
	{"198.18.0.0/15", NetSpecialUse, false},
	{"198.51.100.0/24", NetSpecialUse, false},
	{"203.0.113.0/24", NetSpecialUse, false},
	{"192.88.99.0/24", NetSpecialUse, false},
	{"::/128", NetUnspecified, true},
	{"ff00::/8", NetMulticast, true},
	{"::1/128", NetLoopback, false},
	{"fc00::/7", NetPrivate, false},
	{"fe80::/10", NetLinkLocal, false},
	{"fec0::/10", NetLinkLocal, false},
	{"fd00:ec2::254/128", NetMetadata, false},
	{"fd20:ce::254/128", NetMetadata, false},
	{"2001:db8::/32", NetSpecialUse, false},
	{"100::/64", NetSpecialUse, false},
	{"100:0:0:1::/64", NetSpecialUse, false},
	{"2001::/23", NetSpecialUse, false},
	{"3fff::/20", NetSpecialUse, false},
	{"5f00::/16", NetSpecialUse, false},
	{"64:ff9b::/96", NetTransition, false},
	{"64:ff9b:1::/48", NetTransition, false},
	{"2002::/16", NetTransition, false},
	{"::/96", NetTransition, false},
	{"::ffff:0:0:0/96", NetTransition, false},
	{"2001::/32", NetTransition, false},
}

// bounds uses netip.Prefix arithmetic, not this package's.
func bounds(cidr string) (wide bool, base, top u128, length int) {
	p := netip.MustParsePrefix(cidr)
	wide, base = split(p.Addr())
	top = base
	free := int(width(wide)) - p.Bits()
	for i := range free {
		if i < 64 {
			top.lo |= 1 << i
		} else {
			top.hi |= 1 << (i - 64)
		}
	}
	return wide, base, top, p.Bits()
}

func less(a, b u128) bool { return a.hi < b.hi || (a.hi == b.hi && a.lo < b.lo) }

func oracle(wide bool, value u128) (row, bool) {
	var best row
	found, bestLen := false, -1
	for _, r := range rows {
		w, base, top, length := bounds(r.cidr)
		if w == wide && !less(value, base) && !less(top, value) && length >= bestLen {
			best, found, bestLen = r, true, length
		}
	}
	return best, found
}

func embeddedDenied(t *testing.T, outer, inner, addr string) outcome {
	p := newPolicy(t, func(c *NetPolicyConfig) {
		c.Allow = []IPPrefix{prefix(t, outer)}
		c.Deny = []IPPrefix{prefix(t, inner+"/32")}
	})
	return verdict(p, addr)
}

func TestOnlyAZeroLengthPrefixIsEmpty(t *testing.T) {
	if !prefix(t, "0.0.0.0/0").IsEmpty() || prefix(t, "10.0.0.0/8").IsEmpty() {
		t.Fatal()
	}
}

// Worked examples published by the RFCs, not derived from this code.
func TestRFCExamplesDecodeToThePublishedIPv4Address(t *testing.T) {
	denied := refusedBy(deniedEmbedded)
	// RFC 6052 §2.4, Table 2.
	if got := embeddedDenied(t, "64:ff9b::/96", "192.0.2.33", "64:ff9b::192.0.2.33"); got != denied {
		t.Error(got)
	}
	// RFC 3056 §5.1, the two sites of its example.
	for _, c := range [][2]string{{"192.1.2.3", "2002:c001:0203::1"}, {"9.254.253.252", "2002:09fe:fdfc::1"}} {
		if got := embeddedDenied(t, "2002::/16", c[0], c[1]); got != denied {
			t.Error(c, got)
		}
		if got := embeddedDenied(t, "2002::/16", "8.8.8.8", c[1]); !got.ok {
			t.Error(c, got)
		}
	}
}

// RFC 4380 has no worked address, so this vector comes from CPython's
// ipaddress.IPv6Address.teredo, a separate implementation.
func TestTeredoMatchesAnIndependentDecoder(t *testing.T) {
	const addr = "2001:0:4136:e378:8000:63bf:3fff:fdd2"
	denied := refusedBy(deniedEmbedded)
	if got := embeddedDenied(t, "2001::/32", "65.54.227.120", addr); got != denied {
		t.Error(got)
	}
	if got := embeddedDenied(t, "2001::/32", "192.0.2.45", addr); got != denied {
		t.Error(got)
	}
	expect(t, withAllow(t, "2001::/32"), addr, refusedBy(via(NetSpecialUse)))
	if got := verdict(withAllow(t, "2001::/32", "192.0.2.45/32"), addr); !got.ok {
		t.Error(got)
	}
	if got := embeddedDenied(t, "2001::/32", "63.255.253.210", addr); got != refusedBy(via(NetSpecialUse)) {
		t.Error(got)
	}
}

func TestLoopbackExceptionsAreExact(t *testing.T) {
	def := &NetPolicy{}
	private := newPolicy(t, func(c *NetPolicyConfig) { c.AllowPrivateDestinations = true })
	for _, text := range []string{"127.0.0.1", "127.255.255.255", "::1", "::ffff:127.0.0.1"} {
		expect(t, def, text, refusedBy(rangeRefusal(NetLoopback)))
		expect(t, private, text, refusedBy(rangeRefusal(NetLoopback)))
	}
	host := withAllow(t, "127.0.0.1/32")
	expect(t, host, "127.0.0.1", okAt("127.0.0.1"))
	expect(t, host, "::ffff:127.0.0.1", okAt("127.0.0.1"))
	expect(t, host, "127.0.0.2", refusedBy(rangeRefusal(NetLoopback)))
	expect(t, host, "::1", refusedBy(rangeRefusal(NetLoopback)))
	expect(t, withAllow(t, "::ffff:127.0.0.1/128"), "127.0.0.1", okAt("127.0.0.1"))
	six := withAllow(t, "::1/128")
	expect(t, six, "::1", okAt("::1"))
	expect(t, six, "127.0.0.1", refusedBy(rangeRefusal(NetLoopback)))
	for _, broad := range []string{"0.0.0.0/0", "126.0.0.0/7"} {
		expect(t, withAllow(t, broad), "127.0.0.1", refusedBy(rangeRefusal(NetLoopback)))
	}
}

func TestIPv6OutsideGlobalUnicastIsNeverPublic(t *testing.T) {
	def := &NetPolicy{}
	for _, addr := range []string{"64:ff9b::1:0:0:1", "64:ff9b:0:0:1::", "64:ff9c::1", "400::1", "1fff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "4000::1", "e000::1"} {
		expect(t, def, addr, refusedBy(rangeRefusal(NetSpecialUse)))
	}
	for _, addr := range []string{"2000::1", "3ffe:ffff::1"} {
		if !verdict(def, addr).ok {
			t.Error(addr)
		}
	}
	if !verdict(withAllow(t, "4000::/3"), "4000::1").ok || verdict(withAllow(t, "4000::/2"), "4000::1").ok {
		t.Error("/3 rule")
	}
}

func TestEveryRangeRefusesFirstAndLastAndSparesItsNeighbours(t *testing.T) {
	open := &NetPolicy{}
	for _, r := range rows {
		wide, base, top, _ := bounds(r.cidr)
		probes := []u128{base, top}
		if !base.isZero() {
			b := base
			if b.lo == 0 {
				b.hi--
			}
			b.lo--
			probes = append(probes, b)
		}
		max := u128{0, 0xffff_ffff}
		if wide {
			max = u128{^uint64(0), ^uint64(0)}
		}
		if top != max {
			b := top
			b.lo++
			if b.lo == 0 {
				b.hi++
			}
			probes = append(probes, b)
		}
		for _, value := range probes {
			addr := join(wide, value)
			_, err := open.Check(addr, 6000)
			want, found := oracle(wide, value)
			var got NetRefusal
			if err != nil {
				got = err.(NetRefusal)
			}
			switch {
			case !found && wide && value.hi>>61 != 0b001:
				if err == nil || got != rangeRefusal(NetSpecialUse) {
					t.Errorf("%s: %v is outside 2000::/3: %v", r.cidr, addr, err)
				}
			case !found:
				if err != nil {
					t.Errorf("%s: %v should pass: %v", r.cidr, addr, err)
				}
			case want.always:
				if err == nil || got != alwaysRefusal(want.class) {
					t.Errorf("%s: %v: %v", r.cidr, addr, err)
				}
			case want.class == NetTransition:
				// Decoding may name the embedded address first.
				if err == nil || (got.Kind() != RefusedRange && got.Kind() != RefusedAlways) {
					t.Errorf("%s: %v: %v", r.cidr, addr, err)
				}
			default:
				if err == nil || got != rangeRefusal(want.class) {
					t.Errorf("%s: %v: %v", r.cidr, addr, err)
				}
			}
		}
	}
}

func TestMappedFormsAgreeWithPlainIPv4ForEveryRow(t *testing.T) {
	for _, p := range []*NetPolicy{{}, withAllow(t, "10.0.0.0/8")} {
		for _, r := range rows {
			wide, base, top, _ := bounds(r.cidr)
			if wide {
				continue
			}
			lo := base.lo
			if lo > 0 {
				lo--
			}
			hi := top.lo
			if hi < 0xffff_ffff {
				hi++
			}
			for _, value := range []uint64{base.lo, top.lo, lo, hi} {
				plain := join(false, u128{0, value})
				mapped := netip.AddrFrom16(plain.As16())
				a1, e1 := p.Check(plain, 6000)
				a2, e2 := p.Check(mapped, 6000)
				if a1 != a2 || e1 != e2 {
					t.Errorf("%v: %v %v vs %v %v", plain, a1, e1, a2, e2)
				}
			}
		}
	}
	expect(t, &NetPolicy{}, "::ffff:127.0.0.1", refusedBy(rangeRefusal(NetLoopback)))
}

func TestPortsAroundTheBoundaries(t *testing.T) {
	strict := &NetPolicy{}
	ip4 := ip("8.8.8.8")
	check := func(p *NetPolicy, port uint16, want error) {
		t.Helper()
		a, err := p.Check(ip4, port)
		if err != want {
			t.Errorf("port %d: %v", port, err)
		}
		if want == nil && a.Port() != port {
			t.Errorf("port %d: approved %d", port, a.Port())
		}
	}
	check(strict, 0, newRefusal(RefusedPortZero, 0, false))
	check(strict, 1, newRefusal(RefusedLowPort, 0, false))
	check(strict, 1023, newRefusal(RefusedLowPort, 0, false))
	check(strict, 1024, nil)
	check(strict, 65535, nil)
	low := newPolicy(t, func(c *NetPolicyConfig) { c.AllowLowPorts = true })
	check(low, 0, newRefusal(RefusedPortZero, 0, false))
	check(low, 1, nil)
	check(low, 1023, nil)
}

func TestThePortIsCheckedBeforeTheAddress(t *testing.T) {
	if _, err := (&NetPolicy{}).Check(ip("127.0.0.1"), 0); err != newRefusal(RefusedPortZero, 0, false) {
		t.Error(err)
	}
	if _, err := (&NetPolicy{}).Check(ip("127.0.0.1"), 80); err != newRefusal(RefusedLowPort, 0, false) {
		t.Error(err)
	}
}

func TestApprovedAddressesAreCanonicalAndExposeASocketAddress(t *testing.T) {
	ok, err := (&NetPolicy{}).Check(ip("::ffff:8.8.8.8"), 6000)
	if err != nil || ok.Addr() != ip("8.8.8.8") || ok.AddrPort() != netip.MustParseAddrPort("8.8.8.8:6000") {
		t.Fatal(ok, err)
	}
	v6, err := (&NetPolicy{}).Check(ip("2606:4700::1111"), 6000)
	if err != nil || v6.AddrPort() != netip.MustParseAddrPort("[2606:4700::1111]:6000") {
		t.Fatal(v6, err)
	}
	zoned, err := (&NetPolicy{}).Check(ip("2606:4700::1111%eth0"), 6000)
	if err != nil || zoned.Addr() != ip("2606:4700::1111") {
		t.Fatal(zoned, err)
	}
}

func TestDenyBeatsAllowAndMatchesTheCanonicalForm(t *testing.T) {
	p := newPolicy(t, func(c *NetPolicyConfig) {
		c.Allow = []IPPrefix{prefix(t, "10.0.0.0/8"), prefix(t, "8.8.8.0/24")}
		c.Deny = []IPPrefix{prefix(t, "10.0.0.5/32"), prefix(t, "8.8.8.8/32")}
	})
	expect(t, p, "10.0.0.5", refusedBy(deniedPlain))
	expect(t, p, "10.0.0.6", okAt("10.0.0.6"))
	expect(t, p, "::ffff:8.8.8.8", refusedBy(deniedPlain))
	expect(t, p, "8.8.8.9", okAt("8.8.8.9"))
}

func TestBroadAllowClearsNothingAndExactAllowClearsItsRange(t *testing.T) {
	broad := withAllow(t, "0.0.0.0/0", "2000::/3")
	expect(t, broad, "10.0.0.5", refusedBy(rangeRefusal(NetPrivate)))
	expect(t, broad, "127.0.0.1", refusedBy(rangeRefusal(NetLoopback)))
	expect(t, broad, "169.254.169.254", refusedBy(rangeRefusal(NetMetadata)))
	expect(t, broad, "2001:db8::1", refusedBy(rangeRefusal(NetSpecialUse)))
	expect(t, broad, "8.8.8.8", okAt("8.8.8.8"))
	expect(t, withAllow(t, "8.0.0.0/5"), "10.0.0.5", refusedBy(rangeRefusal(NetPrivate)))
	exact := withAllow(t, "10.0.0.0/8")
	expect(t, exact, "10.255.255.255", okAt("10.255.255.255"))
	expect(t, exact, "11.0.0.0", okAt("11.0.0.0"))
	expect(t, exact, "172.16.0.1", refusedBy(rangeRefusal(NetPrivate)))
	host := withAllow(t, "127.0.0.1/32")
	expect(t, host, "127.0.0.1", okAt("127.0.0.1"))
	expect(t, host, "127.0.0.2", refusedBy(rangeRefusal(NetLoopback)))
	expect(t, withAllow(t, "127.0.0.0/8"), "127.9.9.9", okAt("127.9.9.9"))
	expect(t, withAllow(t, "127.1.0.0/16"), "127.1.9.9", okAt("127.1.9.9"))
}

func TestMetadataNeedsItsExactHost(t *testing.T) {
	private := newPolicy(t, func(c *NetPolicyConfig) { c.AllowPrivateDestinations = true })
	for _, h := range []string{"169.254.169.254", "100.100.100.200", "fd00:ec2::254", "fd20:ce::254"} {
		expect(t, private, h, refusedBy(rangeRefusal(NetMetadata)))
	}
	expect(t, private, "100.100.100.201", okAt("100.100.100.201"))
	expect(t, private, "fd00:ec2::255", okAt("fd00:ec2::255"))
	for _, c := range [][2]string{{"169.254.0.0/16", "169.254.169.254"}, {"100.64.0.0/10", "100.100.100.200"}, {"fc00::/7", "fd00:ec2::254"}} {
		expect(t, withAllow(t, c[0]), c[1], refusedBy(rangeRefusal(NetMetadata)))
	}
	for _, h := range []string{"169.254.169.254", "100.100.100.200", "fd00:ec2::254", "fd20:ce::254"} {
		bitsLen := "/32"
		if strings.Contains(h, ":") {
			bitsLen = "/128"
		}
		expect(t, withAllow(t, h+bitsLen), h, okAt(h))
	}
}

func TestAllowPrivateDestinationsRelaxesOnlyThePrivateClass(t *testing.T) {
	relaxed := newPolicy(t, func(c *NetPolicyConfig) { c.AllowPrivateDestinations = true })
	for _, open := range []string{"10.1.1.1", "172.16.0.1", "172.31.255.255", "192.168.1.1", "100.64.0.1", "fc00::1", "fdff::1"} {
		expect(t, relaxed, open, okAt(open))
	}
	cases := []struct {
		host string
		want NetRefusal
	}{
		{"127.0.0.1", rangeRefusal(NetLoopback)},
		{"::1", rangeRefusal(NetLoopback)},
		{"169.254.1.1", rangeRefusal(NetLinkLocal)},
		{"fe80::1", rangeRefusal(NetLinkLocal)},
		{"fec0::1", rangeRefusal(NetLinkLocal)},
		{"192.0.2.1", rangeRefusal(NetSpecialUse)},
		{"198.18.0.1", rangeRefusal(NetSpecialUse)},
		{"224.0.0.1", alwaysRefusal(NetMulticast)},
		{"239.255.255.255", alwaysRefusal(NetMulticast)},
		{"ff02::1", alwaysRefusal(NetMulticast)},
		{"0.0.0.0", alwaysRefusal(NetUnspecified)},
		{"0.1.2.3", alwaysRefusal(NetUnspecified)},
		{"::", alwaysRefusal(NetUnspecified)},
		{"240.0.0.1", alwaysRefusal(NetReserved)},
		{"255.255.255.255", alwaysRefusal(NetReserved)},
		{"64:ff9b::808:808", rangeRefusal(NetTransition)},
		{"2002:808:808::", rangeRefusal(NetTransition)},
	}
	for _, c := range cases {
		expect(t, relaxed, c.host, refusedBy(c.want))
	}
}

func TestTheNeverTierIgnoresEverySetting(t *testing.T) {
	everything := newPolicy(t, func(c *NetPolicyConfig) {
		c.AllowPrivateDestinations = true
		c.AllowLowPorts = true
		for _, r := range []string{"0.0.0.0/8", "224.0.0.0/4", "240.0.0.0/4", "ff00::/8", "::/128", "255.255.255.255/32"} {
			c.Allow = append(c.Allow, prefix(t, r))
		}
	})
	for _, h := range []string{"0.0.0.0", "0.255.255.255", "224.0.0.1", "255.255.255.255", "ff02::1", "::"} {
		if got := verdict(everything, h); got.ok || got.refusal.Kind() != RefusedAlways {
			t.Errorf("%s: %v", h, got)
		}
	}
}

func TestLoopbackIsReachableOnlyThroughAnExplicitAllowRule(t *testing.T) {
	expect(t, &NetPolicy{}, "::1", refusedBy(rangeRefusal(NetLoopback)))
	allowed := withAllow(t, "::1/128")
	a, err := allowed.Check(ip("::1"), 1024)
	if err != nil || a.AddrPort() != netip.MustParseAddrPort("[::1]:1024") {
		t.Fatal(a, err)
	}
	if _, err := (&NetPolicy{}).Check(ip("::1"), 1024); err != rangeRefusal(NetLoopback) {
		t.Fatal(err)
	}
	if verdict(allowed, "127.0.0.1").ok {
		t.Fatal()
	}
}

func TestExplicitDenyBeatsTheNeverFreeRangesToo(t *testing.T) {
	p := newPolicy(t, func(c *NetPolicyConfig) {
		c.Allow = []IPPrefix{prefix(t, "127.0.0.1/32")}
		c.Deny = []IPPrefix{prefix(t, "127.0.0.0/8")}
	})
	expect(t, p, "127.0.0.1", refusedBy(deniedPlain))
}

func TestRuleCanonicalisationMakesMappedRulesEqualIPv4Rules(t *testing.T) {
	mapped, err := NewIPPrefix(ip("::ffff:10.0.0.0"), 104)
	if err != nil || mapped != prefix(t, "10.0.0.0/8") || mapped.Addr() != ip("10.0.0.0") || mapped.Len() != 8 {
		t.Fatal(mapped, err)
	}
	if p, err := NewIPPrefix(ip("::ffff:0:0"), 96); err != nil || p != prefix(t, "0.0.0.0/0") {
		t.Fatal(p, err)
	}
	allow := withAllow(t, "::ffff:10.0.0.0/104")
	expect(t, allow, "10.9.9.9", okAt("10.9.9.9"))
	expect(t, allow, "::ffff:10.9.9.9", okAt("10.9.9.9"))
	deny := withDeny(t, "::ffff:8.8.8.0/120")
	if verdict(deny, "8.8.8.8").ok || verdict(deny, "::ffff:8.8.8.200").ok || !verdict(deny, "8.8.9.1").ok {
		t.Fatal()
	}
}

func TestPrefixErrors(t *testing.T) {
	check := func(addr string, length uint8, want error) {
		t.Helper()
		var a netip.Addr
		if addr != "" {
			a = ip(addr)
		}
		if _, err := NewIPPrefix(a, length); err != want {
			t.Errorf("%s/%d: %v", addr, length, err)
		}
	}
	check("10.0.0.0", 33, PrefixError{PrefixTooLong})
	check("::", 129, PrefixError{PrefixTooLong})
	check("10.0.0.1", 8, PrefixError{PrefixHostBits})
	check("fc00::1", 7, PrefixError{PrefixHostBits})
	check("10.0.0.1", 32, nil)
	check("0.0.0.0", 0, nil)
	check("::", 128, nil)
	check("", 0, PrefixError{PrefixInvalidAddr})
	for _, text := range []string{"::/0", "::/80", "::fffe:0:0/95", "::/1"} {
		a, l, _ := strings.Cut(text, "/")
		n, _ := strconv.Atoi(l)
		check(a, uint8(n), PrefixError{PrefixStraddlesMapped})
	}
	check("8000::", 1, nil)
	// Prefixes that stop just short of the mapped range are ordinary.
	check("::", 81, nil)
	check("::ffff:0:0", 96, nil)
	check("::ffff:0:0", 128, nil)
}

func TestRuleListsAreBounded(t *testing.T) {
	rule := prefix(t, "8.8.8.8/32")
	var config NetPolicyConfig
	for range MaxRules {
		config.Deny = append(config.Deny, rule)
		config.Allow = append(config.Allow, rule)
	}
	if _, err := NewNetPolicy(config); err != nil {
		t.Fatal(err)
	}
	config.Deny = append(config.Deny, rule)
	if _, err := NewNetPolicy(config); err != (NetPolicyError{NetTooManyDenyRules}) {
		t.Fatal(err)
	}
	config.Deny = config.Deny[:MaxRules]
	config.Allow = append(config.Allow, rule)
	if _, err := NewNetPolicy(config); err != (NetPolicyError{NetTooManyAllowRules}) {
		t.Fatal(err)
	}
}

func TestNAT64IsDeniedWholeAndItsEmbeddedAddressAddsRefusals(t *testing.T) {
	open := &NetPolicy{}
	expect(t, open, "64:ff9b::808:808", refusedBy(rangeRefusal(NetTransition)))
	expect(t, open, "64:ff9b::7f00:1", refusedBy(rangeRefusal(NetTransition)))
	outer := withAllow(t, "64:ff9b::/96")
	expect(t, outer, "64:ff9b::808:808", okAt("64:ff9b::808:808"))
	expect(t, outer, "64:ff9b::7f00:1", refusedBy(via(NetLoopback)))
	expect(t, outer, "64:ff9b::a9fe:a9fe", refusedBy(via(NetMetadata)))
	expect(t, outer, "64:ff9b::a00:1", refusedBy(via(NetPrivate)))
	expect(t, outer, "64:ff9b::e000:1", refusedBy(newRefusal(RefusedAlways, NetMulticast, true)))
	expect(t, outer, "64:ff9b::", refusedBy(newRefusal(RefusedAlways, NetUnspecified, true)))
	expect(t, withAllow(t, "64:ff9b::/96", "127.0.0.1/32"), "64:ff9b::7f00:1", okAt("64:ff9b::7f00:1"))
	relaxed := newPolicy(t, func(c *NetPolicyConfig) {
		c.Allow = []IPPrefix{prefix(t, "64:ff9b::/96")}
		c.AllowPrivateDestinations = true
	})
	expect(t, relaxed, "64:ff9b::a00:1", okAt("64:ff9b::a00:1"))
	denied := newPolicy(t, func(c *NetPolicyConfig) {
		c.Allow = []IPPrefix{prefix(t, "64:ff9b::/96")}
		c.Deny = []IPPrefix{prefix(t, "8.8.8.8/32")}
	})
	expect(t, denied, "64:ff9b::808:808", refusedBy(deniedEmbedded))
}

func TestLocalUseNAT64PrefixIsNotDecoded(t *testing.T) {
	for _, h := range []string{"64:ff9b:1::1", "64:ff9b:1::7f00:1", "64:ff9b:1:ffff:ffff:ffff:ffff:ffff"} {
		expect(t, &NetPolicy{}, h, refusedBy(rangeRefusal(NetTransition)))
	}
	expect(t, withAllow(t, "64:ff9b:1::/48"), "64:ff9b:1::7f00:1", okAt("64:ff9b:1::7f00:1"))
	expect(t, withAllow(t, "64:ff9b::/96"), "64:ff9b:1::1", refusedBy(rangeRefusal(NetTransition)))
}

func TestSixToFourDecodesBits16To47(t *testing.T) {
	expect(t, &NetPolicy{}, "2002:808:808::", refusedBy(rangeRefusal(NetTransition)))
	outer := withAllow(t, "2002::/16")
	expect(t, outer, "2002:808:808::1", okAt("2002:808:808::1"))
	expect(t, outer, "2002:7f00:1::", refusedBy(via(NetLoopback)))
	expect(t, outer, "2002:7f00:1:ffff::1", refusedBy(via(NetLoopback)))
	expect(t, outer, "2002:a9fe:a9fe::", refusedBy(via(NetMetadata)))
	expect(t, outer, "2002:c0a8:101::", refusedBy(via(NetPrivate)))
	expect(t, outer, "2002:808:808:7f00:1::", okAt("2002:808:808:7f00:1::"))
	expect(t, withAllow(t, "2002::/16", "127.0.0.0/8"), "2002:7f00:1::", okAt("2002:7f00:1::"))
}

func TestIPv4CompatibleAddressesDecodeTheirLowBits(t *testing.T) {
	open := &NetPolicy{}
	expect(t, open, "::7f00:1", refusedBy(rangeRefusal(NetTransition)))
	expect(t, open, "::808:808", refusedBy(rangeRefusal(NetTransition)))
	expect(t, open, "::", refusedBy(alwaysRefusal(NetUnspecified)))
	expect(t, open, "::1", refusedBy(rangeRefusal(NetLoopback)))
	outer := withAllow(t, "::/96")
	expect(t, outer, "::808:808", okAt("::808:808"))
	expect(t, outer, "::7f00:1", refusedBy(via(NetLoopback)))
	expect(t, outer, "::a9fe:a9fe", refusedBy(via(NetMetadata)))
	expect(t, outer, "::", refusedBy(alwaysRefusal(NetUnspecified)))
	expect(t, outer, "::1", refusedBy(rangeRefusal(NetLoopback)))
	expect(t, outer, "::5", refusedBy(newRefusal(RefusedAlways, NetUnspecified, true)))
}

func TestSIITIsDistinctFromTheMappedRange(t *testing.T) {
	open := &NetPolicy{}
	expect(t, open, "::ffff:0:808:808", refusedBy(rangeRefusal(NetTransition)))
	allowed := withAllow(t, "::ffff:0:0:0/96")
	expect(t, allowed, "::ffff:0:808:808", okAt("::ffff:0:808:808"))
	expect(t, allowed, "::ffff:0:7f00:1", refusedBy(via(NetLoopback)))
	expect(t, open, "::ffff:8.8.8.8", okAt("8.8.8.8"))
	expect(t, open, "::ffff:0.0.0.1", refusedBy(alwaysRefusal(NetUnspecified)))
}

func TestTeredoDecodesServerAndInvertedClient(t *testing.T) {
	open := &NetPolicy{}
	const public = "2001:0:808:404:0:0:f7f7:f7f7"
	expect(t, open, public, refusedBy(rangeRefusal(NetTransition)))
	outer := withAllow(t, "2001::/32")
	expect(t, outer, public, okAt(public))
	expect(t, outer, "2001:0:7f00:1:0:0:f7f7:f7f7", refusedBy(via(NetLoopback)))
	expect(t, outer, "2001:0:808:404:0:0:80ff:fffe", refusedBy(via(NetLoopback)))
	expect(t, outer, "2001:0:808:404:0:0:5601:5601", refusedBy(via(NetMetadata)))
	expect(t, outer, "2001:0:808:404:0:0:808:808", refusedBy(newRefusal(RefusedAlways, NetReserved, true)))
	expect(t, withAllow(t, "2001::/23"), public, refusedBy(rangeRefusal(NetTransition)))
	expect(t, withAllow(t, "2001::/32", "127.0.0.1/32"), "2001:0:7f00:1:0:0:f7f7:f7f7", okAt("2001:0:7f00:1:0:0:f7f7:f7f7"))
	expect(t, open, "2001:1::1", refusedBy(rangeRefusal(NetSpecialUse)))
	expect(t, withAllow(t, "2001::/23"), "2001:1::1", okAt("2001:1::1"))
}

func TestRefusalsDescribeThemselvesWithoutData(t *testing.T) {
	_, err := (&NetPolicy{}).Check(ip("127.0.0.1"), 6000)
	text := err.Error()
	if !strings.Contains(text, "loopback") || strings.Contains(text, "127") {
		t.Fatal(text)
	}
	if newRefusal(RefusedPortZero, 0, false).Error() != "port 0" {
		t.Fatal()
	}
	if got := via(NetLoopback).Error(); got != "embedded address blocked (loopback)" {
		t.Fatal(got)
	}
	if got := deniedPlain.Error(); got != "address denied by rule" {
		t.Fatal(got)
	}
	if got := alwaysRefusal(NetMulticast).Error(); got != "address never-allowed (multicast)" {
		t.Fatal(got)
	}
	var r NetRefusal
	if !errors.As(err, &r) || r.Kind() != RefusedRange || r.Class() != NetLoopback || r.Embedded() {
		t.Fatal(r)
	}
}

func TestInvalidAddressesAreRefused(t *testing.T) {
	if _, err := (&NetPolicy{}).Check(netip.Addr{}, 6000); err != newRefusal(RefusedInvalidAddr, 0, false) {
		t.Fatal(err)
	}
	var nilPolicy *NetPolicy
	if _, err := nilPolicy.Check(ip("8.8.8.8"), 6000); err != nil {
		t.Fatal(err)
	}
}

func TestEveryRefusalRoundTripsThroughItsByte(t *testing.T) {
	for k := RefusedPortZero; k <= RefusedInvalidAddr; k++ {
		for c := NetUnspecified; c <= NetTransition; c++ {
			for _, e := range []bool{false, true} {
				r := newRefusal(k, c, e)
				if r.Kind() != k || r.Class() != c || r.Embedded() != e {
					t.Fatal(k, c, e)
				}
			}
		}
	}
}
