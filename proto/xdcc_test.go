// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"errors"
	"testing"
)

func pack(n uint32) PackRef { return PackRef{Kind: PackNumber, Value: n} }

func encoded(t *testing.T, c XdccCommand, style XdccStyle) string {
	t.Helper()
	text, err := c.Encode(style)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestDefaultFormIsTheDocumentedRule(t *testing.T) {
	if got := encoded(t, XdccCommand{Kind: XdccSend, Pack: pack(5)}, XdccStyle{}); got != "XDCC SEND #5" {
		t.Fatal(got)
	}
}

func TestStyleChangesCaseVerbAndPackForm(t *testing.T) {
	style := XdccStyle{Case: XdccLower, Verb: XdccVerbGet, PackForm: XdccPackBare}
	if got := encoded(t, XdccCommand{Kind: XdccSend, Pack: pack(12)}, style); got != "xdcc get 12" {
		t.Fatal(got)
	}
}

func TestEveryCommandEncodes(t *testing.T) {
	cases := []struct {
		c    XdccCommand
		want string
	}{
		{XdccCommand{Kind: XdccSend, Pack: PackRef{Kind: PackCrc32, Value: 0xAB12}}, "XDCC SEND [0000AB12]"},
		{XdccCommand{Kind: XdccInfo, Pack: pack(7)}, "XDCC INFO #7"},
		{XdccCommand{Kind: XdccList}, "XDCC LIST"},
		{XdccCommand{Kind: XdccQueue}, "XDCC QUEUE"},
		{XdccCommand{Kind: XdccCancel}, "XDCC CANCEL"},
		{XdccCommand{Kind: XdccRemove}, "XDCC REMOVE"},
		{XdccCommand{Kind: XdccRemove, Entry: 3}, "XDCC REMOVE 3"},
	}
	for _, c := range cases {
		if got := encoded(t, c.c, XdccStyle{}); got != c.want {
			t.Fatal(got)
		}
	}
}

func TestLowerCaseLeavesACrcAlone(t *testing.T) {
	got := encoded(t, XdccCommand{Kind: XdccSend, Pack: PackRef{Kind: PackCrc32, Value: 0xABCD1234}}, XdccStyle{Case: XdccLower})
	if got != "xdcc send [ABCD1234]" {
		t.Fatal(got)
	}
}

func TestRequestsBecomePlainPrivmsgs(t *testing.T) {
	line, err := XdccCommand{Kind: XdccSend, Pack: pack(5)}.ToLine(bot(t), XdccStyle{}, DefaultLineBudget())
	if err != nil || string(line.ToWire()) != "PRIVMSG Bot :XDCC SEND #5\r\n" {
		t.Fatal(err)
	}
}

func TestATinyBudgetFailsExplicitly(t *testing.T) {
	_, err := XdccCommand{Kind: XdccList}.ToLine(bot(t), XdccStyle{}, LineBudgetReserving(500))
	if e, _ := outKind(err); e.Kind != OutboundTooLong {
		t.Fatal(err)
	}
}

func TestPackNumberZeroIsRefused(t *testing.T) {
	for _, c := range []XdccCommand{{Kind: XdccSend}, {Kind: XdccInfo}, {Kind: 99}} {
		if _, err := c.Encode(XdccStyle{}); !errors.Is(err, ErrInvalidXdccCommand) {
			t.Fatal(err)
		}
	}
}
