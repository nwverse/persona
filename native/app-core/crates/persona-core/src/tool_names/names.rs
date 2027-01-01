//! `ToolNaming.words` and `HubNaming.mcpToolParts`: split the last MCP separator, not the first.

use unicode_normalization::UnicodeNormalization;
use unicode_segmentation::UnicodeSegmentation;

use crate::compat::message_namespaces;

const SPELLED: &[&str] = &[
    "API", "AI", "AWS", "CI", "CLI", "CSV", "DevTools", "DNS", "GCP", "GitHub", "GitLab", "GraphQL", "HTML", "HTTP",
    "HTTPS", "ID", "IDs", "IDE", "iOS", "JSON", "LLM", "LSP", "macOS", "MCP", "OAuth", "OpenAI", "PDF", "PR", "PRs",
    "SDK", "SQL", "SSH", "UI", "URI", "URL", "URLs", "YouTube",
];

fn initial(character: &str) -> char {
    character.chars().next().expect("nonempty grapheme")
}

// Swift Character tests for a cased character unchanged by the corresponding mapping.
// Modifier letters can therefore be both upper and lower case.
fn upper(c: char) -> bool {
    c.is_uppercase() || (c.is_lowercase() && c.to_uppercase().eq([c]))
}

fn lower(c: char) -> bool {
    c.is_lowercase() || (c.is_uppercase() && c.to_lowercase().eq([c]))
}

// Swift Character.isNumber uses Numeric_Type, not just the three Number categories.
// These are the additional ideographs with a numeric value in Swift 6.2's Unicode data.
fn numeric(c: char) -> bool {
    const IDEOGRAPHS: &str = concat!(
        "㐅㒃㠪㭍一七万三两九二五亖京亿什仟仨伍佰俩倆億兆兩八六十千卄卅卌叁参參叄四壱壹幺廾廿弌弍弎弐拐拾捌柒洞漆玖百皕秭肆萬貮貳贰鈎钩阡陆陌陸零",
        "參拾兩零六陸什𠀁𠁤𠃢𠄡𠤪𠦃𠦌𠦜𠫪𠫽𠬙𢎐𢦘𣬛𦉭廾",
    );
    c.is_numeric() || (c >= '\u{3400}' && IDEOGRAPHS.contains(c))
}

fn words(identifier: &str) -> Vec<&str> {
    let mut words = Vec::new();
    let mut chars = identifier.grapheme_indices(true).peekable();
    let mut start = 0;
    let mut previous = ' ';
    while let Some((offset, grapheme)) = chars.next() {
        let current = initial(grapheme);
        let separator = matches!(grapheme, "_" | "-" | "." | "/" | ":" | " ");
        // Both the B in fooBar and the S in HTTPServer start words.
        if separator
            || upper(current)
                && (lower(previous)
                    || numeric(previous)
                    || upper(previous) && chars.peek().is_some_and(|(_, next)| lower(initial(next))))
        {
            if offset > start {
                words.push(&identifier[start..offset]);
            }
            start = if separator { offset + grapheme.len() } else { offset };
        }
        previous = current;
    }
    if start < identifier.len() {
        words.push(&identifier[start..]);
    }
    words
}

fn capitalize(word: &str) -> String {
    let head = word.graphemes(true).next().unwrap_or_default();
    head.to_uppercase() + &word[head.len()..]
}

fn spelled(word: &str) -> Option<&'static str> {
    SPELLED
        .iter()
        .copied()
        .find(|spelling| spelling.eq_ignore_ascii_case(word))
}

pub(super) fn humanize(identifier: &str) -> String {
    let mut out = String::new();
    for word in words(identifier) {
        let first = out.is_empty();
        if !first {
            out.push(' ');
        }
        if let Some(spelling) = spelled(word) {
            out.push_str(spelling);
        } else if word.graphemes(true).nth(1).is_some()
            && word.graphemes(true).map(initial).all(|c| upper(c) || numeric(c))
        {
            out.push_str(word);
        } else if first {
            out.push_str(&capitalize(&word.to_lowercase()));
        } else {
            out.push_str(&word.to_lowercase());
        }
    }
    out
}

pub(super) fn server_name(mut server: &str) -> String {
    for prefix in ["plugin_", "claude_ai_"] {
        if let Some(rest) = server.strip_prefix(prefix).filter(|rest| !rest.is_empty()) {
            server = rest;
        }
    }
    let mut parts = words(server);
    let half = parts.len() / 2;
    if half > 0
        && parts.len().is_multiple_of(2)
        && parts[..half]
            .iter()
            .zip(&parts[half..])
            .all(|(a, b)| a.to_lowercase().nfc().eq(b.to_lowercase().nfc()))
    {
        parts.truncate(half);
    }
    parts
        .into_iter()
        .map(|word| spelled(word).map_or_else(|| capitalize(word), str::to_owned))
        .collect::<Vec<_>>()
        .join(" ")
}

fn mcp_parts(name: &str) -> Option<(&str, &str)> {
    let (server, tool) = name.strip_prefix("mcp__")?.rsplit_once("__")?;
    (!server.is_empty()).then_some((server, tool))
}

fn own_server(server: &str) -> bool {
    message_namespaces().contains(&server.strip_prefix("plugin_").unwrap_or(server))
}

// Older runtimes use a single underscore and an optional 8–16 hex digit discriminator.
// Only normalize the lower-case tool grammar accepted by HubNaming.canonicalMCPTool.
fn single_underscore_tool(name: &str) -> Option<&str> {
    let (server, rest) = name.strip_prefix("mcp_")?.split_once('_')?;
    if !message_namespaces().contains(&server) {
        return None;
    }
    let valid = |tool: &str| {
        tool.as_bytes().first().is_some_and(u8::is_ascii_lowercase)
            && tool
                .bytes()
                .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'_')
    };
    if let Some((id, tool)) = rest.split_once('_')
        && (8..=16).contains(&id.len())
        && id.bytes().all(|b| b.is_ascii_hexdigit())
        && valid(tool)
    {
        return Some(tool);
    }
    valid(rest).then_some(rest)
}

/// Never turn another server's `Bash` into the built-in shell, even on a nested relay.
pub(super) fn table_name(name: &str) -> &str {
    let local = if let Some((server, _)) = mcp_parts(name) {
        if !own_server(server) {
            return name;
        }
        name
    } else if let Some(tool) = single_underscore_tool(name) {
        tool
    } else {
        return name;
    };
    local.split("__").filter(|s| !s.is_empty()).last().unwrap_or(name)
}

pub(super) fn mcp_label(name: &str) -> Option<String> {
    let (server, tool) = mcp_parts(name)?;
    if own_server(server) {
        return None;
    }
    let shown = server_name(server);
    let tool = humanize(tool);
    Some(if tool.is_empty() {
        shown
    } else {
        format!("{shown} · {tool}")
    })
}
