// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// Phase is the sidecar's phase.
type Phase string

const (
	PhaseReceiving  Phase = "receiving"
	PhaseFinalizing Phase = "finalizing"
)

// sidecarVersion is the only version this code reads or writes.
const sidecarVersion = 1

// maxSidecar bounds a sidecar read; a valid one is far smaller.
const maxSidecar = 64 << 10

// Sidecar is the <name>.xdccmeta record (ARCHITECTURE.md §7.9).
type Sidecar struct {
	Version       int     `json:"version"`
	Seq           uint64  `json:"seq"`
	Phase         Phase   `json:"phase"`
	Network       string  `json:"network"`
	Bot           string  `json:"bot"`
	Pack          uint32  `json:"pack"`
	WireNameB64   string  `json:"wire_name_b64"`
	FinalName     *string `json:"final_name"`
	FileID        *uint64 `json:"file_id"`
	FileBirth     *int64  `json:"file_birth"` // statx birth time in ns: catches inode reuse
	Size          uint64  `json:"size"`
	Unsized       bool    `json:"unsized,omitempty"` // the offer had no size; Size is 0
	DurableOffset uint64  `json:"durable_offset"`
	SHA256        *string `json:"sha256"`
	MD5           *string `json:"md5"`
	Created       string  `json:"created"`
	Updated       string  `json:"updated"`
	CRC32         string  `json:"crc32"`
}

// checksum is CRC-32 (IEEE) over the record's JSON with crc32 empty. It
// detects a torn or stale write; it is not a security control.
func (s Sidecar) checksum() string {
	s.CRC32 = ""
	b, _ := json.Marshal(s) // a struct of strings and numbers always encodes
	return fmt.Sprintf("%08x", crc32.ChecksumIEEE(b))
}

func (s Sidecar) encode() []byte {
	s.CRC32 = s.checksum()
	b, _ := json.Marshal(s)
	return append(b, '\n')
}

// Sidecar read failures. Each maps to a held reason.
var (
	errSidecarCorrupt = errors.New("store: sidecar is empty, torn or has a bad crc32")
	errSidecarVersion = errors.New("store: sidecar has an unknown version")
	errSidecarForeign = errors.New("store: sidecar belongs to another user")
)

func decodeSidecar(b []byte) (Sidecar, error) {
	var v struct {
		Version *int `json:"version"`
	}
	if len(bytes.TrimSpace(b)) == 0 || json.Unmarshal(b, &v) != nil || v.Version == nil {
		return Sidecar{}, errSidecarCorrupt
	}
	if *v.Version != sidecarVersion {
		return Sidecar{}, errSidecarVersion // never overwritten (§7.9)
	}
	var s Sidecar
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&s) != nil || dec.Decode(new(json.RawMessage)) != io.EOF { // nothing may follow the record
		return Sidecar{}, errSidecarCorrupt
	}
	if s.CRC32 != s.checksum() || (s.Phase != PhaseReceiving && s.Phase != PhaseFinalizing) {
		return Sidecar{}, errSidecarCorrupt
	}
	return s, nil
}

// readSidecar reads and decodes name. It returns a lookup-style result: an
// absent sidecar is not an error. The open does not block: a FIFO planted at
// the name would otherwise hang every caller, NewClient's recovery included,
// until something opened its write end. Anything but a regular file is
// corrupt, and a sidecar owned by another user is refused as foreign, as a
// partial is (SECURITY.md §6, T14).
func (d *dirFS) readSidecar(name string) (Sidecar, bool, error) {
	var b []byte
	err := d.fp.do(StepReadSidecar, func() error {
		f, err := d.open(stepCount, name, os.O_RDONLY|unix.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := fstat(f)
		if err != nil {
			return err
		}
		if !info.regular() {
			return errSidecarCorrupt
		}
		if info.uid != d.uid {
			return errSidecarForeign
		}
		b, err = io.ReadAll(io.LimitReader(f, maxSidecar+1))
		return err
	})
	if isNotExist(err) {
		return Sidecar{}, false, nil
	}
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EXDEV) {
		return Sidecar{}, true, errSidecarCorrupt // a symlink where the sidecar should be
	}
	if err != nil {
		return Sidecar{}, true, err
	}
	if len(b) > maxSidecar {
		return Sidecar{}, true, errSidecarCorrupt
	}
	s, err := decodeSidecar(b)
	return s, true, err
}
