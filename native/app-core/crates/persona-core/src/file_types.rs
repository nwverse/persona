//! Replay the node's ambiguous-extension probe, not a replacement for a server-supplied MIME type.

#![forbid(unsafe_code)]

use serde::{Deserialize, Serialize};

use crate::projection_input::Record;

/// The hub asks for three of the larger packets. Check every start in the slice actually supplied.
pub const SCRIPT_OR_STREAM_PROBE: usize = 3 * 192;
/// Bound foreign buffer copies, while allowing replay of complete short files as well as probes.
pub const MAX_REPLAY_BYTES: usize = 64 * 1024;

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
pub enum FileType {
    #[serde(rename = "text/typescript")]
    TypeScript,
    #[serde(rename = "video/mp2t")]
    TransportStream,
    #[serde(rename = "")]
    Unknown,
}

/// Like ScriptOrStreamExt, takes a lower-case extension with its dot, not a path.
pub fn script_or_stream_ext(ext: &str) -> bool {
    matches!(ext, ".ts" | ".mts" | ".cts")
}

fn sync_every(head: &[u8], offset: usize, size: usize) -> bool {
    head.len() > offset + size && head[offset..].iter().step_by(size).all(|&byte| byte == 0x47)
}

pub fn script_or_stream(head: &[u8]) -> FileType {
    // A block of nonzero ASCII needs neither a NUL search nor UTF-8 decoding.
    // The non-short-circuit fold lets the compiler check a block in parallel.
    // The first other block starts on a character boundary; sync offsets, on
    // the other hand, must always be relative to the original probe.
    let mut rest = head;
    while let Some((block, next)) = rest.split_first_chunk::<64>() {
        if !block.iter().fold(true, |ascii, &b| ascii & (1..=0x7f).contains(&b)) {
            break;
        }
        rest = next;
    }
    if !rest.contains(&0) {
        // Only an incomplete *valid* final code point has no error length. Surrogate,
        // overlong and out-of-range prefixes already have a definite invalid byte.
        return match str::from_utf8(rest) {
            Ok(_) => FileType::TypeScript,
            Err(err) if err.error_len().is_none() => FileType::TypeScript,
            Err(_) => FileType::Unknown,
        };
    }
    if sync_every(head, 0, 188) || sync_every(head, 4, 192) {
        FileType::TransportStream
    } else {
        FileType::Unknown
    }
}

pub fn project_json(head: &[u8]) -> Result<String, &'static str> {
    if head.len() > MAX_REPLAY_BYTES {
        return Err("file_types: oversized probe");
    }
    serde_json::to_string(&script_or_stream(head)).map_err(|_| "file_types: invalid result")
}

pub fn project_ext_json(json: &str) -> Result<String, &'static str> {
    #[derive(Deserialize)]
    #[serde(deny_unknown_fields)]
    struct Extension<'a> {
        #[serde(borrow)]
        ext: std::borrow::Cow<'a, str>,
    }
    let input: Record<Extension> = serde_json::from_str(json).map_err(|_| "file_types: invalid extension request")?;
    Ok(script_or_stream_ext(&input.ext).to_string())
}
