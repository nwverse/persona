//! Shared pages only. Keep client-only screens, action hosts and module-specific
//! meaning of item IDs or state out of the projection.

use super::codec::{Encoding, Path, Query, escape};
use super::{
    ConversationID, ExtensionID, InboxItemID, KnowledgeKind, MachineID, Page, SessionID, SessionView, SettingsOwner,
    SettingsTab, Subview, TodoID,
};
use crate::compat::ASSISTANT_PATHS;

fn split_owner(raw: &str) -> (&str, Option<&str>) {
    match raw.split_once('@') {
        Some((id, owner)) if !id.is_empty() => (id, (!owner.is_empty()).then_some(owner)),
        _ => (raw, None),
    }
}

fn source_item(id: &str) -> bool {
    id == "-sources" || id.starts_with("-sources:")
}

// A source state in an integration belongs to a second codec, not the outer path decoder.
// Keep its escapes and any trailing separator. A legacy sources state is instead decoded.
fn settings_sub(tab: &SettingsTab, tail: &str, owner: Option<&str>) -> Option<String> {
    if *tab == SettingsTab::Sources {
        return Path::component(tail);
    }
    let (first, rest) = tail.split_at(tail.find('/').unwrap_or(tail.len()));
    let first = Path::component(first)?;
    let mut sub = if *tab == SettingsTab::Integrations && source_item(split_owner(&first).0) {
        let mut sub = first;
        escape(&mut sub, rest, Encoding::DesktopPath);
        sub
    } else {
        Path::component(tail.trim_end_matches('/'))?
    };
    if let Some(owner) = owner {
        // The owner on a detail wins over the list default. Only these reserved
        // items can carry one; for markets and channels it goes on the nested ID.
        let detail = if let Some(market) = sub.strip_prefix("-market/") {
            market.split_once('/').map_or("", |(_, detail)| detail)
        } else {
            sub.strip_prefix("-channels/").unwrap_or(&sub)
        };
        let item = detail.split('/').next()?;
        if !item.is_empty()
            && (!item.starts_with('-') || item == "-sent" || source_item(item))
            && split_owner(item).1.is_none()
        {
            let end = sub.len() - detail.len() + item.len();
            sub.insert_str(end, &format!("@{owner}"));
        }
    }
    Some(sub)
}

fn settings(parts: &[&str], raw: &str, query: &Query) -> Option<Page> {
    let (tab, sub, owner) = if let [head, ..] = parts {
        let (raw_head, tail) = raw.split_once('/').unwrap_or((raw, ""));
        if raw_head.is_empty() {
            return None;
        }
        let (id, owner) = split_owner(head);
        let tab = match SettingsTab::parse(id) {
            SettingsTab::Sent if *head == id && parts.len() == 1 => SettingsTab::Sent,
            SettingsTab::Plugins if *head == id => SettingsTab::Extensions,
            // Older pushes used the extensions path for a market item. Web redirects
            // that route after parsing it; native readers return its canonical tab.
            SettingsTab::Extensions if *head == id && matches!(parts, [_, "-market", _, _]) => {
                SettingsTab::Integrations
            }
            tab if tab.is_integration() => tab,
            _ => return None,
        };
        let sub = settings_sub(&tab, tail, owner)?;
        (tab, sub, owner)
    } else {
        (SettingsTab::parse(query.get("tab")), String::new(), None)
    };
    let (tab, item) = match tab {
        SettingsTab::Sent => (SettingsTab::Connectors, "-sent".to_owned()),
        SettingsTab::Unknown(_) => (SettingsTab::Root, String::new()),
        tab => {
            let tab = if tab == SettingsTab::Plugins {
                SettingsTab::Extensions
            } else {
                tab
            };
            let item = if !sub.is_empty() {
                sub
            } else if tab == SettingsTab::Extensions && !query.0.iter().any(|(key, _)| key == "extension") {
                query.get("plugin").to_owned()
            } else {
                tab.read_key().map_or_else(String::new, |key| query.get(key).to_owned())
            };
            (tab, item)
        }
    };
    // Web keeps the first two distinct, nonempty owners in query-then-path order
    // so a conflicting source owner cannot silently replace the requested manager.
    let mut owners = query
        .0
        .iter()
        .filter(|(k, v)| k == "manager" && !v.is_empty())
        .map(|(_, v)| v.as_str())
        .chain(owner);
    let manager = owners.next();
    let other = if tab.is_integration() {
        owners.find(|v| Some(*v) != manager)
    } else {
        None
    };
    Some(Page::Settings {
        tab,
        item,
        manager: manager.map(|id| SettingsOwner(id.to_owned())),
        other_manager: other.map(|id| SettingsOwner(id.to_owned())),
    })
}

fn knowledge(kind: &str, rest: &[&str]) -> Option<Page> {
    let kind = KnowledgeKind::parse(kind);
    kind.segment().ok()?;
    Some(if rest.is_empty() {
        Page::Knowledge { kind }
    } else {
        Page::KnowledgeEntry {
            kind,
            id: rest.join("/"),
        }
    })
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
    let p = parts.as_slice();
    // A Settings subroute is opaque state, not a sequence of nonblank IDs. It may
    // include encoded whitespace. Path::parse has already checked every component.
    match (host, p) {
        ("settings", [_, ..]) => return settings(p, path.raw.strip_prefix('/')?, q),
        ("", ["settings"]) => return settings(&[], "", q),
        ("", ["settings", rest @ ..]) => return settings(rest, path.raw.strip_prefix("/settings/")?, q),
        _ => (),
    }
    if parts.iter().any(|s| s.trim().is_empty()) {
        return None;
    }
    if !host.is_empty() {
        return match (host, p) {
            ("session", [m, s]) => Some(session(m, s, q)),
            ("task", [id]) => Some(Page::Todo { id: TodoID::new(*id) }),
            ("kb", [kind, rest @ ..]) => knowledge(kind, rest),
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
        ["kb"] => Page::Knowledge {
            kind: KnowledgeKind::Root,
        },
        ["kb", kind, rest @ ..] if rest.len() <= 1 => return knowledge(kind, rest),
        ["machines"] => Page::Machines {},
        ["machines", id] => Page::Machine {
            id: MachineID::new(*id),
            subview: None,
            range: q.get("range").into(),
        },
        ["machines", id, "terminal"] => terminal(id),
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
