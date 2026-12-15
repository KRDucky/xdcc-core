// SPDX-License-Identifier: GPL-3.0-or-later

// Property tests for the protocol codecs, ported from tests/proto_properties.rs (Rust, removed in G0).
//
// Round trips compare decoded values. Name and token bytes must match exactly.
// Numbers and addresses are compared as values, because 00123 and 123, or a
// dotted and a decimal address, decode to the same value by design.

package proto_test

import (
	"bytes"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/KRDucky/xdcc-core/proto"
)

var pShort = proto.NewLineContext(100)

// TestMain runs 2000 cases per property, as the Rust suite does, unless
// -rapid.checks is given.
func TestMain(m *testing.M) {
	flag.Parse()
	explicit := false
	flag.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "rapid.checks" })
	if !explicit {
		_ = flag.Set("rapid.checks", "2000")
	}
	os.Exit(m.Run())
}

func genWord() *rapid.Generator[[]byte] {
	free := rapid.Custom(func(t *rapid.T) []byte {
		raw := rapid.SliceOfN(rapid.Byte(), 1, 11).Draw(t, "raw")
		out := raw[:0:0]
		for _, b := range raw {
			switch b {
			case 0, 1, '\r', '\n', ' ', '"':
			default:
				out = append(out, b)
			}
		}
		return out
	})
	return rapid.OneOf(
		rapid.Just([]byte("a")), rapid.Just([]byte("report")), rapid.Just([]byte("2024")),
		rapid.Just([]byte("0")), rapid.Just([]byte("x.y")), rapid.Just([]byte("9999999999")),
		rapid.Just([]byte("\xff\xfe")), free,
	).Filter(func(w []byte) bool { return len(w) > 0 })
}

func genWireName() *rapid.Generator[proto.WireName] {
	return rapid.Custom(func(t *rapid.T) proto.WireName {
		words := rapid.SliceOfN(genWord(), 1, 4).Draw(t, "words")
		gap := rapid.IntRange(1, 2).Draw(t, "gap")
		name := bytes.Join(words, bytes.Repeat([]byte(" "), gap))
		if rapid.Bool().Draw(t, "quoted") {
			name = slices.Concat([]byte(`"`), name, []byte(`"`))
		}
		w, err := proto.NewWireName(name)
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		return w
	})
}

func genToken() *rapid.Generator[proto.Token] {
	alphabet := []byte{'!'}
	for b := byte('#'); b <= '~'; b++ {
		alphabet = append(alphabet, b)
	}
	return rapid.Custom(func(t *rapid.T) proto.Token {
		raw := rapid.SliceOfN(rapid.SampledFrom(alphabet), 1, 64).Draw(t, "token")
		tok, err := proto.NewToken(raw)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	})
}

func v4(v uint32) netip.Addr {
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}

func genRoutableV4() *rapid.Generator[netip.Addr] {
	return rapid.Map(rapid.Uint32Range(16_777_216, ^uint32(0)), v4)
}

func genAddress() *rapid.Generator[netip.Addr] {
	v6 := rapid.Custom(func(t *rapid.T) netip.Addr {
		var b [16]byte
		copy(b[:], rapid.SliceOfN(rapid.Byte(), 16, 16).Draw(t, "v6"))
		return netip.AddrFrom16(b)
	})
	return rapid.OneOf(genRoutableV4(), v6)
}

func genPort() *rapid.Generator[uint16] { return rapid.Uint16Range(1, 65535) }

func genOffer() *rapid.Generator[proto.DccOffer] {
	return rapid.Custom(func(t *rapid.T) proto.DccOffer {
		o := proto.DccOffer{WireName: genWireName().Draw(t, "name")}
		if rapid.Bool().Draw(t, "active") {
			o.Endpoint = proto.OfferEndpoint{Kind: proto.EndpointActive, Addr: genAddress().Draw(t, "addr"), Port: genPort().Draw(t, "port")}
			o.HasSize = rapid.Bool().Draw(t, "hasSize")
			if o.HasSize {
				o.Size = rapid.Uint64().Draw(t, "size")
			}
		} else {
			o.Endpoint = proto.OfferEndpoint{Kind: proto.EndpointPassive, Token: genToken().Draw(t, "token")}
			if rapid.Bool().Draw(t, "claimed") {
				o.Endpoint.Addr = genAddress().Draw(t, "addr")
			}
			o.Size, o.HasSize = rapid.Uint64().Draw(t, "size"), true
		}
		return o
	}).Filter(func(o proto.DccOffer) bool {
		// The parser refuses this shape on purpose, so it has no encoding.
		return o.HasSize || o.WireName.IsQuoted() || !bytes.Contains(o.WireName.Bytes(), []byte(" "))
	})
}

func genTail() *rapid.Generator[proto.ReplyTail] {
	return rapid.OneOf(
		rapid.Map(genPort(), func(p uint16) proto.ReplyTail { return proto.ReplyTail{Kind: proto.ReplyTailActive, Port: p} }),
		rapid.Map(genToken(), func(tok proto.Token) proto.ReplyTail {
			return proto.ReplyTail{Kind: proto.ReplyTailPassive, Token: tok}
		}),
	)
}

func parseBack(t *rapid.T, body []byte, line proto.LineContext, pending proto.ReplyTailKind) proto.DccMessage {
	c, err := proto.ParseCtcp(body, line)
	if err != nil {
		t.Fatalf("%q: %v", body, err)
	}
	m, err := proto.ParseDcc(c, pending)
	if err != nil {
		t.Fatalf("%q: %v", body, err)
	}
	return m
}

func mustEncode(t *rapid.T, m *proto.DccMessage) []byte {
	body, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestOffersRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		m := proto.DccMessage{Kind: proto.DccMessageSend, Offer: genOffer().Draw(t, "offer")}
		body := mustEncode(t, &m)
		c, _ := proto.ParseCtcp(body, pShort)
		if !c.FinalDelimiter() {
			t.Fatal("no delimiter")
		}
		got := parseBack(t, body, pShort, proto.ReplyTailNone)
		if !got.Equal(&m) {
			t.Fatalf("%q", body)
		}
	})
}

func TestResumeAndAcceptRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		name := genWireName().Draw(t, "name")
		tail := genTail().Draw(t, "tail")
		position := rapid.Uint64().Draw(t, "position")
		for _, m := range []proto.DccMessage{
			{Kind: proto.DccMessageResume, Resume: proto.DccResume{WireName: name, Tail: tail, Position: position}},
			{Kind: proto.DccMessageAccept, Accept: proto.DccAccept{WireName: name, Tail: tail, Position: position}},
		} {
			got := parseBack(t, mustEncode(t, &m), pShort, tail.Kind)
			if !got.Equal(&m) {
				t.Fatal("mismatch")
			}
		}
	})
}

// Non-canonical numbers decode to the same value, and only the text changes.
func TestNormalisedFieldsReachAFixedPoint(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		name := genWireName().Draw(t, "name")
		pad := strings.Repeat("0", rapid.IntRange(0, 3).Draw(t, "zeros"))
		value := rapid.Uint16Range(1, 65535).Draw(t, "value")
		size := rapid.Uint64Range(0, 1<<40-1).Draw(t, "size")
		args := slices.Concat([]byte("\x01DCC SEND "), name.Bytes(),
			fmt.Appendf(nil, "  8.8.8.8  %s%d  %s%d \x01", pad, value, pad, size))
		first := parseBack(t, args, pShort, proto.ReplyTailNone)
		if first.Kind != proto.DccMessageSend || !first.Offer.WireName.Equal(name) || !first.Offer.HasSize || first.Offer.Size != size {
			t.Fatal("not the offer")
		}
		body := mustEncode(t, &first)
		second := parseBack(t, body, pShort, proto.ReplyTailNone)
		if !bytes.Equal(mustEncode(t, &second), body) || !second.Equal(&first) {
			t.Fatal("no fixed point")
		}
	})
}

func TestCorruptingOneNumberIsRefusedAndNeverReinterpreted(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		name := genWireName().Draw(t, "name")
		a4 := genRoutableV4().Draw(t, "addr").As4()
		addr := uint32(a4[0])<<24 | uint32(a4[1])<<16 | uint32(a4[2])<<8 | uint32(a4[3])
		port := genPort().Draw(t, "port")
		size := rapid.Uint64().Draw(t, "size")
		tok := genToken().Draw(t, "token")
		bad := rapid.SampledFrom([]string{"70000", "-1", "1x", "+5", "99999999999999999999999"}).Draw(t, "bad")
		field := rapid.IntRange(0, 1).Draw(t, "field")
		type tc struct {
			tail string
			want proto.DccParseErrorKind
		}
		var cases []tc
		if field == 0 {
			cases = append(cases, tc{fmt.Sprintf("%d %s %d", addr, bad, size), proto.DccParseBadPort})
			// Legacy cannot carry an unquoted multi-word name, so such a string was
			// never a legacy offer. "a 2024 0 <addr> 70000" is a passive offer.
			if name.IsQuoted() || !bytes.Contains(name.Bytes(), []byte(" ")) {
				cases = append(cases, tc{fmt.Sprintf("%d %s", addr, bad), proto.DccParseBadPort})
			}
		} else if bad == "70000" {
			return // 70000 is a legal size
		} else {
			cases = append(cases,
				tc{fmt.Sprintf("%d %d %s", addr, port, bad), proto.DccParseBadSize},
				tc{fmt.Sprintf("%d 0 %s %s", addr, bad, tok.Bytes()), proto.DccParseBadSize})
		}
		for _, c := range cases {
			body := slices.Concat([]byte("\x01DCC SEND "), name.Bytes(), []byte(" "+c.tail+"\x01"))
			ctcp, err := proto.ParseCtcp(body, pShort)
			if err != nil {
				t.Fatal(err)
			}
			_, err = proto.ParseDcc(ctcp, proto.ReplyTailNone)
			if k, ok := parseKind(err); !ok || k != c.want {
				t.Fatalf("%q: %v", body, err)
			}
		}
	})
}

func TestMissingDelimiterNearTheLimitIsAlwaysSuspected(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		m := proto.DccMessage{Kind: proto.DccMessageSend, Offer: genOffer().Draw(t, "offer")}
		body := mustEncode(t, &m)
		body = body[:len(body)-1]
		c, err := proto.ParseCtcp(body, proto.NewLineContext(480))
		if err != nil {
			t.Fatal(err)
		}
		_, err = proto.ParseDcc(c, proto.ReplyTailNone)
		if k, ok := parseKind(err); !ok || k != proto.DccParseSuspectedTruncation {
			t.Fatal(err)
		}
	})
}

// frameAll feeds input and appends each frame: the line, or "!Tags"/"!Message".
func frameAll(t *rapid.T, f *proto.LineFramer, input []byte, out []string) []string {
	for len(input) > 0 {
		step := f.Push(input)
		input = input[step.Consumed:]
		if step.HasFrame {
			if step.Frame.Kind == proto.FrameLine {
				out = append(out, "="+string(step.Frame.Line))
			} else {
				out = append(out, "!"+step.Frame.Oversized.String())
			}
		}
		if f.Pending() > proto.MaxLineLen+1 {
			t.Fatal("pending over budget")
		}
	}
	return out
}

// genStream makes bytes rich in line breaks and in lengths around each budget.
func genStream() *rapid.Generator[[]byte] {
	piece := rapid.OneOf(
		rapid.Just([]byte("\r\n")), rapid.Just([]byte("\n")), rapid.Just([]byte("\r")),
		rapid.Just([]byte("@")), rapid.Just([]byte(" ")),
		rapid.Map(rapid.IntRange(505, 514), func(n int) []byte { return bytes.Repeat([]byte("x"), n) }),
		rapid.Map(rapid.IntRange(8185, 8194), func(n int) []byte { return bytes.Repeat([]byte("t"), n) }),
		rapid.SliceOfN(rapid.Byte(), 0, 39),
	)
	return rapid.Map(rapid.SliceOfN(piece, 0, 11), func(p [][]byte) []byte { return bytes.Join(p, nil) })
}

func TestFramingIgnoresChunkBoundaries(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		input := genStream().Draw(t, "input")
		whole := frameAll(t, proto.NewLineFramer(), input, nil)
		points := rapid.SliceOfN(rapid.IntRange(0, len(input)), 0, 7).Draw(t, "cuts")
		points = append(points, len(input))
		slices.Sort(points)
		f := proto.NewLineFramer()
		var chunked []string
		start := 0
		for _, p := range points {
			chunked = frameAll(t, f, input[start:p], chunked)
			start = p
		}
		if !slices.Equal(chunked, whole) {
			t.Fatal("chunking changed the frames")
		}
	})
}

func TestFramedLinesAlwaysMeetTheParserBudgets(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		for _, fr := range frameAll(t, proto.NewLineFramer(), genStream().Draw(t, "input"), nil) {
			if fr[0] != '=' {
				continue
			}
			line := []byte(fr[1:])
			if len(line) > proto.MaxLineLen+1 {
				t.Fatal("line over budget")
			}
			if m, err := proto.ParseIrcMessage(line); err == nil && m.MessageLen() > proto.MaxMessageLen {
				t.Fatal("message over budget")
			}
		}
	})
}

var pendings = []proto.ReplyTailKind{proto.ReplyTailNone, proto.ReplyTailActive, proto.ReplyTailPassive}

func TestParsersNeverPanic(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		input := rapid.SliceOfN(rapid.Byte(), 0, 699).Draw(t, "input")
		if m, err := proto.ParseIrcMessage(input); err == nil {
			tags := m.Tags()
			for _, ok := tags.Next(); ok; _, ok = tags.Next() {
			}
			_, _, _ = proto.ExtractCtcp(&m)
		}
		for _, p := range pendings {
			body := slices.Concat([]byte("\x01DCC "), input)
			if c, err := proto.ParseCtcp(body, proto.NewLineContext(len(input))); err == nil {
				_, _ = proto.ParseDcc(c, p)
			}
		}
	})
}

func TestArbitraryDccArgsNeverPanic(t *testing.T) {
	printable := make([]byte, 0, 95)
	for b := byte(' '); b <= '~'; b++ {
		printable = append(printable, b)
	}
	free := rapid.Map(rapid.SliceOfN(rapid.SampledFrom(printable), 0, 6), func(b []byte) string { return string(b) })
	word := rapid.OneOf(rapid.SampledFrom([]string{"\"", "0", "00", "SEND", "3232235777", "199", "::1", "t", "5000"}), free)
	rapid.Check(t, func(t *rapid.T) {
		words := rapid.SliceOfN(word, 0, 8).Draw(t, "words")
		kind := rapid.SampledFrom([]string{"SEND", "RESUME", "ACCEPT"}).Draw(t, "kind")
		body := []byte(fmt.Sprintf("\x01DCC %s %s\x01", kind, strings.Join(words, " ")))
		for _, p := range pendings {
			c, err := proto.ParseCtcp(body, pShort)
			if err != nil {
				t.Fatal(err)
			}
			m, err := proto.ParseDcc(c, p)
			if err != nil {
				continue
			}
			// Whatever is accepted must re-encode to the same value.
			again := parseBack(t, mustEncode(t, &m), pShort, p)
			if !again.Equal(&m) {
				t.Fatalf("%q", body)
			}
		}
	})
}

func TestCtcpRoundTripsBytes(t *testing.T) {
	letters := []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz")
	argByte := rapid.Byte().Filter(func(b byte) bool { return b != 0 && b != 1 && b != '\r' && b != '\n' })
	rapid.Check(t, func(t *rapid.T) {
		tag := rapid.SliceOfN(rapid.SampledFrom(letters), 1, 8).Draw(t, "tag")
		args := rapid.SliceOfN(argByte, 0, 199).Draw(t, "args")
		body, err := proto.EncodeCtcp(tag, args)
		if err != nil {
			t.Fatal(err)
		}
		c, err := proto.ParseCtcp(body, pShort)
		if err != nil || !bytes.Equal(c.Tag(), tag) || !bytes.Equal(c.Args(), args) || !c.FinalDelimiter() {
			t.Fatal(err)
		}
	})
}

func TestAcceptedOutboundLinesAreAlwaysSafe(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		line := rapid.SliceOfN(rapid.Byte(), 0, 519).Draw(t, "line")
		budget := proto.LineBudgetReserving(rapid.IntRange(0, 519).Draw(t, "reserved"))
		accepted, err := proto.NewOutboundLine(line, budget)
		if err != nil {
			return
		}
		b := accepted.Bytes()
		if len(b) > budget.Limit() || bytes.ContainsAny(b, "\x00\r\n") || !bytes.HasSuffix(accepted.ToWire(), []byte("\r\n")) {
			t.Fatalf("%q", b)
		}
	})
}

func TestOutboundDccLinesParseBack(t *testing.T) {
	bot, _ := proto.ParseBotNick([]byte("Bot"))
	rapid.Check(t, func(t *rapid.T) {
		tail := genTail().Draw(t, "tail")
		m := proto.DccMessage{Kind: proto.DccMessageResume, Resume: proto.DccResume{
			WireName: genWireName().Draw(t, "name"), Tail: tail, Position: rapid.Uint64().Draw(t, "position")}}
		line, err := proto.CtcpPrivmsg(bot, mustEncode(t, &m), proto.DefaultLineBudget())
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := proto.ParseIrcMessage(line.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		in, ok, err := proto.ExtractCtcp(&parsed)
		if !ok || err != nil {
			t.Fatal(err)
		}
		got, err := proto.ParseDcc(in.Ctcp, tail.Kind)
		if err != nil || !got.Equal(&m) {
			t.Fatal(err)
		}
	})
}

func TestXdccRequestsAreOnePlainPrivmsg(t *testing.T) {
	bot, _ := proto.ParseBotNick([]byte("Bot"))
	rapid.Check(t, func(t *rapid.T) {
		pack := proto.PackRef{Kind: proto.PackNumber, Value: rapid.Uint32Range(1, ^uint32(0)).Draw(t, "number")}
		if rapid.Bool().Draw(t, "useCrc") {
			pack = proto.PackRef{Kind: proto.PackCrc32, Value: rapid.Uint32().Draw(t, "crc")}
		}
		style := proto.XdccStyle{}
		if rapid.Bool().Draw(t, "lower") {
			style.Case = proto.XdccLower
		}
		if rapid.Bool().Draw(t, "get") {
			style.Verb = proto.XdccVerbGet
		}
		if rapid.Bool().Draw(t, "bare") {
			style.PackForm = proto.XdccPackBare
		}
		line, err := proto.XdccCommand{Kind: proto.XdccSend, Pack: pack}.ToLine(bot, style, proto.DefaultLineBudget())
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := proto.ParseIrcMessage(line.Bytes())
		if err != nil || string(parsed.Command()) != "PRIVMSG" || parsed.NumParams() != 2 {
			t.Fatal(err)
		}
		if _, ok, _ := proto.ExtractCtcp(&parsed); ok {
			t.Fatal("request read as CTCP")
		}
	})
}

func TestFoldingIsAnEquivalence(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		left := rapid.SliceOfN(rapid.Byte(), 0, 15).Draw(t, "left")
		right := rapid.SliceOfN(rapid.Byte(), 0, 15).Draw(t, "right")
		for _, m := range []proto.CaseMapping{proto.CaseMappingASCII, proto.CaseMappingRFC1459, proto.CaseMappingRFC1459Strict} {
			if !m.Equal(left, left) || m.Equal(left, right) != m.Equal(right, left) {
				t.Fatal(m)
			}
			folded := make([]byte, len(left))
			for i, b := range left {
				folded[i] = m.Fold(b)
			}
			if !m.Equal(left, folded) {
				t.Fatal(m)
			}
		}
	})
}
