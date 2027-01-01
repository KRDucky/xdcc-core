// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/KRDucky/xdcc-core/internal/command"
	"github.com/KRDucky/xdcc-core/internal/database"
	"github.com/KRDucky/xdcc-core/internal/downloads"
)

func (s *Server) health(w http.ResponseWriter, _ *http.Request) error {
	return reply(w, 200, map[string]string{"status": "ok"})
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) error {
	if err := s.db.Ping(r.Context()); err != nil {
		return problem{503, "not_ready", "The database doesn't answer"}
	}
	return s.health(w, r)
}

func (s *Server) system(w http.ResponseWriter, _ *http.Request) error {
	t, err := s.db.Totals()
	if err != nil {
		return err
	}
	return reply(w, 200, map[string]any{
		"name": "packwright", "version": s.version, "api_version": 1, "started_at": s.started.Unix(),
		"complete_dir": s.m.CompleteDir(), "stats": s.m.Stats(), "totals": t,
		"capabilities": []string{"pause", "resume", "priority", "reorder", "categories", "ref", "events"},
	})
}

// events streams updates. A client reads the state once connected, and again
// after every reconnect: the stream only tells what changes from then on.
func (s *Server) events(w http.ResponseWriter, r *http.Request) error {
	ch, stop := s.m.Subscribe()
	defer stop()
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("X-Accel-Buffering", "no") // nginx would hold the events back
	c := http.NewResponseController(w)
	fmt.Fprint(w, "retry: 2000\nevent: hello\ndata: {}\n\n")
	if err := c.Flush(); err != nil {
		return nil
	}
	alive := time.NewTicker(20 * time.Second)
	defer alive.Stop()
	for {
		c.SetWriteDeadline(time.Now().Add(30 * time.Second))
		select {
		case u, ok := <-ch:
			if !ok {
				return nil // too slow, or shutting down: the browser reconnects
			}
			b, err := json.Marshal(u.Data)
			if err != nil {
				s.log.Error("can't encode an event", "error", err)
				return nil
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", u.Type, b); err != nil {
				return nil
			}
		case <-alive.C:
			if _, err := fmt.Fprint(w, ": alive\n\n"); err != nil {
				return nil
			}
		case <-r.Context().Done():
			return nil
		case <-s.done:
			return nil
		}
		if c.Flush() != nil {
			return nil
		}
	}
}

// --- downloads

func (s *Server) listDownloads(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	f := database.Filter{Category: q.Get("category"), Search: q.Get("search"), Limit: 200}
	split := func(key string) []string {
		return strings.FieldsFunc(q.Get(key), func(r rune) bool { return r == ',' })
	}
	f.IDs = split("ids")
	if len(f.IDs) > 500 {
		return invalid("Ask for at most 500 ids")
	}
	if q.Has("ids") && len(f.IDs) == 0 {
		return reply(w, 200, map[string]any{"downloads": []any{}, "more": false})
	}
	for _, v := range split("status") {
		switch v {
		case "unfinished":
			f.Statuses = append(f.Statuses, slices.DeleteFunc(slices.Clone(database.Statuses), database.Status.Finished)...)
		case "finished":
			f.Statuses = append(f.Statuses, database.Completed, database.Failed, database.Cancelled)
		default:
			if !slices.Contains(database.Statuses, database.Status(v)) {
				return invalid("%q isn't a status", v)
			}
			f.Statuses = append(f.Statuses, database.Status(v))
		}
	}
	for key, to := range map[string]*int{"limit": &f.Limit, "offset": &f.Offset} {
		if v := q.Get(key); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || key == "limit" && (n < 1 || n > 500) {
				return invalid("The limit is between 1 and 500, and the offset 0 or more")
			}
			*to = n
		}
	}
	if len(f.IDs) > 0 {
		f.Limit, f.Offset = 0, 0
	} else {
		f.Limit++ // one more tells whether there is a next page
	}
	l, err := s.m.List(f)
	if err != nil {
		return err
	}
	more := f.Limit > 0 && len(l) == f.Limit
	if more {
		l = l[:f.Limit-1]
	}
	return reply(w, 200, map[string]any{"downloads": l, "more": more})
}

type newDownload struct {
	NetworkID string `json:"network_id"`
	Network   string `json:"network"` // its name, instead of the ID
	Channel   string `json:"channel"`
	Bot       string `json:"bot"`
	Pack      uint32 `json:"pack"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Category  string `json:"category"`
	Folder    string `json:"folder"`
	Priority  int    `json:"priority"`
	Ref       string `json:"ref"`
	Paused    bool   `json:"paused"`
}

func (s *Server) addDownload(w http.ResponseWriter, r *http.Request) error {
	var v newDownload
	if err := read(r, &v); err != nil {
		return err
	}
	if v.NetworkID == "" && v.Network != "" {
		for _, n := range s.m.Networks() {
			if strings.EqualFold(n.Name, v.Network) {
				v.NetworkID = n.ID
			}
		}
	}
	d, added, err := s.m.Add(downloads.Request{NetworkID: v.NetworkID, Channel: v.Channel, Bot: v.Bot, Pack: v.Pack, Name: v.Name,
		Size: v.Size, Category: v.Category, Folder: v.Folder, Priority: v.Priority, Ref: v.Ref, Paused: v.Paused})
	if err != nil {
		return err
	}
	status := http.StatusOK
	if added {
		status = http.StatusCreated
	}
	return reply(w, status, map[string]any{"download": d, "existed": !added})
}

func (s *Server) parseCommands(w http.ResponseWriter, r *http.Request) error {
	var v struct {
		Text string `json:"text"`
	}
	if err := read(r, &v); err != nil {
		return err
	}
	l, err := command.Parse(v.Text)
	if err != nil {
		t := err.Error()
		return invalid("%s", strings.ToUpper(t[:1])+t[1:])
	}
	return reply(w, 200, map[string]any{"requests": l})
}

func (s *Server) orderDownloads(w http.ResponseWriter, r *http.Request) error {
	var v struct {
		IDs []string `json:"ids"`
	}
	if err := read(r, &v); err != nil {
		return err
	}
	if len(v.IDs) > 500 {
		return invalid("Order at most 500 downloads at once")
	}
	return none(w, s.m.Reorder(v.IDs))
}

func (s *Server) getDownload(w http.ResponseWriter, r *http.Request) error {
	d, log, err := s.m.Get(r.PathValue("id"))
	if err != nil {
		return err
	}
	return reply(w, 200, map[string]any{"download": d, "log": log})
}

func (s *Server) patchDownload(w http.ResponseWriter, r *http.Request) error {
	var v struct {
		Priority *int `json:"priority"`
	}
	if err := read(r, &v); err != nil {
		return err
	}
	if v.Priority == nil {
		return invalid("Nothing to change")
	}
	return none(w, s.m.SetPriority(r.PathValue("id"), *v.Priority))
}

func (s *Server) deleteDownload(w http.ResponseWriter, r *http.Request) error {
	files := false
	if v := r.URL.Query().Get("delete_files"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return invalid("delete_files is true or false")
		}
		files = b
	}
	return none(w, s.m.Remove(r.Context(), r.PathValue("id"), files))
}

func (s *Server) act(f func(*downloads.Manager, string) error) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error { return none(w, f(s.m, r.PathValue("id"))) }
}

// --- categories, networks, settings

func (s *Server) listCategories(w http.ResponseWriter, _ *http.Request) error {
	l, err := s.m.Categories()
	if err != nil {
		return err
	}
	return reply(w, 200, map[string]any{"categories": l})
}

func (s *Server) saveCategory(w http.ResponseWriter, r *http.Request) error {
	var v struct {
		Folder string `json:"folder"`
	}
	if err := read(r, &v); err != nil {
		return err
	}
	c, err := s.m.SaveCategory(database.Category{Name: r.PathValue("name"), Folder: v.Folder})
	if err != nil {
		return err
	}
	return reply(w, 200, c)
}

func (s *Server) deleteCategory(w http.ResponseWriter, r *http.Request) error {
	return none(w, s.m.DeleteCategory(r.PathValue("name")))
}

type channelView struct {
	Name   string `json:"name"`
	HasKey bool   `json:"has_key"`
}

// networkView is a network without its secrets.
type networkView struct {
	ID                string                 `json:"id"`
	Name              string                 `json:"name"`
	Host              string                 `json:"host"`
	Port              int                    `json:"port"`
	TLS               bool                   `json:"tls"`
	Nick              string                 `json:"nick"`
	AltNicks          []string               `json:"alt_nicks"`
	RealName          string                 `json:"real_name"`
	Channels          []channelView          `json:"channels"`
	SASLUser          string                 `json:"sasl_user"`
	HasSASLPassword   bool                   `json:"has_sasl_password"`
	HasServerPassword bool                   `json:"has_server_password"`
	Enabled           bool                   `json:"enabled"`
	AlwaysOn          bool                   `json:"always_on"`
	State             downloads.NetworkState `json:"state"`
	CurrentNick       string                 `json:"current_nick"`
	Problem           string                 `json:"problem"`
	RefusedChannels   []string               `json:"refused_channels"`
	Log               []database.LogEntry    `json:"log"`
}

func (s *Server) listNetworks(w http.ResponseWriter, _ *http.Request) error {
	out := []networkView{}
	for _, n := range s.m.Networks() {
		v := networkView{n.ID, n.Name, n.Host, n.Port, n.TLS, n.Nick, append([]string{}, n.AltNicks...), n.RealName, []channelView{}, n.SASLUser,
			n.SASLPassword != "", n.ServerPassword != "", n.Enabled, n.AlwaysOn, n.State, n.CurrentNick, n.Problem, n.RefusedChannels, n.Log}
		for _, c := range n.Channels {
			v.Channels = append(v.Channels, channelView{c.Name, c.Key != ""})
		}
		out = append(out, v)
	}
	return reply(w, 200, map[string]any{"networks": out})
}

// saveNetwork adds or replaces a network. Secrets never leave the server, so
// one that isn't sent stays as it is; "" clears it.
func (s *Server) saveNetwork(w http.ResponseWriter, r *http.Request) error {
	var v struct {
		Name     string   `json:"name"`
		Host     string   `json:"host"`
		Port     int      `json:"port"`
		TLS      *bool    `json:"tls"`
		Nick     string   `json:"nick"`
		AltNicks []string `json:"alt_nicks"`
		RealName string   `json:"real_name"`
		Channels []struct {
			Name string  `json:"name"`
			Key  *string `json:"key"`
		} `json:"channels"`
		SASLUser       string  `json:"sasl_user"`
		SASLPassword   *string `json:"sasl_password"`
		ServerPassword *string `json:"server_password"`
		Enabled        *bool   `json:"enabled"`
		AlwaysOn       bool    `json:"always_on"`
	}
	if err := read(r, &v); err != nil {
		return err
	}
	if len(v.Channels) > 50 || len(v.AltNicks) > 10 {
		return invalid("A network has at most 50 channels and 10 other nicks")
	}
	id := r.PathValue("id")
	var old database.Network
	for _, n := range s.m.Networks() {
		if n.ID == id {
			old = n.Network
		}
	}
	if id != "" && old.ID == "" {
		return downloads.ErrNotFound
	}
	keep := func(p *string, old string) string {
		if p == nil {
			return old
		}
		return *p
	}
	yes := func(p *bool) bool { return p == nil || *p }
	// A password goes only to the server it was entered for.
	if old.ID != "" && !strings.EqualFold(old.Host, v.Host) &&
		(v.ServerPassword == nil && old.ServerPassword != "" || v.SASLPassword == nil && old.SASLPassword != "" && v.SASLUser != "") {
		return invalid("Enter the passwords again for the new server")
	}
	n := database.Network{ID: id, Name: v.Name, Host: v.Host, Port: v.Port, TLS: yes(v.TLS), Nick: v.Nick, AltNicks: v.AltNicks, RealName: v.RealName,
		SASLUser: v.SASLUser, SASLPassword: keep(v.SASLPassword, old.SASLPassword), ServerPassword: keep(v.ServerPassword, old.ServerPassword),
		Enabled: yes(v.Enabled), AlwaysOn: v.AlwaysOn}
	if n.SASLUser == "" {
		n.SASLPassword = ""
	}
	for _, c := range v.Channels {
		was := ""
		for _, o := range old.Channels {
			if strings.EqualFold(o.Name, c.Name) {
				was = o.Key
			}
		}
		n.Channels = append(n.Channels, database.Channel{Name: c.Name, Key: keep(c.Key, was)})
	}
	newID, err := s.m.SaveNetwork(n)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == "" {
		status = http.StatusCreated
	}
	return reply(w, status, map[string]string{"id": newID})
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) error {
	v := s.m.Settings() // a field that isn't sent stays
	if err := read(r, &v); err != nil {
		return err
	}
	if err := s.m.SaveSettings(v); err != nil {
		return err
	}
	return reply(w, 200, s.m.Settings())
}
