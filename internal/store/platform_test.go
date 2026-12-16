// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// fsNames maps statfs magic numbers to names, for the platform table.
var fsNames = map[int64]string{
	0xEF53: "ext4", 0x58465342: "xfs", 0x9123683E: "btrfs", 0x01021994: "tmpfs",
	0x2FC12FC1: "zfs", 0x794C7630: "overlayfs", 0x6969: "nfs", 0x65735546: "fuse",
}

// TestPlatformBehaviour records what the filesystem under TMPDIR does for
// each operation the store depends on (ARCHITECTURE.md §7.10 platform table).
// It always runs and logs one line; set XDCC_PLATFORM_REPORT=1 to print it.
func TestPlatformBehaviour(t *testing.T) {
	dir := t.TempDir()
	var sfs unix.Statfs_t
	if err := unix.Statfs(dir, &sfs); err != nil {
		t.Fatal(err)
	}
	name := fsNames[int64(sfs.Type)]
	if name == "" {
		name = fmt.Sprintf("0x%x", sfs.Type)
	}
	res := func(err error) string {
		if err == nil {
			return "ok"
		}
		var en unix.Errno
		if errors.As(err, &en) {
			return unix.ErrnoName(en)
		}
		return err.Error()
	}
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	fd := int(d.Fd())
	os.WriteFile(filepath.Join(dir, "a"), []byte("a"), 0o600)
	os.WriteFile(filepath.Join(dir, "b"), []byte("b"), 0o600)

	var stA, stA2 unix.Stat_t
	unix.Fstatat(fd, "a", &stA, unix.AT_SYMLINK_NOFOLLOW)
	noreplaceExisting := unix.Renameat2(fd, "a", fd, "b", unix.RENAME_NOREPLACE)
	noreplace := unix.Renameat2(fd, "a", fd, "c", unix.RENAME_NOREPLACE)
	src := "c"
	if noreplace != nil {
		src = "a"
	}
	unix.Fstatat(fd, src, &stA2, unix.AT_SYMLINK_NOFOLLOW)
	link := unix.Linkat(fd, src, fd, "d", 0)
	linkExisting := unix.Linkat(fd, src, fd, "b", 0)
	dirSync := unix.Fsync(fd)
	var st unix.Stat_t
	missing := unix.Fstatat(fd, "missing", &st, unix.AT_SYMLINK_NOFOLLOW)
	os.Symlink("b", filepath.Join(dir, "s"))
	how := unix.OpenHow{Flags: unix.O_RDONLY | unix.O_NOFOLLOW, Resolve: resolveFlags}
	_, symlinkOpen := unix.Openat2(fd, "s", &how)
	_, escape := unix.Openat2(fd, "../x", &how)

	line := fmt.Sprintf("| %s | %s | %s | %s | %s | %s | %v | %s | %s | %s |",
		name, res(noreplace), res(noreplaceExisting), res(link), res(linkExisting), res(dirSync),
		stA.Ino == stA2.Ino && stA.Dev == stA2.Dev, res(missing), res(symlinkOpen), res(escape))
	t.Log(line)
	if os.Getenv("XDCC_PLATFORM_REPORT") != "" {
		fmt.Println("PLATFORM " + line)
	}
	if !errors.Is(missing, unix.ENOENT) || symlinkOpen == nil || escape == nil {
		t.Fatalf("filesystem breaks an assumption: %s", line)
	}
}
