// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The reference sender implements the sender contract
// (docs/research/m11/README.md) in a few hundred lines, so that the
// harness's contract path can be checked before the real client containers
// exist. It is not a model of any client and its results are never evidence
// about one: its rows are labelled "ref".

// refVersion is written to /out/version.txt.
const refVersion = "xdcc-core interop refsender 1"

type refSender struct {
	nick, channel, target, file, mode, dccIP string
	ports                                    [2]int
	size                                     int64
	irc                                      net.Conn
	w                                        *bufio.Writer
	mu                                       sync.Mutex
	log                                      *log.Logger

	start     int64 // resume position for the next connection
	offered   bool
	completed chan struct{}
	doneOnce  sync.Once
	passiveCh chan netip.AddrPort // the receiver's passive reply
	resumed   chan struct{}
	token     int
}

func runRefSender([]string) int {
	out := "/out"
	if err := os.WriteFile(filepath.Join(out, "version.txt"), []byte(refVersion+"\n"), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	lf, err := os.Create(filepath.Join(out, "sender.log"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer lf.Close()
	lg := log.New(io.MultiWriter(lf, os.Stderr), "", log.Lmicroseconds)
	env := func(k string) string { return os.Getenv(k) }
	s := &refSender{nick: env("NICK"), channel: env("CHANNEL"), target: env("TARGET"),
		file: env("FILE"), mode: env("MODE"), dccIP: env("DCC_IP"), log: lg,
		completed: make(chan struct{}), passiveCh: make(chan netip.AddrPort, 1), resumed: make(chan struct{}, 1)}
	if lo, hi, ok := strings.Cut(env("DCC_PORTS"), "-"); ok {
		s.ports[0], _ = strconv.Atoi(lo)
		s.ports[1], _ = strconv.Atoi(hi)
	}
	st, err := os.Stat(s.file)
	if err != nil {
		lg.Print(err)
		return 1
	}
	s.size = st.Size()
	timeout, _ := strconv.Atoi(env("TIMEOUT_S"))
	if timeout <= 0 {
		timeout = 300
	}
	addr := net.JoinHostPort(env("IRC_HOST"), env("IRC_PORT"))
	s.irc, err = net.DialTimeout("tcp", addr, 30*time.Second)
	if err != nil {
		lg.Print(err)
		return 1
	}
	s.w = bufio.NewWriter(s.irc)
	s.sendf("NICK %s", s.nick)
	s.sendf("USER %s 0 * :m11 reference sender", s.nick)
	go s.readIRC()
	select {
	case <-s.completed:
		lg.Print("transfer complete")
	case <-time.After(time.Duration(timeout) * time.Second):
		lg.Print("timeout")
	}
	s.sendf("QUIT :done")
	time.Sleep(500 * time.Millisecond)
	s.irc.Close()
	return 0
}

func (s *refSender) sendf(format string, a ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	line := fmt.Sprintf(format, a...)
	s.log.Printf("> %q", line)
	s.w.WriteString(line + "\r\n")
	s.w.Flush()
}

func (s *refSender) readIRC() {
	sc := bufio.NewScanner(s.irc)
	for sc.Scan() {
		line := sc.Text()
		s.log.Printf("< %q", line)
		prefix, cmd, params := splitIRC(line)
		nick, _, _ := strings.Cut(prefix, "!")
		switch cmd {
		case "PING":
			s.sendf("PONG :%s", last(params))
		case "001":
			s.sendf("JOIN %s", s.channel)
		case "353": // NAMES: the target may already be there
			for _, n := range strings.Fields(last(params)) {
				if strings.EqualFold(strings.TrimLeft(n, "@+%~&"), s.target) {
					s.offerOnce()
				}
			}
		case "JOIN":
			if strings.EqualFold(nick, s.target) {
				s.offerOnce()
			}
		case "PRIVMSG":
			if !strings.EqualFold(nick, s.target) {
				continue
			}
			text := last(params)
			if text == "resend" {
				s.offer()
			} else if strings.HasPrefix(text, "\x01DCC ") {
				s.handleDCC(strings.Trim(text, "\x01"))
			}
		}
	}
}

func (s *refSender) offerOnce() {
	s.mu.Lock()
	o := s.offered
	s.offered = true
	s.mu.Unlock()
	if !o {
		s.offer()
	}
}

func (s *refSender) dccAddr() string {
	a, err := netip.ParseAddr(s.dccIP)
	if err != nil {
		return s.dccIP
	}
	if a.Is4() {
		v := a.As4()
		return strconv.FormatUint(uint64(binary.BigEndian.Uint32(v[:])), 10)
	}
	return a.String()
}

// offer sends one DCC SEND and serves it in the background.
func (s *refSender) offer() {
	s.mu.Lock()
	s.start = 0
	s.token++
	token := s.token
	s.mu.Unlock()
	name := filepath.Base(s.file)
	if strings.Contains(name, " ") {
		name = `"` + name + `"`
	}
	if s.mode == "passive" {
		s.sendf("PRIVMSG %s :\x01DCC SEND %s %s 0 %d %d\x01", s.target, name, s.dccAddr(), s.size, token)
		go s.servePassive()
		return
	}
	ln, port, err := s.listen()
	if err != nil {
		s.log.Print("listen: ", err)
		return
	}
	s.sendf("PRIVMSG %s :\x01DCC SEND %s %s %d %d\x01", s.target, name, s.dccAddr(), port, s.size)
	go func() {
		defer ln.Close()
		ln.(*net.TCPListener).SetDeadline(time.Now().Add(120 * time.Second))
		c, err := ln.Accept()
		if err != nil {
			s.log.Print("accept: ", err)
			return
		}
		s.serve(c)
	}()
}

func (s *refSender) listen() (net.Listener, int, error) {
	for p := s.ports[0]; p <= s.ports[1] && p > 0; p++ {
		ln, err := net.Listen("tcp", net.JoinHostPort(s.dccIP, strconv.Itoa(p)))
		if err == nil {
			return ln, p, nil
		}
	}
	return nil, 0, errors.New("no free port in DCC_PORTS")
}

func (s *refSender) servePassive() {
	select {
	case ap := <-s.passiveCh:
		c, err := net.DialTimeout("tcp", ap.String(), 30*time.Second)
		if err != nil {
			s.log.Print("passive dial: ", err)
			return
		}
		s.serve(c)
	case <-time.After(120 * time.Second):
		s.log.Print("passive: no reply")
	}
}

// handleDCC answers RESUME, and the passive reply "DCC SEND name ip port
// size token".
func (s *refSender) handleDCC(body string) {
	f := strings.Fields(body)
	if len(f) < 2 {
		return
	}
	switch strings.ToUpper(f[1]) {
	case "RESUME":
		// DCC RESUME name port pos [token]; a quoted name is one field
		// here only if it has no spaces, which the harness's names do not.
		if len(f) < 5 {
			return
		}
		pos, err := strconv.ParseInt(f[4], 10, 64)
		if err != nil || pos < 0 || pos >= s.size {
			s.log.Printf("refusing resume at %q", f[4])
			return
		}
		s.mu.Lock()
		s.start = pos
		s.mu.Unlock()
		reply := fmt.Sprintf("DCC ACCEPT %s %s %d", f[2], f[3], pos)
		if len(f) >= 6 {
			reply += " " + f[5]
		}
		s.sendf("PRIVMSG %s :\x01%s\x01", s.target, reply)
	case "SEND":
		if len(f) < 7 || f[4] == "0" {
			return
		}
		ip := f[3]
		var addr netip.Addr
		if n, err := strconv.ParseUint(ip, 10, 32); err == nil {
			var b [4]byte
			binary.BigEndian.PutUint32(b[:], uint32(n))
			addr = netip.AddrFrom4(b)
		} else if a, err := netip.ParseAddr(ip); err == nil {
			addr = a
		} else {
			return
		}
		port, err := strconv.ParseUint(f[4], 10, 16)
		if err != nil {
			return
		}
		select {
		case s.passiveCh <- netip.AddrPortFrom(addr, uint16(port)):
		default:
		}
	}
}

// serve sends the file from the resume position, reads ACKs, and closes
// after the final one or 30 s.
func (s *refSender) serve(c net.Conn) {
	defer c.Close()
	s.mu.Lock()
	start := s.start
	s.mu.Unlock()
	f, err := os.Open(s.file)
	if err != nil {
		s.log.Print(err)
		return
	}
	defer f.Close()
	acks := make(chan []byte, 1)
	go func() {
		var tail []byte
		buf := make([]byte, 4096)
		for {
			n, err := c.Read(buf)
			tail = append(tail, buf[:n]...)
			if len(tail) > 8 {
				tail = tail[len(tail)-8:]
			}
			if s.finalAck(tail) || err != nil {
				acks <- tail
				return
			}
		}
	}()
	n, err := io.Copy(c, io.NewSectionReader(f, start, s.size-start))
	s.log.Printf("sent %d bytes from %d: %v", n, start, err)
	if err != nil || start+n != s.size {
		return
	}
	select {
	case tail := <-acks:
		s.log.Printf("final ack tail %x", tail)
		if s.finalAck(tail) {
			s.doneOnce.Do(func() { close(s.completed) })
		}
	case <-time.After(30 * time.Second):
		s.log.Print("no final ack")
	}
}

func (s *refSender) finalAck(tail []byte) bool {
	if len(tail) >= 8 && binary.BigEndian.Uint64(tail[len(tail)-8:]) == uint64(s.size) {
		return true
	}
	return len(tail) >= 4 && binary.BigEndian.Uint32(tail[len(tail)-4:]) == uint32(s.size)
}

// splitIRC splits a line into prefix, command and parameters, the trailing
// one included.
func splitIRC(line string) (prefix, cmd string, params []string) {
	if strings.HasPrefix(line, ":") {
		prefix, line, _ = strings.Cut(line[1:], " ")
	}
	cmd, line, _ = strings.Cut(line, " ")
	for line != "" {
		if strings.HasPrefix(line, ":") {
			params = append(params, line[1:])
			break
		}
		var p string
		p, line, _ = strings.Cut(line, " ")
		params = append(params, p)
	}
	return prefix, strings.ToUpper(cmd), params
}

func last(p []string) string {
	if len(p) == 0 {
		return ""
	}
	return p[len(p)-1]
}
