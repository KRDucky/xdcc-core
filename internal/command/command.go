// SPDX-License-Identifier: GPL-3.0-or-later

// Package command reads the XDCC commands that people copy from channels and
// pack lists. The text is untrusted.
package command

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const maxPacks = 200 // one submission may ask for

var (
	// mIRC colours with their numbers, and the other formatting bytes.
	format  = regexp.MustCompile("\x03(?:[0-9]{1,2}(?:,[0-9]{1,2})?)?|[\x02\x0f\x11\x16\x1d\x1e\x1f]")
	command = regexp.MustCompile(`(?i)^(?:/?(?:quote\s+)?(?:msg|ctcp|privmsg)\s+)?(\S+)\s+:?xdcc\s+(?:send|get|batch)\s+([#0-9,\s-]+?)$`)
	span    = regexp.MustCompile(`^#?([0-9]{1,9})(?:-#?([0-9]{1,9}))?$`)
)

// clean drops formatting and control characters.
func clean(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, format.ReplaceAllString(s, "")))
}

// Request is a pack asked of a bot.
type Request struct {
	Bot  string `json:"bot"`
	Pack uint32 `json:"pack"`
}

// Parse reads lines such as "/msg Bot xdcc send #12" and "xdcc batch
// 1-5,9". Every line must be one.
func Parse(text string) ([]Request, error) {
	var out []Request
	for line := range strings.Lines(text) {
		line = clean(line)
		if line == "" {
			continue
		}
		m := command.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("can't read %q; expected “/msg Bot xdcc send #12”", clip(line))
		}
		for _, part := range strings.FieldsFunc(m[2], func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
			s := span.FindStringSubmatch(part)
			if s == nil {
				return nil, fmt.Errorf("can't read the pack number %q", clip(part))
			}
			first, _ := strconv.ParseUint(s[1], 10, 32)
			last := first
			if s[2] != "" {
				last, _ = strconv.ParseUint(s[2], 10, 32)
			}
			if first == 0 || last < first {
				return nil, fmt.Errorf("%q isn't a range of packs", clip(part))
			}
			if last-first >= maxPacks || len(out)+int(last-first) >= maxPacks {
				return nil, fmt.Errorf("that's more than %d packs at once", maxPacks)
			}
			for n := first; n <= last; n++ {
				out = append(out, Request{m[1], uint32(n)})
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("enter a command such as “/msg Bot xdcc send #12”")
	}
	return out, nil
}

func clip(s string) string {
	if r := []rune(s); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}
