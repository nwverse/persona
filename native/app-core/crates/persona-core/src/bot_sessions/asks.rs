//! The older-node fallback in transcript.AskOf. Only the final three prose sentences
//! participate. A real question wins over a later handover or courtesy line.

use regex_lite::Captures;
use std::collections::VecDeque;
use unicode_general_category::{GeneralCategory as G, get_general_category};

const CLOSERS: &str = ")）」』\"'”’*_";

fn letter(c: char) -> bool {
    matches!(
        get_general_category(c),
        G::LowercaseLetter | G::UppercaseLetter | G::TitlecaseLetter | G::ModifierLetter | G::OtherLetter
    )
}

fn sentences(text: &str) -> VecDeque<String> {
    let fenced = if text.contains("```") || text.contains("~~~") {
        pattern!(r"(?s)```.*?```|~~~.*?~~~").replace_all(text, "\n")
    } else {
        text.into()
    };
    let prose = fenced.split("```").next().unwrap_or_default();
    // Keep words in inline code and links but shield punctuation from the sentence scanner.
    let prose = if prose.contains('`') || prose.contains("http") {
        pattern!(r"`[^`\n]*`|https?://\S+").replace_all(prose, |m: &Captures<'_>| {
            m[0].replace('?', "\u{e000}")
                .replace('.', "\u{e001}")
                .replace('!', "\u{e002}")
        })
    } else {
        prose.into()
    };
    let mut tail = VecDeque::with_capacity(3);
    let mut keep = |s: &str| {
        let s = s.trim();
        if !s.is_empty() {
            if tail.len() == 3 {
                tail.pop_front();
            }
            tail.push_back(s.to_owned());
        }
    };
    for line in prose.split('\n') {
        // Only a marker or a decimal list number can follow the leading whitespace.
        let prefix = line.trim_start().as_bytes().first().copied();
        if matches!(prefix, Some(b'>' | b'|' | b'#')) && pattern!(r"^\s*(?:[>|]|#{1,6}(?:[ \t]|$))").is_match(line) {
            continue;
        }
        let line = if matches!(prefix, Some(b'-' | b'*' | b'+' | b'>' | b'#' | b'0'..=b'9')) {
            pattern!(r"^\s*(?:[-*+>#]+|\d+[.)、])\s*").replace(line, "")
        } else {
            line.into()
        };
        let line = if line.contains(['*', '_', '`', '~']) {
            pattern!(r"\*\*|__|`|~~").replace_all(&line, "")
        } else {
            line.as_ref().into()
        };
        let line = line.trim();
        if line.trim_matches(|c| "-=*_|: ".contains(c)).is_empty() {
            continue;
        }
        let mut start = 0;
        for (i, c) in line.char_indices() {
            let rest = &line[i + c.len_utf8()..];
            let ascii_stop = matches!(c, '!' | '?' | '.')
                && (rest.is_empty() || rest.starts_with(' '))
                && i > 0
                && !(c == '.' && line.as_bytes()[i - 1].is_ascii_digit());
            if ascii_stop || matches!(c, '。' | '！' | '？') {
                let end = line.len() - rest.trim_start_matches(|c| CLOSERS.contains(c)).len();
                keep(&line[start..end]);
                start = end;
            }
        }
        keep(&line[start..]);
    }
    tail
}

fn ends_asking(s: &str) -> bool {
    let s = s.trim_end_matches(|c: char| {
        c.is_whitespace() || CLOSERS.contains(c) || c > '\u{2600}' && !letter(c) && c != '？'
    });
    s.ends_with(['?', '？']) || s.trim_end_matches(['。', '.', '！', '!', '~', '～']).ends_with('吗')
}

// i18n-ignore: exact multilingual recognition patterns from server/internal/transcript/asks.go.
fn no_decision(s: &str) -> bool {
    pattern!(r"没有(?:需要你|要你|什么要你)|不需要你|无需你|nothing (?:for you|needs you)|no (?:questions|decisions?) for you").is_match(s)
}

fn courtesy(s: &str) -> bool {
    // regex-lite has ASCII character classes. Remove the Go pattern's trailing
    // non-letters/non-numbers with the core's Unicode category table instead.
    let s = s.trim_end_matches(|c: char| !letter(c) && !c.is_numeric());
    pattern!(concat!(
        r"^(?:(?:let me know|just let me know|please let me know|feel free to (?:let me know|ask|reach out|ping me)|",
        r"(?:don't|do not) hesitate to (?:let me know|ask|reach out))",
        r"(?: (?:if|whenever|should|in case) (?:",
        r"(?:you (?:have|need|run into|hit|want|would like|'d like|see|spot|notice|find)|there (?:is|are)|there's)(?: any)?(?: other| more| further| additional)? ",
        r"(?:questions?|issues?|problems?|concerns?|feedback|thoughts|help|clarification|changes|tweaks|adjustments|anything(?: else)?|else)",
        r"|(?:anything|something)(?: else)? (?:comes up|is unclear|looks off|breaks|needs (?:changing|adjusting|a tweak))",
        r"|(?:this|that|it) (?:works|helps)(?: for you)?",
        r")(?: (?:about|on|with) (?:this|that|it|these|them))?)?",
        r"|(?:is there anything else|anything else)(?: (?:i can (?:help|do)(?: for you)?(?: with)?|you(?:'d like| would like| want| need)(?: me to (?:do|look at|help with|change))?))?(?: today| for now)?",
        r"|(?:(?:do you have|got) )?any (?:other |more |further )?(?:questions|thoughts|feedback|concerns)",
        r"|(?:would you like|do you want|want|shall i|should i)(?: me)?(?: to)? (?:explain|elaborate|expand|go deeper|go into more detail|dig deeper|walk you through)(?: (?:on|any of) (?:this|that|it|these|them))?(?: (?:further|more|in more detail))?",
        r"|还有(?:什么|其他|其它|别的)[^，,；;]{0,12}|(?:有|还有)(?:任何|其他|其它|别的|什么)?(?:问题|疑问)(?:吗|么|嘛)?",
        r"|(?:如果|如|若|要是|假如|有|任何|还有|随时)[^，,；;？?]{0,12}?(?:问题|疑问|不清楚|不明白|其他需要|其它需要|别的需要|任何需要|需要调整|需要修改|想法|反馈)",
        r"[^，,；;]{0,4}?(?:的话)?[，,\s]*(?:随时|欢迎|请|可以|再|直接)[^，,；;]{0,6}?(?:告诉我|找我|叫我|问我|联系我|说|提出|提|反馈|沟通)[^，,；;]{0,3}",
        r"|随时(?:告诉我|找我|叫我|问我|联系我)[^，,；;]{0,3}|(?:需要|要不要|要)我(?:再)?(?:详细|进一步|具体)?(?:解释|说明|讲讲|展开讲|展开说|介绍)[^，,；;]{0,6}",
        r"|(?:他に|ほかに|何か|ご不明な点|不明な点|ご質問|質問)[^、，,]{0,12}?(?:あれば|ございましたら|ありましたら)[、，,\s]*[^、]{0,10}?(?:教えてください|お知らせください|お気軽に[^、]{0,8}|ご連絡ください|聞いてください)",
        r"|(?:他に|ほかに)(?:何か)?(?:ありますか|ございますか|お手伝いできることはありますか))$"
    )).is_match(s)
}

fn handover(s: &str) -> bool {
    pattern!(concat!(
        r"你(?:来定|定一下|决定一下|看要不要|看行不行|看怎么样|选一个|选一下)|",
        r"请(?:确认|选择|决定|告诉我|回复|指示)|告诉我(?:你|一下|要|用|选)|回我一下|你回我|跟我说一声|和我说一声|你(?:选定|定了|确认|同意)(?:后|以后|之后)|",
        r"选定后|等你(?:决定|确认|回复|拍板)|选哪|哪个方案|哪种方案|",
        r"\b(?:should i|shall i|do you want|would you like|want me to|let me know|which (?:one|option|approach) (?:do|would|should)|please (?:confirm|choose|pick|decide)|your call)\b|",
        r"ますか|ですか|でしょうか|しましょうか|教えてください|確認してください"
    )).is_match(s) || pattern!(r"要不要|是否(?:需要|要|继续|同意|可以)").is_match(s) && !left_to_others(s)
}

fn left_to_others(s: &str) -> bool {
    let decider = pattern!(concat!(
        r"(?:由|等)([^，,；;。！!？?]{1,10}?)(?:来|去|自行)?(?:决定|定夺|拍板|裁定|判断|定)",
        r"|(?:交给|交由|留给)([^，,；;。！!？?]{1,10})|取决于([^，,；;。！!？?]{1,10})"
    ));
    let mut others = false;
    for m in decider.captures_iter(s) {
        let who = (1..=3).find_map(|i| m.get(i)).expect("decider").as_str().trim();
        if who.starts_with('于') {
            continue;
        }
        if m.get(3).is_none() {
            // A decider immediately after the whether-word is what the question is about.
            let trim = |c| " 先再我们".contains(c);
            let mut before = s[..m.get(0).unwrap().start()].trim_end_matches(trim);
            if m[0].starts_with('等') {
                before = before.strip_suffix("继续").unwrap_or(before).trim_end_matches(trim);
            }
            if ["要不要", "是否", "是否需要", "是否要", "是否可以", "是否同意"]
                .iter()
                .any(|w| before.ends_with(w))
            {
                continue;
            }
        }
        if who.contains(['你', '您']) || who.contains("主人") || who.contains("用户") {
            return false;
        }
        others = true;
    }
    others
}

fn clip(s: &str) -> String {
    let mut line = String::with_capacity(s.len().min(120 * 4));
    let mut count = 0;
    for word in s.split_whitespace() {
        let space = (!line.is_empty()).then_some(' ');
        for c in space.into_iter().chain(word.chars()) {
            if count == 120 {
                line.push('…');
                return line;
            }
            line.push(match c {
                '\u{e000}' => '?',
                '\u{e001}' => '.',
                '\u{e002}' => '!',
                _ => c,
            });
            count += 1;
        }
    }
    line
}

pub(super) fn extract(text: &str) -> String {
    if text.is_empty() {
        return String::new();
    }
    let tail = sentences(text);
    let mut fallback = None;
    let mut offer = true;
    for (i, s) in tail.iter().rev().enumerate() {
        // Every ASCII no-decision, courtesy or handover phrase contains a space.
        // Even a one-word question must still pass the closeout check below.
        if s.is_ascii() && !s.contains(' ') {
            if ends_asking(s) {
                fallback = Some(s);
                break;
            }
            continue;
        }
        let lower = s.to_lowercase();
        if no_decision(&lower) {
            if i == 0 {
                offer = false;
            }
        } else if ends_asking(s) {
            if !courtesy(&lower) {
                fallback = Some(s);
                break;
            }
        } else if offer && fallback.is_none() && handover(&lower) && !courtesy(&lower) {
            fallback = Some(s);
        }
    }
    match fallback {
        Some(s) if !super::closeout::settled(text) => clip(s),
        _ => String::new(),
    }
}
