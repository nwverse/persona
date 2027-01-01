//! Replay the original contracts. The optional batch sends only the same inputs to the real Go and Web readers.

#![forbid(unsafe_code)]

use std::collections::BTreeSet;
use std::process::{Command, Stdio};

use persona_core::look_colors::{self, MAX_PIXELS};
use persona_core::reply_language::{self, ReplyLang, ReplyLang::*, UiLocale, detect};
use serde_json::{Value, json};

const REPLIES: &str = include_str!("../../../../../spec/fixtures/reply-language/cases.json");
const COLORS: &str = include_str!("../../../../../spec/fixtures/look-colors/cases.json");
const MANIFEST: &str = include_str!("../../../tests/reply_language_look_colors_manifest.json");

fn cases(domain: &str, source: &str, count: usize) -> Vec<Value> {
    let manifest: Value = serde_json::from_str(MANIFEST).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 2);
    let mut doc: Value = serde_json::from_str(source).unwrap();
    assert_eq!(doc["version"], 1);
    let rows = doc["cases"].as_array_mut().unwrap();
    let mut names: Vec<String> = serde_json::from_value(manifest[domain].clone()).unwrap();
    assert_eq!(names.len(), count);
    assert!(names.iter().all(|s| !s.is_empty()));
    assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), count);
    let matches = |names: &[String]| rows.iter().map(|r| r["name"].as_str().unwrap()).eq(names);
    assert!(matches(&names), "{domain} name, order or coverage drift");
    names.swap(0, 1);
    assert!(!matches(&names));
    std::mem::take(rows)
}

fn rgba(row: &Value) -> Vec<u8> {
    // Decode the checked-in PNG itself, never a synthetic re-creation or the expected seed.
    let path = format!(
        "../../../../spec/fixtures/look-colors/{}",
        row["file"].as_str().unwrap()
    );
    let output = Command::new("python3")
        .args(["-I", "../../tests/look_colors_rgba.py", &path])
        .output()
        .unwrap();
    assert!(output.status.success(), "{}", String::from_utf8_lossy(&output.stderr));
    assert_eq!(output.stdout.len(), 16 * 16 * 4);
    output.stdout
}

fn language_result(request: &Value) -> Value {
    serde_json::from_str(&reply_language::project_json(&request.to_string()).unwrap()).unwrap()
}

fn color_result(pixels: &[u8]) -> Value {
    serde_json::from_str(&look_colors::project_json(pixels).unwrap()).unwrap()
}

#[test]
fn reply_language_22_complete_results() {
    for row in cases("reply-language", REPLIES, 22) {
        let actual = language_result(&row["input"]);
        assert_eq!(actual, row["expected"], "{}", row["name"]);
        let mut wrong = row["expected"].clone();
        wrong["offer"]["ja"] = json!(!wrong["offer"]["ja"].as_bool().unwrap());
        assert_ne!(actual, wrong);
    }
}

#[test]
fn look_colors_5_straight_rgba_pngs() {
    for row in cases("look-colors", COLORS, 5) {
        let actual = color_result(&rgba(&row));
        assert_eq!(actual, row["expected_seed"], "{}", row["name"]);
        assert_ne!(actual, "#000000");
    }
}

#[test]
fn bad_requests_are_not_inconclusive_text_or_gray_crops() {
    for raw in [
        "{",
        "null",
        "[]",
        "{}",
        r#"["text",0]"#,
        r#"{"text":null}"#,
        r#"{"text":1}"#,
        r#"{"text":"a","text":"b"}"#,
        r#"{"text":"","full_size":1,"full_size":2}"#,
        r#"{"text":"","expected":{}}"#,
        r#"{"text":"","lang":"en"}"#,
        r#"{"text":""}{}"#,
        r#"{"text":"","full_size":-1}"#,
        r#"{"text":"","full_size":null}"#,
        r#"{"text":"","full_size":1.5}"#,
        r#"{"text":"","full_size":"1"}"#,
        r#"{"text":"","full_size":9223372036854775808}"#,
        r#"{"text":"","full_size":18446744073709551616}"#,
        r#"{"text":"\ud800"}"#,
    ] {
        assert!(reply_language::project_json(raw).is_err(), "{raw}");
    }
    assert_eq!(
        language_result(&json!({"text":""})),
        json!({"lang":null,"offer":{"zh-Hans":true,"en":true,"ja":true}})
    );
    assert_eq!(
        language_result(&json!({"text":"The log is open.","full_size":i64::MAX}))["lang"],
        "en"
    );
    let crop = vec![0; (MAX_PIXELS + 1) * 4];
    for length in [0, 1, 2, 3, 5, 199, 201, crop.len() - 1, crop.len()] {
        assert!(look_colors::project_json(&crop[..length]).is_err(), "{length}");
    }
    assert!(!look_colors::valid_length(usize::MAX - 3));
    for length in [4, MAX_PIXELS * 4] {
        assert_eq!(color_result(&crop[..length]), "#787878");
    }
}

// Use proportions of all units and ceiling thresholds, independently of the detector's comparison order.
fn reply_matrix(mut visit: impl FnMut(String, ReplyLang)) {
    let mut cases = 0;
    for cjk in (0usize..=12).chain([19, 20, 21]) {
        for kana in 0..=cjk {
            for latin in 0usize..=12 {
                for common in 0..=latin {
                    for others in [0, 1, 2, 4] {
                        let text = "漢".repeat(cjk - kana)
                            + &"カ".repeat(kana)
                            + &"the ".repeat(common)
                            + &"lorem ".repeat(latin - common)
                            + &"Ж".repeat(others);
                        let threshold = ((cjk + latin + others) * 2).div_ceil(3);
                        let expected = if cjk >= threshold.max(6) && kana >= cjk.div_ceil(5) {
                            Japanese
                        } else if cjk >= threshold.max(6) && kana < cjk.div_ceil(10) {
                            Chinese
                        } else if latin >= threshold.max(4) && common >= latin.div_ceil(5).max(2) {
                            English
                        } else {
                            Unknown
                        };
                        visit(text, expected);
                        cases += 1;
                    }
                }
            }
        }
    }
    assert_eq!(cases, 56_056);
}

#[test]
fn bounded_language_dominance_and_offers() {
    reply_matrix(|text, expected| {
        let lang = detect(&text, 0);
        assert_eq!(lang, expected, "{text:?}");
        for (tag, family) in [
            ("zh-Hans", Chinese),
            ("ZH-hant", Chinese),
            ("en-US", English),
            ("ja-JP", Japanese),
            ("future", Unknown),
            ("", Unknown),
        ] {
            assert_eq!(
                lang.offers_translation(UiLocale::from(tag)),
                expected == Unknown || family != expected
            );
        }
    });
    assert_eq!(ReplyLang::from("fr"), Unknown);
    assert_eq!(UiLocale::from("fr-CA"), UiLocale::Unknown);
    assert!(ReplyLang::from("fr").offers_translation(UiLocale::from("fr-CA")));
}

fn prose_probes() -> Vec<(String, u64, ReplyLang)> {
    let mut rows = Vec::new();
    // i18n-ignore: exact protocol markers and invented language samples.
    let note = "\n…（已截断，共 100 字节）";
    let english = "The log is open.";
    for noise in [
        "`漢漢漢漢漢漢`",
        "``漢`漢漢漢漢漢``",
        "```inline 漢漢漢漢漢漢```",
        "<a title='漢漢漢漢漢漢'>",
        "<!漢漢漢漢漢漢>",
        "</漢漢漢漢漢漢>",
        "<https://example.com/漢漢漢漢漢漢>",
        "[x](漢漢漢漢漢漢) ![y](漢漢漢漢漢漢)",
        "\n> - ````sh\n漢漢漢漢漢漢\n```\n漢漢漢漢漢漢\n`````",
        "\n* ~~~\n漢漢漢漢漢漢\n```\n漢漢漢漢漢漢\n~~~",
        "\n+ ```\n漢漢漢漢漢漢",
        "a/b/c d/e/f g/h/i j/k/l m/n/o p/q/r s/t/u v/w/x",
        "界界",
        "www.example.com file.md a.b v1.2 a/b c\\d x@y/z me@example.com",
    ] {
        rows.push((format!("{english} {noise}"), 0, English));
    }
    for (text, lang) in [
        ("I'm sure it’s fine", English),
        ("İ'm sure IT'S fine", English),
        ("_100I know you now", English),
        ("The`re is more text", English),
        ("The_log is text only42", Unknown),
        ("the x y z", Unknown),
        ("a in on was do no", Unknown),
        ("the and x y z b c d e f", English),
        ("the and x y z b c d e f g", Unknown),
        ("漢漢漢file.md漢漢漢", Chinese),
        ("漢漢漢x@y漢漢漢", Chinese),
        ("漢漢漢http://a/b漢漢漢", Chinese),
        ("漢漢漢foo\\bar漢漢漢", Chinese),
        ("漢漢漢 a.b c.d v1.2 e.f 漢漢漢", Chinese),
        ("漢漢漢漢漢漢 <a b c d", Unknown),
        ("漢漢漢漢漢漢 [x](a b c d", Unknown),
        ("漢漢漢漢漢漢 <1 a b c d>", Unknown),
        ("漢漢漢漢漢漢 `a b c d", Unknown),
        ("漢漢漢漢漢漢 [a b c d](example.com)", Unknown),
        ("漢漢漢漢漢漢 ーーー", Chinese),
        ("漢漢漢漢漢漢 ーーーー", Unknown),
        ("漢漢漢漢漢ｶ", Unknown),
        ("漢漢漢漢ｶｶ", Japanese),
        ("𠀀𠀀𠀀𠀀𠀀𠀀", Chinese),
        ("\u{33479}漢漢漢漢漢", Chinese),
        ("\u{3347a}漢漢漢漢漢", Unknown),
        ("the is a test \u{11db0}\u{11db0}\u{11db0}", Unknown),
        ("the is a test \u{345}\u{345}\u{345}", English),
        ("the\u{11de0} is a test", Unknown),
        ("\u{1b000}あいうえお", Japanese),
        ("\u{1b123}あいうえお", Unknown),
    ] {
        rows.push((text.to_owned(), 0, lang));
    }
    rows.extend([
        (format!("{english}{note}"), 0, Unknown),
        (format!("{english}{note}"), 100, English),
        (format!("{english}{note}{note}"), 200, Unknown),
        (format!("{english}\n…（已截断"), 1, English),
        (format!("{english}…（已截断，共 100 字节）"), 100, Unknown),
        (english.into(), 100, English),
        (format!("{}漢漢漢漢漢漢", " ".repeat(8192 - 18)), 0, Chinese),
        (format!("{}漢漢漢漢漢漢", " ".repeat(8192 - 17)), 0, Unknown),
        (format!("{}{}", " ".repeat(8192), english), 0, Unknown),
        (format!("{english}{note}{}", "漢".repeat(4096)), 50_000, English),
    ]);
    rows
}

#[test]
fn bounded_stems_and_full_width_delimiters_keep_word_breaks() {
    // Only one of the first three words is common. The final fragment decides
    // whether there is enough evidence to identify English.
    for stem in ["thanks", "thanKs", "sHoUlD", "İ’_", "12'I"] {
        for tail in ["", "'x", "’123_", "’abc'longer"] {
            assert_eq!(detect(&format!("the xyz xyz {stem}{tail}"), 0), English);
        }
    }
    for suffix in ["thankss", "thanks7", "thanks_", "Ｔhe", "Ｘ the", "Ｘ  the"] {
        assert_eq!(detect(&format!("the xyz xyz {suffix}"), 0), Unknown);
    }
    for suffix in ["Ｘ+the", "Ｘ\n the", "the１"] {
        assert_eq!(detect(&format!("the xyz xyz {suffix}"), 0), English);
    }
    assert_eq!(
        reply_language::project_json(r#"{"text":"thanks for the help"}"#).unwrap(),
        r#"{"lang":"en","offer":{"en":false,"ja":true,"zh-Hans":true}}"#
    );
}

#[test]
fn stripping_clipping_and_unicode_boundaries() {
    for (text, size, lang) in prose_probes() {
        assert_eq!(detect(&text, size), lang, "{text:?}, size={size}");
    }
}

// Points at the beginning and just inside the end of each of the 36 sectors, constructed without a hue formula.
fn swatch(bin: usize, offset: u8, a: u8) -> [u8; 4] {
    let rising = (bin % 6) as u8 * 40 + offset;
    let falling = 240 - rising;
    match bin / 6 {
        0 => [240, rising, 0, a],
        1 => [falling, 240, 0, a],
        2 => [0, 240, rising, a],
        3 => [0, falling, 240, a],
        4 => [rising, 0, 240, a],
        _ => [240, 0, falling, a],
    }
}

fn color_matrix(mut visit: impl FnMut(Vec<u8>, [u8; 3])) {
    let mut cases = 0;
    for max in [0u8, 1, 88, 89, 90, 91, 99, 100, 101, 127, 191, 239, 240, 241, 254, 255] {
        for delta in 0..=max {
            for alpha in [0, 200, 201, 255] {
                let pixel = [max, max - delta, max, alpha];
                let passes = alpha >= 201 && max > 89 && u32::from(delta) > u32::from(max) * 3 / 10;
                visit(
                    pixel.repeat(50),
                    if passes { [max, max - delta, max] } else { [120; 3] },
                );
                cases += 1;
            }
        }
    }
    assert_eq!(cases, 8888);
    for i in 0usize..36 {
        for j in 0usize..36 {
            let left = swatch(i, 0, 201);
            let right = swatch(j, 39, 255);
            for (n, m) in [(25, 25), (26, 25), (25, 26)] {
                let mut pixels = left.repeat(n);
                pixels.extend(right.repeat(m));
                // Adjacent tied swatches contribute each channel's smaller value. A tie between
                // distant bins selects one full swatch, independent of which arrived first.
                let neighbors = matches!(i.abs_diff(j), 0 | 1 | 35);
                let expected = std::array::from_fn(|ch| {
                    if n == m && neighbors {
                        left[ch].min(right[ch])
                    } else if n > m || (n == m && i < j) {
                        left[ch]
                    } else {
                        right[ch]
                    }
                });
                visit(pixels, expected);
                cases += 1;
            }
        }
    }
    assert_eq!(cases, 8888 + 3888);
}

#[test]
fn bounded_filter_peak_ties_wrap_and_lower_median() {
    color_matrix(|pixels, expected| {
        assert_eq!(
            look_colors::seed(&pixels).unwrap(),
            expected,
            "{:?} .. {:?}",
            &pixels[..4],
            &pixels[pixels.len() - 4..]
        );
        assert_eq!(look_colors::seed(&pixels[..49 * 4]).unwrap(), [120; 3]);
        let mut reversed: Vec<_> = pixels.as_chunks::<4>().0.iter().rev().flatten().copied().collect();
        reversed.extend([255, 0, 0, 200].repeat(60));
        assert_eq!(look_colors::seed(&reversed).unwrap(), expected);
    });
}

// Combine awkward delimiters, unsupported scripts and nonuniform crops. These rows do not
// supply any oracle for the differential: the reference implementations consume the same batch.
fn extra_samples(replies: &mut Vec<Value>, colors: &mut Vec<Vec<u8>>) {
    let fragments = [
        "The log is open.",
        "漢漢漢漢漢漢",
        "かな",
        "Ж",
        "é",
        "\n> ```",
        "\n~~~",
        "`",
        "``",
        "x/y",
        "a.b",
        "me@example.com",
        "<tag>",
        "</a>",
        "![",
        "](",
        ")",
        ">",
        "\t",
        "\n",
        "can't",
        "we’re",
        "\u{2003}",
        "\u{3007}",
        "\u{16ff6}",
        "\u{1f200}",
        "\u{3020}",
        "\u{1e6e0}",
        "Ｘ",
        "ß",
        "🙂",
        "\u{0}",
    ];
    let mut state = 43u32;
    let mut next = || {
        state = state.wrapping_mul(1664525).wrapping_add(1013904223);
        (state >> 24) as u8
    };
    for i in 0..2048 {
        let text: String = (0..(i % 25 + 3))
            .map(|_| fragments[usize::from(next()) % fragments.len()])
            .collect();
        replies.push(json!({"text":text}));
        let mut pixels = Vec::new();
        let bin = usize::from(next()) % 36;
        for j in 0..(i % 80 + 63) {
            if j % 3 == 0 {
                pixels.extend([next(), next(), next(), next()]);
            } else {
                let offset = usize::from(next()) % 5;
                pixels.extend(swatch((bin + offset) % 36, next() % 40, 201 + next() % 55));
            }
        }
        colors.push(pixels);
    }
}

#[test]
#[ignore = "requires Go, Node 24 and the Web client's locked dependencies; see native/app-core/README.md"]
fn differential_against_go_and_web() {
    let mut replies: Vec<_> = cases("reply-language", REPLIES, 22)
        .into_iter()
        .map(|mut c| c["input"].take())
        .collect();
    let mut colors: Vec<_> = cases("look-colors", COLORS, 5).iter().map(rgba).collect();
    reply_matrix(|text, _| replies.push(json!({"text":text})));
    for (text, size, _) in prose_probes() {
        replies.push(json!({"text":text,"full_size":size}));
    }
    color_matrix(|pixels, _| colors.push(pixels));
    extra_samples(&mut replies, &mut colors);
    let tags = [
        ("zh-Hant", "ZH-Hans"),
        ("en-US", "EN"),
        ("ja", "ja-JP"),
        ("zh", "zh_CN"),
        ("zh", " zh-Hans "),
        ("", ""),
        ("en", "fr"),
        ("fr", "fr-CA"),
    ];
    let mut child = Command::new("node")
        .arg("../../tests/reply_language_look_colors_differential.mjs")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    #[derive(serde::Serialize)]
    struct Batch<'a> {
        replies: &'a [Value],
        colors: &'a [Vec<u8>],
        tags: &'a [(&'a str, &'a str)],
    }
    let sent = serde_json::to_writer(
        child.stdin.take().unwrap(),
        &Batch {
            replies: &replies,
            colors: &colors,
            tags: &tags,
        },
    );
    let output = child.wait_with_output().unwrap();
    assert!(output.status.success());
    sent.unwrap();
    let result: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(result["replies"].as_array().unwrap().len(), replies.len());
    assert_eq!(result["colors"].as_array().unwrap().len(), colors.len());
    assert_eq!(result["tags"].as_array().unwrap().len(), tags.len());
    for (i, input) in replies.iter().enumerate() {
        assert_eq!(language_result(input), result["replies"][i], "reply {i}: {input}");
    }
    for (i, input) in colors.iter().enumerate() {
        assert_eq!(color_result(input), result["colors"][i], "RGBA row {i}");
    }
    for (i, (source, target)) in tags.into_iter().enumerate() {
        let offer = ReplyLang::from(source).offers_translation(UiLocale::from(target));
        let web = result["tags"][i].as_bool().unwrap();
        if source == "fr" {
            // Web compares any two literal families. Unknown native vocabulary must retain the offer.
            assert!(offer && !web);
        } else {
            assert_eq!(offer, web, "{source} -> {target}");
        }
    }
    println!(
        "Go/Web: {} replies, {} offers, {} seeds; {} extra tag pairs",
        replies.len(),
        replies.len() * 3,
        colors.len(),
        tags.len()
    );
}
