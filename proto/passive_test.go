// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"errors"
	"fmt"
	"net/netip"
	"testing"
)

func TestEncodePassiveReply(t *testing.T) {
	name, err := NewWireName([]byte(`"a b.bin"`))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := NewToken([]byte("77"))
	if err != nil {
		t.Fatal(err)
	}
	v4 := netip.MustParseAddr("192.0.2.1")
	v6 := netip.MustParseAddr("2001:db8::1")
	cases := []struct {
		addr netip.Addr
		port uint16
		tok  Token
		want string
		err  DCCEncodeErrorKind
	}{
		{v4, 50000, tok, "\x01DCC SEND \"a b.bin\" 3221225985 50000 1024 77\x01", 0},
		{v6, 1, tok, "\x01DCC SEND \"a b.bin\" 2001:db8::1 1 1024 77\x01", 0},
		{v4, 0, tok, "", DCCEncodeInvalidValue},
		{v4, 1, Token{}, "", DCCEncodeInvalidValue},
		{netip.Addr{}, 1, tok, "", DCCEncodeInvalidValue},
		{netip.MustParseAddr("0.1.2.3"), 1, tok, "", DCCEncodeUnrepresentableAddress},
		{netip.MustParseAddr("fe80::1%eth0"), 1, tok, "", DCCEncodeUnrepresentableAddress},
	}
	for _, c := range cases {
		got, err := EncodePassiveReply(name, c.addr, c.port, 1024, c.tok)
		var e DCCEncodeError
		switch {
		case c.want != "" && (err != nil || string(got) != c.want):
			t.Errorf("%v %d: got %q, %v", c.addr, c.port, got, err)
		case c.want == "" && (!errors.As(err, &e) || e.Kind != c.err):
			t.Errorf("%v %d: err %v, want %v", c.addr, c.port, err, c.err)
		}
	}
	if _, err := EncodePassiveReply(WireName{}, v4, 1, 1, tok); err == nil {
		t.Error("zero name encoded")
	}
}

// An IPv4-mapped address is written as the IPv4 decimal every client reads,
// and judged as IPv4 (GO_PORT.md GD-13).
func TestMappedAddressesAreEncodedAsIPv4(t *testing.T) {
	name, _ := NewWireName([]byte("f"))
	tok, _ := NewToken([]byte("77"))
	got, err := EncodePassiveReply(name, netip.MustParseAddr("::ffff:1.2.3.4"), 5000, 100, tok)
	if err != nil || string(got) != "\x01DCC SEND f 16909060 5000 100 77\x01" {
		t.Fatalf("%q, %v", got, err)
	}
	var ee DCCEncodeError
	_, err = EncodePassiveReply(name, netip.MustParseAddr("::ffff:0.0.0.5"), 5000, 100, tok)
	if !errors.As(err, &ee) || ee.Kind != DCCEncodeUnrepresentableAddress {
		t.Fatalf("0.0.0.0/8 mapped: %v", err)
	}
	active := DCCMessage{Kind: DCCMessageSend, Offer: DCCOffer{WireName: name, Size: 1, HasSize: true,
		Endpoint: OfferEndpoint{Kind: EndpointActive, Addr: netip.MustParseAddr("::ffff:0.0.0.5"), Port: 5000}}}
	if _, err := active.Encode(); !errors.As(err, &ee) || ee.Kind != DCCEncodeUnrepresentableAddress {
		t.Fatalf("active 0.0.0.0/8 mapped: %v", err)
	}
	active.Offer.Endpoint.Addr = netip.MustParseAddr("::ffff:8.8.8.8")
	body, err := active.Encode()
	if err != nil || string(body) != "\x01DCC SEND f 134744072 5000 1\x01" {
		t.Fatalf("%q, %v", body, err)
	}
	// It round trips as the IPv4 address.
	c, _ := ParseCTCP(body, NewLineContext(len(body)))
	m, err := ParseDCC(c, ReplyTailNone)
	if err != nil || m.Offer.Endpoint.Addr != netip.MustParseAddr("8.8.8.8") {
		t.Fatalf("%v, %v", m.Offer.Endpoint.Addr, err)
	}
}

// Token's methods take a value, so %v prints the token, not its 65-byte
// struct, and a method can be called on a value that is not addressable.
func TestTokenMethodsTakeAValue(t *testing.T) {
	tok, _ := NewToken([]byte("77"))
	if got := fmt.Sprintf("%v", tok); got != "Token(77)" {
		t.Errorf("%%v of a Token: %q", got)
	}
	endpoint := func() OfferEndpoint { return OfferEndpoint{Kind: EndpointPassive, Token: tok} }
	if got := string(endpoint().Token.Bytes()); got != "77" || endpoint().Token.IsZero() {
		t.Errorf("Bytes of a returned Token: %q", got)
	}
}
