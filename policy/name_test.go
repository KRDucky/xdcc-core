// SPDX-License-Identifier: GPL-3.0-or-later

package policy

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/KRDucky/xdcc-core/proto"
	"golang.org/x/text/unicode/norm"
)

// nfcCapacity is the Rust bound on the bytes NFC can produce from text: three
// bytes per input byte, except U+FFFD, which maps to itself.
func nfcCapacity(text string) int {
	n := 0
	for _, r := range text {
		if r == utf8.RuneError {
			n += 3
		} else {
			n += 3 * utf8.RuneLen(r)
		}
	}
	return n
}

func TestTheNFCReservationIsNeverExceeded(t *testing.T) {
	if nfcCapacity("\U0001D160") != 12 || nfcCapacity("\uFFFD") != 3 || nfcCapacity("a\u00E9") != 9 {
		t.Fatal("capacity formula")
	}
	var buf []byte
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		text := strings.Repeat(string(r), 3)
		buf = appendNFC(buf[:0], []byte(text))
		if len(buf) > nfcCapacity(text) {
			t.Fatalf("U+%04X", r)
		}
	}
}

func TestLossyDecodingMatchesTheRustAlgorithm(t *testing.T) {
	// Vectors whose Rust String::from_utf8_lossy output is known.
	cases := []struct{ in, want string }{
		{"\xf0\x90\x80", "\uFFFD"},
		{"\xed\xa0\x80", "\uFFFD\uFFFD\uFFFD"},
		{"\xf4\x90\x80\x80", "\uFFFD\uFFFD\uFFFD\uFFFD"},
		{"a\xe2\x82", "a\uFFFD"},
		{"a\xe2\x82b", "a\uFFFDb"},
		{"\xc0\xaf", "\uFFFD\uFFFD"},
		{"\xff\xfe", "\uFFFD\uFFFD"},
		{"\xe0\x80\x80", "\uFFFD\uFFFD\uFFFD"},
		{"\xe0\xa0", "\uFFFD"},
		{"\xf0\x80", "\uFFFD\uFFFD"},
		{"\xf1\x80\x80\xc3\xa9", "\uFFFD\u00E9"},
		{"\xc3", "\uFFFD"},
		{"ok", "ok"},
	}
	for _, c := range cases {
		if got := string(decodeLossy([]byte(c.in))); got != c.want {
			t.Errorf("%q: got %q want %q", c.in, got, c.want)
		}
	}
	// Every two-byte pair, alone and after a prefix: the output is valid UTF-8,
	// valid input passes through, and each U+FFFD covers at least one byte.
	for first := 0; first < 256; first++ {
		for second := 0; second < 256; second++ {
			for _, in := range [][]byte{{byte(first), byte(second)}, {'a', byte(first), byte(second), 0xE2, 0x82}} {
				got := string(decodeLossy(in))
				if !utf8.ValidString(got) {
					t.Fatalf("%x: invalid output", in)
				}
				if utf8.Valid(in) && got != string(in) {
					t.Fatalf("%x: valid input changed", in)
				}
				if strings.Count(got, "\uFFFD") > len(in) {
					t.Fatalf("%x: too many replacements", in)
				}
			}
		}
	}
}

func clean(t *testing.T, input string) string {
	t.Helper()
	name, err := SafeNameFromBytes([]byte(input))
	if err != nil {
		t.Fatalf("%q refused: %v", input, err)
	}
	return name.String()
}

func refused(t *testing.T, input string) NameRefusalKind {
	t.Helper()
	_, err := SafeNameFromBytes([]byte(input))
	var r NameRefusal
	if !errors.As(err, &r) {
		t.Fatalf("%q: not refused: %v", input, err)
	}
	return r.Kind
}

func TestPlainNamesPassUnchanged(t *testing.T) {
	for _, name := range []string{"file.txt", "a", "My Show - 01 [1080p].mkv", "名前.bin", "a b.tar.gz", "x_y-z"} {
		if got := clean(t, name); got != name {
			t.Errorf("%q -> %q", name, got)
		}
	}
}

func TestDirectoryPartsAreDropped(t *testing.T) {
	cases := [][2]string{
		{"../../.ssh/authorized_keys", "authorized_keys"},
		{"..\\..\\windows\\system32\\x.dll", "x.dll"},
		{"/etc/passwd", "passwd"},
		{"C:\\Users\\x\\y.txt", "y.txt"},
		{"a/b\\c/d.txt", "d.txt"},
		{"dir/..", ""},
	}
	for _, c := range cases {
		if c[1] == "" {
			if k := refused(t, c[0]); k != NameEmptyAfterSanitizing {
				t.Errorf("%q: %v", c[0], k)
			}
		} else if got := clean(t, c[0]); got != c[1] {
			t.Errorf("%q -> %q", c[0], got)
		}
	}
	for _, in := range []string{"a/", "a\\", "/", "..", "...", ".", "../"} {
		if k := refused(t, in); k != NameEmptyAfterSanitizing {
			t.Errorf("%q: %v", in, k)
		}
	}
}

func TestControlsAndInvisiblesAreRemoved(t *testing.T) {
	if got := clean(t, "a\x00b\x07c\td\ne"); got != "abcde" {
		t.Fatal(got)
	}
	if got := clean(t, "a\x7fb\u0085c\u009fd"); got != "abcd" {
		t.Fatal(got)
	}
	for _, c := range []rune{0xAD, 0x34F, 0x61C, 0x180E, 0x200B, 0x200F, 0x2028, 0x202A, 0x202E, 0x2060, 0x2064, 0x2066, 0x2069, 0xFEFF, 0xFFF9, 0xFFFB, 0xE0000, 0xE0041, 0xE007F} {
		if got := clean(t, "a"+string(c)+"b"); got != "ab" {
			t.Errorf("%X: %q", c, got)
		}
	}
	// Format, default-ignorable and variation-selector characters beyond the
	// original list are removed too (GO_PORT.md GD-11).
	for _, c := range []rune{0x115F, 0x1160, 0x17B4, 0x180B, 0x2065, 0x206A, 0x206F, 0x3164, 0xFE0F, 0xFFA0, 0xFFF8,
		0x1BCA0, 0x1D173, 0xE0080, 0xE0100, 0xE01EF} {
		if got := clean(t, "a"+string(c)+"b"); got != "ab" {
			t.Errorf("%X: %q", c, got)
		}
	}
	// Neighbours of the ranges stay.
	for _, c := range []rune{0xAE, 0x34E, 0x2010, 0x200A, 0x2070, 0xFFFC, 0xE1000} {
		want := "a" + string(c) + "b"
		if got := clean(t, want); got != want {
			t.Errorf("%X: %q", c, got)
		}
	}
}

func TestForbiddenCharactersBecomeUnderscores(t *testing.T) {
	cases := [][2]string{
		{"a<b>c:d\"e|f?g*h", "a_b_c_d_e_f_g_h"},
		{"a\u2044b\u2215c\u29F8d\uFF0Fe\uFF3Cf\uFE68g", "a_b_c_d_e_f_g"},
		// Colon covers alternate data streams and drive forms.
		{"f.txt:stream", "f.txt_stream"},
		{"f.txt::$DATA", "f.txt__$DATA"},
		{"C:x", "C_x"},
	}
	for _, c := range cases {
		if got := clean(t, c[0]); got != c[1] {
			t.Errorf("%q -> %q", c[0], got)
		}
	}
	if clean(t, "a?b") != clean(t, "a*b") {
		t.Fatal("collision expected")
	}
}

func TestLeadingAndTrailingJunkIsStripped(t *testing.T) {
	cases := [][2]string{
		{".hidden", "hidden"}, {"..x", "x"}, {"-rf", "rf"}, {"--option.txt", "option.txt"},
		{" . - name", "name"}, {"name. . ", "name"}, {"name.", "name"}, {"a-", "a-"}, {".-.a.-.", "a.-"},
	}
	for _, c := range cases {
		if got := clean(t, c[0]); got != c[1] {
			t.Errorf("%q -> %q", c[0], got)
		}
	}
	for _, in := range []string{"   ", "-.- "} {
		if k := refused(t, in); k != NameEmptyAfterSanitizing {
			t.Errorf("%q: %v", in, k)
		}
	}
}

func TestReservedStemsGetAPrefix(t *testing.T) {
	for _, stem := range []string{"CON", "con", "Prn", "AUX", "nul", "COM0", "com9", "LPT1", "lpt0", "COM\u00B9", "com\u00B2", "LPT\u00B3", "CONIN$", "conout$"} {
		for _, suffix := range []string{"", ".txt", " .txt"} {
			if got := clean(t, stem+suffix); got != "_"+stem+suffix {
				t.Errorf("%q -> %q", stem+suffix, got)
			}
		}
	}
	for _, fine := range []string{"COM10", "CONS", "COM", "LPT", "COM\u2074", "XCON", "NULL", "AUX2", "_CON", "CON-1"} {
		if got := clean(t, fine); got != fine {
			t.Errorf("%q -> %q", fine, got)
		}
	}
	cases := [][2]string{{".CON", "_CON"}, {"C\u200BON", "_CON"}, {"CON.tar.gz", "_CON.tar.gz"}, {"a.CON", "a.CON"}}
	for _, c := range cases {
		if got := clean(t, c[0]); got != c[1] {
			t.Errorf("%q -> %q", c[0], got)
		}
	}
}

func TestReservedSuffixesAreRefusedInAnyCase(t *testing.T) {
	for _, name := range []string{"a.xdccpart", "a.xdccmeta", "a.xdccmeta.tmp", "a.XDCCPART", "a.XdccMeta", "a.xdccMETA.TMP", "a.b.xdccpart", "a.xdccpart. ", "a.xdccpart.", "a.xdcc\u200Bpart"} {
		if k := refused(t, name); k != NameReservedSuffix {
			t.Errorf("%q: %v", name, k)
		}
	}
	for _, fine := range []string{"a.xdccpart.txt", "xdccpart", "a_xdccmeta", "a.xdccmetax", "a.xdccpar", "a.xdccmeta.tmp2"} {
		if got := clean(t, fine); got != fine {
			t.Errorf("%q -> %q", fine, got)
		}
	}
}

func TestUnicodeIsNormalisedFirst(t *testing.T) {
	cases := [][2]string{
		{"e\u0301", "\u00E9"},
		// U+212A KELVIN SIGN becomes K, and U+037E becomes an ordinary semicolon.
		{"\u212A", "K"},
		{"a\u037Eb", "a;b"},
		// Removal joins a composable pair, which a later pass then composes.
		{"e\u200B\u0301", "\u00E9"},
		{"e\u00AD\u0301x", "\u00E9x"},
	}
	for _, c := range cases {
		if got := clean(t, c[0]); got != c[1] {
			t.Errorf("%q -> %q", c[0], got)
		}
	}
}

func TestLongNamesKeepAShortExtension(t *testing.T) {
	name := clean(t, strings.Repeat("a", 300)+".txt")
	if len(name) != MaxOutput || !strings.HasSuffix(name, "a.txt") {
		t.Fatal(name)
	}
	if got := clean(t, strings.Repeat("\u00E9", 150)); got != strings.Repeat("\u00E9", 100) {
		t.Fatal(got)
	}
	if got := clean(t, strings.Repeat("\u4e2d", 100)); len(got) != 198 {
		t.Fatal(len(got))
	}
	// An extension over the limit counts as stem.
	if got := clean(t, "x."+strings.Repeat("e", 300)); len(got) != MaxOutput || !strings.HasPrefix(got, "x.eee") {
		t.Fatal(got)
	}
	edge := clean(t, strings.Repeat("a", 300)+"."+strings.Repeat("e", MaxExtension-1))
	if len(edge) != MaxOutput || !strings.HasSuffix(edge, "."+strings.Repeat("e", MaxExtension-1)) {
		t.Fatal(edge)
	}
	over := clean(t, strings.Repeat("a", 300)+"."+strings.Repeat("e", MaxExtension))
	if len(over) != MaxOutput || (strings.HasSuffix(over, "e") && !strings.Contains(over, ".")) {
		t.Fatal(over)
	}
	if got := truncate([]byte("." + strings.Repeat("a", 300))); len(got) != MaxOutput {
		t.Fatal(len(got))
	}
	if got := truncate([]byte(strings.Repeat("a", MaxOutput))); len(got) != MaxOutput {
		t.Fatal(len(got))
	}
}

func TestTruncationThatExposesADotIsSettledByALaterPass(t *testing.T) {
	want := strings.Repeat("a", 199)
	if got := clean(t, want+"."+strings.Repeat("b", 50)); got != want {
		t.Fatal(got)
	}
	if got := clean(t, want+" "+strings.Repeat("b", 50)); got != want {
		t.Fatal(got)
	}
}

func TestTruncationThatExposesAReservedSuffixIsRefusedByALaterPass(t *testing.T) {
	name := strings.Repeat("x", MaxOutput-9) + ".xdccmeta" + strings.Repeat("z", 40)
	if k := refused(t, name); k != NameReservedSuffix {
		t.Fatal(k)
	}
}

func TestAPrefixThatPassesTheLimitIsCutAgain(t *testing.T) {
	if got := clean(t, "CON"+strings.Repeat("a", 300)); len(got) != MaxOutput {
		t.Fatal(len(got))
	}
	got := clean(t, "CON."+strings.Repeat("e", MaxOutput))
	if len(got) != MaxOutput || !strings.HasPrefix(got, "_CON.") {
		t.Fatal(got)
	}
}

func TestSizeLimitsApplyToTheInput(t *testing.T) {
	if _, err := SafeNameFromBytes(nil); err != (NameRefusal{NameEmpty}) {
		t.Fatal(err)
	}
	if _, err := SafeNameFromBytes(make([]byte, MaxInput+1)); err != (NameRefusal{NameTooLong}) {
		t.Fatal(err)
	}
	if got := clean(t, strings.Repeat("a", MaxInput)); len(got) != MaxOutput {
		t.Fatal(len(got))
	}
	if got := clean(t, strings.Repeat("\xff", MaxInput)); len(got) != 198 {
		t.Fatal(len(got))
	}
}

func TestInvalidUTF8BecomesTheReplacementCharacter(t *testing.T) {
	if got := clean(t, "\xffa"); got != "\uFFFDa" {
		t.Fatal(got)
	}
	if got := clean(t, "a\xc3"); got != "a\uFFFD" {
		t.Fatal(got)
	}
}

func TestPercentSequencesStayLiteral(t *testing.T) {
	if got := clean(t, "..%2F..%2Fetc%2Fpasswd"); got != "%2F..%2Fetc%2Fpasswd" {
		t.Fatal(got)
	}
	if got := clean(t, "a%5Cb%00c"); got != "a%5Cb%00c" {
		t.Fatal(got)
	}
}

func TestWireNamesUseTheUnquotedBytes(t *testing.T) {
	cases := [][2]string{{"\"../my file.txt\"", "my file.txt"}, {"x.bin", "x.bin"}, {"\" lead\"", "lead"}}
	for _, c := range cases {
		wire, err := proto.NewWireName([]byte(c[0]))
		if err != nil {
			t.Fatal(err)
		}
		name, err := SafeNameFromWire(wire)
		if err != nil || name.String() != c[1] {
			t.Fatalf("%q: %q %v", c[0], name, err)
		}
	}
	if _, err := SafeNameFromWire(proto.WireName{}); err != (NameRefusal{NameEmpty}) {
		t.Fatalf("zero wire name: %v", err)
	}
}

func TestResultsAreValidAndSanitisingThemAgainChangesNothing(t *testing.T) {
	for _, in := range []string{"../x", "CON", "a\u200Bb", "e\u200B\u0301", "\u212A.txt", "x ", "..a.."} {
		once, err := SafeNameFromBytes([]byte(in))
		if err != nil || !isValidSafeName(once.Bytes()) {
			t.Fatalf("%q: %v", in, err)
		}
		twice, err := SafeNameFromBytes(once.Bytes())
		if err != nil || twice != once {
			t.Fatalf("%q: %q then %q", in, once, twice)
		}
	}
}

func TestANameWithNothingVisibleIsRefused(t *testing.T) {
	for _, in := range []string{"\u3164", "\u115F\u1160", "\u00A0", "\u3000", "\u2003\uFE0F", "a\u3164/\u3000 \u00A0", "\uFFA0.\u3000"} {
		if _, err := SafeNameFromBytes([]byte(in)); err != (NameRefusal{NameEmptyAfterSanitizing}) {
			t.Errorf("%+q: %v", in, err)
		}
	}
	// White space next to a visible character is kept.
	for _, in := range []string{"a\u3000b", "\u00A0x", "x\u2003"} {
		if got := clean(t, in); got != in {
			t.Errorf("%+q: %+q", in, got)
		}
	}
}

func TestCollisionsAreReal(t *testing.T) {
	for _, pair := range [][2]string{{"a?b", "a*b"}, {"CON", "_CON"}, {"../x", "x"}} {
		if clean(t, pair[0]) != clean(t, pair[1]) {
			t.Errorf("%q vs %q", pair[0], pair[1])
		}
	}
}

func TestTheValidityPredicateRejectsEachFailure(t *testing.T) {
	for _, bad := range []string{"", "a/b", "a\\b", "a\x00", "a<", "a:b", ".a", " a", "-a", "a.", "a ", "CON", "con.txt", "a.xdccpart", "e\u0301", "\u200B", "\u3164", "\u3000", "a\uFE0F", "\u00A0\u2003", strings.Repeat("a", MaxOutput+1)} {
		if isValidSafeName([]byte(bad)) {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, good := range []string{"a", "_CON", "a.b", "\u00E9", "COM10"} {
		if !isValidSafeName([]byte(good)) {
			t.Errorf("%q refused", good)
		}
	}
}

func TestDisplayAndBytesMatch(t *testing.T) {
	name, _ := SafeNameFromBytes([]byte("x.bin"))
	if name.String() != "x.bin" || string(name.Bytes()) != "x.bin" || name.IsZero() {
		t.Fatal(name)
	}
	var zero SafeName
	if !zero.IsZero() || zero.String() != "" || zero.Bytes() != nil {
		t.Fatal("zero SafeName")
	}
}

func TestRefusalTextsMatchRust(t *testing.T) {
	want := map[NameRefusalKind]string{
		NameEmpty:                "empty filename",
		NameTooLong:              "filename is too long",
		NameEmptyAfterSanitizing: "nothing is left of the filename",
		NameReservedSuffix:       "filename uses a reserved suffix",
		NameUnstable:             "filename did not settle",
	}
	for k, text := range want {
		if (NameRefusal{k}).Error() != text {
			t.Errorf("%v", k)
		}
	}
}

// Long runs of combining marks are plain NFC here, not x/text's stream-safe
// form, which would insert U+034F and so make the name unstable.
func TestLongMarkRunsAreNotStreamSafeSegmented(t *testing.T) {
	in := "a" + strings.Repeat("\u0301", 255)
	got := clean(t, in)
	if strings.ContainsRune(got, 0x34F) || !strings.HasPrefix(got, "\u00E1") || len(got) != 200 {
		t.Fatalf("%q", got)
	}
	if !norm.NFC.IsNormalString(got[:20]) {
		t.Fatal("prefix is not NFC")
	}
}

func TestTruncationKeepsCombiningSequencesAndFlagsWhole(t *testing.T) {
	a := func(n int) string { return strings.Repeat("a", n) }
	de, fr := "\U0001F1E9\U0001F1EA", "\U0001F1EB\U0001F1F7"
	marks := func(n int) string { return strings.Repeat("́", n) }
	cases := []struct{ label, in, want string }{
		// U+0302 would be cut off, turning e-acute-circumflex into e-acute.
		{"mark at the cut", a(197) + "é̂zzzz", a(197)},
		{"mark at the cut, extension kept", a(193) + "é̂zzzzzz.txt", a(193) + ".txt"},
		{"flag split by the cut", a(196) + de + "z", a(196)},
		{"second flag split", a(188) + de + fr + "z", a(188) + de},
		{"flags end at the cut", a(184) + de + fr + "z", a(184) + de + fr},
		{"base ends at the cut", a(198) + "é̂", a(198)},
		// A run of more marks than anyone reads is cut on a character
		// boundary, as before.
		{"over-long mark run", a(100) + "b" + marks(60), a(100) + "b" + marks(49)},
		{"nothing before the cluster", "b" + marks(120), "b" + marks(99)},
	}
	for _, c := range cases {
		got := clean(t, c.in)
		if got != c.want {
			t.Errorf("%s: got %d bytes %+q, want %d bytes", c.label, len(got), got[max(0, len(got)-12):], len(c.want))
		}
		if !isValidSafeName([]byte(got)) || clean(t, got) != got {
			t.Errorf("%s: result not stable", c.label)
		}
	}
}
