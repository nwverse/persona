//! Compatibility literals shared by pure protocol readers. New writers use the canonical name; previous-generation
//! values remain confined to this module as they are in Apple's `LegacyNames` / `HubNaming`.

pub(crate) const CONTEXT_TAGS: [&str; 2] = ["persona-context", "jarvis-context"];
pub(crate) const APP_SCHEMES: [&str; 2] = ["persona", "jarvis"];
pub(crate) const ASSISTANT_PATHS: [&str; 2] = ["persona", "j"];

/// Context and file wrappers share the same protocol namespace in each generation.
#[cfg(feature = "chat-search")]
pub(crate) fn message_namespaces() -> [&'static str; CONTEXT_TAGS.len()] {
    CONTEXT_TAGS.map(|tag| tag.strip_suffix("-context").expect("context tag namespace"))
}

/// Historical relay headers use the capitalized product name of the sending client.
#[cfg(feature = "chat-search")]
pub(crate) fn relay_products() -> [String; CONTEXT_TAGS.len()] {
    message_namespaces().map(|namespace| {
        let mut product = namespace.to_owned();
        product[..1].make_ascii_uppercase();
        product
    })
}
