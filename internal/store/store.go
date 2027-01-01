// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/policy"
	"golang.org/x/sys/unix"
)

// File name suffixes (SECURITY.md §5 rule 7 refuses names ending in them).
const (
	suffixPartial = PartialSuffix
	suffixSidecar = SidecarSuffix
	suffixTemp    = ".xdccmeta.tmp"
)

// PartialSuffix ends a partial's name: <name>.xdccpart.
const PartialSuffix = ".xdccpart"

// SidecarSuffix ends the name of a partial's record: <name>.xdccmeta.
const SidecarSuffix = ".xdccmeta"

// DefaultMode is the final permission of a published file (SECURITY.md §6).
const DefaultMode os.FileMode = 0o640

// partialMode is the permission of a partial until F0 gives it the final one.
const partialMode = 0o600

// Options configures a Store.
type Options struct {
	// Mode is the final permission. Execute bits are always cleared.
	Mode os.FileMode
	// Now is the clock for sidecar timestamps, default time.Now.
	Now func() time.Time
	// Failpoints are armed at open, for the engine's tests. The store is
	// internal, so this is not part of any public API.
	Failpoints []Failpoint
}

// Store is one download directory.
type Store struct {
	fs   *dirFS
	dev  uint64 // the directory's device: identity after a restart is (dev, file_id)
	mode os.FileMode
	now  func() time.Time
	uid  uint32
	path string

	// mu guards refs and closed. Every user of the directory descriptor
	// holds a reference: a running Store call, and each worker or record
	// for as long as it holds its partial's descriptor. Close only marks
	// the store closed while references remain; the last one closes it.
	mu     sync.Mutex
	refs   int
	closed bool
}

// Open opens the download directory. This is the only lookup by absolute path
// (SECURITY.md §6).
func Open(path string, opts Options) (*Store, error) {
	var fp *failpoints
	if len(opts.Failpoints) > 0 {
		fp = &failpoints{}
		for _, p := range opts.Failpoints {
			fp.arm(p)
		}
	}
	return open(path, opts, fp)
}

func open(path string, opts Options, fp *failpoints) (*Store, error) {
	if !filepath.IsAbs(path) {
		return nil, &Error{Kind: KindInvalid, Op: "open", Err: errors.New("directory path must be absolute")}
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ioError("open", &os.PathError{Op: "open", Path: path, Err: err})
	}
	dir := os.NewFile(uintptr(fd), path)
	info, err := fstat(dir)
	if err != nil {
		dir.Close()
		return nil, ioError("open", err)
	}
	if opts.Mode == 0 {
		opts.Mode = DefaultMode
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	uid := uint32(os.Geteuid())
	return &Store{
		fs: &dirFS{dir: dir, fp: fp, uid: uid}, dev: info.dev, mode: opts.Mode.Perm() &^ 0o111,
		now: opts.Now, uid: uid, path: path,
	}, nil
}

// errStoreClosed refuses work on a closed store.
var errStoreClosed = errors.New("the store is closed")

// Close refuses new work at once and closes the directory descriptor when
// the last running call, worker and record that uses it has finished, so a
// worker still running can checkpoint and publish (§6 "Shutdown").
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return &Error{Kind: KindClosed, Op: "close", Err: errStoreClosed}
	}
	s.closed = true
	if s.refs == 0 {
		return s.fs.dir.Close()
	}
	return nil
}

// ref takes a reference on the directory descriptor, failing once the store
// is closed.
func (s *Store) ref(op string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return &Error{Kind: KindClosed, Op: op, Err: errStoreClosed}
	}
	s.refs++
	return nil
}

// unref drops a reference, closing the descriptor after Close and the last
// reference.
func (s *Store) unref() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refs--
	if s.closed && s.refs == 0 {
		s.fs.dir.Close()
	}
}

// Path is the directory's path, as given to Open.
func (s *Store) Path() string { return s.path }

// Request identifies a transfer's partial. Name is the base name: the
// partial is Name.xdccpart and the sidecar Name.xdccmeta.
type Request struct {
	Name     policy.SafeName
	Network  string
	Bot      string
	Pack     uint32
	WireName []byte
	// Size is the offered size. For an offer without one (Unsized) it is
	// only the most the transfer may write, and the sidecar records 0.
	Size    uint64
	Unsized bool
	Overlap uint64 // O, bytes re-read and compared on resume
	// SHA256 is the digest the host expects, if any. Only owns reads it: a
	// recovered publication is this request's only if the sidecar recorded
	// the same digest, which recovery checked before publishing.
	SHA256 *[32]byte
}

func (r Request) base() string { return string(r.Name.Bytes()) }

func (r Request) matches(sc Sidecar) bool {
	return sc.Network == r.Network && sc.Bot == r.Bot && sc.Pack == r.Pack &&
		sc.WireNameB64 == base64.StdEncoding.EncodeToString(r.WireName) &&
		sc.Unsized == r.Unsized && sc.Size == r.sidecarSize()
}

// sidecarSize is the size the sidecar records: 0 when the offer had none.
func (r Request) sidecarSize() uint64 {
	if r.Unsized {
		return 0
	}
	return r.Size
}

func (s *Store) timestamp() string { return s.now().UTC().Format(time.RFC3339Nano) }

// identity is a file's identity: device, inode, and birth time where the
// filesystem records one. A filesystem can reuse a freed inode number at
// once (ext4 does), so after a restart the inode alone can name a different
// file; the birth time tells them apart. Birth times come from the kernel's
// coarse clock, so a file created on a reused inode within the same clock
// tick (a few milliseconds) as the one it replaced cannot be told from it.
// A partial is created when its transfer starts, long before finalisation,
// so in practice only a test that replaces a file at once meets this.
type identity struct {
	dev, ino uint64
	birth    int64 // 0: unknown
}

func (s *Store) idOf(i fileInfo) identity { return identity{i.dev, i.ino, i.birth} }

// sidecarIdentity is the identity recorded at F1, on this directory's device.
func (s *Store) sidecarIdentity(sc Sidecar) (identity, bool) {
	if sc.FileID == nil {
		return identity{}, false
	}
	id := identity{dev: s.dev, ino: *sc.FileID}
	if sc.FileBirth != nil {
		id.birth = *sc.FileBirth
	}
	return id, true
}

// is reports whether i is the file with this identity. Birth times must be
// equal, and an unknown birth (0) is not a wildcard: it matches only a file
// whose birth is also unknown. A sidecar written on a filesystem without
// statx birth times still resumes there, where every lookup gives 0 too. A
// recorded birth with none now, or none recorded with one now, means the
// identity cannot be confirmed; a reused inode number must never pass for
// the original file, so recovery then holds the partial as publication
// unknown for the host to decide.
func (id identity) is(i fileInfo) bool {
	return id.dev == i.dev && id.ino == i.ino && id.birth == i.birth
}

// ProbeResult is the publication probe's classification (ARCHITECTURE.md §6).
type ProbeResult uint8

const (
	ProbeSame          ProbeResult = iota // published at N
	ProbeAbsent                           // not published, file still at P
	ProbeDifferent                        // another file owns N, file still at P
	ProbeIndeterminate                    // an inspection failed or the file is at neither name
	probeCount
)

var probeNames = [probeCount]string{"same", "absent", "different", "indeterminate"}

// machine converts the result to the machine's ProbeResult, whose values
// are in another order: by name, never by number.
func (p ProbeResult) machine() machine.ProbeResult {
	switch p {
	case ProbeSame:
		return machine.ProbeSame
	case ProbeAbsent:
		return machine.ProbeAbsent
	case ProbeDifferent:
		return machine.ProbeDifferent
	}
	return machine.ProbeIndeterminate
}

func (p ProbeResult) String() string {
	if p < probeCount {
		return probeNames[p]
	}
	return "unknown probe result"
}

// probe compares N and P with the file's identity, by no-follow lookups.
// A failed inspection is never evidence about publication.
func (s *Store) probe(final, partial string, id identity) ProbeResult {
	n := s.fs.stat(StepLookupFinal, final)
	if n.present && id.is(n.info) {
		return ProbeSame
	}
	if n.failed() {
		return ProbeIndeterminate
	}
	p := s.fs.stat(StepLookupPartial, partial)
	if !p.present || !id.is(p.info) {
		return ProbeIndeterminate
	}
	if n.absent {
		return ProbeAbsent
	}
	return ProbeDifferent
}

// stillHolds reports whether partial still names the file id. After a failed
// F2 whose probe found the file at N, a P that still holds it is a second
// name for F4 to remove, as on the hard-link path.
func (s *Store) stillHolds(partial string, id identity) bool {
	p := s.fs.stat(StepLookupPartial, partial)
	return p.present && id.is(p.info)
}

// isSafeName reports whether the name policy maps n to itself: n is then one
// path component, with no separator, NUL, "." or "..", and no reserved suffix.
func isSafeName(n string) bool {
	if n == "" {
		return false
	}
	sn, err := policy.SafeNameFromBytes([]byte(n))
	return err == nil && string(sn.Bytes()) == n
}

// validFinalName accepts a final name from the sidecar of partial base only
// if finalisation could have chosen it: a safe name, or a conflict candidate
// "base (k).ext" with k in 1..maxRename. The sidecar is untrusted input after
// a restart. A conflict candidate of a long base can exceed
// policy.MaxOutput, so it is checked by rebuilding it, not by the name policy.
func validFinalName(base, n string) bool {
	if isSafeName(n) {
		return true
	}
	if !isSafeName(base) {
		return false
	}
	for k := 1; k <= maxRename; k++ {
		if conflictName(base, k) == n {
			return true
		}
	}
	return false
}

// errFinalName refuses a JobFinalize final name that is not a safe name.
var errFinalName = errors.New("final name is not a single safe file name")

// errUnsizedFinalize refuses to publish a partial whose offer had no size.
var errUnsizedFinalize = errors.New("an offer without a size is never published")

// conflictName is the n-th rename candidate: "name (n).ext" (SECURITY.md §6).
func conflictName(base string, n int) string {
	ext := ""
	if i := strings.LastIndexByte(base, '.'); i > 0 {
		base, ext = base[:i], base[i:]
	}
	return base + " (" + itoa(n) + ")" + ext
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// Begin starts a worker and opens or creates the partial for req as its
// first job (JobOpen), waiting for it. The returned accounting is the
// attempt's starting point (§7.6). A request whose finalizing partial
// recovery publishes gets no worker and an error of KindPublished.
//
// The engine sends JobOpen itself, without waiting; Begin is for callers that
// want the old synchronous form.
func (s *Store) Begin(req Request, sh *Shared) (*Worker, machine.Accounting, error) {
	w, err := s.Start(sh)
	if err != nil {
		return nil, machine.Accounting{}, err
	}
	r := w.Do(Job{Kind: JobOpen, Request: req})
	if r.Err == nil && r.Published {
		r.Err = &Error{Kind: KindPublished, Op: "begin", Err: errors.New("recovery published " + r.Path)}
	}
	if r.Err != nil {
		close(w.jobs)
		<-w.exited
		return nil, machine.Accounting{}, r.Err
	}
	return w, r.Accounting, nil
}

// owns reports whether sc records r's transfer: the same network, bot and
// pack and, when r has them, the same wire name, size and digest. A request
// known only by name (no wire name yet, before the offer) is matched on the
// rest. A recovery that publishes a partial its request owns has published
// that request's file (§7.10, "Where recovery runs").
func (r Request) owns(sc Sidecar) bool {
	if sc.Network != r.Network || sc.Bot != r.Bot || sc.Pack != r.Pack {
		return false
	}
	if r.WireName != nil && (sc.WireNameB64 != base64.StdEncoding.EncodeToString(r.WireName) ||
		sc.Unsized != r.Unsized || sc.Size != r.sidecarSize()) {
		return false
	}
	if r.SHA256 != nil && (sc.SHA256 == nil || *sc.SHA256 != fmt.Sprintf("%x", *r.SHA256)) {
		return false
	}
	return true
}

// recoverFor runs the new-request recovery pass (§7.10) for base if its
// sidecar is finalizing, on the calling worker. It reports the entry when
// recovery ran, and whether it published the file req owns.
func (s *Store) recoverFor(base string, req Request) (*RecoveryEntry, bool) {
	sc, present, err := s.fs.readSidecar(base + suffixSidecar)
	if err != nil || !present || sc.Phase != PhaseFinalizing {
		return nil, false
	}
	e, ok := s.recoverOne(base, nil)
	if !ok {
		return nil, false // settled meanwhile
	}
	return &e, e.Published && req.owns(e.sc)
}

// open is JobOpen: the new-request recovery pass for a finalizing sidecar,
// then open or create the partial (§7.9, §7.10). The sidecar that decides
// is read while the partial's lock is held, so a finalisation recorded by
// another request before the lock is seen.
func (w *Worker) open(j Job) Result {
	r := w.result(JobOpen, nil)
	req := j.Request
	switch {
	case w.part != nil || w.discarded:
		r.Err = &Error{Kind: KindInvalid, Op: "open", Err: errors.New("a partial is already open")}
		return r
	case req.Name.IsZero():
		r.Err = &Error{Kind: KindInvalid, Op: "open", Err: errors.New("zero name")}
		return r
	}
	base := req.base()
	if e, ours := w.s.recoverFor(base, req); e != nil {
		r.Recovery = e
		switch {
		case ours:
			r.Published, r.Path, r.Length = true, e.Final, e.sc.Size
			return r
		case e.Published:
			// Another transfer's file: this request goes on, and its own
			// publication meets the name as a conflict.
		case e.Held != HeldNone:
			r.Err = held("open", e.Held)
			return r
		case e.Err != nil:
			r.Err = ioError("open", e.Err)
			return r
		}
	}
	if err := w.s.ref("open"); err != nil {
		r.Err = err
		return r
	}
	acc, err := w.openPartial(req)
	if err != nil {
		w.s.unref()
		r.Err = err
		return r
	}
	w.ended = false
	r.Accounting = acc
	return r
}

// openPartial resumes the partial at base, or creates it. On success the
// worker holds it, with the reference open took.
func (w *Worker) openPartial(req Request) (machine.Accounting, error) {
	base := req.base()
	part, err := w.s.fs.open(StepOpen, base+suffixPartial, os.O_RDWR, 0)
	switch {
	case err == nil:
		return w.resume(req, part)
	case errors.Is(err, errCrash):
		return machine.Accounting{}, &Error{Kind: KindIO, Op: "begin", Err: errCrash}
	case errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ENOTDIR):
		return machine.Accounting{}, held("begin", HeldNotRegular) // a symlink, or a path that leaves the directory
	case errors.Is(err, unix.EISDIR):
		return machine.Accounting{}, held("begin", HeldNotRegular)
	case !isNotExist(err):
		return machine.Accounting{}, ioError("begin", err)
	}
	// No partial. A sidecar without one is held: its synced data is gone.
	// The create below is exclusive, so a request that creates the partial
	// meanwhile makes this one busy.
	switch _, scPresent, scErr := w.s.fs.readSidecar(base + suffixSidecar); {
	case errors.Is(scErr, errCrash):
		return machine.Accounting{}, &Error{Kind: KindIO, Op: "begin", Err: errCrash}
	case scErr != nil || scPresent:
		return machine.Accounting{}, held("begin", HeldPartialMissing)
	}
	return w.create(req)
}

// heldOfSidecar is the held reason for a sidecar that could not be read, or
// def for an I/O error.
func heldOfSidecar(err error, def HeldReason) HeldReason {
	switch {
	case errors.Is(err, errSidecarVersion):
		return HeldUnknownVersion
	case errors.Is(err, errSidecarCorrupt):
		return HeldCorruptSidecar
	case errors.Is(err, errSidecarForeign):
		return HeldForeignOwner
	}
	return def
}

// adopt makes the worker the owner of an open, locked partial.
func (w *Worker) adopt(req Request, part *os.File, info fileInfo, sc Sidecar, acc machine.Accounting) {
	w.req, w.part, w.id, w.sc, w.acc = req, part, w.s.idOf(info), sc, acc
	w.poisoned, w.dirSync = false, true
}

// create makes a new partial: exclusive create, then the first sidecar with
// durable_offset 0 through CP3 to CP6, before any data (§7.9 "Creation").
func (w *Worker) create(req Request) (machine.Accounting, error) {
	s := w.s
	base := req.base()
	part, err := s.fs.open(StepCreate, base+suffixPartial, os.O_RDWR|os.O_CREATE|os.O_EXCL, partialMode)
	if err != nil {
		if errors.Is(err, unix.EEXIST) {
			return machine.Accounting{}, held("create", HeldBusy) // another request created it first
		}
		return machine.Accounting{}, ioError("create", err)
	}
	info, err := fstat(part)
	if err != nil {
		// Without the descriptor's identity the name cannot be shown to
		// still hold this file, so it is left; removing it could delete a
		// file this call did not create.
		part.Close()
		return machine.Accounting{}, ioError("create", err)
	}
	if err := s.fs.lock(part); err != nil {
		// Nothing is written yet, so only the new partial is removed: kept,
		// it would be an orphan that holds every later request for the name.
		// Whoever else may hold the lock can only be holding it as an orphan
		// too, since a partial gets its first sidecar only from its creator.
		if !errors.Is(err, errCrash) { // a killed process cleans nothing up
			s.removeCreated(base, info)
			s.fs.syncDir(stepCount)
		}
		part.Close()
		return machine.Accounting{}, ioError("create", err)
	}
	acc, _ := machine.NewAccounting(req.Size, 0, 0, req.Overlap)
	now := s.timestamp()
	w.adopt(req, part, info, Sidecar{
		Version: sidecarVersion, Phase: PhaseReceiving, Network: req.Network, Bot: req.Bot,
		Pack: req.Pack, WireNameB64: base64.StdEncoding.EncodeToString(req.WireName),
		Size: req.sidecarSize(), Unsized: req.Unsized, Created: now, Updated: now,
	}, acc)
	if err := w.writeSidecar(w.sc); err != nil {
		if !errors.Is(err, errCrash) { // a killed process cleans nothing up
			s.abandonCreate(base, info)
		}
		w.disown()
		return machine.Accounting{}, ioError("create", err)
	}
	return acc, nil
}

// disown closes a partial the worker adopted and must not keep, without a
// checkpoint and without dropping open's reference, which open's caller does.
func (w *Worker) disown() {
	w.part.Close()
	w.part = nil
	w.req, w.sc, w.acc, w.poisoned = Request{}, Sidecar{}, machine.Accounting{}, false
}

// abandonCreate removes what a create left when its first sidecar failed:
// without it the partial would be an orphan held forever (§7.9 "Creation").
// It runs while the new partial's lock is held, so no other request has
// adopted the names; the partial is removed only if it is still this file.
// It is best effort: a failure leaves at worst the orphan it tries to avoid.
func (s *Store) abandonCreate(base string, info fileInfo) {
	for _, n := range []string{base + suffixTemp, base + suffixSidecar} {
		if err := s.fs.unlink(stepCount, n); err != nil && !isNotExist(err) {
			return // keep the partial: a sidecar without it would be held as missing
		}
	}
	s.removeCreated(base, info)
	s.fs.syncDir(stepCount)
}

// removeCreated removes the partial a failed create made, only if the name
// still holds that file (info is the new descriptor's fstat). Best effort.
func (s *Store) removeCreated(base string, info fileInfo) {
	if l := s.fs.stat(stepCount, base+suffixPartial); l.present && l.info.sameFile(info) {
		s.fs.unlink(stepCount, base+suffixPartial)
	}
}

// resume adopts an existing partial. The sidecar is read only once the
// partial's lock is held: read before it, a finalisation another request
// recorded meanwhile would be missed, and this worker's first checkpoint
// would overwrite its intent and lower the recorded durable offset.
func (w *Worker) resume(req Request, part *os.File) (machine.Accounting, error) {
	s := w.s
	fail := func(err error) (machine.Accounting, error) {
		part.Close()
		return machine.Accounting{}, err
	}
	info, err := fstat(part)
	if err != nil {
		return fail(ioError("begin", err))
	}
	switch {
	case !info.regular():
		return fail(held("begin", HeldNotRegular))
	case info.uid != s.uid:
		return fail(held("begin", HeldForeignOwner))
	}
	if err := s.fs.lock(part); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return fail(held("begin", HeldBusy))
		}
		return fail(ioError("begin", err))
	}
	if info.nlink != 1 {
		return fail(held("begin", HeldUnexpectedLinks))
	}
	sc, scPresent, scErr := s.fs.readSidecar(req.base() + suffixSidecar)
	switch {
	case scErr != nil && heldOfSidecar(scErr, HeldNone) != HeldNone:
		return fail(held("begin", heldOfSidecar(scErr, HeldNone)))
	case scErr != nil:
		return fail(ioError("begin", scErr))
	case !scPresent:
		return fail(held("begin", HeldOrphan))
	case sc.Phase == PhaseFinalizing:
		// Recorded after this request's recovery pass looked: only
		// recovery may settle it.
		return fail(held("begin", HeldPublicationUnknown))
	case !req.matches(sc):
		return fail(held("begin", HeldIdentityMismatch))
	}
	acc, err := machine.NewAccounting(req.Size, uint64(info.size), sc.DurableOffset, req.Overlap)
	switch {
	case errors.Is(err, machine.ErrShorterThanCheckpoint):
		return fail(held("begin", HeldShorterThanCheckpoint))
	case err != nil:
		return fail(held("begin", HeldLongerThanSize))
	}
	// A stale temporary sidecar from an interrupted CP3 to CP5 (§7.9).
	if err := s.fs.unlink(stepCount, req.base()+suffixTemp); err != nil && !isNotExist(err) {
		return fail(ioError("begin", err))
	}
	w.adopt(req, part, info, sc, acc)
	return acc, nil
}

// Restart deletes the partial and sidecar under name so a transfer can start
// from zero (the host's DecideRestartFromZero, ARCHITECTURE.md §8.5). It
// refuses, changing nothing, while publication is unknown, for a sidecar of
// an unknown version, another user's, or one it cannot read, for a busy
// partial, and for anything that is not a regular file we own with one link.
// It reads the sidecar while it holds the partial's lock, so a finalisation
// recorded before the lock is seen, and deletes the partial only if the name
// still holds the file it locked. With no partial it claims the name first,
// as a create does (restartMissing).
//
// The last check and the unlink are two calls by name: Linux has no unlink
// by descriptor. A local actor that renames another file onto the name
// between them gets that file deleted. Only an actor with write access to the
// directory can do so, and it could delete that file itself (§8.5).
func (s *Store) Restart(name policy.SafeName) error {
	if name.IsZero() {
		return &Error{Kind: KindInvalid, Op: "restart", Err: errors.New("zero name")}
	}
	if err := s.ref("restart"); err != nil {
		return err
	}
	defer s.unref()
	// A corrupt sidecar records nothing and may be restarted (§8.5).
	return s.remove(string(name.Bytes()), "restart", func(sc Sidecar, present bool, err error) error {
		if errors.Is(err, errSidecarCorrupt) {
			return nil
		}
		return checkRemovable(sc, present, err, "restart")
	})
}

// checkRemovable refuses while publication may be unknown: a finalizing
// sidecar, an unknown version, another user's, or one that cannot be read.
func checkRemovable(sc Sidecar, present bool, err error, op string) error {
	switch {
	case err != nil && heldOfSidecar(err, HeldNone) != HeldNone:
		return held(op, heldOfSidecar(err, HeldNone))
	case err != nil:
		return ioError(op, err)
	case present && sc.Phase == PhaseFinalizing:
		return held(op, HeldPublicationUnknown)
	}
	return nil
}

// discardName deletes the partial and sidecar of a cancelled transfer that
// holds no worker on them, as CancelAndDiscard asks between attempts. It is
// Restart's locked, identity-checked deletion, and it deletes only a partial
// whose sidecar records req's transfer and is not finalizing: it never
// publishes, and never deletes another transfer's partial or one held for
// the host. With neither file there is nothing to do.
func (s *Store) discardName(req Request) (bool, error) {
	if req.Name.IsZero() {
		return false, &Error{Kind: KindInvalid, Op: "discard", Err: errors.New("zero name")}
	}
	if err := s.ref("discard"); err != nil {
		return false, err
	}
	defer s.unref()
	base := req.base()
	if s.fs.stat(stepCount, base+suffixPartial).absent && s.fs.stat(stepCount, base+suffixSidecar).absent {
		return false, nil
	}
	return true, s.remove(base, "discard", func(sc Sidecar, present bool, err error) error {
		if err := checkRemovable(sc, present, err, "discard"); err != nil {
			return err
		}
		switch {
		case !present:
			return held("discard", HeldOrphan) // nothing says whose partial it is
		case !req.owns(sc):
			return held("discard", HeldIdentityMismatch)
		}
		return nil
	})
}

// remove deletes base's partial and sidecar if check, given the sidecar read
// under the partial's lock, allows it. It is Restart's body; op names the
// caller in errors.
func (s *Store) remove(base, op string, check func(Sidecar, bool, error) error) error {
	checkSidecar := func() error {
		sc, scPresent, scErr := s.fs.readSidecar(base + suffixSidecar)
		return check(sc, scPresent, scErr)
	}
	removeSidecar := func() error {
		// The sidecar, and a temporary one a crash left between CP3 and CP5.
		for _, n := range []string{base + suffixSidecar, base + suffixTemp} {
			if err := s.fs.unlink(stepCount, n); err != nil && !isNotExist(err) {
				return ioError(op, err)
			}
		}
		if _, err := s.fs.syncDir(stepCount); err != nil {
			return ioError(op, err)
		}
		return nil
	}
	part, err := s.fs.open(StepOpen, base+suffixPartial, os.O_RDWR, 0)
	switch {
	case err == nil:
	case isNotExist(err):
		return s.restartMissing(base, op, checkSidecar)
	case errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.EISDIR):
		return held(op, HeldNotRegular)
	default:
		return ioError(op, err)
	}
	defer part.Close()
	info, err := fstat(part)
	if err != nil {
		return ioError(op, err)
	}
	switch {
	case !info.regular():
		return held(op, HeldNotRegular)
	case info.uid != s.uid:
		return held(op, HeldForeignOwner)
	}
	if err := s.fs.lock(part); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return held(op, HeldBusy)
		}
		return ioError(op, err)
	}
	if info.nlink != 1 {
		return held(op, HeldUnexpectedLinks)
	}
	if err := checkSidecar(); err != nil {
		return err
	}
	if l := s.fs.stat(stepCount, base+suffixPartial); !l.present || !s.idOf(info).is(l.info) {
		return held(op, HeldBusy) // the name changed under us
	}
	if err := s.fs.unlink(stepCount, base+suffixPartial); err != nil && !isNotExist(err) {
		return ioError(op, err)
	}
	return removeSidecar()
}

// restartMissing is Restart with no partial: a sidecar alone, or nothing. A
// create writes its first sidecar while it holds the new partial's lock, so
// a sidecar read or removed without that lock may already be a new
// transfer's. Restart claims the name the same way, with an empty partial
// of its own, exclusively created and locked; a create meanwhile then finds
// the name taken and is held busy. The claim is removed last, so a crash
// leaves at worst an empty partial with or without the sidecar: held as
// Orphan, or as a resume from zero, as a crash during creation would.
func (s *Store) restartMissing(base, op string, checkSidecar func() error) error {
	claim, err := s.fs.open(StepCreate, base+suffixPartial, os.O_RDWR|os.O_CREATE|os.O_EXCL, partialMode)
	switch {
	case errors.Is(err, unix.EEXIST):
		return held(op, HeldBusy) // a partial was created meanwhile
	case err != nil:
		return ioError(op, err)
	}
	defer claim.Close()
	info, err := fstat(claim)
	if err != nil {
		return ioError(op, err) // without its identity the claim cannot be removed safely
	}
	if err := s.fs.lock(claim); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			// A request that found the empty partial holds it now; with
			// the sidecar's offset 0 it may resume it. It is no longer ours.
			return held(op, HeldBusy)
		}
		if !errors.Is(err, errCrash) {
			s.removeCreated(base, info)
		}
		return ioError(op, err)
	}
	if err := checkSidecar(); err != nil {
		s.removeCreated(base, info)
		return err
	}
	// The sidecar, and a temporary one a crash left between CP3 and CP5.
	for _, n := range []string{base + suffixSidecar, base + suffixTemp} {
		if err := s.fs.unlink(stepCount, n); err != nil && !isNotExist(err) {
			s.removeCreated(base, info)
			return ioError(op, err)
		}
	}
	if l := s.fs.stat(stepCount, base+suffixPartial); l.present && l.info.sameFile(info) {
		if err := s.fs.unlink(stepCount, base+suffixPartial); err != nil && !isNotExist(err) {
			return ioError(op, err)
		}
	}
	if _, err := s.fs.syncDir(stepCount); err != nil {
		return ioError(op, err)
	}
	return nil
}
