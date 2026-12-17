// SPDX-License-Identifier: GPL-3.0-or-later

// Checks the M1 bound: no input makes the library allocate over 16 KiB.
// Ported from tests/alloc_bound.rs (Rust, removed in G0).
//
// Go counts heap bytes with runtime.ReadMemStats TotalAlloc deltas, rounded up
// to the allocator's size classes, and escape analysis may keep values on the
// stack. So the numbers are not comparable with Rust's. The test must not run
// in parallel with anything: TotalAlloc is process-wide. Inputs are built
// before each measurement opens.
//
// Measured on go1.27.1 linux/amd64 (2026-12-15), single goroutine:
//
//	framer buffer and struct                       9520 bytes (Rust: 8702);
//	                                               once 9744, from unrelated
//	                                               runtime noise
//	framing itself (every Push)                       0 bytes
//	worst line, hostile and maximum inputs         1440 bytes (one 480-byte
//	                                               WireName per pending kind)
//	worst framer + line                           10960 bytes of 16384
//	refused DCC parse, CTCP encode, nick, name        0 bytes
//	refused privmsg/ctcp_privmsg/line (TooLong)      24 bytes (the error value,
//	                                               the same for 389 B to 64 MiB)
//	privmsg at the default limit (401 bytes)        416 bytes (size class)
//	parse and decode of a refused offer line          0 objects (AllocsPerRun)

package proto_test

import (
	"bytes"
	"errors"
	"runtime"
	"slices"
	"testing"

	"github.com/KRDucky/xdcc-core/proto"
)

const allocLimit = 16 * 1024

// measured returns the heap bytes allocated while call runs.
// measured is what call allocated in one run, by the process-wide heap
// counter.
func measured(call func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	call()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// attempts is how often a measurement is repeated at most. TotalAlloc is
// process-wide, so another goroutine (a test's leftover, or the fuzzing
// worker's own coordination) can add bytes to a window, and on a starved CI
// runner to several in a row; the library is deterministic, so the smallest
// of the runs is its own figure. A run that allocated nothing ends the
// search, since no run can go lower: a real allocation never measures zero.
const attempts = 10

// leastOf is the least that call allocated over several runs. call must be
// repeatable.
func leastOf(call func()) uint64 {
	least := measured(call)
	for i := 1; i < attempts && least != 0; i++ {
		least = min(least, measured(call))
	}
	return least
}

type allocResult struct {
	framer, push, worstLine uint64
}

var allocPendings = [...]proto.ReplyTailKind{proto.ReplyTailNone, proto.ReplyTailActive, proto.ReplyTailPassive}

// decodeLine runs one line through every layer, and drops every value.
func decodeLine(line []byte) {
	m, err := proto.ParseIRCMessage(line)
	if err != nil {
		return
	}
	tags := m.Tags()
	for _, ok := tags.Next(); ok; _, ok = tags.Next() {
	}
	in, ok, err := proto.ExtractCTCP(&m)
	if !ok || err != nil {
		return
	}
	for _, p := range allocPendings {
		_, _ = proto.ParseDCC(in.CTCP, p)
	}
}

// libraryBytes measures framing and decoding of input, which the caller built.
//
// Decoded values are dropped between lines, so the bound is the framer's
// buffer plus the most any one line needs. The framer must never grow.
// leastLibraryBytes is the field-wise least of several libraryBytes runs, each
// with a fresh framer.
func leastLibraryBytes(input []byte) allocResult {
	r := libraryBytes(input)
	for range attempts - 1 {
		o := libraryBytes(input)
		r = allocResult{min(r.framer, o.framer), min(r.push, o.push), min(r.worstLine, o.worstLine)}
	}
	return r
}

func libraryBytes(input []byte) allocResult {
	var r allocResult
	var framer *proto.LineFramer
	r.framer = measured(func() { framer = proto.NewLineFramer() })
	rest := input
	for len(rest) > 0 {
		var step proto.Step
		r.push += measured(func() { step = framer.Push(rest) })
		rest = rest[step.Consumed:]
		if step.HasFrame && step.Frame.Kind == proto.FrameLine {
			line := step.Frame.Line
			r.worstLine = max(r.worstLine, measured(func() { decodeLine(line) }))
		}
	}
	return r
}

func TestLibraryAllocationsStayWithinTheBound(t *testing.T) {
	framerAllocatesOnceAndAFailedDecodeAllocatesNothing(t)
	hostileInputsStayWithinTheBound(t)
	maximumBudgetsStayWithinTheBound(t)
	oversizedOutboundValuesAreRefusedBeforeAllocating(t)
	aLineAtTheLimitAllocatesOnlyItself(t)
	parsingALineAllocatesNoObjects(t)
}

func framerAllocatesOnceAndAFailedDecodeAllocatesNothing(t *testing.T) {
	got := leastLibraryBytes(nil).framer
	t.Logf("framer: %d bytes", got)
	if got < proto.MaxLineLen+1 || got > proto.MaxLineLen+1+1024 {
		t.Fatalf("framer allocated %d bytes", got)
	}
	c, err := proto.ParseCTCP([]byte("\x01DCC SEND f.bin 3232235777 70000 1024\x01"), proto.NewLineContext(100))
	if err != nil {
		t.Fatal(err)
	}
	var perr error
	if n := leastOf(func() { _, perr = proto.ParseDCC(c, proto.ReplyTailNone) }); n != 0 || perr == nil {
		t.Fatalf("refused parse allocated %d bytes (%v)", n, perr)
	}
}

func hostileInputsStayWithinTheBound(t *testing.T) {
	// Each line fills the 510-byte budget, so these reach the decoder.
	head := []byte(":b!u@h PRIVMSG me :\x01DCC SEND ")
	tail := []byte(" 3232235777 5000 1024\x01")
	nameLen := proto.MaxMessageLen - len(head) - len(tail)
	offer := slices.Concat(head, bytes.Repeat([]byte("n"), nameLen), tail, []byte("\r\n"))
	manyTokens := slices.Concat(head, bytes.Repeat([]byte("a "), nameLen/2-1), []byte("a"), tail, []byte("\r\n"))
	// The name has two bytes: Go converts a one-byte string without
	// allocating, and decoding is detected here by its allocation.
	tags := slices.Concat([]byte("@"), bytes.Repeat([]byte("a=b;"), 2000), []byte(" "), head, []byte("fb"), tail, []byte("\r\n"))
	cases := []struct {
		name    string
		input   []byte
		decodes bool
	}{
		{"empty", nil, false},
		{"longest offer", offer, true},
		{"many tokens", manyTokens, true},
		{"many tags", tags, true},
		{"many offers", bytes.Repeat(offer, 200), true},
		{"one megabyte, no newline", bytes.Repeat([]byte("x"), 1<<20), false},
		{"one megabyte of oversized tags", bytes.Repeat([]byte("@"), 1<<20), false},
	}
	for _, c := range cases {
		got := leastLibraryBytes(c.input)
		t.Logf("%-32s framer %6d bytes, worst line %5d bytes", c.name, got.framer, got.worstLine)
		if got.push != 0 {
			t.Fatalf("%s: the framer grew", c.name)
		}
		if got.framer+got.worstLine > allocLimit {
			t.Fatalf("%s: %d + %d", c.name, got.framer, got.worstLine)
		}
		if (got.worstLine > 0) != c.decodes {
			t.Fatalf("%s must reach the decoder or must not", c.name)
		}
	}
}

// The largest line the budgets allow, at both limits at once.
func maximumBudgetsStayWithinTheBound(t *testing.T) {
	tags := slices.Concat([]byte("@"), bytes.Repeat([]byte("a"), proto.MaxTagSectionLen-2), []byte(" "))
	head := []byte(":b!u@h PRIVMSG me :\x01DCC SEND ")
	tail := []byte(" 3232235777 5000 1024\x01")
	name := bytes.Repeat([]byte("n"), proto.MaxMessageLen-len(head)-len(tail))
	for _, term := range []string{"\r\n", "\n"} {
		got := leastLibraryBytes(slices.Concat(tags, head, name, tail, []byte(term)))
		t.Logf("maximum tagged line             framer %6d bytes, worst line %5d bytes", got.framer, got.worstLine)
		if got.push != 0 || got.worstLine == 0 || got.framer+got.worstLine > allocLimit {
			t.Fatalf("%+v", got)
		}
	}
}

func outboundErr(err error) proto.OutboundError {
	var e *proto.OutboundError
	if errors.As(err, &e) {
		return *e
	}
	return proto.OutboundError{Kind: 255}
}

// errorValueBytes is what one TooLong error value may cost: Go boxes it.
const errorValueBytes = 32

func oversizedOutboundValuesAreRefusedBeforeAllocating(t *testing.T) {
	bot, _ := proto.ParseBotNick([]byte("Bot"))
	budget := proto.DefaultLineBudget()
	overhead := len("PRIVMSG Bot :")
	for _, size := range []int{budget.Limit() - overhead + 1, 1 << 16, 1 << 20, 1 << 26} {
		plain := bytes.Repeat([]byte("x"), size)
		ctcp := bytes.Repeat([]byte("x"), size)
		ctcp[0], ctcp[size-1] = 1, 1
		tooLong := proto.OutboundError{Kind: proto.OutboundTooLong, Len: overhead + size, Limit: budget.Limit()}

		var err error
		n := leastOf(func() { _, err = proto.Privmsg(bot, plain, budget) })
		t.Logf("privmsg of %9d bytes: %d bytes allocated", size, n)
		if outboundErr(err) != tooLong || n > errorValueBytes {
			t.Fatalf("privmsg %d: %v, %d bytes", size, err, n)
		}
		n = leastOf(func() { _, err = proto.CTCPPrivmsg(bot, ctcp, budget) })
		t.Logf("ctcp_privmsg of %9d bytes: %d bytes allocated", size, n)
		if outboundErr(err) != tooLong || n > errorValueBytes {
			t.Fatalf("ctcp_privmsg %d: %v, %d bytes", size, err, n)
		}

		// Injection is still named as injection, however long the value is.
		hostile := bytes.Repeat([]byte("x"), size)
		hostile[size/2] = '\n'
		n = leastOf(func() { _, err = proto.Privmsg(bot, hostile, budget) })
		if outboundErr(err).Kind != proto.OutboundForbiddenByte || n != 0 {
			t.Fatalf("hostile %d: %v, %d bytes", size, err, n)
		}

		if size > proto.MaxMessageLen {
			var lineErr, tagErr, nickErr, nameErr error
			n = leastOf(func() {
				_, lineErr = proto.NewOutboundLine(plain, budget)
				_, tagErr = proto.EncodeCTCP([]byte("X"), plain)
				_, nickErr = proto.ParseBotNick(plain)
				_, nameErr = proto.NewWireName(plain)
			})
			var ce *proto.CTCPEncodeError
			var ne *proto.NameError
			if outboundErr(lineErr).Kind != proto.OutboundTooLong ||
				!errors.As(tagErr, &ce) || ce.Kind != proto.CTCPEncodeTooLong ||
				outboundErr(nickErr).Kind != proto.OutboundBadNick ||
				!errors.As(nameErr, &ne) || ne.Kind != proto.NameTooLong {
				t.Fatalf("other builders %d", size)
			}
			// Only the line's TooLong error value is allocated.
			if n > errorValueBytes {
				t.Fatalf("other builders %d: %d bytes", size, n)
			}
		}
	}
}

func aLineAtTheLimitAllocatesOnlyItself(t *testing.T) {
	bot, _ := proto.ParseBotNick([]byte("Bot"))
	budget := proto.DefaultLineBudget()
	body := bytes.Repeat([]byte("x"), budget.Limit()-len("PRIVMSG Bot :"))
	var line proto.OutboundLine
	var err error
	n := leastOf(func() { line, err = proto.Privmsg(bot, body, budget) })
	t.Logf("privmsg at the limit: %d bytes allocated", n)
	if err != nil || len(line.Bytes()) != budget.Limit() {
		t.Fatal(err)
	}
	// One buffer, rounded up to a size class.
	if n < uint64(budget.Limit()) || n > uint64(budget.Limit())+32 {
		t.Fatalf("%d bytes", n)
	}
}

func parsingALineAllocatesNoObjects(t *testing.T) {
	line := []byte("@a=1;b :bot!u@h PRIVMSG me :\x01DCC SEND f 3232235777 70000 1\x01")
	allocs := testing.AllocsPerRun(100, func() { decodeLine(line) })
	if allocs != 0 {
		t.Fatalf("%v allocations", allocs)
	}
}
