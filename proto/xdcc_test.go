// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"errors"
	"testing"
)

func pack(n uint32) PackRef { return PackRef{Kind: PackNumber, Value: n} }

func encoded(t *testing.T, c XDCCCommand, style XDCCStyle) string {
	t.Helper()
	text, err := c.Encode(style)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestDefaultFormIsTheDocumentedRule(t *testing.T) {
	if got := encoded(t, XDCCCommand{Kind: XDCCSend, Pack: pack(5)}, XDCCStyle{}); got != "XDCC SEND #5" {
		t.Fatal(got)
	}
}

func TestStyleChangesCaseVerbAndPackForm(t *testing.T) {
	style := XDCCStyle{Case: XDCCLower, Verb: XDCCVerbGet, PackForm: XDCCPackBare}
	if got := encoded(t, XDCCCommand{Kind: XDCCSend, Pack: pack(12)}, style); got != "xdcc get 12" {
		t.Fatal(got)
	}
}

func TestEveryCommandEncodes(t *testing.T) {
	cases := []struct {
		c    XDCCCommand
		want string
	}{
		{XDCCCommand{Kind: XDCCSend, Pack: PackRef{Kind: PackCRC32, Value: 0xAB12}}, "XDCC SEND [0000AB12]"},
		{XDCCCommand{Kind: XDCCInfo, Pack: pack(7)}, "XDCC INFO #7"},
		{XDCCCommand{Kind: XDCCList}, "XDCC LIST"},
		{XDCCCommand{Kind: XDCCQueue}, "XDCC QUEUE"},
		{XDCCCommand{Kind: XDCCCancel}, "XDCC CANCEL"},
		{XDCCCommand{Kind: XDCCRemove}, "XDCC REMOVE"},
		{XDCCCommand{Kind: XDCCRemove, Entry: 3}, "XDCC REMOVE 3"},
	}
	for _, c := range cases {
		if got := encoded(t, c.c, XDCCStyle{}); got != c.want {
			t.Fatal(got)
		}
	}
}

func TestLowerCaseLeavesACrcAlone(t *testing.T) {
	got := encoded(t, XDCCCommand{Kind: XDCCSend, Pack: PackRef{Kind: PackCRC32, Value: 0xABCD1234}}, XDCCStyle{Case: XDCCLower})
	if got != "xdcc send [ABCD1234]" {
		t.Fatal(got)
	}
}

func TestRequestsBecomePlainPrivmsgs(t *testing.T) {
	line, err := XDCCCommand{Kind: XDCCSend, Pack: pack(5)}.ToLine(bot(t), XDCCStyle{}, DefaultLineBudget())
	if err != nil || string(line.ToWire()) != "PRIVMSG Bot :XDCC SEND #5\r\n" {
		t.Fatal(err)
	}
}

func TestATinyBudgetFailsExplicitly(t *testing.T) {
	_, err := XDCCCommand{Kind: XDCCList}.ToLine(bot(t), XDCCStyle{}, LineBudgetReserving(500))
	if e, _ := outKind(err); e.Kind != OutboundTooLong {
		t.Fatal(err)
	}
}

func TestPackNumberZeroIsRefused(t *testing.T) {
	for _, c := range []XDCCCommand{{Kind: XDCCSend}, {Kind: XDCCInfo}, {Kind: 99}} {
		if _, err := c.Encode(XDCCStyle{}); !errors.Is(err, ErrInvalidXDCCCommand) {
			t.Fatal(err)
		}
	}
}
