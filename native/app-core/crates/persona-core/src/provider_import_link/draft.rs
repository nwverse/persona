//! Only a fully validated provider can reach the draft reader. Match the link
//! contract's projection, not the wizard or the general shell/config paste parser.

use serde::Serialize;

use super::validate::{Endpoint, Provider};
use super::{Api, Method, Note, NoteCode, Protocol, ProviderKind};

#[derive(Serialize)]
enum Format {
    #[serde(rename = "link")]
    Link,
    #[serde(rename = "")]
    Unrecognized,
}

#[derive(Serialize)]
enum Auth {
    #[serde(rename = "bearer")]
    Bearer,
    #[serde(rename = "")]
    Unspecified,
}

#[derive(Serialize)]
struct Draft {
    kind: ProviderKind,
    api: Api,
    base_url: String,
    display_name: String,
    auth: Auth,
    api_key: String,
    model: String,
    models: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    notes: Vec<Note>,
}

#[derive(Serialize)]
pub(super) struct Import {
    format: Format,
    drafts: Vec<Draft>,
    notes: Vec<Note>,
}

impl Import {
    pub(super) fn refused(note: Note) -> Self {
        let format = if note.code == NoteCode::Unrecognized {
            Format::Unrecognized
        } else {
            Format::Link
        };
        Self {
            format,
            drafts: Vec::new(),
            notes: vec![note],
        }
    }
}

fn shell_expands(value: &str) -> bool {
    value.contains(['$', '`']) || value.starts_with('~')
}

fn base_url(endpoint: &Endpoint<'_>) -> String {
    let base = endpoint.base.trim_end_matches('/');
    if endpoint.protocol != Protocol::Messages {
        return base.to_owned();
    }
    // Strip a pasted /v1/messages or repeated /v1 from the path only. A host
    // named v1 and a bare deployment prefix ending in /messages are not paths to trim.
    let start = base.find("://").map_or(0, |i| i + 3);
    let Some(slash) = base[start..].find('/') else {
        return base.to_owned();
    };
    let (root, mut path) = base.split_at(start + slash);
    if let Some(rest) = path
        .strip_suffix("/messages")
        .map(|p| p.trim_end_matches('/'))
        .filter(|p| p.ends_with("/v1"))
    {
        path = rest;
    }
    while let Some(rest) = path.strip_suffix("/v1") {
        path = rest.trim_end_matches('/');
    }
    format!("{root}{path}")
}

fn other_endpoint(protocol: Protocol) -> Note {
    let name = match protocol {
        Protocol::Chat => "openai-chat",
        Protocol::Responses => "openai-responses",
        Protocol::Messages => "anthropic-messages",
        Protocol::Google => "google-generative-ai",
    };
    Note::named(NoteCode::CindyEndpoint, name)
}

pub(super) fn convert(provider: Provider<'_>) -> Import {
    use NoteCode::*;
    use Provider::*;
    let (name, method, key, endpoints) = match provider {
        Builtin => return Import::refused(Note::named(CindyKind, "builtin")),
        Preset => return Import::refused(Note::named(CindyKind, "preset")),
        Custom {
            method: Method::OAuth, ..
        } => return Import::refused(Note::named(CindyAuth, "oauth")),
        Custom {
            name,
            method,
            key,
            endpoints,
        } => (name, method, key, endpoints),
    };
    // The priority scores settle competition, not the draft. Messages wins,
    // otherwise use the first direct API in wire order.
    let Some(pick) = endpoints
        .iter()
        .position(|ep| ep.protocol == Protocol::Messages)
        .or_else(|| {
            endpoints
                .iter()
                .position(|ep| matches!(ep.protocol, Protocol::Chat | Protocol::Responses))
        })
    else {
        return Import::refused(other_endpoint(Protocol::Google));
    };
    let e = &endpoints[pick];
    if shell_expands(e.base) {
        // The paste reader names the validated provider, never the rejected URL or key.
        let safe_name = !super::validate::secret_like(name)
            && !name.contains("://")
            && !key
                .into_iter()
                .chain(endpoints.iter().filter_map(|ep| ep.key))
                .any(|k| name.contains(k.trim()));
        return Import::refused(Note::named(UrlShell, if safe_name { name } else { "" }));
    }
    let (kind, api, mut auth) = match e.protocol {
        Protocol::Messages => (ProviderKind::Launcher, Api::Messages, Auth::Unspecified),
        Protocol::Chat => (ProviderKind::Api, Api::Chat, Auth::Bearer),
        Protocol::Responses => (ProviderKind::Api, Api::Responses, Auth::Bearer),
        Protocol::Google => return Import::refused(other_endpoint(Protocol::Google)),
    };
    let mut notes = Vec::new();
    if e.unreadable_header {
        notes.push(Note::new(HeaderUnreadable));
    }
    if e.has_path {
        notes.push(Note::new(CindyRequestPath));
    }
    let mut api_key = "";
    if method == Method::None {
        auth = Auth::Unspecified;
        notes.push(Note::named(CindyAuth, "none"));
    } else if key.is_some() || endpoints.iter().any(|ep| ep.key.is_some()) {
        let value = e.key.or(key).unwrap_or_default().trim();
        if shell_expands(value) {
            notes.push(Note::new(KeyShell));
        } else if value.is_empty() || value.chars().any(|c| c.is_whitespace() || c.is_control()) {
            notes.push(Note::new(NoKey));
        } else {
            api_key = value;
        }
    }
    for (i, other) in endpoints.iter().enumerate() {
        if i != pick {
            let note = other_endpoint(other.protocol);
            if !notes.contains(&note) {
                notes.push(note);
            }
        }
    }
    let draft = Draft {
        kind,
        api,
        auth,
        base_url: base_url(e),
        display_name: name.into(),
        api_key: api_key.into(),
        model: e.models.first().copied().unwrap_or_default().into(),
        models: e.models.iter().copied().map(String::from).collect(),
        notes,
    };
    Import {
        format: Format::Link,
        drafts: vec![draft],
        notes: Vec::new(),
    }
}
