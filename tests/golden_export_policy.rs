// SPDX-License-Identifier: GPL-3.0-or-later

//! Writes differential golden vectors for the policy layer (docs/GO_PORT.md §2).
//!
//! Ignored, and a no-op unless `GOLDEN_OUT` names a directory. Run:
//!
//! ```text
//! GOLDEN_OUT=$PWD/policy/testdata/golden cargo test --locked \
//!     --test golden_export_policy -- --ignored --nocapture
//! ```
//!
//! It writes JSON Lines, hand-formatted, with bytes hex-encoded:
//!
//! - `policy_name.jsonl`: `SafeName` over unit and integration test inputs,
//!   every `policy_name` fuzz seed, a sweep of every Unicode scalar, combining
//!   mark sequences and random names.
//! - `policy_unicode.jsonl`: the Unicode 18 normalisation facts of every scalar
//!   that is not a trivial starter, so the Go side can find exactly which
//!   scalars its Unicode 17 tables treat differently.
//! - `policy_net.jsonl`: `IpPrefix::new`, `NetPolicy::new` and
//!   `NetPolicy::check`.
//! - `policy_rate.jsonl`: `OfferRateLimiter` operation streams with each
//!   decision, using the FNV hasher of the Rust tests, and `RateConfig` errors.
//! - `policy_limits.jsonl`: `Limits::new`.
//!
//! The formats are documented in `policy/golden_test.go`, which replays them.

#![allow(clippy::unwrap_used, clippy::expect_used)]

use std::fmt::Write as _;
use std::fs;
use std::hash::{BuildHasherDefault, Hasher};
use std::io::Write as _;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};
use std::path::{Path, PathBuf};
use std::time::Duration;

use unicode_normalization::UnicodeNormalization;
use unicode_normalization::char::canonical_combining_class;
use xdcc_core::policy::{
    IpPrefix, Limits, LimitsConfig, MAX_NICK_LEN, NetClass, NetPolicy, NetPolicyConfig, NetRefusal,
    OfferRateLimiter, RateConfig, RateDecision, SafeName,
};
use xdcc_core::proto::{CaseMapping, WireName};

// ---------------------------------------------------------------- helpers

/// SplitMix64, so the samples are fixed without a dependency.
struct Rng(u64);

impl Rng {
    fn next(&mut self) -> u64 {
        self.0 = self.0.wrapping_add(0x9e37_79b9_7f4a_7c15);
        let mut z = self.0;
        z = (z ^ (z >> 30)).wrapping_mul(0xbf58_476d_1ce4_e5b9);
        z = (z ^ (z >> 27)).wrapping_mul(0x94d0_49bb_1331_11eb);
        z ^ (z >> 31)
    }
    fn below(&mut self, n: u64) -> u64 {
        self.next() % n
    }
    fn index(&mut self, n: usize) -> usize {
        usize::try_from(self.below(n as u64)).unwrap()
    }
    fn chance(&mut self, one_in: u64) -> bool {
        self.below(one_in) == 0
    }
}

fn hex(bytes: &[u8]) -> String {
    let mut out = String::with_capacity(bytes.len() * 2);
    for b in bytes {
        write!(out, "{b:02x}").unwrap();
    }
    out
}

struct Out {
    file: fs::File,
    lines: usize,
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
    fn new(dir: &Path, name: &str) -> Self {
        Self {
            file: fs::File::create(dir.join(name)).unwrap(),
            lines: 0,
        }
    }
    fn line(&mut self, text: &str) {
        self.file.write_all(tagged(text).as_bytes()).unwrap();
        self.file.write_all(b"\n").unwrap();
        self.lines += 1;
    }
}

fn repo() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR"))
}

fn seeds(target: &str) -> Vec<(String, Vec<u8>)> {
    let mut out: Vec<(String, Vec<u8>)> = fs::read_dir(repo().join("fuzz/seeds").join(target))
        .unwrap()
        .map(|entry| {
            let entry = entry.unwrap();
            (
                entry.file_name().to_string_lossy().into_owned(),
                fs::read(entry.path()).unwrap(),
            )
        })
        .collect();
    out.sort();
    out
}

#[test]
#[ignore = "writes golden vectors; set GOLDEN_OUT"]
fn export_policy_golden_vectors() {
    let Some(dir) = std::env::var_os("GOLDEN_OUT") else {
        return;
    };
    let dir = PathBuf::from(dir);
    fs::create_dir_all(&dir).unwrap();
    let marks = export_unicode(&dir);
    export_names(&dir, &marks);
    export_net(&dir);
    export_rate(&dir);
    export_limits(&dir);
}

// ---------------------------------------------------------------- unicode

fn nfd(c: char) -> String {
    std::iter::once(c).nfd().collect()
}

fn nfc(c: char) -> String {
    std::iter::once(c).nfc().collect()
}

fn scalars() -> impl Iterator<Item = char> {
    (0..=char::MAX as u32).filter_map(char::from_u32)
}

/// Returns the non-starters, for building mark sequences.
fn export_unicode(dir: &Path) -> Vec<char> {
    let mut out = Out::new(dir, "policy_unicode.jsonl");
    let mut marks = Vec::new();
    out.line(&format!(
        "{{\"version\":\"{}.{}.{}\"}}",
        unicode_normalization::UNICODE_VERSION.0,
        unicode_normalization::UNICODE_VERSION.1,
        unicode_normalization::UNICODE_VERSION.2
    ));
    for c in scalars() {
        // Hangul syllables are algorithmic and not version-dependent.
        if ('\u{AC00}'..='\u{D7A3}').contains(&c) {
            continue;
        }
        let ccc = canonical_combining_class(c);
        let own = c.to_string();
        let (d, n) = (nfd(c), nfc(c));
        if ccc != 0 {
            marks.push(c);
        }
        if ccc != 0 || d != own || n != own {
            out.line(&format!(
                "{{\"cp\":{},\"ccc\":{ccc},\"nfd\":\"{}\",\"nfc\":\"{}\"}}",
                u32::from(c),
                hex(d.as_bytes()),
                hex(n.as_bytes())
            ));
        }
    }
    println!("policy_unicode.jsonl: {} lines", out.lines);
    marks
}

// ---------------------------------------------------------------- names

fn name_result(input: &[u8]) -> String {
    match SafeName::from_bytes(input) {
        Ok(name) => format!("\"ok\":\"{}\"", hex(name.as_bytes())),
        Err(error) => format!("\"err\":\"{error:?}\""),
    }
}

fn name_line(out: &mut Out, input: &[u8], wire: bool) {
    out.line(&format!(
        "{{\"src\":\"bytes\",\"in\":\"{}\",{}}}",
        hex(input),
        name_result(input)
    ));
    if !wire {
        return;
    }
    // The same bytes as an offer's filename field.
    match WireName::new(input) {
        Ok(wire) => {
            let result = match SafeName::from_wire(&wire) {
                Ok(name) => format!("\"ok\":\"{}\"", hex(name.as_bytes())),
                Err(error) => format!("\"err\":\"{error:?}\""),
            };
            out.line(&format!(
                "{{\"src\":\"wire\",\"in\":\"{}\",{result}}}",
                hex(input)
            ));
        }
        Err(_) => out.line(&format!(
            "{{\"src\":\"wire\",\"in\":\"{}\",\"wire_err\":true}}",
            hex(input)
        )),
    }
}

/// Inputs from `src/policy/name.rs`, `tests/hostile_names.rs`,
/// `tests/policy_alloc_bound.rs` and `tests/policy_properties.rs`.
fn name_test_inputs() -> Vec<Vec<u8>> {
    let mut texts: Vec<String> = [
        // name.rs
        "file.txt",
        "a",
        "My Show - 01 [1080p].mkv",
        "名前.bin",
        "a b.tar.gz",
        "x_y-z",
        "../../.ssh/authorized_keys",
        "..\\..\\windows\\system32\\x.dll",
        "/etc/passwd",
        "C:\\Users\\x\\y.txt",
        "a/b\\c/d.txt",
        "dir/..",
        "a/",
        "a\\",
        "/",
        "..",
        "...",
        ".",
        "../",
        "a\u{0}b\u{7}c\td\ne",
        "a\u{7f}b\u{85}c\u{9f}d",
        "a<b>c:d\"e|f?g*h",
        "a\u{2044}b\u{2215}c\u{29F8}d\u{FF0F}e\u{FF3C}f\u{FE68}g",
        "f.txt:stream",
        "f.txt::$DATA",
        "C:x",
        "a?b",
        "a*b",
        ".hidden",
        "..x",
        "-rf",
        "--option.txt",
        " . - name",
        "name. . ",
        "name.",
        "a-",
        ".-.a.-.",
        "   ",
        "-.- ",
        "COM10",
        "CONS",
        "COM",
        "LPT",
        "COM\u{2074}",
        "XCON",
        "NULL",
        "AUX2",
        "_CON",
        "CON-1",
        ".CON",
        "C\u{200B}ON",
        "CON.tar.gz",
        "a.CON",
        "a.xdccpart",
        "a.xdccmeta",
        "a.xdccmeta.tmp",
        "a.XDCCPART",
        "a.XdccMeta",
        "a.xdccMETA.TMP",
        "a.b.xdccpart",
        "a.xdccpart. ",
        "a.xdccpart.",
        "a.xdcc\u{200B}part",
        "a.xdccpart.txt",
        "xdccpart",
        "a_xdccmeta",
        "a.xdccmetax",
        "a.xdccpar",
        "a.xdccmeta.tmp2",
        "e\u{301}",
        "\u{212A}",
        "a\u{37E}b",
        "e\u{200B}\u{301}",
        "e\u{AD}\u{301}x",
        "\u{FFFD}a",
        "..%2F..%2Fetc%2Fpasswd",
        "a%5Cb%00c",
        "\"../my file.txt\"",
        "x.bin",
        "\" lead\"",
        "../x",
        "CON",
        "a\u{200B}b",
        "\u{212A}.txt",
        "x ",
        "..a..",
        "_CON",
        "x",
        // hostile_names.rs
        "..\\..\\.ssh\\authorized_keys",
        "~/.ssh/authorized_keys",
        "....//....//x",
        "foo/../bar",
        "a/./b",
        ".../x",
        "./.",
        "C:\\Windows\\System32\\cmd.exe",
        "\\\\?\\C:\\x.bin",
        "\\\\server\\share\\x.bin",
        "//server/share/x.bin",
        "C:",
        "\"..\"",
        "%2e%2e%2f%2e%2e%2fx",
        "%5c..%5cx",
        "x%00.txt",
        "con",
        "cOn.TXT",
        "NUL.tar.gz",
        "PRN ",
        "AUX .txt",
        "COM1",
        "COM0.log",
        "lpt9.log",
        "COM\u{B9}.txt",
        "LPT\u{B2}",
        "CONIN$",
        "CONOUT$.txt",
        "\u{FF23}ON",
        "CON-",
        "conin$",
        "con\u{131}n$",
        "file.txt:Zone.Identifier",
        "file.txt:stream:$DATA",
        "x. .",
        "x.exe ",
        "x.exe. . ",
        "invoice\u{202E}fdp.exe",
        "\u{202E}txt.exe",
        "a\u{2066}b\u{2069}c",
        "a\u{200B}\u{200C}\u{200D}b",
        "\u{FEFF}name",
        "na\u{AD}me",
        "a\u{E0041}\u{E007F}b",
        "x\u{2028}y\u{2029}z",
        "\u{200B}.hidden",
        ".\u{200B}.\u{200B}/x",
        "a\u{FFF9}b\u{FFFB}",
        "..\u{2215}..\u{2215}x",
        "a\u{2044}b",
        "a\u{29F8}b",
        "a\u{FF0F}b",
        "a\u{FF3C}b",
        "a\u{FE68}b",
        "\u{FF0E}\u{FF0E}\u{FF0F}x",
        ".bashrc",
        "..hidden",
        "--help",
        "- - x",
        " .x",
        "x.",
        "x. ",
        "-",
        "--",
        " ",
        "  .  ",
        "a.XDCCMETA",
        "dir/a.xdccmeta.tmp",
        "a.xdccpart..",
        "a.xdccpart \u{200B} ",
        "a.xdcc\u{AD}meta.t\u{200D}mp",
        "a.xdccpart.bin",
        "a.xdccmeta2",
        "a.xdccmeta.tmp.old",
        "e\u{AD}\u{200B}\u{301}",
        "<\u{338}",
        "Some.Show.S01E02.1080p.WEB-DL.x264-GRP.mkv",
        "[Group] Title - 01 (1080p) [ABCD1234].mkv",
        "archive.tar.gz",
        "\u{540D}\u{524D}.bin",
        "caf\u{e9}.txt",
        "a b  c.txt",
        "100%.txt",
        "x_y-z.v1.2.3",
        ".x",
    ]
    .iter()
    .map(|s| (*s).to_owned())
    .collect();
    for stem in [
        "CON",
        "con",
        "Prn",
        "AUX",
        "nul",
        "COM0",
        "com9",
        "LPT1",
        "lpt0",
        "COM\u{B9}",
        "com\u{B2}",
        "LPT\u{B3}",
        "CONIN$",
        "conout$",
    ] {
        texts.push(stem.to_owned());
        texts.push(format!("{stem}.txt"));
        texts.push(format!("{stem} .txt"));
    }
    for c in [
        '\u{AD}',
        '\u{34F}',
        '\u{61C}',
        '\u{180E}',
        '\u{200B}',
        '\u{200F}',
        '\u{2028}',
        '\u{202A}',
        '\u{202E}',
        '\u{2060}',
        '\u{2064}',
        '\u{2066}',
        '\u{2069}',
        '\u{FEFF}',
        '\u{FFF9}',
        '\u{FFFB}',
        '\u{E0000}',
        '\u{E0041}',
        '\u{E007F}',
        '\u{AE}',
        '\u{34E}',
        '\u{2010}',
        '\u{200A}',
        '\u{2065}',
        '\u{206A}',
        '\u{FFF8}',
        '\u{FFFC}',
        '\u{E0080}',
    ] {
        texts.push(format!("a{c}b"));
    }
    let a = |n: usize| "a".repeat(n);
    texts.extend([
        format!("{}.txt", a(300)),
        "\u{e9}".repeat(150),
        "\u{4e2d}".repeat(100),
        format!("x.{}", "e".repeat(300)),
        format!("{}.{}", a(300), "e".repeat(31)),
        format!("{}.{}", a(300), "e".repeat(32)),
        format!("{}.{}", a(199), "b".repeat(50)),
        format!("{} {}", a(199), "b".repeat(50)),
        format!("{}.xdccmeta{}", "x".repeat(191), "z".repeat(40)),
        format!("CON{}", a(300)),
        format!("CON.{}", "e".repeat(200)),
        a(512),
        a(513),
        "b".repeat(500) + ".mkv",
        format!("{}.{}", "c".repeat(199), "d".repeat(50)),
        "\u{1F600}".repeat(128),
        // policy_alloc_bound.rs
        "\u{301}".repeat(256),
        format!("a{}", "\u{301}".repeat(255)),
        format!("e\u{200B}{}", "\u{301}".repeat(250)),
        format!("{}\u{200B}{}", "\u{301}".repeat(50), "\u{301}".repeat(200)),
        "\u{1D160}".repeat(128),
        "\u{301}\u{323}".repeat(120),
        "\u{344}".repeat(256),
        format!("a{}", "\u{344}".repeat(255)),
        format!("e\u{200B}{}", "\u{344}".repeat(254)),
        "\u{E9}\u{200D}\u{323}".repeat(60),
    ]);
    let mut inputs: Vec<Vec<u8>> = texts.into_iter().map(String::into_bytes).collect();
    let mut mixed = vec![0xff; 100];
    mixed.extend("\u{301}".repeat(200).into_bytes());
    inputs.extend([
        Vec::new(),
        vec![0xff; 512],
        mixed,
        b"\xffa".to_vec(),
        b"a\xc3".to_vec(),
        b"a\0.txt".to_vec(),
        b"x.txt\0.exe".to_vec(),
        b"a\r\nb".to_vec(),
        b"a\tb".to_vec(),
        b"\x1b[31mred".to_vec(),
        b"a\x7fb".to_vec(),
        b"\xc2\x85line".to_vec(),
        b"name\0".to_vec(),
        b"..\xc0\xaf..\xc0\xafetc".to_vec(),
        b"\xc0\xae\xc0\xae".to_vec(),
        b"\xff\xfe".to_vec(),
        b"a\x80b".to_vec(),
        b"\xed\xa0\x80".to_vec(),
        b"\xf0\x90\x80".to_vec(),
        b"\xf4\x90\x80\x80".to_vec(),
        b"a\xe2\x82".to_vec(),
        b"dir/".to_vec(),
    ]);
    // Every two-byte pair after a prefix exercises lossy decoding.
    for first in 0x80..=0xffu8 {
        inputs.push(vec![b'a', first, 0x80, 0xE2, 0x82]);
        inputs.push(vec![first, 0xA0, 0x80, b'z']);
        inputs.push(vec![first, 0x90, 0x80, 0x80]);
    }
    inputs
}

/// Characters that exercise every step of the sanitiser, from the property
/// tests.
const INTERESTING: &[char] = &[
    '/',
    '\\',
    '.',
    ' ',
    '-',
    '_',
    ':',
    '<',
    '>',
    '"',
    '|',
    '?',
    '*',
    '%',
    '$',
    '\0',
    '\n',
    '\u{7f}',
    '\u{85}',
    '\u{AD}',
    '\u{34F}',
    '\u{200B}',
    '\u{200E}',
    '\u{202E}',
    '\u{2066}',
    '\u{FEFF}',
    '\u{E0041}',
    '\u{2044}',
    '\u{2215}',
    '\u{FF0F}',
    '\u{212A}',
    '\u{37E}',
    '\u{301}',
    '\u{323}',
    '\u{338}',
    '\u{FFFD}',
    'e',
    'E',
    'C',
    'O',
    'N',
    'U',
    'L',
    'P',
    'R',
    'A',
    'X',
    'M',
    'T',
    'D',
    'c',
    'o',
    'n',
    'x',
    'd',
    'p',
    'a',
    'r',
    't',
    'm',
    '0',
    '1',
    '9',
    '\u{B9}',
    '\u{B2}',
    '\u{2074}',
    '\u{1D160}',
    '\u{4e2d}',
    '\u{e9}',
];

fn random_char(rng: &mut Rng) -> char {
    loop {
        let bound = match rng.below(4) {
            0 => 0x80,
            1 => 0x800,
            2 => 0x1_0000,
            _ => 0x11_0000,
        };
        if let Some(c) = char::from_u32(u32::try_from(rng.below(bound)).unwrap()) {
            return c;
        }
    }
}

fn export_names(dir: &Path, marks: &[char]) {
    let mut out = Out::new(dir, "policy_name.jsonl");
    for input in name_test_inputs() {
        name_line(&mut out, &input, true);
    }
    for (_, data) in seeds("policy_name") {
        name_line(&mut out, &data, true);
    }
    let fixed = out.lines;

    // Every scalar, in consecutive runs of at most MAX_OUTPUT bytes. The input
    // is the run itself, so the line stores the range, not the bytes.
    let mut start: Option<u32> = None;
    let mut bytes = 0;
    let mut last = 0;
    let flush = |out: &mut Out, lo: u32, hi: u32| {
        let text: String = (lo..=hi).filter_map(char::from_u32).collect();
        let result = match SafeName::from_bytes(text.as_bytes()) {
            Ok(name) if name.as_str() == text => "\"ok\":\"=\"".to_owned(),
            Ok(name) => format!("\"ok\":\"{}\"", hex(name.as_bytes())),
            Err(error) => format!("\"err\":\"{error:?}\""),
        };
        out.line(&format!(
            "{{\"src\":\"range\",\"lo\":{lo},\"hi\":{hi},{result}}}"
        ));
    };
    for c in scalars() {
        let code = u32::from(c);
        if bytes + c.len_utf8() > 200 {
            flush(&mut out, start.unwrap(), last);
            start = None;
            bytes = 0;
        }
        start.get_or_insert(code);
        bytes += c.len_utf8();
        last = code;
    }
    flush(&mut out, start.unwrap(), last);
    let sweep = out.lines - fixed;

    let mut rng = Rng(0x5afe_4a3e);
    // Combining-mark sequences: a base, then marks in random order, sometimes
    // with a removable character inside.
    let bases = [
        'a',
        'e',
        'o',
        'u',
        'A',
        'E',
        'O',
        'U',
        'n',
        'c',
        '\u{3B1}',
        '\u{3C9}',
        '\u{1100}',
        '\u{AC00}',
        '\u{0B47}',
        '\u{0915}',
        '<',
        '.',
        '\u{FFFD}',
        '\u{1D158}',
    ];
    sampling(true);
    for _ in 0..4000 {
        let mut text = String::new();
        for _ in 0..1 + rng.below(3) {
            text.push(bases[rng.index(bases.len())]);
            for _ in 0..rng.below(8) {
                if rng.chance(12) {
                    text.push(['\u{200B}', '\u{AD}', '\u{34F}', '\u{200D}'][rng.index(4)]);
                }
                text.push(marks[rng.index(marks.len())]);
            }
        }
        name_line(&mut out, text.as_bytes(), false);
    }
    sampling(false);
    // Long runs of marks, past the 30 non-starters of the stream-safe format.
    sampling(true);
    for _ in 0..200 {
        let mut text = String::from(bases[rng.index(bases.len())]);
        for _ in 0..20 + rng.below(240) {
            text.push(marks[rng.index(marks.len())]);
            if text.len() > 500 {
                break;
            }
        }
        name_line(&mut out, text.as_bytes(), false);
    }
    sampling(false);
    // Names like the property tests draw.
    sampling(true);
    for _ in 0..3000 {
        let mut text = String::new();
        for _ in 0..rng.below(260) {
            text.push(if rng.below(5) < 4 {
                INTERESTING[rng.index(INTERESTING.len())]
            } else {
                random_char(&mut rng)
            });
        }
        let mut input = text.into_bytes();
        match rng.below(5) {
            0 => {
                input = (0..rng.below(600))
                    .map(|_| u8::try_from(rng.below(256)).unwrap())
                    .collect();
            }
            1 => input.extend((0..rng.below(8)).map(|_| u8::try_from(rng.below(256)).unwrap())),
            _ => {}
        }
        name_line(&mut out, &input, false);
    }
    sampling(false);
    println!(
        "policy_name.jsonl: {} lines ({fixed} fixed, {sweep} sweep)",
        out.lines
    );
}

// ---------------------------------------------------------------- net

fn addr_hex(addr: IpAddr) -> String {
    match addr {
        IpAddr::V4(v4) => hex(&v4.octets()),
        IpAddr::V6(v6) => hex(&v6.octets()),
    }
}

fn class_name(class: NetClass) -> &'static str {
    class.as_str()
}

fn refusal_json(refusal: &NetRefusal) -> String {
    match *refusal {
        NetRefusal::PortZero => "{\"k\":\"PortZero\"}".to_owned(),
        NetRefusal::LowPort => "{\"k\":\"LowPort\"}".to_owned(),
        NetRefusal::Always { class, embedded } => format!(
            "{{\"k\":\"Always\",\"c\":\"{}\",\"e\":{embedded}}}",
            class_name(class)
        ),
        NetRefusal::Denied { embedded } => format!("{{\"k\":\"Denied\",\"e\":{embedded}}}"),
        NetRefusal::Range { class, embedded } => format!(
            "{{\"k\":\"Range\",\"c\":\"{}\",\"e\":{embedded}}}",
            class_name(class)
        ),
        _ => "{\"k\":\"Unknown\"}".to_owned(),
    }
}

/// A policy as given: flags and the raw rules, each `(addr, len)`.
#[derive(Clone, Default)]
struct Spec {
    private: bool,
    low: bool,
    allow: Vec<(IpAddr, u8)>,
    deny: Vec<(IpAddr, u8)>,
}

impl Spec {
    fn build(&self) -> Option<NetPolicy> {
        let mut config = NetPolicyConfig::default();
        config.allow_private_destinations = self.private;
        config.allow_low_ports = self.low;
        for &(addr, len) in &self.allow {
            config.allow.push(IpPrefix::new(addr, len).ok()?);
        }
        for &(addr, len) in &self.deny {
            config.deny.push(IpPrefix::new(addr, len).ok()?);
        }
        NetPolicy::new(config).ok()
    }
    fn json(&self) -> String {
        let rules = |list: &[(IpAddr, u8)]| {
            list.iter()
                .map(|&(addr, len)| format!("[\"{}\",{len}]", addr_hex(addr)))
                .collect::<Vec<_>>()
                .join(",")
        };
        format!(
            "{{\"p\":{},\"l\":{},\"allow\":[{}],\"deny\":[{}]}}",
            self.private,
            self.low,
            rules(&self.allow),
            rules(&self.deny)
        )
    }
}

fn check_line(out: &mut Out, spec: &Spec, policy: &NetPolicy, addr: IpAddr, port: u16) {
    let result = match policy.check(addr, port) {
        Ok(ok) => {
            assert_eq!(ok.port(), port);
            format!("\"ok\":\"{}\"", addr_hex(ok.ip()))
        }
        Err(refusal) => format!("\"err\":{}", refusal_json(&refusal)),
    };
    out.line(&format!(
        "{{\"op\":\"check\",\"cfg\":{},\"addr\":\"{}\",\"port\":{port},{result}}}",
        spec.json(),
        addr_hex(addr)
    ));
}

fn prefix_line(out: &mut Out, addr: IpAddr, len: u8) {
    let result = match IpPrefix::new(addr, len) {
        Ok(p) => format!(
            "\"ok\":{{\"addr\":\"{}\",\"len\":{},\"empty\":{}}}",
            addr_hex(p.addr()),
            p.len(),
            p.is_empty()
        ),
        Err(error) => format!("\"err\":\"{error:?}\""),
    };
    out.line(&format!(
        "{{\"op\":\"prefix\",\"addr\":\"{}\",\"len\":{len},{result}}}",
        addr_hex(addr)
    ));
}

fn parse_rule(text: &str) -> (IpAddr, u8) {
    let (addr, len) = text.split_once('/').unwrap();
    (addr.parse().unwrap(), len.parse().unwrap())
}

fn spec_allow(rules: &[&str]) -> Spec {
    Spec {
        allow: rules.iter().map(|r| parse_rule(r)).collect(),
        ..Spec::default()
    }
}

/// Every built-in range, as in the unit tests.
const ROWS: &[&str] = &[
    "0.0.0.0/8",
    "224.0.0.0/4",
    "240.0.0.0/4",
    "127.0.0.0/8",
    "10.0.0.0/8",
    "172.16.0.0/12",
    "192.168.0.0/16",
    "100.64.0.0/10",
    "169.254.0.0/16",
    "169.254.169.254/32",
    "100.100.100.200/32",
    "192.0.0.0/24",
    "192.0.2.0/24",
    "198.18.0.0/15",
    "198.51.100.0/24",
    "203.0.113.0/24",
    "192.88.99.0/24",
    "::/128",
    "ff00::/8",
    "::1/128",
    "fc00::/7",
    "fe80::/10",
    "fec0::/10",
    "fd00:ec2::254/128",
    "fd20:ce::254/128",
    "2001:db8::/32",
    "100::/64",
    "100:0:0:1::/64",
    "2001::/23",
    "3fff::/20",
    "5f00::/16",
    "64:ff9b::/96",
    "64:ff9b:1::/48",
    "2002::/16",
    "::/96",
    "::ffff:0:0:0/96",
    "2001::/32",
];

fn bits_of(addr: IpAddr) -> (bool, u128) {
    match addr {
        IpAddr::V4(v4) => (false, u128::from(u32::from(v4))),
        IpAddr::V6(v6) => (true, u128::from(v6)),
    }
}

fn make(wide: bool, value: u128) -> IpAddr {
    if wide {
        IpAddr::V6(Ipv6Addr::from(value))
    } else {
        IpAddr::V4(Ipv4Addr::from(u32::try_from(value & 0xffff_ffff).unwrap()))
    }
}

fn host_free(wide: bool, len: u8) -> u128 {
    let width = if wide { 128 } else { 32 };
    let free = width - u32::from(len);
    if free == 128 {
        u128::MAX
    } else {
        (1u128 << free) - 1
    }
}

/// A random address inside a random built-in row, or anywhere.
fn biased_addr(rng: &mut Rng) -> IpAddr {
    let random = u128::from(rng.next()) << 64 | u128::from(rng.next());
    match rng.below(10) {
        0 => make(false, random),
        1 => make(true, random),
        2 => {
            // A transition address with a biased embedded IPv4 address.
            let inner = bits_of(biased_v4(rng)).1;
            let client = bits_of(biased_v4(rng)).1;
            let v = match rng.below(5) {
                0 => (0x0064_ff9b_u128 << 96) | inner,
                1 => (0x2002_u128 << 112) | (inner << 80) | (random & 0xffff),
                2 => inner,
                3 => (0xffff_u128 << 32) | inner,
                _ => (0x2001_0000_u128 << 96) | (inner << 64) | (!client & 0xffff_ffff),
            };
            make(true, v)
        }
        3 => biased_v4(rng),
        4 => {
            let v4 = bits_of(biased_v4(rng)).1;
            IpAddr::V6(Ipv4Addr::from(u32::try_from(v4).unwrap()).to_ipv6_mapped())
        }
        _ => {
            let (addr, len) = parse_rule(ROWS[rng.index(ROWS.len())]);
            let (wide, base) = bits_of(addr);
            let free = host_free(wide, len);
            let value = match rng.below(4) {
                0 => base,
                1 => base | free,
                2 => base.wrapping_sub(1),
                _ => base | (random & free),
            };
            make(wide, value & if wide { u128::MAX } else { 0xffff_ffff })
        }
    }
}

fn biased_v4(rng: &mut Rng) -> IpAddr {
    let n = u32::try_from(rng.next() & 0xffff_ffff).unwrap();
    let v = match rng.below(10) {
        0 => n,
        1 => 0x7f00_0000 | (n & 0x00ff_ffff),
        2 => 0x0a00_0000 | (n & 0x00ff_ffff),
        3 => 0xa9fe_0000 | (n & 0xffff),
        4 => 0xc0a8_0000 | (n & 0xffff),
        5 => n & 0x00ff_ffff,
        6 => 0xe000_0000 | (n & 0x1fff_ffff),
        7 => 0xa9fe_a9fe,
        8 => 0x6464_64c8,
        _ => u32::MAX,
    };
    IpAddr::V4(Ipv4Addr::from(v))
}

/// A valid rule, usually a built-in range, a host, or a mapped form.
fn random_rule(rng: &mut Rng) -> (IpAddr, u8) {
    match rng.below(6) {
        0 | 1 => parse_rule(ROWS[rng.index(ROWS.len())]),
        2 => host_rule(biased_addr(rng)),
        3 => {
            let len = u8::try_from(rng.below(33)).unwrap();
            let bits = bits_of(biased_v4(rng)).1 & !host_free(false, len);
            (make(false, bits), len)
        }
        4 => {
            let len = u8::try_from(rng.below(129)).unwrap();
            let bits = bits_of(biased_addr(rng));
            let value = if bits.0 {
                bits.1
            } else {
                bits.1 | (0xffff << 32)
            };
            (make(true, value & !host_free(true, len)), len)
        }
        _ => {
            // A mapped IPv4 rule.
            let len = u8::try_from(rng.below(33)).unwrap();
            let bits = bits_of(biased_v4(rng)).1 & !host_free(false, len);
            (
                IpAddr::V6(Ipv4Addr::from(u32::try_from(bits).unwrap()).to_ipv6_mapped()),
                len + 96,
            )
        }
    }
}

/// A rule for exactly one host.
fn host_rule(addr: IpAddr) -> (IpAddr, u8) {
    (addr, if addr.is_ipv4() { 32 } else { 128 })
}

fn random_port(rng: &mut Rng) -> u16 {
    match rng.below(8) {
        0 => 0,
        1 => 1023,
        2 => 1024,
        3 => u16::try_from(rng.below(1024)).unwrap(),
        4 => 65535,
        _ => 6000,
    }
}

/// The `policy_net` fuzz layout, as in `fuzz/fuzz_targets/policy_net.rs`.
fn decode_net_seed(data: &[u8]) -> Option<(Spec, IpAddr, u16)> {
    const HEADER: usize = 19;
    if data.len() < HEADER {
        return None;
    }
    let (head, rules) = data.split_at(HEADER);
    let flags = head[0];
    let port = u16::from_be_bytes([head[1], head[2]]);
    let mut octets = [0u8; 16];
    octets.copy_from_slice(&head[3..HEADER]);
    let addr = if flags & 1 != 0 {
        IpAddr::V6(Ipv6Addr::from(octets))
    } else {
        IpAddr::V4(Ipv4Addr::new(octets[0], octets[1], octets[2], octets[3]))
    };
    let mut spec = Spec {
        private: flags & 2 != 0,
        low: flags & 4 != 0,
        ..Spec::default()
    };
    for chunk in rules.chunks_exact(18).take(8) {
        let kind = chunk[0];
        let len = chunk[1];
        let bits = u128::from_be_bytes(chunk[2..18].try_into().unwrap());
        let rule = if kind & 1 != 0 {
            let len = len % 129;
            let masked = if len == 0 {
                0
            } else {
                bits & (u128::MAX << (128 - len))
            };
            (IpAddr::V6(Ipv6Addr::from(masked)), len)
        } else {
            let len = len % 33;
            let top = u32::try_from(bits >> 96).unwrap();
            let masked = if len == 0 {
                0
            } else {
                top & (u32::MAX << (32 - len))
            };
            (IpAddr::V4(Ipv4Addr::from(masked)), len)
        };
        if IpPrefix::new(rule.0, rule.1).is_err() {
            continue;
        }
        if kind & 2 != 0 {
            spec.deny.push(rule);
        } else {
            spec.allow.push(rule);
        }
    }
    Some((spec, addr, port))
}

fn export_net(dir: &Path) {
    let mut out = Out::new(dir, "policy_net.jsonl");

    // Prefixes from the unit tests, then random ones.
    let prefixes = [
        ("10.0.0.0", 33),
        ("::", 129),
        ("10.0.0.1", 8),
        ("fc00::1", 7),
        ("10.0.0.1", 32),
        ("0.0.0.0", 0),
        ("::", 128),
        ("::", 0),
        ("::", 80),
        ("::fffe:0:0", 95),
        ("::", 1),
        ("8000::", 1),
        ("::", 81),
        ("::ffff:0:0", 96),
        ("::ffff:0:0", 128),
        ("::ffff:10.0.0.0", 104),
        ("::ffff:8.8.8.0", 120),
        ("::ffff:127.0.0.1", 128),
        ("10.0.0.0", 8),
        ("::ffff:0:0:0", 96),
        ("::ffff:0:0", 97),
        ("::ffff:0:0", 95),
    ];
    for (addr, len) in prefixes {
        prefix_line(&mut out, addr.parse().unwrap(), len);
    }
    for row in ROWS {
        let (addr, len) = parse_rule(row);
        prefix_line(&mut out, addr, len);
    }
    let mut rng = Rng(0x4e7_9017c7);
    sampling(true);
    for _ in 0..3000 {
        let addr = biased_addr(&mut rng);
        let max = if addr.is_ipv4() { 34 } else { 131 };
        let len = u8::try_from(rng.below(max)).unwrap();
        let addr = if rng.chance(2) {
            let (wide, bits) = bits_of(addr);
            let masked = if u32::from(len) > if wide { 128 } else { 32 } {
                bits
            } else {
                bits & !host_free(wide, len)
            };
            make(wide, masked)
        } else {
            addr
        };
        prefix_line(&mut out, addr, len);
    }
    sampling(false);

    // Rule list bounds.
    for (deny, allow) in [(256, 256), (257, 256), (256, 257), (0, 300), (300, 0)] {
        let rule = IpPrefix::new("8.8.8.8".parse().unwrap(), 32).unwrap();
        let mut config = NetPolicyConfig::default();
        config.deny = vec![rule; deny];
        config.allow = vec![rule; allow];
        let result = match NetPolicy::new(config) {
            Ok(_) => "\"ok\":true".to_owned(),
            Err(error) => format!("\"err\":\"{error:?}\""),
        };
        out.line(&format!(
            "{{\"op\":\"policy\",\"deny\":{deny},\"allow\":{allow},{result}}}"
        ));
    }

    // Unit-test addresses under the unit-test configurations.
    let hosts = [
        "127.0.0.1",
        "127.255.255.255",
        "127.0.0.2",
        "127.9.9.9",
        "127.1.9.9",
        "::1",
        "::ffff:127.0.0.1",
        "64:ff9b::1:0:0:1",
        "64:ff9b:0:0:1::",
        "64:ff9c::1",
        "400::1",
        "1fff:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
        "4000::1",
        "e000::1",
        "2000::1",
        "3ffe:ffff::1",
        "8.8.8.8",
        "8.8.8.9",
        "8.8.9.1",
        "8.8.9.9",
        "::ffff:8.8.8.8",
        "::ffff:8.8.8.200",
        "::ffff:8.8.9.9",
        "2606:4700::1111",
        "2606:4700::1",
        "10.0.0.5",
        "10.0.0.6",
        "10.255.255.255",
        "11.0.0.0",
        "10.9.9.9",
        "::ffff:10.9.9.9",
        "172.16.0.1",
        "172.31.255.255",
        "192.168.1.1",
        "100.64.0.1",
        "fc00::1",
        "fdff::1",
        "10.1.1.1",
        "169.254.169.254",
        "100.100.100.200",
        "100.100.100.201",
        "fd00:ec2::254",
        "fd00:ec2::255",
        "fd20:ce::254",
        "2001:db8::1",
        "169.254.1.1",
        "fe80::1",
        "fec0::1",
        "192.0.2.1",
        "198.18.0.1",
        "224.0.0.1",
        "239.255.255.255",
        "ff02::1",
        "0.0.0.0",
        "0.1.2.3",
        "0.255.255.255",
        "::",
        "240.0.0.1",
        "255.255.255.255",
        "64:ff9b::808:808",
        "64:ff9b::7f00:1",
        "64:ff9b::a9fe:a9fe",
        "64:ff9b::a00:1",
        "64:ff9b::e000:1",
        "64:ff9b::",
        "64:ff9b::192.0.2.33",
        "64:ff9b:1::1",
        "64:ff9b:1::7f00:1",
        "64:ff9b:1:ffff:ffff:ffff:ffff:ffff",
        "2002:808:808::",
        "2002:808:808::1",
        "2002:7f00:1::",
        "2002:7f00:1:ffff::1",
        "2002:a9fe:a9fe::",
        "2002:c0a8:101::",
        "2002:808:808:7f00:1::",
        "2002:c001:0203::1",
        "2002:09fe:fdfc::1",
        "::7f00:1",
        "::808:808",
        "::a9fe:a9fe",
        "::5",
        "::ffff:0:808:808",
        "::ffff:0:7f00:1",
        "::ffff:0.0.0.1",
        "2001:0:808:404:0:0:f7f7:f7f7",
        "2001:0:7f00:1:0:0:f7f7:f7f7",
        "2001:0:808:404:0:0:80ff:fffe",
        "2001:0:808:404:0:0:5601:5601",
        "2001:0:808:404:0:0:808:808",
        "2001:0:4136:e378:8000:63bf:3fff:fdd2",
        "2001:1::1",
    ];
    let mut specs = vec![
        Spec::default(),
        Spec {
            private: true,
            ..Spec::default()
        },
        Spec {
            low: true,
            ..Spec::default()
        },
    ];
    for rules in [
        &["127.0.0.1/32"][..],
        &["::ffff:127.0.0.1/128"],
        &["::1/128"],
        &["0.0.0.0/0"],
        &["126.0.0.0/7"],
        &["4000::/3"],
        &["4000::/2"],
        &["0.0.0.0/0", "2000::/3"],
        &["8.0.0.0/5"],
        &["10.0.0.0/8"],
        &["127.0.0.0/8"],
        &["127.1.0.0/16"],
        &["169.254.0.0/16"],
        &["100.64.0.0/10"],
        &["fc00::/7"],
        &["169.254.169.254/32"],
        &["fd00:ec2::254/128"],
        &["64:ff9b::/96"],
        &["64:ff9b::/96", "127.0.0.1/32"],
        &["64:ff9b:1::/48"],
        &["2002::/16"],
        &["2002::/16", "127.0.0.0/8"],
        &["::/96"],
        &["::ffff:0:0:0/96"],
        &["2001::/32"],
        &["2001::/32", "127.0.0.1/32"],
        &["2001::/32", "192.0.2.45/32"],
        &["2001::/23"],
        &["::ffff:10.0.0.0/104"],
        &[
            "0.0.0.0/8",
            "224.0.0.0/4",
            "240.0.0.0/4",
            "ff00::/8",
            "::/128",
            "255.255.255.255/32",
        ],
    ] {
        specs.push(spec_allow(rules));
    }
    let mut deny = spec_allow(&["10.0.0.0/8", "8.8.8.0/24"]);
    deny.deny = vec![parse_rule("10.0.0.5/32"), parse_rule("8.8.8.8/32")];
    specs.push(deny);
    let mut deny = spec_allow(&["127.0.0.1/32"]);
    deny.deny = vec![parse_rule("127.0.0.0/8")];
    specs.push(deny);
    let mut deny = spec_allow(&["64:ff9b::/96"]);
    deny.deny = vec![parse_rule("8.8.8.8/32")];
    specs.push(deny);
    specs.push(Spec {
        deny: vec![parse_rule("::ffff:8.8.8.0/120")],
        ..Spec::default()
    });
    let mut relaxed = spec_allow(&["64:ff9b::/96"]);
    relaxed.private = true;
    specs.push(relaxed);
    for (outer, inner) in [
        ("64:ff9b::/96", "192.0.2.33"),
        ("2002::/16", "192.1.2.3"),
        ("2002::/16", "9.254.253.252"),
        ("2001::/32", "65.54.227.120"),
        ("2001::/32", "192.0.2.45"),
        ("2001::/32", "63.255.253.210"),
    ] {
        let mut spec = spec_allow(&[outer]);
        spec.deny = vec![parse_rule(&format!("{inner}/32"))];
        specs.push(spec);
    }
    let mut everything = specs.last().unwrap().clone();
    everything.private = true;
    everything.low = true;
    specs.push(everything);
    let fixed_start = out.lines;
    for spec in &specs {
        let policy = spec.build().unwrap();
        for host in hosts {
            check_line(&mut out, spec, &policy, host.parse().unwrap(), 6000);
        }
    }
    for host in hosts {
        for port in [0, 1, 80, 1023, 1024, 65535] {
            for spec in &specs[..3] {
                check_line(
                    &mut out,
                    spec,
                    &specs_policy(spec),
                    host.parse().unwrap(),
                    port,
                );
            }
        }
    }
    // Every range's first, last and neighbouring addresses.
    for row in ROWS {
        let (addr, len) = parse_rule(row);
        let (wide, base) = bits_of(addr);
        let top = base | host_free(wide, len);
        let mask = if wide { u128::MAX } else { 0xffff_ffff };
        for value in [
            base,
            top,
            base.wrapping_sub(1) & mask,
            top.wrapping_add(1) & mask,
        ] {
            for spec in &specs[..2] {
                check_line(&mut out, spec, &specs_policy(spec), make(wide, value), 6000);
                if !wide {
                    let mapped = Ipv4Addr::from(u32::try_from(value).unwrap()).to_ipv6_mapped();
                    check_line(
                        &mut out,
                        spec,
                        &specs_policy(spec),
                        IpAddr::V6(mapped),
                        6000,
                    );
                }
            }
        }
    }
    let fixed = out.lines - fixed_start;

    // Fuzz seeds.
    let mut seeded = 0;
    for (_, data) in seeds("policy_net") {
        if let Some((spec, addr, port)) = decode_net_seed(&data) {
            if let Some(policy) = spec.build() {
                check_line(&mut out, &spec, &policy, addr, port);
                seeded += 1;
            }
        }
    }

    // Random policies and addresses.
    sampling(true);
    for _ in 0..10_000 {
        let mut spec = Spec {
            private: rng.chance(3),
            low: rng.chance(4),
            ..Spec::default()
        };
        for _ in 0..rng.below(4) {
            spec.allow.push(random_rule(&mut rng));
        }
        for _ in 0..rng.below(3) {
            spec.deny.push(random_rule(&mut rng));
        }
        spec.allow.retain(|&(a, l)| IpPrefix::new(a, l).is_ok());
        spec.deny.retain(|&(a, l)| IpPrefix::new(a, l).is_ok());
        let policy = spec.build().unwrap();
        let addr = biased_addr(&mut rng);
        check_line(&mut out, &spec, &policy, addr, random_port(&mut rng));
    }
    sampling(false);
    println!(
        "policy_net.jsonl: {} lines ({fixed} unit-test checks, {seeded} seeds)",
        out.lines
    );
}

fn specs_policy(spec: &Spec) -> NetPolicy {
    spec.build().unwrap()
}

// ---------------------------------------------------------------- rate

/// FNV-1a with a zero initial state, as in the Rust tests and fuzz target.
#[derive(Default)]
struct Fnv(u64);

impl Hasher for Fnv {
    fn finish(&self) -> u64 {
        self.0
    }
    fn write(&mut self, bytes: &[u8]) {
        for &byte in bytes {
            self.0 = (self.0 ^ u64::from(byte)).wrapping_mul(0x0000_0100_0000_01b3);
        }
    }
}

type Fixed = BuildHasherDefault<Fnv>;

enum Op {
    Check(Vec<u8>, u64),
    Map(CaseMapping),
}

fn mapping_name(mapping: CaseMapping) -> &'static str {
    match mapping {
        CaseMapping::Ascii => "ascii",
        CaseMapping::Rfc1459 => "rfc1459",
        CaseMapping::Rfc1459Strict => "rfc1459-strict",
        _ => "unknown",
    }
}

fn config_json(config: &RateConfig) -> String {
    format!(
        "{{\"b\":{},\"w\":{},\"k\":{}}}",
        config.burst,
        config.window.as_nanos(),
        config.tracked_keys
    )
}

fn stream_line(out: &mut Out, config: &RateConfig, ops: &[Op]) {
    let mut limiter = OfferRateLimiter::with_hasher(config, Fixed::default()).unwrap();
    let mut decisions = String::new();
    let mut parts = Vec::new();
    for op in ops {
        match op {
            Op::Check(nick, ms) => {
                let decision = limiter.check(nick, Duration::from_millis(*ms));
                decisions.push(match decision {
                    RateDecision::Allowed => 'A',
                    RateDecision::Limited => 'L',
                    RateDecision::LimitedShared => 'S',
                    _ => '?',
                });
                parts.push(format!("[\"c\",\"{}\",{ms}]", hex(nick)));
            }
            Op::Map(mapping) => {
                limiter.set_casemapping(*mapping);
                parts.push(format!("[\"m\",\"{}\"]", mapping_name(*mapping)));
            }
        }
    }
    out.line(&format!(
        "{{\"cfg\":{},\"slots\":{},\"ops\":[{}],\"out\":\"{decisions}\"}}",
        config_json(config),
        limiter.slot_count(),
        parts.join(",")
    ));
}

fn cfg(burst: usize, window: Duration, tracked_keys: usize) -> RateConfig {
    let mut config = RateConfig::default();
    config.burst = burst;
    config.window = window;
    config.tracked_keys = tracked_keys;
    config
}

fn secs(s: u64) -> u64 {
    s * 1000
}

fn c(nick: &str, ms: u64) -> Op {
    Op::Check(nick.as_bytes().to_vec(), ms)
}

/// The `policy_rate` fuzz layout, as in `fuzz/fuzz_targets/policy_rate.rs`.
fn decode_rate_seed(data: &[u8]) -> Option<(RateConfig, Vec<Op>)> {
    let [burst, window, keys, operations @ ..] = data else {
        return None;
    };
    let config = cfg(
        usize::from(burst % 8) + 1,
        Duration::from_secs(u64::from(window % 120) + 1),
        usize::from(keys % 64) + 1,
    );
    let mappings = [
        CaseMapping::Ascii,
        CaseMapping::Rfc1459,
        CaseMapping::Rfc1459Strict,
    ];
    let mut ops = Vec::new();
    let mut rest = operations;
    let mut clock = 0u64;
    while let [control, tail @ ..] = rest {
        let length = usize::from(control & 31);
        let oversized = length == 31;
        let take = if oversized { 0 } else { length.min(tail.len()) };
        let (nick_bytes, after) = tail.split_at(take);
        let [step_high, step_low, after @ ..] = after else {
            break;
        };
        rest = after;
        let nick = if oversized {
            vec![*step_high; MAX_NICK_LEN + 1]
        } else {
            nick_bytes.to_vec()
        };
        let step = u64::from(u16::from_be_bytes([*step_high, *step_low]));
        let step = if control & 32 != 0 { step * 1000 } else { step };
        clock = if control & 64 != 0 {
            clock.saturating_sub(step)
        } else {
            clock.saturating_add(step)
        };
        if control & 128 != 0 {
            ops.push(Op::Map(mappings[usize::from(*step_low) % mappings.len()]));
        }
        ops.push(Op::Check(nick, clock));
    }
    Some((config, ops))
}

fn export_rate(dir: &Path) {
    let mut out = Out::new(dir, "policy_rate.jsonl");

    // Configuration errors and boundaries.
    let day = Duration::from_secs(86_400);
    let minute = Duration::from_secs(60);
    for config in [
        cfg(0, minute, 1024),
        cfg(1 << 20, day, 1),
        cfg((1 << 20) + 1, day, 1),
        cfg(1, minute, 0),
        cfg(1, minute, 1 << 20),
        cfg(1, minute, (1 << 20) + 1),
        cfg(5, Duration::ZERO, 1024),
        cfg(1, day + Duration::from_millis(1), 1),
        cfg(1, day, 1),
        cfg(5, Duration::from_micros(1500), 1024),
        cfg(5, Duration::from_micros(999), 1024),
        cfg(5, Duration::from_micros(10), 1024),
        cfg(7, Duration::from_millis(100), 1024),
        cfg(5, minute, 1024),
        cfg(1, Duration::from_millis(1), 3),
    ] {
        let result = match OfferRateLimiter::with_hasher(&config, Fixed::default()) {
            Ok(limiter) => format!("\"slots\":{}", limiter.slot_count()),
            Err(error) => format!("\"err\":\"{error:?}\""),
        };
        out.line(&format!("{{\"cfg\":{},{result}}}", config_json(&config)));
    }

    // The unit tests' scenarios.
    let long = vec![b'n'; MAX_NICK_LEN];
    let over = vec![b'n'; MAX_NICK_LEN + 1];
    stream_line(
        &mut out,
        &cfg(1, minute, 4),
        &[
            Op::Check(long.clone(), 0),
            Op::Check(long, 0),
            Op::Check(over.clone(), 0),
            Op::Check(over, 0),
        ],
    );
    let mut spread = Vec::new();
    for i in 0..200 {
        spread.push(c(&format!("nick{i}"), 0));
        spread.push(c(&format!("nick{i}"), 0));
    }
    stream_line(&mut out, &cfg(1, minute, 256), &spread);
    stream_line(
        &mut out,
        &cfg(3, minute, 1),
        &[
            c("holder", 0),
            c("flood", secs(19)),
            c("flood", secs(19)),
            c("flood", secs(19)),
            c("flood", secs(19)),
            c("newcomer", secs(20)),
            c("newcomer", secs(38)),
            c("newcomer", secs(39)),
        ],
    );
    let mut ops: Vec<Op> = (0..6).map(|_| c("bot", 0)).collect();
    ops.extend([c("bot", 11_999), c("bot", secs(12)), c("bot", secs(12))]);
    stream_line(&mut out, &cfg(5, minute, 16), &ops);
    let ops: Vec<Op> = [0, 0, 0, 0, 0, 12, 24, 36, 48, 59, 60]
        .iter()
        .map(|&s| c("bot", secs(s)))
        .collect();
    stream_line(&mut out, &cfg(5, minute, 16), &ops);
    stream_line(
        &mut out,
        &cfg(2, minute, 16),
        &[
            c("a", secs(100)),
            c("a", secs(100)),
            c("a", 0),
            c("a", 0),
            c("a", secs(130)),
        ],
    );
    stream_line(
        &mut out,
        &cfg(1, minute, 16),
        &[c("Bot[1]", 0), c("bot{1}", 0), c("BOT[1]", 0)],
    );
    let long = vec![b'x'; MAX_NICK_LEN + 1];
    stream_line(
        &mut out,
        &cfg(1, minute, 16),
        &[
            Op::Check(long.clone(), 0),
            Op::Check(long, 0),
            c("fine", 0),
            c("fine", secs(60)),
        ],
    );
    let mut ops: Vec<Op> = (0..5).map(|_| c("attacked", 0)).collect();
    ops.extend([
        c("other", 0),
        c("attacked", secs(1)),
        c("attacked", secs(11)),
    ]);
    stream_line(&mut out, &cfg(5, minute, 1), &ops);
    let mut ops = vec![c("first", 0)];
    ops.extend((0..6).map(|_| c("second", secs(12))));
    stream_line(&mut out, &cfg(5, minute, 1), &ops);
    let mut ops = Vec::new();
    for key in 0..16 {
        for _ in 0..if key == 0 { 1 } else { 5 } {
            ops.push(c(&format!("tracked{key}"), 0));
        }
    }
    for key in 0..6 {
        ops.push(c(&format!("flood{key}"), 0));
    }
    ops.extend([
        c("friend", 0),
        c("friend", 11_999),
        c("tracked0", 0),
        c("flood6", secs(12)),
        c("friend", secs(12)),
        c("friend", secs(60)),
    ]);
    stream_line(&mut out, &cfg(5, minute, 16), &ops);
    stream_line(
        &mut out,
        &cfg(1, minute, 16),
        &[
            c("a[1]", 0),
            c("plain", 0),
            Op::Map(CaseMapping::Ascii),
            c("a[1]", 0),
            c("plain", 0),
            c("newcomer", 0),
            c("b[2]", secs(30)),
            c("b[2]", secs(60)),
            c("a[1]", secs(120)),
        ],
    );
    stream_line(
        &mut out,
        &cfg(2, minute, 16),
        &[
            c("a[1]", 0),
            Op::Map(CaseMapping::Ascii),
            c("a[1]", 0),
            Op::Map(CaseMapping::Rfc1459),
            c("a[1]", 0),
            Op::Map(CaseMapping::Rfc1459),
            c("a[1]", 0),
            c("a[1]", secs(30)),
        ],
    );
    stream_line(
        &mut out,
        &cfg(1, minute, 16),
        &[
            c("a[1]", 0),
            Op::Map(CaseMapping::Ascii),
            c("b[1]", secs(60)),
            c("b[1]", secs(60)),
            c("b[1]", secs(120)),
        ],
    );
    let fixed = out.lines;

    for (_, data) in seeds("policy_rate") {
        if let Some((config, ops)) = decode_rate_seed(&data) {
            stream_line(&mut out, &config, &ops);
        }
    }

    // Random streams, like the property and fuzz tests, over a small nick set
    // and over many distinct nicks so that tables fill.
    let mut rng = Rng(0x7a7e_11a1);
    let nicks: [&[u8]; 10] = [
        b"Bot", b"bot", b"Bot[1]", b"bot{1}", b"x~y", b"x^y", b"other", b"z", b"", b"A\\B",
    ];
    let mappings = [
        CaseMapping::Rfc1459,
        CaseMapping::Ascii,
        CaseMapping::Rfc1459Strict,
    ];
    sampling(true);
    for round in 0..1200 {
        let config = cfg(
            1 + rng.index(8),
            Duration::from_millis(
                1 + {
                    let span = if rng.chance(4) { 2000 } else { 120_000 };
                    rng.below(span)
                },
            ),
            1 + {
                let span = if rng.chance(3) { 300 } else { 40 };
                rng.index(span)
            },
        );
        let mut ops = Vec::new();
        let mut clock = 0u64;
        let distinct = round % 3 == 0;
        for _ in 0..1 + rng.below(120) {
            let step = {
                let span = if rng.chance(3) { 60_000 } else { 4_000 };
                rng.below(span)
            };
            clock = if rng.chance(8) {
                clock.saturating_sub(step / 2)
            } else {
                clock + step
            };
            if rng.chance(15) {
                ops.push(Op::Map(mappings[rng.index(3)]));
            }
            let nick = if rng.chance(40) {
                vec![b'q'; MAX_NICK_LEN + usize::from(rng.chance(2))]
            } else if distinct {
                format!("n{}[{}]", rng.below(400), rng.below(3)).into_bytes()
            } else {
                nicks[rng.index(nicks.len())].to_vec()
            };
            ops.push(Op::Check(nick, clock));
        }
        stream_line(&mut out, &config, &ops);
    }
    sampling(false);
    println!("policy_rate.jsonl: {} lines ({fixed} fixed)", out.lines);
}

// ---------------------------------------------------------------- limits

fn limits_line(out: &mut Out, config: &LimitsConfig) {
    let result = match Limits::new(config) {
        Ok(limits) => {
            let rate = limits.rate_config();
            format!(
                "\"ok\":{{\"b\":{},\"w\":{},\"k\":{}}}",
                rate.burst,
                rate.window.as_nanos(),
                rate.tracked_keys
            )
        }
        Err(error) => format!("\"err\":\"{error}\""),
    };
    out.line(&format!(
        "{{\"cfg\":[{},{},{},{},{},{},{},{},{},{},{},{},{},{},{}],{result}}}",
        config.max_concurrent_transfers,
        config.max_per_bot_transfers,
        config.max_file_size,
        config.read_buffer,
        config.event_ring,
        config.transfer_mailbox,
        config.storage_queue,
        config.irc_inbound,
        config.irc_outbound,
        config.finished_outcomes,
        config.reconcile_attempts,
        config.bot_notice_bytes,
        config.offers_per_window,
        config.offer_window.as_nanos(),
        config.tracked_offer_keys
    ));
}

fn export_limits(dir: &Path) {
    let mut out = Out::new(dir, "policy_limits.jsonl");
    let base = LimitsConfig::default();
    limits_line(&mut out, &base);
    type Change = fn(&mut LimitsConfig, usize);
    let changes: [Change; 15] = [
        |c, v| c.max_concurrent_transfers = v,
        |c, v| c.max_per_bot_transfers = v,
        |c, v| c.max_file_size = v as u64,
        |c, v| c.read_buffer = v,
        |c, v| c.event_ring = v,
        |c, v| c.transfer_mailbox = v,
        |c, v| c.storage_queue = v,
        |c, v| c.irc_inbound = v,
        |c, v| c.irc_outbound = v,
        |c, v| c.finished_outcomes = v,
        |c, v| c.reconcile_attempts = v,
        |c, v| c.bot_notice_bytes = v,
        |c, v| c.offers_per_window = v,
        |c, v| c.offer_window = Duration::from_millis(v as u64),
        |c, v| c.tracked_offer_keys = v,
    ];
    let values = [
        0,
        1,
        2,
        4,
        5,
        999,
        1000,
        4096,
        4097,
        8192,
        8193,
        1 << 20,
        (1 << 20) + 1,
        16 << 20,
        (16 << 20) + 1,
        86_400_000,
        86_400_001,
    ];
    for change in changes {
        for value in values {
            let mut config = base;
            change(&mut config, value);
            limits_line(&mut out, &config);
        }
    }
    let mut config = base;
    config.max_concurrent_transfers = 4096;
    config.read_buffer = 16 << 20;
    limits_line(&mut out, &config);
    config.read_buffer += 1;
    limits_line(&mut out, &config);
    config.read_buffer = 1;
    config.event_ring = 1 << 20;
    limits_line(&mut out, &config);
    for micros in [1500, 10, 999, 1000, 60_000_001] {
        let mut config = base;
        config.offer_window = Duration::from_micros(micros);
        limits_line(&mut out, &config);
    }
    let mut rng = Rng(0x11_3175);
    sampling(true);
    for _ in 0..3000 {
        let mut config = base;
        let pick = |rng: &mut Rng, max: u64| -> usize {
            usize::try_from(if rng.chance(6) {
                rng.below(3)
            } else {
                rng.below(max)
            })
            .unwrap()
        };
        config.max_concurrent_transfers = pick(&mut rng, 5000);
        config.max_per_bot_transfers = pick(&mut rng, 5000);
        config.read_buffer = pick(&mut rng, 32 << 20);
        config.event_ring = pick(&mut rng, 2 << 20);
        config.bot_notice_bytes = pick(&mut rng, 10_000);
        config.offers_per_window = pick(&mut rng, 2 << 20);
        config.offer_window = Duration::from_millis(rng.below(100_000_000));
        config.tracked_offer_keys = pick(&mut rng, 2 << 20);
        if rng.chance(5) {
            config.max_file_size = rng.below(3);
        }
        limits_line(&mut out, &config);
    }
    sampling(false);
    println!("policy_limits.jsonl: {} lines", out.lines);
}
