//! Compatibility literals shared by pure protocol readers. New writers use the canonical name; previous-generation
//! values remain confined to this module as they are in Apple's `LegacyNames` / `HubNaming`.

pub(crate) const CONTEXT_TAGS: [&str; 2] = ["persona-context", "jarvis-context"];
pub(crate) const APP_SCHEMES: [&str; 2] = ["persona", "jarvis"];
pub(crate) const ASSISTANT_PATHS: [&str; 2] = ["persona", "j"];
