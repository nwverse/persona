//! The Bind(nil, input, catalog) + Snapshot contract, not a lookup of mutable
//! associations. Fields in the payload are in Go struct declaration order.

use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Serialize};

use super::identity::{Remote, Root};
use super::{Problem, SourceRef, links, valid_alias};
use crate::ids_wire::TodoID;
use crate::projection_input::{Record, escape_json, optional_record};
use crate::sha256;

#[derive(Deserialize, Serialize, Eq, Ord, PartialEq, PartialOrd)]
#[serde(transparent)]
struct RepoKey(String);

#[derive(Deserialize)]
struct Entry {
    id: RepoKey,
    #[serde(flatten)]
    identity: Root,
    #[serde(default)]
    clone_url: String,
    #[serde(default)]
    provider_name: String,
}

#[derive(Deserialize)]
struct Catalog {
    revision: i64,
    repositories: Vec<Record<Entry>>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Binding {
    repo_id: RepoKey,
    #[serde(default)]
    directory_alias: String,
    #[serde(default, deserialize_with = "optional_record")]
    requested_ref: Option<SourceRef>,
    #[serde(default)]
    links: Vec<Record<links::Edit>>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Selection {
    manager: String,
    todo_id: TodoID,
    snapshot_revision: i64,
    catalog: Record<Catalog>,
    input: Vec<Record<Binding>>,
    selected: Vec<RepoKey>,
}

#[derive(Serialize)]
struct Source<'a> {
    identity: &'a Root,
    clone_url: &'a str,
    transport_origin: &'static str,
    catalog_revision: i64,
    #[serde(skip_serializing_if = "str::is_empty")]
    provider_name: &'a str,
}

#[derive(Serialize)]
struct Prepared<'a> {
    repo_id: RepoKey,
    #[serde(skip_serializing_if = "String::is_empty")]
    directory_alias: String,
    requested_ref: SourceRef,
    source_snapshot: Source<'a>,
}

#[derive(Serialize)]
struct Payload<'a> {
    schema_version: u8,
    manager: &'a str,
    todo_id: &'a TodoID,
    repositories: Vec<&'a Prepared<'a>>,
}

#[derive(Serialize)]
struct Snapshot {
    snapshot_revision: i64,
    canonical_snapshot_payload: String,
    snapshot_digest: String,
}

impl Selection {
    // Validate all bindings, including unselected links. Only physical inputs
    // of explicitly selected rows contribute to the digest, never the links.
    fn snapshot(self) -> Result<Snapshot, Problem> {
        if self.input.len() > 20 {
            return Err(Problem::Limit);
        }
        let mut bound = BTreeMap::new();
        let mut aliases = BTreeSet::new();
        let mut roots = BTreeSet::new();
        for binding in self.input {
            let Binding {
                repo_id,
                directory_alias,
                requested_ref,
                links,
            } = binding.into_inner();
            if !(1..=80).contains(&repo_id.0.len()) {
                return Err(Problem::Invalid);
            }
            if bound.contains_key(&repo_id.0) {
                return Err(Problem::DuplicateRepo);
            }
            if !valid_alias(&directory_alias) {
                return Err(Problem::Invalid);
            }
            if !directory_alias.is_empty() && !aliases.insert(directory_alias.to_ascii_lowercase()) {
                return Err(Problem::DuplicateAlias);
            }
            let requested_ref = requested_ref.unwrap_or_default().normalized().ok_or(Problem::Invalid)?;
            let entry = self
                .catalog
                .repositories
                .iter()
                .find(|r| r.id == repo_id)
                .ok_or(Problem::NotFound)?;
            let root = &entry.identity;
            let (clone_url, transport_origin) = if entry.clone_url.is_empty() {
                (&root.canonical_url, "canonical_default")
            } else {
                (&entry.clone_url, "catalog")
            };
            if !Remote::parse(&root.canonical_url, &root.provider).is_some_and(|r| r.root == *root)
                || !root.valid_transport(clone_url)
            {
                return Err(Problem::Invalid);
            }
            if !roots.insert(root) {
                return Err(Problem::DuplicateRepo);
            }
            links::validate(root, &links)?;
            let source_snapshot = Source {
                identity: root,
                clone_url,
                transport_origin,
                catalog_revision: self.catalog.revision,
                provider_name: &entry.provider_name,
            };
            bound.insert(
                repo_id.0.clone(),
                Prepared {
                    repo_id,
                    directory_alias,
                    requested_ref,
                    source_snapshot,
                },
            );
        }
        let mut rows = BTreeMap::new();
        for id in self.selected {
            let row = bound.get(&id.0).ok_or(Problem::NotFound)?;
            if rows.insert(id, row).is_some() {
                return Err(Problem::DuplicateRepo);
            }
        }
        let payload = Payload {
            schema_version: 1,
            manager: &self.manager,
            todo_id: &self.todo_id,
            repositories: rows.into_values().collect(),
        };
        let canonical_snapshot_payload = escape_json(serde_json::to_string(&payload).map_err(|_| Problem::Invalid)?);
        let snapshot_digest = format!("sha256:{}", sha256::hex(canonical_snapshot_payload.as_bytes()));
        Ok(Snapshot {
            snapshot_revision: self.snapshot_revision,
            canonical_snapshot_payload,
            snapshot_digest,
        })
    }

    pub fn project(self) -> serde_json::Result<String> {
        #[derive(Serialize)]
        struct Rejection {
            error: Problem,
        }
        match self.snapshot() {
            Ok(snapshot) => serde_json::to_string(&snapshot),
            Err(error) => serde_json::to_string(&Rejection { error }),
        }
    }
}
