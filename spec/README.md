# 共享行为规格

这里保存 Android 纯 Kotlin 核心和以后 iOS 核心共用的行为规格与夹具，依据是 [重设计总纲 D1、D4](../docs/archive/redesign/README.md)。Android 用 JUnit 读取；以后 iOS 跟进时，XCTest 读取同一批 JSON。

**行为以当前 iOS 实现及其单测为准。** 文档与实现有差异时，保留现有行为，在领域 README 中说明差异及其来源。更新行为应先更新规格和夹具，再调整各端实现。

## 目录

```text
spec/
  README.md
  fixtures/
    continuity/       对话同步、补洞、缓存和折叠工作
    lines/            对话行
    sort/             排序和分组
    answer/           回复与交互
    question-review/  multi-question review step (Swift answer oracle and native host replays)
    task-repositories/ repository link ownership, typed refs and preparation digests (Go, Web and native hosts)
    terminal/         终端
    wire/             协议解码
    wire-envelope/    WebSocket 共享 Envelope 的宽容解码，iOS 源码推导并由 Rust / Kotlin host JNI 回放
    injected/         legacy notification recognition, with the current restart wording under split/
    plan-continuation/ a to-do several plans ran: the cards each plan's line keeps, checked by the web, iOS and Android
    comments/         comment blocks a message leads with (web and iOS)
    sync/             chat sync scenarios: hub state, frames with faults, what each device shows
    sync-driver/      one hub group's reconnect, event cursor and lifecycle decisions
    cache-window/     the two-question chat tail and its referenced subagent launches
    fold-changes/     the files a run of work changed, counted by the hub and the web alike
    fold-sources/     the web pages a run of work used, read by the hub and the web alike
    reply-language/   the language of a reply the hub sends (text_lang) and whether each app offers Translate under it
    dashboards/       Dashboards watch pages (#13020): how the manager draws a watch, when its alert rule trips and pushes
    graph-layout/     an extension graph's layout, reading order and folds, checked by the web, iOS, Android and the hub
    input-clip/       the whole-input bound after the hub and runtime SDK's two string passes
    attention/        Persona Link's "Needs you" summary against the web badge
    attention-decay/  the rolling outcome statistics for fixed notification categories
    attention-decay-policy/ when the statistics produce advice or a delivery decision
    due-groups/       due buckets, order, counts, local dates and the next boundary
    link-routing/     cross-machine link routing: wire config samples and shared URL host classification
    permission-title/ permission card localization keys and first-line fallback values
    counts/           every place a count is drawn, the count it draws, and how the clients' replays agree
    entries/          the Assistant's Needs you, In progress and Finished rows, platform differences and tray counts
    inbox/            Inbox item state, ordering, filtered sections, segment choices, landing and search
    needs-you/        the Agents tab's Needs you: one row per waiting session, what its header, filter and badge count
    side-fold/        Agent side sessions, folded states and card destinations
    triage/           the To-do status table, related keys, grouped rows and counts shared by the hub and clients
    todo-view/        a to-do's view (phase, section, reason, line, asks) the manager works out, schema/wire/todo-view
    todo-counts/      the To-dos list's counts and places, schema/wire/todo-view
    pref-scope/       immutable account and device snapshots, selected values and drift
    todo-rounds/      a to-do's conversation in rounds, its results and what changed since the owner looked, schema/wire/todo-view
    todo-asks/        an answer to a to-do's own ask: what it takes, refuses and changes, schema/wire/todo-view
    todo-writes/      a to-do's message or answer that failed: what it typed, and what the hub's receipt makes of it
    todo-detail/      a to-do's page: which elements it draws, in order, and its one primary action
    todo-layout/      the To-dos window rule: a window and what is wanted → its regions and their widths
    todo-push/        a decision's push: what the manager sends → its category, mutable-content and todo, schema/wire/todo-view
    provider-import-link/ provider import links: what the web builds and what the hub reads
    deep-links/       links to Persona's pages: the hub's paths and what each client opens for a link
    card-actions/     the hub's pending card classes and ordered secondary actions
    agent-bots/       bot rows, ordering and chat lists in Agents
    bot-sessions/     an Orca bot's session row (`bot` on Session, `state`, `awaits_reply`, `unseen_result`, `asks`) vs the same row without `bot`
    agent-names/      what every client calls each coding agent (names.json)
    model-names/      a model id as people read it, its context window, and whether a reply's model is the one picked (names.json)
    permission-modes/ what every client calls each permission mode, in en, zh-Hans and ja (names.json)
    star-prompt/      when the GitHub star prompts show (empty Agents pill, milestone card, onboarding toast)
    stream-chunks/     the completed-block split of a streaming reply, checked against iOS by the pure Rust core
    meeting-echo/     Persona's echo in a meeting: a line is one only when its time and its words match, checked by the hub and iOS
    meeting-transcription-problems/ why the hub isn't transcribing a meeting: the extension's code, the phone's problem and what it says, checked by the hub and iOS
    minutes-overview/ the minutes' summary card: bold places, cleaning, the fallback and its Markdown, checked by the hub, the mock, iOS and web
    minutes-debates/  real disagreements in minutes: cleaning, unknown status, empty fallback and Markdown in both layouts across en/zh-Hans/ja, checked by the hub, the mock, iOS and web
    minutes-wait/     what the minutes line says while the minutes wait for the final pass, with its progress, checked by the hub, iOS and web
    speakers-align/   speaker timeline numbering, overlap pairing, trimming, two-layer alignment, eligibility, stats and quality checks, checked by the hub (web and mock later)
    speakers-names/   speaker display-name four-row table (including also) and roster edit rules (naming, auto-merge, undo, no chains, clear), checked by the hub (web and mock later)
    tool-names/       tool names, subjects, command lines and structured arguments; Android and native host replays
    sidebar-chats/    ordered directions, pins, chat groups, Waiting and Recent in the Persona sidebar
    background-fold/  which settled background rounds stay visible, why, and which item is marked
    session-search/   ranked runtime session hits from a query, a complete local snapshot and an explicit clock
    chat-search/      searchable fields and index text per hub item, checked by Go, Web, Android and the shared Rust core
    screen-link/      the live screen's session wire, checked by the node (Go) and the iPhone (PersonaScreenKit)
    screen-tiers/     display quality ladders, receiver measurements and decisions shared by Apple, Web and native hosts
    runtime-policy-rotation/ a changed policy starts a new session with full context on a rotating runtime (Go, OpenCode and native hosts)
    file-kinds/       the visual kind and optional named color of a filename, shared by Web, Apple and Rust
    file-types/       a .ts file's type from its bytes, TypeScript or an MPEG transport stream, checked by the node and the hub (Go)
    screen-udp/       the live screen's video over UDP: sealing, packets, Reed-Solomon blocks, checked by the node (Go) and the iPhone
    token-count/      how a count of model tokens reads (K / M / B / T) in every language, checked by the hub, the web and iOS
    screen-input/     the live screen's pixel scroll record, checked by the node (Go) and PersonaInputKit (helper and iPhone)
    review/           what the node's git.review answers (empty fields left out), written by the node and decoded by iOS
    look-colors/      automatic avatar seeds from straight RGBA, checked by Go, Web, Apple and native host replays
    markdown/         shared Markdown dialect fixtures (double-tilde-only strikethrough across web, Apple, Android, Go and Harmony)
    counterexamples/  minimized cross-client MBT counterexamples for shared UX invariants, replayed by Web and Go
    html-preview-reads/ which files beside an HTML page its preview reads with scripts and network on, checked by iOS and the web
    preview-rtc/      remote browser preview WebRTC signaling, reference fallback FSM model and rolling-upgrade cases, checked by the hub (Go)
    port-halfclose/   port-forwarding WebSocket half-close (`persona-port-halfclose.1`) strict control-frame grammar, 256-byte cap and violation sequences, checked by the hub (Go) and Android
    session-info/     exact /info read-only detail decoding and HTTP error classification across hub, web, Apple and Android
    people-lookup-bounds/ 128-code-point people_lookup URI parsing, legacy bare-ID fallback and hub wire-rewriting bounds across hub (Go), web and Android
    tokens/           设计 token 的校验夹具（如该领域提供）
  tokens/             设计 token 的来源文件，见 D7
```

各目录由对应车道维护，表中链接可能在相应车道合入后才存在。

| 领域 | 规则与用例索引 |
| --- | --- |
| continuity | [连续性 README](fixtures/continuity/README.md)：连续位置、丢批补洞、历史变化、分页三态、重连、fold 替换与展开. Also replayed by the shared Rust core (`native/app-core`, `cargo test`) and through its Android binding (`:core:rustcore`), #6871 |
| lines | 见各自 [README](fixtures/lines/README.md) |
| sort | See the domain [README](fixtures/sort/README.md). The reference implementation is `persona_core::sort` in `native/app-core`, checked by these iOS-derived fixtures. HarmonyOS production uses the core projection through `coreProjectSort` (#7579, #8966). |
| answer | 见各自 [README](fixtures/answer/README.md) |
| question-review | [README](fixtures/question-review/README.md): the review step before sending answers (#8483). The [native replays](../native/app-core/README.md#repository-selection-question-review-and-policy-rotation-53470) check all eight clicks separately from synchronous answer construction. |
| task-repositories | [Contract](fixtures/task-repositories/README.md) and [15 link validation cases](fixtures/task-repositories/link-validation.json). Rust, C11, host JNI and the ArkTS host also check aliases, layouts, typed refs and the exact snapshot payload and digest. |
| runtime-policy-rotation | [Nine cases](fixtures/runtime-policy-rotation/cases.json) for the node, OpenCode and native hosts. Compare joined text, not raw fields. |
| terminal | 见各自 [README](fixtures/terminal/README.md) |
| wire | 见各自 [README](fixtures/wire/README.md). The `items`, `items_after`, `items_range` cases and the `items` events are also replayed by the shared Rust core's `transport` decoders (`native/app-core`, `cargo test`), #7385 |
| wire-envelope | [README](fixtures/wire-envelope/README.md): a narrow, source-derived current-iOS WebSocket Envelope slice (#8955), replayed by Rust and real host Kotlin/JNI; no iOS execution or production transport change |
| injected | [Old-hub fallback](fixtures/injected/README.md): Rust, C11, host JNI and the ArkTS host replay [all 18 cases](fixtures/injected/cases.json) after removing the frozen restart row and appending [its replacement](fixtures/injected/split/lost_tasks.json), as Go, Web and Apple do. The Android reader retains the original line. |
| review | [README](fixtures/review/README.md): the node's real `git.review` answers, empty `header` and base `hash` left out, written by the node's test and decoded by iOS (#8733) |
| comments | [README](fixtures/comments/README.md): the `> Comment N` / `Code comment N` / `Element comment N` blocks a message leads with, written and read back by the web app and the iOS app (#151) |
| attention | [README](fixtures/attention/README.md): Persona Link's "Needs you" summary counts what the web app's badge counts, checked by Go and the web app. Rust, C11, host JNI and the ArkTS host compare all six ordered summaries. |
| attention-decay / attention-decay-policy | [Four recording cases](fixtures/attention-decay/cases.json) and [11 decision cases](fixtures/attention-decay-policy/cases.json). Go and the native hosts compare complete counts, rates, actions and skipped reads. No live setting or delivery changes. |
| due-groups | [Nine lists](fixtures/due-groups/cases.json) for both Go readers and the HarmonyOS calendar. Rust, C11, host JNI and the ArkTS host replay resolved days, boundary changes, visible joins and fallback order. |
| screen-input | [Pixel scroll records](fixtures/screen-input/README.md). The node, Swift and [native hosts](../native/app-core/README.md#due-dates-attention-and-pixel-scrolling-52866) check the nine valid and six refused records. Encoding clears reserved bytes. |
| link-routing | [50 URL classifications](fixtures/link-routing/url-classification.json) replayed by Go, Web and the [native core](../native/app-core/README.md#link-classification-and-permission-titles-52421) through Rust, C11, host JNI and the ArkTS host. The hub and Web still check the [wire samples](fixtures/link-routing/config.json). DNS and consent checks remain server-side. |
| permission-title | [Title rules](fixtures/permission-title/README.md): all [16 cases](fixtures/permission-title/cases.json) replay through Rust, C11, host JNI and the ArkTS host, including empty keys and fallback values. The [native manifest](../native/app-core/tests/link_routing_permission_title_manifest.json) pins only names and order for both domains. No permission or UI change. |
| counts | [README](fixtures/counts/README.md): the surface table, every place a count is drawn on each client, the count it draws and whether drawing the manager's view would show today's number, held to the code by `scripts/test/test_counts_surfaces.py`; and the agreement report, which compares what the iOS and Android needs-you replays count (`scripts/test/counts_agreement.py`, #11900) |
| sidebar-chats | [Sidebar sections](fixtures/sidebar-chats/README.md): directions, pinned chats, ordered tag groups, Waiting and Recent. Web, Apple and [the Rust projection](../native/app-core/README.md#sidebar-chats-52106) share all 39 cases, replayed through C11, host JNI and the ArkTS host. Client-specific folding is separate. |
| background-fold | [Settled background rounds](fixtures/background-fold/README.md): fold, lock and display mark for 20 shared cases. Go and Web are the reference readers. Rust, C11, host JNI and the ArkTS host replay the original inputs. |
| session-search | [README](fixtures/session-search/README.md): 32 ranked runtime session queries (#7624). Go, Web and [the native projection](../native/app-core/README.md#runtime-session-search-51974) compare the complete ordered hits, including the C11, host JNI and ArkTS host replays. The [native manifest](../native/app-core/tests/session_search_manifest.json) pins only case names and order. |
| chat-search | [README](fixtures/chat-search/README.md): 20 hub items with ordered `[group, text]` fields and a nullable plain-text index. Rust, the independent C11 client, host JNI and the registered ArkTS host hook compare both outputs to [the original cases](fixtures/chat-search/cases.json). The [native manifest](../native/app-core/tests/chat_search_manifest.json) pins only names and order. |
| chat-export | [README](fixtures/chat-export/README.md): a conversation exported as Markdown (#7375): who wrote each part, merged replies, work steps on and off, cut text and fences, written by the web app |
| inbox | [Inbox contracts](fixtures/inbox/README.md): the [native projection](../native/app-core/README.md#inbox-list-and-section-bar-52084), C11, host JNI and ArkTS host compare all 65 original `expected` objects across ten files. The [native manifest](../native/app-core/tests/inbox_manifest.json) pins names per file and supplies the list headings. This slice excludes localized follow-up text, showcase and handoff memory. |
| entries | [Assistant composer entries](fixtures/entries/README.md): 64 shared snapshots for Go, web, Apple, Android and `persona_core::entries`, including the review, plan scope, message, activity and folded-child boundaries (#51978). Rust, C11, host JNI and the ArkTS host compare all 64 complete projections plus 13 tray-only cases, including interruption order without a hold record (#51873). The manager still owns the published tray. |
| needs-you | [Agents rows](fixtures/needs-you/README.md): one row per waiting session, plus each sessionless card. The header, filter and badge count the same subset. The manager and `persona_core::needs_you` use the canonical expectations; the iOS and Android fallback tests retain their own `known_differences`. Rust, C11, host JNI and the ArkTS host replay all 18 cases, with `bot_homes` from [the counts samples](fixtures/counts/view_samples.json) (#51762). The nested [U8 event contract](fixtures/needs-you/u8/README.md) is separate. |
| passed-up-cards | [README](fixtures/passed-up-cards/README.md): which conversations' Needs you list a card its reviewer passed up to the user with `ask_escalate`, checked by the web app and Android |
| side-fold | [Side sessions](fixtures/side-fold/README.md): [the native projection](../native/app-core/README.md#side-session-folding-52194) replays 15 inventories and pages, including child counts, root states and card home/chat routes. Rust, C11, host JNI and the ArkTS host check the [same names in order](../native/app-core/tests/side_fold_manifest.json). |
| triage | [To-do status SOP](fixtures/triage/README.md): 75 decisions (including activity where specified), 14 grouped lists with counts and 3 ordered key sets. Go, Web and [the Rust projection](../native/app-core/README.md#to-do-triage-52131) use the same cases. Rust, C11, host JNI and the ArkTS host check the [ordered manifest](../native/app-core/tests/triage_manifest.json) without platform skips. Web presents `pr` as `parked`. This replay does not switch the production lists. |
| todo-view | [README](fixtures/todo-view/README.md): the view the manager works out for each to-do (phase, section, reason, line 2, times, marks, asks, steps) by the redesign's decision table, held to `schema/wire/todo-view.schema.json`, answered by the manager's projection (`server/internal/assistant/todo/projection`, `fixtures_test.go`) and read back by the generated Go, Kotlin and Swift types (#10226) |
| todo-counts | [README](fixtures/todo-counts/README.md): a To-dos list's counts (N, open, in progress, rows per section), its places (All, Today, Upcoming, projects) and the order within each section, with the same schema and readers (#10226); its counting rules are replayed by the iOS app's `TodoCountsFallback` (#10465). [Native host replays](../native/app-core/README.md#filed-counts-preference-scope-and-file-types-52668) compare all 11 counts and places answers, using the order only for section membership. |
| pref-scope | [Nine cases](fixtures/pref-scope/cases.json): Go, Rust, C11, host JNI and the ArkTS host check the selected value, source, reason and drift without writeback (#52668). |
| todo-asks | [README](fixtures/todo-asks/README.md): an answer to one of a to-do's own asks through `POST /api/v1/todos/{id}/asks/{ask}/answer` (what waits, the ask's id and the answer → the status, code, reply and what it changed), held to `schema/wire/todo-view.schema.json`, replayed by the manager against its route (`server/internal/assistant/todo_asks_routes_test.go`) and read back by the generated Go types (#10465) |
| todo-writes | [README](fixtures/todo-writes/README.md): how a to-do's message or answer that carries the owner's words ends (what happens to the words → the manager's status, code and `delivered` → the hub's final `todo_send_state` and receipt), replayed by the manager against its routes (`server/internal/assistant/todo_write_outcome_test.go`) and by the hub's relay (`server/internal/hub/todo_send_state_test.go`), the seam between two packages that never import each other (#10465) |
| todo-detail | [README](fixtures/todo-detail/README.md): a to-do's page (the paper) from what the item route answers and where it is shown: its elements in order, its one primary action and whom its composer addresses, with a guard that everyday pages name no engine, runtime, model, path, repository or session id; checked by `scripts/test/test_todo_fixtures.py`, read by no client yet: iOS will replay it from its paper (#10465), the web and Android from their stages |
| todo-layout | [README](fixtures/todo-layout/README.md): the To-dos window rule, a window, its text size and what the owner asked for → the sidebar, list, paper and conversation regions with their forms and widths, every window of the redesign's table included; checked by `scripts/test/test_todo_fixtures.py`, read by no client yet: each will replay it with its own pure function, iOS first (#10465) |
| todo-push | [README](fixtures/todo-push/README.md): a decision's push, the `todo` a manager sends → the push's category, whether it sets `mutable-content`, and its `todo` (an older manager's unchanged, the lock-screen rule, the options forwarded), answered by the hub (`TestDecisionPushFixtures`), held to the schema by `scripts/test/test_wire_schema.py` and read back by the generated Go, Swift and Kotlin types (#10465) |
| sync | [README](fixtures/sync/README.md): stories of one chat on one or more devices (sends, cards, reconnects, hub restarts, wakes, long chats) with faults, checked at every step by Go, the clients and the end-to-end runs (#1073) |
| sync-driver | [README](fixtures/sync-driver/README.md): single-group socket, retry, cursor and lifecycle decisions derived from iOS and replayed against the pure Rust driver (#9783) |
| cache-window | [README](fixtures/cache-window/README.md): iOS-derived chat tails, replayed by Rust, Kotlin/JNI and the ArkTS host |
| stream-chunks | [README](fixtures/stream-chunks/README.md): the pure Rust projection of iOS `StreamChunks.split`, with source-cited Apple cases (#8607) |
| tool-names | [README](fixtures/tool-names/README.md): eight checks for names, MCP labels and matching, subjects, shell commands and ordered argument rows. Android and the [Rust projection](../native/app-core/README.md#tool-call-presentation-52404), C11, host JNI and the ArkTS host replay the same 81 cases. The [native manifest](../native/app-core/tests/tool_names_manifest.json) pins names and order only. Swift is the reference; HarmonyOS's existing TypeScript reader covers three naming checks. |
| fold-changes | [Changed files](fixtures/fold-changes/README.md): 13 cases for successful edits, ordered paths, line counts and clipping (#5157). Go and Web share these with the [Rust projection](../native/app-core/README.md#transcript-fold-summaries-52259), C11, host JNI and the ArkTS host. |
| fold-sources | [Web sources](fixtures/fold-sources/README.md): 11 cases for opened pages, search results, clipping, titles and order (#9132). Go, Web, Rust, C11, host JNI and the ArkTS host read the same cases. The [native manifest](../native/app-core/tests/fold_summary_manifest.json) pins names and order for both summaries. |
| reply-language | [README](fixtures/reply-language/README.md): 22 replies, the node's `text_lang` and all three Translate offers (#21695). Web and Apple compare the supplied language. [Native replays](../native/app-core/README.md#reply-language-and-avatar-seed-52572) check both decisions through Rust, C11, host JNI and the ArkTS host. |
| input-clip | [README](fixtures/input-clip/README.md): the hub and runtime SDK's third tool-input pass, bounding encoded objects by dropping array tails and then object fields (#2907) |
| provider-import-link | [README](fixtures/provider-import-link/README.md): provider import links (cindy v1), the payload and fragment the web builds for a provider and what the hub reads from a link, checked by Go, the mock hub and the web app (#5420) |
| deep-links | [README](fixtures/deep-links/README.md): the [route table](../docs/protocol/deep-links.md) (#9926) shared by the hub, iOS, Android (#9932), Web and Desktop. [Rust](../native/app-core/README.md#deep-links-52246), C11, host JNI and the ArkTS host replay 28 canonical paths, 4 link pairs and 78 page or refusal results, including the 14 pinned Desktop routes. The [native manifest](../native/app-core/tests/deep_links_manifest.json) fixes only the names and order within each section. A separate [owner path suite](fixtures/deep-links/owner-paths.json) checks 12 Web-derived Settings URLs. |
| card-actions | [README](fixtures/card-actions/README.md): the Go hub's pending card classes and secondary actions. [Rust](../native/app-core/README.md#pending-card-actions-52322), C11, host JNI and the ArkTS host replay the same 33 inputs in [manifest order](../native/app-core/tests/card_actions_manifest.json) and four [direction and review regressions](fixtures/card-actions/leader-and-review.json). No client dispatch or UI change. |
| star-prompt | [Device prompt policy](fixtures/star-prompt/README.md): Android Kotlin and the [native core](../native/app-core/README.md#legacy-notices-and-device-prompts-52502) compare [13 complete steps](fixtures/star-prompt/cases.json), including pill, card and toast. Rust, C11, host JNI and the ArkTS host check the [ordered names](../native/app-core/tests/injected_star_prompt_manifest.json) for both this domain and injected. Web no longer shows these prompts. |
| meeting-echo | [README](fixtures/meeting-echo/README.md): which transcript lines of a meeting are Persona's own answer heard by the microphone (they overlap a stretch it spoke in and their words match what it said; a stretch saved without text keeps the time rule), checked by the hub and the iOS app (#5905) |
| meeting-transcription-problems | [README](fixtures/meeting-transcription-problems/README.md): why the hub isn't transcribing a meeting (#13446): the transcription contribution's error code, the `problem` code the manager passes on (refused, busy, unreachable, failed) and what the phone's fallback notice makes of it, checked by the hub and the iOS app |
| minutes-overview | [README](fixtures/minutes-overview/README.md): the minutes' summary card (#6563), which places of a text are bold (each `strong` entry's first occurrence after the one before), how a client cleans a malformed overview and when it falls back to the minutes as before, and the hub's Markdown of the same minutes, checked by the hub, the mock hub, the iPhone and the web |
| minutes-debates | [README](fixtures/minutes-debates/README.md): real disagreements in meeting minutes (#16728), client cleaning rules, unknown status and extra-key handling, empty/malformed fallback and hub Markdown in both layouts across en, zh-Hans and ja, checked by the hub, the mock hub, the iPhone and the web |
| minutes-wait | [README](fixtures/minutes-wait/README.md): what the minutes line says while a hub-mode meeting's minutes wait for the final pass (#13461): the hub's `transcription.final_done` and `end` and when it sends them, then which line a client shows (checking the whole recording, with minutes done of the total, or writing the minutes) and how it rounds them, checked by the hub, the iPhone and the web |
| speakers-align | [README](fixtures/speakers-align/README.md): speaker timeline rules (#17674), first-time numbering, overlap pairing, recording trimming, two-layer alignment, line eligibility (`spread` / holes / echo), original and merged stats, minor threshold and the four quality checks, checked by the hub (`server/internal/recordingspeakers/recordingspeakersadapt`) |
| speakers-names | [README](fixtures/speakers-names/README.md): speaker display-name four-row table (including `also`) and roster edit rules (#17674), name trimming and length limits, duplicate-name auto-merge and server `undo`, manual merge chain flattening, unmerge returning unnamed, and `clear`, checked by the hub (`server/internal/recordingspeakers/recordingspeakersadapt`) |
| screen-link | [README](fixtures/screen-link/README.md): the live screen's session wire (#6398), every message framed byte for byte alike by the node and the iPhone's client |
| screen-tiers | [Display quality](fixtures/screen-tiers/README.md): Apple and Web share 13 ladders, 14 measurement timelines and 29 decision timelines. Rust, C11, host JNI and [ArkTS host replays](../native/app-core/README.md#display-quality-timelines-53105) check all 56 files. |
| model-names | [README](fixtures/model-names/README.md): the [Rust projection](../native/app-core/README.md#model-names-and-file-kinds-52423), C11, host JNI and the ArkTS host replay all 164 display, comparison and compact cases shared by Go, Web and the mobile clients. |
| file-kinds | [README](fixtures/file-kinds/README.md): extensions and named icon colors shared by Web and the iPhone (#39885). Rust, C11, host JNI and the ArkTS host check all 208 extensions in two spellings plus ten plain files (#52423). |
| file-types | [README](fixtures/file-types/README.md): a `.ts` / `.mts` / `.cts` file typed by its first bytes (#7974), a real TypeScript module and a real MPEG-TS segment, checked by the node and the hub (Go). Rust, C11, host JNI and the ArkTS host replay the full bytes, 512- and 576-byte probes and extension checks (#52668). |
| graph-layout | [README](fixtures/graph-layout/README.md): an extension view's `graph` (UI version 10, #9727), each node's place in slots, the edges drawn, the reading order with depths, fold counts and group frames, written by the reference `scripts/gen/graph_layout.py` and checked by the web, iOS, Android and the hub |
| organization-snapshot | [README](fixtures/organization-snapshot/README.md): the owner-only runtime tree, three-state availability mapping, open to-dos, concurrency, dated model observations, and complete or incomplete P0 lineage, replayed by the Go server and reserved for later client implementations |
| look-colors | [README](fixtures/look-colors/README.md): five synthetic avatar PNGs pin `#RRGGBB` seeds for Go, Web and Apple (#15449). Rust, C11, host JNI and the ArkTS host decode the PNGs on the host and replay straight sRGB RGBA8 in [manifest order](../native/app-core/tests/reply_language_look_colors_manifest.json). |
| token-count | [README](fixtures/token-count/README.md): how a count of model tokens reads on every client and in every language (#19299, `docs/design/DESIGN_SYSTEM.md` "Token counts"): the number under 1,000, then K / M / B / T with three significant digits, checked by the hub (`i18n.TokenCount`), the web (`formatTokens`) and iOS (`TokenFormat.count`) |
| time-rule | [README](fixtures/time-rule/README.md): how a past moment reads on every client (`docs/design/DESIGN_SYSTEM.md` "5.8 Times"): Just now, minutes and hours within today, the date before it, split by the calendar day; replayed by iOS (`WhenText.form`) and the web |
| markdown | [README](fixtures/markdown/README.md): shared Markdown dialect rules (`#23667`: double-tilde-only `~~...~~` strikethrough, keeping single-tilde approximations and ranges literal), replayed by Web, Server (Go), Android, Apple, and Harmony |
| counterexamples | [README](fixtures/counterexamples/README.md): minimized cross-client MBT counterexamples for the shared UX review invariants (`docs/review/ux-invariants.md`), produced by the seeded MBT engine (`web/src/test/mbt-engine.ts`), checked by `scripts/test/test_counterexample_fixtures.py` and replayed by both the Go permission confirmation tests and the Web plan card tests (#40625) |
| html-preview-reads | [README](fixtures/html-preview-reads/README.md): which files beside an `.html` page its preview reads when the page's scripts and network are both on: below the page's folder or the conversation's folder (not the home folder or above it), no hidden name, a web file type |
| preview-rtc | [README](fixtures/preview-rtc/README.md): remote browser preview WebRTC signaling envelope, reference transport/fallback FSM model (`idle`/`connecting` -> `webrtc` -> `degraded_cdp`/`closed`, not yet instantiated by the Hub runtime) and `New Hub + Old Node` / `Old Hub + New Node` CDP fallback cases, replayed by `server/internal/hub/previeworigin` |
| preview-handoff | [README](fixtures/preview-handoff/README.md): remote browser preview app-link and device-bound SSO handoff rules (RFC #51948 Stage A1 Slice 4, T8): allowlisted custom schemes, denied schemes, safe `http(s)` redirector hosts and non-blocking page metadata, replayed by `server/internal/node/preview/local` and `web/src/lib/preview-handoff.test.ts` |
| port-halfclose | [README](fixtures/port-halfclose/README.md): port-forwarding WebSocket half-close (`persona-port-halfclose.1`, #9418) strict `{"t":"eof"}` control-frame grammar, 256-byte cap, and duplicate-EOF / post-EOF-data violation sequences, replayed by the hub (`server/internal/hub`) and Android (`android/core/hub`) |
| session-info | [README](fixtures/session-info/README.md): exact `/info` read-only detail decoding, identity-before-tombstone rejection, conflicting capability rejection, recoverable `session_hidden` vs permanent `conversation_deleted`, and confirmed-miss error gating for short-prefix archive lookup across hub (Go) and web |
| agent-bots | [README](fixtures/agent-bots/README.md): 8 bot rows, 2 orders and 3 chat lists. Go produces the answers; Swift reads the rows and Web checks ordering and chat lists. Rust, C11, host JNI and the ArkTS host replay all 13. |
| bot-sessions | [README](fixtures/bot-sessions/README.md): an Orca bot's session row (`bot` on `Session`, `state`, `awaits_reply`, `unseen_result`, `asks`) for Home Chats and other bot chats vs the same row without `bot` (#42034), checked by the server (Go `fleetstate` and `proto`), Android (`WireFixturesTest`) and Web (`agent-bot.test.ts`) |
| navigation | [README](fixtures/navigation/README.md): `/api/v1/navigation` `navigation_sidebar_visibility_v2` 跨端默认隐藏全部侧边栏页面（含内置页、`settings` 与扩展页）与 `sidebar_enabled` 显式开启/恢复默认契约（#44362、#44501），由服务端（Go `navprefs`）与 Web（`ui-placements-behavior-fixtures.test.ts`）重放验证 |
| people-lookup-bounds | [README](fixtures/people-lookup-bounds/README.md): 128-code-point `people_lookup` URI parsing, astral and percent-encoded UTF-8 bounds, older-hub bare-ID fallback, and Hub `providerWireQuery` rewriting bounds (#51808), replayed by Go (`service_test.go`), Web (`person-refs.test.ts`, `people-lookup.test.tsx`), and Android (`PersonRefsTest.kt`, `PeopleLookupRepositoryTest.kt`) |
| tokens | 见各自 [README](tokens/README.md)；校验夹具如放在 `fixtures/tokens/`，结构由该领域 README 说明 |

## 夹具约定

- 夹具放在 `spec/fixtures/<领域>/*.json`，UTF-8、2 空格缩进、文件末尾换行，按主题拆分。
- 每个领域提供中文 README：规则清单中每条规则一句话，附来源和覆盖用例名；说明 JSON 结构、缺省值、比较方法、验证命令及新增用例的方法。
- 每个用例必须有 `name`、`description`、`source`、`input`、`expected`。`name` 是领域内唯一的英文 snake_case；跨领域引用用 `<领域>/<name>`。`description` 是中文一句话。
- `source` 记录可定位的规则出处，例如 iOS 文件和函数、单测名、文档章节、Go 文件。直接取自 iOS 单测的用例增加 `from_test`；依据实现补充的边界用例增加 `derived: true`，并提供实现对照的验证方法。扩展已有单测场景时，保留测试来源并说明增加了什么。
- `input` 和 `expected` 由各领域定义，不依赖 Swift、Kotlin 或 Go 的运行时类型。保留数组顺序及 JSON 中缺失、`null`、`false`、`0` 的区别；哪些区别不影响行为，必须在领域 README 中明确。
- 推荐用 `{"version": 1, "cases": [...]}` 包装同主题用例；采用其他顶层结构的领域必须在自己的 README 中说明。调整现有格式时同步更新消费者，避免静默跳过未知事件或空用例集。
- 所有数据均为编造。消息、标识符、路径、地址、时间都使用明确的示例值；路径用 `/home/user/project`，域名用 `example.com`，IP 用文档地址段，不从真实会话复制内容。
- 有 Go 对应实现时，写测试读取夹具；只有 iOS 实现时，优先在临时目录编译并引用未修改的源文件核对，程序不入库。做不到的部分应逐项列明已有单测断言和验证限制。
- 编写规格的车道不修改 `ios/` 或 `android/`。提交只包含本车道的文件，执行 `python3 scripts/privacy_check.py --staged`，并扫描提交信息。

## 接入与新增

消费者递归发现自己负责领域的 JSON，按文件顺序之外的独立用例运行；每个用例从自己的初始状态开始。事件序列必须逐步比较状态和动作，不能只看最终结果，也不能跳过失败步骤。

新增用例时，先找到当前 iOS 的函数或单测，编造最小输入，再写明确的期望值。更新领域规则索引，运行已有实现的对照及相关测试；不要用待测实现自动生成期望后直接认定通过。

涉及等待的规格应区分调度常量与实测性能。当前连续性回填在 `AppModel.settle` 的 `.fill` 分支立即 `Task { await fill(key) }`，不设人为调度延迟；如以后重新引入等待，调度常量与实测耗时应分开记录，调度常量本身不作为性能结论。
