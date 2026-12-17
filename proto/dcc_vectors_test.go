// SPDX-License-Identifier: GPL-3.0-or-later

// The executable vectors from docs/research/offer_parser_check.py, with exact
// outcomes, plus cases from PROTOCOL_SPEC.md §7 and §9.

package proto_test

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/KRDucky/xdcc-core/proto"
)

const vA = "3232235777"

var (
	vShort = proto.NewLineContext(100)
	vNear  = proto.NewLineContext(480)
)

func dccBody(args []byte, kind string, closed bool) []byte {
	body := append([]byte("\x01DCC "+kind+" "), args...)
	if closed {
		body = append(body, 1)
	}
	return body
}

func parseKind(err error) (proto.DCCParseErrorKind, bool) {
	var e *proto.DCCParseError
	if errors.As(err, &e) {
		return e.Kind, true
	}
	return 0, false
}

func mustCtcpX(t *testing.T, body []byte, line proto.LineContext) proto.CTCP {
	t.Helper()
	c, err := proto.ParseCTCP(body, line)
	if err != nil {
		t.Fatalf("%q: %v", body, err)
	}
	return c
}

func offerWith(t *testing.T, args []byte, closed bool, line proto.LineContext) (proto.DCCOffer, error) {
	t.Helper()
	m, err := proto.ParseDCC(mustCtcpX(t, dccBody(args, "SEND", closed), line), proto.ReplyTailNone)
	if err != nil {
		return proto.DCCOffer{}, err
	}
	if m.Kind != proto.DCCMessageSend {
		t.Fatalf("not an offer: %v", m.Kind)
	}
	return m.Offer, nil
}

func offerOf(t *testing.T, args string) (proto.DCCOffer, error) {
	t.Helper()
	return offerWith(t, []byte(args), true, vShort)
}

type vShape int

const (
	shStandard vShape = iota
	shPassive
	shLegacy
)

// want mirrors the Python vector tuple: shape, name, address, port, size, token.
type want struct {
	shape   vShape
	name    string
	addr    string // "" for none
	port    uint16
	size    uint64
	hasSize bool
	token   string // "" for none
}

func std(name, addr string, port uint16, size uint64) want {
	return want{shStandard, name, addr, port, size, true, ""}
}

func pas(name, addr string, size uint64, token string) want {
	return want{shPassive, name, addr, 0, size, true, token}
}

func leg(name, addr string, port uint16) want { return want{shLegacy, name, addr, port, 0, false, ""} }

func accepted(t *testing.T, args string, w want) {
	t.Helper()
	o, err := offerOf(t, args)
	if err != nil {
		t.Fatalf("%s: %v", args, err)
	}
	var got want
	got.name = string(o.WireName.Name())
	got.size, got.hasSize = o.Size, o.HasSize
	switch o.Endpoint.Kind {
	case proto.EndpointActive:
		got.shape = shLegacy
		if o.HasSize {
			got.shape = shStandard
		}
		got.addr, got.port = o.Endpoint.Addr.String(), o.Endpoint.Port
	case proto.EndpointPassive:
		got.shape = shPassive
		if o.Endpoint.Addr.IsValid() {
			got.addr = o.Endpoint.Addr.String()
		}
		got.token = string(o.Endpoint.Token.Bytes())
	}
	if w.addr != "" {
		w.addr = netip.MustParseAddr(w.addr).String()
	}
	if got != w {
		t.Fatalf("%s: got %+v, want %+v", args, got, w)
	}
}

func refused(t *testing.T, args string, w proto.DCCParseErrorKind) {
	t.Helper()
	_, err := offerOf(t, args)
	if k, ok := parseKind(err); !ok || k != w {
		t.Fatalf("%s: got %v, want %v", args, err, w)
	}
}

func TestAllThirtyFiveResearchVectors(t *testing.T) {
	ip := "192.168.1.1"
	accepted(t, "file.bin "+vA+" 5000 1024", std("file.bin", ip, 5000, 1024))
	accepted(t, "\"a b.bin\" "+vA+" 5000 1024", std("a b.bin", ip, 5000, 1024))
	accepted(t, "a b.bin "+vA+" 5000 1024", std("a b.bin", ip, 5000, 1024))
	accepted(t, "report 2024 "+vA+" 5000 1024", std("report 2024", ip, 5000, 1024))
	accepted(t, "f.bin "+vA+" 5000 99999999999", std("f.bin", ip, 5000, 99_999_999_999))
	accepted(t, "f.bin "+vA+" 5000 0", std("f.bin", ip, 5000, 0))
	accepted(t, "f.bin 2001:db8::1 5000 1024", std("f.bin", "2001:db8::1", 5000, 1024))
	accepted(t, "f.bin 192.168.1.1 5000 1024", std("f.bin", ip, 5000, 1024))
	accepted(t, "f.bin  "+vA+"   5000 1024 ", std("f.bin", ip, 5000, 1024))
	accepted(t, "file.bin 199 0 1024 77", pas("file.bin", "", 1024, "77"))
	accepted(t, "a b.bin 199 0 1024 77", pas("a b.bin", "", 1024, "77"))
	accepted(t, "\"a b.bin\" "+vA+" 0 1024 ab-7", pas("a b.bin", ip, 1024, "ab-7"))
	accepted(t, "f.bin "+vA+" 5000", leg("f.bin", ip, 5000))
	accepted(t, "\"a b.bin\" "+vA+" 5000", leg("a b.bin", ip, 5000))

	refused(t, "f.bin "+vA+" 70000 1024", proto.DCCParseBadPort)
	refused(t, "f.bin "+vA+" -5000 1024", proto.DCCParseBadPort)
	refused(t, "f.bin "+vA+" 5000 -1", proto.DCCParseBadSize)
	refused(t, "f.bin "+vA+" 5000 +1", proto.DCCParseBadSize)
	refused(t, "f.bin "+vA+" 5000 18446744073709551616", proto.DCCParseBadSize)
	refused(t, "f.bin "+vA+" 5000 1k", proto.DCCParseBadSize)
	refused(t, "f.bin "+vA+" abc 1024", proto.DCCParseBadPort)
	refused(t, "f.bin 4294967296 5000 1024", proto.DCCParseBadAddress)
	refused(t, "f.bin 999.1.1.1 5000 1024", proto.DCCParseBadAddress)
	refused(t, "f.bin host.example 5000 1024", proto.DCCParseBadAddress)
	refused(t, "f.bin 5000 1024 77", proto.DCCParseImplausibleAddress)
	refused(t, "f.bin "+vA+" 5000 1024 77", proto.DCCParseImplausibleAddress)
	refused(t, "\"f.bin\" "+vA+" 5000 1024 77", proto.DCCParseUnexpectedToken)
	refused(t, "f.bin "+vA+" 0 1024", proto.DCCParsePortZeroWithoutToken)
	refused(t, "a b.bin "+vA+" 5000", proto.DCCParseBadPort)
	refused(t, "report 2024 "+vA+" 5000", proto.DCCParseBadPort)
	refused(t, "f.bin "+vA, proto.DCCParseTooFewFields)
	refused(t, "\"a b.bin "+vA+" 5000 1024", proto.DCCParseUnterminatedQuote)
	refused(t, "\"\" "+vA+" 5000 1024", proto.DCCParseEmptyName)
	refused(t, "f.bin 199 0 1024 "+strings.Repeat("x", 65), proto.DCCParseBadToken)
	refused(t, "f.bin 199 0 -1 77", proto.DCCParseBadSize)
}

func refusedWith(t *testing.T, args string, closed bool, line proto.LineContext, w proto.DCCParseErrorKind) {
	t.Helper()
	_, err := offerWith(t, []byte(args), closed, line)
	if k, ok := parseKind(err); !ok || k != w {
		t.Fatalf("%s: got %v, want %v", args, err, w)
	}
}

func TestResearchTruncationRules(t *testing.T) {
	refusedWith(t, "f.bin "+vA+" 5000", false, vShort, proto.DCCParseSuspectedTruncation)
	refusedWith(t, "f.bin "+vA+" 5000 10", false, vNear, proto.DCCParseSuspectedTruncation)
	o, err := offerWith(t, []byte("f.bin "+vA+" 5000 1024"), false, vShort)
	if err != nil || !o.HasSize || o.Size != 1024 {
		t.Fatal(err)
	}
}

func TestTruncationAppliesToEachShapeAndOnlyWithoutTheDelimiter(t *testing.T) {
	for _, args := range []string{"f.bin " + vA + " 5000 1024", "f.bin 199 0 1024 77"} {
		if _, err := offerWith(t, []byte(args), false, vShort); err != nil {
			t.Fatal(args, err)
		}
		refusedWith(t, args, false, vNear, proto.DCCParseSuspectedTruncation)
		if _, err := offerWith(t, []byte(args), true, vNear); err != nil {
			t.Fatal(args, err)
		}
	}
	if _, err := offerWith(t, []byte("\"f.bin\" "+vA+" 5000"), true, vNear); err != nil {
		t.Fatal(err)
	}
}

func TestAFieldErrorOutranksSuspectedTruncation(t *testing.T) {
	refusedWith(t, "f.bin "+vA+" 70000 1024", false, vNear, proto.DCCParseBadPort)
}

func TestWireNameKeepsQuotesAndInternalSpacesExactly(t *testing.T) {
	q, err := offerOf(t, "\"a  b.bin\" "+vA+" 5000 1024")
	if err != nil || string(q.WireName.Bytes()) != "\"a  b.bin\"" || string(q.WireName.Name()) != "a  b.bin" || !q.WireName.IsQuoted() {
		t.Fatal(err)
	}
	p, err := offerOf(t, "  a   b  c.bin  "+vA+" 5000 1024")
	if err != nil || string(p.WireName.Bytes()) != "a   b  c.bin" || p.WireName.IsQuoted() {
		t.Fatal(err)
	}
}

func TestNonUTF8NamesSurvive(t *testing.T) {
	o, err := offerWith(t, []byte("caf\xe9 \xff.bin 3232235777 5000 1024"), true, vShort)
	if err != nil || string(o.WireName.Bytes()) != "caf\xe9 \xff.bin" {
		t.Fatal(err)
	}
	o, err = offerWith(t, []byte("\"\xfe\xff\" 3232235777 5000 1024"), true, vShort)
	if err != nil || string(o.WireName.Bytes()) != "\"\xfe\xff\"" {
		t.Fatal(err)
	}
}

func TestClosingQuoteIsTheLastQuoteFollowedByASpace(t *testing.T) {
	o, err := offerOf(t, "\"a\" b\" "+vA+" 5000 1024")
	if err != nil || string(o.WireName.Name()) != "a\" b" {
		t.Fatal(err)
	}
	refused(t, "\" "+vA+" 5000 1024", proto.DCCParseUnterminatedQuote)
	refused(t, "\"name\"", proto.DCCParseUnterminatedQuote)
}

func TestQuotedTailCounts(t *testing.T) {
	for _, args := range []string{"\"f\" 1", "\"f\" 1 2 3 4 5", "\"f\" 1 2 3 4 5 6 7 8 9", "\"\" 1 2 3 4 5"} {
		refused(t, args, proto.DCCParseBadFieldCount)
	}
}

func TestZeroValuedPortSelectsPassiveInAnySpelling(t *testing.T) {
	accepted(t, "f 199 00 5 t", pas("f", "", 5, "t"))
	accepted(t, "\"f\" 199 000 5 t", pas("f", "", 5, "t"))
}

func TestAZeroLongerThanANumberIsNotZeroValued(t *testing.T) {
	zeros := strings.Repeat("0", 21)
	refused(t, "\"f\" "+vA+" "+zeros+" 5 t", proto.DCCParseUnexpectedToken)
	refused(t, "f "+vA+" "+zeros+" 5", proto.DCCParseBadPort)
}

func TestNumbersMayHaveLeadingZerosUpToTwentyDigits(t *testing.T) {
	accepted(t, "f 192.168.1.1 05000 001", std("f", "192.168.1.1", 5000, 1))
	refused(t, "f "+vA+" 5000 "+strings.Repeat("0", 20)+"1", proto.DCCParseBadSize)
	accepted(t, "f "+vA+" 65535 18446744073709551615", std("f", "192.168.1.1", 65535, 1<<64-1))
}

func TestValidationOrderDecidesTheReportedError(t *testing.T) {
	// Standard and legacy: port zero, port, address, implausible address, size.
	refused(t, "f host 0 -1", proto.DCCParsePortZeroWithoutToken)
	refused(t, "f host abc -1", proto.DCCParseBadPort)
	refused(t, "f host 5000 -1", proto.DCCParseBadAddress)
	refused(t, "f 5 5000 -1", proto.DCCParseImplausibleAddress)
	refused(t, "f "+vA+" 5000 -1", proto.DCCParseBadSize)
	// Passive: address, token, size.
	refused(t, "f host 0 -1 "+strings.Repeat("x", 65), proto.DCCParseBadAddress)
	refused(t, "f 199 0 -1 "+strings.Repeat("x", 65), proto.DCCParseBadToken)
	refused(t, "f 199 0 -1 ok", proto.DCCParseBadSize)
}

func TestAddressesAreParsedAsUntrustedLiterals(t *testing.T) {
	accepted(t, "f 4294967295 5 1", std("f", "255.255.255.255", 5, 1))
	accepted(t, "f 16777216 5 1", std("f", "1.0.0.0", 5, 1))
	// An IPv4-mapped literal is the IPv4 address it maps (GO_PORT.md GD-13),
	// so it gets the same 0.0.0.0/8 checks.
	accepted(t, "f ::ffff:8.8.8.8 5 1", std("f", "8.8.8.8", 5, 1))
	accepted(t, "f ::FFFF:808:808 5 1", std("f", "8.8.8.8", 5, 1))
	refused(t, "f ::ffff:0.0.19.136 5000 100", proto.DCCParseImplausibleAddress)
	accepted(t, "f ::ffff:0.0.0.199 0 100 77", pas("f", "", 100, "77"))
	accepted(t, "f ::ffff:1.2.3.4 0 100 77", pas("f", "1.2.3.4", 100, "77"))
	// Other IPv6 stays IPv6, including the deprecated IPv4-compatible form.
	accepted(t, "f ::8.8.8.8 5 1", std("f", "::8.8.8.8", 5, 1))
	// Private and loopback claims parse. Refusing them is the policy layer's job.
	accepted(t, "f 2130706433 5 1", std("f", "127.0.0.1", 5, 1))
	refused(t, "f 16777215 5 1", proto.DCCParseImplausibleAddress)
	refused(t, "f 0 5 1", proto.DCCParseImplausibleAddress)
	refused(t, "f 0.0.0.1 5 1", proto.DCCParseImplausibleAddress)
	refused(t, "f 1.2.3 5 1", proto.DCCParseBadAddress)
	refused(t, "f 01.2.3.4 5 1", proto.DCCParseBadAddress)
	refused(t, "f fe80::1%eth0 5 1", proto.DCCParseBadAddress)
	refused(t, "f :::: 5 1", proto.DCCParseBadAddress)
	refused(t, "f \xff:\xfe 5 1", proto.DCCParseBadAddress)
}

func TestPassiveAddressIsSyntaxCheckedButAZeroNetworkClaimIsDropped(t *testing.T) {
	accepted(t, "f 199 0 5 t", pas("f", "", 5, "t"))
	accepted(t, "f 0.0.0.1 0 5 t", pas("f", "", 5, "t"))
	accepted(t, "f 2001:db8::9 0 5 t", pas("f", "2001:db8::9", 5, "t"))
	refused(t, "f host.example 0 5 t", proto.DCCParseBadAddress)
}

func TestTokenAlphabetAndLength(t *testing.T) {
	longest := strings.Repeat("x", 64)
	accepted(t, "f 199 0 5 "+longest, pas("f", "", 5, longest))
	accepted(t, "f 199 0 5 !~", pas("f", "", 5, "!~"))
	refused(t, "f 199 0 5 a\"b", proto.DCCParseBadToken)
	refused(t, "f 199 0 5 \x7f", proto.DCCParseBadToken)
}

func TestAMalformedStandardOfferNeverFallsBack(t *testing.T) {
	// Each would be a legal shorter or passive offer if a parser retried.
	for _, args := range []string{"f.bin " + vA + " 5000 x", "f.bin " + vA + " x 1024", vA + " 5000 x 1024", "a " + vA + " 70000 1024"} {
		if _, err := offerOf(t, args); err == nil {
			t.Fatal(args)
		}
	}
}

func TestAMultiWordNameEndingInZeroIsReadAsTheGrammarSays(t *testing.T) {
	// Legacy never carries this name, so the shape is passive, not a fallback.
	accepted(t, "a 2024 0 16777216 70000", pas("a", "", 16_777_216, "70000"))
}

// From fuzzing. A 0x01 inside the arguments closes the body, so it counts as
// the final delimiter and nothing after it is part of the offer.
func TestAnEmbeddedDelimiterClosesTheMessage(t *testing.T) {
	c := mustCtcpX(t, []byte("\x01DCC SEND \x10\" 0 0 10 0\x010"), vNear)
	if !c.FinalDelimiter() {
		t.Fatal()
	}
	m, err := proto.ParseDCC(c, proto.ReplyTailNone)
	if err != nil || m.Kind != proto.DCCMessageSend || string(m.Offer.WireName.Bytes()) != "\x10\"" || m.Offer.Size != 10 {
		t.Fatal(err)
	}
}

func TestMatchingOfTagAndTypeIgnoresASCIICase(t *testing.T) {
	for _, body := range []string{"\x01dcc send f 3232235777 5 1\x01", "\x01DcC SeNd f 3232235777 5 1\x01"} {
		m, err := proto.ParseDCC(mustCtcpX(t, []byte(body), vShort), proto.ReplyTailNone)
		if err != nil || m.Kind != proto.DCCMessageSend {
			t.Fatal(body, err)
		}
	}
}

func TestOtherDccTypesAreNamedAndNeverTreatedAsSend(t *testing.T) {
	cases := []struct {
		in   string
		kind proto.DCCKind
	}{
		{"\x01DCC TSEND f 1 2 3\x01", proto.DCCTurbo},
		{"\x01TDCC SEND f 3232235777 5 1\x01", proto.DCCTurbo},
		{"\x01DCC SSEND f 3232235777 5 1\x01", proto.DCCSecureSend},
		{"\x01DCC CHAT chat 3232235777 5\x01", proto.DCCChat},
		{"\x01DCC SCHAT chat 3232235777 5\x01", proto.DCCSecureChat},
		{"\x01DCC NEWTHING f\x01", proto.DCCUnknown},
		{"\x01DCC SE\x01", proto.DCCUnknown},
	}
	for _, c := range cases {
		m, err := proto.ParseDCC(mustCtcpX(t, []byte(c.in), vShort), proto.ReplyTailNone)
		if err != nil || m.Kind != proto.DCCMessageOther || m.Other != c.kind {
			t.Fatalf("%q: %v %v", c.in, m.Other, err)
		}
	}
}

func TestOtherCtcpAndEmptyDccAreRefused(t *testing.T) {
	_, err := proto.ParseDCC(mustCtcpX(t, []byte("\x01VERSION\x01"), vShort), proto.ReplyTailNone)
	if k, _ := parseKind(err); k != proto.DCCParseNotDCC {
		t.Fatal(err)
	}
	for _, in := range []string{"\x01DCC\x01", "\x01DCC \x01", "\x01DCC    \x01"} {
		_, err := proto.ParseDCC(mustCtcpX(t, []byte(in), vShort), proto.ReplyTailNone)
		if k, _ := parseKind(err); k != proto.DCCParseMissingType {
			t.Fatalf("%q: %v", in, err)
		}
	}
	refused(t, "", proto.DCCParseTooFewFields)
}

// Cases shaped after senders recorded in PROTOCOL_SPEC.md §2. They were
// written from that document's observations, not captured from live software.
func TestDocumentedSenderForms(t *testing.T) {
	ex := "93.184.216.34"
	// I1: iroffer quotes names with spaces, and its passive token is an integer.
	accepted(t, "\"pack one.mkv\" 1572395042 40001 734003200", std("pack one.mkv", ex, 40001, 734_003_200))
	accepted(t, "\"pack one.mkv\" 1572395042 0 734003200 12", pas("pack one.mkv", ex, 734_003_200, "12"))
	// I2: irssi as an unquoted name with spaces.
	accepted(t, "my file.iso 1572395042 40001 5", std("my file.iso", ex, 40001, 5))
	// I3: HexChat's literal 199 in a passive offer.
	accepted(t, "hc.bin 199 0 734003200 3", pas("hc.bin", "", 734_003_200, "3"))
	// I5: KVIrc accepts dotted IPv4.
	accepted(t, "k.bin 93.184.216.34 40001 5", std("k.bin", ex, 40001, 5))
	// I1, I2, I5: textual IPv6.
	accepted(t, "v6.bin 2606:2800:220:1::1 40001 5", std("v6.bin", "2606:2800:220:1::1", 40001, 5))
	// V2 v6.33: a size above 32 bits.
	accepted(t, "big.bin 1572395042 40001 6442450944", std("big.bin", ex, 40001, 6_442_450_944))
}

func reply(t *testing.T, in string, line proto.LineContext, pending proto.ReplyTailKind) (proto.DCCMessage, error) {
	t.Helper()
	return proto.ParseDCC(mustCtcpX(t, []byte(in), line), pending)
}

func accept(t *testing.T, in string, pending proto.ReplyTailKind) (proto.DCCAccept, error) {
	t.Helper()
	m, err := reply(t, in, vShort, pending)
	if err != nil {
		return proto.DCCAccept{}, err
	}
	if m.Kind != proto.DCCMessageAccept {
		t.Fatalf("not an accept: %v", m.Kind)
	}
	return m.Accept, nil
}

func TestActiveAcceptTail(t *testing.T) {
	a, err := accept(t, "\x01DCC ACCEPT file.ext 5000 1024\x01", proto.ReplyTailActive)
	if err != nil || string(a.WireName.Bytes()) != "file.ext" || a.Tail.Kind != proto.ReplyTailActive || a.Tail.Port != 5000 || a.Position != 1024 {
		t.Fatal(err)
	}
}

func TestPassiveAcceptTail(t *testing.T) {
	a, err := accept(t, "\x01DCC ACCEPT a b.bin 0 1024 ab-7\x01", proto.ReplyTailPassive)
	if err != nil || string(a.WireName.Bytes()) != "a b.bin" || a.Tail.Kind != proto.ReplyTailPassive ||
		string(a.Tail.Token.Bytes()) != "ab-7" || a.Position != 1024 {
		t.Fatal(err)
	}
}

func TestQuotedAcceptUsesTheSameClosingRule(t *testing.T) {
	a, err := accept(t, "\x01DCC ACCEPT \"a b\" 5000 7\x01", proto.ReplyTailActive)
	if err != nil || string(a.WireName.Bytes()) != "\"a b\"" || a.Position != 7 {
		t.Fatal(err)
	}
	a, err = accept(t, "\x01DCC ACCEPT \"a b\" 0 7 t\x01", proto.ReplyTailPassive)
	if err != nil || string(a.WireName.Bytes()) != "\"a b\"" {
		t.Fatal(err)
	}
}

func TestAcceptFailuresAreExact(t *testing.T) {
	act, pas := proto.ReplyTailActive, proto.ReplyTailPassive
	cases := []struct {
		in      string
		pending proto.ReplyTailKind
		want    proto.DCCParseErrorKind
	}{
		{"\x01DCC ACCEPT f 70000 1\x01", act, proto.DCCParseBadPort},
		{"\x01DCC ACCEPT f 0 1\x01", act, proto.DCCParseBadPort},
		{"\x01DCC ACCEPT f x 1\x01", act, proto.DCCParseBadPort},
		{"\x01DCC ACCEPT f 5000 -1\x01", act, proto.DCCParseBadPosition},
		{"\x01DCC ACCEPT f 5000 18446744073709551616\x01", act, proto.DCCParseBadPosition},
		{"\x01DCC ACCEPT 5000 1\x01", act, proto.DCCParseTooFewFields},
		{"\x01DCC ACCEPT \"f\" 5000 1 t\x01", act, proto.DCCParseBadFieldCount},
		{"\x01DCC ACCEPT \"\" 5000 1\x01", act, proto.DCCParseEmptyName},
		{"\x01DCC ACCEPT \"f 5000 1\x01", act, proto.DCCParseUnterminatedQuote},
		{"\x01DCC ACCEPT f 5 1 t\x01", pas, proto.DCCParseBadPort},
		{"\x01DCC ACCEPT f 0 x t\x01", pas, proto.DCCParseBadPosition},
		{"\x01DCC ACCEPT f 0 1 a\"b\x01", pas, proto.DCCParseBadToken},
		{"\x01DCC ACCEPT 0 1 t\x01", pas, proto.DCCParseTooFewFields},
		{"\x01DCC ACCEPT \"f\" 5000 1\x01", pas, proto.DCCParseBadFieldCount},
		{"\x01DCC ACCEPT \"f\" 0 1\x01", pas, proto.DCCParseBadFieldCount},
	}
	for _, c := range cases {
		_, err := accept(t, c.in, c.pending)
		if k, ok := parseKind(err); !ok || k != c.want {
			t.Fatalf("%q: %v", c.in, err)
		}
	}
}

func TestAcceptWithNoPendingAttemptIsUnsolicited(t *testing.T) {
	for _, in := range []string{"\x01DCC ACCEPT f 5000 1\x01", "\x01DCC RESUME f 5000 1\x01"} {
		_, err := reply(t, in, vShort, proto.ReplyTailNone)
		if k, _ := parseKind(err); k != proto.DCCParseUnsolicited {
			t.Fatal(err)
		}
	}
}

func TestACutAcceptIsRefusedRatherThanReadAsAPositionMismatch(t *testing.T) {
	cut := "\x01DCC ACCEPT f 5000 10"
	_, err := reply(t, cut, vNear, proto.ReplyTailActive)
	if k, _ := parseKind(err); k != proto.DCCParseSuspectedTruncation {
		t.Fatal(err)
	}
	if _, err := reply(t, cut, vShort, proto.ReplyTailActive); err != nil {
		t.Fatal(err)
	}
	if _, err := reply(t, cut+"\x01", vNear, proto.ReplyTailActive); err != nil {
		t.Fatal(err)
	}
}

func TestContextDecidesTheTailWithNoGuessing(t *testing.T) {
	// Under an active attempt a passive-shaped reply keeps its first fields in the name.
	a, err := accept(t, "\x01DCC ACCEPT f 0 1024 77\x01", proto.ReplyTailActive)
	if err != nil || string(a.WireName.Bytes()) != "f 0" || a.Tail.Kind != proto.ReplyTailActive || a.Tail.Port != 1024 || a.Position != 77 {
		t.Fatal(err)
	}
	// Port 1024 will not match the pending attempt, so the session drops it.
}

func TestResumeParsesWithTheSameRules(t *testing.T) {
	m, err := reply(t, "\x01DCC RESUME \"a b\" 5000 7\x01", vShort, proto.ReplyTailActive)
	if err != nil || m.Kind != proto.DCCMessageResume || string(m.Resume.WireName.Bytes()) != "\"a b\"" || m.Resume.Position != 7 {
		t.Fatal(err)
	}
}

func TestEncoderRefusesZeroValues(t *testing.T) {
	name, _ := proto.NewWireName([]byte("f"))
	tok, _ := proto.NewToken([]byte("t"))
	ip := netip.MustParseAddr("8.8.8.8")
	cases := []struct {
		m    proto.DCCMessage
		want proto.DCCEncodeErrorKind
	}{
		{proto.DCCMessage{}, proto.DCCEncodeInvalidValue},
		{proto.DCCMessage{Offer: proto.DCCOffer{WireName: name}}, proto.DCCEncodeInvalidValue},
		{proto.DCCMessage{Offer: proto.DCCOffer{WireName: name, Endpoint: proto.OfferEndpoint{Addr: ip}}}, proto.DCCEncodeInvalidValue},
		{proto.DCCMessage{Offer: proto.DCCOffer{WireName: name, HasSize: true, Endpoint: proto.OfferEndpoint{Kind: proto.EndpointPassive}}}, proto.DCCEncodeInvalidValue},
		{proto.DCCMessage{Offer: proto.DCCOffer{WireName: name, Endpoint: proto.OfferEndpoint{Addr: netip.MustParseAddr("fe80::1%eth0"), Port: 1}}}, proto.DCCEncodeUnrepresentableAddress},
		{proto.DCCMessage{Offer: proto.DCCOffer{WireName: name, Endpoint: proto.OfferEndpoint{Kind: proto.EndpointPassive, Token: tok}}}, proto.DCCEncodePassiveNeedsSize},
		{proto.DCCMessage{Kind: proto.DCCMessageResume, Resume: proto.DCCResume{WireName: name}}, proto.DCCEncodeInvalidValue},
		{proto.DCCMessage{Kind: proto.DCCMessageAccept, Accept: proto.DCCAccept{WireName: name, Tail: proto.ReplyTail{Kind: proto.ReplyTailPassive}}}, proto.DCCEncodeInvalidValue},
		{proto.DCCMessage{Kind: proto.DCCMessageOther}, proto.DCCEncodeUnsupported},
	}
	for i, c := range cases {
		_, err := c.m.Encode()
		var e *proto.DCCEncodeError
		if !errors.As(err, &e) || e.Kind != c.want {
			t.Fatalf("case %d: %v", i, err)
		}
	}
}
