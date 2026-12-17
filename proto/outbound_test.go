// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"errors"
	"math"
	"net/netip"
	"strings"
	"testing"
)

func bot(t *testing.T) BotNick {
	t.Helper()
	b, err := ParseBotNick([]byte("Bot"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func outKind(err error) (OutboundError, bool) {
	var e *OutboundError
	if errors.As(err, &e) {
		return *e, true
	}
	return OutboundError{}, false
}

func TestDefaultBudgetKeepsRoomForARelayedSource(t *testing.T) {
	budget := DefaultLineBudget()
	if budget.Limit() != 401 {
		t.Fatal(budget.Limit())
	}
	source := cat(rep('n', 30), []byte("!"), rep('u', 12), []byte("@"), rep('h', 63))
	if LineBudgetForSource(source) != budget || (LineBudget{}) != budget {
		t.Fatal()
	}
}

func TestBudgetBoundaries(t *testing.T) {
	budget := LineBudgetReserving(100)
	if _, err := NewOutboundLine(rep('x', 410), budget); err != nil {
		t.Fatal(err)
	}
	e, _ := outKind(errOf(NewOutboundLine(rep('x', 411), budget)))
	if e != (OutboundError{Kind: OutboundTooLong, Len: 411, Limit: 410}) {
		t.Fatal(e)
	}
	if _, err := NewOutboundLine(rep('x', 510), LineBudgetReserving(0)); err != nil {
		t.Fatal(err)
	}
	e, _ = outKind(errOf(NewOutboundLine(rep('x', 511), LineBudgetReserving(0))))
	if e != (OutboundError{Kind: OutboundTooLong, Len: 511, Limit: 510}) {
		t.Fatal(e)
	}
}

func TestAReservationPastTheLimitLeavesNothing(t *testing.T) {
	if LineBudgetReserving(math.MaxInt).Limit() != 0 || LineBudgetForSource(make([]byte, 600)).Limit() != 0 {
		t.Fatal()
	}
	if _, err := NewOutboundLine([]byte("x"), LineBudgetReserving(510)); err == nil {
		t.Fatal()
	}
	if LineBudgetReserving(-5).Limit() != MaxMessageLen {
		t.Fatal()
	}
}

func TestARelayedLineAtTheLimitFitsTheRealLimit(t *testing.T) {
	source := []byte("nick!user@host.example")
	budget := LineBudgetForSource(source)
	line, err := NewOutboundLine(rep('x', budget.Limit()), budget)
	if err != nil || len(source)+2+len(line.Bytes())+2 != 512 {
		t.Fatal(err)
	}
}

func TestInjectionIsRefused(t *testing.T) {
	for _, line := range []string{"PRIVMSG a :b\r\nQUIT", "A\rB", "A\nB", "A\x00B"} {
		if e, _ := outKind(errOf(NewOutboundLine([]byte(line), DefaultLineBudget()))); e.Kind != OutboundForbiddenByte {
			t.Fatalf("%q", line)
		}
	}
	if e, _ := outKind(errOf(NewOutboundLine(nil, DefaultLineBudget()))); e.Kind != OutboundEmpty {
		t.Fatal(e)
	}
	if e, _ := outKind(errOf(NewOutboundLine([]byte("@a=1 PING"), DefaultLineBudget()))); e.Kind != OutboundTagged {
		t.Fatal(e)
	}
}

func TestLinesAreSentWithCrlf(t *testing.T) {
	line, err := NewOutboundLine([]byte("PING :x"), DefaultLineBudget())
	if err != nil || string(line.Bytes()) != "PING :x" || string(line.ToWire()) != "PING :x\r\n" {
		t.Fatal(err)
	}
}

func TestNicksAddressExactlyOneTarget(t *testing.T) {
	if _, err := ParseBotNick([]byte("[Bot]|xdcc-1")); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseBotNick(rep('a', BotNickMaxLen)); err != nil {
		t.Fatal(err)
	}
	bad := []struct {
		nick string
		want OutboundErrorKind
	}{
		{"", OutboundEmpty}, {"a\rb", OutboundForbiddenByte}, {"a\nb", OutboundForbiddenByte},
		{"a\x00b", OutboundForbiddenByte}, {"a\x01b", OutboundForbiddenByte}, {"a b", OutboundBadNick},
		{"a,b", OutboundBadNick}, {"a!b", OutboundBadNick}, {"a@b", OutboundBadNick},
		{"a*", OutboundBadNick}, {":a", OutboundBadNick}, {"#chan", OutboundBadNick}, {"$*", OutboundBadNick},
	}
	for _, c := range bad {
		if e, _ := outKind(errOf(ParseBotNick([]byte(c.nick)))); e.Kind != c.want {
			t.Fatalf("%q: %v", c.nick, e.Kind)
		}
	}
	if e, _ := outKind(errOf(ParseBotNick(rep('a', BotNickMaxLen+1)))); e.Kind != OutboundBadNick {
		t.Fatal(e)
	}
}

func TestEveryASCIIControlByteIsRefusedAtEveryPosition(t *testing.T) {
	var controls []byte
	for b := 0; b <= 0x1F; b++ {
		controls = append(controls, byte(b))
	}
	controls = append(controls, 0x7F)
	if len(controls) != 33 {
		t.Fatal()
	}
	for _, b := range controls {
		for _, nick := range [][]byte{{b, 'a', 'b'}, {'a', b, 'b'}, {'a', 'b', b}} {
			if e, _ := outKind(errOf(ParseBotNick(nick))); e.Kind != OutboundForbiddenByte {
				t.Fatalf("%q", nick)
			}
		}
	}
}

func TestTheReportedControlBytesAreRefused(t *testing.T) {
	for _, nick := range []string{"bot\tname", "bot\x1bname", "bot\x7fname"} {
		if e, _ := outKind(errOf(ParseBotNick([]byte(nick)))); e.Kind != OutboundForbiddenByte {
			t.Fatalf("%q", nick)
		}
	}
}

func TestPrintableAndNonASCIIBytesKeepTheirBehaviour(t *testing.T) {
	// RFC 2812: letters and [ ] \ ` _ ^ { | } anywhere, digits and '-' after
	// the first byte (GO_PORT.md GD-14).
	const special = "[]\\`_^{|}"
	for b := 0x21; b <= 0x7E; b++ {
		letter := (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || strings.IndexByte(special, byte(b)) >= 0
		later := letter || (b >= '0' && b <= '9') || b == '-'
		if _, err := ParseBotNick([]byte{'a', byte(b), 'b'}); (err == nil) != later {
			t.Errorf("inner %q: %v", rune(b), err)
		}
		if _, err := ParseBotNick([]byte{byte(b), 'a'}); (err == nil) != letter {
			t.Errorf("leading %q: %v", rune(b), err)
		}
	}
	for b := 0x80; b <= 0xFF; b++ {
		nick := []byte{'a', byte(b), 'b'}
		got, err := ParseBotNick(nick)
		if err != nil || string(got.Bytes()) != string(nick) {
			t.Fatalf("%q", nick)
		}
	}
	if _, err := ParseBotNick([]byte("näme")); err != nil {
		t.Fatal(err)
	}
}

// Nicks that would address something other than one user are refused
// (review finding F5); real bot nicks from M11 and common forms are kept.
func TestNicksFollowTheRFC2812Grammar(t *testing.T) {
	for _, nick := range []string{"Bot", "[XDCC]Bot", "Bot|01", "[Bot]|xdcc-1", "CR-HOLLAND|NEW", "Ginpachi-Sensei",
		"`bot", "_bot_", "{a}", "^b", "\\x", "a1-2", "näme"} {
		if _, err := ParseBotNick([]byte(nick)); err != nil {
			t.Errorf("%q: %v", nick, err)
		}
	}
	for _, nick := range []string{"%#chan", "~#chan", "@#chan", "+#chan", "&chan", "!chan", "#chan", "#", "%op", "~a",
		"nick%host", "nick@host", "a:b", "-x", "1abc", "a.b", "irc.example.net", "a/b", "a=b", "a~b", "$mask", "a#b"} {
		if e, _ := outKind(errOf(ParseBotNick([]byte(nick)))); e.Kind != OutboundBadNick {
			t.Errorf("%q: %v", nick, e.Kind)
		}
	}
}

func TestPrivmsgRefusesEmptyText(t *testing.T) {
	bot, _ := ParseBotNick([]byte("Bot"))
	if e, _ := outKind(errOf(Privmsg(bot, nil, DefaultLineBudget()))); e.Kind != OutboundEmpty {
		t.Fatal(e)
	}
	if e, _ := outKind(errOf(Privmsg(bot, []byte{}, LineBudgetReserving(1000)))); e.Kind != OutboundEmpty {
		t.Fatal(e)
	}
}

func TestBudgetArithmeticSaturatesInsteadOfOverflowing(t *testing.T) {
	if _, ok := lineLen(10, math.MaxInt); ok {
		t.Fatal()
	}
	if _, ok := lineLen(math.MaxInt, 0); ok {
		t.Fatal()
	}
	if n, ok := lineLen(3, 4); !ok || n != len("PRIVMSG abc :defg") {
		t.Fatal(n)
	}
}

func TestPrivmsgRefusesControlBytesInText(t *testing.T) {
	for _, text := range []string{"a\r\nQUIT", "\x01DCC x\x01", "a\x00"} {
		if e, _ := outKind(errOf(Privmsg(bot(t), []byte(text), DefaultLineBudget()))); e.Kind != OutboundForbiddenByte {
			t.Fatalf("%q", text)
		}
	}
	line, err := Privmsg(bot(t), []byte("hi there"), DefaultLineBudget())
	if err != nil || string(line.Bytes()) != "PRIVMSG Bot :hi there" {
		t.Fatal(err)
	}
}

func TestCtcpBodyMustBeOneDelimitedMessage(t *testing.T) {
	good, _ := EncodeCTCP([]byte("X"), []byte("y"))
	line, err := CTCPPrivmsg(bot(t), good, DefaultLineBudget())
	if err != nil || string(line.Bytes()) != "PRIVMSG Bot :\x01X y\x01" {
		t.Fatal(err)
	}
	for _, body := range []string{"plain", "\x01X", "X\x01", "\x01X\x01Y\x01", "\x01", ""} {
		if e, _ := outKind(errOf(CTCPPrivmsg(bot(t), []byte(body), DefaultLineBudget()))); e.Kind != OutboundForbiddenByte {
			t.Fatalf("%q", body)
		}
	}
}

func TestLongMessageFailsInsteadOfTruncating(t *testing.T) {
	if e, _ := outKind(errOf(Privmsg(bot(t), rep('x', 500), DefaultLineBudget()))); e.Kind != OutboundTooLong {
		t.Fatal(e)
	}
}

func TestZeroBotNickIsRefused(t *testing.T) {
	if e, _ := outKind(errOf(Privmsg(BotNick{}, []byte("x"), DefaultLineBudget()))); e.Kind != OutboundEmpty {
		t.Fatal(e)
	}
}

func TestTooLongTextMatchesRust(t *testing.T) {
	e := &OutboundError{Kind: OutboundTooLong, Len: 411, Limit: 410}
	if e.Error() != "outbound line of 411 bytes exceeds the limit of 410" {
		t.Fatal(e.Error())
	}
}

// Validated values are immutable: changing what an accessor returned changes
// nothing later (review finding F2).
func TestAccessorsReturnCopies(t *testing.T) {
	bot, _ := ParseBotNick([]byte("Bot"))
	line, err := Privmsg(bot, []byte("hi"), DefaultLineBudget())
	if err != nil {
		t.Fatal(err)
	}
	b := line.Bytes()
	copy(b[len(b)-2:], "\r\n")
	if string(line.ToWire()) != "PRIVMSG Bot :hi\r\n" || string(line.Bytes()) != "PRIVMSG Bot :hi" {
		t.Fatalf("line changed: %q", line.ToWire())
	}

	nb := bot.Bytes()
	nb[0] = '#'
	again, _ := Privmsg(bot, []byte("x"), DefaultLineBudget())
	if string(bot.Bytes()) != "Bot" || string(again.Bytes()) != "PRIVMSG Bot :x" {
		t.Fatalf("nick changed: %q", again.Bytes())
	}

	name, _ := NewWireName([]byte(`"a b"`))
	wb, nm := name.Bytes(), name.Name()
	wb[1], nm[0] = '\n', '\r'
	if string(name.Bytes()) != `"a b"` || string(name.Name()) != "a b" {
		t.Fatalf("name changed: %q", name.Bytes())
	}

	tok, _ := NewToken([]byte("77"))
	tb := tok.Bytes()
	tb[0] = '\n'
	reply, err := EncodePassiveReply(name, netip.MustParseAddr("192.0.2.1"), 5000, 1, tok)
	if err != nil || string(tok.Bytes()) != "77" || string(reply) != "\x01DCC SEND \"a b\" 3221225985 5000 1 77\x01" {
		t.Fatalf("token changed: %q %v", reply, err)
	}

	var zero OutboundLine
	var zeroNick BotNick
	var zeroName WireName
	var zeroTok Token
	if zero.Bytes() != nil || zeroNick.Bytes() != nil || zeroName.Bytes() != nil || zeroName.Name() != nil || zeroTok.Bytes() != nil {
		t.Fatal("zero values must return nil")
	}
}
