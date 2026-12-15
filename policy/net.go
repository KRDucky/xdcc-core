// SPDX-License-Identifier: GPL-3.0-or-later

package policy

import "net/netip"

// MaxRules is the most rules in either list.
const MaxRules = 256

// firstUnprivilegedPort: ports below this need AllowLowPorts.
const firstUnprivilegedPort = 1024

// u128 is a 128-bit unsigned value. IPv4 addresses use the low 32 bits.
type u128 struct{ hi, lo uint64 }

func (a u128) xor(b u128) u128 { return u128{a.hi ^ b.hi, a.lo ^ b.lo} }
func (a u128) and(b u128) u128 { return u128{a.hi & b.hi, a.lo & b.lo} }
func (a u128) not() u128       { return u128{^a.hi, ^a.lo} }
func (a u128) isZero() bool    { return a.hi == 0 && a.lo == 0 }

// shr shifts right by n; a shift of 128 or more gives zero.
func (a u128) shr(n uint) u128 {
	switch {
	case n >= 128:
		return u128{}
	case n >= 64:
		return u128{0, a.hi >> (n - 64)}
	case n == 0:
		return a
	default:
		return u128{a.hi >> n, a.lo>>n | a.hi<<(64-n)}
	}
}

// low32 returns bits shift to shift+31.
func (a u128) low32(shift uint) uint32 { return uint32(a.shr(shift).lo) }

func width(wide bool) uint {
	if wide {
		return 128
	}
	return 32
}

// hostMask returns the low bits that a prefix of length leaves free.
func hostMask(wide bool, length uint8) u128 {
	return u128{^uint64(0), ^uint64(0)}.shr(128 - width(wide) + uint(length))
}

func inPrefix(base u128, length uint8, wide bool, value u128) bool {
	return base.xor(value).and(hostMask(wide, length).not()).isZero()
}

// split returns the family-independent form of a valid, unmapped address.
func split(addr netip.Addr) (bool, u128) {
	if addr.Is4() {
		b := addr.As4()
		return false, u128{0, uint64(b[0])<<24 | uint64(b[1])<<16 | uint64(b[2])<<8 | uint64(b[3])}
	}
	b := addr.As16()
	var v u128
	for i := range 8 {
		v.hi = v.hi<<8 | uint64(b[i])
		v.lo = v.lo<<8 | uint64(b[i+8])
	}
	return true, v
}

func join(wide bool, v u128) netip.Addr {
	if !wide {
		x := uint32(v.lo)
		return netip.AddrFrom4([4]byte{byte(x >> 24), byte(x >> 16), byte(x >> 8), byte(x)})
	}
	var b [16]byte
	for i := range 8 {
		b[7-i] = byte(v.hi >> (8 * i))
		b[15-i] = byte(v.lo >> (8 * i))
	}
	return netip.AddrFrom16(b)
}

// NetClass is the kind of destination a range describes.
type NetClass uint8

const (
	// NetUnspecified is 0.0.0.0/8 and ::/128.
	NetUnspecified NetClass = iota
	// NetMulticast is 224.0.0.0/4 and ff00::/8.
	NetMulticast
	// NetReserved is 240.0.0.0/4, which includes the broadcast address.
	NetReserved
	// NetLoopback is 127.0.0.0/8 and ::1/128.
	NetLoopback
	// NetPrivate is the private, unique-local and carrier-grade NAT ranges.
	NetPrivate
	// NetLinkLocal is the IPv4 and IPv6 link-local ranges, and deprecated
	// site-local.
	NetLinkLocal
	// NetMetadata is cloud metadata hosts. Best-effort, not exhaustive.
	NetMetadata
	// NetSpecialUse is special-use, benchmarking and documentation ranges.
	NetSpecialUse
	// NetTransition is ranges that translate or tunnel IPv4.
	NetTransition
)

// String returns a short fixed name.
func (c NetClass) String() string {
	switch c {
	case NetUnspecified:
		return "unspecified"
	case NetMulticast:
		return "multicast"
	case NetReserved:
		return "reserved"
	case NetLoopback:
		return "loopback"
	case NetPrivate:
		return "private"
	case NetLinkLocal:
		return "link-local"
	case NetMetadata:
		return "metadata"
	case NetSpecialUse:
		return "special-use"
	case NetTransition:
		return "transition"
	default:
		return "invalid"
	}
}

// decodeKind says how a transition range embeds an IPv4 address.
type decodeKind uint8

const (
	decodeNone decodeKind = iota
	// decodeLow32 is bits 96 to 127.
	decodeLow32
	// decodeSixToFour is bits 16 to 47 (RFC 3056).
	decodeSixToFour
	// decodeTeredo is the server in bits 32 to 63, and the client in bits 96
	// to 127 inverted (RFC 4380).
	decodeTeredo
)

type entry struct {
	base   u128
	length uint8
	class  NetClass
	// always: refused whatever the configuration says.
	always bool
	decode decodeKind
}

func v4(a, b, c, d byte, length uint8, class NetClass) entry {
	return entry{base: u128{0, uint64(a)<<24 | uint64(b)<<16 | uint64(c)<<8 | uint64(d)}, length: length, class: class}
}

func v4Always(a byte, length uint8, class NetClass) entry {
	e := v4(a, 0, 0, 0, length, class)
	e.always = true
	return e
}

func v6With(segments [8]uint16, length uint8, class NetClass, always bool, decode decodeKind) entry {
	var base u128
	for i := range 4 {
		base.hi = base.hi<<16 | uint64(segments[i])
		base.lo = base.lo<<16 | uint64(segments[i+4])
	}
	return entry{base: base, length: length, class: class, always: always, decode: decode}
}

func v6(segments [8]uint16, length uint8, class NetClass) entry {
	return v6With(segments, length, class, false, decodeNone)
}

func v6Transition(segments [8]uint16, length uint8, decode decodeKind) entry {
	return v6With(segments, length, NetTransition, false, decode)
}

var builtinV4 = [...]entry{
	v4Always(0, 8, NetUnspecified),
	v4Always(224, 4, NetMulticast),
	v4Always(240, 4, NetReserved),
	v4(127, 0, 0, 0, 8, NetLoopback),
	v4(10, 0, 0, 0, 8, NetPrivate),
	v4(172, 16, 0, 0, 12, NetPrivate),
	v4(192, 168, 0, 0, 16, NetPrivate),
	v4(100, 64, 0, 0, 10, NetPrivate),
	v4(169, 254, 0, 0, 16, NetLinkLocal),
	v4(169, 254, 169, 254, 32, NetMetadata),
	v4(100, 100, 100, 200, 32, NetMetadata),
	v4(192, 0, 0, 0, 24, NetSpecialUse),
	v4(192, 0, 2, 0, 24, NetSpecialUse),
	v4(198, 18, 0, 0, 15, NetSpecialUse),
	v4(198, 51, 100, 0, 24, NetSpecialUse),
	v4(203, 0, 113, 0, 24, NetSpecialUse),
	v4(192, 88, 99, 0, 24, NetSpecialUse),
}

var builtinV6 = [...]entry{
	v6With([8]uint16{}, 128, NetUnspecified, true, decodeNone),
	v6With([8]uint16{0xff00}, 8, NetMulticast, true, decodeNone),
	v6([8]uint16{0, 0, 0, 0, 0, 0, 0, 1}, 128, NetLoopback),
	v6([8]uint16{0xfc00}, 7, NetPrivate),
	v6([8]uint16{0xfe80}, 10, NetLinkLocal),
	v6([8]uint16{0xfec0}, 10, NetLinkLocal),
	v6([8]uint16{0xfd00, 0x0ec2, 0, 0, 0, 0, 0, 0x0254}, 128, NetMetadata),
	v6([8]uint16{0xfd20, 0x00ce, 0, 0, 0, 0, 0, 0x0254}, 128, NetMetadata),
	v6([8]uint16{0x2001, 0x0db8}, 32, NetSpecialUse),
	v6([8]uint16{0x0100}, 64, NetSpecialUse),
	v6([8]uint16{0x0100, 0, 0, 1}, 64, NetSpecialUse),
	v6([8]uint16{0x2001}, 23, NetSpecialUse),
	v6([8]uint16{0x3fff}, 20, NetSpecialUse),
	v6([8]uint16{0x5f00}, 16, NetSpecialUse),
	v6Transition([8]uint16{0x0064, 0xff9b}, 96, decodeLow32),
	v6Transition([8]uint16{0x0064, 0xff9b, 1}, 48, decodeNone),
	v6Transition([8]uint16{0x2002}, 16, decodeSixToFour),
	v6Transition([8]uint16{}, 96, decodeLow32),
	// IPv4-translated (SIIT), ::ffff:0:a.b.c.d. This is not the mapped range.
	v6Transition([8]uint16{0, 0, 0, 0, 0xffff}, 96, decodeLow32),
	v6Transition([8]uint16{0x2001}, 32, decodeTeredo),
}

// outsideGlobalUnicast covers IPv6 outside 2000::/3 that has no narrower entry.
// IANA assigns no global unicast there, so such an address is never treated as
// public. This also catches the neighbours of the NAT64 prefixes. Its length is
// the /3 of the space it complements, so an allow rule must be at least that
// specific.
var outsideGlobalUnicast = v6([8]uint16{}, 3, NetSpecialUse)

// lookup returns the most specific built-in entry holding value, or nil. On a
// tie the later entry wins, as Rust's max_by_key does.
func lookup(wide bool, value u128) *entry {
	table := builtinV4[:]
	if wide {
		table = builtinV6[:]
	}
	var best *entry
	for i := range table {
		e := &table[i]
		if inPrefix(e.base, e.length, wide, value) && (best == nil || e.length >= best.length) {
			best = e
		}
	}
	if best == nil && wide && value.hi>>61 != 0b001 {
		best = &outsideGlobalUnicast
	}
	return best
}

// embedded decodes the IPv4 addresses a transition entry embeds in value.
func embedded(e *entry, value u128) (addrs [2]uint32, n int) {
	switch e.decode {
	case decodeLow32:
		return [2]uint32{value.low32(0)}, 1
	case decodeSixToFour:
		return [2]uint32{value.low32(80)}, 1
	case decodeTeredo:
		return [2]uint32{value.low32(64), ^value.low32(0)}, 2
	default:
		return addrs, 0
	}
}

// PrefixErrorKind says why an [IPPrefix] was refused.
type PrefixErrorKind uint8

const (
	// PrefixTooLong: the length exceeds the family maximum.
	PrefixTooLong PrefixErrorKind = iota
	// PrefixHostBits: the address has bits set beyond the prefix length.
	PrefixHostBits
	// PrefixStraddlesMapped: a short IPv6 prefix would contain ::ffff:0:0/96.
	// Addresses are canonicalised first, so such a rule could never match the
	// mapped addresses it appears to cover.
	PrefixStraddlesMapped
	// PrefixInvalidAddr: the address is the zero netip.Addr. Go only.
	PrefixInvalidAddr
)

// String returns the Rust variant name.
func (k PrefixErrorKind) String() string {
	switch k {
	case PrefixTooLong:
		return "TooLong"
	case PrefixHostBits:
		return "HostBits"
	case PrefixStraddlesMapped:
		return "StraddlesMapped"
	case PrefixInvalidAddr:
		return "InvalidAddr"
	default:
		return "Invalid"
	}
}

// PrefixError reports why an [IPPrefix] was refused.
type PrefixError struct {
	// Kind says what is wrong.
	Kind PrefixErrorKind
}

// Error matches the Rust Display text.
func (e PrefixError) Error() string {
	switch e.Kind {
	case PrefixTooLong:
		return "prefix length exceeds the address size"
	case PrefixHostBits:
		return "address has bits set beyond the prefix"
	case PrefixStraddlesMapped:
		return "IPv6 prefix contains the IPv4-mapped range"
	case PrefixInvalidAddr:
		return "prefix address is not valid"
	default:
		return "invalid prefix"
	}
}

// IPPrefix is an address prefix such as 10.0.0.0/8.
//
// An IPv6 prefix of at least 96 bits inside ::ffff:0:0/96 becomes the IPv4
// prefix it stands for, so ::ffff:10.0.0.0/104 equals 10.0.0.0/8. Values are
// comparable with ==. The zero value is 0.0.0.0/0.
type IPPrefix struct {
	wide   bool
	bits   u128
	length uint8
}

// mapped is ::ffff:0:0 as a number.
var mapped = u128{0, 0xffff << 32}

// NewIPPrefix builds a prefix, refusing a length over the family maximum and
// any host bits. An IPv6 zone is ignored.
func NewIPPrefix(addr netip.Addr, length uint8) (IPPrefix, error) {
	if !addr.IsValid() {
		return IPPrefix{}, PrefixError{PrefixInvalidAddr}
	}
	wide, value := split(addr.WithZone(""))
	if uint(length) > width(wide) {
		return IPPrefix{}, PrefixError{PrefixTooLong}
	}
	if !value.and(hostMask(wide, length)).isZero() {
		return IPPrefix{}, PrefixError{PrefixHostBits}
	}
	if wide {
		if length >= 96 && value.hi == 0 && value.lo>>32 == 0xffff {
			return IPPrefix{bits: u128{0, value.lo & 0xffff_ffff}, length: length - 96}, nil
		}
		if length < 96 && inPrefix(value, length, true, mapped) {
			return IPPrefix{}, PrefixError{PrefixStraddlesMapped}
		}
	}
	return IPPrefix{wide: wide, bits: value, length: length}, nil
}

// Addr returns the network address, in canonical form.
func (p IPPrefix) Addr() netip.Addr { return join(p.wide, p.bits) }

// Len returns the prefix length, in the canonical family.
func (p IPPrefix) Len() uint8 { return p.length }

// IsEmpty reports a zero-length prefix, which holds every address of its
// family.
func (p IPPrefix) IsEmpty() bool { return p.length == 0 }

// Prefix returns the prefix as a netip.Prefix.
func (p IPPrefix) Prefix() netip.Prefix { return netip.PrefixFrom(p.Addr(), int(p.length)) }

// String returns the prefix in CIDR notation.
func (p IPPrefix) String() string { return p.Prefix().String() }

func (p IPPrefix) contains(wide bool, value u128) bool {
	return p.wide == wide && inPrefix(p.bits, p.length, wide, value)
}

// NetPolicyConfig is the configuration of a [NetPolicy]. The zero value is the
// default: nothing relaxed and no rules.
type NetPolicyConfig struct {
	// AllowPrivateDestinations clears the private class, and nothing else.
	AllowPrivateDestinations bool
	// AllowLowPorts permits ports 1 to 1023.
	AllowLowPorts bool
	// Deny rules are always refused, and always beat Allow.
	Deny []IPPrefix
	// Allow rules clear a built-in range if the rule is at least as long as
	// the range.
	Allow []IPPrefix
}

// NetPolicyErrorKind says why a [NetPolicyConfig] was refused.
type NetPolicyErrorKind uint8

const (
	// NetTooManyDenyRules: more than MaxRules deny rules.
	NetTooManyDenyRules NetPolicyErrorKind = iota
	// NetTooManyAllowRules: more than MaxRules allow rules.
	NetTooManyAllowRules
)

// String returns the Rust variant name.
func (k NetPolicyErrorKind) String() string {
	switch k {
	case NetTooManyDenyRules:
		return "TooManyDenyRules"
	case NetTooManyAllowRules:
		return "TooManyAllowRules"
	default:
		return "Invalid"
	}
}

// NetPolicyError reports why a [NetPolicyConfig] was refused.
type NetPolicyError struct {
	// Kind says what is wrong.
	Kind NetPolicyErrorKind
}

// Error matches the Rust Display text.
func (e NetPolicyError) Error() string {
	switch e.Kind {
	case NetTooManyDenyRules:
		return "too many deny rules"
	case NetTooManyAllowRules:
		return "too many allow rules"
	default:
		return "invalid network policy"
	}
}

// NetRefusalKind says why a destination was refused.
type NetRefusalKind uint8

const (
	// RefusedPortZero: the port is 0.
	RefusedPortZero NetRefusalKind = iota
	// RefusedLowPort: the port is below 1024 and low ports are not allowed.
	RefusedLowPort
	// RefusedAlways: a range no setting can open. Class names it.
	RefusedAlways
	// RefusedDenied: an explicit deny rule matched.
	RefusedDenied
	// RefusedRange: a built-in range matched and nothing cleared it. Class
	// names it.
	RefusedRange
	// RefusedInvalidAddr: the address is the zero netip.Addr. Go only.
	RefusedInvalidAddr
)

// String returns the Rust variant name.
func (k NetRefusalKind) String() string {
	switch k {
	case RefusedPortZero:
		return "PortZero"
	case RefusedLowPort:
		return "LowPort"
	case RefusedAlways:
		return "Always"
	case RefusedDenied:
		return "Denied"
	case RefusedRange:
		return "Range"
	case RefusedInvalidAddr:
		return "InvalidAddr"
	default:
		return "Invalid"
	}
}

// NetRefusal reports why a destination was refused. It holds no data from the
// offer.
//
// The kind, class and embedded flag are packed into one byte behind accessor
// methods, unlike the Kind field of other error types here: a one-byte value
// becomes an error without allocating, which keeps [NetPolicy.Check]
// allocation-free as the Rust implementation was. Values are comparable with ==.
type NetRefusal struct {
	code uint8
}

func newRefusal(kind NetRefusalKind, class NetClass, embedded bool) NetRefusal {
	code := uint8(kind)&7 | (uint8(class)&15)<<3
	if embedded {
		code |= 1 << 7
	}
	return NetRefusal{code}
}

// Kind says what refused the destination.
func (r NetRefusal) Kind() NetRefusalKind { return NetRefusalKind(r.code & 7) }

// Class is the range's class, for RefusedAlways and RefusedRange. It is
// meaningless for other kinds.
func (r NetRefusal) Class() NetClass { return NetClass(r.code >> 3 & 15) }

// Embedded reports that the refused address was decoded from a transition
// address, for RefusedAlways, RefusedDenied and RefusedRange.
func (r NetRefusal) Embedded() bool { return r.code&(1<<7) != 0 }

// Error matches the Rust Display text.
func (r NetRefusal) Error() string {
	var what string
	hasClass := true
	switch r.Kind() {
	case RefusedPortZero:
		return "port 0"
	case RefusedLowPort:
		return "port below 1024"
	case RefusedInvalidAddr:
		return "address is not valid"
	case RefusedAlways:
		what = "never-allowed"
	case RefusedDenied:
		what, hasClass = "denied by rule", false
	case RefusedRange:
		what = "blocked"
	default:
		return "refused"
	}
	place := "address"
	if r.Embedded() {
		place = "embedded address"
	}
	if hasClass {
		return place + " " + what + " (" + r.Class().String() + ")"
	}
	return place + " " + what
}

// ApprovedAddr is a destination that passed [NetPolicy.Check].
//
// This is a decision about one endpoint at one moment. It does not
// authenticate the peer, and the future net layer must call Check again
// immediately before connecting. Only Check builds a non-zero one: its fields
// are unexported. Parsing an offer never produces one.
//
// The zero value is invalid: IsZero reports it, Addr returns the invalid
// netip.Addr, Port returns 0 and AddrPort returns an invalid netip.AddrPort.
// Every later API that accepts an ApprovedAddr must refuse the zero value.
type ApprovedAddr struct {
	ip   netip.Addr
	port uint16
}

// IsZero reports whether a is the invalid zero value.
func (a ApprovedAddr) IsZero() bool { return !a.ip.IsValid() || a.port == 0 }

// Addr returns the canonical address, with no zone.
func (a ApprovedAddr) Addr() netip.Addr {
	if a.IsZero() {
		return netip.Addr{}
	}
	return a.ip
}

// Port returns the port, which is never 0 for a non-zero value.
func (a ApprovedAddr) Port() uint16 {
	if a.IsZero() {
		return 0
	}
	return a.port
}

// AddrPort returns the address and port together.
func (a ApprovedAddr) AddrPort() netip.AddrPort {
	if a.IsZero() {
		return netip.AddrPort{}
	}
	return netip.AddrPortFrom(a.ip, a.port)
}

// String returns the address and port, or "invalid" for the zero value.
func (a ApprovedAddr) String() string {
	if a.IsZero() {
		return "invalid"
	}
	return a.AddrPort().String()
}

// NetPolicy is a validated destination policy. The zero value is the default
// policy.
type NetPolicy struct {
	allowPrivate bool
	allowLow     bool
	deny         []IPPrefix
	allow        []IPPrefix
}

// NewNetPolicy validates a configuration and keeps a copy of its rules.
func NewNetPolicy(config NetPolicyConfig) (*NetPolicy, error) {
	if len(config.Deny) > MaxRules {
		return nil, NetPolicyError{NetTooManyDenyRules}
	}
	if len(config.Allow) > MaxRules {
		return nil, NetPolicyError{NetTooManyAllowRules}
	}
	return &NetPolicy{
		allowPrivate: config.AllowPrivateDestinations,
		allowLow:     config.AllowLowPorts,
		deny:         append([]IPPrefix(nil), config.Deny...),
		allow:        append([]IPPrefix(nil), config.Allow...),
	}, nil
}

// Config returns a copy of the configuration.
func (p *NetPolicy) Config() NetPolicyConfig {
	if p == nil {
		return NetPolicyConfig{}
	}
	return NetPolicyConfig{
		AllowPrivateDestinations: p.allowPrivate,
		AllowLowPorts:            p.allowLow,
		Deny:                     append([]IPPrefix(nil), p.deny...),
		Allow:                    append([]IPPrefix(nil), p.allow...),
	}
}

type candidate struct {
	wide     bool
	value    u128
	embedded bool
}

// Check decides whether addr:port may be connected to.
//
// The order of the checks is described in the package documentation. An IPv6
// zone is ignored, and the approved address has none. The zero netip.Addr is
// refused with RefusedInvalidAddr. The error is a [NetRefusal]. A nil policy
// is the default policy. This allocates nothing.
func (p *NetPolicy) Check(addr netip.Addr, port uint16) (ApprovedAddr, error) {
	if p == nil {
		p = &NetPolicy{}
	}
	if !addr.IsValid() {
		return ApprovedAddr{}, newRefusal(RefusedInvalidAddr, 0, false)
	}
	addr = addr.WithZone("").Unmap()
	if port == 0 {
		return ApprovedAddr{}, newRefusal(RefusedPortZero, 0, false)
	}
	if port < firstUnprivilegedPort && !p.allowLow {
		return ApprovedAddr{}, newRefusal(RefusedLowPort, 0, false)
	}

	wide, value := split(addr)
	var candidates [3]candidate
	candidates[0] = candidate{wide, value, false}
	count := 1
	if e := lookup(wide, value); e != nil && !e.always {
		decoded, n := embedded(e, value)
		for _, ip := range decoded[:n] {
			candidates[count] = candidate{false, u128{0, uint64(ip)}, true}
			count++
		}
	}
	list := candidates[:count]

	for _, c := range list {
		if e := lookup(c.wide, c.value); e != nil && e.always {
			return ApprovedAddr{}, newRefusal(RefusedAlways, e.class, c.embedded)
		}
	}
	for _, c := range list {
		for _, rule := range p.deny {
			if rule.contains(c.wide, c.value) {
				return ApprovedAddr{}, newRefusal(RefusedDenied, 0, c.embedded)
			}
		}
	}
	for _, c := range list {
		if e := lookup(c.wide, c.value); e != nil && !p.cleared(e, c.wide, c.value) {
			return ApprovedAddr{}, newRefusal(RefusedRange, e.class, c.embedded)
		}
	}
	return ApprovedAddr{ip: addr, port: port}, nil
}

func (p *NetPolicy) cleared(e *entry, wide bool, value u128) bool {
	if e.class == NetPrivate && p.allowPrivate {
		return true
	}
	for _, rule := range p.allow {
		if rule.length >= e.length && rule.contains(wide, value) {
			return true
		}
	}
	return false
}
