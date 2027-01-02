// The core's C entry points (docs/plans/plan-rust-core.md, "The boundary: a few entry points and bytes").
// Every message is a bincode-encoded wire type; the generated codecs read and write them.
#ifndef PERSONA_CORE_H
#define PERSONA_CORE_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef struct PersonaCore PersonaCore;

// The client's callbacks. `changed` and `run` are called on the core's worker thread; `release` once, when the core
// is freed. `context` is passed back unchanged and must be safe to use from that thread. Its ownership transfers to
// the core on every persona_core_new call, success or failure; release drops it exactly once. Callback pointers are
// borrowed only for the call and must be copied before returning. Callbacks must not synchronously flush or free the
// same core: the worker cannot join or wait for itself. A handle has one owner and one free. Calls may run concurrently
// with that free: each either leases the live runtime or fails closed. Free removes new leases, requests worker
// shutdown and joins it outside the registry lock. An ordinary call never joins the worker on its final lease; it may
// finish after close starts. Close is an orderly shutdown and cannot be called synchronously from its own callback.
// Handles are never dereferenced by the implementation and are not reused during this process.
typedef struct PersonaCoreHost {
    void *context;
    void (*changed)(void *context, uint64_t version);
    void (*run)(void *context, const uint8_t *effect, size_t length);
    void (*release)(void *context);
} PersonaCoreHost;

// The legacy four-field host layout stays stable. Optional targeted wake is registered separately.
typedef void (*PersonaCoreChatCallback)(void *context, const uint8_t *chat, size_t length, uint64_t version);

// Bytes the core allocated; give them back with persona_core_bytes_free.
typedef struct PersonaCoreBytes {
    uint8_t *data;
    size_t length;
    size_t capacity;
} PersonaCoreBytes;

// Starts a core from an encoded Config (empty) or CoreConfig (initial scope directories). NULL on decode failure.
PersonaCore *persona_core_new(PersonaCoreHost host, const uint8_t *config, size_t length);
// Optionally register a chat-targeted wake. Until registered, `changed` remains the version-only callback.
// The callback runs on the worker and must return promptly; it is removed when the core is closed.
bool persona_core_set_changed_chat(PersonaCore *core, PersonaCoreChatCallback callback);
// Queues an encoded Action. Safe on the main thread: it only copies the bytes.
bool persona_core_dispatch(PersonaCore *core, const uint8_t *action, size_t length);
// The chat's encoded ChatPatch since the last drain. `chat` is UTF-8.
PersonaCoreBytes persona_core_drain(PersonaCore *core, const uint8_t *chat, size_t length);
// Takes this scope's encoded LaunchPatch after RestoreLaunch. Version zero means no pending result.
PersonaCoreBytes persona_core_drain_launch(PersonaCore *core, const uint8_t *scope, size_t length);
// One hub group per live core. On a serial background executor (never a callback or UI thread),
// submit a bincode SyncCommand and wait for its SyncReply. Start once, then Step with nondecreasing host
// milliseconds. Only Start and inspected steps include state. No callbacks, timers or IO. Free the returned
// buffer even on failure (empty for invalid input, lifecycle, or a closed core). Freeing the core ends the driver.
PersonaCoreBytes persona_core_sync(PersonaCore *core, const uint8_t *command, size_t length);
void persona_core_bytes_free(PersonaCoreBytes bytes);
// Waits until queued actions are applied. For tests; never on a main thread. Zero checks once without waiting.
bool persona_core_flush(PersonaCore *core, uint32_t timeout_ms);
// Removes new runtime leases, stops and joins the worker outside the registry lock, then releases the host.
// Ordinary dispatch/drain calls never perform this worker join on their final lease.
void persona_core_free(PersonaCore *core);

// Projects the Agents list from a UTF-8 JSON input (sort::Input). Returns a UTF-8 JSON projection (sort::Projection).
// Pure function: no core handle, no dispatch, no drain. Free the result with persona_core_bytes_free.
PersonaCoreBytes persona_core_project_sort(const uint8_t *input, size_t length);

// Classifies one WebSocket frame through the production transport decoder (#8995). Returns a JSON classification;
// a refusal carries only a reason code and protocol key names. Pure function, no core handle or payload projection.
PersonaCoreBytes persona_core_transport_frame(const uint8_t *input, size_t length);

// The pure projections below share the sort contract: UTF-8 JSON in (except look_colors and file_types), JSON out, no
// core handle, and an empty buffer on any decode, projection or encode failure. The caller frees every returned
// buffer with persona_core_bytes_free, including an empty one.

// Projects one complete Agents snapshot (needs_you::Input) into ordered rows, badge_rows, badge and header.
// bot_homes is the counted Home Chat subset and is omitted when zero.
PersonaCoreBytes persona_core_project_needs_you(const uint8_t *input, size_t length);
// Projects an Assistant snapshot with caller-supplied now (entries::Input) into the shared rows, platform
// differences, activity and complete tray. Not exported by Android Release libraries.
PersonaCoreBytes persona_core_project_entries(const uint8_t *input, size_t length);
// Projects one {operation, input} request: triage (section, rule, last), groups (rows and counts),
// or related (ordered keys). The first two require input.now. Not exported by Android Release.
PersonaCoreBytes persona_core_project_triage(const uint8_t *input, size_t length);
// Projects sidebar_chats::Input off the UI thread into {directions, pinned, groups, waiting, recent}.
// A successful empty sidebar has five empty arrays. Not exported by Android Release.
PersonaCoreBytes persona_core_project_sidebar_chats(const uint8_t *input, size_t length);
// Projects {items, display?} for one settled round into {folds, lock?, marked?} off the UI thread.
// Optional display "structured" can recover a scheduler failure mark, never authorize a fold.
// A failed call is not permission to fold. Not exported by Android Release.
PersonaCoreBytes persona_core_project_background_fold(const uint8_t *input, size_t length);
// Searches a session_search::Input off the UI thread. Returns an ordered JSON array of
// {machine_id, session_id, score}, including [] for no hits. Not exported by Android Release.
PersonaCoreBytes persona_core_project_session_search(const uint8_t *input, size_t length);
// One hub item in, {fields: [[group, text], ...], index: string | null} out. Run off the UI thread.
// An empty fields array is valid. Not exported by Android Release.
PersonaCoreBytes persona_core_project_chat_search(const uint8_t *input, size_t length);
// Project one unfolded {items} run off the UI thread. Success returns {changes: [...]} or
// {sources: [...]}, including [] for no matches. Neither is exported by Android Release.
PersonaCoreBytes persona_core_project_fold_changes(const uint8_t *input, size_t length);
PersonaCoreBytes persona_core_project_fold_sources(const uint8_t *input, size_t length);
// Projects {operation, input} for one Inbox snapshot or bar trace off the UI thread. inbox_list also takes
// section_titles (caller-supplied headings keyed by section). Not exported by Android Release.
PersonaCoreBytes persona_core_project_inbox(const uint8_t *input, size_t length);
// One deep_links::Input: build {page}, links {base,page} or parse {url,hubs,desktop?} with an operation tag.
// Rejected URLs return {page:null,reason,...}, not an empty buffer. Not exported by Android Release.
PersonaCoreBytes persona_core_project_deep_links(const uint8_t *input, size_t length);
// Replays {sessions, interactions, paged?} off the UI thread. Returns {fold, rows, cards}; a page has
// no new fold entries. Not exported by Android Release libraries.
PersonaCoreBytes persona_core_project_side_fold(const uint8_t *input, size_t length);
// Projects a card_actions::Input off the UI thread. No card returns {}, not an empty buffer.
// Does not execute any action. Not exported by Android Release.
PersonaCoreBytes persona_core_project_card_actions(const uint8_t *input, size_t length);
// Offline {url} -> JSON string (public, private, metadata or invalid), never permission to open.
// These two replays run off the UI thread and are not exported by Android Release.
PersonaCoreBytes persona_core_project_link_routing(const uint8_t *input, size_t length);
// {tool_name?, command?} -> {key, values?: {what}}. An empty key is a successful result.
PersonaCoreBytes persona_core_project_permission_title(const uint8_t *input, size_t length);
// Off-thread replays only; no Android Release exports. {text} for eligible, unmarked user text
// (<= 64 KiB UTF-8) returns the legacy notice or JSON null. An empty buffer means failure.
PersonaCoreBytes persona_core_project_injected(const uint8_t *input, size_t length);
// {state, now, event} -> {state, pill, card, toast}. Unix milliseconds, explicit null for no event.
PersonaCoreBytes persona_core_project_star_prompt(const uint8_t *input, size_t length);

// Display only, never model selection. JSON operation: display {id} -> {name,context},
// same {picked,answered} -> boolean, compact {input} -> string (including ""). No Android Release export.
PersonaCoreBytes persona_core_project_model_names(const uint8_t *input, size_t length);
// JSON {name} -> {kind,color}. A null color inherits its surroundings. No Android Release export.
PersonaCoreBytes persona_core_project_file_kinds(const uint8_t *input, size_t length);
// Replay one {given:{kept},when} transition -> {kept,totals}. No Android Release export.
PersonaCoreBytes persona_core_project_counts_views(const uint8_t *input, size_t length);
// {tokens: int64, rounding?: "decimal" | "binary64"} -> {text}. No Android Release export.
PersonaCoreBytes persona_core_project_token_count(const uint8_t *input, size_t length);
// Off-thread tool display replay: {check, input, tool?, skipping?}. JSON null, "" and [] are successes;
// only a malformed request or failure returns an empty buffer. Not exported by Android Release.
PersonaCoreBytes persona_core_project_tool_names(const uint8_t *input, size_t length);
// Off-thread {text, full_size?} -> {lang: string | null, offer: {"zh-Hans": bool, en: bool, ja: bool}}.
// Both this and look_colors are host/debug replays, excluded from Android Release.
PersonaCoreBytes persona_core_project_reply_language(const uint8_t *input, size_t length);
// Raw straight sRGB RGBA8 (not PNG or JSON) -> JSON string "#RRGGBB". Borrowed for this call only.
// Rejects null, zero bytes, partial pixels and more than 1024 * 1024 pixels before reading. Run off-thread.
PersonaCoreBytes persona_core_project_look_colors(const uint8_t *rgba, size_t length);
// Off-thread replays only, absent from Android Release. Free every returned buffer, even on failure.
// {catalog,record} -> {shown,more,visible_keys,sections}, or {pages} -> normalized preferences.
PersonaCoreBytes persona_core_project_navigation(const uint8_t *input, size_t length);
// {now,accounts} -> {visible,rows} with original window indices, or {now,account} -> stale boolean.
PersonaCoreBytes persona_core_project_usage_windows(const uint8_t *input, size_t length);
// {kind,label?,display_name?} or {kinds}, with optional reader. JSON null is an unattributed usage row.
PersonaCoreBytes persona_core_project_agent_names(const uint8_t *input, size_t length);
// Off-thread host replays only. None of these three symbols ships in Android Release.
// {operation: "budget" | "url" | "write" | "read", ...} -> limit, URL, message or {blocks, groups, rest}.
PersonaCoreBytes persona_core_project_forward(const uint8_t *input, size_t length);
// {at, now, calendar} -> relative form or local date. The caller supplies both RFC 3339 instants and the calendar.
PersonaCoreBytes persona_core_project_time_rule(const uint8_t *input, size_t length);
// {encoding: "go" | "sdk", json: string} -> bounded JSON bytes, not a quoted string. No changes to source bytes.
PersonaCoreBytes persona_core_project_input_clip(const uint8_t *input, size_t length);
// Off-thread {operation: "eligibility" | "rewind_points" | "branch_view", input} -> edit decision,
// rewind point or read-only branch projection. Never executes a rewind. No Android Release export.
PersonaCoreBytes persona_core_project_rewind_edit(const uint8_t *input, size_t length);
// Off-thread host/debug replays, all excluded from Android Release.
// {nodes, edges?, folded?, layout?, direction?, options?} -> {at, size, edges, order, depth, folds, frames} in slots.
PersonaCoreBytes persona_core_project_graph_layout(const uint8_t *input, size_t length);
// {hub} -> published progress, or {transcription?, minutes_state?, has_minutes} -> line and optional minute counts.
PersonaCoreBytes persona_core_project_minutes_wait(const uint8_t *input, size_t length);
// {prompt_cache, now, price?} -> {expired, extra_usd}. Missing prices yield JSON null for the amount, not failure.
PersonaCoreBytes persona_core_project_prompt_cache(const uint8_t *input, size_t length);
// {operation, input}, at most 512 KiB. Invalid requests return empty bytes; free every result.
// detail | errors | server: exact lookup decision, normalized row or hub reply.
PersonaCoreBytes persona_core_project_session_info(const uint8_t *input, size_t length);
// encode | links: compact payload and fragment or drafts and notes. May contain a pasted key; do not log.
PersonaCoreBytes persona_core_project_provider_import_link(const uint8_t *input, size_t length);
// presence | options: visibility by offered source or ordered, labelled options.
PersonaCoreBytes persona_core_project_inbox_sources(const uint8_t *input, size_t length);
// Off-thread host replays. The row and tray requests allow 512 KiB each; export allows 16 MiB.
// {row, seen_at} -> {state, awaits_reply, unseen_result, asks, bot}. For undecorated node rows only.
PersonaCoreBytes persona_core_project_bot_sessions(const uint8_t *input, size_t length);
// {main, lead, manager, sessions, interactions, mutes?} -> {main, lead} in authoritative request order.
PersonaCoreBytes persona_core_project_passed_up_cards(const uint8_t *input, size_t length);
// {items, words, meta, work, partial, time: "utc" | "formatted"} -> a JSON string of Markdown.
PersonaCoreBytes persona_core_project_chat_export(const uint8_t *input, size_t length);
// Off-thread only. No Android Release exports. Empty bytes on failure; free every buffer.
// {profile, entry, kind, locked} -> {actions}. A null available_now never grants permission.
PersonaCoreBytes persona_core_project_approval_policy(const uint8_t *input, size_t length);
// {frame_hex} -> message, or {encode: message} -> {frame_hex}. One frame, big endian.
// Link (1 MiB): supply body_hex with an unknown code to re-encode the skipped payload.
PersonaCoreBytes persona_core_project_screen_link(const uint8_t *input, size_t length);
// Video (4 MiB): unknown messages keep their body_hex in both directions.
PersonaCoreBytes persona_core_project_screen_video(const uint8_t *input, size_t length);
// Offline display projections (512 KiB per JSON request). Free every result with persona_core_bytes_free.
// {points, pixels, maxSize, bias, capKbps, maxFps, codec?} -> tiers in best-first order.
PersonaCoreBytes persona_core_project_screen_tier_ladder(const uint8_t *input, size_t length);
// {steps} (microseconds) -> a snapshot for every take, including null measurements.
PersonaCoreBytes persona_core_project_screen_tier_signals(const uint8_t *input, size_t length);
// {init, steps} (seconds) -> {start, changes}; one change or null per non-helper step.
PersonaCoreBytes persona_core_project_screen_tier_policy(const uint8_t *input, size_t length);
// Offline {operation, input} replays, at most 512 KiB each. Empty bytes indicate failure.
// outcome | settle: claimed reply or ordered notifications. JSON null for a plain relay without an op ID.
PersonaCoreBytes persona_core_project_todo_writes(const uint8_t *input, size_t length);
// write | read: leading message blocks. JSON null means no leading quote, not failure.
PersonaCoreBytes persona_core_project_comments(const uint8_t *input, size_t length);
// descriptor | read_base | gcj02 | from_gcj02 | is_shifted: offline replay only. Never fetch or log a source.
PersonaCoreBytes persona_core_project_map_tiles(const uint8_t *input, size_t length);
// Read-only off-thread replays (512 KiB, empty bytes on failure; absent from Android Release).
// {line: {start, end, text}, spans: [{start, end, text?}]} in seconds -> {echo}.
PersonaCoreBytes persona_core_project_meeting_echo(const uint8_t *input, size_t length);
// {extension_code} or {problem} -> {problem, kind}. An unknown problem has a JSON null kind.
PersonaCoreBytes persona_core_project_meeting_transcription_problems(const uint8_t *input, size_t length);
// Six readiness booleans -> {version, state, capabilities}. Does not probe the device or the hub.
PersonaCoreBytes persona_core_project_capability_matrix(const uint8_t *input, size_t length);
// Offline snapshots (512 KiB each), not exported on Android Release. Empty bytes on refusal.
// {operation, input} for number, pair, trim, align, stats or quality on supplied intervals.
PersonaCoreBytes persona_core_project_speakers_align(const uint8_t *input, size_t length);
// {now, records} -> rule-ranked groups with lightweight session summaries.
PersonaCoreBytes persona_core_project_agent_highlights(const uint8_t *input, size_t length);
// {owner, todo} -> {category, mutable_content, todo}. No delivery or authorization.
PersonaCoreBytes persona_core_project_todo_push(const uint8_t *input, size_t length);
// {operation: parse_href | client_wire | provider_wire, input}. An invalid href projects JSON null.
PersonaCoreBytes persona_core_project_people_lookup_bounds(const uint8_t *input, size_t length);
// One evidence object -> a JSON category string. The empty category keeps the round inline.
PersonaCoreBytes persona_core_project_main_chat_background(const uint8_t *input, size_t length);
// {preset, enabled?, before?, request_changes?} -> {changes} or {error}. Never applies a change.
PersonaCoreBytes persona_core_project_onboard_presets(const uint8_t *input, size_t length);
// {kind, url, allow_private} plus origin for blocked navigations -> node offer only, never permission to open a URL.
PersonaCoreBytes persona_core_project_preview_handoff(const uint8_t *input, size_t length);
// {conversation, plans, todos, now?} -> ordered cards keyed by plan ID, including empty lines.
PersonaCoreBytes persona_core_project_plan_continuation(const uint8_t *input, size_t length);
// {sessions, interactions, muted?} -> {card_ids} for one manager, in the supplied order.
PersonaCoreBytes persona_core_project_persona_cards(const uint8_t *input, size_t length);
// Offline replays only (512 KiB input; empty bytes on refusal; absent from Android Release).
// {operation: control, input: text} -> {valid}; sequence takes [{kind,payload}] -> {abort,eof_delivered,data}.
PersonaCoreBytes persona_core_project_port_halfclose(const uint8_t *input, size_t length);
// Missing to-do and list evidence, including caller-supplied elapsed time -> {state,gone}.
PersonaCoreBytes persona_core_project_handoff_todo_sync(const uint8_t *input, size_t length);
// {calls} -> {plan_snapshots}, at most 8 MiB. A null element means the call carried no revision.
PersonaCoreBytes persona_core_project_plan_snapshot(const uint8_t *input, size_t length);
// One {rows, projects?, reader?} or {managers: [{manager, rows, projects?, reader?}, ...]} -> TodoPlaces.
// The default hub reader rolls up immediate step alerts. apple_fallback uses only the carrier's own alert.
PersonaCoreBytes persona_core_project_todo_counts(const uint8_t *input, size_t length);
// {enabled?, preference} -> resolution. For operation resolve_all or drift, use preferences -> {items}.
PersonaCoreBytes persona_core_project_pref_scope(const uint8_t *input, size_t length);
// {ext} -> JSON boolean; takes a lower-case extension including its dot, not a filename.
PersonaCoreBytes persona_core_project_file_types_ext(const uint8_t *input, size_t length);
// Borrow raw probe bytes (0..65536), not JSON -> JSON string "text/typescript", "video/mp2t" or "".
// A non-null, zero-length probe is text. Null or oversized inputs return the empty failure buffer.
PersonaCoreBytes persona_core_project_file_types(const uint8_t *head, size_t length);
// Off-thread JSON replays, not exported on Android Release. Empty buffer on malformed requests only.
// {operation: "groups" | "join" | "fallback" | "wait", ...}. The host resolves local dates and offsets.
// A wait result of JSON null means stop, not failure.
PersonaCoreBytes persona_core_project_due_groups(const uint8_t *input, size_t length);
// {stats: {config, now, events}} or {policy: {config, notice, stats, restored?}}. No storage or delivery.
PersonaCoreBytes persona_core_project_attention_decay(const uint8_t *input, size_t length);
// {operation: "decode", hex} -> fields and canonical hex; "encode" takes fields and returns a hex string.
// A record refusal returns {error: check}, distinct from an empty buffer.
PersonaCoreBytes persona_core_project_screen_input(const uint8_t *input, size_t length);
// Off-thread host replays, not Android Release exports. Input and output are UTF-8 JSON.
// {items, pending_tool_use_ids?, starred_item_ids?, receipt_reader?} or {inputs, stars} -> {inputs}.
// Optional origin_format: display (default) or wire. Only the cold overlay accepts raw saved stars.
PersonaCoreBytes persona_core_project_timeline_highlights(const uint8_t *input, size_t length);
// {now, todo, sessions?, steps?} -> waiting reason or the four bytes null. An empty buffer is an error.
PersonaCoreBytes persona_core_project_todo_wait(const uint8_t *input, size_t length);
// {enabled, operations} -> ordered replies with cumulative writes. Restart restores bytes and has no reply.
PersonaCoreBytes persona_core_project_onboarding(const uint8_t *input, size_t length);
// Applies one question-answer operation (answer::Input) and returns the complete Transition JSON. An operation that
// cannot produce a transition (invalid page, out-of-range option) returns an empty buffer.
PersonaCoreBytes persona_core_project_answer(const uint8_t *input, size_t length);
// Formats a question option's display text and recommendation flag. The input is a bare JSON string (the option
// label), not an object; the output is the Display JSON.
PersonaCoreBytes persona_core_display_answer(const uint8_t *input, size_t length);
// Splits streamed text into finished blocks and an unfinished tail (stream_chunks::Input). Returns the complete
// {done, tail} JSON.
PersonaCoreBytes persona_core_project_stream_chunks(const uint8_t *input, size_t length);
// Repairs a streaming fence, table or final-block marker (stream_repair::Input). Returns the complete
// {repaired, end} JSON.
PersonaCoreBytes persona_core_project_stream_repair(const uint8_t *input, size_t length);
// Removes the drawn info string of a still-open picture fence (stream_repair::PlainFenceInput). Returns {text} JSON.
PersonaCoreBytes persona_core_project_plain_open_fence(const uint8_t *input, size_t length);
// Projects static transcript rows into turns (turns::Input). Returns a JSON array of complete turn objects. The
// caller applies the checked-in current-iOS overlay (spec/fixtures/lines/ios/differences.json) to the fixture's
// expected turns before comparing; the core never applies it.
PersonaCoreBytes persona_core_project_turns(const uint8_t *input, size_t length);
// Projects the first represented work segment's viewed-image line (viewed_images::Input). Returns the complete
// {id, image_ids, is_input, type} JSON, or an empty buffer when no image produces a viewed line.
PersonaCoreBytes persona_core_project_viewed_images(const uint8_t *input, size_t length);
// Applies one recent-conversation or recent-setup operation (recents::Input). The shown operation supplies its
// persistence predicate as an explicit existing string list. Returns the complete fixture-shaped JSON, or an empty
// buffer for malformed input or an unknown operation. No storage, clock or production adapter is involved.
PersonaCoreBytes persona_core_project_recents(const uint8_t *input, size_t length);
// Projects background-task calls, descriptions and notice status sequences (task_index::Input). Returns the complete
// Index JSON.
PersonaCoreBytes persona_core_project_task_index(const uint8_t *input, size_t length);
// Host replays only; run off the UI thread. Neither is exported by Android Release.
// operation: row (computer, roster), order (rows, pins), or chats (machineId, node, mayCreate).
PersonaCoreBytes persona_core_project_agent_bots(const uint8_t *input, size_t length);
// One {sessions, interactions, mutes, cap?} snapshot -> {needs_you, more, items}. No push is sent.
PersonaCoreBytes persona_core_project_attention(const uint8_t *input, size_t length);

#ifdef __cplusplus
}
#endif

#endif
