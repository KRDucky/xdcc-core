// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"context"
	"errors"
	"hash/maphash"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/KRDucky/xdcc-core/internal/machine"
	"github.com/KRDucky/xdcc-core/internal/store"
	"github.com/KRDucky/xdcc-core/link"
	"github.com/KRDucky/xdcc-core/policy"
	"github.com/KRDucky/xdcc-core/proto"
)

// Client downloads packs over one IRC link into one directory. It is safe
// for concurrent use. Shutdown stops it; Request and Shutdown called
// afterwards return ErrClientClosed.
type Client struct {
	cfg    Config
	params machine.Params
	store  *store.Store
	net    *policy.NetPolicy
	sess   *session

	slots   chan struct{}      // the global transfer semaphore
	hard    chan struct{}      // closed at the shutdown deadline
	handoff chan *store.Record // records from workers to the reconciler
	recon   *reconciler

	mu       sync.Mutex
	closed   bool
	nextID   TransferID
	active   map[TransferID]*Transfer
	done     map[TransferID]*Transfer
	doneFIFO []TransferID
	bots     map[string]*botGate
	budget   *botBudget  // per-bot retries (§7.8)
	echoes   closeEchoes // per-bot close-notice echo windows (§7.8)
	recovery store.RecoveryReport

	// Storage workers begun and not yet exited, so that a record handed
	// off after the reconciler stopped is still closed (§6, "Shutdown").
	workers    int
	workerIdle chan struct{} // closed when workers reaches 0, during the late drain
	drainEnded bool          // no worker may begin any more
}

// NewClient opens the download directory, runs finalisation recovery
// (§7.10), and starts the session on cfg.Link. A partial held as
// PublicationUnknown does not fail NewClient. ctx bounds only this call,
// as with Request: one that has already ended returns its error before
// anything is opened, recovery once begun is not interrupted, and the
// Client is not tied to ctx; Shutdown stops it.
func NewClient(ctx context.Context, cfg Config) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg, err := cfg.withDefaults()
	if err != nil {
		return nil, err
	}
	st, err := store.Open(cfg.DownloadDir, store.Options{Mode: cfg.FileMode, Failpoints: cfg.failpoints})
	if err != nil {
		return nil, err
	}
	rate, err := policy.NewOfferRateLimiter(cfg.OfferRate, maphash.MakeSeed())
	if err != nil {
		st.Close()
		return nil, err
	}
	np := cfg.Security.Net
	if np == nil {
		if np, err = policy.NewNetPolicy(policy.NetPolicyConfig{}); err != nil {
			st.Close()
			return nil, err
		}
	}
	// Claim last: a claim cannot be undone, so nothing after it may fail,
	// or the host could not retry with the same link.
	lc := libraryEnd(cfg.Link)
	if !lc.Claim() {
		st.Close()
		return nil, errors.New("xdcc: the link already belongs to a client")
	}
	c := &Client{
		cfg:     cfg,
		params:  cfg.params(),
		store:   st,
		net:     np,
		sess:    newSession(lc),
		slots:   make(chan struct{}, cfg.MaxConcurrentTransfers),
		hard:    make(chan struct{}),
		handoff: make(chan *store.Record, cfg.MaxConcurrentTransfers),
		active:  map[TransferID]*Transfer{},
		done:    map[TransferID]*Transfer{},
		bots:    map[string]*botGate{},
		budget:  newBotBudget(cfg.Retry),
	}
	c.sess.rate = rate
	c.recovery = st.Recover()
	c.recon = newReconciler(c)
	go c.sess.run()
	go c.recon.run()
	return c, nil
}

// paramsFor is the machine's parameters for one request: its resume policy
// sets the overlap.
func (c *Client) paramsFor(req PackRequest) machine.Params {
	p := c.params
	p.Overlap = req.resume.overlapOr(machine.DefaultParams().Overlap)
	return p
}

// Request starts a download. It returns at once; the transfer waits for a
// slot, the bot's gate and the link. ctx bounds only this call: the transfer
// is not tied to it, and is stopped with Cancel or Shutdown (§6,
// "Cancellation").
func (c *Client) Request(ctx context.Context, req PackRequest) (*Transfer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if req.IsZero() || req.pack.Kind == proto.PackNumber && req.pack.Value == 0 {
		return nil, &TransferError{Kind: KindPolicyRefused, op: "request"}
	}
	if err := req.ack.validate(); err != nil {
		return nil, &TransferError{Kind: KindPolicyRefused, op: "ack policy", err: err}
	}
	if len(req.fileName) > 0 {
		if _, err := policy.SafeNameFromBytes([]byte(req.fileName)); err != nil {
			return nil, &TransferError{Kind: KindPolicyRefused, op: "file name", err: err}
		}
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	c.nextID++
	if !req.hasResume {
		req.resume = c.cfg.Resume
	}
	if !req.hasAck {
		req.ack = c.cfg.Ack
	}
	t := &Transfer{c: c, id: c.nextID, req: req, mailbox: make(chan mail, mailboxCapacity),
		nudge: make(chan struct{}, 1), hub: newHub(), done: make(chan struct{}), taskDone: make(chan struct{}),
		decide: make(chan struct{}, 1)}
	t.ctx, t.stop = context.WithCancel(context.Background())
	t.sh.Handoff = c.handoff
	t.sh.Committed = t.onCommit
	t.sh.Claimed = t.onClaim
	t.status.set(Status{State: StateWaiting})
	c.active[t.id] = t
	gate := c.acquireGate(req.bot)
	c.mu.Unlock()
	go t.start(gate)
	return t, nil
}

// start waits for a slot and the bot's gate, then runs the task.
func (t *Transfer) start(g *botGate) {
	defer t.c.releaseGate(g)
	gate := g.ch
	select {
	case t.c.slots <- struct{}{}:
		t.slotHeld.Store(true)
	case <-t.ctx.Done():
		t.commit(machine.Outcome{Kind: machine.TerminalCancelled})
		close(t.taskDone)
		return
	}
	select {
	case gate <- struct{}{}:
	case <-t.ctx.Done():
		t.c.releaseSlot(t)
		t.commit(machine.Outcome{Kind: machine.TerminalCancelled})
		close(t.taskDone)
		return
	}
	defer func() { <-gate }()
	t.run()
}

// botGate runs one transfer at a time per bot. It is kept only while a
// transfer holds or waits for it, so the map does not grow with every bot
// ever requested.
type botGate struct {
	key  string
	ch   chan struct{} // capacity 1
	refs int           // transfers holding or waiting, under Client.mu
}

// acquireGate returns bot's gate, counting the caller. c.mu is held.
func (c *Client) acquireGate(bot proto.BotNick) *botGate {
	key := string(foldRFC1459(bot.Bytes()))
	g := c.bots[key]
	if g == nil {
		g = &botGate{key: key, ch: make(chan struct{}, 1)}
		c.bots[key] = g
	}
	g.refs++
	return g
}

// releaseGate uncounts a transfer that no longer holds or waits for g.
func (c *Client) releaseGate(g *botGate) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if g.refs--; g.refs == 0 {
		delete(c.bots, g.key)
	}
}

func foldRFC1459(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		out[i] = proto.CaseMappingRFC1459.Fold(c)
	}
	return out
}

func (c *Client) releaseSlot(t *Transfer) {
	if t.slotHeld.CompareAndSwap(true, false) {
		<-c.slots
	}
}

// finished moves t to the bounded finished registry (OE-12).
func (c *Client) finished(t *Transfer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.active[t.id]; !ok {
		return
	}
	delete(c.active, t.id)
	c.done[t.id] = t
	c.doneFIFO = append(c.doneFIFO, t.id)
	for len(c.doneFIFO) > c.cfg.FinishedRetention {
		delete(c.done, c.doneFIFO[0])
		c.doneFIFO = c.doneFIFO[1:]
	}
}

// Transfer looks up a transfer by ID. Finished transfers are kept up to
// FinishedRetention; a held handle stays valid after eviction.
func (c *Client) Transfer(id TransferID) (*Transfer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.active[id]; ok {
		return t, true
	}
	t, ok := c.done[id]
	return t, ok
}

// Partials lists the partial files in the download directory. A ctx that
// has ended before the scan returns its error; a scan already running is
// not interrupted.
func (c *Client) Partials(ctx context.Context) ([]PartialInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ps, err := c.store.Partials()
	if err != nil {
		return nil, err
	}
	out := make([]PartialInfo, len(ps))
	for i, p := range ps {
		out[i] = partialInfo(p)
	}
	return out, nil
}

// RecoveryReport returns the latest recovery result. The caller owns the
// returned entries.
func (c *Client) RecoveryReport() RecoveryReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	return recoveryReport(c.recovery)
}

// recoveryEntries returns a copy of the store's recovery entries.
func (c *Client) recoveryEntries() []store.RecoveryEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.recovery.Entries)
}

// ReconcileUnresolved gives each dormant reconciliation record one more
// attempt. It does not wait and is idempotent.
func (c *Client) ReconcileUnresolved() { c.recon.rearm() }

func (c *Client) sessionSend(ctx context.Context, r sessionReq) bool {
	select {
	case c.sess.reqs <- r:
		return true
	case <-ctx.Done():
		return false
	case <-c.sess.exited:
		return false
	}
}

// sendLine hands a line to the session and waits until it is queued, for
// at most LineSendTimeout (§6, "Transfer line requests").
func (c *Client) sendLine(ctx context.Context, line proto.OutboundLine, class link.LineClass, waitReady bool) error {
	r := newLineReq(line, class, waitReady)
	timer := time.NewTimer(c.cfg.LineSendTimeout)
	defer timer.Stop()
	select {
	case c.sess.reqs <- sessionReq{kind: reqLine, line: r}:
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("xdcc: line send timed out")
	case <-c.sess.exited:
		return errLinkClosed
	}
	select {
	case err := <-r.reply:
		return err
	case <-ctx.Done():
		if r.abandon() {
			return ctx.Err()
		}
		return <-r.reply // the session took it: the reply is on its way
	case <-timer.C:
		if r.abandon() {
			return errors.New("xdcc: line send timed out")
		}
		return <-r.reply
	case <-c.sess.exited:
		if r.abandon() {
			return errLinkClosed
		}
		return <-r.reply
	}
}

// sendBestEffort never waits: XDCC CANCEL and REMOVE are dropped and
// counted when the session is busy.
func (c *Client) sendBestEffort(line proto.OutboundLine) {
	r := newLineReq(line, link.ClassBestEffort, false)
	select {
	case c.sess.reqs <- sessionReq{kind: reqLine, line: r}:
	default:
		c.sess.dropped.Add(1)
	}
}

// Shutdown stops new requests, cancels every transfer whose gate is open,
// waits until the deadline, and reports what is left (§6, "Shutdown"). It
// never waits on subscribers. Later calls return ErrClientClosed.
func (c *Client) Shutdown(ctx context.Context, mode ShutdownMode) (ShutdownReport, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ShutdownReport{}, ErrClientClosed
	}
	c.closed = true
	live := make([]*Transfer, 0, len(c.active))
	for _, t := range c.active {
		live = append(live, t)
	}
	// Finished transfers whose task still runs a storage job (the last
	// checkpoint after a cancel) hold their partial's lock until it ends.
	var draining []*Transfer
	for _, t := range c.done {
		select {
		case <-t.taskDone:
		default:
			draining = append(draining, t)
		}
	}
	c.mu.Unlock()
	sort.Slice(draining, func(i, j int) bool { return draining[i].id < draining[j].id })
	sort.Slice(live, func(i, j int) bool { return live[i].id < live[j].id })

	deadline := time.Now().Add(c.cfg.ShutdownDeadline)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	for _, t := range live {
		t.cancel(false)
	}
	// One deadline for every wait: a done channel stays closed, where a
	// timer's value would be taken by the first transfer still running.
	dctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	for _, t := range append(live, draining...) {
		select {
		case <-t.taskDone:
		case <-dctx.Done():
		}
	}
	// The same deadline, and the same early end for a ctx cancelled
	// without one (R20).
	busyRecovery := c.recon.shutdown(dctx.Done())
	close(c.hard) // §6 step 5: stop waiting on storage
	if h := c.cfg.afterHard; h != nil {
		h()
	}
	c.lateDrain()
	close(c.sess.stop)
	<-c.sess.exited

	var rep ShutdownReport
	if busyRecovery != "" {
		rep.RecoveryBusy = append(rep.RecoveryBusy, PartialID(busyRecovery))
	}
	for _, t := range draining {
		if t.storageBusy() { // the task stopped waiting; the job runs on
			rep.StorageBusy = append(rep.StorageBusy, t.id)
		}
	}
	for _, t := range live {
		if _, ok := t.Outcome(); ok {
			rep.Finished++
			continue
		}
		if t.sh.Gate.Load().IsClosed() {
			// The supervisor commits Cancelled for a closed gate, whether
			// or not the task is still running: a task the deadline
			// stopped may have ended without committing.
			t.commit(machine.Outcome{Kind: machine.TerminalCancelled})
			if t.storageBusy() {
				rep.StorageBusy = append(rep.StorageBusy, t.id)
			}
			rep.Finished++
			continue
		}
		act, o := machine.AtShutdownDeadline(t.sh.Ledger.Load(), !t.storageBusy())
		if act == machine.ShutdownCommitCompleted && t.sh.Gate.Load() == machine.GateClaimed {
			if t.commit(o) {
				rep.Finished++
				continue
			}
		}
		owner := OwnerWorker
		if act == machine.ShutdownUnresolvedNextStartup || t.handedOff.Load() {
			owner = OwnerNextStartup
		}
		t.setUnresolved(owner, CauseOperationRunning)
		if u, ok := t.Unresolved(); ok {
			rep.Unresolved = append(rep.Unresolved, u)
			t.hub.finishUnresolved()
		}
	}
	// The directory descriptor closes once the last worker or record still
	// running lets go of it (R9). Partials fails from now on.
	c.store.Close()
	return rep, nil
}

// noteRecovery puts the result of a recovery pass that ran outside startup,
// a request's or a recovery job's, into the recovery report: it replaces
// the partial's entry, or is added (§7.10).
func (c *Client) noteRecovery(e store.RecoveryEntry) { c.replaceRecovery(e.Name, e, true) }

// replaceRecovery replaces name's entry in the report with e, or drops it
// when !ok: the partial was settled meanwhile.
func (c *Client) replaceRecovery(name string, e store.RecoveryEntry, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rep := &c.recovery
	replaced := false
	// A new array: callers of RecoveryReport read the old one without
	// the client's lock.
	kept := make([]store.RecoveryEntry, 0, len(rep.Entries)+1)
	for _, x := range rep.Entries {
		switch {
		case x.Name != name:
			kept = append(kept, x)
		case ok && !replaced:
			kept = append(kept, e)
			replaced = true
		}
	}
	if ok && !replaced {
		kept = append(kept, e)
	}
	rep.Entries = kept
}

// reserveWorker counts a storage worker about to begin. It refuses once the
// late drain has ended, since nothing would then close a record the worker
// hands off.
func (c *Client) reserveWorker() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.drainEnded {
		return false
	}
	c.workers++
	return true
}

// workerGone uncounts a worker that exited or never began.
func (c *Client) workerGone() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.workers--; c.workers == 0 && c.workerIdle != nil {
		close(c.workerIdle)
		c.workerIdle = nil
	}
}

// lateDrain closes records handed off after the reconciler's last drain.
// A worker still running at the deadline can hand off later, and without a
// receiver its record would keep its lock until the process exits. A worker
// hands off before it exits, so once none is left the channel holds every
// such record. The drain runs in its own goroutine while workers remain.
func (c *Client) lateDrain() {
	drain := func() {
		for {
			select {
			case rec := <-c.handoff:
				c.recon.add(rec, true) // stopping: closed at once, owner NextStartup
			default:
				return
			}
		}
	}
	c.mu.Lock()
	if c.workers == 0 {
		c.drainEnded = true
		c.mu.Unlock()
		drain()
		return
	}
	idle := make(chan struct{})
	c.workerIdle = idle
	c.mu.Unlock()
	go func() {
		for {
			select {
			case rec := <-c.handoff:
				c.recon.add(rec, true)
				continue
			case <-idle:
			}
			c.mu.Lock()
			if c.workers > 0 { // a worker began meanwhile
				idle = make(chan struct{})
				c.workerIdle = idle
				c.mu.Unlock()
				continue
			}
			c.drainEnded = true
			c.mu.Unlock()
			drain()
			return
		}
	}()
}

func (c *Client) byShared(sh *store.Shared) *Transfer {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.active {
		if &t.sh == sh {
			return t
		}
	}
	return nil
}
