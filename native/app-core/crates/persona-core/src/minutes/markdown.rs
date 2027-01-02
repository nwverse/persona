//! Reproduce the writer's layout over retained fields, without reading a clock or time zone.

use std::fmt::Write;

use super::words::{Words, for_language};
use super::{Card, Disagreement, array, photo, time};
use crate::minutes_debates::Resolution;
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

struct Writer {
    out: String,
    words: &'static Words,
    start: i64,
    escape: bool,
}

impl Writer {
    fn literal(&mut self, text: &str) {
        if self.escape && text.contains('*') {
            self.out.push_str(&text.replace('*', "\\*"));
        } else {
            self.out.push_str(text);
        }
    }

    fn heading(&mut self, title: &str) {
        self.out.push_str("\n## ");
        self.out.push_str(title);
        self.out.push_str("\n\n");
    }

    fn parens(&mut self, value: Option<&str>) {
        if let Some(s) = value.filter(|s| !s.is_empty()) {
            self.out.push_str(self.words.left);
            self.literal(s);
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

    fn end(&mut self, photo: Option<u64>) {
        if let Some(n) = photo {
            self.out.push_str(self.words.left);
            self.out.push_str(self.words.photo);
            self.out.push_str(&n.to_string());
            self.out.push_str(self.words.right);
        }
        self.out.push('\n');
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
        self.end(line.photo);
        Some(())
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
            self.parens(debate.status.map(|status| match status {
                Resolution::Open => self.words.unresolved,
                Resolution::Settled => self.words.settled,
            }));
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
                self.parens(row["who"].as_str());
            }
            self.end(photo(row));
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
                self.out.push_str(self.words.owner_suffix);
            }
            self.literal(action["what"].as_str()?);
            self.parens(
                action["by"]
                    .as_str()
                    .filter(|s| !s.is_empty())
                    .or_else(|| action["due_date"].as_str()),
            );
            self.end(photo(action));
        }
        Some(())
    }
}

pub(super) fn render(doc: &Value, card: Option<&Card<'_>>, debates: &[Disagreement<'_>]) -> Option<String> {
    let words = for_language(doc["language"].as_str().unwrap_or_default());
    let mut w = Writer {
        out: String::new(),
        words,
        start: wall_nanos(doc["start"].as_str()?)?,
        escape: card.is_some(),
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
    if doc["partial"] == true {
        writeln!(w.out, "\n> {}", words.partial).ok()?;
    }
    if card.is_some() {
        write!(w.out, "\n*{}*", words.ai_note).ok()?;
    }
    w.out.truncate(w.out.trim_end_matches('\n').len());
    Some(w.out)
}
