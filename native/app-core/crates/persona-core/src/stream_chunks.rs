//! Pure projection of Apple's `StreamChunks.split(_:)` and its `MarkdownFence` dependency.
//!
//! This does not repair Markdown, calculate visual spacing, schedule rendering or establish streaming performance.
//! The independent expected objects live in `spec/fixtures/stream-chunks/split.json`; none are generated here.

use crate::apple_text::trim_whitespaces;
use serde::{Deserialize, Serialize};

#[derive(Debug, Clone, Deserialize)]
pub struct Input {
    pub text: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Chunks {
    pub done: Vec<String>,
    pub tail: String,
}

#[derive(Debug, Clone, Copy)]
struct Fence {
    character: char,
    count: usize,
}

impl Fence {
    /// Follows `MarkdownFence.opening`; `StreamChunks` has already trimmed the candidate line.
    fn opening(line: &str) -> Option<Self> {
        let character = line.chars().next()?;
        if !matches!(character, '`' | '~') {
            return None;
        }
        let count = line.chars().take_while(|next| *next == character).count();
        if count < 3 {
            return None;
        }
        // Both possible markers are ASCII, so the run length is also a byte offset.
        let suffix = &line[count..];
        if character == '`' && suffix.contains('`') {
            return None;
        }
        Some(Self { character, count })
    }

    /// Follows `MarkdownFence.isClosed(by:)`, including its literal space/tab suffix rule.
    fn is_closed_by(self, line: &str) -> bool {
        let count = line.chars().take_while(|next| *next == self.character).count();
        if count < self.count {
            return false;
        }
        line[count..].bytes().all(|b| matches!(b, b' ' | b'\t'))
    }
}

/// Cuts finished blocks exactly where the current Apple splitter does, without normalizing original text.
pub fn split(input: &Input) -> Chunks {
    let text = input.text.as_str();
    let mut done = Vec::new();
    let mut start = 0;
    let mut offset = 0;
    let mut fence: Option<Fence> = None;
    // Only a line followed by LF can be a boundary. Keep CR and every other byte in the original slices.
    for (end, _) in text.match_indices('\n') {
        let line = &text[offset..end];
        let line_start = offset;
        offset = end + 1;
        let trimmed = trim_whitespaces(line);
        if let Some(open) = fence {
            if open.is_closed_by(trimmed) {
                fence = None;
            }
            continue;
        }
        if let Some(open) = Fence::opening(trimmed) {
            fence = Some(open);
            continue;
        }
        if !trimmed.is_empty() || line_start == start {
            continue;
        }
        if matches!(text.as_bytes().get(offset), None | Some(b'\n' | b' ' | b'\t')) {
            continue;
        }
        // Exclude the LF before the blank separator, just like joining the preceding lines.
        done.push(text[start..line_start - 1].to_owned());
        start = offset;
    }
    Chunks {
        done,
        tail: text[start..].to_owned(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn byte_cuts_match_line_boundaries_including_empty_and_unterminated_lines() {
        let lines = ["", "\r", "\t", "\u{200b}", " á", "🍎", "```", "````x", "~~~", "``` `"];
        // Independent line-based reference: no byte offsets and no slicing around delimiters.
        for mut code in 0..lines.len().pow(5) {
            let sample: [&str; 5] = std::array::from_fn(|_| {
                let line = lines[code % lines.len()];
                code /= lines.len();
                line
            });
            let mut fence: Option<Fence> = None;
            let mut start = 0;
            let mut done = Vec::new();
            for (i, pair) in sample.windows(2).enumerate() {
                let line = trim_whitespaces(pair[0]);
                if let Some(open) = fence {
                    if open.is_closed_by(line) {
                        fence = None;
                    }
                } else if let Some(open) = Fence::opening(line) {
                    fence = Some(open);
                } else if line.is_empty() && i > start && !pair[1].is_empty() && !pair[1].starts_with([' ', '\t']) {
                    done.push(sample[start..i].join("\n"));
                    start = i + 1;
                }
            }
            let input = Input {
                text: sample.join("\n"),
            };
            let expected = Chunks {
                done,
                tail: sample[start..].join("\n"),
            };
            assert_eq!(split(&input), expected, "{sample:?}");
        }
    }

    #[test]
    fn fence_tables_match_the_direct_apple_assertions() {
        for (line, expected) in [
            ("```swift", Some(('`', 3))),
            ("````md", Some(('`', 4))),
            ("~~~", Some(('~', 3))),
            ("``code``", None),
            ("```code```", None),
            ("~~~ a`b", Some(('~', 3))),
            ("text", None),
        ] {
            let actual = Fence::opening(line).map(|fence| (fence.character, fence.count));
            assert_eq!(actual, expected, "opening {line:?}");
        }
        let four = Fence::opening("````md").unwrap();
        for (line, expected) in [
            ("```", false),
            ("```html", false),
            ("~~~~", false),
            ("````", true),
            ("`````", true),
        ] {
            assert_eq!(four.is_closed_by(line), expected, "four-backtick closer {line:?}");
        }
        let three = Fence::opening("```").unwrap();
        for (line, expected) in [("```js", false), ("```", true), ("```  ", true)] {
            assert_eq!(three.is_closed_by(line), expected, "three-backtick closer {line:?}");
        }
    }
}
