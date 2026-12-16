// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
)

// ensureFile generates f in dir unless an identical file is there, and
// returns its SHA-256. Content is a ChaCha8 stream seeded with f.Seed:
// software-generated and reproducible. Hashes are cached in
// dir/../hashes.json, keyed by name, size and modification time.
func ensureFile(dir string, f DataFile) (string, error) {
	path := filepath.Join(dir, f.Name)
	cachePath := filepath.Join(filepath.Dir(dir), "hashes.json")
	cache := map[string]hashEntry{}
	if b, err := os.ReadFile(cachePath); err == nil {
		json.Unmarshal(b, &cache)
	}
	if st, err := os.Stat(path); err == nil && st.Size() == f.Size {
		if e, ok := cache[f.Name]; ok && e.Size == f.Size && e.MtimeNS == st.ModTime().UnixNano() && e.Seed == f.Seed {
			return e.SHA256, nil
		}
	}
	sum, err := generate(path, f)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	cache[f.Name] = hashEntry{Size: f.Size, Seed: f.Seed, MtimeNS: st.ModTime().UnixNano(), SHA256: sum}
	b, _ := json.MarshalIndent(cache, "", " ")
	return sum, os.WriteFile(cachePath, b, 0o644)
}

type hashEntry struct {
	Size    int64
	Seed    uint64
	MtimeNS int64
	SHA256  string
}

// progress receives the harness's progress lines.
var progress io.Writer = os.Stderr

func generate(path string, f DataFile) (string, error) {
	fmt.Fprintf(progress, "generating %s (%d bytes)\n", f.Name, f.Size)
	var seed [32]byte
	binary.LittleEndian.PutUint64(seed[:], f.Seed)
	copy(seed[8:], "xdcc-core m11 test data")
	src := rand.NewChaCha8(seed)
	out, err := os.Create(path)
	if err != nil {
		return "", err
	}
	defer out.Close()
	h := sha256.New()
	w := bufio.NewWriterSize(io.MultiWriter(out, h), 4<<20)
	buf := make([]byte, 1<<20)
	for left := f.Size; left > 0; {
		n := min(left, int64(len(buf)))
		src.Read(buf[:n])
		if _, err := w.Write(buf[:n]); err != nil {
			return "", err
		}
		left -= n
	}
	if err := w.Flush(); err != nil {
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
