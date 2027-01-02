//! Mirror the copy dialog, including JSON.stringify insertion order. A map (even a
//! sorted one) would change the compact payload bytes and thus the fragment.

use std::collections::BTreeSet;

use serde::{Deserialize, Serialize};
use serde_json::{Value, value::RawValue};

use super::{
    Api, Effort, INVALID, LinkKind, MAX_ID, MAX_KEY, MAX_MODELS, MAX_NAME, MAX_URL, Method, Protocol, ProviderKind,
    codec, trim, units,
};
use crate::agent_names::AgentKind;
use crate::projection_input::{Record, Text, optional_word, record, web_whitespace};

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct CopyRequest<'a> {
    #[serde(borrow)]
    provider: Record<Provider<'a>>,
    // Only a separately pasted key can enter the link, never anything stored on the provider.
    key: Option<String>,
}

#[derive(Deserialize)]
struct Provider<'a> {
    name: String,
    display_name: Option<String>,
    driver: Option<Record<Driver>>,
    source: Option<String>,
    #[serde(default, deserialize_with = "optional_word")]
    kind: Option<ProviderKind>,
    agent: Option<String>,
    #[serde(default, deserialize_with = "optional_word")]
    api: Option<Api>,
    base_url: Option<String>,
    model: Option<String>,
    #[serde(borrow)]
    models: Option<Vec<Record<Model<'a>>>>,
}

#[derive(Deserialize)]
struct Driver {
    family: Option<String>,
    runtime_id: Option<String>,
    aliases: Option<Vec<String>>,
    display_name: Option<String>,
}

fn driver_key(name: &str) -> String {
    name.to_lowercase()
        .chars()
        .filter(|&c| !web_whitespace(c) && !matches!(c, '.' | '-' | '_'))
        .collect()
}

impl Provider<'_> {
    fn protocol(&self) -> Option<Protocol> {
        if !crate::compat::message_namespaces().contains(&self.source.as_deref()?) {
            return None;
        }
        match self.kind {
            Some(ProviderKind::Api) => match self.api {
                Some(Api::Chat) => Some(Protocol::Chat),
                Some(Api::Responses) => Some(Protocol::Responses),
                _ => None,
            },
            None | Some(ProviderKind::Launcher) if matches!(self.agent.as_deref(), None | Some("" | "claude")) => {
                Some(Protocol::Messages)
            }
            _ => None,
        }
    }

    // providerTitle with the driver snapshot supplied by the caller, never a global registry.
    fn title(&self) -> &str {
        let display = self.display_name.as_deref().map(trim).filter(|s| !s.is_empty());
        let key = driver_key(&self.name);
        if matches!(key.as_str(), "traex" | "traecli") {
            let name = display.unwrap_or(&self.name);
            return match AgentKind::parse(name) {
                cli @ (AgentKind::TraeX | AgentKind::TraeCli) => cli.name(),
                _ => name,
            };
        }
        let driver = self.driver.as_ref().and_then(|d| {
            let matches = d
                .family
                .iter()
                .chain(&d.runtime_id)
                .chain(d.aliases.iter().flatten())
                .any(|id| driver_key(id) == key);
            d.display_name
                .as_deref()
                .map(trim)
                .filter(|s| matches && !key.is_empty() && !s.is_empty())
        });
        let canonical = driver.or_else(|| match self.name.as_str() {
            "claude-desktop" => Some("Claude Desktop"),
            "codex-app" => Some("Codex App"),
            "agy" => Some("Antigravity CLI"),
            "claude" | "codex" | "omp" | "cursor" | "gemini" => Some(AgentKind::parse(&self.name).name()),
            _ => None,
        });
        if let Some(d) = display {
            let lower = d.to_lowercase();
            if lower != self.name.to_lowercase() && canonical.is_none_or(|c| lower != c.to_lowercase()) {
                return d;
            }
        }
        canonical.or(display).unwrap_or(&self.name)
    }

    fn models(&self) -> Vec<LinkModel<'_>> {
        let list = self.models.as_deref().unwrap_or_default();
        let default = self.model.as_deref().map(trim).filter(|id| !id.is_empty());
        let first = default.map(|id| (id, list.iter().find(|m| trim(&m.id) == id)));
        let mut seen = BTreeSet::new();
        let mut models = Vec::with_capacity((list.len() + usize::from(first.is_some())).min(MAX_MODELS + 1));
        models.extend(
            first
                .into_iter()
                .chain(list.iter().map(|m| (trim(&m.id), Some(m))))
                .filter(|(id, _)| !id.is_empty() && units(id) <= MAX_ID && seen.insert(*id))
                .take(MAX_MODELS + 1)
                .map(|(id, model)| model.map_or(LinkModel::Id(id), |m| m.describe(id))),
        );
        models
    }
}

#[derive(Deserialize)]
struct Model<'a> {
    #[serde(borrow)]
    id: std::borrow::Cow<'a, str>,
    #[serde(borrow)]
    name: Option<Text<'a>>,
    context_window: Option<Value>,
    max_output_tokens: Option<Value>,
    image_input: Option<bool>,
    tool_calls: Option<bool>,
    efforts: Option<Vec<EffortWord>>,
    #[serde(default, deserialize_with = "optional_word")]
    default_effort: Option<Effort>,
    no_effort: Option<bool>,
}

#[derive(Deserialize)]
#[serde(transparent)]
struct EffortWord(#[serde(deserialize_with = "crate::projection_input::word")] Effort);

fn count(number: Option<&Value>) -> Option<u64> {
    let f = number?.as_f64()?;
    (f.fract() == 0. && f > 0. && f <= 9_007_199_254_740_991.).then_some(f as u64)
}

impl Model<'_> {
    fn describe<'a>(&'a self, id: &'a str) -> LinkModel<'a> {
        let name = self
            .name
            .as_ref()
            .map(|s| trim(&s.0))
            .filter(|s| !s.is_empty() && *s != id && units(s) <= MAX_ID);
        let mut efforts = Vec::new();
        for &EffortWord(e) in self.efforts.iter().flatten() {
            if e != Effort::Unknown && !efforts.contains(&e) {
                efforts.push(e);
            }
        }
        let context_window = count(self.context_window.as_ref());
        let max_output_tokens = count(self.max_output_tokens.as_ref());
        let reasoning = if !efforts.is_empty() {
            Some(true)
        } else {
            self.no_effort.filter(|b| *b).map(|_| false)
        };
        if name.is_none()
            && context_window.is_none()
            && max_output_tokens.is_none()
            && self.image_input.is_none()
            && self.tool_calls.is_none()
            && reasoning.is_none()
        {
            return LinkModel::Id(id);
        }
        LinkModel::Metadata {
            id,
            name,
            context_window,
            max_output_tokens,
            supports_image_input: self.image_input,
            supports_tool_calls: self.tool_calls,
            reasoning,
            reasoning_default_effort: self.default_effort.filter(|e| efforts.contains(e)),
            reasoning_efforts: efforts,
        }
    }
}

#[derive(Serialize)]
#[serde(untagged, rename_all_fields = "camelCase")]
enum LinkModel<'a> {
    Id(&'a str),
    Metadata {
        id: &'a str,
        #[serde(skip_serializing_if = "Option::is_none")]
        name: Option<&'a str>,
        #[serde(skip_serializing_if = "Option::is_none")]
        context_window: Option<u64>,
        #[serde(skip_serializing_if = "Option::is_none")]
        max_output_tokens: Option<u64>,
        #[serde(skip_serializing_if = "Option::is_none")]
        supports_image_input: Option<bool>,
        #[serde(skip_serializing_if = "Option::is_none")]
        supports_tool_calls: Option<bool>,
        #[serde(skip_serializing_if = "Option::is_none")]
        reasoning: Option<bool>,
        #[serde(skip_serializing_if = "Vec::is_empty")]
        reasoning_efforts: Vec<Effort>,
        #[serde(skip_serializing_if = "Option::is_none")]
        reasoning_default_effort: Option<Effort>,
    },
}

#[derive(Serialize)]
struct Auth<'a> {
    method: Method,
    #[serde(rename = "apiKey")]
    api_key: &'a str,
}

#[derive(Serialize)]
struct Endpoint<'a> {
    protocol: Protocol,
    #[serde(rename = "baseUrl")]
    base_url: &'a str,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    models: Vec<LinkModel<'a>>,
}

#[derive(Serialize)]
struct Payload<'a> {
    kind: LinkKind,
    name: &'a str,
    #[serde(skip_serializing_if = "Option::is_none")]
    auth: Option<Auth<'a>>,
    endpoints: [Endpoint<'a>; 1],
}

#[derive(Serialize)]
#[serde(rename_all = "lowercase")]
enum Fit {
    Full,
    Ids,
    None,
}

#[derive(Serialize)]
struct Encoded {
    payload: Box<RawValue>,
    fragment: String,
    fit: Fit,
}

fn truncate(name: &str) -> &str {
    let mut len = 0;
    for (i, c) in name.char_indices() {
        len += c.len_utf16();
        if len > MAX_NAME {
            return name[..i].trim_end_matches(web_whitespace);
        }
    }
    name
}

fn encode(request: &CopyRequest) -> Option<Encoded> {
    let p = &request.provider;
    let protocol = p.protocol()?;
    let base_url = p.base_url.as_deref()?;
    if units(base_url) > MAX_URL || base_url.contains(web_whitespace) {
        return None;
    }
    if !codec::plain_url(base_url) {
        return None;
    }
    let auth = match request.key.as_deref().map(trim) {
        None | Some("") => None,
        Some(key) if key.len() <= MAX_KEY && !key.chars().any(|c| web_whitespace(c) || c.is_control()) => Some(Auth {
            method: Method::ApiKey,
            api_key: key,
        }),
        _ => return None,
    };
    let mut payload = Payload {
        kind: LinkKind::Custom,
        name: truncate(trim(p.title())),
        auth,
        endpoints: [Endpoint {
            protocol,
            base_url,
            models: p.models(),
        }],
    };
    for fit in [Fit::Full, Fit::Ids, Fit::None] {
        let models = &mut payload.endpoints[0].models;
        match fit {
            Fit::Full | Fit::Ids if models.len() > MAX_MODELS => continue,
            Fit::Ids => {
                for m in models {
                    if let LinkModel::Metadata { id, .. } = m {
                        *m = LinkModel::Id(id);
                    }
                }
            }
            Fit::None => models.clear(),
            Fit::Full => (),
        }
        let raw = serde_json::value::to_raw_value(&payload).ok()?;
        if let Some(fragment) = codec::fragment(raw.get().as_bytes()) {
            return Some(Encoded {
                payload: raw,
                fragment,
                fit,
            });
        }
    }
    None
}

pub(super) fn project(input: &str) -> Result<String, &'static str> {
    let request: CopyRequest = record(input).ok_or(INVALID)?;
    match encode(&request) {
        Some(encoded) => serde_json::to_string(&encoded).map_err(|_| INVALID),
        None => Ok(r#"{"payload":null}"#.into()),
    }
}
