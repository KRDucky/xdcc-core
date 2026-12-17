// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"errors"
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

// Step names a filesystem operation that a failpoint can target. The CP and
// F steps are those of ARCHITECTURE.md §7.9 and §7.10.
type Step uint8

const (
	StepCreate        Step = iota // O_CREAT|O_EXCL of the partial
	StepOpen                      // no-follow open of an existing partial
	StepLock                      // advisory lock
	StepWrite                     // data write
	StepRead                      // data read (overlap compare, verify)
	StepTruncate                  // cutting the tail at the first new write
	StepCP2                       // fdatasync of the partial
	StepCP3                       // write of the temporary sidecar
	StepCP4                       // fsync of the temporary sidecar
	StepCP5                       // rename of the temporary sidecar
	StepCP6                       // directory sync after a checkpoint
	StepF0                        // chmod and fsync of the partial
	StepF2Rename                  // renameat2 RENAME_NOREPLACE
	StepF2Link                    // linkat fallback
	StepF3                        // directory sync after publication
	StepF4Unlink                  // removal of the partial name
	StepF4Sync                    // directory sync after F4
	StepF5Unlink                  // removal of the sidecar
	StepF5Sync                    // directory sync after F5
	StepLookupFinal               // no-follow lookup of N
	StepLookupPartial             // no-follow lookup of P
	StepReadSidecar               // reading the sidecar
	StepDiscard                   // deleting partial and sidecar on CancelAndDiscard
	stepCount
)

var stepNames = [stepCount]string{
	"create", "open", "lock", "write", "read", "truncate",
	"CP2", "CP3", "CP4", "CP5", "CP6", "F0",
	"F2 rename", "F2 link", "F3", "F4 unlink", "F4 sync", "F5 unlink", "F5 sync",
	"lookup N", "lookup P", "read sidecar", "discard",
}

func (s Step) String() string {
	if s < stepCount {
		return stepNames[s]
	}
	return "unknown step"
}

// FailMode is how a failpoint fires.
type FailMode uint8

const (
	FailBefore FailMode = iota // return Err without acting
	FailAfter                  // act, then return Err: an error after the operation acted
	FailCrash                  // stop as a killed process would, before acting
	FailBlock                  // wait until Release is closed, then act
	FailPanic                  // panic before acting: a bug in the worker
)

// Failpoint injects one failure. Skip lets the first Skip hits pass; Times
// limits how often it fires, 0 meaning always.
type Failpoint struct {
	Step    Step
	Mode    FailMode
	Err     error
	Skip    int
	Times   int
	Release chan struct{} // FailBlock
	Entered chan struct{} // FailBlock: closed when the step is reached
}

// errCrash is returned by a FailCrash failpoint. Code that sees it stops at
// once and does nothing more, as a killed process would.
var errCrash = errors.New("store: simulated crash")

// failpoints is a set of armed failpoints, safe for concurrent use.
type failpoints struct {
	mu    sync.Mutex
	armed []*fpState
}

type fpState struct {
	Failpoint
	hits, fired int
	once        sync.Once
}

func (f *failpoints) arm(p Failpoint) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.armed = append(f.armed, &fpState{Failpoint: p})
}

// hit returns the failpoint that fires at step, or nil.
func (f *failpoints) hit(s Step) *fpState {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// Every failpoint on the step counts the hit, so Skip and Times mean the
	// same however many are armed; the first one due fires.
	var fire *fpState
	for _, p := range f.armed {
		if p.Step != s {
			continue
		}
		p.hits++
		if fire != nil || p.hits <= p.Skip || (p.Times > 0 && p.fired >= p.Times) {
			continue
		}
		p.fired++
		fire = p
	}
	return fire
}

// do runs op at step under any armed failpoint.
func (f *failpoints) do(s Step, op func() error) error {
	p := f.hit(s)
	if p == nil {
		return op()
	}
	switch p.Mode {
	case FailBefore:
		return p.Err
	case FailCrash:
		return errCrash
	case FailPanic:
		panic("store: injected panic at " + s.String())
	case FailBlock:
		if p.Entered != nil {
			p.once.Do(func() { close(p.Entered) })
		}
		<-p.Release
		return op()
	}
	if err := op(); err != nil {
		return err
	}
	return p.Err
}

// fileInfo is what a no-follow lookup returns.
type fileInfo struct {
	dev, ino uint64
	mode     uint32
	nlink    uint64
	size     int64
	uid      uint32
	birth    int64 // statx birth time in nanoseconds, 0 if the filesystem gives none
}

func (i fileInfo) regular() bool { return i.mode&unix.S_IFMT == unix.S_IFREG }

func (i fileInfo) sameFile(o fileInfo) bool { return i.dev == o.dev && i.ino == o.ino }

const statxMask = unix.STATX_TYPE | unix.STATX_MODE | unix.STATX_NLINK | unix.STATX_UID |
	unix.STATX_INO | unix.STATX_SIZE | unix.STATX_BTIME

func infoFromStatx(st *unix.Statx_t) fileInfo {
	i := fileInfo{dev: unix.Mkdev(st.Dev_major, st.Dev_minor), ino: st.Ino, mode: uint32(st.Mode),
		nlink: uint64(st.Nlink), size: int64(st.Size), uid: st.Uid}
	if st.Mask&unix.STATX_BTIME != 0 {
		i.birth = st.Btime.Sec*1e9 + int64(st.Btime.Nsec)
	}
	return i
}

// lookup is the outcome of a no-follow lookup. Only ENOENT means absent;
// every other error is a failed lookup (ARCHITECTURE.md §6).
type lookup struct {
	present bool
	absent  bool
	info    fileInfo
	err     error
}

func (l lookup) failed() bool { return !l.present && !l.absent }

// dirFS performs every operation relative to one directory descriptor.
type dirFS struct {
	dir *os.File
	fp  *failpoints
	uid uint32 // the owner a sidecar must have (SECURITY.md §6)
}

const resolveFlags = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS

// open opens name beneath the directory. name is a single component; the
// resolve flags refuse anything else that would leave the directory.
func (d *dirFS) open(s Step, name string, flags int, mode uint32) (*os.File, error) {
	var f *os.File
	err := d.fp.do(s, func() error {
		how := unix.OpenHow{Flags: uint64(flags | unix.O_CLOEXEC | unix.O_NOFOLLOW), Mode: uint64(mode), Resolve: resolveFlags}
		for {
			fd, err := unix.Openat2(int(d.dir.Fd()), name, &how)
			if err == unix.EINTR {
				continue
			}
			if err != nil {
				return &os.PathError{Op: "openat2", Path: name, Err: err}
			}
			f = os.NewFile(uintptr(fd), name)
			return nil
		}
	})
	if err != nil && f != nil {
		f.Close() // FailAfter on an open: the descriptor is not handed out
		f = nil
	}
	return f, err
}

func (d *dirFS) stat(s Step, name string) lookup {
	var st unix.Statx_t
	err := d.fp.do(s, func() error {
		return ignoringEINTR(func() error {
			return unix.Statx(int(d.dir.Fd()), name, unix.AT_SYMLINK_NOFOLLOW|unix.AT_STATX_SYNC_AS_STAT, statxMask, &st)
		})
	})
	switch {
	case err == nil:
		return lookup{present: true, info: infoFromStatx(&st)}
	case errors.Is(err, unix.ENOENT):
		return lookup{absent: true}
	}
	return lookup{err: err}
}

func (d *dirFS) renameNoReplace(from, to string) error {
	return d.fp.do(StepF2Rename, func() error {
		return ignoringEINTR(func() error {
			return unix.Renameat2(int(d.dir.Fd()), from, int(d.dir.Fd()), to, unix.RENAME_NOREPLACE)
		})
	})
}

func (d *dirFS) rename(s Step, from, to string) error {
	return d.fp.do(s, func() error {
		return ignoringEINTR(func() error { return unix.Renameat(int(d.dir.Fd()), from, int(d.dir.Fd()), to) })
	})
}

func (d *dirFS) link(from, to string) error {
	return d.fp.do(StepF2Link, func() error {
		return ignoringEINTR(func() error { return unix.Linkat(int(d.dir.Fd()), from, int(d.dir.Fd()), to, 0) })
	})
}

func (d *dirFS) unlink(s Step, name string) error {
	return d.fp.do(s, func() error {
		return ignoringEINTR(func() error { return unix.Unlinkat(int(d.dir.Fd()), name, 0) })
	})
}

// syncDir reports unsupported separately from failed: some filesystems
// refuse fsync on a directory with EINVAL (ARCHITECTURE.md §7.10).
func (d *dirFS) syncDir(s Step) (unsupported bool, err error) {
	err = d.fp.do(s, func() error { return ignoringEINTR(func() error { return unix.Fsync(int(d.dir.Fd())) }) })
	if errors.Is(err, unix.EINVAL) { // fsync(2): "does not support synchronization"
		return true, nil
	}
	return false, err
}

func (d *dirFS) fdatasync(s Step, f *os.File) error {
	return d.fp.do(s, func() error { return ignoringEINTR(func() error { return unix.Fdatasync(int(f.Fd())) }) })
}

func (d *dirFS) fsync(s Step, f *os.File) error {
	return d.fp.do(s, func() error { return ignoringEINTR(func() error { return unix.Fsync(int(f.Fd())) }) })
}

func (d *dirFS) lock(f *os.File) error {
	return d.fp.do(StepLock, func() error {
		return ignoringEINTR(func() error { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) })
	})
}

func ignoringEINTR(f func() error) error {
	for {
		if err := f(); err != unix.EINTR {
			return err
		}
	}
}

func fstat(f *os.File) (fileInfo, error) {
	var st unix.Statx_t
	if err := ignoringEINTR(func() error {
		return unix.Statx(int(f.Fd()), "", unix.AT_EMPTY_PATH|unix.AT_STATX_SYNC_AS_STAT, statxMask, &st)
	}); err != nil {
		return fileInfo{}, err
	}
	return infoFromStatx(&st), nil
}
