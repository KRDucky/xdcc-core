// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"strings"
	"testing"
)

// Every defined kind of every enum and error has its own text, and a value
// past the last falls back instead of borrowing a neighbour's text. A case
// missing from a switch shows up as a fallback or a duplicate.
func checkTexts[K ~uint8](t *testing.T, name string, defined int, text func(K) string) {
	t.Helper()
	seen := map[string]K{}
	for i := range defined {
		k := K(i)
		s := text(k)
		if s == "" {
			t.Errorf("%s %d: empty text", name, i)
		}
		if prev, dup := seen[s]; dup {
			t.Errorf("%s %d and %d share %q", name, prev, i, s)
		}
		seen[s] = k
	}
	if _, dup := seen[text(K(defined))]; dup {
		t.Errorf("%s: an unknown value reads as a defined one: %q", name, text(K(defined)))
	}
	if s := text(K(255)); s == "" {
		t.Errorf("%s 255: empty text", name)
	}
}

func TestDisplayTexts(t *testing.T) {
	checkTexts(t, "CtcpErrorKind", 4, func(k CTCPErrorKind) string { return (&CTCPError{Kind: k}).Error() })
	checkTexts(t, "CtcpEncodeErrorKind", 3, func(k CTCPEncodeErrorKind) string { return (&CTCPEncodeError{Kind: k}).Error() })
	checkTexts(t, "DccParseErrorKind", 13, func(k DCCParseErrorKind) string { return (&DCCParseError{Kind: k}).Error() })
	checkTexts(t, "DccEncodeErrorKind", 6, func(k DCCEncodeErrorKind) string { return (&DCCEncodeError{Kind: k}).Error() })
	checkTexts(t, "IrcErrorKind", 6, func(k IRCErrorKind) string { return (&IRCError{Kind: k}).Error() })
	checkTexts(t, "OutboundErrorKind", 5, func(k OutboundErrorKind) string { return (&OutboundError{Kind: k}).Error() })
	checkTexts(t, "NameErrorKind", 5, func(k NameErrorKind) string { return (&NameError{Kind: k}).Error() })
	checkTexts(t, "EndpointKind", 2, EndpointKind.String)
	checkTexts(t, "ReplyTailKind", 3, ReplyTailKind.String)
	checkTexts(t, "DccMessageKind", 4, DCCMessageKind.String)
	checkTexts(t, "FrameKind", 2, FrameKind.String)
	checkTexts(t, "PackRefKind", 2, PackRefKind.String)
	checkTexts(t, "XdccCase", 2, XDCCCase.String)
	if ErrUnsupportedCaseMapping.Error() != "unsupported CASEMAPPING value" {
		t.Error("empty CASEMAPPING error")
	}
}

// The log renderings escape what a terminal would act on, and the value
// methods compare bytes.
func TestValueRenderings(t *testing.T) {
	nick, err := ParseBotNick([]byte("Bot\x7f"))
	if err == nil {
		t.Fatalf("DEL accepted in a nick: %v", nick)
	}
	nick, err = ParseBotNick([]byte("Bot|é"))
	if err != nil {
		t.Fatal(err)
	}
	other, _ := ParseBotNick([]byte("Bot|é"))
	if !nick.Equal(other) || nick.String() != `BotNick(Bot|\xc3\xa9)` {
		t.Fatalf("%v %s", nick.Equal(other), nick)
	}
	line, err := Privmsg(nick, []byte("xdcc send #1"), LineBudget{})
	if err != nil {
		t.Fatal(err)
	}
	if line.IsZero() || (OutboundLine{}).IsZero() == false || !line.Equal(line) || line.Equal(OutboundLine{}) {
		t.Fatal("OutboundLine value methods")
	}
	if s := line.String(); !strings.HasPrefix(s, "OutboundLine(PRIVMSG ") {
		t.Fatal(s)
	}
	w, err := NewWireName([]byte("a\x1bb"))
	if err == nil && w.String() != `WireName(a\x1bb)` {
		t.Fatal(w.String())
	}
	tok := Token{n: 2}
	tok.bytes[0], tok.bytes[1] = '1', '\n'
	if s := tok.String(); s != `Token(1\n)` {
		t.Fatal(s)
	}
}
