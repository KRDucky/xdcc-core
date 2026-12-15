// SPDX-License-Identifier: GPL-3.0-or-later

// Replays the differential golden vectors written by
// tests/golden_export_proto.rs (Rust, removed in G0) (docs/GO_PORT.md §2). Each line holds an input
// and the Rust implementation's full observable result, rendered in a
// canonical JSON form. This file renders the Go result in the same form and
// requires identical bytes.

package proto

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/KRDucky/xdcc-core/internal/golden"
	"net/netip"
	"strconv"
	"strings"
	"testing"
)

// ---------------------------------------------------------------- rendering

func gHex(b []byte) string { return `"` + hex.EncodeToString(b) + `"` }

func gOptHex(b []byte, ok bool) string {
	if !ok {
		return "null"
	}
	return gHex(b)
}

func gErr(kind fmt.Stringer) string { return `{"err":"` + kind.String() + `"}` }

func gAddr(a netip.Addr) string {
	if a.Is4() {
		v := a.As4()
		return fmt.Sprintf(`"4:%d"`, uint32(v[0])<<24|uint32(v[1])<<16|uint32(v[2])<<8|uint32(v[3]))
	}
	v := a.As16()
	return `"6:` + hex.EncodeToString(v[:]) + `"`
}

func gCtcp(c Ctcp) string {
	return fmt.Sprintf(`{"tag":%s,"args":%s,"final":%t,"near":%t}`, gHex(c.Tag()), gHex(c.Args()), c.FinalDelimiter(), c.NearLimit())
}

func gOffer(o *DccOffer) string {
	var ep string
	switch o.Endpoint.Kind {
	case EndpointActive:
		ep = fmt.Sprintf(`{"active":{"addr":%s,"port":%d}}`, gAddr(o.Endpoint.Addr), o.Endpoint.Port)
	case EndpointPassive:
		addr := "null"
		if o.Endpoint.Addr.IsValid() {
			addr = gAddr(o.Endpoint.Addr)
		}
		ep = fmt.Sprintf(`{"passive":{"token":%s,"addr":%s}}`, gHex(o.Endpoint.Token.Bytes()), addr)
	default:
		ep = `"unknown"`
	}
	size := "null"
	if o.HasSize {
		size = strconv.FormatUint(o.Size, 10)
	}
	return fmt.Sprintf(`{"name":%s,"ep":%s,"size":%s}`, gHex(o.WireName.Bytes()), ep, size)
}

func gTail(t *ReplyTail) string {
	switch t.Kind {
	case ReplyTailActive:
		return fmt.Sprintf(`{"active":%d}`, t.Port)
	case ReplyTailPassive:
		return `{"passive":` + gHex(t.Token.Bytes()) + `}`
	default:
		return `"unknown"`
	}
}

func gReply(name WireName, t *ReplyTail, pos uint64) string {
	return fmt.Sprintf(`{"name":%s,"tail":%s,"pos":%d}`, gHex(name.Bytes()), gTail(t), pos)
}

func gMsgFields(m *DccMessage) string {
	switch m.Kind {
	case DccMessageSend:
		return `"send":` + gOffer(&m.Offer)
	case DccMessageResume:
		return `"resume":` + gReply(m.Resume.WireName, &m.Resume.Tail, m.Resume.Position)
	case DccMessageAccept:
		return `"accept":` + gReply(m.Accept.WireName, &m.Accept.Tail, m.Accept.Position)
	case DccMessageOther:
		return `"other":"` + m.Other.String() + `"`
	default:
		return `"unknown":null`
	}
}

func gEncoded(m *DccMessage) string {
	body, err := m.Encode()
	if err != nil {
		return gErr(err.(*DccEncodeError).Kind)
	}
	return gHex(body)
}

func gDcc(c Ctcp, pending ReplyTailKind) string {
	m, err := ParseDcc(c, pending)
	if err != nil {
		return gErr(err.(*DccParseError).Kind)
	}
	return "{" + gMsgFields(&m) + `,"enc":` + gEncoded(&m) + "}"
}

var gPendings = [...]ReplyTailKind{ReplyTailNone, ReplyTailActive, ReplyTailPassive}

func gDccAll(c Ctcp) string {
	parts := make([]string, len(gPendings))
	for i, p := range gPendings {
		parts[i] = gDcc(c, p)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func gOutErr(err error) string {
	e := err.(*OutboundError)
	if e.Kind == OutboundTooLong {
		return fmt.Sprintf(`{"err":"TooLong","len":%d,"limit":%d}`, e.Len, e.Limit)
	}
	return gErr(e.Kind)
}

func gLine(l OutboundLine, err error) string {
	if err != nil {
		return gOutErr(err)
	}
	return `{"ok":` + gHex(l.Bytes()) + `}`
}

var (
	gNicks    = [...]string{"me", "Me[1]^"}
	gMappings = [...]CaseMapping{CaseMappingASCII, CaseMappingRFC1459, CaseMappingRFC1459Strict}
)

func gIrc(line []byte) string {
	m, err := ParseIrcMessage(line)
	if err != nil {
		return gErr(err.(*IrcError).Kind)
	}
	var tags []string
	it := m.Tags()
	for tag, ok := it.Next(); ok; tag, ok = it.Next() {
		tags = append(tags, "["+gHex(tag.Key)+","+gOptHex(tag.Value, tag.HasValue)+"]")
	}
	var params []string
	for _, p := range m.Params() {
		params = append(params, gHex(p))
	}
	inbound := "null"
	c, ok, cerr := ExtractCtcp(&m)
	switch {
	case !ok:
	case cerr != nil:
		inbound = gErr(cerr.(*CtcpError).Kind)
	default:
		var offer []string
		for _, nick := range gNicks {
			for _, mapping := range gMappings {
				offer = append(offer, strconv.FormatBool(c.MayCarryDccOffer([]byte(nick), mapping)))
			}
		}
		inbound = fmt.Sprintf(`{"carrier":"%s","target":%s,"sender":%s,"ctcp":%s,"offer":[%s],"dcc":%s}`,
			c.Carrier, gHex(c.Target), gOptHex(c.Sender, c.HasSender), gCtcp(c.Ctcp), strings.Join(offer, ","), gDccAll(c.Ctcp))
	}
	source, hasSource := m.Source()
	nick, hasNick := m.SourceNick()
	return fmt.Sprintf(`{"tags":[%s],"source":%s,"nick":%s,"command":%s,"params":[%s],"len":%d,"inbound":%s}`,
		strings.Join(tags, ","), gOptHex(source, hasSource), gOptHex(nick, hasNick), gHex(m.Command()),
		strings.Join(params, ","), m.MessageLen(), inbound)
}

func gFramer(chunks [][]byte) string {
	f := NewLineFramer()
	var out []string
	for _, chunk := range chunks {
		var steps []string
		rest := chunk
		for len(rest) > 0 {
			step := f.Push(rest)
			frame := "null"
			if step.HasFrame {
				switch step.Frame.Kind {
				case FrameLine:
					frame = `{"line":` + gHex(step.Frame.Line) + `}`
				case FrameOversized:
					frame = `{"over":"` + step.Frame.Oversized.String() + `"}`
				}
			}
			steps = append(steps, fmt.Sprintf("[%d,%s]", step.Consumed, frame))
			rest = rest[step.Consumed:]
		}
		out = append(out, fmt.Sprintf(`{"steps":[%s],"pending":%d,"disc":%t}`, strings.Join(steps, ","), f.Pending(), f.IsDiscarding()))
	}
	return "[" + strings.Join(out, ",") + "]"
}

func gCtcpParse(body []byte, n, thr int) string {
	c, err := ParseCtcp(body, NewLineContext(n).WithThreshold(thr))
	if err != nil {
		return gErr(err.(*CtcpError).Kind)
	}
	return gCtcp(c)
}

func gCtcpEncode(tag, args []byte) string {
	body, err := EncodeCtcp(tag, args)
	if err != nil {
		return gErr(err.(*CtcpEncodeError).Kind)
	}
	return gHex(body)
}

// gCtcpFuzz is everything the ctcp fuzz target calls, on one input.
func gCtcpFuzz(data []byte) string {
	selector, body := int(data[0]), data[1:]
	parse := gCtcpParse(body, selector*4, DefaultTruncationThreshold)
	budget := LineBudgetReserving(selector * 3)
	line := gLine(NewOutboundLine(body, budget))
	enc := gCtcpEncode([]byte("X"), body)
	name := ""
	if w, err := NewWireName(body); err != nil {
		name = gErr(err.(*NameError).Kind)
	} else {
		name = gHex(w.Bytes())
	}
	nick, nickLine := "", "null"
	if n, err := ParseBotNick(body); err != nil {
		nick = gOutErr(err)
	} else {
		nick = gHex(n.Bytes())
		nickLine = gLine(Privmsg(n, []byte("x"), budget))
	}
	bot, _ := ParseBotNick([]byte("Bot"))
	return fmt.Sprintf(`{"parse":%s,"line":%s,"enc":%s,"name":%s,"nick":%s,"nick_line":%s,"privmsg":%s,"ctcp_privmsg":%s}`,
		parse, line, enc, name, nick, nickLine, gLine(Privmsg(bot, body, budget)), gLine(CtcpPrivmsg(bot, body, budget)))
}

func gDccParse(body []byte, n int) string {
	c, err := ParseCtcp(body, NewLineContext(n))
	if err != nil {
		return `{"ctcp_err":"` + err.(*CtcpError).Kind.String() + `"}`
	}
	return gDccAll(c)
}

// ---------------------------------------------------------------- decoding

// hexBytes is a hex-encoded JSON string.
type hexBytes []byte

func (h *hexBytes) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	out, err := hex.DecodeString(s)
	*h = out
	return err
}

func parseGoldenAddr(s string) (netip.Addr, error) {
	switch {
	case strings.HasPrefix(s, "4:"):
		v, err := strconv.ParseUint(s[2:], 10, 32)
		return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}), err
	case strings.HasPrefix(s, "6:"):
		b, err := hex.DecodeString(s[2:])
		if err != nil || len(b) != 16 {
			return netip.Addr{}, fmt.Errorf("bad address %q", s)
		}
		return netip.AddrFrom16([16]byte(b)), nil
	}
	return netip.Addr{}, fmt.Errorf("bad address %q", s)
}

type jTail struct {
	Active  *uint16   `json:"active"`
	Passive *hexBytes `json:"passive"`
}

type jReply struct {
	Name hexBytes `json:"name"`
	Tail jTail    `json:"tail"`
	Pos  uint64   `json:"pos"`
}

type jOffer struct {
	Name hexBytes `json:"name"`
	Ep   struct {
		Active *struct {
			Addr string `json:"addr"`
			Port uint16 `json:"port"`
		} `json:"active"`
		Passive *struct {
			Token hexBytes `json:"token"`
			Addr  *string  `json:"addr"`
		} `json:"passive"`
	} `json:"ep"`
	Size *uint64 `json:"size"`
}

type jMsg struct {
	Send   *jOffer `json:"send"`
	Resume *jReply `json:"resume"`
	Accept *jReply `json:"accept"`
	Other  *string `json:"other"`
}

func (r *jReply) build() (WireName, ReplyTail, error) {
	name, err := NewWireName(r.Name)
	if err != nil {
		return WireName{}, ReplyTail{}, err
	}
	switch {
	case r.Tail.Active != nil:
		return name, ReplyTail{Kind: ReplyTailActive, Port: *r.Tail.Active}, nil
	case r.Tail.Passive != nil:
		tok, err := NewToken(*r.Tail.Passive)
		return name, ReplyTail{Kind: ReplyTailPassive, Token: tok}, err
	}
	return WireName{}, ReplyTail{}, errors.New("no tail")
}

func (j *jMsg) build() (DccMessage, error) {
	switch {
	case j.Send != nil:
		name, err := NewWireName(j.Send.Name)
		if err != nil {
			return DccMessage{}, err
		}
		o := DccOffer{WireName: name}
		if j.Send.Size != nil {
			o.Size, o.HasSize = *j.Send.Size, true
		}
		switch ep := &j.Send.Ep; {
		case ep.Active != nil:
			a, err := parseGoldenAddr(ep.Active.Addr)
			if err != nil {
				return DccMessage{}, err
			}
			o.Endpoint = OfferEndpoint{Kind: EndpointActive, Addr: a, Port: ep.Active.Port}
		case ep.Passive != nil:
			tok, err := NewToken(ep.Passive.Token)
			if err != nil {
				return DccMessage{}, err
			}
			o.Endpoint = OfferEndpoint{Kind: EndpointPassive, Token: tok}
			if ep.Passive.Addr != nil {
				if o.Endpoint.Addr, err = parseGoldenAddr(*ep.Passive.Addr); err != nil {
					return DccMessage{}, err
				}
			}
		default:
			return DccMessage{}, errors.New("no endpoint")
		}
		return DccMessage{Kind: DccMessageSend, Offer: o}, nil
	case j.Resume != nil:
		name, tail, err := j.Resume.build()
		return DccMessage{Kind: DccMessageResume, Resume: DccResume{WireName: name, Tail: tail, Position: j.Resume.Pos}}, err
	case j.Accept != nil:
		name, tail, err := j.Accept.build()
		return DccMessage{Kind: DccMessageAccept, Accept: DccAccept{WireName: name, Tail: tail, Position: j.Accept.Pos}}, err
	case j.Other != nil:
		for k := DccTurbo; k <= DccUnknown; k++ {
			if k.String() == *j.Other {
				return DccMessage{Kind: DccMessageOther, Other: k}, nil
			}
		}
	}
	return DccMessage{}, errors.New("unknown message")
}

// ---------------------------------------------------------------- replay

// replay calls check on every line of a golden file. check returns the Go
// rendering and the Rust one; they must be equal.
func replay(t *testing.T, area string, check func(line []byte) (got, want string, err error)) {
	name := "proto_" + area + ".jsonl"
	n, failures := 0, 0
	for line := range golden.Lines(t, name) {
		n++
		got, want, err := check(line)
		if err == nil && got == want {
			continue
		}
		failures++
		if failures <= 10 {
			text := string(line)
			if len(text) > 400 {
				text = text[:400] + "..."
			}
			t.Errorf("%s:%d: %v\n input: %s\n  rust: %.600s\n    go: %.600s", name, n, err, text, want, got)
		}
	}
	if failures > 0 {
		t.Fatalf("%s: %d of %d vectors differ", name, failures, n)
	}
	t.Logf("%s: %d vectors match", name, n)
}

func TestGoldenIrc(t *testing.T) {
	replay(t, "irc", func(line []byte) (string, string, error) {
		var v struct {
			In  hexBytes        `json:"in"`
			Out json.RawMessage `json:"out"`
		}
		err := json.Unmarshal(line, &v)
		return gIrc(v.In), string(v.Out), err
	})
}

func TestGoldenFramer(t *testing.T) {
	replay(t, "framer", func(line []byte) (string, string, error) {
		var v struct {
			Chunks []hexBytes      `json:"chunks"`
			Out    json.RawMessage `json:"out"`
		}
		err := json.Unmarshal(line, &v)
		chunks := make([][]byte, len(v.Chunks))
		for i, c := range v.Chunks {
			chunks[i] = c
		}
		return gFramer(chunks), string(v.Out), err
	})
}

func TestGoldenCtcp(t *testing.T) {
	replay(t, "ctcp", func(line []byte) (string, string, error) {
		var v struct {
			Op   string          `json:"op"`
			In   hexBytes        `json:"in"`
			Len  int             `json:"len"`
			Thr  int             `json:"thr"`
			Tag  hexBytes        `json:"tag"`
			Args hexBytes        `json:"args"`
			Out  json.RawMessage `json:"out"`
		}
		if err := json.Unmarshal(line, &v); err != nil {
			return "", "", err
		}
		switch v.Op {
		case "parse":
			return gCtcpParse(v.In, v.Len, v.Thr), string(v.Out), nil
		case "encode":
			return gCtcpEncode(v.Tag, v.Args), string(v.Out), nil
		case "fuzz":
			return gCtcpFuzz(v.In), string(v.Out), nil
		}
		return "", "", fmt.Errorf("unknown op %q", v.Op)
	})
}

func TestGoldenDcc(t *testing.T) {
	replay(t, "dcc", func(line []byte) (string, string, error) {
		var v struct {
			Op  string          `json:"op"`
			In  hexBytes        `json:"in"`
			Len int             `json:"len"`
			Msg jMsg            `json:"msg"`
			Out json.RawMessage `json:"out"`
		}
		if err := json.Unmarshal(line, &v); err != nil {
			return "", "", err
		}
		switch v.Op {
		case "parse":
			return gDccParse(v.In, v.Len), string(v.Out), nil
		case "encode":
			m, err := v.Msg.build()
			if err != nil {
				return "", "", err
			}
			return gEncoded(&m), string(v.Out), nil
		}
		return "", "", fmt.Errorf("unknown op %q", v.Op)
	})
}

func TestGoldenNumber(t *testing.T) {
	ctx := NewLineContext(100)
	replay(t, "number", func(line []byte) (string, string, error) {
		var v struct {
			In   hexBytes        `json:"in"`
			Size json.RawMessage `json:"size"`
			Port json.RawMessage `json:"port"`
		}
		if err := json.Unmarshal(line, &v); err != nil {
			return "", "", err
		}
		sizeBody := bytes.Join([][]byte{[]byte("\x01DCC SEND f 3232235777 5 "), v.In, {1}}, nil)
		portBody := bytes.Join([][]byte{[]byte("\x01DCC SEND f 3232235777 "), v.In, []byte(" 1\x01")}, nil)
		sc, err1 := ParseCtcp(sizeBody, ctx)
		pc, err2 := ParseCtcp(portBody, ctx)
		if err := errors.Join(err1, err2); err != nil {
			return "", "", err
		}
		// The size field is exactly parseDecimal, so check it directly too.
		m, err := ParseDcc(sc, ReplyTailNone)
		value, ok := parseDecimal(v.In)
		if (err == nil) != ok || (ok && m.Offer.Size != value) {
			return "", "", fmt.Errorf("parseDecimal(%q) = %d, %t; ParseDcc: %v", v.In, value, ok, err)
		}
		got := gDcc(sc, ReplyTailNone) + gDcc(pc, ReplyTailNone)
		return got, string(v.Size) + string(v.Port), nil
	})
}

func TestGoldenOutbound(t *testing.T) {
	replay(t, "outbound", func(line []byte) (string, string, error) {
		var v struct {
			Op   string          `json:"op"`
			Nick hexBytes        `json:"nick"`
			In   hexBytes        `json:"in"`
			Res  *int            `json:"res"`
			Out  json.RawMessage `json:"out"`
		}
		if err := json.Unmarshal(line, &v); err != nil {
			return "", "", err
		}
		budget := DefaultLineBudget()
		if v.Res != nil {
			budget = LineBudgetReserving(*v.Res)
		}
		var got string
		switch v.Op {
		case "line":
			l, err := NewOutboundLine(v.In, budget)
			if err != nil {
				got = gOutErr(err)
			} else {
				got = `{"ok":` + gHex(l.Bytes()) + `,"wire":` + gHex(l.ToWire()) + `}`
			}
		case "nick":
			n, err := ParseBotNick(v.In)
			if err != nil {
				got = gOutErr(err)
			} else {
				got = `{"ok":` + gHex(n.Bytes()) + `}`
			}
		case "privmsg", "ctcp_privmsg":
			bot, err := ParseBotNick(v.Nick)
			if err != nil {
				return "", "", err
			}
			if v.Op == "privmsg" {
				got = gLine(Privmsg(bot, v.In, budget))
			} else {
				got = gLine(CtcpPrivmsg(bot, v.In, budget))
			}
		case "source":
			got = strconv.Itoa(LineBudgetForSource(v.In).Limit())
		case "budget":
			got = strconv.Itoa(budget.Limit())
		default:
			return "", "", fmt.Errorf("unknown op %q", v.Op)
		}
		return got, string(v.Out), nil
	})
}

func TestGoldenXdcc(t *testing.T) {
	bot, _ := ParseBotNick([]byte("Bot"))
	replay(t, "xdcc", func(line []byte) (string, string, error) {
		var v struct {
			Cmd struct {
				Kind string `json:"kind"`
				Pack string `json:"pack"`
				V    uint32 `json:"v"`
			} `json:"cmd"`
			Style [3]string       `json:"style"`
			Res   int             `json:"res"`
			Out   json.RawMessage `json:"out"`
		}
		if err := json.Unmarshal(line, &v); err != nil {
			return "", "", err
		}
		var c XdccCommand
		found := false
		for k := XdccSend; k <= XdccRemove; k++ {
			if k.String() == v.Cmd.Kind {
				c.Kind, found = k, true
			}
		}
		if !found {
			return "", "", fmt.Errorf("unknown command %q", v.Cmd.Kind)
		}
		switch v.Cmd.Pack {
		case "Number":
			c.Pack = PackRef{Kind: PackNumber, Value: v.Cmd.V}
		case "Crc32":
			c.Pack = PackRef{Kind: PackCrc32, Value: v.Cmd.V}
		default:
			c.Entry = v.Cmd.V
		}
		style := XdccStyle{}
		if v.Style[0] == XdccLower.String() {
			style.Case = XdccLower
		}
		if v.Style[1] == XdccVerbGet.String() {
			style.Verb = XdccVerbGet
		}
		if v.Style[2] == XdccPackBare.String() {
			style.PackForm = XdccPackBare
		}
		text, err := c.Encode(style)
		if err != nil {
			return "", "", err
		}
		got := `{"text":` + gHex(text) + `,"line":` + gLine(c.ToLine(bot, style, LineBudgetReserving(v.Res))) + `}`
		return got, string(v.Out), nil
	})
}
