//! Reproduce the writer's layout over retained fields, without reading a clock or time zone.

use std::collections::BTreeMap;
use std::fmt::Write;

use super::words::{Words, for_language};
use super::{Card, Disagreement, MAX_FRAME, array, citation, time};
use crate::minutes_debates::{Resolution, WriterLabels, writer_labels};
use crate::minutes_overview::CitedLine;
use crate::state::utc_timestamp;
use serde_json::{Number, Value};

const SECOND: i64 = 1_000_000_000;

/// Validate the whole instant, but retain the offset in which the document was written.
fn wall_nanos(start: &str) -> Option<i64> {
    let fraction = utc_timestamp(start)?.rem_euclid(i128::from(SECOND)) as i64;
    let mut fields = start.get(11..19)?.split(':');
    let mut next = || fields.next()?.parse::<i64>().ok();
    Some((next()? * 3600 + next()? * 60 + next()?) * SECOND + fraction)
}

struct MaterialRef<'a> {
    n: u64,
    title: &'a str,
    url: &'a str,
    sharer: &'a str,
    unreadable: &'a str,
}

impl<'a> MaterialRef<'a> {
    fn parse(row: &'a Value) -> Option<Self> {
        // The writer chooses the first nonempty field, not the first trimmed field.
        let field = |key: &str| match &row[key] {
            Value::Null => Some(""),
            v => v.as_str(),
        };
        Some(Self {
            n: citation(&row["n"])?,
            title: field("title")?,
            url: field("url")?,
            sharer: field("sharer")?,
            unreadable: field("unreadable_reason")?,
        })
    }
}

struct Writer<'a> {
    out: String,
    words: &'static Words,
    start: i64,
    escape: bool,
    speaker_rewrite: bool,
    titles: BTreeMap<u64, &'a str>,
}

fn escaped(text: &str, escape: bool) -> std::borrow::Cow<'_, str> {
    if escape && text.contains('*') {
        text.replace('*', "\\*").into()
    } else {
        text.into()
    }
}

impl Writer<'_> {
    fn literal(&mut self, text: &str) {
        self.out.push_str(&escaped(text, self.escape));
    }

    fn heading(&mut self, title: &str) {
        self.out.push_str("\n## ");
        self.out.push_str(title);
        self.out.push_str("\n\n");
    }

    fn parens(&mut self, value: Option<&str>) {
        self.label(value, self.escape);
    }

    fn label(&mut self, value: Option<&str>, escape: bool) {
        if let Some(s) = value.filter(|s| !s.is_empty()) {
            self.out.push_str(self.words.left);
            self.out.push_str(&escaped(s, escape));
            self.out.push_str(self.words.right);
        }
    }

    fn begin(&mut self, at: Option<&Number>) -> Option<()> {
        let offset = at?.as_f64()? * SECOND as f64;
        if offset >= i64::MAX as f64 {
            return None;
        }
        let seconds = (self.start + offset as i64 % (86_400 * SECOND)) / SECOND;
        write!(
            self.out,
            "- [{:02}:{:02}:{:02}] ",
            seconds / 3600 % 24,
            seconds / 60 % 60,
            seconds % 60
        )
        .ok()
    }

    fn material(&mut self, n: u64, title: Option<&str>) {
        self.out.push_str(self.words.left);
        self.out.push_str(self.words.material);
        self.out.push_str(&n.to_string());
        if let Some(title) = title {
            self.out.push_str(self.words.colon);
            self.literal(title);
        }
        self.out.push_str(self.words.right);
    }

    fn end(&mut self, photo: Option<u64>, artifact: Option<u64>) -> Option<()> {
        if let Some(n) = photo {
            self.out.push_str(self.words.left);
            self.out.push_str(self.words.photo);
            self.out.push_str(&n.to_string());
            self.out.push_str(self.words.right);
        }
        if let Some(n) = artifact {
            self.material(n, self.titles.get(&n).copied());
        }
        self.out.push('\n');
        // A title can be repeated on every line. Check while expanding, not just on return.
        (self.out.len() < MAX_FRAME).then_some(())
    }

    fn references(&mut self, refs: &[MaterialRef<'_>]) -> Option<()> {
        if !refs.is_empty() {
            self.heading(self.words.references);
        }
        for entry in refs {
            write!(self.out, "- [M{}] ", entry.n).ok()?;
            if !entry.url.is_empty() {
                // Escape the visible label in both layouts. Never rewrite the link destination.
                let label = if entry.title.is_empty() { entry.url } else { entry.title };
                let label = escaped(label, self.escape).replace('[', "\\[").replace(']', "\\]");
                write!(self.out, "[{label}]({})", entry.url).ok()?;
            } else if !entry.title.is_empty() {
                self.literal(entry.title);
            } else {
                self.material(entry.n, None);
            }
            self.parens(Some(entry.sharer));
            if !entry.unreadable.is_empty() {
                self.out.push_str(" — ");
                self.out.push_str(self.words.material_unreadable);
                self.literal(entry.unreadable);
            }
            self.out.push('\n');
        }
        Some(())
    }

    fn header(&mut self, doc: &Value) -> Option<()> {
        self.out.push_str("# ");
        self.literal(doc["title"].as_str()?);
        self.out.push_str("\n\n- ");
        self.out.push_str(self.words.when);
        self.out.push_str(doc["when"].as_str()?);
        self.out.push('\n');
        if let Some(place) = doc["where"].as_str().filter(|s| !s.is_empty()) {
            self.out.push_str("- ");
            self.out.push_str(self.words.location);
            self.literal(place);
            self.out.push('\n');
        }
        let attendees = array(&doc["attendees"]);
        if !attendees.is_empty() {
            self.out.push_str("- ");
            self.out.push_str(self.words.attendees);
            for (i, name) in attendees.iter().enumerate() {
                if i > 0 {
                    self.out.push_str(self.words.separator);
                }
                self.literal(name.as_str()?);
            }
            self.out.push('\n');
        }
        Some(())
    }

    fn line(&mut self, line: &CitedLine<'_>, decision: bool, who: Option<&str>) -> Option<()> {
        self.begin(line.at)?;
        if decision {
            self.out.push_str(self.words.decided);
        }
        for part in &line.segments {
            if part.bold {
                self.out.push_str("**");
            }
            self.literal(part.text);
            if part.bold {
                self.out.push_str("**");
            }
        }
        self.parens(who);
        self.end(line.photo, line.artifact)
    }

    fn summary(&mut self, card: &Card<'_>, debates: &[Disagreement<'_>]) -> Option<()> {
        if let Some(headline) = card.headline {
            self.out.push('\n');
            self.literal(headline);
            self.out.push('\n');
        }
        if !card.conclusions.is_empty() {
            self.heading(self.words.conclusions);
            for c in &card.conclusions {
                self.line(c, false, None)?;
            }
        }
        self.debates(debates)?;
        let named = card.groups.len() > 1;
        for group in &card.groups {
            if named {
                self.out.push_str("\n## ");
                self.literal(group.title);
                self.out.push('\n');
            }
            for topic in &group.topics {
                self.out.push_str(if named { "\n### " } else { "\n## " });
                self.literal(topic.title);
                self.out.push_str("\n\n");
                for bullet in &topic.bullets {
                    self.line(&bullet.line, bullet.decision, bullet.who)?;
                }
            }
        }
        Some(())
    }

    fn debates(&mut self, debates: &[Disagreement<'_>]) -> Option<()> {
        if !debates.is_empty() {
            self.out.push_str("\n## ");
            self.out.push_str(self.words.debates);
            self.out.push('\n');
        }
        for debate in debates {
            self.out.push_str("\n### ");
            self.literal(debate.question);
            if let Some(status) = debate.status {
                let word = match status {
                    Resolution::Open => self.words.unresolved,
                    Resolution::Settled => self.words.settled,
                };
                if self.speaker_rewrite {
                    // The speaker writer uses full-width status suffixes even in English.
                    write!(self.out, "（{word}）").ok()?;
                } else {
                    self.parens(Some(word));
                }
            }
            self.out.push('\n');
            for p in &debate.positions {
                self.begin(p.at)?;
                self.literal(p.stance);
                self.parens(p.who);
                self.out.push('\n');
            }
            if let Some(outcome) = &debate.outcome {
                self.begin(outcome.at)?;
                self.out.push_str(self.words.outcome);
                self.literal(outcome.text);
                self.out.push('\n');
            }
        }
        Some(())
    }

    fn items(&mut self, title: &str, rows: &[Value], with_speaker: bool) -> Option<()> {
        if !rows.is_empty() {
            self.heading(title);
        }
        for row in rows {
            self.begin(time(&row["at"]))?;
            self.literal(row["text"].as_str()?);
            if with_speaker {
                // RenderMinutes passes a point's who straight to the label formatter.
                self.label(row["who"].as_str(), false);
            }
            self.end(citation(&row["photo"]), citation(&row["artifact"]))?;
        }
        Some(())
    }

    fn actions(&mut self, actions: &[Value]) -> Option<()> {
        if !actions.is_empty() {
            self.heading(self.words.actions);
        }
        for action in actions {
            self.begin(time(&action["at"]))?;
            if let Some(owner) = action["who"].as_str().filter(|s| !s.is_empty()) {
                self.literal(owner);
                self.out.push_str(self.words.colon);
            }
            self.literal(action["what"].as_str()?);
            self.parens(
                action["by"]
                    .as_str()
                    .filter(|s| !s.is_empty())
                    .or_else(|| action["due_date"].as_str()),
            );
            self.end(citation(&action["photo"]), citation(&action["artifact"]))?;
        }
        Some(())
    }
}

pub(super) fn render(doc: &Value, card: Option<&Card<'_>>, debates: &[Disagreement<'_>]) -> Option<String> {
    // The hub renders the whole document with the speaker writer's options. A sure
    // main or supporting speaker requires the separate roster, absent from {minutes}.
    let speaker_rewrite = match writer_labels(debates) {
        WriterLabels::Plain => false,
        WriterLabels::Fallback => true,
        WriterLabels::NeedsRoster => return None,
    };
    let words = for_language(doc["language"].as_str().unwrap_or_default());
    let refs = match &doc["references"] {
        Value::Null => Vec::new(),
        Value::Array(rows) => rows.iter().map(MaterialRef::parse).collect::<Option<Vec<_>>>()?,
        _ => return None,
    };
    // Only the inline lookup is keyed by number. The reference section retains the input
    // order and duplicates. A later empty title does not overwrite an earlier named one.
    let titles = refs
        .iter()
        .filter(|r| !r.title.is_empty())
        .map(|r| (r.n, r.title))
        .collect();
    let mut w = Writer {
        out: String::new(),
        words,
        titles,
        start: wall_nanos(doc["start"].as_str()?)?,
        escape: card.is_some() || speaker_rewrite,
        speaker_rewrite,
    };
    w.header(doc)?;
    if let Some(card) = card {
        w.summary(card, debates)?;
    } else {
        w.items(words.points, array(&doc["points"]), true)?;
        w.items(words.decisions, array(&doc["decisions"]), true)?;
    }
    w.actions(array(&doc["actions"]))?;
    if card.is_none() {
        w.debates(debates)?;
    }
    w.items(words.open, array(&doc["open"]), false)?;
    w.references(&refs)?;
    if doc["partial"] == true {
        writeln!(w.out, "\n> {}", words.partial).ok()?;
    }
    if doc["materials_truncated"] == true {
        writeln!(w.out, "\n> {}", words.materials_truncated).ok()?;
    }
    if card.is_some() {
        write!(w.out, "\n*{}*", words.ai_note).ok()?;
    }
    w.out.truncate(w.out.trim_end_matches('\n').len());
    Some(w.out)
}
