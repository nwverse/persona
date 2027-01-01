//! Shared pages only. Keep client-only screens, action hosts and module-specific
//! meaning of item IDs or state out of the projection.

use super::codec::{Encoding, Path, Query, escape};
use super::{
    ConversationID, ExtensionID, InboxItemID, MachineID, Page, SessionID, SessionView, Subview, TodoID, item_key,
};
use crate::compat::ASSISTANT_PATHS;

fn settings(parts: &[&str], query: &Query) -> Option<Page> {
    let manager = query.get("manager").to_owned();
    let (tab, sub) = match parts {
        [] => (query.get("tab"), String::new()),
        ["sent"] => ("sent", String::new()),
        ["extensions", "-market", market, id] => ("integrations", format!("-market/{market}/{id}")),
        [
            tab @ ("integrations" | "channels" | "connectors" | "sources" | "extensions" | "plugins"),
            tail @ ..,
        ] => (*tab, tail.join("/")),
        _ => return None,
    };
    let (tab, item) = match tab {
        "sent" => ("connectors", "-sent"),
        "plugins" | "extensions" => {
            let value = if !sub.is_empty() {
                &sub
            } else if query.0.iter().any(|(key, _)| key == "extension") {
                query.get("extension")
            } else {
                query.get("plugin")
            };
            ("extensions", value)
        }
        "general" | "appearance" | "messaging" | "persona" | "prompts" | "notifications" | "agents" | "shortcuts"
        | "advanced" | "devices" | "hub" | "managers" | "knowledge" | "avatar" | "labs" => (tab, ""),
        _ => {
            let key = match tab {
                "sources" => Some("state"),
                "integrations" => Some("integration"),
                _ => item_key(tab),
            };
            match key {
                Some(key) => (tab, if sub.is_empty() { query.get(key) } else { sub.as_str() }),
                None => ("", ""),
            }
        }
    };
    Some(Page::Settings {
        tab: tab.into(),
        item: item.into(),
        manager,
    })
}

fn known_kind(kind: &str) -> bool {
    matches!(
        kind,
        "projects" | "topics" | "chats" | "people" | "docs" | "meetings" | "events" | "recordings"
    )
}

fn session(machine: &str, id: &str, query: &Query) -> Page {
    Page::Session {
        machine: MachineID::new(machine),
        session: SessionID::new(id),
        at: query.get("at").into(),
        view: match query.get("view") {
            "chat" => Some(SessionView::Chat),
            "term" => Some(SessionView::Term),
            _ => None,
        },
    }
}

fn extension(extension: &str, ui: &str, query: &Query) -> Page {
    Page::Extension {
        extension: ExtensionID::new(extension),
        ui: ui.into(),
        state: query.get("state").into(),
    }
}

fn terminal(id: &str) -> Page {
    Page::Machine {
        id: MachineID::new(id),
        subview: Some(Subview::Terminal),
        range: String::new(),
    }
}

/// An empty host denotes a hub path, not a legacy app form.
pub(super) fn page(host: &str, path: &Path<'_>, q: &Query) -> Option<Page> {
    let parts: Vec<&str> = path.parts.iter().map(String::as_str).collect();
    if parts.iter().any(|s| s.trim().is_empty()) {
        return None;
    }
    let p = parts.as_slice();
    if !host.is_empty() {
        return match (host, p) {
            ("session", [m, s]) => Some(session(m, s, q)),
            ("task", [id]) => Some(Page::Todo { id: TodoID::new(*id) }),
            ("kb", [kind]) if known_kind(kind) => Some(Page::Knowledge { kind: (*kind).into() }),
            ("kb", [kind, rest @ ..]) if known_kind(kind) => Some(Page::KnowledgeEntry {
                kind: (*kind).into(),
                id: rest.join("/"),
            }),
            ("settings", [_, ..]) => settings(p, q),
            ("extension", [ext, ui]) => Some(extension(ext, ui, q)),
            ("terminal", [id]) if !id.contains(char::is_whitespace) => Some(terminal(id)),
            _ => None,
        };
    }
    Some(match p {
        [] => Page::Persona {},
        [root] if ASSISTANT_PATHS.contains(root) => Page::Persona {},
        [root, "new"] if ASSISTANT_PATHS.contains(root) => Page::PersonaNew {},
        [root, id] if ASSISTANT_PATHS.contains(root) => Page::Conversation {
            id: ConversationID::new(*id),
            machine: MachineID::new(q.get("machine")),
            manager: q.get("manager").into(),
            at: q.get("at").into(),
        },
        ["s", m, s] | ["t", m, _, _, s] => session(m, s, q),
        ["a" | "agents"] => Page::Agents {},
        ["inbox"] => Page::Inbox {},
        ["inbox", id] => Page::InboxItem {
            id: InboxItemID::new(*id),
            manager: q.get("manager").into(),
        },
        ["todos", id] => Page::Todo { id: TodoID::new(*id) },
        ["todos"] if !q.get("id").is_empty() => Page::Todo {
            id: TodoID::new(q.get("id")),
        },
        ["todos"] => Page::Todos {
            view: (q.get("view") == "calendar").then_some("calendar"),
            mode: q.get("mode").into(),
            date: q.get("date").into(),
        },
        ["kb"] => Page::Knowledge { kind: String::new() },
        ["kb", kind] if known_kind(kind) => Page::Knowledge { kind: (*kind).into() },
        ["kb", kind, id] if known_kind(kind) => Page::KnowledgeEntry {
            kind: (*kind).into(),
            id: (*id).into(),
        },
        ["machines"] => Page::Machines {},
        ["machines", id] => Page::Machine {
            id: MachineID::new(*id),
            subview: None,
            range: q.get("range").into(),
        },
        ["machines", id, "terminal"] => terminal(id),
        ["settings", rest @ ..] => return settings(rest, q),
        ["extension" | "plugin", ext, ui] => extension(ext, ui, q),
        _ => return None,
    })
}

/// Desktop's transport allowlist is not the union of fields on a decoded page. Keep
/// duplicates and order, but never forward hub selection, action keys or a fragment.
pub(super) fn desktop(path: &Path<'_>, query: &Query, live: bool) -> String {
    let mut result = String::new();
    escape(&mut result, path.raw, Encoding::DesktopPath);
    let mut sep = '?';
    let mut text = false;
    let mut template = false;
    for (key, value) in &query.0 {
        if value.is_empty() || (live && key == "machine") {
            continue;
        }
        match key.as_str() {
            "at" | "view" | "work" | "machine" | "manager" | "id" | "mode" | "date" | "range" | "tab" | "purpose"
            | "channel" | "extension" | "connector" | "plugin" | "state" => {}
            "text" if !text && path.allows_text && value.encode_utf16().count() <= 8192 => text = true,
            "template"
                if !template
                    && matches!(path.raw, "/settings" | "/settings/")
                    && value.encode_utf16().count() <= 32768 =>
            {
                template = true
            }
            _ => continue,
        }
        result.push(sep);
        result.push_str(key);
        result.push('=');
        escape(&mut result, value, Encoding::Form);
        sep = '&';
    }
    result
}
