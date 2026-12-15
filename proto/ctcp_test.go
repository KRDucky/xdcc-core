// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"bytes"
	"errors"
	"testing"
)

var short = NewLineContext(50)

func ctcpKind(err error) (CtcpErrorKind, bool) {
	var e *CtcpError
	if errors.As(err, &e) {
		return e.Kind, true
	}
	return 0, false
}

func ctcpEncodeKind(err error) (CtcpEncodeErrorKind, bool) {
	var e *CtcpEncodeError
	if errors.As(err, &e) {
		return e.Kind, true
	}
	return 0, false
}

func mustCtcp(t *testing.T, body string, line LineContext) Ctcp {
	t.Helper()
	c, err := ParseCtcp([]byte(body), line)
	if err != nil {
		t.Fatalf("%q: %v", body, err)
	}
	return c
}

func TestTagArgsAndDelimiterAreSeparate(t *testing.T) {
	c := mustCtcp(t, "\x01DCC SEND a 1 2 3\x01", short)
	if string(c.Tag()) != "DCC" || string(c.Args()) != "SEND a 1 2 3" || !c.FinalDelimiter() || c.NearLimit() {
		t.Fatal(c)
	}
}

func TestMissingFinalDelimiterIsAcceptedAndRecorded(t *testing.T) {
	c := mustCtcp(t, "\x01VERSION", short)
	if string(c.Tag()) != "VERSION" || len(c.Args()) != 0 || c.FinalDelimiter() {
		t.Fatal(c)
	}
}

func TestBodyEndsAtTheNextDelimiter(t *testing.T) {
	c := mustCtcp(t, "\x01PING 1\x01 trailing \x01DCC x\x01", short)
	if string(c.Args()) != "1" || !c.FinalDelimiter() {
		t.Fatal(c)
	}
}

func TestOnlyALeadingDelimiterMakesCtcp(t *testing.T) {
	for _, body := range []string{"hello \x01DCC SEND a 1 2 3\x01", "", " \x01DCC"} {
		if k, ok := ctcpKind(errOf(ParseCtcp([]byte(body), short))); !ok || k != CtcpNotCtcp {
			t.Fatalf("%q", body)
		}
	}
}

func TestEmptyTagsAreRefused(t *testing.T) {
	for _, body := range []string{"\x01", "\x01\x01", "\x01 x\x01"} {
		if k, ok := ctcpKind(errOf(ParseCtcp([]byte(body), short))); !ok || k != CtcpEmptyTag {
			t.Fatalf("%q", body)
		}
	}
}

func TestNeitherQuotingLayerIsApplied(t *testing.T) {
	c := mustCtcp(t, "\x01X a\\\\b\x10n\\a\x01", short)
	if string(c.Args()) != "a\\\\b\x10n\\a" {
		t.Fatalf("%q", c.Args())
	}
	body, err := EncodeCtcp([]byte("X"), []byte("a\\\\b\x10n"))
	if err != nil || string(body) != "\x01X a\\\\b\x10n\x01" {
		t.Fatalf("%q", body)
	}
}

func TestThresholdIsInclusiveAndConfigurable(t *testing.T) {
	if NewLineContext(479).NearLimit() || !NewLineContext(480).NearLimit() ||
		!NewLineContext(100).WithThreshold(100).NearLimit() {
		t.Fatal()
	}
	if !mustCtcp(t, "\x01X", NewLineContext(480)).NearLimit() {
		t.Fatal()
	}
}

func inbound(t *testing.T, line []byte) InboundCtcp {
	t.Helper()
	m, err := ParseIrcMessage(line)
	if err != nil {
		t.Fatal(err)
	}
	c, ok, err := ExtractCtcp(&m)
	if !ok || err != nil {
		t.Fatalf("%q: %v %v", line, ok, err)
	}
	return c
}

func TestTagsDoNotCountTowardTheThreshold(t *testing.T) {
	line := cat([]byte("@"), rep('a', 4000), []byte(" PRIVMSG me :\x01X\x01"))
	if inbound(t, line).Ctcp.NearLimit() {
		t.Fatal()
	}
}

func TestThePrefixCountsTowardTheThreshold(t *testing.T) {
	line := cat([]byte(":"), rep('n', 470), []byte(" PRIVMSG me :\x01X"))
	if !inbound(t, line).Ctcp.NearLimit() {
		t.Fatal()
	}
}

func TestOversizedAndForbiddenBodiesAreRefused(t *testing.T) {
	long := cat([]byte{1}, rep('x', MaxMessageLen))
	if k, _ := ctcpKind(errOf(ParseCtcp(long, short))); k != CtcpTooLong {
		t.Fatal(k)
	}
	for _, body := range []string{"\x01A\rb", "\x01A\nb", "\x01A\x00b"} {
		if k, _ := ctcpKind(errOf(ParseCtcp([]byte(body), short))); k != CtcpForbiddenByte {
			t.Fatalf("%q", body)
		}
	}
}

func TestEncoderRefusesInjection(t *testing.T) {
	for _, tag := range []string{"", "A B"} {
		if k, ok := ctcpEncodeKind(errOf(EncodeCtcp([]byte(tag), []byte("x")))); !ok || k != CtcpEncodeBadTag {
			t.Fatalf("%q", tag)
		}
	}
	for _, bad := range []string{"a\x01b", "a\rb", "a\nb", "a\x00b"} {
		if k, _ := ctcpEncodeKind(errOf(EncodeCtcp([]byte("X"), []byte(bad)))); k != CtcpEncodeForbiddenByte {
			t.Fatalf("%q", bad)
		}
		if k, _ := ctcpEncodeKind(errOf(EncodeCtcp([]byte(bad), nil))); k != CtcpEncodeForbiddenByte {
			t.Fatalf("%q", bad)
		}
	}
}

func TestEncoderBoundary(t *testing.T) {
	body, err := EncodeCtcp([]byte("AB"), rep('x', MaxMessageLen-5))
	if err != nil || len(body) != MaxMessageLen {
		t.Fatal(err)
	}
	if k, _ := ctcpEncodeKind(errOf(EncodeCtcp([]byte("AB"), rep('x', MaxMessageLen-4)))); k != CtcpEncodeTooLong {
		t.Fatal(k)
	}
}

func TestOffersAreEligibleOnlyByPrivmsgToOurNick(t *testing.T) {
	check := func(line string) bool {
		c := inbound(t, []byte(line))
		return c.MayCarryDccOffer([]byte("Me[1]"), CaseMappingRFC1459)
	}
	if !check(":b!u@h PRIVMSG Me[1] :\x01DCC SEND a 1 2 3\x01") ||
		!check(":b!u@h privmsg me{1} :\x01DCC SEND a 1 2 3\x01") ||
		check(":b!u@h NOTICE Me[1] :\x01DCC SEND a 1 2 3\x01") ||
		check(":b!u@h PRIVMSG #chan :\x01DCC SEND a 1 2 3\x01") ||
		check(":b!u@h PRIVMSG other,Me[1] :\x01DCC SEND a 1 2 3\x01") {
		t.Fatal()
	}
}

func TestInboundIgnoresWhatIsNotCtcp(t *testing.T) {
	for _, line := range []string{"PING :\x01X\x01", "PRIVMSG me :plain \x01DCC SEND a 1 2 3\x01", "PRIVMSG me", "PRIVMSG"} {
		m := mustParse(t, line)
		if _, ok, err := ExtractCtcp(&m); ok || err != nil {
			t.Fatalf("%q", line)
		}
	}
}

func TestInboundKeepsSenderAndCarrier(t *testing.T) {
	c := inbound(t, []byte(":bot!u@h NOTICE me :\x01VERSION x\x01"))
	if c.Carrier != CtcpCarrierNotice || !c.HasSender || string(c.Sender) != "bot" || string(c.Target) != "me" {
		t.Fatal(c)
	}
}

func TestAsciiFoldIgnoresUnicodeFolding(t *testing.T) {
	// U+017F folds to 's' under Unicode rules, and must not here.
	c := mustCtcp(t, "\x01DCC \xc5\xbfEND f 3232235777 5 1\x01", short)
	m, err := ParseDcc(c, ReplyTailNone)
	if err != nil || m.Kind != DccMessageOther || m.Other != DccUnknown {
		t.Fatal(m, err)
	}
	if !bytes.Equal(c.Tag(), []byte("DCC")) {
		t.Fatal()
	}
}
