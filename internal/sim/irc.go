// SPDX-License-Identifier: GPL-3.0-or-later

package sim

import (
	"bytes"
	"strings"
)

// The sim's own IRC line handling [S1 §2.3.1]. It is deliberately small and
// separate from package proto (see doc.go).

type message struct {
	prefix  string
	command string
	params  []string
}

// parseLine splits one line, without its terminator. Tags are skipped.
func parseLine(line []byte) message {
	var m message
	s := strings.TrimLeft(string(bytes.TrimRight(line, "\r\n")), " ")
	if strings.HasPrefix(s, "@") {
		if i := strings.IndexByte(s, ' '); i >= 0 {
			s = strings.TrimLeft(s[i+1:], " ")
		} else {
			return m
		}
	}
	if strings.HasPrefix(s, ":") {
		i := strings.IndexByte(s, ' ')
		if i < 0 {
			m.prefix = s[1:]
			return m
		}
		m.prefix, s = s[1:i], strings.TrimLeft(s[i+1:], " ")
	}
	for s != "" {
		if strings.HasPrefix(s, ":") {
			if m.command == "" {
				return message{prefix: m.prefix} // a prefix and no command
			}
			m.params = append(m.params, s[1:])
			break
		}
		i := strings.IndexByte(s, ' ')
		tok := s
		if i >= 0 {
			tok, s = s[:i], strings.TrimLeft(s[i+1:], " ")
		} else {
			s = ""
		}
		if m.command == "" {
			m.command = strings.ToUpper(tok)
		} else {
			m.params = append(m.params, tok)
		}
	}
	return m
}

func (m message) param(i int) string {
	if i < len(m.params) {
		return m.params[i]
	}
	return ""
}

// nickOf returns the nick part of a prefix.
func nickOf(prefix string) string {
	if i := strings.IndexAny(prefix, "!@"); i >= 0 {
		return prefix[:i]
	}
	return prefix
}

// fold is rfc1459 casemapping [S2]: ASCII letters, and []\~ as {}|^.
func fold(s string) string {
	b := []byte(s)
	for i, c := range b {
		switch {
		case c >= 'A' && c <= 'Z':
			b[i] = c + 32
		case c == '[':
			b[i] = '{'
		case c == ']':
			b[i] = '}'
		case c == '\\':
			b[i] = '|'
		case c == '~':
			b[i] = '^'
		}
	}
	return string(b)
}

// ctcp returns the CTCP body of a PRIVMSG or NOTICE text and whether the text
// is CTCP: its first byte is 0x01 [S5]. The final 0x01 is optional.
func ctcp(text string) (string, bool) {
	if !strings.HasPrefix(text, "\x01") {
		return "", false
	}
	body := text[1:]
	if i := strings.IndexByte(body, 1); i >= 0 {
		body = body[:i]
	}
	return body, true
}
