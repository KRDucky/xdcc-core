// SPDX-License-Identifier: GPL-3.0-or-later

package downloads

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	xdcc "github.com/KRDucky/xdcc-core"
	"github.com/KRDucky/xdcc-core/internal/database"
	"github.com/KRDucky/xdcc-core/internal/store"
)

const copySuffix = ".xdcc-moving"

// CleanFolder checks a folder below the completed downloads: relative, and
// with no way out. "" is the top.
func CleanFolder(s string) (string, error) {
	s = strings.Trim(strings.TrimSpace(s), "/")
	if s == "" || s == "." {
		return "", nil
	}
	if len(s) > 300 || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f || r == '\\' }) {
		return "", errors.New("the folder name has characters that can't be used, or is too long")
	}
	for part := range strings.SplitSeq(s, "/") {
		if part == "" || strings.HasPrefix(part, ".") || len(part) > 200 {
			return "", fmt.Errorf("the folder must be below the completed folder, such as “anime/new”, and no part may start with a dot")
		}
	}
	return s, nil
}

// regular returns the size of the regular file name in root, -1 if there is
// none.
func regular(root *os.Root, name string) int64 {
	if fi, err := root.Lstat(name); err == nil && fi.Mode().IsRegular() {
		return fi.Size()
	}
	return -1
}

// plan picks a free name for file in folder, relative to the completed root.
func (m *Manager) plan(folder, file string) (string, error) {
	if folder != "" {
		if err := m.complete.MkdirAll(folder, 0o775); err != nil {
			return "", err
		}
	}
	ext := path.Ext(file)
	for i := range 1000 {
		name := file
		if i > 0 {
			name = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(file, ext), i, ext)
		}
		if p := path.Join(folder, name); errors.Is(lstat(m.complete, p), fs.ErrNotExist) {
			return p, nil
		}
	}
	return "", fmt.Errorf("too many files named %s", file)
}

func lstat(r *os.Root, name string) error { _, err := r.Lstat(name); return err }

// move puts the finished file src, in the network's incomplete folder, at dst
// below the completed root. It never replaces a file, and dst only appears
// whole: across filesystems the data is copied beside it first, under a name
// with the download's id, because two may finish with the same file name.
func (m *Manager) move(from *os.Root, src, dst, id string) error {
	in, err := from.Open(".")
	if err != nil {
		return err
	}
	defer in.Close()
	dir, base := path.Split(dst)
	out, err := m.complete.Open(path.Clean("./" + dir))
	if err != nil {
		return err
	}
	defer out.Close()
	err = rename(in, src, out, base)
	if errors.Is(err, unix.EXDEV) {
		err = copyThen(from, src, m.complete, path.Join(dir, "."+id+copySuffix), func(tmp string) error {
			return rename(out, tmp, out, base)
		})
	}
	if err != nil {
		return err
	}
	// Some filesystems can't sync a folder, which says nothing of the file.
	if err := out.Sync(); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOTSUP) {
		return err
	}
	return nil
}

// rename moves without replacing. Filesystems without RENAME_NOREPLACE get a
// hard link, which doesn't replace either.
func rename(in *os.File, src string, out *os.File, dst string) error {
	a, b := int(in.Fd()), int(out.Fd())
	err := unix.Renameat2(a, src, b, dst, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.ENOTSUP) {
		if err = unix.Linkat(a, src, b, dst, 0); err == nil {
			err = unix.Unlinkat(a, src, 0)
		}
	}
	return err
}

func copyThen(from *os.Root, src string, to *os.Root, tmp string, publish func(string) error) (err error) {
	r, err := from.Open(src)
	if err != nil {
		return err
	}
	defer r.Close()
	if err := to.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err // tmp is ours: a copy that a crash cut short
	}
	w, err := to.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		w.Close()
		if err != nil {
			to.Remove(tmp)
		}
	}()
	if _, err := io.Copy(w, r); err != nil {
		return err
	}
	if err := w.Sync(); err != nil {
		return err
	}
	if err := publish(path.Base(tmp)); err != nil {
		return err
	}
	return from.Remove(src)
}

// incomplete opens a network's folder for unfinished files.
func (m *Manager) incomplete(networkID string) (*os.Root, error) {
	dir := filepath.Join(m.cfg.IncompleteDir, networkID)
	if err := os.MkdirAll(dir, 0o775); err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}

// settle finishes a download whose file is already whole, after a restart or
// a failed move. It reports whether it did.
func (m *Manager) settle(r *running, d *database.Download) (bool, error) {
	if d.File == "" || d.Size <= 0 {
		return false, nil
	}
	root, err := m.incomplete(d.NetworkID)
	if err != nil {
		return false, err
	}
	defer root.Close()
	here := regular(root, d.File) == d.Size
	if d.Path != "" && regular(m.complete, d.Path) == d.Size {
		ours, err := m.ours(root, d, here)
		switch {
		case err != nil:
			return true, err
		case ours && here: // published, but the copy's source was not yet removed
			return true, root.Remove(d.File)
		case ours:
			return true, nil
		}
	}
	if !here {
		return false, nil
	}
	return true, m.publish(r, root, d)
}

// ours tells whether the file at d.Path is this download's. The path was saved
// before the move, so another download or program may have taken the name. While
// the source is here, any other download with the path counts, finished or not:
// at worst the file is then stored twice, never lost.
func (m *Manager) ours(root *os.Root, d *database.Download, here bool) (bool, error) {
	l, err := m.db.Downloads(database.Filter{})
	if err != nil {
		return false, err
	}
	for _, o := range l {
		if o.ID != d.ID && o.Path == d.Path && (here || o.Status == database.Completed) {
			return false, nil
		}
	}
	if !here {
		return true, nil
	}
	return same(root, d.File, m.complete, d.Path)
}

// same compares two files.
func same(a *os.Root, aName string, b *os.Root, bName string) (bool, error) {
	f, err := a.Open(aName)
	if err != nil {
		return false, err
	}
	defer f.Close()
	g, err := b.Open(bName)
	if err != nil {
		return false, err
	}
	defer g.Close()
	x, y := make([]byte, 256<<10), make([]byte, 256<<10)
	for {
		n, errF := io.ReadFull(f, x)
		k, errG := io.ReadFull(g, y)
		if !bytes.Equal(x[:n], y[:k]) {
			return false, nil
		}
		for _, err := range []error{errF, errG} {
			if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
				return false, err
			}
		}
		if errF != nil || errG != nil {
			return true, nil // both ended: the lengths read were equal
		}
	}
}

// publish moves the finished file to its category. The new path is saved
// first, so that a crash in between can be told from a file that isn't ours.
func (m *Manager) publish(r *running, root *os.Root, d *database.Download) error {
	for range 5 {
		p, err := m.plan(d.Folder, d.File)
		if err != nil {
			return err
		}
		d.Path = p
		if err := m.place(r, d); err != nil {
			return err
		}
		if err = m.move(root, d.File, p, d.ID); err == nil {
			return nil
		}
		taken := errors.Is(err, fs.ErrExist)
		// If the file is there, only what follows the move failed, and the
		// path is kept for settle to check on a retry.
		if taken || regular(m.complete, p) != d.Size {
			d.Path = ""
		}
		if !taken {
			return err
		}
	}
	return errors.New("another program keeps taking the file's name")
}

// place saves where the file is about to go, also in the running copy: what
// saves that during the move must not bring the old path back.
func (m *Manager) place(r *running, d *database.Download) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r.d.Path = d.Path
	d.Priority, d.Sort = r.d.Priority, r.d.Sort
	return m.db.SaveDownload(*d)
}

// deleteFiles removes what a download left: its partial, and the finished
// file if asked.
func (m *Manager) deleteFiles(d database.Download, finished bool) error {
	var errs []error
	remove := func(r *os.Root, name string) {
		if err := r.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if d.File != "" && d.Status != database.Completed {
		root, err := m.incomplete(d.NetworkID)
		if err != nil {
			return err
		}
		defer root.Close()
		for _, suffix := range []string{"", store.PartialSuffix, store.SidecarSuffix} {
			remove(root, d.File+suffix)
		}
	}
	if finished && d.Status == database.Completed && d.Path != "" {
		remove(m.complete, d.Path)
	}
	return errors.Join(errs...)
}

// failure words a transfer's error for people, and names it for programs.
func failure(e *xdcc.TransferError) (code, text string) {
	known := map[xdcc.ErrorKind][2]string{
		xdcc.KindBotDenied:         {"bot_denied", "The bot refused the request"},
		xdcc.KindInvalidPack:       {"invalid_pack", "The bot has no such pack"},
		xdcc.KindOfferTimeout:      {"no_answer", "The bot didn't answer. It may be offline, or need you in a channel"},
		xdcc.KindOfferChanged:      {"offer_changed", "The bot changed its offer part way"},
		xdcc.KindPolicyRefused:     {"refused_by_policy", "The bot's offer isn't allowed by the network settings, such as a private address or passive DCC"},
		xdcc.KindResumeMismatch:    {"resume_mismatch", "The file on the bot differs from the part already here"},
		xdcc.KindAcceptMismatch:    {"resume_failed", "The bot answered the resume request wrongly"},
		xdcc.KindAcceptTimeout:     {"resume_failed", "The bot didn't answer the resume request"},
		xdcc.KindConnectFailed:     {"connect_failed", "Couldn't connect to the bot"},
		xdcc.KindListenTimeout:     {"connect_failed", "The bot never connected. Check that the passive ports are published"},
		xdcc.KindListenFailed:      {"connect_failed", "No passive port could be opened"},
		xdcc.KindStalled:           {"stalled", "The bot stopped sending"},
		xdcc.KindTooSlow:           {"stalled", "The bot sent too slowly"},
		xdcc.KindEarlyEOF:          {"interrupted", "The bot closed the connection early"},
		xdcc.KindOverrun:           {"size_mismatch", "The bot sent more than it offered"},
		xdcc.KindSizeMismatch:      {"size_mismatch", "The file on disk isn't the size received"},
		xdcc.KindSizeChanged:       {"size_mismatch", "The pack's size changed since the download began"},
		xdcc.KindHashMismatch:      {"checksum_mismatch", "The file doesn't match its checksum"},
		xdcc.KindDiskFull:          {"disk_full", "The disk is full"},
		xdcc.KindStorage:           {"storage", "The file couldn't be written"},
		xdcc.KindDurabilityFailed:  {"storage", "The disk didn't confirm the write"},
		xdcc.KindFinalExists:       {"file_exists", "A file with this name is already in the incomplete folder"},
		xdcc.KindHeld:              {"partial_held", "The part already here can't be continued"},
		xdcc.KindLinkLost:          {"irc_lost", "The IRC connection was lost"},
		xdcc.KindQueueFull:         {"bot_queue_full", "The bot's queue is full"},
		xdcc.KindQueueTimeout:      {"bot_queue_timeout", "Gave up waiting in the bot's queue"},
		xdcc.KindQueueRemoved:      {"bot_queue_removed", "The bot removed the request from its queue"},
		xdcc.KindAlreadyRequested:  {"already_requested", "The bot says this pack is already requested"},
		xdcc.KindClosingConnection: {"interrupted", "The bot closed the connection"},
	}
	if k, ok := known[e.Kind]; ok {
		code, text = k[0], k[1]
	} else {
		code, text = "internal", "Unexpected problem: "+e.Kind.String()
	}
	if inner := e.Unwrap(); inner != nil {
		text += " (" + inner.Error() + ")"
	}
	return code, text
}
