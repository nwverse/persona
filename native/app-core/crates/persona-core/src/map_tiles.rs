//! Offline base-map descriptors and coordinate transforms. The host supplies the
//! default source and localized credits. No provider registry, fetching or caching.

#![forbid(unsafe_code)]

mod coordinates;
use crate::sha256::cache_tag;

use crate::hub_url::{hub_host, split_authority, valid_escapes};
use crate::projection_input::{Record, Text, embedded_fields, record, replay_request, web_whitespace, word};
use coordinates::Point;
use serde::de::{MapAccess, Visitor};
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::value::RawValue;

const INVALID: &str = "map_tiles: invalid input";
const PLACEHOLDERS: [&str; 3] = ["{z}", "{x}", "{y}"];
const MAX_ZOOM: i64 = 22;
const DEFAULT_MAX: i64 = 18;

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Operation {
    Descriptor,
    ReadBase,
    Gcj02,
    FromGcj02,
    IsShifted,
}

#[derive(Clone, Copy, Default)]
enum MapTileCoordSystem {
    Wgs84,
    Gcj02,
    #[default]
    Unspecified,
    Unknown,
}

impl MapTileCoordSystem {
    fn parse(s: &str) -> Self {
        match s {
            "wgs84" => Self::Wgs84,
            "gcj02" => Self::Gcj02,
            "" => Self::Unspecified,
            _ => Self::Unknown,
        }
    }

    fn name(self) -> Option<&'static str> {
        match self {
            Self::Wgs84 => Some("wgs84"),
            Self::Gcj02 => Some("gcj02"),
            Self::Unspecified | Self::Unknown => None,
        }
    }
}

#[derive(Deserialize)]
enum Language {
    #[serde(rename = "en")]
    English,
    #[serde(rename = "ja")]
    Japanese,
    #[serde(rename = "zh-Hans")]
    SimplifiedChinese,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Defaults<'a> {
    #[serde(borrow)]
    url: Text<'a>,
    #[serde(borrow)]
    en: Text<'a>,
    #[serde(borrow)]
    ja: Text<'a>,
    #[serde(borrow, rename = "zh-Hans")]
    zh: Text<'a>,
}

#[derive(Default)]
struct Config {
    url: Option<String>,
    coords: MapTileCoordSystem,
    attribution: String,
    min_zoom: i64,
    max_zoom: i64,
}

impl Config {
    // manager.json uses Go struct decoding. In particular, `URL` must not
    // silently fall through to the default source, and null resets the pointer.
    fn parse(raw: &str) -> Option<Self> {
        let mut cfg = Self::default();
        if raw == "null" {
            return Some(cfg);
        }
        embedded_fields(raw, |key, value| {
            match key {
                "url" if value.is_null() => cfg.url = None,
                _ if value.is_null() => (),
                "url" => cfg.url = Some(value.as_str()?.to_owned()),
                "coords" => cfg.coords = MapTileCoordSystem::parse(value.as_str()?),
                "attribution" => cfg.attribution = value.as_str()?.to_owned(),
                "min_zoom" => cfg.min_zoom = value.as_i64()?,
                "max_zoom" => cfg.max_zoom = value.as_i64()?,
                _ => (),
            }
            Some(())
        })?;
        Some(cfg)
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct DescriptorRequest<'a> {
    #[serde(borrow)]
    config: &'a RawValue,
    #[serde(borrow)]
    defaults: Record<Defaults<'a>>,
    #[serde(deserialize_with = "word")]
    lang: Language,
}

// Match the manager's checkTileTemplate after substitution. net/url checks
// escapes in the path and fragment but leaves the raw query uninterpreted.
fn valid_template(template: &str) -> bool {
    if !PLACEHOLDERS.iter().all(|p| template.contains(p)) {
        return false;
    }
    let mut url = String::with_capacity(template.len());
    let mut rest = template;
    while let Some((before, after)) = rest.split_once('{') {
        url.push_str(before);
        if matches!(after.as_bytes(), [b'z' | b'x' | b'y', b'}', ..]) {
            url.push('0');
            rest = &after[2..];
        } else {
            url.push('{');
            rest = after;
        }
    }
    url.push_str(rest);
    // Go net/url.Parse splits off #fragment before parse calls stringContainsCTLByte on the base.
    // Match server/internal/extmgr/map_tiles.go: raw control bytes are allowed after #, not in the base.
    let (base, fragment) = url.split_once('#').unwrap_or((&url, ""));
    if base.bytes().any(|b| b.is_ascii_control()) || !valid_escapes(fragment) {
        return false;
    }
    let address = base.split_once('?').map_or(base, |(s, _)| s);
    let Some((scheme, rest)) = address.split_once("://") else {
        return false;
    };
    let (authority, path) = rest.split_once('/').unwrap_or((rest, ""));
    scheme.eq_ignore_ascii_case("https")
        && !authority.contains('@')
        && valid_escapes(path)
        && split_authority(authority)
            .and_then(|(name, _)| hub_host(name, authority.starts_with('[')))
            .is_some()
}

impl DescriptorRequest<'_> {
    fn credit(&self) -> &str {
        match self.lang {
            Language::English => &self.defaults.en.0,
            Language::Japanese => &self.defaults.ja.0,
            Language::SimplifiedChinese | Language::Unknown => &self.defaults.zh.0,
        }
    }

    fn project(&self) -> Result<String, &'static str> {
        let config = Config::parse(self.config.get()).ok_or(INVALID)?;
        let (source, coords, min, max, credit) = match &config.url {
            None => (
                self.defaults.url.0.as_ref(),
                MapTileCoordSystem::Gcj02,
                3,
                DEFAULT_MAX,
                self.credit(),
            ),
            Some(url) if url.trim().is_empty() => return Ok(r#"{"map_tiles":{}}"#.into()),
            Some(url) => {
                let coords = match config.coords {
                    MapTileCoordSystem::Unspecified => MapTileCoordSystem::Wgs84,
                    other => other,
                };
                let max = if config.max_zoom == 0 {
                    DEFAULT_MAX
                } else {
                    config.max_zoom
                };
                let credit = config.attribution.trim();
                let credit = if credit.is_empty() { self.credit() } else { credit };
                (url.trim(), coords, config.min_zoom, max, credit)
            }
        };
        let Some(coords) = coords
            .name()
            .filter(|_| min >= 0 && min <= max && max <= MAX_ZOOM && valid_template(source))
        else {
            return Ok(r#"{"map_tiles":{},"refused":true}"#.into());
        };
        let version = cache_tag(format!("{source}\0{coords}\0{min}\0{max}").into_bytes());
        let path = format!("/api/v1/map-tiles/{{z}}/{{x}}/{{y}}?v={version}");
        // Match the previous sorted object order and Go's omitempty spelling. The source
        // belongs to the offline trace, never to the descriptor used to address the hub.
        #[derive(Serialize)]
        struct Tiles<'a> {
            #[serde(skip_serializing_if = "Option::is_none")]
            attribution: Option<&'a str>,
            coords: &'static str,
            max_zoom: i64,
            #[serde(skip_serializing_if = "Option::is_none")]
            min_zoom: Option<i64>,
            tiles: &'a str,
        }
        #[derive(Serialize)]
        struct Descriptor<'a> {
            map_tiles: Tiles<'a>,
            source: &'a str,
        }
        let map_tiles = Tiles {
            attribution: (!credit.is_empty()).then_some(credit),
            coords,
            max_zoom: max,
            min_zoom: (min != 0).then_some(min),
            tiles: &path,
        };
        serde_json::to_string(&Descriptor { map_tiles, source }).map_err(|_| INVALID)
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct BaseRequest<'a> {
    #[serde(borrow)]
    map_tiles: &'a RawValue,
}

// Read every raw value, retaining just the last occurrence of each relevant key. In particular,
// a duplicate can replace an ill-typed value. Deriving Deserialize for this record would reject it.
#[derive(Default)]
struct BaseFields<'a> {
    tiles: Option<&'a RawValue>,
    coords: Option<&'a RawValue>,
    attribution: Option<&'a RawValue>,
    min_zoom: Option<&'a RawValue>,
    max_zoom: Option<&'a RawValue>,
}

impl<'de> Visitor<'de> for BaseFields<'de> {
    type Value = Self;

    fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("a map descriptor")
    }

    fn visit_map<A: MapAccess<'de>>(mut self, mut map: A) -> Result<Self, A::Error> {
        while let Some((Text(key), value)) = map.next_entry::<Text, &RawValue>()? {
            match key.as_ref() {
                "tiles" => self.tiles = Some(value),
                "coords" => self.coords = Some(value),
                "attribution" => self.attribution = Some(value),
                "min_zoom" => self.min_zoom = Some(value),
                "max_zoom" => self.max_zoom = Some(value),
                _ => (),
            }
        }
        Ok(self)
    }
}

// A client reads the hub path, not a manager URL. Check the original zoom
// numbers: rounding 0.9999999999999999 to 1 would turn a bad hint into a zoom.
fn read_base(raw: &RawValue) -> Option<String> {
    fn string(value: Option<&RawValue>) -> Option<std::borrow::Cow<'_, str>> {
        Some(serde_json::from_str::<Text>(value?.get()).ok()?.0)
    }
    let mut de = serde_json::Deserializer::from_str(raw.get());
    let fields = de.deserialize_map(BaseFields::default()).ok()?;
    de.end().ok()?;
    let tiles = string(fields.tiles)?;
    if !tiles.starts_with("/api/") || !PLACEHOLDERS.iter().all(|p| tiles.contains(p)) {
        return None;
    }
    let coords = MapTileCoordSystem::parse(string(fields.coords).as_deref().unwrap_or("wgs84"));
    let zoom = |value: Option<&RawValue>, fallback| {
        value
            .and_then(|raw| raw.get().parse::<f64>().ok())
            .filter(|n| n.fract() == 0.0 && (0.0..=MAX_ZOOM as f64).contains(n))
            .map_or(fallback, |n| n as i64)
    };
    let (min, max) = (zoom(fields.min_zoom, 0), zoom(fields.max_zoom, DEFAULT_MAX));
    if min > max {
        return None;
    }
    #[derive(Serialize)]
    #[serde(rename_all = "camelCase")]
    struct Base<'a> {
        attribution: &'a str,
        coords: &'static str,
        max_zoom: i64,
        min_zoom: i64,
        tiles: &'a str,
    }
    let credit = string(fields.attribution).unwrap_or_default();
    serde_json::to_string(&Base {
        attribution: credit.trim_matches(web_whitespace),
        coords: coords.name()?,
        max_zoom: max,
        min_zoom: min,
        tiles: &tiles,
    })
    .ok()
}

/// Project one source, read its hub descriptor, or transform a point in degrees.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let (operation, raw) = replay_request(json).ok_or(INVALID)?;
    let point = || record::<Point>(raw).ok_or(INVALID);
    match operation {
        Operation::Descriptor => return record::<DescriptorRequest>(raw).ok_or(INVALID)?.project(),
        Operation::ReadBase => {
            let base = record::<BaseRequest>(raw).ok_or(INVALID)?;
            return Ok(read_base(base.map_tiles).unwrap_or_else(|| "null".into()));
        }
        Operation::Gcj02 => serde_json::to_string(&point()?.shift()),
        Operation::FromGcj02 => serde_json::to_string(&point()?.unshift()),
        Operation::IsShifted => serde_json::to_string(&point()?.is_shifted()),
    }
    .map_err(|_| INVALID)
}

#[cfg(test)]
mod tests {
    use super::valid_template;

    #[test]
    fn go_accepts_control_bytes_in_the_fragment_but_not_the_path_or_query() {
        let template = "https://tile.example.com/{z}/{x}/{y}.png";
        for byte in ['\n', '\r', '\x7f', '\0'] {
            assert!(valid_template(&format!("{template}#a{byte}b")));
            assert!(!valid_template(&format!("{template}/a{byte}b#frag")));
            assert!(!valid_template(&format!("{template}?q=a{byte}b#frag")));
        }
        assert!(!valid_template(&format!("{template}#a%zzb")));
    }
}
