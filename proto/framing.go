// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import "bytes"

// Oversized says which budget an oversized line exceeded.
type Oversized uint8

const (
	// OversizedTags: the tag section passed MaxTagSectionLen.
	OversizedTags Oversized = iota
	// OversizedMessage: the message outside the tags passed MaxMessageLen.
	OversizedMessage
)

// String returns the variant's name, as in the Rust implementation.
func (o Oversized) String() string {
	switch o {
	case OversizedTags:
		return "Tags"
	case OversizedMessage:
		return "Message"
	default:
		return "Invalid"
	}
}

// FrameKind says what the framer found.
type FrameKind uint8

const (
	// FrameLine: a complete line, without its terminator.
	FrameLine FrameKind = iota
	// FrameOversized: a line was refused. Reported once for each oversized line.
	FrameOversized
)

// String returns the variant's name.
func (k FrameKind) String() string {
	switch k {
	case FrameLine:
		return "Line"
	case FrameOversized:
		return "Oversized"
	default:
		return "Invalid"
	}
}

// Frame is what the framer found in the input.
type Frame struct {
	// Kind says which of the other fields is set.
	Kind FrameKind
	// Line is the complete line for FrameLine. It aliases the framer's buffer
	// and is valid only until the next call to Push or Reset.
	Line []byte
	// Oversized names the exceeded budget for FrameOversized.
	Oversized Oversized
}

// Step is the result of one LineFramer.Push.
type Step struct {
	// Consumed is the number of bytes taken from the input. Call Push again
	// with the rest.
	Consumed int
	// Frame is the frame that ended within those bytes, if HasFrame is set.
	Frame Frame
	// HasFrame reports whether a frame ended.
	HasFrame bool
}

// LineFramer splits a byte stream into lines, using one fixed buffer.
//
// LF ends a line, and one CR before it is removed. A CR elsewhere is not a
// terminator, so it stays in the line for ParseIRCMessage to refuse. Empty
// lines are skipped. Frames do not depend on how the stream was chunked.
//
// # Oversized lines
//
// The budget is checked as bytes arrive, so memory never grows past the
// buffer, even if no LF ever comes. On the first byte over budget the framer
// reports FrameOversized, clears the buffer, and discards through the next LF.
// No fragment of an oversized line is ever returned, because a cut line can
// parse as a shorter, valid one. The line after that LF frames normally. A host
// can watch IsDiscarding to apply its own limit on the wait.
//
// A framer is one connection's position in a stream. Do not copy one; use a
// pointer. The zero value is ready to use and allocates its buffer on the
// first Push. A framer is not safe for concurrent use.
type LineFramer struct {
	buffer []byte
	// messageStart is where the part after the tag section starts, once known.
	messageStart    int
	hasMessageStart bool
	discarding      bool
	finishedLine    bool
}

// NewLineFramer creates a framer, allocating its whole buffer of MaxLineLen+1
// bytes. The extra byte holds a CR after a maximum-length line.
func NewLineFramer() *LineFramer {
	return &LineFramer{buffer: make([]byte, 0, MaxLineLen+1)}
}

// Push reads input until a frame ends or the input runs out.
//
// A returned line aliases the framer's buffer and is valid only until the
// next call to Push or Reset.
func (f *LineFramer) Push(input []byte) Step {
	if f.buffer == nil {
		f.buffer = make([]byte, 0, MaxLineLen+1)
	}
	if f.finishedLine {
		f.clearLine()
	}
	consumed := 0
	for consumed < len(input) {
		if f.discarding {
			if at := bytes.IndexByte(input[consumed:], '\n'); at >= 0 {
				consumed += at + 1
				f.discarding = false
			} else {
				consumed = len(input)
			}
			continue
		}
		b := input[consumed]
		consumed++
		if b == '\n' {
			if n := len(f.buffer); n > 0 && f.buffer[n-1] == '\r' {
				f.buffer = f.buffer[:n-1]
			}
			if len(f.buffer) == 0 {
				f.clearLine()
				continue
			}
			f.finishedLine = true
			return Step{Consumed: consumed, Frame: Frame{Kind: FrameLine, Line: f.buffer}, HasFrame: true}
		}
		if reason, over := f.accept(b); over {
			f.clearLine()
			f.discarding = true
			return Step{Consumed: consumed, Frame: Frame{Kind: FrameOversized, Oversized: reason}, HasFrame: true}
		}
	}
	return Step{Consumed: consumed}
}

// Pending returns the bytes held for an unfinished line. They are never
// returned without a terminator.
func (f *LineFramer) Pending() int {
	if f.finishedLine {
		return 0
	}
	return len(f.buffer)
}

// IsDiscarding reports whether bytes of an oversized line are being dropped.
func (f *LineFramer) IsDiscarding() bool { return f.discarding }

// Reset forgets all state, for a new connection. A held fragment is dropped.
func (f *LineFramer) Reset() {
	f.clearLine()
	f.discarding = false
}

func (f *LineFramer) clearLine() {
	f.buffer = f.buffer[:0]
	f.messageStart, f.hasMessageStart = 0, false
	f.finishedLine = false
}

func (f *LineFramer) messageLen() int {
	return len(f.buffer) - f.messageStart
}

// accept stores a byte, or names the budget it would break.
func (f *LineFramer) accept(b byte) (Oversized, bool) {
	tagged := (len(f.buffer) > 0 && f.buffer[0] == '@') || (len(f.buffer) == 0 && b == '@')
	if tagged && !f.hasMessageStart {
		if len(f.buffer) == MaxTagSectionLen {
			return OversizedTags, true
		}
		f.buffer = append(f.buffer, b)
		if b == ' ' {
			f.messageStart, f.hasMessageStart = len(f.buffer), true
		}
		return 0, false
	}
	// A byte past the budget is allowed only if it is the CR before LF.
	if f.messageLen() > MaxMessageLen {
		return OversizedMessage, true
	}
	if f.messageLen() == MaxMessageLen && b != '\r' {
		return OversizedMessage, true
	}
	f.buffer = append(f.buffer, b)
	return 0, false
}
