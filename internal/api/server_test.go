// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	apidoc "github.com/KRDucky/xdcc-core/api"
	"github.com/KRDucky/xdcc-core/internal/database"
	"github.com/KRDucky/xdcc-core/internal/downloads"
	"github.com/KRDucky/xdcc-core/internal/webui"
)

type client struct {
	t   *testing.T
	url string
	c   *http.Client
	key string
	hdr map[string]string
}

func setup(t *testing.T) (*Server, *client) {
	t.Helper()
	dir := t.TempDir()
	db, err := database.Open(filepath.Join(dir, "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := downloads.New(db, downloads.Config{IncompleteDir: filepath.Join(dir, "i"), CompleteDir: filepath.Join(dir, "c")})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(db, m, slog.New(slog.DiscardHandler), "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	srv := httptest.NewServer(s.Handler(webui.Handler()))
	t.Cleanup(func() { s.Close(); srv.Close(); cancel(); <-done; db.Close() })
	jar, _ := cookiejar.New(nil)
	return s, &client{t: t, url: srv.URL, c: &http.Client{Jar: jar}}
}

func (c *client) do(method, path string, body any, want int) map[string]any {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	q, _ := http.NewRequest(method, c.url+"/api/v1"+path, r)
	if body != nil {
		q.Header.Set("Content-Type", "application/json")
	}
	if c.key != "" {
		q.Header.Set("X-Api-Key", c.key)
	}
	for k, v := range c.hdr {
		q.Header.Set(k, v)
	}
	res, err := c.c.Do(q)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != want {
		c.t.Fatalf("%s %s: %s %s, want %d", method, path, res.Status, b, want)
	}
	v := map[string]any{}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &v); err != nil {
			c.t.Fatalf("%s %s: %v in %s", method, path, err, b)
		}
	}
	return v
}

type obj = map[string]any

func TestAccess(t *testing.T) {
	s, c := setup(t)
	// Every route that needs a sign-in refuses without one.
	for _, rt := range s.routes() {
		if rt.access != anyone {
			method, path, _ := strings.Cut(rt.pattern, " ")
			c.do(method, strings.NewReplacer("{id}", "x", "{name}", "x").Replace(path), nil, 401)
		}
	}
	good := obj{"username": "ian", "password": "correct horse", "code": s.code}
	c.do("POST", "/auth/setup", obj{"username": "ian", "password": "short", "code": s.code}, 400)
	c.do("POST", "/auth/setup", good, 204)
	c.do("POST", "/auth/setup", good, 409)
	c.do("GET", "/system", nil, 200)
	key := c.do("GET", "/auth/key", nil, 200)["api_key"].(string)

	jar, _ := cookiejar.New(nil)
	api := &client{t: t, url: c.url, c: &http.Client{Jar: jar}, key: key}
	api.do("GET", "/system", nil, 200)
	api.do("GET", "/auth/key", nil, 401) // the key can't change or show itself
	api.do("POST", "/auth/password", obj{"current": "correct horse", "new": "another password"}, 401)
	api.key = key + "x"
	api.do("GET", "/system", nil, 401)
	c.do("POST", "/auth/key", nil, 200)
	api.key = key
	api.do("GET", "/system", nil, 401)
	api.key = ""

	c.hdr = obj2("Sec-Fetch-Site", "cross-site")
	c.do("POST", "/auth/key", nil, 403)
	c.hdr = nil
	c.do("POST", "/auth/password", obj{"current": "correct horse", "new": "another password"}, 204)
	c.do("GET", "/system", nil, 200)
	c.do("POST", "/auth/logout", nil, 204)
	c.do("GET", "/system", nil, 401)
	for range maxFailures {
		api.do("POST", "/auth/login", obj{"username": "ian", "password": "correct horse"}, 401)
	}
	api.do("POST", "/auth/login", obj{"username": "ian", "password": "another password"}, 429)
}

// A password reset, as docs/DEPLOYMENT.md has it, ends the old sign-ins.
func TestReset(t *testing.T) {
	s, old := signedIn(t)
	if err := s.db.DeleteValue(keyPassword); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	c := &client{t: t, url: old.url, c: &http.Client{Jar: jar}}
	c.do("POST", "/auth/setup", obj{"username": "new", "password": "correct horse", "code": s.code}, 204)
	c.do("GET", "/system", nil, 200)
	old.do("GET", "/system", nil, 401)
}

func TestClientAddress(t *testing.T) {
	proxies, err := ParseProxies("172.18.0.0/16, 10.0.0.2")
	if err != nil || len(proxies) != 2 {
		t.Fatal(proxies, err)
	}
	if _, err := ParseProxies("proxy"); err == nil {
		t.Error("a name is taken for an address")
	}
	s := &Server{proxies: proxies}
	for _, c := range []struct {
		peer, forwarded, want string
		nearby                bool
	}{
		{"192.168.1.5", "", "192.168.1.5", true},
		{"127.0.0.1", "", "127.0.0.1", true},
		{"::ffff:192.168.1.5", "", "192.168.1.5", true},
		{"fd00::5", "", "fd00::5", true},
		{"100.100.1.1", "", "100.100.1.1", true},
		{"203.0.113.9", "", "203.0.113.9", false},
		{"203.0.113.9", "192.168.1.5", "203.0.113.9", false}, // its own claim
		{"192.168.1.9", "203.0.113.9", "192.168.1.9", false}, // a proxy we don't know
		{"172.18.0.3", "203.0.113.9", "203.0.113.9", false},
		{"172.18.0.3", "192.168.1.5", "192.168.1.5", true},
		{"172.18.0.3", "192.168.1.5, 203.0.113.9, 10.0.0.2", "203.0.113.9", false},
		{"172.18.0.3", "172.18.0.1", "172.18.0.1", true}, // a client among the proxies
		{"172.18.0.3", "", "172.18.0.3", false},          // the proxy doesn't say
		{"172.18.0.3", "nonsense", "172.18.0.3", false},
		{"172.18.0.3", "192.168.1.5, unknown", "172.18.0.3", false},
		{"172.18.0.3", "nonsense, 10.0.0.2", "10.0.0.2", false},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		r.RemoteAddr = net.JoinHostPort(c.peer, "4000")
		if c.forwarded != "" {
			r.Header.Set("X-Forwarded-For", c.forwarded)
		}
		if got, _ := s.address(r); got.String() != c.want || s.nearby(r) != c.nearby {
			t.Errorf("%s for %q: %s, nearby %v", c.peer, c.forwarded, got, s.nearby(r))
		}
	}
}

// The account isn't for whoever finds the app from the internet.
func TestSetupFromAfar(t *testing.T) {
	s, c := setup(t)
	good := obj{"username": "ian", "password": "correct horse", "code": s.code}
	c.hdr = obj2("X-Forwarded-For", "203.0.113.9")
	c.do("POST", "/auth/setup", good, 403)
	s.proxies, _ = ParseProxies("127.0.0.1")
	c.do("POST", "/auth/setup", good, 403)
	c.hdr = nil
	c.do("POST", "/auth/setup", good, 403)
	c.hdr = obj2("Forwarded", "for=203.0.113.9")
	c.do("POST", "/auth/setup", good, 403)
	c.hdr = obj2("X-Forwarded-For", "192.168.1.5")
	c.do("POST", "/auth/setup", good, 204)
}

// Creating the account takes the code from the log, and guesses are limited.
func TestSetupCode(t *testing.T) {
	for _, level := range []slog.Level{slog.LevelInfo, slog.LevelError} {
		s, c := setup(t)
		var log bytes.Buffer
		h := slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: level}))
		if again, err := New(s.db, s.m, h, "test", nil); err != nil || again.code == s.code || !strings.Contains(log.String(), again.code) {
			t.Errorf("at level %v the log has no new code: %v %s", level, err, &log)
		}
		try := func(code any, want int) {
			t.Helper()
			c.do("POST", "/auth/setup", obj{"username": "ian", "password": "correct horse", "code": code}, want)
		}
		if level == slog.LevelError {
			try(nil, 403)
			for range maxFailures - 1 {
				try("AAAAAAAA", 403)
			}
			try(s.code, 429)
			continue
		}
		try("", 403)
		try(" "+strings.ToLower(s.code)+" ", 204)
		log.Reset()
		if _, err := New(s.db, s.m, h, "test", nil); err != nil || log.Len() > 0 {
			t.Errorf("a code though there is an account: %v %s", err, &log)
		}
	}
}

func obj2(k, v string) map[string]string { return map[string]string{k: v} }

func signedIn(t *testing.T) (*Server, *client) {
	s, c := setup(t)
	c.do("POST", "/auth/setup", obj{"username": "ian", "password": "correct horse", "code": s.code}, 204)
	return s, c
}

func TestNetworksKeepSecrets(t *testing.T) {
	_, c := signedIn(t)
	n := obj{"name": "Net", "host": "irc.example.net", "port": 6697, "nick": "me", "enabled": false, "sasl_user": "me",
		"sasl_password": "hunter22", "server_password": "swordfish", "channels": []obj{{"name": "#a", "key": "sesame"}}}
	id := c.do("POST", "/networks", n, 201)["id"].(string)
	raw, _ := json.Marshal(c.do("GET", "/networks", nil, 200))
	for _, secret := range []string{"hunter22", "swordfish", "sesame"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Errorf("the API shows %q", secret)
		}
	}
	for _, k := range []string{"sasl_password", "server_password"} {
		delete(n, k)
	}
	n["channels"] = []obj{{"name": "#a"}}
	c.do("PUT", "/networks/"+id, n, 200)
	got := c.do("GET", "/networks", nil, 200)["networks"].([]any)[0].(obj)
	if got["has_sasl_password"] != true || got["has_server_password"] != true || got["channels"].([]any)[0].(obj)["has_key"] != true {
		t.Errorf("a secret was lost: %v", got)
	}
	n["host"] = "evil.example.net"
	c.do("PUT", "/networks/"+id, n, 400) // passwords don't follow to another server
	c.do("PUT", "/networks/nope", n, 404)
	n["host"], n["port"] = "irc.example.net", 0
	c.do("POST", "/networks", n, 400)
}

func TestDownloadsAPI(t *testing.T) {
	_, c := signedIn(t)
	net := c.do("POST", "/networks", obj{"name": "Net", "host": "irc.example.net", "port": 6697, "nick": "me", "enabled": false}, 201)["id"]
	c.do("PUT", "/categories/Anime", obj{"folder": "a/b"}, 200)
	c.do("PUT", "/categories/Bad", obj{"folder": "../b"}, 400)
	q := obj{"network": "net", "bot": "Bot", "pack": 3, "category": "Anime", "ref": "r1", "name": "Show 01"}
	first := c.do("POST", "/downloads", q, 201)
	again := c.do("POST", "/downloads", q, 200)
	id := first["download"].(obj)["id"].(string)
	if first["existed"] != false || again["existed"] != true || again["download"].(obj)["id"] != id {
		t.Errorf("sending it twice: %v then %v", first, again)
	}
	c.do("POST", "/downloads", obj{"network_id": net, "bot": "Bot", "pack": 3, "colour": "red"}, 400)
	c.do("POST", "/downloads", obj{"network_id": net, "bot": "Bot", "pack": -3}, 400)
	c.do("POST", "/downloads", obj{"network_id": net, "bot": "Bot", "pack": 4}, 201)
	page := c.do("GET", "/downloads?limit=1", nil, 200)
	if len(page["downloads"].([]any)) != 1 || page["more"] != true {
		t.Errorf("a page of one: %v", page)
	}
	for query, want := range map[string]int{"": 2, "?status=unfinished": 2, "?status=finished": 0, "?category=anime": 1, "?ids=" + id: 1,
		"?ids=": 0, "?search=show": 1, "?search=zzz": 0, "?offset=2": 0} {
		if l := c.do("GET", "/downloads"+query, nil, 200)["downloads"].([]any); len(l) != want {
			t.Errorf("%s: %d downloads, want %d", query, len(l), want)
		}
	}
	c.do("GET", "/downloads?status=nope", nil, 400)
	c.do("PATCH", "/downloads/"+id, obj{"priority": 1}, 204)
	c.do("PATCH", "/downloads/"+id, obj{"priority": 9}, 400)
	c.do("POST", "/downloads/"+id+"/pause", nil, 204)
	if d := c.do("GET", "/downloads/"+id, nil, 200)["download"].(obj); d["status"] != "paused" || d["priority"] != 1.0 || d["folder"] != "a/b" {
		t.Errorf("after pausing: %v", d)
	}
	c.do("POST", "/downloads/"+id+"/cancel", nil, 204)
	c.do("POST", "/downloads/"+id+"/cancel", nil, 409)
	c.do("POST", "/downloads/"+id+"/resume", nil, 204)
	c.do("DELETE", "/downloads/"+id+"?delete_files=maybe", nil, 400)
	c.do("DELETE", "/downloads/"+id, nil, 204)
	c.do("GET", "/downloads/"+id, nil, 404)
	if l := c.do("POST", "/downloads/parse", obj{"text": "/msg Bot xdcc batch 1-3"}, 200)["requests"].([]any); len(l) != 3 || l[0].(obj)["bot"] != "Bot" {
		t.Errorf("parsed %v", l)
	}
	c.do("PUT", "/settings", obj{"max_active": 0}, 400)
	if v := c.do("PUT", "/settings", obj{"max_active": 7}, 200); v["max_active"] != 7.0 || v["idle_minutes"] != 10.0 {
		t.Errorf("settings: %v", v)
	}
}

func TestEvents(t *testing.T) {
	_, c := signedIn(t)
	net := c.do("POST", "/networks", obj{"name": "Net", "host": "irc.example.net", "port": 6697, "nick": "me", "enabled": false}, 201)["id"]
	q, _ := http.NewRequestWithContext(t.Context(), "GET", c.url+"/api/v1/events", nil)
	res, err := c.c.Do(q)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	sc := bufio.NewScanner(res.Body)
	next := func(want string) {
		t.Helper()
		for sc.Scan() {
			if sc.Text() == "event: "+want {
				return
			}
		}
		t.Fatalf("no %q event: %v", want, sc.Err())
	}
	next("hello")
	id := c.do("POST", "/downloads", obj{"network_id": net, "bot": "Bot", "pack": 3}, 201)["download"].(obj)["id"].(string)
	next("download")
	c.do("DELETE", "/downloads/"+id, nil, 204)
	next("removed")
}

// The OpenAPI file and the routes name the same operations.
func TestOpenAPI(t *testing.T) {
	s, _ := setup(t)
	documented := map[string]bool{}
	path := ""
	inPaths := false
	for line := range strings.SplitSeq(string(apidoc.OpenAPI), "\n") {
		switch {
		case line == "paths:":
			inPaths = true
		case inPaths && line != "" && line[0] != ' ' && line[0] != '#':
			inPaths = false
		case inPaths:
			if m := regexp.MustCompile(`^  (/\S*):$`).FindStringSubmatch(line); m != nil {
				path = m[1]
			} else if m := regexp.MustCompile(`^    (get|post|put|patch|delete):`).FindStringSubmatch(line); m != nil {
				documented[strings.ToUpper(m[1])+" "+path] = true
			}
		}
	}
	for _, rt := range s.routes() {
		if !documented[rt.pattern] {
			t.Errorf("%s isn't in openapi.yaml", rt.pattern)
		}
		delete(documented, rt.pattern)
	}
	for p := range documented {
		t.Errorf("openapi.yaml has %s, which doesn't exist", p)
	}
}
