//! Worker-owned storage. No dispatch, drain or host callback ever accesses the filesystem.

mod disk;
mod ledger;
mod throttle;

use std::collections::HashMap;
use std::io::{self, Write};
use std::sync::Arc;

use persona_core::Item;
use persona_core::cache_format::{HEADER_LEN, Kind};
use persona_core::cache_window;

use super::{Chat, Worker, items_from, lock};
use crate::wire::{self, ChatSnapshot, LaunchPatch, LaunchSnapshot};
use disk::{Disk, LAUNCH};
use throttle::Throttle;

#[derive(Default)]
pub(super) struct Storage {
    scopes: HashMap<String, Scope>,
    now: Option<i64>,
    dirty: HashMap<String, PendingTail>,
    batch: usize,
}

struct Scope {
    disk: Disk,
    launch: Throttle,
}

pub(super) struct Key {
    scope: String,
    name: String,
}

/// Ordinary identifiers keep the readable `machine__session` layout. Encode ambiguous components instead of
/// replacing punctuation with `_`: lossy replacement can silently serve a different session on cold start.
fn component(s: &str) -> String {
    if !s.starts_with("-x-")
        && !s.starts_with('_')
        && !s.ends_with('_')
        && !s.contains("__")
        && s.bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || matches!(b, b'_' | b'-'))
    {
        return s.to_owned();
    }
    use std::fmt::Write;
    let mut encoded = String::from("-x-");
    for b in s.bytes() {
        write!(encoded, "{b:02x}").expect("writing a String");
    }
    encoded
}

impl Storage {
    pub fn pin(&mut self, chat: &str) -> Option<Key> {
        if self.scopes.is_empty() {
            return None;
        }
        let (scope, pair) = chat.rsplit_once('|').unwrap_or(("", chat));
        let (machine, session) = pair.split_once('/')?;
        if machine.is_empty() || session.is_empty() || chat.starts_with('|') && scope.is_empty() {
            return None;
        }
        let disk = &mut self.scopes.get_mut(scope)?.disk;
        let name = format!("{}__{}.bin", component(machine), component(session));
        disk.ledger.pins.insert(name.clone());
        Some(Key {
            scope: scope.to_owned(),
            name,
        })
    }

    pub fn restore_chat(&mut self, key: &Key) -> Option<Chat> {
        self.scopes
            .get_mut(&key.scope)?
            .disk
            .read(Kind::Chat, &key.name, |bytes| {
                let snapshot: ChatSnapshot = wire::decode(bytes).map_err(|_| "bincode")?;
                Chat::restore(snapshot).map_err(|_| "items")
            })
            .unwrap_or_else(|_| {
                diagnostic("chat read");
                None
            })
    }

    pub fn save_launch(&mut self, id: &str, snapshot: LaunchSnapshot) {
        if let Some(scope) = self.scopes.get_mut(id) {
            scope.launch.save(self.now, snapshot);
        }
    }

    pub fn write_launches(&mut self, tick: Option<i64>) -> bool {
        if let Some(now) = tick {
            self.now = Some(now);
        }
        let mut ok = true;
        for scope in self.scopes.values_mut() {
            if let Some(snapshot) = scope.launch.ready(self.now, tick.is_none()) {
                if scope.disk.write(Kind::Launch, LAUNCH, snapshot).is_ok() {
                    scope.launch.saved();
                } else {
                    diagnostic("launch write");
                    ok = false;
                }
            }
        }
        ok
    }

    /// Coalesce a burst into one write of the latest verified reducer per chat. Bound delay even if the queue
    /// stays busy. The caller runs this before decrementing `pending`, so a successful flush is a real barrier.
    pub fn batch_ready(&mut self, idle: bool) -> bool {
        if self.dirty.is_empty() {
            return false;
        }
        self.batch += 1;
        idle || self.batch >= 32
    }

    /// A gapped push can arrive before the batch is written. Keep the previous verified list only at that
    /// transition; during a stream of complete pages the pending entry just borrows the latest published list.
    pub fn freeze(&mut self, chat: &str, state: &Chat) {
        if let Some(tail) = self.dirty.get_mut(chat) {
            tail.frozen.get_or_insert_with(|| state.published.clone());
        }
    }

    pub fn changed(&mut self, chat: &str, state: &Chat) {
        let reducer = state.session.reducer();
        self.dirty.insert(
            chat.to_owned(),
            PendingTail {
                frozen: None,
                snapshot: ChatSnapshot {
                    history: reducer.history().map(str::to_owned),
                    covered: reducer.stable_covered(),
                    has_more: reducer.has_more(),
                    loaded_once: reducer.loaded_once(),
                    ..Default::default()
                },
            },
        );
    }
}

fn diagnostic(operation: &'static str) {
    // Never include an OS error string (which can contain a path), IDs or payload bytes.
    let _ = writeln!(io::stderr(), "cache: {operation} failed");
}

struct PendingTail {
    frozen: Option<Vec<Arc<Item>>>,
    snapshot: ChatSnapshot,
}

impl PendingTail {
    fn snapshot(&self, chat: &Chat) -> ChatSnapshot {
        let items = self.frozen.as_deref().unwrap_or(&chat.published);
        let (committed, covered) = cache_window::committed(items, self.snapshot.covered);
        let tail = cache_window::tail(committed);
        let mut snapshot = self.snapshot.clone();
        snapshot.covered = covered;
        if tail.len() < committed.len() {
            snapshot.has_more = Some(true);
        }
        let overhead = HEADER_LEN + bincode::serialized_size(&snapshot).expect("fixed-width chat metadata") as usize;
        snapshot.items_json = cache_window::items_json(tail, overhead);
        snapshot
    }
}

impl Chat {
    pub(super) fn restore(snapshot: ChatSnapshot) -> Result<Self, String> {
        let ChatSnapshot {
            items_json,
            history,
            covered,
            has_more,
            loaded_once,
        } = snapshot;
        let mut state = Self::default();
        state
            .session
            .restore(items_from(&items_json)?, history, covered, has_more, loaded_once);
        Ok(state)
    }
}

impl Worker {
    pub(super) fn add_scope(&mut self, id: String, path: String) {
        if self.storage.scopes.get(&id).is_some_and(|scope| scope.disk.owns(&path)) {
            return;
        }
        self.remove_scope(&id);
        match Disk::open(id.clone(), path.into()) {
            Ok(disk) => {
                self.storage.scopes.insert(
                    id,
                    Scope {
                        disk,
                        launch: Throttle::default(),
                    },
                );
            }
            Err(_) => diagnostic("scope registration"),
        }
    }

    /// Unpairing is a fence, not an erase. Only the host can delete the directory. Cancel pending work and
    /// retire the associated sessions so a late page cannot be written into a later pairing.
    pub(super) fn remove_scope(&mut self, id: &str) {
        self.storage.scopes.remove(id);
        lock(&self.shared.patches).launches.remove(id);
        let retired: Vec<_> = self
            .chats
            .iter()
            .filter(|(_, c)| c.key.as_ref().is_some_and(|k| k.scope == id))
            .map(|(chat, _)| chat.clone())
            .collect();
        for chat in retired {
            self.close_chat(&chat);
        }
    }

    pub(super) fn restore_launch(&mut self, id: String) {
        let snapshot = self.storage.scopes.get_mut(&id).and_then(|scope| {
            scope
                .disk
                .read(Kind::Launch, LAUNCH, |bytes| wire::decode(bytes).map_err(|_| "bincode"))
                .unwrap_or_else(|_| {
                    diagnostic("launch read");
                    None
                })
        });
        let version = {
            let mut patches = lock(&self.shared.patches);
            patches.version += 1;
            patches.version
        };
        // Encode on the worker, outside the patch lock. Draining moves the bytes out exactly once.
        let bytes = wire::encode(&LaunchPatch { version, snapshot });
        lock(&self.shared.patches).launches.insert(id, bytes);
        self.host.changed(version);
    }

    pub(super) fn close_chat(&mut self, chat: &str) {
        self.write_chat(chat);
        if let Some(key) = self.chats.remove(chat).and_then(|c| c.key)
            && let Some(scope) = self.storage.scopes.get_mut(&key.scope)
        {
            scope.disk.ledger.pins.remove(&key.name);
            if scope.disk.evict().is_err() {
                diagnostic("eviction");
            }
        }
        let mut patches = lock(&self.shared.patches);
        patches.chats.remove(chat);
        patches.woken.remove(chat);
        patches.drained.remove(chat);
    }

    fn write_chat(&mut self, chat: &str) -> bool {
        if let Some(tail) = self.storage.dirty.remove(chat)
            && let Some(state) = self.chats.get(chat)
            && let Some(key) = state.key.as_ref()
            && let Some(scope) = self.storage.scopes.get_mut(&key.scope)
            && scope.disk.write(Kind::Chat, &key.name, &tail.snapshot(state)).is_err()
        {
            diagnostic("chat write");
            return false;
        }
        true
    }

    pub(super) fn write_chats(&mut self) -> bool {
        self.storage.batch = 0;
        let mut ok = true;
        for chat in self.storage.dirty.keys().cloned().collect::<Vec<_>>() {
            ok &= self.write_chat(&chat);
        }
        ok
    }
}
