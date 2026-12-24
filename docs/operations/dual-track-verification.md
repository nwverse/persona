# Dual-track Core and UX verification

Tracking issue: [#40625](https://github.com/nwverse/persona/issues/40625) (dual-track Core and UX verification implementation).
Historical origin: [#39657](https://github.com/nwverse/persona/issues/39657) (review-standard governance: tiered
`REVIEW.md`, the Scan-Verify pipeline and unified P0/P1 blocking). Design proposal:
[ux-core-verification-dual-track.md](../design/proposals/ux-core-verification-dual-track.md). Invariant source:
[ux-invariants.md](../review/ux-invariants.md). Audience: contributors, maintainers, human reviewers and the PR review
automation.

This is the foundation PR 0 deliverable of #40625. It records the maintained evidence mapping for the two equal
first-class verification tracks:

- **Track B, UX experience and responsiveness:** invariants `U1`-`U6` and performance budgets `R4`-`R5` from
  `docs/review/ux-invariants.md`.
- **Track A, Core stability and performance:** the shared Rust core (`native/app-core`), permission confirmation
  (`server/internal/assistant/task/permconfirm`), the role pipeline
  (`server/internal/assistant/rolepipeline`), the extension manager (`server/internal/extmgr`),
  `server/internal/sessionlist`, the shared fixture contracts under `spec/fixtures/`, and the repository's three
  existing TLA+ and trace-refinement precedents.

Except for the new `scripts/ci/verify_dual_track.sh` added by this PR, every existing test, fixture, benchmark,
specification and script path listed below exists on the base commit. Each
matrix row names an executable check or a fixture that names one, the local command to run it, and the tracking
issue item that owns the remaining gap. A gap pointer means the current evidence is partial or older than the
tracking issue's checklist; it is never reported as complete coverage.

## 1. Rules shared by both tracks

- **Zero new hosted CI.** This change adds or modifies no `.github/workflows/*` file. Existing hosted workflows
  (`pr-fast-guards.yml`, `ui-governance.yml` and `upgrade-formal.yml`) stay as they are. Heavy lanes run locally on
  the exact PR HEAD, through the existing `scripts/ci/merge_verify.py` pre-merge tree, or through post-merge
  `main-verify-fix-loop` with configured `extra_lanes`.
- **Three verification targets are never conflated.** A pass on the temporary pre-merge merge tree or on merged
  `main` is never evidence for the original PR HEAD. Record each passed SHA with the target and the commands that
  actually verified it.
- **Native runners only.** Reuse Go `rapid` property tests, Go `*_bench_test.go` benchmarks, existing Rust fixture
  and bounded-generator tests, Playwright plus `web-telemetry`, Apple `PerfTestCase`, Android Robolectric and Rust
  core harnesses, and the HarmonyOS host lane. Do not add a third-party test framework.
- **Zero committed image baselines.** UI review evidence (light and dark, before and after) goes in the PR body or a
  comment, never in the repository (`docs/operations/collaboration.md`, "Screenshots in PRs"; checked by
  `scripts/test/test_no_committed_screenshots.py`).
- **Ratchet baselines only go down.** Never raise an existing baseline or narrow `UI_GUARDS`; the changed-ratchet
  check enforces this on the merged result of the change.
- **Server-first truth.** Shared product truth stays on the server; clients assert their presentation of it rather
  than deriving a second copy of it.

## 2. UX invariant evidence matrix (Track B)

Severity and wording follow `docs/review/ux-invariants.md`.

| Invariant | Verified executable evidence | Local command | Gap pointers |
| --- | --- | --- | --- |
| `U1` [P0] What you see is what you approve: preview revision equals applied revision; stale, missing, unknown or mismatched revisions fail closed; one decision is recorded once | `server/internal/assistant/task/permconfirm/permconfirm_test.go`, `server/internal/assistant/task/permconfirm/owner_confirm_test.go`, `server/internal/assistant/task/permconfirm/owner_confirm_ceiling_test.go`, `server/internal/assistant/task/permconfirm/p0d1_permconfirm_test.go`, `server/internal/assistant/task/permconfirm/continuation_test.go`, `server/internal/assistant/task/permconfirm/shared_offer_test.go`, `server/internal/assistant/task/permconfirm/rules_test.go`, `server/internal/assistant/task/permconfirm/full_access_test.go`, `server/internal/assistant/rolepipeline/plan_permission_test.go`, `server/internal/assistant/rolepipeline/plan_permission_rapid_test.go`, `server/internal/assistantwire/plan_permissions_gen_test.go`, `spec/fixtures/plan-permissions/reviews.json`, `schema/wire/plan-permissions.schema.json`, `web/src/views/assistant/PlanPermissionPreview.test.tsx`, `web/src/views/assistant/PlanPermission.test.tsx`, `web/src/views/assistant/PlanRemember.test.tsx`, `apple/PersonaUITests/PlanOwnerConfirmUITests.swift`, `harmony/entry/src/ohosTest/ets/test/PlanOwnerConfirmE2E.test.ets`, `android/core/hub/src/test/kotlin/persona/core/hub/HttpTasksApiPlanPermissionTest.kt` | `go -C server test -count=1 ./internal/assistant/task/permconfirm ./internal/assistant/rolepipeline ./internal/assistantwire`; `cd web && node_modules/.bin/vitest run src/views/assistant/PlanPermissionPreview.test.tsx`; `bash scripts/ci/verify_dual_track.sh --go-rapid` | `B2` (no dedicated Playwright U1 spec yet); `A1` (no `rapid` property test in `permconfirm` yet); `A4` (`permconfirm` TLA+ pilot not started); `B3`, `B4` |
| `U2` [P0] Native approval cards and terminal screen cards are mutually exclusive; a settled card never resurrects | `web/src/lib/store-ended-cards.test.ts`, `web/src/lib/approval-mirror.test.tsx`, `web/src/lib/approval-wait.test.ts`, `server/internal/assistant/approval_staleness_waiting_test.go`, `apple/PersonaUITests/AssistantApprovalCardTests.swift`, `harmony/entry/src/ohosTest/ets/test/ApprovalsDecisionsE2E.test.ets`, `spec/fixtures/approval/README.md`, `spec/fixtures/approval/unified.json`, `spec/fixtures/approval/ios_current.json` | `cd web && node_modules/.bin/vitest run src/lib/store-ended-cards.test.ts src/lib/approval-mirror.test.tsx src/lib/approval-wait.test.ts`; `go -C server test -count=1 ./internal/assistant -run TestPreparedApproval` | `B2` (no dedicated Playwright U2 mutual-exclusion spec yet); `B3`, `B4` |
| `U3` [P0] Owner-visible text, refusals and supervision markers: owner reply round stays visible, refusal is never an owner bubble, `Interrupted` is not reported as `Handled`, internal markers never leak | `web/src/lib/turns.supervision.test.ts`, `web/src/lib/supervision.test.ts`, `web/src/views/chat/BackgroundFoldGroup.test.tsx`, `web/src/lib/main-chat-fold.test.ts`, `web/src/lib/turns.withdrawn.test.ts`, `web/src/lib/turns.background.test.ts`, `web/src/lib/state-labels.test.ts`, `server/internal/assistant/supervise_cardless_test.go`, `server/internal/transcript/branch_round_test.go`, `apple/PersonaUITests/SupervisionRoundUITests.swift`, `apple/PersonaUITests/AppleTurnFoldingTests.swift` | `cd web && node_modules/.bin/vitest run src/lib/turns.supervision.test.ts src/lib/supervision.test.ts src/views/chat/BackgroundFoldGroup.test.tsx src/lib/main-chat-fold.test.ts src/lib/turns.withdrawn.test.ts src/lib/turns.background.test.ts src/lib/state-labels.test.ts`; `go -C server test -count=1 ./internal/assistant ./internal/transcript` | `B2` (no dedicated Playwright U3 spec yet); `B3`, `B4` |
| `U4` [P1] History scroll, send and undo: reading history never jumps the viewport, scrolling up never steals control, optimistic sends reconcile 1:1, reversible archive shows consistent Undo | `web/e2e/ui/chat-scroll-stability.spec.ts`, `web/e2e/ui/chat-virtual-scroll.spec.ts`, `web/e2e/ui/queue-send-now.spec.ts`, `web/e2e/ui/stopped-task-report.spec.ts`, `web/e2e/ui/inbox-handoff.spec.ts`, `web/src/lib/chat-scroll-fsm.test.ts`, `web/src/lib/message-send.test.ts`, `web/src/lib/agent-archives.test.ts`, `apple/PersonaUITests/AssistantArchiveTests.swift` | `cd web && node_modules/.bin/vitest run src/lib/chat-scroll-fsm.test.ts src/lib/message-send.test.ts src/lib/agent-archives.test.ts`; `cd web && npm run test:e2e -- e2e/ui/chat-scroll-stability.spec.ts e2e/ui/chat-virtual-scroll.spec.ts e2e/ui/queue-send-now.spec.ts e2e/ui/stopped-task-report.spec.ts` | `B2` (no dedicated Playwright spec for optimistic-send reconciliation and archive Undo parity yet); `B3`, `B4` |
| `U5` [P1] Streaming Markdown and cards: single tildes stay literal, an unclosed code fence degrades safely, card evaluation is bounded and falls back on failure | `spec/fixtures/markdown/README.md`, `spec/fixtures/markdown/strikethrough.json`, `web/src/ui/remark-gfm-parse.test.tsx`, `server/internal/textfmt/gfm_test.go`, `android/core/designsystem/src/test/kotlin/persona/core/designsystem/PersonaMarkdownFlavourTest.kt`, `apple/Packages/PersonaKit/Tests/PersonaKitTests/SingleTildeEscapeTests.swift`, `harmony/tests/markdown.test.mjs`, `spec/fixtures/stream-chunks/README.md`, `spec/fixtures/stream-chunks/split.json`, `native/app-core/crates/persona-core/tests/stream_chunks_projection.rs`, `apple/Packages/PersonaKit/Tests/PersonaKitTests/StreamChunksTests.swift`, `web/src/ui/Markdown.stream-end.test.tsx`, `web/src/ui/AssistantCard.test.tsx`, `web/src/ui/HtmlCard.test.tsx`, `android/feature/chat/src/test/kotlin/persona/feature/chat/ChatMarkdownStreamTest.kt`, `android/feature/chat/src/test/kotlin/persona/feature/chat/MarkdownPrewarmTest.kt` | `cd web && node_modules/.bin/vitest run src/ui/remark-gfm-parse.test.tsx src/ui/Markdown.stream-end.test.tsx src/ui/AssistantCard.test.tsx src/ui/HtmlCard.test.tsx`; `go -C server test -count=1 ./internal/textfmt`; `cargo test --locked --manifest-path native/app-core/Cargo.toml -p persona-core --test stream_chunks_projection` | `B2` (card bounded-evaluation fallback lacks a dedicated Playwright/web spec); `B3`, `B4` |
| `U6` [P1] Core UI governance: classify optional Core entries, verify unified placement and default-hidden behavior, never weaken a slot, budget, exemption or guard | `docs/architecture/core-ui-governance.md`, `spec/ui-governance/slots.json`, `spec/ui-governance/page-exemptions.json`, `spec/ui-governance/parent-gates.json`, `spec/ui-governance/region-budgets.json`, `scripts/ci/ui_governance/integrity.py`, `scripts/ci/ui_placement_ratchet.py`, `scripts/ci/changed_ratchets.py`, `scripts/test/test_ui_governance_slots.py`, `scripts/test/test_ui_page_exemptions.py`, `scripts/ci/test_ui_governance_registry.py`, `scripts/ci/test_ui_placement_ratchet.py`, `scripts/ci/test_ui_binding_anchors.py`, `scripts/ci/test_ui_android_hosts.py`, `scripts/ci/test_ui_atomic_rules.py` | `python3 scripts/ci/changed_ratchets.py --base origin/main --head HEAD --ui-only`; `python3 scripts/ci/ui_placement_ratchet.py --base origin/main`; `python3 scripts/test/test_ui_governance_slots.py`; `python3 scripts/test/test_ui_page_exemptions.py` | `B2` (governance is manifest and ratchet based, not a single Playwright spec); `B4` (desktop and browser-extension alignment) |
| `R4` [P1] Main-thread work is bounded and does not grow with chat size, history length or list size | `native/app-core/README.md`, `docs/apple/performance.md`, `apple/PersonaUITests/PerfTestCase.swift`, `web/src/lib/web-telemetry.ts`, `web/e2e/agents-performance.mjs`, `web/e2e/ui/interaction-motion.spec.ts`, `android/core/rustcore/src/test/kotlin/persona/core/rustcore/RustCoreBoundaryCostTest.kt`, `android/core/rustcore-android/src/androidTest/kotlin/persona/core/rustcore/RustCoreDeviceBenchmark.kt`, `harmony/entry/src/ohosTest/ets/test/PerformanceAndLeaks.test.ets`, `scripts/ci/harmony-host.sh`, `scripts/ci/apple.sh` | `bash scripts/ci/verify_dual_track.sh --web-vitals`; `cd web && npm run test:e2e -- e2e/ui/interaction-motion.spec.ts`; `node web/e2e/agents-performance.mjs <output-directory>`; `bash scripts/ci/harmony-host.sh`; `bash scripts/ci/apple.sh ios`; `cd android && ./gradlew :core:rustcore:testDebugUnitTest --tests persona.core.rustcore.RustCoreBoundaryCostTest` | `B1` (no Playwright `PerformanceObserver` long-frame and full-motion baseline recording yet); `B2`; `B3`; `B4` |
| `R5` [P1] Web CLS, INP and client budgets hold, with before-and-after measurements for performance-sensitive UI changes | `web/src/lib/web-telemetry.ts`, `web/src/lib/web-telemetry.test.ts`, `web/src/startup-preload.ts`, `web/src/startup-preload.test.ts`, `web/vite.config.ts`, `web/e2e/ui/reply-translation.spec.ts`, `web/e2e/ui/interaction-motion.spec.ts`, `scripts/ci/changed_ratchets.py`, `scripts/ci/ui_placement_ratchet.py`, `docs/apple/performance.md`, `docs/operations/testing.md` | `cd web && node_modules/.bin/vitest run src/lib/web-telemetry.test.ts src/startup-preload.test.ts`; `python3 scripts/ci/changed_ratchets.py --base origin/main --head HEAD --ui-only`; `python3 scripts/ci/ui_placement_ratchet.py --base origin/main` | `B1` (no Playwright `PerformanceObserver` CLS, INP and full-motion baseline recording on clean `main` yet); `B2`; `B4` |

Implementation note for `U4`: no `spec/fixtures/` entry pins scroll state; the deterministic scroll state machine is
`web/src/lib/chat-scroll-fsm.ts`, covered by `web/src/lib/chat-scroll-fsm.test.ts`, and the real-layout checks are
the Playwright specs listed above.

## 3. Core Track A evidence matrix

| Scope | Verified executable evidence | Local command | Gap pointers |
| --- | --- | --- | --- |
| Shared Rust core `native/app-core` (continuity, sync, transport, wire envelope, stream repair) | `native/app-core/README.md`, `native/app-core/REVIEW.md`, `native/app-core/crates/persona-core/tests/wire_snapshot_properties.rs`, `native/app-core/crates/persona-core/tests/continuity_fixtures.rs`, `native/app-core/crates/persona-core/tests/sync_driver.rs`, `native/app-core/crates/persona-core/tests/transport_envelope_production.rs`, `native/app-core/crates/persona-core/tests/transport_fixtures.rs`, `native/app-core/crates/persona-core/tests/stream_chunks_projection.rs`, `spec/fixtures/continuity/README.md`, `spec/fixtures/sync/README.md`, `spec/fixtures/sync-driver/README.md`, `spec/fixtures/wire/README.md`, `spec/fixtures/wire-envelope/README.md`, `android/core/rustcore/src/test/kotlin/persona/core/rustcore/RustCoreBoundaryCostTest.kt`, `android/core/rustcore-android/src/androidTest/kotlin/persona/core/rustcore/RustCoreDeviceBenchmark.kt`, `scripts/ci/core.sh` | `bash scripts/ci/verify_dual_track.sh --rust` (property and fixture targets); `bash scripts/ci/core.sh` (full Rust lane) | `A2` (bounded seeded Rust property tests for continuity, sync and restore are not added yet; `proptest` is not a current dependency; `scripts/test/core_paths.py` does not treat `.rs` test files as test-only today, so `native/app-core/crates/persona-core/tests/wire_snapshot_properties.rs` classifies as tier core until that classification decision lands); `A4` (formal pilot covers `permconfirm` first) |
| Permission confirmation `server/internal/assistant/task/permconfirm` | `server/internal/assistant/task/permconfirm/permconfirm_test.go`, `server/internal/assistant/task/permconfirm/owner_confirm_test.go`, `server/internal/assistant/task/permconfirm/owner_confirm_ceiling_test.go`, `server/internal/assistant/task/permconfirm/p0d1_permconfirm_test.go`, `server/internal/assistant/task/permconfirm/continuation_test.go`, `server/internal/assistant/task/permconfirm/shared_offer_test.go`, `server/internal/assistant/task/permconfirm/rules_test.go`, `server/internal/assistant/task/permconfirm/full_access_test.go`, `server/internal/assistant/task/permconfirm/context.go`, `server/internal/assistant/task/permconfirm/owner_confirm.go`, `server/internal/assistantwire/plan_permissions_gen_test.go`, `spec/fixtures/plan-permissions/reviews.json`, `schema/wire/plan-permissions.schema.json` | `go -C server test -count=1 ./internal/assistant/task/permconfirm ./internal/assistantwire`; `bash scripts/ci/verify_dual_track.sh --go-rapid` | `A1` (no `rapid` property test in `permconfirm` yet); `A3` (no benchmark in `permconfirm` yet); `A4` (TLA+ specification and Go JSONL trace-refinement pilot for the `U1` revision rules not started) |
| Role pipeline `server/internal/assistant/rolepipeline` | `server/internal/assistant/rolepipeline/rolepipeline_test.go`, `server/internal/assistant/rolepipeline/delivery_test.go`, `server/internal/assistant/rolepipeline/dispatch_conflict_test.go`, `server/internal/assistant/rolepipeline/effective_test.go`, `server/internal/assistant/rolepipeline/manager_handoff_test.go`, `server/internal/assistant/rolepipeline/manager_test.go`, `server/internal/assistant/rolepipeline/parallel_round_test.go`, `server/internal/assistant/rolepipeline/parallel_test.go`, `server/internal/assistant/rolepipeline/personal_test.go`, `server/internal/assistant/rolepipeline/plan_permission_test.go`, `server/internal/assistant/rolepipeline/plan_permission_rapid_test.go`, `server/internal/assistant/rolepipeline/prompt_test.go`, `server/internal/assistant/rolepipeline/review_plan_test.go`, `server/internal/assistant/rolepipeline/rules_test.go` | `go -C server test -count=1 ./internal/assistant/rolepipeline`; `bash scripts/ci/verify_dual_track.sh --go-rapid` | `A1` (existing `rapid` coverage is limited to `plan_permission_rapid_test.go`; the checklist asks for bounded property tests across the stated state machines); `A3` (no benchmark in `rolepipeline` yet); `A4` |
| Extension manager `server/internal/extmgr` | `server/internal/extmgr/extension_autohandoff_rapid_test.go`, `server/internal/extmgr/session_c5e_room_test.go`, `server/internal/extmgr/channels_market_bench_test.go`, `server/internal/extmgr/extension_metrics_log_test.go`, `server/internal/extmgr/extension_storage_test.go`, `server/internal/extmgr/ui_page_render_test.go`, `server/internal/extmgr/ui_page_fit_test.go`, `server/internal/extmgr/AGENTS.md`, `server/internal/extmgr/CLAUDE.md` | `bash scripts/ci/verify_dual_track.sh --go-rapid`; `BENCHTIME=1x bash scripts/ci/verify_dual_track.sh --go-bench`; `go -C server test -count=1 ./internal/extmgr` | `A1` (existing `TestRapid` coverage is partial against the checklist scope); `A3` (benchmarks exist; exact-head before-and-after numbers are still required in each performance-sensitive PR); `A4` |
| Session list `server/internal/sessionlist` | `server/internal/sessionlist/benchmark_test.go`, `server/internal/sessionlist/scale_bench_test.go`, `server/internal/sessionlist/index_test.go`, `server/internal/sessionlist/list_shape_test.go`, `server/internal/sessionlist/row_machine_test.go`, `server/internal/sessionlist/row_rules_test.go`, `server/internal/sessionlist/counts_test.go`, `server/internal/sessionlist/search_test.go`, `server/internal/sessionlist/changed_test.go`, `server/internal/sessionlist/concurrent_recovery_test.go`, `server/internal/sessionlist/size_test.go` | `go -C server test -count=1 ./internal/sessionlist`; `BENCHTIME=1x bash scripts/ci/verify_dual_track.sh --go-bench` | `A1` (no `rapid` property test in `sessionlist` yet); `A3` (benchmarks already exist; record exact-head before-and-after numbers in each PR that touches them) |
| Shared fixture contracts under `spec/fixtures/` | `spec/README.md`, `spec/fixtures/continuity/README.md`, `spec/fixtures/sync/README.md`, `spec/fixtures/sync-driver/README.md`, `spec/fixtures/wire/README.md`, `spec/fixtures/wire-envelope/README.md`, `spec/fixtures/markdown/README.md`, `spec/fixtures/stream-chunks/README.md`, `spec/fixtures/plan-permissions/reviews.json`, `spec/fixtures/approval/README.md` | `cd web && node_modules/.bin/vitest run src/ui/remark-gfm-parse.test.tsx`; `go -C server test -count=1 ./internal/textfmt ./internal/assistantwire`; `cargo test --locked --manifest-path native/app-core/Cargo.toml -p persona-core --test continuity_fixtures --test sync_driver --test stream_chunks_projection` | `A1`, `A2` (new bounded property tests must add minimized counterexamples under `spec/fixtures/` with the domain README updated); `A4` |
| Existing TLA+ precedent: controlled upgrade cutover `server/internal/upgrade/spec/` | `server/internal/upgrade/spec/README.md`, `server/internal/upgrade/spec/UnifiedCutover.tla`, `server/internal/upgrade/spec/cfg/normal.cfg`, `server/internal/upgrade/spec/cfg/crash.cfg`, `server/internal/upgrade/spec/cfg/deadlock.cfg`, `server/internal/upgrade/spec/tools/run_suite.sh`, `server/internal/upgrade/spec/traces/hub_ref_hub0_dump0_assert0_edge0.jsonl`, `scripts/ci/upgrade_formal.sh`, `.github/workflows/upgrade-formal.yml` | `bash scripts/ci/upgrade_formal.sh` (also called by `bash scripts/ci/verify_dual_track.sh --formal-existing`) | `A4` (reuse pattern for the future `permconfirm` pilot; the existing workflow stays independent and unchanged) |
| Existing TLA+ precedent: AGY turn reconciliation `server/internal/node/agentexec/agy/turnfsm/tla/` | `server/internal/node/agentexec/agy/turnfsm/tla/README.md`, `server/internal/node/agentexec/agy/turnfsm/tla/AgyTurnRecon.tla`, `server/internal/node/agentexec/agy/turnfsm/tla/cfg/normal.cfg`, `server/internal/node/agentexec/agy/turnfsm/tla/cfg/crash.cfg`, `server/internal/node/agentexec/agy/turnfsm/tla/cfg/deadlock.cfg`, `scripts/ci/agy_trace_check.py`, `scripts/ci/agy_trace_gate.sh` | `bash scripts/ci/verify_dual_track.sh --formal-existing` (edges, `TestTraceExport` trace validation and TLC `normal`, `crash`, `deadlock`) | `A4` (reuse pattern for the future `permconfirm` trace refinement; TLC needs a local `tla2tools.jar`) |
| Existing TLA+ precedent: composer hold `apple/verify/composer-hold/` | `apple/verify/composer-hold/README.md`, `apple/verify/composer-hold/ComposerHold.tla`, `apple/verify/composer-hold/expect.txt`, `apple/verify/composer-hold/run.sh`, `apple/verify/composer-hold/trace.py`, `apple/verify/composer-hold/r1_current_one_touch.cfg`, `apple/verify/composer-hold/r2_stop_keeps_start_send.cfg`, `apple/verify/composer-hold/r3_current_two_touches_toast.cfg`, `apple/verify/composer-hold/r4_current_send_settled.cfg`, `apple/verify/composer-hold/r5_current_three_touches_mic.cfg`, `apple/verify/composer-hold/r6_no_takeover_two_touches_toast.cfg` | `bash apple/verify/composer-hold/run.sh` (needs TLA+ tools 1.7.4 via `TLA2TOOLS` or `--fetch`; also called by `bash scripts/ci/verify_dual_track.sh --formal-existing`) | `A4` (expected-pass and expected-fail configs are the pattern for the future pilot; Lean 4 stays deferred) |

Notes on the Core matrix:

- The `A4` pilot target spec/formal/permconfirm/ does not exist yet and is not created by this change. Lean 4 is
  deferred; no reference file path is reserved here. When a formal specification is accepted it must contain zero
  `sorry` and zero custom `axiom`, stay out of the five-platform normal builds and add no hosted CI.
- `A2` must first settle whether Rust test files under `native/app-core` count as test-only in
  `scripts/test/core_paths.py`; today `is_test_only` does not recognize `tests/*.rs`, and the Rust core is tier
  `core`, so adding those files needs either that classification update or a `core-change` labeled PR.
- `scripts/ci/merge_verify.py` selects Go modules (`is_go_candidate`) and `web/` non-Markdown paths (`is_web_path`)
  only, and prints `merge verify: the PR changes no Go or web files; skipped` when neither is touched. A pure Rust
  change under `native/app-core` is therefore never verified by the pre-merge gate; run `--rust` on the exact PR
  HEAD and record its output there.

## 4. Three verification targets and PR evidence template

| Target | What runs it | What it verifies | What it is not evidence for |
| --- | --- | --- | --- |
| Author local checks on the exact PR HEAD | The author on the PR branch before requesting merge: `git rev-parse HEAD` and `bash scripts/ci/verify_dual_track.sh` lanes | The exact commit SHA printed by the runner, per lane (docs, Go rapid, Go benchmarks, Rust core, web vitals, existing formal lanes) | The temporary pre-merge merge tree or the merged `main` commit |
| Pre-merge merge tree (`scripts/ci/merge_verify.py`) | `scripts/hooks/merge-pr.sh` runs `scripts/ci/merge_verify.py --base <base> --head <head>` under the merge lock against a detached temporary worktree of the latest base merged with the PR head | Conflict-free merge, Go build/vet/test-compile and selected tests for touched and dependent modules, Web typecheck/build on the temporary merge tree | The original PR HEAD SHA (it is a different tree) and any `main` commit after merge; it skips pure Rust changes |
| Post-merge `main` (`main-verify-fix-loop`) | `scripts/operations/main_watch.py` with lanes in `scripts/operations/main_watch_verify.py` on the merged `main` SHA | Persona profile lanes (`go -C server build ./...`, `go -C server vet ./...`, `scripts/ci/guards.sh`, `scripts/ci/scripts.sh`) plus configured `extra_lanes` (`server`, `web`, `android`, `apple`, `macos`, `core`, `runtimes`) | The original PR HEAD SHA or the pre-merge merge tree; a missing platform or tool is not a pass |

Zero new hosted CI is part of this contract: do not add or modify `.github/workflows/*` for these lanes. The
existing hosted fast guards and the path-gated upgrade formal workflow stay unchanged.

Copy this template into the PR body and fill in only the targets that actually ran. A skipped or unavailable lane
is written as skipped or unverified, never as passed.

```markdown
## Dual-track verification

### Target 1: exact PR HEAD (author local checks)
- SHA (`git rev-parse HEAD`): <PR_HEAD_SHA>
- Lanes: <selected lanes, e.g. --all-fast --rust>
- Command output summary:
  - <SUMMARY lane=... target=exact-pr-head sha=... status=PASS|FAIL>
- Not evidence for: the pre-merge merge tree or the merged main SHA.

### Target 2: pre-merge merge tree (merge_verify.py)
- Base SHA: <BASE_SHA>
- PR head SHA: <PR_HEAD_SHA>
- Merge tree verified by: `scripts/hooks/merge-pr.sh` -> `scripts/ci/merge_verify.py --base <base> --head <head>`
- Result: <passed | failed | skipped: merge verify: the PR changes no Go or web files; skipped>
- If skipped or the change is pure Rust: the Rust checks are recorded under Target 1 with `--rust`; this skip is not a pass.
- Not evidence for: the original PR HEAD SHA.

### Target 3: post-merge main (main-verify-fix-loop)
- Merged main SHA: <MERGED_MAIN_SHA>
- Profile: persona
- extra_lanes: <none | server, web, android, apple, macos, core, runtimes>
- Command output summary: <lane names, exact SHA, pass or fail per lane; missing platform is unverified>
- Not evidence for: the original PR HEAD SHA or the pre-merge merge tree.
```

## 5. Local runner `scripts/ci/verify_dual_track.sh`

The runner is bash 3.2 compatible on macOS and Linux, uses `set -euo pipefail`, prints the exact
`git rev-parse HEAD` and the target `exact-pr-head` at the start, prints one summary line per lane at the end,
fails when a lane fails or when a tracked file changes during the run, and never edits tracked files or workflows.
It invokes only existing local tools and repository scripts.

| Option | Lanes and commands |
| --- | --- |
| `--help` | Usage, environment variables and exit codes |
| `--docs` | `scripts/test/test_doc_paths.py`, `scripts/test/test_doc_sections.py`, `scripts/test/test_doc_wire.py`, `scripts/test/test_doc_go_paths.py`, `scripts/hooks/sync_review_ux.py --check` |
| `--go-rapid` | `go -C server test` with `-run '^TestRapid'` on `permconfirm`, `rolepipeline`, `extmgr` and `sessionlist`; packages with no matching test report `no tests to run` and are a gap, not property evidence |
| `--go-bench` | `go -C server test` benchmarks for the existing `sessionlist` and `extmgr` benchmarks; `BENCHTIME` defaults to `1x` for a fast smoke run and can be raised for recorded numbers |
| `--rust` | `cargo test --locked --manifest-path native/app-core/Cargo.toml -p persona-core` on the existing fixture and property test targets; full lane remains `scripts/ci/core.sh` |
| `--web-vitals` | Local vitest for `web/src/lib/web-telemetry.test.ts` and `web/src/startup-preload.test.ts` |
| `--formal-existing` | `scripts/ci/upgrade_formal.sh`; `scripts/ci/agy_trace_check.py edges`; `TestTraceExport` plus `scripts/ci/agy_trace_check.py trace`; TLC `normal`, `crash`, `deadlock` for `AgyTurnRecon.tla`; `apple/verify/composer-hold/run.sh` |
| `--all-fast` | `--docs`, `--go-rapid` and `--web-vitals` |
| `--changed` | Selects the matching lanes for paths changed against `BASE_REF` (default `origin/main`) plus staged, unstaged and untracked working tree changes, without replacing explicit lane options. Formal selection covers `scripts/ci/agy_trace_check.py` trigger patterns (`server/internal/node/agentexec/agy/turnfsm/`, `server/internal/node/agy*.go`, `server/internal/node/steerrest/agy_stop*.go`, `integrations/antigravity/src/turn-*.ts`, `integrations/antigravity/src/work-progress.ts`, any `.tla` file) as well as upgrade, composer-hold and formal scripts; `spec/fixtures/` selects `go-rapid`, `rust` and `web-vitals`; `schema/` selects `go-rapid` and `web-vitals` |

Environment variables: `BENCHTIME` (benchmark duration), `BASE_REF` (base for `--changed`), `TLA_JAR` or
`TLA2TOOLS_JAR` (AGY turnfsm `tla2tools.jar`), `TLA2TOOLS` (composer-hold 1.7.4 jar). A missing tool or jar is a
lane failure with a hint, never a pass.

## 6. Keeping the mapping truthful

- When an invariant gains or loses coverage, update the matching matrix row in the same PR that changes the test,
  fixture or harness. Do not claim coverage a path does not provide.
- When a tracking issue item (`A1`-`A4`, `B1`-`B4`) lands, update the gap pointer for its rows and keep the remaining
  pointers explicit.
- Expected values are never generated from the implementation under test. Minimized counterexamples stay under
  `spec/fixtures/` with the domain README updated, according to `spec/README.md`.
- Before requesting review run the documentation checks, `scripts/privacy_check.py --range origin/main..HEAD` and
  the changed-ratchet check for the branch; review screenshots stay in the PR.
