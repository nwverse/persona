//! The shared page-link contract. One request contains decoded page fields or a URL and
//! the caller's paired profiles. No navigation, pairing or other action takes place here.

#![forbid(unsafe_code)]

pub(crate) mod codec;
mod parse;
mod route;
mod vocabulary;

use std::collections::BTreeSet;

use serde::{Deserialize, Serialize};

use crate::ids_wire::{ConversationID, ExtensionID, HubID, InboxItemID, MachineID, SessionID, TodoID};
use crate::projection_input::Record;
use codec::{Encoding, escape};
use vocabulary::{KnowledgeKind, SettingsTab};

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
        #[serde(default, skip_serializing_if = "KnowledgeKind::is_root")]
        kind: KnowledgeKind,
    },
    KnowledgeEntry {
        kind: KnowledgeKind,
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
        #[serde(default, skip_serializing_if = "SettingsTab::is_root")]
        tab: SettingsTab,
        #[serde(default, skip_serializing_if = "String::is_empty")]
        item: String,
        #[serde(skip_deserializing, skip_serializing_if = "Option::is_none")]
        manager: Option<SettingsOwner>,
        #[serde(skip_deserializing, skip_serializing_if = "Option::is_none", rename = "otherManager")]
        other_manager: Option<SettingsOwner>,
    },
    Extension {
        extension: ExtensionID,
        ui: String,
        #[serde(default, skip_serializing_if = "String::is_empty")]
        state: String,
    },
}

#[derive(Debug, Serialize)]
#[serde(transparent)]
struct SettingsOwner(String);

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

fn path(root: &str, segments: &[&str], pairs: &[(&str, &str)]) -> Result<String, &'static str> {
    // Link summaries build a path for every retained row. Reserve the ordinary
    // segment bytes and separators together; escapes and queries can grow it.
    let mut result = String::with_capacity(root.len() + segments.iter().map(|s| 1 + s.len()).sum::<usize>());
    result.push_str(root);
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

/// A Persona Link item uses the same escaped session path as a page link, without a scroll target.
pub(crate) fn session_path(machine: &MachineID, session: &SessionID, at: &str) -> Result<String, &'static str> {
    path("/s", &[machine.as_str(), session.as_str()], &[("at", at)])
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
        } => session_path(machine, session, at),
        Page::Agents {} => Ok("/agents".into()),
        Page::Inbox {} => Ok("/inbox".into()),
        Page::InboxItem { id, manager } => path("/inbox", &[id.as_str()], &[("manager", manager)]),
        Page::Todos { .. } => Ok("/todos".into()),
        Page::Todo { id } => path("/todos", &[id.as_str()], &[]),
        Page::Knowledge {
            kind: KnowledgeKind::Root,
        } => Ok("/kb".into()),
        Page::Knowledge { kind } => path("/kb", &[kind.segment()?], &[]),
        Page::KnowledgeEntry { kind, id } => path("/kb", &[kind.segment()?, id], &[]),
        Page::Machines {} => Ok("/machines".into()),
        Page::Machine {
            id,
            subview: Some(Subview::Terminal),
            ..
        } => path("/machines", &[id.as_str(), "terminal"], &[]),
        Page::Machine { id, .. } => path("/machines", &[id.as_str()], &[]),
        Page::Settings { tab, item, .. } => path(
            "/settings",
            &[],
            &[("tab", tab.as_str()), (tab.write_key().unwrap_or(""), item)],
        ),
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
                if id.trim().is_empty() || id.chars().any(char::is_control) || (hubs.len() > 1 && !seen.insert(id)) {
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

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn knowledge_pages_retain_unknown_kinds_without_promoting_them() {
        for (name, id) in [("knowledge", None), ("knowledge-entry", Some("entry"))] {
            let mut wire = json!({"page":name,"kind":"Future/Kind"});
            if let Some(id) = id {
                wire["id"] = json!(id);
            }
            let page: Page = serde_json::from_value(wire.clone()).unwrap();
            match &page {
                Page::Knowledge { kind } | Page::KnowledgeEntry { kind, .. } => {
                    assert_eq!(*kind, KnowledgeKind::Unknown("Future/Kind".into()));
                }
                _ => panic!("not a knowledge page"),
            }
            assert_eq!(serde_json::to_value(&page).unwrap(), wire);
            assert!(build(&page).is_err());
        }
    }

    #[test]
    fn settings_unknown_is_not_an_alias_or_an_item_tab() {
        let wire = json!({"page":"settings","tab":"Connectors@work","item":"ignored"});
        let page: Page = serde_json::from_value(wire.clone()).unwrap();
        let Page::Settings { tab, .. } = &page else {
            panic!("not Settings")
        };
        assert_eq!(*tab, SettingsTab::Unknown("Connectors@work".into()));
        assert_eq!(serde_json::to_value(&page).unwrap(), wire);
        assert_eq!(build(&page).unwrap(), "/settings?tab=Connectors%40work");
    }
}
