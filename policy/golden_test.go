// SPDX-License-Identifier: GPL-3.0-or-later

package policy_test

// Differential replay of the Rust golden vectors (docs/GO_PORT.md §2).
//
// tests/golden_export_policy.rs (Rust, removed in G0) ran the Rust policy API and wrote
// testdata/golden/*.jsonl. Every line is replayed here and must give an
// identical result, except name lines that differ only because of GD-1 or
// GD-11 below.
//
// Formats (bytes are lower-case hex):
//
// policy_name.jsonl
//
//	{"src":"bytes","in":H,"ok":H}         SafeNameFromBytes(in) gives ok
//	{"src":"bytes","in":H,"err":K}        ... or refuses with the Rust kind K
//	{"src":"wire","in":H,"ok"|"err":..}   NewWireName(in), then SafeNameFromWire
//	{"src":"wire","in":H,"wire_err":true} NewWireName(in) refused
//	{"src":"range","lo":N,"hi":N,...}     input is the scalars lo..=hi in order,
//	                                      skipping surrogates; "ok":"=" means
//	                                      the output equals the input
//
// policy_unicode.jsonl: a version line, then for every scalar (except Hangul
// syllables) whose Unicode 18 combining class is non-zero or whose NFD or NFC is
// not itself: {"cp":N,"ccc":N,"nfd":H,"nfc":H}.
//
// policy_net.jsonl
//
//	{"op":"prefix","addr":H,"len":N,"ok":{"addr":H,"len":N,"empty":B}} or "err":K
//	{"op":"policy","deny":N,"allow":N,"ok":true} or "err":K  (N copies of 8.8.8.8/32)
//	{"op":"check","cfg":{"p":B,"l":B,"allow":[[H,N]..],"deny":[[H,N]..]},
//	 "addr":H,"port":N,"ok":H}  or "err":{"k":K,"c":CLASS,"e":B}
//
// An address is 4 bytes (IPv4) or 16 bytes (IPv6, kept as IPv6 even if mapped).
//
// policy_rate.jsonl
//
//	{"cfg":{"b":N,"w":NANOS,"k":N},"slots":N}  or "err":K
//	{"cfg":..,"slots":N,"ops":[["c",NICK,MS] | ["m",MAPPING]..],"out":"ALS.."}
//
// out has one letter per check: A allowed, L limited, S limited-shared. The
// limiter uses the FNV fingerprint of the Rust tests (policy.FNV).
//
// policy_limits.jsonl: {"cfg":[15 numbers in LimitsConfig field order, the
// window in nanoseconds],"ok":{"b":N,"w":NANOS,"k":N}} or "err":TEXT.

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/KRDucky/xdcc-core/internal/golden"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/KRDucky/xdcc-core/policy"
	"github.com/KRDucky/xdcc-core/proto"
)

// gd1 is the GD-1 allowlist: the scalars whose normalisation data differs
// between the Rust tables (Unicode 18.0.0) and x/text (Unicode 17.0.0). All 34
// were assigned in Unicode 18 as combining marks with a non-zero canonical
// combining class; Unicode 17 has them unassigned, so x/text gives them class
// 0 and treats them as starters. None has a decomposition, and no composition
// changed. TestUnicodeDifferencesAreExactlyGD1 derives this set from
// policy_unicode.jsonl and fails if it changes.
//
// Effect: alone, or next to starters only, these characters sanitise the same.
// Next to other combining marks they are reordered differently, and between a
// base and a later mark they block (Go) or do not block (Rust) composition, so
// the NFC result, and so the SafeName, can differ.
var gd1 = [][2]rune{
	{0x05C8, 0x05C9},
	{0x1ADE, 0x1ADF},
	{0x1AEC, 0x1AF0},
	{0x10ECB, 0x10ECF},
	{0x10EF0, 0x10EF9},
	{0x1D127, 0x1D128},
	{0x1D250, 0x1D252},
	{0x1D25B, 0x1D25C},
	{0x1D25F, 0x1D25F},
	{0x1D280, 0x1D281},
}

func inGD1(r rune) bool {
	for _, span := range gd1 {
		if r >= span[0] && r <= span[1] {
			return true
		}
	}
	return false
}

func hasGD1(b []byte) bool {
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		if inGD1(r) {
			return true
		}
		b = b[n:]
	}
	return false
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decode(t *testing.T, line []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(line, v); err != nil {
		t.Fatalf("%s: %v", line, err)
	}
}

// ---------------------------------------------------------------- unicode

type unicodeLine struct {
	Version string
	Cp      *rune
	Ccc     uint8
	Nfd     string
	Nfc     string
}

func TestUnicodeDifferencesAreExactlyGD1(t *testing.T) {
	seen := map[rune]bool{}
	var diff []rune
	i := -1
	for line := range golden.Lines(t, "policy_unicode.jsonl") {
		i++
		var l unicodeLine
		decode(t, line, &l)
		if i == 0 {
			if l.Version != "18.0.0" {
				t.Fatalf("Rust tables are %q", l.Version)
			}
			continue
		}
		r := *l.Cp
		seen[r] = true
		d := string(policy.AppendDecomposed(nil, r))
		n := string(policy.AppendNFC(nil, string(r)))
		if string(unhex(t, l.Nfd)) != d || string(unhex(t, l.Nfc)) != n {
			t.Errorf("U+%04X: decomposition or composition differs", r)
		}
		if policy.CombiningClass(r) != l.Ccc {
			diff = append(diff, r)
		}
	}
	// A scalar Go treats as non-trivial must be in the Rust list too.
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if (r >= 0xD800 && r <= 0xDFFF) || (r >= 0xAC00 && r <= 0xD7A3) || seen[r] {
			continue
		}
		if policy.CombiningClass(r) != 0 || string(policy.AppendDecomposed(nil, r)) != string(r) {
			t.Errorf("U+%04X is non-trivial only in Go", r)
		}
	}
	count := 0
	for _, span := range gd1 {
		count += int(span[1]-span[0]) + 1
	}
	if len(diff) != count {
		t.Fatalf("%d scalars differ, GD-1 lists %d: %U", len(diff), count, diff)
	}
	for _, r := range diff {
		if !inGD1(r) {
			t.Errorf("U+%04X differs but is not in GD-1", r)
		}
	}
	t.Logf("GD-1: %d scalars differ in combining class only", len(diff))
}

// ---------------------------------------------------------------- names

type nameLine struct {
	Src     string
	In      string
	Lo, Hi  rune
	Ok      *string
	Err     *string
	WireErr bool `json:"wire_err"`
}

func nameOutcome(name policy.SafeName, err error) (ok string, kind string) {
	if err != nil {
		var r policy.NameRefusal
		if !errors.As(err, &r) {
			return "", "not a NameRefusal: " + err.Error()
		}
		return "", r.Kind.String()
	}
	return name.String(), ""
}

func TestGoldenNames(t *testing.T) {
	var passed, skipped, skippedCut, skipped11, skipped12 int
	var skippedScalars = map[rune]bool{}
	for line := range golden.Lines(t, "policy_name.jsonl") {
		var l nameLine
		decode(t, line, &l)
		var input []byte
		if l.Src == "range" {
			var sb strings.Builder
			for r := l.Lo; r <= l.Hi; r++ {
				if r < 0xD800 || r > 0xDFFF {
					sb.WriteRune(r)
				}
			}
			input = []byte(sb.String())
		} else {
			input = unhex(t, l.In)
		}
		var gotOk, gotErr string
		switch l.Src {
		case "bytes", "range":
			gotOk, gotErr = nameOutcome(policy.SafeNameFromBytes(input))
		case "wire":
			wire, err := proto.NewWireName(input)
			if l.WireErr {
				if err == nil {
					t.Errorf("%s: NewWireName accepted", line)
				}
				passed++
				continue
			}
			if err != nil {
				t.Errorf("%s: NewWireName refused: %v", line, err)
				continue
			}
			gotOk, gotErr = nameOutcome(policy.SafeNameFromWire(wire))
		default:
			t.Fatalf("unknown src %q", l.Src)
		}
		var wantOk, wantErr string
		if l.Err != nil {
			wantErr = *l.Err
		} else if *l.Ok == "=" {
			wantOk = string(input)
		} else {
			wantOk = string(unhex(t, *l.Ok))
		}
		if gotOk == wantOk && gotErr == wantErr {
			passed++
			continue
		}
		if hasGD1(input) {
			// GD-1 changes only combining classes, so it can reorder marks and
			// block or unblock a composition, which can also move a cut at
			// MaxOutput. It cannot change which characters are kept, or refuse
			// a name. Anything else is a real difference.
			problem, cut := gd1Explains(gotOk, gotErr, wantOk, wantErr)
			if problem != "" {
				t.Errorf("%.300s\n  %s\n  got ok=%+q err=%q\n want ok=%+q err=%q", line, problem, gotOk, gotErr, wantOk, wantErr)
				continue
			}
			skipped++
			if cut {
				skippedCut++
			}
			for _, r := range string(input) {
				if inGD1(r) {
					skippedScalars[r] = true
				}
			}
			continue
		}
		if gd12Explains(gotOk, gotErr, wantOk, wantErr) {
			skipped12++
			continue
		}
		if gd11Applies(input, wantOk) {
			if problem := gd11Explains(gotOk, gotErr, wantOk, wantErr); problem != "" {
				t.Errorf("%.300s\n  GD-11: %s\n  got ok=%+q err=%q\n want ok=%+q err=%q", line, problem, gotOk, gotErr, wantOk, wantErr)
				continue
			}
			skipped11++
			continue
		}
		t.Errorf("%.300s\n  got ok=%+q err=%q\n want ok=%+q err=%q", line, gotOk, gotErr, wantOk, wantErr)
	}
	t.Logf("names: %d lines identical, %d skipped under GD-1 (%d near the length cut; scalars %U), %d under GD-11, %d under GD-12",
		passed, skipped, skippedCut, keys(skippedScalars), skipped11, skipped12)
}

// gd11Applies reports a line that GD-11 can change: its input holds a
// character Go removes and Rust kept, or Rust's result shows nothing visible.
func gd11Applies(input []byte, wantOk string) bool {
	if strings.ContainsFunc(string(input), gd11Removed) {
		return true
	}
	return wantOk != "" && strings.TrimFunc(wantOk, func(r rune) bool { return unicode.Is(unicode.White_Space, r) }) == ""
}

// gd11Explains reports "" if a difference is exactly GD-11: Go's result is
// what Go makes of Rust's result once the characters only Go removes are
// deleted from it. So the removal, and what it exposes (a dot or space to
// strip, a reserved stem or suffix, a composable pair, a name with nothing
// visible), is the only difference. No allowance is made near the length cut:
// none is needed by the vectors, so none is granted.
func gd11Explains(gotOk, gotErr, wantOk, wantErr string) string {
	if wantErr != "" {
		return "Rust refused, so removing more cannot explain a difference"
	}
	stripped := strings.Map(func(r rune) rune {
		if gd11Removed(r) {
			return -1
		}
		return r
	}, wantOk)
	expectOk, expectErr := "", policy.NameEmptyAfterSanitizing.String()
	if stripped != "" {
		expectOk, expectErr = nameOutcome(policy.SafeNameFromBytes([]byte(stripped)))
	}
	if gotOk == expectOk && gotErr == expectErr {
		return ""
	}
	return "not explained by the wider removal: expected ok=" + strconv.Quote(expectOk) + " err=" + expectErr
}

// gd12Explains reports whether a difference is exactly GD-12: Rust cut the
// stem at MaxOutput on a character boundary inside a combining sequence or a
// regional-indicator pair, and Go cut before it. So both accept, Rust's result
// is at the length cut, and Go's is Rust's with one trailing piece of the stem
// dropped: a base followed by at most 30 marks only, or one regional
// indicator. The extension after the stem is the same.
func gd12Explains(gotOk, gotErr, wantOk, wantErr string) bool {
	if gotErr != "" || wantErr != "" || len(wantOk) <= policy.MaxOutput-8 || len(gotOk) >= len(wantOk) {
		return false
	}
	p := 0
	for p < len(gotOk) && gotOk[p] == wantOk[p] {
		p++
	}
	extension := gotOk[p:]
	if !strings.HasSuffix(wantOk, extension) || (extension != "" && extension[0] != '.') {
		return false
	}
	dropped := []rune(wantOk[p : len(wantOk)-len(extension)])
	if len(dropped) == 0 {
		return false
	}
	isRI := func(r rune) bool { return r >= 0x1F1E6 && r <= 0x1F1FF }
	if len(dropped) == 1 && isRI(dropped[0]) {
		return true
	}
	if unicode.Is(unicode.M, dropped[0]) || len(dropped) > 31 {
		return false
	}
	for _, r := range dropped[1:] {
		if !unicode.Is(unicode.M, r) {
			return false
		}
	}
	return true
}

// gd1Explains reports "" if a difference fits GD-1: both sides accept, and
// either the decomposed text is the same up to the order of marks, or a side
// was cut near MaxOutput.
func gd1Explains(gotOk, gotErr, wantOk, wantErr string) (problem string, cut bool) {
	if gotErr != "" || wantErr != "" {
		return "a refusal differs", false
	}
	if len(gotOk) > policy.MaxOutput-8 || len(wantOk) > policy.MaxOutput-8 {
		return "", true
	}
	count := func(s string) map[rune]int {
		m := map[rune]int{}
		for _, r := range s {
			for _, d := range policy.AppendDecomposed(nil, r) {
				m[d]++
			}
		}
		return m
	}
	if !maps.Equal(count(gotOk), count(wantOk)) {
		return "the decomposed characters differ", false
	}
	return "", false
}

func keys(m map[rune]bool) []rune {
	var out []rune
	for r := range m {
		out = append(out, r)
	}
	slices.Sort(out)
	return out
}

// ---------------------------------------------------------------- net

type rawRule [2]json.RawMessage

type netConfig struct {
	P, L        bool
	Allow, Deny []rawRule
}

type netLine struct {
	Op    string
	Addr  string
	Len   uint8
	Port  uint16
	Cfg   netConfig
	Deny  int
	Allow int
	Ok    json.RawMessage
	Err   json.RawMessage
}

func addrOf(t *testing.T, h string) netip.Addr {
	b := unhex(t, h)
	switch len(b) {
	case 4:
		return netip.AddrFrom4([4]byte(b))
	case 16:
		return netip.AddrFrom16([16]byte(b))
	}
	t.Fatalf("address %s", h)
	return netip.Addr{}
}

func addrHex(a netip.Addr) string {
	return hex.EncodeToString(a.AsSlice())
}

func ruleOf(t *testing.T, r rawRule) policy.IPPrefix {
	var h string
	var n uint8
	decode(t, r[0], &h)
	decode(t, r[1], &n)
	p, err := policy.NewIPPrefix(addrOf(t, h), n)
	if err != nil {
		t.Fatalf("rule %s/%d: %v", h, n, err)
	}
	return p
}

func refusalJSON(r policy.NetRefusal) string {
	switch r.Kind() {
	case policy.RefusedPortZero, policy.RefusedLowPort:
		return `{"k":"` + r.Kind().String() + `"}`
	case policy.RefusedDenied:
		return `{"k":"Denied","e":` + boolText(r.Embedded()) + `}`
	default:
		return `{"k":"` + r.Kind().String() + `","c":"` + r.Class().String() + `","e":` + boolText(r.Embedded()) + `}`
	}
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func TestGoldenNet(t *testing.T) {
	counts := map[string]int{}
	for line := range golden.Lines(t, "policy_net.jsonl") {
		var l netLine
		decode(t, line, &l)
		var got string
		switch l.Op {
		case "prefix":
			p, err := policy.NewIPPrefix(addrOf(t, l.Addr), l.Len)
			if err != nil {
				got = `"err":"` + err.(policy.PrefixError).Kind.String() + `"`
			} else {
				got = `"ok":{"addr":"` + addrHex(p.Addr()) + `","len":` + itoa(int(p.Len())) + `,"empty":` + boolText(p.IsEmpty()) + `}`
			}
		case "policy":
			rule, _ := policy.NewIPPrefix(netip.MustParseAddr("8.8.8.8"), 32)
			var c policy.NetPolicyConfig
			for range l.Deny {
				c.Deny = append(c.Deny, rule)
			}
			for range l.Allow {
				c.Allow = append(c.Allow, rule)
			}
			if _, err := policy.NewNetPolicy(c); err != nil {
				got = `"err":"` + err.(policy.NetPolicyError).Kind.String() + `"`
			} else {
				got = `"ok":true`
			}
		case "check":
			c := policy.NetPolicyConfig{AllowPrivateDestinations: l.Cfg.P, AllowLowPorts: l.Cfg.L}
			for _, r := range l.Cfg.Allow {
				c.Allow = append(c.Allow, ruleOf(t, r))
			}
			for _, r := range l.Cfg.Deny {
				c.Deny = append(c.Deny, ruleOf(t, r))
			}
			p, err := policy.NewNetPolicy(c)
			if err != nil {
				t.Fatal(err)
			}
			approved, err := p.Check(addrOf(t, l.Addr), l.Port)
			if err != nil {
				got = `"err":` + refusalJSON(err.(policy.NetRefusal))
			} else {
				if approved.Port() != l.Port {
					t.Errorf("%s: port %d", line, approved.Port())
				}
				got = `"ok":"` + addrHex(approved.Addr()) + `"`
			}
		default:
			t.Fatalf("unknown op %q", l.Op)
		}
		var want string
		if l.Err != nil {
			want = `"err":` + string(l.Err)
		} else {
			want = `"ok":` + string(l.Ok)
		}
		if got != want {
			t.Errorf("%s\n  got %s", line, got)
			continue
		}
		counts[l.Op]++
	}
	t.Logf("net: %v identical", counts)
}

func itoa(n int) string { return strconv.Itoa(n) }

// ---------------------------------------------------------------- rate

type rateLine struct {
	Cfg struct {
		B int
		W int64
		K int
	}
	Slots *int
	Err   *string
	Ops   [][]json.RawMessage
	Out   *string
}

var mappings = map[string]proto.CaseMapping{
	"ascii":          proto.CaseMappingASCII,
	"rfc1459":        proto.CaseMappingRFC1459,
	"rfc1459-strict": proto.CaseMappingRFC1459Strict,
}

func TestGoldenRate(t *testing.T) {
	var streams, checks, configs int
	for line := range golden.Lines(t, "policy_rate.jsonl") {
		var l rateLine
		decode(t, line, &l)
		config := policy.RateConfig{Burst: l.Cfg.B, Window: time.Duration(l.Cfg.W), TrackedKeys: l.Cfg.K}
		limiter, err := policy.NewOfferRateLimiterWithFingerprinter(config, policy.FNV{})
		if l.Err != nil {
			var e policy.RateConfigError
			if !errors.As(err, &e) || e.Kind.String() != *l.Err {
				t.Errorf("%s: got %v", line, err)
			}
			configs++
			continue
		}
		if err != nil || limiter.SlotCount() != *l.Slots {
			t.Errorf("%s: %v, %d slots", line, err, limiter.SlotCount())
			continue
		}
		if l.Out == nil {
			configs++
			continue
		}
		var out strings.Builder
		for _, op := range l.Ops {
			var kind string
			decode(t, op[0], &kind)
			switch kind {
			case "c":
				var nick string
				var ms int64
				decode(t, op[1], &nick)
				decode(t, op[2], &ms)
				d := limiter.Check(unhex(t, nick), time.Duration(ms)*time.Millisecond)
				out.WriteByte(map[policy.RateDecision]byte{policy.RateAllowed: 'A', policy.RateLimited: 'L', policy.RateLimitedShared: 'S'}[d])
				checks++
			case "m":
				var name string
				decode(t, op[1], &name)
				if err := limiter.SetCaseMapping(mappings[name]); err != nil {
					t.Fatal(err)
				}
			}
		}
		if out.String() != *l.Out {
			t.Errorf("%.200s\n  got  %s\n  want %s", line, out.String(), *l.Out)
		}
		if limiter.SlotCount() != *l.Slots {
			t.Errorf("slots changed")
		}
		streams++
	}
	t.Logf("rate: %d configurations, %d streams with %d decisions identical", configs, streams, checks)
}

// ---------------------------------------------------------------- limits

type limitsLine struct {
	Cfg [15]uint64
	Ok  *struct {
		B int
		W int64
		K int
	}
	Err *string
}

func TestGoldenLimits(t *testing.T) {
	count := 0
	for line := range golden.Lines(t, "policy_limits.jsonl") {
		var l limitsLine
		decode(t, line, &l)
		v := l.Cfg
		c := policy.LimitsConfig{
			MaxConcurrentTransfers: int(v[0]),
			MaxPerBotTransfers:     int(v[1]),
			MaxFileSize:            v[2],
			ReadBuffer:             int(v[3]),
			EventRing:              int(v[4]),
			TransferMailbox:        int(v[5]),
			StorageQueue:           int(v[6]),
			IRCInbound:             int(v[7]),
			IRCOutbound:            int(v[8]),
			FinishedOutcomes:       int(v[9]),
			ReconcileAttempts:      int(v[10]),
			BotNoticeBytes:         int(v[11]),
			OffersPerWindow:        int(v[12]),
			OfferWindow:            time.Duration(v[13]),
			TrackedOfferKeys:       int(v[14]),
		}
		limits, err := policy.NewLimits(c)
		switch {
		case l.Err != nil:
			if err == nil || err.Error() != *l.Err {
				t.Errorf("%s: got %v", line, err)
			}
		case err != nil:
			t.Errorf("%s: got %v", line, err)
		default:
			r := limits.RateConfig()
			if r.Burst != l.Ok.B || r.Window != time.Duration(l.Ok.W) || r.TrackedKeys != l.Ok.K || limits.Config() != c {
				t.Errorf("%s: got %+v", line, r)
			}
		}
		count++
	}
	t.Logf("limits: %d lines identical", count)
}
