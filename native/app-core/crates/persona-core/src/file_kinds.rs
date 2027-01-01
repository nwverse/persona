//! A filename's visual kind (`spec/fixtures/file-kinds`), not a MIME type or permission to
//! preview or open it. The host chooses the symbol, shade and treatment of directories.

#![forbid(unsafe_code)]

use serde::{Deserialize, Serialize};

use crate::projection_input::Record;

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "camelCase")]
pub enum FileKind {
    Pdf,
    Document,
    Slides,
    Sheet,
    Image,
    Video,
    Audio,
    Archive,
    Font,
    WebPage,
    Script,
    Data,
    Database,
    Code,
    Other,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum FileKindColor {
    Red,
    Indigo,
    Orange,
    Green,
    Teal,
    Purple,
    Pink,
}

impl FileKind {
    /// None inherits the surrounding color. New kinds must make this choice explicitly.
    pub fn color(self) -> Option<FileKindColor> {
        use FileKindColor::*;
        match self {
            Self::Pdf => Some(Red),
            Self::Document => Some(Indigo),
            Self::Slides => Some(Orange),
            Self::Sheet => Some(Green),
            Self::Image => Some(Teal),
            Self::Video => Some(Purple),
            Self::Audio => Some(Pink),
            Self::Archive
            | Self::Font
            | Self::WebPage
            | Self::Script
            | Self::Data
            | Self::Database
            | Self::Code
            | Self::Other => None,
        }
    }
}

fn extension(path: &str) -> &str {
    if path.ends_with('/') {
        return "";
    }
    // Match Web's fileName: a backslash separates components only on drive and UNC paths.
    let windows = path.starts_with(r"\\")
        || matches!(path.as_bytes(), [drive, b':', b'/' | b'\\', ..] if drive.is_ascii_alphabetic());
    let sep = |c| c == '/' || windows && c == '\\';
    let name = path.trim_end_matches(sep).rsplit(sep).next().unwrap_or_default();
    match name.rsplit_once('.') {
        Some((stem, ext)) if !stem.is_empty() => ext,
        _ => "",
    }
}

/// Classify by the last extension alone. Unknown names and ambiguous `.key` files are plain.
pub fn classify(name: &str) -> FileKind {
    use FileKind::*;
    let ext = extension(name);
    // Keep common suffixes on the stack. Full Unicode lowercasing can map a non-ASCII
    // letter to an ASCII extension, and longer suffixes still use the same table.
    let mut short = [0; 16];
    let lower;
    let suffix = if ext.len() <= short.len() && ext.is_ascii() {
        let bytes = &mut short[..ext.len()];
        bytes.copy_from_slice(ext.as_bytes());
        bytes.make_ascii_lowercase();
        std::str::from_utf8(bytes).expect("ASCII suffix")
    } else {
        lower = ext.to_lowercase();
        &lower
    };
    match suffix {
        "pdf" => Pdf,
        "md" | "markdown" | "mdx" | "mkd" | "txt" | "rst" | "log" | "rtf" | "doc" | "docx" | "docm" | "dot"
        | "dotx" | "odt" | "pages" | "wps" | "wpd" => Document,
        "ppt" | "pptx" | "pptm" | "pps" | "ppsx" | "potx" | "odp" => Slides,
        "csv" | "tsv" | "tab" | "xlsx" | "xlsm" | "xlsb" | "xls" | "ods" | "numbers" => Sheet,
        "png" | "jpg" | "jpeg" | "gif" | "webp" | "heic" | "heif" | "avif" | "svg" | "bmp" | "tif" | "tiff" | "ico" => {
            Image
        }
        "mp4" | "mov" | "m4v" | "webm" | "mkv" | "avi" | "ogv" | "wmv" | "mpg" | "mpeg" => Video,
        "mp3" | "wav" | "flac" | "m4a" | "m4b" | "aac" | "ogg" | "oga" | "opus" | "caf" | "aiff" | "aif" | "amr" => {
            Audio
        }
        "zip" | "gz" | "tgz" | "tar" | "bz2" | "tbz2" | "tbz" | "xz" | "txz" | "zst" | "tzst" | "7z" | "rar"
        | "jar" | "whl" | "dmg" | "pkg" | "msi" | "iso" | "deb" | "rpm" | "apk" | "ipa" => Archive,
        "woff" | "woff2" | "ttf" | "otf" => Font,
        "html" | "htm" | "xhtml" => WebPage,
        "sh" | "bash" | "zsh" | "fish" | "ksh" => Script,
        "json" | "jsonl" | "jsonc" | "json5" | "ndjson" | "geojson" | "webmanifest" | "yml" | "yaml" | "toml"
        | "plist" | "xml" | "ini" | "cfg" | "conf" | "properties" | "env" | "lock" => Data,
        "sql" | "sqlite" | "sqlite3" | "db" => Database,
        "swift" | "go" | "js" | "mjs" | "cjs" | "jsx" | "ts" | "tsx" | "mts" | "cts" | "rs" | "c" | "h" | "cc"
        | "cpp" | "cxx" | "hpp" | "hh" | "hxx" | "m" | "mm" | "java" | "kt" | "kts" | "scala" | "sc" | "groovy"
        | "gradle" | "cs" | "dart" | "php" | "css" | "scss" | "less" | "sass" | "proto" | "py" | "pyi" | "rb"
        | "dockerfile" | "mk" | "cmake" | "tf" | "tfvars" | "hcl" | "r" | "pl" | "pm" | "ex" | "exs" | "lua" | "hs"
        | "graphql" | "gql" | "vue" | "svelte" | "storyboard" | "xib" | "xcscheme" | "diff" | "patch" | "ipynb"
        | "astro" | "zig" | "nim" | "clj" | "erl" | "fs" | "vb" | "jl" | "asm" | "bat" | "cmd" | "ps1" | "mod"
        | "sol" | "nix" | "csproj" | "sln" | "xcconfig" | "pbxproj" => Code,
        _ => Other,
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request {
    name: String,
}

#[derive(Serialize)]
struct Projection {
    kind: FileKind,
    color: Option<FileKindColor>,
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input: Record<Request> = serde_json::from_str(json).map_err(|_| "file_kinds: invalid input")?;
    let kind = classify(&input.name);
    serde_json::to_string(&Projection {
        kind,
        color: kind.color(),
    })
    .map_err(|_| "file_kinds: invalid result")
}
