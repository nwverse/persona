# Official coding agent hooks for Assistant conversations

This directory is an opt-in development variant of the Hindsight Memory extension.
Its manifest uses the same ID. Keep it in an isolated harness, separate from the
normal Go package. The normal build, permissions and installed settings stay unchanged.

Use Bun for the Persona SDK and Node 22.5 or newer for the official hooks.
From this directory, install dependencies with `npm install --ignore-scripts`.
Run `bun main.mjs` over the Persona extension protocol with a private data directory.
The harness must grant the declared permissions. The default configuration does nothing.

For one trial, set `enabled` to true, `endpoint` to an HTTP origin on numeric IPv4
loopback with an explicit port, and `trial` to 14 fresh lowercase hex digits.
Set `since` to the RFC 3339 start of authorized history. Put only approved
non-personal project slugs in `allowed_projects`. An empty list selects only the
owner's main conversation. Keep the trial bank (`persona-trial-<trial>`) and
data directory exclusive to one installation. The trial ID is the v2 dataset.
Use a fresh trial when moving from the previous single-conversation prototype.

- Every minute the extension scans user-origin conversations, including archives.
  It skips spaces and unlisted projects. For updated conversations it reads every
  page of `assistant.messages`. Only verified direct owner messages and assistant
  replies are sent. Available text passes through unchanged, including any clipped
  text. The host does not expose participant counts. Replies may quote other people.
- The official Stop hook tracks each logical conversation. It appends new turns or
  replaces the same document when an updated snapshot loses or changes a turn.
  Submission is asynchronous. An unchanged host timestamp can delay a correction.
- The prompt hook and the MCP reflect tool use strict project tags in one bank.
  Owner reads include the main conversation and all approved projects. Only the
  owner can load the optional opening mental model (`model`). Worker lookups
  require a v2 shared request for one authenticated project. The host separately
  verifies source grants and can reject results without a verified source.
- Removing a project from the list revokes reads and schedules its local trial
  documents for deletion on sync. Add a removed conversation ID to
  `forget_conversations` to delete and exclude it. Missing list rows can indicate
  an offline machine, so disappearance alone never triggers deletion. Keep the
  private data directory until cleanup finishes. The extension uses the official
  document deletion API and removes its local write directory. Check outstanding
  asynchronous writes before assuming erasure. Separate caches and backups are
  outside this operation.
