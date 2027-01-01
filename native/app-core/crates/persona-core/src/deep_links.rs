//! The shared page-link contract. One request contains decoded page fields or a URL and
//! the caller's paired profiles. No navigation, pairing or other action takes place here.

#![forbid(unsafe_code)]

mod codec;
mod parse;
mod route;

use std::collections::BTreeSet;

use serde::{Deserialize, Serialize};

use crate::ids_wire::{ConversationID, ExtensionID, HubID, InboxItemID, MachineID, SessionID, TodoID};
use crate::projection_input::Record;
use codec::{Encoding, escape};

#[derive(Debug, Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Request>);

#[derive(Debug, Deserialize)]
#[serde(tag = "operation", rename_all = "lowercase", deny_unknown_fields)]
enum Request {
    Build {
        page: Record<Page>,
    },
    Links {
        base: String,
        page: Record<Page>,
    },
    Parse {
        url: String,
        hubs: Vec<Record<Hub>>,
        #[serde(default)]
        desktop: bool,
    },
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Hub {
    id: HubID,
    addresses: Vec<String>,
}

// The hub writes a subset of the state the clients read. In particular it never writes
// prefilled text. Do not accept an output page's hub, view hints or a fixture expectation
// as instructions to the writer. Empty struct variants also reject unexpected fields.
#[derive(Debug, Deserialize, Serialize)]
#[serde(tag = "page", rename_all = "kebab-case", deny_unknown_fields)]
enum Page {
    Persona {},
    PersonaNew {},
    Conversation {
        id: ConversationID,
        #[serde(default, skip_serializing_if = "empty_machine")]
        machine: MachineID,
        #[serde(default, skip_serializing_if = "String::is_empty")]
        manager: String,
        #[serde(default, skip_serializing_if = "String::is_empty")]
        at: String,
    },
    Session {
        machine: MachineID,
        session: SessionID,
        #[serde(default, skip_serializing_if = "String::is_empty")]
        at: String,
        #[serde(skip_deserializing, skip_serializing_if = "Option::is_none")]
        view: Option<SessionView>,
    },
    Agents {},
    Inbox {},
    InboxItem {
        id: InboxItemID,
        #[serde(default, skip_serializing_if = "String::is_empty")]
        manager: String,
    },
    Todos {
        #[serde(skip_deserializing, skip_serializing_if = "Option::is_none")]
        view: Option<&'static str>,
        #[serde(skip_deserializing, skip_serializing_if = "String::is_empty")]
        mode: String,
        #[serde(skip_deserializing, skip_serializing_if = "String::is_empty")]
        date: String,
    },
    Todo {
        id: TodoID,
    },
    Knowledge {
        #[serde(default, skip_serializing_if = "String::is_empty")]
        kind: String,
    },
    KnowledgeEntry {
        kind: String,
        id: String,
    },
    Machines {},
    Machine {
        id: MachineID,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        subview: Option<Subview>,
        #[serde(skip_deserializing, skip_serializing_if = "String::is_empty")]
        range: String,
    },
    Settings {
        #[serde(default, skip_serializing_if = "String::is_empty")]
        tab: String,
        #[serde(default, skip_serializing_if = "String::is_empty")]
        item: String,
        #[serde(skip_deserializing, skip_serializing_if = "String::is_empty")]
        manager: String,
    },
    Extension {
        extension: ExtensionID,
        ui: String,
        #[serde(default, skip_serializing_if = "String::is_empty")]
        state: String,
    },
}

fn empty_machine(id: &MachineID) -> bool {
    id.as_str().is_empty()
}

#[derive(Debug, Deserialize, Serialize)]
#[serde(rename_all = "lowercase")]
enum Subview {
    Terminal,
}

#[derive(Debug, Serialize)]
#[serde(rename_all = "lowercase")]
enum SessionView {
    Chat,
    Term,
}

// server/internal/deeplink.Settings writes just these four. Clients can also *read*
// state for sources and integration for integrations (see route::settings).
fn item_key(tab: &str) -> Option<&'static str> {
    match tab {
        "models" => Some("purpose"),
        "channels" => Some("channel"),
        "connectors" => Some("connector"),
        "extensions" => Some("extension"),
        _ => None,
    }
}

fn path(root: &str, segments: &[&str], pairs: &[(&str, &str)]) -> Result<String, &'static str> {
    let mut result = root.to_owned();
    for &segment in segments {
        if segment.trim().is_empty() || matches!(segment, "." | "..") {
            return Err("deep_links: missing or invalid path segment");
        }
        result.push('/');
        escape(&mut result, segment, Encoding::Segment);
    }
    let mut sep = '?';
    for &(key, value) in pairs {
        if !key.is_empty() && !value.is_empty() {
            result.push(sep);
            result.push_str(key);
            result.push('=');
            escape(&mut result, value, Encoding::Query);
            sep = '&';
        }
    }
    Ok(result)
}

fn build(page: &Page) -> Result<String, &'static str> {
    match page {
        Page::Persona {} => Ok("/persona".into()),
        Page::PersonaNew {} => Ok("/persona/new".into()),
        Page::Conversation {
            id,
            machine,
            manager,
            at,
        } => path(
            "/persona",
            &[id.as_str()],
            &[("machine", machine.as_str()), ("manager", manager), ("at", at)],
        ),
        Page::Session {
            machine, session, at, ..
        } => path("/s", &[machine.as_str(), session.as_str()], &[("at", at)]),
        Page::Agents {} => Ok("/agents".into()),
        Page::Inbox {} => Ok("/inbox".into()),
        Page::InboxItem { id, manager } => path("/inbox", &[id.as_str()], &[("manager", manager)]),
        Page::Todos { .. } => Ok("/todos".into()),
        Page::Todo { id } => path("/todos", &[id.as_str()], &[]),
        Page::Knowledge { kind } if kind.is_empty() => Ok("/kb".into()),
        Page::Knowledge { kind } => path("/kb", &[kind], &[]),
        Page::KnowledgeEntry { kind, id } => path("/kb", &[kind, id], &[]),
        Page::Machines {} => Ok("/machines".into()),
        Page::Machine {
            id,
            subview: Some(Subview::Terminal),
            ..
        } => path("/machines", &[id.as_str(), "terminal"], &[]),
        Page::Machine { id, .. } => path("/machines", &[id.as_str()], &[]),
        Page::Settings { tab, item, .. } => {
            path("/settings", &[], &[("tab", tab), (item_key(tab).unwrap_or(""), item)])
        }
        Page::Extension { extension, ui, state } => path("/extension", &[extension.as_str(), ui], &[("state", state)]),
    }
}

#[derive(Serialize)]
#[serde(untagged)]
enum Output {
    Path { path: String },
    Links { web: String, app: String },
    Parsed(parse::Parsed),
}

/// A refused URL is a successful projection with `page: null` and a reason. Invalid
/// requests (including non-object records and unknown fields) never produce a route.
pub fn project(input: &Input) -> Result<impl Serialize, &'static str> {
    Ok(match &*input.0 {
        Request::Build { page } => Output::Path { path: build(page)? },
        Request::Links { base, page } => {
            let path = build(page)?;
            let base = base.trim_end_matches('/');
            let web = if base.is_empty() {
                String::new()
            } else {
                if !parse::valid_web_base(base) {
                    return Err("deep_links: invalid public address");
                }
                format!("{base}{path}")
            };
            Output::Links {
                web,
                app: format!("persona://open{path}"),
            }
        }
        Request::Parse { url, hubs, desktop } => {
            let mut seen = BTreeSet::new();
            for hub in hubs {
                let id = hub.id.as_str();
                if id.trim().is_empty() || id.chars().any(char::is_control) || !seen.insert(id) {
                    return Err("deep_links: invalid hub inventory");
                }
            }
            Output::Parsed(parse::parse(url, hubs, *desktop))
        }
    })
}

/// All native boundaries use the same decoder. Never echo a URL or its query in an error.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input = serde_json::from_str(json).map_err(|_| "deep_links: invalid input")?;
    serde_json::to_string(&project(&input)?).map_err(|_| "deep_links: invalid result")
}
