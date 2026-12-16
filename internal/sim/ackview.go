// SPDX-License-Identifier: GPL-3.0-or-later

package sim

import "math"

// ackView is what a sender believes the receiver has acknowledged. It is a
// Go port of SenderView in docs/research/ack_behaviour_model.py, which models
// iroffer-dinoex's verify_acknowlede [I1, PROTOCOL_SPEC.md §11.3]:
//
//   - With a file over 32 bits, the first 4-byte value at or below the resume
//     point makes the sender switch to 8-byte frames, reading that value as
//     the high half of a wide frame (B2).
//   - Otherwise narrow values are lifted by 2^32 past the high-water mark (B3).
//
// The spec-1994 profile uses narrow mode only [S4].
type ackView struct {
	size, resume  uint64
	highwater     uint64
	large         bool
	wide, decided bool
	detect        bool // iroffer's automatic detection
	guessedWide   bool
	pending       [8]byte
	npending      int
	keep          bool     // record each decoded value
	values        []uint64 // high-water mark after each frame, when keep is set
	judged        bool     // the high-water mark has reached size once
	early         bool     // it reached size too early (judge)
}

const u32Max = 1<<32 - 1

func newAckView(size, resume uint64, configuredWide, detect bool) *ackView {
	v := &ackView{size: size, resume: resume, highwater: resume, large: size > u32Max, detect: detect}
	v.wide = configuredWide && v.large
	v.decided = v.wide || !detect
	return v
}

// feed consumes ACK bytes, in any grouping.
func (v *ackView) feed(p []byte) {
	for len(p) > 0 {
		need := 4
		if v.wide {
			need = 8
		}
		c := copy(v.pending[v.npending:need], p)
		v.npending += c
		p = p[c:]
		if v.npending < need {
			return
		}
		v.npending = 0
		if need == 8 {
			v.highwater = be64(v.pending[:8])
		} else if !v.narrow(uint64(be32(v.pending[:4]))) {
			continue
		}
		if v.keep {
			v.values = append(v.values, v.highwater)
		}
	}
}

// narrow decodes a 4-byte value. It returns false when the value was taken
// as the first half of a wide frame.
func (v *ackView) narrow(value uint64) bool {
	if !v.decided {
		v.decided = true
		if v.large && value <= v.resume {
			// B2: the value is the high half of a wide frame; the next four
			// bytes complete it. This is iroffer's rule, firstack <=
			// startresume (PROTOCOL_SPEC.md §11.3), including its misfire
			// on a first value of 0 at offset 0, which the model keeps.
			v.wide, v.guessedWide = true, true
			// highwater keeps its old value until the low half arrives.
			putBE32(v.pending[:4], uint32(value))
			v.npending = 4
			return false
		}
	}
	if v.large && value < v.highwater {
		// Lift to the smallest value at or above the high-water mark with
		// the same low 32 bits. Past the top of uint64 there is none: such
		// an ACK carries nothing new, so the mark stays.
		lifted := v.highwater&^0xffffffff | value&0xffffffff
		if lifted < v.highwater {
			if lifted > math.MaxUint64-1<<32 {
				return true
			}
			lifted += 1 << 32
		}
		value = lifted
	}
	// A file within 32 bits keeps the most recent value, as S4's cumulative
	// count implies.
	v.highwater = value
	return true
}

// judge is called after each read of ACK bytes, with the position up to
// which data had been handed to the socket. The first time the high-water
// mark reaches size it decides whether that came too early, the third
// column of the §11.3 table: an honest receiver never acknowledges more
// than size, nor more than was sent, so a mark above size, or at size
// before all of it was sent, is a misread.
func (v *ackView) judge(written uint64) {
	if v.judged || v.highwater < v.size || v.size == 0 {
		return
	}
	v.judged = true
	v.early = v.highwater > v.size || written < v.size
}

func be32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func be64(b []byte) uint64 { return uint64(be32(b[:4]))<<32 | uint64(be32(b[4:8])) }

func putBE32(b []byte, v uint32) {
	b[0], b[1], b[2], b[3] = byte(v>>24), byte(v>>16), byte(v>>8), byte(v)
}
