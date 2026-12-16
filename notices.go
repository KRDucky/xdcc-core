// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"bytes"
	"strconv"

	"github.com/KRDucky/xdcc-core/internal/machine"
)

// noticeRule maps a fragment of an English iroffer-dinoex notice to a hint
// (PROTOCOL_SPEC.md §6). Notices are advisory: a hint steers negotiation,
// never completion, and an unknown notice is only reported.
type noticeRule struct {
	fragment string
	hint     machine.NoticeHint
}

// Order matters: the first rule that matches wins. Fragments are compared
// ignoring ASCII case.
var noticeRules = [...]noticeRule{
	{"you already requested that pack", machine.HintAlreadyRequested},
	{"added you to the main queue", machine.HintQueued},
	{"added you to the idle queue", machine.HintQueued},
	{"queued pack", machine.HintSlotOpen}, // "** Sending you queued pack"
	{"invalid pack number", machine.HintInvalidPack},
	{"this pack is locked", machine.HintLocked},
	{"denied", machine.HintDenied},
	{"over download limit", machine.HintDenied},
	{"main queue for pack", machine.HintQueued},
	{"queue is full", machine.HintQueueFull},
	{"removed you from the queue", machine.HintQueueRemoved},
	{"closing connection", machine.HintClosingConnection},
	{"transfer completed", machine.HintTransferCompleted},
}

// classifyNotice returns the hint for a notice and, for a queue notice, the
// position it names. File names are not matched: iroffer quotes them as
// ("name"), so everything from the first `("` to the last `")` is skipped,
// and mIRC's own "DCC Send <name> (<address>)" line is only reported. A
// file called "Access Denied.mkv" must not deny its own request (M11).
func classifyNotice(text []byte) (machine.NoticeHint, uint32, bool) {
	lower := bytes.ToLower(text)
	if bytes.HasPrefix(lower, []byte("dcc send ")) {
		return machine.HintOther, 0, false
	}
	if i := bytes.Index(lower, []byte(`("`)); i >= 0 {
		if j := bytes.LastIndex(lower, []byte(`")`)); j > i {
			lower = append(lower[:i:i], lower[j+2:]...)
		}
	}
	for _, r := range noticeRules {
		if bytes.Contains(lower, []byte(r.fragment)) {
			if r.hint == machine.HintQueued {
				pos, ok := queuePosition(lower)
				return r.hint, pos, ok
			}
			return r.hint, 0, false
		}
	}
	return machine.HintOther, 0, false
}

// queuePosition reads the number after "in position".
func queuePosition(lower []byte) (uint32, bool) {
	_, rest, ok := bytes.Cut(lower, []byte("in position "))
	if !ok {
		return 0, false
	}
	end := 0
	for end < len(rest) && end < 10 && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	n, err := strconv.ParseUint(string(rest[:end]), 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(n), true
}
