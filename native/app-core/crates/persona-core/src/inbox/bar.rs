//! Transient section choice over the same filtered rows as the Inbox list.

use serde::{Deserialize, Serialize};

use super::Section;
use super::list::{Filter, Snapshot};
use crate::projection_input::Record;

#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case", try_from = "String")]
enum Choice {
    All,
    #[serde(untagged)]
    Section(Section),
}

impl TryFrom<String> for Choice {
    type Error = &'static str;

    fn try_from(value: String) -> Result<Self, Self::Error> {
        if value == "all" {
            Ok(Self::All)
        } else {
            Section::try_from(value).map(Self::Section)
        }
    }
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Mode {
    #[serde(flatten)]
    filter: Filter,
    chosen: Choice,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Tone {
    Needs,
    Neutral,
}

#[derive(Serialize)]
struct Entry {
    id: Choice,
    count: Option<usize>,
    tone: Option<Tone>,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Empty {
    Section,
    Filtered,
    NoMatch,
    CaughtUp,
}

#[derive(Serialize)]
pub(super) struct Bar {
    bar: Vec<Entry>,
    shown_sections: Vec<Section>,
    empty: Option<Empty>,
}

impl Snapshot<Mode> {
    pub(super) fn bar(&self) -> Result<Bar, &'static str> {
        let filter = &self.settings.filter;
        let rows = self.select(filter)?;
        let chosen = self.settings.chosen;
        let days = !filter.filtered() && !filter.searching() && self.done_days_total.unwrap_or_default() > 0;
        let mut bar = Vec::new();
        let mut shown_sections = Vec::new();
        let mut any_open = false;
        for section in Section::ORDER {
            let id = Choice::Section(section);
            let count = rows.count(section);
            let open = section != Section::Done;
            any_open |= open && count > 0;
            let has_days = section == Section::Done && days;
            if section == Section::Action || chosen == id || count > 0 || has_days {
                let tone = match section {
                    Section::Action => Some(Tone::Needs),
                    Section::Working | Section::Fyi | Section::Noise => Some(Tone::Neutral),
                    Section::Done => None,
                };
                bar.push(Entry {
                    id,
                    count: open.then_some(count),
                    tone,
                });
            }
            // Day counts alone can open Done, but All stacks only rows in this snapshot.
            if (chosen == id && (count > 0 || has_days)) || (chosen == Choice::All && count > 0) {
                shown_sections.push(section);
            }
        }
        bar.push(Entry {
            id: Choice::All,
            count: None,
            tone: None,
        });

        // Only an open row clears All's empty state, even when Done is shown below it.
        let empty = match chosen {
            Choice::All if any_open => None,
            Choice::Section(_) if !shown_sections.is_empty() => None,
            Choice::Section(section) if section != Section::Done && any_open => Some(Empty::Section),
            _ if filter.filtered() => Some(Empty::Filtered),
            _ if filter.searching() => Some(Empty::NoMatch),
            Choice::Section(Section::Done) => Some(Empty::Section),
            _ => Some(Empty::CaughtUp),
        };
        Ok(Bar {
            bar,
            shown_sections,
            empty,
        })
    }
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Search {
    start: Record<Start>,
    steps: Vec<Step>,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Start {
    chosen: Choice,
    // The initial state always names the saved slot; null means no choice is held.
    #[serde(deserialize_with = "Option::deserialize")]
    saved: Option<Choice>,
    query: String,
}

#[derive(Debug, Deserialize)]
#[serde(rename_all = "snake_case")]
enum Step {
    Query(String),
    Pick(Choice),
    Enter(String),
}

#[derive(Clone, Copy, Serialize)]
pub(super) struct Selection {
    chosen: Choice,
    saved: Option<Choice>,
}

impl Search {
    pub(super) fn replay(&self) -> Vec<Selection> {
        let action = Choice::Section(Section::Action);
        let mut state = Selection {
            chosen: self.start.chosen,
            saved: self.start.saved,
        };
        let mut searching = !self.start.query.is_empty();
        let mut after = Vec::with_capacity(self.steps.len());
        for step in &self.steps {
            match step {
                Step::Pick(choice) => state.chosen = *choice,
                Step::Enter(text) => {
                    searching = !text.is_empty();
                    state.chosen = if searching { Choice::All } else { action };
                    state.saved = searching.then_some(action);
                }
                Step::Query(text) => {
                    let now = !text.is_empty();
                    if !searching && now {
                        state.saved = Some(state.chosen);
                        state.chosen = Choice::All;
                    } else if searching && !now {
                        state.chosen = state.saved.take().unwrap_or(action);
                    }
                    searching = now;
                }
            }
            after.push(state);
        }
        after
    }
}
