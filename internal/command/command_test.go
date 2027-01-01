// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"slices"
	"testing"
)

func TestParse(t *testing.T) {
	for in, want := range map[string][]Request{
		"/msg Bot xdcc send #12":                              {{"Bot", 12}},
		"  /MSG [Bot]|1 XDCC SEND 12  ":                       {{"[Bot]|1", 12}},
		"/ctcp Bot xdcc send #3\r\n/msg Other xdcc get 4\n\n": {{"Bot", 3}, {"Other", 4}},
		"Bot xdcc batch 1-3,#9":                               {{"Bot", 1}, {"Bot", 2}, {"Bot", 3}, {"Bot", 9}},
		"\x02/msg\x0f \x0304,01Bot\x03 xdcc send #7":          {{"Bot", 7}},
	} {
		got, err := Parse(in)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("Parse(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "hello", "/msg Bot xdcc send", "/msg Bot xdcc send #0", "/msg Bot xdcc batch 5-1",
		"/msg Bot xdcc batch 1-999999999", "/msg Bot xdcc batch 1-200,300", "/msg Bot xdcc remove 1", "/msg Bot xdcc send #1\nrm -rf"} {
		if got, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %v, want an error", in, got)
		}
	}
	if got, err := Parse("/msg Bot xdcc batch 1-200"); err != nil || len(got) != 200 {
		t.Errorf("200 packs: %d, %v", len(got), err)
	}
}

func FuzzParse(f *testing.F) {
	f.Add("/msg Bot xdcc batch 1-3,#9")
	f.Fuzz(func(t *testing.T, s string) {
		got, err := Parse(s)
		if err == nil && (len(got) == 0 || len(got) > maxPacks) {
			t.Fatalf("%d packs without an error", len(got))
		}
		for _, r := range got {
			if r.Bot == "" || r.Pack == 0 {
				t.Fatalf("bad request %+v", r)
			}
		}
	})
}
