// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"errors"
	"fmt"
	"testing"
)

// Every refusal is a value that errors.Is matches by kind, and a one-byte
// refusal boxes without allocating, whatever its kind.
func TestErrorValuesMatchByKindAndBoxWithoutAllocating(t *testing.T) {
	type check struct {
		name  string
		kinds int
		make  func(k uint8) error // the package's own constructor
		value func(k uint8) error // what a caller writes
	}
	checks := []check{
		{"IRCError", 6, func(k uint8) error { return ircError(IRCErrorKind(k)) },
			func(k uint8) error { return IRCError{Kind: IRCErrorKind(k)} }},
		{"CTCPError", 4, func(k uint8) error { return ctcpError(CTCPErrorKind(k)) },
			func(k uint8) error { return CTCPError{Kind: CTCPErrorKind(k)} }},
		{"CTCPEncodeError", 3, func(k uint8) error { return ctcpEncodeError(CTCPEncodeErrorKind(k)) },
			func(k uint8) error { return CTCPEncodeError{Kind: CTCPEncodeErrorKind(k)} }},
		{"DCCParseError", len(dccParseNames), func(k uint8) error { return dccParseError(DCCParseErrorKind(k)) },
			func(k uint8) error { return DCCParseError{Kind: DCCParseErrorKind(k)} }},
		{"DCCEncodeError", 6, func(k uint8) error { return dccEncodeError(DCCEncodeErrorKind(k)) },
			func(k uint8) error { return DCCEncodeError{Kind: DCCEncodeErrorKind(k)} }},
		{"NameError", 5, func(k uint8) error { return nameError(NameErrorKind(k)) },
			func(k uint8) error { return NameError{Kind: NameErrorKind(k)} }},
		{"OutboundError", 4, func(k uint8) error { return outboundError(OutboundErrorKind(k)) },
			func(k uint8) error { return OutboundError{Kind: OutboundErrorKind(k)} }},
	}
	for _, c := range checks {
		for k := range c.kinds {
			err := c.make(uint8(k))
			wrapped := fmt.Errorf("context: %w", err)
			if !errors.Is(wrapped, c.value(uint8(k))) {
				t.Errorf("%s kind %d does not match its own kind", c.name, k)
			}
			if errors.Is(wrapped, c.value(uint8(k+1))) {
				t.Errorf("%s kind %d matches kind %d", c.name, k, k+1)
			}
			if n := testing.AllocsPerRun(100, func() { err = c.make(uint8(k)) }); n != 0 {
				t.Errorf("%s kind %d: %v allocations", c.name, k, n)
			}
		}
	}
	// Different types never match, even with the same kind number.
	if errors.Is(IRCError{Kind: 0}, CTCPError{Kind: 0}) {
		t.Error("IRCError matched CTCPError")
	}
}

// OutboundError matches by kind alone: Len and Limit describe one refusal.
func TestOutboundErrorIsIgnoresLenAndLimit(t *testing.T) {
	bot, _ := ParseBotNick([]byte("Bot"))
	_, err := Privmsg(bot, rep('x', 600), DefaultLineBudget())
	if !errors.Is(err, OutboundError{Kind: OutboundTooLong}) {
		t.Fatalf("%v is not TooLong", err)
	}
	if errors.Is(err, OutboundError{Kind: OutboundEmpty}) {
		t.Fatal("TooLong matched Empty")
	}
	var e OutboundError
	if !errors.As(err, &e) || e.Len != len("PRIVMSG Bot :")+600 || e.Limit != DefaultLineBudget().Limit() {
		t.Fatalf("%+v", e)
	}
}

// A caller that changes the error it read changes only its own copy. With
// shared pointers, setting Kind on one refusal changed every later one.
func TestChangingAReadErrorChangesNothingElse(t *testing.T) {
	_, err := ParseIRCMessage([]byte("x\ny"))
	var e IRCError
	if !errors.As(err, &e) || e.Kind != IRCForbiddenByte {
		t.Fatal(err)
	}
	e.Kind = IRCBadCommand
	_, again := ParseIRCMessage([]byte("x\ny"))
	if again.Error() != "line contains CR, LF, or NUL" || !errors.Is(again, IRCError{Kind: IRCForbiddenByte}) {
		t.Fatalf("later refusal changed: %v", again)
	}
}
