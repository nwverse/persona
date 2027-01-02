# Persona's shared client core

One Rust library under the iOS, Android and HarmonyOS clients' native UIs. Design, decisions and phases:
[the plan](../../docs/plans/plan-rust-core.md) (#6793). Phase 1 is #6871.

## Layout

| Crate | What it is |
| --- | --- |
| `persona-core` | Pure logic: no IO, no clock, no FFI, no `unsafe`. It holds `continuity`, `sync`, `transport` / `wire_envelope`, `sort` / `state` / `needs_you` / `entries` / `triage` / `sidebar_chats` / `session_search` / `chat_search` / `inbox` / `deep_links` / `side_fold` / `card_actions` / `link_routing` / `permission_title` / `injected` / `star_prompt` / `model_names` / `file_kinds` / `counts_views` / `token_count` / `reply_language` / `look_colors` / `navigation` / `usage_windows` / `agent_names` / `todo_counts` / `pref_scope` / `file_types` / `recents` / `agent_bots` / `attention`, `timeline_highlights` / `todo_wait` / `onboarding`, `forward` / `time_rule` / `input_clip` / `rewind_edit`, `graph_layout` / `minutes_wait` / `prompt_cache`, `bot_sessions` / `passed_up_cards` / `chat_export`, `due_groups` / `attention_decay` / `screen_input`, `approval_policy` / `screen_link` / `screen_video` / `screen_tiers`, `todo_writes` / `comments` / `map_tiles`, `speakers_align` / `agent_highlights` / `todo_push`, `turns` / `task_index` / `tool_names` / `viewed_images` / `fold_changes` / `fold_sources` / `background_fold`, `answer`, `stream_chunks` and the bounded `stream_repair` slices. Each implements only the fixtures and source-derived behavior listed below; no domain is a complete client UI model. |
| `persona-core-runtime` | Runs `persona-core` on one worker thread. `dispatch` is lock-free on the caller: it pushes an encoded action onto the worker's channel, with the pending count and stop flag in atomics. The worker applies actions, sends requests to the client and builds each chat's patch. `changed` wakes the client once per batch, and the client pulls the patch with `drain`. `wire` holds every type that crosses the boundary. |
| `persona-core-ffi` | The entry points, built as `libpersona_core`: C functions for Swift (`include/persona_core.h`) and JNI functions for Android's `persona.core.rustcore.NativeBridge`. Each catches panics and returns its failure value. The JNI dispatch moves the action bytes into the worker's channel without a second copy. |
| `persona-core-ohos` | HarmonyOS's single NAPI library. Its default host build tests the close-safe runtime registry and all shared fixtures; the `ohos` feature adds ohos-rs's NAPI entry points and thread-safe callbacks, supplied by the device runtime. |
| `persona-core-typegen` | Generates the clients' bincode codecs for the `wire` types: Kotlin to android/core/rustcore, Swift to apple/Packages/PersonaCore and ArkTS to harmony/entry/src/main/ets/core/rustcore. All are committed and checked for drift. |

The hub's item fields are preserved in `ListOp::Insert` / `ListOp::Update`, including supervision promotion retained by
iOS. An updated item keeps its stable list identity instead of becoming a remove/insert pair. Wire and snapshot parsing
share first-value-wins handling of repeated keys without normalizing those original item bytes; #8227's restoration
defect is fixed by #8922, with round-trip and parser regressions in `cargo test`.

## Scoped storage and cold restore (#51760)

This is an opt-in engine for the phone clients, **not a production cache switch**. `Config()` still encodes to zero
bytes, opens no directories and starts no timers. Pass `CoreConfig { scopes: [StorageScope { id, path }] }` instead,
or dispatch `AddScope { id, path }` before the first open. The trusted host picks a separate absolute sandbox
cache directory (including the scope) for each opaque ID. The worker never joins an ID onto a filesystem path.
A missing or unreadable manifest in a populated directory, a different scope, another envelope version or a busy
directory lease leaves the store unavailable. Remove the scope before deleting its files on unpairing. Removal drops
pending work, open sessions and undrained patches for that scope only. Do not reuse a retired pairing generation.

- `OpenChatStored { chat }` uses `scope|machine/session` or `machine/session` for the empty scope. The last `|`
  separates the opaque prefix, so it can include a pairing path. The host must choose keys whose encoded names fit
  the filesystem (255 bytes including the quarantine suffix); longer names stay memory-only, never truncated.
  Missing or corrupt entries publish the same empty
  state as `OpenChat` with a default snapshot. `OpenChat` always takes its caller's bytes, even when a file exists.
  A restore is not proof of coverage: normal reconnect and gap actions still own sync. Only complete, verified
  reducer updates are eligible to replace a tail. Closing a chat saves pending changes before unpinning it.
- `RestoreLaunch { scope }` publishes a global `changed` wake. Pull `drainLaunch(scope)` off the UI thread before
  starting sync. The worker prepares the encoded `LaunchPatch`; a nonzero version and absent snapshot is a completed
  miss, version zero means no result is pending. Each scope has one independently consumed slot, separate from chat
  drains. The host retains responsibility for the embedded JSON schemas and must supply cacheable data only, never
  credentials. Keep the native session envelopes intact. For safety, no cache file can be read or written above
  64 MiB. This check refuses the replacement without trimming or overwriting the previous file.
- Dispatch `Tick { now_unix }` before `SaveLaunch` and at the deadlines. The first pending request fixes the deadline
  at the later of now + 2 s or the last successful write + 60 s. Further requests only replace the value. The last
  host tick stamps the actual write. A save queued before the first tick waits two seconds from that tick; an
  immediate flush with no clock keeps the host's `saved_at_unix`. Dispatch
  `FlushStorage` on backgrounding, before closing the handle. A queue `flush` alone waits but never advances time or
  forces a launch write. An explicit storage flush reports failure via a content-free rejection.
- On a single-scope worker without dirty chats, queued saves to the same launch file can share one durable commit
  **only through another explicit storage flush**. A later unflushed save stays pending. The worker looks ahead
  without waiting, at most 63 more actions and 4 MiB of encoded input. Only equal-sized snapshots participate.
  A restore, clock tick, scope change, malformed input, chat action, sync call or stop ends the run. An independent
  file reader may skip intermediate snapshots; it never sees a partial file. No covered action completes before
  the file sync, rename and parent sync succeed. On failure the worker rejects only the current flush and keeps
  the original queued messages in order. Each retry checks that prefix again: if the rename succeeded but the
  directory sync failed, it must not republish an older version. Neither dispatch nor drain does IO.

`persona_core::cache_window` and `cache_format` do no IO. Each binary file contains `PCACHE01`, kind, little-endian
payload CRC32 and the existing fixed-width bincode representation. Rebuild only the JSON array delimiters, never an
item. A verified replacement with no committed items, private tool views or unsafe cards invalidates any previous
file: serializing a redacted copy would break byte preservation. An encoded chat over 6 MiB drops image items once;
text is not trimmed again. The worker writes at idle, close or flush and at least every 32 actions during a burst.
It syncs the temp file and renames it
before syncing the parent directory. One `.corrupt-1` per target survives until the next successful write. The worker
indexes chat sizes once, maintains recency on reads and writes, and sorts eviction candidates only over 32 MiB per
scope. Pins can temporarily exceed budget; unpinning retries eviction. Launch data is not a candidate.

See the [phase 4 decisions](../../docs/plans/plan-rust-core-phase4-storage.md) and the
[iOS-derived window fixtures](../../spec/fixtures/cache-window/README.md). The Rust runtime tests inject crashes,
corruption and pairing changes. The Android and ArkTS host tests replay the window across workers. SwiftPM and the
independent C11 client also exercise the new boundary. For release host costs, run from `native/app-core`:

```sh
cargo test --locked --offline --release -p persona-core-runtime --test storage storage_cost -- --ignored --nocapture
```

The measurement uses 100 warm-ups and 1,000 samples per operation, warm filesystem caches and a real queue barrier.
It times a 230-session launch save plus forced sync, launch restore through patch decode, and a 128-item chat open
through patch decode. It does not measure native JSON view models, physical devices, process startup or first paint.

### Mobile cache adapters (#51976)

HarmonyOS shares one storage handle across windows on the same open database. The sandbox path separates the
database, group and manager. The chat key hashes the entire canonical target (including row kind), so delimiters
and long IDs cannot alias. The ability owns the handle; a serial taskpool queue borrows its registry number for
encoding, draining and waiting. Cache-only opens always close, never subscribe and never share the live reducer.
The worker gets the verified publication before the relational-store size limit, including its commit watermark.
The existing bounded TS writer remains in place. The roster travels as a single opaque envelope in `sessions_json`;
this includes conversations, held receipts and the sanitized sidebar without another JSON round trip.

Cold reads take the file only if SQLite confirms the exact current row. A delayed launch, shorter file window,
fold-policy change, missing or damaged file, or unavailable binding takes the original TS path. Backgrounding and
last-handle close flush pending work. Forgetting a hub first fences the old epoch, removes each manager from the
worker and erases that hub's cache tree, including managers not opened this run.

On Android, opt into comparison in **debug** builds with `-Ppersona.storage=shadow`. Room and `ListSnapshotStore`
remain authoritative. A bounded FIFO on one background thread compares the committed input against the saved Room
window and compares `machines`, `sessions` and `interactions` with a worker launch round trip. Cold reads compare
against the previous file, including the streamed first session window. Different window lengths are distinct from
row order and content differences: Room may retain explicitly paged history beyond two questions. Diagnostics are
field codes and counts only. Scope close drains accepted work and removes the scope before directory erasure.
Release compiles out the calls. `llvm-readelf` checks the production JNI allowlist on both ABIs. The diagnostic
wire-envelope replay is excluded from Release. Debug retains the device timing methods; among optimized builds,
only the separately requested attribution test APK includes them.
There is no storage observer JNI method. See `ShadowStorageAdapterTest`, `StorageReleaseIsolationTest`,
`harmony/tests/core-host/storage-adapter.test.mjs` and `harmony/tests/domain/storage.test.mjs`.

## Current boundary evidence (#9236)

This is an inventory of merged code and reproducible tests, not a migration acceptance table. "Host" means a Linux or
macOS host. "Production" means the client calls the core for its authoritative result, not merely that an entry point,
codec or adapter exists. "Partial" always has its scope named. Empty cells mean **not implemented**; "not measured"
means an available path has not been run here. No new physical-device execution was performed for this audit, and the
required physical-device acceptance cells are **blocked: no physical device** (maintainer decision, 2026-11-14). The
one exception to "no domain-specific physical run" is the continuity benchmark's contributor-reported physical-arm64 /
4 KiB-kernel result below: it was not independently rerun and is not 16 KiB acceptance. Host, simulator and packaged-
emulator results never fill the physical-device column.

| Domain | cargo test | Host JNI | C ABI | SwiftPM | ArkTS host | Real NAPI | Production iOS / Android / HarmonyOS | Device |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Scoped storage | [Seven window fixtures](../../spec/fixtures/cache-window/README.md), checksums, timing, recovery, LRU and concurrent writes | Windows, restart and debug comparison | Independent C11 restart | Linux C binding restart | Adapter, SQLite fallback and registry restart | Declaration and compile checks only | Native / Kotlin with optional debug comparison / file reads validated against TS rows | Not measured |
| `sync` | [11 iOS-derived cases / 124 steps](../../spec/fixtures/sync-driver/README.md): pure driver, worker and Rust C caller (#9783, #40949, #51758) | All 124 steps through generated Kotlin and JNI; DEBUG connection comparisons | All 124 through an independent Linux C11 client | Swift codec and wrapper only; no Swift replay | All 124 through generated ArkTS and the NAPI registry; real driver and controller tests | `coreSync` declared and cross-checked; module not loaded | Swift / Kotlin + opt-in DEBUG shadow / Rust event socket with TypeScript fallback (#51872) | **blocked: no physical device** |
| `continuity` | 38 cases / 94 steps, including #8227 duplicate-key snapshot restoration | Full runtime corpus | Generic runtime C ABI is linked and exported; fixture replay is through SwiftPM | Full corpus through the real C XCFramework on macOS (#7160, #8972); native Store replay also exists | Full generated-codec / registry replay | Not measured; OHOS feature compiles, no loaded NAPI module | Native / native + DEBUG shadow (#7448) / native; iOS production shadow is unmerged #8970 | Android x86_64 packaged emulator replay passed; contributor-reported arm64 / 4 KiB benchmark exists, not independently rerun; physical 16 KiB acceptance blocked |
| `transport` / `wire_envelope` | 17 wire cases plus the 64 source-derived Envelope cases and nested-scalar regressions (#8955, #8995, #9082, #9187) | Full wire runtime plus diagnostic Envelope replay | Partial: `persona_core_transport_frame` covers the shared-scalar gate and Other routing, not the complete wire corpus | No raw-transport Swift binding/replay implemented; generic action codecs are not a full wire replay | Full wire decoder plus selected production Envelope refusals | Generic runtime NAPI unexecuted; separate wire/Envelope NAPI projection not implemented | Native everywhere; no production client sends `WirePayload` | No domain-specific physical run; acceptance blocked |
| `sort` / `state` / `recents` | 60 sort, 13 state and 21 recents cases; 23 `agent-view` cases through the old-hub AgentView fallback (`state::legacy_views`) and the sort's five-phase mode (`settings.agent_view`, #15397 P5d) | Sort 60 + state 13 (#9110); recents not implemented | Sort smoke; recents 11 conversation + 10 setup (#9654); state not implemented | Sort 60 on macOS (#9110); state/recents not implemented | Sort 60 + state 13 + agent-view 23; recents 11 conversation + 10 setup (#9584) | Sort/recents/`coreProjectAgentViews` exports committed, actual NAPI not measured | Native / native + DEBUG sort shadow (#8954) / **core Agents-list sort in production** (#8957, #8966, #9066), five-phase mode and AgentView fallback (P5d); no recents migration | No domain-specific physical run; acceptance blocked |
| `needs_you` | [18 canonical Agents cases](../../spec/fixtures/needs-you/README.md), ordering, ownership and rejection tests | Full 18, debug/test only | Full 18, independent C11 client | | Full 18 through the helper and registered badge adapter | Export and declaration checked, device NAPI not run | Native / native with Debug comparison / old-hub badge fallback (#51762, #52150) | No domain-specific physical run; acceptance blocked |
| `agent_bots` / `attention` | [8 bot rows, 2 orders and 3 chat lists](../../spec/fixtures/agent-bots/README.md), [6 Link summaries](../../spec/fixtures/attention/README.md) and bounded invariants | All 19, debug/test only | All 19, independent C11 client | | All 19 through the helper and registered hooks | Exports and declarations checked, module not loaded | No production switch; optional HarmonyOS hooks only (#52456) | No device run |
| `entries` | [64 Assistant snapshots and 13 tray-only cases](../../spec/fixtures/entries/README.md), bounded ownership, plan scope, folded-child and triage matrices | Full 77, debug/test only | Full 77, independent C11 client | | Full 77 through the helper and registered hook | Export and declaration checked; no device NAPI run | Android Debug comparison of local rows and comparable tray counts; HarmonyOS replay only (#51873, #51978, #52366) | No device run |
| `triage` | [75 decisions, 14 lists and 3 key sets](../../spec/fixtures/triage/README.md), precedence and grouping properties | All 92, debug/test only | All 92, independent C11 client | | All 92 through the helper and registered hook | Export and declaration checked, module not loaded | Android Debug comparison of decisions, groups and related keys; HarmonyOS replay only (#52131, #52366) | No device run |
| `sidebar_chats` | [39 shared sidebar snapshots](../../spec/fixtures/sidebar-chats/README.md), malformed inputs and 4,704 bounded states | Full 39, debug/test only | Full 39, independent C11 client | | Full 39 through the helper and registered hook | Export and declaration checked, module not loaded | HarmonyOS Recent ordering on compatible snapshots, with immediate TypeScript fallback (#52106, #52366) | No device run |
| `background_fold` | [20 shared rounds](../../spec/fixtures/background-fold/README.md), tool outcomes, failure precedence and silent finishes | All 20, debug/test only | All 20, independent C11 client | | All 20 through the helper and registered hook | Export and declaration checked, module not loaded | No production switch; optional HarmonyOS hook only (#52221) | No device run |
| `session_search` | [32 shared queries and 2 Web regressions](../../spec/fixtures/session-search/README.md), malformed inputs, activity, title and ordering properties | All 34, debug/test only | All 34, independent C11 client | | All 34 through the helper and registered hook | Export and declaration checked, module not loaded | Android Debug comparison; HarmonyOS local recency order (#52150) | No device run |
| `chat_search` | [20 chat items](../../spec/fixtures/chat-search/README.md), malformed input and bounded invariants | Full 20, debug/test only | Full 20, independent C11 client | | Full 20 through the helper and registered hook | Export and declaration checked, module not loaded | No production switch; optional HarmonyOS hook only (#52095) | No device run |
| `inbox` | [65 list and section bar cases](../../spec/fixtures/inbox/README.md), malformed inputs and four bounded state matrices | Full 65, debug/test only | Full 65, independent C11 client | | Full 65 through both the helper and registered hook | Export and declaration checked, module not loaded | Android Debug comparison; HarmonyOS filtered section bar (#52150) | No device run |
| `fold_changes` / `fold_sources` | [13 changed-file](../../spec/fixtures/fold-changes/README.md) and [11 source](../../spec/fixtures/fold-sources/README.md) cases, malformed inputs and bounded matrices | All 24, debug/test only | All 24, independent C11 client | | All 24 through the helper and optional hooks | Export and declaration checks only | HarmonyOS validated change aggregation only; sources remain replay-only (#52259, #52366) | No device run |
| `deep_links` | [28 paths, 4 link pairs and 78 parses](../../spec/fixtures/deep-links/README.md), 12 Settings owner paths, encoding, paired hub and refusal matrices | 110 + 12, debug/test only | 110 + 12, independent C11 client | | 110 + 12 through the helper and registered hook | Export and declaration checked, module not loaded | Android Debug comparison of shared parses and refusals; HarmonyOS replay only (#52246, #52322, #52366) | No device run |
| `side_fold` | [15 inventories and pages](../../spec/fixtures/side-fold/README.md), bounded graph and state models | Full 15, debug/test only | Full 15, independent C11 client | | Full 15 through both the helper and registered hook | Export and declaration checked, module not loaded | Android Debug compares rows, panel membership and card targets; HarmonyOS reuses validated page and route plans (#52194, #52492) | No device run |
| `card_actions` | [33 pending cards and 4 direction and review cases](../../spec/fixtures/card-actions/README.md), bounded decisions and interaction states | 33 + 4, debug/test only | 33 + 4, independent C11 client | | 33 + 4 through the helper and registered hook | Export and declaration checked, module not loaded | Android Debug compares interaction offers and declared task cards; HarmonyOS replay only (#52322, #52492) | No device run |
| `link_routing` / `permission_title` | [50 hosts](../../spec/fixtures/link-routing/url-classification.json) and [16 titles](../../spec/fixtures/permission-title/cases.json), malformed inputs and bounded matrices | All 66, debug/test only | All 66, independent C11 client | | All 66 through both the helper and registered hooks | Export and declaration checked, module not loaded | Android Debug compares chat link classes and comparable title choices; HarmonyOS reuses validated title specs only (#52421, #52602) | No device run |
| `injected` / `star_prompt` | [18 current notices or non-matches](../../spec/fixtures/injected/README.md) and [13 device steps](../../spec/fixtures/star-prompt/README.md), malformed inputs and bounded matrices | All 31, debug/test only | All 31, independent C11 client | | All 31 through both the helper and registered hooks | Export and declaration checked, module not loaded | No production switch; optional HarmonyOS hooks only (#52502) | No device run |
| `model_names` / `file_kinds` | [164 model operations](../../spec/fixtures/model-names/README.md), [208 extensions in two spellings and 10 plain files](../../spec/fixtures/file-kinds/README.md), rejection and bounded matrices | All 590, debug/test only | All 590, independent C11 client | | All 590 through both the helper and registered hooks | Export and declaration checked, module not loaded | Android Debug compares model operations; HarmonyOS reuses validated model results only. File kinds remain replay-only (#52423, #52492) | No device run |
| `counts_views` / `token_count` | [14 kept-view events](../../spec/fixtures/counts/README.md#kept-views), [26 labels](../../spec/fixtures/token-count/README.md), malformed requests and bounded matrices | All 40, debug/test only | All 40, independent C11 client | | All 40 through both the helper and registered hooks | Export and declaration checked, module not loaded | Android Debug compares kept views; HarmonyOS reuses validated token labels, parsed views and scoped badges (#52479, #52602, #52981) | No device run |
| `tool_names` | [81 shared tool call cases](../../spec/fixtures/tool-names/README.md), malformed requests and bounded matrices | All 81 and a Kotlin differential, debug/test only | All 81, independent C11 client | | All 81 through the helper and registered hook | Export and declaration checked, module not loaded | Android Debug compares names, subjects, commands and arguments; HarmonyOS reuses validated names and labels (#52404, #52602) | No device run |
| `reply_language` / `look_colors` | [22 replies](../../spec/fixtures/reply-language/README.md), [five PNGs](../../spec/fixtures/look-colors/README.md), malformed inputs and bounded matrices | All 27 and 66 Kotlin offers, debug/test only | All 27, independent C11 client | | All 27 through the helper and registered hooks | Exports and declarations checked, module not loaded | No production switch; optional HarmonyOS hooks only (#52572) | No device run |
| `forward` / `time_rule` / `input_clip` | [12 forward operations](../../spec/fixtures/forward/README.md), [12 time forms](../../spec/fixtures/time-rule/README.md), [21 arguments per encoder](../../spec/fixtures/input-clip/README.md) and bounded matrices | All 66 under CheckJNI, debug/test only | All 66, independent C11 client | | All 66 through both the helper and optional hooks | Compile and declaration checks only | No production reader switch (#52736) | No device run |
| `rewind_edit` | [36 edit decisions, 26 rewind points and 8 branch views](../../spec/fixtures/rewind-edit/README.md), bounded matrices and malformed inputs | All 70 under CheckJNI, plus Kotlin edit and branch comparisons | All 70, independent C11 client | | All 70 through the helper, optional hook and TypeScript fallback | Compile and declaration checks only | No production reader switch (#52822) | No device run |
| `graph_layout` / `minutes_wait` / `prompt_cache` | [19 layouts](../../spec/fixtures/graph-layout/README.md), [17 lines](../../spec/fixtures/minutes-wait/README.md) and [6 estimates](../../spec/fixtures/prompt-cache/README.md), bounded matrices and refusals | All 42 under CheckJNI, debug/test only | All 42, independent C11 client | | All 42 through the helper and optional hooks | Compile and declaration checks only | Android Debug compares layouts; HarmonyOS reuses validated wait lines (#52981) | No device run |
| `session_info` / `provider_import_link` / `inbox_sources` | [53 session decisions](../../spec/fixtures/session-info/README.md), [61 link cases](../../spec/fixtures/provider-import-link/README.md), [six visibility decisions](../../spec/fixtures/inbox-sources/presence.json), [one options list](../../spec/fixtures/inbox-sources/options.json) and bounded matrices | All 121 under CheckJNI, host/debug only | All 121, independent C11 client | | All 121 through the helper and optional hooks | Compile and declaration checks only | Android Debug compares session replies and Inbox presence; HarmonyOS reuses validated presence and choices (#52981) | No device run |
| `bot_sessions` / `passed_up_cards` / `chat_export` | [30 rows](../../spec/fixtures/bot-sessions/README.md), [13 trays](../../spec/fixtures/passed-up-cards/README.md), [5 documents](../../spec/fixtures/chat-export/README.md), bounded matrices and refusals | All 48 under CheckJNI, plus Kotlin readers | All 48, independent C11 client | | All 48 through the helper and optional hooks | Compile and declaration checks only | No production reader switch (#52945) | No device run |
| `todo_writes` / `comments` / `map_tiles` | [24 replies and three settlements](../../spec/fixtures/todo-writes/README.md), [14 comment blocks](../../spec/fixtures/comments/README.md), [nine descriptors and 11 coordinates](../../spec/fixtures/map-tiles/README.md) and bounded matrices | All 61 under CheckJNI, host/debug only | All 61, independent C11 client | | All 61 through the helper and optional hooks | Compile and declaration checks only | No production reader switch (#52982) | No device run |
| `meeting_echo` / `meeting_transcription_problems` / `capability_matrix` | [25 echo decisions](../../spec/fixtures/meeting-echo/README.md), [9 transcription problems](../../spec/fixtures/meeting-transcription-problems/README.md), [6 snapshots](../../spec/fixtures/capability-matrix/cases.json) and bounded matrices | All 40 under CheckJNI, test declarations only | All 40, independent C11 client | | All 40 through the helper and explicitly registered hooks | Compile and declaration checks only | Offline replay only (#53189) | No device run |
| `people_lookup_bounds` / `main_chat_background` / `onboard_presets` | [30 lookup boundaries](../../spec/fixtures/people-lookup-bounds/README.md), [46 detachment decisions](../../spec/fixtures/main-chat-background/cases.json), [7 preset previews](../../spec/fixtures/onboard-presets/cases.json) and bounded matrices | All 83 under CheckJNI, test declarations only | All 83, independent C11 client | | All 83 through the helper and optional hooks | Generated callbacks on Linux via Node-API, not a device | Offline replay only (#53266) | No device run |
| `preview_handoff` / `plan_continuation` / `persona_cards` | [36 offers](../../spec/fixtures/preview-handoff/README.md), [37 plan pages](../../spec/fixtures/plan-continuation/README.md), [four card lists](../../spec/fixtures/persona-cards/README.md) and bounded checks | All 77 under CheckJNI, host/debug only | All 77, independent C11 client | | All 77 through the helper and explicitly registered hooks | Linux Node-API replay and OHOS declaration checks | Offline only (#53351) | No device run |
| `port_halfclose` / `handoff_todo_sync` / `plan_snapshot` | [20 controls and 5 sequences](../../spec/fixtures/port-halfclose/README.md), [11 proofs](../../spec/fixtures/handoff-todo-sync/README.md), [7 streams](../../spec/fixtures/plan-snapshot/README.md) and bounded properties | All 43 under CheckJNI, test declarations only | All 43, independent C11 client | | All 43 through the helper and optional hooks | Generated callbacks on Linux via Node-API, not a device | Offline replay only (#53398) | No device run |
| `navigation` / `usage_windows` / `agent_names` | [Five catalogs](../../spec/fixtures/navigation/README.md), both alias spellings, four accounts and ten product names, bounded matrices | All fixtures under CheckJNI, debug/test only | All fixtures, independent C11 client | | All fixtures through the helper and registered hooks | Compile and declaration checks only | No production reader switch (#52648) | No device run |
| `due_groups` / `attention_decay` / `screen_input` | [Nine lists](../../spec/fixtures/due-groups/cases.json), [four windows](../../spec/fixtures/attention-decay/cases.json), [11 policies](../../spec/fixtures/attention-decay-policy/cases.json), [15 records](../../spec/fixtures/screen-input/README.md) and bounded matrices | All 93 results under CheckJNI, host/debug only | All 93, independent C11 client | | All 93 through the helper and optional hooks | Compile and declaration checks only | Offline replay only (#52866) | No device run |
| `approval_policy` / `screen_link` / `screen_video` | [80 approval cells](../../spec/fixtures/approval/README.md), [17 link](../../spec/fixtures/screen-link/README.md) and [20 video](../../spec/fixtures/screen-video/README.md) frames, bounds and malformed records | All 117 under CheckJNI, host/debug only | All 117, independent C11 client | | All 117 through the helper and optional hooks | Compile and declaration checks only | Offline replay only (#53038) | No device run |
| `screen_tiers` | [13 ladders, 14 receiver timelines and 29 policy timelines](../../spec/fixtures/screen-tiers/README.md), threshold and refusal tests | All 56 under CheckJNI, host/debug only | All 56, independent C11 client | | All 56 through the helper and optional hooks | Compile and declaration checks only | Offline replay only (#53105) | No device run |
| `speakers_align` / `agent_highlights` / `todo_push` | [23 timelines](../../spec/fixtures/speakers-align/cases.json), [four inventories](../../spec/fixtures/agent-highlights/ranking.json), [eight decisions](../../spec/fixtures/todo-push/todo_decide_push.json), bounded matrices and refusals | All 35 under CheckJNI, host/debug only | All 35, independent C11 client | | All 35 through the helper and optional hooks | All 35 via the Linux Node-API host, not the device loader | Offline replay only (#53152) | No device run |
| `todo_counts` / `pref_scope` / `file_types` | [11 filed lists](../../spec/fixtures/todo-counts/README.md), [nine snapshots](../../spec/fixtures/pref-scope/cases.json), [two real files](../../spec/fixtures/file-types/README.md), bounded matrices and refusals | All 22, host/debug only | All 22, independent C11 client | | All 22 through the helper and optional hooks | Exports and declarations checked, module not loaded | Replay only (#52668) | No device run |
| `timeline_highlights` / `todo_wait` / `onboarding` | [7 transcripts and 3 cold overlays](../../spec/fixtures/timeline-highlights/README.md), [14 wait reasons](../../spec/fixtures/todo-wait/README.md), [8 setup traces](../../spec/fixtures/onboarding/cases.json) and bounded matrices | All 32 under CheckJNI, host/debug only | All 32, independent C11 client | | All 32 through the helper and optional hooks | Compile and declaration checks only | No production reader switch (#52876) | No device run |
| `turns` / `task_index` | 57 static turn cases and five task-index cases + receipt; four operation cases have host-JNI coverage | Turns 57 + 10 operation checkpoints; task index 5 + receipt | Turns 57; task index 5 + receipt | Turns 57; task index 5 + receipt on macOS (#8952) | Turns 57 + 10 operation checkpoints (#9235); task index 5 + receipt | Turns and task-index NAPI unexecuted; host turns is not #8808's Linux loader | Native everywhere | No domain-specific physical run; acceptance blocked |
| `answer` | 15 question + 9 recommendation cases (#9233), including newline / NBSP / TAB trimming, and the draft each click leaves (#9238) | Full 15 + 9 | Full 15 + 9 | Full 15 + 9 on macOS (#8952 plus #9233) | Full 15 + 9 through host projection | Not measured | Native everywhere | No domain-specific physical run; acceptance blocked |
| `stream_chunks` / `stream_repair` | Split 21; repair covers fence, table, final-marker, inline, math-end and plain-open-fence source-derived assertions | Split 21; repair 21 fence + 6 end, 22 table + 15 end, 14 final-marker, 51 explicit inline + 13 boundary, 6 explicit math end + 57 boundary expectations and 342 mixed-reply prefixes; plain fence 5 explicit + 31 boundary | Split 21; repair 80 complete objects (#9241); plain fence 5 explicit + 31 boundary (#9563) | Split 21 on macOS; repair not implemented | Split 21; repair 80 complete objects (#9241); plain fence 5 explicit + 31 boundary (#9563) | Split NAPI unexecuted; repair and plain-fence NAPI exports committed, real NAPI not executed | Native everywhere | No domain-specific physical run; acceptance blocked |
| `viewed_images` | Source-derived ordinary/folded leaf and turn ownership | Ordinary/folded leaf plus identity, ordering and error controls | Ordinary + folded complete objects (#9017) | 28 complete objects + 8 no-line boundaries on macOS (#9237 / #9246) | Ordinary post-overlay + folded complete objects (#9577); no-image/malformed/wrong-expectation controls | NAPI export committed, real NAPI not executed | Native everywhere | No domain-specific physical run; acceptance blocked |

`scripts/ci/core.sh` exercises the cargo, C ABI and ArkTS-host columns, including generated-codec and OHOS declaration
checks. `:core:rustcore:test` is the real host-JNI suite; `:core:data` / `:feature:agents` host tests cover their
adapters. SwiftPM's recorded macOS results (#7160, #8972) are reproducible with `native/app-core/scripts/build-apple.sh`
and `xcrun swift test --package-path apple/Packages/PersonaCore -Xswiftc -warnings-as-errors`; this Linux environment
cannot rerun them. Those reports used later Xcode versions, so Xcode 26.0 remains unverified. A C header symbol, a
generated Swift type, a compiled OHOS feature or a host fake is not itself a replay result.

The StreamRepair boundary is deliberately narrower than full Markdown repair: fence recognition/repair, the bounded
table scanner, final unfinished block-marker hold-back, scalar inline repair and math-end classification have cargo
and real host-JNI evidence. Their C ABI and ArkTS-host replays (#9241) cover the named fence/table/marker inputs,
including inherited inline expectations; they do not replay the complete inline or math corpora. The separate
`projectPlainOpenFence` Kotlin/JNI projection (#9515) replays five explicit Apple assertions and 31 source-derived
controls, taking the caller's exact drawn-info-string list as input. The independent Linux C ABI client and real ArkTS
host helper replay that same corpus (#9563) through separate `{text}` projection entry points. There is no SwiftPM,
real-NAPI or production-adapter coverage. Rendering, timing/coalescing and production adapters remain out of scope. #8227 was a duplicate-key snapshot correctness bug and is
closed. It does not close
the separate Android performance follow-up: #9048's lock-free dispatch and owned-JNI-byte hand-off have overlapping
host A/B distributions, and the original emulator / device go/no-go evidence remains unresolved as recorded in the plan.

## Agents Needs You (#51762)

`persona_core::needs_you::project` takes one manager's complete `{sessions, interactions, mutes, quiet}` snapshot.
It projects the [Agents fixtures](../../spec/fixtures/needs-you/README.md), not the separate U8 request/event model.
Cards and terminal waits fold under their listed ancestor, including side chats. Muting applies to that ancestor,
not to each card before folding. Mirrors, unavailable question sources and queued or unconfirmed answers are display
copies, not pending asks. A supervisor's card suppresses the asking session's dialog, not another session's wait on
the same row. `rows` keeps muted, quiet and held-question rows. `badge_rows` is the counted subset in the same
order; its length is both `badge` and `header` (also the filter).
[The counts sample](../../spec/fixtures/counts/view_samples.json) supplies `bot_homes`, a subset of `badge` omitted
when zero. The Rust, C11, host JNI and ArkTS replays compare complete results without applying `known_differences`.
Rows and cards use the UTC instant, not the local date or the spelling of the offset. The shared timestamp parser
accepts `Z`/`z` or `±HH:MM` and keeps nanoseconds. A malformed timestamp still rejects the snapshot; a missing one
sorts first. The host bindings also replay `rows_go_oldest_first` with mixed offsets against its original result.

`persona_core_project_needs_you` returns an owned JSON buffer (empty on failure). `NativeBridge.projectNeedsYou`
returns an empty string on failure and is excluded by `release-android` and the packaged symbol check. Neither
client replaces its shipped counts. HarmonyOS registers `coreProjectNeedsYou` through `CoreProjections` for the
local badge and bot tally only. `counts_view` still wins. Before the current interaction read, with any manager-sent
`Session.view`, beyond the synchronous adapter budget (200 session, card and quiet-key records combined), or on
an absent or rejected hook, the app keeps its existing AgentView path without truncation. The `host_replay`
projection `needs_you` runs the same Rust logic, not the device NAPI runtime.

## Bot rows and attention (#52456)

These are off-thread, input-only replays of existing hub decisions for native client developers. They neither
contact a computer nor send a notification. The hub still handles permissions, live state and delivery.
The [manifest](tests/agent_summaries_manifest.json) pins the case names and order, not the answers.

`agent_bots` takes one tagged request. Supply the authorized roster or chat list **after** folder filtering.

| `operation` | Other fields | Result |
| --- | --- | --- |
| `row` | `computer`, `roster` | `title`, `previewText?`, `canSend`, `rankTimeMs`, `bot`. The roster's `blocked` flag disables sending; `state: "blocked"` means a chat needs the user. |
| `order` | `rows`, `pins` | `order` (row IDs) and `needsYou` (waiting bots, not the sum of their open items). Waiting leads, then pinned within each group, then most recent activity, then ID. An unfamiliar status reads as idle. |
| `chats` | `machineId`, `node`, `mayCreate` | The first 200 chats in node order. `canCreate` requires both the node capability and the caller's grant. The machine ID comes from the registration, not the answer. |

The default `agent-bots` feature shares the visible Markdown reader with session search without lowercasing
labels. The Android Release build omits that feature. The projection drops empty optional fields, not zero counts.

`attention` takes `{sessions, interactions, mutes, cap?}` from one manager. The sessions already carry `state`;
all pending cards have been announced. Unlike `needs_you`, this is Persona Link's summary: muted agents, children
and agents awaiting an assistant decision count. Hidden, quiet, assistant and supervisor-only rows do not.
An eligible row uses its oldest standing card handed to the user, or its oldest standing card if none was handed
over. A handed form alone can notify but cannot stand for the row. In that case, or without a card, the item is
`screen`. The summary orders by UTC nanoseconds before rendering whole seconds. The default `cap` is 20;
`needs_you` counts all rows and `more` counts the omitted ones, even for `cap: 0`.

Run `PERSONA_AGENT_SUMMARIES_TRACE=1 cargo test --locked -p persona-core --test agent_summaries_projection -- --nocapture --test-threads=1`
to emit requests only. Compare `agent_bots-input:` with Go's `RowOfBot` through `BotSource.Sessions`, `orderBots`
and `Service.BotChats`; Web reads the rows, sorts with `personalOrder` and checks the chat responses. Compare
`attention-input:` with `fleetlive.LinkAttention` after dropping texts and envelope metadata. For a custom cap,
take the requested prefix of the full Go order. Web checks the badge, membership, mutes, notification and route,
not the representative or ordering. The fixtures remain the shared, independent expectations.

Rejected input returns an empty owned C buffer, an empty JNI string or a NAPI error. The optional HarmonyOS
hooks use `projectAgentBotsOrFallback` and `projectAttentionOrFallback` with the caller's decoder and pure-TS
fallback. No production page switches readers. Neither pair of C/JNI functions ships in Android Release.

## Assistant entries (#51873)

`persona_core::entries::project` takes one manager's `{conversation, conversation_machine?, main, now, todos, sessions, interactions,
plans, feed, views?, excluded_cross_chat_spaces?}` snapshot. Supply `now` as RFC 3339. The core reads no clock
and keeps no state. It computes
[the shared lists](../../spec/fixtures/entries/README.md) before screen-specific filters. Each asking Agent has
one task home. The shared lists use Apple's one-hour review deadline; `android` replaces lists when Android keeps
a review in progress or limits pending plans to the current conversation. Web separates all supervisor reviews.
`web_verify` marks calm checks for all three readers,
`web_parked` separates parked rows on Android and web. A real wait without background work has null activity.

`tray` counts distinct running groups with a counted member, parked groups, open reviews, verifications and new
finished rows. It includes folded and uncounted rows. Needs you has no tray count in this contract: the screen
also handles its own session and deferred cards. This replay does not replace the manager's published tray or
`counts_view`. All 64 full snapshots and 13 tray-only cases come from the shared `spec/fixtures/entries/` tree.
The [native manifest](tests/entries_manifest.json) pins names and order only. Only `tray/cases.json` limits comparison to `tray`.
`tray/views.json` contains wire samples, not projection inputs.

The [To-dos rules](../../docs/assistant/todo-status-sop.md) distinguish an unseen turn from a closed task.
`finished_unseen` is still open: the Go, web, Apple and Android tray readers check the open bucket before
Finished. An unaccepted live delivery stays in progress even after Seen. A stopped Agent's old background
count cannot undo acceptance or keep an idle task out of Parked or Shelved. The activity shown on an open
row is separate from the working flag used by triage. The 24-hour window starts at the accepting review, not the delivery.
A real resumed turn takes precedence. So does a working child folded into an idle Agent, unless the Agent is
waiting for a reply. The tray preserves unread replies and trusts a manager-supplied Agent view over child counts.
`supervision.progress.at` contributes to the 48-hour inactivity check, not the one-hour review deadline.
The raw `parked` state suppresses a previous interruption even when the hold record is missing. The manager
tray requires that record to treat the state as a current hold.

The caller supplies the nonblank space IDs that Main must skip in other conversations' pending plans. An explicit
`excluded_cross_chat_spaces: []` allows every space. Omitting the list preserves the older snapshot contract:
only plans with no space or an empty space can cross conversations. Local plans are never excluded by space,
and Android only lists local plans. Referenced message cards need no body to wait for Send (#51978).

A folded request can keep its source run pending. Only the row that gets the card uses its time to sort.
To identify a fold under the conversation itself, supply `conversation_machine` or include its session.
When both are missing the manager keeps the folded home rather than guessing the machine. See the
[fixture notes](../../spec/fixtures/entries/README.md#replay-the-shared-cases) for partial-page differences.

The C ABI returns an owned buffer (empty on failure). JNI `NativeBridge.projectEntries` returns an empty string
on failure. `release-android` excludes both exports. HarmonyOS registers `coreProjectEntries` only when available;
a rejected call returns an empty string, not a zero tray. No production consumer switches to this projection.
ArkTS host tests substitute the Rust helper for the native module; they do not load NAPI or exercise a device.

## To-do triage (#52131)

`persona_core::triage::project` replays the [To-do status table](../../docs/assistant/todo-status-sop.md#decision-table)
for one authorized snapshot, not the manager's newer board or badge. Pass `{operation, input}` without case names
or expectations. Use a background thread for synchronous calls. The operation and input objects are closed;
additional fields on hub records are ignored. Blank or duplicate task and session identities, malformed instants
and wrong record shapes fail the request. A linked session absent from the snapshot is stopped.

| Operation | Input | Output |
| --- | --- | --- |
| `triage` | `{now, sessions, todo, restored_at?}` | `{section, rule, last}` with the latest activity in UTC |
| `groups` | `{now, sessions, todos, include_quiet}` | `{sections, open, shelved, finished, cancelled, hub_legacy?}`; nonempty sections contain rows of member IDs, lead first |
| `related` | `{todo}` | `{keys}` in PR, issue, normalized title, plan order, omitting absent keys |

Instants are RFC 3339 with nanosecond comparisons. `due_at` takes precedence over a date's inclusive 23:59:59 UTC.
The first matching rule wins. Seeing an unsupervised turn does not close it. An open concern cannot be accepted,
shelved or grouped by inference. Its fresh, unseen report counts as finished even while visible in `just_done`.
The native and hub section is `pr`; the Web fixture reader calls it `parked`.

Filter quiet tasks before calculating coverage or rows. An active replacement must share work identity, not just
a plan. A finished sibling can also cover a failed start through a shared closed plan. Cancellation never covers
a failed start. Counts are per task before folding, not per lead. Members sort by urgency, supersession, latest
activity and ID; rows sort by the newest activity of any member, then lead ID.

The shared cases agree on retries. Outside them, two older readers disagree: Web keeps retryable failures
apart from history and does not let a second failed start count as a replacement. The hub's `triageRelatedRoots`
partitions on `done_at` instead. Its coverage pass can treat a failed follow-up with a prior Agent round as
active work on the same identity, but not as a completed plan sibling. The default rows keep retries separate.
Only when that legacy policy changes a result, `hub_legacy` contains its full rows and four counts for comparison.
The retry matrix asserts both results, including absence of the extra object when they agree.

Rust, the independent C11 client, `TriageBindingFixtureTest` and `harmony/tests/core-host/triage.test.mjs` pin
all [92 names in order](tests/triage_manifest.json) and read the original [inputs and expectations](../../spec/fixtures/triage/README.md).
They compare `last` where specified and read omitted `cancelled` as zero. For differential checks, run
`PERSONA_TRIAGE_TRACE=1 cargo test -p persona-core --test triage_projection -- --nocapture --test-threads=1`
from this directory. Each `triage-input: ` marker precedes a generated request, never its answer.

Failure returns an empty owned buffer from `persona_core_project_triage`, an empty string from
`NativeBridge.projectTriage` and an error from `coreProjectTriage`. The optional HarmonyOS hook returns an empty
string on failure, distinct from a valid empty list. The host helper takes the place of the device NAPI module.
Android `release-android` omits both C and JNI exports. No production To-do reader changes.

## Sidebar chats (#52106)

`persona_core::sidebar_chats::project` takes one assistant's `{assistant, conversations, running?, needs_you?,
task_chats?, filed?, recent_limit?}` snapshot. It returns the ordered `directions`, `pinned`, `groups` (tag, color and chat
IDs, including empty groups), `waiting` and `recent` sections. IDs name logical conversations, not execution
machines. Blank or duplicate row IDs and invalid RFC 3339 updates reject the snapshot. Unset hub options may
be missing or null; a saved empty group list still overrides filters. Pins and manual order references are trimmed,
keeping the first occurrence as the hub does. Saved order comes first, then newer UTC milliseconds and bytewise
ID. A missing time sorts last.

Legacy directions take precedence over pins. With orthogonal pins, only pinned directions list their filed chats;
other directions enter the ordinary pool and can inherit Waiting from the tree. Pins precede the task filter.
`task_chats` is the optional set of resolved scheduled-chat IDs (absent or null means none). The caller supplies
membership after the task/run lookup, continued-chat exclusions and any legacy title matching. Only blank or missing
origins consult it. `recent_task_chats` opts back in. A blank legacy `state` takes the same path as missing state
for cards, errors and old `status` values. Web's raw `activityOf` skips `""` but not whitespace-only strings;
Rust also treats those as missing. An explicit nonblank state or a current view still wins (#52221).
The first matching group wins, then Waiting. Filing under a drawn direction removes a chat from Recent only.
Running and unread rows keep their order without consuming ordinary places (default five, zero unlimited).
Client-specific attention folds, selected rows and local sort modes are outside this shared projection.
For a legacy unread turn stopped by a usage limit with no reset, the replay follows Web's hidden unread dot.
If that dot depends on a timed reset, it declines the snapshot rather than reading a clock or guessing the time.

Rust, C11, host JNI and the ArkTS host compare the same [39 cases](../../spec/fixtures/sidebar-chats/README.md)
against an [ordered list of names](tests/sidebar_chats_manifest.json). Only `input` reaches the core. On failure,
`persona_core_project_sidebar_chats` returns an empty buffer, `NativeBridge.projectSidebarChats` an empty string,
and `coreProjectSidebarChats` an error. The optional ArkTS hook returns an empty string on rejection. A successful
empty sidebar has five empty arrays. Android `release-android` excludes both the C and JNI exports. On HarmonyOS
only a background task calls the synchronous projection for [Recent ordering](#harmonyos-equivalent-computations-unchanged-ui).
The ArkTS host uses the Rust helper, not a device NAPI library.

The Rust suite checks 4,704 combinations of direction and pin modes, overlapping tags, filing, attention and
limits. To compare the matrix, original cases and seven compatibility probes with Web's `personaChatOrder`, run from `native/app-core`
with Node.js 24 and the locked `web/` dependencies installed:

```sh
cargo test --locked -p persona-core --test sidebar_chats_projection differential_against_web -- --ignored --nocapture
```

## Background rounds (#52221)

`persona_core::background_fold::project` reads `{items}` for **one settled round**, starting with a user input.
It returns `{folds, lock?, marked?}`: the default and all-classes fold decision, the settled timeline reason and
the ID marked on a display copy for older readers. No case name, expected result, clock, preferences or live
state enters the call. The [shared cases](../../spec/fixtures/background-fold/README.md) cover patrols, scheduled
runs, conversation relays and supervision. It does not split pages, classify feed cards or replace the hub's
live verdict. A legacy opening without `injected` can carry a user-level supervision digest, a resume after a
usage limit or a wake in its text. These stay visible. Quoting a marker alone does not establish provenance.
A pasted owner envelope stops inference from text, not an explicit hub source. An old relay must include
matching sender and reply IDs; only an adjacent owner quote with a message ID protects that relay. With a
client message ID, the persisted source must match a manager delivery: an A2A conversation must carry the
same relay ID, and a supervision segment must not contradict its delivery ID. Ordinary app messages and peer
messages cannot establish this provenance by quoting a source block.
Unknown origins and incomplete calls stay visible; invalid identities, mixed rounds and ambiguous tool pairings
reject the request rather than borrowing another call's result.

A closing answer takes precedence over the last failure for marking. Later work clears progress prose, not a
failure. Every `schedule_run_quiet` call needs a valid receipt to suppress the closing answer. A clipped
dispatch envelope invalidates that evidence and a clean supervision finish, even for a non-action tool.
Only a clean supervision finish can suppress subsequent runtime noise. A refusal or interruption still counts. A
missing `task_review`, `task_plan` or `ask_escalate` receipt is an owner alert attempt even before a later silent
finish. A lock need not imply a mark: Web needs the hub's page lock to keep a run cut off mid-command outside the group.

A reaction segment must bind both `relay_id` and `reaction_id` to its delivery. Without an independent class it
has an `unknown` timeline lock even when the failure is marked. A bound subscribed notice protects the owner's
input even if its body looks like a follow-up.

`{items}` follows raw `prompts.ItemSource` and `FormalReplies`. Neither recovers a scheduler segment from
metadata alone. For a separate structured history replay, `{items, display: "structured"}` also preserves the
last failure of a bound patrol, follow-up or scheduled task when there is no closing answer. Compare this case
with `prompts.StructuredItemSource` and `lastRoundFailure` on the **original** items. This is not an assertion
about raw `FormalReplies`. The choice of display reader never authorizes folding or changes the timeline lock.

The bounded tests cross four sources, prior errors, tool outcomes and final items, then vary silent receipts,
tool failures and resumed work. Run `PERSONA_BACKGROUND_FOLD_TRACE=1 cargo test --locked -p persona-core --test background_fold_projection -- --nocapture --test-threads=1`
to emit each `background-fold-input: ` request without answers. Compare `FoldBackground`, `FoldBackgroundSelected`,
`MarkFormalReplies` and the first settled `TimelineEntries` record. Feed that record to Web's `mergeRoundLocks`
and `projectChatLines`; separately verify that raw failures stay visible without it.

The C11 client, `NativeBridge.projectBackgroundFold` and the optional ArkTS `coreProjectBackgroundFold` hook
replay all 20 cases off the UI thread. Invalid input yields an empty owned C buffer, an empty JNI string or a
NAPI error. Missing and rejected hooks leave `projectBackgroundFoldOr` to call its pure-TS fallback. Android
Release exports neither replay symbol. No production page calls the projection.

## Transcript fold summaries (#52259)

`fold_changes::project` and `fold_sources::project` take the same `{items}` run, without a working directory,
precomputed fold or UI state. Only a matching tool result can contribute. Changes use the last result for each
call ID; sources use the last successful result, as in the Go folder. An omitted ID or tool name cannot form a
match. Tool arguments are arbitrary JSON: non-objects cannot supply a path or URL. Item fields may grow, but
malformed runs, positional records and extra envelope keys are rejected. A valid run always returns `{changes: [...]}` or
`{sources: [...]}`, including empty lists.

- Edits accumulate by cleaned slash path in first-edit order. A terminal newline ends the last line if the other
  side is empty or also newline-terminated. The Myers forward pass counts a full replacement above 60,000 combined
  lines or 6,000 edits. A unified patch counts only hunk lines; a patch with no hunks represents the whole file.
  A permanent clipping note anywhere in the input makes the file inexact, even after a later complete edit.
- Opened pages precede searches. A `Links: ` line selects JSON entries for that result, keeping complete objects
  up to a cut. Otherwise a clipped result drops its last line before parsing double-space-separated titles and
  URLs. The first ten distinct HTTP(S) URLs retain their spelling. Later mentions can still fill a missing title.
  Titles longer than 200 Unicode scalar values keep 199 and an ellipsis.

The [ordered manifest](tests/fold_summary_manifest.json) stores names only. Rust, the independent C11 client,
host JNI and the ArkTS host compare every complete result to the two shared fixture files. The C functions return
an empty buffer on refusal, `NativeBridge.projectFoldChanges` and `projectFoldSources` an empty string, and NAPI an
error. The optional ArkTS hooks return an empty string on failure. These synchronous replays belong off the UI
thread. No screen calls them. Android Release exports neither pair of C/JNI symbols; both ABIs keep the same 12 JNI
methods. Host replay does not load a device NAPI module.

The default Rust tests check bounded matrices against independent expectations, including a longest-common-subsequence
oracle. With Go, Node.js 24 and the locked Web dependencies installed, run the following from `native/app-core` to
compare the same matrices and 24 fixtures to Go's `foldChanges` / `foldSources` (a test overlay) and Web's
`segments` + `turnChanges` / `turnSources` (Vite). The comparison drops Web's display path and represents absent
lists as `[]`. A separate probe pins an existing difference **outside the single-receipt contract**: if a failed
receipt repeats a successful search ID, Web's live step ends in an error while the Go fold and Rust keep the last
successful search. The adapter never filters receipts to make the two match.

```sh
cargo test --locked -p persona-core --test fold_summary_projection differential_against_go_and_web -- --ignored --nocapture
```

## Runtime session search (#51974)

`persona_core::session_search::project` ranks an already authorized set of runtime rows for local search. Supply
`{query, now, machines, pins, interactions, sessions}`. The clock and any row timestamps are RFC 3339 instants,
including numeric offsets. The result is an array of `{machine_id, session_id, score}`. Higher scores come first,
then newer `updated_at` (nanoseconds), then the UTF-8 order of the hub's escaped JSON identity tuple. A missing
update can use `state_since` for the window only. Missing or duplicate identities and invalid times reject the
snapshot. The caller owns authorization and the inventory. This is not the server's paging, archive merge or
transcript search, and does not change `sort` or the hub's ranking.

Only explicit operators filter. Alternatives within a dimension are OR, different dimensions are AND. Unknown
operators stay literal. The last recognized time window wins; `48h` and `2d` still mean an inclusive 24 hours.
A title prefix scores 100, a title substring 80, all words in the title or location 60, and a match that also
needs metadata or visible answer text 40. Operators alone score 30 and a blank query 1. Non-offline rows get
five more points, as in the local palette. `is:archived` narrows the caller's rows. It does not import the
server-only `include_archived` merge (which suppresses the bonus and discounts a separate archive hit by one).
`model:` checks the raw model and launcher as well as the display name. Free text searches the label, not
the routing prefix or raw identifier. The case-folded labels follow
[the shared model display cases](../../spec/fixtures/model-names/README.md); they never select a model.
The locked CommonMark parser reads last answers and work summaries independently; the HarmonyOS rendering
projection remains behind `markdown`.

Rust, the C11 client, `SessionSearchBindingFixtureTest` and `harmony/tests/core-host/session-search.test.mjs`
check the same [ordered manifest](tests/session_search_manifest.json) against [the original corpus](../../spec/fixtures/session-search/cases.json).
Each reader passes just the context and one query. All 32 expected arrays are independent of the projection.
The same readers also replay [two Web compatibility cases](../../spec/fixtures/session-search/web-compat.json)
without changing the server corpus. When neither a view nor a nonempty state is available, the shared legacy
view decoder resolves pending work and errors before the search applies the non-offline bonus. A named Herdr
tab can replace a blank title or shell prompt for title scores, while the original title remains location
evidence. The projection ranks snapshot data, not localized placeholder text.
`[]` is success. Invalid input returns an empty owned buffer from `persona_core_project_session_search`, an empty
string from `NativeBridge.projectSessionSearch` and an error from `coreProjectSessionSearch`. The optional ArkTS
hook returns an empty string on failure. The host helper substitutes for the NAPI module; no device code runs.
Android `release-android` excludes both C and JNI search exports. The Android release build and notice task
also disable default features, so the new `session-search` feature and its parser stay out of that variant.
Host and debug builds enable the feature by default. Use a background thread for these synchronous calls.

## Chat search (#52095)

`persona_core::chat_search::project` takes one authorized hub item, not a query or a fixture case. The result is
`{fields: [[group, text], ...], index: string | null}`. A valid item with no searchable text returns an empty
array and a null index. Only user words and assistant replies enter the index. The fields also include quoted
contexts, file names, thinking, tool names, string values in tool input order, tool output and events. As in
[the shared contract](../../spec/fixtures/chat-search/README.md), the hub supplies `injected.line` and any detail;
this projection does not translate legacy prompts, cut snippets, search history or persist an index.
Without a display line, a recognized legacy model prompt (including a nonempty answer-again request) adds
neither fields nor an index. Delivered notices remain searchable in the chat, but not as the owner's words.
The index checks explicit sources, leading source records, complete relays, wait-wake IDs and legacy automated
notice prefixes. An ordinary app ID protects a pasted notice; a manager-derived ID alone proves nothing. A
leading owner mark or malformed source metadata prevents guessing a sender from an inner quote or ID.
Withdrawn items have no in-chat fields on Android, but still participate in the hub's history index. Escaped
literal context tags are restored for the bubble only. On older messages without a source, the Web client's
hidden side-conversation marker is removed before either output so it cannot enter a snippet.

The assistant field keeps its Markdown. The index follows the hub's line-based `searchPlain`, including clipped
bold, expressions and literal code. Restored code spans share a byte budget of 16 MiB or the input size,
whichever is greater, so repeated reserved characters cannot expand a small item without limit.
It shares delimiter matching with `markdown` and card label recovery with
`session_search`, not the rendering tree or session search's case folding. For cards without fallback text,
the field omits the payload as on Web; the index keeps the hub placeholder. Tool inputs must be decoded from
wire JSON, not a key-sorted map.

Rust, C11, `ChatSearchBindingFixtureTest` and `harmony/tests/core-host/chat-search.test.mjs` compare all
[20 original results](../../spec/fixtures/chat-search/cases.json) against one [ordered name list](tests/chat_search_manifest.json).
Use a background thread for these synchronous calls. A refusal returns an empty owned buffer from
`persona_core_project_chat_search`, an empty string from `NativeBridge.projectChatSearch` and an error from
`coreProjectChatSearch`. The optional ArkTS hook returns an empty string on failure. `host_replay` substitutes
for the device module; no production search consumer changes. Android Release excludes both exports and
builds without the `chat-search` feature or its `regex-lite` dependency.

## Inbox list and section bar (#52084)

`persona_core::inbox::project_json` takes one `{operation, input}` document. For `inbox_list` add
`section_titles` alongside `input`, with a heading for each of `action`, `working`, `fyi`, `noise` and `done`.
The caller scopes the snapshot to one inventory and supplies pending interactions with their search titles.
The core reads neither a clock nor a localization catalog. It does not change the hub's decisions or the global
unread badge.

The [native manifest](tests/inbox_manifest.json) pins the operation and ordered names per file, not globally:
`old_hub_without_status` occurs in both `status.json` and `bar.json`. Its five test headings come from the
[Android list strings](../../android/core/designsystem/src/main/res/values-zh/strings_core.xml), not the expected
objects. Rust, the C11 client, `InboxBindingFixtureTest` and `harmony/tests/core-host/inbox.test.mjs` compare
all 65 complete [fixture results](../../spec/fixtures/inbox/README.md), including every intermediate search step.

- `inbox_item_state` (2) keeps triage separate from completion. `hub_inbox_order` (3) orders by decreasing
  update instant. The five `inbox_list` files (26) instead preserve cached order, reordering only the positions
  with equal, present update instants within each section. Done sorts newest first and waiting cards oldest
  first. Equal instants use ascending ID (`ties.json`'s `expected`, not `ios_expected`), including numeric offsets.
- Done takes precedence over a known open status, then the tier. Working never folds. Source compares the
  account, Group includes bots, and item search covers only title, sender, preview and summary. Both item
  and interaction search use single-character case comparisons as in Kotlin, without trimming the query.
  A session mute overrides an explicit allowance, which overrides a space mute. The unfiltered `action_count`
  excludes cards; the filtered section and bar counts include them.
- `inbox_bar` (23) keeps the selected option even when empty. Unfiltered day counts can make Done available
  without a loaded row. All stacks loaded sections and can show Done below a caught-up state.
  `inbox_bar_landing` (7) uses the item's section. `inbox_bar_search` (4) saves the pre-search choice until
  clearing the text, even after a manual pick. Entering starts a new visit. The bounded tests also cover
  section and mute precedence, the empty-state decision table, and two-step search traces.

Run these synchronous projections off the UI thread. Failure returns an empty owned buffer from
`persona_core_project_inbox`, an empty string from `NativeBridge.projectInbox`, or an error from `coreProjectInbox`.
Android `release-android` excludes both the C and JNI symbols. The optional HarmonyOS hook returns an empty
string on rejection, never a fabricated empty list. Host replay uses real Rust in place of the device NAPI module.
Localized follow-up text, showcase and handoff memory are separate contracts.

## Deep links (#52246)

`persona_core::deep_links::project_json` is an offline replay for native client developers, not a navigation
handler. Each call takes one JSON object with an `operation` and the fields below. The input contains no
fixture names, profile aliases or expected fields. It cannot pair a hub or dispatch an action.

| Operation | Other input fields | Result |
| --- | --- | --- |
| `build` | `page` with decoded values | `{path}` as written by [the hub](../../server/internal/deeplink/deeplink.go) |
| `links` | `page`, `base` (a public HTTP(S) address or an empty string) | `{web, app}`; no base means `web` is empty |
| `parse` | `url`, ordered `hubs` of `{id, addresses}`, optional `desktop` (default false) | `{page}` or `{page: null, reason}`; `desktop: true` also requests the filtered `route` when available |

The 15 shared page kinds come from the [fixture contract](../../spec/fixtures/deep-links/README.md). The writer
uses Go's `PathEscape` for each segment and `QueryEscape` for nonempty values in table order. For Settings it
writes `purpose`, `channel`, `connector` or `extension`; the reader also understands `state` and `integration`.
Client-only screens and Settings actions are not part of the projection.

Knowledge kinds and Settings tabs decode to distinct enums that keep unrecognized values as `Unknown(String)`.
An empty list kind opens `/kb`; an empty entry kind or unknown kind cannot name a page, so both writers reject it.
A future Settings tab, unlike a kind, is a query hint. Go writes its spelling without an item and Web reads it as
Settings without selecting a tab. The native projection preserves this distinction.

[Owner paths](../../spec/fixtures/deep-links/owner-paths.json) follow Web's `parseSettingsPath`. A list owner is
also the default for an unowned detail, including a nested market or channel item. Query managers precede the
path owner. Keep a second distinct owner as `otherManager` for integrations so a conflict stays visible. Decode
legacy `sources` state once, but leave the inner state escaped for an integration's `-sources` route. Older
pushes used `/settings/extensions/-market/<market>/<id>`. Return the canonical `integrations` tab for those
links, as the [route table](../../docs/protocol/deep-links.md) requires. Web resolves the same item one step
later, in its [legacy integration router](../../web/src/views/settings/integrations/compat/legacy-routes.ts).

For web links, match the host without case or IPv6 brackets and compare effective ports, not schemes. Match
whole raw path prefixes before unescaping, preferring the longest, then the first profile. A web host that is
not a native pairing identity (for example an internationalized name not in ASCII form) stays external. An app
link without `hub` targets the current hub implicitly. A page naming an unpaired hub is `external`, never a
fallback to the current hub. Unknown pages and action hosts are `not-a-page` even with their own `hub` key.
Malformed app authorities, credentials, controls and traversal
are `unsafe`. The reader decodes each field once for identity. Up to eight path decoding passes check safety
only, never rewriting the ID or moving an escaped slash into the route structure. Desktop keeps the escaped
path and filters the query in input order with its own form encoding. A safe path such as `/admin` can have a
Desktop route even when it is not a native page. Neither `unsafe` nor `external` carries a route.

Run these synchronous calls off the UI thread. Invalid requests return an empty owned buffer from
`persona_core_project_deep_links`, an empty string from `NativeBridge.projectDeepLinks` or an error from
`coreProjectDeepLinks`. The optional ArkTS hook returns an empty string on failure, distinct from all three
JSON refusals. No production page calls it. Android `release-android` excludes the C and JNI symbols.

Rust, C11, host JNI and the ArkTS host compare all 110 [original cases](../../spec/fixtures/deep-links/cases.json)
with the [ordered names](tests/deep_links_manifest.json) pinned separately per section. The 14 explicit routes
are additional assertions, not extra fixture cases. Host replay substitutes the Rust helper for a device NAPI
module. The default Rust tests also check encoding, paired profile order, prefill limits and refusal matrices.

For the optional differential, install the locked Web dependencies and use Node.js 24, Python 3 and the server's
Go toolchain. Run from `native/app-core`:

```sh
cargo test --locked -p persona-core --test deep_links_projection differential_against_go_web_and_desktop -- --ignored --nocapture
```

The runner adds a test with `go test -overlay` to call the existing fixture adapter, `Web` and `App` (894 writes).
It loads Web's `appPage`, `linkRoute` and `pageOfPath` and Desktop's `parseDeepLink` (3,436 page and route checks,
plus 114 Desktop refusals). It also checks both app schemes, all eight kinds and the 21 tabs with their item keys.
For ten intentionally invalid kinds, the low-level Go helpers still produce strings. Both readers reject these
as non-pages, and the native writer rejects them before emitting a link. The JS readers do not classify native
rejection reasons. Those and overlapping paired hub addresses are checked against the native contract.

## Pending card actions (#52322)

`persona_core::card_actions::project_json` replays a single snapshot offline for native client developers. The
hub still decides every production card. This comparison never answers a question, selects a destination for the
user, grants permission or replaces a server-provided card. Run the synchronous projection off the UI thread.

Pass just the `input` object from [the shared contract](../../spec/fixtures/card-actions/README.md), not the case,
its expected result or its history:

- `decision` takes `facts`, `expired` and optionally `direction_leaders` (the caller's current leader conversation
  IDs). Select the first nonblank direction, supervisor or origin before testing membership. Only a current leader
  gets an `ask_in_direction` target, directly after `ask_in_main`. Compare the latest review and dismissal by instant.
  A refused recorded answer keeps only `later` and enabled `dismiss`, even without a review.
- `interaction` takes the wire `interaction`. Derive the class, `requires_review` and secondary actions from its
  fields, ignoring any old `card`. The terminal command heading uses an ASCII word boundary.
- `reply_draft` and `write_back` need no other input. Both use `confirm_send`; only the draft has secondary actions
  here. Write-back buttons belong to its separate offers.

The [wire schema](../../schema/wire/card-actions.schema.json) generates `PendingCard` and both closed enums,
including raw unknown values. Regenerate with `python3 scripts/gen/extension_schema.py` from the repository root.
A valid request without a card returns `{}`. Invalid input returns an empty owned buffer from
`persona_core_project_card_actions`, an empty string from `NativeBridge.projectCardActions` or a NAPI error from
`coreProjectCardActions`. Android Release exports neither the C nor JNI replay. The optional HarmonyOS registry
leaves a missing hook unbound and returns an empty string on failure. No production page calls it.

All four replays check [33 ordered names](tests/card_actions_manifest.json) against the original table and compare
four [additional cases](../../spec/fixtures/card-actions/leader-and-review.json) separately. The bounded suite adds
2,304 decision states, 48 ownership and dismissal cases (including missing and null leader lists), 3,072 interaction
states and 64 command boundaries. The optional differential runs all 5,525 inputs through `DecisionCard`,
`DecisionCardWithDirection`, the real interaction
JSON writer, `ReplyDraftCard` and `WriteBackCard` using a Go test overlay. It needs Python 3 and the server Go
toolchain. From `native/app-core`:

```sh
cargo test --locked -p persona-core --test card_actions_projection differential_against_go -- --ignored --nocapture
```

## Side-session folding (#52194)

`persona_core::side_fold::project` replays the [side-session examples](../../spec/fixtures/side-fold/README.md)
from `{sessions, interactions, paged?}`. It returns the manager's sparse `fold` additions, ordered root `rows` and
ordered `cards` with separate `home` and `chat` targets. It reads each row's existing `state`, never a clock or
message content. Keys pair a machine with an opaque session ID. Blank or duplicate identities are rejected.

On a complete inventory, child links take priority over side links, and a side cannot be a tab lead or worker.
The manager's `sidePair` admits only same-kind links: an Agent under an Agent or an Assistant side chat under an
Assistant conversation. `tabSeat` excludes every Assistant row, even if its side parent is missing. Explicit child
links are independent. The hub keeps archived Assistant rows but omits archived Agents. An orphan subagent has no
root row of its own; its cards remain reachable. Like the hub index, this includes Codex delegates identified only
by a parent thread, parent session or different root ID. A private thread ID never creates a fold edge.
Walk down from the roots, carrying the nearest side and counting each descendant's **own** state once. This leaves
cycles and paths into them untouched without recursion. On a page, use the supplied placements and `children`
without inferring edges or producing a new fold. Cards can carry their own placement when their session is off-page.
A non-subagent row whose parent is missing stays visible. The replay does not cover cross-machine subagent
placement or local seen overrides. The manager still owns live placements and counts.

Rust, C11, `SideFoldBindingFixtureTest` and `harmony/tests/core-host/side-fold.test.mjs` check the complete results
against the same [15 names in order](tests/side_fold_manifest.json). To compare all of them and the bounded models
with the real readers, run from `native/app-core` with Go, Python 3, Node.js 24 and the locked Web dependencies:

```sh
cargo build --locked -p persona-core-ohos --example host_replay
PERSONA_CORE_HOST_REPLAY="$PWD/target/debug/examples/host_replay" node --test tests/side_fold_differential.mjs
```

The [differential test](tests/side_fold_differential.mjs) takes requests without answers from `PERSONA_SIDE_FOLD_TRACE`.
A temporary Go test overlay calls `foldInventory` and `withTask` for full snapshots, or `FileCards` on already
decorated pages. It checks membership with `PlanIndexPass` and the hub's `roots` filter, and state with `FoldedState`.
Web reads the manager's complete inventory with `foldRows`, `activityOf`, `requestHome` and `cardChat` for the
15 fixtures and 5,731 bounded inputs. A separate 36-case probe covers legacy delegation metadata. Here the hub
recognizes 12 orphans without an explicit `is_subagent` bit. Web's local `foldRows` on the raw inventory keeps
those rows; the test pins that difference and also checks Web on the hub's actual roots, which agree with Rust.
The Rust suite alone needs neither Go nor Web.

Call off the UI thread. On rejection `persona_core_project_side_fold` returns an empty owned buffer,
`NativeBridge.projectSideFold` an empty string and `coreProjectSideFold` an error. Both native exports are absent
from Android Release. The optional HarmonyOS hook signals unavailability with an empty string;
`projectSideFoldOrFallback` keeps the caller's pure TypeScript reader on absence or failure. No page switches readers.

## Link classification and permission titles (#52421)

These are offline projections for native client developers. Pass one JSON object to `project_json`, off the UI
thread. The [manifest](tests/link_routing_permission_title_manifest.json) pins names and order only; all four
replays compare the complete JSON result with the original fixture. Neither projection makes an authorization
decision, reads the clock or performs IO.

- `link_routing`: `{url}` returns a JSON string, one of `public`, `private`, `metadata` or `invalid`. The 8,192-byte
  limit applies to the UTF-8 URL, not its JSON envelope. Check the raw authority before browser canonicalization,
  use IDNA for host mapping, and accept only strict decimal IPv4 and bracketed IPv6 literals. The node's full
  metadata list and fixed-layout transition addresses take precedence over private-network consent. A `public`
  name is **unresolved**. Only the hub and node can check DNS, rebinding and consent before opening a link.
- `permission_title`: `{tool_name?, command?}` returns `{key}` or `{key, values: {what}}`. The twelve recognized
  tool names take priority over the four shared method/path rules. An unrecognized command contributes its first
  trimmed line, then the tool name; no information yields `{"key":""}`. This is a localization pick only.
  A hub-written summary, actual preview, approval and execution remain with their existing owners.

A malformed request, including a positional array or injected expectation, returns an empty owned C buffer, an
empty JNI string or a NAPI error. The optional HarmonyOS hooks return an empty string on error and remain unbound
when absent. `projectLinkRoutingOrFallback` treats unavailability and unknown results as `invalid`;
`projectPermissionTitleOrFallback` invokes the caller's local reader on failure. A reader with platform-only
routes must also decline the generic fallback key in its decoder to retain those matches. No page switches readers.

`link-routing` enables the IDNA library for the default C build, host/debug JNI and the HarmonyOS binding. This
adds Unicode data to builds that export the classifier. A smaller ASCII-only stub or normalizing width alone
would misclassify some protected names. Keep the same parser behind the exported functions; do not infer a
platform package or download size from a host library. Android Release disables default features and excludes
both C/JNI pairs. The packaging test checks that the Release dependency graph used for notices excludes IDNA on
both targets. The title projection and its Rust and C boundary tests do not require the URL feature.

From `native/app-core`, with Go, Python 3, Node.js 24 and the Web client's locked dependencies installed:

```sh
cargo test --locked -p persona-core --test link_routing_permission_title -- --include-ignored --nocapture
```

The optional batch uses `netaddr.Validate` with the fixture resolver and both consent settings, Web's
`classifyLinkURL` and `permissionTitleKey`, and HarmonyOS's `permissionTitleSpec`. Common cases must agree exactly:
50 URLs plus 3,360 states, and 16 titles plus 1,635 states. Separate probes assert each reference result as well
as the Rust result, so an upstream policy change fails the test rather than silently changing the comparison:

- Go and Web differ on 81 probes. Rust follows the stricter classification for additional metadata addresses,
  embedded IPv4, host mapping (including the node's simple lowercase before IDNA), malformed escapes, numeric
  suffixes and names under `localhost`. On eight further inputs both references accept, Rust rejects empty ports,
  empty labels and Unicode whitespace or controls.
- HarmonyOS matches 11 extra commands involving task aliases, deletions or multiple trailing slashes. Rust follows
  the shared Web table and falls back to the command. Platform-specific routes stay outside the shared core.

## Legacy notices and device prompts (#52502)

These two replays are for native client maintainers. Run them off the UI thread. They have no clock, storage,
network, navigation or UI dependency. The [native manifest](tests/injected_star_prompt_manifest.json) records only
names in order. Rust, C11, host JNI and the ArkTS host compare the entire result, not just the state name.

- `injected` accepts `{text}` **after** the caller has selected unmarked user text without an app message ID or
  peer sender. The hub's structured metadata wins. Never pass a whole item or use this compatibility parser to
  infer provenance for a new message. It strips only leading context blocks. An owner marker or unreadable metadata
  in the first source block vetoes recognition. It matches the [legacy grammar](../../docs/protocol/protocol.md#messages-injected-by-persona).
  A match includes `kind`, `state` and the canonical fixture `line`, omitting empty `title`, `machine` and `detail`.
  Only scheduled runs can have detail. There is no inferred `todo_id`. Ordinary text successfully returns JSON
  `null`. Reject more than 64 KiB of UTF-8 text or a request over 512 KiB rather than classifying a prefix.
- `star_prompt` accepts `{state,now,event}` (at most 4 KiB), returning `{state,pill,card,toast}`. All fields are
  required, including explicit nulls for no event or no cooldown. Supply nonnegative signed 32-bit launch counts
  and thresholds and nonnegative signed 64-bit Unix milliseconds. Keep the original JSON digits across JS bridges
  outside the safe integer range. The first threshold is 20. Later doubles at least once from `max(1,threshold)`
  until past the count or capped at the signed maximum, and waits 259,200,000 ms. The card can return at equality.
  Star suppresses all three prompts, not the launch count. Onboarding records `welcomed` even after Star. Screen
  conditions and persistence stay with the host.

An invalid request returns an empty C buffer, a non-null empty JNI string or a NAPI error. The optional
`projectInjectedOrFallback` and `projectStarPromptOrFallback` hooks call the supplied fallback on an unavailable
symbol, an exception, an empty string or a decoder returning `undefined`, **not** on a decoded `null`. Neither C/JNI
pair ships in Android Release. No production page switches readers.

The [injected corpus](../../spec/fixtures/injected/README.md) removes the frozen `system_lost_tasks` from its
original position and appends [the current case](../../spec/fixtures/injected/split/lost_tasks.json) last. Of the
18 results, 15 are notices and three are null. The optional [Go/Web batch](tests/injected_differential.mjs) checks
these and 3,280 combinations of context, source, title, marker, schedule, body, wake and restart inputs against
`prompts.ParseInjected` and Web `parseInjected` with the real zh-Hans catalog. Three additional probes pin Go-only
recognition of the English stopped-task variant, localized wake marker and usage-limit continuation. Rust and Web
leave those three as ordinary text. Ten other probes cover ambiguous leading context or source metadata. The
native fallback keeps all ten visible. These readers still match the task notice after each prefix:

| Prefix condition | Go | Web | Android Kotlin |
| --- | --- | --- | --- |
| `/>` inside a quoted title | yes | no | no |
| `>` in a title before the user source attribute | no | yes | yes |
| Reaction with a conflicting relay ID | yes | yes | no |
| Owner `author` followed by non-owner `Author` | yes | no | no |
| Non-owner `author` followed by owner `Author` | no | yes | yes |
| Only `Kind`, or a whitespace-only `kind` | yes | no | no |
| Numeric `author` | no | yes | no |
| Null `author` | yes | yes | no |
| Numeric source title | no | yes | yes |

Run from `native/app-core` with Go, Python 3, Node.js 24 and the locked Web dependencies installed:

```sh
cargo test --locked -p persona-core --test injected_star_prompt -- --include-ignored --nocapture
```

`InjectedStarPromptBindingFixtureTest` compares the host JNI results with Android's Kotlin implementations. Its
legacy fallback still says the node restarted, not Persona on the assistant's computer. Check the frozen line
separately on the one fixture and on 0 through 6 stopped tasks, plus 2,336 matching text variations. All
[13 prompt cases](../../spec/fixtures/star-prompt/README.md) match. The 18,480-step matrix covers six event inputs,
eight flag combinations, five cooldowns, eleven launch counts and seven thresholds. Of these, 18,200 match Kotlin;
280 try to increment the maximum count. A separate pair checks the last safe cooldown start and the next millisecond.
Where Kotlin wraps an increment or a deadline negative, Rust rejects the transition instead of persisting a negative
state. No Android reader changes.

## Model names and file kinds (#52423)

For client maintainers comparing local display rules, not for choosing a model or opening a file. Both projections
accept one JSON object. The caller keeps the raw ID, chooses the glyph and shade, and runs comparisons off the UI
thread. No production page changes readers.

| Projection | Request | JSON result |
| --- | --- | --- |
| `model_names` | `{"operation":"display","id":"route/seed-lite-261124-1[1m]"}` | `{"name":"Seed Lite","context":"1M"}` |
| `model_names` | `{"operation":"same","picked":"seed Lite","answered":"seed-lite"}` | `true` |
| `model_names` | `{"operation":"compact","input":"Gemini 4 Neon"}` | `"Neon"` |
| `file_kinds` | `{"name":"/work/report.PDF"}` | `{"kind":"pdf","color":"red"}` |

`same` describes reply attribution only. A tier alias may match two distinct versions, so do not deduplicate by it.
`compact` is for a narrow visual label, never a tooltip or accessible name. Session search shares the reference,
window, route, snapshot and version parsers. Its original folded label keeps internal whitespace, strips a standalone
window before trying the launcher, and trims trailing slashes without re-reading a window. Display requires a name
before the window and can read a trailing route as a name.

`FileKind` and `FileKindColor` are closed. A null color inherits its surroundings. A leading dot by itself is not
an extension. Folders ending in `/`, unknown names and ambiguous `.key` files return `{"kind":"other","color":null}`.
Web's `ReferenceIcon` passes a directory flag to `FileGlyph` before the extension table is consulted.

`persona_core_project_model_names` and `persona_core_project_file_kinds` return an empty buffer on invalid input.
`NativeBridge.projectModelNames` and `NativeBridge.projectFileKinds` return an empty string. None of these symbols
ship in Android Release. NAPI throws on rejection. The optional `coreProjectModelNames` and `coreProjectFileKinds`
hooks signal failure with an empty string. The `OrFallback` helpers retain the caller's pure TypeScript reader on
absence, exception, empty response or decode failure. JSON `false` and `""` are successful results.

Rust, C11, `DisplayBindingFixtureTest` and `harmony/tests/core-host/display.test.mjs` read the original tables.
The [optional differential](tests/display_differential.mjs) sends only requests to the Rust host, the Go formatter
via a test overlay and Web via Vite. It covers 164 model operations plus 2,610 bounded probes, and 426 filename
requests plus 2,080 path and suffix probes. Run from `native/app-core` with Python 3, Go, Node.js 24 and the locked
Web dependencies:

```sh
cargo build --locked -p persona-core-ohos --example host_replay
PERSONA_CORE_HOST_REPLAY="$PWD/target/debug/examples/host_replay" node --test tests/display_differential.mjs
```

## Kept views and token counts (#52479)

For maintainers comparing native readers. Neither projection subscribes to events or changes stored views.
The manager still owns the numbers; a surface still decides which managers it needs.

- `counts_views` takes only `{given:{kept},when}` from [the kept-view cases](../../spec/fixtures/counts/README.md#kept-views)
  and returns `{kept,totals}`. The eight events follow D10/D13. A null arrival, offline manager or restarted hub
  keeps the view. Only a **strictly higher** revision replaces it within an epoch. Any different epoch replaces it.
  Manager removal or unavailability affects just that pair; sign-out or missing hub support removes that hub.
  The result is ordered by hub then manager. Each raw view survives unchanged, including unknown fields. The
  hub's 16 KiB limit applies per view, counting its original UTF-8 bytes including internal whitespace, not the
  enclosing replay request. The reducer adds `counts[id].n` for present IDs only, never copied totals or row lengths.
  Unknown events, ambiguous sources, invalid ordering or count fields and overflowing sums fail the request.
- `token_count` takes `{tokens}` as signed 64-bit integer JSON and returns `{text}`. Pass the original digits, not
  a JavaScript number round trip. The default `decimal` rounding uses integer arithmetic for three significant
  digits, half up on the magnitude, as in Kotlin. `rounding: "binary64"` replays Go, Web, HarmonyOS and Apple:
  divide first, then multiply and round, retaining whole trillions past 1,000T. Both match all 26 examples. At
  `1005` they give `1.01K` and `1K` respectively; at the signed maximum, `9220000T` and `9223372T`.

Malformed requests return an empty C buffer or JNI string and throw in NAPI. Neither C nor JNI replay export ships
in Android Release. The optional `coreProjectCountsViews` and `coreProjectTokenCount` hooks leave the caller's
pure TypeScript reader in charge on absence, failure or rejected output. Use `binary64` to compare with that formatter.

Rust, the C11 client, host JNI and the ArkTS host use the same [ordered case names](tests/counts_manifest.json).
The [optional differential](tests/counts_differential.mjs) runs the original cases, 800 combinations of sources
and events (including explicit nulls), a 13-step sequence, 32 open-ID probes and 320 signed numeric probes.
It checks the Kotlin readers against JNI, Web and HarmonyOS against the Rust host, and the original Go formatter
and relay via a test overlay. For open IDs the Kotlin decoder sees only its generated fields; the full payload and
all totals are checked separately. The hub relays views; it does not implement the client's retention policy.
Run from `native/app-core` with the Android test toolchain, Node.js 24, the locked Web dependencies, Python 3
and Go, separately from `scripts/ci/core.sh`:

```sh
cargo build --locked -p persona-core-ohos --example host_replay
PERSONA_CORE_HOST_REPLAY="$PWD/target/debug/examples/host_replay" node --test tests/counts_differential.mjs
```

## Tool call presentation (#52404)

For developers comparing Agents transcripts, `persona_core::tool_names::project` handles a single call without
executing it. Pass the [fixture](../../spec/fixtures/tool-names/cases.json) fields `check` and `input`, plus `tool`
for `tool_subject` or `command_line`, or optional `skipping` for `arguments`. Never send the fixture name or result.
The closed request rejects missing inputs, unknown checks, positional records and extra fields. Tool input itself
can be any JSON. `humanize`, `server_name`, `table_name` and `mcp_label` require a string.

[Swift naming](../../apple/Persona/Views/Chat/ToolNaming.swift) and [row subjects](../../apple/Persona/Views/Chat/ToolViews.swift)
are the reference. Split MCP names at the last `__`. Another server retains its whole name for table lookup, even
when it calls a tool named `Bash`. Unknown tools prefer a nonblank descriptive field, then the first string by
key. Known rows can keep whitespace that the unknown-tool fallback trims. Argument rows keep their field IDs,
labels, code face and **line budget** (1 or 3, not a deletion of later lines). Clip at 300 extended graphemes.
A flat array skips null elements; nested arrays or objects use compact, key-sorted JSON. Scalar whole numbers
use the exact signed integer when possible. Nested numbers follow the reference JSON encoder instead. The
payload decoder reads each numeric literal as a Double without enabling `float_roundtrip` for unrelated
transport decoders. Ordinary field IDs use canonical string comparison; nested JSON sorts the original keys.

Typed projections keep counts and delays separate from text. `project_json` uses the English reference strings
only for parity. Production localization, machine lookups, module-specific step descriptions and all UI remain
with the clients. Run this synchronous replay off the main thread. An absent label or command is JSON `null`,
an empty subject is `""` and an empty argument list is `[]`. Failure is an empty buffer from
`persona_core_project_tool_names`, an empty string from `NativeBridge.projectToolNames`, or a NAPI error from
`coreProjectToolNames`. Android Release enables neither the `tool-names` feature nor the two exports. HarmonyOS
uses the optional hook for background name and label reads. `projectToolNamesOrFallback` uses the caller's reader on
absence, error or unsupported output, not on a valid empty result.

Rust, C11, host JNI and the ArkTS host compare complete results in [manifest order](tests/tool_names_manifest.json).
`ToolNamesBindingFixtureTest` additionally compares 740 generated requests with Kotlin `ToolNaming` and
`toolSubject`. The [ArkTS host test](../../harmony/tests/core-host/tool-names.test.mjs) checks 360 calls against
`ToolNaming.ts`. Separate controls keep differences outside the corpus visible: Kotlin caps code points rather
than graphemes, uses scalar formatting for nested negative zero and large integers, and handles some prefixed
built-ins and whitespace differently. ArkTS uses the inner server of a relay for its browser labels. Neither
reader changes those rules. Run `scripts/ci/core.sh` at the repository root and `./gradlew :core:rustcore:test` in `android/`.

## Reply language and avatar seed (#52572)

For native maintainers comparing existing readers offline. These synchronous projections run off the UI thread.
They neither replace the node's `text_lang` on live replies nor change a client's image pipeline.

- `reply_language` takes `{text, full_size?}` and returns `{lang, offer}` with all three keys (`zh-Hans`, `en`, `ja`).
  `full_size` must fit the node's nonnegative signed 64-bit byte count. As in `transcript.Unclipped`, only a
  positive size removes the last clip note. `textlang.Of` samples the first
  8 KiB at a UTF-8 boundary. Fences, code spans, link targets and tags are removed before address-like runs.
  Han and kana count individually, Latin by word. The leader needs twice the other units combined. Six or more
  Han and kana give Japanese at 20% kana or above, Chinese below 10%. English needs four Latin words, at least
  two common words and a common-word share of at least 20%. No decision returns `lang: null` with all offers true.
  The script ranges follow the server's Unicode 17.0, including the letter and digit additions to the locked
  Unicode 16 category table. Compare the first hyphen-separated subtag without regard to case, as on Web and Apple.
  Android and HarmonyOS also trim and split on underscores. A future family such as `fr` compared with `fr-CA`
  would hide the button on Web; the typed native reader keeps it for an unknown family on either side.
- `look_colors` takes **bytes**, not a JSON array or an encoded image. Pass a nonempty whole number of straight
  sRGB RGBA8 pixels, at most 1,048,576 (one 1024-square still crop). The first pass selects a peak in 36 hue bins,
  favoring the lowest tied index. The second counts channel values in the peak and its two circular neighbors.
  Taking the lower median in each 256-value histogram needs no per-pixel allocation. The JSON string `"#787878"`
  is a valid sparse crop, not the response to a partial pixel. Web ignores trailing bytes and has no crop-size
  guard in its pixel function; the native boundary rejects empty, misaligned and over-budget buffers.

Rust, C11, host JNI and the ArkTS host check [the ordered cases](tests/reply_language_look_colors_manifest.json).
PNG decoding is test-only: Python 3 standard-library zlib for Rust and the ArkTS host, system zlib for the
independent Linux C11 client, and ImageIO for the JVM. The C ABI returns an empty owned buffer on failure,
JNI a non-null empty string, and NAPI an error. Android Release exports none of these C or JNI functions.
`coreProjectReplyLanguage` and `coreProjectLookColors` are optional. The ArkTS helpers use a caller-supplied
pure TypeScript fallback on absence, failure or unusable output. The host uses the Rust helper, not a device module.

The bounded tests cover 56,056 language mixtures and 12,776 filter and hue cases. The optional
[differential](tests/reply_language_look_colors_differential.mjs) adds the fixtures, prose probes and 2,048
mixed samples per domain. It calls the Go node and hub functions via a test overlay, then Web's `offersTranslation`
on the Go languages and `extractLookColor` on the same bytes. Run from `native/app-core` with the Go toolchain
required by `server/go.mod` (Unicode 17.0), Node.js 24 and the locked Web dependencies installed:

```sh
cargo test --locked -p persona-core --test reply_language_look_colors differential_against_go_and_web -- --ignored --nocapture
```

## Sidebar and usage replays (#52648)

For maintainers comparing native readers offline. Pass a single input object, never the fixture's answer or
metadata. Run these synchronous projections off the UI thread. No production page calls them.

- `navigation`: `{catalog,record}` returns `shown` (flattened in section order), `more`, `visible_keys`
  (page order before grouping) and `sections` with ordered page keys. Supply the host's available catalog after
  eligibility checks and module-specific migrations. A missing or empty `sidebar_enabled` hides **all** entries.
  Omission wins even for Settings. Placement reserves explicit extension slots before filling up to three grouped
  extensions automatically, before masking. A new page travels with its next ordered neighbor. `{pages}` instead
  normalizes [legacy aliases](../../spec/fixtures/navigation/sidebar-page-aliases.json) without consulting the catalog.
  Shared assignments win over aliases; a repeated JSON key is not an alias. Null lists and assignments behave
  as empty ones. Unavailable keys, group metadata and unrecognized fields survive. A saved empty group ID means
  the built-in section. It cannot declare an extension group (`UIGroup` in the extension manifest schema), so
  in a malformed catalog it cannot claim one of the three automatic slots.
- `usage_windows`: `{now,accounts}` takes the [manager's response](../../spec/fixtures/usage-windows/visibility.json)
  and an explicit RFC 3339 instant. `rows` retains each input ID in sequence, its `stale` decision and the indices
  of visible windows. `visible` lists IDs with at least one such window. No account labels or quota values are
  copied. `{now,account}` returns just the stale boolean: the flag or a valid `stale_at` at or before `now`.
  Only `hide_stale_windows` retires a meter on that basis. Independently, samples older than three days and
  windows that have reset are excluded. As in Web, a missing or empty reset stays open; a nonempty reset must
  parse and be in the future. Missing or invalid sample and stale timestamps impose no deadline.
- `agent_names`: `{kind}` returns a name; `{kinds}` returns a parallel array, including repeats. All readers use
  the [ten product spellings](../../spec/fixtures/agent-names/names.json). The default `session` trims and folds
  known aliases, treats a blank ID as the original default agent, and keeps a trimmed unknown ID in its original
  case. For a single session `display_name` overrides the product and `label` is an unknown-ID fallback. Use
  `reader: "apple_usage"` or `"android_usage"` for historical shares: an empty ID is JSON `null` and an unknown
  ID is verbatim. Apple folds icon aliases; Android matches program IDs without trimming and keeps the reported
  spelling for pi and opencode. Additional local marks and live driver discovery remain outside this catalog.

The [manifest](tests/sidebar_usage_manifest.json) pins fixture identities, ordered section metadata and individual
meter decisions. C11, host JNI and the ArkTS host replay all four files. A malformed request returns an empty
C buffer or a non-null empty JNI string, and raises a NAPI error. None of these C or JNI exports ship in Android
Release. The optional HarmonyOS hooks use the caller's pure TypeScript fallback when absent or unsuccessful.

The [differential](tests/sidebar_usage_differential.mjs) runs the same input matrices against Web's `readPrefs`,
`arrangeSections`, `displayUsageAccounts` and `agentName`. A Go test overlay checks the actual masks before and
after `Record.Apply`, the manager's published policy, per-account staleness and the names with built-in driver
descriptors. Go does not lay out sections or supply the entire client name catalog. Run from `native/app-core`
with Go, Python 3, Node.js 24 and the locked Web dependencies:

```sh
cargo test --locked -p persona-core --test sidebar_usage_projection differential_against_go_and_web -- --ignored --nocapture
```

## Forwarding, relative time and tool arguments (#52736)

For native maintainers replaying existing message contracts offline. Run these synchronous operations off the UI
thread. They do not open a link, read a clock, consult a timezone database or change what a production page shows.

- `forward` accepts an `operation`. `budget` takes `count` (1–30) and returns the per-message code point limit.
  `url` takes `machine`, `session` and `item`. It writes a session link and escapes `#`, `&` and `+` in an item so
  neither a fragment nor form decoding can change its identity. `write` accepts `blocks` in the
  [fixture shape](../../spec/fixtures/forward/README.md), optional `chat_order` (transcript item IDs, missing
  picks last), `note` and `cut_note`. The host supplies display text, titles and localized notes; a shortened
  block requires a nonblank cut note. Omit the note to serialize just the blocks. `read` takes `message` and
  returns `{blocks, groups, rest}`. Groups index the original leading blocks, including positions occupied by
  non-forward separators. An unresolvable forward stands alone. Unknown attributes survive; no role is inferred.
- `time_rule` takes RFC 3339 `at` and `now`, plus `calendar`. Use `{source:"timestamps"}` only if both offsets
  already describe the viewing zone, `{source:"offset", minutes}` for a fixed offset east of UTC, or
  `{source:"local", at:[y,m,d], now:[y,m,d]}` for two host-resolved Gregorian days in any IANA zone.
  The result is the [form](../../spec/fixtures/time-rule/README.md), not localized text. Clock skew ahead reads
  `just_now`. A past time across midnight reads as a date even within 45 seconds (as in the native calendar
  readers; Web checks the 45-second threshold first). On the same day use the exact elapsed time, not a
  pre-rounded second, and cap hours at 23 even on a long daylight-saving day.
- `input_clip` takes `{encoding:"go"|"sdk", json:string}` and returns the actual JSON bytes. The hub counts
  original wire bytes and keeps in-budget documents byte for byte. The SDK counts the object as encoded by
  `JSON.stringify`. Non-objects pass through. Each mode reproduces its own handling of separators and numeric
  notation. Two string passes precede one priority queue of attached containers: arrays before objects, then
  largest width, then UTF-8-key preorder. Only detached subtrees are summed again. The marker is outside the
  queue, but its root comma and every additional count digit cost bytes. The [escaped object](../../spec/fixtures/input-clip/README.md)
  keeps 254 fields in Go and 271 in the SDK; comparing either against the other's serialized size is incorrect.

The four host clients use the [ordered manifest](tests/message_projection_manifest.json) and a Python 3
[fixture expander](tests/message_projection_cases.py) that never calls Rust. The 12 forward operations include
one URL reconstructed from the read case and the reversed pick order of the multi-message write. Compare entire
results, including all retained fields and exact encoded bytes for both sets of 21 tool inputs. C returns an empty
buffer on error, JNI a non-null empty string, and NAPI an error. The optional ArkTS hooks take a decoder and a
pure TypeScript fallback. Android Release exports none of the six new C and JNI functions.

Run the [reader differential](tests/message_differential.mjs) from `native/app-core` with Go, Node.js 24,
Python 3 and the locked Web dependencies. It calls Web's context, grouping, ordering and date readers, the
runtime SDK's `clipInput` and the actual Go `clipJSON` through a test overlay:

```sh
cargo test --locked -p persona-core --test message_projections differential_against_web_go_and_runtime -- --ignored --nocapture
```

## Rewind and in-place editing (#52822)

For maintainers comparing native decisions offline. Pass `{operation, input}` off the UI thread. `input` is the
normalized request in the [shared fixtures](../../spec/fixtures/rewind-edit/README.md), not a full session or a
fixture row. Results include explicit nulls. Neither a successful projection nor a failure authorizes a mutation.

- `eligibility` separates the action label from availability. An idle Assistant may have no running process;
  a starting one is busy. With a capability record, missing `send` denies access as on Go, Apple and Android.
  A missing `rewind` never grants Assistant access. For legacy Agent terminals only, use an explicit driver
  behavior or the original terminal heuristic. Unknown roles grant no access; unknown activity contributes no
  busy signal. Supply normalized source and withdrawal flags so relayed or withdrawn text is not recalled.
  Two guest combinations outside the shared cases differ across existing readers. Like Web and Apple, Rust
  checks guest access before ownership and hides editing for image-only input. HarmonyOS checks ownership
  first; Kotlin and Go offer Edit as new even for guest pictures. All refuse to rewind. The boundary tests
  pin these choices separately from the common differential.
- `rewind_points` uses the edit decision until `rewind_any_point` is advertised. With it, an explicit `rewind`
  is still required. Running turns need a stop, waiting messages do not, and only owner text can be restored.
- `branch_view` takes active items, feed, detached tails and a map of loaded payloads. An unloaded selection
  leaves the active projection intact. A loaded one always locks the composer. Only the prefix through the
  anchor and the recorded suffix are visible. An omitted payload anchor can come from the group. An explicit
  empty anchor starts before the first message. An unparseable timestamp disables time-based placement, not
  explicit card anchors. Merged versions take precedence over node-local numbering; a standalone snapshot
  without counts stays read-only with no numbered banner. The output carries IDs, not message bodies.

The [manifest](tests/rewind_edit_manifest.json) pins all 70 requests by name and order. Host JNI also calls
Kotlin's `Rewind.evaluate` on all 62 message inputs and `BranchView.resolve` on the eight snapshots. Kotlin
has no separate any-point reader. The local [differential](tests/rewind_edit_differential.mjs) compares all
three projections plus bounded combinations against Web and HarmonyOS. From `native/app-core` with Node.js 24
and the locked Web packages installed:

```sh
trace_dir=$(mktemp -d)
PERSONA_REWIND_TRACE="$trace_dir/requests.json" cargo test --locked -p persona-core --test rewind_edit differential_against_web_and_harmony -- --ignored --nocapture
../../android/gradlew -p ../../android :core:rustcore:test -PpersonaRewindTrace="$trace_dir/requests.json"
```

The trace contains the fixture and matrix requests only. Omit both trace options to run each suite separately.

`persona_core_project_rewind_edit` returns an empty buffer on failure. `NativeBridge.projectRewindEdit` returns
an empty string, never a successful decision. Neither symbol ships in Android Release. The HarmonyOS hook
`coreProjectRewindEdit` is optional. `projectRewindEditOrFallback` runs the caller's pure TypeScript reader
once on an unavailable hook, native failure or rejected result. The live readers supply a cache, not a synchronous replay.

## Graph layout, pending minutes and cache estimates (#52893)

For maintainers comparing readers off the UI thread. Each entry accepts one normalized snapshot, not a fixture row.
The [manifest](tests/graph_layout_minutes_wait_prompt_cache_manifest.json) fixes the order and names, not the answers.

- `graph_layout` accepts the fixture's `graph` with the current `folded` set. It validates the topology before applying
  folds (1–300 nodes, up to 600 edges). Missing layout and direction mean `tree` and `right`. Unsupported modes or
  directions refuse the replay rather than guessing geometry. A stale fold for a removed node has no effect. Reading
  depth is the first grouped depth-first visit, independent of longest-path layers. A folded control counts distinct
  hidden descendants, not those still reachable from elsewhere. `options.maxLeafRows` packs wide leaf runs into
  columns; `options.groupByTitle` groups across parents within a layer. Both are opt-in Web canvas options only.
- `minutes_wait` takes `{transcription?, minutes_state?, has_minutes}`. Only pending results with nothing already shown
  have a line. Only a finishing hub pass can show progress. Floor seconds done to minutes and cap at the rounded
  total (at least one). Bad or missing numeric hints omit both counts. Separately, `{hub}` replays the four fields
  checked by the ten publication examples: mode, state and, only for a started finishing pass with a known end,
  `final_done` clamped to `[0, end]` and `end`. The fixture shorthand implies hub mode; an explicit device or
  future mode yields only that mode, and an undecided empty mode yields JSON null. This replay never publishes data.
- `prompt_cache` takes `{prompt_cache, now, price?}`. Compare RFC 3339 instants inclusively; an unreadable expiry
  never expires. Compute the incremental USD amount even before expiry, pricing the write and read separately per
  million tokens and flooring the difference at zero. Only an explicit `one_hour` can use the optional hourly rate.
  No tokens, ordinary write rate or read rate means `extra_usd: null`. The retired notice stays retired.

C returns an empty buffer on failure. JNI returns a non-null empty string. Android Release exports none of these
six symbols. An unavailable HarmonyOS hook, a failed call or a rejected decode invokes the supplied pure TypeScript
reader once. The minutes reader supplies a cache; no page calls a native hook directly.

Run the [differential](tests/graph_layout_minutes_wait_prompt_cache_differential.mjs) from `native/app-core` with
Node.js 24, the locked Web dependencies and Python 3. It compares Python, Web and HarmonyOS layouts, Web canvas
options, both TypeScript wait readers and Web `modelCost`. The optional Android step compares the real Kotlin
layout against the same Python reference, without linking a feature into Core:

```sh
trace_dir=$(mktemp -d)
PERSONA_GRAPH_TRACE="$trace_dir/graphs.json" cargo test --locked -p persona-core --test graph_layout_minutes_wait_prompt_cache -- --include-ignored --nocapture
../../android/gradlew -p ../../android -PpersonaGraphTrace="$trace_dir/graphs.json" :feature:settings:testDebugUnitTest --tests '*ExtensionGraphLayoutTest'
```

## Session detail, provider import links and retained Inbox sources (#52938)

For native maintainers checking existing contracts without a running hub. All three off-thread projections take
`{operation, input}` (at most 512 KiB of UTF-8). A malformed request returns an empty C buffer, an empty JNI string
or a NAPI error. The optional ArkTS hooks run the supplied TypeScript reader once on missing symbols, call failure
or rejected results. Inbox readers consume only verified, completed results. Android Release excludes all three pairs of C and JNI exports.

- `session_info` takes `target: {machine_id, session_id}` inside `input`. `detail` adds `lookup` and the original
  JSON `body`. Reject conflicting IDs before reading deletion markers, archives or capabilities. Fill a missing
  machine on an archived Agent, never on unlisted history. An unlisted row needs an explicit read grant and send
  denial. Replace its capability table rather than merging it. `errors` takes the HTTP `status` and body **text**:
  only a readable, confirmed not-found response allows a prefix lookup. A 200 tombstone has no row; its native
  `deleted` classification is not an instruction to clear an outbox. Web records deletion only on a matching
  404/410 error. `server` replays `ResolveInfo` with the owner, listed row if present, optional deletion ledger
  and either `raw_body` or `call_error`. Keep the original body on passthrough. The hub treats a null session ID as
  absent and an empty status as unspecified. A failed RPC returns the archived row's own machine ID (empty for an
  old snapshot); a client fills the machine on accepting that row. A zero archive timestamp never replaces a node
  timestamp. Native clients clear pending switches on unlisted rows; Web retains that metadata without enabling it.
- `provider_import_link` accepts `encode` with a listed provider and an optional separately pasted key. It never
  reads a stored key. Preserve insertion order, compact UTF-8 and unpadded base64url. Try model details, IDs only,
  then no models. A non-shareable provider returns `payload: null`. The copy dialog follows browser URL syntax;
  the hub rejects malformed path escapes and percent-encoded ASCII host letters when importing. `links` accepts
  `{text}` and returns format, ordered draft fields and notes. Validate all endpoints before picking one. A valid
  payload with a shell expression in its endpoint names the provider in `url_shell`, not the rejected address;
  omit a name that itself resembles a credential or contains the pasted key. Never log the request, fragment or
  reply: a valid link may carry a key. This reader never opens a URL or runs a command. The hub remains the
  authority for parsing and saving. Shell and configuration-file imports are outside the link contract.
- `inbox_sources` accepts `presence` with a map of offers, including false entries, and optional `stored_sources`.
  Unknown retention keeps an entry visible. Source IDs come from the caller, not a compiled connector list.
  `options` trims and deduplicates `source_options` in wire order and returns the name, label and display label.

The [fixture adapter](tests/session_provider_inbox_cases.py) expands the [ordered manifest](tests/session_provider_inbox_manifest.json)
without calling Rust. Each host compares complete results, not only the decision tags. The optional
[differential](tests/session_provider_inbox_differential.mjs) also drives Go through test overlays and Kotlin through
isolated test sources, with no feature dependency in Core. It compares the real Web readers and ArkTS Inbox helpers.
It checks non-links separately when the general paste route goes on to parse a shell assignment after `&`.
From `native/app-core` with Go, JDK 21, the Android SDK, Node.js 24, Python 3 and the locked Web dependencies:

```sh
cargo build --locked -p persona-core-ohos --example host_replay
PERSONA_CORE_HOST_REPLAY="$PWD/target/debug/examples/host_replay" node --test tests/session_provider_inbox_differential.mjs
```

## Bot chats, passed-up cards and Markdown export (#52945)

For native maintainers comparing the existing implementations offline. The [ordered manifest](tests/chat_projections_manifest.json)
contains names, not answers. Run these synchronous replays off the UI thread. No app page calls them. Both the
session-row and pending-card requests use the 512 KiB limit; transcript export uses the larger frame budget below.

- `bot_sessions` accepts one **undecorated** `{row, seen_at}` as in the Go fleetstate test. An empty receipt means
  unseen. A bot has no inferred or retained question and its result counts as seen. Explicit runtime reminders still
  stand, and a pending card can still take priority. The result spells out `state`, `awaits_reply`, `unseen_result`,
  `asks` and `bot` even when the wire omits a zero value. Published rows still use the manager's decisions.
- `passed_up_cards` takes `{main, lead, manager, sessions, interactions, mutes?}` for the default manager on the primary
  hub. It returns the two conversations' **own** authoritative request IDs in input order, not Agent/task rows,
  display copies or a badge total. A folded child's home selects the conversation. Only the asker supplies the mute
  and hide switches. Compare both ordered lists with Android; Web docks its own cards first, so compare Main membership.
- `chat_export` takes `{meta, words, work, partial, items, time}` and returns one JSON string including its final
  newline. Supply `time: "utc"` to display RFC 3339 instants at UTC minute precision, or `"formatted"` for already
  formatted `ts` values. Provide the fixture's word templates and `partialUnknown` for partial history with no
  usable time. Withdrawn items are not retained: exclude them before choosing the first timestamp, grouping messages
  or pairing tool outputs. The first readable time on other items counts even for hidden work. Pass unique retained
  IDs and the original JSON field order for tool input. The SDK encoder preserves property order and number spelling;
  clip the pretty input and the result separately at 4,000 code points. A server cut takes the unnumbered warning.
  The host frame budget is 16 MiB; refuse oversize exports instead of claiming a complete file. Reading pages, device
  redaction, clipboard size limits and file writes stay with the caller.

Outside the fixtures, the reference readers differ. Web exports the raw history, including withdrawn drafts. Space
Pro skips their bodies but can still use their timestamps and tool attachments. The differential sends **retained**
items to both readers and also feeds Rust the unfiltered input to check that the result is the same. For malformed
scalar tool inputs the projection follows Web's `Object.keys`: a nonempty string has indexed characters, a boolean,
number or empty string has no keys. Space Pro instead serializes every non-null scalar. The raw Web checks also cover
CRLF notices and historical recovery tags; these are not claims of identical device clipboard behavior.

The `chat-replay` feature reuses the existing regex dependency and stays out of Android Release. An invalid request
returns an empty C buffer, a non-null empty JNI string or a NAPI error. Each optional ArkTS hook calls the supplied
pure TypeScript reader once on absence, exception or rejected decode. These are host checks, not device evidence.

Run the [live differential](tests/chat_projections_differential.mjs) from the repository root with Node.js 24, the
locked Web dependencies and Go. A test overlay calls fleetstate, `closeout.AskOf` and the wire encoder. The optional
trace carries Web Markdown for the real Space Pro reader, not Rust answers. The Host-JNI test independently compares
both trays with Android on all six delegation fields and 256 combinations each.

```sh
trace_dir=$(mktemp -d)
cargo build --locked --manifest-path native/app-core/Cargo.toml -p persona-core-ohos --example host_replay
PERSONA_CORE_HOST_REPLAY="$PWD/native/app-core/target/debug/examples/host_replay" \
  PERSONA_CHAT_EXPORT_TRACE="$trace_dir/exports.json" node --test native/app-core/tests/chat_projections_differential.mjs
android/gradlew -p android :core:rustcore:test
android/gradlew -p android -PpersonaChatExportTrace="$trace_dir/exports.json" :spacepro:testDebugUnitTest \
  --tests '*SpaceProWave39TranscriptMutationsTest.canonicalChatExport*'
```

## To-do write receipts, comment blocks and map tiles (#52982)

For native maintainers comparing existing contracts off the UI thread. The [ordered names](tests/todo_comments_map_manifest.json)
and [adapter](tests/todo_comments_map_cases.py) only repackage the original cases. Each call takes `{operation, input}`
(up to 512 KiB of UTF-8). Invalid requests return empty bytes in C, a non-null empty string in JNI or a NAPI error.
JSON `null` is a successful result. Each optional ArkTS reader runs its supplied TypeScript fallback once if the symbol
is missing, a call fails or the decoder rejects the result. No live reader changes. Android Release excludes the six
C and JNI replay symbols.

- `todo_writes`: `outcome` takes `route` (`message` or `answer`), `op_id` from the header, and the manager's `status`,
  `code?`, `delivered?` and `recorded?`. The fixture's manager fields are **inputs**, just as in the hub test. Never
  infer them from a scene name. The result separates the final `state`, logical `receipt` and `retention` (keep or
  forget the ID). An empty ID has no receipt (`null`). A successful handoff is delivered; only a pending 2xx with a
  matching manager and reference can settle later. `settle` takes that `write`, `todo_id`, `manager`, `delivery_ref`
  and ordered `events` (`role`, `manager`, `ref`, `delivered`, `handed?`). `settled_at` is the zero-based index of
  the first applicable event. This does not authorize a write or replace the hub's digest, claim, storage or retry.
- `comments`: `write` and `read` take the [shared draft and message shapes](../../spec/fixtures/comments/README.md).
  Clamp notes at 4,000 UTF-16 units before trimming. A quoted blank separates a note from the selection. A bare blank
  separates blocks; the next plain quote stays in the rest. Preserve the typed body on write, trim the rest on read.
  No leading block returns `null`. Web-only attachments and Markdown anchor metadata are outside this shared model.
- `map_tiles`: `descriptor` takes `config`, `lang` and the host's `defaults` (`url`, `en`, `ja`, `zh-Hans`). The
  manager owns the default template and translations. Distinguish no section from an explicitly blank or refused
  template. Reproduce the version from the trimmed source, coordinate system and zooms, not the attribution. Never
  log the offline source or open it. `read_base` accepts `{map_tiles}` with the hub reply alone. Only a supported
  hub path yields a base map. A zero upper zoom is a default in configuration and an actual limit in the reply.
  `is_shifted`, `gcj02` and `from_gcj02` take `{lat, lon}` in degrees. Exclusions win on shared rectangle edges.

The [optional differential](tests/todo_comments_map_differential.mjs) compares production readers using Go test
layers, a test-only Kotlin source set and Web modules loaded without a browser. It checks manager notifications
against the actual hub bus handler and passes the observed final state to Android both before and after tracking.
From `native/app-core` with Go, JDK 21, the Android SDK, Node.js 24, Python 3 and the locked Web dependencies:

```sh
cargo build --locked -p persona-core-ohos --example host_replay
PERSONA_CORE_HOST_REPLAY="$PWD/target/debug/examples/host_replay" node --test tests/todo_comments_map_differential.mjs
```

## Meeting echo, transcription problems and capability snapshots (#53189)

For native maintainers checking existing contracts off the UI thread. The [manifest](tests/meeting_capabilities_manifest.json)
pins names and order only. Each replay takes one object (at most 512 KiB), with no fixture metadata or answer.
Malformed requests fail with empty bytes in C, an empty string in JNI or a NAPI error. HarmonyOS tests explicitly
register optional hooks; the app does not bind them. The recording extension and server still own live decisions.

- `meeting_echo`: `{line: {start, end, text}, spans: [{start, end, text?}]}` in finite seconds returns `{echo}`.
  One span must both overlap within 0.5 seconds and contain at least 60% of the line's distinct scalar pairs.
  Compare NFKC lowercase letters and decimal digits, not bytes or words. A single scalar must occur in the span;
  an empty normalized line cannot match text. A missing or empty span text uses half the line duration without a
  margin. Zero-length and reversed lines use the start instant. The `meeting-echo` feature opts into the existing
  normalizer independently of `tool-names`.
- `meeting_transcription_problems`: `{extension_code}` maps job failures to `{problem, kind}`. `{problem}` instead
  classifies a hub code without changing it. An unknown job code becomes `upstream_failed`; an unknown hub problem
  keeps a JSON `null` kind. Never pass the upstream message or the expected kind into the reader.
- `capability_matrix`: supply all six booleans (`model_configured`, `launcher_installed`, `hub_online`, `push_enabled`,
  `channel_connected`, `work_queued`). The version 1 answer keeps the five rows in order and the most severe state.
  Only an offline hub with pending work carries `queued: true`.

The `status-replay` feature enables problem classification and capability snapshots without normalization.
The default host build and the OHOS adapter include both replay features. Android Release enables neither:
excluding just the C and JNI symbols can still leave exception tables for the unused decoders in the library.

The [optional differential](tests/meeting_capabilities_differential.mjs) runs the recording extension's `echo.IsEcho`
and `capturelive.problemOf` and the server's `capabilitymatrix.Build` through test overlays. It checks the original
cases, multilingual and binary64 edge cases, unknown errors and all 64 readiness combinations. From `native/app-core`
with Go, Node.js 24 and Python 3:

```sh
cargo build --locked -p persona-core-ohos --example host_replay
PERSONA_CORE_HOST_REPLAY="$PWD/target/debug/examples/host_replay" node --test tests/meeting_capabilities_differential.mjs
```

## Speaker alignment, agent highlights and to-do pushes (#53152)

For native maintainers comparing snapshots off the UI thread. The default `snapshot-replay` feature adds three
JSON projections to C, host/debug JNI and HarmonyOS. Android Release builds without this feature and exports
none of the six replay symbols. Each request is at most 512 KiB of UTF-8. Refusals return empty bytes in C,
a non-null empty string in JNI or an error in NAPI. An absent, throwing or rejected hook invokes the caller's
TypeScript fallback once. The [manifest](tests/alignment_highlights_push_manifest.json) stores ordered names
only. No case name or expected object is a projection input.

- `speakers_align` takes `{operation, input}` with the [original kind and input](../../spec/fixtures/speakers-align/README.md).
  Omitted or null lists are empty, as in Go. Other types and malformed elements are refused. Without coverage a
  line falls in a hole; with coverage but no turns it has no overlap.
  Merge overlapping or touching intervals per original ID before pairing or attributing a line. Pair on rounded
  nanosecond ticks below 2²² seconds, then numeric ID, first speech and cluster name. Resolve line ties by numeric
  ID within the reference epsilon (1 ns). Count lines before merging; use the roster to combine seconds and decide
  certainty. A canonical person with under 20 combined seconds can be minor; a merged-away ID cannot. Check coverage
  within the supplied duration and use the shared Unicode Han table. Reject invalid timelines, work above 8,388,608
  interval comparisons (upper bound) or more than 131,072 candidate pairs or returned overlap cells.
- `agent_highlights` takes `{now, records}`. Filter before deduplicating. Compare windows at nanosecond precision,
  decay on whole elapsed seconds, and sort Focused by owner or pin priority, then half-point buckets of the rounded
  score. Cap Focused at 25 and Recently viewed at 15; do not cap Needs you. `seen_at` is a discounted fallback,
  never a real open. The compact summary omits unset `seen_at` and `state_since`, as in the shared cases. The
  differential restores those two zero timestamps before comparing with Go's compatibility encoder.
- `todo_push` takes `{owner, todo}`. Only `answer` can offer distinct, whole options. Promote the recommendation
  if present before limiting to four. An unknown rule opens the app without actions. Preserve the legacy payload
  when the rule is absent. Only an accepted HTTP(S) link is forwarded. Compare the projected envelope byte for byte,
  including escaping, key order and UTC nanoseconds. Alert fitting, transport, authorization and delivery stay outside.

Run the [offline Go differential](tests/alignment_highlights_push_differential.py) from `native/app-core` with
Python 3.10+ and the server's Go toolchain. Temporary `go test -overlay` files call the real domain methods,
`agenthighlightsadapt.Project` and `pushburst.DecidePayloadIn`. Inputs include the 35 cases, seeded fleets,
threshold neighbors, ties, sparse subrecords, future values and refusals. No server checkout changes are needed.

```sh
cargo build --locked -p persona-core-ohos --example host_replay
PERSONA_CORE_HOST_REPLAY="$PWD/target/debug/examples/host_replay" python3 -I tests/alignment_highlights_push_differential.py
```

For an additional Linux Node-API pass, run `bash tests/snapshot_napi.sh` with Node 24, its headers
(`NODE_INCLUDE_DIR` if not under the Node prefix), a C compiler, a GNU-compatible linker and cached Cargo sources.
The isolated host link retains the constructor's registration descriptor and name for Node's deferred use. The
callbacks, argument conversions and return values are the generated binding's. This is not an OHOS device or HAP
run. The regular core lane uses `host_replay`, checks the OHOS target and verifies the NAPI declarations.

## People lookup, main-chat background and preset previews (#53266)

For native maintainers testing existing contracts off the UI thread. `lookup-background-presets` enables
three pure readers in default host builds and the OHOS adapter, not Android Release. No page registers
these optional hooks. The [manifest](tests/lookup_background_presets_manifest.json) pins names and order;
the harnesses expand repeated strings, never sending names, repeat counts or expected answers. Each request
is one JSON object of at most 512 KiB. Invalid requests yield empty bytes in C, an empty JNI string or a NAPI error.

- `people_lookup_bounds` takes `{operation, input}`. `parse_href` takes `{href}` and returns `{query, source}`
  (nullable source) or JSON `null`. Unlike legacy clients that can keep malformed escapes, this reader rejects
  them, invalid UTF-8 and decoded controls. It counts Unicode scalars after decoding: at most 128 in a bare ID
  or in a complete scoped query. `client_wire` takes `{queries, supports_sourceless_uri?}` and returns
  `{wire_queries}` in first-seen order after fallback. `provider_wire` takes `{query, prefixes, target_source?}`
  and returns `{ok, wire_query}` after the hub's rewrite for one provider. Declared prefixes are ASCII;
  for synthetic aliases the comparison follows Go's Unicode simple folds without expanding a scalar.
  No provider is contacted.
- `main_chat_background` takes one shared `evidence` object, not a transcript. The JSON string `""` means
  keep the round visible. Session attention, owner provenance, failed turns and owner-facing actions override
  routine categories. The legacy fixture represents a fold with an error; explicit `owner_alert` and
  `unrecovered_error` describe newer fold evidence. The server still owns pairing and live notifications.
- `onboard_presets` takes `{preset, enabled?, before?, request_changes?}` and returns `{changes}` in catalog
  order or `{error}` (`invalid` or `unavailable`). Only the three catalog keys can be overridden. Missing
  stored values omit `before`; boolean false is explicit as in the fixture. The reader cannot apply or undo.

The [optional differential](tests/lookup_background_presets_differential.mjs) runs `providerWireQuery`,
`StrictMainBackgroundCategory` and `onboardpreset.Preview` through a Go test overlay. Node loads the Web
parser and captures the outgoing `resolveBatch` list instead of sending it. Run from `native/app-core`
with Go, Node.js 24 and Python 3:

```sh
cargo build --locked -p persona-core-ohos --example host_replay
PERSONA_CORE_HOST_REPLAY="$PWD/target/debug/examples/host_replay" node --test tests/lookup_background_presets_differential.mjs
```

On Linux, `bash tests/snapshot_napi.sh` also exercises all 83 cases through the generated Node-API callbacks
and the registry. Use the same host prerequisites as for speaker alignment above. No device library is loaded.

## Preview handoffs, plan continuation and pending cards (#53351)

For native maintainers replaying snapshots off the UI thread. The `handoff-replay` feature exposes three
JSON readers via C11, host/debug JNI and HarmonyOS. Android Release disables this feature and exports none of
these C or JNI functions. There is no production reader change. An invalid request or more than 512 KiB of
UTF-8 yields empty C bytes, an empty JNI string or a NAPI error. A missing, throwing or rejected optional
`CoreProjections.ts` hook falls back to the caller's reader once. The [manifest](tests/handoff_manifest.json)
pins names and order, not answers.

- [Preview handoff](../../spec/fixtures/preview-handoff/README.md): pass `{kind, url, allow_private}` and, for
  `blocked`, `origin` (possibly empty). A recognized custom scheme can only offer the validated HTTP(S) origin,
  never the payload. The node's scheme table is embedded at compile time and participates in native build cache
  keys. Check the 8,192-byte limit, raw authority, escapes, IP literals and metadata without resolving a name.
  `page` matches a complete redirector domain or subdomain against the lowercased hostname, not a substring.
  These fields are the node's offer, not the Web parser's additional checks or permission to launch a browser.
- [Plan continuation](../../spec/fixtures/plan-continuation/README.md): pass `{conversation, plans, todos}`.
  Optional `now` is an RFC 3339 snapshot instant for deferred replacement work. Without it a positive deferral
  stays deferred. Look up runs across conversations, but return only this conversation's plan IDs. Preserve
  task order, empty lines and the original order of agents within the first two-minute wave. Compare links at
  millisecond precision, including the plan's instant but excluding the next takeover. An unseen successor can
  claim a live agent, not a released one. Only an omitted agent list permits the confirmed placement fallback.
  A replacement needs to be open or finished. A nonterminal row with a start diagnostic and `done_at` can
  connect related work, but cannot by itself cover another failed start.
  Reject excessive fan-out: tasks times (tasks plus links plus plans) above 8,388,608 or more than 512 KiB of repeated
  card IDs and agent names including 32 bytes per card.
- [Pending cards](../../spec/fixtures/persona-cards/README.md): pass one manager's `{sessions, interactions, muted?}`.
  Return `{card_ids}` in input order before count-view truncation. Use the asking session, not a fold host.
  Exclude display copies and delegated decisions. A sessionless owner card also belongs to the main conversation;
  a missing named asker has unknown visibility. A known zero returns an empty list, not a refusal.

With the Web client's locked dependencies installed, cached Go dependencies and Node 24, run from `native/app-core`:

```sh
cargo build --locked -p persona-core-ohos --example host_replay
PERSONA_CORE_HOST_REPLAY="$PWD/target/debug/examples/host_replay" node --test tests/handoff_differential.mjs
bash tests/snapshot_napi.sh
```

The [offline differential](tests/handoff_differential.mjs) uses temporary `go test -overlay` files to call the
node classifiers and the counts adapter, and Vite to load the Web event readers and `planHandoffs`. It checks
all 77 cases and generated inputs without changing the reference packages. The last command additionally tests
actual generated Node-API callbacks on Linux, not a device build.

## Half-close frames, handoff sync and plan snapshots (#53398)

For native maintainers comparing existing contracts off the UI thread. The `halfclose-handoff-plan` feature
is on for default host builds and the HarmonyOS adapter, off for Android Release. The
[manifest](tests/halfclose_handoff_plan_manifest.json) pins names and order only. No page consumes the hooks.
A malformed request or input over 512 KiB returns empty C bytes, an empty JNI string or a NAPI error.

- `port_halfclose` takes `{operation, input}` after negotiation. `control` takes the original text message,
  not a decoded object. Invalid JSON **inside** it is a successful `{valid:false}`. `sequence` takes complete
  `{kind, payload}` messages in one direction, with binary payloads represented as fixture strings. It returns
  `{data, eof_delivered, abort}`. The first violation stops delivery; this projection never touches a socket.
- `handoff_todo_sync` takes the fixture's flat `input` for an absent row and returns `{state, gone}`.
  Placement waits come first. A loaded, idle list must reach the entry's write sequence. If either watermark
  is missing or zero, require a completed refetch and at least 2,000 supplied milliseconds instead.
- `plan_snapshot` takes `{calls}` in order. Each `tool_use_id`, `tool` and `input` is paired with its own
  `result` (absent or `null` when unanswered) and optional `is_error`. In this paired format `is_error: true`
  vetoes the result even if it says `Plan updated`. The differential maps this bit to Claude's `tool_result.is_error`
  or Codex's `output.success: false`, not a field on the outer Codex event. Replay one transcript at a time:
  `TaskCreate`, `TaskUpdate`, `TaskList` and `TodoWrite` consume result text; `update_plan` and
  `functions.update_plan` also accept an output object with `content` and optional `success`. The latter
  require a `Plan updated` receipt and suppress duplicate normalized checklists. As in `ParseLine`, once a
  rollout starts, later task-tool records cannot overwrite its plan. This is not a raw event log reader.
  The node remains authoritative for pairing calls, native events and publishing the live plan.
  Each `plan_snapshots` element is a complete revision or `null`, not a delta. A confirmed clear produces
  an empty revision. As on the node, counts include items beyond the first 100; display text keeps up to
  400 Unicode scalars and the current line up to 120. Repeated full revisions can amplify the request;
  a reply over 8 MiB fails the whole replay rather than returning only a prefix.

The [nine extra receipt cases](tests/plan_receipts_manifest.json) are separate from the 43 published cases.
They pass the original request text to the Go parser and native hosts. `taskSnapshot` strips timestamp
headers **before** trimming: a leading space or newline prevents a header match. A `TaskUpdate` can then
apply as a text acknowledgement, whereas `TaskList` cannot parse the wrapped list. For `update_plan`, a
JSON `null` resets the slice but does not stop decoding later `plan` fields. A final null is not a clear;
a final empty array is. Parsing the input into a map first would hide this distinction.

From `native/app-core`, the optional [differential](tests/halfclose_handoff_plan_differential.mjs) runs the
actual Web watermark reader and a test-only Go overlay. Only the reference test opens loopback WebSockets;
no live hub, client or stored transcript is needed. The Linux Node-API pass uses the prerequisites above.

```sh
cargo build --locked -p persona-core-ohos --example host_replay
PERSONA_CORE_HOST_REPLAY="$PWD/target/debug/examples/host_replay" node --test tests/halfclose_handoff_plan_differential.mjs
bash tests/snapshot_napi.sh
```

## Filed counts, preference scope and file types (#52668)

For native maintainers checking existing contracts offline. These synchronous replays belong off the UI thread.
They do not change live counts, settings, file previews or any production reader.

- `todo_counts` takes `{rows, projects?, reader?}`. Each row requires `id`, `section`, `closed`, `quiet`. The other inputs
  are `part_of`, `project`, `reason`, `for_briefing`, `ask_present`, `supervision_needs_user`, `delivery_owner`
  and `independent_ask`. The result is `TodoPlaces`: `counts` (including all eight `sections` keys) and `places`.
  As in `TodoCountsFallbackTests`, hosts use `expected.order` only to file each ID. A stored `done_at` means
  closed in `just_finished` or `done`, not for a failed start filed elsewhere. No ranking, canonical placement,
  recheck or time policy is inferred from these rows. Quiet and held decisions remain listed. Only an explicit
  false releases the briefing flag; an independent request or owner delivery also alerts. A non-closed parent
  carries its steps, not outside decisions. `someday` does not contribute to open or to project places.
  For the default `hub` reader an open, alerting step lifts a non-quiet `needs_you` parent out of a
  briefing hold for counting. Count the parent and its project once even if several steps alert. The
  `apple_fallback` reader instead uses only the carrier's own alert, as `TodoCountsFallback` does.
  This replay assumes ordinary carried steps, not a canonical parent's separately displayed decisions.
  For `{managers: [{manager, rows, projects?, reader?}, ...]}` pass participating lists in hub order, default first.
  The projection adds counts, keeps one set of fixed places and stamps each manager's byte-sorted projects.
  IDs must be unique within a list. Shared slugs and IDs in different managers stay independent.
- `pref_scope` accepts the fixture input `{enabled?, preference}` (`operation: "resolve"` by default). For
  `resolve_all` and `drift`, pass `preferences` instead and read `{items}` in request order. The JSON limit is
  64 KiB. Up to 64 distinct keys can be submitted; only theme, language, text size and settings scroll mode
  support resolution. Missing or empty policy means device-only. Disabled resolution ignores policy and account
  values but still validates device and default values. Disabled drift returns an empty report before list or
  value validation. Enabled drift reports both snapshots and the resolution only for present, differing pairs.
- `file_types_ext` takes `{ext}` and returns a boolean for the exact lower-case `.ts`, `.mts`, `.cts` spellings.
  `file_types` takes **raw bytes**, usually 512 or 576. The host boundary allows up to 64 KiB for complete short
  samples. Every sync position supplied must match, including a partial final packet. Without a NUL, valid UTF-8
  or a valid truncated final code point is text. A non-null empty probe is also text. Unknown MIME is the JSON
  string `""`, not a failed call. This is separate from `file_kinds`, which selects an icon by filename.

Rust, C11, host JNI and ArkTS replay [the ordered cases](tests/todo_counts_pref_scope_file_types_manifest.json).
Failures return an empty C buffer, a non-null empty JNI string or a NAPI error. All four hooks are optional and
fall back to the caller's TypeScript reader. None of the C or JNI symbols are in Android Release.

The optional [differential](tests/todo_counts_pref_scope_file_types_differential.mjs) runs the manager's actual
filing on all 11 cases, compares every pair through the Go hub join, compiles Apple's `TodoFiled` and
`TodoCountsFallback` with the wire types, and checks HarmonyOS's `TodoHubCounts` reader. For synthetic rows with
a stale `can_wait` reason and an explicit release, Go's `View` supplies the updated reason before counting.
For 64 held-parent lists, Go files the entire list via `Views`. The two readers differ on 18 lists;
the test compares the hub result to Go and the fallback counts and per-project alerts to Swift separately.
Go also resolves the preference matrices and inspects the original probe bytes. From `native/app-core` with
Node.js 24, the Go version in `server/go.mod` and Swift 6.2+ (`swiftc` on PATH or `SWIFTC_BIN`):

```sh
cargo test --locked -p persona-core --test todo_counts_pref_scope_file_types -- --include-ignored --nocapture
```

## Timeline highlights, waiting reasons and resumable setup (#52876)

These synchronous functions are for native maintainers replaying snapshots off the main thread. They do not
replace any live reader. The server still owns authentication, durable history, placement, writes and notifications.
Rust, the independent C11 client, host JNI and ArkTS compare every result in [manifest order](tests/timeline_wait_onboarding_manifest.json).

- `timeline_highlights` accepts one ordered `{items, pending_tool_use_ids?, starred_item_ids?}` transcript or
  `{inputs, stars}` for one cold session (up to 8 MiB). Both return `{inputs}` with compact positions only.
  Text and image blocks share an entry stem. A hidden exchange still ends the preceding turn, but whitespace
  and continuations do not. A `followup` can supply the scheduled origin without starting a new turn:
  the hub can recover a wake or usage-limit marker from local text with no injection or delivery ID. A literal
  `scheduled_task` instead protects an external scheduler's instructions. Leading attachment markup is ignored
  for `/loop` detection, not for input presence. Old task notices, including `stopped in the agent`, need the
  notice marker in the body. The replay follows hub annotation for restart continuations, relayed approvals and
  the first supervision level. Queued blocks can promote a decision only inside the turn, never beyond a wake.
  The Go comparison checks the raw reader separately, including where it lacks the delivery metadata.
  Only live calls, stars and owner answers introduce marks. The cold overlay drops empty marks, `error`,
  `interrupted`, `delivered` and the old `changed_files` count field. It keeps other nonempty marks once,
  in first-seen order after the four known priorities. Only an empty origin denotes a user. An unfamiliar
  origin survives verbatim if the turn has a mark after the star overlay; otherwise the turn is hidden.
  The default `origin_format: "display"` maps `scheduled_task` and `conversation` to `scheduled` and `relay`.
  `"wire"` preserves the snapshot spelling, even if it is already a display alias. The transcript classifier
  accepts the host's already resolved `starred_item_ids`; only the cold overlay consumes raw star records.
  Stable star IDs match before sequence numbers. Positional IDs need a 32-hex proof with the same segment prefix and a sequence on a cold node.
  This is not the manager's durable fingerprint lookup, historical interaction lookup, model judgment or density cap.
  `receipt_reader` defaults to `hub`. For repeated scalar keys it follows Go: match names case-insensitively,
  keep the last non-null value per field and reject the JSON interpretation on any type error. Only then combine
  the reasons an answer might not count. An `ask_user` card needs a valid receipt or an explicit owner-answer
  prefix, while question and plan cards also accept plain text.
  Use `harmony` to reproduce the older TypeScript decision reader. It uses the last value of each exact JSON key,
  including null. It trims before stripping timestamp headers and bracketed prefixes, so a wrapped empty `Output:`
  can count as an answer for a question or plan. The differential checks both readers against the original text.
- `todo_wait` takes `{now, todo, sessions?, steps?}` (up to 4 MiB) and returns the reason itself or JSON `null`.
  It reads the waiting facts in the shared cases, not a complete list or board. The input `todo.phase` gates
  only `wait_state`, as in Go. It is a runtime report, not a filed phase. Independent live work, a park or a
  leading step can change placement. Parent ties favor the parent;
  child ties use creation time, then ID. An uncounted reply request on a stopped child ranks below a parent or
  sibling already waiting, but ahead of an idle parent's ledger fallback. An open pull request needs a matching
  observation less than 15 minutes old. Live delivery and standing acceptance settle an ordinary task, but an
  open `concern` can still wait for that pull request. A usage reset has ten minutes of grace. Dates are absolute
  UTC instants, never local labels or relative timers.
  Watch commands are data only. No probe, link or wake runs here.
- `onboarding` takes `{enabled, operations}` (up to 256 events and 1 MiB). Submit only `op` and the applicable
  `owner`, `device`, `receipt` and `step`, never fixture `want_*` keys. Each non-restart operation returns one entry
  in an array: `{enabled, status, next, steps, receipt?, duplicate, writes}`. `steps` maps each ordered ID to its
  disposition; `next` is empty at completion. `writes` counts new receipts across owners. A fresh key for the same
  disposition returns the first receipt, but reusing a key with another device, action or step fails. Restart restores
  a versioned logical receipt log from bytes. It is **not** the server's timestamped settings format. A disabled
  request returns the initial view without reading progress or recording a receipt. Hosts never write settings here.

Failures return an empty C buffer, a non-null empty JNI string or a NAPI error. A successful non-wait returns
four bytes (`null`). Only an unavailable hook, a failed call or an unsupported decode selects the caller's TypeScript
fallback. Neither the C nor the JNI projections ship in Android Release.

The [opt-in comparison](tests/timeline_wait_onboarding_differential.mjs) installs three temporary Go test overlays.
It runs the transcript classifier, the real manager overlay with an in-memory star setting and no history,
`ViewsAndWaits` with the fixture adapter, and the setup service with its serialized test store. It also compares the
HarmonyOS timeline classifier and star mapper, then feeds the waiting reasons to `TodoWaitText` in three locales.
The additional to-do view corpus passes the original input to Go and only the supported wait facts to Rust.
From `native/app-core` with Node.js 24 and the Go toolchain in `server/go.mod`:

```sh
cargo test --locked -p persona-core --test timeline_wait_onboarding -- --include-ignored --nocapture
```

## Approval policy and single-frame codecs (#53038)

For client maintainers comparing existing contracts offline. These synchronous calls belong off the UI thread.
The [manifest](tests/approval_screen_manifest.json) pins names and order, not answers. No caller changes the
live approval flow, opens a transport or decodes media. Do not log route credentials or frame bodies.

- `approval_policy` takes `{profile, entry, kind, locked}` and returns `{actions}` in fixture order. The two
  profiles describe current iOS and the proposed unified behavior separately. A locked device without an
  explicit authentication rule produces **null** for both `requires_unlock` and `available_now`. Only `true`
  means immediately available on this dimension. Even then, content requirements and answer checks still
  apply. An omitted `requirements` field differs from an explicit empty array.
- `screen_link` and `screen_video` take `{frame_hex}` for decoding and `{encode: message}` for encoding.
  Each call processes one frame. Its big-endian length includes the type byte, not the four-byte prefix;
  the upper limits are 1 MiB and 4 MiB respectively. The host JSON budget is twice that limit plus 4 KiB.
  A second frame, leftover bytes in a fixed layout, an invalid JSON body or an out-of-range integer fails
  the call. The stream parser on a device may instead wait for the rest of an incomplete message.
- The ordered channel lists reject duplicate and zero channels as the node does. Unknown link types project
  only `type: "unknown"` and `code`; supply the original opaque `body_hex` separately to encode one. Unknown
  video messages already include `body_hex`. Link codes 12 and 13 belong to the separate UDP negotiation
  and remain opaque in this fixture vocabulary. Incoming JSON bodies ignore unrecognized fields. Local
  `encode` requests reject unexpected keys, including nested keys, so a typo cannot silently drop a setting.
  Both directions omit absent options and preserve finite measurement literals. Keep unsigned 64-bit values
  as raw JSON when a host number cannot represent them exactly. `resumed` on the video wire encodes `{}`;
  `keyframe` has no body.

The `frame-replay` feature can be left out of the build. Android Release disables it and excludes all three
replay exports. Malformed requests return empty C bytes or an empty JNI string. The optional HarmonyOS
hooks use the caller's pure TypeScript fallback once on absence, exception, empty output or decoder rejection.

Run the [seeded differential](tests/approval_screen_differential.mjs) with Node.js 24 and Go from the repository
root. It loads the actual Web parser, encoder and decoder and runs two temporary Go test overlays. The Go
resolution test validates a finite fixture table, not an OS authentication service: the comparison exhausts
the 80 cells and varies request serialization. The Go fixture helper and Web reader share the exact integer
range through `2^53 - 1`; separate Rust and binding tests cover wider integers. Of the 37 frame cases, 22
require identical bytes. The other 15 require the same decoded contents after encoding.

```sh
(cd native/app-core && cargo build --locked -p persona-core-ohos --example host_replay)
PERSONA_CORE_HOST_REPLAY="$PWD/native/app-core/target/debug/examples/host_replay" \
  node --experimental-transform-types --test native/app-core/tests/approval_screen_differential.mjs
```

## Display quality timelines (#53105)

For native client maintainers reproducing a decision offline. The `screen-tiers` feature runs one read-only
projection per call. It does not capture frames, sample a clock, choose a transport or change a live reader.
Use the [original scenario format](../../spec/fixtures/screen-tiers/README.md), omitting names, descriptions
and answers. The [manifest](tests/screen_tiers_manifest.json) pins filenames only.

- `screen_tier_ladder`: pass `input` directly. The result is the best-first array. Round the scaled short
  edge before making both dimensions even. Merge by actual size and fps before filtering by bitrate. Keep
  the last distinct tier with a floor of 200 kbit/s. `pixelsPerPoint`, not the requested scale, limits detail.
  The only codecs are `hevc` and `h264` (ASCII case-insensitive). Omission selects `hevc`; JSON null is invalid.
- `screen_tier_signals`: pass `{steps}` with times in microseconds. The array contains one snapshot per
  `take`. A route change clears the delay floor, queue, arrivals and keyframe window. Decode and replacement
  measurements survive, as do unread bursts. A missing measurement stays null.
- `screen_tier_policy`: pass `{init, steps}` with times in seconds. The result is `{start, changes}`. A
  helper report has no reply. All other steps append a complete change or null. The helper's bitrate proves
  headroom once; skips count for less than 1.25 seconds from the first tick that consumes the report.
  A missing or null `maxScale` removes the scale limit, both at initialization and in `setBudget`.

Measurement inputs should be finite and nonnegative. Non-finite numbers fail decoding. For finite negative
RTT, queue, rate or decode samples the replay follows the browser's literal comparisons, not the additional
invalid-sample handling in the Apple reader. Byte counts and microsecond timestamps are unsigned.

The shared cases do not distinguish two receiver rules. For this bounded offline replay the Web reader is
also the differential reference: a new keyframe replaces the wake deadline, and `take` drains all unread
bursts. Apple keeps the later deadline and the newest 256 bursts. Separate tests pin both differences;
this is not a claim of parity outside the shared inputs on a device.

Requests over 512 KiB, unknown tags and malformed records fail the call. Free the C buffer even on failure.
Android Release excludes the feature and all six C/JNI symbols. The HarmonyOS hooks are optional and call
the supplied fallback once on failure. Run the [differential](tests/screen_tiers_differential.mjs) from the
repository root with Node.js 24. It invokes the actual TypeScript readers on the 56 files and 8,192 seeded
inputs, including successive keyframes, more than 256 unread bursts and multi-step policy changes.

```sh
(cd native/app-core && cargo build --locked -p persona-core-ohos --example host_replay)
PERSONA_CORE_HOST_REPLAY="$PWD/native/app-core/target/debug/examples/host_replay" \
  node --test native/app-core/tests/screen_tiers_differential.mjs
```

## Due dates, attention and pixel scrolling (#52866)

For native maintainers replaying existing contracts offline. Calls are synchronous and belong off the UI thread.
No page uses these projections. The hub still owns filing, settings, delivery and audit history. These operations
have no runtime, storage, system clock, timezone database or transport dependency.

- `due_groups` takes an `operation`. For `groups`, supply `reader` (`board`, `personal` or `calendar`), RFC 3339
  `now`, `today` (the actual start of the local day), the `zone` label, and ordered `items`. Each item has `id`,
  `open`, optional `someday_until` and optional `due: {due_day, due_at, all_day}`. Resolve a timed deadline first;
  otherwise an all-day deadline ends at the start of the following day. Pass both boundaries with their **own**
  offsets. An unreadable date is undated. The board already knows which rows are open and skips empty IDs. Only
  the personal reader schedules a future deferral before the year-end sentinel. The calendar skips deferred rows
  and formats whole seconds. The shared `Local` label is `""`: Go omits an empty label, whereas the device calendar
  returns the machine's resolved zone name. The differential checks those representations before comparing.
  The result includes all three ordered groups and an optional `next_boundary`.
- `join` takes `groups` in hub format, `narrowed` and `items` in the client's `DueBucketItemMeta` format.
  Unknown keys, unseen and repeated IDs do not contribute. `fallback` takes that metadata, `now_ms` and the
  host-resolved `tomorrow_ms`. Supply `dueAtMs` (the day start for all-day rows) and `dueEndMs` for dated rows;
  absent or null end times are undated. A future end with no finite start stays dated in `later`. When sorting,
  an explicit null start coerces to zero, while a missing start without a day keeps its input position. Only
  these client projections omit empty groups. For `wait`, pass
  `now_ms`, `tried` and a parsed `boundary_ms` (null or absent for no usable boundary). The result is milliseconds
  or JSON `null` to stop. A step strictly beyond six hours does not consume a read attempt.
- `attention_decay` accepts `{stats: {config, now, events}}` or `{policy: {config, notice, stats, restored?}}`.
  Use the corresponding fixture fields, with only the relevant settings. The first simulates recording each
  event, one read of the inclusive 30-day window and a separate prune. Presentations never enter the denominator.
  The second uses the first matching non-null rate, at least four terminal outcomes and a rate in `[0.8, 1]`.
  Disabled or exempt requests never inspect statistics. Advice includes the recommendation. Apply returns a
  projected action and audit counts assuming successful storage, unless the host says the category was restored.
  These are not instructions to send, suppress or persist anything. A real downgrade needs a successful audit.
- `screen_input` has a byte API (`PixelScroll::decode` / `encode`). The bridges take `{operation:"decode",hex}`
  for one record and return `kind`, `phase`, `momentum`, `dy`, `dx` and canonical `hex`. `encode` takes those five
  fields and returns a hex string. Refusals are `{error: check}`. Both deltas must be finite. Their exact binary32
  bits, including negative zero, survive; bytes 5 through 7 are ignored on read and zero on write.

The [ordered names](tests/due_decay_scroll_manifest.json) and [host expansion](tests/due_decay_scroll_cases.py)
produce 93 complete comparisons per host: nine lists through five projections, nine waits, four windows,
11 policy decisions, nine decodes, nine encodes and six refusals. A malformed request returns an empty C buffer,
a non-null empty JNI string or a NAPI error. Optional HarmonyOS hooks keep the caller's TypeScript fallback.
Android Release exports none of the six C/JNI symbols.

Run the [reader differential](tests/due_decay_scroll_differential.py) from `native/app-core` with Python 3.9+
with zone data, Node.js 24, the server's Go toolchain and Swift 6.2+ (`swiftc` on PATH or `SWIFTC_BIN`). It uses
an isolated Go test overlay, the original TypeScript readers, Swift's scroll codec and the non-UI join and wait
methods from `TodoDueSections.swift` with generated wire types. The methods receive IDs as opaque row payloads.
The Swift codec preserves non-finite values. The test checks that separately and requires the node's `delta`
refusal in Rust. It does not load SwiftUI or a device NAPI module.

```sh
cargo test --locked -p persona-core --test due_decay_scroll -- --include-ignored --nocapture
```

## Android comparisons and HarmonyOS consumers (#52150)

Android Debug builds opt in with `-Ppersona.projections=shadow`. The Kotlin results stay authoritative. All
comparisons share one bounded background FIFO. The caller only submits references to published snapshots and
Kotlin decisions. The worker rejects inputs over 4,096 records or 4 MiB of UTF-8 JSON before JNI.
`PersonaCoreShadow` diagnostics include only closed domain and rule
codes, input sizes and counters. Unsupported inputs, native rejections, worker failures and queue drops are not
matches. Release compiles out the calls and excludes the separate binding jar. `check-android-sort-shadow.py`
still requires exactly 12 production JNI exports on each ABI. `RustCoreSort` also lives in the shadow jar:
no replay wrapper or synthetic observer closure depends on R8 for removal. The pre-existing `NativeBridge`
declarations are not callers; the unsigned Release APK must contain neither the wrappers nor the replay methods.

- `agentViewedSessions` sees both the original old-hub rows and their resolved views. The shell cannot distinguish
  a manager view from a local one. The observer runs the existing Kotlin row and badge readers on the resolved
  inventory. It skips manager views, mixed managers and missing named askers or parents. The 18-case replay reports
  both existing supervisor-held card differences instead of applying the Android exceptions to Rust. No result
  replaces `counts_view`.
- `mergeUnifiedAgentSearchRows` compares ordered local keys before merging server hits. It excludes covered
  namespaces, archived chats and subagents. Kotlin tests words and conditions, then orders by recency. The palette
  also weights relevance and activity. A different order is evidence, not a reason to reorder the UI.
- `InboxScreen` compares the actual list and the bar built from the displayed groups. The old-hub draft override
  can move rows to Working after list projection. The bar skips incompatible group counts. Folder filters,
  extended mention rules and searches including `where` are not the shared list contract.

### Additional Android Debug comparisons (#52366)

- `AssistantTrays` captures the local `assistantEntries` result before manager ordering and local clearing.
  Compare the Android override, ordered rows, verification and parked splits, fresh completions, work activity,
  grouping and counts. The manager counts distinct running roots and lists supervisor reviews separately;
  Android keeps reviews inline. A lost park record, local restore, routed personal task, escalated scoped check
  or a tie among parked steps can prevent an equivalent comparison.
- A new Finished row supplies its actual `triage` decision and clock before Seen. On the worker, also compare
  `relatedKeys` for that task and `triageTodos` for the tray inventory, not the manager's board. Mixed managers,
  missing active sessions, ambiguous legacy pending counts and local-only card or parent overrides are unsupported.
- `resolveHubRoute` observes the complete `HubLinks.parse` page and paired hub or refusal before routing.
  The navigation module alone translates Android route keys. The worker invokes that conversion after admission;
  the data observer compares only neutral values. Only the Debug integration test depends on the navigation library.
  Unnamed or duplicate profiles, client-only screens, encoded traversal, conflicting owners and other unsupported
  syntax cannot count as matches. No link is opened by the observer.

`ShadowProjectionAdaptersTest` exercises the Kotlin readers and host JNI. Of 77 entries snapshots and 92 triage
operations, 67 and 90 respectively match. The remaining 10 and 2 are explicitly unsupported, as are the 12
[Settings owner paths](../../spec/fixtures/deep-links/owner-paths.json). All 78 shared parses match. The suite
injects changed fields and failures and checks the log sink. The Release JVM tests check both absence
of the observer classes and absence of call-site references before R8. No new C, JNI or NAPI export is needed.

### Side sessions, pending cards and model labels (#52492)

For developers checking the Assistant and Agents clients, this follows #51991, #52059, #52228 and #52443:
**zero UI, visual, layout or interaction changes on either client**. No new C, JNI or NAPI exports, Release
allowlist entries, settings or user actions. The manager still owns placements, counts, permissions and offers.

- `scopedAgentList` supplies the actual Kotlin `foldRows` result before the task forest. Compare the ordered
  roots and states against the stamped page. Separately, compare the side panel's membership, count and
  attention flag using its flat parent relationship, not a new ancestry guess or the local recency order.
  `chatPageCards` supplies stamped interactions before the side's own page drops its parent. Compare `homeKey`
  and `sideHome ?: homeKey`, not the set of pages that may display a card. Cross-machine placements, legacy
  delegation, local Seen overrides and incompatible through-child attention stay outside the corresponding checks.
- `isLocalDiscard` supplies the existing unblocked decision. The worker compares supported secondary offers
  using the conversation policy and the generated `PendingCard` vocabulary. It also checks ordinary declared
  task cards against current leader IDs and review facts. Never send a draft, question, option text, review
  text or terminal command. A missing declaration, expired form or unsupported client action is not a match.
- At reply attribution and pill construction, sample the answering ID, raw picked/answered pair and full label.
  Only the worker invokes the Kotlin name, window, comparison and compact readers for replay. The final mismatch
  warning is not the raw comparison: it also accounts for reported aliases and orchestration. Bound references
  to 512 UTF-16 units and coalesce repeats before queue admission. No comparison changes a label or model ID.

[Android JNI tests](../../android/core/data/src/testDebug/kotlin/persona/core/data/SideCardModelProjectionTest.kt)
cover all 15 decorated inventories, stamped cards, supported and incompatible panel rollups, the interaction
and task inputs of both card tables, all 164 model operations, injected drift and saturation. Draft and write-back
feed records are not Android interaction inputs. The two Release tests also check the new classes and callers.

### Count views, tools, links and permission titles (#52602)

For maintainers checking the existing readers used by Assistant and Agents. Like #51991, #52059, #52228,
#52443 and #52552, this round makes **zero UI, layout or interaction changes**. No new C, JNI or NAPI exports,
Rust changes, count definitions, permission rules, network requests or navigation actions.

- Android Debug observes `CountsViewRepository` on initial delivery, live updates, restore and sign-out.
  Compare the actual before/event/after triple, including retained views, complete ordered rows and totals
  from `sumKeptCountsTotals`, not the manager's optional copy. Only the generated fields available after
  Kotlin decoding can be replayed. A roster change replays at most 16 removals, checking the final map
  including offline rows without synthesizing transitions for them. A disk restore samples the last eligible
  arrival. Skip over 128 sources, over 16 KiB per encoded view, or totals outside the Kotlin integer range.
- `toolPresentation` supplies a name and tool input. Repeated tool, link and permission observations
  use bounded weak samples. One accepted tool item occupies one queue slot for all five comparisons.
  The worker calls `ToolNaming` and `toolSubjectText`
  for `humanize`, `mcp_label`, `tool_subject`, `command_line` and `arguments`. Compare the English reference
  for localizable subjects, not a translated row. Count differences in word boundaries, row precedence,
  whitespace, paths, nested numbers, clipping, argument keys and style without logging the strings.
  JSON `null` is allowed only for an absent label or command. Empty native responses are failures.
- `ChatLinks.webUrl` supplies the original URL and its syntax decision. Compare the existing numeric-host
  and public-origin checks; report metadata separately because Android has no such class. Never open or
  resolve a URL. `formatSemanticPermissionTitle` supplies the local action before localization. Compare
  supported single verbs or the bare headline fallback, not a translated sentence. Custom headlines,
  secret prompts and incompatible actions cannot count as matches. The feature's Debug source set owns
  the mappings and closures. Release callers retain no references, including synthetic lambda bodies.

[Observer tests](../../android/core/data/src/testDebug/kotlin/persona/core/data/CountsToolLinkProjectionTest.kt)
exercise real host JNI, invalid shapes, differences, bounds and a blocked worker. The chat module tests its
own mappings. No new dependency from data to navigation or features is needed.

### Sidebar, usage windows and reply language (#52757)

- `SidebarNavigationRepository` compares restored keys and the pre-write canonical key, including aliases.
  The Settings Debug adapter supplies the effective enabled and omitted masks and the actual hidden rows.
  Only keys cross the adapter boundary. Android expands its Health alias before replay; `visible_keys` is
  catalog order before grouping, not the concatenation of the main list and More.
- `QuotaSync` feeds `subscriptions`, which compares the `liveAccounts` result before building quota rows.
  Only ordinal account IDs, flags and timestamps enter the replay. Check surviving windows by their original
  positions, not by label, and compare staleness even on filtered rows. Duplicate account IDs are ambiguous.
  Invalid resets, pre-2000 dates and subsecond sample ages can disagree with Android; Kotlin still decides.
- `ReplyTranslationHost` observes the actual language decision on assistant text before the active-footer
  override. Compare all three offers and the detected family with the node's hint. A missing hint can mean
  an older node. Report that difference separately; never infer the production hint or fetch full text.

[Observer tests](../../android/core/data/src/testDebug/kotlin/persona/core/data/SidebarUsageLanguageProjectionTest.kt)
exercise the same bounded FIFO with real JNI, failure injection and a blocked worker. Diagnostics contain
only closed codes and counts. No callback is constructed in shared source sets for these observations.

### Legacy notices, device prompts and agent names (#52883)

- `sourceLabelIds` and `searchFields` sample the same item through `LineItem.injected` and `injectedOf`.
  Only complete, unmarked user text without an app or peer sender is eligible. Leave explicit sources,
  extension events and supervision local. The observer compares the entire notice or JSON `null` and
  reports the frozen restart wording separately. It cannot change who sent a message or hide a row.
- `StarPromptStore` supplies the actual immutable state, event, one clock reading and the returned step.
  The worker compares all persisted fields, the pill, card and toast. It never reads preferences or opens a link.
- The Debug app binds the design system to the data worker, not the reverse. Compare static session marks
  and progress names separately, after the progress reader has chosen a provider. A descriptor or model
  vendor badge is not a product name. Preserve local spellings even when only the case differs.

[Observer tests](../../android/core/data/src/testDebug/kotlin/persona/core/data/NoticePromptNameProjectionTest.kt)
cover real host JNI, malformed replies and a stalled queue. All comparisons use the existing Debug switch.
[Release checks](../../android/app/src/testRelease/java/persona/android/ProjectionReleaseCallSitesTest.kt)
inspect the callers, generated siblings and inert stubs before shrinking.

### Edit eligibility, branch views, forwarding and relative time (#52927)

- The Android domain jar is shared. Observe `Rewind.eligibility` at the chat menu before its action-service
  override, and `BranchView.resolve` with the same selected branch and loaded snapshot. The worker sends
  ownership marks, effective live flags, anchors, versions and IDs, not message text, previews or feed bodies.
  Kotlin can show a guest image action or infer a detached branch banner that the native result lacks.
- `ChatLinkContext.xml` supplies each encoded forward. `ForwardMessage.read` and `readAll` supply the full
  parse before filtering. The Debug chat adapter maps attributes, origins, adjacent groups and remaining text
  on the worker. Preserve differences in whitespace, entities and non-leading blocks. Never read photo data.
- `relativeTime` in chat and Agents compares the actual pre-localization choice using the supplied instants.
  The worker resolves both calendar dates with the captured zone. Whole units, yesterday, elapsed days and
  month/day without a year remain local choices, even when the native reader rounds up or shows a date.

[Observer tests](../../android/core/data/src/testDebug/kotlin/persona/core/data/RewindForwardTimeProjectionTest.kt)
exercise host JNI, validation, disagreement and dropped work. Release removes the guarded calls before R8.

### Graphs, session links and Inbox visibility (#52981)

- Compare the graph returned to the renderer with the current folds, including an explicitly empty set.
  Check both coordinates and the canvas within `1e-9` slots, then edges, reading order and depth, hidden
  counts and frames. The worker maps the generated wire nodes and edges without titles, actions or links.
- The hub jar has no Android variants. Debug wraps only link lookups, before group ID translation, using
  the existing request constructor. Keep a bounded copy of the already buffered response per lookup.
  The worker replays the internal classifiers and checks the actual returned row, permissions, fallback or
  propagation. Distinguish list errors from `/info` errors. Never make another request for comparison.
- Check both Inbox offers and the typed retained flags at the visibility decision. Unknown storage keeps
  both channels visible. [Observer tests](../../android/core/data/src/testDebug/kotlin/persona/core/data/GraphSessionSourcesProjectionTest.kt)
  cover competing lookups, response validation, closed diagnostics and queue overflow.

### HarmonyOS: equivalent computations, unchanged UI

As with `CoreSyncDriver` (#51991), `CoreStorageDriver` (#52059) and `AssistantSearch` / `InboxWorkspace` (#52228),
this is logic-only work. **No UI change on either client.** The sidebar and work readers (#52366) return the same
row objects in the same order and the same file summaries with or without the native bindings. No ArkUI rendering,
layout, theme, copy, control, navigation or interaction changes. No screen waits for a result or receives a second
update from Rust. A background completion only fills a disposable cache; it cannot mutate a row or publish UI state.

`NativeCore` registers optional `@Concurrent` functions and passes strings or an owned file prefix to `taskpool`.
The synchronous reader immediately
uses the existing TypeScript implementation on a miss, rejection, missing hook, incompatible input or invalid reply.
A later read can reuse a validated result only for the exact same input. Large snapshots and permission
specs keep one pair. Short tool names keep eight per operation and token labels keep 32, evicting the oldest
entry first. Each slot admits at most one job at a time. Reset, rebinding and memory pressure invalidate
in-flight replies. The caches retain no original row objects.
Above 128 rows the reader keeps the entire TypeScript result, never a truncated list.

- `AssistantSearchSheet` uses `localAgentSearchMatches`. It matches literal words, including machine and tab names.
  Operator parsing, Markdown search and activity bonuses would change results. Only the already matched rows are
  ranked by the shared recency tie-breaker, with equal scores, millisecond timestamps and stable ordinal keys.
  Limits and archive merging stay with the caller.
- `InboxWorkspace.listView` uses the section bar after filtering. It sends only section sizes, selection and
  eligibility for Done history. The page keeps the loaded Done count and does not fabricate a row for day totals.
  The legacy Open choice, folder hierarchy, source labels, noise window, localized search, group ordering and
  lexicographic Done order cannot be delegated to the shared list without changing behavior.
- `AssistantRecentChats` and `OrthogonalSidebarChats` share the Recent sort. Both resolve scope, machine hints,
  pins and scheduled history first. With #52282 the shared reader treats a blank state as absent for pending
  cards, and only a blank or missing origin consults `task_chats`. HarmonyOS also checks scheduled history
  for user and channel origins. Send already eligible rows with neutral activity and no limit. Validate the
  permutation against saved order, sub-millisecond times and UTF-16 ties, then apply the original activity budget.
- `WorkPresentation` uses `fold_changes` for paired, successful edits and writes. Keep current paths and creation
  flags locally. Use ordinal paths, call IDs and line tokens so the cache holds no code, receipt text or paths.
  The first read also computes the expected counts in TypeScript: only a byte-identical native response enters
  the cache. For example, the shared diff can retain an unchanged middle line that the local estimate replaces.
  A missing receipt, existing fold, incompatible tool or over-budget run keeps the whole original calculation.
- `SideFold` reuses a validated root order and member-to-parent and chat mappings on held pages. With only
  paged side counts it reuses the folded parent states. `RequestSource` uses the stamped home when side folding
  is enabled and the answering chat otherwise. A different computer, ambiguous parent or mixed manager keeps
  the original TypeScript lookup. All row objects, pending counts, timestamps, ordering within the panel and
  unread titles still come from the current input, never the previous page.
- `ModelDisplay` has independent single-entry caches for display plus context, compact labels and comparisons.
  Both the new side and model readers require the exact JSON shape and result of the cold TypeScript plan
  before reuse. A raw empty response is failure; JSON `false` and `""` can match. A route ending in a slash
  can produce a different native label or identity. Keep the original result in that case.
  [Host tests](../../harmony/tests/core-host/side-model-consumers.test.mjs) check actual cache consumption,
  including changed inputs, unbound hooks, malformed results, real disagreements and late completions.
- `PermissionTitle` keeps the hub summary first and caches only the exact title spec, not a localized string.
  `TokenFormat.count` uses `binary64` for nonnegative safe integers; fractions, negative numbers, non-finite
  values and larger magnitudes stay local. `ToolNaming` has separate slots for `humanize`, `server_name` and
  `mcp_label`; a JSON `null` maps to no label. All five slots require byte-for-byte agreement with the
  independent cold encoding before reuse. Clear, reset and rebind invalidate completed and pending answers.
  [Consumer tests](../../harmony/tests/core-host/title-token-tool-consumers.test.mjs) count skipped local work
  and preserve all 11 extra permission matches and 17 naming differences (nested relays, Unicode word breaks
  and a canonically repeated server). No HarmonyOS page or `ClientModel.ets` changes.
- `arrangeHarmonyNavigationPages` projects just the canonical page order after local eligibility and Health
  migration. Explicit hides and legacy spaces are resolved on each read. `selectTightestQuotaSummary` reuses
  only stale flags and active window indices for the exact instant and timing fields. A hit still ranks the
  current accounts and computes current labels, percentages and reset text. Neither cache retains row objects.
- `detectRichFileKind` can reuse one of eight validated preview choices. The key includes the original filename,
  MIME and text flag; only the filename goes to the worker. A complete, non-sensitive remote preview can prime
  the same reader. The shared icon kind is not a MIME type or permission: a spreadsheet does not become a CSV
  viewer and SVG does not become a bitmap. Text and binary fallback, edit eligibility and all permissions stay
  local. [Host tests](../../harmony/tests/core-host/navigation-usage-file-consumers.test.mjs) verify hits,
  disagreement, invalidation, malformed replies and late completion for all three readers.
- `forwardPrefix` and `wireForwardBlock` (#52883) use separate one-entry slots for reading and writing.
  A read must agree on every attribute, origin, adjacent group and the remaining message. Restore fresh
  records in the local field order or keep the original parser. Only wire fields enter a write, never
  local image or transfer handles. Do not reinterpret a different whitespace or escaping decision.
- `whenForm` uses both exact instants and both host-resolved days. Different rounding and future-day
  decisions stay local. `knownEngineOrEmpty` and `normalizeAgentID` can reuse only a product that maps
  to the same static driver ID. Blank defaults, unknown IDs and descriptors still follow the client.
  Each scalar slot keeps at most 16 answers. [Consumer tests](../../harmony/tests/core-host/forward-time-agent-consumers.test.mjs)
  check skipped local work, rejected answers and stale tasks after clear, reset and rebind.
- `evaluateRewindEligibility` and `evaluateRewindPoint` (#52927) have separate eight-entry caches. Keep
  descriptor-dependent legacy decisions local. Only an any-point request needs the text for draft restoration.
  `projectBranchView` caches one complete ID projection with at most 128 rows and 128 versions. Resolve IDs
  against the current snapshot, keep its partial flag and bypass ambiguous identities. Never execute a rewind.
- `offersReplyTranslation` uses the finished reply already held by the model. Four entries distinguish the
  exact text, hint and target. Require agreement on the hint family and all three offers. The model has no
  original byte count, so do not infer one from a clip marker or try to hydrate a reply.
- `detectRichFileKind` can skip rich preview checks for a validated script/stream extension. MIME and text
  flags still decide the result. `decodeArchivePreviewText` can skip the NUL scan of a matching prefix of
  at most 576 bytes. It still checks the suffix and decodes text locally. An unknown MIME cannot choose
  either path. [Host tests](../../harmony/tests/core-host/rewind-language-file-consumers.test.mjs) cover
  all six slots, including subarray offsets, late completion and the original local fallback.
- `resolveMinutesWait` (#52981) reuses up to eight display lines keyed by the published hints and minutes
  state, never a hub publication or the transcript. Inbox uses eight presence keys and one ordered set of
  source choices. Reconstruct fresh model entries and keep the first display label for each source key.
- `parseCountsViewObject` checks the 16 KiB UTF-8 limit before looking up either of two validated views.
  The shared reducer retains raw fields, so a local transformation such as an unknown held reason stays in
  TypeScript. Six scoped badge keys include roster eligibility, manager selection and each selected metric's
  value, not just the revision. A missing metric cannot produce a partial sum. [Host tests](../../harmony/tests/core-host/minutes-inbox-counts-consumers.test.mjs)
  check all five slots, including malformed replies, cleared generations and hits that skip local work.

[Sidebar and change tests](../../harmony/tests/core-host/sidebar-fold-consumers.test.mjs) use the real Rust helper
with both readers per domain. They check all 39 sidebar and 13 change inputs, 2,016 sidebar combinations and
396 edit combinations. Of the latter, 324 reuse the native aggregate and 72 retain the TS estimate. The tests
check for an actual skipped sort or aggregation on a hit and exercise unbound, failed, malformed and stale replies.

[Consumer equivalence tests](../../harmony/tests/core-host/client-projections.test.mjs) compare the immediate
TypeScript result with a repeat read after real Rust replay. All 127 supported search sizes (2–128) must return
the same row objects in order without a second TypeScript sort. All 384 Inbox combinations (32 section masks,
six choices, with and without Done history) must produce a native plan and preserve choices, loaded counts,
visible sections and row identity. Separate tests exercise registration, rejection and cache invalidation.
These are host computation checks, not screenshots, on-device NAPI qualification or device speed measurements.

## Single-group sync driver

Mobile adapters can drive one group per runtime without changing the chat `Action` or `Effect` enums. Use
`PersonaCoreClient.sync` (C `persona_core_sync`), `RustCore.sync` (JNI `NativeBridge.sync`) or NAPI `coreSync`.
These calls wait for the existing worker: serialize them on a background executor, **never on the UI thread or in
callbacks**. A reply belongs to its command, not to a chat wake, `drain` or `flush`.

- `SyncCommand.Start(features)` creates the group once. `SyncReply` contains the fresh state and no actions.
- `Step(now, input, inspect)` takes nondecreasing host milliseconds and one `SyncInput`. The host supplies decoded
  frame metadata, opaque configuration and credential handles, and retry jitter in `[0, 1)`. Report socket results
  with their generation and return complete timer tickets. The core never reads time or runs the returned actions.
- Consume `actions` in order. An empty list is a successful no-op. `state` is absent unless `inspect` is set; the
  worker then encodes the borrowed post-step state, including timers, without cloning it. A compact no-op reply is
  nine bytes (absent state and an empty vector). ArkTS callers must use safe integer inputs and deadlines.
- A bad command, step before start, repeated start or backward timestamp fails without advancing the driver. C returns
  an empty buffer, JNI returns null and NAPI throws. Free all C replies with `persona_core_bytes_free`. Closing the
  runtime drops the group; a closed handle cannot be reused. The host still owns all actual sockets and timers.

`sync_through_runtime`, `sync_boundary`, `tests/c_abi_smoke.c`, `SyncDriverBindingTest` and `sync-driver.test.mjs`
compare the same initial states and each full `(state, actions)` pair, with malformed-input and wrong-expectation
controls. JSON `kind` tags remain fixture notation; bincode uses variant indices from the same Rust declarations.
Neither device integration nor production transport is exercised by these binding tests.

### Sync client adapters and known differences

**HarmonyOS (#51872).** `EntryAbility.onCreate` registers a factory, not a running core. `ClientConnectionController`
opens one `CoreSyncDriver` for the event subscription after credentials are available. A new pairing, credential,
Hub or manager retires the old runtime. The configuration numbers are local handles, not identifiers. `PersonaCore`
passes only the handle and encoded bytes to an ArkTS task-pool job for the blocking NAPI call. Commands run in order;
adjacent broadcast updates can share their maximum sequence number, never across a hello, restart or lifecycle event.

- The controller admits frames through the existing identity, compatibility and writer-epoch checks. The next upgrade
  carries the driver's ordered, escaped stream and sequence pair only after baseline hydration. A matching resumed
  hello replays from the last broadcast, not the hello's watermark. A private `extension_ui_stream` never advances it.
  A parallel route challenger starts fresh and cannot retire the incumbent before confirmation. A stream name longer
  than 512 UTF-16 code units or a hello sequence outside ArkTS's safe integer range forces a fresh baseline.
- The driver owns retry deadlines, drop/restart grace and the delayed phase. The host returns the whole timer ticket.
  It stops sending as soon as the socket fails, even during grace. OS path recovery supplies the existing stalled
  signal and honors pending writes. The host closes transport on background and resumes on foreground; a voice lease
  keeps its connection until released. Push invalidations still use the native refresh path, not a new silent-push dial.
- Pairing, trust and compatibility failures still stop retrying. A missing factory, failed open or failed command
  keeps or restores the original TypeScript retry (1 s doubling to 30 s, no resume query). Closing cancels timers,
  invalidates queued replies and releases the handle. `native-sync.test.mjs` runs the production factory and codecs
  with a structured-clone task-pool stand-in and the real `host_replay` registry. Device NAPI loading is unverified
  here. The [device suite](../../harmony/README.md) includes a task-pool smoke test that rejects fallback.

**Android (#51872).** Pass `--es debug.syncShadow on` to `DebugEntryActivity`, then recreate the connection (or
restart the app); use `off` to disable it for new connections. The default and Release always use Kotlin alone.
`OkHttpHubConnection` supplies only optional decision snapshots, not request or frame bodies. `ShadowSyncDriverAdapter`
loads JNI lazily on a per-connection FIFO worker. After 128 waiting observations, it drains the accepted prefix,
reports overflow and stops rather than claiming parity after a gap. A native failure retires only that observer.
`PersonaCoreShadow` records fixed rule and operation names and aggregate counts, never stream names, URLs, credentials,
identifiers, payloads or exception text. The worker advances complete Rust timer tickets in observed host time; it
never schedules a real dial or changes a Kotlin result.

| Observation | Differences the shadow reports, not exemptions |
| --- | --- |
| Retry and grace | Kotlin normally waits 80–100% of a doubling 1–20 s base and honors Retry-After. Rust starts a cold dial at 1 s without jitter; after a live drop it tries 300–600 ms, then ±20%. Both use fast restart jitter and 8/30 s grace, but Kotlin starts its restart window at the notice and can surface a timeout or fresh start sooner. Route failover can retry immediately. A revoked pairing stops Kotlin; Rust backs off for at least 60 s after a 401. |
| Phase and lifecycle | Kotlin starts Connecting and has Updating, trust, compatibility and permission states. Rust initially shows Online for 1.5 s and treats the first frame as connected. Kotlin gates `client_hello` on a feature and may resend it. It retains background sockets and probes on wake; Rust suspends on background and schedules a 25 s wake deadline. Path changes can restart Kotlin even when Rust would ping. |
| Cursor and health | Compare the accepted hello and broadcast cursor, `resumed`, actual dial resume point and post-sync cursor separately. Kotlin withholds a fresh stream until `Synced` and can roll back a delivery-overflow cursor. Rust has no delivery barrier. Kotlin supplies heartbeat timeliness and weak-network state; Rust decides stalled state but does not schedule probes. |

`ShadowSyncDriverAdapterTest` exercises the real JNI worker and an OkHttp connection with a local fixture. Release JVM
checks reject comparison classes even with the debug preference set. `release-android` omits the sync JNI and C exports
from both packaged ABIs; the host and other platforms retain their binding. The native guard checks both libraries.

## Build and test

Needs rustup; `rust-toolchain.toml` pins the compiler.

```sh
cargo test --locked                                # unit tests and the shared fixtures, directly and through the runtime
cargo run --locked -p persona-core-typegen          # regenerate the clients' codecs after changing a wire type
cargo run --locked -p persona-core-typegen -- --check
cargo build --locked --release -p persona-core-ffi # libpersona_core.{a,so,dylib}
bash scripts/test-c-abi.sh                        # independent C11 client + dynamic C exports (Linux)
python3 -I scripts/ohos-napi-defs.py --check        # napi-derive definitions and index.d.ts
python3 -I scripts/test_ohos_napi_defs.py           # declaration parser and drift-check regressions
```

`scripts/ohos-napi-defs.py` runs a host `cargo check` with the `ohos` feature and `NAPI_TYPE_DEF_TMP_FOLDER` set.
`napi-derive-ohos` 1.2.0 writes one JSON record per exported function there; this generator maps those records to
`harmony/entry/src/main/cpp/types/libpersona_core/index.d.ts` in its stable function order. Binary inputs, results and effects use native
`Uint8Array`, and every wake/effect callback must have no leading error argument and return `void`; `changedChat`
keeps separate chat and version arguments. The declaration's `CoreHost` facade and method references stay unchanged.
`--check` compares the complete generated file; without it, the same deterministic output is written for inspection.
No NAPI library is linked or loaded. For testing the converter alone, `--records <JSON-lines file>` replaces Cargo,
and `--print-records` prints the validated raw records. Keep the complete generic `ThreadsafeFunction` types on the
`#[napi]` functions: napi-derive does not expand Rust type aliases into their TypeScript callback signatures.

`scripts/ci/core.sh` runs all of these, plus formatting and clippy. On Linux, `scripts/test-c-abi.sh` compiles
`tests/c_abi_smoke.c` as a separate C11 client against the checked-in header, dynamically links it to the exact release
`libpersona_core.so`, and checks that the header's declared functions have dynamic exports. The client replays the
unchanged fixtures through every pure C projection: sort's `empty_list` and the three iOS-derived held cases (#9033),
`persona_core_project_agent_bots` for 8 rows, 2 orders and 3 chat lists, `persona_core_project_attention` for 6 summaries,
`persona_core_project_needs_you` for all 18 Agents cases, `persona_core_project_entries` for the 64 Assistant
snapshots and 13 grouped trays, `persona_core_project_triage` for 75 decisions, 14 lists and 3 related-key sets,
`persona_core_project_session_search` for 32 shared and two Web-specific result arrays,
`persona_core_project_chat_search` for all 20 field and index pairs,
`persona_core_project_deep_links` for 28 paths, 4 link pairs, 78 parses and 12 owner paths,
`persona_core_project_card_actions` for all 33 pending card cases and four direction and review checks,
`persona_core_project_model_names` for 56 display names and contexts, 31 comparisons and 77 compact labels,
`persona_core_project_file_kinds` for 426 filename results including explicit null colors,
`persona_core_project_counts_views` for 14 transitions and `persona_core_project_token_count` for 26 labels,
`persona_core_project_tool_names` for all 81 tool display results,
`persona_core_project_reply_language` for 22 replies and `persona_core_project_look_colors` for five decoded PNGs,
`persona_core_project_forward` for 12 operations, `persona_core_project_time_rule` for 12 forms and
`persona_core_project_input_clip` for 21 complete documents in each encoding,
`persona_core_project_rewind_edit` for 36 eligibility decisions, 26 rewind points and eight branch views,
`persona_core_project_graph_layout` for 19 graphs, `persona_core_project_minutes_wait` for 17 lines and ten
published snapshots, `persona_core_project_prompt_cache` for six estimates,
`persona_core_project_session_info` for 53 lookups, `persona_core_project_provider_import_link` for seven encodes
and 54 pastes, `persona_core_project_inbox_sources` for six presence cases and one list of choices,
`persona_core_project_bot_sessions` for 30 rows, `persona_core_project_passed_up_cards` for 13 pairs of lists and
`persona_core_project_chat_export` for five Markdown documents,
`persona_core_project_due_groups` for 54 results, `persona_core_project_attention_decay` for 15 results and
`persona_core_project_screen_input` for 24 results,
`persona_core_project_approval_policy` for 80 cells, `persona_core_project_screen_link` for 17 frames and
`persona_core_project_screen_video` for 20 frames, with both codecs checked in both directions,
`persona_core_project_screen_tier_ladder` for 13 ladders, `persona_core_project_screen_tier_signals` for 14 receiver
timelines and `persona_core_project_screen_tier_policy` for 29 decision timelines,
`persona_core_project_todo_writes` for 24 replies and three settlements, `persona_core_project_comments` for
14 message cases, `persona_core_project_map_tiles` for nine sources and 11 points,
`persona_core_project_meeting_echo` for 25 lines, `persona_core_project_meeting_transcription_problems` for
nine classifications, `persona_core_project_capability_matrix` for six readiness snapshots,
`persona_core_project_speakers_align` for 23 timelines, `persona_core_project_agent_highlights` for four rankings
and `persona_core_project_todo_push` for eight decisions,
`persona_core_project_people_lookup_bounds` for 30 queries, `persona_core_project_main_chat_background` for
46 rounds and `persona_core_project_onboard_presets` for seven previews,
`persona_core_project_preview_handoff` for 36 offers, `persona_core_project_plan_continuation` for 37 plan pages
and `persona_core_project_persona_cards` for four pending-card lists,
`persona_core_project_port_halfclose` for 20 controls and five sequences, `persona_core_project_handoff_todo_sync`
for 11 missing-row decisions and `persona_core_project_plan_snapshot` for seven streams,
`persona_core_project_navigation` for five catalogs and both saved spellings, `persona_core_project_usage_windows`
for the four account decisions and their visible windows, `persona_core_project_agent_names` for ten singles and three batches,
`persona_core_project_todo_counts` for 11 lists, `persona_core_project_pref_scope` for nine snapshots and both reports,
`persona_core_project_file_types` for two raw files and `persona_core_project_file_types_ext` for eight extensions,
`persona_core_project_timeline_highlights` for ten turn and star cases, `persona_core_project_todo_wait` for 14 rows,
`persona_core_project_onboarding` for eight traces with 31 replies and three restarts,
`persona_core_project_inbox` for 65 item, list and bar results, `persona_core_project_sidebar_chats` for the 39 sidebar
snapshots, `persona_core_project_fold_changes` and `persona_core_project_fold_sources` for the 13 and 11 work
summaries (including swapped-manifest controls), `persona_core_project_side_fold` for all 15 inventories and pages,
`persona_core_project_background_fold` for all 20 settled rounds,
`persona_core_project_link_routing` for 50 classifications and `persona_core_project_permission_title` for 16 titles,
`persona_core_project_injected` for the 18 current cases and `persona_core_project_star_prompt` for 13 steps,
`persona_core_project_answer` and
`persona_core_display_answer` for all 15 question + 9 recommendation cases (complete conditional expected objects,
invalid page/option and the U+200B boundaries), `persona_core_project_stream_chunks` for all 21 complete
`{done, tail}` objects, `persona_core_project_stream_repair` (#9241) for 22 fence + 19 marker/boundary + 39
table/boundary complete `{repaired, end}` objects stated independently from the Apple tests/source and existing JNI
replay. The separate `persona_core_project_plain_open_fence` (#9563) replays #9515's five explicit Apple assertions
and 31 source-derived controls through complete `{text}` objects and wrong-expectation controls, including Unicode
whitespace, exact drawn predicates and malformed input.
`persona_core_project_turns` for all 57 static cases with the checked-in current-iOS overlay
applied by the client (73 complete turn objects across the 54 non-empty cases), and
`persona_core_project_task_index` for all five complete expected objects plus the background receipt, and
`persona_core_project_viewed_images` (#9017) for the complete post-overlay ordinary viewed line and a source-derived
folded line, plus `persona_core_transport_frame` for the shared-scalar Envelope gate and Other routing (20 named
refusals). The latter is not the full 17-case wire corpus. `persona_core_project_recents` (#9654) dispatches the
existing fixture-facing operations and compares all 11 conversation + 10 setup complete expected objects directly
from the unchanged JSON. The shown operation receives its existence predicate as an explicit `existing` string list;
there is no storage or clock. Expected objects
are compared completely after a canonical re-serialization (sorted object keys, exact array order and scalars);
exact-name manifests, malformed-input empty buffers and a deliberately wrong expected object are checked per domain.
A missing fixture, client source or release library fails rather than skips. This proves a real C compiler/linker can
consume the C ABI; it is not a Swift importer, Apple ABI, NAPI/HAP, physical-device or performance test. Generated
inputs and the executable stay under the ignored `native/app-core/target/` directory.

Android's `:core:rustcore` tests build a host copy of
the library and replay the same continuity, transport, sort, Needs You, agent bots, attention, entries, triage,
sidebar chats, session search,
chat search, Inbox, fold changes and sources, deep links, side fold, card actions, background folds, model names,
file kinds, link classification, permission titles, kept views, token counts, tool names, reply language, avatar seeds,
injected messages, star prompts, sidebar visibility and aliases, usage windows, agent names, rewind/edit, forwarding, relative
time, tool input clipping, session details, provider links, source choices, filed to-do counts, preference scope,
raw file probes, extension checks, due groups, attention statistics and policy, pixel scrolls, echo decisions,
transcription problems, capability snapshots, preview offers, plan continuation, pending Persona cards, state and
static-turn fixtures through the real JNI binding under CheckJNI.
`StateBindingFixtureTest` (#9691) compares the
complete expected objects for two `session_state` and eleven `hub_state` fixtures through `NativeBridge.projectState`.
The pure fixture adapter in `persona_core::state` is shared with the ArkTS host helper; no second state machine,
persisted client state or production adapter is introduced. The JNI
entry is debug/test-only and excluded from the Release Android export. The
turn replay compares complete expected `turns` arrays using the checked-in `spec/fixtures/lines/ios/differences.json`.
Its 57 cases include three that compare empty arrays only; they do not verify layout. It does not compare rendered
lines, execute Swift or connect a production Android adapter. The operation replay (#8815) additionally drives
`RustCore` dispatch/drain through JNI, preserves each raw JSON item and calls the turn projection at all 10 checkpoints
in the four existing operation cases. It compares 13 complete turn objects and exact item IDs against the same checked-in
corpus plus overlay, and separately replays the existing replacement through the standalone `replace` branch. These
runtime operations are not incremental ChatStore rebuild, rendered-line/layout, task-index or device-performance evidence.
The stream replay (#8827) calls `projectStreamChunks` through the real Kotlin/JNI boundary for all 21 existing
`spec/fixtures/stream-chunks/split.json` cases, comparing complete `{done, tail}` expected objects from the unchanged
fixture. It checks malformed input and a wrong expected object. It does not execute Swift, visual gaps, rendering,
timing/coalescing, production adapters or physical-device performance. The fence/table/marker StreamRepair slices have
separate real host-JNI coverage; this PR adds their C ABI and ArkTS host replays. Only their SwiftPM projection remains
unimplemented; the generated NAPI export is committed but no NAPI library has been loaded or executed.
The fence StreamRepair replay (#9051) calls `projectStreamRepair` through real Kotlin/JNI for 21 independently
stated repaired strings and six explicit code/text end cases from Apple's tests, including opener/closure indentation,
partial markers and malformed/wrong-expected controls. The final-marker hold-back (#9084) replays all 13 Apple
`markersOnly` cases/controls plus digit boundaries. Table repair (#9164) replays all 22 repair and 15 table/text end
assertions from Apple's table-related tests, including half-written rows, early delimiter rows, list indentation and
lazy-line exclusion. Inline repair (#9286) replays all 51 explicit Apple inline-related assertions and 13 separate
source-derived boundary controls. Its scalar scanner follows emphasis/strikethrough flanking, code spans,
links/images, escapes, bare/autolinks and inline-formula skipping. All 342 Unicode-scalar prefixes of Apple's mixed
reply are replayed through real stream-chunks JNI into stream-repair JNI, preserving each completed-line prefix and
leaving the finished reply unchanged. Math end (#9395) adds Apple's six explicit math assertions and 57 source-derived
controls for open/closed blocks, one-line display formulas, inline formulas in prose, money, code spans, CJK, trailing
indentation, Unicode whitespace and the 400-extended-grapheme plausibility boundary. It follows the distinction between
scalar-based inline repair and `MathMarkdown.display`'s extended-grapheme indexing; it does not implement
`MathMarkdown.rewrite` or rendering. Plain-open-fence projection (#9515) separately replays all five explicit Apple
assertions and 31 source-derived controls through `projectPlainOpenFence`. It preserves the source's distinct Scan and
Foundation whitespace rules and injects the complete drawn-info-string predicate; it does not execute a renderer.
The answer replay (#8838) calls `projectAnswer` and `displayAnswer` through real Kotlin/JNI for all 15 question and
9 recommendation cases. It compares complete existing expected objects with their conditional fields and checks invalid
input, a wrong expectation and the U+200B boundary. #9233 adds a ninth recommendation for newline / NBSP / TAB
trimming and retains the same complete-object comparisons. This does not execute Swift, send a resolution to the hub, measure
UI timing or connect a production Android adapter. The TaskIndex replay (#8842) covers the fixture-facing fields from
`TaskIndex.build`: five existing complete expected objects and a background receipt with empty notices/statuses. It
checks real JNI output, malformed input and a wrong expectation. It does not project rendered ChatLine, full task
consumer state, UI badges or actual background execution. The viewed-image leaf (#8860, #8943) uses the existing turn
projection to keep the image entry's owner, compares complete post-overlay and source-derived viewed lines through
real Kotlin/JNI, and checks duplicate/running/error/Read-extension and wrong-expectation cases. Folded images follow
path/size/`i:` identity and join ordinary tool images in work-group order; no-image folds produce no line. Missing
optional fold fields do not reject queued text+image messages (#9024); actual fold grouping is unchanged. This is not
`full ChatLine, multiple viewed lines, FoldImage.ref synthesis, UI image loading or actual tool execution. SwiftPM
replays the same bounded leaf on macOS (#9237 / #9246): 28 complete post-overlay objects and eight no-line boundaries.
Its full-suite pass after #9252 is not separately claimed by this audit; no real-NAPI, production or device result follows.

```sh
cd android && ./gradlew :core:rustcore:test
```

Android's production packaging lives in `:core:rustcore-android`, leaving the JVM/JNI replay above intact. Its pinned
NDK 29.0.14206865 / direct LLVM build, ABI sizes, uncompressed 16 KB packaging and real device fixture replay are
described in `android/core/rustcore-android/README.md`. `scripts/build-android.sh` produces both ABIs without
`cargo-ndk` (`PERSONA_ANDROID_ABIS` and `PERSONA_ANDROID_CARGO_PROFILE` narrow a debug build; debug packages use the
`android-dev` profile); the Gradle task declares the core inputs so unchanged sources do not recompile Rust.

## Android continuity adapter (#7448)

`:core:data` routes native chat transport through `ContinuityAdapter`. Kotlin wraps the existing reducer and sync
and remains the production default; `-PpersonaContinuity=rust` selects Rust for repository unit tests. Rust owns one
lazy process-wide core, starts it on a worker after a frame, and applies patches and chat-owned fetch effects on
coalesced frame drains. Only the JVM test scheduler waits with `flush`; the app returns after dispatch, not after a
patch acknowledgement. State wakes use their chat identity.

The adapter consumes #7554 without changing Rust, JNI or codecs: `ChatPatch.verified` owns verification,
`Action::HubChanged` owns changes heard during a fill, and adjacent input/`Ack` submissions distinguish applied no-ops
from queued work. Asynchronous fold responses carry `fold_id`, so independent folds open concurrently. Asynchronous
older/fold calls install a single-use input slot before dispatch and wait with `withTimeoutOrNull`; effects from expired inputs cannot satisfy
later calls. The driver tags effects at the worker's ordered Ack wake and delivers completed slots from `patch.acked`.

Asynchronous fill completion belongs to the applied callback chain. Merely queuing `After` or `Reloaded` neither
finishes nor cancels it; until a response is successfully queued, its request owner reports failures or cancellation
with `FillFailed`. Only content inputs newer than an error's input boundary can clear that error; arbitrary or older
Acks cannot. Each reconciliation waits for its own successful fill-response receipt. Synchronous repository paths
retain the original state-lock sections, serialized HTTP operations, downloaded fold results and error-clearing rules.
They do not use receipt timeouts, operation slots or submitted-history generations. Only asynchronous adapters submit
outside that lock and open concurrent folds. Ack-only frames reuse the item list, skip coverage scans and do not
schedule cache writes.
`Rejected` has no chat
or input identity, so the driver records diagnostics and broadcasts a notification without failing another chat or
releasing its gates. Bounded native waits and the core's duplicate-fill gate keep later retries possible.

Enable the debug-only shadow with `-PpersonaContinuity=shadow` in JVM tests, or launch `DebugEntryActivity` with
`--es debug.continuity shadow`, then force-stop and relaunch the app (use `kotlin` to turn it off). Kotlin remains
authoritative: the shadow serially replays every input on its own background queue, waiting only for its own core,
created after the first frame. It compares item ids/order, items, covered, history, hasMore, loadedOnce and requests.
Kotlin's per-step gap/verified and Rust's persistent verification authority are not equivalent fields: cache restores
and live pushes intentionally differ, covered by a separate real-JNI contract test rather than a second state machine.
Rust-only acknowledgements and concurrent-fold capability do not change the Kotlin result returned to the repository.
`PersonaCoreShadow` reports contain only domain, rule and input kind with counts/flags; never items, identifiers, text,
history or sequence values. Driver-level rejection has its own `rust-rejected` rule, including rejection followed by
an exception, and never logs the rejection reason through the shadow. Native failure disables only that chat's shadow.
Neither accept nor close waits for Rust; close preserves queued inputs. After every 10 completed input comparisons,
and after draining on close, each shadow logs only `compared=<count> mismatches=<count>` to `PersonaCoreShadow`.
`compared` excludes queued inputs, failed native work and rejections; `mismatches` counts individual rule reports.
Release source sets contain neither the shadow nor its preferences.

## iOS production DEBUG continuity shadow (#8970)

The iOS `ChatStore` remains the authoritative production implementation behind its continuity adapter. DEBUG mirrors
its immutable inputs into the real C core on a private serial queue, applies each drained patch and compares decoded
items and continuity state. The mirror covers the native cached snapshot, prefetch and reload-retention semantics,
older pages and independently opened folds. Core effects never reach transport. A patch is a delta, not a snapshot;
scheduling-only inputs must not clear its state by draining without applying it.

Diagnostics contain only the domain, rule and input shape (kind, counts and presence flags). They never contain item
JSON, message text, identifiers, history or sequence values. DEBUG uses the mirror by default, with
`-showContinuityShadow NO` to turn it off and `YES` to opt in for performance A/B; Release has neither the mirror nor
the switch. Optimized simulator evidence is labelled as such and is not a physical-device acceptance.

## iOS Agents-list adapter and sort shadow (#9058)

`AgentSortProjectionAdapter` returns the existing Swift `AgentListProjection`; there is no Rust production-selection
path. `-showAgentSortShadow` is opt-in in DEBUG only. The observer waits for the published structural revision, takes
the cache's immutable input and already-computed projection, then submits at most one running and one pending comparison
to a utility queue. Presentation folds, including `TabPanes` tabs, are not part of the production cache key and never
rebuild or reorder its result. JSON conversion, C ABI invocation and typed output comparison happen off the main actor,
not in a view body. Reports contain only the domain, a rule, enum values and counts/flags, including a periodic compared
count; never titles, identifiers, paths, query text or exception messages.

The shared `agents_list` fixture contract remains unchanged. `presentation_rows` is a separate opt-in for the compact By
Project tab rows (#9292), and the adapter passes the production-prepared parent rows, nested-row counting flags and
folded-child counts (#9136). The core applies the production `multiHub` / selected-`hub` setting before counts and quick
filters, retaining hub-qualified paths when two hubs have the same machine/session short ID. One frozen `now` drives both
sides of explicit `since:` and inferred Search as Code windows; timestamps retain fractional seconds.
The adapter preserves the production filtered traversal for `unread_shown`, independently of By Project display order.
Compact presentation rows reuse the computed group order rather than session-ID input order (#9335).
The core also projects iOS's Title, Conversation, User, Assistant and Errors scopes, prose-only reply text, all four error
reasons, dedicated machine/harness/project/model/pin settings and Search as Code heuristics (#9110). The adapter supplies
`goal.objective`, `todo.title`, `work.line` and the prepared flattened CodexTasks descendants as `search_subtasks`; a matching
descendant admits its root without becoming a separate row or count. These 27 independently derived cases extend the shared
corpus to 60 complete `agents_list` projections without changing any older expected object. Unsupported grouping and source
quick filters are still explicitly reported, not silently treated as parity.
With `inventory`, the core returns `filtered` and `unpinned` root ids independently of renderable groups. A nested row
that admits the query retains its prepared parent through `nested_match`; an unregistered-machine session stays in the
inventory without inventing a machine section. The DEBUG comparison consumes these arrays directly, and legacy fixture
outputs omit them unless requested (#9221). This is a DEBUG shadow, not approval to replace Swift with the core.

## Android Agents-list adapter and sort shadow (#8954)

`:feature:agents` supplies its existing scoped list projection to `AgentListAdapter`. Kotlin remains authoritative; the
default factory and the entire Release source set return only `KotlinAgentListAdapter`, with no observer or shadow class.
The optional DEBUG observer uses `projectSort` on its own FIFO worker after the Kotlin result has returned. Enable it in
JVM tests with `-Ppersona.sort=shadow`, or launch `DebugEntryActivity` with `--es debug.sortShadow on`, then force-stop
and relaunch (`off` disables it). Reports use the `PersonaCoreShadow` tag and hold only `agents-list-sort`, a rule code
and counts/flags/enum values: never titles, paths, queries, identifiers or exception messages.

The core's `state`, `machine` and `space` projections compare complete published outputs. `Repo` and `MachineSpace`
use the core's `space` projection for their inner list and separately report the unsupported outer repository/computer
headers; to-do, direction and history extensions are not silently called parity. Input conversion preserves multi-hub
identity and includes the core's `held` field from the shell's visible Agent chat and its entry-time Unread capture
while its held row remains open. The production Kotlin path still owns range preprocessing, `retainOpenedRows`, history
and children. A caller-supplied
instant makes `since:` searches deterministic. The 33 legacy checked-in `agents_list` fixtures pass through both production
Kotlin and the real host JNI projection, including three State, Space and quiet-fold cases for the production
`heldInList` behavior aligned with iOS (#9033). All 60 cases, including the scoped-search contract, pass the direct host-JNI
complete-expectation replay. The extended iOS settings are not a claim of Android UI or native-adapter adoption.
The separate multi-hub pin identity issue is #9027.

Release has no sort-shadow implementation and its native library does not export `Java_..._projectSort`. The app still
packages the other core entry points for the existing packaging work: this is a strict boundary for this shadow, not a
claim that the whole native library is absent. `buildAndroidReleaseCore` builds its own Cargo target and checks both
ABIs with `scripts/check-android-sort-shadow.py`; Release JVM tests additionally prove that no shadow class is on the
classpath and the factory remains Kotlin even when the debug property is set. Conversion, redaction, native failure,
production entry and old-vs-new Kotlin behavior have focused JVM tests. This is host and packaged-artifact evidence,
not a physical-device shadow run, Rust promotion or iOS behavior change. The production held-row alignment changes
which existing row and section the Android list displays; its host Compose captures are not device evidence.
## HarmonyOS Agents-list core (#8957, #8966)

`CoreAgentListAdapter` calls the synchronous pure `coreProjectSort` NAPI function directly. It is the only production
Agents-list sorter: the temporary ArkTS projection, debug shadow, snapshot worker and comparison reports are deleted.
`AgentWorkspace` maps the core's complete groups, `visible_rows`, folds and counts back to the original `ResourceRow`
identities used by native actions. The default is iOS By Status; By Machine and By Project are the other choices.
State/space folds, idle expansion, quick filters including BackgroundWaiting, pin/mute ranks, search operators and
multi-Hub machine identities all use the same settings as the core. When manager is supplied, machine paths are
`group|manager|id` (or `manager|id` for the default Hub); legacy input without it retains `group|id`. This keeps
same-Hub, same-ID managers independent (#9068). Per-Hub pin/mute preference scoping is the separate #9027 contract.
Native failure retains the last usable projection
and exposes the existing failure state instead of presenting an empty successful list. There is no second release
sorter or debug-only native fallback; an older build is the rollback boundary while no HAP/device evidence is available.

`harmony/tests/core-host/agent-sort-adapter.test.mjs` drives the production adapter's real native-import contract and
the real core through all 60 checked-in `agents_list` fixtures, including the three held cases (#9033) and the 27
scoped-search cases (#9110). The complete expected objects match **60/60**. Host workspace tests also exercise frozen-reading identity, explicit folds, filters
and offline-history membership. The portable suite provides a synchronous fake for the same NAPI boundary, not
evidence of an actual HAP NAPI callback.
Physical-device and HAP/NAPI execution remain **blocked: no physical device**; this host environment has no
`devecocli`, so a release HAP was not built.
## Android answer adapter and shadow (#9143)

`AnswerBuilder.build/display` keeps its existing signatures and delegates to a Kotlin-default `AnswerAdapter`, so every
existing Agent request and chat panel keeps the same returned Kotlin objects. The separate hub-provided task
recommendation text (`TodoAsk.recommend`) is not part of this question-option projection. Release compiles only the
Kotlin path; `RustCoreAnswer`, the observer and its preferences have no Release source-set or JNI entry.

The DEBUG launcher accepts `--es debug.answerShadow on` (then force-stop and relaunch; use `off` to disable it for the
next process). JVM `:core:domain:shadowTest` always compiles the observer separately from the production jar and is
also a dependency of the standard root `test`. Kotlin returns before the observer's own bounded FIFO worker converts
the question-only operation, loads the native library or calls JNI. At most 32 comparisons wait in that queue, repeated
labels are compared once per adapter after a successful comparison, and a full queue drops only new diagnostic work.
The DEBUG answer JNI itself uses a bounded Rust channel (one executing job plus at most one waiting job), with a
one-second result wait on the client's background worker. The main thread never calls it; a native thread that itself
hangs cannot be forcibly cancelled, but it cannot make the queue unbounded.
Permission, plan, screen, elicitation and quick-entry operations outside the pure core's contract are reported as
unsupported, not as parity. Exact answer/display comparisons stay in that worker, including picks and custom-answer
state for all three supported operations; a report contains only domain, rule and counts/flags/operation enums, never a
label, question, answer, identifier or exception message. Every 10 completed comparisons logs only
`answer compared=<count> mismatches=<count>` to `PersonaCoreShadow`.

The replay compares all 15 `questions.json` and 9 `recommended.json` complete expected objects through both the
current Kotlin builder and real host JNI, with the exact fixture-name manifest. Known semantic differences are asserted
as differences, not hidden by editing fixtures or the current production result. This is host/JVM and DEBUG observer
evidence, not hub delivery, UI timing or a physical-device run; Release's two answer JNI exports are checked absent on
both packaged ABIs. The U+200B display boundary was independently fixed by #9189 and is included in the ninth case.

The retained `other` draft that the stricter shadow reports as `other-state` (#9238) was decided with the iOS oracle, not
from either implementation. iOS's `QuestionForm.pick` leaves an emptied entry (`other[q.question] = ""`: the key stays),
and Advance, Submit and `send` change neither map. The core does exactly that, so it is unchanged; Android's
`AnswerBuilder`, which removes the key, is the side that differs. Every answer, page and resolution agrees, and iOS reads a
missing entry and an empty one alike, but Android's form draws its Other field while the key exists. An adapter that
stores the core's draft must therefore drop an emptied entry first, or the form must test the text instead of the key.
Until then the shadow keeps reporting `other-state` for each accepted single choice: that is this known difference, not
noise to filter out. `answer_projection.rs` asserts the rule for all 24 cases and for the issue's two-question chain, and
`TestResolutionFixturesIOS` (macOS, `PERSONA_VERIFY_IOS_FIXTURES=1`) asserts it against iOS's own code for every question
case and for that chain. The shared `expected` objects carry answers, not the draft, so no fixture or replay manifest
changed.

## Reproducing phase-1 evidence

These are experiment entry points, not claims that every cell has run. A host or simulator result never substitutes
for a physical-device result. Raw library bytes, stripped bytes, an app's packaged increment and store-download size
are separate measurements; gzip is not a store-download report. `docs/plans/plan-rust-core.md` keeps the measured
values and the open cells for #6871.

| Evidence | Command / entry point | What still has to be supplied or measured |
| --- | --- | --- |
| Core tests, codec drift, HarmonyOS binding lints and notices, release FFI and independent C ABI client | `scripts/ci/core.sh` | Rustup, a C compiler and binutils on Linux; no phone or platform SDK. The lane adds the `aarch64-unknown-linux-ohos` Rust target and lints `persona-core-ohos` with its `ohos` feature, which the host build never compiles. The separate C11 client links to the real release library, but this is not evidence of Swift/Apple ABI or a device library. |
| Real host-JNI boundary | `cd android && ./gradlew :core:rustcore:test` | JDK 21; host JVM tests do not need the Android NDK or a device. |
| Android ABIs and packaged bytes | Build the APK, then run `native/app-core/scripts/android-package-report.py` with the exact arguments in `android/core/rustcore-android/README.md`. | x86_64 Linux, JDK 21, SDK 37 and NDK 29.0.14206865. Reports raw/stripped/gzip/APK bytes and ELF/APK alignment, not store downloads. |
| Android real packaged-JNI replay | `native/app-core/scripts/android-device-test.py --serial <owned serial> --suite replay --apk </absolute/path/to/debug androidTest.apk> --output <report directory>` | An explicitly owned emulator or device; no hub is needed. The existing host and software-emulator passes do not establish physical arm64 or a 16 KiB kernel. |
| Android optimized benchmark | The same runner with `--suite benchmark` and the release androidTest APK | Physical arm64 / 16 KiB-kernel evidence is **blocked: no physical device** (maintainer decision, 2026-11-14); do not wait for it. If an arm64 Android 15+ device with a 16 KiB kernel later becomes available, rerun this existing command and retain its named device/build and raw samples. Keep the original 100 warm-ups, 1,000 samples and 50 µs / 1 ms budgets; an emulator failure stays a failure. |
| Apple XCFramework and real-C XCTest | `native/app-core/scripts/build-apple.sh`, then `xcrun swift test --package-path apple/Packages/PersonaCore -Xswiftc -warnings-as-errors` | macOS and Xcode; no physical phone is needed. On Linux with a Linux Apple toolchain the script builds the device and arm64 simulator slices without the macOS one (#16944), so the XCTest run still needs a Mac. `DEVELOPER_DIR=<Xcode 26.0.1>/Contents/Developer scripts/ci/apple.sh packages` checks the minimum compiler when that Xcode is installed. Other Xcode versions must be labelled "26.0 not verified". |
| Apple launch, stream, scroll and ten-open/close memory | `scripts/app/perf-test.sh` covers only its listed frame/hitch suites. A launch and ten-open/close memory entry is not yet implemented; do not infer those results from it. | Physical-iPhone evidence is **blocked: no physical device** (maintainer decision, 2026-11-14); do not wait for it. An owned simulator and named optimized build may still supply reference data. App Launch / Allocations / Animation Hitches are the procedures for a later device; an XCFramework or archive is not a download-size measurement. |
| HarmonyOS API 26 library | `OHOS_SDK_NATIVE=<API 26 native SDK> native/app-core/scripts/build-ohos.sh` | An installed API 26 native SDK, the Rust OHOS target and populated offline Cargo cache are still required. The script derives `OHOS_NDK_HOME` (which `napi-build-ohos` reads) from the directory that holds the SDK's `native` directory. With a stub SDK layout the build compiles the release closure and stops at the link step; an actual link has not been run. Host registry tests do not link the device NAPI. |
| ArkTS codec and wire corpus against the real core, on the host | `scripts/ci/core.sh` builds the helper and runs `harmony/tests/core-host/replay.test.mjs` and `transport.test.mjs`. Locally: `cd native/app-core && cargo build --locked -p persona-core-ohos --example host_replay`, then `PERSONA_CORE_HOST_REPLAY=$PWD/target/debug/examples/host_replay node --test '../harmony/tests/core-host/*.test.mjs'` (Node.js 22.15+). | ArkTS-encoded actions drive the real runtime through `persona-core-ohos`'s registry, and ArkTS decodes the effects and patches: 38 cases / 94 steps, plus independent samples of every chat, sync and storage type whose bytes must match in both directions. It caught `u32` fields being written and read as 8 bytes (#7485). The wire corpus is also replayed through the transport decoder with byte-identical items, and representative `WirePayload` actions are compared with hand-built `WireBatch` actions. Host evidence only: no NAPI library, HAP or device; callbacks arrive as records, not thread-safe functions. |
| HarmonyOS real-NAPI replay | `devecocli build --modules entry@ohosTest`, then install and run `aa test` with `coreReplay 1`; exact arguments are in `harmony/README.md`. | **Blocked: no physical device** (maintainer decision, 2026-11-14); do not wait for it. A future API 26/HDC environment must also have DevEco CLI and the native SDK. HAP linking, real NAPI callbacks, device timing and packaged increment remain unmeasured. |

Physical-device cells are no longer prerequisites for the next milestones. They stay explicitly blocked above rather than
being marked passed or supplied by a simulator. Xcode 26.0.1 minimum-compiler verification remains a separate Mac
toolchain task, not a physical-device requirement. Device selection, signing, SDK installation and license acceptance
belong to the maintainer's environment if it later becomes available; none is silently substituted by an emulator or
a release upload.

The ArkTS host tests live outside the portable `harmony/tests/*.test.mjs` glob, because the replay needs the helper
binary; a missing helper or too-old Node fails the test rather than skipping it. `harmony/tests/core-host/sort.test.mjs`
replays every Agents-list sort projection and all 13 existing `session_state` / `hub_state` cases against the real core.
The state command shares `persona_core::state::project_fixture` with the real Kotlin/JNI consumer (#9691), which calls
`session_state` and `AgentState::from_hub`; expectations come only
from the unchanged checked-in fixtures, with exact-name, invalid-input and wrong-expectation checks.
`harmony/tests/core-host/projections.test.mjs` (#8937) replays the current 15 answer + 9 display_answer,
21 stream_chunks and 5 task_index cases plus the background receipt through a host JSON projection command; #9233 added
the ninth recommendation. The answer comparison preserves the fixture's
conditional next-page, picks and display fields. The receipt retains its description and started call with empty
notices/statuses. Exact manifests, malformed inputs and deliberately wrong expected objects are checked per domain.
`harmony/tests/core-host/stream-repair.test.mjs` (#9241) replays the same 80 complete `{repaired, end}` objects
through the `stream_repair` host projection command, including the digit, leading-blank-line and delimiter boundaries.
Both surfaces reject malformed inputs and deliberately wrong `end`, wrong `repaired` and extra-field expectations.
The separate `plain_open_fence` host projection (#9563) replays #9515's five explicit Apple assertions and 31
source-derived controls through complete `{text}` objects and wrong-expectation checks, including malformed input and
non-drawn preservation.
The `ohos`-feature NAPI projection exports are `coreProjectSort`, `coreProjectAgentViews`, `coreProjectNeedsYou`,
`coreProjectEntries`, `coreProjectTriage`, `coreProjectSidebarChats`, `coreProjectFoldChanges`, `coreProjectFoldSources`,
`coreProjectBackgroundFold`, `coreProjectSessionSearch`, `coreProjectChatSearch`,
`coreProjectInbox`, `coreProjectDeepLinks`, `coreProjectSideFold`, `coreProjectCardActions`, `coreProjectLinkRouting`,
`coreProjectPermissionTitle`, `coreProjectInjected`, `coreProjectStarPrompt`, `coreProjectModelNames`,
`coreProjectFileKinds`, `coreProjectToolNames`, `coreProjectReplyLanguage`, `coreProjectLookColors`,
`coreProjectNavigation`, `coreProjectUsageWindows`, `coreProjectAgentNames`,
`coreProjectForward`, `coreProjectTimeRule`, `coreProjectInputClip`, `coreProjectRewindEdit`,
`coreProjectGraphLayout`, `coreProjectMinutesWait`, `coreProjectPromptCache`,
`coreProjectBotSessions`, `coreProjectPassedUpCards`, `coreProjectChatExport`,
`coreProjectDueGroups`, `coreProjectAttentionDecay`, `coreProjectScreenInput`,
`coreProjectApprovalPolicy`, `coreProjectScreenLink`, `coreProjectScreenVideo`,
`coreProjectScreenTierLadder`, `coreProjectScreenTierSignals`, `coreProjectScreenTierPolicy`,
`coreProjectMeetingEcho`, `coreProjectMeetingTranscriptionProblems`, `coreProjectCapabilityMatrix`,
`coreProjectSpeakersAlign`, `coreProjectAgentHighlights`, `coreProjectTodoPush`,
`coreProjectPeopleLookupBounds`, `coreProjectMainChatBackground`, `coreProjectOnboardPresets`,
`coreProjectTodoCounts`, `coreProjectPrefScope`, `coreProjectFileTypesExt`, `coreProjectFileTypes`,
`coreProjectTimelineHighlights`, `coreProjectTodoWait`, `coreProjectOnboarding`,
`coreProjectAnswer`, `coreDisplayAnswer`, `coreProjectMarkdown`,
`coreProjectStreamChunks`, `coreProjectStreamRepair` (#9241), `coreProjectPlainOpenFence` (#9563),
`coreProjectViewedImages` (#9577), `coreProjectRecents` (#9584), `coreProjectTaskIndex` and `coreProjectTurns`; their
generated declarations are checked for drift. `coreDisplayAnswer` takes a bare option label. `coreProjectLookColors`
takes straight RGBA8 and `coreProjectFileTypes` takes raw probe bytes, both as `Uint8Array`. The other projections
take JSON documents.
`harmony/tests/core-host/recents.test.mjs` (#9584) replays all 11 conversation and 10 setup fixture cases through the
real `recents` host dispatcher, comparing complete expected objects and exact manifests. The fixture supplies the shown
operation's existing-key list in place of a persistence closure; no storage, clock or production adapter is introduced.
`harmony/tests/core-host/viewed-images.test.mjs` (#9577) compares the ordinary complete post-overlay object and the
source-derived folded object through the real `viewed_images` host projection, including identity, order, malformed,
no-image and deliberately wrong expectations. It does not reconstruct `FoldImage.ref`, load images or project full
`ChatLine`s.
`harmony/tests/core-host/turns.test.mjs` (#9235) adds `coreProjectTurns` and its host JSON projection. It compares
all 57 unchanged static cases after applying the checked-in current-iOS overlay: 54 nonempty cases hold 73 complete
turn objects, and three explicitly named cases compare empty arrays rather than establishing layout coverage. The
same generated ArkTS codec and existing registry dispatch/flush/drain commands replay four operation cases at all 10
checkpoints, with exact item IDs and 13 complete turn objects; an existing burst is also replayed through the
standalone `replace` branch. Exact manifests, malformed/wrong-shaped inputs and deliberately wrong static and
checkpoint expectations are checked. The helper supplies a fold range only after the real runtime requests it. No
turn fixture, overlay or turn-grouping semantics changes.
`harmony/tests/rustcore-wire.test.mjs` round-trips the generated codec against itself, which cannot catch a symmetric
mistake, so it is not a substitute. These host projections do not execute the NAPI functions or exercise a state codec,
a loaded NAPI module, NAPI argument conversion or callbacks, a HAP/HDC run or a physical device. In particular,
turn helper evidence does not replace #8808's real Linux NAPI addon loader. The production HarmonyOS `coreProjectSort`
consumer is a separate merged adapter (#9066), exercised on the host by `agent-sort-adapter.test.mjs`.
The HarmonyOS entries, triage, fold sources, deep links, card actions, background folding,
chat search, link classification, injected, star prompt, kept-view and file-kind hooks remain replay-only.
For the equivalent client computations,
see [Android comparisons and HarmonyOS consumers](#android-comparisons-and-harmonyos-consumers-52150).

## Release hot paths on a Linux host

From the repository root, run `native/app-core/scripts/bench-hotpaths.sh`. It runs 21 ignored tests serially with
`cargo test --locked --offline --release`. Populate the pinned toolchain and Cargo cache first (on a fresh connected
host, run `cargo fetch --locked` in `native/app-core`). No new crate, runtime instrumentation or CI time limit is
required. Set `PERSONA_BENCH_RAW=1` for the per-iteration nanoseconds as well as the summary. Compare builds on the
same machine with the same CPU affinity and without other builds running. Run the Android checks **separately**:
Gradle's `buildHostCore` also writes to Cargo's debug target directory and can replace libraries during doctests.

In-memory rows have 100 warm-ups, 1,000 timed iterations (5,152 for each prefix sweep) and a separate allocation pass
on the same inputs. The disk backlog uses 24 bursts in each of the three passes, including warm-up. The test
binaries wrap `System`; the counter is off while timing. Calls count allocations, zeroed
allocations and reallocations **on the measured thread**; bytes count requested sizes, including the full new size
on realloc, not live heap, RSS or bytes copied. Input preparation, checks and the final returned value's destruction
are outside the clock. Corpus rows time the entire loop, including dropping each projection. No pass/fail timing gate.

- `sort.corpus67` runs every `agents_list` case (67 at measurement, including the original 60); complete expected
  objects are checked first. `sort.search400` projects 400 sessions with a project qualifier, two words, a Working
  filter and space grouping (213 matches). `ffi.sort400` includes JSON decode and encode through the C entry point.
- `turns.full800`, `task_index` and `viewed_images` use the same 160 exchanges with tool calls and results.
  `turns.append` reprojects each growing prefix from 701 to 800 items. This is not a new incremental API.
- Stream rows visit **every Unicode scalar prefix** of prose, math, code fences and tables. They time splitting,
  repairing the entire prefix, and splitting then repairing just the tail, respectively. `answer.corpus15` projects
  all question operations. `transport` decodes a 384-item WebSocket frame, not a pre-parsed JSON value.
- `needs_you.128+32` projects a parsed snapshot of 128 sessions and 32 cards on folded children. Terminal waits,
  mutes, a space exception and a quiet key give 64 rows, 55 badge rows and one counted bot home.
- `cache.window800` takes the same parsed transcript as turns through the committed watermark, dependency-aware
  tail, persistence check and JSON assembly (ten retained items, zero extra size overhead, below the image cap).
  The codec rows use a different 128-item snapshot with two long exchanges. `cache.crc32` builds just the header
  over the 738,586-byte payload. Encode includes bincode and the separate header; decode verifies the contiguous
  file and reads the bincode snapshot. They exclude filesystem IO, item parsing and worker dispatch.
- `markdown.full` projects the complete mixed reply; `markdown.prefix` reparses each growing prefix, including
  incomplete fences. This uses the existing HarmonyOS binding's Markdown feature, without NAPI, rendering or IO.
- A 512-item chat receives successive full replacements of the last item, growing by 48 bytes per push in 100-push
  cycles. `continuity.apply` starts with parsed items. `patch.publish` times the real worker's diff, patch construction
  and no-op host wake synchronously. `runtime.dispatch` queues pre-encoded bytes on a real worker; `runtime.drain`
  pulls its nonempty update. `flush` is a barrier **outside** both spans. `drain512` pulls a fresh 512-insert page;
  `encode512` measures only bincode on that patch. These spans are not additive.
- `entries.256` and both `triage` lists start with 256 tasks and 128 sessions. Entries adds 32 pending questions;
  the retry list adds 16 start failures and exercises both placement policies. Inbox groups 512 messages, 128
  sessions and 32 cards with timestamp ties and a space mute, then repeats with a case-insensitive query.
  `sidebar_chats.512` resolves 64 pin preferences, 256 order preferences and 12 tag groups. All inputs are parsed
  before timing. `chat_search` projects one long item: the full mixed Markdown reply or 24 sets of hidden context,
  quoted text, pasted words and attachment metadata.
- `storage.backlog32` is a worker measurement on a real filesystem. Four threads each dispatch eight distinct
  equal-sized launch saves paired with explicit flushes. Start the metered worker after enqueueing, so its entire
  backlog is available and its allocations are counted. Time through worker exit, including real syncs; exclude
  setup, dispatch and the final CRC, generation and last-turn checks. A separate live-reader stress test covers
  interleaving with disk IO. Do not compare backlog timing to a single launch save or to a dispatch-only span.

### Twelve shared projection workloads (#52526)

For native client maintainers. These exercise the existing pure Rust APIs on the host, not necessarily production
readers on a phone. No new client switch. Prepare each input once. Single-snapshot results live past the stop
time; a corpus iteration includes dropping each result. The outer JSON codecs are not timed. JSON **inside** a
projection, such as a count view or search receipt, is part of its work.

| Case | One timed iteration |
| --- | --- |
| `side_fold.512+128` | 128 groups, each with a root, a side, its child, a tab worker and a card on the child. Check the separate home and chat targets. |
| `background_fold.514` | One settled patrol with 256 call/result pairs, including 64 dispatch envelopes, 16 failed tools and a final reply. |
| `fold_changes.96` | 32 patches and 64 single-line replacements in 25-line edits, grouped into 32 files. |
| `fold_sources.68` | Four opened pages and 64 six-hit searches alternating JSON and text, with overlapping URLs and late titles. |
| `deep_links.parse78` | All 78 parse cases, requesting Desktop filtering for the 29 cases with a route or refusal. |
| `link_routing.urls50` | Classify the 50 original hosts and malformed URLs without resolving or opening them. |
| `model_names.corpus164` | 56 display labels, 31 attribution comparisons and 77 compact labels. |
| `file_kinds.paths426` | 208 extensions as lowercase filenames and uppercase paths, plus 10 plain names. |
| `card_actions.corpus37` | 33 pending card inputs and four direction and review cases. |
| `permission_title.corpus16` | All 16 tool, command and fallback choices, without translation. |
| `counts_views.8x8` | A newer revision in a reverse-ordered snapshot of eight hubs with eight managers each, six metrics per view. |
| `token_count.labels52` | Both rounding policies on the 26 shared signed token counts. |

### Seven native projections and host codecs (#52776)

For maintainers comparing client-side computation with the codecs used by native hosts. Each row below is one
whole batch. [The shared inputs](tests/hotpath_corpus.rs) use the checked-in requests and invented larger samples,
not user data or a frequency estimate. Python 3 decodes the five original PNGs with the existing fixture decoder
before measurement. Each projection result is dropped inside its batch. The typed rows exclude request decoding.

| Typed case | One iteration |
| --- | --- |
| `reply_language.replies26` | All 22 requests plus four longer English, Chinese and Japanese replies with prose, code, links and the 8 KiB sample limit. |
| `look_colors.png5`, `look_colors.crop128` | Five 16 × 16 straight RGBA images together, then a separate 128 × 128 masked gradient with texture, muted colors and competing peaks. |
| `navigation.sidebars6` | The five visibility snapshots plus 128 distinct keys, a repeated alias, 64 order anchors, group overrides, one removal, 96 enabled keys and 16 omissions. |
| `navigation.keys137` | The order lists from both alias records plus all 129 catalog keys, using the owned canonical key API. |
| `usage_windows.accounts4+64` | Four original accounts and 64 accounts with four windows each, including open-ended, expired and hidden meters. |
| `agent_names.3x138` | Each of the three readers handles ten product IDs and 128 further names including aliases, unknowns, blanks and case variants. |
| `injected.messages146` | All 18 current requests (including the replacement restart row) plus 128 ordinary, protected, wrapped and unwrapped messages, including long lines. |
| `star_prompt.steps141` | Thirteen original requests and 128 independent snapshots spanning queries, launches, cooldowns, onboarding, dismissals and completed prompts. |

The `ffi_codec` and `ohos_codec` rows exercise the production `project_json` functions on the same batches. Each
has one combined raw RGBA row and a separate `aliases` row for both complete normalization requests **instead of**
`keys137`. Other requests start as pre-encoded JSON. The byte path validates UTF-8 and returns owned bytes; the
string path starts with a borrowed string. Both use the existing host meter. They do **not** include foreign calls,
exception handling, JNI conversion or a NAPI engine. The existing `ffi.sort400` still enters through C. The byte
differential below calls the actual C exports. No timings measure UI rendering, feedback latency or device speed.

The detector streams filtered text into a fixed-size stem counter. It must keep word breaks around dropped
addresses and full-width letters. The seed still uses two passes with no heap storage for pixels or bins. It
compares a rotated hue numerator to a three-bin span instead of dividing again. Sidebar runs use ordered slots;
invisible extensions can still consume automatic slots before the cap. Usage skips unnecessary timestamps but
always reports staleness. Borrowed text keeps an owned fallback for JSON escapes. Prompt sizing changes the
writer, not the device state machine. See the PR linked to #52776 for all paired results including controls.

### Messages, filed lists, preferences and file probes (#52886)

For native maintainers. The [shared batches](tests/hotpath_batches.rs) are deterministic examples, not a model of
traffic. Each sample includes every request in the row and drops its results. Run `message_and_list_hotpaths` on
the first three executables below to profile just these 32 cases. Do not mix that profile into a paired run.

| Core case | One iteration |
| --- | --- |
| `forward.budgets30`, `forward.prefix2` | All 30 legal pick counts. Separately, the shared private prefix scanner via `injected::parse` with a known trailing notice, including recognition of that notice. One 32-deep block and one run of 30. |
| `forward.write_json2`, `forward.read_json2` | The public read and write operations include JSON even in the core rows. Write one and 30 reversed picks, cutting after 20,000 and 2,000 scalars per block, with attribute and context escapes. Read both nested and grouped messages, including six origin groups, entities and other markup. |
| `time_rule.parse280`, `time_rule.forms140` | Both RFC 3339 instants in each of 12 fixture and 128 fractional requests. Separately, classify all 140 pairs including parsing, all three calendar sources and date formatting. |
| `input_clip.go5`, `input_clip.sdk5` | Per encoder: 24,576 and 24,577 bytes, 384 object rows, 320 fields, and two long strings containing escapes and Unicode separators. Start from the inner document and return the actual bytes. |
| `todo_counts.filed8`, `todo_counts.merge2x256` | Eight filed rows, then two managers with the same 256 IDs, both readers, sibling alerts, closed parents, all sections and overlapping project slugs. |
| `pref_scope.resolve9`, `pref_scope.reports32` | Nine fixture snapshots, then resolution and drift for each of 16 masks over four distinct keys, including disabled reports. |
| `file_types.extensions12`, `file_types.probes12` | Three matching and nine nonmatching spellings. Each fixture at 512 bytes, 576 bytes and full length, then six 64 KiB probes: truncated and invalid UTF-8 tails, intact and damaged 188- and 192-byte streams. |

Each codec has nine rows: forward write and read, time forms, each clip encoder, both filed lists together, all
preference operations together, extensions and probes. As above, the byte path validates the input before calling
`project_json` and the string path does not. Both take raw probes. These are host computations, not VM or C calls.

A forward cut counts Unicode scalars before any escaping. The prefix scanner skips runs of ordinary text without
changing the shallowest-close fallback. The timestamp parser widens seconds to `i128` before converting to
nanoseconds. Clipping borrows canonical tokens only after validation. Escapes, noncanonical numbers, duplicate
keys and unpaired surrogates retain their separate normalization paths. Strictly increasing decoded names need
no duplicate table. The filed-row index is per manager; the short preference check still compares raw keys before
validating values. Only whole blocks of nonzero ASCII can skip both text checks. Binary sync always starts at the
original probe offsets. See the PR linked to #52886 for the paired tables, including regressions and controls.

### Snapshot replays (#52970)

For native maintainers. `snapshot_hotpaths` uses [24 batches](tests/hotpath_replays.rs) in each of the three
integration-test executables. Each sample projects and drops all results in one row. The first four readers
only expose `project_json`, so their Rust names end in `.json`: they include both parsing and serialization.
`bots` and `attention` time `project` on parsed requests; chat and waiting-title cleanup at decode time is **not**
in those typed rows. Each `ffi_codec.` row also includes UTF-8 validation and returns bytes; `ohos_codec.`
starts and ends with strings. Both codecs include JSON. Neither measures a foreign call or a device.

| Batch | One iteration |
| --- | --- |
| `rewind.edit36`, `points26`, `views8`, `history512` | Three separate fixture batches, then 512 active rows with a mismatched anchor suffix, 128 feed cards and 128 history rows. Keep 384 active IDs and 97 distinct cards. |
| `graph.tree6`, `grid97`, `fold200`, `layer90`, `layer300` | A small tree, three packed leaf groups, two folded subtrees (154 visible), then two downward DAGs. Compare grouping by parents and title with title-only regrouping at 300 nodes and 600 edges. |
| `minutes.publish10`, `lines17`, `progress64` | Retained rounds, display fixtures and finishing passes with fractional, exact, overrun and nonnumeric progress hints. |
| `cache.rates6`, `expiry96` | The six catalog examples, then four lifetime spellings and four expiry relationships, including an offset tie, missing hourly rates and zero tokens. |
| `bots.rows8`, `preview`, `order7`, `order256`, `lists3`, `chats201` | Fixture rows, a flattened table and clipped Unicode, two pinned sorts with ties, fixture lists and a 201-chat list with plain and formatted titles. Validate the entire list before taking 200. |
| `attention.single`, `badge`, `full64`, `capped256` | A handed form and delegated question, the mixed badge example, then 64 and 256 sessions with two cards each. Include mirrored cards, tied fractions, mute exceptions and escaped routes. Keep all 56 eligible rows or the default 20 of 224. |

The graph uses its ID index for wire key order, not for edge order, grouping or the first depth-first visit.
Count hidden nodes on the unpruned adjacency before reusing it for layout. A history feed similarly consults
only the prefix index, before inserting the selected suffix. See the PR linked to #52970 for the fixed-CPU
results, including earlier rows and the separate C11 runs through the dynamic libraries.

### Native reader replays (#53046)

For maintainers of the native clients. `reader_hotpaths` uses [the same 27 batches](tests/hotpath_readers.py)
for direct Rust `project_json`, the UTF-8 byte codec, the string codec and a separately linked C11 client.
The string codec and direct Rust intentionally measure the same work in different builds. They do not include
NAPI, JNI or a device. The Rust test also measures `PixelScroll` on 256 binary records in each direction and
`boundary_wait_ms` on nine scalar inputs. One sample is an entire named batch, including dropping results.

- Session detail, HTTP errors, hub decisions and a wide pending switch; link parsing, copying and model fallback;
  Inbox presence and ordered choices with 512 rows and 256 distinct keys.
- Bot and plain rows (one call per session), 512 cards folded across 256 sessions with mutes, Markdown documents,
  128 tool calls with results and Unicode text on both sides of the 4,000-scalar limit.
- Local day boundaries and client lists, waits, a 512-item spring transition, policy decisions, 2,048 events
  spanning both ends of the 30-day window, and scroll records including refusals, signed zero and reserved bytes.

Use the Cargo executables below with `reader_hotpaths` in place of `hotpaths` (omit the runtime) for these
84 Rust rows only. For first use, run each integration binary twice more in new processes, setting
`PERSONA_BENCH_COLD=time` and then `PERSONA_BENCH_COLD=count`. This measures just the first request per
reader, before preflight, not process start or cold disk. Keep these nine single observations per process
separate from the warm distributions. Use Python 3.10+ and a time zone database. On Linux with glibc, from
`native/app-core`, use a distinct absolute `CARGO_TARGET_DIR` per revision for the following additional runs:

```sh
cargo build --locked --offline --release -p persona-core-ffi
cargo build --locked --offline --release -p persona-core-ohos --example host_replay
lib="$CARGO_TARGET_DIR/release"
python3 -I tests/hotpath_readers.py > "$lib/readers.tsv"
for mode in time count; do
    flag=
    if [ "$mode" = count ]; then flag=-DCOUNT_ALLOC; fi
    cc -O3 -std=c11 -Wall -Wextra -Werror -pedantic $flag -Icrates/persona-core-ffi/include \
        tests/hotpath_readers.c -L"$lib" -Wl,-rpath,'$ORIGIN' -lpersona_core -o "$lib/c11-$mode" || exit 1
done
ldd "$lib/c11-time"
# In each alternating run, pin both executables to the same CPU as Rust.
for mode in time count; do taskset -c "$cpu" "$lib/c11-$mode" < "$lib/readers.tsv" || exit 1; done
```

C includes the exported call and `persona_core_bytes_free`. Only the separate counting executable interposes
glibc `malloc`, `calloc`, `realloc` and `posix_memalign`; `alloc` reports totals divided by the sample count
at analysis time. `cold_ns` and `cold_alloc` precede each reader's first warm-up. Compare identical input files,
use all raw warm samples for nearest-rank p50 and p95, and average allocation passes separately. To check both
Rust `host_replay` binaries and their C11 clients, pass the two trusted `release` directories to
`python3 -I tests/hotpath_reader_diff.py "$before" "$after"`. The script compares bytes before parsing,
checks all 262 expanded fixture answers, then the measured batches, 4,096 generated requests per reader
(seed 53046) and mutations including duplicate keys and every single-byte scroll substitution. Keep all inputs
synthetic. Do not capture or print real provider links.

### Projection batches and interleaved comparisons (#53223)

For native maintainers. `batch_hotpaths` reuses the reader meter above. The [36 batches](tests/hotpath_projections.py)
exercise nine JSON entry points, with identical request bytes for direct Rust, the FFI byte codec, the OHOS string
codec and the independent C11 call plus free. The frame readers decode and encode actual length-prefixed binary
messages inside the JSON boundary; the numbers include hex and JSON, not just the binary operations. No JNI, NAPI,
network, map fetch, rendering or device timing. A sample includes every call in a batch and drops all outputs.

- Approval matrix, 256 commands and locked routes; both directions of every link and video fixture, 256 data and
  report messages in each direction, all 255 channels, and 64 KiB payloads with full-width offsets or timestamps.
- To-do outcome and error classification, 256 replies and a 1,024-event settlement with contradictory final events.
  Read and write 256 mixed comments, including reversed source positions and truncation. Preserve input order rather
  than sorting. Clip notes at the 4,000 UTF-16 unit boundary, including a pair spanning the cut.
- Map descriptors and zoom limits, inclusion edges and 512 point transformations. The caller prepares four 16-by-8
  grids of tile centers at zoom 5, 10, 15 and 20 outside the timer. There is no batch or viewport API in the core.
- Display ladders across 256 caps and biases, 512 refinement bursts, 480 frames with decode and presentation
  events and 61 receiver snapshots, and two 512-step policy timelines (mixed evidence vs repeated rebuilds).

On a trusted Linux/glibc host, use the Cargo procedure below with `out=$CARGO_TARGET_DIR` (an empty, absolute
output directory per revision). Also follow the **Native reader replays** build commands above for each revision,
including the original C clients and `readers.tsv`. Then, from `native/app-core` in each tree:

```sh
lib="$CARGO_TARGET_DIR/release"
python3 -I tests/hotpath_projections.py > "$lib/projections.tsv"
for mode in time count; do
    flag=
    if [ "$mode" = count ]; then flag=-DCOUNT_ALLOC; fi
    cc -O3 -std=c11 -Wall -Wextra -Werror -pedantic $flag -DPROJECTION_BATCHES \
        -Icrates/persona-core-ffi/include tests/hotpath_readers.c -L"$lib" -Wl,-rpath,'$ORIGIN' \
        -lpersona_core -o "$lib/projections-$mode" || exit 1
done
python3 -I tests/hotpath_projection_diff.py "$lib"  # single-build preflight only
```

Set `a` and `b` to the two target directories, `logs` to an empty directory and `cpu` to one idle logical CPU.
Use the same compiler, machine, features, lockfile and test sources, and no concurrent builds. From `native/app-core`
in the candidate tree, using Bash and Python 3.10+:

```sh
set -e
for suite in readers projections; do cmp "$a/release/$suite.tsv" "$b/release/$suite.tsv"; done
python3 -I tests/hotpath_projection_diff.py "$a/release" "$b/release"
for i in 1 2 3 4 5 6; do
    order='A B'
    if (( i % 2 == 0 )); then order='B A'; fi
    for side in $order; do
        target=$a
        if [ "$side" = B ]; then target=$b; fi
        python3 -I tests/hotpath_pairs.py run "$target" "$cpu" > "$logs/$i$side"
    done
done
python3 -I tests/hotpath_pairs.py summary "$logs"/{1..6}{A,B} > "$logs/results.csv"
```

The runner checks C linkage and uses fresh integration processes for first-use timings and counts. It includes
all prior controls, including the previous C11 workloads. Keep all 430 warm and 72 first-use rows separate. Pool
raw nanoseconds by case and build for nearest-rank p50/p95. For first uses, p95 is the maximum of six observations.
Use `alloc` totals (not rounded summaries) divided by the corresponding iteration count. Wins and ties use the two
within-pair percentiles. Above, `summary` takes **pair** order, not chronological order. Keep exploratory profiles
and diagnostic reruns out of the six pairs.

The [differential](tests/hotpath_projection_diff.py) compares both Rust host replies and both C buffers **before**
JSON parsing, including Rust error text and empty C refusals. It checks all 234 independent cases and 37 reverse
frames, the 2,645 timed requests, 4,096 generated inputs per entry point (seed 53223), and separate mutations of
records, headers, frame bodies, duplicate fields, precision and window boundaries. Only the fixture oracle uses
its original coordinate and display tolerances. Invalid outer JSON may be refused by the Rust host before dispatch.

### Reproducing the paired host measurements

Use two clean trees with the same lockfile and features. The optional `--no-run` flag emits Cargo JSON so an
experiment can pin the exact executables rather than globbing stale files. In each tree, from its root:

```sh
native/app-core/scripts/bench-hotpaths.sh --no-run > "$out/build.jsonl"
jq -sr '[.[] | select(.reason == "compiler-artifact" and .profile.test and .executable != null)
    | select(.target.name == "hotpaths" or .target.name == "persona_core_runtime")]
    | sort_by(.manifest_path | split("/")[-2])[] | .executable' "$out/build.jsonl" > "$out/binaries"
```

Use separate, empty output directories outside the checkout. For each run use the same logical CPU and fixed
crate order on both builds. Each run uses the four selected executables:

```sh
while IFS= read -r binary; do
    PERSONA_BENCH_RAW=1 taskset -c "$cpu" "$binary" hotpaths --ignored --nocapture --test-threads=1 || exit 1
done < "$out/binaries"
```

Collect all 21 tests and 367 Rust rows per run. Alternate A/B and B/A three times; do not include initial profiling runs. Pool each case's
nanoseconds across six runs per build and take rank `ceil(n * p / 100)` for p50 and p99, without trimming.
Average the corresponding six allocation passes separately. Neither a CI timing gate nor a device latency estimate.

For a byte comparison, build `cargo build --locked --offline --release -p persona-core-ffi` in `native/app-core`
on both revisions. From the candidate root, pass **trusted local builds** to the optional host check:

```sh
python3 -I native/app-core/tests/hotpath_differential.py "$before/libpersona_core.so" "$after/libpersona_core.so"
```

The check compares returned C buffers before decoding them, including empty error buffers, JSON refusal reasons
and the original bytes of kept views. It also checks the original expectations and exercises session search,
which shares the model reference parser. It requires different binaries and counts successful generated requests
per projection so that two broken adapters cannot pass by rejecting every input. The seven additional domains use
an independent seed (52776) and include 103 fixture requests. Raw RGBA, unlike JSON, accepts any four-byte pixel.
The generated success check for these domains excludes JSON `null` and the gray fallback. The original seed
and 13-domain stream remain unchanged. Seed 52886 adds the six domains above, including 122 fixture and extension
checks. Compare both encoders to the exact expected documents, not re-parsed JSON. A valid unknown MIME is a
nonempty JSON string encoding an empty value. The file-probe guard rejects oversized buffers, not invalid UTF-8.
Seed 52970 adds the six snapshot readers. Check 141 fixture results (including ten publications) and require all
28,672 generated requests to succeed. Compare malformed and reordered requests separately, including duplicate
keys, folded cycles, both graph limits and duplicate chat IDs beyond the visible prefix.

### Paired results for the twelve new projections (#52526)

The initial profile on `a158e6458247` ranked eight cases above 20 µs at p50; the other four were below 9 µs.
For the paired experiment both trees include the later tool-name implementation and its default features. A is
`d0955a90b4b4` plus just that benchmark commit. B is `6c174d07b607`. The same 95 Cargo artifacts matched on
profiles, features and targets. Both builds used Rust 1.98.0 on Linux x86_64 (Xeon Platinum 8457C, ext4), fat LTO,
one codegen unit, the same directory and the same lockfile. The experiment ran the saved executables on logical
CPU 55, in the order above, without a concurrent build or profiler. All 739,584 raw timings are included. Values
are **A → B** per iteration; positive reductions mean faster. The last column counts pairs with a lower B median.

| Case | p50 (µs) | p50 reduction | p99 (µs) | Alloc calls | Requested bytes | Lower p50 pairs |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| `side_fold.512+128` | 226.299 → 161.370 | +28.7% | 394.831 → 258.829 | 2,552 → 1,005 | 376,410 → 290,370 | 6/6 |
| `fold_changes.96` | 176.155 → 116.826 | +33.7% | 272.341 → 175.962 | 825 → 60 | 192,712 → 9,726 | 6/6 |
| `background_fold.514` | 99.491 → 63.182 | +36.5% | 184.281 → 94.501 | 118 → 10 | 27,632 → 18,720 | 6/6 |
| `counts_views.8x8` | 81.424 → 56.847 | +30.2% | 114.869 → 97.822 | 1,241 → 207 | 74,689 → 66,872 | 6/6 |
| `deep_links.parse78` | 80.768 → 70.030 | +13.3% | 126.462 → 135.514 | 874 → 350 | 34,461 → 17,531 | 6/6 |
| `model_names.corpus164` | 75.289 → 44.441 | +41.0% | 123.991 → 85.552 | 1,583 → 660 | 34,385 → 10,274 | 6/6 |
| `fold_sources.68` | 62.636 → 7.733 | +87.7% | 129.877 → 12.809 | 422 → 50 | 11,664 → 4,890 | 6/6 |
| `file_kinds.paths426` | 19.708 → 18.771 | +4.8% | 28.990 → 28.488 | 423 → 0 | 1,510 → 0 | 6/6 |
| `link_routing.urls50` | 8.927 → 8.530 | +4.4% | 17.228 → 14.696 | 0 → 0 | 0 → 0 | 6/6 |
| `token_count.labels52` | 3.419 → 3.366 | +1.6% | 5.877 → 6.065 | 52 → 52 | 504 → 504 | 5/6 |
| `card_actions.corpus37` | 1.404 → 1.367 | +2.6% | 1.540 → 1.949 | 36 → 36 | 6,614 → 6,614 | 6/6 |
| `permission_title.corpus16` | 0.518 → 0.522 | -0.8% | 0.554 → 0.558 | 0 → 0 | 0 → 0 | 3/6 |

All eight edited workloads had lower medians in every pair (48/48) and fewer requests and bytes. The other
38 rows were unchanged in both allocation columns. Side placements borrow IDs and reuse edge slots; background
rounds keep seen IDs but drop settled call details. Changes reuse line tables and the Myers frontier, preserving
the original limits before removing equal ends. Sources stop only after every retained page has a title and the
list is full. That happens early in this workload; a late title can still require every search. Deep links and
count views borrow unescaped fields. Model labels append words directly. Short ASCII suffixes use the stack;
Unicode and long suffixes retain the original lowercase path.

**Limits.** Seven optimized p99s fell. The deep-link p99 rose 7.2% despite six lower medians and 524 fewer
requests per batch. Of the four unmodified new workloads, permission titles rose at p50 and p99, and card actions
and token count rose at p99. Of the 34 earlier controls, 19 rose at p50 (range: 6.7% faster to 4.3% slower) and
20 at p99 (largest rise: 41.4% for `triage.retries256`). `triage.groups256`, both Inbox rows, `chat_search.context`
and `turns.append` were slower at p50 in every pair. These shared-host results do not isolate the reason for
control drift or predict device latency. The PR linked to #52526 lists every control.

The C differential (seed 52526) matched all 16,652 outputs, including 948 original inputs, 222 empty buffers and
1,569 nonempty URL refusals. The twelve domains account for 15,586 comparisons; the rest cover session search.

### Before and after (#51759)

Linux x86_64, Xeon Platinum 8260, Rust 1.98.0, release (fat LTO, one codegen unit). A is benchmark-only
`31780a2d9` on `9906a3c4d`; B uses the optimized sources in `13bc3421d`. After the initial baseline, the same
release test executables for each revision ran on two pinned logical CPUs in order A/B, B/A, A/B. The table pools
all three runs per revision (3,000 or 15,456 samples, nearest-rank percentiles). Each cell is **before → after** per
iteration. Positive reductions mean lower latency. This was a shared host: control rows are unchanged code, not
speedup claims. **No emulator, device, UI render or end-to-end network timing is implied.**

| Case | Mean (µs) | p50 (µs) | p99 (µs) | Alloc calls | Requested bytes | p50 reduction |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| `sort.corpus67` | 461.819 → 419.394 | 398.573 → 420.411 | 710.394 → 603.691 | 4,687 → 3,900 | 417,346 → 405,017 | -5.5% |
| `sort.search400` | 1,239.080 → 868.940 | 1,199.548 → 884.400 | 1,785.372 → 1,200.254 | 13,742 → 7,742 | 817,744 → 663,174 | +26.3% |
| `ffi.sort400` | 2,172.754 → 1,630.517 | 1,994.437 → 1,466.160 | 3,063.779 → 2,374.649 | 18,569 → 12,569 | 2,479,470 → 2,324,900 | +26.5% |
| `turns.full800` | 1,981.556 → 1,091.197 | 1,801.985 → 968.525 | 2,830.905 → 1,619.113 | 22,178 → 13,304 | 1,888,006 → 1,139,218 | +46.3% |
| `turns.append` | 1,931.463 → 1,056.907 | 1,775.791 → 970.538 | 2,898.914 → 1,665.617 | 20,826.60 → 12,503.50 | 1,791,708.60 → 1,090,348.30 | +45.3% |
| `task_index` | 103.905 → 98.327 | 94.582 → 87.893 | 156.652 → 155.113 | 1,081 → 1,081 | 59,314 → 59,314 | control |
| `viewed_images` | 3,310.185 → 1,038.686 | 3,058.199 → 954.498 | 4,872.350 → 1,486.764 | 31,145 → 14,428 | 2,914,619 → 1,474,314 | +68.8% |
| `stream.split` | 11.660 → 10.626 | 10.576 → 10.721 | 30.864 → 28.896 | 76.61 → 76.61 | 16,532.64 → 16,532.64 | control |
| `stream.repair` | 22.969 → 10.968 | 19.664 → 9.205 | 63.737 → 35.102 | 23.20 → 13.37 | 35,790.14 → 24,955.30 | +53.2% |
| `stream.split+tail` | 15.280 → 11.476 | 13.993 → 10.675 | 40.400 → 30.821 | 87.86 → 83.85 | 17,781.04 → 16,909.49 | +23.7% |
| `answer.corpus15` | 7.714 → 6.820 | 6.222 → 6.092 | 16.183 → 13.719 | 196 → 196 | 23,218 → 23,218 | control |
| `transport.123524B` | 512.072 → 450.477 | 463.000 → 408.559 | 821.552 → 818.950 | 1,556 → 1,556 | 466,229 → 466,229 | control |
| `continuity.apply` | 59.789 → 57.360 | 50.030 → 49.238 | 94.920 → 89.018 | 8 → 8 | 17,886 → 17,886 | control |
| `patch.encode512` | 7.899 → 7.168 | 6.684 → 6.623 | 17.329 → 12.597 | 1 → 1 | 54,489 → 54,489 | control |
| `patch.publish` | 43.392 → 1.139 | 37.888 → 1.032 | 68.826 → 2.202 | 17 → 7 | 26,114 → 3,478 | +97.3% |
| `runtime.dispatch` | 4.509 → 3.331 | 3.205 → 3.142 | 14.951 → 10.587 | 1.03 → 1.03 | 2,583 → 2,583 | control |
| `runtime.drain` | 2.498 → 1.393 | 2.245 → 1.222 | 7.810 → 5.486 | 5 → 1 | 5,118 → 2,553 | +45.6% |
| `runtime.drain512` | 132.874 → 62.308 | 127.381 → 59.643 | 242.760 → 106.321 | 1,027 → 1 | 125,342 → 54,489 | +53.2% |

Search skips unused qualifiers and lowercases each visited field once. The 400-session path saved 6,000 requests;
the small fixture batch had a **5.5% higher p50**, despite 16.8% fewer requests and a 15.0% lower p99. Its run
medians overlapped (347–555 vs 304–482 µs). Turn grouping borrows ordered items and indexes the last tool result
in the visible prefix. Viewed images also skip a JSON round trip. Repair and end classification share one scan of
the original prefix. Publication keeps the shared item prefix; drain borrows pending operations until encoding
succeeds. Bincode already allocated once, so no speculative sizing or codec change was needed.

### Paired host results after adding storage and Markdown (#52063)

Both builds include session search (#52031). A is `086033745b` (only the extended harness on `e2bba3a321`);
B is `117dad9967` with the same harness, lockfile and features. This Linux x86_64 host (Xeon Platinum 8457C,
Rust 1.98.0, release, fat LTO, one codegen unit) differs from the first host. Compare within a table only.

After the initial baseline, the prebuilt binaries ran serially on the same two logical CPUs (14 and 56 on separate
cores) in order **A/B, B/A, A/B**, with no concurrent build or profiler in the experiment. To reproduce with two
prepared trees, warm each build with the script above, then run
`PERSONA_BENCH_RAW=1 taskset -c 14,56 native/app-core/scripts/bench-hotpaths.sh` in that order, substituting a fixed
pair available on the host. Pool each case's raw nanoseconds across the three runs per build (3,000 or 15,456
observations). Use rank `ceil(n * p / 100)` for percentile `p`, not the mean of three percentiles. Allocation columns
average the three separate count passes. No samples were removed.

Values are **A → B** per iteration. Positive p50 reductions mean faster. `task_index` shares timestamp formatting;
all rows below it are unchanged controls, not claimed improvements.

| Case | Mean (µs) | p50 (µs) | p99 (µs) | Alloc calls | Requested bytes | p50 reduction |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| `cache.crc32.738586B` | 1,934.719 → 483.115 | 1,924.282 → 483.253 | 1,993.204 → 502.328 | 0 → 0 | 0 → 0 | +74.9% |
| `cache.encode128` | 1,987.746 → 521.242 | 2,000.231 → 519.570 | 2,076.772 → 549.776 | 1 → 1 | 738,586 → 738,586 | +74.0% |
| `cache.decode128` | 2,101.421 → 626.758 | 2,109.131 → 621.515 | 2,229.427 → 708.906 | 2 → 2 | 738,558 → 738,558 | +70.5% |
| `cache.window800` | 262.633 → 214.774 | 220.764 → 183.211 | 426.342 → 343.553 | 1,294 → 14 | 33,779 → 22,579 | +17.0% |
| `transport.123524B` | 240.726 → 210.760 | 239.032 → 199.109 | 294.175 → 378.334 | 1,556 → 1,547 | 466,229 → 326,476 | +16.7% |
| `turns.full800` | 619.903 → 367.831 | 612.777 → 359.164 | 857.051 → 580.654 | 13,304 → 5,776 | 1,139,218 → 562,074 | +41.4% |
| `turns.append` | 603.122 → 356.130 | 593.984 → 340.185 | 950.732 → 625.902 | 12,503.50 → 5,429.80 | 1,090,348.30 → 530,324.50 | +42.7% |
| `viewed_images` | 636.680 → 191.098 | 622.676 → 187.577 | 1,001.955 → 279.564 | 14,428 → 3,229 | 1,474,314 → 492,623 | +69.9% |
| `needs_you.128+32` | 36.598 → 19.219 | 30.920 → 19.004 | 60.964 → 28.209 | 382 → 267 | 47,168 → 46,553 | +38.5% |
| `stream.split` | 6.834 → 5.786 | 6.758 → 5.604 | 13.667 → 13.485 | 76.61 → 69.77 | 16,532.64 → 6,498.23 | +17.1% |
| `stream.split+tail` | 7.517 → 6.469 | 7.430 → 6.415 | 14.900 → 15.209 | 83.85 → 77 | 16,909.49 → 6,875.08 | +13.7% |
| `markdown.full` | 245.682 → 229.656 | 239.016 → 221.973 | 366.047 → 388.825 | 3,463 → 3,015 | 619,405 → 606,285 | +7.1% |
| `markdown.prefix` | 121.452 → 113.484 | 124.846 → 118.483 | 239.797 → 215.280 | 1,743.88 → 1,520.68 | 281,735.32 → 275,219.98 | +5.1% |
| `task_index` | 55.208 → 57.393 | 54.434 → 54.971 | 68.805 → 96.173 | 1,081 → 1,081 | 59,314 → 59,314 | -1.0% |
| `sort.corpus67` | 195.746 → 201.986 | 185.974 → 187.687 | 346.773 → 364.590 | 3,900 → 3,900 | 405,017 → 405,017 | -0.9% |
| `sort.search400` | 480.226 → 465.870 | 466.286 → 454.888 | 783.898 → 738.525 | 7,742 → 7,742 | 663,174 → 663,174 | +2.4% |
| `ffi.sort400` | 924.006 → 910.725 | 902.466 → 895.917 | 1,447.824 → 1,462.130 | 12,569 → 12,569 | 2,324,900 → 2,324,900 | +0.7% |
| `stream.repair` | 7.836 → 7.456 | 6.689 → 6.722 | 27.263 → 20.315 | 13.37 → 13.37 | 24,955.30 → 24,955.30 | -0.5% |
| `answer.corpus15` | 5.508 → 4.359 | 4.413 → 4.273 | 8.378 → 7.099 | 196 → 196 | 23,218 → 23,218 | +3.2% |
| `continuity.apply` | 36.337 → 32.447 | 31.459 → 31.432 | 58.019 → 51.205 | 8 → 8 | 17,886 → 17,886 | +0.1% |
| `patch.encode512` | 6.014 → 6.059 | 5.907 → 5.820 | 8.039 → 8.126 | 1 → 1 | 54,489 → 54,489 | +1.5% |
| `patch.publish` | 0.768 → 0.867 | 0.766 → 0.792 | 1.044 → 1.510 | 7 → 7 | 3,478 → 3,478 | -3.4% |
| `runtime.dispatch` | 1.714 → 1.865 | 1.411 → 1.748 | 3.030 → 3.281 | 1.03 → 1.03 | 2,583 → 2,583 | -23.9% |
| `runtime.drain` | 1.832 → 2.023 | 1.774 → 1.985 | 4.015 → 3.736 | 1 → 1 | 2,553 → 2,553 | -11.9% |
| `runtime.drain512` | 44.067 → 47.255 | 44.731 → 49.111 | 75.704 → 75.227 | 1 → 1 | 54,489 → 54,489 | -9.8% |

The cache already used a compile-time byte table. Eight slices add 7 KiB of read-only tables and no heap requests.
The header and payload stay separate. The window saves 1,280 requests by checking borrowed context prefixes rather
than formatting tags. Frame validation borrows the raw array and checks its shape after the JSON reader has consumed
it in the original document. That removes the array copy and a list of raw references. Each decoded item still owns
its ID, kind, role and raw bytes: 1,536 requests for those fields alone. No change to error precedence or routing.

Turn lists borrow rows, take timestamps before removing the final answer, and move arrays into the output. Viewed
images stop visiting turns after the first tool group, without materializing the transcript JSON. The list indexes
are lookup-only: stable input order and sorts still determine badge rows. Stream cuts use original byte offsets;
plain Markdown cells avoid gap buffers and unquoted blocks avoid temporary line lists.

**Regressions and limits.** All 13 targeted rows improved at p50 in all three pairs. No row requested more bytes
or allocations. Pooled p99 **increased** for transport (+28.6%), split plus tail (+2.1%) and full Markdown (+6.2%).
Transport p99 by pair was 308.958 → 222.069, 277.193 → 383.474 and 263.325 → 309.330 µs. Keep the 139,753-byte
saving per frame and the consistent median gains, but do not claim a tail improvement. `task_index` rose 4.0% at the
mean, 1.0% at p50 and 39.8% at p99 with unchanged allocations. The shared host also showed increases in unchanged
controls: sort corpus, publication and dispatch (all three timings), FFI sort (p99), repair (p50), patch encoding
(mean and p99), drain and drain512 (mean and p50). Control p50 drift ranged from 3.2% faster to 23.9% slower;
these runs do not isolate the cause of the tail changes or establish device latency.

### Five shared projections and concurrent launch flushes (#52280)

Both sides include the new deep-link and fold projections. To reproduce A, apply only the benchmark commit
`c4c3ab6023ad` to `0299de4ef786`. B is `38701dd6e508`. The only harness difference is the private `Worker::action`
call that sets up the earlier publication benchmark. Same Linux x86_64 host (Xeon Platinum 8457C, ext4), Rust
1.98.0, fat LTO, one codegen unit, lockfile and features. After building both, run the tests selected by
`PERSONA_BENCH_RAW=1 taskset -c 26 native/app-core/scripts/bench-hotpaths.sh` serially in order **A/B, B/A**
three times. Substitute one available logical CPU to keep caller and worker placement fixed. No build or profiler
ran as part of the experiment. Pool raw timings as above: 6,000 per projection per build and 144 per disk row;
595,584 timings across all 34 rows and both builds. Allocation columns average separate count passes.

| Case | p50 (µs) | p50 reduction | p99 (µs) | Alloc calls | Requested bytes |
| --- | ---: | ---: | ---: | ---: | ---: |
| `entries.256` | 286.930 → 238.437 | +16.9% | 385.458 → 364.250 | 1,540 → 1,016 | 340,270 → 263,479 |
| `triage.groups256` | 199.379 → 143.318 | +28.1% | 356.945 → 236.902 | 2,676 → 1,376 | 173,802 → 130,112 |
| `triage.retries256` | 368.266 → 290.675 | +21.1% | 647.091 → 457.286 | 3,352 → 2,041 | 344,452 → 279,790 |
| `inbox.list512` | 77.891 → 43.338 | +44.4% | 145.267 → 79.009 | 931 → 312 | 80,728 → 49,216 |
| `inbox.search512` | 165.628 → 104.922 | +36.7% | 291.744 → 173.473 | 2,749 → 294 | 71,776 → 34,168 |
| `sidebar_chats.512` | 121.329 → 68.451 | +43.6% | 214.901 → 116.419 | 265 → 77 | 77,894 → 73,624 |
| `chat_search.markdown` | 679.840 → 433.463 | +36.2% | 1,107.398 → 720.840 | 1,197 → 643 | 80,142 → 45,728 |
| `chat_search.context` | 855.201 → 534.850 | +37.5% | 1,357.784 → 880.825 | 488 → 385 | 30,774 → 27,582 |
| `storage.backlog32` | 50,782.683 → 1,513.429 | +97.0% | 72,677.650 → 2,663.988 | 448 → 50 | 27,200 → 4,260 |

Entries avoids redundant rankings when the policies cannot diverge. Triage reuses dense component indices and
builds title keys directly. Inbox shares one field buffer and sorts tied positions, not the entire list. Sidebar
pins borrow trimmed IDs and the final sort includes the unique ID. Chat search appends directly to the index and
skips impossible matches on the current text without reordering the context, provenance or Markdown passes.

**Limits.** All nine medians fell in every pair, and all nine pooled p99s fell. No allocation column rose across
34 cases. Five earlier controls rose at p50: `patch.publish` (0.6%), `runtime.drain` (0.7%), `sort.corpus67` (3.0%),
`needs_you.128+32` (1.1%) and `transport.123524B` (1.3%). Sort corpus and Needs You were slower in all six pairs.
Control p99 rose for cache decode, patch encoding, FFI sort, Needs You and answer. The measurements do not isolate
the cause of these changes. They do not establish a speedup on all paths or on devices.

The live concurrent test also passed 20/20 with three competing writers. Its process median fell from 138.04 to
43.37 ms. Three separate traces per version showed 61–73 versus 15–21 total syncs, including initialization and
chat writes. With `strace` delaying each real `fsync` by 400 ms from call 14, A's original test hit the 10 s wait;
B passed 5/5. This shows how repeated syncs can cause the timeout, not how long the hosted runner's disk took.
A single stalled filesystem call can still exhaust the deadline.

## Host-only boundary diagnostics

On an x86_64 Linux host, `cd android && ./gradlew :core:rustcore:boundaryCostTest` builds a separate optimized
`test-support` FFI library and runs the segmented Runtime/JNI/codec measurements. Ordinary `:core:rustcore:test`
excludes these measurement classes and keeps its debug host-JNI replay. The dedicated task writes raw nanoseconds and
metadata to `core/rustcore/build/reports/boundary-cost/boundary-cost.json` and
`core/rustcore/build/reports/codec-comparison/codec-comparison.json` (paths relative to `android/`). A missing native
library or measurement nonce fails the task rather than silently skipping evidence.

Each run uses 100 warm-ups and 1,000 retained samples per segment, with the same bounded item/action and a real
nonempty patch per frame. The frame is exactly JNI drain + Kotlin decode + list apply on the same patch bytes;
OpenChat and flush are excluded. `PERSONA_MEASUREMENT_DIAGNOSTICS=0` disables runtime diagnostics entirely; do not
interpret the absent native counters in that mode as zero cost. With diagnostics enabled, the `/proc` reads and lock
observation can dominate the measured spans. The registry lease, queue send, patch preparation/encode and Kotlin
decode are reported separately and overlap. The existing `nativePatchClone` slot measures patch selection; the
lookup no longer clones the operations.

For #51759, one Linux/JDK 21 host run per build with `PERSONA_MEASUREMENT_DIAGNOSTICS=0` used identical input
hashes and a nonempty 146-byte patch (release `test-support`, 100 warm-ups / 1,000 samples). JNI dispatch p50/p99
was 4.502/15.947 → 4.194/12.846 µs. JNI drain was 5.345/13.036 → 4.569/13.044 µs, Kotlin decode was
2.437/12.674 → 2.281/10.817 µs and the full drain + decode + apply frame was 9.232/33.070 → 8.103/30.005 µs.
The 4,096-row repeated-tail merge was 856.739/1,451.339 → 565.963/867.467 µs. Kotlin and dispatch were not changed;
these observations include scheduler and JVM variance. The test does not count JVM allocation bytes.

The codec comparison is an allocation microbenchmark with strict UTF-8 and matching validation on its fixed input,
not a general codec-equivalence or frame-performance proof. Host and emulator values are diagnostic references only:
they do not replace the original Android benchmark, the 50 µs / 1 ms budgets, or physical-device evidence.

## Rules

- **A wire type change ships with its regenerated codecs.** Never edit generated files by hand.
- **Fixtures come first.** A rule changes in `spec/fixtures/<domain>`, then here; expectations are never generated from
  this code.
- **Text is out of scope.** No user-facing text: the core returns codes and enums, and each client words them from its
  own localization resources.
- **The main thread stays cheap.** Calls a client makes on its main thread (`dispatch`, `drain`) never do work that grows
  with a chat; that work belongs to the worker.

## Transport decoding

`persona_core::transport` turns the bytes the host received into the values `continuity` takes (the plan's decision 2:
JSON is decoded once, in Rust). `Action::WirePayload` carries the bytes (below); no production client sends them yet.

| Function | Payload | iOS type it follows |
| --- | --- | --- |
| `decode_latest` | the latest page or an older page of `GET …/items` | `APIClient.ItemsResponse` |
| `decode_newer` | a catch-up page (`after_seq`) | `APIClient.NewerResponse` |
| `decode_range` | a page of an opened fold | `Range` in `APIClient.foldedWork` |
| `decode_frame` | a WebSocket frame: `Frame::Items`, or `Frame::Other` for any other type | `ServerEvent.decode` and its `Envelope` |

- Each item's JSON is kept byte for byte; only the keys the core's rules use are read.
- A refusal is a `DecodeError`: a reason code (`invalid_utf8`, `truncated_json`, `malformed_json`, `not_object`,
  `missing_key`, `wrong_type`, `bad_item`) and a detail made of positions and protocol key names. It never repeats
  payload content. One refused item refuses its page, named by the index of the first one.
- A key that appears more than once keeps its first value, as Foundation's keyed container does.
- `cargo test` replays the 17 wire cases these decoders own (`spec/fixtures/wire`: `items.json`, `item_events.json`
  and the `items` events of `compatibility.json`), all of them accepted payloads, and rebuilds every payload step of
  the continuity corpus from bytes, comparing the step and the state with the hand-built batch. Of the 79 expected
  fields of those cases, 52 are values the decoder produced; 25 are item fields the core does not read, compared with
  the item's kept JSON, and 2 are the frame's type. The same 17 cases are replayed through the real JNI binding as
  `Action.WirePayload` by Android's `TransportBindingFixtureTest` (`./gradlew :core:rustcore:test`, a host library),
  which feeds each case's `input` exactly as the file holds it and compares every published item with its raw source
  text; that is host evidence only, not a device or iOS run.
- The refusal rules are tested by the crate's unit tests: every key a decoder reads, with every kind of wrong value.

### Source-derived WebSocket Envelope projection (#8955)

`persona_core::wire_envelope` is a pure diagnostic projection of the narrow current-iOS slice in
`spec/fixtures/wire-envelope`: the shared scalar and raw-JSON envelope keys, `mesh` / `fleet` tolerance, unknown
types, and routing requirements for `hello`, `inbox`, `items`, `fleet`, `screen` and `sessions_list`. It returns
accepted, ignored or dropped with the documented projected fields; known event types outside that set return
`out_of_scope`, never an assumed acceptance. It does not route an event, publish a patch or replace `decode_frame`.
The existing continuity transport behavior and its known differences are unchanged.

All 64 complete expected objects were hand-derived from the Swift sources cited per case, including duplicate keys
whose input reaches the decoder as raw source text. `cargo test` and `WireEnvelopeBindingFixtureTest` replay exactly
the same file and expectations; the latter calls the real host Kotlin/JNI `projectWireEnvelope` function, and checks
malformed input and a wrong expectation. Integer spellings, encodings, unprojected nested models, raw `JSONValue`
extreme floating-point behavior and full Item / Fleet models remain explicitly limited in the domain README.
Neither replay executed Swift, iOS, a simulator, a production adapter or a physical device.

It does not match iOS everywhere. The module's documentation has the full list; in short:

- **Shared scalar / raw-JSON Envelope keys are checked before routing (#8995).** iOS decodes its shared `Envelope`
  before choosing an event. `decode_frame` now rejects a wrong-typed known scalar, list shape or raw `JSONValue`
  number even when another event owns the key (`rows`, `features`, `state`, `backlog`, `args`, …). An unknown event
  type remains `Frame::Other`; it is not treated as a continuity event. The #8955 source-derived fixture replays this
  production gate, and the real host Kotlin/JNI, ArkTS and independently compiled C ABI paths check its selected
  refusals. The C path does not replay the full wire corpus.
  The production Item JSON and exact `bad_item` locations are unchanged; `dispatch` still only queues bytes.
- **Nested structs the core does not read.** iOS refuses a payload when an item's `image`, `task`, `compact`,
  `injected` or `model_refusal`, or a fold's `images` or `tasks`, fails to decode. The core accepts it.
- **Number spellings the hub never writes.** The core takes integer literals only and refuses `8.0` or `8e0`, which
  Foundation reads as 8. Reading an integer through a double exactly needs `serde_json`'s `float_roundtrip`
  reader, which added 33,328 B to the stripped x86_64 host library (741,032 B to 774,360 B) when measured.
- **Encoding and kinds.** The core takes only UTF-8 without a byte order mark, and keeps an unknown item `kind` as
  the hub wrote it.

The same decoders are reached by `Action::WirePayload { chat, payload }` (`persona-core-runtime`'s `wire`): a
`Payload` is one response body or WebSocket frame as received, and its variant says which request it answers
(`Latest`, `Newer`, `Reloaded`, `Older`, `Range`, `Frame`). Decoding happens on the worker, never in `dispatch`; a
`Frame` of another type is ignored and one iOS would drop is dropped without an error. A refused page is an
`Effect::Rejected` whose reason is a code and protocol key names, never payload content.
`crates/persona-core-runtime/tests/transport_through_runtime.rs` replays the 17 wire cases through it with the JSON
exactly as the files hold it: 32 items checked byte for byte, every case except the opened-fold range page also
compared with the equivalent hand-built `ChatEvent`, plus separate tests that drive a range page into an opened fold
and an older page into history, and refusal, other-frame and dispatch-cost tests. The same corpus is replayed through the real JNI
binding (`TransportBindingFixtureTest` in `:core:rustcore`) and through ArkTS and the transport decoder on the host
(`harmony/tests/core-host/transport.test.mjs`); both are host evidence, not device runs.

  - A no-op batch without a span merges rather than clearing existing items; pending patches commit their complete
    state and ops together on drain (#8970, with a new 39th case / 95th step in the shared corpus).
  - The patch also carries `verified` (the chat's items are known complete, the rule Android used to derive per
client), and `acked` (a host's acknowledgement watermark, so an applied no-op is visible). `Action::HubChanged`
settles as if a gap were found, iOS's `settle(.fill)`. Folds are keyed by id and independent: different folds open
and complete in either order, with `fold_id` on the range request, event and payload; a caller that sends no id keeps
the older single-opening behaviour. `RangeFailed { fold_id: None }` cancels **every** opening, so a transport failure
for one of several keyed folds must report its id or the other folds are cancelled too.

Nothing here was executed on iOS. The rules were read from the Swift sources and from swift-foundation's
`JSONDecoder`; the wire cases' expectations are derived from the iOS sources as well (`derived: true`) and are checked
by the hub's golden test and the Android replay, and no iOS test reads those cases yet.
