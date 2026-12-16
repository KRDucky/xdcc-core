// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"crypto/sha256"
	"encoding/binary"

	"github.com/KRDucky/xdcc-core/internal/store"
	"github.com/KRDucky/xdcc-core/policy"
)

// transfer is one download the workload runs and the checker knows about.
// Every byte of it is derived from its name, so the checker can tell valid
// data from stale or zeroed blocks without any record of the run.
type transfer struct {
	name     string               // base name: partial name.xdccpart, sidecar name.xdccmeta
	final    string               // the name it is published under
	size     int                  // Z
	pack     uint32               // request identity
	conflict store.ConflictPolicy // as the workload finalises it
}

// The transfers, in the order the workload starts them. Sizes are not block
// multiples, so a torn last block is visible.
var transfers = []transfer{
	{name: "c.bin", final: "c.bin", size: 512<<10 + 77, pack: 3},
	{name: "a.bin", final: "a.bin", size: 1<<20 + 123, pack: 1},
	{name: "b.bin", final: "b.bin", size: 768<<10 + 5, pack: 2},
	{name: "d.bin", final: "d (1).bin", size: 300<<10 + 7, pack: 4, conflict: store.ConflictRename},
	{name: "e.bin", final: "e.bin", size: 200<<10 + 1, pack: 5},
	{name: "f.bin", final: "f.bin", size: 150<<10 + 3, pack: 6},
}

// Files the workload writes outside the store before any transfer: an
// unrelated file and the file that owns d.bin's name, which no recovery or
// publication may change.
const (
	keepName     = "keep.bin"
	keepSize     = 64 << 10
	conflictName = "d.bin"
	conflictSize = 4096 + 9
	overlap      = 4096 // O for every request
	chunkSize    = 32 << 10
)

// content is the expected content of a file: SHA-256 in counter mode over
// the name, so no two files and no two blocks share bytes.
func content(name string, size int) []byte {
	out := make([]byte, 0, size+sha256.Size)
	var ctr [8]byte
	for i := uint64(0); len(out) < size; i++ {
		binary.BigEndian.PutUint64(ctr[:], i)
		h := sha256.New()
		h.Write([]byte(name))
		h.Write(ctr[:])
		out = h.Sum(out)
	}
	return out[:size]
}

// keepContent and conflictContent are the two files outside the store.
func keepContent() []byte     { return content("keep:"+keepName, keepSize) }
func conflictContent() []byte { return content("other:"+conflictName, conflictSize) }

func (t transfer) data() []byte { return content("transfer:"+t.name, t.size) }

// request is t's store request. The names are constants the tests check;
// were one ever refused, its zero name would make Begin fail, not panic.
func (t transfer) request() store.Request {
	n, _ := policy.SafeNameFromBytes([]byte(t.name))
	return store.Request{Name: n, Network: "l3", Bot: "L3|bot", Pack: t.pack,
		WireName: []byte(t.name), Size: uint64(t.size), Overlap: overlap}
}

func byName(name string) (transfer, bool) {
	for _, t := range transfers {
		if t.name == name {
			return t, true
		}
	}
	return transfer{}, false
}
