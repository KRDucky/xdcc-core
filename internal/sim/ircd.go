// SPDX-License-Identifier: GPL-3.0-or-later

package sim

import (
	"bufio"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"net"
	"strings"
	"sync"
	"time"
)

// Server is FakeIrcd (§3.3): enough IRC for registration, CAP, JOIN, PART,
// PRIVMSG, NOTICE, PING and QUIT, with a server-side line limit. Real clients
// connect over TCP; bots are virtual users inside the server.
type Server struct {
	ln   net.Listener
	name string

	// LineLimit is the length, CRLF included, at which relayed lines are cut,
	// as a server's 512-byte limit cuts them [S1 §2.3]. A cut DCC offer is
	// the truncation hazard of PROTOCOL_SPEC.md §3.
	lineLimit int

	mu       sync.Mutex
	users    map[string]*user  // by folded nick
	conns    map[net.Conn]bool // every accepted connection, registered or not
	bots     map[*Bot]bool     // every attached bot, including one that quit
	channels map[string]map[string]bool
	pongs    map[string]int // PONG tokens received and not yet used by Ponged
	closed   bool
	wg       sync.WaitGroup
}

type user struct {
	nick, ident, host string
	conn              net.Conn
	out               chan []byte
	bot               *Bot
	registered        bool
	gotUser           bool
	quitOnce          sync.Once

	qmu    sync.Mutex
	closed bool // out is closed
}

// enqueue queues a line for a TCP user. A user whose queue is full is
// dropped, as a server drops a client that exceeds its send queue.
func (u *user) enqueue(b []byte) bool {
	u.qmu.Lock()
	defer u.qmu.Unlock()
	if u.closed {
		return false
	}
	select {
	case u.out <- b:
		return true
	default:
		u.conn.Close() // Max SendQ exceeded
		return false
	}
}

// ServerConfig configures a Server. The zero value listens on 127.0.0.1 with
// a 512-byte limit.
type ServerConfig struct {
	Addr      string // listen address, default "127.0.0.1:0"
	LineLimit int    // default 512
}

// NewServer starts a server.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Addr == "" {
		cfg.Addr = "127.0.0.1:0"
	}
	switch {
	case cfg.LineLimit <= 0:
		cfg.LineLimit = 512
	case cfg.LineLimit < minLineLimit:
		return nil, fmt.Errorf("sim: LineLimit %d is below %d", cfg.LineLimit, minLineLimit)
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return nil, err
	}
	s := &Server{ln: ln, name: "irc.sim", lineLimit: cfg.LineLimit,
		users: map[string]*user{}, channels: map[string]map[string]bool{}, conns: map[net.Conn]bool{}, bots: map[*Bot]bool{}}
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

// Addr is the server's listening address.
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Close stops the server and closes every connection. Bots attached to it
// are stopped too.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	var conns []net.Conn
	var bots []*Bot
	for c := range s.conns {
		conns = append(conns, c)
	}
	for b := range s.bots {
		bots = append(bots, b)
	}
	s.mu.Unlock()
	err := s.ln.Close()
	for _, c := range conns {
		c.Close()
	}
	for _, b := range bots {
		b.Stop()
	}
	s.wg.Wait()
	return err
}

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// A transient error, such as running out of descriptors:
			// wait and accept again, as net/http does.
			time.Sleep(5 * time.Millisecond)
			continue
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			c.Close()
			return
		}
		s.conns[c] = true
		s.mu.Unlock()
		u := &user{conn: c, out: make(chan []byte, 4096), host: "client.sim", ident: "user"}
		s.wg.Add(2)
		go s.writer(u)
		go s.reader(u)
	}
}

func (s *Server) writer(u *user) {
	defer s.wg.Done()
	for b := range u.out {
		if _, err := u.conn.Write(b); err != nil {
			u.conn.Close()
			for range u.out { // drain until the reader closes out
			}
			return
		}
	}
}

func (s *Server) reader(u *user) {
	defer s.wg.Done()
	defer s.quit(u, "Connection closed")
	r := bufio.NewReaderSize(u.conn, s.lineLimit)
	for {
		line, err := readLimited(r)
		if err != nil {
			return
		}
		s.handle(u, parseLine(line))
	}
}

// readLimited reads one line; a line longer than the buffer is cut to the
// buffer's size and the rest discarded through LF, as servers do.
func readLimited(r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		cut := append([]byte(nil), line...)
		for errors.Is(err, bufio.ErrBufferFull) {
			_, err = r.ReadSlice('\n')
		}
		if err != nil {
			return nil, err
		}
		return cut, nil
	}
	if err != nil {
		return nil, err
	}
	return append([]byte(nil), line...), nil
}

func (s *Server) sendRaw(u *user, line string) {
	if u.bot != nil {
		u.bot.ircIn([]byte(line))
		return
	}
	u.enqueue([]byte(line + "\r\n"))
}

func (s *Server) numeric(u *user, code, text string) {
	nick := u.nick
	if nick == "" {
		nick = "*"
	}
	s.sendRaw(u, fmt.Sprintf(":%s %s %s %s", s.name, code, nick, text))
}

func (s *Server) handle(u *user, m message) {
	switch m.command {
	case "CAP":
		if strings.EqualFold(m.param(0), "LS") {
			s.sendRaw(u, ":"+s.name+" CAP * LS :")
		}
	case "NICK":
		s.nick(u, m.param(0))
	case "USER":
		u.ident, u.gotUser = m.param(0), true
		s.maybeWelcome(u)
	case "PING":
		s.sendRaw(u, ":"+s.name+" PONG "+s.name+" :"+m.param(0))
	case "PONG":
		if n := len(m.params); n > 0 {
			token := m.params[n-1]
			s.mu.Lock()
			if s.pongs == nil {
				s.pongs = map[string]int{}
			}
			s.pongs[token]++
			s.mu.Unlock()
		}
	case "JOIN":
		if u.registered {
			for _, ch := range strings.Split(m.param(0), ",") {
				s.join(u, ch)
			}
		}
	case "PART":
		if u.registered {
			for _, ch := range strings.Split(m.param(0), ",") {
				if ch != "" {
					s.part(u, ch, "PART "+ch)
				}
			}
		}
	case "PRIVMSG", "NOTICE":
		if u.registered {
			s.relay(u, m.command, m.param(0), m.param(1))
		}
	case "QUIT":
		u.conn.Close()
	default:
		if u.registered {
			s.numeric(u, "421", m.command+" :Unknown command")
		}
	}
}

func (s *Server) nick(u *user, nick string) {
	if nick == "" || len(nick) > nickLen || strings.ContainsAny(nick, " ,*?!@") {
		s.numeric(u, "432", nick+" :Erroneous nickname")
		return
	}
	s.mu.Lock()
	if other, ok := s.users[fold(nick)]; ok && other != u {
		s.mu.Unlock()
		s.numeric(u, "433", nick+" :Nickname is already in use")
		return
	}
	old := u.nick
	if old != "" && u.registered {
		delete(s.users, fold(old))
		for _, members := range s.channels {
			if members[fold(old)] {
				delete(members, fold(old))
				members[fold(nick)] = true
			}
		}
	}
	u.nick = nick
	if u.registered {
		s.users[fold(nick)] = u
	}
	s.mu.Unlock()
	if old != "" && u.registered {
		s.toPeers(u, ":"+old+"!"+u.ident+"@"+u.host+" NICK :"+nick, true)
		return
	}
	s.maybeWelcome(u)
}

func (s *Server) maybeWelcome(u *user) {
	if u.registered || u.nick == "" || !u.gotUser {
		return
	}
	s.mu.Lock()
	if _, taken := s.users[fold(u.nick)]; taken {
		s.mu.Unlock()
		s.numeric(u, "433", u.nick+" :Nickname is already in use")
		u.nick = ""
		return
	}
	u.registered = true
	s.users[fold(u.nick)] = u
	s.mu.Unlock()
	s.numeric(u, "001", ":Welcome to the simulated network "+u.nick)
	s.numeric(u, "002", ":Your host is "+s.name)
	s.numeric(u, "003", ":This server was created for tests")
	s.numeric(u, "004", s.name+" sim-1 io ntk")
	s.numeric(u, "005", "CASEMAPPING=rfc1459 CHANTYPES=# NICKLEN="+strconv.Itoa(nickLen)+" :are supported by this server")
	s.numeric(u, "422", ":MOTD File is missing")
}

func (s *Server) join(u *user, ch string) {
	if !strings.HasPrefix(ch, "#") {
		s.numeric(u, "403", ch+" :No such channel")
		return
	}
	key := fold(ch)
	s.mu.Lock()
	if s.channels[key] == nil {
		s.channels[key] = map[string]bool{}
	}
	if s.channels[key][fold(u.nick)] {
		s.mu.Unlock()
		return // already a member: a real server ignores the JOIN
	}
	s.channels[key][fold(u.nick)] = true
	var names []string
	for n := range s.channels[key] {
		if m := s.users[n]; m != nil {
			names = append(names, m.nick)
		}
	}
	s.mu.Unlock()
	s.toChannel(key, ":"+u.nick+"!"+u.ident+"@"+u.host+" JOIN "+ch, nil)
	sortStrings(names)
	s.numeric(u, "353", "= "+ch+" :"+strings.Join(names, " "))
	s.numeric(u, "366", ch+" :End of /NAMES list")
}

func (s *Server) part(u *user, ch, verb string) {
	key := fold(ch)
	s.mu.Lock()
	in := s.channels[key][fold(u.nick)]
	s.mu.Unlock()
	if !in {
		return
	}
	// Leave first, then tell everyone: a member that reacts to the PART,
	// as a bot dropping queued requests does, must already see the nick
	// gone (TestQueuedNickLeaves flaked on CI with the old order).
	s.mu.Lock()
	delete(s.channels[key], fold(u.nick))
	s.mu.Unlock()
	line := ":" + u.nick + "!" + u.ident + "@" + u.host + " " + verb
	s.toChannel(key, line, nil)
	s.sendRaw(u, line)
}

// nickLen is the longest nick accepted, advertised as NICKLEN.
const nickLen = 30

// minLineLimit leaves room for a prefix, a command and CRLF.
const minLineLimit = 64

func (s *Server) relay(u *user, cmd, target, text string) {
	line := ":" + u.nick + "!" + u.ident + "@" + u.host + " " + cmd + " " + target + " :" + text
	if len(line) > s.lineLimit-2 {
		line = line[:s.lineLimit-2]
	}
	if strings.HasPrefix(target, "#") {
		if !s.InChannel(target, u.nick) {
			s.numeric(u, "404", target+" :Cannot send to channel")
			return
		}
		s.toChannel(fold(target), line, u)
		return
	}
	s.mu.Lock()
	dst := s.users[fold(target)]
	s.mu.Unlock()
	if dst == nil {
		if cmd == "PRIVMSG" {
			s.numeric(u, "401", target+" :No such nick")
		}
		return
	}
	s.sendRaw(dst, line)
}

func (s *Server) toChannel(key, line string, except *user) {
	s.mu.Lock()
	var dst []*user
	for n := range s.channels[key] {
		if m := s.users[n]; m != nil && m != except {
			dst = append(dst, m)
		}
	}
	sortUsers(dst) // reads nicks, which NICK changes under s.mu
	s.mu.Unlock()
	for _, m := range dst {
		s.sendRaw(m, line)
	}
}

// toPeers sends line to everyone sharing a channel with u, and to u if self.
func (s *Server) toPeers(u *user, line string, self bool) {
	s.mu.Lock()
	seen := map[*user]bool{}
	for _, members := range s.channels {
		if !members[fold(u.nick)] {
			continue
		}
		for n := range members {
			if m := s.users[n]; m != nil && m != u {
				seen[m] = true
			}
		}
	}
	dst := make([]*user, 0, len(seen))
	for m := range seen {
		dst = append(dst, m)
	}
	sortUsers(dst) // reads nicks, which NICK changes under s.mu
	s.mu.Unlock()
	for _, m := range dst {
		s.sendRaw(m, line)
	}
	if self {
		s.sendRaw(u, line)
	}
}

func (s *Server) quit(u *user, reason string) {
	u.quitOnce.Do(func() {
		s.mu.Lock()
		registered := u.registered && s.users[fold(u.nick)] == u
		s.mu.Unlock()
		if registered {
			s.toPeers(u, ":"+u.nick+"!"+u.ident+"@"+u.host+" QUIT :"+reason, false)
			s.mu.Lock()
			delete(s.users, fold(u.nick))
			for _, members := range s.channels {
				delete(members, fold(u.nick))
			}
			s.mu.Unlock()
		}
		if u.conn != nil {
			u.conn.Close()
			s.mu.Lock()
			delete(s.conns, u.conn)
			s.mu.Unlock()
			u.qmu.Lock()
			u.closed = true
			close(u.out)
			u.qmu.Unlock()
		}
	})
}

// attach registers a bot as a virtual user and joins its channels.
func (s *Server) attach(b *Bot) error {
	u := &user{nick: b.cfg.Nick, ident: "iroffer", host: "bot.sim", bot: b, registered: true}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("sim: server closed")
	}
	if _, taken := s.users[fold(u.nick)]; taken {
		s.mu.Unlock()
		return fmt.Errorf("sim: nick %q in use", u.nick)
	}
	s.users[fold(u.nick)] = u
	s.bots[b] = true
	s.mu.Unlock()
	for _, ch := range b.cfg.Channels {
		s.join(u, ch)
	}
	return nil
}

// fromBot handles a line a bot sends, as if it arrived from its connection.
func (s *Server) fromBot(b *Bot, line string) {
	s.mu.Lock()
	u := s.users[fold(b.cfg.Nick)]
	s.mu.Unlock()
	if u == nil || u.bot != b {
		return
	}
	m := parseLine([]byte(line))
	switch m.command {
	case "PRIVMSG", "NOTICE":
		s.relay(u, m.command, m.param(0), m.param(1))
	case "QUIT":
		s.quit(u, m.param(0))
	}
}

// Disconnect closes a client's connection: an IRC link lost mid-transfer.
func (s *Server) Disconnect(nick string) bool {
	s.mu.Lock()
	u := s.users[fold(nick)]
	s.mu.Unlock()
	if u == nil || u.conn == nil {
		return false
	}
	u.conn.Close()
	return true
}

// Kick removes nick from a channel, as an operator would.
func (s *Server) Kick(channel, nick, reason string) {
	s.mu.Lock()
	u := s.users[fold(nick)]
	s.mu.Unlock()
	if u == nil {
		return
	}
	// The server kicks, so the line carries the server's name; every member
	// sees it, the kicked user included.
	key := fold(channel)
	s.mu.Lock()
	in := s.channels[key][fold(u.nick)]
	s.mu.Unlock()
	if !in {
		return
	}
	s.toChannel(key, ":"+s.name+" KICK "+channel+" "+u.nick+" :"+reason, nil)
	s.mu.Lock()
	delete(s.channels[key], fold(u.nick))
	s.mu.Unlock()
}

// InjectRaw writes bytes to a client's connection exactly as given, with no
// limit or terminator: a hostile or broken server.
func (s *Server) InjectRaw(nick string, raw []byte) bool {
	s.mu.Lock()
	u := s.users[fold(nick)]
	s.mu.Unlock()
	if u == nil || u.conn == nil {
		return false
	}
	return u.enqueue(append([]byte(nil), raw...))
}

// Ponged reports whether a client has answered with PONG token: a barrier
// that tells a test everything injected before the PING has been read. Each
// PONG is used once: a true result consumes it, so a barrier that reuses a
// token waits for a fresh reply.
func (s *Server) Ponged(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pongs[token] == 0 {
		return false
	}
	if s.pongs[token]--; s.pongs[token] == 0 {
		delete(s.pongs, token)
	}
	return true
}

// InChannel reports whether nick is in channel.
func (s *Server) InChannel(channel, nick string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.channels[fold(channel)][fold(nick)]
}

func sortStrings(a []string) { slices.Sort(a) }

func sortUsers(a []*user) {
	slices.SortFunc(a, func(x, y *user) int { return strings.Compare(fold(x.nick), fold(y.nick)) })
}
