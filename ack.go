// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"errors"
	"math"
)

// AckWidth is the size of the acknowledgement frames the receiver sends
// (PROTOCOL_SPEC.md §11.4). The zero value is AckWidthAuto.
type AckWidth uint8

const (
	// AckWidthAuto sends 4-byte ACKs for a file of up to 0xFFFFFFFF bytes,
	// and 8-byte ACKs above that: rule D9, decided from experiment E1.
	AckWidthAuto AckWidth = iota
	// AckWidth4 always sends 4-byte ACKs. Above 4 GiB they carry the low
	// 32 bits of the position and wrap, as irssi, HexChat and WeeChat do.
	// iroffer-dinoex misreads them on a resume above 4 GiB (§11.3).
	AckWidth4
	// AckWidth8 always sends 8-byte ACKs, as mIRC does above 32 bits. A
	// sender that expects 4-byte frames on a small file reads each one as
	// two values, a zero then the position.
	AckWidth8
	ackWidthCount
)

// String returns the width's name, for logs and diagnostics.
func (w AckWidth) String() string {
	switch w {
	case AckWidthAuto:
		return "auto"
	case AckWidth4:
		return "4 bytes"
	case AckWidth8:
		return "8 bytes"
	default:
		return "unknown ACK width"
	}
}

// AckPolicy is how the receiver acknowledges data (PROTOCOL_SPEC.md §10,
// §11.4). The zero value is the default: width by rule D9, and no ACK
// before data. ACKs never decide completion (ARCHITECTURE.md §7.5), so a
// policy can break a sender's accounting but never the downloaded file.
// Other values exist for senders that need them, and to reproduce the
// §11.3 cases.
type AckPolicy struct {
	// Width is the frame size, default AckWidthAuto.
	Width AckWidth
	// Initial sends one ACK of the request position as soon as the
	// connection opens, before any data, as KVIrc does on resume. It breaks
	// rule 2 of §10, and makes iroffer-dinoex misdetect 4-byte ACKs on a
	// file over 4 GiB and close early (§11.3). A zero-length file gets no
	// ACK even so (§10.1).
	Initial bool
}

// DefaultAckPolicy is the zero AckPolicy: rule D9, no initial ACK.
func DefaultAckPolicy() AckPolicy { return AckPolicy{} }

func (p AckPolicy) validate() error {
	if p.Width >= ackWidthCount {
		return errors.New("xdcc: unknown AckPolicy.Width")
	}
	return nil
}

// wide reports whether ACKs for a file of size bytes are 8-byte frames.
func (p AckPolicy) wide(size uint64) bool {
	switch p.Width {
	case AckWidth4:
		return false
	case AckWidth8:
		return true
	default:
		return size > math.MaxUint32
	}
}
