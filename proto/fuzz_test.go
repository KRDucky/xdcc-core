// SPDX-License-Identifier: GPL-3.0-or-later

// Native fuzz targets, ported from fuzz/fuzz_targets/{irc_line,ctcp,dcc_message}.rs (Rust, removed in G0)
// and the checks in fuzz/src/lib.rs.
//
// A target fails on any broken property or panic. Allocation is measured with
// runtime.ReadMemStats TotalAlloc deltas around library calls only, so the
// harness's own allocations are not counted. TotalAlloc is process-wide, and
// while fuzzing, the worker's other goroutines allocate concurrently (one smoke
// run saw 5 KiB attributed to a 54-byte line). Every call here is
// deterministic, so an iteration whose allocation checks fail is run again,
// and only an input that fails them three times in a row is reported.
// Correctness checks fail at once.

package proto_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/KRDucky/xdcc-core/proto"
)

// allocCheck collects allocation failures for one attempt at an input.
type allocCheck struct {
	failures []string
}

func (a *allocCheck) fail(format string, args ...any) {
	a.failures = append(a.failures, fmt.Sprintf(format, args...))
}

func (a *allocCheck) bound(n uint64) {
	if n > allocLimit {
		a.fail("library allocated %d bytes for one input", n)
	}
}

// withAllocRetry runs body up to three times, until its allocation checks pass.
func withAllocRetry(t *testing.T, body func(a *allocCheck)) {
	t.Helper()
	for attempt := 1; ; attempt++ {
		var a allocCheck
		body(&a)
		if len(a.failures) == 0 {
			return
		}
		if attempt == 3 {
			t.Fatal(strings.Join(a.failures, "; "))
		}
	}
}

// checkRoundTrip: whatever the parser accepts must re-encode to the same value.
func checkRoundTrip(t *testing.T, m *proto.DCCMessage, pending proto.ReplyTailKind) {
	t.Helper()
	body, err := m.Encode()
	if err != nil {
		return
	}
	c, err := proto.ParseCTCP(body, proto.NewLineContext(0))
	if err != nil {
		t.Fatalf("encoded body %q did not parse: %v", body, err)
	}
	again, err := proto.ParseDCC(c, pending)
	if err != nil || !again.Equal(m) {
		t.Fatalf("round trip of %q: %v", body, err)
	}
}

// fuzzDecodeLine decodes one framed line through every layer, checking round
// trips, and returns the bytes the library allocated.
func fuzzDecodeLine(t *testing.T, line []byte) uint64 {
	t.Helper()
	var m proto.IRCMessage
	var err error
	total := measured(func() { m, err = proto.ParseIRCMessage(line) })
	if err != nil {
		return total
	}
	if m.MessageLen() > proto.MaxMessageLen {
		t.Fatal("message over budget")
	}
	total += measured(func() {
		tags := m.Tags()
		for _, ok := tags.Next(); ok; _, ok = tags.Next() {
		}
	})
	var in proto.InboundCTCP
	var ok bool
	total += measured(func() { in, ok, err = proto.ExtractCTCP(&m) })
	if !ok || err != nil {
		return total
	}
	for _, p := range allocPendings {
		var d proto.DCCMessage
		var derr error
		total += measured(func() { d, derr = proto.ParseDCC(in.CTCP, p) })
		if derr == nil {
			checkRoundTrip(t, &d, p)
		}
	}
	return total
}

// frameStream frames a stream given in two parts and decodes every line. The
// bound is the framer's buffer plus the costliest line.
func frameStream(t *testing.T, a *allocCheck, first, second []byte) []string {
	t.Helper()
	var framer *proto.LineFramer
	framerBytes := measured(func() { framer = proto.NewLineFramer() })
	var frames []string
	var worstLine, pushBytes uint64
	for _, rest := range [][]byte{first, second} {
		for len(rest) > 0 {
			var step proto.Step
			pushBytes += measured(func() { step = framer.Push(rest) })
			if step.Consumed <= 0 {
				t.Fatal("framer made no progress")
			}
			rest = rest[step.Consumed:]
			if step.HasFrame {
				switch step.Frame.Kind {
				case proto.FrameLine:
					if len(step.Frame.Line) > proto.MaxLineLen+1 {
						t.Fatal("line over budget")
					}
					worstLine = max(worstLine, fuzzDecodeLine(t, step.Frame.Line))
					frames = append(frames, "="+string(step.Frame.Line))
				case proto.FrameOversized:
					frames = append(frames, "!"+step.Frame.Oversized.String())
				}
			}
			if framer.Pending() > proto.MaxLineLen+1 {
				t.Fatal("pending over budget")
			}
		}
	}
	if pushBytes != 0 {
		a.fail("framer allocated %d bytes while framing", pushBytes)
	}
	a.bound(framerBytes + worstLine)
	return frames
}

// FuzzIrcLine checks framing and message parsing from raw stream bytes.
func FuzzIrcLine(f *testing.F) {
	f.Add([]byte(":b!u@h PRIVMSG me :\x01DCC SEND f 3232235777 5 1\x01\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		withAllocRetry(t, func(ac *allocCheck) {
			// The whole input also goes straight to the parser, unframed.
			ac.bound(measured(func() {
				if m, err := proto.ParseIRCMessage(data); err == nil {
					tags := m.Tags()
					for _, ok := tags.Next(); ok; _, ok = tags.Next() {
					}
				}
			}))
			// The frames must not depend on where the stream was cut.
			cut := 0
			if len(data) > 0 {
				cut = int(data[0]) * len(data) / 256
			}
			a := frameStream(t, ac, data[:cut], data[cut:])
			b := frameStream(t, ac, data, nil)
			if len(a) != len(b) {
				t.Fatalf("frames differ: %q vs %q", a, b)
			}
			for i := range a {
				if a[i] != b[i] {
					t.Fatalf("frames differ: %q vs %q", a, b)
				}
			}
		})
	})
}

// sizeClassSlack is what an accepted builder may allocate beyond its line, for
// size-class rounding.
const sizeClassSlack = 64

// checkBuilders runs both builders on a fuzz-controlled body.
func checkBuilders(t *testing.T, a *allocCheck, nick proto.BotNick, body []byte, budget proto.LineBudget) {
	t.Helper()
	fits := 8+len(nick.Bytes())+2+len(body) <= budget.Limit()
	builders := []func(proto.BotNick, []byte, proto.LineBudget) (proto.OutboundLine, error){proto.Privmsg, proto.CTCPPrivmsg}
	for _, build := range builders {
		var line proto.OutboundLine
		var err error
		n := measured(func() { line, err = build(nick, body, budget) })
		a.bound(n)
		if err != nil {
			if e := outboundErr(err); e.Kind != proto.OutboundTooLong && n != 0 {
				a.fail("a refused body allocated %d bytes", n)
			} else if n > errorValueBytes {
				a.fail("a too-long body allocated %d bytes", n)
			}
			continue
		}
		if !fits {
			t.Fatal("a line over budget was accepted")
		}
		if n > uint64(len(line.Bytes()))+sizeClassSlack {
			a.fail("accepted line of %d bytes allocated %d", len(line.Bytes()), n)
		}
		m, perr := proto.ParseIRCMessage(line.Bytes())
		if perr != nil || m.NumParams() != 2 || !bytes.Equal(m.Param(0), nick.Bytes()) || !bytes.Equal(m.Param(1), body) {
			t.Fatalf("%q does not parse back", line.Bytes())
		}
	}
}

// FuzzCtcp checks CTCP extraction and encoding, and the outbound validators.
func FuzzCtcp(f *testing.F) {
	f.Add([]byte("\x50\x01DCC SEND f 3232235777 5 1\x01"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 {
			return
		}
		withAllocRetry(t, func(ac *allocCheck) { fuzzCtcpOnce(t, ac, data) })
	})
}

func fuzzCtcpOnce(t *testing.T, ac *allocCheck, data []byte) {
	selector, body := int(data[0]), data[1:]
	line := proto.NewLineContext(selector * 4)
	var c proto.CTCP
	var err error
	ac.bound(measured(func() { c, err = proto.ParseCTCP(body, line) }))
	if err == nil {
		if c.NearLimit() != (selector*4 >= 480) {
			t.Fatal("near limit")
		}
		if encoded, eerr := proto.EncodeCTCP(c.Tag(), c.Args()); eerr == nil {
			again, aerr := proto.ParseCTCP(encoded, line)
			if aerr != nil || !bytes.Equal(again.Tag(), c.Tag()) || !bytes.Equal(again.Args(), c.Args()) || !again.FinalDelimiter() {
				t.Fatalf("%q does not round trip", encoded)
			}
		}
	}

	budget := proto.LineBudgetReserving(selector * 3)
	var accepted proto.OutboundLine
	n := measured(func() { accepted, err = proto.NewOutboundLine(body, budget) })
	ac.bound(n)
	if err == nil {
		b := accepted.Bytes()
		if len(b) > budget.Limit() || len(b) > proto.MaxMessageLen || bytes.ContainsAny(b, "\x00\r\n") {
			t.Fatalf("unsafe line %q", b)
		}
		if n > uint64(len(b))+sizeClassSlack {
			ac.fail("accepted line of %d bytes allocated %d", len(b), n)
		}
	} else if outboundErr(err).Kind == proto.OutboundTooLong {
		if n > errorValueBytes {
			ac.fail("a too-long line allocated %d bytes", n)
		}
	} else if n != 0 {
		ac.fail("a refused line allocated %d bytes", n)
	}

	n = measured(func() { _, err = proto.EncodeCTCP([]byte("X"), body) })
	ac.bound(n)
	if err != nil && n != 0 {
		ac.fail("a refused CTCP body allocated")
	}
	n = measured(func() { _, err = proto.NewWireName(body) })
	ac.bound(n)
	if err != nil && n != 0 {
		ac.fail("a refused name allocated")
	}

	var nick proto.BotNick
	n = measured(func() { nick, err = proto.ParseBotNick(body) })
	ac.bound(n)
	if err == nil {
		for _, b := range nick.Bytes() {
			if b < 0x20 || b == 0x7F {
				t.Fatal("control byte in nick")
			}
		}
		checkBuilders(t, ac, nick, []byte("x"), budget)
	} else if n != 0 {
		ac.fail("a refused nick allocated")
	}
	bot, _ := proto.ParseBotNick([]byte("Bot"))
	checkBuilders(t, ac, bot, body, budget)
}

var dccKinds = [...]string{"SEND ", "RESUME ", "ACCEPT ", ""}

// FuzzDccMessage checks DCC parsing with the context bytes chosen by the fuzzer.
func FuzzDccMessage(f *testing.F) {
	f.Add([]byte("\x10f 3232235777 5000 1024"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 {
			return
		}
		selector, args := data[0], data[1:]
		kind := dccKinds[selector&3]
		pending := allocPendings[int(selector>>2&3)%len(allocPendings)]
		closed := selector&16 != 0
		near := selector&32 != 0

		body := make([]byte, 0, len(args)+16)
		body = append(body, "\x01DCC "...)
		body = append(body, kind...)
		body = append(body, args...)
		if closed {
			body = append(body, 1)
		}
		line := proto.NewLineContext(100)
		if near {
			line = proto.NewLineContext(480)
		}
		c, err := proto.ParseCTCP(body, line)
		if err != nil {
			return
		}
		var m proto.DCCMessage
		withAllocRetry(t, func(ac *allocCheck) {
			ac.bound(measured(func() { m, err = proto.ParseDCC(c, pending) }))
		})
		if err == nil {
			checkRoundTrip(t, &m, pending)
		}

		// Ask the parser, since a 0x01 inside args also closes the body.
		if c.FinalDelimiter() {
			if k, ok := parseKind(err); ok && k == proto.DCCParseSuspectedTruncation {
				t.Fatal("suspected truncation with a closing delimiter")
			}
		} else if err == nil && m.Kind != proto.DCCMessageOther && near {
			t.Fatal("unclosed message accepted near the limit")
		}
	})
}
