// SPDX-License-Identifier: GPL-3.0-or-later

// Package api serves the versioned HTTP API and the web UI. docs/API.md and
// api/openapi.yaml describe it; the handlers only parse and render.
package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	apidoc "github.com/KRDucky/xdcc-core/api"
	"github.com/KRDucky/xdcc-core/internal/database"
	"github.com/KRDucky/xdcc-core/internal/downloads"
)

const (
	cookieName   = "packwright_session"
	sessionLife  = 30 * 24 * time.Hour
	maxBody      = 1 << 20
	maxFailures  = 10 // sign-in attempts per address
	failureReset = 5 * time.Minute

	keyUser     = "user"
	keyPassword = "password"
	keyAPI      = "api_key"
)

// Server is the HTTP side of the app.
type Server struct {
	db      *database.Store
	m       *downloads.Manager
	log     *slog.Logger
	version string
	proxies []netip.Prefix // whose X-Forwarded-For counts
	code    string         // what creating the account takes, from the log
	started time.Time
	done    chan struct{} // closed on shutdown, which ends event streams

	mu       sync.Mutex
	failures map[netip.Addr]failures
}

type failures struct {
	n     int
	since time.Time
}

// New returns a server. It makes an API key if there is none yet, and logs a
// new setup code while there is no account. proxies are the reverse proxies
// whose word on the client's address is taken.
func New(db *database.Store, m *downloads.Manager, log *slog.Logger, version string, proxies []netip.Prefix) (*Server, error) {
	if _, err := db.SetValueOnce(keyAPI, rand.Text()); err != nil {
		return nil, err
	}
	pw, err := db.Value(keyPassword)
	if err != nil {
		return nil, err
	}
	code := rand.Text()[:8]
	if pw == "" {
		// Without it nobody gets in, so no log level may hide it.
		level := slog.LevelWarn
		if !log.Enabled(context.Background(), level) {
			level = slog.LevelError
		}
		log.Log(context.Background(), level, "no account yet: open the app and create it with this setup code", "code", code)
	}
	return &Server{code: code, db: db, m: m, log: log, version: version, proxies: proxies, started: time.Now(), done: make(chan struct{}), failures: map[netip.Addr]failures{}}, nil
}

// Close ends the event streams, which would otherwise hold up a shutdown.
func (s *Server) Close() { close(s.done) }

// access is who may call a route.
type access uint8

const (
	anyone access = iota
	user          // signed in, or with the API key
	person        // signed in: the key can't change the sign-in or itself
)

type route struct {
	pattern string
	access  access
	handle  func(http.ResponseWriter, *http.Request) error
}

func (s *Server) routes() []route {
	return []route{
		{"GET /health", anyone, s.health},
		{"GET /ready", anyone, s.ready},
		{"GET /openapi.yaml", anyone, func(w http.ResponseWriter, _ *http.Request) error {
			w.Header().Set("Content-Type", "application/yaml")
			_, err := w.Write(apidoc.OpenAPI)
			return err
		}},
		{"GET /auth", anyone, s.authState},
		{"POST /auth/setup", anyone, s.setup},
		{"POST /auth/login", anyone, s.login},
		{"POST /auth/logout", person, s.logout},
		{"POST /auth/password", person, s.changePassword},
		{"GET /auth/key", person, s.getKey},
		{"POST /auth/key", person, s.newKey},
		{"GET /system", user, s.system},
		{"GET /events", user, s.events},
		{"GET /downloads", user, s.listDownloads},
		{"POST /downloads", user, s.addDownload},
		{"POST /downloads/parse", user, s.parseCommands},
		{"POST /downloads/order", user, s.orderDownloads},
		{"GET /downloads/{id}", user, s.getDownload},
		{"PATCH /downloads/{id}", user, s.patchDownload},
		{"DELETE /downloads/{id}", user, s.deleteDownload},
		{"POST /downloads/{id}/pause", user, s.act((*downloads.Manager).Pause)},
		{"POST /downloads/{id}/resume", user, s.act((*downloads.Manager).Resume)},
		{"POST /downloads/{id}/cancel", user, s.act((*downloads.Manager).Cancel)},
		{"GET /categories", user, s.listCategories},
		{"PUT /categories/{name}", user, s.saveCategory},
		{"DELETE /categories/{name}", user, s.deleteCategory},
		{"GET /networks", user, s.listNetworks},
		{"POST /networks", user, s.saveNetwork},
		{"PUT /networks/{id}", user, s.saveNetwork},
		{"DELETE /networks/{id}", user, func(w http.ResponseWriter, r *http.Request) error {
			return none(w, s.m.DeleteNetwork(r.PathValue("id")))
		}},
		{"POST /networks/{id}/connect", user, s.act((*downloads.Manager).Connect)},
		{"POST /networks/{id}/disconnect", user, s.act((*downloads.Manager).Disconnect)},
		{"GET /settings", user, func(w http.ResponseWriter, _ *http.Request) error { return reply(w, 200, s.m.Settings()) }},
		{"PUT /settings", user, s.saveSettings},
	}
}

// Handler returns the API under /api/v1 and ui for everything else.
func (s *Server) Handler(ui http.Handler) http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.routes() {
		method, path, _ := strings.Cut(rt.pattern, " ")
		mux.Handle(method+" /api/v1"+path, s.wrap(rt))
	}
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		s.fail(w, problem{404, "not_found", "There is no such endpoint"})
	})
	mux.Handle("/", ui)
	// Browsers say where a request comes from: another site's can't change
	// anything here, whatever cookies it carries.
	cross := http.NewCrossOriginProtection()
	cross.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.fail(w, problem{403, "cross_origin", "The request comes from another site"})
	}))
	return cross.Handler(mux)
}

func (s *Server) wrap(rt route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		if rt.access != anyone {
			ok, err := s.allowed(r, rt.access)
			if err != nil {
				s.fail(w, err)
				return
			}
			if !ok {
				s.fail(w, problem{401, "unauthorized", "Sign in, or send the API key in the X-Api-Key header"})
				return
			}
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		if err := rt.handle(w, r); err != nil {
			s.fail(w, err)
		}
	})
}

// --- answers

// problem is an error with its own status and code.
type problem struct {
	status  int
	code    string
	message string
}

func (p problem) Error() string { return p.message }

func invalid(format string, a ...any) error {
	return problem{400, "invalid", fmt.Sprintf(format, a...)}
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	var p problem
	switch {
	case errors.As(err, &p):
	case errors.Is(err, downloads.ErrNotFound):
		p = problem{404, "not_found", "Not found"}
	case errors.Is(err, downloads.ErrInvalid):
		p = problem{400, "invalid", sentence(err, downloads.ErrInvalid)}
	case errors.Is(err, downloads.ErrConflict):
		p = problem{409, "conflict", sentence(err, downloads.ErrConflict)}
	default:
		s.log.Error("request failed", "error", err)
		p = problem{500, "internal", "Something went wrong; the log has the details"}
	}
	reply(w, p.status, map[string]any{"error": map[string]string{"code": p.code, "message": p.message}})
}

// sentence drops the prefix that marks the kind of error.
func sentence(err, kind error) string {
	t := strings.TrimPrefix(err.Error(), kind.Error()+": ")
	if t == "" {
		return t
	}
	return strings.ToUpper(t[:1]) + t[1:]
}

func reply(w http.ResponseWriter, status int, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(append(b, '\n')) // the client may be gone; nothing to do then
	return nil
}

func none(w http.ResponseWriter, err error) error {
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

// read decodes a JSON body and refuses fields it doesn't know.
func read(r *http.Request, v any) error {
	if t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); t != "application/json" {
		return problem{415, "invalid", "Send JSON, with Content-Type: application/json"}
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			return problem{413, "too_large", "The request is too large"}
		}
		return invalid("The JSON can't be read: %v", err)
	}
	if _, err := d.Token(); err != io.EOF {
		return invalid("The body has more than one JSON value")
	}
	return nil
}

// --- signing in

func hash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func (s *Server) allowed(r *http.Request, a access) (bool, error) {
	if c, err := r.Cookie(cookieName); err == nil {
		if ok, err := s.db.HasSession(hash(c.Value)); ok || err != nil {
			return ok, err
		}
	}
	if a == person {
		return false, nil
	}
	key := r.Header.Get("X-Api-Key")
	if b, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && key == "" {
		key = b
	}
	if key == "" {
		return false, nil
	}
	want, err := s.db.Value(keyAPI)
	return err == nil && subtle.ConstantTimeCompare([]byte(hash(key)), []byte(hash(want))) == 1, err
}

func (s *Server) authState(w http.ResponseWriter, r *http.Request) error {
	pw, err := s.db.Value(keyPassword)
	if err != nil {
		return err
	}
	in, err := s.allowed(r, person)
	if err != nil {
		return err
	}
	return reply(w, 200, map[string]bool{"setup_needed": pw == "", "signed_in": in})
}

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func hashPassword(p string) (string, error) {
	if len([]rune(p)) < 8 || len(p) > 72 {
		return "", invalid("The password needs at least 8 characters, and at most 72 bytes")
	}
	b, err := bcrypt.GenerateFromPassword([]byte(p), bcrypt.DefaultCost)
	return string(b), err
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) error {
	if !s.nearby(r) {
		return problem{403, "forbidden", "The account can only be created from the local network. Open the app there directly, or name your reverse proxy in PACKWRIGHT_TRUSTED_PROXIES and have it send X-Forwarded-For"}
	}
	var c struct {
		credentials
		Code string `json:"code"`
	}
	if err := read(r, &c); err != nil {
		return err
	}
	if err := s.attempt(r); err != nil {
		return err
	}
	addr, _ := s.address(r)
	if subtle.ConstantTimeCompare([]byte(strings.ToUpper(strings.TrimSpace(c.Code))), []byte(s.code)) != 1 {
		s.log.Warn("account setup refused: wrong code", "address", addr)
		return problem{403, "forbidden", "The setup code is wrong. The app's log has it, and a new one after each start"}
	}
	s.forgive(addr)
	c.Username = strings.TrimSpace(c.Username)
	if c.Username == "" || len(c.Username) > 60 {
		return invalid("Choose a user name")
	}
	h, err := hashPassword(c.Password)
	if err != nil {
		return err
	}
	// The password is what ends the setup, so only one caller can win.
	first, err := s.db.SetValueOnce(keyPassword, h)
	if err != nil {
		return err
	}
	if !first {
		return problem{409, "conflict", "The account already exists; sign in"}
	}
	if err := s.db.SetValue(keyUser, c.Username); err != nil {
		return err
	}
	// After a password reset, browsers of the old account are out.
	if err := s.db.DeleteSessions(""); err != nil {
		return err
	}
	return s.signIn(w, r)
}

// ParseProxies reads a list of addresses and networks (CIDR), separated by
// commas or spaces.
func ParseProxies(list string) (l []netip.Prefix, err error) {
	for _, v := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' }) {
		p, err := netip.ParsePrefix(v)
		if a, errA := netip.ParseAddr(v); errA == nil && a.Zone() == "" {
			p, err = netip.PrefixFrom(a, a.BitLen()), nil
		}
		if err != nil {
			return nil, fmt.Errorf("%q isn't an address or a network such as 172.18.0.0/16", v)
		}
		l = append(l, p)
	}
	return l, nil
}

func (s *Server) trusted(a netip.Addr) bool {
	return slices.ContainsFunc(s.proxies, func(p netip.Prefix) bool { return p.Contains(a) })
}

// address is the client's: the peer's, or what trusted proxies say. Each proxy
// appends the address it saw, so the last one that isn't a trusted proxy is the
// client; what stands before it is the client's own claim. known is false when a
// trusted proxy doesn't say who it speaks for, and a is then the proxy's.
func (s *Server) address(r *http.Request) (a netip.Addr, known bool) {
	peer, _ := netip.ParseAddrPort(r.RemoteAddr)
	a = peer.Addr().Unmap().WithZone("")
	known = !s.trusted(a)
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for _, hop := range slices.Backward(hops) {
		if !s.trusted(a) {
			break
		}
		next, err := netip.ParseAddr(strings.TrimSpace(hop))
		if err != nil {
			return a, false
		}
		a, known = next.Unmap().WithZone(""), true
	}
	return a, known
}

var tailscale = netip.MustParsePrefix("100.64.0.0/10")

// nearby tells whether a request comes from this machine, the local network or
// Tailscale. Through a proxy that isn't trusted there is no telling.
func (s *Server) nearby(r *http.Request) bool {
	peer, _ := netip.ParseAddrPort(r.RemoteAddr)
	if !s.trusted(peer.Addr().Unmap().WithZone("")) && (r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "") {
		return false
	}
	a, known := s.address(r)
	return known && (a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || tailscale.Contains(a))
}

// attempt books a sign-in attempt, and refuses too many.
func (s *Server) attempt(r *http.Request) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for a, f := range s.failures {
		if now.Sub(f.since) > failureReset {
			delete(s.failures, a)
		}
	}
	a, _ := s.address(r)
	f := s.failures[a]
	if f.n >= maxFailures {
		return problem{429, "rate_limited", "Too many attempts. Wait five minutes"}
	}
	if f.n == 0 {
		f.since = now
	}
	f.n++
	s.failures[a] = f
	return nil
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	var c credentials
	if err := read(r, &c); err != nil {
		return err
	}
	if err := s.attempt(r); err != nil {
		return err
	}
	name, err := s.db.Value(keyUser)
	if err != nil {
		return err
	}
	pw, err := s.db.Value(keyPassword)
	if err != nil {
		return err
	}
	good := bcrypt.CompareHashAndPassword([]byte(pw), []byte(c.Password)) == nil
	if !good || !strings.EqualFold(strings.TrimSpace(c.Username), name) {
		addr, _ := s.address(r)
		s.log.Warn("sign-in refused", "address", addr)
		return problem{401, "unauthorized", "The user name or password is wrong"}
	}
	return s.signIn(w, r)
}

// forgive clears an address's attempts after a right one.
func (s *Server) forgive(a netip.Addr) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failures, a)
}

// signIn starts a session for whoever has just proved to know the password.
func (s *Server) signIn(w http.ResponseWriter, r *http.Request) error {
	addr, _ := s.address(r)
	s.forgive(addr)
	token := rand.Text()
	if err := s.db.AddSession(hash(token), time.Now().Add(sessionLife)); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		MaxAge: int(sessionLife.Seconds()), Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"})
	return none(w, nil)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(cookieName); err == nil {
		if err := s.db.DeleteSessions(hash(c.Value)); err != nil {
			return err
		}
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	return none(w, nil)
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) error {
	var v struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := read(r, &v); err != nil {
		return err
	}
	if err := s.attempt(r); err != nil {
		return err
	}
	pw, err := s.db.Value(keyPassword)
	if err != nil {
		return err
	}
	if bcrypt.CompareHashAndPassword([]byte(pw), []byte(v.Current)) != nil {
		return invalid("The current password is wrong")
	}
	h, err := hashPassword(v.New)
	if err != nil {
		return err
	}
	if err := s.db.SetValue(keyPassword, h); err != nil {
		return err
	}
	if err := s.db.DeleteSessions(""); err != nil { // every other browser signs in again
		return err
	}
	return s.signIn(w, r)
}

func (s *Server) getKey(w http.ResponseWriter, _ *http.Request) error {
	k, err := s.db.Value(keyAPI)
	if err != nil {
		return err
	}
	return reply(w, 200, map[string]string{"api_key": k})
}

func (s *Server) newKey(w http.ResponseWriter, r *http.Request) error {
	if err := s.db.SetValue(keyAPI, rand.Text()); err != nil {
		return err
	}
	return s.getKey(w, r)
}
