// SPDX-License-Identifier: GPL-3.0-or-later

// Package database keeps the application's state in SQLite: networks,
// downloads, categories, settings and sessions. The file holds IRC passwords and
// the API key, so it is created readable by its owner only.
package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	_ "modernc.org/sqlite" // the "sqlite" driver, without cgo
)

// ErrNotFound is returned when no row has the ID.
var ErrNotFound = errors.New("not found")

// Store is the database. It is safe for concurrent use.
type Store struct{ db *sql.DB }

// migrations run in order; PRAGMA user_version counts those applied. Never
// edit one that has shipped: add another.
var migrations = []string{`
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL) STRICT;
CREATE TABLE sessions (token_hash TEXT PRIMARY KEY, expires_at INTEGER NOT NULL) STRICT;
CREATE TABLE categories (name TEXT PRIMARY KEY COLLATE NOCASE, folder TEXT NOT NULL) STRICT;
CREATE TABLE networks (
	id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE COLLATE NOCASE, data TEXT NOT NULL
) STRICT;
CREATE TABLE downloads (
	id TEXT PRIMARY KEY, ref TEXT UNIQUE, priority INTEGER NOT NULL, sort INTEGER NOT NULL,
	network_id TEXT NOT NULL, network_name TEXT NOT NULL,
	channel TEXT NOT NULL, bot TEXT NOT NULL, pack INTEGER NOT NULL, name TEXT NOT NULL, file TEXT NOT NULL,
	category TEXT NOT NULL, folder TEXT NOT NULL, status TEXT NOT NULL, reason TEXT NOT NULL, error TEXT NOT NULL,
	size INTEGER NOT NULL, received INTEGER NOT NULL, queue_position INTEGER NOT NULL,
	attempts INTEGER NOT NULL, integrity TEXT NOT NULL, path TEXT NOT NULL,
	created_at INTEGER NOT NULL, started_at INTEGER NOT NULL, finished_at INTEGER NOT NULL
) STRICT;
CREATE INDEX downloads_status ON downloads (status, sort);
CREATE TABLE download_log (
	id INTEGER PRIMARY KEY, download_id TEXT NOT NULL REFERENCES downloads (id) ON DELETE CASCADE,
	at INTEGER NOT NULL, text TEXT NOT NULL
) STRICT;
CREATE INDEX download_log_download ON download_log (download_id, id);
`}

// Open opens or creates the database at path and migrates it.
func Open(path string) (*Store, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Opaque: (&url.URL{Path: path}).EscapedPath(), RawQuery: url.Values{"_pragma": {
		"busy_timeout(5000)", "journal_mode(WAL)", "synchronous(FULL)", "foreign_keys(1)",
	}}.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer, and no SQLITE_BUSY between our own calls
	s := &Store{db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Ping reports whether the database answers.
func (s *Store) Ping(ctx context.Context) error {
	var n int
	return s.db.QueryRowContext(ctx, "SELECT 1").Scan(&n)
}

func (s *Store) migrate() error {
	var v int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v > len(migrations) {
		return fmt.Errorf("the database is from a newer version of Packwright (schema %d, this version knows %d)", v, len(migrations))
	}
	for ; v < len(migrations); v++ {
		err := s.tx(func(tx *sql.Tx) error {
			if _, err := tx.Exec(migrations[v]); err != nil {
				return err
			}
			_, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", v+1))
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %d: %w", v+1, err)
		}
	}
	return nil
}

func (s *Store) tx(f func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// NewID returns a random ID.
func NewID() string { return strings.ToLower(rand.Text()[:20]) }

func affected(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- settings

// Settings are the user's choices. Defaults gives the initial ones.
type Settings struct {
	MaxActive        int    `json:"max_active"`         // downloads at once, not counting those in a bot's queue
	MaxPerNetwork    int    `json:"max_per_network"`    // 0 is no limit of its own
	SpeedLimit       int64  `json:"speed_limit"`        // bytes a second for everything; 0 is none
	MaxAttempts      int    `json:"max_attempts"`       // automatic retries of one download
	IdleMinutes      int    `json:"idle_minutes"`       // before an on-demand network is left
	QueueWaitHours   int    `json:"queue_wait_hours"`   // in a bot's queue before giving up
	AllowPrivate     bool   `json:"allow_private"`      // accept bots on private addresses
	PassiveEnabled   bool   `json:"passive_enabled"`    // accept passive DCC
	PassiveAddress   string `json:"passive_address"`    // the public address that bots connect to
	PassiveFirstPort int    `json:"passive_first_port"` // first published port
	PassiveLastPort  int    `json:"passive_last_port"`  // last published port
}

// Defaults are the settings of a new install.
func Defaults() Settings {
	return Settings{MaxActive: 3, MaxAttempts: 5, IdleMinutes: 10, QueueWaitHours: 6,
		PassiveFirstPort: 49152, PassiveLastPort: 49160}
}

// Settings returns the saved settings over the defaults.
func (s *Store) Settings() (Settings, error) {
	v := Defaults()
	raw, err := s.Value("settings")
	if err != nil || raw == "" {
		return v, err
	}
	return v, json.Unmarshal([]byte(raw), &v)
}

// SaveSettings replaces the settings.
func (s *Store) SaveSettings(v Settings) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.SetValue("settings", string(b))
}

// Value returns a stored value, "" if there is none.
func (s *Store) Value(key string) (string, error) {
	var v string
	err := s.db.QueryRow("SELECT value FROM settings WHERE key = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetValue stores a value.
func (s *Store) SetValue(key, value string) error {
	_, err := s.db.Exec("INSERT INTO settings VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value", key, value)
	return err
}

// SetValueOnce stores a value if the key has none, and reports whether it did.
func (s *Store) SetValueOnce(key, value string) (bool, error) {
	err := affected(s.db.Exec("INSERT INTO settings VALUES (?, ?) ON CONFLICT (key) DO NOTHING", key, value))
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// DeleteValue removes a stored value, if there is one.
func (s *Store) DeleteValue(key string) error {
	_, err := s.db.Exec("DELETE FROM settings WHERE key = ?", key)
	return err
}

// AddSession stores a login, and drops expired ones.
func (s *Store) AddSession(hash string, expires time.Time) error {
	return s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM sessions WHERE expires_at < ?", time.Now().Unix()); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT INTO sessions VALUES (?, ?)", hash, expires.Unix())
		return err
	})
}

// HasSession reports whether the login is known and current.
func (s *Store) HasSession(hash string) (bool, error) {
	var n int
	err := s.db.QueryRow("SELECT count(*) FROM sessions WHERE token_hash = ? AND expires_at >= ?", hash, time.Now().Unix()).Scan(&n)
	return n > 0, err
}

// DeleteSessions ends one login, or every one when hash is "".
func (s *Store) DeleteSessions(hash string) error {
	_, err := s.db.Exec("DELETE FROM sessions WHERE ? IN ('', token_hash)", hash)
	return err
}

// --- categories

// Category groups downloads and says where finished ones go.
type Category struct {
	Name   string `json:"name"`
	Folder string `json:"folder"` // below the folder for completed downloads
}

// Categories lists the categories by name.
func (s *Store) Categories() ([]Category, error) {
	return list(s.db, func(r *sql.Rows) (c Category, err error) { return c, r.Scan(&c.Name, &c.Folder) },
		"SELECT name, folder FROM categories ORDER BY name")
}

// SaveCategory adds a category or changes its folder.
func (s *Store) SaveCategory(c Category) error {
	_, err := s.db.Exec("INSERT INTO categories VALUES (?, ?) ON CONFLICT DO UPDATE SET folder = excluded.folder", c.Name, c.Folder)
	return err
}

// DeleteCategory removes a category. Downloads keep its name.
func (s *Store) DeleteCategory(name string) error {
	return affected(s.db.Exec("DELETE FROM categories WHERE name = ?", name))
}

// --- networks

// Network is an IRC network and how to use it.
type Network struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Host     string    `json:"host"`
	Port     int       `json:"port"`
	TLS      bool      `json:"tls"`
	Nick     string    `json:"nick"`
	AltNicks []string  `json:"alt_nicks"`
	RealName string    `json:"real_name"`
	Channels []Channel `json:"channels"`
	// SASLUser turns on SASL: PLAIN over TLS.
	SASLUser       string `json:"sasl_user"`
	SASLPassword   string `json:"sasl_password"`
	ServerPassword string `json:"server_password"`
	Enabled        bool   `json:"enabled"`
	// AlwaysOn stays connected. Otherwise the network is joined when a
	// download needs it, and left when idle.
	AlwaysOn bool `json:"always_on"`
}

// Channel is a channel to join, with its key if it has one.
type Channel struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// Networks lists the networks by name.
func (s *Store) Networks() ([]Network, error) {
	return list(s.db, func(r *sql.Rows) (n Network, err error) {
		var raw string
		if err = r.Scan(&raw); err == nil {
			err = json.Unmarshal([]byte(raw), &n)
		}
		return n, err
	}, "SELECT data FROM networks ORDER BY name")
}

// SaveNetwork adds or replaces a network.
func (s *Store) SaveNetwork(n Network) error {
	b, err := json.Marshal(n)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO networks VALUES (?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET name = excluded.name, data = excluded.data`, n.ID, n.Name, string(b))
	return err
}

// DeleteNetwork removes a network.
func (s *Store) DeleteNetwork(id string) error {
	return affected(s.db.Exec("DELETE FROM networks WHERE id = ?", id))
}

// --- downloads

// Status is what a download is doing.
type Status string

// The statuses. Finished ones and Paused stay until someone acts.
const (
	Queued         Status = "queued"          // in our queue, waiting for its turn
	WaitingNetwork Status = "waiting_network" // for the IRC connection
	WaitingChannel Status = "waiting_channel" // for a channel it needs
	Requesting     Status = "requesting"      // sending the request
	AwaitingOffer  Status = "awaiting_offer"  // the bot hasn't answered yet
	BotQueued      Status = "bot_queued"      // in the bot's queue
	Negotiating    Status = "negotiating"     // checking the offer, or resuming
	Connecting     Status = "connecting"      // opening the DCC connection
	Downloading    Status = "downloading"     // receiving
	Finalizing     Status = "finalizing"      // checking the file and moving it into place
	Retrying       Status = "retrying"        // an attempt failed; another follows by itself
	Paused         Status = "paused"
	Completed      Status = "completed"
	Failed         Status = "failed"
	Cancelled      Status = "cancelled"
)

// Statuses are all of them, for validation.
var Statuses = []Status{Queued, WaitingNetwork, WaitingChannel, Requesting, AwaitingOffer, BotQueued, Negotiating,
	Connecting, Downloading, Finalizing, Retrying, Paused, Completed, Failed, Cancelled}

// Finished reports whether nothing more happens by itself or on resume.
func (s Status) Finished() bool { return s == Completed || s == Failed || s == Cancelled }

// Download is one requested pack.
type Download struct {
	ID            string `json:"id"`
	Ref           string `json:"ref,omitempty"` // the API client's own ID for it
	Priority      int    `json:"priority"`      // 1 high, 0 normal, -1 low
	Sort          int64  `json:"position"`      // among those of the same priority, lowest first
	NetworkID     string `json:"network_id"`
	Network       string `json:"network"`
	Channel       string `json:"channel"`
	Bot           string `json:"bot"`
	Pack          uint32 `json:"pack"`
	Name          string `json:"name"` // the file's name, or what the client called it until the bot says
	File          string `json:"-"`    // the offered name, sanitised; "" until an offer is accepted
	Category      string `json:"category"`
	Folder        string `json:"folder"` // below the folder for completed downloads
	Status        Status `json:"status"`
	Attention     bool   `json:"needs_attention"` // it waits for the user, not for time
	Reason        string `json:"reason"`          // for people
	Error         string `json:"error"`           // for programs; set when failed
	Size          int64  `json:"size"`
	Received      int64  `json:"received"`
	QueuePosition int    `json:"bot_queue_position"` // in the bot's queue, 0 if unknown
	Attempts      int    `json:"attempts"`
	Integrity     string `json:"integrity"` // how the finished file was checked
	Path          string `json:"path"`      // relative to the folder for completed downloads; "" until completed
	CreatedAt     int64  `json:"created_at"`
	StartedAt     int64  `json:"started_at"`
	FinishedAt    int64  `json:"finished_at"`
}

const downloadColumns = `id, coalesce(ref, ''), priority, sort, network_id, network_name, channel, bot, pack, name, file, category, folder,
	status, reason, error, size, received, queue_position, attempts, integrity, path, created_at, started_at, finished_at`

func scanDownload(r *sql.Rows) (d Download, err error) {
	return d, r.Scan(&d.ID, &d.Ref, &d.Priority, &d.Sort, &d.NetworkID, &d.Network, &d.Channel, &d.Bot, &d.Pack, &d.Name, &d.File, &d.Category, &d.Folder,
		&d.Status, &d.Reason, &d.Error, &d.Size, &d.Received, &d.QueuePosition, &d.Attempts, &d.Integrity, &d.Path,
		&d.CreatedAt, &d.StartedAt, &d.FinishedAt)
}

// Filter narrows Downloads. Zero fields don't.
type Filter struct {
	IDs      []string
	Statuses []Status
	Category string
	Search   string // words in the name or the bot's nick
	Offset   int
	Limit    int
}

// Downloads lists unfinished and paused downloads in queue order, then the
// rest, newest first.
func (s *Store) Downloads(f Filter) ([]Download, error) {
	q, args := "SELECT "+downloadColumns+" FROM downloads WHERE 1", []any{}
	in := func(column string, n int) { q += " AND " + column + " IN (?" + strings.Repeat(", ?", n-1) + ")" }
	if len(f.IDs) > 0 {
		in("id", len(f.IDs))
		for _, v := range f.IDs {
			args = append(args, v)
		}
	}
	if len(f.Statuses) > 0 {
		in("status", len(f.Statuses))
		for _, v := range f.Statuses {
			args = append(args, string(v))
		}
	}
	if f.Category != "" {
		q += " AND category = ? COLLATE NOCASE"
		args = append(args, f.Category)
	}
	for _, w := range strings.Fields(f.Search) {
		q += " AND (instr(lower(name), ?) OR instr(lower(bot), ?))"
		args = append(args, strings.ToLower(w), strings.ToLower(w))
	}
	q += ` ORDER BY status IN ('completed', 'failed', 'cancelled'),
		CASE WHEN status IN ('completed', 'failed', 'cancelled') THEN -finished_at ELSE -priority END, sort`
	if f.Limit > 0 {
		q += " LIMIT ? OFFSET ?"
		args = append(args, f.Limit, f.Offset)
	}
	return list(s.db, scanDownload, q, args...)
}

// Download returns one download.
func (s *Store) Download(id string) (Download, error) {
	return s.one("id = ?", id)
}

func (s *Store) one(where string, args ...any) (Download, error) {
	l, err := list(s.db, scanDownload, "SELECT "+downloadColumns+" FROM downloads WHERE "+where+" LIMIT 1", args...)
	if err != nil {
		return Download{}, err
	}
	if len(l) == 0 {
		return Download{}, ErrNotFound
	}
	return l[0], nil
}

// AddDownload adds d at the end of the queue. If ref is already used, or the
// same pack is already on its way, it returns that download and false.
func (s *Store) AddDownload(d *Download) (added bool, err error) {
	if d.Ref != "" {
		if old, err := s.one("ref = ?", d.Ref); !errors.Is(err, ErrNotFound) {
			if err == nil {
				*d = old
			}
			return false, err
		}
	}
	old, err := s.one("network_id = ? AND bot = ? COLLATE NOCASE AND pack = ? AND status NOT IN ('completed', 'failed', 'cancelled')", d.NetworkID, d.Bot, d.Pack)
	if !errors.Is(err, ErrNotFound) {
		if err == nil {
			*d = old
		}
		return false, err
	}
	if err := s.db.QueryRow("SELECT coalesce(max(sort), 0) + 1 FROM downloads").Scan(&d.Sort); err != nil {
		return false, err
	}
	d.ID, d.CreatedAt = NewID(), time.Now().Unix()
	_, err = s.db.Exec("INSERT INTO downloads VALUES (?, nullif(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		d.ID, d.Ref, d.Priority, d.Sort, d.NetworkID, d.Network, d.Channel, d.Bot, d.Pack, d.Name, d.File, d.Category, d.Folder, d.Status, d.Reason, d.Error,
		d.Size, d.Received, d.QueuePosition, d.Attempts, d.Integrity, d.Path, d.CreatedAt, d.StartedAt, d.FinishedAt)
	return err == nil, err
}

// SaveDownload writes what can change about d.
func (s *Store) SaveDownload(d Download) error {
	return affected(s.db.Exec(`UPDATE downloads SET priority = ?, sort = ?, name = ?, file = ?, status = ?, reason = ?, error = ?, size = ?,
		received = ?, queue_position = ?, attempts = ?, integrity = ?, path = ?, started_at = ?, finished_at = ? WHERE id = ?`,
		d.Priority, d.Sort, d.Name, d.File, d.Status, d.Reason, d.Error, d.Size, d.Received, d.QueuePosition, d.Attempts, d.Integrity,
		d.Path, d.StartedAt, d.FinishedAt, d.ID))
}

// Totals are the history's figures.
type Totals struct {
	Completed      int64 `json:"completed"`
	CompletedBytes int64 `json:"completed_bytes"`
	Failed         int64 `json:"failed"`
}

// Totals adds up the finished downloads still listed.
func (s *Store) Totals() (t Totals, err error) {
	return t, s.db.QueryRow(`SELECT coalesce(sum(status = 'completed'), 0), coalesce(sum(CASE WHEN status = 'completed' THEN size END), 0),
		coalesce(sum(status = 'failed'), 0) FROM downloads`).Scan(&t.Completed, &t.CompletedBytes, &t.Failed)
}

// DeleteDownload removes a download and its log.
func (s *Store) DeleteDownload(id string) error {
	return affected(s.db.Exec("DELETE FROM downloads WHERE id = ?", id))
}

// LogEntry is a line of a download's log.
type LogEntry struct {
	At   int64  `json:"at"`
	Text string `json:"text"`
}

const keepLog = 200 // lines per download

// AddLog adds a line to a download's log and drops the oldest over the limit.
func (s *Store) AddLog(id, text string) error {
	return s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO download_log (download_id, at, text) VALUES (?, ?, ?)", id, time.Now().Unix(), text); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM download_log WHERE download_id = ?1 AND id <=
			(SELECT id FROM download_log WHERE download_id = ?1 ORDER BY id DESC LIMIT 1 OFFSET ?2)`, id, keepLog)
		return err
	})
}

// Log returns a download's log, oldest first.
func (s *Store) Log(id string) ([]LogEntry, error) {
	return list(s.db, func(r *sql.Rows) (e LogEntry, err error) { return e, r.Scan(&e.At, &e.Text) },
		"SELECT at, text FROM download_log WHERE download_id = ? ORDER BY id", id)
}

func list[T any](db *sql.DB, scan func(*sql.Rows) (T, error), query string, args ...any) ([]T, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
