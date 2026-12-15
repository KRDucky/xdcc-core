// SPDX-License-Identifier: GPL-3.0-or-later

//! Exports differential golden vectors for the Go port of `proto`
//! (`docs/GO_PORT.md` §2).
//!
//! Ignored, and a no-op unless `GOLDEN_OUT` is set. It runs the Rust API over
//! unit-test inputs, every fuzz seed of `irc_line`, `ctcp` and `dcc_message`,
//! and a fixed-seed pseudo-random sample, and writes JSON Lines to
//! `$GOLDEN_OUT/proto_<area>.jsonl`. Bytes are hex. Each line holds the input
//! and the full observable result, rendered by hand in a canonical form that
//! `proto/golden_test.go` reproduces byte for byte.
//!
//! ```text
//! GOLDEN_OUT=$PWD/proto/testdata/golden cargo test --locked \
//!     --test golden_export_proto -- --ignored --nocapture
//! ```

#![allow(clippy::unwrap_used, clippy::expect_used)]

use std::fmt::Write as _;
use std::fs;
use std::io::Write as _;
use std::net::IpAddr;
use std::num::{NonZeroU16, NonZeroU32};
use std::path::{Path, PathBuf};

use xdcc_core::proto::{
    BotNick, CaseMapping, Ctcp, CtcpCarrier, DccAccept, DccKind, DccMessage, DccOffer, DccResume,
    Frame, IrcMessage, LineBudget, LineContext, LineFramer, OfferEndpoint, OutboundError,
    OutboundLine, PackRef, ReplyTail, ReplyTailKind, Token, WireName, XdccCase, XdccCommand,
    XdccPackForm, XdccStyle, XdccVerb, ctcp_privmsg, encode_ctcp, inbound_ctcp, parse_ctcp,
    parse_dcc, privmsg,
};

// ---------------------------------------------------------------- rendering

fn hex(bytes: &[u8]) -> String {
    let mut out = String::with_capacity(bytes.len() * 2 + 2);
    out.push('"');
    for byte in bytes {
        write!(out, "{byte:02x}").unwrap();
    }
    out.push('"');
    out
}

fn opt_hex(bytes: Option<&[u8]>) -> String {
    bytes.map_or_else(|| "null".to_string(), hex)
}

fn err<E: std::fmt::Debug>(error: &E) -> String {
    format!("{{\"err\":\"{error:?}\"}}")
}

fn addr(address: IpAddr) -> String {
    match address {
        IpAddr::V4(v4) => format!("\"4:{}\"", u32::from(v4)),
        IpAddr::V6(v6) => {
            let mut out = String::from("\"6:");
            for byte in v6.octets() {
                write!(out, "{byte:02x}").unwrap();
            }
            out.push('"');
            out
        }
    }
}

fn ctcp_json(ctcp: &Ctcp<'_>) -> String {
    format!(
        "{{\"tag\":{},\"args\":{},\"final\":{},\"near\":{}}}",
        hex(ctcp.tag()),
        hex(ctcp.args()),
        ctcp.final_delimiter(),
        ctcp.near_limit()
    )
}

fn offer_json(offer: &DccOffer) -> String {
    let endpoint = match offer.endpoint {
        OfferEndpoint::Active { addr: a, port } => {
            format!("{{\"active\":{{\"addr\":{},\"port\":{}}}}}", addr(a), port)
        }
        OfferEndpoint::Passive {
            token,
            claimed_addr,
        } => format!(
            "{{\"passive\":{{\"token\":{},\"addr\":{}}}}}",
            hex(token.as_bytes()),
            claimed_addr.map_or_else(|| "null".to_string(), addr)
        ),
        _ => "\"unknown\"".to_string(),
    };
    format!(
        "{{\"name\":{},\"ep\":{},\"size\":{}}}",
        hex(offer.wire_name.as_bytes()),
        endpoint,
        offer
            .size
            .map_or_else(|| "null".to_string(), |s| s.to_string())
    )
}

fn tail_json(tail: &ReplyTail) -> String {
    match tail {
        ReplyTail::Active { port } => format!("{{\"active\":{port}}}"),
        ReplyTail::Passive { token } => format!("{{\"passive\":{}}}", hex(token.as_bytes())),
        _ => "\"unknown\"".to_string(),
    }
}

fn reply_json(name: &WireName, tail: &ReplyTail, position: u64) -> String {
    format!(
        "{{\"name\":{},\"tail\":{},\"pos\":{}}}",
        hex(name.as_bytes()),
        tail_json(tail),
        position
    )
}

/// The message's fields, without braces.
fn msg_fields(message: &DccMessage) -> String {
    match message {
        DccMessage::Send(offer) => format!("\"send\":{}", offer_json(offer)),
        DccMessage::Resume(r) => format!(
            "\"resume\":{}",
            reply_json(&r.wire_name, &r.tail, r.position)
        ),
        DccMessage::Accept(a) => format!(
            "\"accept\":{}",
            reply_json(&a.wire_name, &a.tail, a.position)
        ),
        DccMessage::Other { kind } => format!("\"other\":\"{kind:?}\""),
        _ => "\"unknown\":null".to_string(),
    }
}

fn encoded(message: &DccMessage) -> String {
    match message.encode() {
        Ok(body) => hex(&body),
        Err(e) => err(&e),
    }
}

fn dcc_json(ctcp: &Ctcp<'_>, pending: Option<ReplyTailKind>) -> String {
    match parse_dcc(ctcp, pending) {
        Ok(message) => format!("{{{},\"enc\":{}}}", msg_fields(&message), encoded(&message)),
        Err(e) => err(&e),
    }
}

const PENDING: [Option<ReplyTailKind>; 3] = [
    None,
    Some(ReplyTailKind::Active),
    Some(ReplyTailKind::Passive),
];

fn dcc_all(ctcp: &Ctcp<'_>) -> String {
    let parts: Vec<String> = PENDING.iter().map(|&p| dcc_json(ctcp, p)).collect();
    format!("[{}]", parts.join(","))
}

fn out_err(error: &OutboundError) -> String {
    match error {
        OutboundError::TooLong { len, limit } => {
            format!("{{\"err\":\"TooLong\",\"len\":{len},\"limit\":{limit}}}")
        }
        other => err(other),
    }
}

fn line_json(result: Result<OutboundLine, OutboundError>) -> String {
    match result {
        Ok(line) => format!("{{\"ok\":{}}}", hex(line.as_bytes())),
        Err(e) => out_err(&e),
    }
}

const NICKS: [&[u8]; 2] = [b"me", b"Me[1]^"];
const MAPPINGS: [CaseMapping; 3] = [
    CaseMapping::Ascii,
    CaseMapping::Rfc1459,
    CaseMapping::Rfc1459Strict,
];

fn irc_json(line: &[u8]) -> String {
    let message = match IrcMessage::parse(line) {
        Ok(message) => message,
        Err(e) => return err(&e),
    };
    let tags: Vec<String> = message
        .tags()
        .map(|t| format!("[{},{}]", hex(t.key), opt_hex(t.value)))
        .collect();
    let params: Vec<String> = message.params().iter().map(|p| hex(p)).collect();
    let inbound = match inbound_ctcp(&message) {
        None => "null".to_string(),
        Some(Err(e)) => err(&e),
        Some(Ok(c)) => {
            let mut offer = Vec::new();
            for nick in NICKS {
                for mapping in MAPPINGS {
                    offer.push(c.may_carry_dcc_offer(nick, mapping).to_string());
                }
            }
            let carrier = match c.carrier {
                CtcpCarrier::Privmsg => "Privmsg",
                CtcpCarrier::Notice => "Notice",
                _ => "unknown",
            };
            format!(
                "{{\"carrier\":\"{carrier}\",\"target\":{},\"sender\":{},\"ctcp\":{},\"offer\":[{}],\"dcc\":{}}}",
                hex(c.target),
                opt_hex(c.sender),
                ctcp_json(&c.ctcp),
                offer.join(","),
                dcc_all(&c.ctcp)
            )
        }
    };
    format!(
        "{{\"tags\":[{}],\"source\":{},\"nick\":{},\"command\":{},\"params\":[{}],\"len\":{},\"inbound\":{}}}",
        tags.join(","),
        opt_hex(message.source()),
        opt_hex(message.source_nick()),
        hex(message.command()),
        params.join(","),
        message.message_len(),
        inbound
    )
}

fn framer_json(chunks: &[&[u8]]) -> String {
    let mut framer = LineFramer::new();
    let mut out = Vec::new();
    for chunk in chunks {
        let mut rest = *chunk;
        let mut steps = Vec::new();
        while !rest.is_empty() {
            let step = framer.push(rest);
            let frame = match step.frame {
                None => "null".to_string(),
                Some(Frame::Line(line)) => format!("{{\"line\":{}}}", hex(line)),
                Some(Frame::Oversized(why)) => format!("{{\"over\":\"{why:?}\"}}"),
                Some(_) => "\"unknown\"".to_string(),
            };
            steps.push(format!("[{},{}]", step.consumed, frame));
            rest = &rest[step.consumed..];
        }
        out.push(format!(
            "{{\"steps\":[{}],\"pending\":{},\"disc\":{}}}",
            steps.join(","),
            framer.pending(),
            framer.is_discarding()
        ));
    }
    let hexes: Vec<String> = chunks.iter().map(|c| hex(c)).collect();
    format!(
        "{{\"chunks\":[{}],\"out\":[{}]}}",
        hexes.join(","),
        out.join(",")
    )
}

fn ctcp_parse_json(body: &[u8], len: usize, threshold: usize) -> String {
    let context = LineContext::new(len).with_threshold(threshold);
    let out = match parse_ctcp(body, context) {
        Ok(c) => ctcp_json(&c),
        Err(e) => err(&e),
    };
    format!(
        "{{\"op\":\"parse\",\"in\":{},\"len\":{len},\"thr\":{threshold},\"out\":{out}}}",
        hex(body)
    )
}

fn ctcp_encode_json(tag: &[u8], args: &[u8]) -> String {
    let out = match encode_ctcp(tag, args) {
        Ok(body) => hex(&body),
        Err(e) => err(&e),
    };
    format!(
        "{{\"op\":\"encode\",\"tag\":{},\"args\":{},\"out\":{out}}}",
        hex(tag),
        hex(args)
    )
}

/// Everything the `ctcp` fuzz target calls, on one input.
fn ctcp_fuzz_json(data: &[u8]) -> Option<String> {
    let (&selector, body) = data.split_first()?;
    let selector = usize::from(selector);
    let parse = match parse_ctcp(body, LineContext::new(selector * 4)) {
        Ok(c) => ctcp_json(&c),
        Err(e) => err(&e),
    };
    let budget = LineBudget::reserving(selector * 3);
    let line = line_json(OutboundLine::new(body, budget));
    let enc = match encode_ctcp(b"X", body) {
        Ok(b) => hex(&b),
        Err(e) => err(&e),
    };
    let name = match WireName::new(body) {
        Ok(n) => hex(n.as_bytes()),
        Err(e) => err(&e),
    };
    let (nick, nick_line) = match BotNick::parse(body) {
        Ok(n) => (hex(n.as_bytes()), line_json(privmsg(&n, b"x", budget))),
        Err(e) => (out_err(&e), "null".to_string()),
    };
    let bot = BotNick::parse(b"Bot").unwrap();
    Some(format!(
        "{{\"op\":\"fuzz\",\"in\":{},\"out\":{{\"parse\":{parse},\"line\":{line},\"enc\":{enc},\"name\":{name},\"nick\":{nick},\"nick_line\":{nick_line},\"privmsg\":{},\"ctcp_privmsg\":{}}}}}",
        hex(data),
        line_json(privmsg(&bot, body, budget)),
        line_json(ctcp_privmsg(&bot, body, budget)),
    ))
}

fn dcc_parse_json(body: &[u8], len: usize) -> String {
    let out = match parse_ctcp(body, LineContext::new(len)) {
        Ok(c) => dcc_all(&c),
        Err(e) => format!("{{\"ctcp_err\":\"{e:?}\"}}"),
    };
    format!(
        "{{\"op\":\"parse\",\"in\":{},\"len\":{len},\"out\":{out}}}",
        hex(body)
    )
}

fn dcc_encode_json(message: &DccMessage) -> String {
    format!(
        "{{\"op\":\"encode\",\"msg\":{{{}}},\"out\":{}}}",
        msg_fields(message),
        encoded(message)
    )
}

fn number_json(field: &[u8]) -> String {
    let size = [b"\x01DCC SEND f 3232235777 5 ", field, b"\x01"].concat();
    let port = [b"\x01DCC SEND f 3232235777 ", field, b" 1\x01"].concat();
    let ctx = LineContext::new(100);
    format!(
        "{{\"in\":{},\"size\":{},\"port\":{}}}",
        hex(field),
        dcc_json(&parse_ctcp(&size, ctx).unwrap(), None),
        dcc_json(&parse_ctcp(&port, ctx).unwrap(), None)
    )
}

fn budget_of(reserved: Option<usize>) -> LineBudget {
    reserved.map_or_else(LineBudget::default, LineBudget::reserving)
}

fn opt_num(n: Option<usize>) -> String {
    n.map_or_else(|| "null".to_string(), |n| n.to_string())
}

fn outbound_json(op: &str, nick: &[u8], input: &[u8], reserved: Option<usize>) -> String {
    let budget = budget_of(reserved);
    let out = match op {
        "line" => match OutboundLine::new(input, budget) {
            Ok(l) => format!(
                "{{\"ok\":{},\"wire\":{}}}",
                hex(l.as_bytes()),
                hex(&l.to_wire())
            ),
            Err(e) => out_err(&e),
        },
        "nick" => match BotNick::parse(input) {
            Ok(n) => format!("{{\"ok\":{}}}", hex(n.as_bytes())),
            Err(e) => out_err(&e),
        },
        "privmsg" => line_json(privmsg(&BotNick::parse(nick).unwrap(), input, budget)),
        "ctcp_privmsg" => line_json(ctcp_privmsg(&BotNick::parse(nick).unwrap(), input, budget)),
        "source" => LineBudget::for_source(input).limit().to_string(),
        "budget" => budget.limit().to_string(),
        _ => unreachable!(),
    };
    format!(
        "{{\"op\":\"{op}\",\"nick\":{},\"in\":{},\"res\":{},\"out\":{out}}}",
        hex(nick),
        hex(input),
        opt_num(reserved)
    )
}

/// `kind`, `pack` ("Number", "Crc32" or ""), and `v` (0 for a plain REMOVE).
fn xdcc_json(kind: &str, pack: &str, value: u32, style: XdccStyle, reserved: usize) -> String {
    let pack_ref = || match pack {
        "Number" => PackRef::Number(NonZeroU32::new(value).unwrap()),
        _ => PackRef::Crc32(value),
    };
    let command = match kind {
        "Send" => XdccCommand::Send(pack_ref()),
        "Info" => XdccCommand::Info(pack_ref()),
        "List" => XdccCommand::List,
        "Queue" => XdccCommand::Queue,
        "Cancel" => XdccCommand::Cancel,
        _ => XdccCommand::Remove(NonZeroU32::new(value)),
    };
    let bot = BotNick::parse(b"Bot").unwrap();
    let line = line_json(command.to_line(&bot, style, LineBudget::reserving(reserved)));
    format!(
        "{{\"cmd\":{{\"kind\":\"{kind}\",\"pack\":\"{pack}\",\"v\":{value}}},\"style\":[\"{:?}\",\"{:?}\",\"{:?}\"],\"res\":{reserved},\"out\":{{\"text\":{},\"line\":{line}}}}}",
        style.case,
        style.verb,
        style.pack_form,
        hex(&command.encode(style))
    )
}

// ---------------------------------------------------------------- inputs

/// xorshift64*, so the sample is the same on every run.
struct Rng(u64);

impl Rng {
    fn next(&mut self) -> u64 {
        let mut x = self.0;
        x ^= x >> 12;
        x ^= x << 25;
        x ^= x >> 27;
        self.0 = x;
        x.wrapping_mul(0x2545_F491_4F6C_DD1D)
    }

    fn below(&mut self, n: usize) -> usize {
        (self.next() % n as u64) as usize
    }

    fn chance(&mut self, percent: usize) -> bool {
        self.below(100) < percent
    }

    fn pick<'a, T: ?Sized>(&mut self, items: &[&'a T]) -> &'a T {
        items[self.below(items.len())]
    }
}

const PROTOCOL_BYTES: &[u8] = b"  ::\x01@;=\"0123456789aDCSENDx.\r\n\0\xff\x7f\t!#~";

fn random_bytes(rng: &mut Rng, max: usize) -> Vec<u8> {
    let n = rng.below(max + 1);
    (0..n)
        .map(|_| {
            if rng.chance(70) {
                PROTOCOL_BYTES[rng.below(PROTOCOL_BYTES.len())]
            } else {
                rng.next() as u8
            }
        })
        .collect()
}

fn random_ipv6(rng: &mut Rng) -> Vec<u8> {
    let groups = 1 + rng.below(9);
    let mut out = Vec::new();
    let ellipsis = if rng.chance(60) {
        rng.below(groups + 1)
    } else {
        usize::MAX
    };
    for i in 0..groups {
        if i == ellipsis {
            out.extend_from_slice(b"::");
        } else if i > 0 {
            out.push(b':');
        }
        if i == groups - 1 && rng.chance(20) {
            out.extend_from_slice(
                rng.pick(&["1.2.3.4", "8.8.8.8", "01.2.3.4", "1.2.3", "256.0.0.1"])
                    .as_bytes(),
            );
        } else {
            let digits = 1 + rng.below(5);
            for _ in 0..digits {
                out.push(b"0123456789abcdefABCDEFg"[rng.below(23)]);
            }
        }
    }
    if ellipsis == groups {
        out.extend_from_slice(b"::");
    }
    out
}

const DCC_WORDS: &[&str] = &[
    "f",
    "file.bin",
    "\"a b\"",
    "\"",
    "a",
    "b.bin",
    "report",
    "2024",
    "0",
    "00",
    "000000000000000000000",
    "1",
    "5",
    "5000",
    "65535",
    "65536",
    "70000",
    "-1",
    "+5",
    "1k",
    "18446744073709551615",
    "18446744073709551616",
    "3232235777",
    "4294967295",
    "4294967296",
    "16777215",
    "16777216",
    "199",
    "192.168.1.1",
    "0.0.0.1",
    "01.2.3.4",
    "1.2.3",
    "999.1.1.1",
    "::1",
    "::",
    "::::",
    "::ffff:8.8.8.8",
    "2001:db8::1",
    "1:2:3:4:5:6:7:8",
    "1:2:3:4:5:6:7::",
    "::1.2.3.4",
    "1::2::3",
    "fe80::1%eth0",
    "12345::",
    "::ffff:1.2.3.04",
    "1:2:3:4:5:6:1.2.3.4",
    "1.2.3.4::",
    "00001::",
    "::00001",
    "0000:0:0:0:0:0:0:1",
    "0:0:0:0:0:0:0:00001",
    "1:2:3:4:5:6:7:8:9",
    "::1:2:3:4:5:6:7",
    "::1:2:3:4:5:6:7:8",
    "1:2:3:4:5:6::7:8",
    "1:2:3:4:5:6:7:1.2.3.4",
    "::1.2.3.4.5",
    "::ffff:255.255.255.255",
    "::ffff:256.1.1.1",
    "FFFF::ABCD",
    "1:::2",
    ":1::2",
    "1::2:",
    "::0:0:0:0:0:0:0",
    "0::",
    "1.2.3.4.5",
    "1..2.3",
    "1.2.3.",
    "000.1.2.3",
    "0.0.0.0",
    "255.255.255.255",
    "host.example",
    "ab-7",
    "t",
    "77",
    "a\"b",
    "\x7f",
    "\"x\"",
    "x\"",
];

fn dcc_args(rng: &mut Rng) -> Vec<u8> {
    let words = rng.below(8);
    let mut out = Vec::new();
    for i in 0..words {
        if i > 0 || rng.chance(20) {
            out.extend(std::iter::repeat_n(b' ', 1 + usize::from(rng.chance(15))));
        }
        match rng.below(20) {
            0 => out.extend(random_bytes(rng, 6)),
            1 => out.extend(random_ipv6(rng)),
            2 => out.extend(std::iter::repeat_n(b'x', 60 + rng.below(8))),
            3 => out.extend((rng.next() % 100_000).to_string().bytes()),
            _ => out.extend_from_slice(rng.pick(DCC_WORDS).as_bytes()),
        }
    }
    if rng.chance(10) {
        out.push(b' ');
    }
    out
}

fn dcc_body(rng: &mut Rng) -> Vec<u8> {
    let mut body = vec![1u8];
    body.extend_from_slice(
        rng.pick(&["DCC", "dcc", "DcC", "TDCC", "VERSION", "", "DCC "])
            .as_bytes(),
    );
    body.push(b' ');
    body.extend_from_slice(
        rng.pick(&[
            "SEND", "RESUME", "ACCEPT", "send", "accept", "TSEND", "SSEND", "CHAT", "SCHAT", "SE",
            "",
        ])
        .as_bytes(),
    );
    body.push(b' ');
    body.extend(dcc_args(rng));
    if rng.chance(75) {
        body.push(1);
        if rng.chance(10) {
            body.extend(random_bytes(rng, 5));
        }
    }
    body
}

fn irc_line(rng: &mut Rng) -> Vec<u8> {
    let mut line = Vec::new();
    if rng.chance(20) {
        line.push(b'@');
        if rng.chance(3) {
            let n = rng.pick(&[&8188usize, &8189, &8190, &8191]);
            line.extend(std::iter::repeat_n(b'a', *n));
        } else {
            let n = rng.below(4);
            for i in 0..n {
                if i > 0 {
                    line.push(b';');
                }
                line.extend_from_slice(
                    rng.pick(&["a=b", "+c", "d=", "x=1\\s2", "", "k"])
                        .as_bytes(),
                );
            }
        }
        if rng.chance(95) {
            line.extend(std::iter::repeat_n(b' ', 1 + rng.below(2)));
        }
    }
    if rng.chance(60) {
        line.push(b':');
        if rng.chance(3) {
            line.extend(std::iter::repeat_n(b'n', 440 + rng.below(80)));
        } else {
            line.extend_from_slice(
                rng.pick(&["bot!u@h", "irc.example", "b", "", "a!b", "a@b", "x!y@z!w"])
                    .as_bytes(),
            );
        }
        line.extend(std::iter::repeat_n(b' ', 1 + rng.below(2)));
    }
    line.extend_from_slice(
        rng.pick(&[
            "PRIVMSG", "NOTICE", "privmsg", "Notice", "PING", "001", "12", "C1", "1234", "CMD", "",
        ])
        .as_bytes(),
    );
    let params = if rng.chance(60) { 2 } else { rng.below(4) };
    for i in 0..params {
        line.extend(std::iter::repeat_n(b' ', 1 + usize::from(rng.chance(10))));
        if i == 0 && rng.chance(80) {
            line.extend_from_slice(
                rng.pick(&[
                    "me", "Me[1]^", "ME{1}~", "me[1]~", "#chan", "other,me", "ME",
                ])
                .as_bytes(),
            );
            continue;
        }
        if rng.chance(70) {
            line.push(b':');
        }
        match rng.below(10) {
            0..=5 => line.extend(dcc_body(rng)),
            6 => line.extend(random_bytes(rng, 30)),
            7 => line.extend_from_slice(b"\x01VERSION x\x01"),
            8 => line.extend_from_slice(b"1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16"),
            _ => line.extend_from_slice(b"plain \x01DCC SEND a 1 2 3\x01"),
        }
    }
    if rng.chance(5) {
        let at = rng.below(line.len() + 1);
        line.insert(at, *rng.pick(&[&b'\r', &b'\n', &0u8, &1u8]));
    }
    if rng.chance(4) {
        line.extend(std::iter::repeat_n(b'x', 380 + rng.below(140)));
    }
    line
}

fn stream(rng: &mut Rng) -> Vec<u8> {
    let pieces = rng.below(12);
    let mut out = Vec::new();
    for _ in 0..pieces {
        match rng.below(60) {
            0..=5 => out.extend_from_slice(b"\r\n"),
            6..=8 => out.extend_from_slice(b"\n"),
            9..=10 => out.push(b'\r'),
            11 => out.push(b'@'),
            12 => out.push(b' '),
            13..=14 => out.extend(std::iter::repeat_n(b'x', 505 + rng.below(10))),
            15 => out.extend(std::iter::repeat_n(b't', 8185 + rng.below(10))),
            16..=25 => out.extend(irc_line(rng)),
            _ => out.extend(random_bytes(rng, 40)),
        }
    }
    out
}

fn chunked(rng: &mut Rng, input: &[u8]) -> Vec<Vec<u8>> {
    let mut points: Vec<usize> = (0..rng.below(5))
        .map(|_| rng.below(input.len() + 1))
        .collect();
    points.push(input.len());
    points.sort_unstable();
    let mut start = 0;
    let mut out = Vec::new();
    for point in points {
        out.push(input[start..point].to_vec());
        start = point;
    }
    out
}

fn seeds(target: &str) -> Vec<Vec<u8>> {
    let dir = Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("fuzz/seeds")
        .join(target);
    let mut paths: Vec<PathBuf> = fs::read_dir(dir)
        .unwrap()
        .map(|entry| entry.unwrap().path())
        .collect();
    paths.sort();
    paths.into_iter().map(|p| fs::read(p).unwrap()).collect()
}

fn random_wire_name(rng: &mut Rng) -> WireName {
    loop {
        let words = 1 + rng.below(4);
        let mut name = Vec::new();
        for i in 0..words {
            if i > 0 {
                name.extend(std::iter::repeat_n(b' ', 1 + rng.below(2)));
            }
            if rng.chance(30) {
                let word: Vec<u8> = random_bytes(rng, 8)
                    .into_iter()
                    .filter(|b| !matches!(b, 0 | 1 | b'\r' | b'\n' | b' ' | b'"'))
                    .collect();
                name.extend(word);
            } else {
                name.extend_from_slice(
                    rng.pick(&["a", "report", "2024", "0", "x.y", "9999999999", "\u{e9}"])
                        .as_bytes(),
                );
            }
        }
        if rng.chance(40) {
            name = [b"\"", &name[..], b"\""].concat();
        }
        if let Ok(name) = WireName::new(&name) {
            return name;
        }
    }
}

fn random_token(rng: &mut Rng) -> Token {
    let len = 1 + rng.below(64);
    let bytes: Vec<u8> = (0..len)
        .map(|_| {
            loop {
                let b = 33 + rng.below(94) as u8;
                if b != b'"' {
                    break b;
                }
            }
        })
        .collect();
    Token::new(&bytes).unwrap()
}

fn random_addr(rng: &mut Rng) -> IpAddr {
    match rng.below(4) {
        0 => IpAddr::V4((rng.next() as u32).into()),
        1 => IpAddr::V4(((rng.next() as u32) & 0x00FF_FFFF).into()),
        2 => IpAddr::V6(u128::from(rng.next()).into()),
        _ => IpAddr::V6((((u128::from(rng.next())) << 64) | u128::from(rng.next())).into()),
    }
}

fn random_message(rng: &mut Rng) -> DccMessage {
    let wire_name = random_wire_name(rng);
    let size = |rng: &mut Rng| {
        if rng.chance(70) {
            Some(rng.next() >> rng.below(64))
        } else {
            None
        }
    };
    let tail = |rng: &mut Rng| {
        if rng.chance(50) {
            ReplyTail::Active {
                port: NonZeroU16::new(1 + rng.below(65535) as u16).unwrap(),
            }
        } else {
            ReplyTail::Passive {
                token: random_token(rng),
            }
        }
    };
    match rng.below(5) {
        0 | 1 => DccMessage::Send(DccOffer {
            wire_name,
            endpoint: OfferEndpoint::Active {
                addr: random_addr(rng),
                port: NonZeroU16::new(1 + rng.below(65535) as u16).unwrap(),
            },
            size: size(rng),
        }),
        2 => DccMessage::Send(DccOffer {
            wire_name,
            endpoint: OfferEndpoint::Passive {
                token: random_token(rng),
                claimed_addr: if rng.chance(70) {
                    Some(random_addr(rng))
                } else {
                    None
                },
            },
            size: size(rng),
        }),
        3 => DccMessage::Resume(DccResume {
            wire_name,
            tail: tail(rng),
            position: rng.next() >> rng.below(64),
        }),
        _ => DccMessage::Accept(DccAccept {
            wire_name,
            tail: tail(rng),
            position: rng.next() >> rng.below(64),
        }),
    }
}

// ---------------------------------------------------------------- output

struct Out {
    lines: Vec<String>,
}

/// Set while a fixed-seed random sample is written. Lines written then carry
/// `"k":"s"`, so the Go side can distil the sample and keep every curated or
/// table-sweep line (docs/GO_PORT.md §2).
static SAMPLING: std::sync::atomic::AtomicBool = std::sync::atomic::AtomicBool::new(false);

fn sampling(on: bool) {
    SAMPLING.store(on, std::sync::atomic::Ordering::Relaxed);
}

/// Marks `line`, a JSON object, as a sample line if a sample is being written.
fn tagged(line: &str) -> std::borrow::Cow<'_, str> {
    if SAMPLING.load(std::sync::atomic::Ordering::Relaxed) {
        assert!(line.starts_with('{'), "golden lines are JSON objects");
        std::borrow::Cow::Owned(format!("{{\"k\":\"s\",{}", &line[1..]))
    } else {
        std::borrow::Cow::Borrowed(line)
    }
}

impl Out {
    fn new() -> Self {
        Self { lines: Vec::new() }
    }

    fn push(&mut self, line: String) {
        self.lines.push(tagged(&line).into_owned());
    }

    fn write(self, dir: &Path, area: &str) {
        let path = dir.join(format!("proto_{area}.jsonl"));
        let mut file = fs::File::create(&path).unwrap();
        for line in &self.lines {
            writeln!(file, "{line}").unwrap();
        }
        let size = fs::metadata(&path).unwrap().len();
        println!(
            "{}: {} vectors, {} bytes",
            path.display(),
            self.lines.len(),
            size
        );
        assert!(size < 5_500_000, "{area} vectors are too large");
    }
}

const A: &str = "3232235777";

/// The arguments used by `tests/dcc_vectors.rs` and the property tests.
fn vector_args() -> Vec<Vec<u8>> {
    let x64 = "x".repeat(64);
    let x65 = "x".repeat(65);
    let zeros = "0".repeat(21);
    let mut args: Vec<String> = vec![
        format!("file.bin {A} 5000 1024"),
        format!("\"a b.bin\" {A} 5000 1024"),
        format!("a b.bin {A} 5000 1024"),
        format!("report 2024 {A} 5000 1024"),
        format!("f.bin {A} 5000 99999999999"),
        format!("f.bin {A} 5000 0"),
        "f.bin 2001:db8::1 5000 1024".into(),
        "f.bin 192.168.1.1 5000 1024".into(),
        format!("f.bin  {A}   5000 1024 "),
        "file.bin 199 0 1024 77".into(),
        "a b.bin 199 0 1024 77".into(),
        format!("\"a b.bin\" {A} 0 1024 ab-7"),
        format!("f.bin {A} 5000"),
        format!("\"a b.bin\" {A} 5000"),
        format!("f.bin {A} 70000 1024"),
        format!("f.bin {A} -5000 1024"),
        format!("f.bin {A} 5000 -1"),
        format!("f.bin {A} 5000 +1"),
        format!("f.bin {A} 5000 18446744073709551616"),
        format!("f.bin {A} 5000 1k"),
        format!("f.bin {A} abc 1024"),
        "f.bin 4294967296 5000 1024".into(),
        "f.bin 999.1.1.1 5000 1024".into(),
        "f.bin host.example 5000 1024".into(),
        "f.bin 5000 1024 77".into(),
        format!("f.bin {A} 5000 1024 77"),
        format!("\"f.bin\" {A} 5000 1024 77"),
        format!("f.bin {A} 0 1024"),
        format!("a b.bin {A} 5000"),
        format!("report 2024 {A} 5000"),
        format!("f.bin {A}"),
        format!("\"a b.bin {A} 5000 1024"),
        format!("\"\" {A} 5000 1024"),
        format!("f.bin 199 0 1024 {x65}"),
        "f.bin 199 0 -1 77".into(),
        format!("f.bin {A} 5000 10"),
        format!("\"f.bin\" {A} 5000"),
        format!("\"a  b.bin\" {A} 5000 1024"),
        format!("  a   b  c.bin  {A} 5000 1024"),
        format!("\"a\" b\" {A} 5000 1024"),
        format!("\" {A} 5000 1024"),
        "\"name\"".into(),
        "\"f\" 1".into(),
        "\"f\" 1 2 3 4 5".into(),
        "\"f\" 1 2 3 4 5 6 7 8 9".into(),
        "\"\" 1 2 3 4 5".into(),
        "f 199 00 5 t".into(),
        "\"f\" 199 000 5 t".into(),
        format!("\"f\" {A} {zeros} 5 t"),
        format!("f {A} {zeros} 5"),
        "f 192.168.1.1 05000 001".into(),
        format!("f {A} 5000 {}1", "0".repeat(20)),
        format!("f {A} 65535 18446744073709551615"),
        "f host 0 -1".into(),
        "f host abc -1".into(),
        "f host 5000 -1".into(),
        "f 5 5000 -1".into(),
        format!("f {A} 5000 -1"),
        format!("f host 0 -1 {x65}"),
        format!("f 199 0 -1 {x65}"),
        "f 199 0 -1 ok".into(),
        "f 4294967295 5 1".into(),
        "f 16777216 5 1".into(),
        "f ::ffff:8.8.8.8 5 1".into(),
        "f 2130706433 5 1".into(),
        "f 16777215 5 1".into(),
        "f 0 5 1".into(),
        "f 0.0.0.1 5 1".into(),
        "f 1.2.3 5 1".into(),
        "f 01.2.3.4 5 1".into(),
        "f fe80::1%eth0 5 1".into(),
        "f :::: 5 1".into(),
        "f 199 0 5 t".into(),
        "f 0.0.0.1 0 5 t".into(),
        "f 2001:db8::9 0 5 t".into(),
        "f host.example 0 5 t".into(),
        format!("f 199 0 5 {x64}"),
        "f 199 0 5 !~".into(),
        "f 199 0 5 a\"b".into(),
        format!("f.bin {A} 5000 x"),
        format!("f.bin {A} x 1024"),
        format!("{A} 5000 x 1024"),
        format!("a {A} 70000 1024"),
        "a 2024 0 16777216 70000".into(),
        "".into(),
        "\"pack one.mkv\" 1572395042 40001 734003200".into(),
        "\"pack one.mkv\" 1572395042 0 734003200 12".into(),
        "my file.iso 1572395042 40001 5".into(),
        "hc.bin 199 0 734003200 3".into(),
        "k.bin 93.184.216.34 40001 5".into(),
        "v6.bin 2606:2800:220:1::1 40001 5".into(),
        "big.bin 1572395042 40001 6442450944".into(),
        "file.ext 5000 1024".into(),
        "a b.bin 0 1024 ab-7".into(),
        "\"a b\" 5000 7".into(),
        "\"a b\" 0 7 t".into(),
        "f 70000 1".into(),
        "f 0 1".into(),
        "f x 1".into(),
        "f 5000 -1".into(),
        "f 5000 18446744073709551616".into(),
        "5000 1".into(),
        "\"f\" 5000 1 t".into(),
        "\"\" 5000 1".into(),
        "\"f 5000 1".into(),
        "f 5 1 t".into(),
        "f 0 x t".into(),
        "f 0 1 a\"b".into(),
        "0 1 t".into(),
        "\"f\" 5000 1".into(),
        "\"f\" 0 1".into(),
        "f 5000 1".into(),
        "f 5000 10".into(),
        "f 0 1024 77".into(),
    ];
    args.push(String::new());
    let mut bytes: Vec<Vec<u8>> = args.into_iter().map(String::into_bytes).collect();
    bytes.push(b"caf\xe9 \xff.bin 3232235777 5000 1024".to_vec());
    bytes.push(b"\"\xfe\xff\" 3232235777 5000 1024".to_vec());
    bytes.push(b"f \xff:\xfe 5 1".to_vec());
    bytes.push(b"f 199 0 5 \x7f".to_vec());
    bytes
}

#[test]
#[ignore = "writes golden vectors only when GOLDEN_OUT is set"]
fn export_golden_vectors() {
    let Some(dir) = std::env::var_os("GOLDEN_OUT") else {
        return;
    };
    let dir = PathBuf::from(dir);
    fs::create_dir_all(&dir).unwrap();
    let mut rng = Rng(0x9E37_79B9_7F4A_7C15);

    // IRC lines, with CTCP extraction and DCC decoding of each.
    let mut irc = Out::new();
    let mut unit_lines: Vec<Vec<u8>> = [
        &b":bot!u@h.example PRIVMSG me :hello  there "[..],
        b":irc.example 001 me :hi",
        b":a  CMD   x  y",
        b"CMD x  ",
        b"CMD x :",
        b"PRIVMSG me :\xff\xfe",
        b"C 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 :17",
        b"@a=1;+b;;c=x\\sy;d= :s CMD",
        b"@a=1",
        b"",
        b"   ",
        b":",
        b": CMD",
        b":src",
        b"@t :src",
        b"12",
        b"C1 x",
        b"1234 x",
        b"CMD a\rb",
        b"CMD a\nb",
        b"CMD a\0b",
        b"@a\0 CMD",
        b"CMD\r",
        b"@ CMD",
        b"@; CMD",
        b":b!u@h PRIVMSG Me[1] :\x01DCC SEND a 1 2 3\x01",
        b":b!u@h privmsg me{1} :\x01DCC SEND a 1 2 3\x01",
        b":b!u@h NOTICE Me[1] :\x01DCC SEND a 1 2 3\x01",
        b":b!u@h PRIVMSG #chan :\x01DCC SEND a 1 2 3\x01",
        b":b!u@h PRIVMSG other,Me[1] :\x01DCC SEND a 1 2 3\x01",
        b"PING :\x01X\x01",
        b"PRIVMSG me :plain \x01DCC SEND a 1 2 3\x01",
        b"PRIVMSG me",
        b"PRIVMSG",
        b":bot!u@h NOTICE me :\x01VERSION x\x01",
        b":bot!u@h PRIVMSG me :\x01VERSION",
        b"PRIVMSG me :\x01",
        b"PRIVMSG me :\x01 x",
        b":b!u@h PRIVMSG me :\x01DCC SEND f 3232235777 5000 1024\x01",
        b":b!u@h PRIVMSG me :\x01DCC ACCEPT f 5000 1024\x01",
        b":b!u@h PRIVMSG me :\x01DCC RESUME f 0 1024 t\x01",
    ]
    .iter()
    .map(|l| l.to_vec())
    .collect();
    let exact = [vec![b'@'], vec![b'a'; 8191 - 2], b" ".to_vec()].concat();
    let body = |n: usize| [b"C ".to_vec(), vec![b'x'; n - 2]].concat();
    unit_lines.push([exact.clone(), body(510)].concat());
    unit_lines.push([b"@a ".to_vec(), body(511)].concat());
    unit_lines.push([vec![b'@'], vec![b'a'; 8191 - 1], b" C".to_vec()].concat());
    unit_lines.push(body(511));
    unit_lines.push(body(510));
    unit_lines.push(vec![b'@'; 8192]);
    unit_lines.push(
        [
            b"@".to_vec(),
            vec![b'a'; 4000],
            b" PRIVMSG me :\x01X\x01".to_vec(),
        ]
        .concat(),
    );
    unit_lines.push(
        [
            b":".to_vec(),
            vec![b'n'; 470],
            b" PRIVMSG me :\x01X".to_vec(),
        ]
        .concat(),
    );
    for line in &unit_lines {
        irc.push(format!(
            "{{\"in\":{},\"out\":{}}}",
            hex(line),
            irc_json(line)
        ));
    }
    for seed in seeds("irc_line") {
        irc.push(format!(
            "{{\"in\":{},\"out\":{}}}",
            hex(&seed),
            irc_json(&seed)
        ));
    }
    sampling(true);
    for _ in 0..6000 {
        let line = irc_line(&mut rng);
        irc.push(format!(
            "{{\"in\":{},\"out\":{}}}",
            hex(&line),
            irc_json(&line)
        ));
    }
    sampling(false);
    irc.write(&dir, "irc");

    // Framer steps over chunked streams.
    let mut framer = Out::new();
    let m = vec![b'x'; 510];
    let tags = [vec![b'@'], vec![b'a'; 8191 - 2], b" ".to_vec()].concat();
    let full = [tags.clone(), m.clone()].concat();
    let unit_streams: Vec<Vec<Vec<u8>>> = vec![
        vec![b"A b\r\nC d\n".to_vec()],
        vec![b"\r\n\n\r\nA\r\n".to_vec()],
        vec![b"A\r\r\nB\rC\n".to_vec()],
        vec![b"PING".to_vec(), b"X\n".to_vec()],
        vec![
            [m.clone(), b"\r\n".to_vec()].concat(),
            [m.clone(), b"\n".to_vec()].concat(),
        ],
        vec![
            [m.clone(), b"x\n".to_vec()].concat(),
            [m.clone(), b"\rb\nN\n".to_vec()].concat(),
            [m.clone(), b"\r".to_vec()].concat(),
        ],
        vec![
            [full.clone(), b"\r\n".to_vec()].concat(),
            [tags.clone(), m.clone(), b"x\nN\n".to_vec()].concat(),
        ],
        vec![[vec![b'@'], vec![b'a'; 8191], b" C\nN\n".to_vec()].concat()],
        vec![[vec![b'@'], vec![b'a'; 1000], b"\r\n".to_vec()].concat()],
        vec![vec![b'x'; 4096], vec![b'x'; 4096], b"tail\nA\n".to_vec()],
        vec![[vec![b'x'; 2000], b"PRIVMSG me :evil\r\n".to_vec()].concat()],
        vec![
            b"PART".to_vec(),
            b"IAL\n".to_vec(),
            b"DONE\nNEXT".to_vec(),
            b"NEXT\n".to_vec(),
            [full.clone(), b"\r".to_vec()].concat(),
            b"\n".to_vec(),
        ],
        vec![vec![b'x'; 20_000], b"\nA\n".to_vec()],
    ];
    for chunks in &unit_streams {
        let refs: Vec<&[u8]> = chunks.iter().map(Vec::as_slice).collect();
        framer.push(framer_json(&refs));
    }
    let stream_text = b":a!b@c PRIVMSG me :x y\r\nPING :z\n\r\n@t=1 C\r\n";
    for cut in 0..=stream_text.len() {
        framer.push(framer_json(&[&stream_text[..cut], &stream_text[cut..]]));
    }
    for seed in seeds("irc_line") {
        let cut = seed
            .first()
            .map_or(0, |&b| usize::from(b) * seed.len() / 256);
        framer.push(framer_json(&[&seed[..cut], &seed[cut..]]));
        framer.push(framer_json(&[&seed]));
    }
    sampling(true);
    for _ in 0..1500 {
        let input = stream(&mut rng);
        let chunks = chunked(&mut rng, &input);
        let refs: Vec<&[u8]> = chunks.iter().map(Vec::as_slice).collect();
        framer.push(framer_json(&refs));
    }
    sampling(false);
    framer.write(&dir, "framer");

    // CTCP parse and encode, and the ctcp fuzz target's calls.
    let mut ctcp = Out::new();
    for body in [
        &b"\x01DCC SEND a 1 2 3\x01"[..],
        b"\x01VERSION",
        b"\x01PING 1\x01 trailing \x01DCC x\x01",
        b"hello \x01DCC SEND a 1 2 3\x01",
        b"",
        b" \x01DCC",
        b"\x01",
        b"\x01\x01",
        b"\x01 x\x01",
        b"\x01X a\\\\b\x10n\\a\x01",
        b"\x01X",
        b"\x01A\rb",
        b"\x01A\nb",
        b"\x01A\0b",
    ] {
        for (len, thr) in [(50, 480), (479, 480), (480, 480), (100, 100), (0, 0)] {
            ctcp.push(ctcp_parse_json(body, len, thr));
        }
    }
    ctcp.push(ctcp_parse_json(
        &[vec![1u8], vec![b'x'; 510]].concat(),
        50,
        480,
    ));
    ctcp.push(ctcp_parse_json(
        &[vec![1u8], vec![b'x'; 509]].concat(),
        50,
        480,
    ));
    for (tag, args) in [
        (&b"X"[..], &b"a\\\\b\x10n"[..]),
        (b"", b"x"),
        (b"A B", b"x"),
        (b"X", b"a\x01b"),
        (b"X", b"a\rb"),
        (b"X", b"a\nb"),
        (b"X", b"a\0b"),
        (b"a\x01b", b""),
        (b"a\rb", b""),
        (b"X", b"y"),
        (b"X", b""),
    ] {
        ctcp.push(ctcp_encode_json(tag, args));
    }
    ctcp.push(ctcp_encode_json(b"AB", &[b'x'; 505]));
    ctcp.push(ctcp_encode_json(b"AB", &[b'x'; 506]));
    for seed in seeds("ctcp") {
        if let Some(line) = ctcp_fuzz_json(&seed) {
            ctcp.push(line);
        }
    }
    sampling(true);
    for _ in 0..4000 {
        let body = if rng.chance(70) {
            dcc_body(&mut rng)
        } else {
            random_bytes(&mut rng, 60)
        };
        let len = rng.below(600);
        let thr = *rng.pick(&[&480usize, &0, &100, &len]);
        ctcp.push(ctcp_parse_json(&body, len, thr));
        let tag = random_bytes(&mut rng, 6);
        let args = random_bytes(&mut rng, 40);
        ctcp.push(ctcp_encode_json(&tag, &args));
        let mut data = vec![rng.next() as u8];
        data.extend(if rng.chance(50) {
            dcc_body(&mut rng)
        } else {
            random_bytes(&mut rng, 40)
        });
        ctcp.push(ctcp_fuzz_json(&data).unwrap());
    }
    sampling(false);
    ctcp.write(&dir, "ctcp");

    // DCC parse and encode.
    let mut dcc = Out::new();
    for args in vector_args() {
        for kind in ["SEND", "RESUME", "ACCEPT"] {
            for closed in [true, false] {
                let mut body = [b"\x01DCC ", kind.as_bytes(), b" ", &args[..]].concat();
                if closed {
                    body.push(1);
                }
                for len in [100, 480] {
                    dcc.push(dcc_parse_json(&body, len));
                }
            }
        }
    }
    for body in [
        &b"\x01DCC SEND \x10\" 0 0 10 0\x010"[..],
        b"\x01dcc send f 3232235777 5 1\x01",
        b"\x01DcC SeNd f 3232235777 5 1\x01",
        b"\x01DCC TSEND f 1 2 3\x01",
        b"\x01TDCC SEND f 3232235777 5 1\x01",
        b"\x01TDCC\x01",
        b"\x01DCC SSEND f 3232235777 5 1\x01",
        b"\x01DCC CHAT chat 3232235777 5\x01",
        b"\x01DCC SCHAT chat 3232235777 5\x01",
        b"\x01DCC NEWTHING f\x01",
        b"\x01DCC SE\x01",
        b"\x01VERSION\x01",
        b"\x01DCC\x01",
        b"\x01DCC \x01",
        b"\x01DCC    \x01",
        b"\x01DCC \xc5\xbfEND f 3232235777 5 1\x01",
    ] {
        dcc.push(dcc_parse_json(body, 480));
    }
    for seed in seeds("dcc_message") {
        let Some((&selector, args)) = seed.split_first() else {
            continue;
        };
        let kinds: [&[u8]; 4] = [b"SEND ", b"RESUME ", b"ACCEPT ", b""];
        let mut body = [b"\x01DCC ", kinds[usize::from(selector & 3)], args].concat();
        if selector & 16 != 0 {
            body.push(1);
        }
        dcc.push(dcc_parse_json(
            &body,
            if selector & 32 != 0 { 480 } else { 100 },
        ));
    }
    sampling(true);
    for _ in 0..5000 {
        let body = dcc_body(&mut rng);
        let len = *rng.pick(&[&100usize, &479, &480, &0]);
        dcc.push(dcc_parse_json(&body, len));
    }
    sampling(false);
    let name = |text: &[u8]| WireName::new(text).unwrap();
    let port = |p: u16| NonZeroU16::new(p).unwrap();
    let v4 = |v: u32| IpAddr::V4(v.into());
    let token = Token::new(b"t").unwrap();
    let fixed = [
        DccMessage::Send(DccOffer {
            wire_name: name(b"a b"),
            endpoint: OfferEndpoint::Active {
                addr: v4(3_232_235_777),
                port: port(5),
            },
            size: None,
        }),
        DccMessage::Send(DccOffer {
            wire_name: name(b"\"a b\""),
            endpoint: OfferEndpoint::Active {
                addr: v4(3_232_235_777),
                port: port(5),
            },
            size: None,
        }),
        DccMessage::Send(DccOffer {
            wire_name: name(b"f"),
            endpoint: OfferEndpoint::Active {
                addr: v4(5),
                port: port(5),
            },
            size: Some(1),
        }),
        DccMessage::Send(DccOffer {
            wire_name: name(b"f"),
            endpoint: OfferEndpoint::Passive {
                token,
                claimed_addr: Some(v4(5)),
            },
            size: Some(1),
        }),
        DccMessage::Send(DccOffer {
            wire_name: name(b"f"),
            endpoint: OfferEndpoint::Passive {
                token,
                claimed_addr: None,
            },
            size: None,
        }),
        DccMessage::Send(DccOffer {
            wire_name: name(b"f"),
            endpoint: OfferEndpoint::Passive {
                token,
                claimed_addr: None,
            },
            size: Some(u64::MAX),
        }),
        DccMessage::Send(DccOffer {
            wire_name: name(&[b'n'; 490]),
            endpoint: OfferEndpoint::Active {
                addr: v4(3_232_235_777),
                port: port(5000),
            },
            size: Some(1024),
        }),
        DccMessage::Send(DccOffer {
            wire_name: name(&[b'n'; 470]),
            endpoint: OfferEndpoint::Active {
                addr: v4(3_232_235_777),
                port: port(5000),
            },
            size: Some(1024),
        }),
        DccMessage::Resume(DccResume {
            wire_name: name(&[b'n'; 500]),
            tail: ReplyTail::Active { port: port(1) },
            position: 1,
        }),
        DccMessage::Other {
            kind: DccKind::Chat,
        },
        DccMessage::Send(DccOffer {
            wire_name: name(b"f"),
            endpoint: OfferEndpoint::Active {
                addr: "::ffff:8.8.8.8".parse().unwrap(),
                port: port(5),
            },
            size: Some(1),
        }),
    ];
    for message in &fixed {
        dcc.push(dcc_encode_json(message));
    }
    sampling(true);
    for _ in 0..3000 {
        let message = random_message(&mut rng);
        dcc.push(dcc_encode_json(&message));
    }
    sampling(false);
    dcc.write(&dir, "dcc");

    // Number fields, through the size and port fields.
    let mut number = Out::new();
    for field in [
        &b"0"[..],
        b"00123",
        b"18446744073709551615",
        b"-1",
        b"+5",
        b"1k",
        b"0x10",
        b"\xd9\xa1",
        b"18446744073709551616",
        b"99999999999999999999",
        b"000000000000000000001",
        b"00000000000000000000",
        b"000000000000000000000",
        b"-0",
        b"65535",
        b"65536",
        b"4294967296",
    ] {
        number.push(number_json(field));
    }
    sampling(true);
    for _ in 0..3000 {
        let n = 1 + rng.below(24);
        let field: Vec<u8> = (0..n)
            .map(|_| {
                if rng.chance(90) {
                    b'0' + rng.below(10) as u8
                } else {
                    *rng.pick(&[&b'-', &b'+', &b'x', &b'.', &b':', &0xd9u8, &b'a'])
                }
            })
            .collect();
        number.push(number_json(&field));
    }
    sampling(false);
    number.write(&dir, "number");

    // Outbound builders.
    let mut outbound = Out::new();
    let source = [
        vec![b'n'; 30],
        b"!".to_vec(),
        vec![b'u'; 12],
        b"@".to_vec(),
        vec![b'h'; 63],
    ]
    .concat();
    outbound.push(outbound_json("budget", b"", b"", None));
    for r in [0, 1, 100, 109, 509, 510, 511, 1 << 40] {
        outbound.push(outbound_json("budget", b"", b"", Some(r)));
    }
    for src in [&source[..], b"", b"nick!user@host.example", &[0u8; 600]] {
        outbound.push(outbound_json("source", b"", src, None));
    }
    for (line, r) in [
        (vec![b'x'; 410], Some(100)),
        (vec![b'x'; 411], Some(100)),
        (vec![b'x'; 510], Some(0)),
        (vec![b'x'; 511], Some(0)),
        (b"x".to_vec(), Some(510)),
        (b"PRIVMSG a :b\r\nQUIT".to_vec(), None),
        (b"A\rB".to_vec(), None),
        (b"A\nB".to_vec(), None),
        (b"A\0B".to_vec(), None),
        (b"".to_vec(), None),
        (b"@a=1 PING".to_vec(), None),
        (b"PING :x".to_vec(), None),
    ] {
        outbound.push(outbound_json("line", b"", &line, r));
    }
    let mut nicks: Vec<Vec<u8>> = [
        &b"[Bot]|xdcc-1"[..],
        b"",
        b"a\rb",
        b"a\nb",
        b"a\0b",
        b"a\x01b",
        b"a b",
        b"a,b",
        b"a!b",
        b"a@b",
        b"a*",
        b":a",
        b"#chan",
        b"$*",
        b"bot\tname",
        b"bot\x1bname",
        b"bot\x7fname",
        "n\u{e4}me".as_bytes(),
    ]
    .iter()
    .map(|n| n.to_vec())
    .collect();
    nicks.push(vec![b'a'; 64]);
    nicks.push(vec![b'a'; 65]);
    for byte in 0..=255u8 {
        nicks.push(vec![b'a', byte, b'b']);
        nicks.push(vec![byte, b'a']);
    }
    for nick in &nicks {
        outbound.push(outbound_json("nick", b"", nick, None));
    }
    for text in [
        &b"a\r\nQUIT"[..],
        b"\x01DCC x\x01",
        b"a\0",
        b"hi there",
        &[b'x'; 500],
        &[b'x'; 388],
        &[b'x'; 389],
        b"",
    ] {
        outbound.push(outbound_json("privmsg", b"Bot", text, None));
    }
    for body in [
        &b"\x01X y\x01"[..],
        b"plain",
        b"\x01X",
        b"X\x01",
        b"\x01X\x01Y\x01",
        b"\x01",
        b"",
        b"\x01\x01",
    ] {
        outbound.push(outbound_json("ctcp_privmsg", b"Bot", body, None));
    }
    sampling(true);
    for _ in 0..2500 {
        let r = if rng.chance(20) {
            None
        } else {
            Some(rng.below(530))
        };
        let mut input = random_bytes(&mut rng, 40);
        if rng.chance(15) {
            input.extend(std::iter::repeat_n(b'x', 380 + rng.below(150)));
        }
        let op = rng.pick(&["line", "nick", "privmsg", "ctcp_privmsg"]);
        let nick = rng.pick(&["Bot", "[Bot]|xdcc-1", "n"]).as_bytes();
        if op == "ctcp_privmsg" && rng.chance(60) {
            input = [
                b"\x01".to_vec(),
                input.into_iter().filter(|&b| b != 1).collect(),
                b"\x01".to_vec(),
            ]
            .concat();
        }
        outbound.push(outbound_json(op, nick, &input, r));
    }
    sampling(false);
    outbound.write(&dir, "outbound");

    // XDCC builders.
    let mut xdcc = Out::new();
    let styles = |i: usize| XdccStyle {
        case: if i & 1 == 0 {
            XdccCase::Upper
        } else {
            XdccCase::Lower
        },
        verb: if i & 2 == 0 {
            XdccVerb::Send
        } else {
            XdccVerb::Get
        },
        pack_form: if i & 4 == 0 {
            XdccPackForm::Hash
        } else {
            XdccPackForm::Bare
        },
    };
    for i in 0..8 {
        let style = styles(i);
        for (kind, pack, value) in [
            ("Send", "Number", 5),
            ("Send", "Number", 12),
            ("Send", "Number", u32::MAX),
            ("Send", "Crc32", 0xAB12),
            ("Send", "Crc32", 0xABCD_1234),
            ("Send", "Crc32", 0),
            ("Info", "Number", 7),
            ("Info", "Crc32", 0xDEAD_BEEF),
            ("List", "", 0),
            ("Queue", "", 0),
            ("Cancel", "", 0),
            ("Remove", "", 0),
            ("Remove", "", 3),
        ] {
            for reserved in [109, 500, 497, 0] {
                xdcc.push(xdcc_json(kind, pack, value, style, reserved));
            }
        }
    }
    sampling(true);
    for _ in 0..1500 {
        let style = styles(rng.below(8));
        let kind = rng.pick(&["Send", "Info", "List", "Queue", "Cancel", "Remove"]);
        let (pack, value) = match kind {
            "Send" | "Info" if rng.chance(50) => (
                "Number",
                1 + (rng.next() as u32 >> rng.below(32)).max(1) - 1,
            ),
            "Send" | "Info" => ("Crc32", rng.next() as u32),
            "Remove" => ("", (rng.next() as u32) >> rng.below(32)),
            _ => ("", 0),
        };
        let value = if pack == "Number" {
            value.max(1)
        } else {
            value
        };
        xdcc.push(xdcc_json(kind, pack, value, style, 470 + rng.below(40)));
    }
    sampling(false);
    xdcc.write(&dir, "xdcc");
}
