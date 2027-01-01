// SPDX-License-Identifier: GPL-3.0-or-later

// Package downloads runs the download queue: it decides what starts when,
// keeps one IRC connection per network in use, follows the transfers of the
// xdcc library and puts finished files in place. The database holds the
// truth; after a restart the queue goes on from it.
package downloads

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	xdcc "github.com/KRDucky/xdcc-core"
	"github.com/KRDucky/xdcc-core/internal/database"
	"github.com/KRDucky/xdcc-core/link/ircclient"
	"github.com/KRDucky/xdcc-core/policy"
	"github.com/KRDucky/xdcc-core/proto"
)

const (
	maxStarted  = 100 // with those in bots' queues
	keepNotes   = 50  // lines of connection log per network
	saveEvery   = 10 * time.Second
	removeWait  = 15 * time.Second
	interrupted = "Interrupted; it goes on by itself"
)

// Errors that callers tell apart.
var (
	ErrNotFound = database.ErrNotFound
	ErrConflict = errors.New("not possible now")
	ErrInvalid  = errors.New("invalid")
)

// netipAddr checks the address that bots are told to connect to.
func netipAddr(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" || a.IsUnspecified() {
		return a, invalid("passive DCC needs your public IP address")
	}
	return a, nil
}

func conflict(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrConflict}, a...)...)
}
func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, a...)...)
}

// Config configures a Manager.
type Config struct {
	IncompleteDir, CompleteDir string
	Log                        *slog.Logger
	// NetPolicy and RetryBase replace the defaults, for tests and the demo.
	NetPolicy *policy.NetPolicy
	RetryBase time.Duration
}

// Manager is the download queue. Create it with New, then call Run.
type Manager struct {
	cfg      Config
	db       *database.Store
	log      *slog.Logger
	complete *os.Root
	limit    limiter
	hub      hub
	sts      ircclient.STSStore
	wake     chan struct{}
	leaving  sync.WaitGroup

	mu       sync.Mutex // guards what follows, and every write of a download
	settings database.Settings
	networks map[string]database.Network
	sessions map[string]*session
	wanted   map[string]time.Time // networks the user asked to connect
	notes    map[string][]database.LogEntry
	live     map[string]*running
	closing  bool
	received int64 // since the start
}

// running is a download that has left the queue.
type running struct {
	d      database.Download
	s      *session
	tr     *xdcc.Transfer // nil until requested
	intent intent
	files  bool // remove: the finished file too
	notice string
	retry  string // why the last attempt failed
	done   chan struct{}

	attempt  uint32
	newBytes uint64
	speed    float64
	sampled  time.Time
	saved    time.Time
}

// intent is why a transfer was told to stop.
type intent uint8

const (
	goOn intent = iota
	pause
	cancel
	remove
)

// New opens the folders and reads the settings. Run does the work.
func New(db *database.Store, cfg Config) (*Manager, error) {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	for _, d := range []string{cfg.IncompleteDir, cfg.CompleteDir} {
		if !filepath.IsAbs(d) {
			return nil, fmt.Errorf("the download folder %q must be an absolute path", d)
		}
		if err := os.MkdirAll(d, 0o775); err != nil {
			return nil, err
		}
	}
	root, err := os.OpenRoot(cfg.CompleteDir)
	if err != nil {
		return nil, err
	}
	m := &Manager{cfg: cfg, db: db, log: cfg.Log, complete: root, hub: hub{subs: map[chan Update]bool{}},
		sts: &stsStore{db: db, log: cfg.Log}, wake: make(chan struct{}, 1), networks: map[string]database.Network{},
		sessions: map[string]*session{}, wanted: map[string]time.Time{}, notes: map[string][]database.LogEntry{}, live: map[string]*running{}}
	if m.settings, err = db.Settings(); err != nil {
		return nil, err
	}
	m.limit.set(m.settings.SpeedLimit)
	nets, err := db.Networks()
	if err != nil {
		return nil, err
	}
	for _, n := range nets {
		m.networks[n.ID] = n
	}
	// What ran when the process ended goes back to the queue.
	l, err := db.Downloads(database.Filter{Statuses: pending})
	if err != nil {
		return nil, err
	}
	for _, d := range l {
		if d.Status != database.Queued {
			d.Status, d.Reason, d.QueuePosition = database.Queued, interrupted, 0
			if err := db.SaveDownload(d); err != nil {
				return nil, err
			}
		}
	}
	return m, nil
}

// pending are the statuses of downloads the queue has to move on.
var pending = slices.DeleteFunc(slices.Clone(database.Statuses), func(s database.Status) bool {
	return s == database.Paused || s.Finished()
})

// Run works until ctx ends, then disconnects and keeps every partial.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		m.tick()
		select {
		case <-t.C:
		case <-m.wake:
		case <-ctx.Done():
			m.mu.Lock()
			m.closing = true
			for _, s := range m.sessions {
				m.leave(s)
			}
			m.mu.Unlock()
			m.leaving.Wait()
			m.hub.closeAll()
			m.complete.Close()
			return
		}
	}
}

func (m *Manager) poke() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) tick() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.live {
		m.follow(r)
	}
	need := m.schedule()
	m.tendNetworks(need)
	m.hub.publish("stats", m.stats())
}

// schedule starts what may start, and says of the rest why not. It returns
// the networks that waiting downloads need.
func (m *Manager) schedule() map[string]bool {
	need := map[string]bool{}
	l, err := m.db.Downloads(database.Filter{Statuses: pending})
	if err != nil {
		m.log.Error("can't read the queue", "error", err)
		return need
	}
	active, perNet, perBot := 0, map[string]int{}, map[string]int{}
	botKey := func(d *database.Download) string { return d.NetworkID + " " + fold(d.Bot) }
	for _, r := range m.live {
		perBot[botKey(&r.d)]++
		// Waiting for a bot's queue or for a retry costs nothing, and must
		// not keep other bots' downloads back.
		if r.d.Status != database.BotQueued && r.d.Status != database.Retrying {
			active++
			perNet[r.d.NetworkID]++
		}
	}
	for _, d := range l {
		if m.live[d.ID] != nil || m.closing {
			continue
		}
		n := m.networks[d.NetworkID]
		hold := func(st database.Status, reason string) { m.hold(d, st, reason) }
		if !n.Enabled {
			hold(database.WaitingNetwork, d.Network+" is turned off")
			continue
		}
		need[n.ID] = true
		s := m.sessions[n.ID]
		switch {
		case s == nil || s.state == Leaving:
			hold(database.WaitingNetwork, "Connecting to "+n.Name)
		case s.state == Refused:
			hold(database.WaitingNetwork, n.Name+": "+s.problem)
		case s.restart:
			hold(database.WaitingNetwork, n.Name+" reconnects with new settings after the running downloads")
		case s.state != Connected:
			reason := "Connecting to " + n.Name
			if s.problem != "" {
				reason += " again: " + s.problem
			}
			hold(database.WaitingNetwork, reason)
		case d.Channel != "" && s.refused[fold(d.Channel)]:
			hold(database.WaitingChannel, "Couldn't join "+d.Channel)
		case active >= m.settings.MaxActive || len(m.live) >= maxStarted:
			hold(database.Queued, "")
		case m.settings.MaxPerNetwork > 0 && perNet[n.ID] >= m.settings.MaxPerNetwork:
			hold(database.Queued, "Waiting for other downloads from "+n.Name)
		case perBot[botKey(&d)] > 0: // the library runs one transfer per bot
			hold(database.Queued, "Waiting for another download from "+d.Bot)
		default:
			active++
			perNet[n.ID]++
			perBot[botKey(&d)]++
			r := &running{d: d, s: s, done: make(chan struct{}), saved: time.Now()}
			r.d.Status, r.d.Reason, r.d.Error, r.d.QueuePosition = database.Requesting, "", "", 0
			m.live[d.ID] = r
			s.lastUsed = time.Now()
			m.save(r.d)
			s.watches.Go(func() { m.run(r) })
		}
	}
	return need
}

// hold records why a download waits, if that is news.
func (m *Manager) hold(d database.Download, st database.Status, reason string) {
	if d.Status == st && d.Reason == reason {
		return
	}
	d.Status, d.Reason, d.QueuePosition = st, reason, 0
	m.save(d)
}

// save stores a download and tells the subscribers.
func (m *Manager) save(d database.Download) {
	if err := m.db.SaveDownload(d); err != nil {
		m.log.Error("can't save a download", "id", d.ID, "error", err)
	}
	m.hub.publish("download", m.view(d))
}

func (m *Manager) tendNetworks(need map[string]bool) {
	now, busy := time.Now(), map[string]bool{}
	for _, r := range m.live {
		busy[r.d.NetworkID] = true
	}
	for id, n := range m.networks {
		s, asked := m.sessions[id], m.wanted[id]
		if busy[id] || need[id] {
			if s != nil {
				s.lastUsed = now
			}
		}
		switch {
		case m.closing:
		case s == nil:
			if n.Enabled && (need[id] || n.AlwaysOn || !asked.IsZero()) {
				delete(m.wanted, id)
				m.connect(n)
			}
		case s.restart && !busy[id]:
			m.leave(s)
		case s.state == Connected && !n.AlwaysOn && now.Sub(s.lastUsed) > time.Duration(m.settings.IdleMinutes)*time.Minute:
			m.leave(s)
		}
	}
}

// run carries one download from request to outcome.
func (m *Manager) run(r *running) {
	m.mu.Lock()
	d := r.d
	m.mu.Unlock()
	if whole, err := m.settle(r, &d); whole {
		m.finish(r, d, err)
		return
	}
	bot, err := proto.ParseBotNick([]byte(d.Bot))
	if err != nil {
		m.fail(r, "invalid_bot", "The bot's nick can't be used: "+err.Error())
		return
	}
	// Request doesn't block. Holding the lock lets nothing come between it and
	// the subscription to the events, which start at once.
	m.mu.Lock()
	tr, err := r.s.client.Request(context.Background(), xdcc.NewPackRequest(bot, proto.PackRef{Kind: proto.PackNumber, Value: d.Pack}))
	if err == nil {
		r.tr = tr
		r.stop()
	}
	m.mu.Unlock()
	if err != nil {
		if errors.Is(err, xdcc.ErrClientClosed) {
			m.stopped(r)
		} else {
			m.fail(r, "internal", err.Error())
		}
		return
	}
	for item := range tr.Events(context.Background()) {
		if item.Kind == xdcc.ItemEvent {
			m.event(r, item.Event)
		}
	}
	out, ok := tr.Outcome()
	if !ok {
		m.stopped(r) // unresolved: the next start settles it
		return
	}
	switch out.Kind {
	case xdcc.TerminalCompleted:
		m.mu.Lock()
		d = r.d
		d.File, d.Size, d.Received = out.Completed.Path, int64(out.Completed.Size), int64(out.Completed.Size)
		d.Attempts, d.Status, d.Reason = int(out.Completed.Attempts), database.Finalizing, ""
		switch out.Completed.Integrity {
		case xdcc.IntegrityCRC32Filename:
			d.Integrity = "crc32"
		case xdcc.IntegrityMD5BotSupplied:
			d.Integrity = "md5"
		case xdcc.IntegritySHA256HostSupplied:
			d.Integrity = "sha256"
		default:
			d.Integrity = "size"
		}
		r.d = d
		m.save(d)
		m.mu.Unlock()
		root, err := m.incomplete(d.NetworkID)
		if err == nil {
			err = m.publish(r, root, &d)
			root.Close()
		}
		m.finish(r, d, err)
	case xdcc.TerminalFailed:
		if out.Failure.Kind == xdcc.KindLinkClosed {
			m.stopped(r)
			return
		}
		code, text := failure(out.Failure)
		m.fail(r, code, text)
	default:
		m.stopped(r)
	}
}

// stop passes the user's intent on to the transfer. m.mu is held.
func (r *running) stop() {
	switch {
	case r.tr == nil || r.intent == goOn:
	case r.intent == pause:
		r.tr.Cancel()
	default:
		r.tr.CancelAndDiscard()
	}
}

// finish records a file that is whole, and in place unless err is set.
func (m *Manager) finish(r *running, d database.Download, err error) {
	if err != nil {
		m.mu.Lock()
		d.Priority, d.Sort = r.d.Priority, r.d.Sort
		r.d = d
		m.mu.Unlock()
		m.fail(r, "move_failed", "The download is complete, but couldn't be moved to its folder: "+err.Error()+". Retry only repeats the move")
		return
	}
	d.Status, d.Reason, d.Error, d.Received, d.QueuePosition, d.FinishedAt = database.Completed, "", "", d.Size, 0, time.Now().Unix()
	m.end(r, d, "Completed: "+d.Path)
}

func (m *Manager) fail(r *running, c, t string) {
	m.mu.Lock()
	m.follow(r)
	d := r.d
	if r.notice != "" {
		t += ". The bot said: " + r.notice
	}
	m.mu.Unlock()
	d.Status, d.Error, d.Reason, d.QueuePosition, d.FinishedAt = database.Failed, c, t, 0, time.Now().Unix()
	m.end(r, d, "Failed: "+t)
}

// stopped ends a transfer that was told to stop, or whose network went away.
func (m *Manager) stopped(r *running) {
	m.mu.Lock()
	m.follow(r)
	d, why := r.d, r.intent
	m.mu.Unlock()
	d.Reason, d.QueuePosition = "", 0
	switch why {
	case pause:
		d.Status = database.Paused
		m.end(r, d, "Paused")
	case cancel, remove:
		d.Status, d.FinishedAt = database.Cancelled, time.Now().Unix()
		m.end(r, d, "Cancelled")
	default:
		d.Status, d.Reason = database.Queued, interrupted
		m.end(r, d, "Interrupted")
	}
}

// end takes a download out of the running ones. d may be older than a change
// of its place in the queue, which is kept.
func (m *Manager) end(r *running, d database.Download, line string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d.Priority, d.Sort = r.d.Priority, r.d.Sort
	r.d = d
	delete(m.live, d.ID)
	r.s.lastUsed = time.Now()
	m.addLog(d.ID, line)
	if r.intent == cancel || r.intent == remove {
		if err := m.discard(d, r.intent == remove && r.files); err != nil {
			m.log.Warn("can't delete a download's files", "id", d.ID, "error", err)
		}
	}
	if r.intent == remove {
		m.drop(d.ID)
	} else {
		m.save(d)
	}
	close(r.done)
	m.poke()
}

func (m *Manager) drop(id string) {
	if err := m.db.DeleteDownload(id); err != nil && !errors.Is(err, ErrNotFound) {
		m.log.Error("can't remove a download", "id", id, "error", err)
	}
	m.hub.publish("removed", id)
}

// discard deletes a download's files, unless another unfinished download of
// the same file still needs the partial.
func (m *Manager) discard(d database.Download, finished bool) error {
	l, err := m.db.Downloads(database.Filter{Statuses: append([]database.Status{database.Paused}, pending...)})
	if err != nil {
		return err
	}
	for _, o := range l {
		if o.ID != d.ID && o.NetworkID == d.NetworkID && o.File == d.File && d.File != "" {
			return nil
		}
	}
	return m.deleteFiles(d, finished)
}

func (m *Manager) addLog(id, text string) {
	if err := m.db.AddLog(id, text); err != nil {
		m.log.Error("can't write a download's log", "id", id, "error", err)
	}
}

// event takes in one event of a transfer.
func (m *Manager) event(r *running, ev xdcc.Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, line := &r.d, ""
	switch ev.Kind {
	case xdcc.EventRequested:
		r.notice, r.retry, d.QueuePosition = "", "", 0
		line = fmt.Sprintf("Asked %s for pack #%d (attempt %d)", d.Bot, d.Pack, ev.Attempt)
	case xdcc.EventQueued:
		if ev.HasQueuePosition {
			d.QueuePosition = int(ev.QueuePosition)
		}
		r.notice = string(ev.Notice)
		line = "In the bot's queue: " + r.notice
	case xdcc.EventBotNotice:
		r.notice = string(ev.Notice)
		line = "Bot: " + r.notice
	case xdcc.EventOfferAccepted:
		d.File, d.QueuePosition, r.notice = ev.Name.String(), 0, ""
		d.Name = d.File
		if !ev.SizeUnknown {
			d.Size = int64(ev.Size)
		}
		line = fmt.Sprintf("Offered %s, %d bytes", d.File, ev.Size)
	case xdcc.EventOfferRejected:
		line = "Refused an offer: " + ev.Cause.String()
	case xdcc.EventResumeRequested:
		line = fmt.Sprintf("Asked to continue at byte %d", ev.Position)
	case xdcc.EventResumeAccepted:
		line = fmt.Sprintf("Continuing at byte %d", ev.Position)
	case xdcc.EventConnected:
		line = "Connected to " + ev.Peer.String()
	case xdcc.EventListening:
		line = "Waiting for the bot to connect to " + ev.Peer.String()
	case xdcc.EventSourceMismatch:
		line = "The connection came from another address than offered: " + ev.Peer.String()
	case xdcc.EventRetrying:
		_, why := failure(&xdcc.TransferError{Kind: ev.Cause})
		at := time.Now().Add(ev.After)
		r.retry = fmt.Sprintf("%s. Trying again at %s", why, at.Format("15:04:05"))
		line = fmt.Sprintf("%s. Trying again in %s", why, ev.After.Round(time.Second))
	case xdcc.EventPublicationUnresolved:
		line = "The disk hasn't confirmed the finished file yet"
	}
	if line != "" {
		m.addLog(d.ID, line)
	}
	m.follow(r)
}

var statusOf = map[xdcc.PublicState]database.Status{
	xdcc.StateWaiting: database.Requesting, xdcc.StateRequesting: database.Requesting, xdcc.StateAwaitingOffer: database.AwaitingOffer,
	xdcc.StateQueued: database.BotQueued, xdcc.StateNegotiating: database.Negotiating, xdcc.StateConnecting: database.Connecting,
	xdcc.StateReceiving: database.Downloading, xdcc.StateVerifying: database.Finalizing, xdcc.StateFinalizing: database.Finalizing,
	xdcc.StatePublicationUnknown: database.Finalizing, xdcc.StateRetryWait: database.Retrying,
}

// follow reads a transfer's status: its state, bytes and speed.
func (m *Manager) follow(r *running) {
	if r.tr == nil {
		return
	}
	st, now, old := r.tr.Status(), time.Now(), r.d
	if s, ok := statusOf[st.State]; ok && r.d.Status != database.Finalizing {
		r.d.Status = s
	}
	// The events say this too, but a subscriber can miss some.
	if st.Name != "" {
		r.d.File, r.d.Name = st.Name, st.Name
	}
	if st.Progress.Size > 0 {
		r.d.Size = int64(st.Progress.Size)
	}
	r.d.Attempts = max(r.d.Attempts, int(st.Attempt))
	if st.Progress.Position > 0 {
		r.d.Received = int64(st.Progress.Position)
	}
	if st.Attempt != r.attempt {
		r.attempt, r.newBytes = st.Attempt, 0
	}
	if r.d.Status == database.Downloading && r.d.StartedAt == 0 {
		r.d.StartedAt = now.Unix()
	}
	switch r.d.Status {
	case database.BotQueued:
		r.d.Reason = r.notice
	case database.Retrying:
		r.d.Reason = r.retry
	default:
		r.d.Reason = ""
	}
	r.measure(st.Progress.NewBytes, now, m)
	if r.d.Status != old.Status || r.d.Reason != old.Reason || r.d.QueuePosition != old.QueuePosition || r.d.File != old.File || now.Sub(r.saved) > saveEvery {
		r.saved = now
		m.save(r.d)
	} else if r.d.Received != old.Received || r.d.Status == database.Downloading {
		m.hub.publish("download", m.view(r.d))
	}
}

// measure smooths the speed over a few seconds.
func (r *running) measure(total uint64, now time.Time, m *Manager) {
	if r.d.Status != database.Downloading {
		if total > r.newBytes {
			m.received += int64(total - r.newBytes)
		}
		r.newBytes, r.speed, r.sampled = total, 0, time.Time{}
		return
	}
	if r.sampled.IsZero() {
		r.sampled = now
	}
	dt := now.Sub(r.sampled).Seconds()
	if dt < 0.5 {
		return
	}
	var got uint64
	if total > r.newBytes {
		got = total - r.newBytes
	}
	m.received += int64(got)
	rate := float64(got) / dt
	if r.speed == 0 {
		r.speed = rate
	} else {
		r.speed += (rate - r.speed) * min(1, dt/3)
	}
	r.newBytes, r.sampled = total, now
}

// --- what the API reads

// Download is a download with what only the running queue knows.
type Download struct {
	database.Download
	Speed      int64  `json:"speed"` // bytes a second, 0 unless downloading
	ETASeconds *int64 `json:"eta_seconds"`
	FullPath   string `json:"full_path"` // where the finished file is, as this app sees it
}

func (m *Manager) view(d database.Download) Download {
	v := Download{Download: d}
	v.Attention = m.attention(d)
	if r := m.live[d.ID]; r != nil {
		v.Download, v.Speed = r.d, int64(r.speed)
		if left := r.d.Size - r.d.Received; r.d.Status == database.Downloading && v.Speed > 0 && left > 0 {
			eta := left / v.Speed
			v.ETASeconds = &eta
		}
	}
	if d.Status == database.Completed && d.Path != "" {
		v.FullPath = filepath.Join(m.cfg.CompleteDir, d.Path)
	}
	return v
}

// List returns the downloads that match f.
func (m *Manager) List(f database.Filter) ([]Download, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, err := m.db.Downloads(f)
	if err != nil {
		return nil, err
	}
	out := make([]Download, len(l))
	for i, d := range l {
		out[i] = m.view(d)
	}
	return out, nil
}

// Get returns one download and its log.
func (m *Manager) Get(id string) (Download, []database.LogEntry, error) {
	l, err := m.List(database.Filter{IDs: []string{id}})
	if err != nil {
		return Download{}, nil, err
	}
	if len(l) == 0 {
		return Download{}, nil, ErrNotFound
	}
	log, err := m.db.Log(id)
	return l[0], log, err
}

// attention tells whether a waiting download waits for the user.
func (m *Manager) attention(d database.Download) bool {
	switch d.Status {
	case database.WaitingChannel:
		return true
	case database.WaitingNetwork:
		s := m.sessions[d.NetworkID]
		return !m.networks[d.NetworkID].Enabled || s != nil && s.state == Refused
	}
	return false
}

// Stats are the figures of the moment.
type Stats struct {
	Speed     int64 `json:"speed"`
	Received  int64 `json:"received"` // since the app started
	DiskFree  int64 `json:"disk_free"`
	DiskTotal int64 `json:"disk_total"`
}

// Stats returns the current figures.
func (m *Manager) Stats() Stats {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stats()
}

func (m *Manager) stats() Stats {
	s := Stats{Received: m.received}
	for _, r := range m.live {
		s.Speed += int64(r.speed)
	}
	var fs unix.Statfs_t
	if unix.Statfs(m.cfg.CompleteDir, &fs) == nil {
		s.DiskFree, s.DiskTotal = int64(fs.Bavail)*fs.Bsize, int64(fs.Blocks)*fs.Bsize
	}
	return s
}

// --- what the API asks for

// Request is a download to add.
type Request struct {
	NetworkID string
	Channel   string // joined first, if the network doesn't yet
	Bot       string
	Pack      uint32
	Name      string // shown until the bot names the file
	Size      int64  // expected, for display only
	Category  string
	Folder    string // "" is the category's
	Priority  int
	Ref       string
	Paused    bool
}

// Add puts a download in the queue. Asking again for one that is on its way,
// or with a Ref already used, returns that one and false.
func (m *Manager) Add(q Request) (Download, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.networks[q.NetworkID]
	switch _, err := proto.ParseBotNick([]byte(q.Bot)); {
	case !ok:
		return Download{}, false, invalid("there is no such network")
	case err != nil:
		return Download{}, false, invalid("%q isn't a bot's nick", q.Bot)
	case q.Pack == 0:
		return Download{}, false, invalid("a pack number is 1 or more")
	case q.Priority < -1 || q.Priority > 1:
		return Download{}, false, invalid("the priority is -1, 0 or 1")
	case len(q.Ref) > 200 || len(q.Name) > 500 || q.Size < 0:
		return Download{}, false, invalid("the ref, name or size is out of range")
	}
	folder, err := CleanFolder(q.Folder)
	if err != nil {
		return Download{}, false, invalid("%w", err)
	}
	if q.Category != "" {
		cats, err := m.db.Categories()
		if err != nil {
			return Download{}, false, err
		}
		i := slices.IndexFunc(cats, func(c database.Category) bool { return strings.EqualFold(c.Name, q.Category) })
		if i < 0 {
			return Download{}, false, invalid("there is no category %q", q.Category)
		}
		q.Category = cats[i].Name
		folder = cmp.Or(folder, cats[i].Folder)
	}
	d := database.Download{Ref: q.Ref, Priority: q.Priority, NetworkID: n.ID, Network: n.Name, Channel: q.Channel, Bot: q.Bot,
		Pack: q.Pack, Name: q.Name, Size: q.Size, Category: q.Category, Folder: folder, Status: database.Queued}
	if q.Paused {
		d.Status = database.Paused
	}
	if q.Channel != "" {
		if err := checkChannel(q.Channel); err != nil {
			return Download{}, false, err
		}
	}
	added, err := m.db.AddDownload(&d)
	if err != nil {
		return Download{}, false, err
	}
	if added && q.Channel != "" && !slices.ContainsFunc(n.Channels, func(c database.Channel) bool { return fold(c.Name) == fold(q.Channel) }) {
		n.Channels = append(slices.Clone(n.Channels), database.Channel{Name: q.Channel})
		if err := m.saveNetwork(n); err != nil {
			// Half an answer would leave a download that can't reach its bot.
			return Download{}, false, errors.Join(err, m.db.DeleteDownload(d.ID))
		}
	}
	if added {
		m.addLog(d.ID, "Added")
		m.hub.publish("download", m.view(d))
		m.poke()
	}
	return m.view(d), added, nil
}

// change edits a download that isn't running.
func (m *Manager) change(id string, f func(r *running, d *database.Download) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.live[id]
	if r != nil {
		d := r.d
		if err := f(r, &r.d); err != nil {
			r.d = d
			return err
		}
		m.save(r.d)
		m.poke()
		return nil
	}
	d, err := m.db.Download(id)
	if err != nil {
		return err
	}
	if err := f(nil, &d); err != nil {
		return err
	}
	m.save(d)
	m.poke()
	return nil
}

// Pause stops a download and keeps what has arrived.
func (m *Manager) Pause(id string) error {
	return m.change(id, func(r *running, d *database.Download) error {
		switch {
		case d.Status.Finished() || d.Status == database.Finalizing:
			return conflict("the download is %s", d.Status)
		case r != nil:
			if r.intent == goOn {
				r.intent = pause
				r.stop()
			}
		default:
			d.Status, d.Reason = database.Paused, ""
		}
		return nil
	})
}

// Resume puts a paused, failed or cancelled download back in the queue.
func (m *Manager) Resume(id string) error {
	return m.change(id, func(r *running, d *database.Download) error {
		if r != nil || d.Status == database.Completed {
			return conflict("the download is %s", d.Status)
		}
		if d.Status.Finished() {
			if err := m.twin(*d); err != nil {
				return err
			}
		}
		if d.Status == database.Paused || d.Status.Finished() {
			d.Status, d.Reason, d.Error, d.FinishedAt = database.Queued, "", "", 0
			if d.Path != "" && regular(m.complete, d.Path) < 0 {
				d.Path = ""
			}
		}
		return nil
	})
}

// twin refuses a second download of a pack that is already on its way.
func (m *Manager) twin(d database.Download) error {
	l, err := m.db.Downloads(database.Filter{Statuses: append([]database.Status{database.Paused}, pending...)})
	if err != nil {
		return err
	}
	for _, o := range l {
		if o.NetworkID == d.NetworkID && o.Pack == d.Pack && fold(o.Bot) == fold(d.Bot) {
			return conflict("the same pack is already in the queue")
		}
	}
	return nil
}

// Cancel stops a download, deletes its partial and keeps the entry.
func (m *Manager) Cancel(id string) error {
	return m.change(id, func(r *running, d *database.Download) error {
		switch {
		case d.Status.Finished() || d.Status == database.Finalizing:
			return conflict("the download is %s", d.Status)
		case r != nil:
			r.intent = max(r.intent, cancel)
			r.stop()
		default:
			if err := m.discard(*d, false); err != nil {
				return err
			}
			d.Status, d.Reason, d.FinishedAt, d.Received = database.Cancelled, "", time.Now().Unix(), 0
			m.addLog(d.ID, "Cancelled")
		}
		return nil
	})
}

// Remove deletes the entry, stopping the download if it runs. An unfinished
// file goes too; a finished one only if files is set.
func (m *Manager) Remove(ctx context.Context, id string, files bool) error {
	m.mu.Lock()
	r := m.live[id]
	if r == nil {
		defer m.mu.Unlock()
		d, err := m.db.Download(id)
		if err != nil {
			return err
		}
		if err := m.discard(d, files); err != nil {
			return err
		}
		m.drop(id)
		return nil
	}
	r.intent, r.files = remove, r.files || files
	r.stop()
	m.mu.Unlock()
	ctx, stop := context.WithTimeout(ctx, removeWait)
	defer stop()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return conflict("the download is still stopping; it will be removed after that")
	}
}

// SetPriority changes the order between downloads that wait.
func (m *Manager) SetPriority(id string, p int) error {
	if p < -1 || p > 1 {
		return invalid("the priority is -1, 0 or 1")
	}
	return m.change(id, func(_ *running, d *database.Download) error { d.Priority = p; return nil })
}

// Reorder gives the named downloads each other's places, in the order named.
func (m *Manager) Reorder(ids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var l []database.Download
	var places []int64
	for i, id := range ids {
		d, err := m.db.Download(id)
		if err != nil {
			return err
		}
		if slices.Contains(ids[:i], id) {
			return invalid("%s is named twice", id)
		}
		if r := m.live[id]; r != nil {
			d = r.d
		}
		l, places = append(l, d), append(places, d.Sort)
	}
	slices.Sort(places)
	for i, d := range l {
		d.Sort = places[i]
		if r := m.live[d.ID]; r != nil {
			r.d.Sort = d.Sort
		}
		m.save(d)
	}
	m.poke()
	return nil
}

// --- networks and settings

// Network is a network with its connection's state.
type Network struct {
	database.Network
	State           NetworkState        `json:"state"`
	CurrentNick     string              `json:"current_nick"`
	Problem         string              `json:"problem"`
	RefusedChannels []string            `json:"refused_channels"`
	Log             []database.LogEntry `json:"log"`
}

// Networks lists the networks by name, secrets included: the API leaves
// them out.
func (m *Manager) Networks() []Network {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Network{}
	for id, n := range m.networks {
		v := Network{Network: n, State: Idle, RefusedChannels: []string{}, Log: slices.Clone(m.notes[id])}
		if v.Log == nil {
			v.Log = []database.LogEntry{}
		}
		if !n.Enabled {
			v.State = Off
		}
		if s := m.sessions[id]; s != nil {
			v.State, v.Problem = s.state, s.problem
			if s.state == Connected {
				v.CurrentNick = s.nick
			}
			for _, c := range n.Channels {
				if s.refused[fold(c.Name)] {
					v.RefusedChannels = append(v.RefusedChannels, c.Name)
				}
			}
		}
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b Network) int { return cmp.Compare(fold(a.Name), fold(b.Name)) })
	return out
}

func (m *Manager) networksChanged() { m.hub.publish("networks", nil) }

func (m *Manager) note(id, text string) {
	l := append(m.notes[id], database.LogEntry{At: time.Now().Unix(), Text: text})
	m.notes[id] = slices.Clone(l[max(0, len(l)-keepNotes):])
}

func checkChannel(s string) error {
	if len(s) < 2 || len(s) > 100 || !strings.ContainsRune("#&+!", rune(s[0])) || strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == ',' || r == 0x7f }) {
		return invalid("%q isn't a channel name, such as #packs", s)
	}
	return nil
}

// SaveNetwork adds a network, if it has no ID, or changes one. A running
// connection takes the change once its downloads are through.
func (m *Manager) SaveNetwork(n database.Network) (string, error) {
	n.Name, n.Host = strings.TrimSpace(n.Name), strings.TrimSpace(n.Host)
	bad := func(s string) bool { return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) }
	switch {
	case n.Name == "" || len(n.Name) > 60 || bad(n.Name):
		return "", invalid("the network needs a name")
	case n.Host == "" || len(n.Host) > 253 || strings.ContainsAny(n.Host, " /@") || bad(n.Host):
		return "", invalid("enter the server's host name, such as irc.example.net")
	case n.Port < 1 || n.Port > 65535:
		return "", invalid("the port is between 1 and 65535")
	case n.SASLUser != "" && !n.TLS:
		return "", invalid("signing in needs TLS, or the password would be sent in the clear")
	case n.SASLUser != "" && n.SASLPassword == "":
		return "", invalid("signing in needs a password")
	case bad(n.RealName) || bad(n.SASLUser) || bad(n.SASLPassword) || bad(n.ServerPassword):
		return "", invalid("a field has control characters")
	}
	for _, nick := range append([]string{n.Nick}, n.AltNicks...) {
		if _, err := proto.ParseBotNick([]byte(nick)); err != nil || strings.ContainsAny(nick[:1], "0123456789-") || strings.Contains(nick, ":") {
			return "", invalid("%q can't be used as a nick", nick)
		}
	}
	for i, c := range n.Channels {
		if err := checkChannel(c.Name); err != nil {
			return "", err
		}
		if strings.ContainsAny(c.Key, " ,") || bad(c.Key) {
			return "", invalid("the key of %s can't have spaces or commas", c.Name)
		}
		if slices.ContainsFunc(n.Channels[:i], func(o database.Channel) bool { return fold(o.Name) == fold(c.Name) }) {
			return "", invalid("%s is listed twice", c.Name)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, o := range m.networks {
		if id != n.ID && strings.EqualFold(o.Name, n.Name) {
			return "", conflict("there is already a network named %s", o.Name)
		}
	}
	if n.ID == "" {
		n.ID = database.NewID()
	} else if _, ok := m.networks[n.ID]; !ok {
		return "", ErrNotFound
	}
	return n.ID, m.saveNetwork(n)
}

func (m *Manager) saveNetwork(n database.Network) error {
	if err := m.db.SaveNetwork(n); err != nil {
		return err
	}
	m.networks[n.ID] = n
	if s := m.sessions[n.ID]; s != nil {
		if !n.Enabled || s.state == Refused {
			m.leave(s)
		} else {
			s.restart = true
		}
	}
	m.networksChanged()
	m.poke()
	return nil
}

// DeleteNetwork removes a network no unfinished download needs.
func (m *Manager) DeleteNetwork(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, err := m.db.Downloads(database.Filter{Statuses: append([]database.Status{database.Paused}, pending...)})
	if err != nil {
		return err
	}
	if slices.ContainsFunc(l, func(d database.Download) bool { return d.NetworkID == id }) {
		return conflict("downloads in the queue need this network")
	}
	if err := m.db.DeleteNetwork(id); err != nil {
		return err
	}
	delete(m.networks, id)
	delete(m.notes, id)
	if s := m.sessions[id]; s != nil {
		m.leave(s)
	}
	if err := os.Remove(filepath.Join(m.cfg.IncompleteDir, id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.log.Info("kept a removed network's folder", "error", err) // it still has partials
	}
	m.networksChanged()
	return nil
}

// Connect joins a network now. It is left again when idle.
func (m *Manager) Connect(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.networks[id]
	switch {
	case !ok:
		return ErrNotFound
	case !n.Enabled:
		return conflict("%s is turned off", n.Name)
	}
	if s := m.sessions[id]; s != nil {
		if s.state != Refused {
			return nil
		}
		m.leave(s)
	}
	m.wanted[id] = time.Now()
	m.poke()
	return nil
}

// Disconnect leaves a network. Waiting downloads would bring it back, so it
// is refused while there are any.
func (m *Manager) Disconnect(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.networks[id]
	if !ok {
		return ErrNotFound
	}
	l, err := m.db.Downloads(database.Filter{Statuses: pending})
	if err != nil {
		return err
	}
	if n.AlwaysOn || slices.ContainsFunc(l, func(d database.Download) bool { return d.NetworkID == id }) {
		return conflict("%s is needed by the queue or set to stay connected; turn the network off instead", n.Name)
	}
	if s := m.sessions[id]; s != nil {
		m.leave(s)
	}
	return nil
}

// Settings returns the settings.
func (m *Manager) Settings() database.Settings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settings
}

// SaveSettings checks and applies settings. Connections take what concerns
// them once their downloads are through.
func (m *Manager) SaveSettings(v database.Settings) error {
	between := func(n, lo, hi int) bool { return n >= lo && n <= hi }
	switch {
	case !between(v.MaxActive, 1, 50), !between(v.MaxPerNetwork, 0, 50):
		return invalid("a limit on downloads is between 1 and 50")
	case v.SpeedLimit != 0 && (v.SpeedLimit < 10<<10 || v.SpeedLimit > 1<<40):
		return invalid("the speed limit is 0 for none, or at least 10 KiB/s")
	case !between(v.MaxAttempts, 0, 50):
		return invalid("automatic retries are between 0 and 50")
	case !between(v.IdleMinutes, 1, 1440):
		return invalid("the idle time is between 1 and 1440 minutes")
	case !between(v.QueueWaitHours, 1, 720):
		return invalid("the wait in a bot's queue is between 1 and 720 hours")
	}
	if v.PassiveEnabled {
		_, err := netipAddr(v.PassiveAddress)
		if err != nil {
			return err
		}
		if !between(v.PassiveFirstPort, 1024, 65535) || !between(v.PassiveLastPort, v.PassiveFirstPort, 65535) {
			return invalid("passive ports are between 1024 and 65535, the first not above the last")
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.db.SaveSettings(v); err != nil {
		return err
	}
	old := m.settings
	m.settings = v
	if v.SpeedLimit != old.SpeedLimit {
		m.limit.set(v.SpeedLimit)
	}
	// The rest is given to a connection when it starts.
	for _, p := range []*database.Settings{&old, &v} {
		p.MaxActive, p.MaxPerNetwork, p.SpeedLimit, p.IdleMinutes = 0, 0, 0, 0
	}
	if old != v {
		for s := range maps.Values(m.sessions) {
			s.restart = true
		}
	}
	m.poke()
	return nil
}

// Categories lists the categories.
func (m *Manager) Categories() ([]database.Category, error) { return m.db.Categories() }

// SaveCategory adds a category or changes its folder, by default its name.
func (m *Manager) SaveCategory(c database.Category) (database.Category, error) {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" || len(c.Name) > 60 || strings.ContainsFunc(c.Name, func(r rune) bool { return r < ' ' || r == 0x7f || r == '/' }) {
		return c, invalid("the category needs a name of up to 60 characters, without a slash")
	}
	f, err := CleanFolder(cmp.Or(c.Folder, c.Name))
	if err != nil {
		return c, invalid("%w", err)
	}
	c.Folder = f
	return c, m.db.SaveCategory(c)
}

// DeleteCategory removes a category. Its downloads keep their folder.
func (m *Manager) DeleteCategory(name string) error { return m.db.DeleteCategory(name) }

// fold compares nicks and channels as IRC does.
func fold(s string) string {
	return strings.NewReplacer("[", "{", "]", "}", "\\", "|", "~", "^").Replace(strings.ToLower(s))
}

// CompleteDir is where finished downloads go.
func (m *Manager) CompleteDir() string { return m.cfg.CompleteDir }
