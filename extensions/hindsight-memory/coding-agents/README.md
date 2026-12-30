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
Bind `shared_project` and `owner_conversation` to a verified non-personal project
and its single-owner leader conversation. Set `since` to the RFC 3339 start of the
authorized history. Use a fresh trial and directory if the authorization changes.
The bank name is `persona-trial-<trial>-<project digest>`. The project digest is
the first 24 hexadecimal characters of the SHA-256 hash of the UTF-8 slug.
Keep each bank exclusive to its authorized project. Reads cover all sources in
that bank, including separately retained rule documents. For a primary engine,
use the trial ID as the dataset and allow scoped query sharing.
The optional `model` names an existing mental model for official session context.

- Every minute, check the bound conversation including archived history. On change,
  read all pages and pass the transcript to the official Stop hook. It owns append,
  retries on replay and deduplication. The stable ID follows the logical conversation.
  A hook acknowledgement only confirms submission. Server-side failures after
  submission can require another snapshot or restart.
- Scoped owner-leader calls to `memory.entries` use the prompt hook with a query
  and the session-start hook without one. The host decides when to request and
  display entries. Static prompt sections cannot load dynamic content.
- The read tool `hindsightmemory_reflect` forwards the bound conversation's query
  to the official MCP server. No agent runtime installation is needed.

The host list omits participant counts and personal-project flags. The explicit
binding is a trusted input. It cannot detect a subsequent audience change with
unchanged identifiers. Revoke access before sharing a conversation. The message
API excludes tool-result answers and notices. The adapter cannot recover them.
Transcripts and official caches remain in the private trial directory.
By default, transcripts and queries are sent unchanged. Set `mask_channels` to
`["conversation"]` to mask common credential and phone formats in both.
The other choices (`feishu`, `email`, `document`) are reserved. Changing this
setting does not erase previously stored text. Masking is not exhaustive.
This experiment does not replace standing instructions or migrate existing memory.
