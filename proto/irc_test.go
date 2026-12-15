// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"bytes"
	"errors"
	"testing"
)

func mustParse(t *testing.T, line string) IrcMessage {
	t.Helper()
	m, err := ParseIrcMessage([]byte(line))
	if err != nil {
		t.Fatalf("%q: %v", line, err)
	}
	return m
}

func ircKind(err error) (IrcErrorKind, bool) {
	var e *IrcError
	if errors.As(err, &e) {
		return e.Kind, true
	}
	return 0, false
}

func paramsEqual(got [][]byte, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if string(got[i]) != want[i] {
			return false
		}
	}
	return true
}

func TestParsesSourceCommandAndTrailing(t *testing.T) {
	m := mustParse(t, ":bot!u@h.example PRIVMSG me :hello  there ")
	if s, ok := m.Source(); !ok || string(s) != "bot!u@h.example" {
		t.Fatalf("source %q", s)
	}
	if n, ok := m.SourceNick(); !ok || string(n) != "bot" {
		t.Fatalf("nick %q", n)
	}
	if string(m.Command()) != "PRIVMSG" || !paramsEqual(m.Params(), "me", "hello  there ") {
		t.Fatalf("%q %q", m.Command(), m.Params())
	}
}

func TestServerSourceIsItsOwnNick(t *testing.T) {
	m := mustParse(t, ":irc.example 001 me :hi")
	if n, _ := m.SourceNick(); string(n) != "irc.example" || string(m.Command()) != "001" {
		t.Fatal(string(n))
	}
}

func TestRepeatedSpacesSeparateFields(t *testing.T) {
	m := mustParse(t, ":a  CMD   x  y")
	if !paramsEqual(m.Params(), "x", "y") {
		t.Fatalf("%q", m.Params())
	}
	m = mustParse(t, "CMD x  ")
	if !paramsEqual(m.Params(), "x") {
		t.Fatalf("%q", m.Params())
	}
}

func TestEmptyTrailingIsAParameter(t *testing.T) {
	m := mustParse(t, "CMD x :")
	if !paramsEqual(m.Params(), "x", "") {
		t.Fatalf("%q", m.Params())
	}
}

func TestNonUTF8Survives(t *testing.T) {
	m := mustParse(t, "PRIVMSG me :\xff\xfe")
	if string(m.Param(1)) != "\xff\xfe" {
		t.Fatal()
	}
}

func TestFifteenthParameterAbsorbsTheRest(t *testing.T) {
	m := mustParse(t, "C 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 :17")
	if m.NumParams() != MaxParams || string(m.Param(13)) != "14" || string(m.Param(14)) != "15 16 :17" {
		t.Fatalf("%q", m.Params())
	}
}

func TestTagsAreLazyAndKeepRawValues(t *testing.T) {
	m := mustParse(t, "@a=1;+b;;c=x\\sy;d= :s CMD")
	var tags []Tag
	for tag := range m.Tags().All() {
		tags = append(tags, tag)
	}
	if len(tags) != 4 {
		t.Fatalf("%d tags", len(tags))
	}
	if string(tags[0].Key) != "a" || !tags[0].HasValue || string(tags[0].Value) != "1" {
		t.Fatal(tags[0])
	}
	if string(tags[1].Key) != "+b" || tags[1].HasValue {
		t.Fatal(tags[1])
	}
	if string(tags[2].Value) != "x\\sy" || !tags[3].HasValue || len(tags[3].Value) != 0 {
		t.Fatal(tags[2:])
	}
}

func TestBudgetsAreIndependent(t *testing.T) {
	exact := append(append([]byte("@"), bytes.Repeat([]byte("a"), MaxTagSectionLen-2)...), ' ')
	body := func(n int) []byte { return append([]byte("C "), bytes.Repeat([]byte("x"), n-2)...) }

	line := append(append([]byte(nil), exact...), body(MaxMessageLen)...)
	if len(line) != MaxLineLen {
		t.Fatal(len(line))
	}
	m, err := ParseIrcMessage(line)
	if err != nil || m.MessageLen() != MaxMessageLen {
		t.Fatal(err)
	}
	// Spare tag space does not lengthen a message.
	line = append([]byte("@a "), body(MaxMessageLen+1)...)
	if k, _ := ircKind(errOf(ParseIrcMessage(line))); k != IrcMessageTooLong {
		t.Fatal(k)
	}
	// A short message does not lengthen the tags.
	over := append(append([]byte("@"), bytes.Repeat([]byte("a"), MaxTagSectionLen-1)...), " C"...)
	if k, _ := ircKind(errOf(ParseIrcMessage(over))); k != IrcTagsTooLong {
		t.Fatal(k)
	}
	if k, _ := ircKind(errOf(ParseIrcMessage(body(MaxMessageLen + 1)))); k != IrcMessageTooLong {
		t.Fatal(k)
	}
	if _, err := ParseIrcMessage(body(MaxMessageLen)); err != nil {
		t.Fatal(err)
	}
}

func errOf[T any](_ T, err error) error { return err }

func TestTagSectionWithNoSpaceIsRefused(t *testing.T) {
	if k, _ := ircKind(errOf(ParseIrcMessage([]byte("@a=1")))); k != IrcMissingCommand {
		t.Fatal(k)
	}
	if k, _ := ircKind(errOf(ParseIrcMessage(bytes.Repeat([]byte("@"), MaxTagSectionLen+1)))); k != IrcTagsTooLong {
		t.Fatal(k)
	}
}

func TestMalformedLinesAreRefused(t *testing.T) {
	cases := []struct {
		line string
		want IrcErrorKind
	}{
		{"", IrcMissingCommand}, {"   ", IrcMissingCommand}, {":", IrcEmptyPrefix},
		{": CMD", IrcEmptyPrefix}, {":src", IrcMissingCommand}, {"@t :src", IrcMissingCommand},
		{"12", IrcBadCommand}, {"C1 x", IrcBadCommand}, {"1234 x", IrcBadCommand},
	}
	for _, c := range cases {
		k, ok := ircKind(errOf(ParseIrcMessage([]byte(c.line))))
		if !ok || k != c.want {
			t.Fatalf("%q: %v", c.line, k)
		}
	}
}

func TestControlBytesAreRefusedAnywhere(t *testing.T) {
	for _, line := range []string{"CMD a\rb", "CMD a\nb", "CMD a\x00b", "@a\x00 CMD", "CMD\r"} {
		if k, ok := ircKind(errOf(ParseIrcMessage([]byte(line)))); !ok || k != IrcForbiddenByte {
			t.Fatalf("%q", line)
		}
	}
}

func TestIrcErrorTextMatchesRust(t *testing.T) {
	if got := (&IrcError{Kind: IrcBadCommand}).Error(); got != "invalid command" {
		t.Fatal(got)
	}
}
