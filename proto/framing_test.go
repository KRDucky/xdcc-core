// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
)

// frames feeds all of input and records each frame as a string: the line, or
// "!Tags" / "!Message" for an oversized one.
func frames(t *testing.T, f *LineFramer, input []byte) []string {
	t.Helper()
	out := []string{}
	for len(input) > 0 {
		step := f.Push(input)
		if step.Consumed <= 0 {
			t.Fatal("no progress")
		}
		input = input[step.Consumed:]
		if step.HasFrame {
			switch step.Frame.Kind {
			case FrameLine:
				out = append(out, string(step.Frame.Line))
			case FrameOversized:
				out = append(out, "!"+step.Frame.Oversized.String())
			}
		}
	}
	return out
}

func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func rep(c byte, n int) []byte { return bytes.Repeat([]byte{c}, n) }

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func TestCrlfAndLoneLfBothEndALine(t *testing.T) {
	expect(t, frames(t, NewLineFramer(), []byte("A b\r\nC d\n")), "A b", "C d")
}

func TestEmptyLinesAreSkipped(t *testing.T) {
	expect(t, frames(t, NewLineFramer(), []byte("\r\n\n\r\nA\r\n")), "A")
}

func TestOnlyOneCrIsRemovedAndInnerCrStays(t *testing.T) {
	expect(t, frames(t, NewLineFramer(), []byte("A\r\r\nB\rC\n")), "A\r", "B\rC")
}

func TestALineSplitAtEveryBoundaryIsIdentical(t *testing.T) {
	stream := []byte(":a!b@c PRIVMSG me :x y\r\nPING :z\n\r\n@t=1 C\r\n")
	want := frames(t, NewLineFramer(), stream)
	for cut := 0; cut <= len(stream); cut++ {
		f := NewLineFramer()
		got := frames(t, f, stream[:cut])
		got = append(got, frames(t, f, stream[cut:])...)
		if !slices.Equal(got, want) {
			t.Fatalf("cut at %d: %q", cut, got)
		}
	}
}

func TestUnterminatedInputStaysPendingAndIsNeverReturned(t *testing.T) {
	f := NewLineFramer()
	expect(t, frames(t, f, []byte("PING")))
	if f.Pending() != 4 {
		t.Fatal(f.Pending())
	}
	f.Reset()
	if f.Pending() != 0 {
		t.Fatal(f.Pending())
	}
	expect(t, frames(t, f, []byte("X\n")), "X")
}

func TestMessageBoundaryWithEachTerminator(t *testing.T) {
	exact := rep('x', MaxMessageLen)
	f := NewLineFramer()
	for _, end := range []string{"\r\n", "\n"} {
		expect(t, frames(t, f, cat(exact, []byte(end))), string(exact))
	}
	expect(t, frames(t, f, cat(exact, []byte("x\n"))), "!Message")
	// A CR that turns out not to end the line is an extra byte, not a terminator.
	expect(t, frames(t, f, cat(exact, []byte("\rb\nN\n"))), "!Message", "N")
	expect(t, frames(t, f, cat(exact, []byte("\r"))))
	if f.Pending() != MaxMessageLen+1 {
		t.Fatal(f.Pending())
	}
}

func TestTagBoundaryIsIndependentOfTheMessageBudget(t *testing.T) {
	tags := cat([]byte("@"), rep('a', MaxTagSectionLen-2), []byte(" "))
	message := rep('x', MaxMessageLen)
	full := cat(tags, message)
	if len(full) != MaxLineLen {
		t.Fatal(len(full))
	}
	f := NewLineFramer()
	expect(t, frames(t, f, cat(full, []byte("\r\n"))), string(full))
	expect(t, frames(t, f, cat(tags, message, []byte("x\nN\n"))), "!Message", "N")
	expect(t, frames(t, f, cat([]byte("@"), rep('a', MaxTagSectionLen), []byte(" C\nN\n"))), "!Tags", "N")
}

func TestLongTagSectionWithNoSpaceReachesTheParser(t *testing.T) {
	tags := cat([]byte("@"), rep('a', 1000))
	expect(t, frames(t, NewLineFramer(), cat(tags, []byte("\r\n"))), string(tags))
}

func TestOversizedInputWithoutANewlineStaysBounded(t *testing.T) {
	f := NewLineFramer()
	capacity := cap(f.buffer)
	chunk := rep('x', 4096)
	seen := 0
	for range 1000 {
		seen += len(frames(t, f, chunk))
		if f.Pending() > MaxMessageLen+1 {
			t.Fatal(f.Pending())
		}
	}
	if seen != 1 || !f.IsDiscarding() || cap(f.buffer) != capacity {
		t.Fatal(seen, f.IsDiscarding())
	}
	expect(t, frames(t, f, []byte("tail\nA\n")), "A")
	if f.IsDiscarding() {
		t.Fatal()
	}
}

func TestNoFragmentOfAnOversizedLineSurvives(t *testing.T) {
	expect(t, frames(t, NewLineFramer(), cat(rep('x', 2000), []byte("PRIVMSG me :evil\r\n"))), "!Message")
}

// The buffer is allocated once, and no state or budget ever regrows it.
func TestTheBufferStaysFixedThroughEveryState(t *testing.T) {
	maximum := cat([]byte("@"), rep('a', MaxTagSectionLen-2), []byte(" "), rep('x', MaxMessageLen))
	if len(maximum) != MaxLineLen {
		t.Fatal()
	}
	f := NewLineFramer()
	capacity := cap(f.buffer)
	if capacity != MaxLineLen+1 {
		t.Fatal(capacity)
	}
	start := &f.buffer[:1][0]
	check := func(state string) {
		t.Helper()
		if cap(f.buffer) != capacity || &f.buffer[:1][0] != start {
			t.Fatal(state)
		}
	}
	check("empty")
	expect(t, frames(t, f, []byte("PART")))
	check("partly filled")
	expect(t, frames(t, f, []byte("IAL\n")), "PARTIAL")
	check("completed line")

	// Stop at a finished line, so the next call sees that state directly.
	step := f.Push([]byte("DONE\nNEXT"))
	if step.Consumed != 5 || !f.finishedLine {
		t.Fatal(step.Consumed)
	}
	check("line just returned")
	expect(t, frames(t, f, []byte("NEXT\n")), "NEXT")

	expect(t, frames(t, f, cat(maximum, []byte("\r\n"))), string(maximum))
	check("maximum tag and message budgets")

	expect(t, frames(t, f, cat(maximum, []byte("\r"))))
	if f.Pending() != cap(f.buffer) {
		t.Fatal(f.Pending())
	}
	check("buffer full, waiting for LF")
	expect(t, frames(t, f, []byte("\n")), string(maximum))

	if n := len(frames(t, f, rep('x', 20000))); n != 1 || !f.IsDiscarding() {
		t.Fatal(n)
	}
	check("discard mode")
	expect(t, frames(t, f, []byte("\nA\n")), "A")

	frames(t, f, []byte("PART"))
	f.Reset()
	check("reset")
}

func TestResetLeavesDiscardMode(t *testing.T) {
	f := NewLineFramer()
	frames(t, f, rep('x', 1000))
	if !f.IsDiscarding() {
		t.Fatal()
	}
	f.Reset()
	expect(t, frames(t, f, []byte("A\n")), "A")
}

func TestZeroFramerIsUsable(t *testing.T) {
	var f LineFramer
	expect(t, frames(t, &f, []byte("A\r\nB")), "A")
	if cap(f.buffer) != MaxLineLen+1 {
		t.Fatal(fmt.Sprint(cap(f.buffer)))
	}
}
