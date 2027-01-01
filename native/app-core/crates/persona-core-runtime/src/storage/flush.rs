//! Group commit for launch-only backlogs. Dispatch is not an acknowledgement. Keep every
//! request pending until its replacement and the directory entry are both durable.

use std::collections::VecDeque;
use std::sync::mpsc::Receiver;

use super::{LAUNCH, Storage, diagnostic, throttle::Throttle};
use crate::Message;
use crate::wire::{self, Action, LaunchSnapshot};
use persona_core::cache_format::Kind;

// Include the triggering flush. Never wait for another producer or scan an unbounded backlog.
const ACTIONS: usize = 64;
const BYTES: usize = 4 << 20;

impl Storage {
    /// None means use the ordinary flush (including all chats, scopes and failed writes).
    pub(crate) fn flush_backlog(
        &mut self,
        receiver: &Receiver<Message>,
        ahead: &mut VecDeque<Message>,
    ) -> Option<Result<usize, ()>> {
        if self.scheduled || !self.dirty.is_empty() || self.scopes.len() != 1 {
            return None;
        }
        let (id, scope) = self.scopes.iter_mut().next()?;
        commit(id, &mut scope.launch, self.now, receiver, ahead, |snapshot| {
            let ok = scope.disk.write(Kind::Launch, LAUNCH, snapshot).is_ok();
            if !ok {
                diagnostic("launch write");
            }
            ok
        })
    }
}

/// A later save can satisfy an earlier flush only when that save has its own explicit flush.
/// Keep the original bytes in FIFO order through the write. On failure reject just the current
/// flush. Re-evaluate the buffered suffix on the next flush: a directory sync can fail after
/// rename, so a retry must not publish an older snapshot over the already visible latest one.
fn commit(
    id: &str,
    launch: &mut Throttle,
    now: Option<i64>,
    receiver: &Receiver<Message>,
    ahead: &mut VecDeque<Message>,
    write: impl FnOnce(&LaunchSnapshot) -> bool,
) -> Option<Result<usize, ()>> {
    // Match the ordinary forced write's timestamp even when the attempt fails.
    let size = bincode::serialized_size(launch.ready(now, true)?).ok()?;
    if size > BYTES as u64 {
        return None;
    }
    let mut budget = BYTES;
    let mut saved = None;
    let mut covered = None;
    for index in 0..ACTIONS - 1 {
        if index == ahead.len() {
            let Ok(message) = receiver.try_recv() else { break };
            ahead.push_back(message);
        }
        let Message::Action(bytes) = &ahead[index] else {
            break;
        };
        let Some(left) = budget.checked_sub(bytes.len()) else {
            break;
        };
        budget = left;
        match wire::decode(bytes) {
            // Keep size changes separate: a larger replacement can fail where the first one fits.
            Ok(Action::SaveLaunch { scope, snapshot })
                if scope == id && bincode::serialized_size(&snapshot).ok() == Some(size) =>
            {
                saved = Some(snapshot)
            }
            Ok(Action::FlushStorage) => {
                if let Some(snapshot) = saved.take() {
                    covered = Some((index + 1, snapshot));
                }
            }
            // Restores, ticks, pairing changes, chat actions and malformed input are all fences.
            _ => break,
        }
    }
    let (extra, mut latest) = covered?;
    if let Some(now) = now {
        latest.saved_at_unix = now;
    }
    if !write(&latest) {
        return Some(Err(()));
    }
    launch.save(now, latest);
    launch.saved();
    ahead.drain(..extra);
    Some(Ok(extra))
}

#[cfg(test)]
mod tests;
