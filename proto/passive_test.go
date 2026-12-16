// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"errors"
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
		var e *DCCEncodeError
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
