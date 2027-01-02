//! Only the part of closeout.WaitsOnNobody that can suppress an older node's inferred
//! question. Examples in code are not reports. Do not interpret a closeout as an action.

use crate::markdown_syntax::opening_fence;

fn gap(body: &str) -> bool {
    body.lines().any(|line| {
        let Some((key, value)) = line.trim().trim_start_matches(['-', '*']).split_once([':', '：']) else {
            return false;
        };
        matches!(key.trim().to_ascii_lowercase().as_str(), "waiting" | "missing")
            && !matches!(
                value
                    .trim()
                    .trim_matches([' ', '.', '。', '-'])
                    .to_ascii_lowercase()
                    .as_str(),
                "" | "none" | "nothing" | "n/a" | "no" | "无" | "没有" | "なし"
            ) // i18n-ignore: closeout.nothing
    })
}

fn quoted(mut line: &str) -> (usize, &str) {
    let mut depth = 0;
    loop {
        let rest = line.trim_start_matches(' ');
        if line.len() - rest.len() > 3 || !rest.starts_with('>') {
            break;
        }
        depth += 1;
        line = rest[1..].strip_prefix([' ', '\t']).unwrap_or(&rest[1..]);
    }
    (depth, line)
}

// Keep byte offsets intact so the body between a pair of tags still comes from the original reply.
fn outside_code(text: &str, xml: bool) -> (String, bool) {
    let mut open = None;
    let mut clean = String::with_capacity(text.len());
    for line in text.split_inclusive('\n') {
        let raw = line.trim_end_matches(['\r', '\n']);
        let (depth, rest) = if xml { quoted(raw) } else { (0, raw) };
        let body = rest.trim_start_matches(' ');
        let indented = rest.len() - body.len() > 3;
        if let Some((mark, width, level)) = open {
            if depth >= level {
                let suffix = body.trim_start_matches(mark);
                if !indented
                    && level == depth
                    && body.len() - suffix.len() >= width
                    && suffix.trim_matches([' ', '\t']).is_empty()
                {
                    open = None;
                }
                clean.extend(std::iter::repeat_n(' ', line.len()));
                continue;
            }
            open = None;
        }
        if !indented && let Some((mark, width)) = opening_fence(body) {
            open = Some((mark, width, depth));
            clean.extend(std::iter::repeat_n(' ', line.len()));
        } else if xml && raw.contains('`') {
            let runs: Vec<_> = pattern!("`+").find_iter(line).collect();
            let (mut i, mut start) = (0, 0);
            while let Some(first) = runs.get(i) {
                i += 1;
                if let Some(j) = (i..runs.len()).find(|&j| runs[j].len() == first.len()) {
                    clean.push_str(&line[start..first.start()]);
                    start = runs[j].end();
                    clean.extend(std::iter::repeat_n(' ', start - first.start()));
                    i = j + 1;
                }
            }
            clean.push_str(&line[start..]);
        } else {
            clean.push_str(line);
        }
    }
    (clean, open.is_some())
}

fn report(text: &str) -> Option<bool> {
    let mut text = text.trim_end_matches([' ', '\t', '\r', '\n']);
    if text.ends_with("</oai-mem-citation>")
        && let Some((content, _)) = text.rsplit_once("\n<oai-mem-citation>")
    {
        text = content.trim_end_matches([' ', '\t', '\r', '\n']);
    }
    let start = text.rfind("\n### Persona ").map_or(0, |i| i + 1);
    let fields = pattern!(concat!(
        r"^### Persona (?:work report|工作报告|作業報告)\r?\n(?:\r?\n)?", // i18n-ignore: textfmt.FinalWorkReport
        r"- Status: (done|not_done|blocked)\r?\n- Merged: (?:yes|no|n/a)\r?\n- Deployed: (?:yes|no|n/a)\r?\n",
        r"((?:- (?:Did|Artifact|Delivery|Unblock|Verified|Missing|Waiting|Next): [^\r\n]+\r?\n)*)(?:\r?\n)?---$"
    ))
    .captures(&text[start..])?;
    (!outside_code(&text[..start], false).1).then(|| &fields[1] == "done" && !gap(&fields[2]))
}

pub(super) fn settled(text: &str) -> bool {
    if text.contains("### Persona ")
        && let Some(done) = report(text)
    {
        return done;
    }
    if !text.contains("<closeout") {
        return false;
    }
    let (clean, _) = outside_code(text, true);
    let mut latest = false;
    let mut open = None;
    for tag in pattern!(r"<closeout[ \t\r\n][^<>]*>|</closeout>").find_iter(&clean) {
        // A tag may not borrow whitespace from a masked inline code span.
        if tag.as_str() != &text[tag.range()] {
            continue;
        }
        if tag.as_str() == "</closeout>" {
            if let Some((start, done)) = open.take() {
                latest = done && !gap(&text[start..tag.start()]);
            }
            continue;
        }
        let attrs = &tag.as_str()["<closeout".len()..tag.len() - 1];
        let mut status = String::new();
        let mut pos = 0;
        for m in pattern!(r#"([a-z_]+)\s*=\s*"([^"]*)""#).captures_iter(attrs) {
            let span = m.get(0).unwrap();
            if !attrs[pos..span.start()].trim().is_empty() {
                break;
            }
            if &m[1] == "status" {
                status = m[2].trim().to_ascii_lowercase().replace('-', "_");
            }
            pos = span.end();
        }
        if attrs[pos..].trim().is_empty() && matches!(status.as_str(), "done" | "not_done" | "blocked") {
            open = Some((tag.end(), status == "done"));
        }
    }
    latest
}
