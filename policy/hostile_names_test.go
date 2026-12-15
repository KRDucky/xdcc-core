// SPDX-License-Identifier: GPL-3.0-or-later

package policy_test

// Hostile filenames, as Go literals so no hostile name is a tracked file.
// Every accepted name is also run through checkPortable, which shares nothing
// with the library.

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/KRDucky/xdcc-core/policy"
	"github.com/KRDucky/xdcc-core/proto"
)

func accepted(t *testing.T, input string) string {
	t.Helper()
	name, err := policy.SafeNameFromBytes([]byte(input))
	if err != nil {
		t.Fatalf("%+q refused: %v", input, err)
	}
	assertPortable(t, name.String())
	again, err := policy.SafeNameFromBytes(name.Bytes())
	if err != nil || again != name {
		t.Fatalf("not idempotent for %+q", name.String())
	}
	return name.String()
}

func refusal(input []byte) policy.NameRefusalKind {
	_, err := policy.SafeNameFromBytes(input)
	var r policy.NameRefusal
	if !errors.As(err, &r) {
		return 255
	}
	return r.Kind
}

func table(t *testing.T, cases [][2]string) {
	t.Helper()
	for _, c := range cases {
		if c[1] == "" {
			if k := refusal([]byte(c[0])); k != policy.NameEmptyAfterSanitizing {
				t.Errorf("%+q: %v", c[0], k)
			}
		} else if got := accepted(t, c[0]); got != c[1] {
			t.Errorf("%+q -> %+q, want %+q", c[0], got, c[1])
		}
	}
}

func TestTraversalKeepsOnlyTheLastComponent(t *testing.T) {
	table(t, [][2]string{
		// The pattern behind CVE-2026-32733, the Halloy path traversal.
		{"../../.ssh/authorized_keys", "authorized_keys"},
		{"..\\..\\.ssh\\authorized_keys", "authorized_keys"},
		{"~/.ssh/authorized_keys", "authorized_keys"},
		{"/etc/passwd", "passwd"},
		{"/", ""},
		{"....//....//x", "x"},
		{"foo/../bar", "bar"},
		{"a/./b", "b"},
		{".../x", "x"},
		{"./.", ""},
		{"C:\\Windows\\System32\\cmd.exe", "cmd.exe"},
		{"\\\\?\\C:\\x.bin", "x.bin"},
		{"\\\\server\\share\\x.bin", "x.bin"},
		{"//server/share/x.bin", "x.bin"},
		{"C:x", "C_x"},
		{"C:", "C_"},
	})
}

func TestWireNamesFromOffers(t *testing.T) {
	for _, in := range []string{"\"../../.ssh/authorized_keys\"", "../../.ssh/authorized_keys"} {
		wire, err := proto.NewWireName([]byte(in))
		if err != nil {
			t.Fatal(err)
		}
		if name, err := policy.SafeNameFromWire(wire); err != nil || name.String() != "authorized_keys" {
			t.Fatalf("%s: %v %v", in, name, err)
		}
	}
	// The quotes are not part of the name, so they cannot hide a dot.
	dots, _ := proto.NewWireName([]byte("\"..\""))
	if _, err := policy.SafeNameFromWire(dots); err != (policy.NameRefusal{Kind: policy.NameEmptyAfterSanitizing}) {
		t.Fatal(err)
	}
}

func TestPercentSequencesAreNeverDecoded(t *testing.T) {
	table(t, [][2]string{
		{"..%2F..%2Fetc%2Fpasswd", "%2F..%2Fetc%2Fpasswd"},
		{"%2e%2e%2f%2e%2e%2fx", "%2e%2e%2f%2e%2e%2fx"},
		{"%5c..%5cx", "%5c..%5cx"},
		{"x%00.txt", "x%00.txt"},
	})
}

func TestWindowsDeviceNamesAndStreams(t *testing.T) {
	table(t, [][2]string{
		{"CON", "_CON"}, {"con", "_con"}, {"cOn.TXT", "_cOn.TXT"}, {"NUL.tar.gz", "_NUL.tar.gz"},
		{"PRN ", "_PRN"}, {"AUX .txt", "_AUX .txt"}, {"COM1", "_COM1"}, {"COM0.log", "_COM0.log"},
		{"lpt9.log", "_lpt9.log"}, {"COM\u00B9.txt", "_COM\u00B9.txt"}, {"LPT\u00B2", "_LPT\u00B2"},
		{"CONIN$", "_CONIN$"}, {"CONOUT$.txt", "_CONOUT$.txt"}, {"C\u200BON", "_CON"},
		{"\uFF23ON", "\uFF23ON"}, {"COM\u2074", "COM\u2074"}, {"COM10", "COM10"}, {"CON-", "CON-"},
		// Stems compare ignoring ASCII case only. U+0131 (dotless i) upper-cases
		// to I under Unicode rules, but "conın$" is not "CONIN$".
		{"conin$", "_conin$"}, {"con\u0131n$", "con\u0131n$"},
		{"file.txt:Zone.Identifier", "file.txt_Zone.Identifier"},
		{"file.txt::$DATA", "file.txt__$DATA"}, {"file.txt:stream:$DATA", "file.txt_stream_$DATA"},
		{"x. .", "x"}, {"x.exe ", "x.exe"}, {"x.exe. . ", "x.exe"},
	})
}

func TestBidirectionalAndInvisibleCharacters(t *testing.T) {
	table(t, [][2]string{
		{"invoice\u202Efdp.exe", "invoicefdp.exe"}, {"\u202Etxt.exe", "txt.exe"},
		{"a\u2066b\u2069c", "abc"}, {"a\u200B\u200C\u200Db", "ab"}, {"\uFEFFname", "name"},
		{"na\u00ADme", "name"}, {"a\U000E0041\U000E007Fb", "ab"}, {"x\u2028y\u2029z", "xyz"},
		{"\u200B.hidden", "hidden"}, {".\u200B.\u200B/x", "x"}, {"a\uFFF9b\uFFFB", "ab"},
	})
}

func TestLookAlikeSeparatorsBecomeUnderscores(t *testing.T) {
	table(t, [][2]string{
		{"..\u2215..\u2215x", "_.._x"}, {"a\u2044b", "a_b"}, {"a\u29F8b", "a_b"},
		{"a\uFF0Fb", "a_b"}, {"a\uFF3Cb", "a_b"}, {"a\uFE68b", "a_b"},
		{"\uFF0E\uFF0E\uFF0Fx", "\uFF0E\uFF0E_x"},
	})
}

func TestControlCharactersAndNULAreRemoved(t *testing.T) {
	table(t, [][2]string{
		{"a\x00.txt", "a.txt"}, {"x.txt\x00.exe", "x.txt.exe"}, {"a\r\nb", "ab"}, {"a\tb", "ab"},
		{"\x1b[31mred", "[31mred"}, {"a\x7fb", "ab"}, {"\xc2\x85line", "line"}, {"name\x00", "name"},
	})
}

func TestInvalidUTF8CannotSmuggleASeparator(t *testing.T) {
	// Overlong encodings of / and . must not decode to ASCII.
	got := accepted(t, "..\xc0\xaf..\xc0\xafetc")
	if strings.Contains(got, "/") || got != "\uFFFD\uFFFD..\uFFFD\uFFFDetc" {
		t.Fatalf("%+q", got)
	}
	table(t, [][2]string{
		{"\xc0\xae\xc0\xae", "\uFFFD\uFFFD\uFFFD\uFFFD"}, {"\xff\xfe", "\uFFFD\uFFFD"},
		{"a\x80b", "a\uFFFDb"}, {"\xed\xa0\x80", "\uFFFD\uFFFD\uFFFD"},
	})
}

func TestLeadingDotsDashesAndSpaces(t *testing.T) {
	table(t, [][2]string{
		{".bashrc", "bashrc"}, {"..hidden", "hidden"}, {"-rf", "rf"}, {"--help", "help"},
		{"- - x", "x"}, {" .x", "x"}, {"x.", "x"}, {"x ", "x"}, {"x. ", "x"}, {"-", ""},
		{"--", ""}, {".", ""}, {"..", ""}, {" ", ""}, {"  .  ", ""},
	})
}

func TestReservedSuffixesCannotBeForged(t *testing.T) {
	for _, in := range []string{"a.xdccpart", "a.XDCCMETA", "dir/a.xdccmeta.tmp", "a.xdcc\u200Bpart", "a.xdccpart..", "a.xdccpart \u200B ", "a.xdcc\u00ADmeta.t\u200Dmp"} {
		if k := refusal([]byte(in)); k != policy.NameReservedSuffix {
			t.Errorf("%+q: %v", in, k)
		}
	}
	for _, in := range []string{"a.xdccpart.bin", "xdccpart", "a.xdccmeta2", "a.xdccmeta.tmp.old"} {
		if got := accepted(t, in); got != in {
			t.Errorf("%+q", got)
		}
	}
}

func TestNormalisationCannotReopenAHole(t *testing.T) {
	table(t, [][2]string{
		// U+212A KELVIN SIGN is K after NFC, so the stem rule must see K.
		{"\u212A", "K"},
		// U+037E is an ordinary semicolon after NFC, which is allowed.
		{"a\u037Eb", "a;b"},
		// A removable character between a base and a mark hides a composition.
		{"e\u200B\u0301", "\u00E9"},
		{"e\u00AD\u200B\u0301", "\u00E9"},
		// U+226E is the composed form of < and U+0338, and is not a <.
		{"<\u0338", "\u226E"},
	})
}

func TestLongNamesAreCutAndStillSafe(t *testing.T) {
	if got := accepted(t, strings.Repeat("a", 512)); len(got) != 200 {
		t.Fatal(len(got))
	}
	got := accepted(t, strings.Repeat("b", 500)+".mkv")
	if len(got) != 200 || !strings.HasSuffix(got, "b.mkv") {
		t.Fatal(got)
	}
	if got := accepted(t, strings.Repeat("c", 199)+"."+strings.Repeat("d", 50)); got != strings.Repeat("c", 199) {
		t.Fatal(got)
	}
	if got := accepted(t, strings.Repeat("\U0001F600", 128)); len(got) != 200 {
		t.Fatal(len(got))
	}
	if k := refusal(bytes.Repeat([]byte("a"), 513)); k != policy.NameTooLong {
		t.Fatal(k)
	}
	if k := refusal(nil); k != policy.NameEmpty {
		t.Fatal(k)
	}
}

func TestCollisionsAreExpectedAndDocumented(t *testing.T) {
	for _, pair := range [][2]string{{"a?b", "a*b"}, {"CON", "_CON"}, {"../x", "x"}, {".x", "x"}} {
		if accepted(t, pair[0]) != accepted(t, pair[1]) {
			t.Errorf("%v", pair)
		}
	}
}

func TestOrdinaryNamesAreUntouched(t *testing.T) {
	for _, name := range []string{
		"Some.Show.S01E02.1080p.WEB-DL.x264-GRP.mkv", "[Group] Title - 01 (1080p) [ABCD1234].mkv",
		"archive.tar.gz", "\u540D\u524D.bin", "caf\u00E9.txt", "a b  c.txt", "100%.txt", "x_y-z.v1.2.3",
	} {
		if got := accepted(t, name); got != name {
			t.Errorf("%+q -> %+q", name, got)
		}
	}
}
