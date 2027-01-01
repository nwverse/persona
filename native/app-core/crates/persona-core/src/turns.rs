//! Transcript rows grouped into exchanges, following iOS's `ChatStore.buildRows` and `ChatBlock.build`.
//!
//! This is the turn-projection slice of `lines`, not the rendered `ChatLine` projection. It owns tool/result pairing,
//! user-picture placement and the turn boundaries: ordinary and queued messages, and the wake of an idle agent, which
//! starts a turn of its own (#9140). Times are caller-supplied item timestamps; no clock or IO is read.

use std::borrow::Cow;
use std::collections::HashMap;
use std::fmt::Write;
use std::ops::ControlFlow;

use serde::Deserialize;
use serde_json::Value;

use crate::{compat::CONTEXT_TAGS, state::utc_timestamp};

#[derive(Debug, Clone, Deserialize)]
pub struct Input {
    pub frozen: Option<Frozen>,
    /// Render options belong to the later ChatLine projection, not to turn grouping.
    #[serde(flatten)]
    pub options: serde_json::Map<String, Value>,
    pub items: Vec<Item>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct Frozen {
    pub seq: i64,
    pub part: i64,
}

#[derive(Debug, Clone, Deserialize)]
pub struct Item {
    pub id: String,
    pub seq: i64,
    pub ts: Option<String>,
    pub role: String,
    pub kind: String,
    pub text: Option<String>,
    pub tool_use_id: Option<String>,
    #[serde(default)]
    pub queued: Option<bool>,
    #[serde(default)]
    pub wake: Option<bool>,
    pub task: Option<Task>,
    pub client_msg_id: Option<String>,
    pub from: Option<String>,
    pub injected: Option<Injected>,
    pub compact: Option<Compaction>,
    pub model_refusal: Option<Value>,
    pub fold: Option<Fold>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct Compaction {
    pub trigger: Option<String>,
    pub notes: Option<Vec<String>>,
}

// i18n-ignore: exact hub notices used by ChatStore.compactions.
const COMPACTED_TEXT: &str = "上下文已压缩";
// i18n-ignore: exact hub notices used by ChatStore.compactions.
const CONTINUED_TEXT: &str = "已从压缩的上下文继续";

fn compaction_notice(item: &Item, text: &str) -> bool {
    item.kind == "notice" && item.task.is_none() && item.wake != Some(true) && item.text.as_deref() == Some(text)
}

/// Only the boundary row participates in turn grouping. Apple also collects the folded notes for display, but
/// neither their text nor the synthesized trigger is read by this projection. Keep the original items borrowed.
fn compactions(items: &mut Vec<&Item>) {
    let mut open = false;
    items.retain(|item| {
        if item.compact.is_some() || compaction_notice(item, COMPACTED_TEXT) {
            open = true;
            return true;
        }
        let continued = compaction_notice(item, CONTINUED_TEXT);
        let idle = item.kind == "notice"
            && item
                .text
                .as_deref()
                .is_some_and(|text| text.starts_with("Compacted while idle"));
        if open && (continued || idle) {
            return false;
        }
        // A standalone continuation opens a boundary too, but an idle note by itself does not.
        open = continued;
        true
    });
}

#[derive(Debug, Clone, Deserialize)]
pub struct Task {
    pub kind: String,
}

#[derive(Debug, Clone, Deserialize)]
pub struct Injected {
    pub state: Option<String>,
}

/// `MessageSource.protectsUser`: the first leading message-source envelope is authoritative. An explicit user author,
/// malformed JSON or a non-string/missing kind vetoes legacy injection classification, even over explicit metadata.
fn context_prefix(text: &str) -> Option<(&'static str, &str)> {
    let text = text.strip_prefix('<')?;
    for tag in CONTEXT_TAGS {
        let Some(rest) = text.strip_prefix(tag) else {
            continue;
        };
        if rest
            .as_bytes()
            .first()
            .is_some_and(|byte| byte.is_ascii_whitespace() || matches!(byte, b'/' | b'>'))
        {
            return Some((tag, rest));
        }
    }
    None
}

pub(crate) fn find_balanced_context_end(text: &str) -> Option<(usize, usize)> {
    let mut depth: isize = 1;
    let mut best_depth: isize = isize::MAX;
    let mut best_close: Option<(usize, usize)> = None;
    let bytes = text.as_bytes();
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] != b'<' {
            i += 1;
            continue;
        }
        let slice = &text[i..];
        let mut matched_close: Option<usize> = None;
        for tag in CONTEXT_TAGS {
            if let Some(after_slash) = slice.strip_prefix("</")
                && let Some(after_tag) = after_slash.strip_prefix(tag)
            {
                let trimmed = after_tag.trim_start_matches(|c: char| c.is_ascii_whitespace());
                if trimmed.starts_with('>') {
                    let consumed = 2 + tag.len() + (after_tag.len() - trimmed.len()) + 1;
                    matched_close = Some(consumed);
                    break;
                }
            }
        }
        if let Some(consumed) = matched_close {
            depth -= 1;
            let close_start = i;
            let close_end = i + consumed;
            if depth == 0 {
                return Some((close_start, close_end));
            }
            if depth < best_depth {
                best_depth = depth;
                best_close = Some((close_start, close_end));
            }
            i = close_end;
            continue;
        }
        if let Some((tag, after_open)) = context_prefix(slice)
            && let Some(gt) = after_open.find('>')
            && !after_open[..gt].contains('<')
        {
            let tag_end = i + 1 + tag.len() + gt + 1;
            if !after_open[..gt].ends_with('/') {
                depth += 1;
            }
            i = tag_end;
            continue;
        }
        i += 1;
    }
    best_close
}

pub(crate) fn protects_user(text: &str) -> bool {
    let mut rest = text.trim_start();
    while let Some((_, after_open)) = context_prefix(rest) {
        let Some((attributes, after_attributes)) = after_open.split_once('>') else {
            break;
        };
        if attributes.contains('<') || attributes.ends_with('/') {
            break;
        }
        let Some((close_start, close_end)) = find_balanced_context_end(after_attributes) else {
            break;
        };
        let body = &after_attributes[..close_start];
        let after_body = &after_attributes[close_end..];
        if attributes.contains("kind=\"message-source\"") {
            let Ok(metadata) = serde_json::from_str::<Value>(body) else {
                return true;
            };
            // Foundation's JSONDecoder rejects non-finite Doubles when serde_json accepts an overflowing number.
            fn has_non_finite_number(value: &Value) -> bool {
                match value {
                    Value::Number(number) => number.as_f64().is_none_or(|number| !number.is_finite()),
                    Value::Array(values) => values.iter().any(has_non_finite_number),
                    Value::Object(values) => values.values().any(has_non_finite_number),
                    _ => false,
                }
            }
            if has_non_finite_number(&metadata) {
                return true;
            }
            return metadata.get("author").and_then(Value::as_str) == Some("user")
                || !metadata
                    .get("kind")
                    .and_then(Value::as_str)
                    .is_some_and(|kind| !kind.trim().is_empty());
        }
        rest = after_body.trim_start();
    }
    false
}

pub(crate) fn leading_context_stripped(text: &str) -> &str {
    let mut rest = text.trim();
    while let Some((_, after_open)) = context_prefix(rest) {
        let Some((attributes, after_attributes)) = after_open.split_once('>') else {
            break;
        };
        if attributes.contains('<') || attributes.ends_with('/') {
            break;
        }
        let Some((_, close_end)) = find_balanced_context_end(after_attributes) else {
            break;
        };
        rest = after_attributes[close_end..].trim();
    }
    rest
}

/// The supervision subset of `Injected.of`: no generic substring matching and no inference from an app/peer input.
fn is_supervision(item: &Item) -> bool {
    if item.role != "user" || item.kind != "text" {
        return false;
    }
    let text = item.text.as_deref().unwrap_or_default();
    if protects_user(text) {
        return false;
    }
    if let Some(injected) = &item.injected {
        return injected.state.as_deref() == Some("supervise");
    }
    if item.client_msg_id.is_some() || item.from.is_some() {
        return false;
    }
    supervision_template(leading_context_stripped(text))
}

pub(crate) fn supervision_template(text: &str) -> bool {
    let Some((head, rest)) = text.split_once('\n') else {
        return false;
    };
    let Some(count) = head.strip_prefix("📋 督办：你派出去的任务有 ") else {
        return false;
    };
    let Some(count) = count.strip_suffix(" 个要你处理") else {
        return false;
    };
    !count.is_empty() && count.bytes().all(|byte| byte.is_ascii_digit()) && rest.contains("这是 Persona 的督办消息")
}

#[derive(Debug, Clone, Deserialize)]
pub struct Fold {
    /// These fields are present only for an actual fold item. Optional outer `fold` still deserializes an absent
    /// payload for every ordinary item; a real fold uses the existing zero-count compatibility behavior.
    #[serde(default)]
    pub tools: i64,
    #[serde(default)]
    pub thoughts: i64,
    #[serde(default)]
    pub through_seq: i64,
    #[serde(default)]
    pub through_id: String,
    #[serde(default)]
    pub until: Option<String>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Kind {
    User,
    Assistant,
    Thinking,
    Tool,
    Notice,
    Image,
    Recap,
}

#[derive(Debug)]
struct Row<'a> {
    id: Cow<'a, str>,
    kind: Kind,
    entry: Option<&'a str>,
    queued: bool,
    supervision: bool,
    wake: bool,
    refusal: bool,
    interrupt: bool,
    start: Option<i128>,
    end: Option<i128>,
    tools: i64,
    thoughts: i64,
}

impl Row<'_> {
    fn user_input(&self) -> bool {
        self.kind == Kind::User || (self.kind == Kind::Image && self.entry.is_some())
    }

    fn assistant(&self) -> bool {
        self.kind == Kind::Assistant
    }

    fn first_ts(&self) -> Option<i128> {
        self.start
    }

    fn last_ts(&self) -> Option<i128> {
        self.end
    }
}

fn row(item: &Item) -> Option<Row<'_>> {
    let kind = match item.kind.as_str() {
        "text" if item.role == "user" => Kind::User,
        "text" => Kind::Assistant,
        "thinking" => Kind::Thinking,
        "notice" => Kind::Notice,
        "image" => Kind::Image,
        "recap" => Kind::Recap,
        _ => return None,
    };
    let timestamp = item.ts.as_deref().and_then(utc_timestamp);
    Some(Row {
        id: Cow::Borrowed(&item.id),
        kind,
        entry: ((kind == Kind::User) || (kind == Kind::Image && item.role == "user" && item.tool_use_id.is_none()))
            .then(|| item.id.split('#').next().unwrap_or(&item.id)),
        queued: item.queued == Some(true),
        supervision: is_supervision(item),
        wake: item.wake == Some(true),
        refusal: item.model_refusal.is_some(),
        interrupt: item.task.is_none() && item.text.as_deref().is_some_and(|text| text.contains("中断")), // i18n-ignore: hub notice
        start: timestamp,
        end: timestamp,
        tools: 0,
        thoughts: 0,
    })
}

fn rows<'a>(items: &'a [Item]) -> Vec<Row<'a>> {
    let mut ordered = Vec::with_capacity(items.len());
    let mut pictures: Vec<&Item> = Vec::new();
    for item in items {
        let picture = item.kind == "image" && item.role == "user" && item.tool_use_id.is_none();
        if picture {
            if pictures.first().is_some_and(|first| first.seq != item.seq) {
                ordered.append(&mut pictures);
            }
            pictures.push(item);
        } else if item.kind == "text"
            && item.role == "user"
            && pictures.first().is_some_and(|first| first.seq == item.seq)
        {
            ordered.push(item);
            ordered.append(&mut pictures);
        } else {
            ordered.append(&mut pictures);
            ordered.push(item);
        }
    }
    ordered.extend(pictures);
    compactions(&mut ordered);
    // Index the visible prefix, after the frozen cut. The last matching result wins even when it has no timestamp.
    let mut results = HashMap::new();
    for item in &ordered {
        if item.kind == "tool_result"
            && let Some(id) = item.tool_use_id.as_deref()
        {
            results.insert(id, item.ts.as_deref());
        }
    }
    let mut rows = Vec::with_capacity(ordered.len());
    let mut tools = Vec::new();
    let mut thinking = Vec::new();
    let flush_thoughts = |rows: &mut Vec<Row<'a>>, tools: &mut Vec<Row<'a>>, thinking: &mut Vec<Row<'a>>| {
        if tools.is_empty() {
            rows.append(thinking);
        } else {
            tools.append(thinking);
        }
    };
    let flush_run = |rows: &mut Vec<Row<'a>>, tools: &mut Vec<Row<'a>>| {
        if tools.is_empty() {
            return;
        }
        rows.push(Row {
            id: Cow::Owned(format!("tools-{}", tools[0].id)),
            kind: Kind::Tool,
            entry: None,
            queued: false,
            supervision: false,
            wake: false,
            refusal: false,
            interrupt: false,
            start: tools.iter().find_map(Row::first_ts),
            end: tools.iter().rev().find_map(Row::last_ts),
            tools: tools.iter().map(|row| row.tools).sum(),
            thoughts: tools.iter().map(|row| row.thoughts).sum::<i64>()
                + tools.iter().filter(|row| row.kind == Kind::Thinking).count() as i64,
        });
        tools.clear();
    };
    for item in ordered {
        match item.kind.as_str() {
            "tool_use" => {
                flush_thoughts(&mut rows, &mut tools, &mut thinking);
                let timestamp = item.ts.as_deref().and_then(utc_timestamp);
                let result_end = item
                    .tool_use_id
                    .as_deref()
                    .and_then(|id| results.get(id).copied().flatten())
                    .and_then(utc_timestamp);
                tools.push(Row {
                    id: Cow::Borrowed(&item.id),
                    kind: Kind::Tool,
                    entry: None,
                    queued: false,
                    supervision: false,
                    wake: false,
                    refusal: false,
                    interrupt: false,
                    start: timestamp,
                    end: result_end.or(timestamp),
                    tools: 1,
                    thoughts: 0,
                });
            }
            "thinking" => {
                if let Some(row) = row(item) {
                    thinking.push(row);
                }
            }
            "fold" => {
                flush_thoughts(&mut rows, &mut tools, &mut thinking);
                let timestamp = item.ts.as_deref().and_then(utc_timestamp);
                tools.push(Row {
                    id: Cow::Borrowed(&item.id),
                    kind: Kind::Tool,
                    entry: None,
                    queued: false,
                    supervision: false,
                    wake: false,
                    refusal: false,
                    interrupt: false,
                    start: timestamp,
                    end: item
                        .fold
                        .as_ref()
                        .and_then(|fold| fold.until.as_deref())
                        .and_then(utc_timestamp)
                        .or(timestamp),
                    tools: item.fold.as_ref().map_or(0, |fold| fold.tools),
                    thoughts: item.fold.as_ref().map_or(0, |fold| fold.thoughts),
                });
            }
            "tool_result" => {
                if item.task.as_ref().is_some_and(|task| task.kind == "agent") && item.wake == Some(true) {
                    flush_thoughts(&mut rows, &mut tools, &mut thinking);
                    flush_run(&mut rows, &mut tools);
                    let timestamp = item.ts.as_deref().and_then(utc_timestamp);
                    rows.push(Row {
                        id: Cow::Borrowed(&item.id),
                        kind: Kind::Notice,
                        entry: None,
                        queued: false,
                        supervision: false,
                        wake: true,
                        refusal: false,
                        interrupt: false,
                        start: timestamp,
                        end: timestamp,
                        tools: 0,
                        thoughts: 0,
                    });
                }
            }
            "image" if item.tool_use_id.is_some() => {}
            _ => {
                flush_thoughts(&mut rows, &mut tools, &mut thinking);
                flush_run(&mut rows, &mut tools);
                rows.extend(row(item));
            }
        }
    }
    flush_thoughts(&mut rows, &mut tools, &mut thinking);
    flush_run(&mut rows, &mut tools);
    rows
}

/// Rows outlive the visit. A row in multiple lists (e.g. the opening wake) needs just one ID and timestamp pair.
#[derive(Default)]
pub(crate) struct Turn<'a> {
    id: &'a str,
    users: Vec<&'a Row<'a>>,
    steps: Vec<&'a Row<'a>>,
    trailing: Vec<&'a Row<'a>>,
    wake: Option<&'a str>,
    ordered: Vec<&'a Row<'a>>,
}

impl Turn<'_> {
    pub(crate) fn owner(&self) -> &str {
        self.users.first().map_or(self.id, |row| &row.id)
    }

    pub(crate) fn ordered_ids(&self) -> impl Iterator<Item = &str> {
        self.ordered.iter().map(|row| row.id.as_ref())
    }

    fn json(mut self) -> Value {
        // The answer participates in timestamps and order, but not in process IDs or counts.
        let start = self.users.iter().chain(&self.steps).find_map(|row| row.start);
        let end = self.steps.iter().chain(&self.trailing).rev().find_map(|row| row.end);
        let answer = self
            .steps
            .iter()
            .rposition(|row| row.assistant())
            .map(|i| self.steps.remove(i));
        let tools = self.steps.iter().map(|row| row.tools).sum::<i64>();
        let thoughts = self.steps.iter().map(|row| row.thoughts).sum::<i64>()
            + self.steps.iter().filter(|row| row.kind == Kind::Thinking).count() as i64;
        let interim = self.steps.iter().filter(|row| row.assistant()).count();

        // Move the finished arrays and timestamps into the object. json! would serialize them all over again.
        let ids = |rows: &[&Row<'_>]| Value::Array(rows.iter().map(|row| Value::from(row.id.as_ref())).collect());
        let mut fields = serde_json::Map::new();
        fields.insert("id".into(), self.id.into());
        fields.insert("user_ids".into(), ids(&self.users));
        fields.insert("process_ids".into(), ids(&self.steps));
        fields.insert("answer_id".into(), answer.map(|row| row.id.as_ref()).into());
        fields.insert("trailing_ids".into(), ids(&self.trailing));
        fields.insert(
            "wake_ids".into(),
            Value::Array(self.wake.into_iter().map(Value::from).collect()),
        );
        // A wake opens its own turn (#9140). Keep the old keys for the corpus.
        fields.insert("has_pending_wake".into(), false.into());
        fields.insert("tail_ids".into(), Value::Array(Vec::new()));
        fields.insert("ordered_ids".into(), ids(&self.ordered));
        fields.insert("tool_count".into(), tools.into());
        fields.insert("thought_count".into(), thoughts.into());
        fields.insert("interim_count".into(), interim.into());
        fields.insert("start".into(), start.and_then(timestamp_text).into());
        fields.insert("end".into(), end.and_then(timestamp_text).into());
        Value::Object(fields)
    }
}

fn part(id: &str) -> i64 {
    id.rsplit_once('#').and_then(|(_, part)| part.parse().ok()).unwrap_or(0)
}

/// Replays one static `lines` input through the row and turn projections. Fixture operation sequences and the rendered
/// `ChatLine` / `TaskIndex` projections are deliberately outside this slice.
pub fn project(input: &Input) -> Value {
    let items = input.frozen.as_ref().map_or(input.items.as_slice(), |frozen| {
        let end = input
            .items
            .iter()
            .position(|item| (item.seq, part(&item.id)) > (frozen.seq, frozen.part))
            .unwrap_or(input.items.len());
        &input.items[..end]
    });
    let mut blocks = Vec::new();
    let _: ControlFlow<()> = visit(items, |turn| {
        blocks.push(turn.json());
        ControlFlow::Continue(())
    });
    Value::Array(blocks)
}

/// Share turn boundaries with leaves that only need the first matching group, not a JSON transcript.
pub(crate) fn visit<B>(items: &[Item], mut emit: impl FnMut(Turn<'_>) -> ControlFlow<B>) -> ControlFlow<B> {
    let rows = rows(items);
    let mut current: Option<Turn<'_>> = None;
    let mut message_entry = None;
    let mut supervision_round = false;
    for row in &rows {
        if row.user_input() {
            let same = current
                .as_ref()
                .and_then(|turn| turn.ordered.last())
                .is_some_and(|last| last.user_input())
                && row.entry == message_entry;
            if !same
                && (!row.queued || row.supervision || supervision_round)
                && let Some(turn) = current.take()
            {
                emit(turn)?;
            }
            let turn = current.get_or_insert_with(|| Turn {
                id: &row.id,
                ..Turn::default()
            });
            turn.users.push(row);
            turn.ordered.push(row);
            if !same {
                supervision_round = row.supervision;
            }
            message_entry = row.entry;
            continue;
        }
        let notice = row.kind == Kind::Notice;
        let wake = notice && !row.refusal && row.wake;
        // A recap closes a turn but is not itself part of this projection. A wake opens a new turn (#9140).
        if (row.kind == Kind::Recap || wake)
            && let Some(turn) = current.take()
        {
            emit(turn)?;
        }
        if row.kind == Kind::Recap {
            continue;
        }
        let trailing = notice && (row.refusal || !wake && row.interrupt && current.is_some());
        let turn = current.get_or_insert_with(|| Turn {
            id: &row.id,
            wake: wake.then_some(&row.id),
            ..Turn::default()
        });
        if trailing {
            turn.trailing.push(row);
        } else {
            turn.steps.push(row);
            turn.ordered.push(row);
        }
    }
    if let Some(turn) = current {
        emit(turn)?;
    }
    ControlFlow::Continue(())
}

/// Answer selection mutation: choosing the first assistant row must disagree with the fixture corpus.
#[doc(hidden)]
pub fn answer_mutation(input: &Input) -> Option<String> {
    let turns = project(input);
    turns
        .as_array()?
        .first()?
        .as_object()?
        .get("ordered_ids")?
        .as_array()?
        .iter()
        .find_map(|id| {
            let id = id.as_str()?;
            input
                .items
                .iter()
                .find(|item| item.id == id && item.kind == "text" && item.role == "assistant")
                .map(|item| item.id.clone())
        })
}

pub(crate) fn timestamp_text(nanoseconds: i128) -> Option<String> {
    let seconds = nanoseconds.div_euclid(1_000_000_000);
    let days = seconds.div_euclid(86_400);
    let time = seconds.rem_euclid(86_400);
    let (year, month, day) = civil_from_days(days);
    // A valid local date can cross the four-digit RFC 3339 year range in UTC.
    if !(0..=9999).contains(&year) {
        return None;
    }
    let fraction = nanoseconds.rem_euclid(1_000_000_000);
    let mut result = String::with_capacity(if fraction == 0 { 20 } else { 30 });
    write!(
        result,
        "{year:04}-{month:02}-{day:02}T{:02}:{:02}:{:02}",
        time / 3600,
        time % 3600 / 60,
        time % 60
    )
    .unwrap();
    if fraction != 0 {
        write!(result, ".{fraction:09}").unwrap();
        while result.ends_with('0') {
            result.pop();
        }
    }
    Some(result + "Z")
}

// Howard Hinnant's inverse civil calendar calculation, with 1970-01-01 as day zero.
fn civil_from_days(days: i128) -> (i128, i128, i128) {
    let days = days + 719_468;
    let era = days.div_euclid(146_097);
    let day_of_era = days - era * 146_097;
    let year_of_era = (day_of_era - day_of_era / 1460 + day_of_era / 36_524 - day_of_era / 146_096) / 365;
    let mut year = year_of_era + era * 400;
    let day_of_year = day_of_era - (365 * year_of_era + year_of_era / 4 - year_of_era / 100);
    let month_prime = (5 * day_of_year + 2) / 153;
    let day = day_of_year - (153 * month_prime + 2) / 5 + 1;
    let month = month_prime + if month_prime < 10 { 3 } else { -9 };
    year += i128::from(month <= 2);
    (year, month, day)
}
