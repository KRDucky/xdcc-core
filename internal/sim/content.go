// SPDX-License-Identifier: GPL-3.0-or-later

package sim

import (
	"crypto/sha256"
	"encoding/binary"
	"math/rand/v2"
	"sync"
)

// Content is a pack's bytes. Implementations are safe for concurrent use.
type Content interface {
	Size() uint64
	// ReadAt fills p with the bytes at off. It returns the count, short
	// only at the end of the content.
	ReadAt(p []byte, off uint64) int
	// SHA256 is the digest of the whole content.
	SHA256() [32]byte
}

const seededBlock = 64 << 10

// Seeded is content of any size generated from a seed, with random access, so
// a 17 GiB pack needs no disk (§3.3). Each 64 KiB block comes from its own
// ChaCha8 stream keyed by the seed and the block index.
func Seeded(seed uint64, size uint64) Content {
	return &seeded{seed: seed, size: size}
}

type seeded struct {
	seed, size uint64
	once       sync.Once
	sum        [32]byte
	md5Once    sync.Once
	md5Sum     [16]byte

	mu          sync.Mutex
	cache       [seededBlock]byte
	cached      bool
	cachedIndex uint64
}

func (s *seeded) Size() uint64 { return s.size }

func (s *seeded) block(i uint64, buf *[seededBlock]byte) {
	var key [32]byte
	binary.LittleEndian.PutUint64(key[0:], s.seed)
	binary.LittleEndian.PutUint64(key[8:], i)
	copy(key[16:], "xdcc-sim content")
	r := rand.NewChaCha8(key)
	for j := 0; j < seededBlock; j += 8 {
		binary.LittleEndian.PutUint64(buf[j:], r.Uint64())
	}
}

func (s *seeded) ReadAt(p []byte, off uint64) int {
	if off >= s.size {
		return 0
	}
	n := 0
	buf := &s.cache
	s.mu.Lock()
	defer s.mu.Unlock()
	for n < len(p) && off < s.size {
		bi, bo := off/seededBlock, off%seededBlock
		if !s.cached || s.cachedIndex != bi {
			s.block(bi, buf) // small reads reuse the last block
			s.cached, s.cachedIndex = true, bi
		}
		c := copy(p[n:], buf[bo:min(uint64(seededBlock), bo+(s.size-off))])
		n += c
		off += uint64(c)
	}
	return n
}

func (s *seeded) SHA256() [32]byte {
	s.once.Do(func() {
		h := sha256.New()
		var buf [seededBlock]byte
		for off := uint64(0); off < s.size; off += seededBlock {
			s.block(off/seededBlock, &buf)
			h.Write(buf[:min(uint64(seededBlock), s.size-off)])
		}
		copy(s.sum[:], h.Sum(nil))
	})
	return s.sum
}

// Bytes is content held in memory. It copies b, so later changes to b do
// not change the content or its digest.
func Bytes(b []byte) Content { return bytesContent(append([]byte(nil), b...)) }

type bytesContent []byte

func (b bytesContent) Size() uint64 { return uint64(len(b)) }

func (b bytesContent) ReadAt(p []byte, off uint64) int {
	if off >= uint64(len(b)) {
		return 0
	}
	return copy(p, b[off:])
}

func (b bytesContent) SHA256() [32]byte { return sha256.Sum256(b) }
