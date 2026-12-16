// SPDX-License-Identifier: GPL-3.0-or-later

package sim

import (
	"encoding/binary"
	"testing"
)

// TestAckModelReplay replays the eleven cases of
// docs/research/ack_behaviour_model.py, which reproduce PROTOCOL_SPEC.md
// §11.3. Expected values are copied from the model's CASES table:
// (guessed wide, final state correct, high-water at size too early).
func TestAckModelReplay(t *testing.T) {
	const gib = uint64(1) << 30
	const f = 6 * gib
	cases := []struct {
		name                          string
		size, resume                  uint64
		width                         int
		initial, configuredWide       bool
		guessed, finalOK, earlyAtSize bool
	}{
		{"Fresh, 4-byte wrapping", f, 0, 4, false, false, false, true, false},
		{"Fresh, 8-byte", f, 0, 8, false, false, true, true, false},
		{"Fresh, 4-byte, initial ACK of 0", f, 0, 4, true, false, true, false, true},
		{"Resume 1 GiB, 4-byte", f, gib, 4, false, false, false, true, false},
		{"Resume 1 GiB, 8-byte", f, gib, 8, false, false, true, true, false},
		{"Resume 1 GiB, 4-byte, initial ACK", f, gib, 4, true, false, true, false, true},
		{"Resume 5 GiB, 4-byte wrapping", f, 5 * gib, 4, false, false, true, false, true},
		{"Resume 5 GiB, 8-byte", f, 5 * gib, 8, false, false, true, true, false},
		{"Resume 5 GiB, 8-byte, initial ACK", f, 5 * gib, 8, true, false, true, true, false},
		// Not in the model's table; E1 ran it and it behaved as modelled.
		{"Resume 5 GiB, 4-byte, initial ACK", f, 5 * gib, 4, true, false, true, false, true},
		{"Forced wide, 4-byte", f, 0, 4, false, true, false, false, true},
		{"Forced wide, 8-byte", f, 0, 8, false, true, false, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := newAckView(c.size, c.resume, c.configuredWide, true)
			encode := func(p uint64) []byte {
				if c.width == 8 {
					return binary.BigEndian.AppendUint64(nil, p)
				}
				return binary.BigEndian.AppendUint32(nil, uint32(p))
			}
			pos, early := c.resume, false
			if c.initial {
				v.feed(encode(pos))
				v.judge(pos)
			}
			for pos < c.size {
				pos = min(c.size, pos+64<<20)
				v.feed(encode(pos))
				v.judge(pos) // the receiver acknowledges all that was sent
				if pos < c.size && v.highwater >= c.size {
					early = true
				}
			}
			got := [3]bool{v.guessedWide, v.highwater == c.size, early}
			want := [3]bool{c.guessed, c.finalOK, c.earlyAtSize}
			if got != want {
				t.Fatalf("got (guessed, final ok, early) %v, want %v", got, want)
			}
			// judge, which the simulated sender uses, agrees with the
			// model's own test of the third column.
			if v.early != c.earlyAtSize {
				t.Fatalf("judge says early %v, want %v", v.early, c.earlyAtSize)
			}
		})
	}
}

// TestAckFraming: frames split across reads decode the same as whole ones.
func TestAckFraming(t *testing.T) {
	var stream []byte
	for p := uint32(1000); p <= 10000; p += 1000 {
		stream = binary.BigEndian.AppendUint32(stream, p)
	}
	for split := 1; split <= 7; split++ {
		v := newAckView(10000, 0, false, true)
		v.keep = true
		for i := 0; i < len(stream); i += split {
			v.feed(stream[i:min(i+split, len(stream))])
		}
		if v.highwater != 10000 || len(v.values) != 10 {
			t.Fatalf("split %d: highwater %d, %d values", split, v.highwater, len(v.values))
		}
	}
}

// TestAckSmallFileTakesLatest: within 32 bits the latest value wins, even
// when it goes down, as the cumulative count of [S4] implies.
func TestAckSmallFileTakesLatest(t *testing.T) {
	v := newAckView(5000, 0, false, true)
	v.feed(binary.BigEndian.AppendUint32(nil, 4000))
	v.feed(binary.BigEndian.AppendUint32(nil, 3000))
	if v.highwater != 3000 {
		t.Fatalf("highwater %d, want 3000", v.highwater)
	}
}
