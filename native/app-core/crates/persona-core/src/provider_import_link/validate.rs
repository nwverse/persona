//! Validate the entire v1 payload before choosing an endpoint. Field checks are in
//! the manager's order: a refusal reports one path, not a list of rejected values.

use std::collections::BTreeSet;

use serde::Deserialize;
use serde::de::DeserializeOwned;
use serde_json::Value;

use super::codec::Origin;
use super::{
    Effort, LinkKind, MAX_ID, MAX_KEY, MAX_MODELS, MAX_NAME, MAX_URL, Method, Note, NoteCode, Protocol, trim, units,
};
use crate::projection_input::web_whitespace;

pub(super) enum Provider<'a> {
    Preset,
    Builtin,
    Custom {
        name: &'a str,
        method: Method,
        key: Option<&'a str>,
        endpoints: Vec<Endpoint<'a>>,
    },
}

pub(super) struct Endpoint<'a> {
    pub protocol: Protocol,
    pub base: &'a str,
    pub key: Option<&'a str>,
    pub models: Vec<&'a str>,
    pub has_path: bool,
    pub unreadable_header: bool,
    has_headers: bool,
    origin: Origin<'a>,
    targets: Option<Vec<Target>>,
}

#[derive(Clone, Copy, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "kebab-case")]
enum Target {
    ClaudeCode,
    Codex,
    Pi,
}

impl Target {
    fn priority(self, protocol: Protocol) -> u8 {
        use Protocol::*;
        // Only ordering and ties matter, not the numerical score.
        match self {
            Self::ClaudeCode => match protocol {
                Messages => 4,
                Google => 3,
                Chat => 2,
                Responses => 1,
            },
            Self::Codex => match protocol {
                Responses => 3,
                Chat => 2,
                Messages | Google => 1,
            },
            Self::Pi => match protocol {
                Chat => 3,
                Responses => 2,
                Messages | Google => 1,
            },
        }
    }
}

impl Endpoint<'_> {
    fn serves(&self, agent: Target, method: Method) -> bool {
        if let Some(targets) = &self.targets {
            return targets.contains(&agent);
        }
        match agent {
            Target::ClaudeCode => matches!(self.protocol, Protocol::Messages | Protocol::Google),
            Target::Pi => method != Method::OAuth,
            Target::Codex => true,
        }
    }
}

fn competing(endpoints: &[Endpoint<'_>], method: Method) -> bool {
    [Target::ClaudeCode, Target::Codex, Target::Pi]
        .into_iter()
        .any(|agent| {
            let mut best = 0;
            let mut tie = false;
            for e in endpoints.iter().filter(|e| e.serves(agent, method)) {
                let score = agent.priority(e.protocol);
                if score >= best {
                    tie = score == best;
                    best = score;
                }
            }
            tie
        })
}

fn word<T: DeserializeOwned>(value: &Value) -> Option<T> {
    T::deserialize(serde::de::value::StrDeserializer::<serde::de::value::Error>::new(
        value.as_str()?,
    ))
    .ok()
}

fn distinct<T: DeserializeOwned + PartialEq>(value: &Value) -> Option<Vec<T>> {
    let mut result = Vec::new();
    for item in value.as_array()? {
        let v = word(item)?;
        if result.contains(&v) {
            return None;
        }
        result.push(v);
    }
    Some(result)
}

fn text(value: &Value, limit: usize) -> Option<&str> {
    let raw = value.as_str()?;
    let s = trim(raw);
    (!s.is_empty() && units(raw) <= limit).then_some(s)
}

fn header_value(s: &str) -> bool {
    s.bytes().all(|b| b == b'\t' || !b.is_ascii_control())
}

fn key(value: &Value, limit: usize, path: &str) -> Result<(), Note> {
    if text(value, limit).is_some_and(header_value) {
        Ok(())
    } else {
        Err(Note::invalid(path))
    }
}

fn valid_headers(v: &Value) -> bool {
    v.as_object().is_some_and(|h| {
        (1..=24).contains(&h.len())
            && h.iter().all(|(key, val)| {
                (1..=128).contains(&key.len())
                    && key
                        .bytes()
                        .all(|b| b.is_ascii_alphanumeric() || b"!#$%&'*+-.^_`|~".contains(&b))
                    && val.as_str().is_some_and(|s| units(s) <= MAX_URL && header_value(s))
            })
    })
}

fn plain_word(s: &str) -> bool {
    (1..=64).contains(&s.len()) && s.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'-'))
}

pub(super) fn secret_like(s: &str) -> bool {
    [
        "sk-",
        "ghp_",
        "gho_",
        "ghs_",
        "github_pat_",
        "xox",
        "AKIA",
        "AIza",
        "glpat-",
    ]
    .iter()
    .any(|prefix| s.trim().starts_with(prefix))
        || s.to_ascii_lowercase().contains("bearer ")
}

fn fields(v: &Value, path: &str, allowed: &[&str]) -> Result<(), Note> {
    let obj = v.as_object().ok_or_else(|| Note::invalid(path))?;
    if let Some(field) = obj.keys().filter(|k| !allowed.contains(&k.as_str())).min() {
        let name = if !plain_word(field)
            || !matches!(field.as_bytes()[0], b'A'..=b'Z' | b'a'..=b'z' | b'_')
            || secret_like(field)
        {
            String::new()
        } else if path.is_empty() {
            field.clone()
        } else {
            format!("{path}.{field}")
        };
        return Err(Note::named(NoteCode::LinkField, name));
    }
    Ok(())
}

fn model<'a>(v: &'a Value, path: &str) -> Result<&'a str, Note> {
    if v.is_string() {
        return text(v, MAX_ID).ok_or_else(|| Note::invalid(path));
    }
    fields(
        v,
        path,
        &[
            "id",
            "name",
            "nativeApi",
            "mode",
            "modalities",
            "officialDocs",
            "description",
            "group",
            "contextWindow",
            "contextWindowMax",
            "maxOutputTokens",
            "efforts",
            "defaultEffort",
            "supportsFastMode",
            "supportsImageInput",
            "supportsToolCalls",
            "reasoningRequired",
            "defaultEnabled",
            "reasoning",
            "reasoningEfforts",
            "reasoningDefaultEffort",
            "discoveredMetadata",
        ],
    )?;
    let invalid = |name| Note::invalid(format!("{path}.{name}"));
    let id = text(&v["id"], MAX_ID).ok_or_else(|| invalid("id"))?;
    if v.get("name").is_some_and(|name| text(name, MAX_ID).is_none()) {
        return Err(invalid("name"));
    }
    if let Some(window) = v.get("contextWindow")
        && !window.as_f64().is_some_and(|n| n > 0. && n.fract() == 0.)
    {
        return Err(invalid("contextWindow"));
    }
    for name in ["defaultEnabled", "supportsImageInput", "reasoning"] {
        if v.get(name).is_some_and(|flag| !flag.is_boolean()) {
            return Err(invalid(name));
        }
    }
    let levels = if let Some(list) = v.get("reasoningEfforts") {
        distinct::<Effort>(list)
            .filter(|l| v["reasoning"] == true && !l.contains(&Effort::Unknown))
            .ok_or_else(|| invalid("reasoningEfforts"))?
    } else {
        Vec::new()
    };
    if let Some(default) = v.get("reasoningDefaultEffort")
        && !word::<Effort>(default).is_some_and(|e| levels.contains(&e))
    {
        return Err(invalid("reasoningDefaultEffort"));
    }
    Ok(id)
}

fn models<'a>(v: &'a Value, path: &str) -> Result<Vec<&'a str>, Note> {
    if v.is_null() {
        return Ok(Vec::new());
    }
    let models = v
        .as_array()
        .filter(|list| list.len() <= MAX_MODELS)
        .ok_or_else(|| Note::invalid(path))?;
    let mut seen = BTreeSet::new();
    let mut ids = Vec::new();
    for (i, m) in models.iter().enumerate() {
        seen.insert(model(m, &format!("{path}[{i}]"))?);
        // The link validator trims like JavaScript. The draft reader trims like Go.
        let id = m.as_str().or_else(|| m["id"].as_str()).unwrap_or_default().trim();
        if !id.is_empty() && !ids.contains(&id) {
            ids.push(id);
        }
    }
    if seen.len() != models.len() {
        return Err(Note::invalid(path));
    }
    Ok(ids)
}

fn endpoint<'a>(v: &'a Value, path: &str) -> Result<Endpoint<'a>, Note> {
    fields(
        v,
        path,
        &[
            "protocol",
            "baseUrl",
            "targets",
            "models",
            "modelsUrl",
            "requestPath",
            "headers",
            "apiKey",
        ],
    )?;
    let invalid = |name| Note::invalid(format!("{path}.{name}"));
    let protocol = word(&v["protocol"]).ok_or_else(|| invalid("protocol"))?;
    let targets = v
        .get("targets")
        .map(|t| {
            distinct(t)
                .filter(|targets| !targets.is_empty())
                .ok_or_else(|| invalid("targets"))
        })
        .transpose()?;
    let models = models(&v["models"], &format!("{path}.models"))?;
    if let Some(p) = v.get("requestPath")
        && !text(p, 256).is_some_and(|s| {
            s.starts_with('/') && !s.starts_with("//") && !s.contains(['?', '#']) && !s.contains(web_whitespace)
        })
    {
        return Err(invalid("requestPath"));
    }
    if let Some(k) = v.get("apiKey") {
        key(k, MAX_KEY, &format!("{path}.apiKey"))?;
    }
    let base = text(&v["baseUrl"], MAX_URL).ok_or_else(|| invalid("baseUrl"))?;
    let origin = Origin::parse(base).ok_or_else(|| invalid("baseUrl"))?;
    if let Some(url) = v.get("modelsUrl")
        && text(url, MAX_URL).and_then(Origin::parse).as_ref() != Some(&origin)
    {
        return Err(invalid("modelsUrl"));
    }
    if v.get("headers").is_some_and(|h| !valid_headers(h)) {
        return Err(invalid("headers"));
    }
    Ok(Endpoint {
        protocol,
        targets,
        models,
        origin,
        base: v["baseUrl"].as_str().unwrap_or(base).trim(),
        key: v["apiKey"].as_str(),
        has_path: v.get("requestPath").is_some(),
        has_headers: v.get("headers").is_some(),
        unreadable_header: v["headers"]
            .as_object()
            .is_some_and(|h| h.keys().any(|name| !plain_word(name))),
    })
}

fn auth(obj: &Value) -> Result<Method, Note> {
    let Some(auth) = obj.get("auth") else {
        return Ok(Method::ApiKey);
    };
    if !auth.is_object() {
        return Err(Note::invalid("auth"));
    }
    let method = word(&auth["method"]).ok_or_else(|| Note::invalid("auth.method"))?;
    let allowed: &[&str] = match method {
        Method::ApiKey => &["method", "apiKey"],
        Method::None => &["method"],
        Method::OAuth if auth["flow"].is_null() || auth["flow"] == "authorization-code" => &[
            "method",
            "flow",
            "authorizeUrl",
            "tokenUrl",
            "clientId",
            "scopes",
            "modelsDiscoveryUrl",
            "redirectPort",
            "extraAuthParams",
        ],
        Method::OAuth if auth["flow"] == "device-code" => &[
            "method",
            "flow",
            "deviceAuthorizationUrl",
            "tokenUrl",
            "clientId",
            "scopes",
            "modelsDiscoveryUrl",
            "extraDeviceParams",
        ],
        Method::OAuth => return Err(Note::invalid("auth.flow")),
    };
    fields(auth, "auth", allowed)?;
    if let Some(k) = auth.get("apiKey") {
        key(k, MAX_KEY, "auth.apiKey")?;
    }
    Ok(method)
}

pub(super) fn check(obj: &Value) -> Result<Provider<'_>, Note> {
    match word::<LinkKind>(&obj["kind"]).unwrap_or(LinkKind::Unknown) {
        LinkKind::Builtin => {
            fields(obj, "", &["kind", "provider", "apiKey"])?;
            if !matches!(obj["provider"].as_str(), Some("gemini" | "openai-images")) {
                return Err(Note::invalid("provider"));
            }
            key(&obj["apiKey"], 1024, "apiKey")?;
            return Ok(Provider::Builtin);
        }
        LinkKind::Preset => {
            fields(obj, "", &["kind", "preset", "apiKey"])?;
            text(&obj["preset"], 128).ok_or_else(|| Note::invalid("preset"))?;
            key(&obj["apiKey"], MAX_KEY, "apiKey")?;
            return Ok(Provider::Preset);
        }
        LinkKind::Custom => fields(obj, "", &["kind", "id", "name", "auth", "endpoints"])?,
        LinkKind::Unknown => {
            fields(
                obj,
                "",
                &[
                    "kind",
                    "provider",
                    "preset",
                    "apiKey",
                    "id",
                    "name",
                    "auth",
                    "endpoints",
                ],
            )?;
            return Err(Note::invalid("kind"));
        }
    }
    text(&obj["name"], MAX_NAME).ok_or_else(|| Note::invalid("name"))?;
    if let Some(id) = obj.get("id")
        && !text(id, 40).is_some_and(|s| {
            s.bytes()
                .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || matches!(b, b'_' | b'-'))
        })
    {
        return Err(Note::invalid("id"));
    }
    let method = auth(obj)?;
    let list = obj["endpoints"]
        .as_array()
        .filter(|v| (1..=8).contains(&v.len()))
        .ok_or_else(|| Note::invalid("endpoints"))?;
    let endpoints = list
        .iter()
        .enumerate()
        .map(|(i, v)| endpoint(v, &format!("endpoints[{i}]")))
        .collect::<Result<Vec<_>, _>>()?;
    if method == Method::None && endpoints.iter().any(|e| !e.origin.loopback()) {
        return Err(Note::invalid("auth"));
    }
    if method != Method::ApiKey {
        for (i, e) in endpoints.iter().enumerate() {
            if e.key.is_some() {
                return Err(Note::invalid(format!("endpoints[{i}].apiKey")));
            }
            if e.has_headers {
                return Err(Note::invalid(format!("endpoints[{i}].headers")));
            }
        }
    }
    if method == Method::OAuth
        && let Some(i) = endpoints.iter().position(|e| e.serves(Target::Pi, method))
    {
        return Err(Note::invalid(format!("endpoints[{i}].targets")));
    }
    if competing(&endpoints, method) {
        return Err(Note::invalid("endpoints"));
    }
    Ok(Provider::Custom {
        name: obj["name"].as_str().ok_or_else(|| Note::invalid("name"))?,
        method,
        key: obj["auth"]["apiKey"].as_str(),
        endpoints,
    })
}
